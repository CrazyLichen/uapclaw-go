// LightRAG 一跳扩展策略（OneHopStrategy）：一比一复刻 lightrag/operate.py
// kg_query 检索链的 Go 侧实现。
// 结构映射见 docs/superpowers/specs/2026-12-11-lightrag-onehop-graph-strategy-design.md
// §二（逐函数对照）与 §五（偏差登记：图存储→实体/关系向量 collection、
// 邻边查询→关系库语义检索近似、度数→局部命中行数）。
//
// 链路（operate.py 函数名 → 本文件函数名）：
//
//	extract_keywords_only        → extractKeywordsFromQuery
//	_parse_keywords_payload      → parseKeywordsPayload
//	_get_node_data               → getEntityData
//	_find_most_related_edges_from_entities → findMostRelatedEdgesFromEntities
//	_get_edge_data               → getEdgeData
//	_find_most_related_entities_from_relationships → entitiesFromEdges
//	_find_related_text_unit_from_entities   → findRelatedTextUnitFromEntities
//	_find_related_text_unit_from_relations  → findRelatedTextUnitFromRelations
//	pick_by_weighted_polling     → pickByWeightedPolling
//	pick_by_vector_similarity    → pickByVectorSimilarity
//	_vector_chunk_quota          → vectorChunkQuota
//
// 文件目录：
//
//	（见 retriever/doc.go）
package retriever

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/utils"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/vector_store"
)

// ──────────────────────────── 常量 ────────────────────────────

// rowGetter 按 id 批量取行（SQLiteVectorStore.Get 等价能力；VECTOR 选择法
// 取 chunk 向量 / chunk 文本经此，chroma/milvus 无此能力走降级路径）。
type rowGetter interface {
	Get(ctx context.Context, ids []string) ([]map[string]any, error)
}

// graphEntityInfo 实体检索中间态（LightRAG node_datas + entities_with_chunks
// 合并形态）。
type graphEntityInfo struct {
	// name 实体名（LightRAG entity_name）
	name string
	// description 实体描述（vdb 行 content 第二行；LightRAG description）
	description string
	// sourceIds 锚定 chunk id 列表（vdb 行 source_id 按 GRAPH_FIELD_SEP 切分）
	sourceIds []string
	// score 向量命中分
	score float64
}

// graphEdgeInfo 关系边中间态（LightRAG all_edges_data 形态）。
type graphEdgeInfo struct {
	// src / tgt 端点实体名（vdb 行 src_id / tgt_id）
	src, tgt string
	// keywords 关系主题关键词（LightRAG keywords）
	keywords string
	// description 关系描述
	description string
	// weight 权重（LightRAG weight，缺省 1.0）
	weight float64
	// sourceIds 锚定 chunk id 列表
	sourceIds []string
	// degree 局部度数（spec §五-2 偏差：邻边命中行数近似全图度数）
	degree int
	// score 向量命中分（global 路直接命中时有值）
	score float64
}

// chunkGroup chunk 选择法的分组形态（LightRAG entities_with_chunks 元素）。
type chunkGroup struct {
	// key 分组键（实体名或 src→tgt）
	key string
	// sortedChunks 按出现次数降序排序后的 chunk id（LightRAG sorted_chunks）
	sortedChunks []string
}

// ──────────────────────────── 非导出函数（检索链） ────────────────────────────

