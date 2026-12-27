package adapter

import (
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner"
)

// TestCreateSymphonyTools_启用三工具且Stateless 验证 Python
// interface_deep.py:12471-12492 的 mark_stateless 语义与三工具卡。
func TestCreateSymphonyTools_启用三工具且Stateless(t *testing.T) {
	d := NewDeepAdapter()
	tools := d.createSymphonyTools(map[string]any{
		"symphony": map[string]any{"enabled": true},
	})
	if len(tools) != 3 {
		t.Fatalf("应返回三工具，实际 %d", len(tools))
	}
	want := map[string]bool{
		"symphony_read_graph": true, "symphony_refresh_graph": true, "symphony_compose_graph": true,
	}
	for _, tl := range tools {
		card := tl.Card()
		if card == nil {
			t.Fatal("工具卡不应为 nil")
		}
		if !want[card.Name] {
			t.Fatalf("未知工具名 %q", card.Name)
		}
		if !card.Stateless {
			t.Fatalf("工具 %q 应标记 Stateless（共享单例）", card.Name)
		}
		if card.ID != card.Name {
			t.Fatalf("工具 %q ID 应等于名称，实际 %q", card.Name, card.ID)
		}
	}
	if got := d.createSymphonyTools(map[string]any{"symphony": map[string]any{"enabled": false}}); len(got) != 0 {
		t.Fatalf("禁用时应为空，实际 %d", len(got))
	}
}

// TestSyncSymphonyToolsForRuntime_开关增删 验证 reload 同步注册与移除。
func TestSyncSymphonyToolsForRuntime_开关增删(t *testing.T) {
	d := NewDeepAdapter()
	rm := runner.GetResourceMgr()
	names := []string{"symphony_read_graph", "symphony_refresh_graph", "symphony_compose_graph"}
	t.Cleanup(func() {
		if rm != nil {
			_, _ = rm.RemoveTool(names)
		}
	})
	if rm != nil {
		_, _ = rm.RemoveTool(names)
	}

	d.syncSymphonyToolsForRuntime(map[string]any{"symphony": map[string]any{"enabled": true}})
	if !d.symphonyToolsRegistered || len(d.symphonyTools) != 3 {
		t.Fatalf("启用后应注册三工具: registered=%v tools=%d", d.symphonyToolsRegistered, len(d.symphonyTools))
	}
	if rm != nil {
		for _, name := range names {
			got, err := rm.GetTool([]string{name})
			if err != nil || len(got) != 1 {
				t.Fatalf("ResourceMgr 应注册 %q: got=%d err=%v", name, len(got), err)
			}
		}
	}

	d.syncSymphonyToolsForRuntime(map[string]any{"symphony": map[string]any{"enabled": false}})
	if d.symphonyToolsRegistered || len(d.symphonyTools) != 0 {
		t.Fatalf("禁用后应移除: registered=%v tools=%d", d.symphonyToolsRegistered, len(d.symphonyTools))
	}
	if rm != nil {
		for _, name := range names {
			got, _ := rm.GetTool([]string{name})
			if len(got) != 0 {
				t.Fatalf("ResourceMgr 应移除 %q，实际剩余 %d", name, len(got))
			}
		}
	}
}

// TestGetToolCards_冷启动含Symphony 验证 getToolCards 冷启动步骤注册三工具。
func TestGetToolCards_冷启动含Symphony(t *testing.T) {
	d := NewDeepAdapter()
	d.setConfigSnapshots(map[string]any{}, map[string]any{
		"symphony": map[string]any{"enabled": true},
	})
	rm := runner.GetResourceMgr()
	names := []string{"symphony_read_graph", "symphony_refresh_graph", "symphony_compose_graph"}
	t.Cleanup(func() {
		if rm != nil {
			_, _ = rm.RemoveTool(names)
		}
	})
	if rm != nil {
		_, _ = rm.RemoveTool(names)
	}
	cards := d.getToolCards("agent-symphony-test")
	seen := map[string]bool{}
	for _, card := range cards {
		if card != nil && card.Stateless && card.ID == card.Name {
			seen[card.Name] = true
		}
	}
	for _, name := range names {
		if !seen[name] {
			t.Fatalf("getToolCards 缺少 Stateless Symphony 工具 %q", name)
		}
	}
}
