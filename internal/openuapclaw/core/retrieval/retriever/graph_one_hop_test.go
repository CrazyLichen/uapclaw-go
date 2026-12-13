// 图检索策略工厂 + OneHop 策略单测（真实链构造——fakeVectorStore/
// rowGetter/确定性嵌入，禁窄接口替身承载能力面）。
//
// 文件目录：
//
//	（见 retriever/doc.go）
package retriever

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/embedding"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/query"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/vector_store"
)

// ──────────────────────────── 测试桩 ────────────────────────────

// oneHopFakeStore 可编程行库：Search 返回 rows；Get 按 id 取行（rowGetter）。
type oneHopFakeStore struct {
	fakeVectorStore
	rows   []common.SearchResult
	getter map[string]map[string]any
	mu     sync.Mutex
}

func (f *oneHopFakeStore) Search(_ context.Context, _ []float64, topK int, _ query.QueryExpr, _ ...vector_store.StoreOption) ([]common.SearchResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if topK > len(f.rows) {
		topK = len(f.rows)
	}
	return f.rows[:topK], nil
}

func (f *oneHopFakeStore) Get(_ context.Context, ids []string) ([]map[string]any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		if row, ok := f.getter[id]; ok {
			out = append(out, row)
		}
	}
	return out, nil
}

// oneHopEmbed 确定性嵌入：文本哈希到 4 维单位球（同文本恒同向量）。
type oneHopEmbed struct{}

func (oneHopEmbed) EmbedQuery(_ context.Context, text string, _ ...embedding.EmbedOption) ([]float64, error) {
	return textToVec(text), nil
}
func (oneHopEmbed) EmbedDocuments(_ context.Context, texts []string, _ ...embedding.EmbedOption) ([][]float64, error) {
	out := make([][]float64, 0, len(texts))
	for _, t := range texts {
		out = append(out, textToVec(t))
	}
	return out, nil
}
func (oneHopEmbed) Dimension() int                                    { return 4 }
func (oneHopEmbed) DimensionWithContext(context.Context) (int, error) { return 4, nil }
func (oneHopEmbed) MaxBatchSize() int                                 { return 16 }

// textToVec 确定性文本向量（前 4 字节 + 0.5 偏置，零值避让）。
func textToVec(text string) []float64 {
	v := make([]float64, 4)
	for i := 0; i < 4 && i < len(text); i++ {
		v[i] = float64(text[i]%7)/7 + 0.1
	}
	if v[0] == 0 {
		v[0] = 0.5
	}
	return v
}

// oneHopLLM 按 prompt 特征分派的关键词抽取桩（agenticLLMDispatch 先例）。
type oneHopLLM struct {
	stubAgenticLLM
	payload string
	prompts []string
	mu      sync.Mutex
}

func (f *oneHopLLM) Invoke(_ context.Context, param model_clients.MessagesParam, _ ...model_clients.InvokeOption) (*llmschema.AssistantMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range param.Messages() {
		if u, ok := m.(*llmschema.UserMessage); ok {
			f.prompts = append(f.prompts, u.Content.Text())
			break
		}
	}
	return llmschema.NewAssistantMessage(f.payload), nil
}

func (f *oneHopLLM) lastPrompt() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.prompts) == 0 {
		return ""
	}
	return f.prompts[len(f.prompts)-1]
}

// ──────────────────────────── 工厂用例 ────────────────────────────

// TestGraphStrategy_工厂分发 空串回落 beam / one_hop 构造 / 未知名报错。
func TestGraphStrategy_工厂分发(t *testing.T) {
	g := NewGraphRetriever()
	beam, err := NewGraphSearchStrategy("", g, false, 1)
	require.NoError(t, err)
	assert.Equal(t, GraphStrategyBeam, beam.Name())

	oneHop, err := NewGraphSearchStrategy(GraphStrategyOneHop, g, false, 1)
	require.NoError(t, err)
	assert.Equal(t, GraphStrategyOneHop, oneHop.Name())
	oh, ok := oneHop.(*OneHopStrategy)
	require.True(t, ok)
	assert.Equal(t, chunkPickMethodVector, oh.chunkPickMethod)
	assert.Equal(t, defaultRelatedChunkNumber, oh.maxRelatedChunks)

	_, err = NewGraphSearchStrategy("ppr", g, false, 1)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Unsupported graph_strategy")
}

