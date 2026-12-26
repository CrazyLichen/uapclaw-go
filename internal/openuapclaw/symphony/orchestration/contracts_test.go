package orchestration

import (
	artifactstore "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/artifacts"
	"reflect"
	"testing"
)

// TestCapabilityGraph_ToDict 副本语义：修改副本不影响原视图
func TestCapabilityGraph_ToDict(t *testing.T) {
	g := CapabilityGraph{"nodes": []any{1}, "version": "v1"}
	out := g.ToDict()
	if !reflect.DeepEqual(out, map[string]any{"nodes": []any{1}, "version": "v1"}) {
		t.Fatalf("ToDict 内容不符: %v", out)
	}
	out["version"] = "v2"
	if g["version"] != "v1" {
		t.Fatalf("ToDict 应返回副本，原视图被污染")
	}
}

// TestOrchestrationProgress_EventAndDetails event 不含在 details 中
func TestOrchestrationProgress_EventAndDetails(t *testing.T) {
	p := NewOrchestrationProgress("stage_started", map[string]any{"stage": "build", "current": 3})
	if got, err := p.Event(); err != nil || got != "stage_started" {
		t.Fatalf("Event=%q err=%v", got, err)
	}
	details := p.Details()
	if _, ok := details["event"]; ok {
		t.Fatalf("details 不应包含 event 键")
	}
	if details["stage"] != "build" || details["current"] != 3 {
		t.Fatalf("details 内容不符: %v", details)
	}
}

// TestOrchestrationProgress_Event_缺键报错
func TestOrchestrationProgress_Event_缺键报错(t *testing.T) {
	p := OrchestrationProgress{}
	if _, err := p.Event(); err == nil {
		t.Fatalf("缺 event 键应报错")
	}
}

// TestGraphArtifactStatus_zero值 编解码往返
func TestGraphArtifactStatus_zero值(t *testing.T) {
	s := artifactstore.GraphArtifactStatus{}
	if s.Exists || s.Fresh || s.Building {
		t.Fatalf("零值应全 false")
	}
}
