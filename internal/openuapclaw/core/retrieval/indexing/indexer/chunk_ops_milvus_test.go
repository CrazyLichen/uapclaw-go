//go:build integration

package indexer

// MilvusIndexer ChunkEditor 真链测试（30.6a milvus 补齐）。
// 需要 milvus 实例（MILVUS_URI 环境变量，本机无 docker 时 Skip——17.6d 先例）。

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// TestMilvusChunkOps_真实调用 milvus 真链四操作往返（需 MILVUS_URI）
func TestMilvusChunkOps_真实调用(t *testing.T) {
	uri := os.Getenv("MILVUS_URI")
	if uri == "" {
		t.Skip("MILVUS_URI 未配置，跳过 milvus 真链（本机无 docker）")
	}
	idx, err := NewMilvusIndexer(common.VectorStoreConfig{
		CollectionName: "kb_milvus_chunkops", DistanceMetric: common.DistanceMetricCosine,
		StoreProvider: common.StoreTypeMilvus, DatabaseName: "kb_milvus_chunkops",
	}, uri, "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = idx.Close() })
	ctx := context.Background()
	indexName := "kb_milvus_chunkops_chunks"
	const chunkID = "mc1"

	// 先灌语料（Update/SetEnabled 的前置）
	up, err := idx.UpdateChunk(ctx, indexName, chunkID, "milvus 原始正文", &fakeChunkEmbed{})
	require.NoError(t, err)
	require.True(t, up)

	got, err := idx.GetChunk(ctx, indexName, chunkID)
	require.NoError(t, err)
	require.Equal(t, "milvus 原始正文", got.Text)
	require.Equal(t, "doc1", got.DocID)

	up, err = idx.UpdateChunk(ctx, indexName, chunkID, "milvus 新正文", &fakeChunkEmbed{})
	require.NoError(t, err)
	require.True(t, up)
	got, err = idx.GetChunk(ctx, indexName, chunkID)
	require.NoError(t, err)
	require.Equal(t, "milvus 新正文", got.Text)

	del, err := idx.DeleteChunk(ctx, indexName, chunkID)
	require.NoError(t, err)
	require.True(t, del)
	_, err = idx.GetChunk(ctx, indexName, chunkID)
	require.ErrorIs(t, err, ErrChunkNotFound)
}
