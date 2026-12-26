package symphony

import (
	artifactstore "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/artifacts"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/flow"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/observation"
)

func publishRuntimeTestStatic(t *testing.T, root, version string) {
	t.Helper()
	payload := map[string]any{
		"schema_version":  "1.0",
		"generated_at":    "2026-08-25T00:00:00+00:00",
		"source_snapshot": map[string]any{"snapshot_id": version},
		"capabilities": []any{
			map[string]any{"capability_id": "a", "capability_type": "skill", "name": "A", "inputs": []any{}, "outputs": []any{}},
			map[string]any{"capability_id": "b", "capability_type": "skill", "name": "B", "inputs": []any{}, "outputs": []any{}},
		},
		"nodes": []any{map[string]any{"id": "capability:a", "type": "skill"}, map[string]any{"id": "capability:b", "type": "skill"}},
		"edges": []any{
			map[string]any{"source": "capability:a", "target": "capability:b", "type": "can_feed", "confidence": 0.8},
		},
		"lookup":                map[string]any{},
		"capability_hashes":     map[string]any{"skill:a": "content-a-" + version, "skill:b": "content-b"},
		"graph_identity_hashes": map[string]any{"skill:a": "graph-a-" + version, "skill:b": "graph-b"},
		"build_protocol_hash":   "protocol-v1",
	}
	if _, err := artifactstore.NewGraphArtifactStore(root).Publish(payload, version); err != nil {
		t.Fatalf("publish static graph: %v", err)
	}
}

func validExecutionGraph() map[string]any {
	return map[string]any{
		"outcome":  "success",
		"query":    "做海报",
		"trace_id": "tr1",
		"graph": map[string]any{
			"id":       "g1",
			"type":     "execution_graph",
			"directed": true,
			"nodes": map[string]any{
				"a": map[string]any{"label": "skill", "metadata": map[string]any{"capability_type": "skill", "version": "1.0.0", "skill_type": "skill"}},
				"b": map[string]any{"label": "skill", "metadata": map[string]any{"capability_type": "skill", "version": "1.0.0", "skill_type": "skill"}},
			},
			"edges": []any{
				map[string]any{"source": "a", "target": "b", "relation": "can_feed", "metadata": map[string]any{"success": true}},
			},
		},
		"graph_snapshot": map[string]string{"static_revision": "1", "observation_revision": "observation-v0"},
	}
}

func TestNewSymphonyRuntime_空ScopeID报错(t *testing.T) {
	_, err := NewSymphonyRuntime(t.TempDir(), nil, nil, nil, nil, nil, nil, nil, nil, "  ")
	if err == nil || err.Error() != "graph_scope_id must be non-empty" {
		t.Fatalf("err = %v", err)
	}
}

func TestNewSymphonyRuntime_构造与入口暴露(t *testing.T) {
	root := t.TempDir()
	runtime, err := NewSymphonyRuntime(root, nil, nil, nil, nil, nil, nil, nil, nil, "default")
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GraphEngine == nil || runtime.Orchestration() == nil {
		t.Fatal("engine/orchestration 应组装")
	}
	if runtime.GraphScopeID != "default" {
		t.Fatalf("scope = %q", runtime.GraphScopeID)
	}
	if err := runtime.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := runtime.Aclose(); err != nil {
		t.Fatalf("Aclose: %v", err)
	}
}

func TestSubmitEvolution_坏输入三态(t *testing.T) {
	runtime, err := NewSymphonyRuntime(t.TempDir(), nil, nil, nil, nil, nil, nil, nil, nil, "default")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.SubmitEvolution(nil, nil, "s1", "agent"); err == nil || err.Error() != "execution_graph.graph must be an object" {
		t.Fatalf("err = %v", err)
	}
	_, err = runtime.SubmitEvolution(nil, map[string]any{"graph": map[string]any{}}, "s1", "agent")
	if err == nil || err.Error() != "execution_graph.graph.id must be non-empty" {
		t.Fatalf("err = %v", err)
	}
	_, err = runtime.SubmitEvolution(nil, map[string]any{"graph": map[string]any{"id": "g1"}}, "s1", "agent")
	if err == nil || err.Error() != "invoke-start graph snapshot is required" {
		t.Fatalf("err = %v", err)
	}
	_, err = runtime.SubmitEvolution(nil, map[string]any{
		"graph": map[string]any{"id": "g1"}, "graph_snapshot": map[string]string{"static_revision": "1"},
	}, "s1", "mode")
	if err == nil || err.Error() != "capture_mode must be agent or team" {
		t.Fatalf("err = %v", err)
	}
}

