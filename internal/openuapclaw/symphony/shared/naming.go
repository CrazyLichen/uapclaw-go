package shared

import (
	"golang.org/x/text/unicode/norm"
	"regexp"
	"strings"
	"unicode"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// camelBoundaryInsert camel 边界（RE2 无环视：捕获组等价改写，对齐 naming.py:8）
var camelBoundaryInsert = regexp.MustCompile(`([a-z0-9])([A-Z])`)

// nonAlnumRe 非字母数字序列（对齐 naming.py:9）
var nonAlnumRe = regexp.MustCompile(`[^A-Za-z0-9]+`)

// multiDashRe 连续连字符
var multiDashRe = regexp.MustCompile(`-{2,}`)

// ──────────────────────────── 非导出函数 ────────────────────────────

// splitNameParts 名称拆分为小写片段（对齐 naming.py:11 _split_name_parts）
func splitNameParts(value string) []string {
	text := strings.TrimSpace(value)
	if text == "" {
		return []string{}
	}
	text = camelBoundaryInsert.ReplaceAllString(text, "${1}-${2}")
	text = strings.ReplaceAll(text, "_", "-")
	text = nonAlnumRe.ReplaceAllString(text, "-")
	text = multiDashRe.ReplaceAllString(text, "-")
	text = strings.Trim(text, "-")
	parts := strings.Split(text, "-")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part != "" {
			out = append(out, strings.ToLower(part))
		}
	}
	return out
}

// ──────────────────────────── 导出函数 ────────────────────────────

// ToCamelCase 转 camelCase（对齐 naming.py:24 to_camel_case）
func ToCamelCase(value string) string {
	parts := splitNameParts(value)
	if len(parts) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(parts[0])
	for _, part := range parts[1:] {
		if part == "" {
			continue
		}
		r := []rune(part)
		b.WriteRune(unicode.ToUpper(r[0]))
		b.WriteString(string(r[1:]))
	}
	return b.String()
}

// ToPascalCase 转 PascalCase（对齐 naming.py:32 to_pascal_case）
func ToPascalCase(value string) string {
	parts := splitNameParts(value)
	if len(parts) == 0 {
		return ""
	}
	var b strings.Builder
	for _, part := range parts {
		if part == "" {
			continue
		}
		r := []rune(part)
		b.WriteRune(unicode.ToUpper(r[0]))
		b.WriteString(string(r[1:]))
	}
	return b.String()
}

// ToCamelPath 点路径逐段转 camelCase（对齐 naming.py:40 to_camel_path）
func ToCamelPath(value string) string {
	text := strings.TrimSpace(value)
	if text == "" {
		return ""
	}
	segments := strings.Split(text, ".")
	out := make([]string, 0, len(segments))
	for _, segment := range segments {
		trimmed := strings.TrimSpace(segment)
		if trimmed != "" {
			out = append(out, ToCamelCase(trimmed))
		}
	}
	return strings.Join(out, ".")
}

// ToPascalPath 点路径逐段转 PascalCase（对齐 naming.py:48 to_pascal_path）
func ToPascalPath(value string) string {
	text := strings.TrimSpace(value)
	if text == "" {
		return ""
	}
	segments := strings.Split(text, ".")
	out := make([]string, 0, len(segments))
	for _, segment := range segments {
		trimmed := strings.TrimSpace(segment)
		if trimmed != "" {
			out = append(out, ToPascalCase(trimmed))
		}
	}
	return strings.Join(out, ".")
}

// NormalizeNameKey NFKC 归一 + casefold 后仅保留字母/标记/数字类字符。
// 对齐 naming.py:56 normalize_name_key（unicodedata NFKC + category 首类 L/M/N）。
func NormalizeNameKey(value string) string {
	folded := strings.ToLower(nfkcNormalize(value))
	var b strings.Builder
	for _, r := range folded {
		switch unicode.In(r, unicode.L, unicode.M, unicode.N) {
		case true:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// BoundedEditDistance 带上限的编辑距离（Levenshtein，超出返回 nil）。
// 对齐 naming.py:63 bounded_edit_distance：逐行早停（row_min 超限即返回 None）。
func BoundedEditDistance(left, right string, maxDistance int) *int {
	if maxDistance < 0 {
		return nil
	}
	if left == right {
		zero := 0
		return &zero
	}
	if abs(len(left)-len(right)) > maxDistance {
		return nil
	}
	runesLeft, runesRight := []rune(left), []rune(right)
	previous := make([]int, len(runesRight)+1)
	for j := range previous {
		previous[j] = j
	}
	for i, leftChar := range runesLeft {
		current := make([]int, len(runesRight)+1)
		current[0] = i + 1
		rowMin := current[0]
		for j, rightChar := range runesRight {
			insertion := current[j] + 1
			deletion := previous[j+1] + 1
			substitution := previous[j]
			if leftChar != rightChar {
				substitution++
			}
			value := min3(insertion, deletion, substitution)
			current[j+1] = value
			if value < rowMin {
				rowMin = value
			}
		}
		if rowMin > maxDistance {
			return nil
		}
		previous = current
	}
	distance := previous[len(runesRight)]
	if distance > maxDistance {
		return nil
	}
	return &distance
}

// FuzzyNameDistance 归一化名称的模糊距离（对齐 naming.py:95 fuzzy_name_distance：
// 归一后相等→0；长度 ≥8 允许距离 1，否则 0；不可归一→nil）。
func FuzzyNameDistance(left, right string) *int {
	normalizedLeft := NormalizeNameKey(left)
	normalizedRight := NormalizeNameKey(right)
	if normalizedLeft == "" || normalizedRight == "" {
		return nil
	}
	if normalizedLeft == normalizedRight {
		zero := 0
		return &zero
	}
	maxLen := max(len(normalizedLeft), len(normalizedRight))
	allowed := 0
	if maxLen >= 8 {
		allowed = 1
	}
	return BoundedEditDistance(normalizedLeft, normalizedRight, allowed)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// nfkcNormalize Unicode NFKC 归一（对齐 unicodedata.normalize("NFKC", ...)）
func nfkcNormalize(value string) string {
	// golang.org/x/text/unicode/norm NFKC；仓内已依赖 x/text
	return string(normNFKC([]byte(value)))
}

// min3 三值取小
func min3(a, b, c int) int {
	m := a
	if b < m {
		m = b
	}
	if c < m {
		m = c
	}
	return m
}

// abs 整数绝对值
func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// normNFKC NFKC 归一字节串
func normNFKC(b []byte) []byte {
	return norm.NFKC.Bytes(b)
}
