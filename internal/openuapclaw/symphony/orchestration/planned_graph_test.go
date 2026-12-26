package orchestration

import (
	artifactstore "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/artifacts"
	"strings"
	"testing"
)

func plannedResultFixture() (map[string]any, *artifactstore.GraphArtifacts) {
	result := map[string]any{"plan_id": "p1", "recommended_plans": []any{map[string]any{
		"status": "ready", "reason": "r",
		"steps":          []any{map[string]any{"skill_id": "skill:a"}, map[string]any{"skill_id": "skill:b"}},
		"can_feed_edges": []any{map[string]any{"source": "skill:a", "target": "skill:b"}},
	}}}
	art := &artifactstore.GraphArtifacts{Skills: []map[string]any{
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
	if len(graph["nodes"].(map[string]any)) != 2 {
		t.Fatalf("nodes = %v", graph["nodes"])
	}
	if len(graph["edges"].([]any)) != 1 {
		t.Fatalf("edges = %v", graph["edges"])
	}
	edge := graph["edges"].([]any)[0].(map[string]any)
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
	g, err := BuildPlannedGraph(map[string]any{}, &artifactstore.GraphArtifacts{})
	if err != nil {
		t.Fatal(err)
	}
	metadata := g["graph"].(map[string]any)["metadata"].(map[string]any)
	if metadata["status"] != "no_plan" {
		t.Fatalf("status = %v", metadata["status"])
	}
}