// Expand OneHop 策略主链（复刻 kg_query 的 local+global 两路检索与 chunk
// 回链选择；mode 语义由 chunk 腿承担，本策略恒做 local+global 并集——
// spec §五-5）。
// 步骤：①关键词抽取（LLM 或降级）②local：实体库命中→邻边→实体 chunk 组
// ③global：关系库命中→边→关系 chunk 组④chunk 选择（VECTOR/WEIGHT）
// ⑤按 id 取 chunk 行⑥与种子 chunks RRF 融合、徽标与截断。
func (s *OneHopStrategy) Expand(ctx context.Context, query string, chunks, triples []common.RetrievalResult,
	topk *int, mode RetrievalMode, opts ...RetrieveOption) ([]common.RetrievalResult, error) {
	if s.g.entityStore == nil || s.g.relationStore == nil || s.g.embedModel == nil {
		// 策略前置件缺失：降级 beam 路径（warn 提示装配缺口）
		logger.Warn(logComponent).
			Bool("entity_store", s.g.entityStore != nil).
			Bool("relation_store", s.g.relationStore != nil).
			Bool("embed_model", s.g.embedModel != nil).
			Msg("[graph-onehop] required stores not configured, fallback to beam expansion")
		return (&BeamSearchStrategy{g: s.g}).Expand(ctx, query, chunks, triples, topk, mode, opts...)
	}
	k := defaultGraphFallbackTopK
	if topk != nil && *topk > 0 {
		k = *topk
	}

	// ①关键词抽取（extract_keywords_only；LLM 缺失/失败降级 query 全文——spec §五-3）
	hl, ll := s.keywordsForQuery(ctx, query)

	// ②local 路（_get_node_data + _find_most_related_edges_from_entities）
	localQuery := strings.Join(ll, ", ")
	if localQuery == "" {
		localQuery = query // LightRAG 空 keywords 强制回落原文（kg_query L 分支同构）
	}
	entities, err := s.getEntityData(ctx, localQuery, k)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("[graph-onehop] entity search failed")
		entities = nil
	}
	// ②' chunk 锚定实体起点（2026-12-13 增强项，beam「chunk 锚定反查」的
	// onehop 等价物）：种子 chunk 文本反查实体库，命中实体并入起点集——
	// 修复纯关键词入口在字面相似度弱时全空的断链
	anchored := s.anchoredEntities(ctx, chunks, k)
	entities = mergeEntitiesByName(entities, anchored)

	edges := s.findMostRelatedEdgesFromEntities(ctx, entities)

	// ③global 路（_get_edge_data）
	globalQuery := strings.Join(hl, ", ")
	if globalQuery == "" {
		globalQuery = localQuery
	}
	globalEdges := s.getEdgeData(ctx, globalQuery, k)
	edges = mergeEdges(edges, globalEdges)

	// ③' 可选二跳（2026-12-13 增强项，用户拍板）：命中边的对端实体（不在
	// 起点集）再扩一阶邻边——onehop 固定一跳的深度增强；relatedHops=1（默认）
	// 保持 LightRAG 原路径不变
	if s.relatedHops >= 2 {
		hop2Entities := oppositeEntities(edges, entities)
		if len(hop2Entities) > 0 {
			edges2 := s.findMostRelatedEdgesFromEntities(ctx, hop2Entities)
			edges = mergeEdges(edges, edges2)
			logger.Info(logComponent).
				Int("hop2_entities", len(hop2Entities)).
				Int("hop2_edges", len(edges2)).
				Msg("[graph-onehop] second hop expansion done")
		}
	}

	// ④chunk 选择（_find_related_text_unit_from_entities / _relations；
	// 关系路排除实体路已交付 chunk——LightRAG chunk_tracking 语义）
	entitiesWithChunks := groupsFromEntities(entities)
	relationsWithChunks := groupsFromEdges(edges)
	tracking := make(map[string]struct{})
	entityChunkIDs := s.selectChunksForGroups(ctx, query, entitiesWithChunks, k, tracking)
	relationChunkIDs := s.selectChunksForGroups(ctx, query, relationsWithChunks, k, tracking)

	// ⑤按 id 取 chunk 行（LightRAG text_chunks_db.get_by_ids；仅 "content"
	// 存在的行有效——缺行跳过同构）
	selected := dedupePreserveOrder(append(entityChunkIDs, relationChunkIDs...))
	logger.Info(logComponent).
		Int("entities", len(entities)).
		Int("edges", len(edges)).
		Int("entity_chunks", len(entityChunkIDs)).
		Int("relation_chunks", len(relationChunkIDs)).
		Int("selected", len(selected)).
		Msg("[graph-onehop] chunk selection done")

	newChunks, err := s.fetchChunkRows(ctx, selected)
	if err != nil {
		logger.Warn(logComponent).Err(err).
			Msg("[graph-onehop] chunk fetch failed, returning seed chunks")
		newChunks = nil
	}

	// ⑥融合（RRF k=60 与 beam 路径同款；扩回行打图扩展徽标）
	if len(newChunks) == 0 {
		return truncateResults(chunks, topk), nil
	}
	for i := range newChunks {
		newChunks[i].EnsureAnnot().GraphExpanded = true
	}
	inheritHybridLegMarkers(newChunks, chunks)
	fused := utils.RRFFusion([][]common.RetrievalResult{newChunks, chunks}, 60)
	if topk != nil && *topk > 0 && len(fused) > *topk {
		for i := range fused {
			markTruncation(&fused[i], "max_chunks")
		}
	}
	return truncateResults(fused, topk), nil
}