// TestGraphStrategy_关键词开关 keywordExtraction 开关控制 OneHop LLM 注入
// （false=嵌入直查默认——llm 不注入即使 g.llm 有值；true=keywords_extraction）。
func TestGraphStrategy_关键词开关(t *testing.T) {
	g := NewGraphRetriever(WithGraphLLMClient(&oneHopLLM{}))

	off, err := NewGraphSearchStrategy(GraphStrategyOneHop, g, false, 1)
	require.NoError(t, err)
	ohOff, ok := off.(*OneHopStrategy)
	require.True(t, ok)
	assert.Nil(t, ohOff.llm, "开关关闭时不得注入 LLM（嵌入直查默认）")

	on, err := NewGraphSearchStrategy(GraphStrategyOneHop, g, true, 1)
	require.NoError(t, err)
	ohOn, ok := on.(*OneHopStrategy)
	require.True(t, ok)
	assert.NotNil(t, ohOn.llm, "开关打开时注入 g.llm")
}

// TestGraphStrategy_BeamExpand委托 beam 策略展开走 GraphExpansion 现路径
// （空 chunks + 非 sparse 模式 → 原样 nil；行为与工厂引入前一致）。
func TestGraphStrategy_BeamExpand委托(t *testing.T) {
	g := NewGraphRetriever()
	beam, err := NewGraphSearchStrategy(GraphStrategyBeam, g, false, 1)
	require.NoError(t, err)
	res, err := beam.Expand(context.Background(), "q", nil, nil, nil, RetrievalModeVector)
	require.NoError(t, err)
	assert.Nil(t, res)
}

// TestOneHopStrategy_前置件缺失降级beam 实体/关系库未装配 → 降级 beam 路径。
func TestOneHopStrategy_前置件缺失降级beam(t *testing.T) {
	g := NewGraphRetriever(WithGraphEmbedModel(oneHopEmbed{}))
	strategy, err := NewGraphSearchStrategy(GraphStrategyOneHop, g, false, 1)
	require.NoError(t, err)
	res, err := strategy.Expand(context.Background(), "q", nil, nil, nil, RetrievalModeVector)
	require.NoError(t, err)
	assert.Nil(t, res)
}

// ──────────────────────────── OneHop 主链用例 ────────────────────────────

