package indexer

// SQLiteIndexer ChunkEditor 真链单测（30.6a sqlite 补齐）：真实 SQLiteVectorStore
// （FTS5 + vec0），embedding 为边界替身（规则 3.3）。运行需 CGO + sqlite_fts5 标签
// （vec0.so 按 cwd 仓库根解析）。

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// TestSQLiteChunkOps_真链 Get/Delete/Update/SetEnabled 四操作真库往返
func TestSQLiteChunkOps_真链(t *testing.T) {
	chdirRepoRootForIndexer(t)
	idx, err := NewSQLiteIndexer(common.VectorStoreConfig{
		CollectionName: "kb_sqchunk", DistanceMetric: common.DistanceMetricCosine,
		StoreProvider: common.StoreTypeSqlite, DatabaseName: "kb_sqchunk",
	}, filepath.Join(t.TempDir(), "kbvector.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = idx.Close() })
	ctx := context.Background()
	indexName := "kb_test_chunks"

	ch := common.TextChunk{ID: "sq1", Text: "原始正文", DocID: "doc1",
		Metadata: map[string]any{"kb_id": "kb1", "enabled": true}}
	ok, err := idx.BuildIndex(ctx, []common.TextChunk{ch},
		common.IndexConfig{IndexName: "kb_sqchunk_chunks", IndexType: "vector"}, &fakeChunkEmbed{})
	require.NoError(t, err)
	require.True(t, ok)

	// GetChunk：正文/元数据/向量反解齐备
	got, err := idx.GetChunk(ctx, indexName, "sq1")
	require.NoError(t, err)
	require.Equal(t, "原始正文", got.Text)
	require.Equal(t, "doc1", got.DocID)
	require.NotEmpty(t, got.Embedding, "向量应从 vec0 blob 反解")
	require.Equal(t, "kb1", got.Metadata["kb_id"])

	// DeleteChunk 后取不到
	del, err := idx.DeleteChunk(ctx, indexName, "sq1")
	require.NoError(t, err)
	require.True(t, del)
	_, err = idx.GetChunk(ctx, indexName, "sq1")
	require.ErrorIs(t, err, ErrChunkNotFound)

	// UpdateChunk：新文重嵌、metadata 保留
	ok2, err := idx.BuildIndex(ctx, []common.TextChunk{ch},
		common.IndexConfig{IndexName: "kb_sqchunk_chunks", IndexType: "vector"}, &fakeChunkEmbed{})
	require.NoError(t, err)
	require.True(t, ok2)
	up, err := idx.UpdateChunk(ctx, indexName, "sq1", "新正文", &fakeChunkEmbed{})
	require.NoError(t, err)
	require.True(t, up)
	got2, err := idx.GetChunk(ctx, indexName, "sq1")
	require.NoError(t, err)
	require.Equal(t, "新正文", got2.Text)
	require.Equal(t, "kb1", got2.Metadata["kb_id"])

	// SetChunkEnabled：改标记、保正文、向量原样重插
	se, err := idx.SetChunkEnabled(ctx, indexName, "sq1", false, &fakeChunkEmbed{})
	require.NoError(t, err)
	require.True(t, se)
	got3, err := idx.GetChunk(ctx, indexName, "sq1")
	require.NoError(t, err)
	require.Equal(t, false, got3.Metadata["enabled"])
	require.Equal(t, "新正文", got3.Text)
	require.NotEmpty(t, got3.Embedding, "启停应原向量重插")
}