// keywordsForQuery 关键词抽取（extract_keywords_only 的策略侧收窄：无
// hashing_kv 缓存段；解析失败 Warn 降级空列表——调用方以 query 全文兜底）。
func (s *OneHopStrategy) keywordsForQuery(ctx context.Context, query string) (hl, ll []string) {
	if s.llm == nil {
		return nil, nil
	}
	prompt := renderKeywordsExtractionPrompt(query, defaultSummaryLanguage)
	resp, err := s.llm.Invoke(ctx,
		model_clients.NewMessagesParam(llmschema.NewUserMessage(prompt)),
		model_clients.WithInvokeTemperature(0.0))
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("[graph-onehop] keyword extraction LLM invoke failed")
		return nil, nil
	}
	if resp == nil {
		return nil, nil
	}
	ok, h, l := parseKeywordsPayload(resp.Content.Text())
	if !ok {
		logger.Warn(logComponent).Msg("[graph-onehop] keyword payload invalid, fallback to raw query")
		return nil, nil
	}
	return h, l
}

// ──────────────────────────── 枚举 ────────────────────────────
// keywordExtractor 关键词抽取 LLM 依赖（窄接口：retriever 作为使用方依赖
// 协作方能力，规则 10 允许的依赖倒置方向）。
type keywordExtractor = model_clients.BaseModelClient

// ──────────────────────────── 常量 ────────────────────────────
const (
	// graphFieldSep LightRAG GRAPH_FIELD_SEP（constants.py L59，source_id
	// 多 chunk 锚点分隔符）
	graphFieldSep = "<SEP>"
	// defaultRelatedChunkNumber LightRAG DEFAULT_RELATED_CHUNK_NUMBER（constants.py L73）
	defaultRelatedChunkNumber = 5
	// defaultKGChunkPickMethod LightRAG DEFAULT_KG_CHUNK_PICK_METHOD（constants.py L74）
	defaultKGChunkPickMethod = "VECTOR"
	// chunkPickMethodVector / chunkPickMethodWeight LightRAG 两种 chunk 选择法
	chunkPickMethodVector = "VECTOR"
	chunkPickMethodWeight = "WEIGHT"
	// oneHopRelationLimit 关系库邻边查询单实体上限（_relation_candidate_limit
	// 的 store 无 rank 能力替代——每实体取关系库语义检索 top 条，spec §五-2）
	oneHopRelationLimit = 30
)

// ──────────────────────────── 非导出函数 ────────────────────────────
// parseKeywordsPayload _parse_keywords_payload 的 Go 侧：容错提取首个 JSON
// 对象并解析两键（数组内非 string 元素收窄丢弃——pydantic ValidationError
// 的 Go 收窄等价，spec §五登记同 §13.25 §8-7 先例）。
func parseKeywordsPayload(text string) (bool, []string, []string) {
	start := strings.Index(text, "{")
	end := strings.LastIndex(text, "}")
	if start < 0 || end <= start {
		return false, nil, nil
	}
	var payload struct {
		HighLevel []any `json:"high_level_keywords"`
		LowLevel  []any `json:"low_level_keywords"`
	}
	if err := json.Unmarshal([]byte(text[start:end+1]), &payload); err != nil {
		return false, nil, nil
	}
	return true, anySliceToStrings(payload.HighLevel), anySliceToStrings(payload.LowLevel)
}

