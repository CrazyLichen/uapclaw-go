package orchestration

import (
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/language"
)

func TestResolveOrchestrationLanguage(t *testing.T) {
	cases := map[string]string{"zh": "cn", "CN": "cn", "en": "en", "fr": "cn", "": "cn"}
	for in, want := range cases {
		if got := language.ResolveOrchestrationLanguage(in); got != want {
			t.Fatalf("Resolve(%q)=%q want %q", in, got, want)
		}
	}
}

func TestPlannerLanguageInstruction_含语言名(t *testing.T) {
	if !strings.Contains(language.PlannerLanguageInstruction("cn"), "Simplified Chinese") {
		t.Fatal("cn 指令文案不符")
	}
	if !strings.Contains(language.PlannerLanguageInstruction("en"), "English") {
		t.Fatal("en 指令文案不符")
	}
}

func TestDefaultPlanTitles_双语(t *testing.T) {
	if language.DefaultPlanTitle("en") != "Symphony plan" || language.DefaultPlanTitle("cn") != "Symphony 编排计划" {
		t.Fatal("plan 标题不符")
	}
	if language.DefaultFastNoPlanTitle("en") != "No Symphony fast plan" || language.DefaultFastNoPlanTitle("cn") != "未生成 Symphony 快速编排计划" {
		t.Fatal("fast no-plan 标题不符")
	}
	if language.DefaultBeamPlanTitle("en") != "Symphony beam plan" || language.DefaultBeamPlanTitle("cn") != "Symphony 束搜索编排计划" {
		t.Fatal("beam 标题不符")
	}
}

func plannedResultFixture() (map[string]any, *GraphArtifacts) {
	result := map[string]any{"plan_id": "p1", "recommended_plans": []any{map[string]any{
		"status": "ready", "reason": "r",
		"steps":  []any{map[string]any{"skill_id": "skill:a"}, map[string]any{"skill_id": "skill:b"}},
		"can_feed_edges": []any{map[string]any{"source": "skill:a", "target": "skill:b"}},
	}}}
	art := &GraphArtifacts{Skills: []map[string]any{
		{"id": "a", "name": "A", "type": "skill"},
		{"id": "b", "name": "B", "type": "skill"},
	}}
	return result, art
}

func TestBuildPlannedGraph_结构(t *testing.T) {
	result, art := plannedResultFixture()
	g, err := BuildPlannedGraph(result, art)
	if err != nil {
		t.Fatal(err)
	}
	graph := g["graph"].(map[string]any)
	if graph["type"] != "planned_graph" || graph["directed"] != true || graph["id"] != "p1" {
		t.Fatalf("graph = %v", graph)
	}
	metadata := graph["metadata"].(map[string]any)
	if metadata["status"] != "ready" || metadata["reason"] != "r" {
		t.Fatalf("metadata = %v", metadata)
	}
	if len(graph["nodes"].(map[string]map[string]any)) != 2 {
		t.Fatalf("nodes = %v", graph["nodes"])
	}
	if len(graph["edges"].([]map[string]any)) != 1 {
		t.Fatalf("edges = %v", graph["edges"])
	}
	edge := graph["edges"].([]map[string]any)[0]
	if edge["relation"] != "can_feed" || edge["source"] != "a" || edge["target"] != "b" {
		t.Fatalf("edge = %v", edge)
	}
}

func TestBuildPlannedGraph_NeedsInput缺失提升(t *testing.T) {
	result, art := plannedResultFixture()
	plan := result["recommended_plans"].([]any)[0].(map[string]any)
	plan["status"] = "needs_input"
	plan["missing_inputs"] = []any{map[string]any{"name": "target host", "reason": "needed"}}
	plan["steps"] = []any{map[string]any{"skill_id": "skill:a"}}
	plan["can_feed_edges"] = []any{}
	g, err := BuildPlannedGraph(result, art)
	if err != nil {
		t.Fatal(err)
	}
	metadata := g["graph"].(map[string]any)["metadata"].(map[string]any)
	if metadata["status"] != "needs_input" {
		t.Fatalf("status = %v", metadata["status"])
	}
	if missing, ok := metadata["missing_inputs"].([]string); !ok || len(missing) != 1 || missing[0] != "target host" {
		t.Fatalf("missing_inputs = %v", metadata["missing_inputs"])
	}
}

func TestBuildPlannedGraph_未知Capability报错(t *testing.T) {
	result, art := plannedResultFixture()
	plan := result["recommended_plans"].([]any)[0].(map[string]any)
	plan["steps"] = []any{map[string]any{"skill_id": "skill:ghost"}}
	_, err := BuildPlannedGraph(result, art)
	if err == nil || !strings.Contains(err.Error(), `Planned graph references unknown capability: "ghost"`) {
		t.Fatalf("err = %v", err)
	}
}

func TestBuildPlannedGraph_边端点越界报错(t *testing.T) {
	result, art := plannedResultFixture()
	plan := result["recommended_plans"].([]any)[0].(map[string]any)
	plan["steps"] = []any{map[string]any{"skill_id": "skill:a"}}
	plan["can_feed_edges"] = []any{map[string]any{"source": "skill:a", "target": "skill:ghost"}}
	_, err := BuildPlannedGraph(result, art)
	if err == nil || !strings.Contains(err.Error(), "Planned graph edge endpoints must be selected capability nodes") {
		t.Fatalf("err = %v", err)
	}
}

func TestSelectPrimaryPlan_优先Recommended(t *testing.T) {
	result := map[string]any{
		"recommended_plans": []any{map[string]any{"status": "ready"}},
		"plans":             []any{map[string]any{"status": "no_plan"}},
	}
	if SelectPrimaryPlan(result)["status"] != "ready" {
		t.Fatal("应取 recommended_plans[0]")
	}
	if SelectPrimaryPlan(map[string]any{}) != nil && len(SelectPrimaryPlan(map[string]any{})) != 0 {
		t.Fatal("空结果应返回空 map")
	}
}

func TestCapabilityIDOf(t *testing.T) {
	cases := map[string]string{"skill:a": "a", "capability:b": "b", "": "", "plain": "plain"}
	for in, want := range cases {
		if got := capabilityIDOf(in); got != want {
			t.Fatalf("capabilityIDOf(%q)=%q want %q", in, got, want)
		}
	}
}

func TestBuildPlannedGraph_SelectPrimaryPlan空结果(t *testing.T) {
	// plans 键为非列表 → 空 primary → status no_plan（planned_graph.py:54）
	g, err := BuildPlannedGraph(map[string]any{}, &GraphArtifacts{})
	if err != nil {
		t.Fatal(err)
	}
	metadata := g["graph"].(map[string]any)["metadata"].(map[string]any)
	if metadata["status"] != "no_plan" {
		t.Fatalf("status = %v", metadata["status"])
	}
}