// newOneHopFixture 构造完整装配：实体/关系库 + chunk 库 + LLM。
func newOneHopFixture(t *testing.T, llmPayload string) (*OneHopStrategy, *oneHopFakeStore, *oneHopFakeStore, *oneHopLLM) {
	t.Helper()
	entityStore := &oneHopFakeStore{
		rows: []common.SearchResult{
			{ID: "ent-1", Text: "订单网关", Score: 0.9, Metadata: map[string]any{
				"entity_name": "订单网关", "description": "订单网关服务",
				"source_id": "c1<SEP>c2",
			}},
			{ID: "ent-2", Text: "熔断降级", Score: 0.8, Metadata: map[string]any{
				"entity_name": "熔断降级", "description": "熔断降级策略",
				"source_id": "c1",
			}},
		},
	}
	relationStore := &oneHopFakeStore{
		rows: []common.SearchResult{
			{ID: "rel-1", Score: 0.85, Metadata: map[string]any{
				"src_id": "订单网关", "tgt_id": "熔断降级",
				"keywords": "触发", "description": "网关过载触发熔断",
				"weight": 2.0, "source_id": "c3",
			}},
		},
	}
	chunkStore := &oneHopFakeStore{
		getter: map[string]map[string]any{
			"c1": {"id": "c1", "content": "网关与熔断同段",
				"metadata": map[string]any{"chunk_id": "c1"}, "vector": textToVec("网关与熔断同段")},
			"c2": {"id": "c2", "content": "订单网关限流配置",
				"metadata": map[string]any{"chunk_id": "c2"}, "vector": textToVec("订单网关限流配置")},
			"c3": {"id": "c3", "content": "熔断触发阈值说明",
				"metadata": map[string]any{"chunk_id": "c3"}, "vector": textToVec("熔断触发阈值说明")},
		},
	}
	llm := &oneHopLLM{payload: llmPayload}
	g := NewGraphRetriever(
		WithGraphEmbedModel(oneHopEmbed{}),
		WithGraphEntityStore(entityStore),
		WithGraphRelationStore(relationStore),
		WithGraphLLMClient(llm),
		WithGraphChunkRetriever(&scopedFakeChunkRetriever{store: chunkStore}),
	)
	// 主链 fixture 显式开关键词抽取（验证 LLM 路径；嵌入直查路径由
	// TestOneHopStrategy_前置件缺失降级beam/主链降级用例覆盖）
	strategy, err := NewGraphSearchStrategy(GraphStrategyOneHop, g, true, 1)
	require.NoError(t, err)
	return strategy.(*OneHopStrategy), entityStore, relationStore, llm
}

// scopedFakeChunkRetriever 绑定 chunk 库的检索器（fetchChunkRows 经
// VectorStoreAccessor 取 store；hybrid 模式构造）。
type scopedFakeChunkRetriever struct {
	store *oneHopFakeStore
}

func (f *scopedFakeChunkRetriever) Retrieve(context.Context, string, int, *float64, RetrievalMode, ...RetrieveOption) ([]common.RetrievalResult, error) {
	return nil, nil
}
func (f *scopedFakeChunkRetriever) BatchRetrieve(context.Context, []string, int, ...RetrieveOption) ([][]common.RetrievalResult, error) {
	return nil, nil
}
func (f *scopedFakeChunkRetriever) RetrieveSearchResults(context.Context, string, int, RetrievalMode, ...RetrieveOption) ([]common.SearchResult, error) {
	return nil, nil
}
func (f *scopedFakeChunkRetriever) Close() error { return nil }
func (f *scopedFakeChunkRetriever) VectorStore() vector_store.VectorStore {
	return f.store
}
func (f *scopedFakeChunkRetriever) EmbedModel() embedding.BaseEmbedding { return oneHopEmbed{} }

// TestOneHopStrategy_主链融合 关键词抽取→实体/关系命中→chunk 回链→RRF 融合
// + 扩回行图扩展徽标。
func TestOneHopStrategy_主链融合(t *testing.T) {
	strategy, _, _, llm := newOneHopFixture(t, `{"high_level_keywords":["网关"],"low_level_keywords":["订单网关","熔断降级"]}`)
	topK := 5
	res, err := strategy.Expand(context.Background(), "网关和熔断的关系",
		nil, nil, &topK, RetrievalModeHybrid)
	require.NoError(t, err)
	require.NotEmpty(t, res)
	// LLM 关键词抽取发生（prompt 载入查询原文）
	assert.Contains(t, llm.lastPrompt(), "User Query: 网关和熔断的关系")
	// 三条 chunk 都被回链（c1/c2 实体锚点 + c3 关系锚点）
	texts := make([]string, 0, len(res))
	for _, r := range res {
		texts = append(texts, r.Text)
	}
	assert.Contains(t, strings.Join(texts, "\n"), "订单网关限流配置")
	assert.Contains(t, strings.Join(texts, "\n"), "熔断触发阈值说明")
	// 扩回行徽标
	expanded := 0
	for _, r := range res {
		if r.Annot != nil && r.Annot.GraphExpanded {
			expanded++
		}
	}
	assert.Positive(t, expanded)
}

