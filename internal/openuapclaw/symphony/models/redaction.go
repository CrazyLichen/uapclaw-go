// Package models 提供 Symphony 全领域的公共数据契约（对齐 openjiuwen/symphony/models/）。
//
// 本包是技能图谱/检索/编排/评估各节的共用契约层：SymphonyModel 基座语义
// （脱敏校验、NonEmptyString、extra=ignore）以「构造函数 + UnmarshalJSON 共用
// validate」双入口形态落（spec 2026-12-24-16.1 §3，方案 A）。
//
// 对应 Python 代码：openjiuwen/symphony/models/
package models

import (
	"reflect"
	"regexp"
	"strings"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// redactedPlaceholder 敏感值替换占位
	redactedPlaceholder = "<redacted>"
	// redactedDepthPlaceholder 容器深度超限占位
	redactedDepthPlaceholder = "<redacted:depth-limit>"
	// redactedRecursivePlaceholder 循环引用占位
	redactedRecursivePlaceholder = "<redacted:recursive>"
	// maxRedactionDepth 递归脱敏最大深度（对齐 _MAX_REDACTION_DEPTH）
	maxRedactionDepth = 64
)

// exactSensitiveNames 精确敏感名名单（对齐 _EXACT_SENSITIVE_NAMES）
var exactSensitiveNames = map[string]bool{
	"access_key":            true,
	"access_key_id":         true,
	"access_token":          true,
	"api_key":               true,
	"apikey":                true,
	"auth":                  true,
	"authorization":         true,
	"aws_access_key_id":     true,
	"aws_secret_access_key": true,
	"client_secret":         true,
	"cookie":                true,
	"credential":            true,
	"credentials":           true,
	"header":                true,
	"headers":               true,
	"password":              true,
	"private_key":           true,
	"refresh_token":         true,
	"secret":                true,
	"secret_access_key":     true,
	"session_id":            true,
	"token":                 true,
}

// sensitiveTokens 复合判定 token 集（对齐 _SENSITIVE_TOKENS）
var sensitiveTokens = map[string]bool{
	"authorization": true,
	"cookie":        true,
	"credential":    true,
	"credentials":   true,
	"password":      true,
	"secret":        true,
}

// sensitiveKeyQualifiers 复合判定限定词集（对齐 _SENSITIVE_KEY_QUALIFIERS）
var sensitiveKeyQualifiers = map[string]bool{
	"api":        true,
	"access":     true,
	"encryption": true,
	"private":    true,
	"secret":     true,
	"signing":    true,
}

// nonSecretSuffixes 非密后缀豁免（对齐 _NON_SECRET_SUFFIXES，顺序无关、取 endswith）
var nonSecretSuffixes = []string{
	"_count",
	"_enabled",
	"_length",
	"_name",
	"_policy",
	"_present",
	"_required",
	"_type",
}

// ──────────────────────────── 全局变量 ────────────────────────────

// assignmentRe 赋值模式正则（对齐 _ASSIGNMENT）。
// 偏差实现：Python `\1` 反向引用（闭合引号须等于开启引号）RE2 不支持，
// 改为「成对双引号键 / 成对单引号键 / 裸键」三分支交替编码配对关系——
// 成对分支不命中时回退裸键分支，等价 Python 在悬挂引号处从键名重新起匹配的行为；
// 环视 _CAMEL_BOUNDARY/_ACRONYM_BOUNDARY 同理改为字符扫描（见 insert*Boundaries）。
var assignmentRe = regexp.MustCompile(
	`(?i)("[a-z][a-z0-9_-]{1,64}"|'[a-z][a-z0-9_-]{1,64}'|[a-z][a-z0-9_-]{1,64})\s*[:=]\s*` +
		`("(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^,;\r\n{}\[\]]+)`)

// nonIdentifierRe 非 [a-z0-9] 字符序列（对齐 normalize 的 re.sub(r"[^a-z0-9]+", "_", ...)）
var nonIdentifierRe = regexp.MustCompile(`[^a-z0-9]+`)

// ──────────────────────────── 导出函数 ────────────────────────────

// NormalizeSensitiveName 归一化 snake/kebab/带空格/camelCase 标识符。
// 对齐 normalize_sensitive_name：先按 ACRONYM 边界切（[A-Z] 后接 [A-Z][a-z]），
// 再按 CAMEL 边界切（[a-z0-9] 后接 [A-Z]），casefold 后把非 [a-z0-9] 序列换成 _，
// 去首尾 _。（casefold 与 strings.ToLower 对 ASCII 等价；Unicode 差异见偏差注释）
func NormalizeSensitiveName(value string) string {
	// 步骤 1：ACRONYM 边界插入 _（RE2 无环视，字符扫描等价实现）
	splitAcronym := insertAcronymBoundaries(value)
	// 步骤 2：CAMEL 边界插入 _（[a-z0-9] 后接 [A-Z]）
	splitCamel := insertCamelBoundaries(splitAcronym)
	// 步骤 3：casefold（Python casefold 对 ASCII 等价 ToLower；全角等 Unicode 差异登记为平台差异）
	folded := strings.ToLower(splitCamel)
	// 步骤 4：非标识符序列 → _，去首尾 _
	return strings.Trim(nonIdentifierRe.ReplaceAllString(folded, "_"), "_")
}

