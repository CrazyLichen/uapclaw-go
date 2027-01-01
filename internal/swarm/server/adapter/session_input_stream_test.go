package adapter

import (
	"context"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
)

// TestSessionOutputStreamGate_相位与抑制 标记翻译 + 输出盖章 + 补充输入期间旧阶段抑制。
func TestSessionOutputStreamGate_相位与抑制(t *testing.T) {
	gate := newSessionOutputStreamGate("req-1", nil)

	// 首次 output phase：applied_input_ids 为空 → chat.output_phase + input_timestamp
	phaseEvent := gate.handleMarker("session_output_phase", map[string]any{
		"output_phase_id":   "ph-1",
		"applied_input_ids": []string{},
	}, 1234)
	phaseOut := gate.noteChatPayload(phaseEvent, false)
	if et, _ := phaseOut["event_type"].(string); et != "chat.output_phase" {
		t.Fatalf("event_type=%q, want chat.output_phase", et)
	}
	if got, _ := phaseOut["input_timestamp"].(float64); got != 1234 {
		t.Fatalf("input_timestamp=%v, want 1234", phaseOut["input_timestamp"])
	}
	assertOrderPhase(t, phaseOut, "req-1", "ph-1", 1)
	if _, suppressed := phaseOut["output_suppressed"]; suppressed {
		t.Fatal("chat.output_phase 不应被抑制")
	}

	// 正常 delta 盖章，不抑制
	delta := gate.noteChatPayload(map[string]any{"event_type": "chat.delta", "content": "旧回答"}, false)
	assertOrderPhase(t, delta, "req-1", "ph-1", 2)
	if _, suppressed := delta["output_suppressed"]; suppressed {
		t.Fatal("无 pending input 时不应抑制")
	}

	// input_received 边界：加入 pending 但本身不抑制
	inputEv := gate.handleMarker("session_input_received", map[string]any{
		"input_request_id": "in-1",
		"content":          "改做 B",
		"timestamp":        float64(2000),
	}, 1234)
	inputOut := gate.noteChatPayload(inputEv, false)
	if et, _ := inputOut["event_type"].(string); et != "chat.input_received" {
		t.Fatalf("event_type=%q, want chat.input_received", et)
	}
	assertOrderPhase(t, inputOut, "req-1", "ph-1", 3)
	if _, suppressed := inputOut["output_suppressed"]; suppressed {
		t.Fatal("chat.input_received 本身不应被抑制")
	}

	// 边界后旧阶段 delta：被抑制
	suppressed := gate.noteChatPayload(map[string]any{"event_type": "chat.delta", "content": "旧尾巴"}, false)
	assertOrderPhase(t, suppressed, "req-1", "ph-1", 4)
	if v, _ := suppressed["output_suppressed"].(bool); !v {
		t.Fatal("pending input 后的旧阶段输出应打 output_suppressed")
	}

	// 新 phase 应用 in-1：解除抑制、换 phase id
	phase2Ev := gate.handleMarker("session_output_phase", map[string]any{
		"output_phase_id":   "ph-2",
		"applied_input_ids": []string{"in-1"},
	}, 1234)
	phase2Out := gate.noteChatPayload(phase2Ev, false)
	assertOrderPhase(t, phase2Out, "req-1", "ph-2", 5)
	if _, suppressed := phase2Out["output_suppressed"]; suppressed {
		t.Fatal("chat.output_phase 不应被抑制")
	}
	newDelta := gate.noteChatPayload(map[string]any{"event_type": "chat.delta", "content": "新回答"}, false)
	assertOrderPhase(t, newDelta, "req-1", "ph-2", 6)
	if _, suppressed := newDelta["output_suppressed"]; suppressed {
		t.Fatal("新 phase 输出不应被抑制")
	}

	// stream_end 时即使仍有 pending 也不抑制
	gate2 := newSessionOutputStreamGate("req-2", nil)
	_ = gate2.handleMarker("session_output_phase", map[string]any{
		"output_phase_id":   "ph-end",
		"applied_input_ids": []string{},
	}, 1)
	_ = gate2.handleMarker("session_input_received", map[string]any{"input_request_id": "in-x"}, 1)
	endFinal := gate2.noteChatPayload(map[string]any{"event_type": "chat.final", "content": "结束"}, true)
	if _, suppressed := endFinal["output_suppressed"]; suppressed {
		t.Fatal("streamEnd=true 时不应抑制收尾 final")
	}
}

