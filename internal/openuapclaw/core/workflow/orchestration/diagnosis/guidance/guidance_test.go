package guidance

import (
	"context"
	"fmt"
	"strings"
	"testing"

	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// TestRenderCandidatesPrompt 强类型候选渲染为分节文本（禁 JSON 倾倒——原始 JSON
// 对 LLM 是噪音，spec 31.4 §2.2）
func TestRenderCandidatesPrompt(t *testing.T) {
	cands := []diagstate.RootCauseCandidate{
		{RootCause: "下游限流", HitCount: 12, Discriminative: []string{"仅高峰期", "超时日志"}},
		{RootCause: "证书过期", HitCount: 5},
	}
	out := RenderCandidatesPrompt(cands, "收不到消息", "推送服务", []string{"偶发"})
	for _, want := range []string{"下游限流", "命中 12 次", "仅高峰期", "证书过期", "收不到消息", "推送服务", "偶发"} {
		if !strings.Contains(out, want) {
			t.Fatalf("渲染缺段 %q: %s", want, out)
		}
	}
	if strings.Contains(out, `"root_cause"`) {
		t.Fatalf("禁止 JSON 倾倒: %s", out)
	}
}

// TestClampQuestions 薄校验钳制：≤4 问、空 question 剔除、无 label option 剔除、
// 无 options 合法（自由补充问）
func TestClampQuestions(t *testing.T) {
	raw := []any{
		map[string]any{"question": "q1", "options": []any{
			map[string]any{"label": "偶发", "value": "transient"},
			map[string]any{"label": "", "value": "x"}, // 剔除
		}, "multi_select": false, "header": "现象特征"},
		map[string]any{"question": "", "options": []any{}}, // 剔除
		map[string]any{"question": "q2"},                   // 无 options 合法
	}
	got := ClampQuestions(raw)
	if len(got) != 2 {
		t.Fatalf("应剩 2 问: %v", got)
	}
	if opts := got[0]["options"].([]map[string]any); len(opts) != 1 {
		t.Fatalf("无 label 选项应剔除: %v", opts)
	}
}

// TestClampQuestions_UpperBound 超过 4 问钳制（spec §2.2 上限）
func TestClampQuestions_UpperBound(t *testing.T) {
	var raw []any
	for i := 0; i < 6; i++ {
		raw = append(raw, map[string]any{"question": fmt.Sprintf("q%d", i)})
	}
	if got := ClampQuestions(raw); len(got) != 4 {
		t.Fatalf("应钳到 4: %d", len(got))
	}
}

// TestNewGuidanceRuntimeNil 未装配路径：nil model → runtime 降级（Warn 日志在
// 构造期；MatchSymptom 恒 error 走调用方兜底）
func TestNewGuidanceRuntimeNil(t *testing.T) {
	rt := NewGuidanceRuntime(nil)
	if _, err := rt.MatchSymptom(context.Background(), []string{"推送收不到"}, "就是收不到"); err == nil {
		t.Fatal("未装配应报错")
	}
}
