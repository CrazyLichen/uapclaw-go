package models

import "testing"

// TestNormalizeSensitiveName_四形态归一 对齐 normalize_sensitive_name 的 snake/kebab/带空格/camelCase 归一
func TestNormalizeSensitiveName_四形态归一(t *testing.T) {
	cases := map[string]string{
		"apiKey":   "api_key",
		"APIKey":   "api_key", // 真值核对：ACRONYM 仅在 (I)(Ke) 处切 → "API_Key" → casefold "api_key"
		"api-key":  "api_key",
		"api key":  "api_key",
		"api_key":  "api_key",
		"APIkey":   "ap_ikey", // ACRONYM 在 (P)(Ik) 处切 → "AP_Ikey"
		"":         "",
		"  a  b  ": "a_b",
	}
	for in, want := range cases {
		if got := NormalizeSensitiveName(in); got != want {
			t.Fatalf("NormalizeSensitiveName(%q)=%q want %q", in, got, want)
		}
	}
}

// TestIsSensitiveName_名单与复合判定 对齐 _EXACT_SENSITIVE_NAMES 全名单 + token/qualifier/suffix 逻辑
func TestIsSensitiveName_名单与复合判定(t *testing.T) {
	exact := []string{
		"access_key", "access_key_id", "access_token", "api_key", "apikey", "auth",
		"authorization", "aws_access_key_id", "aws_secret_access_key", "client_secret",
		"cookie", "credential", "credentials", "header", "headers", "password",
		"private_key", "refresh_token", "secret", "secret_access_key", "session_id", "token",
	}
	for _, name := range exact {
		if !IsSensitiveName(name) {
			t.Fatalf("IsSensitiveName(%q)=false want true（精确名单）", name)
		}
	}
	compound := []string{"signing_key", "apiSecret", "encryptionKey"}
	for _, name := range compound {
		if !IsSensitiveName(name) {
			t.Fatalf("IsSensitiveName(%q)=false want true（token+qualifier 复合）", name)
		}
	}
	suffixFree := []string{"token_count", "api_key_enabled", "secret_name", "token_type"}
	for _, name := range suffixFree {
		if IsSensitiveName(name) {
			t.Fatalf("IsSensitiveName(%q)=true want false（_NON_SECRET_SUFFIXES 豁免）", name)
		}
	}
	if IsSensitiveName("plain_field") {
		t.Fatal("IsSensitiveName(plain_field)=true want false")
	}
	if IsSensitiveName("") {
		t.Fatal("空名应非敏感")
	}
	// 尾缀 _token 任意命中（如 "upload_token"）
	if !IsSensitiveName("upload_token") {
		t.Fatal("IsSensitiveName(upload_token)=false want true（endswith _token）")
	}
}

// TestRedactSensitiveText_赋值模式脱敏 对齐 _ASSIGNMENT 正则的 key=value 替换与引号配对
func TestRedactSensitiveText_赋值模式脱敏(t *testing.T) {
	// 敏感 key：整值替换为 <redacted>（替换形态 = quote+key+quote+"=<redacted>"，冒号变等号）
	if got := RedactSensitiveText(`password = "hunter2"`); got != `password=<redacted>` {
		t.Fatalf("RedactSensitiveText 双引号赋值=%q", got)
	}
	if got := RedactSensitiveText(`'api_key': "sk-123",`); got != `'api_key'=<redacted>,` {
		t.Fatalf("RedactSensitiveText 单引号键=%q", got)
	}
	// 非敏感 key：整段匹配原样返回
	if got := RedactSensitiveText(`timeout = 30`); got != `timeout = 30` {
		t.Fatalf("RedactSensitiveText 非敏感=%q", got)
	}
	if got := RedactSensitiveText(`"quoted": value`); got != `"quoted": value` {
		t.Fatalf("RedactSensitiveText 非敏感带引号=%q", got)
	}
	// _NON_SECRET_SUFFIXES 豁免：token_count 不脱敏
	if got := RedactSensitiveText(`token_count: 5`); got != `token_count: 5` {
		t.Fatalf("RedactSensitiveText 后缀豁免=%q", got)
	}
	// 开头悬挂引号：键名仍按无引号匹配并脱敏
	if got := RedactSensitiveText(`"password: abc`); got != `"password=<redacted>` {
		t.Fatalf("RedactSensitiveText 悬挂引号=%q", got)
	}
	// 大小写不敏感键名
	if got := RedactSensitiveText(`PASSWORD="x"`); got != `PASSWORD=<redacted>` {
		t.Fatalf("RedactSensitiveText 大写键=%q", got)
	}
}

// TestRedactSensitiveJSON_递归与边界 对齐递归脱敏/深度上限/循环引用/字符串值/非容器透传
func TestRedactSensitiveJSON_递归与边界(t *testing.T) {
	in := map[string]any{
		"api_key": "sk-123",
		"nested":  map[string]any{"password": "p", "keep": 1},
		"list":    []any{"authorization: Bearer xyz", 42, nil},
	}
	out := RedactSensitiveJSON(in)
	m := out.(map[string]any)
	if m["api_key"] != "<redacted>" {
		t.Fatalf("api_key=%v want <redacted>", m["api_key"])
	}
	nested := m["nested"].(map[string]any)
	if nested["password"] != "<redacted>" || nested["keep"] != 1 {
		t.Fatalf("nested=%v", nested)
	}
	list := m["list"].([]any)
	if list[0] != "authorization=<redacted>" || list[1] != 42 || list[2] != nil {
		t.Fatalf("list=%v", list)
	}

	// 深度上限：第 64 层容器返回占位符，外层容器仍包裹（对齐 Python 递归语义）
	deep := any("leaf")
	for i := 0; i < 70; i++ {
		deep = []any{deep}
	}
	got := RedactSensitiveJSON(deep)
	outer := got.([]any)
	depth := 0
	for {
		if s, ok := outer[0].(string); ok && s == "<redacted:depth-limit>" {
			break
		}
		outer = outer[0].([]any)
		depth++
	}
	if depth != 63 {
		t.Fatalf("深度截断包裹层数=%d want 63", depth)
	}

	// 循环引用 → recursive 标记
	self := map[string]any{}
	self["self"] = self
	out2 := RedactSensitiveJSON(self).(map[string]any)
	if out2["self"] != "<redacted:recursive>" {
		t.Fatalf("循环引用=%v", out2["self"])
	}

	// 标量透传
	if got := RedactSensitiveJSON(3.14); got != 3.14 {
		t.Fatalf("标量=%v", got)
	}
}
