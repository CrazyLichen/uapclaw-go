// GraphKnowledgeBase 图增强知识库实现：写侧双索引（chunk + triple），
// 读侧图检索（GraphRetriever）。文件职责见 knowledgebase/doc.go。
package knowledgebase

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/query"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/indexer"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/processor/chunker"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/retriever"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/vector_store"
)

// ──────────────────────────── 结构体 ────────────────────────────

// GraphKnowledgeBase 图增强知识库（13.28）。
// 在 SimpleKnowledgeBase 的双索引能力之上加图检索：写侧 use_graph 时抽取
// 三元组建 kb_{id}_triples 索引，读侧懒创建 GraphRetriever 走 beam search
// 图检索。对外仍是 KnowledgeBase 接口，上层按 use_graph 二选一。
// Python: openjiuwen/core/retrieval/graph_knowledge_base.py (GraphKnowledgeBase)
type GraphKnowledgeBase struct {
	// BaseKnowledgeBase 共享基座（指针嵌入，13.27 先例）
	*BaseKnowledgeBase
	// chunkRetriever 固定 chunk 检索器（nil = 由 GraphRetriever 动态创建）
	chunkRetriever retriever.Retriever
	// tripleRetriever 固定三元组检索器（nil = 动态创建）
	tripleRetriever retriever.Retriever
	// graphRetriever 图检索器（nil = 待懒创建）
	graphRetriever retriever.Retriever
	// entityStore 实体池独立 collection 存储（kb_{id}_entities）——实体行与
	// 三元组行物理隔离（2026-12-07：同库混行曾致 beam search 候选解析炸链
	// 降级，见 purgeLegacyEntityRows 注释）。nil = 实体池读写不可用（报错）。
	entityStore vector_store.VectorStore
	// relationStore 关系独立 collection 存储（kb_{id}_relations，LightRAG
	// relationships_vdb 对应物——OneHop 策略 global 路与邻边查询入口）。
	// nil = 关系行读写不可用（OneHop 策略降级 beam）
	relationStore vector_store.VectorStore
	// purgeOnce 遗留实体行清理的一次性闸（每实例一次）
	purgeOnce sync.Once
	// graphMu 懒创建并发保护；读路径同样持锁（13.27 §13-1 先例）
	graphMu sync.Mutex
}

// collectionNameSwitcher 可变 collection 绑定的 store（retriever 包
// collectionNameSetter 同款窄接口；VectorStore 接口面无此方法，测试 fake
// 不必实现）。
type collectionNameSwitcher interface {
	CollectionName() string
	SetCollectionName(name string)
}

// purgeLegacyEntityRows 清理历史混写的实体行（一次性，软失败：清理失败仅
// Warn 不阻断——检索侧 beam search 对缺 triple 元数据的种子行走防御路径，
// 仅候选路径炸链；清理不可用时行为退化到修复前，不新增故障面）。
// 扫描范围：实体行可能落到的全部历史 collection——正文 chunk collection
// （chroma 有 kb_x / kb_x_chunks 两种历史命名）与 triple collection。
// entityStore 已指向独立 collection，不在扫描范围。
func (g *GraphKnowledgeBase) purgeLegacyEntityRows(ctx context.Context) {
	store := g.vectorStore
	if store == nil {
		return
	}
	var scanNames []string
	switch store.(type) {
	case *vector_store.SQLiteVectorStore:
		scanNames = []string{"kb_" + g.config.KBID, g.tripleCollectionName()}
	default:
		scanNames = []string{"kb_" + g.config.KBID, "kb_" + g.config.KBID + "_chunks", g.tripleCollectionName()}
	}
	purged := 0
	for _, name := range scanNames {
		exists, err := store.TableExists(ctx, name)
		if err != nil || !exists {
			continue
		}
		if !g.purgeCollectionLegacyEntities(ctx, store, name) {
			continue
		}
		purged++
	}
	if purged > 0 {
		logger.Info(logComponent).Str("kb_id", g.config.KBID).
			Int("collections", purged).
			Msg("[graph] purged legacy entity rows from chunk/triple collections")
	}
}

// purgeCollectionLegacyEntities 清理单个 collection 内的历史实体行。
// 枚举与删除必须在同一 collection 绑定下完成（store 的 collectionName 是
// 可变态，sqlite/chroma 的 Delete 均按当前绑定落库）。返回是否发生删除。
func (g *GraphKnowledgeBase) purgeCollectionLegacyEntities(ctx context.Context,
	store vector_store.VectorStore, name string) bool {
	switch s := store.(type) {
	case *vector_store.ChromaBleveStore:
		inner := s.Inner()
		cur := inner.CollectionName()
		inner.SetCollectionName(name)
		ids, err := inner.IDsByMetadataKey(ctx, "entity_kind")
		if err != nil {
			inner.SetCollectionName(cur)
			logger.Warn(logComponent).Str("kb_id", g.config.KBID).
				Str("collection", name).Err(err).
				Msg("[graph] chroma legacy entity scan failed")
			return false
		}
		if len(ids) == 0 {
			inner.SetCollectionName(cur)
			return false
		}
		// 内层保持目标绑定（inner.Delete 按当前绑定落库），外层 Delete 连带
		// 清 bleve 倒排半边（chroma-only 删除会留倒排残影）
		_, delErr := s.Delete(ctx, ids, nil)
		inner.SetCollectionName(cur)
		if delErr != nil {
			logger.Warn(logComponent).Str("kb_id", g.config.KBID).
				Str("collection", name).Err(delErr).
				Msg("[graph] legacy entity rows delete failed")
			return false
		}
		return true
	case *vector_store.ChromaVectorStore:
		cur := s.CollectionName()
		s.SetCollectionName(name)
		defer s.SetCollectionName(cur)
		ids, err := s.IDsByMetadataKey(ctx, "entity_kind")
		if err != nil {
			logger.Warn(logComponent).Str("kb_id", g.config.KBID).
				Str("collection", name).Err(err).
				Msg("[graph] chroma legacy entity scan failed")
			return false
		}
		if len(ids) == 0 {
			return false
		}
		if _, err := s.Delete(ctx, ids, nil); err != nil {
			logger.Warn(logComponent).Str("kb_id", g.config.KBID).
				Str("collection", name).Err(err).
				Msg("[graph] legacy entity rows delete failed")
			return false
		}
		return true
	case *vector_store.SQLiteVectorStore:
		cur := s.CollectionName()
		s.SetCollectionName(name)
		defer s.SetCollectionName(cur)
		ids, err := s.IDsByMetadataKey(ctx, "entity_kind")
		if err != nil {
			logger.Warn(logComponent).Str("kb_id", g.config.KBID).
				Str("collection", name).Err(err).
				Msg("[graph] sqlite legacy entity scan failed")
			return false
		}
		if len(ids) == 0 {
			return false
		}
		if _, err := s.Delete(ctx, ids, nil); err != nil {
			logger.Warn(logComponent).Str("kb_id", g.config.KBID).
				Str("collection", name).Err(err).
				Msg("[graph] legacy entity rows delete failed")
			return false
		}
		return true
	default:
		// milvus 等未装配 provider（factory 侧 store 为 nil，检索测试不支持）
		logger.Warn(logComponent).Str("kb_id", g.config.KBID).
			Str("collection", name).
			Msg("[graph] legacy entity purge unsupported for provider, skipped")
		return false
	}
}

