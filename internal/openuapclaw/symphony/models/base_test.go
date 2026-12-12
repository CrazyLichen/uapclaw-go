package models

import "testing"

// TestValidatePublicExtension_按字段名分派 对齐 metadata/details 两字段脱敏、其余字段跳过
func TestValidatePublicExtension_按字段名分派(t *testing.T) {
	in := map[string]any{"api_key": "sk-1"}
	if got := ValidatePublicExtension("metadata", in); got.(map[string]any)["api_key"] != "<redacted>" {
		t.Fatalf("metadata 脱敏=%v", got)
	}
	if got := ValidatePublicExtension("details", in); got.(map[string]any)["api_key"] != "<redacted>" {
		t.Fatalf("details 脱敏=%v", got)
	}
	// 非公共字段原样
	if got := ValidatePublicExtension("other", in); got.(map[string]any)["api_key"] != "sk-1" {
		t.Fatalf("非公共字段应透传=%v", got)
	}
}

// TestValidatePublicText_文本字段 对齐字符串走 RedactSensitiveText、非字符串原样、非公共字段跳过
func TestValidatePublicText_文本字段(t *testing.T) {
	if got := ValidatePublicText("description", "password = 1"); got != "password=<redacted>" {
		t.Fatalf("description 脱敏=%v", got)
	}
	if got := ValidatePublicText("reason", "summary = x"); got != "summary = x" {
		t.Fatalf("reason 非敏感原样=%v", got)
	}
	// 非字符串值原样（对齐 isinstance(value, str) 判定）
	if got := ValidatePublicText("summary", 42); got != 42 {
		t.Fatalf("非字符串应透传=%v", got)
	}
	if got := ValidatePublicText("other", "password = 1"); got != "password = 1" {
		t.Fatalf("非公共字段应透传=%v", got)
	}
}

// TestValidateNonEmptyString_剥离与拒绝 对齐 strip_whitespace + min_length=1
func TestValidateNonEmptyString_剥离与拒绝(t *testing.T) {
	v, err := ValidateNonEmptyString("name", "  abc  ")
	if err != nil || v != "abc" {
		t.Fatalf("strip=%q err=%v", v, err)
	}
	if _, err := ValidateNonEmptyString("name", "   "); err == nil {
		t.Fatal("纯空白应报错")
	}
	if _, err := ValidateNonEmptyString("name", ""); err == nil {
		t.Fatal("空串应报错")
	}
}
