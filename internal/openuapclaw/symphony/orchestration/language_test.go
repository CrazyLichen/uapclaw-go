package orchestration

import "testing"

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
