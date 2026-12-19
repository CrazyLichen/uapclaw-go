package config

import (
	"context"
	"os"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/common/crypto"
)

// testCryptoKey 32 字节测试密钥（AES-256）
var testCryptoKey = []byte("0123456789abcdef0123456789abcdef")

// TestGetDefaultModels_新格式defaults列表 优先读取 models.defaults 列表并附加 is_default。
func TestGetDefaultModels_新格式defaults列表(t *testing.T) {
	cfg := map[string]any{
		"models": map[string]any{
			"defaults": []any{
				map[string]any{
					"model_client_config": map[string]any{"model_name": "m1", "api_key": "k"},
					"model_config_obj":    map[string]any{"temperature": 0.7},
				},
			},
		},
	}
	entries := GetDefaultModels(cfg)
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}
	if b, _ := entries[0]["is_default"].(bool); !b {
		t.Fatalf("single-entry group should be is_default=true, got %v", entries[0]["is_default"])
	}
}

// TestGetDefaultModels_旧格式default单对象 包装为列表。
func TestGetDefaultModels_旧格式default单对象(t *testing.T) {
	cfg := map[string]any{
		"models": map[string]any{
			"default": map[string]any{
				"model_client_config": map[string]any{"model_name": "m-old"},
			},
		},
	}
	entries := GetDefaultModels(cfg)
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}
	mcc := entries[0]["model_client_config"].(map[string]any)
	if mcc["model_name"] != "m-old" {
		t.Fatalf("unexpected model_name: %v", mcc["model_name"])
	}
}

// TestGetDefaultModels_环境变量回退 无 models 段时从 env 构造。
func TestGetDefaultModels_环境变量回退(t *testing.T) {
	t.Setenv("MODEL_ALIAS", "my-alias")
	t.Setenv("API_BASE", "https://api.example.com")
	t.Setenv("API_KEY", "sk-test")
	t.Setenv("MODEL_NAME", "env-model")
	t.Setenv("MODEL_PROVIDER", "OpenAI")

	entries := GetDefaultModels(map[string]any{})
	if len(entries) != 1 {
		t.Fatalf("expected 1 env entry, got %d", len(entries))
	}
	entry := entries[0]
	if entry["alias"] != "my-alias" {
		t.Fatalf("expected alias, got %v", entry["alias"])
	}
	mcc := entry["model_client_config"].(map[string]any)
	if mcc["model_name"] != "env-model" || mcc["api_base"] != "https://api.example.com" {
		t.Fatalf("unexpected mcc: %v", mcc)
	}
	if mcc["timeout"] != 1800 {
		t.Fatalf("expected timeout=1800, got %v", mcc["timeout"])
	}
	if mcc["verify_ssl"] != false {
		t.Fatalf("expected verify_ssl=false, got %v", mcc["verify_ssl"])
	}
	mco := entry["model_config_obj"].(map[string]any)
	if mco["temperature"] != 0.95 {
		t.Fatalf("expected temperature=0.95, got %v", mco["temperature"])
	}
}

// TestGetDefaultModels_环境变量回退alias为空不附加。
func TestGetDefaultModels_环境变量回退alias为空不附加(t *testing.T) {
	os.Unsetenv("MODEL_ALIAS") //nolint:errcheck // 测试清理
	entries := GetDefaultModels(nil)
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}
	if _, exists := entries[0]["alias"]; exists {
		t.Fatalf("empty alias should not be attached")
	}
}

// TestInferIsDefault_分组语义 同名多条首 true、显式 true 保留。
func TestInferIsDefault_分组语义(t *testing.T) {
	entries := []map[string]any{
		{"model_client_config": map[string]any{"model_name": "same"}},
		{"model_client_config": map[string]any{"model_name": "same"}},
		{"model_client_config": map[string]any{"model_name": "other"}},
	}
	result := InferIsDefault(entries)
	if result[0]["is_default"] != true {
		t.Fatalf("group multi: first should be true")
	}
	if result[1]["is_default"] != false {
		t.Fatalf("group multi: second should be false")
	}
	if result[2]["is_default"] != true {
		t.Fatalf("single group should be true")
	}
}

// TestInferIsDefault_显式true保留 脏配置多 true 保首个其余置 false。
func TestInferIsDefault_显式true保留(t *testing.T) {
	entries := []map[string]any{
		{"model_client_config": map[string]any{"model_name": "a"}, "is_default": false},
		{"model_client_config": map[string]any{"model_name": "a"}, "is_default": true},
		{"model_client_config": map[string]any{"model_name": "a"}, "is_default": true},
	}
	result := InferIsDefault(entries)
	if result[0]["is_default"] != false || result[1]["is_default"] != true || result[2]["is_default"] != false {
		t.Fatalf("explicit true keep-first failed: %v %v %v",
			result[0]["is_default"], result[1]["is_default"], result[2]["is_default"])
	}
}

