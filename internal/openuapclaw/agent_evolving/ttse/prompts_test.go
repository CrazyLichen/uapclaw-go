package ttse

import (
	"strings"
	"testing"
)

func TestInducePrompt_各分支与区块(t *testing.T) {
	ev := InduceTaskEvidence{
		TaskQuery:           "query",
		ConversationSnippet: "snippet",
		ToolCallChain:       "chain",
		GraderNote:          "GRADER",
	}
	bank := ExistingBank{Facts: "- f", Tips: "- t"}
	for outcome, lbl := range map[string]string{
		"success": "SOLVED SUCCESSFULLY",
		"partial": "PARTIALLY SOLVED",
		"fail":    "FAILED COMPLETELY",
	} {
		got := InducePrompt(ev, "CAPS", bank, outcome)
		if !strings.Contains(got, lbl) {
			t.Errorf("outcome=%s 缺标签 %s", outcome, lbl)
		}
		for _, want := range []string{FactTipDefinition, "User query (task):\nquery", "Conversation snippet:\nsnippet",
			"Tool call chain:\nchain", "CAPS", "- f", "- t", "\nGRADER\n"} {
			if !strings.Contains(got, want) {
				t.Errorf("outcome=%s 缺少片段 %q", outcome, want[:20])
			}
		}
	}
	// 空字段填 (none)。
	empty := InducePrompt(InduceTaskEvidence{}, "", ExistingBank{}, "success")
	if !strings.Contains(empty, "User query (task):\n(none)") || !strings.Contains(empty, "Existing FACTS:\n(none)") {
		t.Errorf("空字段回落 (none) 缺失")
	}
	if !strings.Contains(FactTipDefinition, "When <condition>: use <capability> to <action>") {
		t.Errorf("FACT_TIP_DEFINITION 缺 TIP 模板")
	}
}

func TestInduceBatchPrompt(t *testing.T) {
	group := []InduceBatchEntry{
		{TaskID: "t1", OutcomeLabel: "SOLVED SUCCESSFULLY", Evidence: InduceTaskEvidence{TaskQuery: "q1", ConversationSnippet: "s1", ToolCallChain: "c1", GraderNote: "g1"}},
		{TaskID: "t2", OutcomeLabel: "FAILED COMPLETELY", Evidence: InduceTaskEvidence{}},
	}
	got := InduceBatchPrompt(group, "", "", "")
	for _, want := range []string{"BATCH of 2", "=== Task 1/2 [t1] — SOLVED SUCCESSFULLY ===",
		"=== Task 2/2 [t2] — FAILED COMPLETELY ===", "g1", "Available Capabilities", "(none)"} {
		if !strings.Contains(got, want) {
			t.Errorf("batch prompt 缺 %q", want)
		}
	}
}

func TestBlameSynthJudgeDedupPrompts(t *testing.T) {
	blame := BlamePrompt("q", "traj", "1. [TIP] rule")
	if !strings.Contains(blame, "VERDICT: <single number from the list above, or NONE>") ||
		!strings.Contains(blame, "REASON:") || !strings.Contains(blame, "1. [TIP] rule") {
		t.Errorf("blame prompt 不符: %s", blame)
	}
	if !strings.Contains(BlameSystem, "AT MOST ONE rule") || !strings.Contains(SynthSystem, "AT MOST ONE synthesized TIP") {
		t.Errorf("system 常量缺失")
	}
	synth := SynthesizePrompt("1. [FACT] f", "caps")
	if !strings.Contains(synth, "caps") || !strings.Contains(synth, "[TIP] When <condition>") {
		t.Errorf("synth prompt 不符")
	}
	longQuery := strings.Repeat("问", 1600)
	judge := DetectJudgePrompt(longQuery, "")
	if !strings.Contains(judge, "Final assistant reply:\n(empty)") {
		t.Errorf("judge 空回复占位缺失")
	}
	if strings.Contains(judge, longQuery) {
		t.Errorf("judge query 应按 1500 字符截断")
	}
	dedup := DedupJudgePrompt("tip", "0. a", "b")
	if !strings.Contains(dedup, "MATCH: <index>") || !strings.Contains(dedup, "Existing rules (0-based index):\n0. a") {
		t.Errorf("dedup prompt 不符")
	}
}
