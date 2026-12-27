package metis

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// stepTextMax 单步文本截断上限。
	// Python: trajectory_text.py:21 _STEP_TEXT_MAX = 1500
	stepTextMax = 1500
	// trajectoryTextMax 轨迹文本总截断上限。
	// Python: trajectory_text.py:22 _TRAJECTORY_TEXT_MAX = 20000
	trajectoryTextMax = 20000
)

// ──────────────────────────── 导出函数 ────────────────────────────

// RenderTrajectoryText 将规范轨迹渲染为紧凑的编号转录文本。
// Python: trajectory_text.py:79 render_trajectory_text
func RenderTrajectoryText(traj *trajectory.Trajectory) string {
	if traj == nil {
		return ""
	}
	spans := trajectory.IterSpans(traj)
	sort.SliceStable(spans, func(i, j int) bool {
		return spanSortKeyLess(trajectory.SpanSortKeyOf(spans[i]), trajectory.SpanSortKeyOf(spans[j]))
	})
	blocks := make([]string, 0, len(spans))
	for _, span := range spans {
		kind := trajectory.SpanCategory(span)
		var body, label string
		switch kind {
		case "llm":
			body = llmSpanText(span)
			label = "assistant"
		case "tool":
			body = toolSpanText(span)
			label = "tool"
		default:
			continue
		}
		if err := trajectory.ReadSpanError(span); err != nil {
			errMap := map[string]any{"status": err.Status}
			if err.Message != "" {
				errMap["message"] = err.Message
			}
			if err.Exception != nil {
				errMap["exception"] = err.Exception
			}
			body += "\nerror: " + clipText(asText(errMap), 300)
		}
		blocks = append(blocks, fmt.Sprintf("[step %d | %s]\n%s", len(blocks)+1, label, body))
	}
	text := strings.Join(blocks, "\n\n")
	runes := []rune(text)
	if len(runes) > trajectoryTextMax {
		return string(runes[:trajectoryTextMax-3]) + "..."
	}
	return text
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// clipText 去除首尾空白并按字符数截断。
// Python: trajectory_text.py:25 _clip
func clipText(text string, limit int) string {
	if limit <= 0 {
		limit = stepTextMax
	}
	text = strings.TrimSpace(text)
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit-3]) + "..."
}

// asText 将任意值转为文本（缺失→空串；字符串原样；其它 JSON 文本）。
// Python: trajectory_text.py:30 _as_text
func asText(value any) string {
	if value == nil {
		return ""
	}
	if s, ok := value.(string); ok {
		return s
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err == nil {
		return strings.TrimSuffix(buf.String(), "\n")
	}
	return fmt.Sprint(value)
}

// toolCallName 从 tool_call 映射中提取函数名。
// Python: trajectory_text.py:44 _tool_call_name
func toolCallName(call any) string {
	callMap, ok := call.(map[string]any)
	if !ok {
		return ""
	}
	if fn, ok := callMap["function"].(map[string]any); ok {
		if name := truthyString(callMap["name"]); name != "" {
			return name
		}
		return truthyString(fn["name"])
	}
	return truthyString(callMap["name"])
}

// truthyString Python str(x or "") 近似。
func truthyString(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return pyStr(v)
}

// llmSpanText 渲染一个 llm span 的完成内容与工具调用名。
// Python: trajectory_text.py:53 _llm_span_text
func llmSpanText(span map[string]any) string {
	_, completions := trajectory.ReadLLMExchange(span)
	contents := []string{}
	toolCalls := []string{}
	for _, message := range completions {
		content := asText(message["content"])
		if content != "" {
			contents = append(contents, clipText(content, stepTextMax))
		}
		calls, _ := message["tool_calls"].([]any)
		for _, call := range calls {
			if name := toolCallName(call); name != "" {
				toolCalls = append(toolCalls, name)
			}
		}
	}
	parts := append([]string{}, contents...)
	if len(toolCalls) > 0 {
		parts = append(parts, "calls: "+strings.Join(toolCalls, ", "))
	}
	if len(parts) == 0 {
		return "(no content)"
	}
	return strings.Join(parts, "\n")
}

// toolSpanText 渲染一个 tool span 的名称/参数/结果。
// Python: trajectory_text.py:68 _tool_span_text
func toolSpanText(span map[string]any) string {
	call := trajectory.ReadToolCall(span)
	name := truthyString(call["name"])
	if name == "" {
		name = truthyString(span["name"])
	}
	lines := []string{"tool: " + name}
	args := clipText(asText(call["input"]), 400)
	result := clipText(asText(call["output"]), stepTextMax)
	if args != "" {
		lines = append(lines, "args: "+args)
	}
	if result != "" {
		lines = append(lines, "result: "+result)
	}
	return strings.Join(lines, "\n")
}

// spanSortKeyLess 比较两个 SpanSortKey（对齐 spans.py span_sort_key 顺序）。
func spanSortKeyLess(a, b trajectory.SpanSortKey) bool {
	if a.StartTime != b.StartTime {
		return a.StartTime < b.StartTime
	}
	if a.EndTime != b.EndTime {
		return a.EndTime < b.EndTime
	}
	if a.TraceID != b.TraceID {
		return a.TraceID < b.TraceID
	}
	return a.SpanID < b.SpanID
}
