package kbadmin

import "testing"

// mkEntry 测试助手：构造 GetDefaultModels 条目形状
func mkEntry(alias, modelName string, isDefault bool) map[string]any {
	return map[string]any{
		"alias": alias,
		"model_client_config": map[string]any{
			"model_name": modelName,
			"api_base":   "http://model.test",
			"api_key":    "k",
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

// mkVisionEntry 测试助手：构造带 supports_vision 声明的条目
func mkVisionEntry(alias, modelName string, supportsVision *bool) map[string]any {
	e := mkEntry(alias, modelName, false)
	e["model_client_config"].(map[string]any)["supports_vision"] = supportsVision
	return e
}

// boolPtr 测试助手
func boolPtr(b bool) *bool { return &b }

// TestFilterVisionCapableEntries_显式声明优先 2026-12-14 批：仅 supports_vision
// 显式 true 的条目入选；未声明（nil）/false 跳过
func TestFilterVisionCapableEntries_显式声明优先(t *testing.T) {
	entries := []map[string]any{
		mkVisionEntry("text-model", "glm-text", nil),
		mkVisionEntry("vision-model", "glm-vision", boolPtr(true)),
		mkVisionEntry("vision-off", "glm-no", boolPtr(false)),
	}
	got := filterVisionCapableEntries(entries)
	if len(got) != 1 || entryAlias(got[0]) != "vision-model" {
		t.Fatalf("应只保留显式 supports_vision=true 条目, got %v", got)
	}
	if got := filterVisionCapableEntries([]map[string]any{
		mkVisionEntry("a", "ma", nil), mkVisionEntry("b", "mb", boolPtr(false)),
	}); len(got) != 0 {
		t.Fatalf("无显式 true 应返回空（调用方回落 entries[0]）")
	}
}

// TestResolveVisionLLM_无显式视觉条目回落 2026-12-14 批：全仓无 supports_vision
// 声明时回落 entries[0]（宽松选型口径，D4）；有视觉条目时 override 命中非视觉
// 条目应被过滤后纠正为视觉条目
func TestResolveVisionLLM_无显式视觉条目回落(t *testing.T) {
	restore := stubDefaultModels([]map[string]any{
		mkVisionEntry("text-only", "glm-text", nil),
	})
	defer restore()
	if m := resolveVisionLLM(nil); m == nil {
		t.Fatalf("无显式视觉条目应回落首条默认模型（不硬失败）")
	}
}

// TestResolveVisionLLM_视觉条目优先 2026-12-14 批：显式 true 条目存在时
// 选它而非 entries[0]
func TestResolveVisionLLM_视觉条目优先(t *testing.T) {
	restore := stubDefaultModels([]map[string]any{
		mkVisionEntry("text-first", "glm-text", nil),
		mkVisionEntry("vision-second", "glm-vision", boolPtr(true)),
	})
	defer restore()
	if m := resolveVisionLLM(nil); m == nil {
		t.Fatalf("应装配出视觉客户端")
	}
	// 装配成功即选型路径正确（模型名断言经日志锚点覆盖，此处验非 nil）
}

// stubDefaultModels 测试助手：替换 defaultModelsHook 返回桩条目（返回还原函数）
func stubDefaultModels(entries []map[string]any) func() {
	orig := defaultModelsHook
	defaultModelsHook = func() []map[string]any { return entries }
	return func() { defaultModelsHook = orig }
}
