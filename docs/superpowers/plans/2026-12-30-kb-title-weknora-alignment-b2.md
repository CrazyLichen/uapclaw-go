# KB 标题对齐批 B2 实施计划：modelcontext 引用协议 + 附图回退

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 移植 WeKnora `internal/modelcontext` 子集（8 文件，句柄注册/ProtocolPrompt/ModelToolResult JSON/流式 `<ref/>` 展开防护），接线进 kb.search.test 答案面终态（对齐 WK chat pipeline prepareMessagesWithModelContext），回退「正文命中即附图」偏差对齐 WK 口径，前端渲染 `<kb>` 引用，附服务+界面 e2e。

**Architecture:** 新包 `internal/swarm/server/kbadmin/modelcontext/`（与消费方 kbadmin 同域）；WK 源码逐字移植仅改包名，外部类型经 `wkshim.go` 最小 shim（字段清单见 Task 1，全部来自已核实的真实消费面）；Registry 精简去 resources/issues/mcp 三字段（偏差 D-KB-T-7）。工作树：`.codebuddy/worktrees/kb-title-weknora-b2`（基于 B1 tip e40b3914f，已就位）。WK 真相源：`/home/opensource/WeKnora/internal/modelcontext/`。

**Tech Stack:** Go（stdlib 为主）、kbadmin itest 约定、fake SSE LLM、frontend node --test。

**⚠️ 执行须知：**
- Bash cwd 每次调用重置回主仓，**每条命令显式 `cd /home/opensource/uap-claw-go/.codebuddy/worktrees/kb-title-weknora-b2`**。
- 移植纪律（规则 9/12）：WK 文件逐字复制，只允许改①package 行不变（包名同为 modelcontext）②import 路径 ③本计划适配点清单里明确列出的行；其他任何行不得改动。适配点逐条进 spec 偏差表。
- 上游测试随源码逐字迁移（同适配规则），作为移植正确性的判据。

---

### Task 1: 包骨架 + wkshim.go（外部类型 shim）

**Files:**
- Create: `internal/swarm/server/kbadmin/modelcontext/doc.go`
- Create: `internal/swarm/server/kbadmin/modelcontext/wkshim.go`

- [ ] **Step 1: 写 doc.go**（包文档，含文件树与「对应 WK 代码」标注，按规则 1 模板；文件树随任务推进补齐）

```go
// Package modelcontext 提供检索引用协议的模型上下文注册表：request-local
// 句柄（chunk://N）注册与双向解码、ProtocolPrompt 注入、检索结果
// ModelToolResult JSON 渲染、流式 <ref/>→<kb> 展开与半截 tag 扣字防护、
// 裸 ID 泄漏审计。逐字移植 Tencent/WeKnora internal/modelcontext 子集
// （MIT License；来源版本 2026-12-30 抓取），适配点见 spec
// 2026-12-30-kb-title-weknora-alignment-design.md 偏差表 D-KB-T-6/7。
//
// 文件目录：
//
//	modelcontext/
//	├── doc.go            # 包文档
//	├── wkshim.go         # WK 外部类型最小 shim（chat.Message/types.SearchResult/ToolResult）
//	├── handles.go        # 简单句柄表（WK 逐字）
//	├── handle_table.go   # 泛型句柄表（WK 逐字）
//	├── sources.go        # 检索命中注册 + 文本编解码（WK 逐字）
//	├── citations.go      # ProtocolPrompt + <ref/> 展开（WK 逐字）
//	├── stream.go         # 流式扣字（WK 逐字，去资源分支）
//	├── model_output.go   # ModelToolResult 渲染（WK 逐字）
//	├── leaks.go          # 裸 ID 泄漏审计（WK 逐字）
//	└── registry.go      # Registry 门面（精简版）
//
// 对应 Python/Go 上游代码：Tencent/WeKnora internal/modelcontext/
package modelcontext
```

- [ ] **Step 2: 写 wkshim.go**（字段清单来自依赖闭包 grep——只含 WK 源码真实读取的字段；message 形态对齐 `chat.Message` 使移植代码零改动编译）

