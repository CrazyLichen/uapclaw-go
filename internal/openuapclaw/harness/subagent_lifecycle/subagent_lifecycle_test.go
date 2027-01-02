package subagentlifecycle

import (
	"context"
	"errors"
	"testing"
)

// fakeTaskResourceAgent 实现任务资源钩子的测试替身
type fakeTaskResourceAgent struct {
	prepared  int
	cleaned   int
	prepareEr error
	cleanupEr error
}

func (f *fakeTaskResourceAgent) PrepareTaskResources(context.Context) error {
	f.prepared++
	return f.prepareEr
}

func (f *fakeTaskResourceAgent) CleanupTaskResources(context.Context) error {
	f.cleaned++
	return f.cleanupEr
}

// fakeLifecycle KVC 生命周期接缝测试替身
type fakeLifecycle struct {
	affinity bool
	created  []string
	prep     []string
	finish   []string
	evicted  []string
}

func (f *fakeLifecycle) AffinityEnabled(any) bool { return f.affinity }

func (f *fakeLifecycle) CreateSubagentSession(_ any, subSessionID, parentCacheID string, _ any) any {
	f.created = append(f.created, subSessionID+"/"+parentCacheID)
	return "session:" + subSessionID
}

func (f *fakeLifecycle) PrepareSubagent(_ context.Context, _ any, subagentType string) error {
	f.prep = append(f.prep, subagentType)
	return nil
}

func (f *fakeLifecycle) FinishSubagentSession(_ context.Context, _ any, subagentType string, succeeded bool) error {
	f.finish = append(f.finish, subagentType)
	return nil
}

func (f *fakeLifecycle) EvictSubagent(_ context.Context, _ any) error {
	f.evicted = append(f.evicted, "evict")
	return nil
}

func TestSubagentLifecycle_任务资源钩子空安全与转发(t *testing.T) {
	if err := PrepareSubagentTaskResources(context.Background(), nil); err != nil {
		t.Fatalf("nil subagent prepare should no-op: %v", err)
	}
	CleanupSubagentTaskResources(context.Background(), nil)
	if err := PrepareSubagentTaskResources(context.Background(), struct{}{}); err != nil {
		t.Fatalf("no method prepare should no-op: %v", err)
	}
	CleanupSubagentTaskResources(context.Background(), struct{}{})

	agent := &fakeTaskResourceAgent{}
	if err := PrepareSubagentTaskResources(context.Background(), agent); err != nil {
		t.Fatalf("prepare failed: %v", err)
	}
	CleanupSubagentTaskResources(context.Background(), agent)
	if agent.prepared != 1 || agent.cleaned != 1 {
		t.Fatalf("hooks not forwarded: %+v", agent)
	}

	agent.prepareEr = errors.New("prepare boom")
	if err := PrepareSubagentTaskResources(context.Background(), agent); err == nil {
		t.Fatal("prepare error should propagate")
	}
	agent.cleanupEr = errors.New("cleanup boom")
	CleanupSubagentTaskResources(context.Background(), agent) // 吞掉清理错误
	if agent.cleaned != 2 {
		t.Fatalf("cleanup should still run: %+v", agent)
	}
}

func TestSubagentLifecycle_sticky类型判定(t *testing.T) {
	if !IsStickySubagentType("verification_agent") || !IsStickySubagentType("  verification_agent  ") {
		t.Fatal("verification_agent should be sticky")
	}
	if IsStickySubagentType("browser_agent") || IsStickySubagentType("") {
		t.Fatal("non-verification types should not be sticky")
	}
}

func TestSubagentLifecycle_KVC接缝空安全与注入转发(t *testing.T) {
	SetSubagentLifecycle(nil)
	defer SetSubagentLifecycle(nil)
	ctx := context.Background()

	if AffinityEnabled(nil) {
		t.Fatal("nil backend affinity should be false")
	}
	if got := CreateSubagentSession(nil, "sub", "parent", nil); got != nil {
		t.Fatalf("nil backend create should be nil, got %v", got)
	}
	if err := PrepareSubagent(ctx, nil, "x"); err != nil {
		t.Fatalf("nil backend prepare should no-op: %v", err)
	}
	if err := FinishSubagentSession(ctx, nil, "x", true); err != nil {
		t.Fatalf("nil backend finish should no-op: %v", err)
	}
	if err := EvictSubagent(ctx, nil); err != nil {
		t.Fatalf("nil backend evict should no-op: %v", err)
	}

	fake := &fakeLifecycle{affinity: true}
	SetSubagentLifecycle(fake)
	if !AffinityEnabled("parent") {
		t.Fatal("injected affinity should forward")
	}
	if got := CreateSubagentSession(nil, "sub1", "cache1", nil); got != "session:sub1" {
		t.Fatalf("create forward got %v", got)
	}
	if err := PrepareSubagent(ctx, nil, "type1"); err != nil {
		t.Fatalf("prepare forward: %v", err)
	}
	if err := FinishSubagentSession(ctx, nil, "type1", true); err != nil {
		t.Fatalf("finish forward: %v", err)
	}
	if err := EvictSubagent(ctx, nil); err != nil {
		t.Fatalf("evict forward: %v", err)
	}
	if len(fake.created) != 1 || fake.created[0] != "sub1/cache1" {
		t.Fatalf("created=%v", fake.created)
	}
	if len(fake.prep) != 1 || len(fake.finish) != 1 || len(fake.evicted) != 1 {
		t.Fatalf("forwarding counts: %+v", fake)
	}
}
