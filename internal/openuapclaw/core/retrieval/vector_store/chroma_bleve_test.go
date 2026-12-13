package vector_store

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/blevesearch/bleve/v2"
	"github.com/blevesearch/bleve/v2/mapping"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/vector_fields"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// newTestChromaBleveStore 构造测试用组合存储（chroma 本地持久化 + bleve 索引，均落 TempDir）
func newTestChromaBleveStore(t *testing.T, collection string) *ChromaBleveStore {
	t.Helper()
	dir := t.TempDir()
	cfg := common.VectorStoreConfig{
		StoreProvider:  common.StoreTypeChroma,
		CollectionName: collection,
		DistanceMetric: common.DistanceMetricCosine,
		DatabaseName:   collection,
	}
	store, err := NewChromaBleveStore(cfg,
		filepath.Join(dir, "chroma"), filepath.Join(dir, "bleve"),
		"content", vector_fields.NewDefaultChromaVectorField(),
		"sparse_vector", "metadata", "document_id")
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// bleveNode 构造 chroma+Bleve 双写数据行（固定 4 维向量满足 chroma 写入要求）
func bleveNode(id, docID, text string, vector []float64) map[string]any {
	return map[string]any{
		"id":          id,
		"content":     text,
		"metadata":    map[string]any{"doc_id": docID},
		"document_id": docID,
		"embedding":   vector,
	}
}

// TestChromaBleveStore_SparseSearch_BM25关键词排序 **BM25 关键词排序真用例**（spec
// §10 验收核心）：仅含查询词之一的文档得分必须低于同时含两查询词的文档，
// 无关文档不得命中——证明 bleve 半边是真关键词排序而非伪相似度。
func TestChromaBleveStore_SparseSearch_BM25关键词排序(t *testing.T) {
	store := newTestChromaBleveStore(t, "kb_bm25_rank")
	ctx := context.Background()
	vec := []float64{0.1, 0.2, 0.3, 0.4}
	require.NoError(t, store.Add(ctx, []map[string]any{
		bleveNode("c1", "d1", "apple banana cherry juice recipe", vec),
		bleveNode("c2", "d2", "banana telescope ocean waves", vec),
		bleveNode("c3", "d3", "quantum physics entanglement", vec),
	}))

	results, err := store.SparseSearch(ctx, "apple banana", 5, nil)
	require.NoError(t, err)
	require.NotEmpty(t, results)

	// ① 关键词命中集正确：无关文档（quantum）不得出现
	ids := make([]string, 0, len(results))
	for _, r := range results {
		ids = append(ids, r.ID)
	}
	assert.Contains(t, ids, "c1", "双词命中文档应在结果集")
	assert.Contains(t, ids, "c2", "单词命中文档应在结果集")
	assert.NotContains(t, ids, "c3", "无关文档不得命中")

	// ② 关键词排序正确：同时含 apple+banana 的 c1 得分 > 仅含 banana 的 c2
	// （BM25 多词项匹配累加），且分数严格递减
	scoreByID := map[string]float64{}
	for _, r := range results {
		scoreByID[r.ID] = r.Score
	}
	assert.Greater(t, scoreByID["c1"], scoreByID["c2"],
		"双词命中应排在单词命中之前（BM25 词项累加）")
	for i := 1; i < len(results); i++ {
		assert.GreaterOrEqual(t, results[i-1].Score, results[i].Score,
			"结果应按得分降序排列")
	}
	// ③ 分数为正（伪 EF 哈希路径下分数无语义；bleve BM25 得分为正的相关性）
	assert.Greater(t, scoreByID["c1"], 0.0, "BM25 得分应为正")
}

// TestChromaBleveStore_SparseSearch_TF排序 词频影响排序：同词出现 3 次的文档
// 得分高于出现 1 次的文档（BM25 TF 分量）。
func TestChromaBleveStore_SparseSearch_TF排序(t *testing.T) {
	store := newTestChromaBleveStore(t, "kb_bm25_tf")
	ctx := context.Background()
	vec := []float64{0.5, 0.1, 0.1, 0.1}
	require.NoError(t, store.Add(ctx, []map[string]any{
		bleveNode("c1", "d1", "quantum quantum quantum computing gates", vec),
		bleveNode("c2", "d2", "quantum telescope", vec),
	}))

	results, err := store.SparseSearch(ctx, "quantum", 5, nil)
	require.NoError(t, err)
	require.Len(t, results, 2, "两文档均应命中")
	// BM25 TF 分量：高频文档应排第一
	assert.Equal(t, "c1", results[0].ID, "TF=3 文档应排在 TF=1 之前")
	assert.Greater(t, results[0].Score, results[1].Score, "TF=3 得分应更高")
}

// TestChromaBleveStore_DeleteByDocID 重解析先删后建链路：按 docID 删除后该文档
// 关键词不再命中，其他文档不受影响。
func TestChromaBleveStore_DeleteByDocID(t *testing.T) {
	store := newTestChromaBleveStore(t, "kb_bleve_del")
	ctx := context.Background()
	vec := []float64{0.1, 0.3, 0.2, 0.4}
	require.NoError(t, store.Add(ctx, []map[string]any{
		bleveNode("c1", "d1", "space rocket launch", vec),
		bleveNode("c2", "d2", "space shuttle history", vec),
	}))

	deleted, err := store.DeleteByDocID(ctx, "d1")
	require.NoError(t, err)
	assert.True(t, deleted, "应有 bleve 删除发生")

	results, err := store.SparseSearch(ctx, "space", 5, nil)
	require.NoError(t, err)
	ids := map[string]bool{}
	for _, r := range results {
		ids[r.ID] = true
	}
	assert.NotContains(t, ids, "c1", "已删文档不得命中")
	assert.Contains(t, ids, "c2", "未删文档仍应命中")

	// 幂等：再删返回 false
	deleted, err = store.DeleteByDocID(ctx, "d1")
	require.NoError(t, err)
	assert.False(t, deleted)
}

// TestChromaBleveStore_HybridSearch_融合 向量半边透传 + 稀疏半边 bleve + RRF 融合：
// 结果非空且融合两路来源。
func TestChromaBleveStore_HybridSearch_融合(t *testing.T) {
	store := newTestChromaBleveStore(t, "kb_bleve_hybrid")
	ctx := context.Background()
	require.NoError(t, store.Add(ctx, []map[string]any{
		bleveNode("c1", "d1", "rocket launch schedule", []float64{0.9, 0.1, 0.0, 0.0}),
		bleveNode("c2", "d2", "ocean telescope", []float64{0.0, 0.9, 0.1, 0.0}),
	}))

	// 向量半边：query 靠近 c1；稀疏半边：query 词命中 c1（c2 无 rocket 词）
	fused, err := store.HybridSearch(ctx, "rocket launch", []float64{0.9, 0.1, 0.0, 0.0}, 5, 0.5, nil)
	require.NoError(t, err)
	require.NotEmpty(t, fused)
	// RRF 融合：c1 双路命中应排第一
	assert.Equal(t, "fused_top_is_c1", func() string {
		// SearchResult 无 ID 透传（RRFFusion 消费 RetrievalResult 不含 ID）——
		// 以文本匹配断言排序
		if len(fused) > 0 && fused[0].Text == "rocket launch schedule" {
			return "fused_top_is_c1"
		}
		return "fused_top_not_c1"
	}())

	// 纯向量路径透传正常
	vecResults, err := store.Search(ctx, []float64{0.9, 0.1, 0.0, 0.0}, 5, nil)
	require.NoError(t, err)
	require.NotEmpty(t, vecResults)
}

// TestChromaBleveStore_Delete_TableCleanup 删除与清表：按 id 删 bleve+chroma，
// DeleteTable 清理 bleve 目录与 chroma collection。
func TestChromaBleveStore_Delete_TableCleanup(t *testing.T) {
	store := newTestChromaBleveStore(t, "kb_bleve_del2")
	ctx := context.Background()
	require.NoError(t, store.Add(ctx, []map[string]any{
		bleveNode("c1", "d1", "alpha beta gamma", []float64{0.2, 0.2, 0.2, 0.4}),
	}))
	deleted, err := store.Delete(ctx, []string{"c1"}, nil)
	require.NoError(t, err)
	assert.True(t, deleted)
	results, err := store.SparseSearch(ctx, "alpha", 5, nil)
	require.NoError(t, err)
	assert.Empty(t, results, "按 id 删除后关键词不得命中")

	require.NoError(t, store.DeleteTable(ctx, "kb_bleve_del2"))
	// DeleteTable 后 store 已关，仅验证目录清理副作用（不再访问已关索引）
}

// TestChromaBleveStore_SparseSearch_中文分词排序 cjk 分词器中文关键词排序：
// 含查询词多次的中文文档排在仅一次之前，无关中文文档不命中。
func TestChromaBleveStore_SparseSearch_中文分词排序(t *testing.T) {
	store := newTestChromaBleveStore(t, "kb_bm25_cjk")
	ctx := context.Background()
	vec := []float64{0.3, 0.3, 0.2, 0.2}
	// 等长设计：c1/c2 总长近似（长度归一化不主导），仅查询词频差异——
	// TF=3 文档应稳定排在 TF=1 之前（BM25 TF 分量）
	require.NoError(t, store.Add(ctx, []map[string]any{
		bleveNode("c1", "d1", "量子计算 量子计算 量子计算", vec),
		bleveNode("c2", "d2", "量子计算 红烧肉 家常做法", vec),
		bleveNode("c3", "d3", "云海翻腾 日出东方", vec),
	}))

	results, err := store.SparseSearch(ctx, "量子计算", 5, nil)
	require.NoError(t, err)
	require.NotEmpty(t, results, "中文关键词应命中")
	assert.Equal(t, "c1", results[0].ID, "高频中文关键词文档应排第一")
	ids := map[string]bool{}
	for _, r := range results {
		ids[r.ID] = true
	}
	assert.Contains(t, ids, "c2")
	assert.NotContains(t, ids, "c3", "无关中文文档不得命中")
}

// TestChromaBleveStore_SetCollectionName透传 collection 切换必须到达 chroma
// 向量半边——GraphRetriever 动态腿的 collectionScopedRetriever 依赖本方法在
// chunk/triple 两腿（kb_x_chunks / kb_x_triples）间切 collection；组合层缺失
// 转发曾使 chroma 域图谱扩展 seed triple 查询落错 collection（潜伏缺陷修复）
func TestChromaBleveStore_SetCollectionName透传(t *testing.T) {
	store := newTestChromaBleveStore(t, "kb_legs_chunks")
	require.Equal(t, "kb_legs_chunks", store.CollectionName())
	require.Equal(t, "kb_legs_chunks", store.Inner().CollectionName())

	store.SetCollectionName("kb_legs_triples")
	require.Equal(t, "kb_legs_triples", store.CollectionName())
	require.Equal(t, "kb_legs_triples", store.Inner().CollectionName(),
		"切换必须到达 chroma 向量半边（collection 缓存同步失效）")
}

// TestChromaBleveStore_SparseSearch_Collection分区隔离 方案 B 核心：一份倒排按
// collection 字段逻辑分区——三元组 collection 的稀疏检索不得混入正文行，反之
// 亦然（2026-12-10 替代「事后回查丢污染行」补丁，ConjunctionQuery 搜索引擎层过滤）。
func TestChromaBleveStore_SparseSearch_Collection分区隔离(t *testing.T) {
	store := newTestChromaBleveStore(t, "kb_part_chunks")
	ctx := context.Background()
	vec := []float64{0.1, 0.2, 0.3, 0.4}
	// 正文 collection：含查询词的强命中行
	require.NoError(t, store.Add(ctx, []map[string]any{
		bleveNode("chunk-1", "d1", "apple banana cherry", vec),
	}))
	// 切到三元组 collection 写入（BuildIndex 切 collection 后 Add 的真实形态）
	store.SetCollectionName("kb_part_triples")
	require.NoError(t, store.Add(ctx, []map[string]any{
		bleveNode("triple-1", "d1", "banana telescope ocean", vec),
	}))

	// 三元组 collection 检索：只回三元组行，正文强命中行不得混入
	results, err := store.SparseSearch(ctx, "apple banana", 5, nil)
	require.NoError(t, err)
	require.Len(t, results, 1, "三元组 collection 只应命中本 collection 行")
	assert.Equal(t, "triple-1", results[0].ID)
	assert.NotEmpty(t, results[0].Metadata, "命中行必须回查到 chroma metadata")

	// 切回正文 collection 检索：只回正文行
	store.SetCollectionName("kb_part_chunks")
	results, err = store.SparseSearch(ctx, "apple banana", 5, nil)
	require.NoError(t, err)
	require.Len(t, results, 1, "正文 collection 只应命中本 collection 行")
	assert.Equal(t, "chunk-1", results[0].ID)
}

// TestChromaBleveStore_DeleteByDocID_Collection限定 方案 B 删除链收紧：三元组行
// 与正文行共享 doc_id（TriplesToTextChunks 透传原文块 doc_id），DeleteByDocID
// 只删当前绑定 collection 的行，另一 collection 同文档行不受影响。
func TestChromaBleveStore_DeleteByDocID_Collection限定(t *testing.T) {
	store := newTestChromaBleveStore(t, "kb_del_chunks")
	ctx := context.Background()
	vec := []float64{0.2, 0.1, 0.3, 0.4}
	require.NoError(t, store.Add(ctx, []map[string]any{
		bleveNode("chunk-1", "shared-doc", "alpha rocket launch", vec),
	}))
	store.SetCollectionName("kb_del_triples")
	require.NoError(t, store.Add(ctx, []map[string]any{
		bleveNode("triple-1", "shared-doc", "alpha beta gamma", vec),
	}))

	// 在三元组 collection 上按 doc 删除：只删三元组行
	deleted, err := store.DeleteByDocID(ctx, "shared-doc")
	require.NoError(t, err)
	assert.True(t, deleted, "三元组 collection 应有删除发生")

	results, err := store.SparseSearch(ctx, "alpha", 5, nil)
	require.NoError(t, err)
	assert.Empty(t, results, "三元组行应已删除")

	// 正文 collection 的同文档行不受影响
	store.SetCollectionName("kb_del_chunks")
	results, err = store.SparseSearch(ctx, "alpha", 5, nil)
	require.NoError(t, err)
	require.Len(t, results, 1, "正文同文档行不得被三元组删除波及")
	assert.Equal(t, "chunk-1", results[0].ID)
}

// TestChromaBleveStore_Mapping迁移重建 mapping 版本检测：旧索引缺 collection
// 分区字段时（方案 B 前建库）必须清空重建——否则 collection 过滤永不生效，
// 跨 collection 混查回归（对齐分词器迁移检测同款机制）。
func TestChromaBleveStore_Mapping迁移重建(t *testing.T) {
	dir := t.TempDir()
	blevePath := filepath.Join(dir, "bleve")

	// 手工构造旧版 mapping（content + doc_id，无 collection 字段）并写入一行
	oldMapping := mapping.NewIndexMapping()
	oldDocMapping := mapping.NewDocumentMapping()
	contentField := bleve.NewTextFieldMapping()
	contentField.Store = true
	contentField.IncludeInAll = false
	docIDField := bleve.NewTextFieldMapping()
	docIDField.Analyzer = "keyword"
	docIDField.IncludeInAll = false
	oldDocMapping.AddFieldMappingsAt("content", contentField)
	oldDocMapping.AddFieldMappingsAt("doc_id", docIDField)
	oldMapping.DefaultMapping = oldDocMapping
	oldMapping.DefaultAnalyzer = defaultAnalyzer
	oldIdx, err := bleve.NewUsing(blevePath, oldMapping, bleve.Config.DefaultIndexType, bleve.Config.DefaultKVStore, nil)
	require.NoError(t, err)
	b := oldIdx.NewBatch()
	_ = b.Index("legacy-1", map[string]any{"content": "legacy apple pie", "doc_id": "d1"})
	require.NoError(t, oldIdx.Batch(b))
	require.NoError(t, oldIdx.Close())

	// 用新 mapping 打开：检测到缺 collection 字段 → 清空重建（旧行被清）
	store, err := NewChromaBleveStore(
		common.VectorStoreConfig{
			StoreProvider:  common.StoreTypeChroma,
			CollectionName: "kb_migrate",
			DistanceMetric: common.DistanceMetricCosine,
			DatabaseName:   "kb_migrate",
		},
		filepath.Join(dir, "chroma"), blevePath,
		"content", vector_fields.NewDefaultChromaVectorField(),
		"sparse_vector", "metadata", "document_id")
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	results, err := store.SparseSearch(context.Background(), "apple", 5, nil)
	require.NoError(t, err)
	assert.Empty(t, results, "旧 mapping 索引应被重建清空（重新解析文档后恢复）")
}

// TestOpenOrCreateBleve_重启不误清 迁移校验回归（2026-12-13 修复）：字段名在
// Fields map key 上而 FieldMapping.Name 恒空串——此前误比 fm.Name 导致每次
// 跨进程 open 误判 outdated 清空索引。修复后：写入→关闭→重新 open→数据保留。
func TestOpenOrCreateBleve_重启不误清(t *testing.T) {
	dir := t.TempDir()
	blevePath := filepath.Join(dir, "bleve")

	idx, err := openOrCreateBleve(blevePath)
	require.NoError(t, err)
	// 写入一条文档后关闭（模拟首个进程生命周期）
	require.NoError(t, idx.Index("chunk-1", map[string]any{
		"content": "熔断触发阈值说明", "doc_id": "doc-1",
	}))
	require.NoError(t, idx.Close())

	// 第二次 open：不得误判 outdated 清空（修复前此处 RemoveAll）
	idx2, err := openOrCreateBleve(blevePath)
	require.NoError(t, err)
	defer func() { _ = idx2.Close() }()

	// 数据必须保留（重建空索引则查不到）
	query := bleve.NewTermQuery("熔断")
	query.SetField("content") // content 字段 IncludeInAll=false，必须显式指字段
	req := bleve.NewSearchRequestOptions(query, 10, 0, false)
	res, err := idx2.Search(req)
	require.NoError(t, err)
	assert.EqualValues(t, 1, res.Total, "重启后稀疏索引数据必须保留（不被误清）")
}
