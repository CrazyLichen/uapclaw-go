package ttse

import (
	"strings"
	"testing"
)

func TestCountToolCalls(t *testing.T) {
	messages := []map[string]any{
		{"role": "user", "content": "hi"},
		{"role": "assistant", "tool_calls": []any{map[string]any{"name": "a"}, map[string]any{"name": "b"}}},
		{"role": "assistant", "tool_calls": []map[string]any{{"name": "c"}}},
		{"role": "tool", "content": "ok"},
	}
	if got := CountToolCalls(messages); got != 3 {
		t.Errorf("CountToolCalls = %d, want 3", got)
	}
	if got := CountToolCalls(nil); got != 0 {
		t.Errorf("空消息 CountToolCalls = %d", got)
	}
}

func TestExtractOutputPaths(t *testing.T) {
	messages := []map[string]any{
		{"role": "assistant", "tool_calls": []any{
			map[string]any{"name": "write_file", "arguments": `{"file_path":"a.txt"}`},
			map[string]any{"name": "edit_file", "arguments": map[string]any{"path": " b.txt "}},
			map[string]any{"name": "bash", "arguments": map[string]any{"path": "ignored.txt"}},
			map[string]any{"name": "write_file", "arguments": map[string]any{"output_path": "a.txt"}},
			map[string]any{"function": map[string]any{"name": "write_file", "arguments": `{"filename":42}`}},
			map[string]any{"name": "write_file", "arguments": map[string]any{"save_path": "c.txt"}},
			map[string]any{"name": "write_file", "arguments": map[string]any{"outfile": "d.txt"}},
			map[string]any{"name": "write_file", "arguments": map[string]any{"output_file": "e.txt"}},
		}},
	}
	paths := ExtractOutputPaths(messages, 20)
	want := []string{"a.txt", "b.txt", "c.txt", "d.txt", "e.txt"}
	if len(paths) != len(want) {
		t.Fatalf("paths = %v, want %v", paths, want)
	}
	for i := range want {
		if paths[i] != want[i] {
			t.Fatalf("paths[%d] = %q, want %q", i, paths[i], want[i])
		}
	}
	if got := ExtractOutputPaths(messages, 2); len(got) != 2 || got[1] != "b.txt" {
		t.Fatalf("maxPaths 截断不符: %v", got)
	}
}

func TestExtractFinalReply(t *testing.T) {
	messages := []map[string]any{
		{"role": "assistant", "content": "first"},
		{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{"name": "x"}}},
		{"role": "assistant", "content": "  final answer  "},
		{"role": "assistant", "content": ""},
	}
	if got := ExtractFinalReply(messages, 1500); got != "final answer" {
		t.Errorf("ExtractFinalReply = %q", got)
	}
	if got := ExtractFinalReply([]map[string]any{{"role": "assistant", "content": "你好世界"}}, 2); got != "你好" {
		t.Errorf("中文按字符截断不符: %q", got)
	}
	if got := ExtractFinalReply(nil, 10); got != "" {
		t.Errorf("空消息应返回空: %q", got)
	}
}

func TestMessagesToTrajectoryText(t *testing.T) {
	messages := []map[string]any{
		{"role": "system", "content": "sys"},
		{"role": "user", "content": "request"},
		{"role": "assistant", "content": "thinking", "tool_calls": []any{
			map[string]any{"name": "write_file", "arguments": map[string]any{"path": "a.txt"}},
			map[string]any{"function": map[string]any{"name": "bash", "arguments": "ls"}},
		}},
		{"role": "tool", "name": "bash", "content": "ok"},
		{"role": "custom", "content": "extra"},
	}
	text := MessagesToTrajectoryText(messages, 0)
	for _, want := range []string{
		"USER: request",
		"THOUGHT: thinking",
		`ACTION: write_file({"path":"a.txt"})`,
		"ACTION: bash(ls)",
		"OBSERVATION [bash]: ok",
		"CUSTOM: extra",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("文本缺少 %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "sys") {
		t.Errorf("system 消息应跳过")
	}
	// budget 截尾保留尾部。
	tail := MessagesToTrajectoryText(messages, 10)
	if runeLen(tail) != 10 || !strings.Contains(text, tail) {
		t.Errorf("budget 截尾不符: %q", tail)
	}
}
