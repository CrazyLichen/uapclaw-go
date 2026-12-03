package kbadmin

// ChunkService 真链单测（30.6a）：真实 SQLite 台账 + 真实 ChromaBleve
// 组合存储（factory CreateCollection 默认 chroma provider）。
// embedding 为外部 LLM API 边界，经 chunkEmbedFactory 钩子注入固定向量
// 替身（规则 3.3 允许的边界替身；真实链路纪律禁替身指被测子系统本身）。

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	fembedding "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/embedding"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/indexer"
)

// ──────────────────────────── 非导出函数 ────────────────────────────

// fakeSvcEmbed 固定 4 维向量的嵌入替身
type fakeSvcEmbed struct{}

func (f *fakeSvcEmbed) EmbedDocuments(_ context.Context, texts []string, _ ...fembedding.EmbedOption) ([][]float64, error) {
	out := make([][]float64, len(texts))
	for i := range out {
		out[i] = []float64{0.1, 0.2, 0.3, 0.4}
	}
	return out, nil
}

func (f *fakeSvcEmbed) EmbedQuery(_ context.Context, _ string, _ ...fembedding.EmbedOption) ([]float64, error) {
	return []float64{0.1, 0.2, 0.3, 0.4}, nil
}

func (f *fakeSvcEmbed) Dimension() int { return 4 }

func (f *fakeSvcEmbed) DimensionWithContext(_ context.Context) (int, error) { return 4, nil }

// newChunkSvc 真链环境：SQLite 台账 + 真 ChromaBleve factory + 嵌入替身装配
func newChunkSvc(t *testing.T) (*ChunkService, *Store) {
	t.Helper()
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "kbadmin.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	factory := NewRetrievalKBFactory(dir)
	require.NoError(t, factory.CreateCollection(context.Background(), "kbc1", "{}")) // 默认 chroma provider
	orig := chunkEmbedFactory
	chunkEmbedFactory = func(KBConfig) (fembedding.BaseEmbedding, error) { return &fakeSvcEmbed{}, nil }
	t.Cleanup(func() { chunkEmbedFactory = orig })
	return NewChunkService(store, factory), store
}

// seedSvcChunk 台账 + 向量库各落一条（模拟解析产物；向量条目经 factory
// indexer BuildIndex，与解析链 embedStep 同款）
func seedSvcChunk(t *testing.T, svc *ChunkService, chunkID, text string) *KBChunkMeta {
	t.Helper()
	meta := &KBChunkMeta{ID: chunkID, DocID: "doc1", KBID: "kbc1",
		ChunkType: "text", Enabled: true, Revision: 1}
	require.NoError(t, svc.store.Chunk().CreateMeta(meta))
	idx, err := svc.kbFactory.CreateIndexer(context.Background(), "kbc1")
	require.NoError(t, err)
	ok, err := idx.BuildIndex(context.Background(),
		[]common.TextChunk{{ID: chunkID, Text: text, DocID: "doc1",
			Metadata: map[string]any{"kb_id": "kbc1", "enabled": true}}},
		common.IndexConfig{IndexName: "kb_kbc1_chunks", IndexType: "vector"},
		&fakeSvcEmbed{})
	require.NoError(t, err)
	require.True(t, ok)
	return meta
}

// ──────────────────────────── 测试 ────────────────────────────

// TestUpdateChunk_乐观锁冲突 台账 revision 与请求不符 → ErrRevisionConflict
func TestUpdateChunk_乐观锁冲突(t *testing.T) {
	svc, _ := newChunkSvc(t)
	seedSvcChunk(t, svc, "c1", "正文")
	_, err := svc.Update(context.Background(), "c1", "新文", 99, nil, "")
	require.ErrorIs(t, err, ErrRevisionConflict)
	// 冲突响应附最新 revision：台账未被污染
	meta, err := svc.Meta("c1")
	require.NoError(t, err)
	require.EqualValues(t, 1, meta.Revision)
}

// TestUpdateChunk_成功链 revision 匹配 → 旧文入 revision 表 → 向量库换文 →
// 台账 revision+1（spec §4 固定顺序）
func TestUpdateChunk_成功链(t *testing.T) {
	svc, _ := newChunkSvc(t)
	seedSvcChunk(t, svc, "c2", "旧正文")

	meta, err := svc.Update(context.Background(), "c2", "新正文", 1, nil, "")
	require.NoError(t, err)
	require.EqualValues(t, 2, meta.Revision)
	require.NotEmpty(t, meta.ContentHash)

	// ② 旧文入历史
	revs, err := svc.Revisions("c2", 0)
	require.NoError(t, err)
	require.Len(t, revs, 1)
	require.Contains(t, revs[0].ContentJSON, "旧正文")

	// ③ 向量库真换文（经 list 回查验证）
	items, _, err := svc.List(context.Background(), "kbc1", "doc1", 0, 10)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, "新正文", items[0].Text)
}

