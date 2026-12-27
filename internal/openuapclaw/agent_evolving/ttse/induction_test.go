package ttse

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/llm_resilience"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

func TestParseRules(t *testing.T) {
	facts, tips := ParseRules("[fact] : alpha :\n [TIP] : When x: use y to z :\nNONE\n[TIP] NONE\njunk\n")
	if len(facts) != 1 || facts[0] != "alpha" {
		t.Fatalf("facts=%v", facts)
	}
	if len(tips) != 1 || tips[0] != "When x: use y to z" {
		t.Fatalf("tips=%v", tips)
	}
	if f, p := ParseRules("NONE"); len(f) != 0 || len(p) != 0 {
		t.Fatalf("NONE 应返回空")
	}
	if f, p := ParseRules(""); len(f) != 0 || len(p) != 0 {
		t.Fatalf("空应返回空")
	}
}

func TestParseVerdictReasonSynthesisDedup(t *testing.T) {
	if got := ParseVerdict("VERDICT: 2\nREASON: bad", 3); got == nil || *got != 2 {
		t.Fatalf("ParseVerdict=%v", got)
	}
	if got := ParseVerdict("VERDICT: NONE", 3); got != nil {
		t.Fatalf("NONE 应 nil")
	}
	if got := ParseVerdict("VERDICT: 4", 3); got != nil {
		t.Fatalf("越界应 nil")
	}
	if got := ParseVerdict("VERDICT: 1, 2", 3); got == nil || *got != 1 {
		t.Fatalf("多数字应取首个: %v", got)
	}
	if got := ParseVerdict("", 3); got != nil {
		t.Fatalf("空应 nil")
	}
	if got := ParseReason("VERDICT: 1\nREASON: because"); got != "because" {
		t.Fatalf("ParseReason=%q", got)
	}
	if got := ParseReason(""); got != "" {
		t.Fatalf("空 reason 应为空")
	}
	if got := ParseSynthesis("[TIP] When a: use b to c"); got != "When a: use b to c" {
		t.Fatalf("ParseSynthesis=%q", got)
	}
	if got := ParseSynthesis("NONE"); got != "" {
		t.Fatalf("NONE 应空")
	}
	if got := ParseDedupMatch("x\nMATCH: 1\n", 2); got == nil || *got != 1 {
		t.Fatalf("ParseDedupMatch=%v", got)
	}
	if got := ParseDedupMatch("MATCH: 2", 2); got != nil {
		t.Fatalf("越界应 nil")
	}
	if got := ParseDedupMatch("MATCH: NONE", 2); got != nil {
		t.Fatalf("NONE 应 nil")
	}
	if got := ParseDedupMatch("MATCH: 1", 0); got != nil {
		t.Fatalf("n<=0 应 nil")
	}
	if got := ParseDedupMatch("nope", 2); got != nil {
		t.Fatalf("无匹配应 nil")
	}
}

func TestInduce与Batch与Blame及Synthesize(t *testing.T) {
	policy := llm_resilience.LLMInvokePolicy{AttemptTimeoutSecs: 5, TotalBudgetSecs: 10, MaxAttempts: 1}
	model := newTTSEFakeModel(t, func(_ context.Context, prompt string) (*llmschema.AssistantMessage, error) {
		switch {
		case strings.Contains(prompt, "BATCH of 2 agent tasks"):
			return llmschema.NewAssistantMessage("[TIP] When batch: use bash to run"), nil
		case strings.Contains(prompt, "diagnosing why an agent FAILED"):
			return llmschema.NewAssistantMessage("VERDICT: 2\nREASON: rule was misleading"), nil
		case strings.Contains(prompt, "RETIRED rules removed"):
			return llmschema.NewAssistantMessage("[TIP] When conflict: use python_exec to resolve"), nil
		case strings.Contains(prompt, "MATCH:"):
			return llmschema.NewAssistantMessage("MATCH: 1\n"), nil
		default:
			return llmschema.NewAssistantMessage("[FACT] env fact\n[TIP] When chart: use python_exec to set font"), nil
		}
	})
	facts, tips, err := Induce(context.Background(), model, "m", policy, "task", "snippet", "chain", "caps", []string{"old f"}, []string{"old t"}, "success", "grader")
	if err != nil || len(facts) != 1 || facts[0] != "env fact" || len(tips) != 1 || !strings.Contains(tips[0], "set font") {
		t.Fatalf("Induce=%v %v err=%v", facts, tips, err)
	}
	bf, bt, err := InduceBatch(context.Background(), model, "m", policy, []InduceBatchItem{
		{TaskID: "t1", TaskPrompt: "q1", Outcome: "success"},
		{TaskID: "t2", TaskPrompt: "q2", Outcome: "fail"},
	}, "caps", nil, nil)
	if err != nil || len(bf) != 0 || len(bt) != 1 {
		t.Fatalf("InduceBatch=%v %v err=%v", bf, bt, err)
	}
	idx, reason, err := Blame(context.Background(), model, "m", policy, "task", "traj", "1. [TIP] a\n2. [TIP] b", 2)
	if err != nil || idx == nil || *idx != 2 || reason != "rule was misleading" {
		t.Fatalf("Blame idx=%v reason=%q err=%v", idx, reason, err)
	}
	if idx, reason, err := Blame(context.Background(), model, "m", policy, "task", "traj", "", 0); err != nil || idx != nil || reason != "no active rules during this task" {
		t.Fatalf("空 rules Blame 不符: %v %q %v", idx, reason, err)
	}
	syn, err := Synthesize(context.Background(), model, "m", policy, "1. [TIP] a", "caps")
	if err != nil || syn != "When conflict: use python_exec to resolve" {
		t.Fatalf("Synthesize=%q err=%v", syn, err)
	}
	if syn, err := Synthesize(context.Background(), model, "m", policy, "", "caps"); err != nil || syn != "" {
		t.Fatalf("空 rules Synthesize 不符")
	}
	dup, err := MatchDuplicateRule(context.Background(), model, "m", policy, "tip", []string{"a", "b"}, "new")
	if err != nil || dup == nil || *dup != 1 {
		t.Fatalf("MatchDuplicateRule=%v err=%v", dup, err)
	}
	if dup, err := MatchDuplicateRule(context.Background(), model, "m", policy, "tip", nil, "new"); err != nil || dup != nil {
		t.Fatalf("空 existing 不应命中")
	}
	// LLM 错误分支。
	failModel := newTTSEFakeModel(t, func(context.Context, string) (*llmschema.AssistantMessage, error) {
		return nil, errors.New("boom")
	})
	if _, _, err := Induce(context.Background(), failModel, "m", policy, "q", "s", "c", "", nil, nil, "success", ""); err == nil {
		t.Fatalf("Induce 应返回错误")
	}
	if _, _, err := InduceBatch(context.Background(), failModel, "m", policy, []InduceBatchItem{{TaskID: "t"}}, "", nil, nil); err == nil {
		t.Fatalf("InduceBatch 应返回错误")
	}
	if _, _, err := Blame(context.Background(), failModel, "m", policy, "q", "t", "1. [TIP] a", 1); err == nil {
		t.Fatalf("Blame 应返回错误")
	}
	if _, err := Synthesize(context.Background(), failModel, "m", policy, "1. [TIP] a", ""); err == nil {
		t.Fatalf("Synthesize 应返回错误")
	}
	if _, err := MatchDuplicateRule(context.Background(), failModel, "m", policy, "tip", []string{"a"}, "new"); err == nil {
		t.Fatalf("MatchDuplicateRule 应返回错误")
	}
}
