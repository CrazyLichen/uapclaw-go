package skill_call

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestBuildToolCallChain_空与占位(t *testing.T) {
	assert.Equal(t, "(No execution trace)", BuildToolCallChain(nil, "en"))
	assert.Equal(t, "(无执行轨迹)", BuildToolCallChain(nil, "cn"))
	msgs := []map[string]any{{"role": "system", "content": "ignore"}}
	assert.Equal(t, "(No tool calls; see conversation history)", BuildToolCallChain(msgs, "en"))
	assert.Equal(t, "(无工具调用轨迹；参见对话历史)", BuildToolCallChain(msgs, "cn"))
}

func TestBuildToolCallChain_工具调用与结果(t *testing.T) {
	longArgs := strings.Repeat("x", 200)
	longResult := "error: " + strings.Repeat("y", 200)
	messages := []map[string]any{
		{"role": "assistant", "content": "", "tool_calls": []any{
			map[string]any{"name": "write_file", "arguments": map[string]any{"path": longArgs}},
			map[string]any{"function": map[string]any{"name": "bash", "arguments": longArgs}},
		}},
		{"role": "tool", "name": "write_file", "content": "written ok"},
		{"role": "function", "tool_name": "bash", "content": longResult},
		{"role": "tool", "name": "read_file", "content": ""},
		{"role": "user", "content": "不对，应该用 python_exec"},
		{"role": "user", "content": "普通追问"},
	}
	chain := BuildToolCallChain(messages, "en")
	assert.Contains(t, chain, "[Turn 1] assistant → write_file(")
	assert.Contains(t, chain, "...")
	assert.Contains(t, chain, "[Turn 3] write_file → OK: written ok")
	assert.Contains(t, chain, "[Turn 4] bash → FAIL: error: yyy")
	assert.Contains(t, chain, "[Turn 5] read_file → EMPTY: (empty)")
	assert.Contains(t, chain, "[Turn 6] user (user_correction): 不对，应该用 python_exec")
	assert.NotContains(t, chain, "普通追问")

	cn := BuildToolCallChain(messages[3:5], "cn")
	assert.Contains(t, cn, "空: (空)")
	assert.Contains(t, cn, "用户纠正")
}

func TestBuildToolCallChain_事件上限截断(t *testing.T) {
	messages := []map[string]any{
		{"role": "assistant", "tool_calls": []any{
			map[string]any{"name": "a", "arguments": "1"},
			map[string]any{"name": "b", "arguments": "2"},
			map[string]any{"name": "c", "arguments": "3"},
		}},
	}
	chain := BuildToolCallChain(messages, "en", 2)
	assert.Contains(t, chain, "Turn 1")
	assert.Contains(t, chain, "Turn 2")
	assert.NotContains(t, chain, "Turn 3")
}
