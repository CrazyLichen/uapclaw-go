package llmjson

import (
	"testing"
)

// TestParseLLMJSON 解析+修复链（query_rewriter 通用用例迁入，语义逐行等价）
func TestParseLLMJSON(t *testing.T) {
	// 合法 JSON
	m, ok := ParseLLMJSON(`{"a":1}`)
	if !ok || m["a"].(float64) != 1 {
		t.Fatalf("合法 JSON 应解析成功: %v %v", m, ok)
	}
	// 截断/坏 JSON 走 repair
	m, ok = ParseLLMJSON(`{"a": 1, "b": [1, 2`)
	if !ok || m == nil {
		t.Fatalf("repair 应修复截断 JSON: %v %v", m, ok)
	}
	// 空串
	if _, ok := ParseLLMJSON("  "); ok {
		t.Fatal("空串应失败")
	}
	// 根非 dict（"null"）语义：Python loads 成功但根非 dict 直接 return None
	// 不再尝试 repair；Go null 进 map Unmarshal 成功但 out 为 nil，nil 守卫即该语义
	if _, ok := ParseLLMJSON("null"); ok {
		t.Fatal(`根为 null 应失败`)
	}
	// 数组根 → Unmarshal 进 map 失败 → repair 后非 dict → false
	if _, ok := ParseLLMJSON(`[1,2]`); ok {
		t.Fatal("数组根应失败")
	}
}

// TestExtractJSON 首尾大括号截取（Python _extract_json）
func TestExtractJSON(t *testing.T) {
	if got := ExtractJSON(`废话 {"a":1} 尾巴`); got != `{"a":1}` {
		t.Fatalf("ExtractJSON 截取错: %q", got)
	}
	if got := ExtractJSON("无大括号"); got != "" {
		t.Fatalf("无大括号应空串: %q", got)
	}
}

// TestSchemaRepair 类型校正 + 缺失默认值（Python _schema_repair）
func TestSchemaRepair(t *testing.T) {
	schema := map[string]SchemaFieldType{"s": FieldString, "l": FieldList, "d": FieldDict}
	out := SchemaRepair(map[string]any{"s": 123, "l": "x", "d": 1.5}, schema)
	if out["s"] != "123" {
		t.Fatalf("forceString: %v", out["s"])
	}
	l, ok := out["l"].([]any)
	if !ok || len(l) != 1 {
		t.Fatalf("forceList: %v", out["l"])
	}
	if _, ok := out["d"].(map[string]any); !ok {
		t.Fatalf("forceJSON: %v", out["d"])
	}
	out = SchemaRepair(map[string]any{}, schema)
	if out["s"] != "" || len(out["l"].([]any)) != 0 || len(out["d"].(map[string]any)) != 0 {
		t.Fatalf("缺失字段默认值: %v", out)
	}
}

// TestForceString_ForceList_ForceJSON force 三兄弟（Python _force_string/_force_list/_force_json）
func TestForceString_ForceList_ForceJSON(t *testing.T) {
	if ForceString(123) != "123" {
		t.Fatal("ForceString")
	}
	if l := ForceList("a"); len(l) != 1 || l[0] != "a" {
		t.Fatal("ForceList 单元素包裹")
	}
	m := ForceJSON("k", "notjson")
	if m["k"] != "notjson" {
		t.Fatal("ForceJSON 兜底包裹")
	}
	// dict 直返
	if ForceJSON("k", map[string]any{"a": 1})["a"] != 1 {
		t.Fatal("ForceJSON dict 直返")
	}
	// 字符串是合法 JSON dict → 解析返回
	if ForceJSON("k", `{"b":2}`)["b"] != 2.0 {
		t.Fatal("ForceJSON 字符串 JSON 解析")
	}
}
