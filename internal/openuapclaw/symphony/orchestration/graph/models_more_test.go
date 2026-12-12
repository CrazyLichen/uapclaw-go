package graph

import (
	"reflect"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
)

// TestLLMMatch_ToDict 全字段序列化与默认空集合
func TestLLMMatch_ToDict(t *testing.T) {
	m := &LLMMatch{
		SourceID: "s", TargetID: "t", RelationType: "can_feed",
		Confidence: 0.9, Method: "llm_ontology_match", Accepted: true,
	}
	out := m.ToDict()
	if out["relation_type"] != "can_feed" || out["confidence"] != 0.9 || out["accepted"] != true {
		t.Fatalf("out=%v", out)
	}
	reasons, ok := out["reasons"].([]string)
	if !ok || len(reasons) != 0 {
		t.Fatalf("reasons 默认空列表: %v", out["reasons"])
	}
	if _, ok := out["supporting_fields"].(map[string]any); !ok {
		t.Fatalf("supporting_fields 默认空字典: %v", out["supporting_fields"])
	}
	if _, ok := out["diagnostics"].([]string); !ok {
		t.Fatalf("diagnostics 默认空列表: %v", out["diagnostics"])
	}
	if _, ok := out["raw"].(map[string]any); !ok {
		t.Fatalf("raw 默认空字典: %v", out["raw"])
	}
}

// TestRelationCandidate_ToDict 默认空集合
func TestRelationCandidate_ToDict(t *testing.T) {
	c := &RelationCandidate{SourceID: "s", TargetID: "t", Priority: "high"}
	out := c.ToDict()
	if out["candidate_id"] != "s->t" || out["priority"] != "high" {
		t.Fatalf("out=%v", out)
	}
	if _, ok := out["relation_hints"].([]string); !ok {
		t.Fatalf("relation_hints 默认空列表")
	}
	if _, ok := out["candidate_methods"].([]string); !ok {
		t.Fatalf("candidate_methods 默认空列表")
	}
	if _, ok := out["evidence"].(map[string]any); !ok {
		t.Fatalf("evidence 默认空字典")
	}
}

// TestGraphEdge_ToDict 默认空证据
func TestGraphEdge_ToDict(t *testing.T) {
	e := NewGraphEdge("a", "b", "can_feed")
	out := e.ToDict()
	if _, ok := out["evidence"].(map[string]any); !ok {
		t.Fatalf("evidence 默认空字典: %v", out["evidence"])
	}
	if out["confidence"] != 1.0 || out["method"] != "deterministic" {
		t.Fatalf("out=%v", out)
	}
}

// TestSkillGraph_ToDict 节点边遍历
func TestSkillGraph_ToDict(t *testing.T) {
	g := &SkillGraph{
		Nodes: []GraphNode{NewGraphNode("n1", "skill", "l1")},
		Edges: []GraphEdge{NewGraphEdge("n1", "n2", "can_feed")},
	}
	out := g.ToDict()
	nodes := out["nodes"].([]map[string]any)
	edges := out["edges"].([]map[string]any)
	if len(nodes) != 1 || len(edges) != 1 {
		t.Fatalf("out=%v", out)
	}
}

// TestGraphLookup_ToDict 七索引键名
func TestGraphLookup_ToDict(t *testing.T) {
	l := &GraphLookup{
		ByOutput:           map[string][]string{"o": {"a"}},
		ByInput:            map[string][]string{},
		ByDataType:         map[string][]string{},
		Neighbors:          map[string][]string{},
		UpstreamByInput:    map[string][]string{},
		DownstreamByOutput: map[string][]string{},
		ByTextTerm:         map[string][]string{},
	}
	out := l.ToDict()
	for _, key := range []string{"by_output", "by_input", "by_data_type", "neighbors", "upstream_by_input", "downstream_by_output", "by_text_term"} {
		if _, ok := out[key]; !ok {
			t.Fatalf("缺索引键 %s: %v", key, out)
		}
	}
}

// TestSkillRegistry_OrderedSkills 升序与消费
func TestSkillRegistry_OrderedSkills_升序(t *testing.T) {
	r := &SkillRegistry{
		Skills: map[string]fingerprint.FingerprintLike{
			"b": {ID: "b"}, "a": {ID: "a"}, "c": {ID: "c"},
		},
		Diagnostics: []GraphDiagnostic{{Stage: "s", Severity: "warn", Code: "W1", Message: "m"}},
	}
	got := r.OrderedSkills()
	if len(got) != 3 || got[0].ID != "a" || got[2].ID != "c" {
		t.Fatalf("升序不符: %v", got)
	}
	d := r.Diagnostics[0].ToDict()
	if d["capability_id"] != "" || d["stage"] != "s" {
		t.Fatalf("diagnostic=%v", d)
	}
}

// TestGraphConstructionResult 字段持有
func TestGraphConstructionResult(t *testing.T) {
	r := GraphConstructionResult{
		Manifest:    *NewBuildManifest(),
		Skills:      []fingerprint.FingerprintLike{{ID: "a"}},
		Candidates:  []RelationCandidate{{SourceID: "a", TargetID: "b"}},
		LLMMatches:  []LLMMatch{{SourceID: "a", TargetID: "b"}},
		Graph:       SkillGraph{},
		Lookup:      GraphLookup{},
		Diagnostics: []GraphDiagnostic{},
	}
	if r.Manifest.SchemaVersion != "Orchestration-graph-v1" || len(r.Skills) != 1 {
		t.Fatalf("字段持有不符")
	}
	if !reflect.DeepEqual(r.Candidates[0].Key(), "a->b") {
		t.Fatalf("candidate key=%q", r.Candidates[0].Key())
	}
}

// TestNewBuildManifest_ToDict candidate_generation 与 llm 默认空字典
func TestNewBuildManifest_ToDict_空默认(t *testing.T) {
	m := NewBuildManifest()
	out := m.ToDict()
	if _, ok := out["candidate_generation"].(map[string]any); !ok {
		t.Fatalf("candidate_generation 默认空字典: %v", out["candidate_generation"])
	}
	if _, ok := out["llm"].(map[string]any); !ok {
		t.Fatalf("llm 默认空字典: %v", out["llm"])
	}
	if out["created_at"] == "" {
		t.Fatal("created_at 应有默认值")
	}
}
