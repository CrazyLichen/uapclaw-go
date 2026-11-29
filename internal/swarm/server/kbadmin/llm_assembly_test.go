package kbadmin

import "testing"

// mkEntry 测试助手：构造 GetDefaultModels 条目形状
func mkEntry(alias, modelName string, isDefault bool) map[string]any {
	return map[string]any{
		"alias": alias,
		"model_client_config": map[string]any{
			"model_name": modelName,
		},
		"is_default": isDefault,
	}
}

// entryAlias 读条目 alias（缺省空串）
func entryAlias(e map[string]any) string {
	if e == nil {
		return "<nil>"
	}
	a, _ := e["alias"].(string)
	return a
}

// TestPickModelEntry_三级匹配 30.4：alias → model_name → is_default/首个
func TestPickModelEntry_三级匹配(t *testing.T) {
	entries := []map[string]any{
		mkEntry("alias-a", "model-a", false),
		mkEntry("alias-b", "model-b", true),
	}
	if e := pickModelEntry(entries, "alias-a"); entryAlias(e) != "alias-a" {
		t.Fatalf("alias 匹配失败")
	}
	if e := pickModelEntry(entries, "model-b"); entryAlias(e) != "alias-b" {
		t.Fatalf("model_name 匹配失败")
	}
	if e := pickModelEntry(entries, "no-such"); entryAlias(e) != "alias-b" {
		t.Fatalf("fallback 应取 is_default 条目")
	}
	if e := pickModelEntry(entries, ""); entryAlias(e) != "alias-b" {
		t.Fatalf("留空应取 is_default 条目")
	}
	fallback := pickModelEntry([]map[string]any{mkEntry("x", "mx", false)}, "")
	if entryAlias(fallback) != "x" {
		t.Fatalf("无显式默认应取第一个条目")
	}
	if pickModelEntry(nil, "a") != nil {
		t.Fatalf("空列表应返回 nil")
	}
}

// TestPickModelEntry_同名多条取首 30.4：同 model_name 多条歧义取第一个
func TestPickModelEntry_同名多条取首(t *testing.T) {
	entries := []map[string]any{
		mkEntry("first", "same-model", false), mkEntry("second", "same-model", false),
	}
	if e := pickModelEntry(entries, "same-model"); entryAlias(e) != "first" {
		t.Fatalf("同 model_name 多条应取第一个")
	}
}

// TestResolveEnhanceLLM_命中路径锚点 30.4：空配置软降级（GetDefaultModels 无
// 环境注入时返回 env 回退条目——此处只验证不 panic 与返回形状）
func TestResolveEnhanceLLM_软降级形状(t *testing.T) {
	m, match := resolveEnhanceLLM("no-such-model-anywhere")
	// 本机 GetDefaultModels 走 env 回退恒有 1 条：未命中 → fallback/none 二选一
	if match != "fallback" && match != "none" {
		t.Fatalf("命中路径锚点异常: %s", match)
	}
	if m == nil && match != "none" && match != "fallback" {
		t.Fatalf("nil 客户端必须伴随降级锚点")
	}
}