// TestSessionOutputStreamGate_代次边界 首个可见 delta/final 消费一次 steering_generation_start。
func TestSessionOutputStreamGate_代次边界(t *testing.T) {
	guard := NewSessionInputGuard(newGuardTestAgent(), nil)
	drainCBC := agentinterfaces.NewAgentCallbackContext(nil,
		&agentinterfaces.SteeringDrainInputs{Pending: 1}, nil)
	if err := guard.beforeSteeringDrain(drainCBC); err != nil {
		t.Fatal(err)
	}
	gate := newSessionOutputStreamGate("req-gen", guard)
	// 空内容 final 不消费边界
	emptyFinal := gate.noteChatPayload(map[string]any{"event_type": "chat.final", "content": ""}, false)
	if _, ok := emptyFinal["steering_generation_start"]; ok {
		t.Fatal("空 final 不应消费代次边界")
	}
	delta := gate.noteChatPayload(map[string]any{"event_type": "chat.delta", "content": "新代次"}, false)
	if v, _ := delta["steering_generation_start"].(bool); !v {
		t.Fatal("首个可见 delta 应带 steering_generation_start")
	}
	next := gate.noteChatPayload(map[string]any{"event_type": "chat.delta", "content": "继续"}, false)
	if _, ok := next["steering_generation_start"]; ok {
		t.Fatal("代次边界只消费一次")
	}
}

// assertOrderPhase 断言 output_order/output_phase_id/timestamp 三件套。
func assertOrderPhase(t *testing.T, payload map[string]any, requestID, phaseID string, seq int) {
	t.Helper()
	if got, _ := payload["output_phase_id"].(string); got != phaseID {
		t.Fatalf("output_phase_id=%q, want %q", got, phaseID)
	}
	order, ok := payload["output_order"].(map[string]any)
	if !ok {
		t.Fatalf("output_order 缺失: %#v", payload)
	}
	if got, _ := order["request_id"].(string); got != requestID {
		t.Fatalf("output_order.request_id=%q, want %q", got, requestID)
	}
	if got, _ := order["sequence"].(int); got != seq {
		t.Fatalf("output_order.sequence=%v, want %d", order["sequence"], seq)
	}
	ts, _ := payload["timestamp"].(float64)
	if ts <= 0 {
		t.Fatalf("timestamp 应正数，实际 %#v", payload["timestamp"])
	}
}

// TestSessionOutputStreamGate_记账字段 note_chat_payload 完整记账：
// had_assistant_output / had_tool_output / emitted_terminal_chat_final /
// visible_answer_deltas（抑制输出不计入可见正文）。
func TestSessionOutputStreamGate_记账字段(t *testing.T) {
	gate := newSessionOutputStreamGate("req-book", nil)
	_ = gate.handleMarker("session_output_phase", map[string]any{
		"output_phase_id":   "ph-1",
		"applied_input_ids": []string{},
	}, 1)

	gate.noteChatPayload(map[string]any{"event_type": "chat.delta", "content": "可见"}, false)
	if !gate.hadAssistantOutput || len(gate.visibleAnswerDeltas) != 1 || gate.visibleAnswerDeltas[0] != "可见" {
		t.Fatalf("可见 delta 记账不符: %+v", gate)
	}
	_ = gate.handleMarker("session_input_received", map[string]any{"input_request_id": "in-1"}, 1)
	suppressed := gate.noteChatPayload(map[string]any{"event_type": "chat.delta", "content": "隐藏"}, false)
	if v, _ := suppressed["output_suppressed"].(bool); !v {
		t.Fatal("pending 期间 delta 应被抑制")
	}
	if len(gate.visibleAnswerDeltas) != 1 {
		t.Fatalf("被抑制 delta 不得进入 visible_answer_deltas: %v", gate.visibleAnswerDeltas)
	}
	gate.noteChatPayload(map[string]any{"event_type": "chat.reasoning", "content": "想"}, false)
	gate.noteChatPayload(map[string]any{"event_type": "chat.tool_call", "tool_call": map[string]any{}}, false)
	if !gate.hadToolOutput {
		t.Fatal("tool_call 应置 hadToolOutput")
	}
	gate.noteChatPayload(map[string]any{"event_type": "chat.final", "content": "隐藏答"}, false)
	if gate.emittedTerminalChatFinal {
		t.Fatal("被抑制 final 不得置 emittedTerminalChatFinal")
	}
	// 新相位应用输入后可见 final
	_ = gate.handleMarker("session_output_phase", map[string]any{
		"output_phase_id":   "ph-2",
		"applied_input_ids": []string{"in-1"},
	}, 1)
	gate.noteChatPayload(map[string]any{"event_type": "chat.final", "content": "新答"}, false)
	if !gate.emittedTerminalChatFinal {
		t.Fatal("可见 final 应置 emittedTerminalChatFinal")
	}
}

