package knowledgebase

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/query"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/vector_store"
)

// newEntityTestStore 构造测试用 sqlite 向量存储（dbPath 指定，禁用真实 /tmp
// ——共享大目录扫描会拖死套件）。多 collection 场景共用同一 db 文件
// （与工厂装配一致：kbvector.db 单文件多表前缀）。
func newEntityTestStore(t *testing.T, dbPath, collection string) *vector_store.SQLiteVectorStore {
	t.Helper()
	vs, err := vector_store.NewSQLiteVectorStore(common.VectorStoreConfig{
		CollectionName: collection,
		StoreProvider:  common.StoreTypeSqlite,
	}, dbPath,
		"content", "vector", "sparse_vector", "metadata", "document_id")
	require.NoError(t, err)
	return vs
}

// seedEntityRow 直插一条实体行（带 entity_kind metadata）。
func seedEntityRow(t *testing.T, vs *vector_store.SQLiteVectorStore, id string) {
	t.Helper()
	require.NoError(t, vs.Add(context.Background(), []map[string]any{{
		"id":        id,
		"content":   id,
		"metadata":  map[string]any{"entity_kind": "concept", "name": id},
		"embedding": []float64{0.1},
	}}))
}

// TestGraphKB_UpsertEntities_独立collection 实体行走独立 entity collection，
// 不再污染 triple/chunk collection（2026-12-07 beam search 候选炸链修复）。
func TestGraphKB_UpsertEntities_独立collection(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "kbvector.db")
	main := newEntityTestStore(t, dbPath, "kb_test_kb")
	entity := newEntityTestStore(t, dbPath, EntityCollectionName("test_kb"))
	kb := &GraphKnowledgeBase{BaseKnowledgeBase: &BaseKnowledgeBase{
		config:      common.KnowledgeBaseConfig{KBID: "test_kb"},
		vectorStore: main,
		embedModel:  &fakeEmbed{},
	}}
	kb.entityStore = entity
	kb.SetEntityStore(entity) // 幂等注入路径

	require.NoError(t, kb.UpsertEntities(context.Background(), "concept", "alpha"))
	// 空参短路
	require.NoError(t, kb.UpsertEntities(context.Background(), "", ""))

	// 实体行落在 entity collection
	ids, err := entity.IDsByMetadataKey(context.Background(), "entity_kind")
	require.NoError(t, err)
	assert.Equal(t, []string{"entity:concept:alpha"}, ids)

	// 主 collection（历史混写位置）无实体行
	ids, err = main.IDsByMetadataKey(context.Background(), "entity_kind")
	require.NoError(t, err)
	assert.Empty(t, ids)
}

// fakeEntityStore 内存实体池桩（SearchEntities 测试用——sqlite vec0 扩展按
// CWD 相对路径加载，跨包测试目录下不可用，向量 Search 路径以桩验证）。
type fakeEntityStore struct {
	rows map[string]map[string]any // id → metadata
}

func (f *fakeEntityStore) CheckVectorField() error { return nil }
func (f *fakeEntityStore) Add(_ context.Context, data []map[string]any, _ ...vector_store.StoreOption) error {
	if f.rows == nil {
		f.rows = map[string]map[string]any{}
	}
	for _, node := range data {
		id, _ := node["id"].(string)
		meta, _ := node["metadata"].(map[string]any)
		f.rows[id] = meta
	}
	return nil
}
func (f *fakeEntityStore) Search(_ context.Context, _ []float64, topK int,
	filters query.QueryExpr, _ ...vector_store.StoreOption) ([]common.SearchResult, error) {
	var kind string
	if filters != nil {
		if expr, ok := filters.(*query.ComparisonExpr); ok && expr.Field == "entity_kind" {
			kind, _ = expr.Value.(string)
		}
	}
	out := []common.SearchResult{}
	for id, meta := range f.rows {
		if kind != "" && meta["entity_kind"] != kind {
			continue
		}
		out = append(out, common.SearchResult{ID: id, Metadata: meta})
		if len(out) >= topK {
			break
		}
	}
	return out, nil
}
func (f *fakeEntityStore) SparseSearch(context.Context, string, int, query.QueryExpr, ...vector_store.StoreOption) ([]common.SearchResult, error) {
	return nil, nil
}
func (f *fakeEntityStore) HybridSearch(context.Context, string, []float64, int, float64, query.QueryExpr, ...vector_store.StoreOption) ([]common.SearchResult, error) {
	return nil, nil
}
func (f *fakeEntityStore) Delete(context.Context, []string, query.QueryExpr) (bool, error) {
	return false, nil
}
func (f *fakeEntityStore) TableExists(context.Context, string) (bool, error) { return false, nil }
func (f *fakeEntityStore) DeleteTable(context.Context, string) error         { return nil }
func (f *fakeEntityStore) Close() error                                      { return nil }

