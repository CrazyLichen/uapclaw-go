package kbadmin

// archive_test.go ArchiveCaseDoc/ArchiveCaseQuestions 单测（31.5x/31.5y）：
// 真实 SQLite 台账 + fake embedding——kb_doc 行补建/台账 chunk 行（父子）/
// 幂等重归档/切分 ID 分类返回/检索问题两步落库（QuestionsJSON + gq 向量行）。
import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	fembedding "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/embedding"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
)

// newArchiveDomainCfg 指定 config_json 的测试域构造（统一问题生成用例消费）。
func newArchiveDomainCfg(t *testing.T, cfg string) (*Domain, *Store) {
	t.Helper()
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "kbadmin.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	factory := NewRetrievalKBFactory(filepath.Join(dir, "collections"))
	require.NoError(t, factory.CreateCollection(context.Background(), "hist1", cfg))
	require.NoError(t, store.KB().Create(&KBInfo{ID: "hist1", Name: "历史库", Type: "document", ConfigJSON: cfg}))
	svc, err := NewKBService(store, factory)
	require.NoError(t, err)
	origChunk, origKB := chunkEmbedFactory, kbEmbedFactory
	chunkEmbedFactory = func(KBConfig) (fembedding.BaseEmbedding, error) { return &fakeSvcEmbed{}, nil }
	kbEmbedFactory = func(KBConfig) (fembedding.BaseEmbedding, error) { return &fakeSvcEmbed{}, nil }
	t.Cleanup(func() { chunkEmbedFactory, kbEmbedFactory = origChunk, origKB })
	search := &SearchService{store: store, kbFactory: factory}
	return &Domain{KB: svc, Search: search}, store
}

// newFullArchiveDomain 构造测试域（graph 类型系统库形态：父子切分 config）。
func newFullArchiveDomain(t *testing.T) (*Domain, *Store) {
	t.Helper()
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "kbadmin.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	factory := NewRetrievalKBFactory(filepath.Join(dir, "collections"))
	const cfg = `{"chunker":{"type":"text","chunk_size":512,"chunk_overlap":50,"enable_parent_child":true,"parent_chunk_size":4096}}`
	require.NoError(t, factory.CreateCollection(context.Background(), "hist1", cfg))
	require.NoError(t, store.KB().Create(&KBInfo{ID: "hist1", Name: "历史库", Type: "graph", ConfigJSON: cfg}))
	svc, err := NewKBService(store, factory)
	require.NoError(t, err)
	origChunk, origKB := chunkEmbedFactory, kbEmbedFactory
	chunkEmbedFactory = func(KBConfig) (fembedding.BaseEmbedding, error) { return &fakeSvcEmbed{}, nil }
	kbEmbedFactory = func(KBConfig) (fembedding.BaseEmbedding, error) { return &fakeSvcEmbed{}, nil }
	t.Cleanup(func() { chunkEmbedFactory, kbEmbedFactory = origChunk, origKB })
	search := &SearchService{store: store, kbFactory: factory}
	return &Domain{KB: svc, Search: search}, store
}

// TestArchiveCaseDoc_全链 kb_doc 行补建 + chunk 台账行（父子）+ 向量写入 +
// 切分 ID 分类返回 + 附加文档 + 幂等重归档。
func TestArchiveCaseDoc_全链(t *testing.T) {
	d, store := newFullArchiveDomain(t)
	longText := strings.Repeat("工单正文段落，用于超过 512 字符触发父子切分。", 40) // ~1900 字符
	doc := reranker.Document{ID: "case_001", Text: longText, Metadata: map[string]any{
		"title": "推送收不到工单", "problem_id": "T-123", "hit_count": 1,
	}}
	parents, children, aerr := d.ArchiveCaseDoc(context.Background(), "hist1", "case_001", doc, nil)
	require.NoError(t, aerr)
	require.Len(t, parents, 1, "1900 字符 < 4096——一单一父块")
	require.Greater(t, len(children), 1, "子块应多个（512 窗口）")

	// kb_doc 行补建（FileName=title）
	drow, err := store.Doc().Get("case_001")
	require.NoError(t, err)
	assert.Equal(t, "推送收不到工单", drow.FileName)
	assert.Equal(t, "completed", drow.ParseStatus)

	// 附加文档（31.5y 图片 caption 形态）一并入库
	extra := reranker.Document{ID: "case_001-img1", Text: "截图.png：推送收不到", Metadata: map[string]any{
		"source_type": "image_caption", "image_path": "/tmp/x/截图.png", "title": "截图.png",
	}}
	_, _, aerr = d.ArchiveCaseDoc(context.Background(), "hist1", "case_001", doc, []reranker.Document{extra})
	require.NoError(t, aerr)
	// 附加文档 chunk 行归属案例 doc（docIDOf 空 → job.DocID 兜底）：
	// case_001 行集中承载案例+图片，image_path 落 metadata_json
	caseMetas := metasOf(t, store, "case_001")
	imgRows := 0
	for _, m := range caseMetas {
		if strings.Contains(m.MetadataJSON, "image_path") {
			imgRows++
		}
	}
	require.Equal(t, 1, imgRows, "图片 caption 单块保护（归属案例 doc）")

	// 幂等重归档：chunk 行数不翻倍，kb_doc 行不重建
	before := len(metasOf(t, store, "case_001"))
	_, _, aerr = d.ArchiveCaseDoc(context.Background(), "hist1", "case_001", doc, []reranker.Document{extra})
	require.NoError(t, aerr)
	after := len(metasOf(t, store, "case_001"))
	assert.Equal(t, before, after, "重归档幂等——台账行不翻倍")
	drow2, err := store.Doc().Get("case_001")
	require.NoError(t, err)
	assert.Equal(t, drow.CreatedAt, drow2.CreatedAt, "kb_doc 行不重建")
}