// getEntityData _get_node_data：实体库语义检索 topK → 实体信息（行 metadata
// 契约见 knowledgebase 写侧 upsertEntityRows）。
func (s *OneHopStrategy) getEntityData(ctx context.Context, query string, topK int) ([]graphEntityInfo, error) {
	vec, err := s.g.embedModel.EmbedQuery(ctx, query)
	if err != nil {
		return nil, err
	}
	rows, err := s.g.entityStore.Search(ctx, vec, topK, nil)
	if err != nil {
		return nil, err
	}
	entities := make([]graphEntityInfo, 0, len(rows))
	for _, r := range rows {
		name, _ := r.Metadata["entity_name"].(string)
		if name == "" {
			name = strings.TrimSpace(r.Text)
		}
		if name == "" {
			continue
		}
		entities = append(entities, graphEntityInfo{
			name:        name,
			description: metaStr(r.Metadata, "description"),
			sourceIds:   splitSourceIds(r.Metadata),
			score:       r.Score,
		})
	}
	logger.Info(logComponent).
		Int("query", len(query)).
		Int("top_k", topK).
		Int("entities", len(entities)).
		Msg("[graph-onehop] entity search done")
	return entities, nil
}

// anchoredEntities chunk 锚定实体起点：取种子 chunk 前 2 条的正文反查
// 实体库（beam「chunk 锚定反查三元组」的实体侧等价物——关键词入口在字面
// 相似度弱时可能全空，种子 chunk 的实体锚定保住链路）。失败/空回落 nil。
func (s *OneHopStrategy) anchoredEntities(ctx context.Context, chunks []common.RetrievalResult, k int) []graphEntityInfo {
	if len(chunks) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(chunks))
	merged := make([]graphEntityInfo, 0, k)
	for i, c := range chunks {
		if i >= 2 { // 只锚定前 2 条种子——每条一次嵌入调用，控制延迟
			break
		}
		text := c.Text
		if len(text) > 500 {
			text = text[:500]
		}
		if strings.TrimSpace(text) == "" {
			continue
		}
		anchors, err := s.getEntityData(ctx, text, k)
		if err != nil {
			logger.Warn(logComponent).Err(err).
				Int("seed_index", i).
				Msg("[graph-onehop] anchored entity search failed")
			continue
		}
		for _, e := range anchors {
			if _, dup := seen[e.name]; dup {
				continue
			}
			seen[e.name] = struct{}{}
			merged = append(merged, e)
		}
	}
	return merged
}

// mergeEntitiesByName 实体集合并（按 name 去重，保留先入者——关键词命中
// 优先于锚定命中）。
func mergeEntitiesByName(base, extra []graphEntityInfo) []graphEntityInfo {
	if len(extra) == 0 {
		return base
	}
	seen := make(map[string]struct{}, len(base)+len(extra))
	for _, e := range base {
		seen[e.name] = struct{}{}
	}
	for _, e := range extra {
		if _, dup := seen[e.name]; dup {
			continue
		}
		seen[e.name] = struct{}{}
		base = append(base, e)
	}
	return base
}

// oppositeEntities 命中边的对端实体（不在起点集者）——二跳扩展的入口集。
func oppositeEntities(edges []graphEdgeInfo, start []graphEntityInfo) []graphEntityInfo {
	inStart := make(map[string]struct{}, len(start))
	for _, e := range start {
		inStart[e.name] = struct{}{}
	}
	seen := make(map[string]struct{}, len(edges)*2)
	out := make([]graphEntityInfo, 0, len(edges)*2)
	for _, edge := range edges {
		for _, name := range []string{edge.src, edge.tgt} {
			if name == "" {
				continue
			}
			if _, skip := inStart[name]; skip {
				continue
			}
			if _, dup := seen[name]; dup {
				continue
			}
			seen[name] = struct{}{}
			out = append(out, graphEntityInfo{name: name})
		}
	}
	return out
}

