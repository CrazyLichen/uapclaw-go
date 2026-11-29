package indexer

// SQLiteIndexer 的 ChunkEditor 实现（30.6a 侵入点扩展：sqlite provider 补齐）。
// 与 ChromaBleveIndexer 同构：GetChunk 走 store.Get（含向量反解）、
// DeleteChunk 走 store.Delete、Update/SetEnabled 走「先删后 UPSERT」
// （sqlite Add 幂等，UPSERT 语义使删除步可省——保留与 chroma 同款先删
// 以对齐 FTS/vec 三表一致性的既有路径）。

import (
	"context"
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/embedding"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// 编译期兜底：SQLiteIndexer 实现 ChunkEditor
var _ ChunkEditor = (*SQLiteIndexer)(nil)

// GetChunk 按 chunk id 取回（store.Get 单 id；缺行 → ErrChunkNotFound）
func (si *SQLiteIndexer) GetChunk(ctx context.Context, indexName, chunkID string) (*common.TextChunk, error) {
	rows, err := si.store.Get(ctx, []string{chunkID})
	if err != nil {
		logger.Error(logComponent).Str("chunk_id", chunkID).Err(err).
			Msg("sqlite get chunk failed")
		return nil, err
	}
	if len(rows) == 0 {
		return nil, ErrChunkNotFound
	}
	return nodeToChunk(rows[0], si), nil
}

// DeleteChunk 按 id 删除（store.Delete ids 过滤；FTS/vec 三表连带清理）
func (si *SQLiteIndexer) DeleteChunk(ctx context.Context, indexName, chunkID string) (bool, error) {
	return si.store.Delete(ctx, []string{chunkID}, nil)
}

// UpdateChunk 新文重嵌替换（metadata 保留；sqlite UPSERT 幂等）
func (si *SQLiteIndexer) UpdateChunk(ctx context.Context, indexName, chunkID, newText string, embedModel embedding.BaseEmbedding) (bool, error) {
	old, err := si.GetChunk(ctx, indexName, chunkID)
	if err != nil {
		return false, err
	}
	if _, err := si.DeleteChunk(ctx, indexName, chunkID); err != nil {
		return false, err
	}
	ch := common.TextChunk{ID: chunkID, Text: newText, DocID: old.DocID, Metadata: old.Metadata}
	ok, err := si.BuildIndex(ctx, []common.TextChunk{ch},
		common.IndexConfig{IndexName: indexName, IndexType: common.IndexTypeVector}, embedModel)
	if err != nil || !ok {
		return ok, err
	}
	logger.Info(logComponent).Str("chunk_id", chunkID).Str("provider", "sqlite").
		Msg("chunk updated")
	return true, nil
}

// SetChunkEnabled 启停：store.Get 反解原向量 → 改 metadata → 删+原向量重插（不重嵌）
func (si *SQLiteIndexer) SetChunkEnabled(ctx context.Context, indexName, chunkID string, enabled bool, embedModel embedding.BaseEmbedding) (bool, error) {
	old, err := si.GetChunk(ctx, indexName, chunkID)
	if err != nil {
		return false, err
	}
	if old.Metadata == nil {
		old.Metadata = map[string]any{}
	}
	old.Metadata["enabled"] = enabled
	if _, err := si.DeleteChunk(ctx, indexName, chunkID); err != nil {
		return false, err
	}
	if len(old.Embedding) == 0 {
		return false, fmt.Errorf("sqlite set enabled: chunk %s 无可反解向量", chunkID)
	}
	ch := common.TextChunk{ID: chunkID, Text: old.Text, DocID: old.DocID,
		Metadata: old.Metadata, Embedding: old.Embedding}
	ok, err := si.BuildIndex(ctx, []common.TextChunk{ch},
		common.IndexConfig{IndexType: common.IndexTypeVector}, nil)
	if err != nil || !ok {
		return ok, err
	}
	return true, nil
}

// nodeToChunk store.Get 行 map → TextChunk（vector 键转 Embedding）
func nodeToChunk(node map[string]any, si *SQLiteIndexer) *common.TextChunk {
	ch := &common.TextChunk{ID: nodeIDString(node)}
	if v, ok := node[si.TextField()].(string); ok {
		ch.Text = v
	}
	if v, ok := node[si.DocIDField()].(string); ok {
		ch.DocID = v
	}
	if m, ok := node[si.MetadataField()].(map[string]any); ok {
		ch.Metadata = m
	}
	if vec, ok := node["vector"].([]float64); ok {
		ch.Embedding = vec
	}
	return ch
}

// nodeIDString 行 map 的 id 字段（store.Get 契约恒有）
func nodeIDString(node map[string]any) string {
	v, _ := node["id"].(string)
	return v
}
