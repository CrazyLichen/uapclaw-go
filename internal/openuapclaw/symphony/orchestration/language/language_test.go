package language

import (
	"strings"
	"testing"
)

func TestResolveOrchestrationLanguage(t *testing.T) {
	cases := map[string]string{"zh": "cn", "CN": "cn", "en": "en", "fr": "cn", "": "cn"}
	for in, want := range cases {
		if got := ResolveOrchestrationLanguage(in); got != want {
			t.Fatalf("Resolve(%q)=%q want %q", in, got, want)
		}
	}
}

func TestPlannerLanguageInstruction_含语言名(t *testing.T) {
	if !strings.Contains(PlannerLanguageInstruction("cn"), "Simplified Chinese") {
		t.Fatal("cn 指令文案不符")
	}
	if !strings.Contains(PlannerLanguageInstruction("en"), "English") {
		t.Fatal("en 指令文案不符")
	}
}

func TestDefaultPlanTitles_双语(t *testing.T) {
	if DefaultPlanTitle("en") != "Symphony plan" || DefaultPlanTitle("cn") != "Symphony 编排计划" {
		t.Fatal("plan 标题不符")
	}
	if DefaultFastNoPlanTitle("en") != "No Symphony fast plan" || DefaultFastNoPlanTitle("cn") != "未生成 Symphony 快速编排计划" {
		t.Fatal("fast no-plan 标题不符")
	}
	if DefaultBeamPlanTitle("en") != "Symphony beam plan" || DefaultBeamPlanTitle("cn") != "Symphony 束搜索编排计划" {
		t.Fatal("beam 标题不符")
	}
}