```go
package modelcontext

// wkshim.go WK 外部类型最小 shim（依赖闭包盘点 2026-12-30：sources/
// model_output/leaks/registry 实际读取的字段全集；字段名与 WK types/chat
// 包逐一同名，移植代码零改动）。适配偏差 D-KB-T-7：resources/issues/mcp
// 相关类型不引入。

// SearchResult 检索命中（WK types.SearchResult 的注册面字段子集，
// sources.go RegisterSearchResults :178-192 读取集）
type SearchResult struct {
	// ID chunk 主键
	ID string
	// KnowledgeID 文档 ID
	KnowledgeID string
	// KnowledgeBaseID 知识库 ID
	KnowledgeBaseID string
	// KnowledgeTitle 文档标题
	KnowledgeTitle string
	// KnowledgeFilename 文档文件名
	KnowledgeFilename string
	// ChunkIndex 文档内序号
	ChunkIndex int
	// ChunkType 分块类型
	ChunkType string
}

// ToolResult 工具结果渲染输入（WK types.ToolResult 渲染面字段子集，
// model_output.go / registry.go 读取集）
type ToolResult struct {
	// Success 成功标记（失败走 failedToolModelText 分支）
	Success bool
	// Output 文本输出
	Output string
	// Error 失败文案
	Error string
	// Data 结构化数据（search_results 行）
	Data map[string]interface{}
}

// MessageContentPart 多模态内容段（WK chat.MessageContentPart 子集）
type MessageContentPart struct {
	// Type 段类型（text/image_url）
	Type string
	// Text 文本
	Text string
}

// ToolCall 工具调用（WK chat.ToolCall 子集；本包 DecodeToolCalls 链消费）
type ToolCall struct {
	// Function 函数调用体
	Function struct {
		// Name 函数名
		Name string
		// Arguments JSON 参数串
		Arguments string
	}
}

// Message 消息（WK chat.Message 子集，leaks.go/registry.go 读取集）
type Message struct {
	// Role 角色
	Role string
	// Content 文本内容
	Content string
	// ReasoningContent 思考内容
	ReasoningContent string
	// MultiContent 多模态内容
	MultiContent []MessageContentPart
	// ToolCalls 工具调用
	ToolCalls []ToolCall
}
```

- [ ] **Step 3: 编译验证**

Run: `cd /home/opensource/uap-claw-go/.codebuddy/worktrees/kb-title-weknora-b2 && go build ./internal/swarm/server/kbadmin/modelcontext/`
Expected: 无输出（编译通过）

- [ ] **Step 4: Commit**

```bash
git add internal/swarm/server/kbadmin/modelcontext/doc.go internal/swarm/server/kbadmin/modelcontext/wkshim.go
git commit -m "feat(kbadmin): modelcontext 包骨架 + WK 外部类型 shim（依赖闭包盘点字段全集）"
```

---

### Task 2: handles.go + handle_table.go 逐字移植（纯 stdlib）

**Files:**
- Create: `internal/swarm/server/kbadmin/modelcontext/handles.go`（← WK 同名）
- Create: `internal/swarm/server/kbadmin/modelcontext/handle_table.go`（← WK 同名）
- Create: `internal/swarm/server/kbadmin/modelcontext/handles_test.go`（← WK `internal/modelcontext/` 下对应测试；若 WK 无独立测试文件则跳过）

- [ ] **Step 1: 逐字复制**

```bash
cd /home/opensource/uap-claw-go/.codebuddy/worktrees/kb-title-weknora-b2
for f in handles handle_table; do
  cp /home/opensource/WeKnora/internal/modelcontext/$f.go internal/swarm/server/kbadmin/modelcontext/$f.go
done
ls /home/opensource/WeKnora/internal/modelcontext/ | grep -i "handle" # 查有无独立 _test 文件，有则同法复制 *_test.go
```

（两文件零外部依赖、package 名同为 modelcontext，预期零适配。）

- [ ] **Step 2: 编译 + 测试**

Run: `cd /home/opensource/uap-claw-go/.codebuddy/worktrees/kb-title-weknora-b2 && go build ./internal/swarm/server/kbadmin/modelcontext/ && go test ./internal/swarm/server/kbadmin/modelcontext/ -v`
Expected: 编译过；有测试则全 PASS

- [ ] **Step 3: Commit**

```bash
git add internal/swarm/server/kbadmin/modelcontext/
git commit -m "feat(kbadmin): modelcontext 句柄表逐字移植（WK handles/handle_table）"
```

---

### Task 3: sources.go 移植

**Files:**
- Create: `internal/swarm/server/kbadmin/modelcontext/sources.go`（← WK 同名，568 行）

