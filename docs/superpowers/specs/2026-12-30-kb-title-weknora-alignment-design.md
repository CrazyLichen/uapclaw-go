# KB 标题对齐 WeKnora 设计（spec）：检索答案面 + 索引面 + 引用协议

> 2026-12-30。背景：文档标题含 ESA9100xxxx 而正文不含时，检索能召回（gq/rerank 旁路把文件名拼进 passage），但 LLM 回答「找不到」——答案上下文无标题；且向量索引文本无标题，标题型查询向量主腿必漏。经逐符号核对 WeKnora 源码（/home/opensource/WeKnora，下称 WK）定本设计。
>
> 用户拍板（2026-12-30）：①检索面模板与 WK 完全一致，我们独有的 `[ref-N]` 拼法删除；②批 B 索引面本批一起补齐，含 KBDoc.Title 列与 URL 网页标题抽取；③不考虑历史数据，可重建索引；④新增真实 uapclaw 服务集成测试，旧用例不符的改/删；⑤界面对齐后同步修改。

## 0. WK 真相源核实结论（关键事实）

1. **索引面**：`buildKnowledgeIndexContent(knowledge, chunk.EmbeddingContent())`（knowledge_process.go:870-896；knowledge_index_content.go）→ `Title + "\n" + (ContextHeader + "\n\n" + Content)` 裸文本拼接，**只进向量库 IndexInfo.Content**；Chunk 表 Content 恒为纯正文（End-Start 不变量），ContextHeader 为独立列 `json:"-"`（chunk.go:194）。chunk 查看面看不到标题/面包屑。
2. **rerank 面**：`ModelPassage`（reranking/passage.go:232-248）= `KnowledgeTitle + "\n\n" + ContextHeader + "\n\n" + EnrichedPassage`，是 rerank 模型打分文本（无标题时示例分 0.002→0.45）。
3. **答案面终态**：`into_chat_message.go` 渲染 `<documents>` 头 + `<context id="N">` 填 default_context 模板（**中间态**，persistRenderedContent :257 存 rendered_content 供前端回放）；模型调用阶段 `prepareMessagesWithModelContext`（references.go:16，chat_completion.go:53 调用）**整体替换**为 `registry.ModelToolResult` JSON（逐行 chunk_id/knowledge_id/knowledge_title/chunk_index/chunk_type/content），并给 system 追加 `ProtocolPrompt()`（citations.go:58-71，chunk://N 句柄 + `<ref/>` 引用语法）；生成后 citations expander 把 `<ref id="chunk://N"/>` 展开为 `<kb>`/`<web>` 标签（含流式 partial-tag 防护）。
4. **去重**：`buildDocumentHeader`（into_chat_message.go:292-345）按 `SearchResult.KnowledgeID` seen-map 去重，发生在答案装配时刻（rerank 之后）；title 回退 KnowledgeTitle→KnowledgeFilename→skip。
5. **父块不进向量索引**（knowledge_process.go:878 注释；我方 pipeline.go:48-49 已同构对齐，零改动）。
6. **Knowledge.Title 来源**：file 上传 Title=FileName=safeFilename 双列同值（knowledge_create.go:184-185）；URL 类型 Title=网页抽取 extractedTitle（knowledge_process.go:4304-4306）；manual Title=用户输入（:817-831）；兜底 Title=displayName（:664-665）。Description=AI 摘要（:1887/:3083）。

## 1. 批 B1：doc 元数据 + 索引面 + 答案面中间态（本批）

### 1.1 doc 元数据

