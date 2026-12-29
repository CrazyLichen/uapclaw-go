// 图检索器：chunk 检索 + 三元组 beam search 图扩展。
// Python: graph_retriever.py (GraphRetriever L228-814)
//
// 文件目录：
//
//	（见 retriever/doc.go）
package retriever

import (
	"context"
	"fmt"
	"sort"
	"strings"

	chromav2 "github.com/amikos-tech/chroma-go/pkg/api/v2"
	"golang.org/x/sync/errgroup"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/embedding"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/utils"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/vector_store"
)

// ──────────────────────────── 结构体 ────────────────────────────

// GraphRetriever 图检索器。
// chunk 检索 + 三元组 beam search 图扩展 + RRF 融合。六可选构造
// （nil = Python None → 动态创建路径）。
type GraphRetriever struct {
	// chunkRetriever 固定 chunk 检索器（nil = 动态创建）
	chunkRetriever Retriever
	// tripleRetriever 固定三元组检索器（nil = 动态创建）
	tripleRetriever Retriever
	// vectorStore 向量存储（动态创建用）
	vectorStore vector_store.VectorStore
	// embedModel 嵌入模型（动态创建用）
	embedModel embedding.BaseEmbedding
	// chunkCollection chunk 集合名
	chunkCollection string
	// tripleCollection 三元组集合名
	tripleCollection string
	// entityStore 实体独立 collection 存储（OneHop 策略入口；nil = 策略不可用）
	entityStore vector_store.VectorStore
	// relationStore 关系独立 collection 存储（OneHop 策略入口；nil = 策略不可用）
	relationStore vector_store.VectorStore
	// llm 关键词抽取 LLM 客户端（OneHop 策略消费；nil = query 全文直查降级）
	llm model_clients.BaseModelClient
	// indexType 索引类型（"" = Python None；上层 GraphKB 注入）
	indexType string
}

// collectionScopedRetriever 每次检索前把共享 store 的 collection 切回本腿
// （GraphRetriever 动态腿的绑定语义；13.28 动态建腿 + 共享 store 的潜伏缺陷修复）。
type collectionScopedRetriever struct {
	inner Retriever
	store collectionNameSetter
	name  string
}

// Retrieve 先切回本腿 collection 再委托内层执行检索。
func (c *collectionScopedRetriever) Retrieve(ctx context.Context, query string, topK int,
	scoreThreshold *float64, mode RetrievalMode, opts ...RetrieveOption) ([]common.RetrievalResult, error) {
	c.store.SetCollectionName(c.name)
	return c.inner.Retrieve(ctx, query, topK, scoreThreshold, mode, opts...)
}

// BatchRetrieve 先切回本腿 collection 再委托内层批量检索。
func (c *collectionScopedRetriever) BatchRetrieve(ctx context.Context, queries []string, topK int,
	opts ...RetrieveOption) ([][]common.RetrievalResult, error) {
	c.store.SetCollectionName(c.name)
	return c.inner.BatchRetrieve(ctx, queries, topK, opts...)
}

// RetrieveSearchResults 先切回本腿 collection 再委托内层返回搜索结果。
func (c *collectionScopedRetriever) RetrieveSearchResults(ctx context.Context, query string, topK int,
	mode RetrievalMode, opts ...RetrieveOption) ([]common.SearchResult, error) {
	c.store.SetCollectionName(c.name)
	return c.inner.RetrieveSearchResults(ctx, query, topK, mode, opts...)
}

// Close 关闭内层检索器。
func (c *collectionScopedRetriever) Close() error { return c.inner.Close() }

// SetIndexType IndexTypeCarrier 透传（index_type 注入到达内层检索器）
func (c *collectionScopedRetriever) SetIndexType(indexType string) {
	if ic, ok := c.inner.(IndexTypeCarrier); ok {
		ic.SetIndexType(indexType)
	}
}

// IndexType IndexTypeCarrier 透传（读侧回读内层注入值）
func (c *collectionScopedRetriever) IndexType() string {
	if ic, ok := c.inner.(IndexTypeCarrier); ok {
		return ic.IndexType()
	}
	return ""
}

// EmbedModel EmbedModelProvider 透传（beam search 经 EmbedModelProvider 断言
// 取嵌入模型——能力面必须穿透包装层，否则 embed 配置齐全仍报 155202）
func (c *collectionScopedRetriever) EmbedModel() embedding.BaseEmbedding {
	if ep, ok := c.inner.(EmbedModelProvider); ok {
		return ep.EmbedModel()
	}
	return nil
}

// VectorStore VectorStoreAccessor 透传（fetchTriples/fetchChunks 经此取底层
// store 做 chunk_id 回链查询——能力面必须穿透包装层）
func (c *collectionScopedRetriever) VectorStore() vector_store.VectorStore {
	if vs, ok := c.inner.(VectorStoreAccessor); ok {
		return vs.VectorStore()
	}
	return nil
}

// ──────────────────────────── 枚举 ────────────────────────────
// GraphRetrieverOption 构造选项。
type GraphRetrieverOption func(*GraphRetriever)

// ──────────────────────────── 常量 ────────────────────────────
const (
	// defaultGraphHops 默认图跳数（Python kwargs.get("graph_hops", 2)）
	defaultGraphHops = 2
	// defaultGraphFallbackTopK 空 chunks sparse 回落默认 top_k（topk or 5）
	defaultGraphFallbackTopK = 5
	// graphFetchLimit fetch 查询 limit（Python L646/L557 字面 100）
	graphFetchLimit = 100
)

// graphSeedProbeLimit 种子直查上限（WeKnora GraphSearchMaxSeeds=100 对齐）
const graphSeedProbeLimit = 100

