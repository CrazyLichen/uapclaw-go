package server

import (
	"context"
	"testing"

	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
	swruntimesymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

func TestSymphonyGraphHandlers_未装配报错(t *testing.T) {
	server := &AgentServer{}
	if _, err := server.handleSymphonyGraphStatus(context.Background(), &schema.AgentRequest{RequestID: "r1"}); err == nil {
		t.Fatal("未装配应报错")
	}
	if _, err := server.handleSymphonyGraph(context.Background(), &schema.AgentRequest{RequestID: "r1"}); err == nil {
		t.Fatal("未装配应报错")
	}
}

func TestSymphonyGraphHandlers_已装配空根(t *testing.T) {
	server := &AgentServer{}
	svc := swruntimesymphony.NewSwarmSymphonyService()
	withSymphonyTempConfig(t, svc)
	server.SetSymphonyService(svc)
	resp, err := server.handleSymphonyGraphStatus(context.Background(), &schema.AgentRequest{RequestID: "r1", ChannelID: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	if !resp.OK || resp.Payload == nil {
		t.Fatalf("resp = %+v", resp)
	}
	resp2, err := server.handleSymphonyGraph(context.Background(), &schema.AgentRequest{RequestID: "r2", ChannelID: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	if resp2.Payload["success"] != false {
		t.Fatalf("空根 graph = %v", resp2.Payload)
	}
	if resp2.RequestID != "r2" {
		t.Fatal("request_id 透传")
	}
}

func withSymphonyTempConfig(t *testing.T, svc *swruntimesymphony.SwarmSymphonyService) {
	t.Helper()
	root := t.TempDir()
	config := swarmcommon.SymphonyConfigFromDict(map[string]any{
		"paths": map[string]any{"skills_root": root + "/skills", "graph_dir": root + "/graph"},
	})
	svc.ConfigProvider = func() (*swarmcommon.SymphonyConfig, error) {
		return config, nil
	}
}