// chromaLegacyEntityIDs chroma 半边实体行枚举（切至目标 collection 扫描后恢复）。
func (g *GraphKnowledgeBase) chromaLegacyEntityIDs(ctx context.Context,
	vs *vector_store.ChromaVectorStore, name string) []string {
	cur := vs.CollectionName()
	vs.SetCollectionName(name)
	defer vs.SetCollectionName(cur)
	ids, err := vs.IDsByMetadataKey(ctx, "entity_kind")
	if err != nil {
		logger.Warn(logComponent).Str("kb_id", g.config.KBID).
			Str("collection", name).Err(err).
			Msg("[graph] chroma legacy entity scan failed")
		return nil
	}
	return ids
}

// retrieveViaSimpleKB 回落路径：现构造 SimpleKB 委托（Python 每次新建、不缓存）。
// 两处保真：不传 extractor（GraphKB 独有字段）；不传 strict_validation
// （Python 不传 → SimpleKB 恒为 true）。传原始 config（可能为 nil），由
// SimpleKB 自己做 nil→默认回落。
func (g *GraphKnowledgeBase) retrieveViaSimpleKB(ctx context.Context, query string,
	config *common.RetrievalConfig, opts ...KBOption) ([]common.RetrievalResult, error) {
	base, err := NewSimpleKnowledgeBase(g.config, nil,
		WithVectorStore(g.vectorStore),
		WithEmbedModel(g.embedModel),
		WithParser(g.parser),
		WithChunker(g.chunker),
		WithIndexManager(g.indexManager),
		WithLLMClient(g.llmClient),
	)
	if err != nil {
		return nil, err
	}
	return base.Retrieve(ctx, query, config, opts...)
}

// TriplesToTextChunks 三元组转 TextChunk（图索引的写入形态）。
// metadata 先展开 triple.metadata 再覆写 triple / chunk_index / chunk_id：
// 后两键是 13.23 graph_fetch 读侧回链原始分块（metadata["doc_id"] /
// metadata["chunk_id"]）的契约，缺一个键图扩展就断链。
// triple 用 json.Marshal（紧凑）而非 Python json.dumps 的 ", " 形态，
// 语义等价、字节不同（spec §8-2）。
// Python: add_documents L144-158
// AddTripleIndex 显式落三元组边（31.8 决议 10 勘误：Settle 一次 LLM 抽取产出
// 五项（含三元组），写入实例 extractor=nil 不触发 AddDocuments 内部分支——
// 三元组由调用方经本方法落库）。复刻 AddDocuments triples 分支步骤：
// TriplesToTextChunks → BuildIndex(kb_{id}_triples)；use_caption_for_images
// 硬编码 true（与 chunk 索引不对称，内部分支同款）。
func (g *GraphKnowledgeBase) AddTripleIndex(ctx context.Context, triples []common.Triple) error {
	if len(triples) == 0 {
		return nil
	}
	if g.indexManager == nil {
		return exception.BuildError(exception.StatusRetrievalKbIndexManagerNotFound,
			exception.WithMsg("add_triple_index requires index_manager"))
	}
	tripleConfig := common.IndexConfig{
		IndexName:           "kb_" + g.config.KBID + "_triples",
		IndexType:           g.config.IndexType,
		UseCaptionForImages: true,
	}
	tripleChunks := TriplesToTextChunks(triples)
	databaseName := vectorStoreDatabaseName(g.vectorStore)
	success, err := g.indexManager.BuildIndex(ctx, tripleChunks, tripleConfig, g.embedModel,
		indexer.WithIndexExtra("database_name", databaseName))
	if err != nil {
		return err
	}
	if !success {
		return exception.BuildError(exception.StatusRetrievalKbChunkIndexBuildExecutionError,
			exception.WithMsg("Failed to build triple index"))
	}
	logger.Info(logComponent).Int("triple_chunk_count", len(tripleChunks)).
		Msg("Built triple index with triples")
	// LightRAG merge_nodes_and_edges 对应物：实体/关系 KV Profiling 行落库
	// （OneHop 策略读侧入口；软失败不阻断三元组索引主流程——spec §三）
	if uerr := g.upsertGraphEntityRelationRows(ctx, triples); uerr != nil {
		logger.Warn(logComponent).Err(uerr).
			Msg("upsert entity/relation rows failed, one-hop strategy may see stale data")
	}
	return nil
}