// fetchSeedTriples query 种子直查（31.5v——triple 索引按 query 语义检索取种子，
// WeKnora Neo4j CONTAINS 种子路的非图库近似；与 chunk 锚定反查路并集）
func (g *GraphRetriever) fetchSeedTriples(ctx context.Context, query string, mode RetrievalMode) ([]common.RetrievalResult, error) {
	tripleRetriever, err := g.GetRetrieverForMode(mode, false)
	if err != nil {
		return nil, err
	}
	seeds, err := tripleRetriever.Retrieve(ctx, query, graphSeedProbeLimit, nil, mode)
	if err != nil {
		return nil, err
	}
	// 种子直查 Info（对齐锚定路 "Fetching triples from chunk index" 日志粒度
	// ——检索链路诊断时两路命中数对称可见）
	logger.Info(logComponent).
		Int("seeds", len(seeds)).
		Int("limit", graphSeedProbeLimit).
		Str("mode", string(mode)).
		Msg("[graph] Fetching seed triples from triple index")
	if len(seeds) > graphSeedProbeLimit {
		for i := range seeds {
			markTruncation(&seeds[i], "candidate_seeds")
		}
	}
	return seeds, nil
}

// ──────────────────────────── 全局变量 ────────────────────────────
// 编译期断言：GraphRetriever 满足 Retriever 接口。
var _ Retriever = (*GraphRetriever)(nil)

// ──────────────────────────── 导出函数 ────────────────────────────
// WithGraphChunkRetriever 设置固定 chunk 检索器。
func WithGraphChunkRetriever(r Retriever) GraphRetrieverOption {
	return func(g *GraphRetriever) { g.chunkRetriever = r }
}

// WithGraphTripleRetriever 设置固定三元组检索器。
func WithGraphTripleRetriever(r Retriever) GraphRetrieverOption {
	return func(g *GraphRetriever) { g.tripleRetriever = r }
}

// WithGraphVectorStore 设置向量存储（动态创建用）。
func WithGraphVectorStore(s vector_store.VectorStore) GraphRetrieverOption {
	return func(g *GraphRetriever) { g.vectorStore = s }
}

// WithGraphEmbedModel 设置嵌入模型（动态创建用）。
func WithGraphEmbedModel(m embedding.BaseEmbedding) GraphRetrieverOption {
	return func(g *GraphRetriever) { g.embedModel = m }
}

// WithGraphChunkCollection 设置 chunk 集合名。
func WithGraphChunkCollection(name string) GraphRetrieverOption {
	return func(g *GraphRetriever) { g.chunkCollection = name }
}

// WithGraphTripleCollection 设置三元组集合名。
func WithGraphTripleCollection(name string) GraphRetrieverOption {
	return func(g *GraphRetriever) { g.tripleCollection = name }
}

// WithGraphEntityStore 设置实体独立 collection 存储（OneHop 策略入口）。
func WithGraphEntityStore(s vector_store.VectorStore) GraphRetrieverOption {
	return func(g *GraphRetriever) { g.entityStore = s }
}

// WithGraphRelationStore 设置关系独立 collection 存储（OneHop 策略入口）。
func WithGraphRelationStore(s vector_store.VectorStore) GraphRetrieverOption {
	return func(g *GraphRetriever) { g.relationStore = s }
}

// WithGraphLLMClient 设置关键词抽取 LLM 客户端（OneHop 策略消费）。
func WithGraphLLMClient(c model_clients.BaseModelClient) GraphRetrieverOption {
	return func(g *GraphRetriever) { g.llm = c }
}

// NewGraphRetriever 创建图检索器。
// 对齐 Python __init__（L231-260）：六可选参数全收，零校验；index_type
// 留空由上层注入（SetIndexType）。
func NewGraphRetriever(opts ...GraphRetrieverOption) *GraphRetriever {
	g := &GraphRetriever{}
	for _, opt := range opts {
		opt(g)
	}
	return g
}

// IndexType 返回索引类型（"" = Python None）。
func (g *GraphRetriever) IndexType() string { return g.indexType }

// SetIndexType 注入索引类型（上层 GraphKB 调用，Python L260 注释语义）。
func (g *GraphRetriever) SetIndexType(indexType string) { g.indexType = indexType }