- [ ] **Step 1: 逐字复制 + 适配点核查**

```bash
cd /home/opensource/uap-claw-go/.codebuddy/worktrees/kb-title-weknora-b2
cp /home/opensource/WeKnora/internal/modelcontext/sources.go internal/swarm/server/kbadmin/modelcontext/sources.go
```

适配点核查（预期为零——`chat.Message/MessageContentPart/ToolCall` 与 `types.SearchResult/WikiSourceKnowledgeID` 已由 wkshim 覆盖；若编译报 `types.WikiSourceKnowledgeID` 未定义，在 wkshim.go 补：

```go
// WikiSourceKnowledgeID wiki 来源知识 ID（WK types 同名常量/类型；sources.go
// registerSourceIDByKey 键空间判定消费）
type WikiSourceKnowledgeID = string
```

以 WK 原定义形态为准（`grep -n "WikiSourceKnowledgeID" /home/opensource/WeKnora/internal/types/` 查原形后照搬）。）

- [ ] **Step 2: 编译验证**

Run: `cd /home/opensource/uap-claw-go/.codebuddy/worktrees/kb-title-weknora-b2 && go build ./internal/swarm/server/kbadmin/modelcontext/`
Expected: 通过（citations 未移植前 sources 单独可编译——确认其 import 无 citations 内符号）

- [ ] **Step 3: Commit**

```bash
git add internal/swarm/server/kbadmin/modelcontext/
git commit -m "feat(kbadmin): modelcontext sources 逐字移植（检索命中注册/文本编解码）"
```

---

### Task 4: citations.go + stream.go 移植（StreamDecoder 去资源分支）

**Files:**
- Create: `internal/swarm/server/kbadmin/modelcontext/citations.go`（← WK 同名，390 行）
- Create: `internal/swarm/server/kbadmin/modelcontext/stream.go`（← WK 同名，296 行，**唯一适配点**）

- [ ] **Step 1: 复制 citations.go（预期零适配）**

```bash
cd /home/opensource/uap-claw-go/.codebuddy/worktrees/kb-title-weknora-b2
cp /home/opensource/WeKnora/internal/modelcontext/citations.go internal/swarm/server/kbadmin/modelcontext/citations.go
cp /home/opensource/WeKnora/internal/modelcontext/stream.go internal/swarm/server/kbadmin/modelcontext/stream.go
```

- [ ] **Step 2: stream.go 唯一适配点——resourceStreamDecoder/orphanResourceStreamFilter 删除**

WK `StreamDecoder`（stream.go:228+）组合了 citationStreamExpander + resourceStreamDecoder + orphanResourceStreamFilter。resources 不移植（D-KB-T-7），适配：

```go
// StreamDecoder 流式解码器（WK stream.go:228 同名精简：citationStreamExpander
// 保留；resourceStreamDecoder/orphanResourceStreamFilter 属 resources 链
// 不移植——偏差 D-KB-T-7）
type StreamDecoder struct {
	citations *citationStreamExpander
	// （删除 WK 的 resource/orphan 字段）
}

func (d *StreamDecoder) Feed(chunk string) string {
	return d.citations.Feed(chunk) // 删除 resource/orphan 级联
}

func (d *StreamDecoder) Flush() string {
	return d.citations.Flush() // 同上
}
```

（以 WK 原文为基础只删 resource/orphan 相关行；`NewStreamDecoder` 构造同样只留 citations 一路。删除行数在 commit message 记录。）

- [ ] **Step 3: 编译验证**

Run: `cd /home/opensource/uap-claw-go/.codebuddy/worktrees/kb-title-weknora-b2 && go build ./internal/swarm/server/kbadmin/modelcontext/ && go vet ./internal/swarm/server/kbadmin/modelcontext/`
Expected: 通过

- [ ] **Step 4: Commit**

```bash
git add internal/swarm/server/kbadmin/modelcontext/
git commit -m "feat(kbadmin): modelcontext citations+stream 逐字移植（StreamDecoder 去资源分支，D-KB-T-7）"
```

---

### Task 5: model_output.go + leaks.go 移植

**Files:**
- Create: `internal/swarm/server/kbadmin/modelcontext/model_output.go`（← WK 同名，982 行）
- Create: `internal/swarm/server/kbadmin/modelcontext/leaks.go`（← WK 同名，148 行）