// TestSessionOutputStreamGate_流末尾兜底final判定
// 对齐 Python _should_emit_stream_end_chat_final：已发终态 final / 空 run 守卫 /
// 运行失败 / 消费取消 / Goal 活跃均不补发。
func TestSessionOutputStreamGate_流末尾兜底final判定(t *testing.T) {
	gate := newSessionOutputStreamGate("req-end", nil)
	if !gate.shouldEmitStreamEndChatFinal(false, false, false, false) {
		t.Fatal("正常流结束且无终态 final 应补发")
	}
	gate.emittedTerminalChatFinal = true
	if gate.shouldEmitStreamEndChatFinal(false, false, false, false) {
		t.Fatal("已发终态 final 不应补发")
	}
	fresh := newSessionOutputStreamGate("req-end2", nil)
	if fresh.shouldEmitStreamEndChatFinal(true, false, false, false) {
		t.Fatal("空 run 守卫武装后不应补发")
	}
	if fresh.shouldEmitStreamEndChatFinal(false, true, false, false) {
		t.Fatal("Goal 活跃不应补发")
	}
	if fresh.shouldEmitStreamEndChatFinal(false, false, true, false) {
		t.Fatal("运行失败不应补发")
	}
	if fresh.shouldEmitStreamEndChatFinal(false, false, false, true) {
		t.Fatal("消费者取消不应补发")
	}
}

// TestIsEmptyLLMRun_判定条件 对齐 Python _detect_empty_llm_run 的全部豁免条件。
func TestIsEmptyLLMRun_判定条件(t *testing.T) {
	gate := newSessionOutputStreamGate("req-empty", nil)
	st := newStreamParseState()
	if !isEmptyLLMRun(st, gate, "success", false, false, false, false) {
		t.Fatal("0 token 无输出应判空 run")
	}
	// 逐项豁免
	stTokens := newStreamParseState()
	stTokens.usage.TotalTokens = 1
	if isEmptyLLMRun(stTokens, gate, "success", false, false, false, false) {
		t.Fatal("有 token 不判空")
	}
	withAssistant := newSessionOutputStreamGate("r", nil)
	withAssistant.hadAssistantOutput = true
	if isEmptyLLMRun(st, withAssistant, "success", false, false, false, false) {
		t.Fatal("有 assistant 输出不判空")
	}
	withTool := newSessionOutputStreamGate("r", nil)
	withTool.hadToolOutput = true
	if isEmptyLLMRun(st, withTool, "success", false, false, false, false) {
		t.Fatal("有工具输出不判空")
	}
	if isEmptyLLMRun(st, gate, "error", false, false, false, false) {
		t.Fatal("status=error 不判空")
	}
	if isEmptyLLMRun(st, gate, "success", true, false, false, false) {
		t.Fatal("消费者取消不判空")
	}
	withAsk := newStreamParseState()
	withAsk.emittedAskUserIDs["q1"] = true
	if isEmptyLLMRun(withAsk, gate, "success", false, false, false, false) {
		t.Fatal("交互挂起不判空")
	}
	for i, flags := range [][3]bool{{true, false, false}, {false, true, false}, {false, false, true}} {
		if isEmptyLLMRun(st, gate, "success", false, flags[0], flags[1], flags[2]) {
			t.Fatalf("豁免条件 %d 未生效: %+v", i, flags)
		}
	}
}

// TestNextStreamChunk_取消与正常关闭 区分流正常关闭与 ctx 取消提前退出。
func TestNextStreamChunk_取消与正常关闭(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ch := make(chan stream.Schema)
	_, ok, cancelled := nextStreamChunk(ctx, ch)
	if ok || !cancelled {
		t.Fatalf("ctx 已取消时应返回 cancelled=true, ok=%v cancelled=%v", ok, cancelled)
	}

	closed := make(chan stream.Schema)
	close(closed)
	_, ok, cancelled = nextStreamChunk(context.Background(), closed)
	if ok || cancelled {
		t.Fatalf("通道正常关闭不应判为取消, ok=%v cancelled=%v", ok, cancelled)
	}
}