// SearchTriples triples collection caption 语义查询（31.8 settle 归一/查边消费
// 单点：装配层 Lookup/Neighbor 闭包经本方法查询——embed+过滤，不需要独立检索器）。
// filters 为 metadata 标量等值条件（query.EqMap 折叠），nil 表示无过滤。
// 显式绑定 triple collection：共享 store 的 collection 绑定是可变态（前序
// 图检索路径会切走绑定，2026-12-07 fetchTriples 显式恢复同一问题域），
// 查询前切至 triple collection、结束后恢复。
func (g *GraphKnowledgeBase) SearchTriples(ctx context.Context, queryText string,
	topK int, filters map[string]any) ([]common.SearchResult, error) {
	if g.embedModel == nil || g.vectorStore == nil {
		return nil, exception.BuildError(exception.StatusRetrievalKbIndexManagerNotFound,
			exception.WithMsg("search_triples requires embed_model and vector_store"))
	}
	vec, err := g.embedModel.EmbedQuery(ctx, queryText)
	if err != nil {
		return nil, err
	}
	var expr query.QueryExpr
	if len(filters) > 0 {
		expr = query.EqMap(filters)
	}
	// collectionNameSetter 断言（retriever.GetRetrieverForMode 同款，接口面
	// 无此方法——spec §8-9）：可变绑定 store 才切 triple collection，结束后
	// 恢复原绑定；不可变绑定（测试 fake 等）原样查询
	if sw, ok := g.vectorStore.(collectionNameSwitcher); ok {
		cur := sw.CollectionName()
		sw.SetCollectionName(g.tripleCollectionName())
		defer sw.SetCollectionName(cur)
	}
	return g.vectorStore.Search(ctx, vec, topK, expr)
}

// SearchEntities 实体池语义查询（归档增强：实体归一专用——实体名单独嵌入，
// 消除整条边 caption 对单实体比对的维度稀释）。实体行走独立 collection
// （kb_{id}_entities，与三元组行物理隔离），kind 空 = 不过滤侧别
// （独立 collection 内全是实体行，不再需要 entity_kind_exists 存在性 hack）。
func (g *GraphKnowledgeBase) SearchEntities(ctx context.Context, queryText string,
	topK int, kind string) ([]common.SearchResult, error) {
	if g.embedModel == nil || g.entityStore == nil {
		return nil, exception.BuildError(exception.StatusRetrievalKbIndexManagerNotFound,
			exception.WithMsg("search_entities requires embed_model and entity_store"))
	}
	vec, err := g.embedModel.EmbedQuery(ctx, queryText)
	if err != nil {
		return nil, err
	}
	var expr query.QueryExpr
	if kind != "" {
		expr = query.EqMap(map[string]any{"entity_kind": kind})
	}
	return g.entityStore.Search(ctx, vec, topK, expr)
}

// UpsertEntities 实体池写入（幂等：ID=entity:{kind}:{name}——同名实体重复
// 归档覆盖不重复插；text=实体名单独嵌入，归一比对维度=实体 vs 实体）。
// 写入独立 entity collection（首写触发一次遗留实体行清理，兜住历史混行）。
func (g *GraphKnowledgeBase) UpsertEntities(ctx context.Context, kind, name string) error {
	if g.embedModel == nil || g.entityStore == nil {
		return exception.BuildError(exception.StatusRetrievalKbIndexManagerNotFound,
			exception.WithMsg("upsert_entities requires embed_model and entity_store"))
	}
	if name == "" || kind == "" {
		return nil
	}
	g.purgeOnce.Do(func() { g.purgeLegacyEntityRows(context.Background()) })
	vec, err := g.embedModel.EmbedQuery(ctx, name)
	if err != nil {
		return err
	}
	// chroma 契约：自定义 metadata 必须嵌在行 "metadata" 键下（addBatch 只
	// 读取 node[metadataField]——顶层自定义键会被静默丢弃）
	row := map[string]any{
		"id":        "entity:" + kind + ":" + name,
		"content":   name,
		"embedding": vec,
		"metadata":  map[string]any{"entity_kind": kind, "name": name},
	}
	return g.entityStore.Add(ctx, []map[string]any{row})
}

// graphEntityAgg 单实体的跨三元组聚合态（LightRAG merge_nodes_and_edges
// 单次调用内聚合；跨调用合并语义偏差见 spec §五-4/§五-7）。
type graphEntityAgg struct {
	name         string
	entityType   string
	descriptions []string // 出现序去重
	sourceIds    []string // 出现序去重
}

// graphRelationAgg 单关系的跨三元组聚合态。
type graphRelationAgg struct {
	src, tgt     string
	keywords     []string // 谓词出现序去重（LightRAG keywords 契约）
	descriptions []string
	sourceIds    []string
}

