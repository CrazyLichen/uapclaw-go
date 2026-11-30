package config

import "testing"

// TestGetGlobalRerank 全局 rerank 段读取：默认 config.yaml 存在顶层 rerank 段时
// 解析出三项；缺段时返回零值结构不报错（防御性，与 ParseKBConfig 同款纪律）。
func TestGetGlobalRerank(t *testing.T) {
	r := GetGlobalRerank()
	t.Logf("rerank config: %+v", r)
	if r.BaseURL != "" && r.APIKey == "" {
		t.Fatal("base_url 有值时 api_key 必须同时解析")
	}
}

// TestGetGlobalEmbed 全局 embed 段读取（键名带 embed_ 前缀）。
func TestGetGlobalEmbed(t *testing.T) {
	e := GetGlobalEmbed()
	t.Logf("embed config: %+v", e)
}

// TestGetGlobalRerank_注入式读取 指定 config map 的解析逻辑（不依赖磁盘文件）。
func TestGetGlobalRerank_注入式读取(t *testing.T) {
	m := map[string]any{
		"rerank": map[string]any{
			"api_key":  "rk-123",
			"base_url": "http://rerank-svc:8001",
			"model":    "bge-reranker-v2-m3",
		},
	}
	r := globalEndpointFromMap(m, "rerank", "api_key", "base_url", "model")
	if r.APIKey != "rk-123" || r.BaseURL != "http://rerank-svc:8001" || r.Model != "bge-reranker-v2-m3" {
		t.Fatalf("rerank 三项解析不符: %+v", r)
	}

	// 缺段 → 零值
	r2 := globalEndpointFromMap(map[string]any{}, "rerank", "api_key", "base_url", "model")
	if r2 != (GlobalEndpoint{}) {
		t.Fatalf("缺段应返回零值, got %+v", r2)
	}

	// 值非字符串（防御）→ 当作空处理
	m3 := map[string]any{"rerank": map[string]any{"api_key": 123, "base_url": true, "model": nil}}
	r3 := globalEndpointFromMap(m3, "rerank", "api_key", "base_url", "model")
	if r3 != (GlobalEndpoint{}) {
		t.Fatalf("非字符串值应过滤, got %+v", r3)
	}
}

// TestGetGlobalEmbed_注入式读取 embed 段键名带 embed_ 前缀。
func TestGetGlobalEmbed_注入式读取(t *testing.T) {
	m := map[string]any{
		"embed": map[string]any{
			"embed_api_key":  "ek-1",
			"embed_base_url": "http://embed-svc:8000",
			"embed_model":    "BAAI/bge-m3",
		},
	}
	e := globalEndpointFromMap(m, "embed", "embed_api_key", "embed_base_url", "embed_model")
	if e.APIKey != "ek-1" || e.BaseURL != "http://embed-svc:8000" || e.Model != "BAAI/bge-m3" {
		t.Fatalf("embed 三项解析不符: %+v", e)
	}
}
