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

func TestTriggerTtseInduction_额外分支覆盖(t *testing.T) {
	ctx := context.Background()
	rail := &ttseFakeRailHandle{evolve: true, threshold: 0.8}
	am := runtime.NewAgentManager()
	// nil resolveRail + 空 channel（channelIDOr 覆盖）
	resp := TriggerTtseInduction(ctx, am, "", "sess-empty-ch", []map[string]any{{"id": "x", "messages": []any{map[string]any{"role": "user", "content": "hi"}}}}, nil, nil)
	if resp["ok"] != false || resp["code"] != "TTSE_UNAVAILABLE" {
		t.Fatalf("nil resolveRail 应 TTSE_UNAVAILABLE: %v", resp)
	}
	// []any messages + nil item + nil isAgentWorkSession
	resp = TriggerTtseInduction(ctx, nil, "web", "sess-any", []map[string]any{
		nil,
		{"id": "sig-any", "outcome": "partial", "score": 0.4, "task_query": "q", "messages": []any{map[string]any{"role": "user", "content": "u"}}},
	}, nil, func(context.Context, *runtime.UapClawSwarm, string) TTSERailHandle { return rail })
	if resp["ok"] != true {
		t.Fatalf("[]any messages 应 triggered: %v", resp)
	}
	// 等待后台归纳完成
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
	last := rail.snapshots[len(rail.snapshots)-1]
	rail.mu.Unlock()
	if last["ttse_task_query"] != "q" {
		t.Fatalf("snapshot query=%v", last["ttse_task_query"])
	}
	// 任意浮点类型
	if anyToFloatTtse(int(2)) != 2 || anyToFloatTtse(int64(3)) != 3 || anyToFloatTtse(float32(1.5)) != 1.5 || anyToFloatTtse("x") != 0 {
		t.Fatalf("anyToFloatTtse 分支不符")
	}
	// runInductionAsync 直接调用：nil job / nil RailRun / 执行错误
	runInductionAsync(nil)
	runInductionAsync(&ttseInductionJob{SessionID: "s-nil"})
	// 错误路径逐作业日志后仍清任务表
	errRail := &ttseFakeRailHandle{evolve: true}
	errRail.runErr = context.Canceled
	errJob := &ttseInductionJob{SessionID: "s-err", Jobs: []map[string]any{
		{"id": "a", "snapshot": map[string]any{"messages": []any{}}},
		{"id": "b", "snapshot": map[string]any{"messages": []any{}}},
	}, RailRun: func(map[string]any) error { return errRail.runErr }}
	ttseTriggerState.mu.Lock()
	ttseTriggerState.tasks[errJob] = struct{}{}
	ttseTriggerState.mu.Unlock()
	runInductionAsync(errJob)
	ttseTriggerState.mu.Lock()
	_, remains := ttseTriggerState.tasks[errJob]
	ttseTriggerState.mu.Unlock()
	if remains {
		t.Fatal("runInductionAsync 完成后应清理任务记录")
	}
	// resolveRail 收到 nil agent 分支
	TriggerTtseInduction(ctx, am, "web", "sess-nil-agent", []map[string]any{{"id": "c", "messages": []any{map[string]any{"role": "user", "content": "x"}}}}, nil,
		func(_ context.Context, agent *runtime.UapClawSwarm, _ string) TTSERailHandle {
			if agent != nil {
				t.Fatalf("空 AgentManager 应传 nil agent")
			}
			return nil
		})
}

func TestRunInductionAsync_同会话任务按对象清理互不影响(t *testing.T) {
	jobA := &ttseInductionJob{SessionID: "same-session", RailRun: func(map[string]any) error { return nil }}
	jobB := &ttseInductionJob{SessionID: "same-session", RailRun: func(map[string]any) error { return nil }}
	ttseTriggerState.mu.Lock()
	ttseTriggerState.tasks[jobA] = struct{}{}
	ttseTriggerState.tasks[jobB] = struct{}{}
	ttseTriggerState.mu.Unlock()
	defer func() {
		ttseTriggerState.mu.Lock()
		delete(ttseTriggerState.tasks, jobA)
		delete(ttseTriggerState.tasks, jobB)
		ttseTriggerState.mu.Unlock()
	}()
	runInductionAsync(jobA)
	ttseTriggerState.mu.Lock()
	_, remainsA := ttseTriggerState.tasks[jobA]
	_, remainsB := ttseTriggerState.tasks[jobB]
	ttseTriggerState.mu.Unlock()
	if remainsA {
		t.Fatal("完成的任务应从任务集移除")
	}
	if !remainsB {
		t.Fatal("同会话另一任务不应被误删")
	}
}