// GetRetrieverForMode 按 mode 取对应检索器。
// 对齐 Python get_retriever_for_mode（L304-378）：固定优先（不支持
// 155205）→ 动态创建（无 store 155206）→ SetCollectionName 先于空校验
// （155207，L339-346 字面顺序）→ 三分支 → index_type 注入。
func (g *GraphRetriever) GetRetrieverForMode(mode RetrievalMode, isChunk bool) (Retriever, error) {
	if err := g.ensureModeAllowed(mode); err != nil {
		return nil, err
	}

	fixed := g.chunkRetriever
	if !isChunk {
		fixed = g.tripleRetriever
	}
	if fixed != nil {
		if !g.retrieverSupportsMode(fixed, mode) {
			kind := "chunk"
			if !isChunk {
				kind = "triple"
			}
			return nil, exception.BuildError(
				exception.StatusRetrievalRetrieverCapabilityNotSupport,
				exception.WithParam("error_msg", fmt.Sprintf("Provided %s retriever %s does not support mode=%s",
					kind, retrieverTypeName(fixed), mode)),
			)
		}
		return fixed, nil
	}

	if g.vectorStore == nil {
		return nil, exception.BuildError(
			exception.StatusRetrievalRetrieverVectorStoreNotFound,
			exception.WithParam("error_msg", "vector_store is required for dynamic retriever creation"),
		)
	}

	collectionName := g.chunkCollection
	if !isChunk {
		collectionName = g.tripleCollection
	}
	// Python L339-346：先污染 collection_name 再判空（字面顺序复刻）。
	// 字段赋值经 collectionNameSetter 断言（接口无此方法，spec §8-9）。
	setter, storeIsMutable := g.vectorStore.(collectionNameSetter)
	if storeIsMutable {
		setter.SetCollectionName(collectionName)
	}
	if collectionName == "" {
		collectionType := "chunk"
		if !isChunk {
			collectionType = "triple"
		}
		return nil, exception.BuildError(
			exception.StatusRetrievalRetrieverCollectionNotFound,
			exception.WithParam("error_msg", fmt.Sprintf("%s_collection is required for dynamic retriever creation", collectionType)),
		)
	}

	var retriever Retriever
	switch mode {
	case RetrievalModeVector:
		if g.embedModel == nil {
			return nil, exception.BuildError(
				exception.StatusRetrievalRetrieverEmbedModelNotFound,
				exception.WithParam("error_msg", "embed_model is required for vector mode"),
			)
		}
		retriever = NewVectorRetriever(g.vectorStore, g.embedModel)
	case RetrievalModeSparse:
		retriever = NewSparseRetriever(g.vectorStore)
	default: // hybrid（Python else 分支）
		retriever = NewHybridRetriever(g.vectorStore, g.embedModel)
	}

	// 共享 store 的 collection 切换必须绑定到每次检索执行（chunk/triple 两腿
	// 共享同一 store 实例，检索器创建与实际查询之间会被另一腿的切换污染——
	// 31.5 集成实测第二次检索起双腿全空，13.28 潜伏缺陷首次暴露）
	if storeIsMutable {
		retriever = &collectionScopedRetriever{inner: retriever, store: setter, name: collectionName}
	}

	// Python L375-376：index_type 注入动态 retriever（对未实现
	// IndexTypeCarrier 的跳过——宽松语义收窄归档 spec §8-9）
	if g.indexType != "" {
		if ic, ok := retriever.(IndexTypeCarrier); ok {
			ic.SetIndexType(g.indexType)
		}
	}
	return retriever, nil
}

// Retrieve 图检索主入口。
// 对齐 Python retrieve（L380-433）：mode 校验 → graph_hops 读取（nil→2）
// → sparse+threshold 155201（hybrid+threshold 放行=向量腿融合前过滤，E3e）→
// chunk 检索 → GraphExpansion。
func (g *GraphRetriever) Retrieve(ctx context.Context, query string, topK int, scoreThreshold *float64, mode RetrievalMode, opts ...RetrieveOption) ([]common.RetrievalResult, error) {
	if mode == "" {
		// Python 签名默认 "hybrid"（spec §8-1 零值回落同构）
		mode = RetrievalModeHybrid
	}
	if err := g.ensureModeAllowed(mode); err != nil {
		return nil, err
	}
	options := NewRetrieveOptions(opts...)
	graphHops := defaultGraphHops
	if options.GraphHops != nil {
		graphHops = *options.GraphHops
	}
	// 31.5 E3e 语义扩展：仅 sparse+threshold 拒绝（hybrid 放行=向量腿融合前
	// 过滤，经 HybridRetriever StoreOption 下沉 store 层）
	if scoreThreshold != nil && mode == RetrievalModeSparse {
		return nil, exception.BuildError(
			exception.StatusRetrievalRetrieverScoreThresholdInvalid,
			exception.WithParam("error_msg", "score_threshold is only supported when mode='vector'"),
		)
	}

	chunkRetriever, err := g.GetRetrieverForMode(mode, true)
	if err != nil {
		return nil, err
	}
	chunkResults, err := chunkRetriever.Retrieve(ctx, query, topK, scoreThreshold, mode)
	if err != nil {
		return nil, err
	}

	logger.Info(logComponent).
		Str("event_type", "GRAPH_RETRIEVAL").
		Bool("graph_expansion", true).
		Int("chunk_hits", len(chunkResults)).
		Int("topk", topK).
		Str("mode", string(mode)).
		Msg("[graph] Graph retrieval: graph_expansion=True")

	// 31.5v：query 种子直查（WeKnora Neo4j SearchGraph 的 CONTAINS 种子路对齐
	// ——triple 索引语义检索近似子串匹配，偏差登记 spec §28）+ chunk_id 反查路
	// 两路并集（fetchTriples 照旧，GraphExpansion 内合并）
	seedTriples, seedErr := g.fetchSeedTriples(ctx, query, mode)
	if seedErr != nil {
		logger.Warn(logComponent).Err(seedErr).
			Msg("[graph] seed triple query failed, fallback to chunk-anchored path")
		seedTriples = nil
	}
	// 图扩展内核按配置策略分发（graph_strategy：beam=现状 / one_hop=LightRAG
	// 复刻，2026-12-11 spec；未知名字在工厂内报错不静默回退）
	strategyName := ""
	if options.GraphStrategy != nil {
		strategyName = *options.GraphStrategy
	}
	keywordExtraction := options.GraphKeywordExtraction != nil && *options.GraphKeywordExtraction
	relatedHops := 1
	if options.GraphRelatedHops != nil && *options.GraphRelatedHops > 0 {
		relatedHops = *options.GraphRelatedHops
	}
	strategy, serr := NewGraphSearchStrategy(strategyName, g, keywordExtraction, relatedHops)
	if serr != nil {
		return nil, serr
	}
	// Python graph_expansion(max_length=graph_hops) kwargs 透传
	return strategy.Expand(ctx, query, chunkResults, seedTriples, &topK, mode, append(opts, WithRetrieveGraphHops(graphHops))...)
}