- [ ] **Step 1: 复制两文件**

```bash
cd /home/opensource/uap-claw-go/.codebuddy/worktrees/kb-title-weknora-b2
cp /home/opensource/WeKnora/internal/modelcontext/model_output.go internal/swarm/server/kbadmin/modelcontext/model_output.go
cp /home/opensource/WeKnora/internal/modelcontext/leaks.go internal/swarm/server/kbadmin/modelcontext/leaks.go
```

- [ ] **Step 2: 适配点核查**

model_output.go 依赖 `types.ToolResult`（shim 已含 Success/Output/Error/Data）；`OutputFiles` 字段若被读取（`outputFilesPrompt(result)` 在 registry.go，model_output 内 grep 确认）——grep `result.OutputFiles`：

```bash
grep -n "OutputFiles" /home/opensource/WeKnora/internal/modelcontext/model_output.go
```

有则在 wkshim.go ToolResult 补：

```go
	// OutputFiles 输出文件清单（WK types.ToolResult 同名；渲染尾部文件提示段）
	OutputFiles []string
```

（以 WK 原字段类型为准照搬。）database_query/document_info/graph 渲染分支**保留不删**（纯函数、无外部依赖，分发按 display_type 自然不命中——YAGNI 例外：删除会破坏逐字对齐，保留并注明不消费）。

- [ ] **Step 3: 编译验证 + Commit**

```bash
cd /home/opensource/uap-claw-go/.codebuddy/worktrees/kb-title-weknora-b2 && go build ./internal/swarm/server/kbadmin/modelcontext/ && go vet ./internal/swarm/server/kbadmin/modelcontext/
git add internal/swarm/server/kbadmin/modelcontext/
git commit -m "feat(kbadmin): modelcontext model_output+leaks 逐字移植"
```

---

### Task 6: registry.go 门面精简移植

**Files:**
- Create: `internal/swarm/server/kbadmin/modelcontext/registry.go`（← WK 同名 364 行，**适配点最多**）

- [ ] **Step 1: 复制 + 精简**

```bash
cd /home/opensource/uap-claw-go/.codebuddy/worktrees/kb-title-weknora-b2
cp /home/opensource/WeKnora/internal/modelcontext/registry.go internal/swarm/server/kbadmin/modelcontext/registry.go
```

适配点（逐条执行并在 spec D-KB-T-7 记录）：
1. `Registry` struct 删 `resources/issues/mcpServers/mcpTools` 四字段；`NewRegistry` 相应只构造 `sources`。
2. 删除方法：`DecodeToolCalls`/`DecodeResponse`/`OrphanResourceHandles`/`RegisterIssue`/`EncodeKnownIssues`/`EncodeMessages`/`DecodeOutputText`（全部 resources/mcp/agent 工具循环消费面，本仓检索面无调用方；`grep -n` 确认删除后包内 0 引用）。
3. 保留方法：`ProtocolPrompt`/`StreamDecoder`/`RegisterChunk`/`RegisterContextChunk`/`RegisterDocument`/`RegisterKnowledgeBase`/`RegisterWeb`/`RegisterSearchResults`/`ChunkHandle`/`CompactKnownText`/`ModelToolResult`/`ModelToolResultForTool`。
4. `ModelToolResultForTool` 内 `r.resources.EncodeText`/`r.mcpSourceCandidates`/`sourceCompactionAllowed` 调用删除——`sourceOutputAllowed` 等 helper 在 tool_policy.go（未移植），以 WK 原实现为准：toolName 为空串时 helper 的返回分支照逻辑内联（`grep -n "func sourceOutputAllowed\|func sourceCompactionAllowed" /home/opensource/WeKnora/internal/modelcontext/tool_policy.go` 读原实现，空 toolName 路径等价替换，替换处加注释引用 WK 行号）。
5. `api.APIAnthropicMessages`/`api.SignatureFor` 相关 import 与代码随 EncodeMessages 删除。

- [ ] **Step 2: 编译 + vet**

Run: `cd /home/opensource/uap-claw-go/.codebuddy/worktrees/kb-title-weknora-b2 && go build ./internal/swarm/server/kbadmin/modelcontext/ && go vet ./internal/swarm/server/kbadmin/modelcontext/`
Expected: 通过；`grep -rn "resources\|mcpServers\|mcpTools\|issues" internal/swarm/server/kbadmin/modelcontext/registry.go` 0 命中