// upsertGraphEntityRelationRows LightRAG merge_nodes_and_edges 的写侧对应物：
// 三元组聚合为实体行/关系行，分别嵌入落 kb_{id}_entities / kb_{id}_relations
// （OneHop 策略读侧入口）。行内容/元数据键与 LightRAG entity_vdb /
// relationships_vdb 记录逐字对齐：
//   - entity 行 content = "{entity_name}\n{description}"，metadata =
//     entity_name/entity_type/source_id/file_path
//   - relation 行 content = "{keywords}\t{src}\n{tgt}\n{description}"，
//     metadata = src_id/tgt_id/source_id/content/keywords/description/weight/file_path
//
// 行 id 对齐 LightRAG compute_mdhash_id："ent-"+md5(entity_name) /
// "rel-"+md5(src+tgt)（upsert 幂等键）。entity_store / relation_store 缺失
// 即跳过（策略读侧同步降级，不报错——装配是渐进的）。
func (g *GraphKnowledgeBase) upsertGraphEntityRelationRows(ctx context.Context, triples []common.Triple) error {
	if g.embedModel == nil || (g.entityStore == nil && g.relationStore == nil) {
		return nil
	}
	entities := make(map[string]*graphEntityAgg)
	relations := make(map[string]*graphRelationAgg)
	for i := range triples {
		t := &triples[i]
		chunkID := metaString(t.Metadata, "chunk_id")
		desc := metaString(t.Metadata, "description")
		entityType := metaString(t.Metadata, "entity_type")
		if entityType == "" {
			entityType = metaString(t.Metadata, "type")
		}
		// 实体聚合（UNKNOWN 占位不投票——LightRAG type_votes 语义收窄）
		if ea, ok := entities[t.Subject]; ok {
			appendUnique(&ea.descriptions, desc)
			appendUnique(&ea.sourceIds, chunkID)
			if ea.entityType == "" && entityType != "" && entityType != "UNKNOWN" {
				ea.entityType = entityType
			}
		} else {
			entities[t.Subject] = &graphEntityAgg{
				name: t.Subject, entityType: entityType,
				descriptions: dedupeStrs([]string{desc}),
				sourceIds:    dedupeStrs([]string{chunkID}),
			}
		}
		if ea, ok := entities[t.Object]; ok {
			appendUnique(&ea.descriptions, desc)
			appendUnique(&ea.sourceIds, chunkID)
		} else {
			entities[t.Object] = &graphEntityAgg{
				name:         t.Object,
				descriptions: dedupeStrs([]string{desc}),
				sourceIds:    dedupeStrs([]string{chunkID}),
			}
		}
		// 关系聚合（谓词=keywords 契约；偏差 §五-4：谓词即主题词）
		key := t.Subject + "\x00" + t.Object
		ra, ok := relations[key]
		if !ok {
			ra = &graphRelationAgg{src: t.Subject, tgt: t.Object}
			relations[key] = ra
		}
		appendUnique(&ra.keywords, t.Predicate)
		appendUnique(&ra.descriptions, desc)
		appendUnique(&ra.sourceIds, chunkID)
	}

	// 实体行落库（chroma 契约：自定义 metadata 嵌行 "metadata" 键——
	// UpsertEntities 同款）
	if g.entityStore != nil {
		rows := make([]map[string]any, 0, len(entities))
		for _, ea := range entities {
			description := g.mergeDescriptions("entity", ea.name, ea.descriptions)
			content := ea.name + "\n" + description
			vec, err := g.embedModel.EmbedQuery(ctx, content)
			if err != nil {
				return err
			}
			rows = append(rows, map[string]any{
				"id":        computeVdbID("ent-", ea.name),
				"content":   content,
				"embedding": vec,
				"metadata": map[string]any{
					"entity_name": ea.name,
					"entity_type": ea.entityType,
					"description": description,
					"source_id":   strings.Join(ea.sourceIds, graphFieldSepKnowledge),
					"file_path":   "",
				},
			})
		}
		if len(rows) > 0 {
			if err := g.entityStore.Add(ctx, rows); err != nil {
				return err
			}
		}
	}

	// 关系行落库
	if g.relationStore != nil {
		rows := make([]map[string]any, 0, len(relations))
		for _, ra := range relations {
			keywords := strings.Join(ra.keywords, graphFieldSepKnowledge)
			description := g.mergeDescriptions("relationship", ra.src+"-"+ra.tgt, ra.descriptions)
			content := keywords + "\t" + ra.src + "\n" + ra.tgt + "\n" + description
			vec, err := g.embedModel.EmbedQuery(ctx, content)
			if err != nil {
				return err
			}
			rows = append(rows, map[string]any{
				"id":        computeVdbID("rel-", ra.src+ra.tgt),
				"content":   content,
				"embedding": vec,
				"metadata": map[string]any{
					"src_id":      ra.src,
					"tgt_id":      ra.tgt,
					"source_id":   strings.Join(ra.sourceIds, graphFieldSepKnowledge),
					"content":     content,
					"keywords":    keywords,
					"description": description,
					"weight":      1.0,
					"file_path":   "",
				},
			})
		}
		if len(rows) > 0 {
			if err := g.relationStore.Add(ctx, rows); err != nil {
				return err
			}
		}
	}
	logger.Info(logComponent).
		Int("entities", len(entities)).
		Int("relations", len(relations)).
		Msg("Upserted entity/relation profiling rows")
	return nil
}

// mergeDescriptions 聚合描述合并（LightRAG _summarize_descriptions 短列表
// 退出分支对应物）：条数 < defaultForceLLMSummaryOnMerge 时拼接去重返回
// （无 LLM 调用）；达阈值且 llmClient 可用时走 LLM 摘要（spec §五-4 回收：
// 2026-12-12 补齐 _summarize_descriptions 等价物）；LLM 失败回落拼接）。
// descriptionType: "entity" / "relationship"（提示词槽位）。
func (g *GraphKnowledgeBase) mergeDescriptions(descriptionType, name string, descriptions []string) string {
	if len(descriptions) == 0 {
		return name
	}
	if len(descriptions) < defaultForceLLMSummaryOnMerge || g.BaseKnowledgeBase == nil || g.llmClient == nil {
		joined := strings.Join(descriptions, "\n")
		if joined == "" {
			return name
		}
		return joined
	}
	// LightRAG _summarize_descriptions 的 JSON 行渲染形态（每条一行 JSON）
	lines := make([]string, 0, len(descriptions))
	for _, desc := range descriptions {
		b, err := json.Marshal(map[string]string{"description": desc})
		if err != nil {
			continue
		}
		lines = append(lines, string(b))
	}
	prompt := strings.NewReplacer(
		"{summary_length}", fmt.Sprintf("%d", defaultSummaryMaxTokens),
		"{language}", defaultSummaryLanguage,
		"{description_type}", descriptionType,
		"{description_name}", name,
		"{description_list}", strings.Join(lines, "\n"),
	).Replace(summarizeDescriptionsPrompt)
	resp, err := g.llmClient.Invoke(context.Background(),
		model_clients.NewMessagesParam(llmschema.NewUserMessage(prompt)),
		model_clients.WithInvokeTemperature(0.0))
	if err != nil || resp == nil {
		logger.Warn(logComponent).Err(err).
			Str("description_type", descriptionType).Str("name", name).
			Msg("description summarize LLM failed, fallback to joined descriptions")
		return strings.Join(descriptions, "\n")
	}
	summary := strings.TrimSpace(resp.Content.Text())
	if summary == "" {
		return strings.Join(descriptions, "\n")
	}
	logger.Info(logComponent).
		Str("description_type", descriptionType).Str("name", name).
		Int("description_count", len(descriptions)).
		Msg("Merged descriptions via LLM summary")
	return summary
}

