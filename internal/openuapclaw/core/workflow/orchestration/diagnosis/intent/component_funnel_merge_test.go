package intent

import (
	"context"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/embedding"
)

// TestMergeUserInput 选项→漏斗归属；自由文本漏斗未中→Extras；nil funnel 仅①
func TestMergeUserInput(t *testing.T) {
	comps := newTestComponents()
	// 卡片选项命中（漏斗①）
	st := &diagstate.DiagnosisState{Features: diagstate.DiagnosisFeatures{Symptom: "s"}}
	if changed := MergeUserInput(context.Background(), st, []string{"推送服务"}, comps, nil); !changed || st.Features.Component != "推送服务" {
		t.Fatalf("选项归属: %+v changed=%v", st, changed)
	}
	// 自由文本：漏斗①②不中 → Extras
	st2 := &diagstate.DiagnosisState{Features: diagstate.DiagnosisFeatures{Symptom: "s", Component: "推送服务"}}
	if changed := MergeUserInput(context.Background(), st2, []string{"高峰期才出现"}, comps, nil); !changed || len(st2.Features.Extras) != 1 || st2.Features.Extras[0] != "高峰期才出现" {
		t.Fatalf("自由文本并入 Extras: %+v", st2)
	}
	// 完全判不了归属 → 仍并入 Extras（宁多勿丢）
	if changed := MergeUserInput(context.Background(), st2, []string{"随便说说"}, comps, nil); !changed || len(st2.Features.Extras) != 2 {
		t.Fatalf("兜底并入: %+v", st2)
	}
	// 空文本不变更
	if changed := MergeUserInput(context.Background(), st2, []string{"  "}, comps, nil); changed {
		t.Fatal("空文本不应变更")
	}
	// 别名经漏斗①命中组件（裸文本也可归属）
	st3 := &diagstate.DiagnosisState{Features: diagstate.DiagnosisFeatures{Symptom: "s"}}
	if changed := MergeUserInput(context.Background(), st3, []string{"notify"}, comps, nil); !changed || st3.Features.Component != "推送服务" {
		t.Fatalf("别名归属: %+v", st3)
	}
}

// TestParseComponentHint 漏斗③：LLM 抽取清单外提及只产提示不采信
func TestParseComponentHint(t *testing.T) {
	out, ok := ParseComponentHint(`废话 {"mentioned_component": "网关服务", "explicit": "true"} 尾`)
	if !ok || out != "网关服务" {
		t.Fatalf("明确提及应返回名字: %v %v", out, ok)
	}
	if _, ok := ParseComponentHint(`{"mentioned_component": "网关服务", "explicit": "false"}`); ok {
		t.Fatal("非明确提及不采信")
	}
	if _, ok := ParseComponentHint(`{"mentioned_component": "", "explicit": "true"}`); ok {
		t.Fatal("空名字不采信")
	}
	if _, ok := ParseComponentHint("完全不是 JSON"); ok {
		t.Fatal("坏输出不采信")
	}
}

// TestFunnelRuntime_Level2 有真实向量面时自由文本经漏斗②③交叉一致命中组件
// （2026-11-30 勘误①：②候选须③交叉验证一致才采信——本用例注入一致的 HintInvoker）
func TestFunnelRuntime_Level2(t *testing.T) {
	// 用简单确定性 embedder（测试内构造，向量规则固定——非替身，真实 EmbeddingMatch 计算）
	emb := &deterministicEmbedder{}
	comps := newTestComponents()
	fr := &FunnelRuntime{
		Components:  comps,
		Vecs:        map[string][][]float64{"推送服务": {{1, 0}}, "消息服务": {{0, 1}}},
		Embedder:    emb,
		FunnelCfg:   diagstate.FunnelConfig{MatchThreshold: 0.5, MatchMargin: 0.10},
		HintInvoker: func(string) (string, bool) { return "推送服务", true },
	}
	st := &diagstate.DiagnosisState{Features: diagstate.DiagnosisFeatures{Symptom: "s"}}
	// deterministicEmbedder 对含"推送"文本返回 (1,0) → ②候选；③一致 → 采信推送服务
	if changed := MergeUserInput(context.Background(), st, []string{"推送有问题"}, comps, fr); !changed || st.Features.Component != "推送服务" {
		t.Fatalf("漏斗②③交叉命中: %+v", st)
	}
	// 歧义文本 → (0.7,0.7) 方向 margin 不足 → 不判 → Extras
	st2 := &diagstate.DiagnosisState{Features: diagstate.DiagnosisFeatures{Symptom: "s", Component: "推送服务"}}
	if changed := MergeUserInput(context.Background(), st2, []string{"含糊描述"}, comps, fr); !changed || len(st2.Features.Extras) != 1 {
		t.Fatalf("歧义 abstain 落 Extras: %+v", st2)
	}
}

