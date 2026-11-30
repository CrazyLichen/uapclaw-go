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

// TestGenerateQuestions_Invoke 链路：注入缝输出 JSON → 解析 → 钳制 → 载荷形态；
// 解析失败 → error（调用方走兜底卡）
func TestGenerateQuestions_Invoke(t *testing.T) {
	rt := NewGuidanceRuntimeWithInvoke(func(_ context.Context, _ string) (string, error) {
		return `{"questions": [{"question": "是偶发还是必现？", "options": [{"label": "偶发", "value": "transient"}, {"label": "必现", "value": "always"}], "multi_select": false, "header": "现象特征"}]}`, nil
	})
	qs, err := rt.GenerateQuestions(context.Background(), []diagstate.RootCauseCandidate{{RootCause: "限流", HitCount: 3}},
		&diagstate.DiagnosisState{Features: diagstate.DiagnosisFeatures{Symptom: "收不到消息", Component: "推送服务"}})
	if err != nil || len(qs) != 1 || qs[0]["question"] != "是偶发还是必现？" {
		t.Fatalf("生成: %v %v", qs, err)
	}

	rt2 := NewGuidanceRuntimeWithInvoke(func(_ context.Context, _ string) (string, error) {
		return "不是 json", nil
	})
	if _, err := rt2.GenerateQuestions(context.Background(), nil, nil); err == nil {
		t.Fatal("解析失败应报错走兜底")
	}

	// 空产出（钳制后无问题）→ error 走兜底
	rt3 := NewGuidanceRuntimeWithInvoke(func(_ context.Context, _ string) (string, error) {
		return `{"questions": []}`, nil
	})
	if _, err := rt3.GenerateQuestions(context.Background(), nil, nil); err == nil {
		t.Fatal("空产出应报错走兜底")
	}
}

// TestFallbackQuestions 兜底卡：固定开放式模板形态（rounds 照常计数的载体）
func TestFallbackQuestions(t *testing.T) {
	qs := FallbackQuestions()
	if len(qs) == 0 || qs[0]["question"] == nil {
		t.Fatalf("兜底卡: %v", qs)
	}
}

// TestNewGuidanceRuntimeNil 未装配路径：nil model → GenerateQuestions 恒 error
// （调用方走兜底卡；Warn 日志在构造期）
func TestNewGuidanceRuntimeNil(t *testing.T) {
	rt := NewGuidanceRuntime(nil)
	if _, err := rt.GenerateQuestions(context.Background(), nil, nil); err == nil {
		t.Fatal("未装配应报错")
	}
}
