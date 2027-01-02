package adapter

import (
	"testing"

	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
)

// subagentReleaseHasProgressBatch 判断父会话是否仍有并行批次记录（测试辅助）。
func subagentReleaseHasProgressBatch(parentSessionID string) bool {
	subagentProgressBatches.mu.Lock()
	defer subagentProgressBatches.mu.Unlock()
	_, ok := subagentProgressBatches.batches[parentSessionID]
	return ok
}

// TestReleaseSubagentRuntime_回退根实例并清批次 无 live 会话实例时回退根 instance 并释放控制。
func TestReleaseSubagentRuntime_回退根实例并清批次(t *testing.T) {
	subagentProgressBatches.clearAll()
	t.Cleanup(subagentProgressBatches.clearAll)

	d := NewDeepAdapter()
	agent := harness.NewDeepAgent(agentschema.NewAgentCard(agentschema.WithAgentName("parent")))
	d.instance = agent
	ctrl := agent.GetSubagentControl("sess-1")
	if ctrl == nil {
		t.Fatal("前置条件失败：控制表未创建")
	}
	subagentProgressBatches.resolveParallelFields("sess-1", "sub-1", "running")
	if !subagentReleaseHasProgressBatch("sess-1") {
		t.Fatal("前置条件失败：批次未建立")
	}

	if err := d.ReleaseSubagentRuntimeForSession("sess-1", "session_deleted"); err != nil {
		t.Fatalf("ReleaseSubagentRuntimeForSession 返回错误: %v", err)
	}
	if subagentReleaseHasProgressBatch("sess-1") {
		t.Fatal("释放后并行批次应被清理")
	}
	recreated := agent.GetSubagentControl("sess-1")
	if recreated == ctrl {
		t.Fatal("释放后控制表应被摘除并重新创建")
	}
	_ = agent.ReleaseSubagentControl("sess-1", "cleanup")
}

// TestReleaseSubagentRuntime_优先live会话实例 缓存 child 有 live 实例时不触碰根实例。
func TestReleaseSubagentRuntime_优先live会话实例(t *testing.T) {
	subagentProgressBatches.clearAll()
	t.Cleanup(subagentProgressBatches.clearAll)

	root := NewDeepAdapter()
	rootAgent := harness.NewDeepAgent(agentschema.NewAgentCard(agentschema.WithAgentName("root")))
	root.instance = rootAgent
	rootCtrl := rootAgent.GetSubagentControl("sess-2")
	if rootCtrl == nil {
		t.Fatal("前置条件失败：根控制表未创建")
	}

	child := NewDeepAdapter()
	child.MarkAsSessionScoped("sess-2")
	childAgent := harness.NewDeepAgent(agentschema.NewAgentCard(agentschema.WithAgentName("child")))
	child.instance = childAgent
	childCtrl := childAgent.GetSubagentControl("sess-2")
	if childCtrl == nil {
		t.Fatal("前置条件失败：child 控制表未创建")
	}
	root.sessionAdapters.remember("sess-2", child)

	if err := root.ReleaseSubagentRuntimeForSession("sess-2", "test"); err != nil {
		t.Fatalf("ReleaseSubagentRuntimeForSession 返回错误: %v", err)
	}
	if got := childAgent.GetSubagentControl("sess-2"); got == childCtrl {
		t.Fatal("应释放 live child 实例的控制表")
	}
	if got := rootAgent.GetSubagentControl("sess-2"); got != rootCtrl {
		t.Fatal("存在 live child 时不应触碰根实例控制表")
	}
	_ = childAgent.ReleaseSubagentControl("sess-2", "cleanup")
	_ = rootAgent.ReleaseSubagentControl("sess-2", "cleanup")
}

// TestReleaseSubagentRuntime_无实例与控制缺失不报错 无 DeepAgent 或控制表不存在均安全返回。
func TestReleaseSubagentRuntime_无实例与控制缺失不报错(t *testing.T) {
	subagentProgressBatches.clearAll()
	t.Cleanup(subagentProgressBatches.clearAll)

	d := NewDeepAdapter()
	if err := d.ReleaseSubagentRuntimeForSession("sess-none", "session_deleted"); err != nil {
		t.Fatalf("无实例不应报错: %v", err)
	}

	agent := harness.NewDeepAgent(agentschema.NewAgentCard(agentschema.WithAgentName("parent")))
	d.instance = agent
	if err := d.ReleaseSubagentRuntimeForSession("never-existed", "session_deleted"); err != nil {
		t.Fatalf("控制表不存在不应报错: %v", err)
	}
}

// TestReleaseSubagentRuntime_CodeAdapter转发 CodeAdapter 委托底层 DeepAdapter。
func TestReleaseSubagentRuntime_CodeAdapter转发(t *testing.T) {
	subagentProgressBatches.clearAll()
	t.Cleanup(subagentProgressBatches.clearAll)

	c := NewCodeAdapter()
	agent := harness.NewDeepAgent(agentschema.NewAgentCard(agentschema.WithAgentName("code-parent")))
	c.deep.instance = agent
	ctrl := agent.GetSubagentControl("sess-code")
	if ctrl == nil {
		t.Fatal("前置条件失败：控制表未创建")
	}
	if err := c.ReleaseSubagentRuntimeForSession("sess-code", "session_deleted"); err != nil {
		t.Fatalf("CodeAdapter 转发返回错误: %v", err)
	}
	if got := agent.GetSubagentControl("sess-code"); got == ctrl {
		t.Fatal("CodeAdapter 转发后应释放控制表")
	}
	_ = agent.ReleaseSubagentControl("sess-code", "cleanup")

	if err := (&CodeAdapter{}).ReleaseSubagentRuntimeForSession("sess-code", "x"); err != nil {
		t.Fatalf("未初始化 CodeAdapter 不应报错: %v", err)
	}
}
