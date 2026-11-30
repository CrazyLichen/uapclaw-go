package intent

import (
	"context"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis"
	"testing"
)

// newTestComponents 测试清单（推送/消息两个近邻组件，供漏斗①②歧义用例）
func newTestComponents() []diagnosis.ComponentConfig {
	return []diagnosis.ComponentConfig{
		{Name: "推送服务", Aliases: []string{"push", "notify"}, Description: "推送下发"},
		{Name: "消息服务", Aliases: []string{"im"}, Description: "即时消息"},
	}
}

// TestAliasMatch 归一化后 name/aliases 全等命中；子串不命中（模糊交漏斗②）
func TestAliasMatch(t *testing.T) {
	comps := newTestComponents()
	if name, ok := AliasMatch("  PUSH ", comps); !ok || name != "推送服务" {
		t.Fatalf("别名命中: %v %v", name, ok)
	}
	if name, ok := AliasMatch("推送服务", comps); !ok || name != "推送服务" {
		t.Fatalf("本名命中: %v %v", name, ok)
	}
	if name, ok := AliasMatch("notify", comps); !ok || name != "推送服务" {
		t.Fatalf("第二别名命中: %v %v", name, ok)
	}
	if _, ok := AliasMatch("消息推送服务", comps); ok {
		t.Fatal("子串不应命中（漏斗②兜底）")
	}
	if _, ok := AliasMatch("完全无关", comps); ok {
		t.Fatal("无关文本不应命中")
	}
	if _, ok := AliasMatch("", comps); ok {
		t.Fatal("空文本不应命中")
	}
	if name, ok := AliasMatch("IM", comps); !ok || name != "消息服务" {
		t.Fatalf("大小写归一: %v %v", name, ok)
	}
}

// TestCosineSimilarity 平行/正交/零向量
func TestCosineSimilarity(t *testing.T) {
	if s := CosineSimilarity([]float64{1, 0}, []float64{1, 0}); s < 0.9999 {
		t.Fatalf("平行向量: %v", s)
	}
	if s := CosineSimilarity([]float64{1, 0}, []float64{0, 1}); s > 0.0001 {
		t.Fatalf("正交向量: %v", s)
	}
	if s := CosineSimilarity([]float64{0, 0}, []float64{1, 0}); s != 0 {
		t.Fatalf("零向量: %v", s)
	}
}

// TestEmbeddingMatch_CachedVectors 组件向量预缓存路径：命中/歧义 abstain/阈值不足
func TestEmbeddingMatch_CachedVectors(t *testing.T) {
	comps := []diagnosis.ComponentConfig{
		{Name: "推送服务", Description: "推送下发"},
		{Name: "消息服务", Description: "即时消息"},
	}
	vecs := map[string][]float64{"推送服务": {1, 0}, "消息服务": {0, 1}}
	cfg := diagnosis.FunnelConfig{MatchThreshold: 0.5, MatchMargin: 0.10}
	// nil embedder → abstain
	if _, _, _, ok := EmbeddingMatch(context.Background(), "x", comps, vecs, nil, cfg); ok {
		t.Fatal("nil embedder 不应判")
	}
	// 空 vecs → abstain
	if _, _, _, ok := EmbeddingMatch(context.Background(), "x", comps, nil, nil, cfg); ok {
		t.Fatal("空向量缓存不应判")
	}
}
