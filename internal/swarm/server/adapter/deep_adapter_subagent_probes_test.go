package adapter

import (
	"context"
	"testing"
	"time"

	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	hinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/subagent_runtime"
)

// newProbeParentAgent 构造带子代理创建覆写的探针测试父代理。
// 覆写返回未配置的 DeepAgent：调用即失败，但元数据仍留在注册表（常驻语义）。
func newProbeParentAgent(t *testing.T) *harness.DeepAgent {
	t.Helper()
	agent := harness.NewDeepAgent(agentschema.NewAgentCard(agentschema.WithAgentName("probe-parent")))
	agent.SetCreateSubagentOverride(
		func(context.Context, string, string) (hinterfaces.DeepAgentInterface, error) {
			return harness.NewDeepAgent(
				agentschema.NewAgentCard(agentschema.WithAgentName("probe-sub"))), nil
		})
	return agent
}

// closeProbeSubagent 等待子代理轮次结束并关闭，确保从活跃注册表移除。
func closeProbeSubagent(t *testing.T, control *subagent_runtime.SubagentControl, subagentID string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		status := control.GetStatus(subagentID)
		if status.Kind != subagent_runtime.SubagentStatusPendingInit &&
			status.Kind != subagent_runtime.SubagentStatusRunning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待子代理 %s 轮次结束超时: %+v", subagentID, status)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := control.Close(context.Background(), subagentID, "test_close"); err != nil {
		t.Fatalf("关闭子代理 %s 失败: %v", subagentID, err)
	}
}

// TestSessionHasLiveSubagent_状态矩阵 两个探针随 pending/live/closed 状态变化。
func TestSessionHasLiveSubagent_状态矩阵(t *testing.T) {
	const sid = "probe-sess"
	root := NewDeepAdapter()
	child := NewDeepAdapter()
	child.MarkAsSessionScoped(sid)
	root.sessionAdapters.remember(sid, child)

	// 无 live session instance：两探针 false
	if sessionHasLiveSubagentRuntime(child, sid) {
		t.Fatal("无 live instance 时 runtime 探针应为 false")
	}
	if root.sessionHasLiveSubagents(sid) {
		t.Fatal("无 live instance 时 live 子代理探针应为 false")
	}

	parentAgent := newProbeParentAgent(t)
	child.instance = parentAgent
	control := parentAgent.GetSubagentControl(sid)
	t.Cleanup(func() { _ = parentAgent.ReleaseSubagentControl(sid, "test_cleanup") })

	// 空控制表：两探针 false
	if sessionHasLiveSubagentRuntime(child, sid) {
		t.Fatal("空控制表时 runtime 探针应为 false")
	}
	if root.sessionHasLiveSubagents(sid) {
		t.Fatal("空控制表时 live 子代理探针应为 false")
	}

	// pending 预留（表为空）：capacity used > 0 → runtime true；ListLive 空 → live false
	entered := make(chan struct{})
	release := make(chan struct{})
	parentAgent.SetCreateSubagentOverride(
		func(context.Context, string, string) (hinterfaces.DeepAgentInterface, error) {
			close(entered)
			<-release
			return harness.NewDeepAgent(
				agentschema.NewAgentCard(agentschema.WithAgentName("probe-sub"))), nil
		})
	subID := "probe-sub-1"
	spawnDone := make(chan error, 1)
	go func() {
		_, err := control.Spawn(context.Background(), "general_purpose_agent", "probe task",
			subagent_runtime.SpawnOptions{SubagentID: &subID})
		spawnDone <- err
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("等待 CreateSubagent 进入超时")
	}
	if !sessionHasLiveSubagentRuntime(child, sid) {
		t.Fatal("pending 槽位应使 runtime 探针为 true")
	}
	if root.sessionHasLiveSubagents(sid) {
		t.Fatal("尚未注册元数据时 ListLive 应为空，live 探针应为 false")
	}
	close(release)
	if err := <-spawnDone; err != nil {
		t.Fatalf("Spawn 失败: %v", err)
	}

	// 注册后：两探针 true
	if !sessionHasLiveSubagentRuntime(child, sid) {
		t.Fatal("活跃子代理时 runtime 探针应为 true")
	}
	if !root.sessionHasLiveSubagents(sid) {
		t.Fatal("活跃子代理时 live 子代理探针应为 true")
	}

	// 仅剩 closed 记录：两探针 false
	closeProbeSubagent(t, control, subID)
	if sessionHasLiveSubagentRuntime(child, sid) {
		t.Fatal("仅 closed 记录时 capacity used 应为 0")
	}
	if root.sessionHasLiveSubagents(sid) {
		t.Fatal("仅 closed 记录时 ListLive 应为空")
	}
}

