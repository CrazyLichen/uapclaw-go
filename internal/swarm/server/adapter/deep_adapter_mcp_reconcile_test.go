package adapter

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	mcptypes "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool/mcp/types"
)

// fakeMcpChild reconcile 能力面替身（mock 只在边界：这里是 adapter 协作缝）。
type fakeMcpChild struct {
	stubAdapter
	registered   map[string]int
	unregistered map[string]int
	refreshed    int
	selected     map[string]bool
	live         bool
}

func newFakeMcpChild(live bool) *fakeMcpChild {
	return &fakeMcpChild{
		registered:   map[string]int{},
		unregistered: map[string]int{},
		selected:     map[string]bool{},
		live:         live,
	}
}

func (f *fakeMcpChild) RegisterMcpByName(_ context.Context, name string) error {
	f.registered[name]++
	return nil
}

func (f *fakeMcpChild) UnregisterMcpByName(_ context.Context, name string) error {
	f.unregistered[name]++
	return nil
}

func (f *fakeMcpChild) RefreshSkillRails(_ context.Context) error {
	f.refreshed++
	return nil
}

func (f *fakeMcpChild) HasLiveMcpInstance() bool { return f.live }

func (f *fakeMcpChild) SelectedMcpSnapshot() map[string]bool {
	out := map[string]bool{}
	for k, v := range f.selected {
		out[k] = v
	}
	return out
}

func (f *fakeMcpChild) SetSelectedMcpNames(names map[string]bool) { f.selected = names }

func (f *fakeMcpChild) RegisteredMcpHasName(name string) bool { return f.registered[name] > 0 }

func (f *fakeMcpChild) RegisteredMcpServersSnapshot() map[string]*mcptypes.McpServerConfig {
	return map[string]*mcptypes.McpServerConfig{}
}

func (f *fakeMcpChild) RegisterMcpServerInstance(_ context.Context, _ *mcptypes.McpServerConfig, _ string) error {
	return nil
}

func (f *fakeMcpChild) UnregisterMcpServerByID(_ context.Context, _ string) error { return nil }

// 满足 AgentAdapter 需要全部方法——嵌入既有测试基座（testhelpers 基座或既有 fake）。
// 复用包内既有 fakeAgentAdapter（grep 确认名称后嵌入）。

// TestReconcileSessionMcp_幂等diff 新增/移除差集与幂等。
func TestReconcileSessionMcp_幂等diff(t *testing.T) {
	d := NewDeepAdapter()
	child := newFakeMcpChild(true)
	d.sessionAdapters.remember("sess-1", child)

	// 新增 mcp-a + mcp-b，移除已载的 mcp-old
	child.selected = map[string]bool{"mcp-old": true}
	require.NoError(t, d.ReconcileSessionMcp(context.Background(), "sess-1", []string{"mcp-a", "mcp-b"}, ""))
	require.Equal(t, 1, child.registered["mcp-a"])
	require.Equal(t, 1, child.registered["mcp-b"])
	require.Equal(t, 1, child.unregistered["mcp-old"])
	require.Equal(t, 1, child.refreshed) // changed → 刷新
	require.True(t, child.selected["mcp-a"])
	require.False(t, child.selected["mcp-old"])

	// 幂等：同集合再跑无动作
	require.NoError(t, d.ReconcileSessionMcp(context.Background(), "sess-1", []string{"mcp-a", "mcp-b"}, ""))
	require.Equal(t, 1, child.registered["mcp-a"])
	require.Equal(t, 1, child.refreshed)
}

// TestReconcileSessionMcp_空集清空自载 None 与 [] 都清 selected。
func TestReconcileSessionMcp_空集清空自载(t *testing.T) {
	d := NewDeepAdapter()
	child := newFakeMcpChild(true)
	child.selected = map[string]bool{"mcp-a": true}
	d.sessionAdapters.remember("sess-2", child)
	require.NoError(t, d.ReconcileSessionMcp(context.Background(), "sess-2", nil, ""))
	require.Equal(t, 1, child.unregistered["mcp-a"])
	require.Empty(t, child.selected)
}

// TestReconcileSessionMcp_注册失败聚合错误。
func TestReconcileSessionMcp_注册失败聚合错误(t *testing.T) {
	d := NewDeepAdapter()
	child := newFakeMcpChild(true)
	d.sessionAdapters.remember("sess-3", child)
	// 让 register 报错：替换成会失败的子（registered 无法注入失败——用包装）
	failing := &failingRegisterChild{fakeMcpChild: *newFakeMcpChild(true)}
	d.sessionAdapters.entries["sess-3"] = failing
	err := d.ReconcileSessionMcp(context.Background(), "sess-3", []string{"mcp-x"}, "")
	require.Error(t, err)
	require.Contains(t, err.Error(), "mcp-x")
}

type failingRegisterChild struct {
	fakeMcpChild
}

func (f *failingRegisterChild) RegisterMcpByName(_ context.Context, _ string) error {
	return context.DeadlineExceeded
}
