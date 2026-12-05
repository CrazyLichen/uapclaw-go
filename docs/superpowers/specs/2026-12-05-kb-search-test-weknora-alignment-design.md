# 检索测试界面对齐 WeKnora + LLM 答案渲染 — 设计 spec

日期：2026-12-05
状态：定稿，未实施
范围：`kbadmin` 检索测试链路（`SearchService.Test` / `kb.search.test`）+ 前端 `SearchTestPanel`

## 0. 背景与裁决

31.5m/31.5w 整改后，KB 级检索配置已摘除（检索参数走 `resolvedRetrievalDefaults()` 代码常量），前端检索测试面板与后端实际生效配置脱节。用户裁决（2026-12-05 会话）：

1. 检索测试面板的交互与视觉一比一对齐 WeKnora 的 KB 检索操作（摘要行 + chunk 卡片 + 详情面板）。
2. 面板可配项收窄为：topK、过滤问题召回（use_generated_questions）、rerank 开关（单 bool，不需要 model 三键配置）。
3. 后端 test 目前止于 rerank 后合并；接入 LLM 答案渲染——模型走 **config.yaml 主模型**，**同步一次返回**，prompt **一比一移植 WeKnora** `default_kb` + `default_context` 模板。
4. 提示词模板沿用 kbadmin 既有先例（`enhance_prompts.go`，30.4 批）：WeKnora 原文逐字节搬运为 Go 常量；所有占位符运行时必须渲染为真实值，渲染后校验无 `{{...}}` 残留。

不新增 RPC 方法、不引入流式协议、无额外第三方依赖。

## 1. 后端改动（internal/swarm/server/kbadmin）

### 1.1 SearchTestRequest 扩展（search_service.go）

```go
type SearchTestRequest struct {
    // ... 既有字段不动
    RerankEnabled *bool // rerank 显式开关：false=跳过 rerank 腿；nil/true=走既有三层回落链
    WithAnswer    bool  // true=检索合并后调 LLM 生成答案
}
```

- `handle_kb.go` 的 params（kb.search.test case，L637-662）同步加两个 json 字段：`rerank_enabled`、`with_answer`。
- **rerank_enabled=false 的实现**：在 `CreateKnowledgeBaseWithRerank`（kb_service.go:257-279）注入空 rerank 段（enabled=false 路径），即请求级显式关闭优先于 per-KB/config.yaml 回落；返回后照旧回写 factory 缓存原值（现有时序不变）。
- 既有请求级 `req.Rerank`（三键覆盖）保留不动——本次只补"显式关闭"语义。

### 1.2 LLM 答案生成

`SearchService.Test` 在既有流水线（检索 → 合并去重 → 生成问题过滤 → enabled 剔除 → 富化）**全部完成、hits 定稿之后**执行：

1. `with_answer=false` 或 `len(hits)==0` 时跳过，response 不带 answer（0 结果时也不调 LLM，对齐 WeKnora CLI 语义：0 结果给诊断提示而非空答案）。
2. 取前 TopK 个 enabled 的 hit 拼 context，每条带 `[ref-N]` 序号（N 从 1 起，与前端结果列表顺序一致）。
3. 构造 ModelClient：对齐 `query_rewriter` 包的构造链（query_rewriter.go:93-165），模型取 config.yaml 主模型（默认模型组首个）。构造失败 → 返回 error（同步 RPC，前端直接展示），不静默降级。
4. 调用非流式 Invoke 一次；LLM 失败 → error 上抛（含 `event_type=LLM_CALL_ERROR` 等 Error 日志，规则 3.4）。日志字段：`model_name`、`hits_count`、`with_answer`。

### 1.3 提示词常量（新文件 search_answer_prompts.go）

- `wkKBAnswerSystemPrompt`：WeKnora `config/prompt_templates/system_prompt.yaml` 模板 `default_kb` 的 content 原文。
- `wkKBAnswerContextTemplate`：`config/prompt_templates/context_template.yaml` 模板 `default_context` 的 content 原文。
- 搬运方式与 `enhance_prompts.go` 一致：逐行 quoted 字面量拼接，含空行，逐字节一致；文件头注释注明来源文件/模板 id/抓取日期（2026-12-05，Tencent/WeKnora main）。

### 1.4 占位符渲染规则（全部必须为真实值）

