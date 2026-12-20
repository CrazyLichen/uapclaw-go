package symphony

import (
	"context"
	"strings"
	"testing"
)

func TestRequiresAPIKey_分支(t *testing.T) {
	if !requiresAPIKey(map[string]any{"client_provider": "llm_OpenAI"}) {
		t.Fatal("默认需 key")
	}
	if requiresAPIKey(map[string]any{"client_provider": "llm_OpenAI", "auth_mode": "none"}) {
		t.Fatal("auth_mode=none 免 key")
	}
	if requiresAPIKey(map[string]any{"client_provider": "llm_OpenAI", "auth_mode": "custom_headers"}) {
		t.Fatal("custom_headers 免 key")
	}
	if requiresAPIKey(map[string]any{"client_provider": "openai_account", "auth_mode": "none"}) {
		t.Fatal("provider 免 key")
	}
	if requiresAPIKey(map[string]any{"client_provider": "llm_OpenAI", "api_mode": "responses"}) {
		t.Fatal("responses 免 key")
	}
	// 连字符归一："openai-account" → openai_account（免 key）；"llm_Open-Account" 不在白名单仍需 key
	if requiresAPIKey(map[string]any{"client_provider": "openai-account"}) {
		t.Fatal("openai_account 免 key")
	}
	if !requiresAPIKey(map[string]any{"client_provider": "llm_Open-Account"}) {
		t.Fatal("llm_Open-Account 非 openai_account 应需 key")
	}
}

func TestLLMConfigFromModelEntry_校验链(t *testing.T) {
	// Python from_model_entry 不读 entry["model"]：model 来自 request/client 配置链
	base := map[string]any{
		"model_client_config": map[string]any{"client_provider": "llm_OpenAI", "api_key": "k", "api_base": "http://x"},
		"model_config_obj":    map[string]any{"model_name": "test-model", "temperature": 0.3},
	}
	cfg, err := LLMConfigFromModelEntry(base)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Model != "test-model" {
		t.Fatalf("cfg = %+v", cfg)
	}
	// Python from_model_entry 不提取 temperature/top_p 字段（留在 model_config_obj）
	if cfg.Temperature != nil {
		t.Fatalf("Temperature 应 nil: %+v", cfg)
	}
	if cfg.ModelConfigObj["temperature"] != 0.3 {
		t.Fatalf("request temperature = %v", cfg.ModelConfigObj["temperature"])
	}
	// extra_body 注入 thinking disabled
	extra := cfg.ModelConfigObj["extra_body"].(map[string]any)
	if extra["thinking"].(map[string]any)["type"] != "disabled" {
		t.Fatalf("extra_body = %v", extra)
	}
	// 缺 model_name（request/client 链全空）→ 报错
	bad := copyMapAny(base)
	bad["model_config_obj"] = map[string]any{"temperature": 0.3}
	if _, err := LLMConfigFromModelEntry(bad); err == nil || !strings.Contains(err.Error(), "missing model_name") {
		t.Fatalf("err = %v", err)
	}
	// 缺 api_base
	bad2 := copyMapAny(base)
	bad2["model_client_config"] = map[string]any{"client_provider": "llm_OpenAI", "api_key": "k"}
	if _, err := LLMConfigFromModelEntry(bad2); err == nil || !strings.Contains(err.Error(), "missing api_base") {
		t.Fatalf("err = %v", err)
	}
	// 需 key 缺 api_key
	bad3 := copyMapAny(base)
	bad3["model_client_config"] = map[string]any{"client_provider": "llm_OpenAI", "api_base": "http://x"}
	if _, err := LLMConfigFromModelEntry(bad3); err == nil || !strings.Contains(err.Error(), "missing api_key") {
		t.Fatalf("err = %v", err)
	}
	// 缺 client_provider
	bad4 := copyMapAny(base)
	bad4["model_client_config"] = map[string]any{"api_key": "k", "api_base": "http://x"}
	if _, err := LLMConfigFromModelEntry(bad4); err == nil || !strings.Contains(err.Error(), "missing client_provider") {
		t.Fatalf("err = %v", err)
	}
	// 思考族键剥离
	withThinking := map[string]any{
		"model_client_config": map[string]any{"client_provider": "llm_OpenAI", "api_key": "k", "api_base": "http://x"},
		"model_config_obj":    map[string]any{"model_name": "m", "thinking": map[string]any{"type": "auto"}, "enable_thinking": true, "extra_body": map[string]any{"reasoning_effort": "high"}},
	}
	cfg2, err := LLMConfigFromModelEntry(withThinking)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := cfg2.ModelConfigObj["thinking"]; exists {
		t.Fatal("thinking 应剥离")
	}
	if _, exists := cfg2.ModelConfigObj["enable_thinking"]; exists {
		t.Fatal("enable_thinking 应剥离")
	}
	if _, exists := cfg2.ModelConfigObj["extra_body"].(map[string]any)["reasoning_effort"]; exists {
		t.Fatal("extra_body.reasoning_effort 应剥离")
	}
	// request_config model_name 剥离且 model 注入
	if _, exists := cfg2.ModelConfigObj["model_name"]; exists {
		t.Fatal("model_name 应剥离")
	}
	if cfg2.ModelConfigObj["model"] != "m" {
		t.Fatal("model 应注入")
	}
}

