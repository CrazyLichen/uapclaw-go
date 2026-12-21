// tool_stream_events.go 单元测试（16.6b Task 5）。
package symphony

import (
	"testing"

	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	teamtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
)

// TestSymphonyToolStreamHandler_Matches与进度绑定 compose 命中绑定进度
// 回调，非 compose 全跳过（Python matches/bind_progress）。
func TestSymphonyToolStreamHandler_Matches与进度绑定(t *testing.T) {
	handler := NewSymphonyToolStreamHandler()
	sess := newRailSession(t)
	cbc := agentinterfaces.NewAgentCallbackContext(nil,
		&agentinterfaces.InvokeInputs{}, sess)
	composeCall := &llmschema.ToolCall{ID: "t1", Name: "symphony_compose_graph"}

	handler.BindProgress(cbc, composeCall)
	if _, ok := cbc.GetExtra(teamtools.SymphonyToolProgressExtraKey); !ok {
		t.Fatal("compose 应绑定进度回调")
	}
	// 非 compose 不绑定
	otherCbc := agentinterfaces.NewAgentCallbackContext(nil,
		&agentinterfaces.InvokeInputs{}, sess)
	handler.BindProgress(otherCbc, &llmschema.ToolCall{ID: "t2", Name: "skill_tool"})
	if _, ok := otherCbc.GetExtra(teamtools.SymphonyToolProgressExtraKey); ok {
		t.Fatal("非 compose 不应绑定")
	}
	handler.ResetProgress(cbc)
	if _, ok := cbc.GetExtra(teamtools.SymphonyToolProgressExtraKey); ok {
		t.Fatal("reset 后应清空")
	}
}

// TestSymphonyToolStreamHandler_进度帧形状 graph 事件 → tool_update 帧
// 直写会话流；无 graph 事件不写（Python _emit_progress :95-121）。
func TestSymphonyToolStreamHandler_进度帧形状(t *testing.T) {
	handler := NewSymphonyToolStreamHandler()
	sess := newRailSession(t)
	cbc := agentinterfaces.NewAgentCallbackContext(nil,
		&agentinterfaces.InvokeInputs{}, sess)
	composeCall := &llmschema.ToolCall{ID: "t1", Name: "symphony_compose_graph"}
	handler.BindProgress(cbc, composeCall)

	bound, _ := cbc.GetExtra(teamtools.SymphonyToolProgressExtraKey)
	cb, ok := bound.(teamtools.ToolProgressCallback)
	if !ok {
		t.Fatal("进度回调类型不符")
	}
	// 无 graph 事件 → 不出帧（静默）
	cb(map[string]any{"stage": "s"})
	// graph 事件 → tool_update 帧直写会话流（真会话 WriteStream，不 panic
	// 即通过；帧内容校验由集成套件承载真链）
	cb(map[string]any{"graph": map[string]any{"stage": "beam"}})
}

// TestSymphonyToolStreamHandler_直显收束 direct_display 文案 → force finish；
// continue_after_display 豁免（Python request_force_finish）。
func TestSymphonyToolStreamHandler_直显收束(t *testing.T) {
	handler := NewSymphonyToolStreamHandler()
	sess := newRailSession(t)
	cbc := agentinterfaces.NewAgentCallbackContext(nil,
		&agentinterfaces.InvokeInputs{}, sess)
	composeCall := &llmschema.ToolCall{ID: "t1", Name: "symphony_compose_graph"}

	handler.RequestForceFinish(cbc, composeCall, map[string]any{
		"direct_display": true, "content": "构建超时文案",
	})
	ff := cbc.ConsumeForceFinish()
	if ff == nil || ff.Result["output"] != "构建超时文案" || ff.Result["result_type"] != "answer" {
		t.Fatalf("直显应收束: %v", ff)
	}
	// continue_after_display=true → 豁免
	cbc2 := agentinterfaces.NewAgentCallbackContext(nil,
		&agentinterfaces.InvokeInputs{}, sess)
	handler.RequestForceFinish(cbc2, composeCall, map[string]any{
		"direct_display": true, "content": "x", "continue_after_display": true,
	})
	if cbc2.HasForceFinishRequest() {
		t.Fatal("continue_after_display 应豁免收束")
	}
	// 非 compose 工具不收束
	cbc3 := agentinterfaces.NewAgentCallbackContext(nil,
		&agentinterfaces.InvokeInputs{}, sess)
	handler.RequestForceFinish(cbc3, &llmschema.ToolCall{ID: "t9", Name: "skill_tool"}, map[string]any{
		"direct_display": true, "content": "x",
	})
	if cbc3.HasForceFinishRequest() {
		t.Fatal("非 compose 不应收束")
	}
}

// TestSymphonyToolStreamHandler_结果透传 graph_status/graph_build 透传
// （Python enrich_result_payload）。
func TestSymphonyToolStreamHandler_结果透传(t *testing.T) {
	handler := NewSymphonyToolStreamHandler()
	composeCall := &llmschema.ToolCall{ID: "t1", Name: "symphony_compose_graph"}
	payload := map[string]any{"success": true}
	raw := map[string]any{"success": true, "graph_status": map[string]any{"exists": true}, "noise": 1}
	handler.EnrichResultPayload(composeCall, payload, raw)
	if _, ok := payload["graph_status"]; !ok {
		t.Fatal("graph_status 应透传")
	}
	if _, ok := payload["noise"]; ok {
		t.Fatal("白名单外不透传")
	}
}
