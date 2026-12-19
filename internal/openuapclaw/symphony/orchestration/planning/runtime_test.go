package planning

import (
	"math"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/observation"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration"
)

// runtimeArtifacts 两技能 a→b can_feed 0.9 的最小工件（另含孤立技能 c 供 runtime-only 边端点）。
func runtimeArtifacts() *orchestration.GraphArtifacts {
	return &orchestration.GraphArtifacts{
		Skills: []map[string]any{
			{"id": "a", "name": "A"},
			{"id": "b", "name": "B"},
			{"id": "c", "name": "C"},
		},
		Graph: map[string]any{"edges": []any{
			map[string]any{"type": "can_feed", "source": "skill:a", "target": "skill:b", "confidence": 0.9},
		}},
	}
}

func overlayEdge(overrides map[string]any) map[string]any {
	base := map[string]any{
		"identity_schema": observation.PointEdgeIdentitySchema,
		"source_id":       "skill:a",
		"target_id":       "skill:b",
		"relation_type":   "can_feed",
		"binding_status":  "active_static",
		"runtime_weight":  1.5,
		"attempt_count":   2,
		"success_count":   2,
	}
	for key, value := range overrides {
		base[key] = value
	}
	return base
}

func TestRuntimeEdgeResolver_静态直通(t *testing.T) {
	r := NewRuntimeEdgeResolver(runtimeArtifacts(), 0.7, []string{"a"}, map[string]any{}, "")
	edges := r.Resolve()
	if len(edges) != 1 {
		t.Fatalf("应 1 条边: %v", edges)
	}
	if _, exists := edges[0]["runtime_only"]; exists {
		t.Fatalf("无 overlay 不应带 runtime_only: %v", edges[0])
	}
	if r.Summary()["applied_edges"] != 0 {
		t.Fatalf("summary = %v", r.Summary())
	}
}

func TestRuntimeEdgeResolver_ActiveStatic合并(t *testing.T) {
	overlay := map[string]any{"edges": map[string]any{"e1": overlayEdge(nil)}}
	r := NewRuntimeEdgeResolver(runtimeArtifacts(), 0.7, []string{"a"}, overlay, "")
	edges := r.Resolve()
	e := edges[0]
	if pyFloat(e["runtime_weight"]) != 1.5 {
		t.Fatalf("runtime_weight = %v", e["runtime_weight"])
	}
	if math.Abs(pyFloat(e["effective_weight"])-0.9*1.5) > 1e-9 {
		t.Fatalf("effective_weight = %v", e["effective_weight"])
	}
	if _, ok := e["runtime_evidence"]; !ok {
		t.Fatal("应带 runtime_evidence")
	}
	if r.Summary()["applied_edges"] != 1 {
		t.Fatalf("summary = %v", r.Summary())
	}
}

func TestRuntimeEdgeResolver_RuntimeOnlyLaplace(t *testing.T) {
	// runtime-only：端点 a→c（无同 relation 静态边才新增，runtime.py:89 匹配静态边即跳过）
	overlay := map[string]any{"edges": map[string]any{
		"e1": overlayEdge(map[string]any{"binding_status": "active_runtime_only", "runtime_only": true, "attempt_count": 2, "success_count": 2, "target_id": "skill:c"}),
	}}
	r := NewRuntimeEdgeResolver(runtimeArtifacts(), 0.7, []string{"a"}, overlay, "")
	edges := r.Resolve()
	if len(edges) != 2 {
		t.Fatalf("应新增 runtime-only 边: %v", edges)
	}
	var ro map[string]any
	for _, edge := range edges {
		if v, exists := edge["runtime_only"]; exists && v == true {
			ro = edge
		}
	}
	if ro == nil {
		t.Fatal("缺 runtime_only 边")
	}
	if math.Abs(pyFloat(ro["confidence"])-0.75) > 1e-9 {
		t.Fatalf("Laplace 置信度 = %v", ro["confidence"])
	}
	if ro["method"] != "runtime_observed" {
		t.Fatalf("method = %v", ro["method"])
	}
	if r.Summary()["runtime_only_edges"] != 1 {
		t.Fatalf("summary = %v", r.Summary())
	}
}