// findMostRelatedEdgesFromEntities _find_most_related_edges_from_entities：
// 每实体在关系库按实体名语义检索邻边（spec §五-2 偏差：图邻接→关系库检索
// 近似），端点含该实体的行保留；(degree, weight) 降序排序对齐 LightRAG。
func (s *OneHopStrategy) findMostRelatedEdgesFromEntities(ctx context.Context, entities []graphEntityInfo) []graphEdgeInfo {
	byPair := make(map[string]*graphEdgeInfo)
	for _, ent := range entities {
		rows := s.searchRelationsByText(ctx, ent.name, oneHopRelationLimit)
		for i := range rows {
			e := &rows[i]
			if e.src != ent.name && e.tgt != ent.name {
				continue
			}
			key := e.src + "\x00" + e.tgt
			if exist, ok := byPair[key]; ok {
				exist.degree++
				continue
			}
			e.degree = 1
			byPair[key] = e
		}
	}
	edges := make([]graphEdgeInfo, 0, len(byPair))
	for _, e := range byPair {
		edges = append(edges, *e)
	}
	sort.SliceStable(edges, func(i, j int) bool {
		if edges[i].degree != edges[j].degree {
			return edges[i].degree > edges[j].degree
		}
		return edges[i].weight > edges[j].weight
	})
	return edges
}

// getEdgeData _get_edge_data：关系库按高层关键词语义检索（global 路）。
func (s *OneHopStrategy) getEdgeData(ctx context.Context, query string, topK int) []graphEdgeInfo {
	vec, err := s.g.embedModel.EmbedQuery(ctx, query)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("[graph-onehop] relation embed failed")
		return nil
	}
	rows, err := s.g.relationStore.Search(ctx, vec, topK, nil)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("[graph-onehop] relation search failed")
		return nil
	}
	edges := make([]graphEdgeInfo, 0, len(rows))
	for _, r := range rows {
		src, _ := r.Metadata["src_id"].(string)
		tgt, _ := r.Metadata["tgt_id"].(string)
		if src == "" || tgt == "" {
			continue
		}
		weight := 1.0
		if w, ok := r.Metadata["weight"].(float64); ok {
			weight = w
		}
		edges = append(edges, graphEdgeInfo{
			src: src, tgt: tgt,
			keywords:    metaStr(r.Metadata, "keywords"),
			description: metaStr(r.Metadata, "description"),
			weight:      weight,
			sourceIds:   splitSourceIds(r.Metadata),
			score:       r.Score,
		})
	}
	return edges
}

// searchRelationsByText 实体名 → 关系库语义检索（邻边近似查询）。
func (s *OneHopStrategy) searchRelationsByText(ctx context.Context, text string, topK int) []graphEdgeInfo {
	vec, err := s.g.embedModel.EmbedQuery(ctx, text)
	if err != nil {
		return nil
	}
	rows, err := s.g.relationStore.Search(ctx, vec, topK, nil)
	if err != nil {
		return nil
	}
	edges := make([]graphEdgeInfo, 0, len(rows))
	for _, r := range rows {
		src, _ := r.Metadata["src_id"].(string)
		tgt, _ := r.Metadata["tgt_id"].(string)
		if src == "" || tgt == "" {
			continue
		}
		weight := 1.0
		if w, ok := r.Metadata["weight"].(float64); ok {
			weight = w
		}
		edges = append(edges, graphEdgeInfo{
			src: src, tgt: tgt,
			keywords:    metaStr(r.Metadata, "keywords"),
			description: metaStr(r.Metadata, "description"),
			weight:      weight,
			sourceIds:   splitSourceIds(r.Metadata),
			score:       r.Score,
		})
	}
	return edges
}

// groupsFromEntities 实体 → chunk 分组（_find_related_text_unit_from_entities
// Step 1；source_id 切分 GRAPH_FIELD_SEP）。
func groupsFromEntities(entities []graphEntityInfo) []chunkGroup {
	groups := make([]chunkGroup, 0, len(entities))
	for _, ent := range entities {
		if len(ent.sourceIds) == 0 {
			continue
		}
		groups = append(groups, chunkGroup{key: ent.name, sortedChunks: ent.sourceIds})
	}
	return groups
}

// groupsFromEdges 边 → chunk 分组（_find_related_text_unit_from_relations Step 1）。
func groupsFromEdges(edges []graphEdgeInfo) []chunkGroup {
	groups := make([]chunkGroup, 0, len(edges))
	for _, e := range edges {
		if len(e.sourceIds) == 0 {
			continue
		}
		groups = append(groups, chunkGroup{key: e.src + "→" + e.tgt, sortedChunks: e.sourceIds})
	}
	return groups
}

