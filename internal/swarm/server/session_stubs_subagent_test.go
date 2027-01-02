package server

import (
	"context"
	"testing"

	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter"
	srvruntime "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime"
)

// TestSubagentRuntimeStopper_sessionStubs委托AgentManager 真实停止器经 AgentManager 释放控制表。
func TestSubagentRuntimeStopper_sessionStubs委托AgentManager(t *testing.T) {
	mgr := srvruntime.NewAgentManager()
	agent := srvruntime.NewUapClaw()
	deep := adapter.NewDeepAdapter()
	deepAgent := harness.NewDeepAgent(agentschema.NewAgentCard(agentschema.WithAgentName("stub")))
	deep.SetInstanceForTest(deepAgent)
	agent.SetAdapterForTest(deep)
	mgr.PreSetAgent("web", "agent:normal::", agent, "agent", "normal", "")

	control := deepAgent.GetSubagentControl("sess-1")
	if control == nil {
		t.Fatal("前置条件失败：控制表未创建")
	}
	stopper := &agentManagerSubagentStopper{mgr: mgr}
	if err := stopper.StopSubagentRuntimes(
		context.Background(), "sess-1", "web", "session_deleted"); err != nil {
		t.Fatalf("StopSubagentRuntimes 返回错误: %v", err)
	}
	recreated := deepAgent.GetSubagentControl("sess-1")
	if recreated == control {
		t.Fatal("释放后控制表应被摘除并重新创建")
	}
	_ = deepAgent.ReleaseSubagentControl("sess-1", "cleanup")
}

// TestSubagentRuntimeStopper_nilManager安全 管理器缺失时安全返回 nil。
func TestSubagentRuntimeStopper_nilManager安全(t *testing.T) {
	stopper := &agentManagerSubagentStopper{}
	if err := stopper.StopSubagentRuntimes(
		context.Background(), "sess-1", "web", "session_deleted"); err != nil {
		t.Fatalf("nil 管理器不应报错: %v", err)
	}
}