// IsSensitiveName 判断字段名是否惯例承载凭据材料。
// 对齐 is_sensitive_name：后缀豁免 → 精确名单 → token 交集 → 尾缀 _token → key+qualifier。
func IsSensitiveName(value string) bool {
	normalized := NormalizeSensitiveName(value)
	for _, suffix := range nonSecretSuffixes {
		if strings.HasSuffix(normalized, suffix) {
			return false
		}
	}
	if exactSensitiveNames[normalized] {
		return true
	}
	tokens := map[string]bool{}
	for _, tok := range strings.Split(normalized, "_") {
		tokens[tok] = true
	}
	for tok := range tokens {
		if sensitiveTokens[tok] {
			return true
		}
	}
	if strings.HasSuffix(normalized, "_token") {
		return true
	}
	if tokens["key"] {
		for tok := range tokens {
			if sensitiveKeyQualifiers[tok] {
				return true
			}
		}
	}
	return false
}

// RedactSensitiveText 将文本中已识别敏感键的完整赋值替换为 <redacted>。
// 对齐 redact_sensitive_text：命中 _ASSIGNMENT 且键名敏感时输出 quote+key+quote+"=<redacted>"，
// 非敏感键整段匹配原样返回；引号不配对（q1!=q2）按未命中处理（\1 反向引用语义）。
func RedactSensitiveText(value string) string {
	return assignmentRe.ReplaceAllStringFunc(value, func(match string) string {
		groups := assignmentRe.FindStringSubmatch(match)
		if groups == nil {
			return match
		}
		// 第 1 组可能带引号（成对分支）或裸键（回退分支）；裸键时补齐空引号统一处理
		keyed := groups[1]
		quote := ""
		if len(keyed) >= 2 && (keyed[0] == '"' || keyed[0] == '\'') {
			quote = keyed[:1]
			keyed = keyed[1 : len(keyed)-1]
		}
		if !IsSensitiveName(keyed) {
			return match
		}
		// 对齐 replace 回调：输出 quote+key+quote+"=<redacted>"
		return quote + keyed + quote + "=<redacted>"
	})
}

// RedactSensitiveJSON 递归脱敏敏感 mapping 值而不裁剪不透明数据。
// 对齐 redact_sensitive_json：map 递归（键名敏感→整值 <redacted>，否则继续深入）、
// slice 递归、字符串值走 RedactSensitiveText、其余标量透传；
// 深度 ≥64 的容器截断、循环引用容器标记 recursive。
// 偏差实现：Python 用 id() 容器身份，Go 以 reflect.Pointer 等价。
func RedactSensitiveJSON(value any) any {
	return redactJSON(value, map[uintptr]bool{}, 0)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// redactJSON 递归主体（active 为在途容器身份集，对齐 _active）
func redactJSON(value any, active map[uintptr]bool, depth int) any {
	isContainer := false
	switch value.(type) {
	case map[string]any, []any, []map[string]any, []string, []int, []float64, []bool:
		isContainer = true
	}
	if isContainer {
		if ptr, ok := containerPointer(value); ok {
			if depth >= maxRedactionDepth {
				return redactedDepthPlaceholder
			}
			if active[ptr] {
				return redactedRecursivePlaceholder
			}
			active[ptr] = true
			defer delete(active, ptr)
		} else if depth >= maxRedactionDepth {
			return redactedDepthPlaceholder
		}
	}
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			if IsSensitiveName(key) {
				out[key] = redactedPlaceholder
			} else {
				out[key] = redactJSON(item, active, depth+1)
			}
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = redactJSON(item, active, depth+1)
		}
		return out
	case []string:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = redactJSON(item, active, depth+1)
		}
		return out
	case []map[string]any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = redactJSON(item, active, depth+1)
		}
		return out
	case string:
		return RedactSensitiveText(v)
	default:
		return value
	}
}

// containerPointer 取容器身份（map/slice 底层指针，等价 Python id()）
func containerPointer(value any) (uintptr, bool) {
	rv := reflect.ValueOf(value)
	switch rv.Kind() {
	case reflect.Map, reflect.Slice:
		if rv.IsNil() {
			return 0, false
		}
		return rv.Pointer(), true
	default:
		return 0, false
	}
}

// insertAcronymBoundaries 在 [A-Z] 后接 [A-Z][a-z] 处插入 _（等价 _ACRONYM_BOUNDARY.sub("_", s)）
func insertAcronymBoundaries(s string) string {
	runes := []rune(s)
	var b strings.Builder
	for i, r := range runes {
		b.WriteRune(r)
		if isUpperRune(r) && i+2 < len(runes) && isUpperRune(runes[i+1]) && isLowerRune(runes[i+2]) {
			b.WriteByte('_')
		}
	}
	return b.String()
}

// insertCamelBoundaries 在 [a-z0-9] 后接 [A-Z] 处插入 _（等价 _CAMEL_BOUNDARY.sub("_", s)）
func insertCamelBoundaries(s string) string {
	runes := []rune(s)
	var b strings.Builder
	for i, r := range runes {
		b.WriteRune(r)
		if (isLowerRune(r) || isDigitRune(r)) && i+1 < len(runes) && isUpperRune(runes[i+1]) {
			b.WriteByte('_')
		}
	}
	return b.String()
}

// isUpperRune 判断是否为 ASCII 大写字母。
func isUpperRune(r rune) bool { return r >= 'A' && r <= 'Z' }

// isLowerRune 判断是否为 ASCII 小写字母。
func isLowerRune(r rune) bool { return r >= 'a' && r <= 'z' }

// isDigitRune 判断是否为 ASCII 数字。
func isDigitRune(r rune) bool { return r >= '0' && r <= '9' }
