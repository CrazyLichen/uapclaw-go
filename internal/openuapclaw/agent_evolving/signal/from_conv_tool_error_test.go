package signal

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestIsToolExecutionFailure_规则(t *testing.T) {
	cases := []struct {
		name     string
		content  string
		toolName string
		wantOK   bool
	}{
		{"数据获取工具跳过", "error: file not found", "ttse_consult", false},
		{"read_file 跳过", "Permission denied", "read_file", false},
		{"普通工具失败", "traceback: ValueError: bad input", "bash", true},
		{"error None 负向前瞻", "error = None", "bash", false},
		{"schema dump 跳过", `{'content': '---\nname: tool\ndescription: error` + "\n" + `'}`, "bash", false},
		{"中文失败", "执行失败：超时", "python_exec", true},
		{"无失败词", "all good", "bash", false},
		{"空内容", "", "bash", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			excerpt, ok := IsToolExecutionFailure(tc.content, tc.toolName)
			if ok != tc.wantOK {
				t.Fatalf("ok=%v want %v excerpt=%q", ok, tc.wantOK, excerpt)
			}
			if ok && !strings.Contains(tc.content, strings.TrimSpace(excerpt)) && excerpt == "" {
				t.Fatalf("命中应返回摘录")
			}
		})
	}
	// 摘录携带上下文。
	excerpt, ok := IsToolExecutionFailure(strings.Repeat("a", 100)+"permission denied"+strings.Repeat("b", 100), "bash")
	if !ok || !strings.Contains(excerpt, "permission denied") {
		t.Fatalf("摘录不含命中词: %q", excerpt)
	}
	// 中文上下文按字符窗口截取，结果必须为合法 UTF-8 且包含命中词。
	zhContent := strings.Repeat("前", 400) + "执行失败：字体缺失" + strings.Repeat("后", 400)
	zhExcerpt, ok := IsToolExecutionFailure(zhContent, "bash")
	if !ok || !utf8.ValidString(zhExcerpt) || !strings.Contains(zhExcerpt, "执行失败") {
		t.Fatalf("中文摘录无效: valid=%v excerpt=%q", utf8.ValidString(zhExcerpt), zhExcerpt)
	}
}

func TestDetectToolErrorSignals(t *testing.T) {
	messages := []map[string]any{
		{"role": "assistant", "tool_calls": []any{
			map[string]any{"id": "call_1", "function": map[string]any{"name": "bash", "arguments": "ls"}},
			map[string]any{"id": "call_2", "name": "ttse_consult", "arguments": "{}"},
		}},
		{"role": "tool", "tool_call_id": "call_1", "content": "command failed: permission denied"},
		{"role": "tool", "tool_call_id": "call_2", "content": "历史经验：失败案例很多"},
		{"role": "tool", "name": "bash", "content": "ok"},
		{"role": "user", "content": "error in text"},
	}
	signals := DetectToolErrorSignals(messages)
	if len(signals) != 1 {
		t.Fatalf("signals=%d want 1: %+v", len(signals), signals)
	}
	sig := signals[0]
	if sig.SignalType != "execution_failure" || sig.Section != "Troubleshooting" ||
		sig.Excerpt == "" {
		t.Fatalf("信号内容不符: %+v", sig)
	}
	if sig.Context["tool_name"] != "bash" || sig.Context["source"] != "passive_conversation" {
		t.Fatalf("信号 context 不符: %+v", sig.Context)
	}
	if len(DetectToolErrorSignals(nil)) != 0 {
		t.Fatalf("空消息应无信号")
	}
}