// TestGraphKB_SearchEntities_独立collection 实体池查询走 entity store；
// kind 空 = 不过滤（独立 collection 内全是实体行，无需 exists hack）。
func TestGraphKB_SearchEntities_独立collection(t *testing.T) {
	entity := &fakeEntityStore{}
	kb := &GraphKnowledgeBase{BaseKnowledgeBase: &BaseKnowledgeBase{
		config:     common.KnowledgeBaseConfig{KBID: "test_kb"},
		embedModel: &fakeEmbed{},
	}}
	kb.entityStore = entity
	require.NoError(t, entity.Add(context.Background(), []map[string]any{
		{"id": "entity:concept:alpha", "metadata": map[string]any{"entity_kind": "concept"}},
		{"id": "entity:person:bob", "metadata": map[string]any{"entity_kind": "person"}},
	}))

	res, err := kb.SearchEntities(context.Background(), "alpha", 10, "")
	require.NoError(t, err)
	assert.Len(t, res, 2)
	res, err = kb.SearchEntities(context.Background(), "alpha", 10, "person")
	require.NoError(t, err)
	assert.Len(t, res, 1)
	assert.Equal(t, "entity:person:bob", res[0].ID)
}

// TestGraphKB_UpsertEntities_未装配entityStore 实体池读写显式报错
// （milvus 等未装配 provider），不再静默写共享 store。
func TestGraphKB_UpsertEntities_未装配entityStore(t *testing.T) {
	kb := &GraphKnowledgeBase{BaseKnowledgeBase: &BaseKnowledgeBase{
		config:     common.KnowledgeBaseConfig{KBID: "test_kb"},
		embedModel: &fakeEmbed{},
	}}
	err := kb.UpsertEntities(context.Background(), "concept", "alpha")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "entity_store")
	_, err = kb.SearchEntities(context.Background(), "alpha", 10, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "entity_store")
}

// TestGraphKB_PurgeLegacyEntityRows 历史混写实体行清理：triple collection 中的
// 实体行被清掉、三元组行保留（首写/检索触发一次性 purge）。
func TestGraphKB_PurgeLegacyEntityRows(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "kbvector.db")
	main := newEntityTestStore(t, dbPath, "kb_test_kb")
	triple := newEntityTestStore(t, dbPath, "kb_test_kb_triples")
	kb := &GraphKnowledgeBase{BaseKnowledgeBase: &BaseKnowledgeBase{
		config:      common.KnowledgeBaseConfig{KBID: "test_kb"},
		vectorStore: main,
		embedModel:  &fakeEmbed{},
	}}
	// 历史混行：triple collection 内实体行 + 三元组行并存
	seedEntityRow(t, triple, "entity:concept:legacy")
	require.NoError(t, triple.Add(context.Background(), []map[string]any{{
		"id":       "triple_1",
		"content":  "A rel B",
		"metadata": map[string]any{"triple": `["A","rel","B"]`, "chunk_id": "c1"},
	}}))
	// 正文 collection 历史实体行（绑定漂移期写入）
	seedEntityRow(t, main, "entity:concept:drifted")

	kb.purgeLegacyEntityRows(context.Background())

	ids, err := triple.IDsByMetadataKey(context.Background(), "entity_kind")
	require.NoError(t, err)
	assert.Empty(t, ids, "triple collection 实体行应被清理")
	ids, err = main.IDsByMetadataKey(context.Background(), "entity_kind")
	require.NoError(t, err)
	assert.Empty(t, ids, "chunk collection 实体行应被清理")

	// 三元组行保留（meta ["triple"] 不含 entity_kind 键）
	rows, err := triple.IDsByMetadataKey(context.Background(), "triple")
	require.NoError(t, err)
	assert.Equal(t, []string{"triple_1"}, rows)
}
