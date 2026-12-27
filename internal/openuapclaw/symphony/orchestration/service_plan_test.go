package orchestration

import (
	"context"
	artifactstore "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/artifacts"
	"strings"
	"testing"
)

// publishPlanFixture 落盘最小图谱（a→b can_feed 0.9）。
func publishPlanFixture(t *testing.T, root string) {
	t.Helper()
	payload := map[string]any{
		"schema_version":  "1.0",
		"generated_at":    "2026-12-19T00:00:00Z",
		"source_snapshot": map[string]any{"sha256": "x"},
		"capabilities": []any{
			map[string]any{"id": "a", "name": "A", "type": "skill", "inputs": []any{}, "outputs": []any{map[string]any{"name": "report", "type": "text"}}},
			map[string]any{"id": "b", "name": "B", "type": "skill", "inputs": []any{map[string]any{"name": "report", "type": "text", "required": true}}, "outputs": []any{}},
		},
		"nodes":  []any{},
		"edges":  []any{map[string]any{"type": "can_feed", "source": "skill:a", "target": "skill:b", "confidence": 0.9}},
		"lookup": map[string]any{},
	}
	store := artifactstore.NewGraphArtifactStore(root)
	if _, err := store.Publish(payload, "v1"); err != nil {
		t.Fatalf("publish 失败: %v", err)
	}
}

// planReadyContent fast planner ready 计划响应。
const planReadyContent = `{"title":"t","status":"ready","reason":"r","steps":[{"skill_id":"skill:a"},{"skill_id":"skill:b"}],"can_feed_edges":[{"source_id":"skill:a","target_id":"skill:b","reason":"chain"}]}`

