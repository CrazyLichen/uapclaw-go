package planning

import (
	"testing"
)

func TestArtifactRef_Key与ToDict(t *testing.T) {
	r := &ArtifactRef{Name: "report", Type: "text", Source: "user_query"}
	if r.Key() != [2]string{"report", "text"} {
		t.Fatalf("Key = %v", r.Key())
	}
	d := r.ToDict()
	if d["name"] != "report" || d["type"] != "text" || d["source"] != "user_query" {
		t.Fatalf("ToDict = %v", d)
	}
	// 默认值形态（Python dataclass 默认 type=unknown/source=user_query，经构造器承载）
	d2 := NewArtifactRef("x").ToDict()
	if d2["type"] != "unknown" || d2["source"] != "user_query" {
		t.Fatalf("默认值 = %v", d2)
	}
}

func TestPlanStep_ToDict(t *testing.T) {
	s := &PlanStep{
		SkillID:        "a",
		Name:           "A",
		Inputs:         []map[string]any{{"name": "x", "type": "text"}},
		Outputs:        []map[string]any{{"name": "y", "type": "text"}},
		CapabilityType: "skill",
		MissingInputs:  []map[string]any{{"name": "z", "type": "unknown"}},
	}
	d := s.ToDict()
	wantKeys := []string{"skill_id", "capability_type", "name", "inputs", "outputs", "missing_inputs", "filled_inputs"}
	for _, key := range wantKeys {
		if _, ok := d[key]; !ok {
			t.Fatalf("缺字段 %s: %v", key, d)
		}
	}
	if d["skill_id"] != "a" || d["capability_type"] != "skill" {
		t.Fatalf("字段值 = %v", d)
	}
}

func TestOrchestrationPlan_ToDict_结构与round(t *testing.T) {
	p := &OrchestrationPlan{
		Steps:             []*PlanStep{{SkillID: "a", Name: "A"}},
		ProducedArtifacts: []*ArtifactRef{{Name: "y", Type: "text", Source: "skill_output"}},
		MissingInputs:     []map[string]any{},
		CanFeedEdges:      []map[string]any{},
		GoalScore:         10.0 / 3,
		EdgeConfidence:    0.9123456,
		Status:            "ready",
		Reasons:           []string{"r1"},
	}
	d := p.ToDict()
	if got := d["goal_score"].(float64); got < 3.3329 || got > 3.3331 {
		t.Fatalf("goal_score round3 = %v", got)
	}
	if got := d["edge_confidence"].(float64); got != 0.912 {
		t.Fatalf("edge_confidence round3 = %v", got)
	}
	steps := d["steps"].([]map[string]any)
	if steps[0]["step"] != 1 || steps[0]["skill_id"] != "a" {
		t.Fatalf("steps 投影 = %v", steps)
	}
	if len(d["produced_artifacts"].([]map[string]any)) != 1 {
		t.Fatalf("produced_artifacts = %v", d["produced_artifacts"])
	}
	if d["status"] != "ready" || d["consumed_user_artifacts"] != 0 {
		t.Fatalf("标量字段 = %v", d)
	}
}

func TestSearchState(t *testing.T) {
	st := &SearchState{SkillIDs: []string{"a", "b"}, Edges: []int{0}, ScoreReasons: []string{"r"}}
	if st.SkillIDs[0] != "a" || st.Edges[0] != 0 {
		t.Fatal("SearchState 字段不符")
	}
}
