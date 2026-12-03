package kbadmin

import (
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
)

// TestParseKBConfig_Rerank回落全局 per-KB 未配 rerank → 回落全局默认；显式配置 → 覆盖。
// spec 2026-12-05-domain31-31.5 §1.2 拍板 8（双层配置模型，与 embedding 同构）。
func TestParseKBConfig_Rerank回落全局(t *testing.T) {
	g := config.GlobalEndpoint{APIKey: "gk", BaseURL: "http://global-rerank:8001", Model: "bge-reranker-v2-m3"}

	// per-KB 未配 → 回落全局
	c := ParseKBConfig("", WithGlobalEndpoint(g, g))
	if c.Rerank.APIKey != g.APIKey || c.Rerank.BaseURL != g.BaseURL || c.Rerank.Model != g.Model {
		t.Fatalf("期望回落全局默认, got %+v", c.Rerank)
	}

	// per-KB 显式覆盖（逐项：只配 base_url 时其余仍回落）
	c2 := ParseKBConfig(`{"rerank":{"base_url":"http://per-kb:9000"}}`, WithGlobalEndpoint(g, g))
	if c2.Rerank.BaseURL != "http://per-kb:9000" {
		t.Fatalf("base_url 应被 per-KB 覆盖, got %+v", c2.Rerank)
	}
	if c2.Rerank.APIKey != g.APIKey || c2.Rerank.Model != g.Model {
		t.Fatalf("未覆盖项应回落全局, got %+v", c2.Rerank)
	}

	// 无全局注入且未配 → 零值
	c3 := ParseKBConfig("")
	if c3.Rerank != (RerankConfig{}) {
		t.Fatalf("无注入应零值, got %+v", c3.Rerank)
	}
}

// TestParseKBConfig_Embedding回落全局 embedding 段同款回落（拍板 8：两条规则一个模型）。
func TestParseKBConfig_Embedding回落全局(t *testing.T) {
	g := config.GlobalEndpoint{APIKey: "ek", BaseURL: "http://global-embed:8000", Model: "BAAI/bge-m3"}
	c := ParseKBConfig("", WithGlobalEndpoint(g, g))
	if c.Embedding.APIKey != g.APIKey || c.Embedding.BaseURL != g.BaseURL || c.Embedding.ModelName != g.Model {
		t.Fatalf("embedding 应回落全局默认, got %+v", c.Embedding)
	}
}

// TestResolveRerankEnabled 三项配齐即启用；缺任一项不启用（无开关概念）。
func TestResolveRerankEnabled(t *testing.T) {
	if !ResolveRerankEnabled(RerankConfig{APIKey: "k", BaseURL: "u", Model: "m"}) {
		t.Fatal("配齐应启用")
	}
	if ResolveRerankEnabled(RerankConfig{BaseURL: "u", Model: "m"}) {
		t.Fatal("缺 api_key 应不启用")
	}
	if ResolveRerankEnabled(RerankConfig{}) {
		t.Fatal("全空应不启用")
	}
}

// TestResolveVectorThreshold_向量路默认不启用（31.5i 用户拍板：bm25 阈值/向量
// topK/rerank 阈值；向量阈值仅显式配置生效，兼容 score_threshold 链保留）。
func TestResolveVectorThreshold_向量路默认不启用(t *testing.T) {
	cfg := ParseKBConfig("")
	if cfg.Retrieval.resolveVectorThreshold() != nil {
		t.Fatalf("未配置时向量阈值应为 nil: %v", *cfg.Retrieval.resolveVectorThreshold())
	}
	if cfg.Retrieval.KeywordThreshold == nil || *cfg.Retrieval.KeywordThreshold != 0.3 {
		t.Fatalf("keyword_threshold 默认 0.3: %v", cfg.Retrieval.KeywordThreshold)
	}
	if cfg.Retrieval.RerankThreshold == nil || *cfg.Retrieval.RerankThreshold != 0.3 {
		t.Fatalf("rerank_threshold 默认 0.3: %v", cfg.Retrieval.RerankThreshold)
	}
	// 显式 vector_threshold 生效（含 0=关闭）
	cfg2 := ParseKBConfig(`{"retrieval":{"vector_threshold":0.5}}`)
	if cfg2.Retrieval.resolveVectorThreshold() == nil || *cfg2.Retrieval.resolveVectorThreshold() != 0.5 {
		t.Fatalf("显式向量阈值应生效: %v", cfg2.Retrieval.resolveVectorThreshold())
	}
	// 兼容链：旧 score_threshold → 向量阈值
	cfg3 := ParseKBConfig(`{"retrieval":{"score_threshold":0.4}}`)
	if cfg3.Retrieval.resolveVectorThreshold() == nil || *cfg3.Retrieval.resolveVectorThreshold() != 0.4 {
		t.Fatalf("兼容 score_threshold 应生效: %v", cfg3.Retrieval.resolveVectorThreshold())
	}
}
