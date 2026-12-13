# LightRAG 一比一复刻图检索策略（OneHop）设计

- 日期：2026-12-11
- 状态：已批准（用户拍板：一比一复刻 LightRAG 图检索源码作为新图检索算法，工厂形式可配置切换）
- 真相源：`/home/opensource/LightRAG`（HKUDS/LightRAG，git clone）
- 对应源码：`lightrag/operate.py`（kg_query 检索链）、`lightrag/prompt.py`（keywords_extraction 等）、`lightrag/base.py`（QueryParam）
- 实施范围：`internal/openuapclaw/core/retrieval/`（retriever + knowledgebase + worker 索引侧）

## 一、背景

现有图检索 = chunk 检索种子 + TripleBeamSearch 逐跳嵌入打分 + RRF 融合（13.23）。调研结论：LightRAG 的「双层关键词入口 + 实体/关系向量命中 + 一跳邻边扩展（度数+权重排序）+ chunk 回链」对部署运维知识库更合适，且工程成熟、增量友好。本 spec 把 LightRAG 检索链一比一移植为新策略 `OneHopStrategy`，经工厂按配置切换，beam search 保留为另一策略。

## 二、结构映射表（LightRAG → Go，一一对应）

| LightRAG（operate.py） | Go | 文件 |
|---|---|---|
| `kg_query` 的图检索段 | `GraphRetriever.Retrieve` 策略分发点（策略工厂替换 GraphExpansion 内核） | retriever/graph_strategy.go |
| `get_keywords_from_query` / `extract_keywords_only` | `extractKeywordsFromQuery`（LLM + JSON 解析，keywords_extraction prompt 逐字复制） | retriever/graph_one_hop.go |
| `PROMPTS["keywords_extraction"]` | `keywordsExtractionPrompt`（逐字复制，仅 `{language}`/`{examples}` 槽参数化） | retriever/graph_one_hop_prompts.go |
| `_get_vector_context` / `_perform_kg_search` | 策略 Expand 内 local/global/mix 分发 | retriever/graph_one_hop.go |
| `_get_node_data`（entities_vdb.query → get_nodes_batch → node_degrees_batch） | `getEntityData`（实体库 `kb_{id}_entities` 语义查询 + 度数） | retriever/graph_one_hop.go |
| `_find_most_related_edges_from_entities`（get_ranked_edges_batch，rank+weight 排序） | `findMostRelatedEdgesFromEntities` | retriever/graph_one_hop.go |
| `_get_edge_data` / `_find_most_related_entities_from_relationships`（relationships_vdb 全局路） | `getEdgeData` / `findMostRelatedEntitiesFromRelationships` | retriever/graph_one_hop.go |
| `_find_related_text_unit_from_entities`（WEIGHT 加权轮询 / VECTOR 相似度两种 chunk 选择法） | `findRelatedTextUnitFromEntities`（两法都移植，配置切换） | retriever/graph_one_hop.go |
| `_find_related_text_unit_from_relations` | `findRelatedTextUnitFromRelations` | retriever/graph_one_hop.go |
| `_merge_all_chunks` / `_build_query_context` 的上下文合并 | 复用现有 `utils.RRFFusion`（检索器层产 RetrievalResult 而非文本块，融合语义对齐、形态登记偏差 §五-5） | retriever/graph_one_hop.go |
| 索引侧 `merge_nodes_and_edges`（实体/边 KV Profiling、去重合并、source_id 锚定） | `upsertEntityRows` / `upsertRelationRows`（AddTripleIndex 后增量写 `kb_{id}_entities` / `kb_{id}_relations`） | knowledgebase/graph_kb.go |
| 实体 description 跨 chunk 合并摘要 `_summarize_descriptions` | 拼接去重（不做 LLM 摘要） | knowledgebase/graph_kb.go |

存储映射（偏差 §五-1）：LightRAG 图存储默认 NetworkXStorage（内存图）+ entities/relationships 两个向量库。Go 侧无图存储，改为：
- 实体行：`kb_{id}_entities`（复用现有 entity store 契约，行含 name/description/entity_kind/source_id）
- 关系行：`kb_{id}_relations`（新增，行含 source/target/keywords/description/weight/source_id，嵌入文本 = source + keywords + target + description）
- 邻边查询 = 关系行按 source/target 过滤查询（query.EqMap/Or），度数 = 邻边查询行数近似（登记偏差 §五-2）

## 三、策略工厂

```go
// GraphSearchStrategy 图检索策略（graph_retriever_impl.go 的扩展内核可替换）
type GraphSearchStrategy interface {
    Name() string
    Expand(ctx context.Context, query string, chunks, triples []common.RetrievalResult,
        topk *int, mode RetrievalMode, opts ...RetrieveOption) ([]common.RetrievalResult, error)
}
func NewGraphSearchStrategy(name string, g *GraphRetriever) (GraphSearchStrategy, error)
```