func TestSubmitEvolution_真实观测与flow投影(t *testing.T) {
	root := t.TempDir()
	publishRuntimeTestStatic(t, root, "1")
	flowEngine := flow.NewSymphonyFlowEngine(t.TempDir(), nil, nil, nil, nil, flow.NewPackageReviewGate(nil), nil)
	runtime, err := NewSymphonyRuntime(root, nil, nil, nil, nil, nil, nil, nil, nil, "default")
	if err != nil {
		t.Fatal(err)
	}
	runtime.FlowEngine = flowEngine
	execution := validExecutionGraph()
	result, err := runtime.SubmitEvolution(nil, execution, "s1", "team")
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if result.GraphReceipt == nil || result.GraphReceipt.Status != "accepted" {
		t.Fatalf("真实观测 receipt 应 accepted: %+v", result.GraphReceipt)
	}
	// 原图 skill_type 未被剥离（canonical 保持不动，副本剥离）
	if _, has := execution["graph"].(map[string]any)["nodes"].(map[string]any)["a"].(map[string]any)["metadata"].(map[string]any)["skill_type"]; !has {
		t.Fatalf("原图 skill_type 应保留（deepcopy 副本语义）")
	}
	// 解析并提交输入校验：typed 输入截断标志与元数据剥离
	input, err := runtime.buildGraphEvolutionInput(nil, execution, "s1", "agent")
	if err != nil {
		t.Fatalf("build input: %v", err)
	}
	if input.Trace.Truncated || input.Trace.SessionID != "s1" || input.Task.Outcome.Label != observation.TaskOutcomeVerifiedSuccess {
		t.Fatalf("input = %+v", input)
	}
	for _, node := range input.ExecutionGraph.Nodes {
		if _, exists := node.Metadata["skill_type"]; exists {
			t.Fatalf("skill_type 应剥离: %v", node.Metadata)
		}
	}
	failed := map[string]any{
		"outcome": "failed",
		"query":   "做海报",
		"graph": map[string]any{
			"id": "g2", "type": "execution_graph", "directed": true,
			"nodes": map[string]any{
				"a": map[string]any{"label": "skill", "metadata": map[string]any{"capability_type": "skill", "version": "1.0.0"}},
				"b": map[string]any{"label": "skill", "metadata": map[string]any{"capability_type": "skill", "version": "1.0.0"}},
			},
			"edges": []any{map[string]any{"source": "a", "target": "b", "metadata": map[string]any{"success": true}}},
		},
		"graph_snapshot": map[string]string{"static_revision": "1", "observation_revision": "observation-v0"},
	}
	result2, err := runtime.SubmitEvolution(nil, failed, "s1", "agent")
	if err != nil || result2.GraphReceipt == nil || len(result2.NewCandidates) != 0 {
		t.Fatalf("失败图不投影: %+v %v", result2, err)
	}
	truncatedExecution := validExecutionGraph()
	truncatedExecution["graph"].(map[string]any)["id"] = "g3"
	truncatedExecution["quality_flags"] = []any{"truncated_trace"}
	result3, err := runtime.SubmitEvolution(nil, truncatedExecution, "s1", "agent")
	if err != nil || result3.GraphReceipt == nil || result3.GraphReceipt.Status != "audit_only" {
		t.Fatalf("truncated receipt = %+v err=%v", result3, err)
	}
	if err := runtime.Aclose(); err != nil {
		t.Fatalf("Aclose: %v", err)
	}
}

func TestCaptureGraphSnapshot_真实三Revision(t *testing.T) {
	root := t.TempDir()
	runtime, err := NewSymphonyRuntime(root, nil, nil, nil, nil, nil, nil, nil, nil, "default")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.CaptureGraphSnapshot(); err == nil {
		t.Fatal("无静态图应报错")
	}
	publishRuntimeTestStatic(t, root, "1")
	snapshot, err := runtime.CaptureGraphSnapshot()
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if snapshot["static_revision"] != "1" || snapshot["observation_revision"] == "" || snapshot["merged_revision"] == "" {
		t.Fatalf("snapshot = %v", snapshot)
	}
	if err := runtime.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestSuccessfulExecutionGraph_投影(t *testing.T) {
	if successfulExecutionGraph(map[string]any{"outcome": "failed"}) != nil {
		t.Fatal("非 success 应 nil")
	}
	if successfulExecutionGraph(map[string]any{
		"outcome": "success",
		"graph":   map[string]any{"nodes": map[string]any{"a": map[string]any{}}, "edges": []any{}},
	}) != nil {
		t.Fatal("无成功边应 nil")
	}
	projected := successfulExecutionGraph(map[string]any{
		"outcome": "success",
		"query":   "q",
		"graph": map[string]any{
			"nodes": map[string]any{"a": map[string]any{"id": "a"}, "b": map[string]any{"id": "b"}, "c": map[string]any{}},
			"edges": []any{
				map[string]any{"source": "a", "target": "b", "metadata": map[string]any{"success": true}},
				map[string]any{"source": "a", "target": "c", "metadata": map[string]any{"success": false}},
			},
		},
	})
	if projected == nil {
		t.Fatal("应投影")
	}
	graph := projected["graph"].(map[string]any)
	if len(graph["edges"].([]any)) != 1 {
		t.Fatalf("edges = %v", graph["edges"])
	}
	if len(graph["nodes"].(map[string]any)) != 2 {
		t.Fatalf("nodes = %v", graph["nodes"])
	}
	if projected["query"] != "q" {
		t.Fatal("外层字段保留")
	}
}

func TestTaskOutcome_三态(t *testing.T) {
	if taskOutcome(map[string]any{"outcome": "success"}).Label != observation.TaskOutcomeVerifiedSuccess {
		t.Fatal("success")
	}
	out := taskOutcome(map[string]any{"outcome": "failed"})
	if out.Label != observation.TaskOutcomeVerifiedFailure || out.FailureDomain == nil || *out.FailureDomain != observation.FailureDomainUnknown {
		t.Fatalf("failed = %+v", out)
	}
	if taskOutcome(map[string]any{}).Label != observation.TaskOutcomePartial {
		t.Fatal("空 partial")
	}
}
