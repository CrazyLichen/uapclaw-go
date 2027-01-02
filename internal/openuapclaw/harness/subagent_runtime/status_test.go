package subagent_runtime

import (
	"context"
	"testing"
	"time"
)

// TestStatusChannel_默认初始状态 校验缺省初始状态为 pending_init。
func TestStatusChannel_默认初始状态(t *testing.T) {
	ch := NewStatusChannel(nil)
	if ch.Current().Kind != SubagentStatusPendingInit || ch.Version() != 0 {
		t.Fatalf("初始状态不对: %v v=%d", ch.Current(), ch.Version())
	}
}

// TestStatusChannel_订阅者独立推进 校验多个订阅者都能等到终态。
func TestStatusChannel_订阅者独立推进(t *testing.T) {
	ch := NewStatusChannel(nil)
	r1, r2 := ch.Subscribe(), ch.Subscribe()
	go func() {
		ch.Set(RunningStatus())
		ch.Set(CompletedStatus(nil))
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	got1 := r1.WaitForFinal(ctx)
	got2 := r2.WaitForFinal(ctx)
	if got1.Kind != SubagentStatusCompleted || got2.Kind != SubagentStatusCompleted {
		t.Fatalf("got %v %v", got1, got2)
	}
}

// TestStatusChannel_关闭唤醒等待者 校验 Close 不递增版本并唤醒等待者返回当前状态。
func TestStatusChannel_关闭唤醒等待者(t *testing.T) {
	ch := NewStatusChannel(nil)
	r := ch.Subscribe()
	go func() {
		ch.Close()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	got := r.WaitForFinal(ctx)
	if got.Kind != SubagentStatusPendingInit {
		t.Fatalf("关闭后应返回当前状态: %v", got)
	}
	if ch.Version() != 0 {
		t.Fatalf("close 不应推进版本: %d", ch.Version())
	}
}

// TestStatusChannel_终态立即返回 校验已终态时 WaitForFinal 立即返回。
func TestStatusChannel_终态立即返回(t *testing.T) {
	done := CompletedStatus(nil)
	ch := NewStatusChannel(&done)
	r := ch.Subscribe()
	got := r.WaitForFinal(context.Background())
	if got.Kind != SubagentStatusCompleted {
		t.Fatalf("立即返回失败: %v", got)
	}
}

// TestStatusChannel_取消等待 校验 ctx 取消后等待退出。
func TestStatusChannel_取消等待(t *testing.T) {
	ch := NewStatusChannel(nil)
	r := ch.Subscribe()
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(10 * time.Millisecond)
		cancel()
	}()
	got := r.WaitForFinal(ctx)
	if got.Kind != SubagentStatusPendingInit {
		t.Fatalf("取消后应返回当前状态: %v", got)
	}
}