// selectChunksForGroups chunk 选择主流程（_find_related_text_unit_from_entities
// Step 2-4：跨组去重保首见 → 组内按出现次数排序 → VECTOR/WEIGHT 选择法 →
// tracking 记录已交付 chunk——关系路排除实体路已交付）。
func (s *OneHopStrategy) selectChunksForGroups(ctx context.Context, query string,
	groups []chunkGroup, k int, tracking map[string]struct{}) []string {
	if len(groups) == 0 {
		return nil
	}
	// Step 2：跨组去重（保首见位置）
	occurrence := make(map[string]int)
	for i := range groups {
		dedup := make([]string, 0, len(groups[i].sortedChunks))
		for _, cid := range groups[i].sortedChunks {
			if cid == "" {
				continue
			}
			occurrence[cid]++
			if occurrence[cid] == 1 {
				dedup = append(dedup, cid)
			}
		}
		groups[i].sortedChunks = dedup
	}
	groups = dropEmptyGroups(groups)
	if len(groups) == 0 {
		return nil
	}
	// Step 3：组内按出现次数降序
	for i := range groups {
		cids := groups[i].sortedChunks
		sort.SliceStable(cids, func(a, b int) bool { return occurrence[cids[a]] > occurrence[cids[b]] })
	}

	// Step 4：选择法（VECTOR 失败回落 WEIGHT——LightRAG 同款降级链）
	method := s.chunkPickMethod
	var selected []string
	if method == chunkPickMethodVector {
		selected = s.pickByVectorSimilarity(ctx, query, groups, tracking)
		if len(selected) == 0 {
			logger.Warn(logComponent).Msg("[graph-onehop] vector selection empty, fallback to WEIGHT")
			method = chunkPickMethodWeight
		}
	}
	if method == chunkPickMethodWeight {
		selected = pickByWeightedPolling(groups, s.maxRelatedChunks, 1, tracking)
	}
	return selected
}

// pickByWeightedPolling pick_by_weighted_polling 逐字移植（utils.py L7854）：
// 线性梯度配额（max→min 线性插值取整）首轮分配 + 剩余配额多轮扫描补齐。
func pickByWeightedPolling(groups []chunkGroup, maxRelatedChunks, minRelatedChunks int,
	tracking map[string]struct{}) []string {
	if len(groups) == 0 || maxRelatedChunks <= 0 {
		return nil
	}
	n := len(groups)
	if n == 1 {
		return takeUnclaimed(groups[0].sortedChunks, maxRelatedChunks, tracking)
	}
	expectedCounts := make([]int, n)
	for i := range groups {
		ratio := float64(i) / float64(n-1)
		expected := float64(maxRelatedChunks) - ratio*float64(maxRelatedChunks-minRelatedChunks)
		expectedCounts[i] = int(expected + 0.5) // Python round 半升
	}
	selected := make([]string, 0)
	usedCounts := make([]int, n)
	totalRemaining := 0
	for i := range groups {
		actual := expectedCounts[i]
		if actual > len(groups[i].sortedChunks) {
			actual = len(groups[i].sortedChunks)
		}
		selected = append(selected, takeUnclaimed(groups[i].sortedChunks[:actual], actual, tracking)...)
		usedCounts[i] = actual
		if remaining := expectedCounts[i] - actual; remaining > 0 {
			totalRemaining += remaining
		}
	}
	for range totalRemaining {
		allocated := false
		for i := range groups {
			if usedCounts[i] < len(groups[i].sortedChunks) {
				selected = append(selected, claimChunk(groups[i].sortedChunks[usedCounts[i]], tracking))
				usedCounts[i]++
				allocated = true
				break
			}
		}
		if !allocated {
			break
		}
	}
	return selected
}