// TestOneHopStrategy_关键词降级 LLM payload 非法 → query 全文兜底（spec §五-3）。
func TestOneHopStrategy_关键词降级(t *testing.T) {
	strategy, _, _, _ := newOneHopFixture(t, "not json at all")
	topK := 5
	res, err := strategy.Expand(context.Background(), "订单网关", nil, nil, &topK, RetrievalModeHybrid)
	require.NoError(t, err)
	require.NotEmpty(t, res)
}

// TestOneHopStrategy_VECTOR选择回落WEIGHT 行向量缺失（数据不一致）→
// VECTOR 排序中止回落 WEIGHT（LightRAG 同款降级链），WEIGHT 命中的 chunk
// 仍可回链（行有 content 无 vector）。
func TestOneHopStrategy_VECTOR选择回落WEIGHT(t *testing.T) {
	strategy, _, _, _ := newOneHopFixture(t, "")
	// chunk 行去 vector（模拟图/文本库与向量库不一致——LightRAG
	// missing IDs abort 排序语义）
	if rg, ok := strategy.g.chunkRetriever.(VectorStoreAccessor); ok {
		if fs, ok2 := rg.VectorStore().(*oneHopFakeStore); ok2 {
			for id := range fs.getter {
				delete(fs.getter[id], "vector")
			}
		}
	}
	topK := 5
	res, err := strategy.Expand(context.Background(), "订单网关", nil, nil, &topK, RetrievalModeHybrid)
	require.NoError(t, err)
	require.NotEmpty(t, res)
}

// TestOneHopStrategy_关系路排除实体路 同一 chunk 被实体路交付后关系路不再重复
// （chunk_tracking 语义）。
func TestOneHopStrategy_关系路排除实体路(t *testing.T) {
	strategy, _, _, _ := newOneHopFixture(t, "")
	tracking := make(map[string]struct{})
	groups := []chunkGroup{{key: "e1", sortedChunks: []string{"c1", "c1", ""}}}
	selected := strategy.selectChunksForGroups(context.Background(), "q", groups, 5, tracking)
	assert.Equal(t, []string{"c1"}, selected)
	// tracking 已交付：第二组同 chunk 被排除
	groups2 := []chunkGroup{{key: "r1", sortedChunks: []string{"c1"}}}
	selected2 := strategy.selectChunksForGroups(context.Background(), "q", groups2, 5, tracking)
	assert.Empty(t, selected2)
}

// ──────────────────────────── 纯函数用例 ────────────────────────────

// TestParseKeywordsPayload 合法 / 非法 / 非 string 元素 / 无 JSON。
func TestParseKeywordsPayload(t *testing.T) {
	ok, hl, ll := parseKeywordsPayload(`{"high_level_keywords":["主题"],"low_level_keywords":["实体A",42]}`)
	require.True(t, ok)
	assert.Equal(t, []string{"主题"}, hl)
	assert.Equal(t, []string{"实体A"}, ll) // 42 收窄丢弃

	ok, _, _ = parseKeywordsPayload("plain text")
	assert.False(t, ok)
	ok, _, _ = parseKeywordsPayload(`{"high_level_keywords": "not-array"}`)
	assert.False(t, ok) // 类型不符整体判无效（pydantic ValidationError 同构）
	ok, _, _ = parseKeywordsPayload(`{"bad":1`)
	assert.False(t, ok)
}