// TestRevertChunk_回滚链 取旧版走 update 链 → 新 revision 产生且历史不断链
func TestRevertChunk_回滚链(t *testing.T) {
	svc, _ := newChunkSvc(t)
	seedSvcChunk(t, svc, "c3", "原始正文")
	_, err := svc.Update(context.Background(), "c3", "编辑后正文", 1, nil, "")
	require.NoError(t, err)

	meta, err := svc.Revert(context.Background(), "c3", 1)
	require.NoError(t, err)
	require.EqualValues(t, 3, meta.Revision, "回滚等效一次编辑，revision 继续递增")

	items, _, err := svc.List(context.Background(), "kbc1", "doc1", 0, 10)
	require.NoError(t, err)
	require.Equal(t, "原始正文", items[0].Text, "正文回到旧文")

	revs, err := svc.Revisions("c3", 0)
	require.NoError(t, err)
	require.Len(t, revs, 2, "历史不断链：revert 也产生一条快照")
}

// TestSetChunkEnabled_启停 向量库 metadata + 台账 enabled 同步翻转（不重嵌）
func TestSetChunkEnabled_启停(t *testing.T) {
	svc, _ := newChunkSvc(t)
	seedSvcChunk(t, svc, "c4", "启停正文")

	meta, err := svc.SetEnabled(context.Background(), "c4", false)
	require.NoError(t, err)
	require.False(t, meta.Enabled)

	items, _, err := svc.List(context.Background(), "kbc1", "doc1", 0, 10)
	require.NoError(t, err)
	require.False(t, items[0].Enabled)
	require.Equal(t, "启停正文", items[0].Text, "启停不改正文")
}

// TestDeleteChunk_删除链 向量库先行 → DAO 删行 → revision 历史保留可查
func TestDeleteChunk_删除链(t *testing.T) {
	svc, store := newChunkSvc(t)
	seedSvcChunk(t, svc, "c5", "待删正文")
	_, err := svc.Update(context.Background(), "c5", "编辑过", 1, nil, "")
	require.NoError(t, err)

	require.NoError(t, svc.Delete(context.Background(), "c5"))
	// DAO 行已删
	_, err = store.Chunk().GetMeta("c5")
	require.ErrorIs(t, err, ErrChunkNotFound)
	// revision 历史保留
	revs, err := store.Chunk().ListRevisions("c5")
	require.NoError(t, err)
	require.Len(t, revs, 1)
}

// TestListChunks_正文回查与分页 台账多条分页 + 向量库缺席降级空文本
func TestListChunks_正文回查与分页(t *testing.T) {
	svc, _ := newChunkSvc(t)
	seedSvcChunk(t, svc, "c6", "正文六")
	seedSvcChunk(t, svc, "c7", "正文七")

	items, total, err := svc.List(context.Background(), "kbc1", "doc1", 0, 1)
	require.NoError(t, err)
	require.EqualValues(t, 2, total)
	require.Len(t, items, 1)

	// 台账残留（向量库缺席）降级空正文不阻塞
	require.NoError(t, svc.store.Chunk().CreateMeta(&KBChunkMeta{ID: "ghost",
		DocID: "doc1", KBID: "kbc1", Enabled: true, Revision: 1}))
	items, total, err = svc.List(context.Background(), "kbc1", "doc1", 0, 10)
	require.NoError(t, err)
	require.EqualValues(t, 3, total)
	require.NotEmpty(t, items[2].ID)
	_ = indexer.ErrChunkOpUnsupported // 哨兵引用保持编译期可见（分发层映射依据）
}

// TestListQuestions_直读台账 空串→空列表；JSON→列表
func TestListQuestions_直读台账(t *testing.T) {
	svc, _ := newChunkSvc(t)
	seedSvcChunk(t, svc, "c8", "带问题正文")
	qs, err := svc.ListQuestions("c8")
	require.NoError(t, err)
	require.Empty(t, qs)

	meta, _ := svc.Meta("c8")
	meta.QuestionsJSON = `["问题一","问题二"]`
	require.NoError(t, svc.store.Chunk().UpdateMeta(meta))
	qs, err = svc.ListQuestions("c8")
	require.NoError(t, err)
	require.Equal(t, []string{"问题一", "问题二"}, qs)
}

// TestChunkerPreview_无状态试切 多块返回、台账行数不变
func TestChunkerPreview_无状态试切(t *testing.T) {
	svc, _ := newChunkSvc(t)
	seedSvcChunk(t, svc, "c9", "占位")
	before, _, err := svc.List(context.Background(), "kbc1", "doc1", 0, 100)
	require.NoError(t, err)

	long := make([]byte, 0, 600)
	for len(long) < 600 {
		long = append(long, []byte("测试内容段落。")...)
	}
	chunks, diag, err := svc.Preview(context.Background(), PreviewRequest{Text: string(long),
		ChunkSize: 100, ChunkOverlap: 10})
	require.NoError(t, err)
	require.Greater(t, len(chunks), 1, "长文本应切出多块")
	require.NotEmpty(t, diag.SelectedTier, "31.5h：诊断应带胜出 tier")

	after, _, err := svc.List(context.Background(), "kbc1", "doc1", 0, 100)
	require.NoError(t, err)
	require.Len(t, after, len(before), "试切不落库")
}

// TestChunkerPreview_不支持类型 未知策略值回落 auto（31.5b：全策略放行，未知值归一 auto 不报错）
func TestChunkerPreview_不支持类型(t *testing.T) {
	svc, _ := newChunkSvc(t)
	out, _, err := svc.Preview(context.Background(), PreviewRequest{Text: "hello world", ChunkerType: "semantic"})
	require.NoError(t, err)
	require.NotEmpty(t, out)
}
