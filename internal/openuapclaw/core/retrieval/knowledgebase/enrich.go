package knowledgebase

// enrich.go 检索命中富化（31.5r 对齐 WeKnora
// processSearchResultsAtRevisions：向量 payload 固定键集后，命中仅带主键/
// 分数，富字段（正文/面包屑/文档标题/enabled）由台账批量回查补齐）。

import (
	"context"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ChunkEnrich 单命中富化结果
type ChunkEnrich struct {
	// Content 台账正文（向量库 payload 收敛后 Text 的真相源）
	Content string
	// ContextHeader 面包屑
	ContextHeader string
	// FileName 所属文档标题（rerank passage 第一段）
	FileName string
	// Enabled 启停（false 剔除，对齐 WK isSearchableChunk）
	Enabled bool
	// Questions 该 chunk 的全部生成问题串（31.5r 对齐 WeKnora rerank
	// enrichments——GetQuestionStrings 全量拼入 passage，无论命中哪一条）
	Questions []string
	// ImageTexts 关联图片的 caption/OCR 文本（31.5t 对齐 WeKnora EnrichedPassage
	// ImageInfo enrichment——caption 与 OCR 各一条，去重、≠正文）
	ImageTexts []string
	// Found 台账有行（gq 等纯向量行缺行=false，保留命中不剔除）
	Found bool
	// Metadata 台账 MetadataJSON 自由键回灌（31.5x——诊断案例 title/
	// root_cause_brief/hit_count 等消费方依赖；向量固定键不在此列）
	Metadata map[string]any
}

// ChunkEnrichProvider 台账富化提供者（kbadmin 注入；nil=无台账路径直通）
type ChunkEnrichProvider interface {
	EnrichChunks(ctx context.Context, ids []string) map[string]ChunkEnrich
}

// ──────────────────────────── 导出函数 ────────────────────────────

// enrichStage 批量富化（provider nil 或结果空 → 原样返回；enabled=false
// 剔除；富字段写回 result.Metadata 供 rerank passage/下游消费）
func enrichStage(ctx context.Context, p ChunkEnrichProvider, results []common.RetrievalResult) []common.RetrievalResult {
	if p == nil || len(results) == 0 {
		return results
	}
	ids := make([]string, 0, len(results))
	for i := range results {
		// ChunkID 空时回落 metadata["chunk_id"]/metadata["id"]（与 parent_stage
		// 回落口径一致——部分腿/旧数据行主键字段缺失，2026-12-07 实证 7 行
		// ChunkID 全空致 enrich 回灌静默失效）
		id := results[i].ChunkID
		if id == "" {
			id = resultMetaString(results[i].Metadata, "chunk_id")
		}
		if id == "" {
			id = resultMetaString(results[i].Metadata, "id")
		}
		if id == "" {
			continue
		}
		if results[i].ChunkID == "" {
			results[i].ChunkID = id
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		logger.Info(logComponent).Int("results", len(results)).
			Msg("enrich skipped: no chunk ids in results")
		return results
	}
	enriched := p.EnrichChunks(ctx, ids)
	// 诊断日志（2026-12-07 引用键排查）：召回 ID 数 vs 台账命中数——
	// matched=0 说明向量行主键与台账行 ID 错位或台账缺行
	matched := 0
	for _, e := range enriched {
		if e.Found {
			matched++
		}
	}
	logger.Info(logComponent).
		Str("event_type", "ENRICH_DEBUG").
		Int("results", len(results)).
		Int("ids", len(ids)).
		Int("matched", matched).
		Msg("enrich lookup snapshot")
	out := make([]common.RetrievalResult, 0, len(results))
	for i := range results {
		id := results[i].ChunkID
		e, ok := enriched[id]
		if ok && !e.Enabled && e.Found {
			continue // 停用块剔除（对齐 WK isSearchableChunk）
		}
		if ok {
			if e.Content != "" {
				results[i].Text = e.Content
			}
			if results[i].Metadata == nil {
				results[i].Metadata = map[string]any{}
			}
			if e.ContextHeader != "" {
				results[i].Metadata["context_header"] = e.ContextHeader
			}
			if e.FileName != "" {
				results[i].Metadata["file_name"] = e.FileName
			}
			if len(e.Questions) > 0 {
				results[i].Metadata["kb_questions"] = e.Questions
			}
			if len(e.ImageTexts) > 0 {
				results[i].Metadata["kb_image_texts"] = e.ImageTexts
			}
			// 31.5x：台账自由键回灌（不覆盖已有键——向量固定键/上游赋值优先）
			for k, v := range e.Metadata {
				if _, exists := results[i].Metadata[k]; !exists {
					results[i].Metadata[k] = v
				}
			}
		}
		out = append(out, results[i])
	}
	return out
}