// ──────────────────────────── 常量 ────────────────────────────
// graphFieldSepKnowledge 本文件写侧使用的 source_id 分隔符（与 retriever 包
// graphFieldSep 同值——常量下沉 common 会牵动 13.23 契约面，本批登记：
// 两处字面量须同改，spec §五-8）。
const graphFieldSepKnowledge = "<SEP>"

// ──────────────────────────── 全局变量 ────────────────────────────
// 编译期断言：GraphKnowledgeBase 完整实现 KnowledgeBase 接口。
var _ KnowledgeBase = (*GraphKnowledgeBase)(nil)

// ──────────────────────────── 导出函数 ────────────────────────────
// NewGraphKnowledgeBase 构造图增强知识库。
// chunk/triple 检索器为显式参数（Python 子类特有字段的直译），其余组件经
// KnowledgeBaseOption 透传基座，构造期配置一致性校验随之继承。
// Python: GraphKnowledgeBase.__init__
func NewGraphKnowledgeBase(config common.KnowledgeBaseConfig,
	chunkRetriever, tripleRetriever retriever.Retriever,
	opts ...KnowledgeBaseOption) (*GraphKnowledgeBase, error) {
	base, err := NewBaseKnowledgeBase(config, opts...)
	if err != nil {
		return nil, err
	}
	return &GraphKnowledgeBase{
		BaseKnowledgeBase: base,
		chunkRetriever:    chunkRetriever,
		tripleRetriever:   tripleRetriever,
	}, nil
}

// AttachWriterComponents settle 写入组件后置注入（Python kb.chunker = c /
// kb.index_manager = im 属性赋值对应物；工厂检索装配不含 chunker/indexManager——
// 构造期注入会触发 store/indexer database_name 构造校验，factory indexer 的
// database_name 为惰性 per-call extra（AddDocuments/AddTripleIndex 调用时携带），
// 后置注入绕开构造校验——31.8 沉淀写入必需）
func (g *GraphKnowledgeBase) AttachWriterComponents(c chunker.Chunker, im indexer.Indexer) {
	g.chunker = c
	g.indexManager = im
}

// SetGraphRetriever 注入图检索器（Python kb.graph_retriever = r 的显式对应物）。
// 传 nil 表示复位：下次 Retrieve 重新懒创建（Python 赋 None 同义）。
func (g *GraphKnowledgeBase) SetGraphRetriever(r retriever.Retriever) {
	g.graphMu.Lock()
	defer g.graphMu.Unlock()
	g.graphRetriever = r
}

// SetEntityStore 注入实体池独立 collection 存储（kb_{id}_entities）。
// 工厂构造期调用（AttachWriterComponents 先例：GraphKB 特有字段不走基座
// option 面）。nil 合法（milvus 等未装配 provider）——实体池读写显式报错。
func (g *GraphKnowledgeBase) SetEntityStore(vs vector_store.VectorStore) {
	g.entityStore = vs
}

// SetRelationStore 注入关系独立 collection 存储（kbadmin 装配，OneHop
// 策略消费；2026-12-11 LightRAG 复刻 spec §二）。
func (g *GraphKnowledgeBase) SetRelationStore(vs vector_store.VectorStore) {
	g.relationStore = vs
}

// AddDocuments 添加文档（写 chunk 索引；use_graph 时另写 triple 索引）。
// Python: graph_knowledge_base.py add_documents
func (g *GraphKnowledgeBase) AddDocuments(ctx context.Context, documents []reranker.Document,
	opts ...KBOption) ([]string, error) {
	_ = opts
	if g.chunker == nil {
		return nil, exception.BuildError(
			exception.StatusRetrievalKbChunkerNotFound,
			exception.WithMsg("chunker is required for add_documents"))
	}
	if g.indexManager == nil {
		return nil, exception.BuildError(
			exception.StatusRetrievalKbIndexManagerNotFound,
			exception.WithMsg("index_manager is required for add_documents"))
	}
	if g.strictValidation && g.vectorStore != nil {
		if err := g.vectorStore.CheckVectorField(); err != nil {
			return nil, err
		}
	}

	for i := range documents {
		if strings.TrimSpace(documents[i].ID) == "" {
			documents[i].ID = uuid.NewString()
		}
	}

	chunks, err := g.chunker.ChunkDocuments(ctx, documents)
	if err != nil {
		return nil, err
	}
	logger.Info(logComponent).
		Int("document_count", len(documents)).
		Int("chunk_count", len(chunks)).
		Msg("Chunked documents into chunks")

	databaseName := vectorStoreDatabaseName(g.vectorStore)

	chunkConfig := common.IndexConfig{
		IndexName:           "kb_" + g.config.KBID + "_chunks",
		IndexType:           g.config.IndexType,
		UseCaptionForImages: g.config.UseCaptionForImages,
	}
	success, err := g.indexManager.BuildIndex(ctx, chunks, chunkConfig, g.embedModel,
		indexer.WithIndexExtra("database_name", databaseName))
	if err != nil {
		return nil, err
	}
	if !success {
		return nil, exception.BuildError(
			exception.StatusRetrievalKbChunkIndexBuildExecutionError,
			exception.WithMsg("Failed to build chunk index"))
	}

	if g.config.UseGraph && g.extractor != nil {
		logger.Info(logComponent).Msg("Extracting triples for graph index...")
		triples, err := g.extractor.Extract(ctx, chunks)
		if err != nil {
			return nil, err
		}
		if len(triples) > 0 {
			logger.Info(logComponent).Int("triple_count", len(triples)).Msg("Extracted triples")

			// 注意：use_caption_for_images 硬编码 true（与 chunk 索引不对称，
			// Python 真实行为：三元组是纯文本，恒走 text-only 嵌入路径）
			tripleConfig := common.IndexConfig{
				IndexName:           "kb_" + g.config.KBID + "_triples",
				IndexType:           g.config.IndexType,
				UseCaptionForImages: true,
			}
			tripleChunks := TriplesToTextChunks(triples)
			success, err := g.indexManager.BuildIndex(ctx, tripleChunks, tripleConfig, g.embedModel,
				indexer.WithIndexExtra("database_name", databaseName))
			if err != nil {
				return nil, err
			}
			if !success {
				return nil, exception.BuildError(
					exception.StatusRetrievalKbTripleIndexBuildExecutionError,
					exception.WithMsg("Failed to build triple index"))
			}
			logger.Info(logComponent).Int("triple_chunk_count", len(tripleChunks)).
				Msg("Built triple index with triples")
			// LightRAG merge_nodes_and_edges 对应物（AddTripleIndex 同款软失败）
			if uerr := g.upsertGraphEntityRelationRows(ctx, triples); uerr != nil {
				logger.Warn(logComponent).Err(uerr).
					Msg("upsert entity/relation rows failed, one-hop strategy may see stale data")
			}
		}
	}

	docIDs := make([]string, len(documents))
	for i := range documents {
		docIDs[i] = documents[i].ID
	}
	logger.Info(logComponent).Int("document_count", len(docIDs)).
		Msg("Successfully added documents to knowledge base")
	return docIDs, nil
}

