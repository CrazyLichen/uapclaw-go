package adapter

import (
	"testing"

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
