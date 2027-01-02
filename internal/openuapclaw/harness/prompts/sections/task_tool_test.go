package sections

import (
	"strings"
	"testing"
)

// ──────────────────────────── 常量 ────────────────────────────

// wantTaskPromptCN 上游 sections/task_tool.py TASK_SYSTEM_PROMPT_CN 逐字节副本。
const wantTaskPromptCN = `# 子智能体使用规则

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

// wantTaskPromptEN 上游 sections/task_tool.py TASK_SYSTEM_PROMPT_EN 逐字节副本。
const wantTaskPromptEN = `# Subagent Usage Rules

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

// ──────────────────────────── 导出函数 ────────────────────────────

// TestTaskSection_逐字节对齐上游 校验 CN/EN 任务提示逐字节对齐 Python。
func TestTaskSection_逐字节对齐上游(t *testing.T) {
	if got := BuildTaskSystemPrompt("cn"); got != wantTaskPromptCN {
		t.Fatalf("CN 任务提示与上游不一致:\n got=%q\nwant=%q", got, wantTaskPromptCN)
	}
	if got := BuildTaskSystemPrompt("en"); got != wantTaskPromptEN {
		t.Fatalf("EN 任务提示与上游不一致:\n got=%q\nwant=%q", got, wantTaskPromptEN)
	}
	if got := BuildTaskSystemPrompt("fr"); got != wantTaskPromptCN {
		t.Fatalf("未知语言应回退 CN，实际 %q", got)
	}
	section := BuildTaskSection("cn", "")
	if section.Name != SectionTaskTool || section.Priority != 80 {
		t.Fatalf("节属性不符: name=%q priority=%d", section.Name, section.Priority)
	}
}

// TestTaskSection_扩展追加格式 校验 extension 追加格式与空白边界。
func TestTaskSection_扩展追加格式(t *testing.T) {
	section := BuildTaskSection("cn", "X")
	want := strings.TrimRight(wantTaskPromptCN, " \t\r\n") + "\n\nX\n"
	if got := section.Content["cn"]; got != want {
		t.Fatalf("扩展追加格式不符:\n got=%q\nwant=%q", got, want)
	}
	section = BuildTaskSection("en", "  X  \n")
	wantEN := strings.TrimRight(wantTaskPromptEN, " \t\r\n") + "\n\nX\n"
	if got := section.Content["en"]; got != wantEN {
		t.Fatalf("EN 扩展追加格式不符:\n got=%q\nwant=%q", got, wantEN)
	}
	for _, ext := range []string{"", "   ", "\n\t "} {
		section = BuildTaskSection("cn", ext)
		if got := section.Content["cn"]; got != wantTaskPromptCN {
			t.Fatalf("ext=%q 不应追加，got=%q", ext, got)
		}
	}
}