func TestRuntimeEdgeResolver_Legacy资格(t *testing.T) {
	// legacy：无 binding_status + runtime_only=true + success>=2 + failure==0，端点 a→c
	overlay := map[string]any{"edges": map[string]any{
		"e1": overlayEdge(map[string]any{"binding_status": "", "runtime_only": true, "attempt_count": 2, "success_count": 2, "target_id": "skill:c"}),
	}}
	r := NewRuntimeEdgeResolver(runtimeArtifacts(), 0.7, []string{"a"}, overlay, "")
	edges := r.Resolve()
	count := 0
	for _, edge := range edges {
		if v, exists := edge["runtime_only"]; exists && v == true {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("legacy 应走 runtime-only: %v", edges)
	}
}

func TestRuntimeEdgeResolver_相关性两判据(t *testing.T) {
	// identity_schema 不符 → 丢弃（等效于静态直通且 applied=0）
	overlay := map[string]any{"edges": map[string]any{"e1": overlayEdge(map[string]any{"identity_schema": "wrong"})}}
	r := NewRuntimeEdgeResolver(runtimeArtifacts(), 0.7, []string{"a"}, overlay, "")
	_ = r.Resolve()
	if r.Summary()["applied_edges"] != 0 {
		t.Fatalf("schema 不符应丢弃: %v", r.Summary())
	}
	// 端点不触及候选且无簇 → 丢弃
	overlay2 := map[string]any{"edges": map[string]any{"e1": overlayEdge(map[string]any{"source_id": "skill:x", "target_id": "skill:y"})}}
	r2 := NewRuntimeEdgeResolver(runtimeArtifacts(), 0.7, []string{"a"}, overlay2, "")
	_ = r2.Resolve()
	if r2.Summary()["applied_edges"] != 0 {
		t.Fatalf("不相关应丢弃: %v", r2.Summary())
	}
	// 簇命中 → 相关
	overlay3 := map[string]any{"edges": map[string]any{"e1": overlayEdge(map[string]any{"task_cluster_ids": []any{"c1"}})}}
	r3 := NewRuntimeEdgeResolver(runtimeArtifacts(), 0.7, []string{}, overlay3, "c1")
	_ = r3.Resolve()
	if r3.Summary()["applied_edges"] != 1 {
		t.Fatalf("簇命中应相关: %v", r3.Summary())
	}
}

func TestRuntimeEdgeResolver_排序按权重(t *testing.T) {
	art := runtimeArtifacts()
	art.Graph["edges"] = []any{
		map[string]any{"type": "can_feed", "source": "skill:a", "target": "skill:b", "confidence": 0.8},
		map[string]any{"type": "can_feed", "source": "skill:a", "target": "skill:b", "confidence": 0.95},
	}
	r := NewRuntimeEdgeResolver(art, 0.7, nil, map[string]any{}, "")
	edges := r.Resolve()
	if pyFloat(edges[0]["confidence"]) != 0.95 {
		t.Fatalf("高置信应在前: %v", edges)
	}
}

func TestEdgeWeight(t *testing.T) {
	if EdgeWeight(map[string]any{"effective_weight": 1.2, "confidence": 0.5}) != 1.2 {
		t.Fatal("effective_weight 优先")
	}
	if EdgeWeight(map[string]any{"confidence": 0.5}) != 0.5 {
		t.Fatal("回落 confidence")
	}
	if EdgeWeight(map[string]any{}) != 0 {
		t.Fatal("全缺回 0")
	}
}

func TestBoundedRuntimeWeight_坏值回1(t *testing.T) {
	if boundedRuntimeWeight(map[string]any{"runtime_adjustment": "bad"}) != 1.0 {
		t.Fatal("坏值应回 1.0")
	}
	if boundedRuntimeWeight(map[string]any{"runtime_weight": 3.0}) != 2 {
		t.Fatal("上钳 2")
	}
	if boundedRuntimeWeight(map[string]any{"runtime_adjustment": -1.5}) != 0 {
		t.Fatal("下钳 0")
	}
}