- [ ] **Step 3: Commit**

```bash
git add internal/swarm/server/kbadmin/modelcontext/
git commit -m "feat(kbadmin): modelcontext Registry 门面精简移植（去 resources/issues/mcp，D-KB-T-7）"
```

---

### Task 7: 上游测试迁移

**Files:**
- Create: `internal/swarm/server/kbadmin/modelcontext/` 下测试文件（← WK `*_test.go` 对应子集）

- [ ] **Step 1: 逐字迁移可移植测试**

```bash
cd /home/opensource/uap-claw-go/.codebuddy/worktrees/kb-title-weknora-b2
# 候选（按包内符号覆盖）：
cp /home/opensource/WeKnora/internal/modelcontext/citations_literal_test.go internal/swarm/server/kbadmin/modelcontext/
cp /home/opensource/WeKnora/internal/modelcontext/source_text_test.go internal/swarm/server/kbadmin/modelcontext/
# sources_test.go / registry_test.go / model_output 相关测试逐个评估：
# 引用 resources/mcp/EncodeMessages/DecodeResponse 的用例删除或改写为等价 sources-only 断言（改写处加注释引用原用例名）
grep -rn "resources\|mcp\|EncodeMessages\|DecodeResponse\|RegisterIssue" /home/opensource/WeKnora/internal/modelcontext/sources_test.go | head
```

（sources_test.go 若含大量 resources 用例则只迁 sources 纯函数用例；迁移的每个测试文件头部 package 行改 modelcontext。）

- [ ] **Step 2: 跑包内全部测试**

Run: `cd /home/opensource/uap-claw-go/.codebuddy/worktrees/kb-title-weknora-b2 && go test ./internal/swarm/server/kbadmin/modelcontext/ -v 2>&1 | tail -5`
Expected: 全 PASS（迁移用例数记录进 commit message）

- [ ] **Step 3: Commit**

```bash
git add internal/swarm/server/kbadmin/modelcontext/
git commit -m "test(kbadmin): modelcontext 上游测试迁移（sources-only 子集，resources 用例不迁）"
```

---

### Task 8: streamAnswer 接线（prepareMessagesWithModelContext 等价）

**Files:**
- Modify: `internal/swarm/server/kbadmin/search_answer_prompts.go`（新增 `PrepareMessagesWithModelContext` 等价装配；`BuildSearchAnswerContext` 保留为 rendered_content 中间态）
- Modify: `internal/swarm/server/kbadmin/search_service.go`（streamAnswer：注册 hits → 装配 → 流式 decoder）
- Test: `internal/swarm/server/kbadmin/search_answer_prompts_test.go`

- [ ] **Step 1: 写失败测试**（search_answer_prompts_test.go 追加）

```go
// TestPrepareAnswerMessagesWithModelContext 对齐 WK chat_pipeline
// prepareMessagesWithModelContext（references.go:16-110）：①ProtocolPrompt
// 追加到 system 消息尾部；②{{contexts}} 内的 <documents>+<context id> 中间态
// 整体替换为 ModelToolResult JSON；③JSON 行含 chunk://N 句柄与
// knowledge_title/chunk_index/content。
func TestPrepareAnswerMessagesWithModelContext(t *testing.T) {
	hits := []SearchHit{
		{DocID: "d1", DocTitle: "ESA9100手册", ChunkID: "ck-1", Text: "正文一"},
	}
	system, user, reg := PrepareAnswerMessagesWithModelContext("你是助手", hits, "查询")
	if !strings.Contains(system, "chunk://") || !strings.Contains(system, "<ref") {
		t.Errorf("system 应含 source handling 协议，got %s", system)
	}
	if !strings.Contains(user, `"display_type": "search_results"`) &&
		!strings.Contains(user, `"display_type":"search_results"`) {
		t.Errorf("user 应为 ModelToolResult JSON，got %s", user)
	}
	if !strings.Contains(user, "ESA9100手册") || !strings.Contains(user, "正文一") {
		t.Errorf("user 应含标题与正文，got %s", user)
	}
	if !strings.Contains(user, "chunk://") {
		t.Errorf("chunk_id 应编码为句柄，got %s", user)
	}
	_ = reg
}
```

（JSON 键值分隔形态以 WK ModelOutput 实际输出为准——实施时先跑一次真实渲染采样，断言按采样修，采样值记录进测试注释。）