// GraphExpansion 图扩展。
// 对齐 Python graph_expansion（L435-526）：空 chunks sparse 二次回落；
// triples 未传走 _fetchTriples（异常 warn 回落空）；空 triples 返回原
// chunks；beam search（异常 warn 回落原 chunks——降级终点）；列对齐展开；
// _fetchChunks；RRF k=60 融合；topk 截断。
func (g *GraphRetriever) GraphExpansion(ctx context.Context, query string, chunks, triples []common.RetrievalResult, topk *int, mode RetrievalMode, opts ...RetrieveOption) ([]common.RetrievalResult, error) {
	if mode == "" {
		// Python 签名默认 "hybrid"（spec §8-1 零值回落同构）
		mode = RetrievalModeHybrid
	}
	if err := g.ensureModeAllowed(mode); err != nil {
		return nil, err
	}
	if len(chunks) == 0 {
		logger.Warn(logComponent).
			Str("mode", string(mode)).
			Msg("[graph] chunk_retriever returned empty, no results to expand")
		if mode == RetrievalModeSparse {
			sparseRetriever, err := g.GetRetrieverForMode(RetrievalModeSparse, true)
			if err != nil {
				return nil, err
			}
			fallbackTopK := defaultGraphFallbackTopK
			if topk != nil && *topk > 0 {
				fallbackTopK = *topk
			}
			fallback, err := sparseRetriever.Retrieve(ctx, query, fallbackTopK, nil, RetrievalModeSparse)
			if err != nil {
				return nil, err
			}
			// Python fallback[:topk] if topk else fallback（topk=0 falsy 不截断）
			if topk != nil && *topk > 0 && *topk < len(fallback) {
				return fallback[:*topk], nil
			}
			return fallback, nil
		}
		return nil, nil
	}

	// 31.5v：triples 入参=query 种子直查路（非空仍执行 chunk_id 反查——两路
	// 并集；WeKnora 种子路对齐。Python triples 非空即跳过 fetch 的语义废止）
	{
		anchored, err := g.fetchTriples(ctx, chunks, mode)
		if err != nil {
			logger.Warn(logComponent).Err(err).
				Msg("[graph] Failed to fetch triples from chunk index")
		} else if len(anchored) > 0 {
			logger.Info(logComponent).
				Int("chunks", len(chunks)).
				Int("triples", len(anchored)).
				Msg("[graph] Fetching triples from chunk index")
			seen := map[string]bool{}
			for _, t := range triples {
				seen[t.Text] = true
			}
			for _, t := range anchored {
				if !seen[t.Text] {
					triples = append(triples, t)
				}
			}
		}
	}

	if len(triples) == 0 {
		logger.Info(logComponent).Msg("[graph] No triples found, returning original chunks")
		return truncateResults(chunks, topk), nil
	}

	// beam search（含 TripleBeamSearch 构造的 kwargs 透传）
	var beams []*common.TripleBeam
	func() {
		tripleRetriever, err := g.GetRetrieverForMode(mode, false)
		if err != nil {
			logger.Warn(logComponent).Err(err).
				Msg("[graph] Beam search failed, falling back to chunks")
			return
		}
		options := NewRetrieveOptions(opts...)
		// Python retrieve 传 max_length=graph_hops（retrieve 层已折算
		// 为 opts 的 GraphHops；此处在未设时保持 TripleBeamSearch 默认 2）
		searchOpts := []TripleBeamSearchOption{WithTripleRetrieveMode(string(mode))}
		if options.GraphHops != nil {
			searchOpts = append(searchOpts, WithTripleMaxLength(*options.GraphHops))
		}
		if options.NumBeams != nil {
			searchOpts = append(searchOpts, WithTripleNumBeams(*options.NumBeams))
		}
		if options.NumCandidatesPerBeam != nil {
			searchOpts = append(searchOpts, WithTripleNumCandidatesPerBeam(*options.NumCandidatesPerBeam))
		}
		search, err := NewTripleBeamSearch(tripleRetriever, searchOpts...)
		if err != nil {
			logger.Warn(logComponent).Err(err).
				Msg("[graph] Beam search failed, falling back to chunks")
			return
		}
		beams, err = search.BeamSearch(ctx, query, triples)
		if err != nil {
			logger.Warn(logComponent).Err(err).
				Msg("[graph] Beam search failed, falling back to chunks")
			beams = nil
		}
	}()

	if len(beams) == 0 {
		logger.Info(logComponent).Msg("[graph] Beam search returned empty, returning original chunks")
		return truncateResults(chunks, topk), nil
	}

	// 列对齐展开（Python L504-510 按列优先）
	maxLength := 0
	for _, b := range beams {
		if b.Len() > maxLength {
			maxLength = b.Len()
		}
	}
	var expandedTriples []common.RetrievalResult
	for col := 0; col < maxLength; col++ {
		for _, beam := range beams {
			if col >= beam.Len() {
				continue
			}
			expandedTriples = append(expandedTriples, beam.Get(col))
		}
	}

	newChunks, err := g.fetchChunks(ctx, expandedTriples, mode)
	if err != nil {
		return nil, err
	}
	logger.Info(logComponent).
		Int("triples", len(expandedTriples)).
		Int("additional_chunks", len(newChunks)).
		Msg("[graph] Graph expansion beam results")

	var fused []common.RetrievalResult
	if len(newChunks) > 0 {
		// 三元组溯源：扩回 chunk 按其来源三元组挂 metadata graph_source_triples
		// （检索测试面板展示命中的三元组关系；一个 chunk 可被多条三元组锚定）
		stampSourceTriples(newChunks, expandedTriples)
		// graph_expanded 徽标（检索测试面板"图扩展"）：仅【被三元组捞回的
		// chunk】打标——融合前行级打在 newChunks 上，正文向量/稀疏命中不沾
		// 徽标（2026-12-07 用户裁决：原实现融合后对全体行打标，语义失真）
		for i := range newChunks {
			newChunks[i].EnsureAnnot().GraphExpanded = true
		}
		// hybrid 双路标注继承（2026-12-10：扩回行与种子行文本撞键时保住
		// 条目级命中来源与双路原始分，徽标 [向量/关键词/混合]+[图扩展] 并存）
		inheritHybridLegMarkers(newChunks, chunks)
		fused = utils.RRFFusion([][]common.RetrievalResult{newChunks, chunks}, 60)
	} else {
		fused = chunks
	}
	// 31.5v：截断原因（对齐 WeKnora truncation_reasons——上限裁剪时透传，
	// 调用方据此判断结果完整性）
	if topk != nil && *topk > 0 && len(fused) > *topk {
		for i := range fused {
			markTruncation(&fused[i], "max_chunks")
		}
	}
	return truncateResults(fused, topk), nil
}

