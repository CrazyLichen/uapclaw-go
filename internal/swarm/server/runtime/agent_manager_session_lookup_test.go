package runtime

import (
	"context"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

func newFacadeWithSessionRuntime(sessionID string) *UapClawSwarm {
	uc := &UapClawSwarm{sessionManager: session.NewSessionManager()}
	_, _ = uc.sessionManager.SubmitAndWait(context.Background(), sessionID,
		func(context.Context) (any, error) { return nil, nil })
	return uc
}

func TestGetAgentForSessionNowait_命中与不命中(t *testing.T) {
	manager := NewAgentManager()
	agent := newFacadeWithSessionRuntime("sid-1")
	other := &UapClawSwarm{sessionManager: session.NewSessionManager()}
	manager.PreSetAgent("web", "agent:normal::", agent, "agent", "normal", "")
	manager.PreSetAgent("web", "agent:plan::", other, "agent", "plan", "")

	got := manager.GetAgentForSessionNowait("web", "  sid-1  ")
	if got != agent {
		t.Fatalf("命中 agent = %p, want %p", got, agent)
	}
	if got := manager.GetAgentForSessionNowait("web", "sid-missing"); got != nil {
		t.Fatalf("无匹配应返回 nil, got %v", got)
	}
	if got := manager.GetAgentForSessionNowait("web", "   "); got != nil {
		t.Fatal("空会话应返回 nil")
	}
	if got := manager.GetAgentForSessionNowait("unknown-channel", "sid-1"); got != nil {
		t.Fatal("未知 channel 应返回 nil")
	}
	// 不新建 agent：通道缓存条目数不变。
	manager.mu.RLock()
	count := 0
	for _, entries := range manager.agents {
		count += len(entries)
	}
	manager.mu.RUnlock()
	if count != 2 {
		t.Fatalf("调用不应新增缓存条目, got %d", count)
	}
}

func TestGetAgentForSessionNowait_多cacheKey与normChannel(t *testing.T) {
	manager := NewAgentManager()
	empty := &UapClawSwarm{}
	matched := newFacadeWithSessionRuntime("sid-x")
	manager.PreSetAgent("default", "a-agent:normal::", empty, "agent", "normal", "")
	manager.PreSetAgent("default", "b-agent:normal::", matched, "agent", "normal", "")

	if got := manager.GetAgentForSessionNowait("", "sid-x"); got != matched {
		t.Fatalf("default channel 归一化应命中 matched, got %v", got)
	}
	// nil entry 安全：直接构造通道缓存
	manager.mu.Lock()
	manager.agents["default"]["nil-entry"] = nil
	manager.mu.Unlock()
	if got := manager.GetAgentForSessionNowait("default", "sid-x"); got != matched {
		t.Fatal("nil entry 应跳过")
	}
}
