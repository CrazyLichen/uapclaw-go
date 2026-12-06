package message_handler

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/swarm/e2a"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// ──────────────────────────── 非导出函数测试 ────────────────────────────

// kbEventPushWire 构造与 server writeResponse 同款的 kb_event 信封推送 wire
// （EncodeAgentResponseForWire：payload.kb_event = {event, data}）
func kbEventPushWire(requestID, channelID, sessionID string, eventName string, data map[string]any) map[string]any {
	resp := schema.NewAgentResponse(requestID, channelID,
		schema.WithPayload(map[string]any{"kb_event": map[string]any{"event": eventName, "data": data}}))
	return e2a.EncodeAgentResponseForWire(resp, requestID, 0)
}

// TestHandleAgentServerPush_kbEvent 31.5 收编批：kb_event 信封推送转对应 event 帧
// （对齐 cron.response 拦截先例；不进机器人消息时间线，EnableStreaming=false）
func TestHandleAgentServerPush_kbEvent(t *testing.T) {
	mh := createTestMessageHandlerWithTransport()

	wire := kbEventPushWire("kb-push-1", "web", "sess-1", "kb.search.event", map[string]any{
		"search_id": "s1", "phase": "hits",
	})
	mh.handleAgentServerPush(wire)

	msgs := drainRobotMessages(mh, 200*time.Millisecond)
	if len(msgs) != 1 {
		t.Fatalf("message count = %d, want 1", len(msgs))
	}
	out := msgs[0]
	if out.Type != "event" {
		t.Errorf("type = %q, want event", out.Type)
	}
	if out.EventType != "kb.search.event" {
		t.Errorf("event = %q, want kb.search.event", out.EventType)
	}
	if out.ID != "kb-push-1" {
		t.Errorf("ID = %q, want kb-push-1", out.ID)
	}
	// 推送帧无 session 注册：sessionID 走 streamSessions 回退为空（30.2 推送同款真实行为）
	if out.ChannelID != "web" {
		t.Errorf("routing channel = %q, want web", out.ChannelID)
	}
	if out.EnableStreaming {
		t.Error("enable_streaming should be false")
	}
	if out.Timestamp <= 0 {
		t.Error("timestamp should be set")
	}
	if out.Payload["search_id"] != "s1" {
		t.Errorf("payload should carry event data unwrapped: %v", out.Payload)
	}
	if _, err := json.Marshal(out); err != nil {
		t.Errorf("message should marshal: %v", err)
	}
}

// TestHandleAgentServerPush_kbEvent_session回退 session_id 缺省走 streamSessions 回退
// （无注册则空 session，帧仍按 channelID 发出）
func TestHandleAgentServerPush_kbEvent_session回退(t *testing.T) {
	mh := createTestMessageHandlerWithTransport()

	wire := kbEventPushWire("kb-push-2", "web", "", "kb.search.event", map[string]any{
		"search_id": "s2", "phase": "started",
	})
	mh.handleAgentServerPush(wire)

	msgs := drainRobotMessages(mh, 200*time.Millisecond)
	if len(msgs) != 1 {
		t.Fatalf("message count = %d, want 1", len(msgs))
	}
	if msgs[0].EventType != "kb.search.event" {
		t.Errorf("event = %q", msgs[0].EventType)
	}
}
