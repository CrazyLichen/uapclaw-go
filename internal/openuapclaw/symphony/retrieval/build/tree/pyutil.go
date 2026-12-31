package tree

// pyutil.go Python 动态语义小助手（dict 取值/str 转换/模板填充），仅本包
// 使用；跨包复用的语义件归 internal/common/pythonsem（纪律见该包 doc.go）。

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"strings"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// pyFormatPlaceholderRE str.format 具名占位符（pyutil 局部用）。
var pyFormatPlaceholderRE = regexp.MustCompile(`\{([a-zA-Z_][a-zA-Z0-9_]*)\}`)

// ──────────────────────────── 非导出函数 ────────────────────────────

// mapGet 取键（缺省回退空串等价 dict.get(k, "")；值为 None 亦回退）。
func mapGet(m map[string]any, key string) any {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	return v
}

// mapDefault 取键带显式缺省（对齐 dict.get(k, default)）。
func mapDefault(m map[string]any, key string, def any) any {
	if m == nil {
		return def
	}
	if v, ok := m[key]; ok && v != nil {
		return v
	}
	return def
}

// mapDefaultNil 取键允许 None 直传（区分缺失/None 与空串）。
func mapDefaultNil(m map[string]any, key string) any {
	if m == nil {
		return nil
	}
	return m[key]
}

// pyStr 复刻 str()：字符串原样、bool True/False、None→"None"、int 十进制、
// 其余走 fmt %v 兜底。
func pyStr(v any) string {
	switch t := v.(type) {
	case nil:
		return "None"
	case string:
		return t
	case bool:
		if t {
			return "True"
		}
		return "False"
	default:
		return fmt.Sprintf("%v", t)
	}
}

// pyStrStrip str(x).strip()（Python strip 去两端空白集）。
func pyStrStrip(v any) string {
	return trimSpacePy(pyStr(v))
}

// pyRStrip str.rstrip()（去尾部空白）。
func pyRStrip(s string) string {
	return strings.TrimRightFunc(s, isPySpace)
}

// pyLower 转小写（等同 Python 的 str.lower）。
func pyLower(s string) string { return strings.ToLower(s) }

// pyReplace 替换子串（等同 Python 的 str.replace）。
func pyReplace(s, old, new string) string { return strings.ReplaceAll(s, old, new) }

// pyJoin 用分隔符拼接字符串（等同 Python 的 str.join）。
func pyJoin(sep string, parts []string) string { return strings.Join(parts, sep) }

// pyTruncateBytes 按 Unicode 码点截断（对齐 Python 字符串切片
// s[:n] 的字符语义）。
func pyTruncateBytes(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}

// pyFormat 复刻 str.format 的具名占位符填充（模板中字面花括号已由
// prompts.prepareFormatTemplate 加倍保留；此处仅替换 {name}）。
func pyFormat(template string, args map[string]string) string {
	return pyFormatPlaceholderRE.ReplaceAllStringFunc(template, func(m string) string {
		name := m[1 : len(m)-1]
		if v, ok := args[name]; ok {
			return v
		}
		return m
	})
}

// sha256Sum sha256 摘要字节。
func sha256Sum(s string) []byte {
	d := sha256.Sum256([]byte(s))
	return d[:]
}
