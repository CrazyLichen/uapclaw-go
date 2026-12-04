package kbadmin

// partial_overlap.go 跨库近重复合并（31.5t 对齐 WeKnora
// chat_pipeline/search.go removePartialOverlaps——ID/签名去重之后运行）。

import (
	"strings"
)

// 常量（逐条对齐 WK：search.go:247-254）
const (
	overlapThreshold    = 0.85  // token 重叠系数阈值
	maxOverlapSizeRatio = 3     // 两侧 token 数比例上限（防父块包含子块误删）
	// maxShorterOnlyFraction 短文本独有 token 占比上限——远低于重叠系数允许
	// 的 0.15 残差，公共样板文本（页眉/免责声明）无法藏住各自的要求/数字/结论
	maxShorterOnlyFraction = 0.02
)

// removePartialOverlaps 跨库近重复合并（WK 逐条对齐）：输入必须已按 ID/签名
// 去重。每对中分数低者是被删候选（同分时长文本胜）。两个删除条件满足其一：
// ①归一化后短文本是长文本的字面子串；②token 重叠系数 ≥0.85 且短文本独有
// token 占比 ≤0.02 且两侧 token 数比 ≤3。
func removePartialOverlaps(hits []SearchHit) []SearchHit {
	if len(hits) <= 1 {
		return hits
	}
	type entry struct {
		norm   string
		hit    SearchHit
		tokens map[string]struct{}
	}
	tokensOf := func(e *entry) map[string]struct{} {
		if e.tokens == nil {
			e.tokens = tokenizeSimple(e.hit.Text)
		}
		return e.tokens
	}
	entries := make([]entry, 0, len(hits))
	for _, h := range hits {
		entries = append(entries, entry{norm: normalizeContent(h.Text), hit: h})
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
			if entries[shortIdx].hit.Score > entries[longIdx].hit.Score {
				victim = longIdx
			}
			removed[victim] = true
		}
	}
	if len(removed) == 0 {
		return hits
	}
	out := make([]SearchHit, 0, len(hits)-len(removed))
	for i, e := range entries {
		if !removed[i] {
			out = append(out, e.hit)
		}
	}
	return out
}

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
