package kbadmin

// archive_test.go ArchiveCaseDoc 同步归档单测（31.5x）：真实 SQLite 台账 +
// fake embedding——kb_doc 行补建/台账 chunk 行/父子切分继承/幂等重归档。
import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	fembedding "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/embedding"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
)

// archiveCaseDocVia 域需要 store/kbFactory——ArchiveCaseDoc 实现取自
// d.Search/d.KB 内部；为直接构造域，此助手挂真实字段装配。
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

// TestArchiveCaseDoc_全链 kb_doc 行补建 + chunk 台账行（父子）+ 向量写入 + 幂等重归档。
func TestArchiveCaseDoc_全链(t *testing.T) {
	d, store := newFullArchiveDomain(t)
	longText := strings.Repeat("工单正文段落，用于超过 512 字符触发父子切分。", 40) // ~1900 字符
	doc := reranker.Document{ID: "case_001", Text: longText, Metadata: map[string]any{
		"title": "推送收不到工单", "problem_id": "T-123", "hit_count": 1,
	}}
	require.NoError(t, d.ArchiveCaseDoc(context.Background(), "hist1", "case_001", doc))

	// kb_doc 行补建（FileName=title）
	drow, err := store.Doc().Get("case_001")
	require.NoError(t, err)
	assert.Equal(t, "推送收不到工单", drow.FileName)
	assert.Equal(t, "completed", drow.ParseStatus)

	// 台账 chunk 行：父子形态（parent_text + text 子块）
	metas, err := store.Chunk().ListByDoc("case_001")
	require.NoError(t, err)
	require.NotEmpty(t, metas)
	parents, children := 0, 0
	for _, m := range metas {
		switch m.ChunkType {
		case "parent_text":
			parents++
		case "text":
			children++
		}
	}
	require.Equal(t, 1, parents, "1900 字符 < 4096——一单一父块")
	require.Greater(t, children, 1, "子块应多个（512 窗口）")

	// 幂等重归档：chunk 行数不翻倍，kb_doc 行不重建
	require.NoError(t, d.ArchiveCaseDoc(context.Background(), "hist1", "case_001", doc))
	metas2, err := store.Chunk().ListByDoc("case_001")
	require.NoError(t, err)
	assert.Len(t, metas2, len(metas), "重归档幂等——台账行不翻倍")
	drow2, err := store.Doc().Get("case_001")
	require.NoError(t, err)
	assert.Equal(t, drow.CreatedAt, drow2.CreatedAt, "kb_doc 行不重建")
}

// TestArchiveCaseDoc_元数据入台账自由键 案例元数据 title/hit_count 经
// marshalChunkMetaJSON 落 metadata_json（enrich 回灌数据源）。
func TestArchiveCaseDoc_元数据入台账自由键(t *testing.T) {
	d, store := newFullArchiveDomain(t)
	doc := reranker.Document{ID: "case_002", Text: "表象：推送收不到\n方案：更换证书", Metadata: map[string]any{
		"title": "证书工单", "root_cause_brief": "证书过期", "hit_count": 3,
	}}
	require.NoError(t, d.ArchiveCaseDoc(context.Background(), "hist1", "case_002", doc))
	metas, err := store.Chunk().ListByDoc("case_002")
	require.NoError(t, err)
	require.NotEmpty(t, metas)
	assert.Contains(t, metas[0].MetadataJSON, "证书过期")
	assert.Contains(t, metas[0].MetadataJSON, "hit_count")
}
