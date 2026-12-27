package main

import (
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	swarmtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server"
	"github.com/uapclaw/uapclaw-go/internal/swarm/transport"
)

func TestWireSymphonyIntegration_注入服务(t *testing.T) {
	prev := swarmtools.GetSwarmSymphonyService()
	t.Cleanup(func() { swarmtools.SetSwarmSymphonyService(prev) })

	cfg, err := config.New("")
	if err != nil {
		t.Fatalf("config.New 失败: %v", err)
	}
	srv := server.NewAgentServer(cfg, transport.NewChannelTransport())
	wireSymphonyIntegration(srv)
	if swarmtools.GetSwarmSymphonyService() == nil {
		t.Fatal("进程 Symphony 服务不应为 nil")
	}
	wireSymphonyIntegration(nil)
}
