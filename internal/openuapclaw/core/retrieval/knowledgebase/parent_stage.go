package knowledgebase

// parent_stage.go KB 检索编排层父块回捞阶段（31.5c 父子分块：WeKnora
// 04-chunking §5 对齐——子块小窗口精确匹配，命中后回捞父块正文作为回答
// 上下文；挂点 = SimpleKB.Retrieve 出口与 GraphKB.Retrieve 图路径出口，
// rerank 之后（31.5o 对齐 WeKnora knowledgebase_search_rerank.go——rerank
// 打分对象=chunk 本体 passage，父块上下文扩展在其后）。

import (
	"context"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// applyParentStage 父块回捞阶段：命中子块按 provider 批量回捞父块正文替换
// Text + metadata parent_chunk_id。provider nil / 批量无命中 → 原样返回
// （单级切分库零开销）。父块缺行/正文空 → 保留子块正文（与 WeKnora
// ParentIndex=-1"父即子"语义一致）。
func applyParentStage(ctx context.Context, p ParentContentProvider,
	results []common.RetrievalResult) []common.RetrievalResult {
	if p == nil || len(results) == 0 {
		return results
	}
	ids := make([]string, 0, len(results))
	for i := range results {
		// ChunkID 空时回落 metadata["chunk_id"]（与 retriever 层 spec 决策 7
		// 同语义——部分检索出口主键/元数据二选一，这里两者都认）
		id := results[i].ChunkID
		if id == "" {
			id = resultMetaString(results[i].Metadata, "chunk_id")
		}
		if id != "" {
			ids = append(ids, id)
			if results[i].ChunkID == "" {
				results[i].ChunkID = id
			}
		}
	}
	if len(ids) == 0 {
		return results
	}
	parents := p.ParentContents(ctx, ids)
	if len(parents) == 0 {
		return results
	}
	for i := range results {
		id := results[i].ChunkID
		if pc, ok := parents[id]; ok && pc.Content != "" {
			results[i].Text = pc.Content
			if results[i].Metadata == nil {
				results[i].Metadata = map[string]any{}
			}
			results[i].Metadata["parent_chunk_id"] = pc.ParentChunkID
		}
	}
	return results
}

// resultMetaString 元数据字符串取值（applyParentStage 专用；缺键/非串返回空）。
func resultMetaString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

// ──────────────────────────── 导出函数 ────────────────────────────

// ApplyParentStage 父块回捞阶段导出包装（31.5z——上层查询扩展编排统一
// 编排用，rerank 之后执行）。
func ApplyParentStage(ctx context.Context, p ParentContentProvider,
	results []common.RetrievalResult) []common.RetrievalResult {
	return applyParentStage(ctx, p, results)
}