// Retrieve 检索相关文档（use_graph 时走图检索，否则回落 SimpleKB）。
// use_graph 三层判定：retrieval_config.use_graph 为 true → 图；为 nil 时随
// config.use_graph；为 false 显式压过配置 → 回落。
// Python: graph_knowledge_base.py retrieve
func (g *GraphKnowledgeBase) Retrieve(ctx context.Context, query string,
	config *common.RetrievalConfig, opts ...KBOption) ([]common.RetrievalResult, error) {
	retrievalConfig := config
	if retrievalConfig == nil {
		retrievalConfig = defaultRetrievalConfig()
	}

	useGraph := (retrievalConfig.UseGraph != nil && *retrievalConfig.UseGraph) ||
		(retrievalConfig.UseGraph == nil && g.config.UseGraph)
	if !useGraph {
		return g.retrieveViaSimpleKB(ctx, query, config, opts...)
	}

	gret, err := g.ensureGraphRetriever()
	if err != nil {
		return nil, err
	}
	mode := resolveRetrievalMode(g.config.IndexType)

	r := gret
	if retrievalConfig.Agentic {
		r, err = wrapAgenticRetriever(g.llmClient, gret, opts...)
		if err != nil {
			return nil, err
		}
	}

	res, err := r.Retrieve(ctx, query, retrievalConfig.TopK, retrievalConfig.ScoreThreshold, mode,
		retriever.WithSparseScoreThresholdOf(retrievalConfig.SparseScoreThreshold),
		retriever.WithRetrieveFilters(retrievalConfig.Filters),
		retriever.WithRetrieveGraphExpansion(retrievalConfig.GraphExpansion),
		retriever.WithRetrieveGraphStrategy(retrievalConfig.GraphStrategy),
		retriever.WithRetrieveGraphKeywordExtraction(retrievalConfig.GraphKeywordExtraction),
		retriever.WithRetrieveGraphRelatedHops(retrievalConfig.GraphRelatedHops))
	if err != nil {
		return nil, err
	}
	// 31.5c：图路径出口与回落路径统一编排（31.5w：search → expansion merge →
	// dedupe → rerank → parent expansion → filter top_k 对齐 WeKnora chat
	// pipeline；原 31.5c parent→rerank 顺序与 31.5o 口径相反，随编排统一修正）
	// 2026-12-10：gq 归并与回落路径同语义（换回正文/多源合并；问题文本捕获
	// 在富化前）
	useGQ := retrievalConfig.UseGeneratedQuestions == nil || *retrievalConfig.UseGeneratedQuestions
	res = mergeGeneratedQuestions(res, useGQ)
	res = enrichStage(ctx, g.enrichProvider, res)
	pipeline := &RetrievePipeline{
		Rerank:      g.config.Rerank,
		Parent:      g.parentProvider,
		KeywordOnly: g,
	}
	return RunRetrievePipeline(ctx, pipeline, query, retrievalConfig, res), nil
}

// RetrieveKeywordOnly 仅关键词检索（31.5w：查询扩展变体检索能力——
// GraphKB 与 SimpleKB 同语义，sparse 检索器直接建在共享向量库上；不做
// enrich/rerank/父块回捞——扩展结果由编排层与主检索结果合并后统一处理）
func (g *GraphKnowledgeBase) RetrieveKeywordOnly(ctx context.Context, query string, topK int, threshold *float64) ([]common.RetrievalResult, error) {
	sr := retriever.NewSparseRetriever(g.vectorStore)
	return sr.Retrieve(ctx, query, topK, threshold, retriever.RetrievalModeSparse)
}

