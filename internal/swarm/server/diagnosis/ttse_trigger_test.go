package diagnosis

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime"
)

type ttseFakeRailHandle struct {
	mu           sync.Mutex
	evolve       bool
	threshold    float64
	capabilities string
	runErr       error
	snapshots    []map[string]any
}

func (f *ttseFakeRailHandle) EvolveEnabled() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.evolve
}

func (f *ttseFakeRailHandle) SuccessThreshold() float64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.threshold
}

func (f *ttseFakeRailHandle) LastCapabilities() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.capabilities
}

func (f *ttseFakeRailHandle) RunTTSEInduction(_ context.Context, snapshot map[string]any) error {
	f.mu.Lock()
	f.snapshots = append(f.snapshots, snapshot)
	err := f.runErr
	f.mu.Unlock()
	return err
}

func TestTriggerTtseInduction_协议错误与不可用(t *testing.T) {
	ctx := context.Background()
	// BAD_REQUEST
	resp := TriggerTtseInduction(ctx, nil, "web", "s", nil, nil, nil)
	if resp["ok"] != false || resp["code"] != "BAD_REQUEST" {
		t.Fatalf("空 signals 响应异常: %v", resp)
	}
	// TTSE_NOT_SUPPORTED
	resp = TriggerTtseInduction(ctx, nil, "web", "s", []map[string]any{{"id": "a"}}, func(string) bool { return false }, nil)
	if resp["ok"] != false || resp["code"] != "TTSE_NOT_SUPPORTED" {
		t.Fatalf("模式不支持响应异常: %v", resp)
	}
	// rail nil → TTSE_UNAVAILABLE
	resp = TriggerTtseInduction(ctx, nil, "web", "s", []map[string]any{{"id": "a"}}, nil,
		func(context.Context, *runtime.UapClawSwarm, string) TTSERailHandle { return nil })
	if resp["ok"] != false || resp["code"] != "TTSE_UNAVAILABLE" {
		t.Fatalf("无 rail 应 TTSE_UNAVAILABLE: %v", resp)
	}
	// evolve disabled → TTSE_UNAVAILABLE
	rail := &ttseFakeRailHandle{evolve: false, threshold: 0.8}
	resp = TriggerTtseInduction(ctx, nil, "web", "s", []map[string]any{{"id": "a"}}, nil,
		func(context.Context, *runtime.UapClawSwarm, string) TTSERailHandle { return rail })
	if resp["ok"] != false || resp["code"] != "TTSE_UNAVAILABLE" {
		t.Fatalf("evolve 关闭应 TTSE_UNAVAILABLE: %v", resp)
	}
}

func TestTriggerTtseInduction_信号与后台归纳(t *testing.T) {
	rail := &ttseFakeRailHandle{evolve: true, threshold: 0.8, capabilities: "caps-from-rail"}
	done := make(chan struct{}, 2)
	rail.runErr = nil
	origRun := rail.RunTTSEInduction
	_ = origRun

	resp := TriggerTtseInduction(context.Background(), nil, "web", "sess-1", []map[string]any{
		{
			"id": "sig-1", "outcome": "success", "score": 0.5, "task_query": "q1",
			"messages": []map[string]any{{"role": "user", "content": "hi"}},
		},
		{
			"id": "sig-empty", "outcome": "fail", "score": 1.0, "messages": []map[string]any{},
		},
		{"id": "", "messages": []any{map[string]any{"role": "user", "content": "ignored"}}},
	}, nil, func(context.Context, *runtime.UapClawSwarm, string) TTSERailHandle { return rail })
	if resp["ok"] != true {
		t.Fatalf("trigger 应成功: %v", resp)
	}
	payload := resp["payload"].(map[string]any)
	results := payload["results"].(map[string]any)
	if results["sig-1"].(map[string]any)["result"] != "triggered" {
		t.Fatalf("sig-1 应 triggered: %v", results)
	}
	if results["sig-empty"].(map[string]any)["result"] != "failed" {
		t.Fatalf("空消息应 failed: %v", results)
	}
	if _, ok := results[""]; ok {
		t.Fatalf("空 id 不应写入 results: %v", results)
	}
	// 等待后台任务完成
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rail.mu.Lock()
		n := len(rail.snapshots)
		rail.mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	rail.mu.Lock()
	defer rail.mu.Unlock()
	if len(rail.snapshots) != 1 {
		t.Fatalf("rail 归纳调用次数=%d want 1", len(rail.snapshots))
	}
	snap := rail.snapshots[0]
	if snap["ttse_task_query"] != "q1" || snap["ttse_capabilities"] != "caps-from-rail" {
		t.Fatalf("snapshot 字段异常: %v", snap)
	}
	if score, ok := snap["ttse_score"].(float64); !ok || score != 0.8 {
		t.Fatalf("success outcome score=0.5 应映射 threshold 0.8, got %v", snap["ttse_score"])
	}
	if _, ok := snap["messages"].([]any); !ok {
		t.Fatalf("snapshot messages 应为 []any: %T", snap["messages"])
	}
	_ = done
}

func TestExplicitScore(t *testing.T) {
	cases := []struct {
		outcome string
		score   float64
		want    float64
	}{
		{"fail", 0.9, 0.0},
		{"success", 0.5, 0.8},
		{"success", 0.9, 0.9},
		{"partial", 0.4, 0.4},
		{"partial", 0.0, 0.4},
		{"partial", 1.0, 0.4},
	}
	for _, tc := range cases {
		if got := ExplicitScore(tc.outcome, tc.score, 0.8); got != tc.want {
			t.Errorf("ExplicitScore(%q,%v)=%v want %v", tc.outcome, tc.score, got, tc.want)
		}
	}
}
