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

// TestResolvedRetrievalDefaults_代码默认（31.5m：KB 级检索配置摘除——默认值
// 内化为代码常量；旧 config_json 残留 retrieval 键由 unmarshal 容错忽略）。
func TestResolvedRetrievalDefaults_代码默认(t *testing.T) {
	d := resolvedRetrievalDefaults()
	if d.TopK != 50 || d.VectorThreshold != 0.15 || d.KeywordThreshold != 0.3 || d.RerankThreshold != 0.2 ||
		d.IndexType != "hybrid" || !d.UseGeneratedQuestions {
		t.Fatalf("检索代码默认不符: %+v", d)
	}
	// 旧 config_json 含 retrieval/enhance 段可正常加载（忽略残留键）
	cfg := ParseKBConfig(`{"retrieval":{"vector_threshold":0.5,"score_threshold":0.4,"top_k":9},` +
		`"enhance":{"enabled":true,"question_count":7}}`)
	if cfg.Chunker.ChunkSize != defaultChunkerChunkSize || cfg.Rerank != (RerankConfig{}) {
		t.Fatalf("残留键应被忽略且默认配置不变: %+v", cfg)
	}
}
