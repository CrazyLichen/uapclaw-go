package skill_call

import (
	"fmt"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// BuildConversationSnippet 构建紧凑对话片段用于 LLM 提示词上下文。
// Python: optimizer/skill_call/conversation_snippet.py build_conversation_snippet
func BuildConversationSnippet(messages []map[string]any, maxMessages, contentPreviewChars int, language string) string {
	if len(messages) == 0 {
		return ""
	}
	recent := messages
	if maxMessages > 0 && len(messages) > maxMessages {
		recent = messages[len(messages)-maxMessages:]
	}
	lines := make([]string, 0, len(recent))
	for i, msg := range recent {
		role := getStrFromMap(msg, "role", "unknown")
		text := strings.TrimSpace(extractTextFromMessage(msg))
		if text == "" {
			if language == "cn" {
				text = "(无文本)"
			} else {
				text = "(No text)"
			}
		}
		budget := contentPreviewChars
		if i >= len(recent)-5 {
			budget = contentPreviewChars * 2
		}
		if runeLen(text) > budget {
			origLen := runeLen(text)
			text = truncateRunes(text, budget)
			if language == "cn" {
				text += fmt.Sprintf("\n... [已截断，原始长度 %d 字符]", origLen)
			} else {
				text += fmt.Sprintf("\n... [truncated, original %d chars]", origLen)
			}
		}
		var prefix string
		toolCalls := toolCallsOf(msg)
		if role == "assistant" && len(toolCalls) > 0 {
			names := make([]string, 0, len(toolCalls))
			for _, tc := range toolCalls {
				names = append(names, fmt.Sprint(trajectory.ToolCallName(tc)))
			}
			prefix = fmt.Sprintf("[assistant] (tool_calls: %s)\n  ", strings.Join(names, ", "))
		} else {
			prefix = fmt.Sprintf("[%s] ", role)
		}
		lines = append(lines, prefix+text)
	}
	return strings.Join(lines, "\n")
}

// extractTextFromMessage 从消息 content 提取文本（str / block 列表 / 兜底字符串化）。
// Python: conversation_snippet.py _extract_text
func extractTextFromMessage(msg map[string]any) string {
	content, ok := msg["content"]
	if !ok || content == nil {
		return ""
	}
	switch value := content.(type) {
	case string:
		return value
	case []any:
		parts := make([]string, 0, len(value))
		for _, block := range value {
			switch item := block.(type) {
			case map[string]any:
				parts = append(parts, getStrFromMap(item, "text", ""))
			case string:
				parts = append(parts, item)
			}
		}
		return strings.Join(parts, "\n")
	default:
		return fmt.Sprint(value)
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// toolCallsOf 提取消息的 tool_calls 列表（兼容 []any 与 []map[string]any）。
func toolCallsOf(msg map[string]any) []map[string]any {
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

// runeLen 返回 Unicode 码点数（对齐 Python len(str) 语义）。
func runeLen(text string) int {
	return len([]rune(text))
}

// truncateRunes 按 Unicode 码点数截断（避免中文字符字节切片损坏）。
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
