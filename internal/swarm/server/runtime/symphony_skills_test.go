package runtime

import (
	"context"
	"encoding/json"
	"testing"

	swarmtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
	swruntimesymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/skill"
)

// TestNewUapClaw_注入Symphony服务 验证构造期把进程单例传入 SkillManager。
func TestNewUapClaw_注入Symphony服务(t *testing.T) {
	prev := swarmtools.GetSwarmSymphonyService()
	t.Cleanup(func() { swarmtools.SetSwarmSymphonyService(prev) })

	root := t.TempDir()
	cfg := swarmcommon.SymphonyConfigFromDict(map[string]any{
		"enabled": true,
		"paths": map[string]any{
			"skills_root": root + "/skills",
			"graph_dir":   root + "/graph",
		},
	})
	svc := swruntimesymphony.NewSwarmSymphonyService()
	svc.ConfigProvider = func() (*swarmcommon.SymphonyConfig, error) { return cfg, nil }
	t.Cleanup(func() { _ = svc.Close() })
	swarmtools.SetSwarmSymphonyService(svc)

	uc := NewUapClaw()
	result, err := uc.skillManager.HandleSkillsGraphStatus(context.Background(), nil)
	if err != nil {
		t.Fatalf("HandleSkillsGraphStatus 失败: %v", err)
	}
	if result["detail"] == "Symphony service is not initialized" {
		t.Fatal("NewUapClaw 未向 SkillManager 注入 Symphony 服务")
	}
	if _, ok := result["build_progress"]; !ok {
		t.Fatalf("build_progress 缺失: %v", result)
	}
}

func TestHandleSkillsRequest_1611控制面方法(t *testing.T) {
	root := t.TempDir()
	cfg := swarmcommon.SymphonyConfigFromDict(map[string]any{
		"enabled": true,
		"paths": map[string]any{
			"skills_root": root + "/skills",
			"graph_dir":   root + "/graph",
		},
	})
	svc := swruntimesymphony.NewSwarmSymphonyService()
	svc.ConfigProvider = func() (*swarmcommon.SymphonyConfig, error) { return cfg, nil }
	t.Cleanup(func() { _ = svc.Close() })

	sm := skill.NewSkillManager(root)
	sm.SetSymphonyService(svc)
	uc := &UapClawSwarm{skillManager: sm}

	raw, err := json.Marshal(map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := uc.handleSkillsRequest(context.Background(), &schema.AgentRequest{
		RequestID: "req-1611", ChannelID: "web",
		ReqMethod: schema.ReqMethodSkillsGraphStatus, Params: json.RawMessage(raw),
	})
	if err != nil {
		t.Fatalf("handleSkillsRequest 失败: %v", err)
	}
	if resp == nil || !resp.OK {
		t.Fatalf("resp=%+v", resp)
	}
	if resp.Payload == nil {
		t.Fatal("payload 不应为 nil")
	}
}
