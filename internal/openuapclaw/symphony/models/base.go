package models

import (
	"encoding/json"
	"fmt"
)

// ──────────────────────────── 常量 ────────────────────────────

// publicExtensionFields 公共扩展脱敏字段集（对齐 _base.py field_validator("metadata","details")）
var publicExtensionFields = map[string]bool{
	"metadata": true,
	"details":  true,
}

// publicTextFields 公共文本脱敏字段集（对齐 _base.py field_validator("description","message","reason","error","summary","source")）
var publicTextFields = map[string]bool{
	"description": true,
	"message":     true,
	"reason":      true,
	"error":       true,
	"summary":     true,
	"source":      true,
}

// ──────────────────────────── 导出函数 ────────────────────────────

// ValidatePublicExtension 按字段名对公共扩展字段（metadata/details）值脱敏。
// 对齐 SymphonyModel._redact_public_extensions（check_fields=False：字段不存在则跳过）。
func ValidatePublicExtension(field string, value any) any {
	if !publicExtensionFields[field] {
		return value
	}
	return RedactSensitiveJSON(value)
}

// ValidatePublicText 按字段名对公共文本字段脱敏。
// 对齐 SymphonyModel._redact_public_public_text：仅字符串值走 RedactSensitiveText，其余原样。
func ValidatePublicText(field string, value any) any {
	if !publicTextFields[field] {
		return value
	}
	if s, ok := value.(string); ok {
		return RedactSensitiveText(s)
	}
	return value
}

// ValidateNonEmptyString 校验 NonEmptyString 语义（strip_whitespace + min_length=1）。
// 返回去空格后的值；去空格后为空时报错。对齐 _base.py StringConstraints。
func ValidateNonEmptyString(field, value string) (string, error) {
	trimmed := trimSpace(value)
	if trimmed == "" {
		return "", fmt.Errorf("%s: 字段不可为空（NonEmptyString）", field)
	}
	return trimmed, nil
}

// DecodeStrict 基础 JSON 解码（extra=ignore：encoding/json 默认丢弃未知键，语义一致）。
// 供各 model UnmarshalJSON 复用。
func DecodeStrict(data []byte, target any) error {
	return json.Unmarshal(data, target)
}

// asMap 脱敏结果安全断言：nil 输入返回 nil，其余断言 map[string]any
func asMap(value any) map[string]any {
	if value == nil {
		return nil
	}
	if m, ok := value.(map[string]any); ok {
		return m
	}
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// trimSpace 去除首尾空白（对齐 strip_whitespace）
func trimSpace(s string) string {
	start, end := 0, len(s)
	for start < end && isSpaceByte(s[start]) {
		start++
	}
	for end > start && isSpaceByte(s[end-1]) {
		end--
	}
	return s[start:end]
}

// isSpaceByte 判断字节是否为空白字符（空格、制表、换行等）。
func isSpaceByte(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\v' || b == '\f'
}