func TestServicePlan_Fast全链与事件(t *testing.T) {
	root := t.TempDir()
	publishPlanFixture(t, root)
	events := []string{}
	service, err := NewOrchestrationService(ServiceParams{
		GraphArtifactRoot:  root,
		CapabilityProvider: nil,
		Model:              mustServiceModel(planReadyContent),
		Config:             mustPlanConfig(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	result, planErr := service.Plan(context.Background(), "q", nil, "cn", nil, nil, nil, "", nil, "", "fast", func(item OrchestrationProgress) any {
		events = append(events, item["event"].(string))
		return nil
	})
	if planErr != nil {
		t.Fatal(planErr)
	}
	graph := result["planned_graph"].(map[string]any)["graph"].(map[string]any)
	if graph["type"] != "planned_graph" || graph["directed"] != true {
		t.Fatalf("graph = %v", graph)
	}
	if len(graph["nodes"].(map[string]any)) != 2 {
		t.Fatalf("nodes = %v", graph["nodes"])
	}
	metadata := graph["metadata"].(map[string]any)
	if metadata["status"] != "ready" {
		t.Fatalf("metadata = %v", metadata)
	}
	if len(events) != 2 || events[0] != "plan_started" || events[1] != "plan_completed" {
		t.Fatalf("events = %v", events)
	}
	if result["planned_graph"].(map[string]any)["graph"].(map[string]any)["id"] == "" {
		t.Fatal("plan_id 应注入 graph.id")
	}
}

func mustPlanConfig(t *testing.T) *OrchestrationConfig {
	t.Helper()
	config, err := DefaultOrchestrationConfig()
	if err != nil {
		t.Fatal(err)
	}
	return config
}

func TestServicePlan_Planner失败透传(t *testing.T) {
	root := t.TempDir()
	publishPlanFixture(t, root)
	service, err := NewOrchestrationService(ServiceParams{
		GraphArtifactRoot:  root,
		CapabilityProvider: nil,
		Model:              mustServiceModel(`{"status":"ready","steps":[{"skill_id":"skill:ghost"}]}`),
		Config:             mustPlanConfig(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, planErr := service.Plan(context.Background(), "q", nil, "cn", nil, nil, nil, "", nil, "", "fast", nil)
	if planErr == nil || !strings.Contains(planErr.Error(), "Symphony planning failed: Fast planner selected unknown skill IDs") {
		t.Fatalf("err = %v", planErr)
	}
}

func TestServicePlan_Mode非法(t *testing.T) {
	root := t.TempDir()
	publishPlanFixture(t, root)
	service, err := NewOrchestrationService(ServiceParams{
		GraphArtifactRoot: root,
		Model:             mustServiceModel(planReadyContent),
		Config:            mustPlanConfig(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, planErr := service.Plan(context.Background(), "q", nil, "cn", nil, nil, nil, "", nil, "", "xx", nil)
	if planErr == nil || planErr.Error() != "Unsupported orchestration mode: xx" {
		t.Fatalf("err = %v", planErr)
	}
}

func TestServicePlan_Candidate归一唯一名兜底(t *testing.T) {
	root := t.TempDir()
	publishPlanFixture(t, root)
	service, err := NewOrchestrationService(ServiceParams{
		GraphArtifactRoot: root,
		Model:             mustServiceModel(planReadyContent),
		Config:            mustPlanConfig(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	// "A" 是唯一名 → 归一到 id "a"
	result, planErr := service.Plan(context.Background(), "q", []string{"A"}, "cn", nil, nil, nil, "", nil, "", "fast", nil)
	if planErr != nil {
		t.Fatal(planErr)
	}
	if result == nil {
		t.Fatal("应成功")
	}
	// 归一失败的短名单 → fallback_reason 记录但不阻断（空名单 → planner 全量）
}

func TestServicePlan_DynamicOverlay门(t *testing.T) {
	root := t.TempDir()
	publishPlanFixture(t, root)
	service, err := NewOrchestrationService(ServiceParams{
		GraphArtifactRoot: root,
		Model:             mustServiceModel(planReadyContent),
		Config:            mustPlanConfig(t), // dynamic_graph_enabled=false
	})
	if err != nil {
		t.Fatal(err)
	}
	// overlay 传入但开关关 → 不生效（计划仍成功，overlay 不会被使用）
	overlay := map[string]any{"edges": map[string]any{"e1": map[string]any{}}}
	result, planErr := service.Plan(context.Background(), "q", nil, "cn", nil, nil, overlay, "", nil, "", "fast", nil)
	if planErr != nil {
		t.Fatal(planErr)
	}
	if result == nil {
		t.Fatal("应成功")
	}
}

func TestServicePlan_GraphSnapshot注入(t *testing.T) {
	root := t.TempDir()
	publishPlanFixture(t, root)
	service, err := NewOrchestrationService(ServiceParams{
		GraphArtifactRoot: root,
		Model:             mustServiceModel(planReadyContent),
		Config:            mustPlanConfig(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	snapshot := map[string]any{"static_revision": "r1"}
	result, planErr := service.Plan(context.Background(), "q", nil, "cn", nil, nil, nil, "", snapshot, "", "fast", nil)
	if planErr != nil {
		t.Fatal(planErr)
	}
	plannedGraph := result["planned_graph"].(map[string]any)
	if plannedGraph["graph_snapshot"].(map[string]any)["static_revision"] != "r1" {
		t.Fatalf("graph_snapshot = %v", plannedGraph["graph_snapshot"])
	}
}

func TestServicePlan_NeedsInput计划(t *testing.T) {
	root := t.TempDir()
	// 独立技能 c（required 输入无供体）
	payload := map[string]any{
		"schema_version":  "1.0",
		"generated_at":    "2026-12-19T00:00:00Z",
		"source_snapshot": map[string]any{"sha256": "x"},
		"capabilities": []any{
			map[string]any{"id": "c", "name": "C", "type": "skill", "inputs": []any{map[string]any{"name": "target", "type": "unknown", "required": true}}, "outputs": []any{}},
		},
		"nodes":  []any{},
		"edges":  []any{},
		"lookup": map[string]any{},
	}
	store := artifactstore.NewGraphArtifactStore(root)
	if _, err := store.Publish(payload, "v1"); err != nil {
		t.Fatal(err)
	}
	content := `{"title":"t","status":"needs_input","reason":"r","steps":[{"skill_id":"skill:c"}],"missing_inputs":[{"skill_id":"skill:c","name":"target","reason":"needed"}]}`
	service, err := NewOrchestrationService(ServiceParams{
		GraphArtifactRoot: root,
		Model:             mustServiceModel(content),
		Config:            mustPlanConfig(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	result, planErr := service.Plan(context.Background(), "q", nil, "cn", nil, nil, nil, "", nil, "", "fast", nil)
	if planErr != nil {
		t.Fatal(planErr)
	}
	graph := result["planned_graph"].(map[string]any)["graph"].(map[string]any)
	metadata := graph["metadata"].(map[string]any)
	if metadata["status"] != "needs_input" {
		t.Fatalf("metadata = %v", metadata)
	}
	if missing, ok := metadata["missing_inputs"].([]string); !ok || len(missing) != 1 || missing[0] != "target" {
		t.Fatalf("missing_inputs = %v", metadata["missing_inputs"])
	}
}