// TestSessionHasLiveSubagent_缺失缓存或child 无缓存与无实例返回 false。
func TestSessionHasLiveSubagent_缺失缓存或child(t *testing.T) {
	root := NewDeepAdapter()
	if root.sessionHasLiveSubagents("missing-sess") {
		t.Fatal("无缓存 child 时应为 false")
	}
	if sessionHasLiveSubagentRuntime(nil, "missing-sess") {
		t.Fatal("nil adapter 时应为 false")
	}
	child := NewDeepAdapter()
	child.MarkAsSessionScoped("missing-sess")
	if sessionHasLiveSubagentRuntime(child, "missing-sess") {
		t.Fatal("child 无实例时应为 false")
	}
}

// TestEvictIdleSessionAdapters_活子代理不驱逐 常驻子代理在线时跳过 idle 淘汰。
func TestEvictIdleSessionAdapters_活子代理不驱逐(t *testing.T) {
	const sid = "evict-live"
	root := NewDeepAdapter()
	child := NewDeepAdapter()
	child.MarkAsSessionScoped(sid)
	parentAgent := newProbeParentAgent(t)
	child.instance = parentAgent
	root.sessionAdapters.remember(sid, child)
	t.Cleanup(func() { _ = parentAgent.ReleaseSubagentControl(sid, "test_cleanup") })

	control := parentAgent.GetSubagentControl(sid)
	subID := "evict-sub-1"
	if _, err := control.Spawn(context.Background(), "general_purpose_agent", "probe task",
		subagent_runtime.SpawnOptions{SubagentID: &subID}); err != nil {
		t.Fatalf("Spawn 失败: %v", err)
	}
	root.sessionAdapters.markIdleForTest(sid, sessionAdapterIdleTTLSec+1)
	root.evictIdleSessionAdapters(context.Background())
	if !root.sessionAdapters.has(sid) {
		t.Fatal("有活子代理时不应驱逐会话子适配器")
	}

	closeProbeSubagent(t, control, subID)
	root.sessionAdapters.markIdleForTest(sid, sessionAdapterIdleTTLSec+1)
	root.evictIdleSessionAdapters(context.Background())
	if root.sessionAdapters.has(sid) {
		t.Fatal("子代理关闭且空闲时应正常驱逐")
	}
}

// TestEvictIdleSessionAdapters_pending槽位不驱逐 有 pending 预留时 runtime 探针先挡下淘汰。
func TestEvictIdleSessionAdapters_pending槽位不驱逐(t *testing.T) {
	const sid = "evict-pending"
	root := NewDeepAdapter()
	child := NewDeepAdapter()
	child.MarkAsSessionScoped(sid)
	parentAgent := newProbeParentAgent(t)
	child.instance = parentAgent
	root.sessionAdapters.remember(sid, child)
	t.Cleanup(func() { _ = parentAgent.ReleaseSubagentControl(sid, "test_cleanup") })

	entered := make(chan struct{})
	release := make(chan struct{})
	parentAgent.SetCreateSubagentOverride(
		func(context.Context, string, string) (hinterfaces.DeepAgentInterface, error) {
			close(entered)
			<-release
			return harness.NewDeepAgent(
				agentschema.NewAgentCard(agentschema.WithAgentName("probe-sub"))), nil
		})
	control := parentAgent.GetSubagentControl(sid)
	subID := "evict-pending-sub"
	spawnDone := make(chan error, 1)
	go func() {
		_, err := control.Spawn(context.Background(), "general_purpose_agent", "probe task",
			subagent_runtime.SpawnOptions{SubagentID: &subID})
		spawnDone <- err
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("等待 CreateSubagent 进入超时")
	}
	root.sessionAdapters.markIdleForTest(sid, sessionAdapterIdleTTLSec+1)
	root.evictIdleSessionAdapters(context.Background())
	if !root.sessionAdapters.has(sid) {
		t.Fatal("存在 pending 子代理槽位时不应驱逐会话子适配器")
	}
	close(release)
	if err := <-spawnDone; err != nil {
		t.Fatalf("Spawn 失败: %v", err)
	}
	closeProbeSubagent(t, control, subID)
	root.sessionAdapters.markIdleForTest(sid, sessionAdapterIdleTTLSec+1)
	root.evictIdleSessionAdapters(context.Background())
	if root.sessionAdapters.has(sid) {
		t.Fatal("子代理关闭且空闲时应正常驱逐")
	}
}
