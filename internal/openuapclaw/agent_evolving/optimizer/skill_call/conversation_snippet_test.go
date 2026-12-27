package skill_call

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestBuildConversationSnippet_正常与toolCalls(t *testing.T) {
	messages := []map[string]any{
		{"role": "user", "content": "Hello"},
		{"role": "assistant", "content": "result", "tool_calls": []any{
			map[string]any{"name": "search"},
			map[string]any{"function": map[string]any{"name": "read_file"}},
		}},
		{"role": "tool", "content": ""},
	}
	snippet := BuildConversationSnippet(messages, 30, 300, "en")
	assert.Contains(t, snippet, "[user] Hello")
	assert.Contains(t, snippet, "[assistant] (tool_calls: search, read_file)\n  result")
	assert.Contains(t, snippet, "[tool] (No text)")
}

func TestBuildConversationSnippet_截断与最近5条放宽(t *testing.T) {
	long := strings.Repeat("a", 500)
	messages := []map[string]any{
		{"role": "user", "content": long},
		{"role": "assistant", "content": "ok"},
		{"role": "user", "content": "ok"},
		{"role": "assistant", "content": "ok"},
		{"role": "user", "content": "ok"},
		{"role": "assistant", "content": "ok"},
	}
	snippetCN := BuildConversationSnippet(messages, 30, 300, "cn")
	assert.Contains(t, snippetCN, "已截断，原始长度 500 字符")
	// 最近 5 条 budget = 600，不应截断 500 字符。
	recent := []map[string]any{{"role": "user", "content": long}}
	snippetRecent := BuildConversationSnippet(recent, 30, 300, "en")
	assert.NotContains(t, snippetRecent, "truncated")

	// maxMessages 截取末尾 2 条。
	truncated := BuildConversationSnippet(messages, 2, 300, "en")
	assert.NotContains(t, truncated, "[user] "+long)
	assert.Equal(t, 2, len(strings.Split(truncated, "\n")))
}

func TestBuildConversationSnippet_内容块与空消息(t *testing.T) {
	assert.Equal(t, "", BuildConversationSnippet(nil, 30, 300, "cn"))
	blocks := []map[string]any{
		{"role": "user", "content": []any{
			map[string]any{"text": "line1"},
			"line2",
			42,
		}},
	}
	snippet := BuildConversationSnippet(blocks, 30, 300, "en")
	assert.Contains(t, snippet, "line1\nline2")
	empty := []map[string]any{{"role": "assistant", "content": nil}}
	assert.Contains(t, BuildConversationSnippet(empty, 30, 300, "cn"), "(无文本)")
}
