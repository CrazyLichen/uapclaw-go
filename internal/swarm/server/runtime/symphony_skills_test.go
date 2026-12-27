package runtime

import (
	"context"
	"encoding/json"
	"errors"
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

func TestHandleSkillsRequest_注入会话与渠道参数(t *testing.T) {
	method := schema.ReqMethodSkillsExperienceRequest
	previous := skill.SkillRoutes[method]
	t.Cleanup(func() { skill.SkillRoutes[method] = previous })
	var captured map[string]any
	skill.SkillRoutes[method] = func(_ *skill.SkillManager, _ context.Context, params map[string]any) (map[string]any, error) {
		captured = params
		return map[string]any{"success": true}, nil
	}
	sessionID := "sess-inject"
	uc := &UapClawSwarm{skillManager: skill.NewSkillManager(t.TempDir())}
	req := &schema.AgentRequest{
		RequestID: "req-inject", ChannelID: "web", SessionID: &sessionID,
		ReqMethod: method, Params: json.RawMessage(`{"recipe_id":"recipe-1","recipe_version":1}`),
	}
	resp, err := uc.handleSkillsRequest(context.Background(), req)
	if err != nil {
		t.Fatalf("handleSkillsRequest 失败: %v", err)
	}
	if resp == nil || !resp.OK {
		t.Fatalf("resp=%+v", resp)
	}
	if captured["_session_id"] != "sess-inject" {
		t.Fatalf("_session_id=%v", captured["_session_id"])
	}
	if captured["_channel_id"] != "web" {
		t.Fatalf("_channel_id=%v", captured["_channel_id"])
	}
}

// TestRunMessageDirect_技能错误不被吞掉 验证无状态技能 handler 返回错误时直接上抛，
// 不会因 resp==nil 被忽略并落入普通对话路径。
func TestRunMessageDirect_技能错误不被吞掉(t *testing.T) {
	method := schema.ReqMethodSkillsFilesList
	previous := skill.SkillRoutes[method]
	t.Cleanup(func() { skill.SkillRoutes[method] = previous })
	skill.SkillRoutes[method] = func(_ *skill.SkillManager, _ context.Context, _ map[string]any) (map[string]any, error) {
		return nil, errors.New("boom")
	}
	uc := &UapClawSwarm{skillManager: skill.NewSkillManager(t.TempDir())}
	resp, err := uc.runMessageDirect(context.Background(), &schema.AgentRequest{
		RequestID: "req-skill-error", ChannelID: "web",
		ReqMethod: method, Params: json.RawMessage(`{"name":"x"}`),
	})
	if err == nil || err.Error() != "boom" {
		t.Fatalf("err=%v resp=%+v", err, resp)
	}
}