| # | WK 符号 | Go 落点 | 改法 |
|---|---|---|---|
| B1-1 | knowledge_create.go:184-185 Title/FileName 双列 | `kbadmin/models.go KBDoc` 补 `Title` 列 | 上传链写 `Title=safeFilename` 双列同值；ImportManual 写用户输入 Title（:817-831）；兜底 :664-665 |
| B1-2 | knowledge_process.go:4304-4306 extractedTitle | `doc_service.go ImportURL` | 现状 `url_<uuid8>.ext` 随机名、无标题解析（:446-462）。补 html `<title>` 抽取（对齐 extractedTitle 语义）写 KBDoc.Title；FileName 保持 URL 派生；docURLFetcherFunc 注入缝已存在（:59），抽取函数独立可测 |
| B1-3 | Description = AI summary（:1887） | KBDoc.Summary 已存在 | `<description>` 节点直接取 Summary，无新字段 |

### 1.2 索引面

| # | WK 符号 | Go 落点 | 改法 |
|---|---|---|---|
| B1-4 | `Chunk.EmbeddingContent()`（splitter.go:36-52） | `kbadmin/chunking/splitter.go:43` 已存在 | 复用，零改动 |
| B1-5 | `buildKnowledgeIndexContent(knowledge, content)` | kbadmin 新增包级函数 `buildKnowledgeIndexContent(title, content string) string` | 一比一：title 空 → 原样返回；`title + "\n" + content` |
| B1-6 | buildIndexWindow 调用点（knowledge_process.go:870-896） | `pipeline.go embedStep` | 构造索引文本 `buildKnowledgeIndexContent(job.doc.Title, chunk.EmbeddingContent())` 进 Chroma documents；**台账 Content 恒纯正文**（chunkRange 定位/locator 链不动） |
| B1-7 | ModelPassage title 源 | `kb_service.go:895` 富化 provider FileName→Title | rerank passage 标题源切 KBDoc.Title（空回退 FileName，对齐 WK 回退序） |
| B1-8 | 销账 | `chunking_wire.go:103-104` | 「embedding 前缀增强挂后续批」挂账注释闭合，改注已实施 |

### 1.3 答案面（对齐 into_chat_message.go 中间态）

| # | WK 符号 | Go 落点 | 改法 |
|---|---|---|---|
| B1-9 | `buildDocumentHeader`（into_chat_message.go:292-345） | `search_answer_prompts.go` 新增包级函数 | 一比一：seen-map 按 DocID 去重；title=DocTitle 空回退 DocName；html.EscapeString；`<title>`/`<description>`（=Summary）逐节点；KBDoc 无 CustomMetadata → `<metadata>` 节点缺源（偏差 D-KB-T-1） |
| B1-10 | contexts 装配（:159-186 else 分支） | `BuildSearchAnswerContext`（search_answer_prompts.go:61-71）重写 | 删 `[ref-N]` 拼法；`docHeader + "\n"` 前置 + 逐条 `<context id="%d">%s</context>`（i+1），`\n` 分隔；FAQPriority 分支不移植（偏差 D-KB-T-2） |
| B1-11 | `getEnrichedPassageForChat`（:348） | `hits[i].Text` | 图片富化走既有 ImageSourcesNote/ContentPart 附图（偏差 D-KB-T-3），passage 内不嵌图链 |
| B1-12 | 模板 | `wkKBAnswerContextTemplate` 不动 | default_context 逐字节保留（本就对齐） |
| B1-13 | 引用序号 | `SearchAnswerRef.Ref` / SearchTestPanel ref 徽标 | 序号 = `<context id>` 的 N，一一对应；SearchAnswerRef JSON 契约与前端跳转链不变 |

### 1.4 前端同步（SearchTestPanel / knowledge 面）

- ref 徽标 `[ref-N]`→`<context id=N>`：徽标文案与点击跳转（handleRefJump→chunk 卡→原文 locator 定位，SearchTestPanel.tsx:126-156）**链路已具备「索引到源」能力**，仅确认 N↔hits 序映射不错位（B1-13 断言兜底）。
- 命中卡/答案区无标题展示改动需求：hits 已带 doc_name；答案引用溯源走既有 ref 链。
- B2 批落地后：answer 正文内联 `<kb>` 标签需要 markdown 渲染层扩展（可点击引用徽标，对齐 WK 前端）——归批 B2，本批不做。

