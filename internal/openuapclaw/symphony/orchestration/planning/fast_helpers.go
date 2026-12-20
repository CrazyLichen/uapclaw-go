package planning

// fast_helpers.go fast 层语言边界助手（Python 内联形态的 Go 承载，无对应独立模块）。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// overlayEdgesOf 提取覆盖层边字典（对齐 fast.py:385 _overlay_edges）。
func overlayEdgesOf(dynamicOverlay map[string]any) map[string]map[string]any {
	edges, _ := dynamicOverlay["edges"].(map[string]any)
	out := make(map[string]map[string]any, len(edges))
	for key, value := range edges {
		if m, ok := value.(map[string]any); ok {
			out[key] = m
		}
	}
	return out
}

// jsonMarshalNoEscape 等价 Python json.dumps(ensure_ascii=False)（不含 HTML 转义）。
func jsonMarshalNoEscape(value any) (string, error) {
	buf := &bytes.Buffer{}
	encoder := json.NewEncoder(buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return "", err
	}
	return strings.TrimRight(buf.String(), "\n"), nil
}

// toIDSet []string → set。
func toIDSet(ids []string) map[string]bool {
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out
}

// stringSliceOfAny []any → []string。
func stringSliceOfAny(raw any) []string {
	items, _ := raw.([]any)
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, pyString(item))
	}
	return out
}

// anySliceOfAny 保序提取 []any（Python list(...) 语义；nil 回空列表）。
func anySliceOfAny(raw any) []any {
	items, ok := raw.([]any)
	if !ok {
		return []any{}
	}
	return items
}

// containsString 列表包含。
func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

// containsEdge 边列表包含。
func containsEdge(list [][2]string, target [2]string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

// min2 两数取小。
func min2(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

// firstNonNilValue 返回首个非 nil 参数（等价 Python `a or b` 取值序的 nil 判据）。
func firstNonNilValue(values ...any) any {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}

// orDefaultAny 等价 Python `x or default`（nil/空串回默认）。
func orDefaultAny(value, def any) any {
	if value == nil {
		return def
	}
	if s, ok := value.(string); ok && s == "" {
		return def
	}
	return value
}

// pyListRepr 等价 Python repr(['a', 'b'])（错误文案对齐用）。
func pyListRepr(items []string) string {
	parts := make([]string, 0, len(items))
	for _, item := range items {
		parts = append(parts, fmt.Sprintf("'%s'", item))
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// pyTupleListRepr 等价 Python repr([('a', 'b'), ...])。
func pyTupleListRepr(items [][2]string) string {
	parts := make([]string, 0, len(items))
	for _, item := range items {
		parts = append(parts, fmt.Sprintf("('%s', '%s')", item[0], item[1]))
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// pyAnyListRepr 等价 Python repr([...])（混合项，字符串加引号）。
func pyAnyListRepr(items []any) string {
	parts := make([]string, 0, len(items))
	for _, item := range items {
		if s, ok := item.(string); ok {
			parts = append(parts, fmt.Sprintf("'%s'", s))
		} else {
			parts = append(parts, fmt.Sprintf("%v", item))
		}
	}
	return "[" + strings.Join(parts, ", ") + "]"
}


// mapSliceOfAny 计划字段的 map 列表双形态提取（[]any 或 []map[string]any——
// fast 计划内存态为 []map[string]any，rerank/图投影消费需兼容两形态）。
func mapSliceOfAny(raw any) []map[string]any {
	switch items := raw.(type) {
	case []map[string]any:
		return items
	case []any:
		out := make([]map[string]any, 0, len(items))
		for _, item := range items {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	default:
		return []map[string]any{}
	}
}
