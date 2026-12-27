package ttse

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// writeToolNames 写/改文件的工具名集合。
// Python: trajectory_adapter.py _WRITE_TOOL_NAMES
var writeToolNames = map[string]bool{"write_file": true, "edit_file": true}

// pathArgKeys 写工具参数中可能的路径键（按顺序取第一个非空）。
// Python: trajectory_adapter.py _PATH_ARG_KEYS
var pathArgKeys = []string{
	"output_path", "file_path", "path", "filename", "save_path", "outfile", "output_file",
}

// ──────────────────────────── 导出函数 ────────────────────────────

// CountToolCalls 统计 assistant 消息的 tool_calls 总数。
// Python: trajectory_adapter.py:104-113 count_tool_calls
func CountToolCalls(messages []map[string]any) int {
	total := 0
	for _, msg := range messages {
		if messageRole(msg) != "assistant" {
			continue
		}
		total += len(messageToolCalls(msg))
	}
	return total
}

// ExtractOutputPaths 收集 write_file/edit_file 的路径参数（去重保序、上限 maxPaths）。
// Python: trajectory_adapter.py:116-139 extract_output_paths
func ExtractOutputPaths(messages []map[string]any, maxPaths int) []string {
	seen := map[string]bool{}
	paths := make([]string, 0)
	for _, msg := range messages {
		if messageRole(msg) != "assistant" {
			continue
		}
		for _, call := range messageToolCalls(msg) {
			name := fmt.Sprint(trajectory.ToolCallName(call))
			if name == "<nil>" || name == "" || !writeToolNames[name] {
				continue
			}
			args := coerceArgsDict(trajectory.ToolCallArguments(call))
			path := pathFromArgs(args)
			if path == "" || seen[path] {
				continue
			}
			seen[path] = true
			paths = append(paths, path)
			if maxPaths > 0 && len(paths) >= maxPaths {
				return paths
			}
		}
	}
	return paths
}

// ExtractFinalReply 取最后一条无 tool_calls 的非空 assistant 回复并截断到 maxChars。
// Python: trajectory_adapter.py:142-160 extract_final_reply
func ExtractFinalReply(messages []map[string]any, maxChars int) string {
	for i := len(messages) - 1; i >= 0; i-- {
		msg := messages[i]
		if messageRole(msg) != "assistant" {
			continue
		}
		if len(messageToolCalls(msg)) > 0 {
			continue
		}
		content := strings.TrimSpace(contentToStr(msg["content"]))
		if content == "" {
			continue
		}
		if maxChars > 0 && runeLen(content) > maxChars {
			return truncateRunes(content, maxChars)
		}
		return content
	}
	return ""
}

// MessagesToTrajectoryText 将消息展平为 USER/THOUGHT/ACTION/OBSERVATION 行。
// budget>0 且超出时保留尾部；budget<=0 不截断。
// Python: trajectory_adapter.py:163-207 messages_to_trajectory_text
func MessagesToTrajectoryText(messages []map[string]any, budget int) string {
	lines := make([]string, 0, len(messages))
	for _, msg := range messages {
		role := messageRole(msg)
		if role == "system" {
			continue
		}
		content := strings.TrimSpace(contentToStr(msg["content"]))
		switch role {
		case "user":
			if content != "" {
				lines = append(lines, "USER: "+content)
			}
		case "assistant":
			if content != "" {
				lines = append(lines, "THOUGHT: "+content)
			}
			lines = append(lines, extractToolCallLines(msg)...)
		case "tool":
			name := stringField(msg["name"], "tool")
			lines = append(lines, fmt.Sprintf("OBSERVATION [%s]: %s", name, content))
		default:
			if content != "" {
				lines = append(lines, strings.ToUpper(role)+": "+content)
			}
		}
	}
	text := strings.Join(lines, "\n")
	if budget > 0 && runeLen(text) > budget {
		runes := []rune(text)
		text = string(runes[len(runes)-budget:])
	}
	return text
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// contentToStr 把 content 转为字符串（非字符串用 JSON 序列化）。
// Python: trajectory_adapter.py:16-24 _content_to_str
func contentToStr(content any) string {
	if content == nil {
		return ""
	}
	if text, ok := content.(string); ok {
		return text
	}
	encoded, err := json.Marshal(content)
	if err != nil {
		return fmt.Sprint(content)
	}
	return string(encoded)
}

// messageRole 读取消息 role（缺省空串）。
func messageRole(msg map[string]any) string {
	if msg == nil {
		return ""
	}
	if text, ok := msg["role"].(string); ok {
		return text
	}
	return ""
}

// messageToolCalls 读取消息 tool_calls 列表（兼容两种切片形态）。
func messageToolCalls(msg map[string]any) []map[string]any {
	if msg == nil {
		return nil
	}
	switch value := msg["tool_calls"].(type) {
	case []map[string]any:
		return value
	case []any:
		out := make([]map[string]any, 0, len(value))
		for _, item := range value {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	default:
		return nil
	}
}

// extractToolCallLines 把 assistant tool_calls 渲染为 ACTION 行。
// Python: trajectory_adapter.py:27-43 _extract_tool_calls
func extractToolCallLines(msg map[string]any) []string {
	calls := messageToolCalls(msg)
	if len(calls) == 0 {
		return nil
	}
	rendered := make([]string, 0, len(calls))
	for _, call := range calls {
		name := fmt.Sprint(trajectory.ToolCallName(call))
		if name == "<nil>" || name == "" {
			name = "tool"
		}
		args := trajectory.ToolCallArguments(call)
		var argsText string
		if args == nil {
			argsText = "None"
		} else {
			switch value := args.(type) {
			case map[string]any, []any:
				encoded, err := json.Marshal(value)
				if err != nil {
					argsText = fmt.Sprint(value)
				} else {
					argsText = string(encoded)
				}
			default:
				argsText = fmt.Sprint(value)
			}
		}
		rendered = append(rendered, fmt.Sprintf("ACTION: %s(%s)", name, argsText))
	}
	return rendered
}

// coerceArgsDict 把工具参数归一为 map（JSON 字符串解析失败返回空 map）。
// Python: trajectory_adapter.py:84-93 _coerce_args_dict
func coerceArgsDict(args any) map[string]any {
	if m, ok := args.(map[string]any); ok {
		return m
	}
	if text, ok := args.(string); ok && strings.TrimSpace(text) != "" {
		var parsed map[string]any
		if err := json.Unmarshal([]byte(text), &parsed); err == nil {
			return parsed
		}
	}
	return map[string]any{}
}

// pathFromArgs 按 pathArgKeys 顺序取第一个非空字符串路径。
// Python: trajectory_adapter.py:96-101 _path_from_args
func pathFromArgs(args map[string]any) string {
	for _, key := range pathArgKeys {
		if value, ok := args[key]; ok {
			if text, ok := value.(string); ok && strings.TrimSpace(text) != "" {
				return strings.TrimSpace(text)
			}
		}
	}
	return ""
}

// stringField 读取 map 中字符串字段（缺失/非串回退默认值）。
func stringField(value any, fallback string) string {
	if text, ok := value.(string); ok && text != "" {
		return text
	}
	return fallback
}

// runeLen 返回 Unicode 码点数（对齐 Python len(str) 语义）。
func runeLen(text string) int { return len([]rune(text)) }

// truncateRunes 按 Unicode 码点数截断（避免中文按字节切片损坏）。
func truncateRunes(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}
