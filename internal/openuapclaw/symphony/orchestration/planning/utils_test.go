package planning

import (
	"testing"
)

func TestSkillID_前缀剥离(t *testing.T) {
	cases := map[string]string{"skill:a": "a", "capability:b": "b", "a": "a", "": ""}
	for in, want := range cases {
		if got := SkillID(in); got != want {
			t.Fatalf("SkillID(%q)=%q want %q", in, got, want)
		}
	}
}

func TestClamp(t *testing.T) {
	cases := map[float64]float64{-0.5: 0, 0.3: 0.3, 2: 1}
	for in, want := range cases {
		if got := Clamp(in); got != want {
			t.Fatalf("Clamp(%v)=%v want %v", in, got, want)
		}
	}
}

func TestEvolutionEdgeKey(t *testing.T) {
	if got := EvolutionEdgeKey("a", "b", CANFeed); got != "a->b:can_feed" {
		t.Fatalf("EvolutionEdgeKey = %q", got)
	}
}

func TestSkillPayload_Description截断(t *testing.T) {
	long := make([]rune, 801)
	for i := range long {
		long[i] = '字'
	}
	// 对齐 utils.py:24：id/name 保留原值（不剥前缀），description 截 800
	p := SkillPayload(map[string]any{"id": "skill:a", "name": "A", "description": string(long)})
	if p["id"] != "skill:a" || len([]rune(p["description"].(string))) != 800 {
		t.Fatalf("SkillPayload = %v", p)
	}
	// 无名回落 id 原值
	p2 := SkillPayload(map[string]any{"id": "skill:b"})
	if p2["name"] != "skill:b" {
		t.Fatalf("name 回落 = %v", p2["name"])
	}
}

func TestEligibleCanFeedEdges_三条件过滤与排序(t *testing.T) {
	edges := []map[string]any{
		{"type": "can_feed", "source": "skill:a", "target": "skill:b", "confidence": 0.8},
		{"type": "can_feed", "source": "skill:a", "target": "skill:c", "confidence": 0.9},
		{"type": "other", "source": "skill:a", "target": "skill:b", "confidence": 1.0},
		{"type": "can_feed", "source": "skill:a", "target": "skill:ghost", "confidence": 1.0},
		{"type": "can_feed", "source": "skill:a", "target": "skill:d", "confidence": 0.5},
	}
	got := EligibleCanFeedEdges(edges, map[string]bool{"a": true, "b": true, "c": true, "d": true}, 0.7)
	if len(got) != 2 {
		t.Fatalf("应过滤剩 2 条: %v", got)
	}
	if SkillID(got[0]["target"]) != "c" || SkillID(got[1]["target"]) != "b" {
		t.Fatalf("排序错误: %v", got)
	}
}

func TestNormalizeKnownSkillIDs(t *testing.T) {
	known := map[string]bool{"a": true, "b": true}
	if got := NormalizeKnownSkillIDs(nil, known); got != nil {
		t.Fatalf("nil 应返回 nil: %v", got)
	}
	if got := NormalizeKnownSkillIDs([]string{"ghost"}, known); got != nil {
		t.Fatalf("空结果应返回 nil: %v", got)
	}
	got := NormalizeKnownSkillIDs([]string{"b", "ghost", "a", "b", ""}, known)
	if len(got) != 2 || got[0] != "b" || got[1] != "a" {
		t.Fatalf("NormalizeKnownSkillIDs = %v", got)
	}
}