### 1.5 集成测试（真实 uapclaw 服务，kbadmin itest 套件约定：`//go:build integration` + `suite.Run` + audit 两层门禁；LLM 走 fake SSE 端点先例，禁真实 /tmp）

| # | 用例 | 断言 |
|---|---|---|
| IT-T1 | 标题索引对拍：上传仅标题含 ESA9100 的 fixture 文档 → 真实 pipeline 重解析 | Chroma documents 含 `Title\nContextHeader\n\nContent` 前缀；台账 Content 无标题；kb.search.test 以 ESA9100 编号查询命中 |
| IT-T2 | with-answer prompt 对拍：kb.search.test stream with_answer（fake SSE LLM 记录请求体） | user 消息含 `<documents><document><title>ESA9100…` 与 `<context id="N">`；无 `[ref-N]` 残留；system 消息与模板逐字节对拍 |
| IT-T3 | URL 标题抽取：docURLFetcherFunc 注入含 `<title>ESA9100xxx 手册</title>` 的 html fixture → ImportURL → 重解析 | KBDoc.Title = 抽取标题；FileName 保持 URL 派生；索引 documents 前缀=Title |
| IT-T4 | 引用序号契约：`<context id=N>` 与 SearchAnswerRef.Ref、hits 顺序一致 | 前端跳转映射（chunk_id）零漂移 |
| IT-T5 | rerank passage：Title 参与第一段（Title 空 → FileName 回退） | 桩 rerank 记录 documents 断言前缀 |

**旧用例改造/删除**：`BuildSearchAnswerContext` `[ref-N]` 单测重写为 `<context id>` 断言；search_answer_prompts 渲染 golden 更新；30.6c ImportURL 既有用例补 Title 断言；凡断言「documents=纯 Content」的旧断言反转。

## 2. 批 B2：modelcontext 引用协议链（独立 spec 后续开批）

完整对齐 references.go 终态（ModelToolResult JSON + ProtocolPrompt + `<ref/>` 展开链）。体量大头 = WK `internal/modelcontext` 包子集移植（handles/handle_table/citations/sources codec），按规则 9 结构忠实整包移植、不裁符号。

| # | WK 符号 | 说明 |
|---|---|---|
| B2-1 | modelcontext/handles.go + handle_table.go | request-local 句柄（chunk://N 等）注册与双向编码 |
| B2-2 | citations.go ProtocolPrompt（:58-71） | system 追加 source handling 协议（citationsEnabled 两版） |
| B2-3 | references.go:44-63 knowledge_rows 渲染 | ModelToolResult JSON 逐行 chunk_id/knowledge_id/knowledge_title/chunk_index/chunk_type/content；web_rows 不移植（D-KB-T-4） |
| B2-4 | citations.go expander | 生成后 `<ref id="chunk://N"/>`→`<kb>` 展开 + 流式 partial-tag 防护 |
| B2-5 | citation_sources.go:225 expandCitationSources | 历史引用扩展 |
| B2-6 | into_chat_message.go:257 persistRenderedContent | rendered_content 持久化（前端回放）；与我方 streamAnswer Refs 面关系实施期盘点 |
| B2-7 | 前端 `<kb>` 标签渲染 | answer markdown 渲染层可点击引用 |

**B2 端到端验证要求（2026-12-30 用户拍板）**：B2 集成测试必须覆盖**真实 uapclaw 服务 + 真实界面**端到端——①服务链：真实 AgentServer WS 全链（kb.search.test / chat 面检索注入点），断言 LLM 收到的消息体含 ModelToolResult JSON 行与 ProtocolPrompt、响应 `<ref/>` 展开为 `<kb>`；②界面链：前端组件级 e2e（frontend tests 既有 node --test 约定）——answer 文本 `<kb>` 标签渲染为可点击引用徽标、点击溯源到 chunk 卡/原文 locator（复用 31.5 溯源链），SearchTestPanel 命中列表与 citation 对齐；③wk 真链对拍用例（domain31_*_suite_test.go 约定）新增 B2 套件，禁替身（分帧套件先例）。

