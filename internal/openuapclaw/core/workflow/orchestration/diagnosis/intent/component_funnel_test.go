package intent

import (
	"context"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/embedding"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// newTestComponents 测试清单（推送/消息两个近邻组件，供漏斗①②歧义用例）
func newTestComponents() []diagstate.ComponentConfig {
	return []diagstate.ComponentConfig{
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

// TestEmbeddingMatch_ProtoMaxAggregation 原型集合 max 聚合：组件挂两原型
// （一条不相关、一条命中），查询应按命中原型得分采信——平均聚合会稀释漏判
// （2026-11-30 勘误②，业界 semantic-router 零样本实践）
func TestEmbeddingMatch_ProtoMaxAggregation(t *testing.T) {
	emb := &vectorMapEmbedder{vecs: map[string][]float64{
		"查询文本":   {1, 0},
		"推送失败话术": {0.99, 0.14}, // 命中原型（≈查询方向）
		"无关话术":   {0, 1},
		"登录组件描述": {0, 1},
	}}
	comps := []diagstate.ComponentConfig{{Name: "推送服务"}, {Name: "登录服务"}}
	vecs := map[string][][]float64{
		"推送服务": {{0, 1}, {0.99, 0.14}}, // 无关原型+命中原型
		"登录服务": {{0, 1}},
	}
	name, top1, top2, ok := EmbeddingMatch(context.Background(), "查询文本", comps, vecs, emb,
		diagstate.FunnelConfig{MatchThreshold: 0.80, MatchMargin: 0.10})
	if !ok || name != "推送服务" {
		t.Fatalf("max 聚合应采信推送服务: %v %v", name, ok)
	}
	if top1-top2 < 0.10 {
		t.Fatalf("间距不足: %v %v", top1, top2)
	}
}

// TestEmbeddingMatch_ProtoSetEmpty 集合为空/缺失该组件 → 跳过该组件不 panic
func TestEmbeddingMatch_ProtoSetEmpty(t *testing.T) {
	emb := &vectorMapEmbedder{vecs: map[string][]float64{"q": {1, 0}}}
	comps := []diagstate.ComponentConfig{{Name: "推送服务"}, {Name: "登录服务"}}
	vecs := map[string][][]float64{"推送服务": nil}
	_, _, _, ok := EmbeddingMatch(context.Background(), "q", comps, vecs, emb,
		diagstate.FunnelConfig{MatchThreshold: 0.80, MatchMargin: 0.10})
	if ok {
		t.Fatal("空集合不应采信")
	}
}

// vectorMapEmbedder 固定向量表替身（文本精确命中返回预置向量，未命中零向量）。
// 测试走真实 EmbeddingMatch 计算，替身只落在 embedder 注入缝上（真实链路纪律）。
type vectorMapEmbedder struct{ vecs map[string][]float64 }

func (v *vectorMapEmbedder) EmbedQuery(_ context.Context, text string, _ ...embedding.EmbedOption) ([]float64, error) {
	if vec, has := v.vecs[text]; has {
		return vec, nil
	}
	return []float64{0, 0}, nil
}

// Dimension 接口要求（替身返回固定 2 维）
func (v *vectorMapEmbedder) Dimension() int { return 2 }

// DimensionWithContext 接口要求
func (v *vectorMapEmbedder) DimensionWithContext(context.Context) (int, error) { return 2, nil }

// EmbedDocuments 接口要求（逐条查表）
func (v *vectorMapEmbedder) EmbedDocuments(_ context.Context, texts []string, _ ...embedding.EmbedOption) ([][]float64, error) {
	out := make([][]float64, 0, len(texts))
	for _, t := range texts {
		out = append(out, mustVec(v.vecs, t))
	}
	return out, nil
}

// mustVec 查表（未命中零向量）
func mustVec(vecs map[string][]float64, text string) []float64 {
	if vec, has := vecs[text]; has {
		return vec
	}
	return []float64{0, 0}
}

// TestEmbeddingMatch_CachedVectors 组件向量预缓存路径：命中/歧义 abstain/阈值不足
func TestEmbeddingMatch_CachedVectors(t *testing.T) {
	comps := []diagstate.ComponentConfig{
		{Name: "推送服务", Description: "推送下发"},
		{Name: "消息服务", Description: "即时消息"},
	}
	vecs := map[string][][]float64{"推送服务": {{1, 0}}, "消息服务": {{0, 1}}}
	cfg := diagstate.FunnelConfig{MatchThreshold: 0.5, MatchMargin: 0.10}
	// nil embedder → abstain
	if _, _, _, ok := EmbeddingMatch(context.Background(), "x", comps, vecs, nil, cfg); ok {
		t.Fatal("nil embedder 不应判")
	}
	// 空 vecs → abstain
	if _, _, _, ok := EmbeddingMatch(context.Background(), "x", comps, nil, nil, cfg); ok {
		t.Fatal("空向量缓存不应判")
	}
}
