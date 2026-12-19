package kbadmin

// SearchService 真链单测（30.6b）：真实 SQLite 台账 + 真实 ChromaBleve，
// embedding 走 kbEmbedFactory 边界替身（④ 追认先例）。

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/uapclaw/uapclaw-go/internal/common/sourceloc"
	fembedding "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/embedding"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// newSearchSvc 真链环境：双库 fixture（kbs1 主库 + kbs2 聚合成员库）
func newSearchSvc(t *testing.T) (*SearchService, *Store) {
	t.Helper()
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "kbadmin.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	factory := NewRetrievalKBFactory(dir)
	// 31.5h：默认三层阈值（vector 0.2/keyword 0.3）会过滤 fake embedding 的
	// 低相似度命中——测试库显式置 0 关闭粗筛，聚焦检索编排断言本身
	const thresholdOffConfig = `{"retrieval":{"vector_threshold":0,"keyword_threshold":0}}`
	require.NoError(t, factory.CreateCollection(context.Background(), "kbs1", thresholdOffConfig))
	require.NoError(t, factory.CreateCollection(context.Background(), "kbs2", thresholdOffConfig))
	// kb_info 台账行（kbType 查归属类型）
	require.NoError(t, store.KB().Create(&KBInfo{ID: "kbs1", Name: "主库", Type: "document"}))
	require.NoError(t, store.KB().Create(&KBInfo{ID: "kbs2", Name: "成员库", Type: "document"}))
	orig := chunkEmbedFactory
	chunkEmbedFactory = func(KBConfig) (fembedding.BaseEmbedding, error) { return &fakeSvcEmbed{}, nil }
	kbOrig := kbEmbedFactory
	kbEmbedFactory = func(KBConfig) (fembedding.BaseEmbedding, error) { return &fakeSvcEmbed{}, nil }
	t.Cleanup(func() { chunkEmbedFactory = orig; kbEmbedFactory = kbOrig })
	return &SearchService{store: store, kbFactory: factory}, store
}

// seedSearchCorpus 灌语料：普通 chunk + 生成问题条目；可选停用台账行
func seedSearchCorpus(t *testing.T, svc *SearchService, kbID, chunkID, text string, enabled bool) {
	t.Helper()
	ctx := context.Background()
	idx, err := svc.kbFactory.CreateIndexer(ctx, kbID)
	require.NoError(t, err)
	chunks := []common.TextChunk{
		{ID: chunkID, Text: text, DocID: "d1",
			Metadata: map[string]any{"kb_id": kbID, "chunk_id": chunkID, "doc_id": "d1"}},
	}
	if chunkID == "gq1" {
		chunks[0] = common.TextChunk{ID: "gq1", Text: text, DocID: "d1",
			Metadata: map[string]any{"kb_id": kbID, "kind": "generated_question", "chunk_id": "sc1"}}
	}
	ok, err := idx.BuildIndex(ctx, chunks,
		common.IndexConfig{IndexName: "kb_" + kbID + "_chunks", IndexType: "vector"}, &fakeSvcEmbed{})
	require.NoError(t, err)
	require.True(t, ok)
	if !enabled {
		// GORM default:true 标签下 Create 会忽略 bool 零值（13.27 已知坑），
		// 先建后改确保落 false
		require.NoError(t, svc.store.Chunk().CreateMeta(&KBChunkMeta{
			ID: chunkID, DocID: "d1", KBID: kbID, Enabled: true, Revision: 1}))
		require.NoError(t, svc.store.Chunk().UpdateMeta(&KBChunkMeta{
			ID: chunkID, DocID: "d1", KBID: kbID, Enabled: false, Revision: 1}))
	}
}

// TestSearchTest_单库检索 真链命中 + mode 级徽标 vector
func TestSearchTest_单库检索(t *testing.T) {
	svc, _ := newSearchSvc(t)
	seedSearchCorpus(t, svc, "kbs1", "sc1", "退款政策说明", true)
	hits, err := collectRetrieve(t, svc, SearchTestRequest{KBID: "kbs1", Query: "退款", TopK: 3})
	require.NoError(t, err)
	require.NotEmpty(t, hits)
	require.Equal(t, "hybrid", hits[0].Source)
	require.True(t, hits[0].Enabled)
	require.Equal(t, "sc1", hits[0].ChunkID)
}

