package schema

import "encoding/json"

// ExtractMapSliceFromPayload 从 payload 提取对象列表字段，统一为 []map[string]any。
//
// 约定：事件/业务 payload 里的对象列表统一用 []map[string]any 表达；JSON
// 反序列化到 map[string]any 时数组会退化成 []any（元素运行期才是
// map[string]any），这是 Go 强类型环境的唯一边界差异，在此统一归一化。
// json.RawMessage 直接按目标类型反序列化。返回 ok=false 表示键存在但值不是
// 合法的对象列表（调用方可据此记 Warn）。
func ExtractMapSliceFromPayload(payload map[string]any, key string) ([]map[string]any, bool) {
	v, ok := payload[key]
	if !ok || v == nil {
		return []map[string]any{}, true
	}
	switch items := v.(type) {
	case []map[string]any:
		return items, true
	case []any:
		out := make([]map[string]any, 0, len(items))
		for _, item := range items {
			m, ok := item.(map[string]any)
			if !ok {
				return nil, false
			}
			out = append(out, m)
		}
		return out, true
	case json.RawMessage:
		var out []map[string]any
		if err := json.Unmarshal(items, &out); err != nil {
			return nil, false
		}
		return out, true
	default:
		return nil, false
	}
}