// pickByVectorSimilarity pick_by_vector_similarity 移植（utils.py L7936）：
// 候选 chunk id 去重保序 → 行向量获取（rowGetter 能力；缺失降级返回空 =
// 上层回落 WEIGHT，LightRAG 同款降级链）→ query 向量余弦降序 → 配额截取。
func (s *OneHopStrategy) pickByVectorSimilarity(ctx context.Context, query string,
	groups []chunkGroup, tracking map[string]struct{}) []string {
	numOfChunks := vectorChunkQuota(s.maxRelatedChunks, len(groups))
	if len(groups) == 0 || numOfChunks <= 0 {
		return nil
	}
	// 去重保序（dict.fromkeys 语义）
	seen := make(map[string]struct{})
	var allChunkIDs []string
	for _, g := range groups {
		for _, cid := range g.sortedChunks {
			if _, ok := seen[cid]; !ok {
				seen[cid] = struct{}{}
				allChunkIDs = append(allChunkIDs, cid)
			}
		}
	}
	if len(allChunkIDs) == 0 {
		return nil
	}
	// 行向量获取（chunk 腿 store）
	chunkRetriever, err := s.g.GetRetrieverForMode(RetrievalModeHybrid, true)
	if err != nil {
		return nil
	}
	vs := vectorStoreOf(chunkRetriever)
	if vs == nil {
		return nil
	}
	// query 向量（重用；query_embedding 入参直用语义）
	qvec, err := s.g.embedModel.EmbedQuery(ctx, query)
	if err != nil {
		return nil
	}
	scores, ok := chunkVectorsScores(ctx, vs, allChunkIDs, qvec)
	if !ok || len(scores) == 0 {
		logger.Warn(logComponent).
			Int("expected", len(allChunkIDs)).
			Int("retrieved", len(scores)).
			Msg("[graph-onehop] vector selection data inconsistency, fallback to WEIGHT")
		return nil
	}
	sort.SliceStable(allChunkIDs, func(i, j int) bool { return scores[allChunkIDs[i]] > scores[allChunkIDs[j]] })
	return takeUnclaimed(allChunkIDs, numOfChunks, tracking)
}

// vectorChunkQuota _vector_chunk_quota 逐字移植（operate.py L7469）：
// n*(max+1)/2 - n/2 线性梯度预算，下限 1（正输入时）。
func vectorChunkQuota(maxRelatedChunks, groupCount int) int {
	if maxRelatedChunks <= 0 || groupCount <= 0 {
		return 0
	}
	q := groupCount*(maxRelatedChunks+1)/2 - groupCount/2
	if q < 1 {
		return 1
	}
	return q
}

// fetchChunkRows 按 chunk id 取 chunk 行（LightRAG get_by_ids；"content" 缺失
// 行跳过同构）。rowGetter 能力（sqlite）走 Get 直查；否则经 fetchChunk
// 过滤查询（chroma/milvus）。
func (s *OneHopStrategy) fetchChunkRows(ctx context.Context, chunkIDs []string) ([]common.RetrievalResult, error) {
	if len(chunkIDs) == 0 {
		return nil, nil
	}
	chunkRetriever, err := s.g.GetRetrieverForMode(RetrievalModeHybrid, true)
	if err != nil {
		return nil, err
	}
	vs := vectorStoreOf(chunkRetriever)
	if vs == nil {
		return nil, nil
	}
	var results []common.RetrievalResult
	if rg, ok := vs.(rowGetter); ok {
		rows, err := rg.Get(ctx, chunkIDs)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			text, _ := row["content"].(string)
			if text == "" {
				continue
			}
			meta, _ := row["metadata"].(map[string]any)
			results = append(results, common.RetrievalResult{
				Text: text, Score: 0, ChunkID: metaStr(meta, "chunk_id"), Metadata: meta,
			})
		}
		return results, nil
	}
	// chroma/milvus：逐 id 过滤查询（fetchChunk 吞错返回 nil，同 LightRAG
	// get_by_ids 缺行跳过）
	for _, cid := range chunkIDs {
		r, err := s.g.fetchChunk(ctx, vs, cid)
		if err != nil || r == nil {
			continue
		}
		results = append(results, *r)
	}
	return results, nil
}

// anySliceToStrings JSON 数组元素收窄 string（pydantic ValidationError 的
// Go 收窄等价）。
func anySliceToStrings(items []any) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		if str, ok := it.(string); ok && str != "" {
			out = append(out, str)
		}
	}
	return out
}

// splitSourceIds vdb 行 source_id 切分（GRAPH_FIELD_SEP）。
func splitSourceIds(meta map[string]any) []string {
	raw, _ := meta["source_id"].(string)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, graphFieldSep)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// metaStr metadata 字符串收窄。
func metaStr(meta map[string]any, key string) string {
	if meta == nil {
		return ""
	}
	s, _ := meta[key].(string)
	return s
}