// TestSearchTest_生成问题徽标 gq 命中换回正文（2026-12-10）：命中行为
// gq_hit=true + questions 列表，chunk 指原文块；与正文命中同 chunk 合并
func TestSearchTest_生成问题徽标(t *testing.T) {
	svc, _ := newSearchSvc(t)
	seedSearchCorpus(t, svc, "kbs1", "sc1", "退款政策说明", true)
	seedSearchCorpus(t, svc, "kbs1", "gq1", "怎么申请退款", true)
	hits, err := collectRetrieve(t, svc, SearchTestRequest{KBID: "kbs1", Query: "退款", TopK: 5})
	require.NoError(t, err)
	var gqHit *SearchHit
	for i := range hits {
		if hits[i].GQHit {
			gqHit = &hits[i]
		}
	}
	require.NotNil(t, gqHit, "应含问题增强标记命中")
	require.Equal(t, "sc1", gqHit.ChunkID, "gq 命中换回原文块")
	require.NotEmpty(t, gqHit.Questions, "命中问题列表透传")
	for i := range hits {
		require.NotEqual(t, "generated_question", hits[i].Source, "gq 独立徽标退役")
	}
}

// TestSearchTest_生成问题关闭 请求显式关 → 无 gq 命中
func TestSearchTest_生成问题关闭(t *testing.T) {
	svc, _ := newSearchSvc(t)
	seedSearchCorpus(t, svc, "kbs1", "sc1", "退款政策说明", true)
	seedSearchCorpus(t, svc, "kbs1", "gq1", "怎么申请退款", true)
	false_ := false
	hits, err := collectRetrieve(t, svc, SearchTestRequest{
		KBID: "kbs1", Query: "退款", TopK: 5, UseGeneratedQuestions: &false_})
	require.NoError(t, err)
	for i := range hits {
		require.NotEqual(t, "generated_question", hits[i].Source)
	}
}

// TestSearchTest_停用过滤 enabled=false chunk 不出现
func TestSearchTest_停用过滤(t *testing.T) {
	svc, _ := newSearchSvc(t)
	seedSearchCorpus(t, svc, "kbs1", "sc1", "退款政策说明", false)
	hits, err := collectRetrieve(t, svc, SearchTestRequest{KBID: "kbs1", Query: "退款", TopK: 5})
	require.NoError(t, err)
	require.Empty(t, hits)
}

// TestSearchTest_kbIds聚合 双库同文 → 去重合并、KbIDs 并集、分数取大
func TestSearchTest_kbIds聚合(t *testing.T) {
	svc, _ := newSearchSvc(t)
	seedSearchCorpus(t, svc, "kbs1", "sc1", "跨库共享文本块", true)
	seedSearchCorpus(t, svc, "kbs2", "sc1", "跨库共享文本块", true)
	hits, err := collectRetrieve(t, svc, SearchTestRequest{
		KBID: "kbs1", KBIDs: []string{"kbs1", "kbs2"}, Query: "跨库共享", TopK: 5})
	require.NoError(t, err)
	require.Len(t, hits, 1, "同文应去重合并")
	require.ElementsMatch(t, []string{"kbs1", "kbs2"}, hits[0].KBIDs)
}

// TestSearchTest_软失败 kb_ids 含未建库 id → 不报错
func TestSearchTest_软失败(t *testing.T) {
	svc, _ := newSearchSvc(t)
	seedSearchCorpus(t, svc, "kbs1", "sc1", "退款政策说明", true)
	hits, err := collectRetrieve(t, svc, SearchTestRequest{
		KBID: "kbs1", KBIDs: []string{"kbs1", "kbs_ghost"}, Query: "退款", TopK: 5})
	require.NoError(t, err)
	require.NotEmpty(t, hits)
}

// TestSearchTest_KB不存在 主库未登记 → 错误
func TestSearchTest_KB不存在(t *testing.T) {
	svc, _ := newSearchSvc(t)
	_, err := collectRetrieve(t, svc, SearchTestRequest{KBID: "nope", Query: "x", TopK: 3})
	require.ErrorIs(t, err, ErrKBNotFound)
}

