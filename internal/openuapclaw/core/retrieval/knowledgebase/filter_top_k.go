package knowledgebase

// filter_top_k.go rerank 后截断阶段（31.5w 对齐 WeKnora
// chat_pipeline/filter_top_k.go）：同父块命中折叠占一槽（collapseParentSlots
// 一比一移植）+ 确定性排序 + RerankTopK 截断。

import (
	"sort"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// FilterTopKStage 截断阶段（WeKnora PluginFilterTopK 语义）：截前先做父块
// 槽折叠（同一父块的兄弟子块不得挤占多个 topK 槽位），再确定性排序，最后按
// cfg.RerankTopK 截断（0 = 不截断）。截断发生时记录结构化日志
// （D-31.5w-3：RecordRetrievalCut 的日志等价物）。
func FilterTopKStage(cfg *common.RetrievalConfig, results []common.RetrievalResult) []common.RetrievalResult {
	if cfg == nil || cfg.RerankTopK <= 0 || len(results) <= cfg.RerankTopK {
		return results
	}
	before := len(results)
	results = CollapseParentSlots(results)
	SortResultsDeterministically(results)
	// 折叠后槽位数可能小于 RerankTopK（同父块多子块命中折叠成一槽），
	// 不能直接切片——越界 panic（2026-12-07 实测）
	if len(results) > cfg.RerankTopK {
		results = results[:cfg.RerankTopK]
	}
	logger.Info(logComponent).
		Int("stage_filter_top_k_before", before).
		Int("stage_filter_top_k_after", len(results)).
		Int("rerank_top_k", cfg.RerankTopK).
		Msg("retrieval cut at filter_top_k stage")
	return results
}

// CollapseParentSlots 同父块命中折叠占一槽（WeKnora filter_top_k.go
// collapseParentSlots:127-213 一比一移植）：命中实体按 ParentChunkID 分组
// （metadata parent_chunk_id；已回捞父块命名自身即自成一槽），组代表 =
// 最高分子块（WeKnora 优先取已回捞父块本体；我们父块回捞已把正文替换进子块
// 结果——正文等价，代表取最高分子块保留其 metadata），组分数 = 组内最高分，
// 同组子块 ID 记 metadata sub_chunk_ids（WeKnora SubChunkID 对齐，高亮/引用
// 消费），image evidence 证据继承（InheritImageEvidence 对齐）。
// 无父块的命中各占一槽；不按文本相似度分组——同表不同行归属不同父块时保持
// 独立（WeKnora issue #1485 语义）。
func CollapseParentSlots(results []common.RetrievalResult) []common.RetrievalResult {
	if len(results) == 0 {
		return results
	}

	type parentGroup struct {
		best         *common.RetrievalResult
		score        float64
		childIDs     []string
		imageSources []*common.RetrievalResult
		// bestMetadata 组内图扩展标记聚合（任一成员带徽标/溯源 → 代表继承）
		bestMetadata *common.RetrievalResult
	}

	order := make([]string, 0, len(results))
	groups := make(map[string]*parentGroup, len(results))

	for i := range results {
		result := &results[i]
		// 子块命名其父块；已回捞父块（无 parent_chunk_id）以自身为键——
		// 两类落同组（WeKnora ParentChunkID 同语义）
		key := result.ChunkID
		if pid := resultMetaString(result.Metadata, "parent_chunk_id"); pid != "" {
			key = pid
		}

		group := groups[key]
		if group == nil {
			group = &parentGroup{}
			groups[key] = group
			order = append(order, key)
		}
		if result.Score > group.score {
			group.score = result.Score
		}
		if isImageEvidence(result) {
			group.imageSources = append(group.imageSources, result)
		}
		// 图扩展标记继承（2026-12-07 用户确认语义）：组内任一成员带
		// graph_expanded/graph_source_triples 时，槽代表必须继承——折叠只
		// 是呈现合并，不应丢召回来源信息（代表取最高分行，未必是图扩展行）
		group.bestMetadata = inheritGraphMarkers(group.bestMetadata, result)
		group.childIDs = append(group.childIDs, result.ChunkID)
		if group.best == nil || result.Score > group.best.Score {
			group.best = result
		}
	}

	collapsed := make([]common.RetrievalResult, 0, len(order))
	for _, key := range order {
		group := groups[key]
		chosen := group.best
		if chosen == nil {
			continue
		}
		chosen.Score = group.score
		if group.bestMetadata != nil {
			inheritGraphMarkers(chosen, group.bestMetadata)
		}
		// 槽代表可能是文本命中。匹配图片证据挂回原 chunk 的存储身份
		for _, source := range group.imageSources {
			if source != chosen {
				inheritImageEvidence(chosen, source)
			}
		}
		subChunkIDs := make([]string, 0, len(group.childIDs))
		for _, id := range group.childIDs {
			if id != chosen.ChunkID && !containsID(subChunkIDs, id) {
				subChunkIDs = append(subChunkIDs, id)
			}
		}
		if len(subChunkIDs) > 0 {
			if chosen.Metadata == nil {
				chosen.Metadata = map[string]any{}
			}
			chosen.Metadata["sub_chunk_ids"] = subChunkIDs
		}
		collapsed = append(collapsed, *chosen)
	}
	return collapsed
}

// SortResultsDeterministically 确定性排序（WeKnora sortSearchResultsDeterministically
// 对齐）：合并阶段经 map 分组后恢复全局相关性序，稳定 tie-break 保证相同请求
// 可复现（D-31.5w-2：键集两级 doc_id/chunk_id）。
func SortResultsDeterministically(results []common.RetrievalResult) {
	sort.SliceStable(results, func(i, j int) bool {
		left, right := &results[i], &results[j]
		if left.Score != right.Score {
			return left.Score > right.Score
		}
		leftDoc, rightDoc := left.DocID, right.DocID
		if leftDoc == "" {
			leftDoc = resultMetaString(left.Metadata, "doc_id")
		}
		if rightDoc == "" {
			rightDoc = resultMetaString(right.Metadata, "doc_id")
		}
		if leftDoc != rightDoc {
			return leftDoc < rightDoc
		}
		leftChunk, rightChunk := left.ChunkID, right.ChunkID
		if leftChunk == "" {
			leftChunk = resultMetaString(left.Metadata, "chunk_id")
		}
		if rightChunk == "" {
			rightChunk = resultMetaString(right.Metadata, "chunk_id")
		}
		return leftChunk < rightChunk
	})
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// isImageEvidence 图片证据判定（WeKnora searchutil.IsImageEvidence 对齐——
// metadata kb_image_evidence 或向量路 image 子块命中）
func isImageEvidence(r *common.RetrievalResult) bool {
	if ev, ok := r.Metadata["kb_image_evidence"].(bool); ok && ev {
		return true
	}
	st, _ := r.Metadata["source_type"].(string)
	return st == "image_vector"
}

// inheritImageEvidence 图片证据继承（WeKnora InheritImageEvidence 对齐）：
// 保留方 metadata 标 kb_image_evidence=true 供前端取原图
func inheritImageEvidence(chosen, source *common.RetrievalResult) {
	if chosen.Metadata == nil {
		chosen.Metadata = map[string]any{}
	}
	chosen.Metadata["kb_image_evidence"] = true
	// 原图路径继承（保留方缺路径时取证据方的）
	if path, _ := chosen.Metadata["image_path"].(string); path == "" {
		if p, _ := source.Metadata["image_path"].(string); p != "" {
			chosen.Metadata["image_path"] = p
		}
	}
}

// containsID id 去重辅助
func containsID(ids []string, id string) bool {
	for _, v := range ids {
		if v == id {
			return true
		}
	}
	return false
}
