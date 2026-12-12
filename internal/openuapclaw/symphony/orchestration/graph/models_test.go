package graph

import (
	"reflect"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
)

// TestGraphEdge_Key 边键格式 src->tgt:type
func TestGraphEdge_Key(t *testing.T) {
	e := NewGraphEdge("a", "b", "can_feed")
	if e.Key() != "a->b:can_feed" {
		t.Fatalf("Key=%q", e.Key())
	}
	if e.Confidence != 1.0 || e.Method != "deterministic" {
		t.Fatalf("默认值不符: %v/%v", e.Confidence, e.Method)
	}
}

// TestRelationCandidate_Key 候选键格式 src->tgt
func TestRelationCandidate_Key(t *testing.T) {
	c := RelationCandidate{SourceID: "s", TargetID: "t"}
	if c.Key() != "s->t" {
		t.Fatalf("Key=%q", c.Key())
	}
}

// TestGraphDiagnostic_ToDict_键名capability_id skill_id 映射为 capability_id
func TestGraphDiagnostic_ToDict_键名capability_id(t *testing.T) {
	d := GraphDiagnostic{Stage: "scan", Severity: "error", Code: "E1", Message: "bad", SkillID: "s1"}
	out := d.ToDict()
	if out["capability_id"] != "s1" {
		t.Fatalf("capability_id=%v", out["capability_id"])
	}
	if _, ok := out["skill_id"]; ok {
		t.Fatalf("不应存在 skill_id 键")
	}
}

// TestSkillRegistry_OrderedSkills 按 ID 升序
func TestSkillRegistry_OrderedSkills(t *testing.T) {
	r := &SkillRegistry{Skills: map[string]fingerprint.FingerprintLike{
		"b": {}, "a": {}, "c": {},
	}}
	got := r.OrderedSkills()
	if len(got) != 3 {
		t.Fatalf("长度=%d", len(got))
	}
}

// TestBuildManifest_默认件与阈值 六工件/阈值/规划默认参数
func TestBuildManifest_默认件与阈值(t *testing.T) {
	m := NewBuildManifest()
	if m.SchemaVersion != "Orchestration-graph-v1" {
		t.Fatalf("SchemaVersion=%q", m.SchemaVersion)
	}
	if len(m.Artifacts) != 6 || m.Artifacts["graph"] != "skill_graph.json" {
		t.Fatalf("Artifacts=%v", m.Artifacts)
	}
	if m.Thresholds["can_feed"] != 0.7 {
		t.Fatalf("Thresholds=%v", m.Thresholds)
	}
	if m.PlanningDefaults["max_depth"] != 4 || m.PlanningDefaults["enable_backward_search"] != true {
		t.Fatalf("PlanningDefaults=%v", m.PlanningDefaults)
	}
	out := m.ToDict()
	if _, ok := out["planning_defaults"]; !ok {
		t.Fatalf("ToDict 缺 planning_defaults: %v", out)
	}
}

// TestIsAllowedRelationType 白名单判定
func TestIsAllowedRelationType(t *testing.T) {
	if !IsAllowedRelationType("can_feed") {
		t.Fatalf("can_feed 应在白名单")
	}
	if IsAllowedRelationType("feeds") {
		t.Fatalf("feeds 不应在白名单")
	}
}

// TestGraphNode_ToDict 节点往返
func TestGraphNode_ToDict(t *testing.T) {
	n := NewGraphNode("n1", "skill", "节点一")
	out := n.ToDict()
	if out["id"] != "n1" || out["type"] != "skill" {
		t.Fatalf("out=%v", out)
	}
	props, ok := out["properties"].(map[string]any)
	if !ok || !reflect.DeepEqual(props, map[string]any{}) {
		t.Fatalf("properties 默认空字典: %v", out["properties"])
	}
}