- [ ] **Step 2: 跑测试确认失败**

Run: `cd /home/opensource/uap-claw-go/.codebuddy/worktrees/kb-title-weknora-b2 && go test ./internal/swarm/server/kbadmin/ -run TestPrepareAnswerMessagesWithModelContext -v`
Expected: FAIL（函数未定义）

- [ ] **Step 3: 实现**（search_answer_prompts.go 追加；对齐 references.go:16-110 结构）

```go
// PrepareAnswerMessagesWithModelContext 检索答案面终态装配（WK chat_pipeline
// prepareMessagesWithModelContext :16-110 等价）：①hits → modelcontext.SearchResult
// 注册（chunk/doc/kb 三级）；②{{contexts}} 中间态（buildDocumentHeader +
// <context id>，persist 语义由 SearchAnswerRef/Refs 承担）整体替换为
// registry.ModelToolResult JSON；③system 追加 ProtocolPrompt。返回 registry
// 供流式 decoder 与引用回填。
func PrepareAnswerMessagesWithModelContext(systemPrompt string, hits []SearchHit, query string) (system, user string, reg *modelcontext.Registry) {
	reg = modelcontext.NewRegistry(true)
	srs := make([]*modelcontext.SearchResult, 0, len(hits))
	for i := range hits {
		srs = append(srs, &modelcontext.SearchResult{
			ID:               hits[i].ChunkID,
			KnowledgeID:      hits[i].DocID,
			KnowledgeBaseID:  "", // kb.search.test 单库请求，KBID 经 hits 扩展字段接入（见 Step 4 注）
			KnowledgeTitle:   hits[i].DocTitle,
			KnowledgeFilename: hits[i].FileName,
			ChunkIndex:       i,
			ChunkType:        "text",
		})
	}
	reg.RegisterSearchResults(srs)

	rendered := BuildSearchAnswerContext(hits) // 中间态（B1 装配）
	rendered = strings.ReplaceAll(rendered, "{{contexts}}", rendered) // no-op 守卫
	modelContexts := reg.ModelToolResult(&modelcontext.ToolResult{
		Success: true,
		Data: map[string]interface{}{
			"display_type": "search_results",
			"results":      answerRows(hits, reg),
		},
	})
	user = strings.Replace(wkKBAnswerContextTemplate, "{{contexts}}", modelContexts, 1)
	user = strings.ReplaceAll(user, "{{current_time}}", "") // 由调用方渲染——见 Step 4
	_ = rendered
	system = systemPrompt + reg.ProtocolPrompt()
	return system, user, reg
}
```

（骨架即此形态；时间/query 占位沿用现有 `RenderSearchAnswerPrompts` 的渲染函数，实施时把两函数合并为一个装配入口避免占位两段渲染——合并后 `RenderSearchAnswerPrompts` 旧签名删除（规则 8），调用点与单测同步改。）

- [ ] **Step 4: streamAnswer 换线**（search_service.go）

`RenderSearchAnswerPrompts(...)` 调用点替换为 `PrepareAnswerMessagesWithModelContext(...)`；fake SSE 流式消费处两侧加 `reg.StreamDecoder()`：

```go
	answerDecoder := reg.StreamDecoder() // 对齐 WK chat_completion_stream.go:127
	// emit 前：chunk = answerDecoder.Feed(chunk)；流末尾 Flush 尾差补发
	// SearchAnswerRef：模型输出 <ref id="chunk://N"/> 经 decoder 展开为 <kb>，
	// Refs 序号从 reg.ChunkHandle/句柄表回填真实 ChunkID（对齐 references.go
	// registry.RegisterSearchResults 后的 citation 面）
```

`SearchHit` 若缺 KBID 字段则补 `KBID string json:"kb_id,omitempty"`（检索面已有 kbID 上下文，透传即可），装配时填 `KnowledgeBaseID`。

- [ ] **Step 5: 跑测试 + 全包回归**

Run: `cd /home/opensource/uap-claw-go/.codebuddy/worktrees/kb-title-weknora-b2 && go test ./internal/swarm/server/kbadmin/ 2>&1 | tail -3 && go build ./... && go vet ./...`
Expected: PASS（旧 prompt 单测按新终态格式改造——`<context id>` 断言改为 JSON 断言者，样本值见 Step 1 注）

- [ ] **Step 6: Commit**

