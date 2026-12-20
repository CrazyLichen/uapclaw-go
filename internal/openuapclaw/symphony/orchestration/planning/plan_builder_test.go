package planning

import (
	"testing"
)

func TestPlanStages_拓扑分层(t *testing.T) {
	steps := []*PlanStep{{SkillID: "a"}, {SkillID: "b"}, {SkillID: "c"}}
	edges := []map[string]any{{"source_id": "a", "target_id": "b"}, {"source_id": "b", "target_id": "c"}}
	stages := PlanStages(steps, edges)
	if len(stages) != 3 {
		t.Fatalf("应为三层: %v", stages)
	}
	first := stages[0]["skills"].([]*PlanStep)
	if first[0].SkillID != "a" {
		t.Fatalf("首层应为 a: %v", first)
	}
	if stages[0]["stage"] != 1 || stages[2]["stage"] != 3 {
		t.Fatalf("stage 序号错误: %v", stages)
	}
}

func TestPlanStages_环兜底整批(t *testing.T) {
	steps := []*PlanStep{{SkillID: "a"}, {SkillID: "b"}}
	edges := []map[string]any{{"source_id": "a", "target_id": "b"}, {"source_id": "b", "target_id": "a"}}
	stages := PlanStages(steps, edges)
	if len(stages) != 1 {
		t.Fatalf("环应兜底一层: %v", stages)
	}
	if len(stages[0]["skills"].([]*PlanStep)) != 2 {
		t.Fatalf("兜底层应含全部步骤: %v", stages)
	}
}

func TestBuildOutgoingIncomingEdges(t *testing.T) {
	edges := []map[string]any{
		{"source": "skill:a", "target": "skill:b"},
		{"source": "skill:a", "target": "skill:c"},
		{"source": "skill:b", "target": "skill:c"},
	}
	out := BuildOutgoingEdges(edges)
	if len(out["a"]) != 2 || len(out["b"]) != 1 {
		t.Fatalf("outgoing = %v", out)
	}
	in := BuildIncomingEdges(edges)
	if len(in["c"]) != 2 {
		t.Fatalf("incoming = %v", in)
	}
}

func TestStateToPlan_needsInput全缺判定(t *testing.T) {
	skills := map[string]map[string]any{
		"a": {"id": "a", "name": "A", "inputs": []any{map[string]any{"name": "x", "type": "unknown", "required": true}}, "outputs": []any{}},
	}
	st := &SearchState{SkillIDs: []string{"a"}, Edges: nil, ScoreReasons: []string{"r1", "r2"}}
	p := StateToPlan(st, []string{"a"}, skills, nil)
	if p.Status != "needs_input" || len(p.MissingInputs) != 1 {
		t.Fatalf("status=%s missing=%v", p.Status, p.MissingInputs)
	}
	if p.MissingInputs[0]["skill_id"] != "a" {
		t.Fatalf("missing 带 skill_id: %v", p.MissingInputs)
	}
	if p.EdgeConfidence != 1.0 {
		t.Fatalf("无边置信度应 1.0，got %v", p.EdgeConfidence)
	}
	if p.GoalScore != 10.0 {
		t.Fatalf("seed 命中计分: %v", p.GoalScore)
	}
	if len(p.Reasons) != 2 {
		t.Fatalf("reasons: %v", p.Reasons)
	}
	if len(p.Steps) != 1 || p.Steps[0].Name != "A" {
		t.Fatalf("steps = %v", p.Steps)
	}
}

func TestStateToPlan_Ready与产出链(t *testing.T) {
	skills := map[string]map[string]any{
		"a": {"id": "a", "name": "A", "inputs": []any{}, "outputs": []any{map[string]any{"name": "report", "type": "text"}}},
		"b": {"id": "b", "name": "B", "inputs": []any{map[string]any{"name": "report", "type": "text", "required": true}}, "outputs": []any{}},
	}
	st := &SearchState{SkillIDs: []string{"a", "b"}, Edges: []int{0}, ScoreReasons: nil}
	edges := []map[string]any{{"source": "skill:a", "target": "skill:b", "confidence": 0.9}}
	p := StateToPlan(st, []string{"a"}, skills, edges)
	if p.Status != "ready" {
		t.Fatalf("b 的输入由 a 供给，应 ready: %v", p.MissingInputs)
	}
	if p.EdgeConfidence != 0.9 {
		t.Fatalf("边均值 = %v", p.EdgeConfidence)
	}
	// 无 seed 命中（b 非种子）
	if p.GoalScore != 10.0 {
		t.Fatalf("goal_score = %v", p.GoalScore)
	}
	if len(p.CanFeedEdges) != 1 {
		t.Fatalf("can_feed_edges = %v", p.CanFeedEdges)
	}
}

func TestEdgePlanItem_截断与runtime注入(t *testing.T) {
	edge := map[string]any{
		"source": "skill:a", "target": "skill:b", "confidence": 0.9, "method": "llm",
		"evidence": map[string]any{
			"supporting_fields": map[string]any{
				"port_mappings":  []any{1, 2, 3, 4, 5, 6, 7},
				"source_outputs": []any{1, 2, 3, 4},
				"target_inputs":  []any{1},
				"reasons":        []any{"r"},
			},
			"reasons": []any{"e1", "e2"},
		},
	}
	item := EdgePlanItem(edge)
	if len(item["port_mappings"].([]any)) != 5 || len(item["source_outputs"].([]any)) != 3 {
		t.Fatalf("截断错误: %v", item)
	}
	if len(item["reasons"].([]any)) != 2 {
		t.Fatalf("reasons 取 evidence.reasons: %v", item)
	}
	if _, ok := item["runtime_evidence"]; ok {
		t.Fatal("无 runtime_evidence 不应注入")
	}
	// runtime 注入
	edge["runtime_evidence"] = map[string]any{"success_count": 2}
	edge["effective_weight"] = 1.2
	edge["runtime_weight"] = 1.5
	item2 := EdgePlanItem(edge)
	if item2["planner_weight"] != 1.2 || item2["runtime_weight"] != 1.5 {
		t.Fatalf("runtime 注入 = %v", item2)
	}
}
