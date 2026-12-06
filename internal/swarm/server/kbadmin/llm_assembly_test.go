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

// TestFilterUsableModelEntries_占位与空条目跳过 31.5v 修复③：${VAR} 占位、
// 空值、mcc 缺失的条目过滤；真实条目保留——出厂模板占位条目不再装配成打
// example.com 类占位域名的客户端
func TestFilterUsableModelEntries_占位与空条目跳过(t *testing.T) {
	realEntry := func(name string) map[string]any {
		return map[string]any{"model_client_config": map[string]any{
			"model_name": name, "api_base": "https://api.real.example/v1",
		}}
	}
	entries := []map[string]any{
		{"model_client_config": map[string]any{"model_name": "${MODEL_NAME}", "api_base": "${API_BASE}"}},
		{"model_client_config": map[string]any{"model_name": "", "api_base": "https://x"}},
		{"model_client_config": map[string]any{"model_name": "m", "api_base": ""}},
		{"alias": "no-mcc"},
		realEntry("real-model"),
	}
	got := filterUsableModelEntries(entries)
	if len(got) != 1 {
		t.Fatalf("应仅保留真实条目: %d 条", len(got))
	}
	mcc := got[0]["model_client_config"].(map[string]any)
	if mcc["model_name"] != "real-model" {
		t.Fatalf("真实条目被误滤: %v", mcc)
	}
	// 空格填充的占位值同样拦截
	entries2 := []map[string]any{{"model_client_config": map[string]any{
		"model_name": "m", "api_base": "  ${API_BASE}  ",
	}}}
	if got2 := filterUsableModelEntries(entries2); len(got2) != 0 {
		t.Fatalf("空白包裹的占位值应过滤")
	}
}
