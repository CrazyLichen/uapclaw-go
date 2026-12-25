package symphony

import (
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/flow"
)

func TestNewSymphonyRuntime_空ScopeID报错(t *testing.T) {
	_, err := NewSymphonyRuntime(t.TempDir(), nil, nil, nil, nil, nil, nil, nil, nil, "  ")
	if err == nil || !strings.Contains(err.Error(), "graph_scope_id must be non-empty") {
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
	// close：Flow nil → engine.Close no-op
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
	// graph 缺失
	if _, err := runtime.SubmitEvolution(nil, nil, "s1", "agent"); err == nil || err.Error() != "execution_graph.graph must be an object" {
		t.Fatalf("err = %v", err)
	}
	// graph.id 空
	_, err = runtime.SubmitEvolution(nil, map[string]any{"graph": map[string]any{}}, "s1", "agent")
	if err == nil || err.Error() != "execution_graph.graph.id must be non-empty" {
		t.Fatalf("err = %v", err)
	}
	// snapshot 缺失
	_, err = runtime.SubmitEvolution(nil, map[string]any{
		"graph": map[string]any{"id": "g1"},
	}, "s1", "agent")
	if err == nil || err.Error() != "invoke-start graph snapshot is required" {
		t.Fatalf("err = %v", err)
	}
	// capture_mode 非法
	_, err = runtime.SubmitEvolution(nil, map[string]any{
		"graph": map[string]any{"id": "g1"}, "graph_snapshot": map[string]string{"static_revision": "1"},
	}, "s1", "mode")
	if err == nil || err.Error() != "capture_mode must be agent or team" {
		t.Fatalf("err = %v", err)
	}
}

func TestSubmitEvolution_受理降级后flow投影(t *testing.T) {
	flowEngine := flow.NewSymphonyFlowEngine(t.TempDir(), nil, nil, nil, nil, flow.NewPackageReviewGate(nil), nil)
	runtime, err := NewSymphonyRuntime(t.TempDir(), nil, nil, nil, nil, nil, nil, nil, nil, "default")
	if err != nil {
		t.Fatal(err)
	}
	runtime.FlowEngine = flowEngine
	execution := map[string]any{
		"outcome":  "success",
		"query":    "做海报",
		"trace_id": "tr1",
		"graph": map[string]any{
			"id": "g1",
			"nodes": map[string]any{
				"a": map[string]any{"metadata": map[string]any{"skill_type": "skill"}},
				"b": map[string]any{"metadata": map[string]any{}},
			},
			"edges": []any{
				map[string]any{"source": "a", "target": "b", "metadata": map[string]any{"success": true}},
			},
		},
		"graph_snapshot": map[string]string{"static_revision": "1", "observation_revision": "0"},
		"quality_flags":  []any{"truncated_trace", "partial"},
	}
	result, err := runtime.SubmitEvolution(nil, execution, "s1", "team")
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if result.GraphReceipt == nil || !result.GraphReceipt.Accepted {
		t.Fatalf("受理降级 receipt 应 Accepted=true: %+v", result.GraphReceipt)
	}
	// 非 success 不投影（浅拷贝构造：deepCopyAny JSON 往返会改载形，
	// rail 真实传入是 string 载形——不模拟解码面）
	failed := map[string]any{}
	for key, value := range execution {
		failed[key] = value
	}
	failed["outcome"] = "failed"
	result2, err := runtime.SubmitEvolution(nil, failed, "s1", "agent")
	if err != nil || result2.GraphReceipt == nil || len(result2.NewCandidates) != 0 {
		t.Fatalf("失败图不投影: %+v %v", result2, err)
	}
	// 原图 skill_type 未被剥离（canonical 保持不动，副本剥离）
	if _, has := execution["graph"].(map[string]any)["nodes"].(map[string]any)["a"].(map[string]any)["metadata"].(map[string]any)["skill_type"]; !has {
		t.Fatalf("原图 skill_type 应保留（deepcopy 副本语义）")
	}
	// Aclose 含 flow 排空段
	if err := runtime.Aclose(); err != nil {
		t.Fatalf("Aclose: %v", err)
	}
}

func TestCaptureGraphSnapshot_观测桩降级(t *testing.T) {
	runtime, err := NewSymphonyRuntime(t.TempDir(), nil, nil, nil, nil, nil, nil, nil, nil, "default")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.CaptureGraphSnapshot(); err == nil || !strings.Contains(err.Error(), "16.10") {
		t.Fatalf("err = %v", err)
	}
}

func TestSuccessfulExecutionGraph_投影(t *testing.T) {
	// 非 success → nil
	if successfulExecutionGraph(map[string]any{"outcome": "failed"}) != nil {
		t.Fatal("非 success 应 nil")
	}
	// success 但无成功边 → nil
	if successfulExecutionGraph(map[string]any{
		"outcome": "success",
		"graph":   map[string]any{"nodes": map[string]any{"a": map[string]any{}}, "edges": []any{}},
	}) != nil {
		t.Fatal("无成功边应 nil")
	}
	// 成功边 → 投影保留端点节点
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
	if taskOutcome(map[string]any{"outcome": "success"})["label"] != "verified_success" {
		t.Fatal("success")
	}
	out := taskOutcome(map[string]any{"outcome": "failed"})
	if out["label"] != "verified_failure" || out["failure_domain"] != "unknown" {
		t.Fatalf("failed = %v", out)
	}
	if taskOutcome(map[string]any{})["label"] != "partial" {
		t.Fatal("空 partial")
	}
}
