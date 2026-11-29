package indexer

// MilvusIndexer 的 ChunkEditor 实现（30.6a 侵入点扩展：milvus provider 补齐）。
// chunk_id 列有倒排索引（ensureCollection 建链），按其过滤查询/删除。
// Update/SetEnabled 复用 BuildIndex 全链（内部自建 vector store 写入，
// 先删后建 + flush 可见性，与既有 update_index 语义一致）。
// 真链需 milvus 实例（本机无 docker 场景测试 Skip——17.6d 先例）。

import (
	"context"
	"fmt"

	"github.com/milvus-io/milvus/client/v2/milvusclient"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/embedding"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// 编译期兜底：MilvusIndexer 实现 ChunkEditor
var _ ChunkEditor = (*MilvusIndexer)(nil)

// GetChunk 按 chunk_id 过滤查询（输出 text/metadata/doc_id；缺行/集合缺席
// → ErrChunkNotFound）
func (mi *MilvusIndexer) GetChunk(ctx context.Context, indexName, chunkID string) (*common.TextChunk, error) {
	exists, err := mi.client.HasCollection(ctx, milvusclient.NewHasCollectionOption(indexName))
	if err != nil || !exists {
		return nil, ErrChunkNotFound
	}
	filterExpr := fmt.Sprintf(`chunk_id == %q`, chunkID)
	resultSet, err := mi.client.Query(ctx, milvusclient.NewQueryOption(indexName).
		WithFilter(filterExpr).
		WithOutputFields(mi.textField, mi.metadataField, mi.docIDField))
	if err != nil {
		logger.Error(logComponent).Str("chunk_id", chunkID).Str("index_name", indexName).Err(err).
			Msg("milvus get chunk query failed")
		return nil, err
	}
	if resultSet.ResultCount == 0 {
		return nil, ErrChunkNotFound
	}
	ch := &common.TextChunk{ID: chunkID, Metadata: map[string]any{}}
	if col := resultSet.GetColumn(mi.textField); col != nil {
		if v, gerr := col.GetAsString(0); gerr == nil {
			ch.Text = v
		}
	}
	if col := resultSet.GetColumn(mi.docIDField); col != nil {
		if v, gerr := col.GetAsString(0); gerr == nil {
			ch.DocID = v
		}
	}
	if col := resultSet.GetColumn(mi.metadataField); col != nil {
		if v, gerr := col.Get(0); gerr == nil {
			if m, ok := v.(map[string]any); ok {
				ch.Metadata = m
			}
		}
	}
	return ch, nil
}

// DeleteChunk 按 chunk_id 过滤删除（delete_index 同款 expr 形态 + flush）
func (mi *MilvusIndexer) DeleteChunk(ctx context.Context, indexName, chunkID string) (bool, error) {
	exists, err := mi.client.HasCollection(ctx, milvusclient.NewHasCollectionOption(indexName))
	if err != nil || !exists {
		return false, nil
	}
	filterExpr := fmt.Sprintf(`chunk_id == %q`, chunkID)
	if _, err := mi.client.Delete(ctx, milvusclient.NewDeleteOption(indexName).WithExpr(filterExpr)); err != nil {
		logger.Error(logComponent).Str("chunk_id", chunkID).Str("index_name", indexName).Err(err).
			Msg("milvus delete chunk failed")
		return false, err
	}
	if err := mi.client.Flush(ctx, milvusclient.NewFlushOption(indexName)); err != nil {
		logger.Warn(logComponent).Str("chunk_id", chunkID).Err(err).
			Msg("milvus delete chunk flush failed")
	}
	return true, nil
}

// UpdateChunk 新文重嵌替换（Get 保 metadata → 删 → BuildIndex 全链）
func (mi *MilvusIndexer) UpdateChunk(ctx context.Context, indexName, chunkID, newText string, embedModel embedding.BaseEmbedding) (bool, error) {
	old, err := mi.GetChunk(ctx, indexName, chunkID)
	if err != nil {
		return false, err
	}
	if _, err := mi.DeleteChunk(ctx, indexName, chunkID); err != nil {
		return false, err
	}
	ch := common.TextChunk{ID: chunkID, Text: newText, DocID: old.DocID, Metadata: old.Metadata}
	ok, err := mi.BuildIndex(ctx, []common.TextChunk{ch},
		common.IndexConfig{IndexName: indexName, IndexType: common.IndexTypeVector},
		embedModel, WithIndexExtra("database_name", mi.databaseName))
	if err != nil || !ok {
		return ok, err
	}
	logger.Info(logComponent).Str("chunk_id", chunkID).Str("provider", "milvus").
		Msg("chunk updated")
	return true, nil
}

// SetChunkEnabled 启停（metadata 原位不可改 → 删 + BuildIndex 重插；milvus
// 查询回读向量列类型不定，走重嵌——embedModel 必传，nil 报错）
func (mi *MilvusIndexer) SetChunkEnabled(ctx context.Context, indexName, chunkID string, enabled bool, embedModel embedding.BaseEmbedding) (bool, error) {
	old, err := mi.GetChunk(ctx, indexName, chunkID)
	if err != nil {
		return false, err
	}
	if old.Metadata == nil {
		old.Metadata = map[string]any{}
	}
	old.Metadata["enabled"] = enabled
	if _, err := mi.DeleteChunk(ctx, indexName, chunkID); err != nil {
		return false, err
	}
	if embedModel == nil {
		return false, fmt.Errorf("milvus set chunk enabled: 需重嵌，embedModel 不可为 nil")
	}
	ch := common.TextChunk{ID: chunkID, Text: old.Text, DocID: old.DocID, Metadata: old.Metadata}
	ok, err := mi.BuildIndex(ctx, []common.TextChunk{ch},
		common.IndexConfig{IndexName: indexName, IndexType: common.IndexTypeVector},
		embedModel, WithIndexExtra("database_name", mi.databaseName))
	if err != nil || !ok {
		return ok, err
	}
	logger.Info(logComponent).Str("chunk_id", chunkID).Str("provider", "milvus").
		Bool("enabled", enabled).
		Msg("chunk enabled flag updated")
	return true, nil
}
