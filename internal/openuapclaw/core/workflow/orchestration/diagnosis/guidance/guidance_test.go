package guidance

import (
	"context"
	"strings"
	"testing"
)

// TestNewGuidanceRuntimeNil 未装配路径：nil model → runtime 降级（Warn 日志在
// 构造期；MatchSymptom 恒 error 走调用方兜底）
func TestNewGuidanceRuntimeNil(t *testing.T) {
	rt := NewGuidanceRuntime(nil)
	if _, err := rt.MatchSymptom(context.Background(), []string{"推送收不到"}, "就是收不到"); err == nil {
		t.Fatal("未装配应报错")
	}
}

// TestMatchSymptom_纯文本Invoke 表象认同判别回归钉（31.6b）：invoke 缝不再绑
// questions StructuredJSON schema（旧绑定会强制输出变形、判别恒失败——
// 修复见 NewGuidanceRuntime 注释）。
func TestMatchSymptom_纯文本Invoke(t *testing.T) {
	rt := NewGuidanceRuntimeWithInvoke(func(_ context.Context, prompt string) (string, error) {
		if !strings.Contains(prompt, "候选表象") || !strings.Contains(prompt, "推送收不到") {
			t.Fatalf("prompt 未含候选表象上下文: %s", prompt)
		}
		return "```json\n{\"matched\": \"推送收不到\", \"confidence\": 0.9}\n```", nil
	})
	matched, err := rt.MatchSymptom(context.Background(), []string{"推送收不到", "登录失败"}, "就是推送收不到")
	if err != nil {
		t.Fatal(err)
	}
	if matched != "推送收不到" {
		t.Fatalf("期望锁定推送收不到，实际 %q", matched)
	}
}

// TestMatchSymptom_低置信兜底 confidence<0.6 → error（调用方走不匹配分支）
func TestMatchSymptom_低置信兜底(t *testing.T) {
	rt := NewGuidanceRuntimeWithInvoke(func(_ context.Context, _ string) (string, error) {
		return `{"matched": "推送收不到", "confidence": 0.3}`, nil
	})
	if _, err := rt.MatchSymptom(context.Background(), []string{"推送收不到"}, "好像有一点像"); err == nil {
		t.Fatal("低置信应报错")
	}
}
