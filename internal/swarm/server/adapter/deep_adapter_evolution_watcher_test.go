package adapter

import (
	"context"
	"testing"
)

// TestEvolutionWatcher_登记与取消 回归（M-02）：
// watcher 启动时登记到取消表，关闭演进栈时能被 cancelAllEvolutionWatchers 取消。
func TestEvolutionWatcher_登记与取消(t *testing.T) {
	d := NewDeepAdapter()

	ctx, cancel := context.WithCancel(context.Background())
	unregister := d.registerEvolutionWatcher("s1|r1", cancel)

	// 登记后取消表里应有它
	d.evolutionWatcherMu.Lock()
	_, ok := d.evolutionWatchers["s1|r1"]
	d.evolutionWatcherMu.Unlock()
	if !ok {
		t.Fatal("watcher 未登记到取消表")
	}

	// 关闭演进栈 → 取消在途 watcher → ctx 应被取消
	d.cancelAllEvolutionWatchers()
	select {
	case <-ctx.Done():
	default:
		t.Fatal("cancelAllEvolutionWatchers 未取消 watcher 的 ctx")
	}

	// 注销后条目应被移除
	unregister()
	d.evolutionWatcherMu.Lock()
	_, stillThere := d.evolutionWatchers["s1|r1"]
	d.evolutionWatcherMu.Unlock()
	if stillThere {
		t.Fatal("注销后 watcher 仍在取消表")
	}
}

// TestEvolutionWatcher_RailNil时安全返回 回归（M-02）：
// rail 为 nil（或已被置 nil）时 watchEvolutionAndPush 应安全返回，不 panic。
func TestEvolutionWatcher_RailNil时安全返回(t *testing.T) {
	d := NewDeepAdapter()
	if err := d.watchEvolutionAndPush(context.Background(), "s2", "ch", "r2"); err != nil {
		t.Fatalf("rail 为 nil 时应返回 nil，实际: %v", err)
	}
}
