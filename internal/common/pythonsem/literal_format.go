package pythonsem

// literal_format.go 复刻 str.format 的字面花括号模板填充（{{}}→{}，
// {name}→值）。tree one_shot 与 workflows subtree_rebuild 双消费，按
// pythonsem 共享包纪律上收（原为 tree 包私有实现）。

import (
	"regexp"
	"strings"
)

// PyLiteralFormat 字面花括号模板填充（对齐 str.format：{{ 字面、{name} 占位）。
func PyLiteralFormat(template string, args map[string]string) string {
	literalOpen := "\x00LBRACE\x00"
	literalClose := "\x00RBRACE\x00"
	interim := strings.ReplaceAll(template, "{{", literalOpen)
	interim = strings.ReplaceAll(interim, "}}", literalClose)
	interim = FormatPlaceholderRE.ReplaceAllStringFunc(interim, func(m string) string {
		name := m[1 : len(m)-1]
		if v, ok := args[name]; ok {
			return v
		}
		return m
	})
	interim = strings.ReplaceAll(interim, literalOpen, "{")
	return strings.ReplaceAll(interim, literalClose, "}")
}

// FormatPlaceholderRE 具名占位符（{variable}）。
var FormatPlaceholderRE = regexp.MustCompile(`\{([a-zA-Z_][a-zA-Z0-9_]*)\}`)
