package flow

import "testing"

// TestRedactCommonCredentials 五类凭证模式（黄金值对齐 Python privacy.py 实跑输出）。
func TestRedactCommonCredentials(t *testing.T) {
	got := RedactCommonCredentials("key sk-abcdefgh123 token Bearer abcdefghijklmno and AKIAIOSFODNN7EXAMPLE")
	want := "key <redacted-credential> token <redacted-credential> and <redacted-credential>"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

// TestRedactCommonCredentials_私钥块 跨行 DOTALL 匹配（RE2 (?s) 等价）。
func TestRedactCommonCredentials_私钥块(t *testing.T) {
	got := RedactCommonCredentials("-----BEGIN RSA PRIVATE KEY-----\nabc\n-----END RSA PRIVATE KEY----- ok")
	if got != "<redacted-credential> ok" {
		t.Fatalf("got %q", got)
	}
}

// TestRedactCommonCredentials_JWT形态 第三段允许 [A-Za-z0-9_-]。
func TestRedactCommonCredentials_JWT形态(t *testing.T) {
	got := RedactCommonCredentials("eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.SflKxwRJSMeKKF2QT4")
	if got != "<redacted-credential>" {
		t.Fatalf("got %q", got)
	}
}

// TestSanitizeDistilledText 源请求逐字替换（黄金值对齐 Python 实跑）。
func TestSanitizeDistilledText(t *testing.T) {
	got := SanitizeDistilledText("帮我把 制作海报 的任务完成", "制作海报")
	want := "帮我把 <redacted-request> 的任务完成"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

// TestSanitizeDistilledText_脱敏后再比对 blocked 候选同时收原文与脱敏文。
func TestSanitizeDistilledText_脱敏后再比对(t *testing.T) {
	// 源查询含敏感名→候选两形态都进 blocked；长候选优先替换
	got := SanitizeDistilledText("请调用 张三的密码 查询", "张三的密码")
	if got != "请调用 <redacted-request> 查询" {
		t.Fatalf("got %q", got)
	}
}

// TestSanitizeDistilledText_截断 按字符截断到 2000。
func TestSanitizeDistilledText_截断(t *testing.T) {
	long := make([]rune, 2500)
	for i := range long {
		long[i] = 'a'
	}
	got := SanitizeDistilledText(string(long))
	if runeCount := len([]rune(got)); runeCount != 2000 {
		t.Fatalf("rune count = %d", runeCount)
	}
}

// TestRedactPrivateJSON 映射/序列/字符串三形态递归。
func TestRedactPrivateJSON(t *testing.T) {
	input := map[string]any{
		"note": "token Bearer abcdefghijklmno",
		"list": []any{"sk-abcdefgh123", map[string]any{"k": "AKIAIOSFODNN7EXAMPLE"}},
		"num":  float64(3),
	}
	result := RedactPrivateJSON(input).(map[string]any)
	if result["note"] != "token <redacted-credential>" {
		t.Fatalf("note = %v", result["note"])
	}
	list := result["list"].([]any)
	if list[0] != "<redacted-credential>" {
		t.Fatalf("list[0] = %v", list[0])
	}
	if list[1].(map[string]any)["k"] != "<redacted-credential>" {
		t.Fatalf("list[1].k = %v", list[1])
	}
	if result["num"] != float64(3) {
		t.Fatalf("num = %v", result["num"])
	}
}

// TestModelResponseText string/映射 parser_content/content/缺失四分支。
func TestModelResponseText(t *testing.T) {
	if text, err := ModelResponseText("hello"); err != nil || text != "hello" {
		t.Fatalf("string 形态: %q %v", text, err)
	}
	if text, _ := ModelResponseText(map[string]any{"parser_content": "pc"}); text != "pc" {
		t.Fatalf("parser_content = %q", text)
	}
	if text, _ := ModelResponseText(map[string]any{"content": "c"}); text != "c" {
		t.Fatalf("content = %q", text)
	}
	if _, err := ModelResponseText(123); err == nil || err.Error() != "model returned no text" {
		t.Fatalf("err = %v", err)
	}
}

// textContent 模拟 core schema.MessageContent 的 Stringer 文本承载。
type textContent string

func (c textContent) String() string { return string(c) }

// TestModelResponseText_Stringer内容 对齐 core AssistantMessage 的 MessageContent 字段。
func TestModelResponseText_Stringer内容(t *testing.T) {
	type response struct{ Content textContent }
	got, err := ModelResponseText(response{Content: `{"verdict":"approved"}`})
	if err != nil || got != `{"verdict":"approved"}` {
		t.Fatalf("Stringer content: %q %v", got, err)
	}
}

// TestSanitizeDistilledText_长候选优先 多候选按长度降序替换，防止短候选先替换破坏长匹配。
func TestSanitizeDistilledText_长候选优先(t *testing.T) {
	got := SanitizeDistilledText("abc xyz abcdef", "abcdef", "abc")
	if got != "<redacted-request> xyz <redacted-request>" {
		t.Fatalf("got %q", got)
	}
}