- `"beam"`（默认，空串同）：BeamSearchStrategy，委托 `GraphRetriever.GraphExpansion` 现有路径，行为不变
- `"one_hop"`：OneHopStrategy，本 spec 移植
- 未知名字报错（不静默回退）
- 配置流：`common.RetrievalConfig.GraphStrategy`（新增，空=beam 兼容存量）→ kbadmin `createKnowledgeBase` 解析 config_json `retrieval.graph_strategy` → GraphKB.Retrieve 构造 RetrieveOption 透传 → GraphRetriever.Retrieve 内按策略分发（chunk 检索种子 + 策略 Expand）
- kbsearch 诊断节点零改动（`deps.KB.Retrieve` 接口不变）；business 库切 graph = 创建时 `type:"graph"` + config_json

## 四、LLM 依赖

- 关键词抽取需要 LLM：`model_clients.BaseModelClient`（agentic_retriever 同款窄依赖，GraphKB 经选项注入）
- LLM 为 nil 降级：跳过关键词抽取，query 全文直接做实体/关系库语义查询（偏差 §五-3）
- `keywords_extraction` prompt 逐字复制（仅 {language}/{examples}/{query} 槽注入），JSON 解析失败 Warn 降级同上

## 五、已知偏差（经确认登记）

1. **图存储**：LightRAG NetworkXStorage/内存图 + 节点度数 → Go 用实体/关系向量 collection + 关系行过滤查询近似度数。回收条件：KB 规模超十万级三元组、邻边查询延迟超标时引入专用图存储。
2. **边排序**：LightRAG get_ranked_edges_batch 按（全图度数 rank, weight）→ Go 按邻边行数（局部度数）+ weight。同回收条件。
3. **关键词抽取开关（2026-12-12 拍板升级）**：`graph_keyword_extraction`（默认 **false**）——运维实测 LLM 抽取单查询 1.5~110s 长尾在线不可接受，嵌入直查（query 全文嵌入实体/关系库）成为默认；true 时走 keywords_extraction LLM 抽取（LightRAG 原路径）。LLM 缺失/失败时同样回落 query 全文直查。
4. **实体描述聚合**（2026-12-12 回收）：聚合条数 < DEFAULT_FORCE_LLM_SUMMARY_ON_MERGE（8）拼接去重；达阈值且 llmClient 可用走 LLM 摘要（summarize_entity_descriptions 提示词逐字复制，graph_summarize_prompts.go）——对齐 LightRAG _summarize_descriptions 短列表退出分支。
5. **产物形态**：LightRAG 产出拼接文本上下文（_build_context_str）→ Go 产出 RetrievalResult 列表（现有 RRF/rerank/parent 编排消费），上下文拼装仍由诊断链 settle/polish 承担。
6. **chunk 选择配额**：`max_related_chunks` 默认对齐 LightRAG DEFAULT_RELATED_CHUNK_NUMBER（5）。
7. **跨调用合并**：LightRAG merge 先读既有节点/边再并集合并 → Go 单调用内聚合、跨调用覆盖（增量重建语义）；回收条件=增量索引常态化后补读-改-写合并。
8. **分隔符字面量**：retriever 包 graphFieldSep 与 knowledgebase 包 graphFieldSepKnowledge 同值 "<SEP>" 双处定义（常量下沉 common 会牵动 13.23 契约面，本批登记；两处须同改）。
9. **关系 keywords 来源**：LightRAG 由 LLM 抽 relationship_keywords → Go 取三元组谓词（TripleExtractor 既有 OpenIE 输出，不新增抽取调用）。

## 六、验收

1. 结构对照：本文 §二 表逐行在代码可查（函数名一一对应）
2. 单测：新文件覆盖率 ≥85%（真实链构造，禁窄接口替身承载能力面）
3. `go build ./... && go vet ./...` + 全量回归 `CGO_ENABLED=1 go test -tags "sqlite_fts5 test" ./...`
4. 实测（Part B）：graph-beam vs graph-onehop vs hybrid 三库召回对比，语料 `/home/opensource/LightRAG/docs`
5. IMPLEMENTATION_PLAN.md 登记本节

## §八 拍板归档（2026-12-13，用户确认）

1. **business 库维持 hybrid 主路，不切 graph**——运维多跳集（单文档答案口径）hybrid 10/10 MRR 1.0 / 0.3s 并列最优；跨文档口径（双 golden 全命中）hybrid 亦 10/10 MRR 1.0。
2. **beam 为默认图策略**（工厂空串回落 beam 即此语义，代码无需改动）——多跳集 MRR 1.0 vs onehop 0.70，延迟 0.9s vs 1.5s；one_hop 保留可配置（实体池/消歧演进方向）。
3. **缺口 A（跨文档查询集）已补**：ops2 查询集 10 条（All=true 双 golden 全命中判定）实测 hybrid/beam/onehop 全部 10/10——真跨文档场景下 hybrid 仍充分，图策略差异化需更大语料或更长推理链才能显现；onehop chunkRecall@5 8/10 为三者最高。
4. **缺口 B（OneHop 增强）已补**：①chunk 锚定实体起点（种子 chunk 文本反查实体库并入起点集，beam 锚定反查等价物，修复纯关键词入口断链）②可选二跳 `graph_related_hops`（1=默认一跳 LightRAG 原路径 / 2=对端实体再扩一阶，登记增强非 LightRAG 原路径）。