// mergeEdges 邻边合并去重（src-tgt 键；global 路命中补 degree 计数）。
func mergeEdges(base, extra []graphEdgeInfo) []graphEdgeInfo {
	byPair := make(map[string]*graphEdgeInfo)
	for i := range base {
		byPair[base[i].src+"\x00"+base[i].tgt] = &base[i]
	}
	for i := range extra {
		key := extra[i].src + "\x00" + extra[i].tgt
		if exist, ok := byPair[key]; ok {
			exist.degree++
			continue
		}
		e := extra[i]
		byPair[key] = &e
	}
	out := make([]graphEdgeInfo, 0, len(byPair))
	for _, e := range byPair {
		out = append(out, *e)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].degree != out[j].degree {
			return out[i].degree > out[j].degree
		}
		return out[i].weight > out[j].weight
	})
	return out
}

// dropEmptyGroups 去重后空组剔除（LightRAG Step 2 尾部）。
func dropEmptyGroups(groups []chunkGroup) []chunkGroup {
	out := make([]chunkGroup, 0, len(groups))
	for _, g := range groups {
		if len(g.sortedChunks) > 0 {
			out = append(out, g)
		}
	}
	return out
}

// dedupePreserveOrder 保序去重（dict.fromkeys 语义；全空返回 nil）。
func dedupePreserveOrder(ids []string) []string {
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// takeUnclaimed 从组内取未交付 chunk（tracking 跨路排除语义；quota 截断）。
func takeUnclaimed(cids []string, quota int, tracking map[string]struct{}) []string {
	out := make([]string, 0, quota)
	for _, cid := range cids {
		if len(out) >= quota {
			break
		}
		if _, claimed := tracking[cid]; claimed {
			continue
		}
		out = append(out, claimChunk(cid, tracking))
	}
	return out
}

// claimChunk 登记交付并返回 id。
func claimChunk(cid string, tracking map[string]struct{}) string {
	tracking[cid] = struct{}{}
	return cid
}

// vectorStoreOf 检索器底层 store（VectorStoreAccessor 能力穿透包装层）。
func vectorStoreOf(r Retriever) vector_store.VectorStore {
	if va, ok := r.(VectorStoreAccessor); ok {
		return va.VectorStore()
	}
	return nil
}

// chunkVectorsScores 按 id 取 chunk 向量并算 query 余弦（VECTOR 选择法）。
// 行向量缺失即整体不一致 → ok=false（LightRAG 缺向量 abort 排序同构）。
func chunkVectorsScores(ctx context.Context, vs vector_store.VectorStore, chunkIDs []string,
	qvec []float64) (map[string]float64, bool) {
	rg, ok := vs.(rowGetter)
	if !ok {
		return nil, false
	}
	rows, err := rg.Get(ctx, chunkIDs)
	if err != nil {
		return nil, false
	}
	if len(rows) != len(chunkIDs) {
		return nil, false
	}
	scores := make(map[string]float64, len(rows))
	for _, row := range rows {
		id, _ := row["id"].(string)
		var vec []float64
		for _, v := range row {
			if f, isVec := v.([]float64); isVec {
				vec = f
				break
			}
		}
		if id == "" || len(vec) == 0 || len(vec) != len(qvec) {
			return nil, false
		}
		scores[id] = cosineSim(qvec, vec)
	}
	return scores, true
}

// cosineSim 余弦相似度（gonum Norm 同款口径——graph_numeric.go 消费方一致性）。
func cosineSim(a, b []float64) float64 {
	var dot, na, nb float64
	for i := range a {
		dot += a[i] * b[i]
		na += a[i] * a[i]
		nb += b[i] * b[i]
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (sqrtF(na) * sqrtF(nb))
}

// sqrtF 牛顿迭代平方根（避免引入 math 依赖膨胀——gonum 已在依赖面，但保持
// 该文件零重依赖；精度要求 1e-12 量级足够排序）。
func sqrtF(x float64) float64 {
	if x <= 0 {
		return 0
	}
	r := x
	for i := 0; i < 40; i++ {
		next := 0.5 * (r + x/r)
		if next == r {
			break
		}
		r = next
	}
	return r
}