// TestInferIsDefault_显式优先尊重落库值 不同名模型存在显式字段时不再重推。
// 偏差语义（D-23.4d-18）：落库 A=false/B=true 读回应保持，Python 原版会盖成全 true。
func TestInferIsDefault_显式优先尊重落库值(t *testing.T) {
	entries := []map[string]any{
		{"model_client_config": map[string]any{"model_name": "glm"}, "is_default": false},
		{"model_client_config": map[string]any{"model_name": "deepseek"}, "is_default": true},
	}
	result := InferIsDefault(entries)
	if result[0]["is_default"] != false || result[1]["is_default"] != true {
		t.Fatalf("explicit values should be respected: %v %v",
			result[0]["is_default"], result[1]["is_default"])
	}
	// 缺失字段的条目归 false，不参与推断
	entries = append(entries, map[string]any{"model_client_config": map[string]any{"model_name": "qwen"}})
	result = InferIsDefault(entries)
	if result[2]["is_default"] != false {
		t.Fatalf("missing field should normalize to false: %v", result[2]["is_default"])
	}
	// 非布尔脏值归 false
	entries[2]["is_default"] = "yes"
	result = InferIsDefault(entries)
	if result[2]["is_default"] != false {
		t.Fatalf("non-bool dirty value should normalize to false: %v", result[2]["is_default"])
	}
}

// TestInferIsDefault_无显式字段走老配置兜底 全列表无字段时保持 Python 原推断。
func TestInferIsDefault_无显式字段走老配置兜底(t *testing.T) {
	entries := []map[string]any{
		{"model_client_config": map[string]any{"model_name": "a"}},
		{"model_client_config": map[string]any{"model_name": "b"}},
	}
	result := InferIsDefault(entries)
	if result[0]["is_default"] != true || result[1]["is_default"] != true {
		t.Fatalf("legacy fallback: singleton groups should both be true: %v %v",
			result[0]["is_default"], result[1]["is_default"])
	}
}

// TestDecryptModelEntries_customHeaders解析 JSON 字符串转 map，且不修改原始数据。
func TestDecryptModelEntries_customHeaders解析(t *testing.T) {
	entries := []map[string]any{
		{"model_client_config": map[string]any{
			"model_name":     "m",
			"custom_headers": `{"X-Trace":"1"}`,
		}},
	}
	result := decryptModelEntries(entries)
	mcc := result[0]["model_client_config"].(map[string]any)
	headers, ok := mcc["custom_headers"].(map[string]any)
	if !ok || headers["X-Trace"] != "1" {
		t.Fatalf("custom_headers not parsed: %v", mcc["custom_headers"])
	}
	// 原始数据不被修改（深拷贝）
	orig := entries[0]["model_client_config"].(map[string]any)
	if _, isMap := orig["custom_headers"].(map[string]any); isMap {
		t.Fatalf("original entry should stay unmodified")
	}
}

// TestDecryptModelEntries_解密api_key 全局 provider 就绪时 api_key 解密返回。
func TestDecryptModelEntries_解密api_key(t *testing.T) {
	original := crypto.GetCryptoProvider()
	defer crypto.SetCryptoProvider(original)

	provider, err := crypto.NewAesGcmProvider(testCryptoKey)
	if err != nil {
		t.Fatalf("构造 provider 失败: %v", err)
	}
	crypto.SetCryptoProvider(provider)

	ciphertext, err := provider.Encrypt(context.Background(), "sk-secret")
	if err != nil {
		t.Fatalf("加密失败: %v", err)
	}

	entries := []map[string]any{{
		"model_client_config": map[string]any{"api_key": ciphertext, "model_name": "m"},
	}}
	result := decryptModelEntries(entries)

	got := result[0]["model_client_config"].(map[string]any)["api_key"]
	if got != "sk-secret" {
		t.Errorf("api_key = %v, 期望解密为 sk-secret", got)
	}
	// 深拷贝：原 entries 不被修改
	orig := entries[0]["model_client_config"].(map[string]any)["api_key"]
	if orig != ciphertext {
		t.Errorf("原始条目被修改: %v", orig)
	}
}

// TestDecryptModelEntries_无provider 全局 nil 时 api_key 保持原值。
func TestDecryptModelEntries_无provider(t *testing.T) {
	original := crypto.GetCryptoProvider()
	defer crypto.SetCryptoProvider(original)
	crypto.SetCryptoProvider(nil)

	entries := []map[string]any{{
		"model_client_config": map[string]any{"api_key": "plain", "model_name": "m"},
	}}
	result := decryptModelEntries(entries)

	got := result[0]["model_client_config"].(map[string]any)["api_key"]
	if got != "plain" {
		t.Errorf("api_key = %v, 期望无 provider 时保持 plain", got)
	}
}