// DeleteDocuments 删除文档（chunk 索引必删；use_graph 时另删 triple 索引）。
// triple 删除返回值 false 只 Warn 不影响总结果（Python 真实行为）；
// DeleteIndex 返回 error 仍冒泡（Python 无 try/except）。
// Python: graph_knowledge_base.py delete_documents
func (g *GraphKnowledgeBase) DeleteDocuments(ctx context.Context, docIDs []string,
	opts ...KBOption) (bool, error) {
	_ = opts
	if g.indexManager == nil {
		return false, exception.BuildError(
			exception.StatusRetrievalKbIndexManagerNotFound,
			exception.WithMsg("index_manager is required for delete_documents"))
	}
	if g.strictValidation && g.vectorStore != nil {
		if err := g.vectorStore.CheckVectorField(); err != nil {
			return false, err
		}
	}

	chunkIndexName := "kb_" + g.config.KBID + "_chunks"
	tripleIndexName := "kb_" + g.config.KBID + "_triples"

	success := true
	for _, docID := range docIDs {
		result, err := g.indexManager.DeleteIndex(ctx, docID, chunkIndexName)
		if err != nil {
			return false, err
		}
		if !result {
			success = false
		}
	}

	if g.config.UseGraph {
		for _, docID := range docIDs {
			result, err := g.indexManager.DeleteIndex(ctx, docID, tripleIndexName)
			if err != nil {
				return false, err
			}
			if !result {
				// triple 删除失败不影响总结果（Python 仅 warning）
				logger.Warn(logComponent).Str("doc_id", docID).Msg("Failed to delete triples")
			}
		}
	}
	return success, nil
}

// UpdateDocuments 更新文档（先删后加）。
// Python: graph_knowledge_base.py update_documents
func (g *GraphKnowledgeBase) UpdateDocuments(ctx context.Context, documents []reranker.Document,
	opts ...KBOption) ([]string, error) {
	if g.strictValidation && g.vectorStore != nil {
		if err := g.vectorStore.CheckVectorField(); err != nil {
			return nil, err
		}
	}
	docIDs := make([]string, len(documents))
	for i := range documents {
		docIDs[i] = documents[i].ID
	}
	if _, err := g.DeleteDocuments(ctx, docIDs); err != nil {
		return nil, err
	}
	return g.AddDocuments(ctx, documents, opts...)
}

// GetStatistics 获取知识库统计信息（11 键，triple_index_info 恒存在）。
// Python: graph_knowledge_base.py get_statistics
func (g *GraphKnowledgeBase) GetStatistics(ctx context.Context) (map[string]any, error) {
	chunkIndexName := "kb_" + g.config.KBID + "_chunks"
	tripleIndexName := "kb_" + g.config.KBID + "_triples"

	if g.indexManager == nil {
		return map[string]any{
			"kb_id":        g.config.KBID,
			"index_exists": false,
		}, nil
	}

	chunkInfo, err := g.indexManager.GetIndexInfo(ctx, chunkIndexName)
	if err != nil {
		return nil, err
	}
	var tripleInfo map[string]any
	if g.config.UseGraph {
		tripleInfo, err = g.indexManager.GetIndexInfo(ctx, tripleIndexName)
		if err != nil {
			return nil, err
		}
	}

	return map[string]any{
		"kb_id":               g.config.KBID,
		"index_type":          string(g.config.IndexType),
		"use_graph":           g.config.UseGraph,
		"chunk_index_info":    chunkInfo,
		"triple_index_info":   tripleInfo,
		"has_parser":          g.parser != nil,
		"has_chunker":         g.chunker != nil,
		"has_extractor":       g.extractor != nil,
		"has_embed_model":     g.embedModel != nil,
		"has_vector_store":    g.vectorStore != nil,
		"has_graph_retriever": g.hasGraphRetriever(),
	}, nil
}

