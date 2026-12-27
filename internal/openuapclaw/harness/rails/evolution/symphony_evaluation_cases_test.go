package evolution

import (
	"math"
	"strings"
	"testing"

	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
)

func TestProjectSymphonyEvaluationCases_成功片段投影与脱敏(t *testing.T) {
	continuity := makeContinuity(t, 0, "trace-1", []spanSpec{
		{name: "agent.root", spanID: "root", startTime: 1000, endTime: 2000000000},
		{name: "tool.skill", spanID: "skill-1", parent: "root", startTime: 1000000000, endTime: 1250000000,
			attrs: map[string]any{
				obs.GenAIToolName:          "skill_tool",
				obs.GenAIToolCallID:        "call-1",
				obs.GenAIToolCallArguments: `[[{"skill_name": "excel分析"}], {}]`,
				obs.GenAIToolCallResult:    `{"success": true}`,
			}},
	})
	fragments := skillFragmentsOf(ProjectSymphonyExecutionFragments([]SymphonyContinuity{continuity}, false))
	if len(fragments) != 1 {
		t.Fatalf("fragments = %d", len(fragments))
	}
	prepared := &SymphonyGraphEvolutionInput{
		ExecutionFragments:    fragments,
		ExecutionContinuities: []SymphonyContinuity{continuity},
		CapabilitySnapshot: []CapabilityIdentity{{
			CapabilityID: "excel分析", CapabilityType: "skill", CapabilityName: "excel分析", Version: "1.0.0",
		}},
		Messages:  []map[string]any{{"role": "user", "content": "请分析表格 api_key=SECRET"}},
		Query:     "请分析表格 api_key=SECRET",
		Outcome:   "success",
		TraceID:   "trace-1",
		SessionID: "sess-1",
	}
	cases := ProjectSymphonyEvaluationCases(prepared)
	if len(cases) != 1 {
		t.Fatalf("cases = %d (%+v)", len(cases), cases)
	}
	item := cases[0]
	if item.CapabilityID != "excel分析" || item.CapabilityType != "skill" {
		t.Fatalf("identity = %+v", item)
	}
	if item.Success == nil || !*item.Success {
		t.Fatalf("success = %v", item.Success)
	}
	if item.Latency == nil || item.Latency.E2E == nil || math.Abs(*item.Latency.E2E-250) > 1e-6 {
		t.Fatalf("latency = %+v e2e=%v", item.Latency, func() any {
			if item.Latency != nil && item.Latency.E2E != nil {
				return *item.Latency.E2E
			}
			return nil
		}())
	}
	if item.EventTime == nil || !strings.HasPrefix(*item.EventTime, "2020-") && !strings.HasSuffix(*item.EventTime, "Z") {
		t.Fatalf("event_time = %v", item.EventTime)
	}
	if strings.Contains(item.Query, "SECRET") {
		t.Fatalf("query not redacted: %s", item.Query)
	}
	if len(item.Message) != 1 || stdString(item.Message[0]["content"]) == "" {
		t.Fatalf("message = %+v", item.Message)
	}
	if strings.Contains(stdString(item.Message[0]["content"]), "SECRET") {
		t.Fatalf("message not redacted: %v", item.Message)
	}
	again := ProjectSymphonyEvaluationCases(prepared)
	if len(again) != 1 || again[0].CaseID != item.CaseID {
		t.Fatalf("case_id not deterministic: %q vs %q", again[0].CaseID, item.CaseID)
	}
}

func TestProjectSymphonyEvaluationCases_Outcome与空输入(t *testing.T) {
	if cases := ProjectSymphonyEvaluationCases(nil); len(cases) != 0 {
		t.Fatalf("nil should empty: %v", cases)
	}
	continuity := makeContinuity(t, 0, "trace-2", []spanSpec{
		{name: "agent.root", spanID: "root", startTime: 1000, endTime: 2000000000},
		{name: "tool.skill", spanID: "skill-1", parent: "root", startTime: 1000000000, endTime: 1100000000,
			attrs: map[string]any{obs.GenAIToolName: "skill_tool", obs.GenAIToolCallID: "call-2", obs.GenAIToolCallArguments: `[[{"skill_name": "beta"}], {}]`, obs.GenAIToolCallResult: `{"success": true}`}},
	})
	fragments := skillFragmentsOf(ProjectSymphonyExecutionFragments([]SymphonyContinuity{continuity}, false))
	prepared := &SymphonyGraphEvolutionInput{
		ExecutionFragments: fragments, ExecutionContinuities: []SymphonyContinuity{continuity},
		CapabilitySnapshot: []CapabilityIdentity{{CapabilityID: "beta", CapabilityType: "skill", CapabilityName: "beta", Version: "1.0.0"}},
		Messages:           []map[string]any{{"role": "user", "content": "q"}},
		Query:              "q", Outcome: "partial", TraceID: "trace-2", SessionID: "s2",
	}
	cases := ProjectSymphonyEvaluationCases(prepared)
	if len(cases) != 1 || cases[0].Success != nil {
		t.Fatalf("partial cases = %+v", cases)
	}
	prepared.Outcome = "failed"
	cases = ProjectSymphonyEvaluationCases(prepared)
	if len(cases) != 1 || cases[0].Success == nil || *cases[0].Success {
		t.Fatalf("failed cases = %+v", cases)
	}
	// unresolved identity skipped
	prepared.CapabilitySnapshot = nil
	if cases := ProjectSymphonyEvaluationCases(prepared); len(cases) != 0 {
		t.Fatalf("unresolved should skip: %+v", cases)
	}
}

func stdString(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}