// TestPickByWeightedPolling 单组 / 线性配额 / 剩余补齐 / 零上限。
func TestPickByWeightedPolling(t *testing.T) {
	tracking := map[string]struct{}{}
	// 单组：直接取前 max
	got := pickByWeightedPolling([]chunkGroup{{key: "a", sortedChunks: []string{"1", "2", "3"}}}, 2, 1, tracking)
	assert.Equal(t, []string{"1", "2"}, got)
	// 线性配额：3 组 max=3 → 期望 [3,2,2]（Python round 半升）
	got = pickByWeightedPolling([]chunkGroup{
		{key: "a", sortedChunks: []string{"a1", "a2", "a3"}},
		{key: "b", sortedChunks: []string{"b1", "b2"}},
		{key: "c", sortedChunks: []string{"c1"}},
	}, 3, 1, tracking)
	assert.Equal(t, []string{"a1", "a2", "a3", "b1", "b2", "c1"}, got)
	// 零上限
	assert.Nil(t, pickByWeightedPolling([]chunkGroup{}, 0, 1, tracking))
	// 空组
	assert.Nil(t, pickByWeightedPolling(nil, 3, 1, tracking))
}

// TestVectorChunkQuota 线性梯度预算 + 下限 1 + 零输入。
func TestVectorChunkQuota(t *testing.T) {
	assert.Equal(t, 1, vectorChunkQuota(1, 1)) // 1*(1+1)/2 - 1/2 = 1
	assert.Equal(t, 0, vectorChunkQuota(0, 3))
	assert.Equal(t, 0, vectorChunkQuota(3, 0))
	assert.Positive(t, vectorChunkQuota(5, 4))
}

// TestRenderKeywordsExtractionPrompt 槽位渲染 + 反引号还原 + 双花括号压平。
func TestRenderKeywordsExtractionPrompt(t *testing.T) {
	p := renderKeywordsExtractionPrompt("网关问题", "English")
	assert.Contains(t, p, "User Query: 网关问题")
	assert.NotContains(t, p, "{language}")
	assert.NotContains(t, p, "{examples}")
	assert.NotContains(t, p, "{query}")
	assert.Contains(t, p, "```json")
	assert.NotContains(t, p, "~BQ~")
	assert.NotContains(t, p, "~FENCE~")
	// 字面 JSON 样例压平为单层花括号
	assert.Contains(t, p, `{"high_level_keywords": [], "low_level_keywords": []}`)
}

// TestDedupePreserveOrder 保序去重 + 空串剔除。
func TestDedupePreserveOrder(t *testing.T) {
	assert.Equal(t, []string{"a", "b", "c"}, dedupePreserveOrder([]string{"a", "b", "a", "", "c"}))
	assert.Nil(t, dedupePreserveOrder([]string{"", ""}))
}

// TestSplitSourceIds GRAPH_FIELD_SEP 切分 + 空段剔除。
func TestSplitSourceIds(t *testing.T) {
	assert.Equal(t, []string{"c1", "c2"}, splitSourceIds(map[string]any{"source_id": "c1<SEP>c2"}))
	assert.Nil(t, splitSourceIds(map[string]any{"source_id": ""}))
	assert.Nil(t, splitSourceIds(nil))
}

// TestMergeEdges 邻边合并去重 + (degree, weight) 排序。
func TestMergeEdges(t *testing.T) {
	base := []graphEdgeInfo{{src: "A", tgt: "B", weight: 1.0, degree: 1}}
	extra := []graphEdgeInfo{
		{src: "A", tgt: "B", weight: 1.0},
		{src: "A", tgt: "C", weight: 5.0},
	}
	merged := mergeEdges(base, extra)
	require.Len(t, merged, 2)
	// A→C degree 1 weight 5 vs A→B degree 2 weight 1 → A→B 靠 degree 领先
	assert.Equal(t, "A", merged[0].src)
	assert.Equal(t, "B", merged[0].tgt)
	assert.Equal(t, 2, merged[0].degree)
}

// TestCosineSim 平行/正交/零向量。
func TestCosineSim(t *testing.T) {
	assert.InDelta(t, 1.0, cosineSim([]float64{1, 0}, []float64{1, 0}), 1e-9)
	assert.InDelta(t, 0.0, cosineSim([]float64{1, 0}, []float64{0, 1}), 1e-9)
	assert.InDelta(t, 0.0, cosineSim([]float64{0, 0}, []float64{1, 0}), 1e-9)
}