// BatchRetrieve 批量并发检索。
// 对齐 Python batch_retrieve（L782-790）：裸 gather 全启动、错误负载与
// 传播序一致。裸 errgroup（不派生 ctx、不 cancel——13.20 先例；WithContext
// 会在首错时取消兄弟协程，偏离 Python gather 语义）。
func (g *GraphRetriever) BatchRetrieve(ctx context.Context, queries []string, topK int, opts ...RetrieveOption) ([][]common.RetrievalResult, error) {
	results := make([][]common.RetrievalResult, len(queries))
	var gg errgroup.Group
	for i, query := range queries {
		i, query := i, query
		gg.Go(func() error {
			ret, err := g.Retrieve(gctx0(ctx), query, topK, nil, "", opts...)
			if err != nil {
				return err
			}
			results[i] = ret
			return nil
		})
	}
	if err := gg.Wait(); err != nil {
		return nil, err
	}
	return results, nil
}

// RetrieveSearchResults 返回 nil（对齐 Python 基类空方法体 None）。
func (g *GraphRetriever) RetrieveSearchResults(context.Context, string, int, RetrievalMode, ...RetrieveOption) ([]common.SearchResult, error) {
	return nil, nil
}

// Close 关闭两个固定检索器（动态创建的不持有——对齐 Python 只关
// chunk_retriever/triple_retriever 两字段）。
// 两者都关，返回首个非 nil 错误（Python 串行 await，异常即中断后续；
// Go 侧同样按序调用，首错留给调用方判断）。
func (g *GraphRetriever) Close() error {
	var firstErr error
	if g.chunkRetriever != nil {
		if err := g.chunkRetriever.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if g.tripleRetriever != nil {
		if err := g.tripleRetriever.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// gctx0 BatchRetrieve 占位（裸 errgroup 直传 ctx）。
func gctx0(ctx context.Context) context.Context { return ctx }

// ensureModeAllowed mode 校验（Python _ensure_mode_allowed L269-285）。
// indexType ""（None）免检；未知 155203；不兼容 155204（allowed 清单
// sorted 逗号空格拼接）。
func (g *GraphRetriever) ensureModeAllowed(mode RetrievalMode) error {
	if g.indexType == "" {
		return nil // index_type 未注入时免检（上层保证）
	}
	allowed, ok := allowedModesForIndexType(g.indexType)
	if !ok {
		return exception.BuildError(
			exception.StatusRetrievalRetrieverIndexTypeNotSupport,
			exception.WithParam("error_msg", fmt.Sprintf("Unsupported index_type=%s", g.indexType)),
		)
	}
	if !allowed[mode] {
		sorted := make([]string, 0, len(allowed))
		for m := range allowed {
			sorted = append(sorted, string(m))
		}
		sort.Strings(sorted)
		return exception.BuildError(
			exception.StatusRetrievalRetrieverModeInvalid,
			exception.WithParam("error_msg", fmt.Sprintf("mode=%s is incompatible with index_type=%s; allowed modes: [%s]",
				mode, g.indexType, strings.Join(sorted, ", "))),
		)
	}
	return nil
}

// allowedModesForIndexType 对齐 Python _allowed_modes（L262-267）。
func allowedModesForIndexType(indexType string) (map[RetrievalMode]bool, bool) {
	switch indexType {
	case "vector":
		return map[RetrievalMode]bool{RetrievalModeVector: true}, true
	case "bm25":
		return map[RetrievalMode]bool{RetrievalModeSparse: true}, true
	case "hybrid":
		return map[RetrievalMode]bool{
			RetrievalModeVector: true, RetrievalModeSparse: true, RetrievalModeHybrid: true,
		}, true
	default:
		return nil, false
	}
}

// retrieverSupportsMode 对齐 Python _retriever_supports_mode（L287-302）：
// 类型 switch 三兄弟 + SupportedModesProvider 探测 + 兜底 true。
func (g *GraphRetriever) retrieverSupportsMode(r Retriever, mode RetrievalMode) bool {
	switch r.(type) {
	case *VectorRetriever:
		return mode == RetrievalModeVector
	case *SparseRetriever:
		return mode == RetrievalModeSparse
	case *HybridRetriever:
		return mode == RetrievalModeVector || mode == RetrievalModeSparse || mode == RetrievalModeHybrid
	}
	if sp, ok := r.(SupportedModesProvider); ok {
		for _, m := range sp.SupportedModes() {
			if m == mode {
				return true
			}
		}
		return false
	}
	return true
}

// retrieverTypeName 检索器类型名（Python __class__.__name__）。
func retrieverTypeName(r Retriever) string {
	return fmt.Sprintf("%T", r)
}

// truncateResults topk 截断（nil 不截断；Python fused[:topk] if topk）。
// Python if topk 为 truthiness 判断（0 视为未设不截断），Go 统一为
// *topk > 0 才截断（spec §8-10 偏差归档：两语言 0 语义对齐为不截断）。
func truncateResults(results []common.RetrievalResult, topk *int) []common.RetrievalResult {
	if topk == nil || *topk <= 0 {
		return results
	}
	if *topk < len(results) {
		return results[:*topk]
	}
	return results
}

// markTruncation 截断原因标记（31.5v 对齐 WeKnora truncation_reasons——
// stampSourceTriples 扩回 chunk 挂三元组溯源（检索测试面板"命中三元组"
// 展示消费）：expandedTriples 按 metadata chunk_id 分组，命中 chunk 的
// Annot.GraphSourceTriples 追加其锚定三元组的摘要
// {kind,subject,predicate,object}。chunk 自带行（融合的原 chunks 半区）
// 不打——只有经三元组扩回的命中才有溯源。
func stampSourceTriples(chunks []common.RetrievalResult, expandedTriples []common.RetrievalResult) {
	if len(chunks) == 0 || len(expandedTriples) == 0 {
		return
	}
	byChunk := make(map[string][]common.GraphTriple)
	for _, t := range expandedTriples {
		// 锚点键与 fetchChunks 同口径：优先 metadata.chunk_id（三元组建库
		// 时写入的源子 chunk id）；行 ChunkID 在 hybrid 模式=chroma 行主键，
		// 与 chunk 侧键对不上会导致溯源三元组恒空（2026-12-07 实测修复）
		anchor := t.ChunkID
		if mcid, ok := t.Metadata["chunk_id"].(string); ok && mcid != "" {
			anchor = mcid
		}
		if anchor == "" {
			continue
		}
		kind, _ := t.Metadata["kind"].(string)
		subject, _ := t.Metadata["title"].(string)
		predicate, _ := t.Metadata["type"].(string)
		object, _ := t.Metadata["description"].(string)
		if kind == "relationship" {
			subject, _ = t.Metadata["source"].(string)
			predicate, _ = t.Metadata["description"].(string)
			if strength, ok := t.Metadata["strength"].(float64); ok {
				predicate = fmt.Sprintf("strength %d", int(strength))
			}
			object, _ = t.Metadata["target"].(string)
		}
		// settle 边形态回落（2026-12-17：settle annotateEdge 平铺
		// subject/predicate/object——WK title/type/description 键全空导致
		// 溯源摘要恒空串；kind 空 + title 空判定为 settle 形态回落读取）
		if subject == "" && predicate == "" && object == "" {
			if s, ok := t.Metadata["subject"].(string); ok {
				subject = s
			}
			if p, ok := t.Metadata["predicate"].(string); ok {
				predicate = p
			}
			if o, ok := t.Metadata["object"].(string); ok {
				object = o
			}
			if kind == "" {
				kind = "settle_edge"
			}
		}
		byChunk[anchor] = append(byChunk[anchor], common.GraphTriple{
			Kind: kind, Subject: subject, Predicate: predicate, Object: object,
		})
	}
	stamped := 0
	unmatched := make([]string, 0)
	for i := range chunks {
		cid := chunks[i].ChunkID
		if cid == "" {
			cid, _ = chunks[i].Metadata["chunk_id"].(string)
		}
		tri, ok := byChunk[cid]
		if !ok {
			unmatched = append(unmatched, cid)
			continue
		}
		stamped++
		chunks[i].EnsureAnnot().GraphSourceTriples = append(
			chunks[i].EnsureAnnot().GraphSourceTriples, tri...)
	}
	if len(unmatched) > 0 {
		// 定位日志（不该为空）：锚定回捞行必然来自这些三元组的 chunk_id，
		// 配不上=锚点键两侧口径漂移（行主键 vs metadata.chunk_id）——现场
		// 排查锚点（同款先例：ENRICH_DEBUG）
		logger.Info(logComponent).
			Str("event_type", "GRAPH_STAMP_DEBUG").
			Int("expanded_triples", len(expandedTriples)).
			Int("chunks", len(chunks)).
			Int("stamped", stamped).
			Strs("unmatched_chunk_ids", unmatched).
			Msg("[graph] source-triple stamping missed rows (anchor key mismatch?)")
	}
}

// inheritHybridLegMarkers hybrid 双路标注继承（2026-12-10 检索测试徽标修复）：
// 图扩回 chunk 由 fetchChunks 按 ID 重捞，Annot 为空（无 legs/双路原始分）；
// RRFFusion 按 Text 键首见胜出且 newChunks 在前——扩回行与种子行文本相同时
// 会整体覆盖种子行的条目级命中标注，检索测试徽标退化为模式级"混合"、双路
// 原始分丢失。融合前按 Text 键把种子行的 Annot 并入扩回行（legs=命中来源、
// GraphExpanded=图召回路径，两维正交并存——2026-12-10 用户拍板语义）。
func inheritHybridLegMarkers(newChunks, seedChunks []common.RetrievalResult) {
	if len(newChunks) == 0 || len(seedChunks) == 0 {
		return
	}
	legsBy := make(map[string]*common.RetrievalAnnotations)
	for i := range seedChunks {
		r := &seedChunks[i]
		if r.Annot == nil || r.Annot.Legs == "" {
			continue
		}
		legsBy[strings.TrimSpace(r.Text)] = r.Annot
	}
	if len(legsBy) == 0 {
		return
	}
	inherited := 0
	for i := range newChunks {
		src, ok := legsBy[strings.TrimSpace(newChunks[i].Text)]
		if !ok {
			continue
		}
		inherited++
		newChunks[i].MergeAnnot(src)
	}
	if inherited > 0 {
		logger.Info(logComponent).
			Int("new_chunks", len(newChunks)).
			Int("inherited", inherited).
			Msg("[graph] hybrid leg markers inherited from seed chunks into expanded chunks")
	}
}

// markTruncation 截断原因标记（31.5v 对齐 WeKnora truncation_reasons——
// Annot 数组去重追加）。
func markTruncation(r *common.RetrievalResult, reason string) {
	if r == nil {
		return
	}
	a := r.EnsureAnnot()
	for _, have := range a.TruncationReasons {
		if have == reason {
			return
		}
	}
	a.TruncationReasons = append(a.TruncationReasons, reason)
}

// fetchTriples 按 chunk_id 反查三元组（Python _fetch_triples L598-680）。
func (g *GraphRetriever) fetchTriples(ctx context.Context, chunks []common.RetrievalResult, mode RetrievalMode) ([]common.RetrievalResult, error) {
	var chunkIDs []string
	for _, x := range chunks {
		if x.Metadata != nil {
			if cid, ok := x.Metadata["chunk_id"].(string); ok && cid != "" {
				chunkIDs = append(chunkIDs, cid)
			}
		}
	}
	if len(chunkIDs) == 0 {
		return nil, nil
	}

	tripleRetriever, err := g.GetRetrieverForMode(mode, false)
	if err != nil {
		return nil, err
	}

	vs, ok := tripleRetriever.(VectorStoreAccessor)
	if !ok {
		logger.Warn(logComponent).
			Msg("[graph] triple_retriever does not have vector_store, cannot fetch triples")
		return nil, nil
	}
	store := vs.VectorStore()
	if store == nil {
		logger.Warn(logComponent).
			Msg("[graph] Cannot fetch triples: missing client or collection_name")
		return nil, nil
	}
	// 共享 store 场景（动态腿经 collectionScopedRetriever 包装）显式切回
	// triple collection——collection 名是共享可变态，前序 chunk 腿的
	// Retrieve 已把它切走；下方 queryByFilter 直查不走 scoped 包装的
	// Retrieve 绑定，必须显式恢复（2026-12-07 实测：不恢复则 triple 直查
	// 落到 chunk collection，fetchChunks 再以 triple 名查询 → 三元组行被
	// 当作正文 chunk 召回）
	if sc, ok := tripleRetriever.(*collectionScopedRetriever); ok {
		sc.store.SetCollectionName(sc.name)
	}
	// ChromaBleveStore（chroma+Bleve 组合存储）解包到 chroma 向量半边——
	// 组合类型不参与下方具体类型断言分发（default 分支会把 chroma 域整库
	// 降级为"Unsupported client type"，图谱扩展在 chroma 业务库下成死路）
	if bs, ok := store.(*vector_store.ChromaBleveStore); ok {
		store = bs.Inner()
	}

	// store 具体类型断言分发（Python isinstance(client, MilvusClient)/
	// _is_chroma_client 的 store 层等价物，spec §3.6）
	var items []fetchItem
	switch s := store.(type) {
	case *vector_store.MilvusVectorStore:
		client, err := s.Client(ctx)
		if err != nil {
			return nil, err
		}
		collectionName := s.CollectionName()
		if collectionName == "" {
			logger.Warn(logComponent).
				Msg("[graph] Cannot fetch triples: missing client or collection_name")
			return nil, nil
		}
		escaped := make([]string, len(chunkIDs))
		for i, cid := range chunkIDs {
			escaped[i] = fmt.Sprintf("%q", cid)
		}
		filterExpr := fmt.Sprintf("chunk_id IN [%s]", strings.Join(escaped, ", "))
		items, err = queryByFilterMilvus(ctx, client, collectionName, filterExpr, graphFetchLimit)
		if err != nil {
			logger.Warn(logComponent).Err(err).
				Msg("[graph] Failed to fetch triples for chunks")
			return nil, nil
		}
	case *vector_store.ChromaVectorStore:
		client := s.Client()
		collectionName := s.CollectionName()
		if collectionName == "" {
			logger.Warn(logComponent).
				Msg("[graph] Cannot fetch triples: missing client or collection_name")
			return nil, nil
		}
		where := chromav2.InString("chunk_id", chunkIDs...)
		items, err = queryByFilterChroma(ctx, client, collectionName, where, graphFetchLimit)
		if err != nil {
			// Python _query_by_filter_chroma 整体 try/except 吞错返回 []
			logger.Warn(logComponent).Err(err).
				Msg("[graph] Chroma query failed")
			return nil, nil
		}
	default:
		logger.Warn(logComponent).
			Msg("[graph] Unsupported client type in fetch_for_chunks")
		return nil, nil
	}

	// _fetch_triples 归一化：chunk_id 回落空串（Python L670 metadata.get("chunk_id", "")）
	return fetchItemsToRetrievalResults(items, ""), nil
}

// fetchChunks 按 chunk_id 正查 chunk（Python _fetch_chunks L682-781）。
func (g *GraphRetriever) fetchChunks(ctx context.Context, triples []common.RetrievalResult, mode RetrievalMode) ([]common.RetrievalResult, error) {
	// 三元组→源 chunk 锚定取 metadata.chunk_id（三元组建库时写的就是源子
	// chunk id，graph_knowledge_base.py L155 同款；父块 id 只在 rerank 后
	// FilterTopK 父块槽折叠阶段才涉及）。2026-12-07 实测修复：hybrid 模式
	// 检索行 ChunkID=chroma 行主键（uuid，spec 决策 7），不是源 chunk id——
	// 直接用它锚定必然查空（additional_chunks=0，图扩展徽标永不生效）。
	// Python 上游 hybrid 同款取错（hybrid_retriever.py L126 result.id），
	// 经用户确认按 metadata 语义修正，偏差登记 spec 已知偏差。
	chunkIDSet := make(map[string]struct{})
	for _, node := range triples {
		cid := node.ChunkID
		if mcid, ok := node.Metadata["chunk_id"].(string); ok && mcid != "" {
			cid = mcid
		}
		if cid != "" {
			chunkIDSet[cid] = struct{}{}
		}
	}
	if len(chunkIDSet) == 0 {
		return nil, nil
	}

	chunkRetriever, err := g.GetRetrieverForMode(mode, true)
	if err != nil {
		return nil, err
	}

	vs, ok := chunkRetriever.(VectorStoreAccessor)
	if !ok {
		logger.Warn(logComponent).
			Msg("[graph] chunk_retriever does not have vector_store, cannot fetch chunks")
		return nil, nil
	}
	store := vs.VectorStore()
	if store == nil {
		logger.Warn(logComponent).
			Msg("[graph] Cannot fetch chunks: missing client or collection_name")
		return nil, nil
	}
	// 共享 store 场景显式切回 chunk collection（fetchTriples 同款——seed
	// triple 检索/beam 扩展已把共享 store 切到 triple collection，不恢复则
	// fetchChunk 按 chunk_id 过滤查的是 triple 表 → 三元组行文本被当正文
	// chunk 召回，2026-12-07 实测）
	if sc, ok := chunkRetriever.(*collectionScopedRetriever); ok {
		sc.store.SetCollectionName(sc.name)
	}
	// ChromaBleveStore 解包到 chroma 向量半边（fetchTriples 同款——组合类型
	// 落入 fetchChunk default 分支会把逐 chunk 回捞整批打空）
	if bs, ok := store.(*vector_store.ChromaBleveStore); ok {
		store = bs.Inner()
	}

	// 逐 chunk_id 并发 fetch（Python gather 全启动 + fetchChunk 内部吞错
	// 返回 None；Go 裸 errgroup 语义同构——吞错分支不返回 error）
	chunkIDs := make([]string, 0, len(chunkIDSet))
	for cid := range chunkIDSet {
		chunkIDs = append(chunkIDs, cid)
	}
	results := make([]*common.RetrievalResult, len(chunkIDs))
	var gg errgroup.Group
	for i, cid := range chunkIDs {
		i, cid := i, cid
		gg.Go(func() error {
			result, err := g.fetchChunk(ctx, store, cid)
			if err != nil {
				// Python fetch_chunk except 返回 None（L746-749 warn）
				logger.Warn(logComponent).Err(err).
					Str("chunk_id", cid).
					Msg("[graph] Failed to query chunk")
				return nil
			}
			results[i] = result
			return nil
		})
	}
	if err := gg.Wait(); err != nil {
		return nil, err
	}

	var chunks []common.RetrievalResult
	missed := make([]string, 0)
	for i, r := range results {
		if r != nil {
			chunks = append(chunks, *r)
		} else {
			missed = append(missed, chunkIDs[i])
		}
	}
	if len(missed) > 0 {
		// 定位日志（不该查空）：chunk collection 按 chunk_id 直查常态必有行，
		// 查空=行 id 与台账错位 / collection 绑定漂移 / shim 异常——现场排查锚点
		collName := ""
		if cn, ok := store.(interface{ CollectionName() string }); ok {
			collName = cn.CollectionName()
		}
		logger.Info(logComponent).
			Str("event_type", "GRAPH_ANCHOR_DEBUG").
			Str("collection", collName).
			Int("requested", len(chunkIDs)).
			Strs("missed_chunk_ids", missed).
			Msg("[graph] chunk anchoring missed rows (not found by chunk_id)")
	}
	return chunks, nil
}

// fetchChunk 单 chunk 查询（Python fetch_chunk L728-768：吞错返回 nil）。
func (g *GraphRetriever) fetchChunk(ctx context.Context, store vector_store.VectorStore, chunkID string) (*common.RetrievalResult, error) {
	switch s := store.(type) {
	case *vector_store.MilvusVectorStore:
		client, err := s.Client(ctx)
		if err != nil {
			return nil, err
		}
		filterExpr := fmt.Sprintf("chunk_id == %q", chunkID)
		items, err := queryByFilterMilvus(ctx, client, s.CollectionName(), filterExpr, 1)
		if err != nil {
			return nil, err
		}
		if len(items) == 0 {
			return nil, nil
		}
		// chunk_id 回落查询值（Python L766 metadata.get("chunk_id", chunk_id)）
		results := fetchItemsToRetrievalResults(items[:1], chunkID)
		return &results[0], nil
	case *vector_store.ChromaVectorStore:
		where := chromav2.EqString("chunk_id", chunkID)
		items, err := queryByFilterChroma(ctx, s.Client(), s.CollectionName(), where, 1)
		if err != nil {
			return nil, err
		}
		if len(items) == 0 {
			return nil, nil
		}
		results := fetchItemsToRetrievalResults(items[:1], chunkID)
		return &results[0], nil
	default:
		logger.Warn(logComponent).
			Msg("[graph] Unsupported client type in fetch_chunk")
		return nil, nil
	}
}
