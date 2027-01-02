package sections

import (
	"strings"
	"unicode"

	saprompt "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/prompts"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// taskSystemPromptCN 任务工具系统提示（中文，逐字节对齐 Python）
	// Python: TASK_SYSTEM_PROMPT_CN (sections/task_tool.py:65)
	taskSystemPromptCN = `# 子智能体使用规则

子智能体在独立上下文中运行，只把最终结果返回主智能体，适合隔离大量中间信息。

## 应当使用

- 深入阅读两篇及以上相互独立的文档或文件。
- 搜索、抓取或分析三个及以上独立来源。
- 子任务推理密集、工具调用很多或中间结果会明显占用主上下文。
- 多个子任务彼此独立、适合并行执行。

## 不应使用

- 单步工具调用即可完成的简单操作。
- 子任务必须依赖完整对话历史。
- 任务需要实时向用户流式返回中间结果。

## 使用原则

- 多个互不依赖的子任务应并行委派，不要串行等待。
- 在 ` + "`" + `task_description` + "`" + ` 中写清目标、范围、限制和预期输出。
- 主智能体负责汇总、核对和最终交付。
`

	// taskSystemPromptEN 任务工具系统提示（英文，逐字节对齐 Python）
	// Python: TASK_SYSTEM_PROMPT_EN (sections/task_tool.py:29)
	taskSystemPromptEN = `# Subagent Usage Rules

Subagents run in isolated contexts and return only the final result to the main agent, making them suitable for isolating large amounts of intermediate information.

## When to Use

- Deeply read two or more independent documents or files.
- Search, fetch, or analyze three or more independent sources.
- The subtask is reasoning-intensive, requires many tool calls, or its intermediate results would noticeably consume the main context.
- Multiple subtasks are independent and suitable for parallel execution.

## When Not to Use

- A simple operation that can be completed with a single tool call.
- The subtask must depend on the full conversation history.
- The task requires streaming intermediate results to the user in real time.

## Usage Principles

- Delegate independent subtasks in parallel; do not wait for them sequentially.
- Clearly state the objective, scope, constraints, and expected output in ` + "`" + `task_description` + "`" + `.
- The main agent is responsible for synthesis, verification, and final delivery.
`
)

// ──────────────────────────── 导出函数 ────────────────────────────

// BuildTaskSystemPrompt 返回任务工具系统提示（仅用于系统提示注入，语言未命中回退中文）。
// Python: build_task_system_prompt (sections/task_tool.py:99)
func BuildTaskSystemPrompt(language string) string {
	if language == "en" {
		return taskSystemPromptEN
	}
	return taskSystemPromptCN
}

// BuildTaskSection 构建任务工具提示节（priority=80；extension 追加到同一节）。
// Python: build_task_section (sections/task_tool.py:115)
func BuildTaskSection(language, extensionContent string) saprompt.PromptSection {
	content := BuildTaskSystemPrompt(language)
	if strings.TrimFunc(extensionContent, unicode.IsSpace) != "" {
		content = strings.TrimRightFunc(content, unicode.IsSpace) + "\n\n" +
			strings.TrimFunc(extensionContent, unicode.IsSpace) + "\n"
	}
	return saprompt.PromptSection{
		Name:     SectionTaskTool,
		Content:  map[string]string{language: content},
		Priority: 80,
	}
}
