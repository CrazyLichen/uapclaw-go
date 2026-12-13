package observability

import "testing"

// TestRedactErrorStacktrace_脱敏并截断 22.4 补齐方法的最小用例。
func TestRedactErrorStacktrace_脱敏并截断(t *testing.T) {
	// 赋值形状（含可选 bearer 前缀）整体脱敏
	if got := RedactErrorStacktrace("trace: authorization: Bearer abcdefgh1234", nil); got != "trace: authorization: ***" {
		t.Fatalf("凭据未脱敏: %s", got)
	}
	// 截断带上限
	cfg := &ObservabilityConfig{AttributeValueMaxLength: 5}
	if got := RedactErrorStacktrace("abcdefghijkl", cfg); got == "abcdefghijkl" {
		t.Fatal("超长未截断")
	}
	if RedactErrorStacktrace(nil, nil) != "" {
		t.Fatal("nil 应得空串")
	}
}
