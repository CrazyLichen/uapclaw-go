package indexer

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/embedding"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/vector_fields"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	vs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/vector_store"
)

// 编译期兜底：ChromaBleveIndexer 必须实现 ChunkEditor（30.6a 唯一实现者，
// 默认 provider；sqlite/milvus 不实现——调用方断言失败统一映射
// CHUNK_OP_UNSUPPORTED，spec 2026-11-29-30.6a 已知偏差 3）
var _ ChunkEditor = (*ChromaBleveIndexer)(nil)

// ──────────────────────────── 非导出函数 ────────────────────────────

// newChunkOpsStore 测试用组合存储（对齐 kbadmin factory CreateCollection 同构参数）。
// 默认 collection 即 chunks 库（kb_<x>_chunks 命名约定）：88e34c150 起
// BuildIndex 的 collection 切换改 Scoped（defer 恢复原名），共享 store 不再
// 把切走状态泄漏给后续 chunk 级操作——chunk 级操作读写的正是 store 初始化
// 时的默认 collection，与 kb_service 写/读/删三链统一 KBChunkCollectionName
// 的跨进程对称语义一致。
func newChunkOpsStore(t *testing.T) *vs.ChromaBleveStore {
	t.Helper()
	dir := t.TempDir()
	store, err := vs.NewChromaBleveStore(
		common.VectorStoreConfig{
			CollectionName: "kb_cetest_chunks", DistanceMetric: common.DistanceMetricCosine,
			StoreProvider: common.StoreTypeChroma, DatabaseName: "kb_cetest_chunks",
		},
		filepath.Join(dir, "chroma"), filepath.Join(dir, "bleve"),
		"content", vector_fields.NewDefaultChromaVectorField(),
		"sparse_vector", "metadata", "document_id",
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// fakeChunkEmbed 单批返回固定 4 维向量的嵌入替身（真实嵌入服务属外部
// LLM API 边界，规则 3.3 允许替身；EmbedDocuments/EmbedQuery 为 BaseEmbedding 契约）
type fakeChunkEmbed struct{}

func (f *fakeChunkEmbed) EmbedDocuments(_ context.Context, texts []string, _ ...embedding.EmbedOption) ([][]float64, error) {
	out := make([][]float64, len(texts))
	for i := range out {
		out[i] = []float64{0.1, 0.2, 0.3, 0.4}
	}
	return out, nil
}

func (f *fakeChunkEmbed) EmbedQuery(_ context.Context, _ string, _ ...embedding.EmbedOption) ([]float64, error) {
	return []float64{0.1, 0.2, 0.3, 0.4}, nil
}

func (f *fakeChunkEmbed) Dimension() int { return 4 }

func (f *fakeChunkEmbed) DimensionWithContext(_ context.Context) (int, error) { return 4, nil }

// seedChunkOps 向量库落一条基础 chunk
func seedChunkOps(t *testing.T, idx *ChromaBleveIndexer, id, text string) {
	t.Helper()
	ch := common.TextChunk{ID: id, Text: text, DocID: "doc1",
		Metadata: map[string]any{"kb_id": "kb1", "enabled": true}}
	ok, err := idx.BuildIndex(context.Background(), []common.TextChunk{ch},
		common.IndexConfig{IndexName: "kb_cetest_chunks", IndexType: "vector"}, &fakeChunkEmbed{})
	require.NoError(t, err)
	require.True(t, ok)
}

// ──────────────────────────── 测试 ────────────────────────────

// TestChunkEditor_哨兵错误语义 哨兵可被 errors.Is 识别且互不重叠
// （kbadmin chunkErrCode 映射依据）
func TestChunkEditor_哨兵错误语义(t *testing.T) {
	require.True(t, errors.Is(ErrChunkOpUnsupported, ErrChunkOpUnsupported))
	require.True(t, errors.Is(ErrChunkNotFound, ErrChunkNotFound))
	require.False(t, errors.Is(ErrChunkNotFound, ErrChunkOpUnsupported))
}

// TestGetDeleteChunk_真链 真实组合存储上 BuildIndex → GetChunk → DeleteChunk
func TestGetDeleteChunk_真链(t *testing.T) {
	idx := NewChromaBleveIndexer(newChunkOpsStore(t))
	ctx := context.Background()
	indexName := "kb_cetest_chunks"
	seedChunkOps(t, idx, "ck1", "原始正文")

	got, err := idx.GetChunk(ctx, indexName, "ck1")
	require.NoError(t, err)
	require.Equal(t, "原始正文", got.Text)
	require.Equal(t, "doc1", got.DocID, "document_id 应从 metadata 回填")
	require.Equal(t, "kb1", got.Metadata["kb_id"])

	del, err := idx.DeleteChunk(ctx, indexName, "ck1")
	require.NoError(t, err)
	require.True(t, del)
	_, err = idx.GetChunk(ctx, indexName, "ck1")
	require.ErrorIs(t, err, ErrChunkNotFound)
}

// TestGetChunk_缺席 ErrChunkNotFound 哨兵（台账残留降级路径判据）
func TestGetChunk_缺席(t *testing.T) {
	idx := NewChromaBleveIndexer(newChunkOpsStore(t))
	_, err := idx.GetChunk(context.Background(), "kb_test_chunks", "ghost")
	require.ErrorIs(t, err, ErrChunkNotFound)
}

// TestUpdateChunk_真链 编辑重嵌：正文替换、metadata 保留、DocID 保留
func TestUpdateChunk_真链(t *testing.T) {
	idx := NewChromaBleveIndexer(newChunkOpsStore(t))
	ctx := context.Background()
	indexName := "kb_cetest_chunks"
	seedChunkOps(t, idx, "ck2", "旧文")

	ok, err := idx.UpdateChunk(ctx, indexName, "ck2", "新正文", &fakeChunkEmbed{})
	require.NoError(t, err)
	require.True(t, ok)
	got, err := idx.GetChunk(ctx, indexName, "ck2")
	require.NoError(t, err)
	require.Equal(t, "新正文", got.Text)
	require.Equal(t, "doc1", got.DocID)
	require.Equal(t, "kb1", got.Metadata["kb_id"], "metadata 应保留")
}

// TestSetChunkEnabled_真链 启停：enabled 翻转、正文不变（原向量重插路径）
func TestSetChunkEnabled_真链(t *testing.T) {
	idx := NewChromaBleveIndexer(newChunkOpsStore(t))
	ctx := context.Background()
	indexName := "kb_cetest_chunks"
	seedChunkOps(t, idx, "ck3", "启停正文")

	ok, err := idx.SetChunkEnabled(ctx, indexName, "ck3", false, &fakeChunkEmbed{})
	require.NoError(t, err)
	require.True(t, ok)
	got, err := idx.GetChunk(ctx, indexName, "ck3")
	require.NoError(t, err)
	require.Equal(t, false, got.Metadata["enabled"])
	require.Equal(t, "启停正文", got.Text, "启停不改正文")
	require.Equal(t, "doc1", got.DocID)

	ok, err = idx.SetChunkEnabled(ctx, indexName, "ck3", true, &fakeChunkEmbed{})
	require.NoError(t, err)
	require.True(t, ok)
	got, _ = idx.GetChunk(ctx, indexName, "ck3")
	require.Equal(t, true, got.Metadata["enabled"])
}

// TestSetChunkEnabled_缺席 不存在 chunk 返回 ErrChunkNotFound
func TestSetChunkEnabled_缺席(t *testing.T) {
	idx := NewChromaBleveIndexer(newChunkOpsStore(t))
	_, err := idx.SetChunkEnabled(context.Background(), "kb_test_chunks", "ghost", false, &fakeChunkEmbed{})
	require.ErrorIs(t, err, ErrChunkNotFound)
}
