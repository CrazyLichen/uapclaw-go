package observation

import (
	"reflect"
	"testing"
)

func TestPointEdgeIdentitySchema(t *testing.T) {
	if PointEdgeIdentitySchema != "symphony.point-edge.v1" {
		t.Fatalf("PointEdgeIdentitySchema = %q", PointEdgeIdentitySchema)
	}
}

func TestStableHash_确定性(t *testing.T) {
	a := StableHash(map[string]any{"b": 1, "a": "x"})
	b := StableHash(map[string]any{"a": "x", "b": 1})
	if a == "" || a != b {
		t.Fatalf("StableHash 不确定或为空: %q vs %q", a, b)
	}
}

func TestCapabilityKey(t *testing.T) {
	if got := CapabilityKey(" Skill ", "skill:demo"); got != "skill:demo" {
		t.Fatalf("CapabilityKey = %q", got)
	}
}

func TestNormalizeCapabilityID(t *testing.T) {
	cases := map[string]string{"skill:demo": "demo", "capability:s2": "s2", "": "", "plain": "plain"}
	for in, want := range cases {
		if got := NormalizeCapabilityID(in); got != want {
			t.Fatalf("NormalizeCapabilityID(%q)=%q want %q", in, got, want)
		}
	}
}

func TestNormalizePortMappings_去重排序(t *testing.T) {
	values := []map[string]any{
		{"source_output": "report", "target_input": "doc"},
		{"source_output": "doc", "target_input": "text"},
		{"source_output": "report", "target_input": "doc"}, // 重复
		{"source_output": "", "target_input": "x"},         // 缺 source 丢弃
		{"source_output": "a", "target_input": ""},         // 缺 target 丢弃
	}
	got := NormalizePortMappings(values)
	want := []map[string]string{{"source_output": "doc", "target_input": "text"}, {"source_output": "report", "target_input": "doc"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("NormalizePortMappings = %v want %v", got, want)
	}
}

func TestStaticEdgePortMappings(t *testing.T) {
	edge := map[string]any{
		"evidence": map[string]any{
			"supporting_fields": map[string]any{
				"port_mappings": []any{map[string]any{"source_output": "r", "target_input": "d"}},
			},
		},
	}
	got := StaticEdgePortMappings(edge)
	if len(got) != 1 || got[0]["source_output"] != "r" {
		t.Fatalf("StaticEdgePortMappings = %v", got)
	}
	// 无 evidence → 空元组
	if empty := StaticEdgePortMappings(map[string]any{}); len(empty) != 0 {
		t.Fatalf("空边应返回空: %v", empty)
	}
}

func TestEdgeIdentity_IdentityHash与ToDict(t *testing.T) {
	ei := &EdgeIdentity{SourceID: "a", TargetID: "b", RelationType: "can_feed", SourceContentHash: "h1", TargetContentHash: "h2"}
	d := ei.ToDict()
	if d["identity_schema"] != PointEdgeIdentitySchema || d["source_id"] != "a" {
		t.Fatalf("ToDict = %v", d)
	}
	if ei.IdentityHash() == "" || ei.IdentityHash() != (&EdgeIdentity{SourceID: "a", TargetID: "b", RelationType: "can_feed", SourceContentHash: "h1", TargetContentHash: "h2"}).IdentityHash() {
		t.Fatal("IdentityHash 不确定")
	}
}

func TestStaticGraphIndex_ValidatesNodes(t *testing.T) {
	idx := &StaticGraphIndex{Revision: "r1", CapabilityIDs: map[string]bool{"a": true, "b": true}}
	if !idx.ValidatesNodes([]string{"skill:a", "capability:b"}) {
		t.Fatal("已知节点应通过")
	}
	if idx.ValidatesNodes([]string{"a", "ghost"}) {
		t.Fatal("未知节点不应通过")
	}
}

func TestBuildStaticGraphIndex(t *testing.T) {
	payload := map[string]any{
		"capabilities": []any{
			map[string]any{"id": "skill:a", "type": "skill"},
			map[string]any{"id": "skill:b", "capability_type": "agent"},
			"bad-item",
		},
		"graph_identity_hashes": map[string]any{"skill:a": "g1", "agent:b": "g2"},
		"capability_hashes":     map[string]any{"skill:a": "c1", "agent:b": "c2"},
		"edges": []any{
			map[string]any{"source": "skill:a", "target": "skill:b", "type": "can_feed"},
			"bad-edge",
		},
	}
	idx := BuildStaticGraphIndex("rev1", payload)
	if len(idx.GraphHashByID) != 2 || idx.GraphHashByID["a"] != "g1" || idx.GraphHashByID["b"] != "g2" {
		t.Fatalf("graph_hash_by_id = %v", idx.GraphHashByID)
	}
	if idx.ContentHashByID["b"] != "c2" {
		t.Fatalf("content_hash_by_id = %v", idx.ContentHashByID)
	}
	if !idx.CapabilityIDs["a"] || !idx.CapabilityIDs["b"] || idx.CapabilityIDs["bad-item"] {
		t.Fatalf("capability_ids = %v", idx.CapabilityIDs)
	}
	if len(idx.EdgesByIdentity) != 1 || len(idx.EdgeIdentities) != 1 {
		t.Fatalf("edges_by_identity=%v edge_identities=%v", idx.EdgesByIdentity, idx.EdgeIdentities)
	}
	for _, ei := range idx.EdgeIdentities {
		if ei.RelationType != "can_feed" || ei.SourceID != "a" || ei.TargetID != "b" {
			t.Fatalf("edge identity = %+v", ei)
		}
		if _, ok := idx.EdgesByIdentity[ei.IdentityHash()]; !ok {
			t.Fatal("edges_by_identity 键应与 identity_hash 一致")
		}
	}
}
