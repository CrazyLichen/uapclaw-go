package kbadmin

// chunking_wire.go WeKnora 切分器接线层（31.5b 对齐：Tencent/WeKnora
// internal/infrastructure/chunker 1:1 迁移于本目录 chunking 包；本文件把
// kbadmin 配置模型（ChunkerConfig）映射到 chunking.SplitterConfig，并统一
// 文档级切分入口——解析管线（chunkStep）与切分预览（ChunkService.Preview）
// 共用，保证"预览所见 = 入库所得"（WeKnora chunker/preview 同款约束）。

import (
	"github.com/google/uuid"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/sourceloc"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/processor/chunker"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/kbadmin/chunking"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// WeknoraStrategy 校验/归一 WeKnora 切分策略值（chunker.type 配置合法集）：
// auto/heading/heuristic/recursive/legacy 直传；旧值 text/char → legacy
// （等价递归兜底切分，配置向后兼容）；空 → auto（WeKnora 推荐值，文档画像
// 自适应选 Tier）。
func WeknoraStrategy(chunkerType string) string {
	switch chunkerType {
	case "auto", "heading", "heuristic", "recursive", "legacy":
		return chunkerType
	case "text", "char":
		// 旧配置值兼容：text/char 均为定长递归切分语义 → legacy
		return "legacy"
	default:
		return "auto"
	}
}

// SplitDocText 文档级切分统一入口（31.5b 反馈②：切分器配置文档级可选）。
// Excel 行列（metadata.source_type ∈ row/column，ExcelParser 产物）整体单块
// 保护（对齐 WeKnora HybridChunker 的 noSplitWhen 默认谓词语义——结构化表格
// 行不拆散）；其余文档走 chunking.Split（文档画像 → Tier 链 → 校验 → 回退）。
// 面包屑（ContextHeader）按 WeKnora EmbeddingContent 语义拼入索引输入正文。
func SplitDocText(docs []reranker.Document, cfg ChunkerConfig) []common.TextChunk {
	splitterCfg := chunking.SplitterConfig{
		ChunkSize:    cfg.ChunkSize,
		ChunkOverlap: cfg.ChunkOverlap,
		Strategy:     WeknoraStrategy(cfg.Type),
	}
	chunks := make([]common.TextChunk, 0)
	for _, doc := range docs {
		docText := doc.Text
		sm := doc.SourceMaps
		// Excel 行/列整块保护（对齐 WeKnora noSplitWhen 默认谓词）——单块走
		// 全范围定位映射（pdf 页锚/docx 段落 sidecar 不丢）
		if st, _ := doc.Metadata["source_type"].(string); st == "row" || st == "column" {
			cursor := 0
			var locs []sourceloc.SourceLocator
			if start, end, ok := chunker.ChunkRange(docText, docText, &cursor); ok {
				locs = chunker.MapChunkLocators(docText, start, end, sm)
				if sm != nil && sm.CharRange {
					locs = append(locs, chunker.MapCharRangeLocator(start, end, docText))
				}
			}
			chunks = append(chunks, newWeknoraChunk(doc.Text, doc, locs...))
			continue
		}
		// WeKnora Split：文档画像 → Tier 链（heading/heuristic/legacy）→ 校验 → 回退；
		// 面包屑 ContextHeader 只入 metadata（不拼正文——保 chunkRange 精确子串定位；
		// embedding 前缀增强挂后续批，spec 偏差登记）
		for _, c := range chunking.Split(docText, splitterCfg) {
			cursor := 0
			var locs []sourceloc.SourceLocator
			if start, end, ok := chunker.ChunkRange(docText, c.Content, &cursor); ok {
				locs = chunker.MapChunkLocators(docText, start, end, sm)
				if sm != nil && sm.CharRange {
					locs = append(locs, chunker.MapCharRangeLocator(start, end, c.Content))
				}
			} else if sm != nil {
				logger.Warn(logComponent).Msg("chunk_locator_miss (weknora split)")
			}
			chunk := newWeknoraChunk(c.Content, doc, locs...)
			if c.ContextHeader != "" {
				chunk.Metadata["context_header"] = c.ContextHeader
			}
			chunks = append(chunks, chunk)
		}
	}
	return chunks
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// newWeknoraChunk 构造 TextChunk（ID 新生成；locator 由调用方可选提供）。
func newWeknoraChunk(text string, doc reranker.Document, locators ...sourceloc.SourceLocator) common.TextChunk {
	meta := map[string]any{"kind": "text"}
	for k, v := range doc.Metadata {
		if _, exists := meta[k]; !exists {
			meta[k] = v
		}
	}
	return common.TextChunk{
		ID:             uuid.NewString(),
		Text:           text,
		DocID:          docIDOf(doc),
		Metadata:       meta,
		SourceLocators: locators,
	}
}

// docIDOf 从文档 metadata 取父文档 ID（缺失回退空——pipeline 层 job.DocID 兜底）。
func docIDOf(doc reranker.Document) string {
	if id, ok := doc.Metadata["doc_id"].(string); ok {
		return id
	}
	return ""
}
