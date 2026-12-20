package symphony

import (
	"strings"
	"testing"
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

func TestSubmitEvolution_未实装桩(t *testing.T) {
	runtime, err := NewSymphonyRuntime(t.TempDir(), nil, nil, nil, nil, nil, nil, nil, nil, "default")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.SubmitEvolution(nil, nil, "s1", "agent"); err == nil || !strings.Contains(err.Error(), "16.10") {
		t.Fatalf("err = %v", err)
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