// deterministicEmbedder 确定性向量规则：文本含"推送"→(1,0)；含"消息"→(0,1)；
// 其他→(0.7,0.7)（歧义方向）。测试用真实 EmbeddingMatch 计算，非替身。
type deterministicEmbedder struct{}

func (d *deterministicEmbedder) EmbedQuery(_ context.Context, text string, _ ...embedding.EmbedOption) ([]float64, error) {
	switch {
	case strings.Contains(text, "推送"):
		return []float64{1, 0}, nil
	case strings.Contains(text, "消息"):
		return []float64{0, 1}, nil
	default:
		return []float64{0.7, 0.7}, nil
	}
}
func (d *deterministicEmbedder) EmbedDocuments(_ context.Context, texts []string, _ ...embedding.EmbedOption) ([][]float64, error) {
	out := make([][]float64, 0, len(texts))
	for _, t := range texts {
		v, _ := d.EmbedQuery(context.Background(), t)
		out = append(out, v)
	}
	return out, nil
}
func (d *deterministicEmbedder) Dimension() int { return 2 }
func (d *deterministicEmbedder) DimensionWithContext(context.Context) (int, error) {
	return 2, nil
}

// TestMergeUserInput_Funnel2Requires3CrossCheck ②候选须与③抽取交叉验证一致
// 才采信（2026-11-30 勘误①；②单独高分不采信——防弱相似误归属污染路由/沉淀键；
// 业界 DST 两阶段：先意图判定、后槽位填充）
func TestMergeUserInput_Funnel2Requires3CrossCheck(t *testing.T) {
	base := func(hint func(string) (string, bool)) *FunnelRuntime {
		return &FunnelRuntime{
			Components:  []diagstate.ComponentConfig{{Name: "推送服务", Aliases: []string{"push"}, Description: "推送下发"}},
			Vecs:        map[string][][]float64{"推送服务": {{1, 0}}},
			Embedder:    &deterministicEmbedder{},
			HintInvoker: hint,
		}
	}
	newSt := func() *diagstate.DiagnosisState {
		return &diagstate.DiagnosisState{Features: diagstate.DiagnosisFeatures{Symptom: "推送相关"}}
	}

	// ②高分 + ③一致 → 采信 Component
	st := newSt()
	MergeUserInput(context.Background(), st, []string{"推送有问题"}, nil, base(
		func(string) (string, bool) { return "推送服务", true }))
	if st.Features.Component != "推送服务" || len(st.Features.Extras) != 0 {
		t.Fatalf("②+③一致应采信: %+v", st.Features)
	}

	// ②候选 + ③抽不出 → 不采信 → Extras（宁多勿丢）
	st = newSt()
	MergeUserInput(context.Background(), st, []string{"含糊描述"}, nil, base(
		func(string) (string, bool) { return "", false }))
	if st.Features.Component != "" || len(st.Features.Extras) != 1 {
		t.Fatalf("③抽不出不应采信: %+v", st.Features)
	}

	// ②候选 + ③提及名字与②不同 → 不采信 → Extras
	st = newSt()
	MergeUserInput(context.Background(), st, []string{"消息相关问题"}, nil, base(
		func(string) (string, bool) { return "登录服务", true }))
	if st.Features.Component != "" || len(st.Features.Extras) != 1 {
		t.Fatalf("②③不一致不应采信: %+v", st.Features)
	}

	// ③不可用（HintInvoker nil）→ ②不采信 → Extras
	st = newSt()
	MergeUserInput(context.Background(), st, []string{"推送有问题"}, nil, base(nil))
	if st.Features.Component != "" || len(st.Features.Extras) != 1 {
		t.Fatalf("③缺失②不应单独采信: %+v", st.Features)
	}

	// ①别名命中即止：②③均不跑（HintInvoker 不应被调用）
	st = newSt()
	invoked := false
	rt := base(func(string) (string, bool) { invoked = true; return "推送服务", true })
	MergeUserInput(context.Background(), st, []string{"push"}, rt.Components, rt)
	if st.Features.Component != "推送服务" || invoked {
		t.Fatalf("①命中即止: %+v invoked=%v", st.Features, invoked)
	}
}
