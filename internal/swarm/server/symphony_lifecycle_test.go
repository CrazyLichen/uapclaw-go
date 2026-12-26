package server

import (
	"context"
	"testing"

	swarmtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
	swruntimesymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
)

func TestServerPushTransport_转发SendPush(t *testing.T) {
	var got map[string]any
	tr := serverPushTransport{sendPush: func(_ context.Context, msg map[string]any) error {
		got = msg
		return nil
	}}
	msg := map[string]any{"request_id": "req-1", "channel_id": "web"}
	if err := tr.SendPush(context.Background(), msg); err != nil {
		t.Fatalf("SendPush 失败: %v", err)
	}
	if got["request_id"] != "req-1" {
		t.Fatalf("转发消息不匹配: %v", got)
	}
}

func TestWireSymphonyRuntime_NilServiceSafe(t *testing.T) {
	s := &AgentServer{}
	s.wireSymphonyRuntime()
	s.closeSymphonyService()
}

func TestSetSymphonyService_同步进程单例(t *testing.T) {
	prev := swarmtools.GetSwarmSymphonyService()
	t.Cleanup(func() { swarmtools.SetSwarmSymphonyService(prev) })
	svc := swruntimesymphony.NewSwarmSymphonyService()
	t.Cleanup(func() { _ = svc.Close() })
	s := &AgentServer{}
	s.SetSymphonyService(svc)
	if swarmtools.GetSwarmSymphonyService() != svc {
		t.Fatal("SetSymphonyService 应同步进程单例")
	}
}