**B2 图片面定稿（2026-12-30 二轮核实后拍板）**：
1. **回退正文命中附图增强**：`kbadmin/image_evidence.go` 的「正文命中即图片证据」扩展（2026-12-15 偏差）删除，`IsImageEvidence` 对齐 WK searchutil/image_evidence.go:27-36 口径（image_vector 型命中/合并替身标记）。本仓无多模态 embedder → 附图路径实际不触发（vision 看图功能随回退移除，将来接入多模态 embedder 建 image_vector 腿后自然恢复）。对应集成用例（正文命中附图断言）同批删除/反转。
2. **kbimg:// 占位不转换**：与 WK 存储 URL 分层同构（WK=presigned URL+前端解析；我们=kbimg://+MarkdownRenderer.kbimgImgSrc 网关回读），ProtocolPrompt「preserve image URLs」句照搬即覆盖。
3. **resources.go 不移植**：正文占位为低熵 kbimg://（无高熵抄错面），WK res://N 保护层无消费方；回收条件=将来改为存储 URL 形态或补通道①图链注入时随批。
4. **通道①（appendImageChunkLinks 图块命中补链）不补**：触发条件=captioner 开启的图块命中，当前配置态零触发；偏差登记。
5. **ImageDescription（用户上传图 query_understand 链）不在本 spec 范围**，另行挂账。

## 3. 已知偏差