// TestMergeImageEvidence 同图去重与证据继承（31.5l 批 B，WeKnora
// InheritImageEvidence 对齐）。
func TestMergeImageEvidence(t *testing.T) {
	hits := []SearchHit{
		{Metadata: map[string]any{"source_type": "image_vector", "image_path": "/a/img.png"}},
		{Text: "描述", Metadata: map[string]any{"source_type": "image_caption", "image_path": "/a/img.png"}},
		{Text: "普通命中"},
		{Text: "另一图描述", Metadata: map[string]any{"source_type": "image_caption", "image_path": "/b/img.png"}},
	}
	got := mergeImageEvidence(hits)
	if len(got) != 3 {
		t.Fatalf("去重后应 3 条，实际 %d", len(got))
	}
	if got[0].Metadata["source_type"] != "image_caption" || got[0].Metadata["kb_image_evidence"] != true {
		t.Fatalf("同图冲突应保留文本命中并继承证据: %+v", got[0])
	}
	if got[1].Text != "普通命中" {
		t.Fatalf("普通命中不应被吸收: %+v", got[1])
	}
}

// TestAttachImageHostParents 宿主精确关联（31.5n：WeKnora payload.ChunkID
// 对齐——caption 按页号匹配宿主正文 chunk，kb_host_chunk_id 写 metadata）。
func TestAttachImageHostParents(t *testing.T) {
	chunks := []common.TextChunk{
		{ID: "host1", Metadata: map[string]any{},
			SourceLocators: []sourceloc.SourceLocator{{Type: sourceloc.LocatorTypeText, PageNo: 3}}},
		{ID: "cap1", Metadata: map[string]any{"source_type": "image_caption", "page_no": 3, "image_path": "/x/y.png"}},
		{ID: "cap2", Metadata: map[string]any{"source_type": "image_caption", "page_no": 9, "image_path": "/x/z.png"}},
	}
	attachImageHostParents(chunks)
	if chunks[1].Metadata["kb_host_chunk_id"] != "host1" {
		t.Fatalf("cap1 应挂 host1: %v", chunks[1].Metadata)
	}
	if _, ok := chunks[2].Metadata["kb_host_chunk_id"]; ok {
		t.Fatal("cap2 无宿主（第 9 页无正文 chunk）不应挂")
	}
}

// collectRetrieve 流式测试助手：StreamTest 收集事件，按相位返回等价断言数据
// （原同步 Test 拆分为 retrieve + 流式编排，此处仅消费 hits/error；答案路径
// 见 search_answer_prompts_test 的 collectStreamAnswer）
func collectRetrieve(t *testing.T, svc *SearchService, req SearchTestRequest) ([]SearchHit, error) {
	t.Helper()
	var hits []SearchHit
	err := svc.StreamTest(context.Background(), req, "test-sid", func(ev SearchEvent) {
		if ev.Phase == "hits" {
			hits = ev.Hits
		}
	})
	return hits, err
}

// TestSearchHit_DocTitle透传 答案面 <title>/<description> 节点数据源
// （DocTitle 空回退 FileName 由 buildDocumentHeader 处理；本层透传 doc 行字段）
func TestSearchHit_DocTitle透传(t *testing.T) {
	svc, store := newSearchSvc(t)
	seedSearchCorpus(t, svc, "kbs1", "sc1", "退款政策说明", true)
	require.NoError(t, store.Doc().Create(&KBDoc{ID: "d1", KBID: "kbs1",
		FileName: "esa9100.pdf", Title: "ESA9100设备手册", Summary: "设备规程摘要",
		CreatedAt: 1, UpdatedAt: 1}))
	hits, err := collectRetrieve(t, svc, SearchTestRequest{KBID: "kbs1", Query: "退款", TopK: 3})
	require.NoError(t, err)
	require.NotEmpty(t, hits)
	require.Equal(t, "ESA9100设备手册", hits[0].DocTitle)
	require.Equal(t, "设备规程摘要", hits[0].Summary)
	require.Equal(t, "esa9100.pdf", hits[0].FileName)
}
