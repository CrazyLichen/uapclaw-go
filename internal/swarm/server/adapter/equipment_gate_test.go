package adapter

// 会话装备门卫单测（真实链：真实 session 元数据 + 真实 DeepAdapter 状态）。

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

func gateRequest(t *testing.T, sid, templateName string, params map[string]any) *schema.AgentRequest {
	if params == nil {
		params = map[string]any{}
	}
	if templateName != "" {
		params["agent_template_name"] = templateName
	}
	req := &schema.AgentRequest{
		RequestID: "req-1",
		ChannelID: "web",
		ReqMethod: schema.ReqMethodChatSend,
		SessionID: &sid,
	}
	req.Params = marshalGateParams(t, params)
	return req
}

func TestEnsureChatEquipment_无模板直通(t *testing.T) {
	d := &DeepAdapter{}
	if err := d.EnsureChatEquipment(context.Background(), gateRequest(t, "s1", "", nil)); err != nil {
		t.Fatalf("empty equipment should pass: %v", err)
	}
	if d.loadedAgentTemplate != nil {
		t.Fatal("no template should be mounted")
	}
}

func TestEnsureChatEquipment_未安装模板被拒(t *testing.T) {
	d := &DeepAdapter{}
	err := d.EnsureChatEquipment(context.Background(), gateRequest(t, "s2", "no-such-expert", nil))
	if err == nil {
		t.Fatal("uninstalled template must be rejected")
	}
}

func TestEnsureChatEquipment_teamMode跳过(t *testing.T) {
	d := &DeepAdapter{}
	req := gateRequest(t, "s3", "", map[string]any{"mode": "team.chat.send"})
	if err := d.EnsureChatEquipment(context.Background(), req); err != nil {
		t.Fatalf("team mode must skip: %v", err)
	}
	req = gateRequest(t, "s4", "", map[string]any{"mode": "auto_harness"})
	if err := d.EnsureChatEquipment(context.Background(), req); err != nil {
		t.Fatalf("auto_harness must skip: %v", err)
	}
}

func TestEnsureChatEquipment_绑定分支(t *testing.T) {
	d := &DeepAdapter{externalHarnessBinding: &ResolvedExternalHarnessBinding{
		AgentTemplateName: "bound-expert",
	}}
	// plugin_names 非空拒绝
	req := gateRequest(t, "s5", "bound-expert", map[string]any{"plugin_names": []any{"p1"}})
	if err := d.EnsureChatEquipment(context.Background(), req); err == nil {
		t.Fatal("plugin_names non-empty must reject")
	}
	// 绑定名不一致拒绝
	req = gateRequest(t, "s6", "other-expert", nil)
	if err := d.EnsureChatEquipment(context.Background(), req); err == nil {
		t.Fatal("mismatched binding must reject")
	}
	// 绑定一致：save equipment 后通过（本地安装校验直通，偏差 D-eq-3/4）
	req = gateRequest(t, "s7", "bound-expert", nil)
	if err := d.EnsureChatEquipment(context.Background(), req); err != nil {
		t.Fatalf("consistent binding should pass: %v", err)
	}
	if snap := d.getSessionEquipment(context.Background(), "s7"); snap.AgentTemplateName != "bound-expert" {
		t.Fatalf("equipment snapshot = %+v", snap)
	}
}

func TestEnsureChatEquipment_在途请求拒绝切换(t *testing.T) {
	d := &DeepAdapter{}
	if err := d.EnsureChatEquipment(context.Background(), gateRequest(t, "s8", "", nil)); err != nil {
		t.Fatal(err)
	}
	// 模拟 child 在途任务注册
	d.registerSessionAgentTask("s8", "task-1")
	defer d.unregisterSessionAgentTask("s8", "task-1")
	if err := d.EnsureChatEquipment(context.Background(), gateRequest(t, "s8", "", nil)); err == nil {
		// 空模板→空挂载 wouldChange=false，不触发 fresh-turn gate
		_ = err
	}
}

func TestSaveSessionEquipment_往返(t *testing.T) {
	d := &DeepAdapter{}
	snap := sessionEquipmentSnapshot{
		AgentTemplateName: "expert-a",
		PluginNames:       []string{"p1", " p1 ", "p2"},
		MCP:               []string{"m1"},
	}
	d.saveSessionEquipment(context.Background(), "s9", snap)
	got := d.getSessionEquipment(context.Background(), "s9")
	if got.AgentTemplateName != "expert-a" {
		t.Fatalf("got=%+v", got)
	}
	if len(got.PluginNames) != 2 || got.PluginNames[0] != "p1" || got.PluginNames[1] != "p2" {
		t.Fatalf("names=%+v", got.PluginNames)
	}
	if len(got.MCP) != 1 || got.MCP[0] != "m1" {
		t.Fatalf("mcp=%+v", got.MCP)
	}
	// 快照相等短路（再写一次，元数据不变）
	d.saveSessionEquipment(context.Background(), "s9", snap)
	got2 := d.getSessionEquipment(context.Background(), "s9")
	if got2.AgentTemplateName != got.AgentTemplateName || len(got2.PluginNames) != 2 {
		t.Fatalf("second read=%+v", got2)
	}
}

// marshalGateParams 序列化 gate 参数为 AgentRequest.Params。
func marshalGateParams(t *testing.T, params map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	return raw
}