```bash
git add internal/swarm/server/kbadmin/
git commit -m "feat(kbadmin): streamAnswer 接入 modelcontext 终态（ProtocolPrompt+ModelToolResult JSON+流式 decoder，WK references.go 对齐）"
```

---

### Task 9: 附图回退（对齐 WK IsImageEvidence 口径）

**Files:**
- Modify: `internal/swarm/server/kbadmin/image_evidence.go:133-160`（ContextImages 正文占位扩展段）
- Modify: `internal/swarm/server/kbadmin/image_evidence.go:69-81`（IsImageEvidence）
- Test: `internal/swarm/server/kbadmin/image_evidence_test.go`（既有用例反转）

- [ ] **Step 1: 改造 IsImageEvidence（删扩展分支）**

```go
// IsImageEvidence 命中是否建立在图片证据上（WeKnora searchutil
// image_evidence.go:27-36 一比一：image_vector 型命中或其合并替身标记；
// 2026-12-30 用户拍板回退「正文 kbimg:// 占位即证据」扩展——本仓无多模态
// embedder 时附图路径不触发，vision 看图待 image_vector 腿建立后恢复）
func IsImageEvidence(h SearchHit) bool {
	if h == nil { // 按既有签名形态保留 nil 守卫
		return false
	}
	if st, _ := h.Metadata["source_type"].(string); st == "image_vector" {
		return true
	}
	return h.ImageVectorMatch || h.KeptByImageVector // 按既有 metadata 标记字段形态对齐 WK 两 metadata 键
}
```

（实施时以 :72-81 现有实现为基底：删除 `kbimg://` 正文解析分支（:140-160 一带）与注释里 2026-12-15 扩展段；metadata 标记键名沿用本仓既有 `image_vector_match`/`kept_by` 键（grep `mergeImageEvidence` :105-114 的既有键），不发明新键。）

- [ ] **Step 2: 既有用例反转**：`grep -n "kbimg" internal/swarm/server/kbadmin/image_evidence_test.go`——凡「正文占位→附图」断言用例删除（规则 8）；保留/新增一条反向断言：

```go
// TestContextImages_正文命中不附图 WK 口径：正文 chunk 命中不产生图片证据
func (s *ImageEvidenceSuite) TestContextImages_正文命中不附图() {
	// 命中含 kbimg:// 占位的正文 chunk（无 image_vector 标记）→ ContextImages 返回空
}
```

- [ ] **Step 3: 跑测试 + 全包编译**

Run: `cd /home/opensource/uap-claw-go/.codebuddy/worktrees/kb-title-weknora-b2 && go test ./internal/swarm/server/kbadmin/ 2>&1 | tail -3 && go build ./...`
Expected: PASS（search_service 的 vision 附图调用点在 image_vector 恒缺下自然空转，无需改调用侧；确认 `grep -n "ContextImages" internal/swarm/server/kbadmin/search_service.go` 调用仍编译）

- [ ] **Step 4: Commit**

```bash
git add internal/swarm/server/kbadmin/
git commit -m "feat(kbadmin): 附图回退对齐 WK 口径（正文命中即证据扩展删除，D-KB-T-3 反转）"
```

---

### Task 10: 前端 `<kb>` 渲染 + 组件 e2e

**Files:**
- Modify: `internal/swarm/channels/web/frontend/src/features/knowledge/SearchTestPanel.tsx`（answer 渲染）
- Modify: `internal/swarm/channels/web/frontend/src/components/MarkdownRenderer/MarkdownRenderer.tsx`（`<kb>` 标签处理）
- Test: `internal/swarm/channels/web/frontend/tests/`（既有 node --test 约定内追加）

- [ ] **Step 1: 先采样后写**——跑通 Task 8 后从 fake SSE 集成采样一次真实 `<kb>` 输出形态（`grep -n "citationTag" /home/opensource/WeKnora/internal/modelcontext/citations.go:219-243` 读展开模板），把样例写死进测试：

```js
// tests/kbAnswerCitations.test.mjs（node --test 约定；测试数据为 citations.go
// citationTag 采样值——实施时以真实采样替换占位）
import { test } from 'node:test';
import assert from 'node:assert';
// 渲染函数：answer 文本含 <kb chunk_id="…" …>…</kb> 时渲染为可点击引用徽标
// （data-chunk-id → 复用 SearchTestPanel handleRefJump 溯源链）
```

