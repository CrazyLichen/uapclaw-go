// Package flow 的 privacy 文件：蒸馏文本与可安装包物料的隐私脱敏助手。
//
// 对齐 Python：openjiuwen/symphony/flow/privacy.py（76 行，一比一）。
package flow

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// ──────────────────────────── 常量 ────────────────────────────

// maxDistilledTextLength 蒸馏文本截断上限（对齐 privacy.py:11）。
const maxDistilledTextLength = 2_000

// ──────────────────────────── 全局变量 ────────────────────────────

// commonCredentialPatterns 常见裸凭证模式（对齐 privacy.py:12-18；RE2 等价改写：
// DOTALL→(?s)，环视语义由 RE2 \b 承载）。
var commonCredentialPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`),
	regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]{8,}`),
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]+\.eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\b`),
	regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}\b`),
	regexp.MustCompile(`\b(?:AKIA|ASIA)[A-Z0-9]{16}\b`),
}

// ──────────────────────────── 导出函数 ────────────────────────────

// RedactCommonCredentials 脱敏不带字段名的常见裸凭证（对齐 privacy.py:21）。
func RedactCommonCredentials(value string) string {
	output := value
	for _, pattern := range commonCredentialPatterns {
		output = pattern.ReplaceAllString(output, "<redacted-credential>")
	}
	return output
}

// SanitizeDistilledText 脱敏模型派生文本中的凭证与逐字源请求（对齐 privacy.py:30）。
//
// sourceQueries 可变参：Python 关键字参数 Iterable[str] 缺省空。
func SanitizeDistilledText(value any, sourceQueries ...string) string {
	text := RedactCommonCredentials(models.RedactSensitiveText(stringOrEmpty(value)))
	blockedCandidates := map[string]struct{}{}
	for _, query := range sourceQueries {
		normalizedQuery := pyStrip(query)
		for _, candidate := range []string{normalizedQuery, models.RedactSensitiveText(normalizedQuery)} {
			if candidate != "" {
				blockedCandidates[candidate] = struct{}{}
			}
		}
	}
	blocked := sortedStringsByLengthDesc(blockedCandidates)
	for _, candidate := range blocked {
		text = strings.ReplaceAll(text, candidate, "<redacted-request>")
	}
	return pyTruncateRunes(text, maxDistilledTextLength)
}

// RedactPrivateJSON 从 JSON 形数据中递归脱敏命名与常见裸凭证（对齐 privacy.py:46）。
func RedactPrivateJSON(value any) any {
	redacted := models.RedactSensitiveJSON(value)
	switch typed := redacted.(type) {
	case map[string]any:
		result := make(map[string]any, len(typed))
		for key, item := range typed {
			result[key] = RedactPrivateJSON(item)
		}
		return result
	case []any:
		result := make([]any, len(typed))
		for i, item := range typed {
			result[i] = RedactPrivateJSON(item)
		}
		return result
	case string:
		return RedactCommonCredentials(typed)
	default:
		return redacted
	}
}

// ModelResponseText 从 SymphonyLLM 支持的最小响应形态中提取文本（对齐 privacy.py:59）。
//
// string 直返；对象形态依次取 parser_content/content 字段；均无则报错。
func ModelResponseText(value any) (string, error) {
	if text, ok := value.(string); ok {
		return text, nil
	}
	for _, fieldName := range []string{"parser_content", "content"} {
		fieldValue := pyFieldString(value, fieldName)
		if fieldValue != nil {
			if text, ok := fieldValue.(string); ok {
				return text, nil
			}
			// Go core schema.AssistantMessage.content 为 MessageContent（Stringer 文本承载），
			// 对齐 Python 属性 str 形态取文本值。
			if stringer, ok := fieldValue.(fmt.Stringer); ok {
				return stringer.String(), nil
			}
		}
	}
	return "", errors.New("model returned no text")
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// pyStrip 首尾空白去除（对齐 Python str.strip()）。
func pyStrip(value string) string {
	return strings.Trim(value, " \t\n\r\v\f")
}

// pyTruncateRunes 按字符截断（对齐 Python 切片语义）。
func pyTruncateRunes(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}

// sortedStringsByLengthDesc 长度降序排序（长度相同按字典序，对齐 Python sorted(key=len, reverse=True) 的稳定序）。
func sortedStringsByLengthDesc(set map[string]struct{}) []string {
	items := make([]string, 0, len(set))
	for item := range set {
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool {
		if len(items[i]) != len(items[j]) {
			return len(items[i]) > len(items[j])
		}
		return items[i] < items[j]
	})
	return items
}

// pyFieldString 反射取对象/映射字段（对齐 Python getattr(value, field_name, None)）。
func pyFieldString(value any, fieldName string) any {
	switch typed := value.(type) {
	case map[string]any:
		return typed[fieldName]
	case nil:
		return nil
	default:
		reflected := reflect.ValueOf(typed)
		if reflected.Kind() == reflect.Pointer {
			reflected = reflected.Elem()
		}
		if reflected.Kind() == reflect.Struct {
			field := reflected.FieldByNameFunc(func(name string) bool {
				return strings.EqualFold(name, fieldName)
			})
			if field.IsValid() && field.CanInterface() {
				return field.Interface()
			}
		}
		return nil
	}
}