// TestDecryptModelEntries_解密失败保留原值 密文无效时保留原值（对齐 Python except: pass）。
func TestDecryptModelEntries_解密失败保留原值(t *testing.T) {
	original := crypto.GetCryptoProvider()
	defer crypto.SetCryptoProvider(original)

	provider, err := crypto.NewAesGcmProvider(testCryptoKey)
	if err != nil {
		t.Fatalf("构造 provider 失败: %v", err)
	}
	crypto.SetCryptoProvider(provider)

	entries := []map[string]any{{
		"model_client_config": map[string]any{"api_key": "not-a-ciphertext", "model_name": "m"},
	}}
	result := decryptModelEntries(entries)

	got := result[0]["model_client_config"].(map[string]any)["api_key"]
	if got != "not-a-ciphertext" {
		t.Errorf("api_key = %v, 期望解密失败时保留原值", got)
	}
}

// TestGetAgentosModels_追加备份模型 对齐 Python get_agentos_models。
func TestGetAgentosModels_追加备份模型(t *testing.T) {
	cfg := map[string]any{
		"models": map[string]any{
			"defaults": []any{
				map[string]any{"model_client_config": map[string]any{"model_name": "m1"}},
			},
			"agentos": []any{
				map[string]any{
					"model_client_config": map[string]any{"model_name": "backup-1", "api_key": "k2"},
					"model_config_obj":    nil, // 类型错乱，RecoverModelFields 应修复为 {}
				},
				map[string]any{"model_client_config": map[string]any{}}, // model_name 空，跳过
				"not-a-dict", // 非 dict，跳过
			},
		},
	}
	entries := GetDefaultModels(cfg)
	if len(entries) != 2 {
		t.Fatalf("defaults 1 + agentos 1 = 2, got %d: %v", len(entries), entries)
	}
	agentos := entries[1]
	if b, _ := agentos["is_default"].(bool); b {
		t.Fatalf("agentos 条目 is_default 必须为 false")
	}
	mco, _ := agentos["model_config_obj"].(map[string]any)
	if mco == nil || mco["_source"] != "agentos" {
		t.Fatalf("model_config_obj._source = %v, want agentos", mco)
	}
	mcc := agentos["model_client_config"].(map[string]any)
	if mcc["model_name"] != "backup-1" {
		t.Fatalf("agentos 条目内容丢失: %v", mcc)
	}
	// agentos 条目不做 api_key 解密：无 crypto provider 时原样保留
	if mcc["api_key"] != "k2" {
		t.Fatalf("api_key 应原样保留（不解密）: %v", mcc["api_key"])
	}
}

// TestRecoverModelFields_三键类型修复 对齐 Python _recover_model_fields。
func TestRecoverModelFields_三键类型修复(t *testing.T) {
	entry := map[string]any{
		"model_client_config": map[string]any{"model_name": 123, "api_key": nil},
		"model_config_obj":    "broken",
		"model_detail":        map[string]any{"fallback_tag": 456, "model_description": true},
	}
	recovered := RecoverModelFields(entry)
	if !recovered {
		t.Fatalf("应有非空修复")
	}
	mcc := entry["model_client_config"].(map[string]any)
	if mcc["model_name"] != "" {
		t.Fatalf("model_name 非字符串应重置: %v", mcc)
	}
	if _, ok := entry["model_config_obj"].(map[string]any); !ok {
		t.Fatalf("model_config_obj 应重置为 {}")
	}
	detail := entry["model_detail"].(map[string]any)
	if detail["fallback_tag"] != "" || detail["model_description"] != "" {
		t.Fatalf("model_detail 修复不符: %v", detail)
	}
}

// TestRecoverModelFields_干净条目零修复 干净条目返回 false 且不改内容。
func TestRecoverModelFields_干净条目零修复(t *testing.T) {
	entry := map[string]any{
		"model_client_config": map[string]any{"model_name": "m", "api_key": "k"},
	}
	if RecoverModelFields(entry) {
		t.Fatal("干净条目不应报告修复")
	}
}

// TestGetDefaultModels_旧格式default也追加agentos 对齐 Python:2110。
func TestGetDefaultModels_旧格式default也追加agentos(t *testing.T) {
	cfg := map[string]any{
		"models": map[string]any{
			"default": map[string]any{"model_client_config": map[string]any{"model_name": "old"}},
			"agentos": []any{map[string]any{"model_client_config": map[string]any{"model_name": "bak"}}},
		},
	}
	entries := GetDefaultModels(cfg)
	if len(entries) != 2 {
		t.Fatalf("default 1 + agentos 1 = 2, got %d", len(entries))
	}
}

// TestGetDefaultModels_env回退也追加agentos 对齐 Python:2132。
func TestGetDefaultModels_env回退也追加agentos(t *testing.T) {
	cfg := map[string]any{
		"models": map[string]any{
			"agentos": []any{map[string]any{"model_client_config": map[string]any{"model_name": "bak"}}},
		},
	}
	entries := GetDefaultModels(cfg)
	// env 回退 1 条 + agentos 1 条（CI 无 API_KEY 等 env 时 fallback 条目仍存在）
	found := false
	for _, e := range entries {
		if mcc, ok := e["model_client_config"].(map[string]any); ok && mcc["model_name"] == "bak" {
			found = true
		}
	}
	if !found {
		t.Fatalf("env 回退分支应追加 agentos 条目: %v", entries)
	}
}