// Close 关闭知识库（基座组件 + 三个检索器，顺序字面）。
// 注意：GraphRetriever.Close 内部已关闭固定 chunk/triple 检索器，这里再关
// 一遍是 Python 真实行为（重复关闭照复刻，spec §6.1）；主链路两字段恒 nil，
// 仅显式注入固定检索器时才会重复关闭底层 store。
// Python: graph_knowledge_base.py close
func (g *GraphKnowledgeBase) Close() error {
	firstErr := g.BaseKnowledgeBase.Close()

	g.graphMu.Lock()
	graph, chunk, triple := g.graphRetriever, g.chunkRetriever, g.tripleRetriever
	g.graphMu.Unlock()

	for _, r := range []retriever.Retriever{graph, chunk, triple} {
		if err := g.maybeClose(r); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// RetrieveMultiGraphKB 跨图知识库检索，返回去重排序后的文本列表。
// 纯委托 13.27 聚合函数（Python L353-360 同样两行）。
// Python: graph_knowledge_base.py retrieve_multi_graph_kb
func RetrieveMultiGraphKB(ctx context.Context, kbs []KnowledgeBase,
	query string, config *common.RetrievalConfig, topK *int) []string {
	return RetrieveMultiKB(ctx, kbs, query, config, topK)
}

// RetrieveMultiGraphKBWithSource 跨图知识库检索，返回带来源信息的结果。
// Python: graph_knowledge_base.py retrieve_multi_graph_kb_with_source
func RetrieveMultiGraphKBWithSource(ctx context.Context, kbs []KnowledgeBase,
	query string, config *common.RetrievalConfig, topK *int) ([]common.MultiKBRetrievalResult, error) {
	return RetrieveMultiKBWithSource(ctx, kbs, query, config, topK)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// hasGraphRetriever 图检索器是否已创建（持锁读，避免与懒创建竞态）。
func (g *GraphKnowledgeBase) hasGraphRetriever() bool {
	g.graphMu.Lock()
	defer g.graphMu.Unlock()
	return g.graphRetriever != nil
}

// ensureGraphRetriever 取图检索器，nil 时持锁懒创建。
// 六个 WithGraph* 选项与 SetIndexType 注入此前零生产调用，13.28 首次接线。
// 读路径同样持锁（Go 内存模型下锁外读属数据竞争，13.27 §13-1 先例）。
func (g *GraphKnowledgeBase) ensureGraphRetriever() (retriever.Retriever, error) {
	g.graphMu.Lock()
	defer g.graphMu.Unlock()
	if g.graphRetriever != nil {
		return g.graphRetriever, nil
	}
	if g.vectorStore == nil {
		return nil, exception.BuildError(
			exception.StatusRetrievalKbVectorStoreNotFound,
			exception.WithMsg("vector_store is required for graph retrieval"))
	}

	// 腿 collection 命名按 provider 语义分派（31.5 修复：sqlite 表名 =
	// {collection}_chunks，腿 collection 须为 kb_x / kb_x_triples；chroma
	// collection 名 == 索引名维持原命名）。此前统一用 chroma 命名，sqlite
	// 双腿动态切换后检索全空——13.28 潜伏缺陷，31.5 真实检索首次暴露。
	chunkCollection := g.chunkCollectionName()
	tripleCollection := g.tripleCollectionName()
	// 遗留实体行清理（一次性）：实体行曾与三元组/正文行混写同 collection，
	// beam search 候选解析遇实体行（无 triple 元数据）必炸链降级——独立
	// entity collection 落地后历史行仍留在旧 collection，检索前清掉
	g.purgeOnce.Do(func() { g.purgeLegacyEntityRows(context.Background()) })
	gret := retriever.NewGraphRetriever(
		retriever.WithGraphChunkRetriever(g.chunkRetriever),
		retriever.WithGraphTripleRetriever(g.tripleRetriever),
		retriever.WithGraphVectorStore(g.vectorStore),
		retriever.WithGraphEmbedModel(g.embedModel),
		retriever.WithGraphChunkCollection(chunkCollection),
		retriever.WithGraphTripleCollection(tripleCollection),
		// OneHop 策略入口（2026-12-11 LightRAG 复刻 spec §二）：实体/关系
		// 独立 collection + 关键词抽取 LLM（nil = 策略内降级 query 全文直查）
		retriever.WithGraphEntityStore(g.entityStore),
		retriever.WithGraphRelationStore(g.relationStore),
		retriever.WithGraphLLMClient(g.llmClient),
	)
	// 注入 index_type：GraphRetriever 的 mode 校验与 AgenticRetriever 的
	// defaultMode 推导都读它。
	// 直接调用而非 IndexTypeCarrier 断言：gret 的静态类型就是
	// *retriever.GraphRetriever，必然实现该方法，断言恒真属死分支。
	// Python 侧 self.graph_retriever.index_type = ... 是动态属性赋值，
	// Go 的对应物就是静态方法调用。
	gret.SetIndexType(string(g.config.IndexType))
	g.graphRetriever = gret
	return gret, nil
}

// chunkCollectionName chunk 腿 collection 命名（sqlite 表名 = {collection}_chunks
// 须为 kb_x；chroma collection 名 == 索引名 kb_x_chunks——31.5 分派语义）。
func (g *GraphKnowledgeBase) chunkCollectionName() string {
	if _, isSQLite := g.vectorStore.(*vector_store.SQLiteVectorStore); isSQLite {
		return "kb_" + g.config.KBID
	}
	return "kb_" + g.config.KBID + "_chunks"
}

// tripleCollectionName triple 腿 collection 命名（各 provider 同名 kb_x_triples）。
func (g *GraphKnowledgeBase) tripleCollectionName() string {
	return "kb_" + g.config.KBID + "_triples"
}

// EntityCollectionName 实体池独立 collection 命名（工厂构造 entity store
// 与 GraphKB 内部注释共用单一事实源）。
func EntityCollectionName(kbID string) string {
	return "kb_" + kbID + "_entities"
}

// RelationCollectionName 关系独立 collection 命名（LightRAG relationships_vdb
// 对应物；工厂构造 relation store 共用单一事实源）。
func RelationCollectionName(kbID string) string {
	return "kb_" + kbID + "_relations"
}

// TriplesToTextChunks 把三元组转成可入库的文本块（LightRAG 实体关系描述对应物），
// 原三元组元数据整体保留进块 metadata。
func TriplesToTextChunks(triples []common.Triple) []common.TextChunk {
	chunks := make([]common.TextChunk, 0, len(triples))
	for i, t := range triples {
		meta := make(map[string]any, len(t.Metadata)+3)
		for k, v := range t.Metadata {
			meta[k] = v
		}
		tripleJSON, _ := json.Marshal([]string{t.Subject, t.Predicate, t.Object})
		meta["triple"] = string(tripleJSON)
		meta["chunk_index"] = i
		meta["chunk_id"] = metaString(t.Metadata, "chunk_id")

		chunks = append(chunks, common.TextChunk{
			ID:       uuid.NewString(),
			Text:     t.Subject + " " + t.Predicate + " " + t.Object,
			DocID:    metaString(t.Metadata, "doc_id"),
			Metadata: meta,
		})
	}
	return chunks
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// metaString 从元数据取字符串值，缺失或非 string 收窄空串。
// Python 侧 pydantic 对非 str 会抛 ValidationError；Go 收窄（偏差 §8-3，
// 13.25 §8-7 先例）。
func metaString(meta map[string]any, key string) string {
	if meta == nil {
		return ""
	}
	if s, ok := meta[key].(string); ok {
		return s
	}
	return ""
}

// computeVdbID LightRAG compute_mdhash_id 对应物：prefix + md5hex(content)
// （哈希前缀与上游一致；哈希输入为 id 字符串本身）。
func computeVdbID(prefix, content string) string {
	sum := md5.Sum([]byte(content))
	return prefix + hex.EncodeToString(sum[:])
}

// appendUnique 出现序去重追加（空串跳过）。
func appendUnique(dst *[]string, v string) {
	if v == "" {
		return
	}
	for _, have := range *dst {
		if have == v {
			return
		}
	}
	*dst = append(*dst, v)
}

// dedupeStrs 出现序去重（含空串剔除）。
func dedupeStrs(items []string) []string {
	out := make([]string, 0, len(items))
	for _, v := range items {
		appendUnique(&out, v)
	}
	return out
}