// TestArchiveCaseDoc_统一问题生成 归档链增强问题生成（2026-12-10 统一流程）：
// 库级 enhance 开 → 单次调用产出问题落锚点子块 QuestionsJSON；enhance 关 /
// LLM 未装配 → 软跳过不阻断归档。
func TestArchiveCaseDoc_统一问题生成(t *testing.T) {
	origLLM, origInvoke := enhanceLLMHook, invokeTextHook
	t.Cleanup(func() { enhanceLLMHook, invokeTextHook = origLLM, origInvoke })
	enhanceLLMHook = func(string) (*llm.Model, string) { return &llm.Model{}, "test" }
	invokeTextHook = func(ctx context.Context, client *llm.Model, prompt string) (string, error) {
		return "推送收不到如何排查？\n证书过期怎么处理？", nil
	}

	// ①enhance 开：问题落锚点子块台账行
	d, store := newArchiveDomainCfg(t, `{"chunker":{"type":"text","chunk_size":512,"chunk_overlap":50,
		"enable_parent_child":true,"parent_chunk_size":4096},"enhance":{"enabled":true,"question_count":3}}`)
	doc := reranker.Document{ID: "case_gq1", Text: strings.Repeat("案例正文，触发切分。", 200),
		Metadata: map[string]any{"title": "证书工单"}}
	parents, childs, aerr := d.ArchiveCaseDoc(context.Background(), "hist1", "case_gq1", doc, nil)
	require.NoError(t, aerr)
	require.NotEmpty(t, childs, "父子切分应有子块")
	anchorID := childs[0] // 锚定首子块（拍板语义）
	meta, err := store.Chunk().GetMeta(anchorID)
	require.NoError(t, err)
	assert.Contains(t, meta.QuestionsJSON, "推送收不到如何排查")
	assert.Contains(t, meta.QuestionsJSON, "证书过期怎么处理")
	_ = parents

	// ②enhance 关：软跳过，归档照常
	d2, store2 := newArchiveDomainCfg(t, `{"chunker":{"type":"text","chunk_size":512,"chunk_overlap":50,
		"enable_parent_child":true,"parent_chunk_size":4096}}`)
	doc2 := reranker.Document{ID: "case_gq2", Text: strings.Repeat("案例正文，触发切分。", 200),
		Metadata: map[string]any{"title": "限流工单"}}
	_, childs2, aerr2 := d2.ArchiveCaseDoc(context.Background(), "hist1", "case_gq2", doc2, nil)
	require.NoError(t, aerr2)
	m2, err := store2.Chunk().GetMeta(childs2[0])
	require.NoError(t, err)
	assert.Empty(t, m2.QuestionsJSON, "enhance 关 → 不生成问题")

	// ③LLM 未装配：软跳过
	enhanceLLMHook = func(string) (*llm.Model, string) { return nil, "" }
	d3, store3 := newArchiveDomainCfg(t, `{"chunker":{"type":"text","chunk_size":512,"chunk_overlap":50,
		"enable_parent_child":true,"parent_chunk_size":4096},"enhance":{"enabled":true,"question_count":3}}`)
	doc3 := reranker.Document{ID: "case_gq3", Text: strings.Repeat("案例正文，触发切分。", 200),
		Metadata: map[string]any{"title": "降级工单"}}
	_, childs3, aerr3 := d3.ArchiveCaseDoc(context.Background(), "hist1", "case_gq3", doc3, nil)
	require.NoError(t, aerr3)
	m3, err := store3.Chunk().GetMeta(childs3[0])
	require.NoError(t, err)
	assert.Empty(t, m3.QuestionsJSON, "LLM 未装配 → 软跳过不生成")
}

// metasOf 台账行数辅助
func metasOf(t *testing.T, store *Store, docID string) []KBChunkMeta {
	t.Helper()
	metas, err := store.Chunk().ListByDoc(docID)
	require.NoError(t, err)
	return metas
}