| 占位符 | 所在模板 | 渲染值 |
|---|---|---|
| `{{language}}` | default_kb | 固定 `中文`（对齐 WeKnora 租户默认 zh-CN） |
| `{{contexts}}` | default_context | `[ref-N]\n<chunk 全文>` 逐条拼接（N 与 hits 顺序一致） |
| `{{current_time}}` | default_context | `time.Now()` 格式 `2006-01-02 15:04:05` |
| `{{current_week}}` | default_context | 中文星期（星期一…星期日） |
| `{{query}}` | default_context | 用户查询原文 |

- 渲染用 `strings.ReplaceAll`（模板仅出现一次，无需模板引擎）。
- **渲染后校验**：拼接好的 system/user 消息中若仍匹配到 `{{`，返回 error（防占位漏渲）。
- 单测断言渲染产物中五个占位符均不残留、chunk 序号与 hits 对齐。

### 1.5 响应结构

`SearchHit` 不动。response 由 `{"hits": [...]}` 扩展为：

```json
{
  "hits": [...],
  "answer": "LLM 答案原文",
  "answer_refs": [{"ref": 1, "chunk_id": "...", "doc_id": "..."}]
}
```

- `answer` 仅 `with_answer=true` 且调用成功时存在；`answer_refs` 与 context 中 `[ref-N]` 一一对应，前端据此跳转对应 hit。

## 2. 前端改动（frontend/src/features/knowledge/）

### 2.1 SearchTestPanel 表单收窄

左栏表单改为：

1. query 文本框（不动）
2. topK 数字输入（**默认值改 30**，对齐后端常量；修复现有 10≠30 的不一致）
3. "过滤问题召回"开关（映射 `use_generated_questions`，三态：不传/开/关——开关默认"跟随默认"，拨动才下发 *bool）
4. "启用 Rerank"开关（映射 `rerank_enabled`；默认"跟随配置"，显式关 = 下发 false；**删除现有 model/base_url/api_key 三键输入**）
5. "生成答案"开关（映射 `with_answer`，默认开）
6. 检索按钮（不动）

### 2.2 结果区对齐 WeKnora 交互视觉

真相源：WeKnora `frontend/src/utils/knowledgeChunksDisplay.ts`、`views/chat/components/tool-results/KnowledgeChunksList.vue`、`ChunkDetail.vue`（2026-12-05 抓取，本地 /tmp 有副本）。

1. **摘要行**："`「{query}」` 匹配 **N** 条"，样式对齐 results-summary-text（次级文字色、strong 加粗）；N=0 时展示无匹配空态，附诊断提示（"可能是无匹配，也可能是 KB 未索引完成，请检查文档 parse_status"——对齐 WeKnora CLI emptyContentSearchHint 语义）。
2. **答案区**（新增，摘要行之下）：渲染 `answer`（markdown 简版即可）；`answer_refs` 渲染为引用徽标，点击滚动/高亮对应 chunk 卡片。
3. **chunk 卡片列表**：保留既有信息密度（排名、score.toFixed(4)、vector_score/sparse_score、legs 徽标、file_name、locators），视觉对齐 WeKnora 卡片风格。
4. **详情面板**：字段布局对齐 ChunkDetail.vue——chunk_id（code 样式）/ 文档 ID / 位置 / 内容长度 / 完整内容 / 复制按钮；保留既有 DocLocateView 原文定位入口。

### 2.3 类型同步

`kbAdminApi.ts`：searchTest 入参加 `rerank_enabled?` / `with_answer?`；返回类型加 `answer?` / `answer_refs?`；补齐 `KBSearchHit.graph_truncations` 缺失字段。

## 3. 不做的事（明确排除）

- 不新增 RPC 方法（`kb.search.test` 一个方法承载全部）。
- 不做流式答案推送（裁决：同步）。
- 不搬 WeKnora agent 形态的工具调用/引用语法运行时指令——单次调用按 1.4 渲染。
- 不做租户级检索配置面（RetrievalSettings.vue 三 tab）——检索参数维持代码常量，本批只做面板可配项。
- 不动 `SearchHit` 字段与检索编排本身（SimpleKB.Retrieve 链零改动）。

## 4. 测试

- 单测：占位符渲染校验（1.4）、rerank_enabled=false 跳过 rerank 腿、with_answer 链（MockLLM）、0 结果不调 LLM。
- 集成：`kb.search.test` 带 with_answer 的端到端（MockLLM 注入 config.yaml 主模型位），断言 answer/answer_refs/hits 一致性；沿用 `suite.Run` 硬要求。

## 5. 已知偏差

无。WeKnora chat 为 agent 形态（工具循环 + 运行时引用指令），本面板为单次调用形态——这是产品形态差异而非对齐偏差，第 3 节已显式排除。