func TestLLMConfig_BaseURL与Kwargs(t *testing.T) {
	cfg := &LLMConfig{
		Model:             "m",
		ModelClientConfig: map[string]any{"api_base": "http://x/"},
		ModelConfigObj:    map[string]any{},
		Temperature:       ptrFloat(0.2),
	}
	if cfg.BaseURL() != "http://x" {
		t.Fatalf("BaseURL = %q", cfg.BaseURL())
	}
	if cfg.Backend() != "jiuwenswarm" {
		t.Fatal("backend")
	}
	kw := cfg.ModelRequestKwargs()
	if kw["model"] != "m" || kw["temperature"] != 0.2 {
		t.Fatalf("kwargs = %v", kw)
	}
}

func TestRequestLLMConfig_注册解析绑定(t *testing.T) {
	ctx := context.Background()
	if cfgNil, _ := CurrentRequestLLMConfig(ctx); cfgNil != nil {
		t.Fatal("未绑定应 nil")
	}
	if _, err := ResolveRequestLLMConfig("ghost"); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("未知引用: %v", err)
	}
	// 失败条目：不可构造的 config 走 error_type 路径
	registeredRequestModelsLock.Lock()
	registeredRequestModels["bad-ref"] = &registeredRequestModel{errorType: "*errors.errorString"}
	registeredRequestModelsLock.Unlock()
	if _, err := ResolveRequestLLMConfig("bad-ref"); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("失败条目: %v", err)
	}
	// 有效注册 → 绑定 → current 命中
	registeredRequestModelsLock.Lock()
	registeredRequestModels["ref-1"] = &registeredRequestModel{config: &LLMConfig{Model: "m1"}}
	registeredRequestModelsLock.Unlock()
	bound := BindRequestLLMConfig(ctx, "ref-1")
	cfg, err := CurrentRequestLLMConfig(bound)
	if err != nil || cfg == nil || cfg.Model != "m1" {
		t.Fatalf("绑定解析: %v %v", cfg, err)
	}
}

func TestStableIdentitySha256_稳定与键序(t *testing.T) {
	a := StableIdentitySha256(map[string]any{"b": 1.5, "a": "x"})
	b := StableIdentitySha256(map[string]any{"a": "x", "b": 1.5})
	if a == "" || a != b {
		t.Fatalf("不稳定: %q", a)
	}
}

func TestThinkingDisabledRequestOverrides(t *testing.T) {
	overrides := ThinkingDisabledRequestOverrides()
	extra := overrides["extra_body"].(map[string]any)
	if extra["thinking"].(map[string]any)["type"] != "disabled" {
		t.Fatalf("overrides = %v", overrides)
	}
}

func ptrFloat(v float64) *float64 { return &v }