| # | 偏差 | 理由 | 回收条件 |
|---|---|---|---|
| D-KB-T-1 | `<metadata>` 节点缺源（KBDoc 无用户自定义元数据；MetaJSON=格式/大小/页数语义不同） | 上传链无 CustomMetadata 传参面 | 上传链补自定义 KV 时接入 buildDocumentHeader |
| D-KB-T-2 | FAQPriorityEnabled 分支不移植 | 本仓无 FAQ 优先策略 | FAQ 源引入时补 |
| D-KB-T-3 | 图片富化走 ContentPart 附图/ImageSourcesNote，非 passage 内嵌图链 | getEnrichedPassageForChat 的图链语义依赖 WK 前端呈现；我方 vision 附图链已对齐 attachContextImages | 呈现面改版时重估 |
| D-KB-T-4 | web_rows / web 命中不移植 | 本仓 KB 无 web 检索源 | web 源引入时补 |
| D-KB-T-5 | url 标题抽取以 html `<title>` 为准（WK extractedTitle 语义子集） | WK 抽取实现细节（正文清洗链）随移植面在 B2 复核；B1 先解「无标题」 | B2 复核抽取语义 |
| D-KB-T-6 | citations 协议（ProtocolPrompt/`<ref/>`/registry）B1 不引入 | B1 只对齐中间态渲染；终态 tool-result JSON + 引用协议随 B2 | B2 落地 |
| D-KB-T-8 | 答案 system prompt 在 WK default_kb 原文之后追加 Go 侧格式强制段 `kbAnswerFormatMandate`（MUST use Markdown + 固定 `### 参考资料` 节 + 节后禁输出；引用语法仍由 ProtocolPrompt 管辖）。2026-12-21 加强：标题必须 `##`/`###` 语法、节与节之间必须空行、列表用 `-`、要点用 `**加粗**`——超出 LightRAG 原文（只写 "e.g., headings" 不约束语法/空行）的有意增强，0.6.8 Windows 实测弱模型输出裸标题行 + 单换行连续段，前端 remark 折叠成整段 | 2026-12-20 用户拍板（LightRAG 路线）：检索测试答案无结构化要求导致输出「部分渲染」；WK 默认模板无格式要求、非默认模板（expert_assistant 等）结构化为软要求且引入模板选择面，LightRAG rag_response（lightrag/prompt.py:334）的硬性格式强制确定性最高。base 段与 user 侧 `<retrieval>` XML、ProtocolPrompt、B1/B2 其余对拍面零改动。加强段配套前端 remark-breaks（单换行渲染 `<br>`，全局 MarkdownRenderer） | 提示词模板选择面（WK 6 套 system_prompt.yaml + prompt_id 配置切换）落地收编时，格式段归属重估（挂账 plan 31.5ab 行） |
| D-KB-T-9（2026-12-21 实施期真缺陷修复，非偏差） | **B1 ③「标题进索引文本」在上传/重解析真链从未生效**：worker.runOne 在 runPipeline **之后**才装配 `job.docName/docTitle`（worker.go:278-279，只为 enhance 阶段服务），embedStep 执行时 docTitle 恒空串 → embedIndexText 标题分支拼空。单测只测 embedIndexText 纯函数、KBTitle 套件 TestA 的 `NotEmpty(hits)` 断言被 vector_threshold=0 的向量腿语义命中满足——假绿掩盖。0.6.8（0a6032a95）同缺陷，用户 Windows 实测「ESA9100遗留事项有那些」搜不到即此根因（正文无 ESA9100/遗留事项字样，标题又没进索引）。修复：worker.go 赋值上移 runPipeline 之前 + TestA 断言加强为 sparse 腿命中（term 级倒排匹配不可被向量腿满足）+ 新增 TestA_章节面包屑进索引（chroma 直读 embedIndexText 拼接指纹 `祖先标题\n自身标题`） | 装配顺序笔误，非设计决策 | 无需回收（已修复） |
| D-KB-T-10（2026-12-21 对齐缺口补齐） | **enhance 摘要块索引文本未拼标题**：buildSummaryIndex 直接用 content 建 chunk 入索引（enhance.go），WK summary 索引 Content=buildKnowledgeIndexContent(knowledge, chunk.EmbeddingContent())（knowledge_process.go:3656）同拼标题；gq 问句块 questionEntry 已拼但源用 docName，切 docTitle 优先空回退 docName（对齐 WK KnowledgeTitle→KnowledgeFilename 回退序）。chunk.update 的 revision 快照源同步修：向量回查文本现含标题前缀，快照改取台账 Content 真相源（空降级向量回查），否则 revert 会把标题写进台账正文 | 对齐 WK 全部 buildKnowledgeIndexContent 调用点（chunk.go:855/870、knowledge_process.go:3656/2372/2721） | 无需回收（已补齐） |
| D-KB-T-11（2026-12-21 对齐缺口补齐） | **bleve gse analyzer 无 lowercase 归一**：`DefaultAnalyzer{Tokenizer: gse}` 无 token filter，索引/查询 term 大小写敏感——索引侧文件名小写 "esa9100" 与查询侧用户大写 "ESA9100" term 级互不命中（真链实证 sparse 腿恒 miss）。WK 关键词腿 ES mapping content 字段 analyzer=standard（WeKnora opensearch/mapping.go:135）自带小写归一。修复：analyzer 管线补 `lowercase.NewLowerCaseFilter()`。⚠️ 存量索引词项未归一，与新 analyzer 不兼容——**存量库需重建/全量重解析后关键词腿才生效** | 对齐 WK standard analyzer 行为（31.5 私有扩展 spec §10 延续，非 Python 结构锁定面） | 存量数据重解析后自然回收 |

## 4. 实施顺序与登记

1. B1-1~B1-3 doc 元数据 → B1-4~B1-8 索引面 → B1-9~B1-13 答案面 → IT-T1~T5 → 前端确认。
2. IMPLEMENTATION_PLAN.md 状态行落在 31.5 节（目标章节行登记 ⤴️ B2 遗留：D-KB-T-1/D-KB-T-6/B2 全表）；本 spec 为唯一偏差真相源。
3. 规则 8 删除清单：`[ref-N]` 拼法（BuildSearchAnswerContext 旧实现）、旧渲染 golden 中 [ref-N] 断言；grep 锚点 `[ref-` 在 kbadmin 源码 0 命中（前端 ref 徽标文案除外——契约保留）。