// TestAnySliceToStrings 非字符串收窄丢弃。
func TestAnySliceToStrings(t *testing.T) {
	assert.Equal(t, []string{"a", "b"}, anySliceToStrings([]any{"a", 1, nil, "b"}))
}

// TestDropEmptyGroups 空组剔除。
func TestDropEmptyGroups(t *testing.T) {
	out := dropEmptyGroups([]chunkGroup{
		{key: "a", sortedChunks: []string{"1"}},
		{key: "b", sortedChunks: nil},
	})
	require.Len(t, out, 1)
	assert.Equal(t, "a", out[0].key)
}

// TestOneHopEmbed确定性 同文本同向量（VECTOR 选择排序前提）。
func TestOneHopEmbed确定性(t *testing.T) {
	v1, err := oneHopEmbed{}.EmbedQuery(context.Background(), "网关")
	require.NoError(t, err)
	v2, err := oneHopEmbed{}.EmbedQuery(context.Background(), "网关")
	require.NoError(t, err)
	assert.Equal(t, v1, v2)
}

// TestOneHopStrategy_chunk锚定实体起点 种子 chunk 文本反查实体库命中实体
// 并入起点集（beam 锚定反查等价物）——关键词入口 miss 时锚定路保住链路。
func TestOneHopStrategy_chunk锚定实体起点(t *testing.T) {
	strategy, _, _, llm := newOneHopFixture(t, "")
	// 关键词入口 miss：localQuery 与实体行零相似（fake store 按行序返回，
	// 这里直接置空实体行可另行验证；本用例经 LLM 路径——payload 给空关键词
	// 强制 query 全文兜底后仍走锚定路）
	llm.payload = `{"high_level_keywords": [], "low_level_keywords": []}`

	// 种子 chunk 正文含"订单网关限流"——锚定路以 chunk 文本反查实体库
	seeds := []common.RetrievalResult{{Text: "订单网关限流配置"}}
	res, err := strategy.Expand(context.Background(), "无关查询", seeds, nil, nil, RetrievalModeHybrid)
	require.NoError(t, err)
	// fake store 恒返回两实体行 → 锚定路命中 → 回链 c1（实体 source_id）
	assert.NotEmpty(t, res, "锚定实体命中后应回链 chunk")
}

// TestOneHopStrategy_二跳扩展 oppositeEntities 纯函数验证（整链二跳行为
// 由真链 bench 覆盖——fake store 恒返回全部行无法区分跳数）。
func TestOneHopStrategy_二跳扩展(t *testing.T) {
	start := []graphEntityInfo{{name: "订单网关"}}
	edges := []graphEdgeInfo{{src: "订单网关", tgt: "熔断降级"}, {src: "熔断降级", tgt: "数据库连接池"}}
	got := oppositeEntities(edges, start)
	// 起点实体被排除；对端"熔断降级""数据库连接池"入选
	names := make([]string, 0, len(got))
	for _, e := range got {
		names = append(names, e.name)
	}
	assert.Contains(t, names, "熔断降级")
	assert.Contains(t, names, "数据库连接池")
	assert.NotContains(t, names, "订单网关")

	// mergeEntitiesByName：锚定实体与关键词命中去重合并
	base := []graphEntityInfo{{name: "订单网关"}}
	extra := []graphEntityInfo{{name: "订单网关"}, {name: "熔断降级"}}
	merged := mergeEntitiesByName(base, extra)
	require.Len(t, merged, 2, "重名实体只保留先入者")
}

// TestOneHopStrategy_chunk锚定实体起点_纯函数 anchored 截断边界。
func TestOneHopStrategy_chunk锚定实体起点_纯函数(t *testing.T) {
	// 空种子：不 panic 不命中
	strategy, _, _, _ := newOneHopFixture(t, "")
	assert.Nil(t, strategy.anchoredEntities(context.Background(), nil, 5))
}
