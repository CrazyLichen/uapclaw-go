package tools

import (
	"context"
	"testing"
)

// TestBindToolProgress_当前回调可取回 绑定后 Current 取到同一回调，reset 后取 nil
// （对齐 tool_progress_context.py:16-26 三函数语义）。
func TestBindToolProgress_当前回调可取回(t *testing.T) {
	ctx := context.Background()
	called := 0
	cb := func(map[string]any) { called++ }
	bound := BindToolProgress(ctx, cb)
	got := CurrentToolProgress(bound)
	if got == nil {
		t.Fatal("绑定后应取到回调")
	}
	got(map[string]any{})
	if called != 1 {
		t.Fatalf("called=%d", called)
	}
	reset := ResetToolProgress(bound)
	if CurrentToolProgress(reset) != nil {
		t.Fatal("reset 后应取 nil")
	}
	// 原 context 链不可变语义：reset 不影响已绑定链
	if CurrentToolProgress(bound) == nil {
		t.Fatal("原链不应受 reset 影响")
	}
	// 未绑定 → nil（ContextVar default=None）
	if CurrentToolProgress(ctx) != nil {
		t.Fatal("未绑定应取 nil")
	}
}
