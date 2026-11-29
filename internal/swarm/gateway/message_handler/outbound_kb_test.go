package message_handler

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/swarm/e2a"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// ──────────────────────────── 非导出函数测试 ────────────────────────────

// kbTaskEventPushWire 构造与 server writeResponse 同款的 kb_task_event 推送 wire
// （EncodeAgentResponseForWire：payload 携带 kb_task_event，ReqMethod=kb.task.event）
func kbTaskEventPushWire(requestID, channelID, sessionID string, event map[string]any) map[string]any {
	resp := schema.NewAgentResponse(requestID, channelID,
		schema.WithPayload(map[string]any{"kb_task_event": event}))
	return e2a.EncodeAgentResponseForWire(resp, requestID, 0)
}

// TestHandleAgentServerPush_kbTaskEvent 30.8：kb_task_event 推送转 kb.task.event event 帧
// （对齐 cron.response 拦截先例；不进机器人消息时间线，EnableStreaming=false）
func TestHandleAgentServerPush_kbTaskEvent(t *testing.T) {
	mh := createTestMessageHandlerWithTransport()

	wire := kbTaskEventPushWire("kb-push-1", "web", "sess-1", map[string]any{
		"task_id": "t1", "doc_id": "d1", "kb_id": "k1",
		"stage": "parsing", "phase": "started", "timestamp": float64(1),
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
	if out.EventType != "kb.task.event" {
		t.Errorf("event = %q, want kb.task.event", out.EventType)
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
	if out.Payload["kb_task_event"] == nil {
		t.Errorf("payload should carry kb_task_event: %v", out.Payload)
	}
	if _, err := json.Marshal(out); err != nil {
		t.Errorf("message should marshal: %v", err)
	}
}

// TestHandleAgentServerPush_kbTaskEvent_session回退 session_id 缺省走 streamSessions 回退
// （无注册则空 session，帧仍按 channelID 发出）
func TestHandleAgentServerPush_kbTaskEvent_session回退(t *testing.T) {
	mh := createTestMessageHandlerWithTransport()

	wire := kbTaskEventPushWire("kb-push-2", "web", "", map[string]any{
		"task_id": "t2", "phase": "status", "status": "completed",
	})
	mh.handleAgentServerPush(wire)

	msgs := drainRobotMessages(mh, 200*time.Millisecond)
	if len(msgs) != 1 {
		t.Fatalf("message count = %d, want 1", len(msgs))
	}
	if msgs[0].EventType != "kb.task.event" {
		t.Errorf("event = %q", msgs[0].EventType)
	}
}
