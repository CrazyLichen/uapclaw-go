package kbsearch

import (
	"testing"
)

// TestJudgeTree_全分支表驱动（spec 31.5b §3）
func TestJudgeTree_全分支表驱动(t *testing.T) {
	steps := map[string][]string{"证书过期": {"查 TLS 日志"}}
	cases := []struct {
		name string
		in   TreeInput
		want TreeAction
		rc   string
	}{
		{"无命中→upgrade（Exhausted=false 走改写前援）", TreeInput{HasResults: false}, TreeUpgrade, ""},
		{"单根因→confirm", TreeInput{HasResults: true, Roots: []string{"证书过期"},
			RootSteps: steps}, TreeConfirmRoot, "证书过期"},
		{"单表象多根因→probe_steps", TreeInput{HasResults: true,
			Roots: []string{"证书过期", "下游限流"}, RootSteps: steps,
			Symptoms: []string{"收不到消息"}}, TreeProbeSteps, "证书过期"},
		{"表象标识空回落单表象→probe_steps", TreeInput{HasResults: true,
			Roots: []string{"证书过期", "下游限流"}, RootSteps: steps},
			TreeProbeSteps, "证书过期"},
		{"多表象多根因→select_symptom", TreeInput{HasResults: true,
			Roots: []string{"证书过期", "下游限流"}, RootSteps: steps,
			Symptoms: []string{"收不到消息", "消息延迟"}}, TreeSelectSymptom, ""},
		// 2026-12-16 语义修正：收敛判定用全量 roots（SentRoots 只约束发卡循环）
		// ——双根因+已发一张卡 → 仍是 probe_steps（下一张卡发给未处理根因）
		{"已发根因后下一张卡→probe_steps", TreeInput{HasResults: true,
			Roots: []string{"证书过期", "下游限流"}, RootSteps: steps,
			Symptoms: []string{"收不到消息"}, SentRoots: []string{"证书过期"}},
			TreeProbeSteps, "下游限流"},
		// 兜底归并后重检索收敛为单根因（该根因可能已被兜底标记）→ confirm
		{"收敛判定不受发卡游标约束→confirm", TreeInput{HasResults: true,
			Roots: []string{"证书过期"}, RootSteps: steps,
			Symptoms: []string{"收不到消息"}, SentRoots: []string{"证书过期"}},
			TreeConfirmRoot, "证书过期"},
		{"全部根因已发→upgrade", TreeInput{HasResults: true,
			Roots: []string{"证书过期", "下游限流"}, RootSteps: steps,
			Symptoms:  []string{"收不到消息"},
			SentRoots: []string{"证书过期", "下游限流"}}, TreeUpgrade, ""},
		{"表象全弹过→发完未解决→upgrade", TreeInput{HasResults: true,
			Roots: []string{"证书过期", "下游限流"}, RootSteps: steps,
			Symptoms:     []string{"收不到消息", "消息延迟"},
			SentSymptoms: []string{"收不到消息", "消息延迟"}}, TreeUpgrade, ""},
	}
	for _, tc := range cases {
		out := JudgeTree(tc.in)
		if out.Action != tc.want {
			t.Fatalf("%s: got %s want %s", tc.name, out.Action, tc.want)
		}
		if tc.rc != "" && out.RootCause != tc.rc {
			t.Fatalf("%s: root %s want %s", tc.name, out.RootCause, tc.rc)
		}
	}
	// probe_steps 携带该根因排查检查点（discriminative 素材）
	out := JudgeTree(TreeInput{HasResults: true, Roots: []string{"证书过期", "下游限流"},
		RootSteps: steps, Symptoms: []string{"收不到消息"}})
	if len(out.Steps) != 1 || out.Steps[0] != "查 TLS 日志" {
		t.Fatalf("probe_steps must carry discriminative steps: %v", out.Steps)
	}
}

// TestSortSymptoms 去重去空稳定
func TestSortSymptoms(t *testing.T) {
	got := SortSymptoms([]string{"收不到消息", "", "收不到消息", "消息延迟"})
	if len(got) != 2 || got[0] != "收不到消息" || got[1] != "消息延迟" {
		t.Fatalf("got %v", got)
	}
}
