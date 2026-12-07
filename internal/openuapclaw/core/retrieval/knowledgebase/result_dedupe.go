package knowledgebase

// result_dedupe.go 检索结果去重与近重复合并（31.5w 从 kbadmin 迁入检索编排层
// ——编排下沉后 SimpleKB/GraphKB 共用）：
//   - DedupeResults 基础去重（WeKnora merge 插件 removeDuplicateResults 语义
//     ——ID + 内容签名，保首个；rerank 是否配置均执行）
//   - MergePartialOverlaps 跨库近重复合并（31.5t 对齐 WeKnora
//     chat_pipeline/search.go removePartialOverlaps——去重之后运行）

import (
	"fmt"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// ──────────────────────────── 常量 ────────────────────────────

// 近重复合并常量（逐条对齐 WK：search.go:247-254）
const (
	overlapThreshold    = 0.85 // token 重叠系数阈值
	maxOverlapSizeRatio = 3    // 两侧 token 数比例上限（防父块包含子块误删）
	// maxShorterOnlyFraction 短文本独有 token 占比上限——远低于重叠系数允许
	// 的 0.15 残差，公共样板文本（页眉/免责声明）无法藏住各自的要求/数字/结论
	maxShorterOnlyFraction = 0.02
)

// ──────────────────────────── 导出函数 ────────────────────────────

// DedupeResults 基础去重（WeKnora removeDuplicateResults 语义）：按命中实体
// chunk_id + 文本签名保留首个。30.4 差异：生成问题命中（gq 纯向量行）以独立
// 视图参与去重——gq 行与原文块共享 chunk_id（都指原文），idKey 优先取
// source_id（gq=自身向量行 ID，对齐 WK IsGeneratedQuestionSource 判定），
// source_id 缺省回退 chunk_id（+gq kind 后缀视图）。
func DedupeResults(results []common.RetrievalResult) []common.RetrievalResult {
	seenID := map[string]bool{}
	seenText := map[string]bool{}
	out := make([]common.RetrievalResult, 0, len(results))
	for _, r := range results {
		id := resultMetaString(r.Metadata, "chunk_id")
		idKey := id
		if sid := resultMetaString(r.Metadata, "source_id"); sid != "" && sid != id {
			idKey = sid // gq 行（source_id=chunkID-gqN）与原文块视图独立
		} else if resultMetaString(r.Metadata, "kind") == "generated_question" {
			idKey = id + "|gq" // 30.4 台账形态 kind 视图（向量行无 kind 时兜底）
		}
		key := strings.TrimSpace(r.Text)
		if idKey != "" && seenID[idKey] {
			continue
		}
		if key != "" && seenText[key] {
			continue
		}
		if idKey != "" {
			seenID[idKey] = true
		}
		if key != "" {
			seenText[key] = true
		}
		out = append(out, r)
	}
	return out
}

// MergePartialOverlaps 跨库近重复合并（WK 逐条对齐）：输入必须已按 ID/签名
// 去重。每对中分数低者是被删候选（同分时长文本胜）。两个删除条件满足其一：
// ①归一化后短文本是长文本的字面子串；②token 重叠系数 ≥0.85 且短文本独有
// token 占比 ≤0.02 且两侧 token 数比 ≤3。
func MergePartialOverlaps(results []common.RetrievalResult) []common.RetrievalResult {
	if len(results) <= 1 {
		return results
	}
	type entry struct {
		norm   string
		result common.RetrievalResult
		tokens map[string]struct{}
	}
	tokensOf := func(e *entry) map[string]struct{} {
		if e.tokens == nil {
			e.tokens = tokenizeSimple(e.result.Text)
		}
		return e.tokens
	}
	entries := make([]entry, 0, len(results))
	for _, r := range results {
		entries = append(entries, entry{norm: normalizeContent(r.Text), result: r})
	}

	removed := make(map[int]bool)
	for i := 0; i < len(entries); i++ {
		if removed[i] {
			continue
		}
		for j := i + 1; j < len(entries); j++ {
			if removed[j] {
				continue
			}
			shortIdx, longIdx := i, j
			if len(entries[i].norm) > len(entries[j].norm) {
				shortIdx, longIdx = j, i
			}
			contained := isContentContained(entries[shortIdx].norm, entries[longIdx].norm)
			if !contained {
				shortTokens, longTokens := tokensOf(&entries[shortIdx]), tokensOf(&entries[longIdx])
				small, large := len(shortTokens), len(longTokens)
				if small > large {
					small, large = large, small
				}
				if small*maxOverlapSizeRatio < large ||
					tokenOverlapRatio(shortTokens, longTokens) < overlapThreshold {
					continue
				}
				if shorterOnlyFraction(shortTokens, longTokens) > maxShorterOnlyFraction {
					continue
				}
			}
			// 删除候选：分数低者；同分时删短保长（WK 同语义）
			victim := shortIdx
			if entries[shortIdx].result.Score > entries[longIdx].result.Score {
				victim = longIdx
			}
			// 图扩展标记继承：被删行带徽标/溯源时并入保留行（同 chunk
			// 多路命中近重复合并不丢图扩展召回来源，2026-12-07 用户确认语义）
			survivor := longIdx
			if victim == longIdx {
				survivor = shortIdx
			}
			entries[survivor].result = *inheritGraphMarkers(&entries[survivor].result, &entries[victim].result)
			removed[victim] = true
		}
	}
	if len(removed) == 0 {
		return results
	}
	out := make([]common.RetrievalResult, 0, len(results)-len(removed))
	for i, e := range entries {
		if !removed[i] {
			out = append(out, e.result)
		}
	}
	return out
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// normalizeContent 归一化（WK NormalizeContent 同款——小写+连续空白折叠）
func normalizeContent(s string) string {
	c := strings.ToLower(strings.TrimSpace(s))
	if c == "" {
		return ""
	}
	return strings.Join(strings.Fields(c), " ")
}

// isContentContained 归一化短文本是否为长文本字面子串
func isContentContained(normShort, normLong string) bool {
	if normShort == "" || normLong == "" {
		return false
	}
	if len(normShort) > len(normLong) {
		return false
	}
	return strings.Contains(normLong, normShort)
}

// tokenizeSimple 简易分词（WK TokenizeSimple 同款形态；中文侧以单字粒度近似
// jieba search 模式——去重用途下集合语义等价，粒度偏差登记 spec §26）
func tokenizeSimple(text string) map[string]struct{} {
	text = strings.ToLower(strings.TrimSpace(text))
	if text == "" {
		return nil
	}
	set := make(map[string]struct{}, 16)
	var word strings.Builder
	flush := func() {
		if word.Len() > 1 { // 过滤单 rune token（WK 同款）
			set[word.String()] = struct{}{}
		}
		word.Reset()
	}
	for _, r := range text {
		switch {
		case isCJK(r):
			// 中文：单字即 token（jieba search 模式的粒度近似）
			flush()
			set[string(r)] = struct{}{}
		case r == ' ' || r == '\t' || r == '\n' || r == '\r' || isPunctRune(r):
			flush()
		default:
			word.WriteRune(r)
		}
	}
	flush()
	return set
}

// tokenOverlapRatio 重叠系数：|交集| / |较小集合|
func tokenOverlapRatio(tokA, tokB map[string]struct{}) float64 {
	if len(tokA) == 0 || len(tokB) == 0 {
		return 0
	}
	small, large := tokA, tokB
	if len(tokA) > len(tokB) {
		small, large = tokB, tokA
	}
	inter := 0
	for k := range small {
		if _, ok := large[k]; ok {
			inter++
		}
	}
	return float64(inter) / float64(len(small))
}

// shorterOnlyFraction 短文本独有 token 占比（WK 同款）
func shorterOnlyFraction(short, long map[string]struct{}) float64 {
	if len(short) == 0 {
		return 1
	}
	only := 0
	for tok := range short {
		if _, ok := long[tok]; !ok {
			only++
		}
	}
	return float64(only) / float64(len(short))
}

// isCJK 中文字符判定
func isCJK(r rune) bool {
	return (r >= 0x4E00 && r <= 0x9FFF) || (r >= 0x3400 && r <= 0x4DBF)
}

// isPunctRune 标点判定（含中英）
func isPunctRune(r rune) bool {
	return strings.ContainsRune(`,.;:!?'"()[]{}<>「」『』【】、。，；：！？—…·～@#$%^&*+=|\/_`, r)
}

// inheritGraphMarkers 图扩展标记继承（合并/折叠场景）：src 带 graph_expanded
// 徽标或 graph_source_triples 溯源时并入 dst——同 chunk 多路命中合并、近重
// 复删除、同父块槽折叠都只保留一行代表，图扩展召回来源信息不能被合并吃掉
// （2026-12-07 用户确认语义）。dst 与 src 可为同一行（幂等）。
func inheritGraphMarkers(dst, src *common.RetrievalResult) *common.RetrievalResult {
	if dst == nil {
		cp := *src
		return &cp
	}
	if src == nil || dst == src {
		return dst
	}
	if v, ok := src.Metadata["graph_expanded"].(bool); ok && v {
		if dst.Metadata == nil {
			dst.Metadata = map[string]any{}
		}
		dst.Metadata["graph_expanded"] = true
	}
	srcTriples, hasSrc := src.Metadata["graph_source_triples"].([]map[string]any)
	if !hasSrc || len(srcTriples) == 0 {
		return dst
	}
	if dst.Metadata == nil {
		dst.Metadata = map[string]any{}
	}
	dstTriples, _ := dst.Metadata["graph_source_triples"].([]map[string]any)
	seen := map[string]bool{}
	for _, t := range dstTriples {
		seen[fmt.Sprintf("%v|%v|%v", t["subject"], t["predicate"], t["object"])] = true
	}
	for _, t := range srcTriples {
		k := fmt.Sprintf("%v|%v|%v", t["subject"], t["predicate"], t["object"])
		if !seen[k] {
			dstTriples = append(dstTriples, t)
			seen[k] = true
		}
	}
	dst.Metadata["graph_source_triples"] = dstTriples
	return dst
}