- [ ] **Step 2: MarkdownRenderer 扩展**：新增 `<kb>` 标签 → 引用徽标节点（对齐既有 kbimgImgSrc 的解析风格：输入原文 → 输出可渲染节点）；SearchTestPanel answer 区把徽标点击接到既有 `handleRefJump(ref.chunk_id)`。

- [ ] **Step 3: 跑前端测试**

Run: `cd /home/opensource/uap-claw-go/.codebuddy/worktrees/kb-title-weknora-b2/internal/swarm/channels/web/frontend && node --test tests/ 2>&1 | tail -5`
Expected: 全 PASS

- [ ] **Step 4: Commit**

```bash
git add internal/swarm/channels/web/frontend/
git commit -m "feat(web): 答案 <kb> 引用徽标渲染 + 溯源跳转（前端组件 e2e）"
```

---

### Task 11: 服务 e2e 集成套件 + 全量门槛 + 登记

**Files:**
- Create: `tests/integration/kbadmin/domain31_kbctx_suite_test.go`
- Modify: `tests/integration/kbadmin/domain31_kbtitle_suite_test.go`（附图断言反转——正文命中附图用例删）
- Modify: `docs/superpowers/specs/2026-12-30-kb-title-weknora-alignment-design.md`（偏差表补 D-KB-T-7）
- Modify: `IMPLEMENTATION_PLAN.md`（31.5 节状态行）
- Modify: `internal/swarm/server/kbadmin/doc.go`（文件树补 modelcontext/）

- [ ] **Step 1: e2e 套件**（照 domain31_kbtitle_suite 装配；真实 AgentServer + fake SSE LLM）

```go
//go:build integration

package kbadmin

// domain31_kbctx_suite_test.go 引用协议终态 e2e（spec §2 B2 端到端验证要求）。
// 服务链断言（禁替身）：真实 AgentServer WS 全链 kb.search.test with_answer：
// T1 fake LLM 收到的 user 消息含 ModelToolResult JSON（display_type
// search_results / chunk://N 句柄 / knowledge_title）；T2 system 消息含
// ProtocolPrompt（source handling protocol）；T3 响应流经 StreamDecoder 展开
// <ref/>→<kb> 且 SearchAnswerRef 回填真实 chunk_id；T4 正文命中不附图
// （Task 9 反转断言——fake vision 模型收到的请求无 image_url 段）。
func (s *KBCtxSuite) TestAnswerProtocolEndToEnd() { /* T1-T4 逐断言 */ }
```

- [ ] **Step 2: 跑套件 + 全量集成回归**

Run: `cd /home/opensource/uap-claw-go/.codebuddy/worktrees/kb-title-weknora-b2 && CGO_ENABLED=1 go test -tags "sqlite_fts5 test integration" ./tests/integration/kbadmin/ 2>&1 | tail -3 && go run ./cmd/integration-audit -verify && CGO_ENABLED=1 go test -tags "sqlite_fts5 test" ./... 2>&1 | grep -c -e "^FAIL"`
Expected: kbadmin 全绿；audit 通过；全量 FAILs 仅剩已知环境性红（web dist，22.5 留观）

- [ ] **Step 3: 登记 + Commit + Push**

```bash
cd /home/opensource/uap-claw-go/.codebuddy/worktrees/kb-title-weknora-b2
# doc.go 文件树补 modelcontext/ 七文件行；IMPLEMENTATION_PLAN 31.5 节 B2 行；
# spec 偏差表补 D-KB-T-7（resources/issues/mcp/tool_policy/graph 不移植 + Registry 精简清单）
git add -A && git commit -m "feat(kbadmin): KB 引用协议批 B2 收尾（e2e/登记/偏差表）" && git push -u origin worktree-kb-title-weknora-b2
```

---

## 删除清单（规则 8 验收）

1. `RenderSearchAnswerPrompts` 旧双段渲染签名（Task 8 合并进 PrepareAnswerMessagesWithModelContext）——grep 锚点 0 命中
2. image_evidence.go「正文 kbimg:// 即证据」扩展分支（Task 9）——对应旧用例删除
3. domain31_kbtitle_suite 中正文命中附图断言（Task 11 反转）
4. StreamDecoder 资源分支（Task 4）——`grep -rn "resourceStreamDecoder\|orphanResource" internal/swarm/server/kbadmin/modelcontext/` 0 命中
