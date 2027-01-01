package message_handler

import (
	"testing"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/swarm/transport"
)

// fakeWebEventSink 记录会话定向事件调用，用于契约断言。
type fakeWebEventSink struct {
	scheduled []traceUpdateCall
	sent      []sessionEventCall
}

type traceUpdateCall struct {
	sessionID  string
	traceID    string
	revision   int64
	frameSeq   int64
	storeEpoch *string
	lifecycle  string
}

type sessionEventCall struct {
	sessionID string
	event     string
	payload   map[string]any
}

func (f *fakeWebEventSink) ScheduleTrajectoryUpdate(sessionID, traceID string, revision, frameSeq int64, storeEpoch *string, lifecycle string) {
	f.scheduled = append(f.scheduled, traceUpdateCall{sessionID, traceID, revision, frameSeq, storeEpoch, lifecycle})
}

func (f *fakeWebEventSink) SendSessionEvent(sessionID, event string, payload map[string]any) {
	f.sent = append(f.sent, sessionEventCall{sessionID, event, payload})
}

// traceUpdatePushWire 构造与 AgentServer sendPushDelivered 完全同形的 server_push wire。
func traceUpdatePushWire(sessionID string, payload map[string]any) map[string]any {
	return transport.BuildServerPushWire(map[string]any{
		"request_id": "trajectory:" + sessionID,
		"channel_id": "web",
		"session_id": sessionID,
		"payload":    payload,
		"is_complete": false,
	})
}

// TestHandleAgentServerPush_TraceUpdated 验证 trace.updated 校验与转发，且不进机器人消息流水。
func TestHandleAgentServerPush_TraceUpdated(t *testing.T) {
	mh := createTestMessageHandlerWithTransport()
	sink := &fakeWebEventSink{}
	mh.SetWebEventSink(sink)

	epoch := "epoch-1"
	wire := traceUpdatePushWire("sess-A", map[string]any{
		"event_type":  "trace.updated",
		"session_id":  "sess-A",
		"trace_id":    "trace-1",
		"revision":    3,
		"frame_seq":   7,
		"store_epoch": epoch,
		"lifecycle":   "final",
	})
	mh.handleAgentServerPush(wire)

	if len(sink.scheduled) != 1 {
		t.Fatalf("scheduled count = %d, want 1", len(sink.scheduled))
	}
	got := sink.scheduled[0]
	if got.sessionID != "sess-A" || got.traceID != "trace-1" || got.revision != 3 || got.frameSeq != 7 || got.lifecycle != "final" {
		t.Fatalf("scheduled = %+v, 与期望不符", got)
	}
	if got.storeEpoch == nil || *got.storeEpoch != epoch {
		t.Fatalf("store_epoch = %v, want %q", got.storeEpoch, epoch)
	}
	if msgs := drainRobotMessages(mh, 100*time.Millisecond); len(msgs) != 0 {
		t.Fatalf("trace.updated 不应进机器人消息流水，got %d", len(msgs))
	}
}

// TestHandleAgentServerPush_TraceUpdatedValidation 校验矩阵：非法 revision 丢弃，frame_seq 非法容错按 0。
func TestHandleAgentServerPush_TraceUpdatedValidation(t *testing.T) {
	cases := []struct {
		name       string
		payload    map[string]any
		wantRev    int64
		wantFrame  int64
		wantDrop   bool
	}{
		{"缺 session_id 回退 wire", map[string]any{"event_type": "trace.updated", "trace_id": "t1", "revision": 2}, 2, 0, false},
		{"缺 trace_id 丢弃", map[string]any{"event_type": "trace.updated", "session_id": "sess-A", "revision": 2}, 0, 0, true},
		{"revision 为 0 丢弃", map[string]any{"event_type": "trace.updated", "trace_id": "t1", "revision": 0}, 0, 0, true},
		{"revision 非整数丢弃", map[string]any{"event_type": "trace.updated", "trace_id": "t1", "revision": "abc"}, 0, 0, true},
		{"frame_seq 非法容错按 0", map[string]any{"event_type": "trace.updated", "trace_id": "t1", "revision": 4, "frame_seq": "bad"}, 4, 0, false},
		{"store_epoch 空", map[string]any{"event_type": "trace.updated", "trace_id": "t1", "revision": 5, "frame_seq": 9}, 5, 9, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mh := createTestMessageHandlerWithTransport()
			sink := &fakeWebEventSink{}
			mh.SetWebEventSink(sink)
			mh.handleAgentServerPush(traceUpdatePushWire("sess-A", tc.payload))
			if tc.wantDrop {
				if len(sink.scheduled) != 0 {
					t.Fatalf("应丢弃，got scheduled=%+v", sink.scheduled)
				}
				return
			}
			if len(sink.scheduled) != 1 {
				t.Fatalf("scheduled count = %d, want 1", len(sink.scheduled))
			}
			got := sink.scheduled[0]
			if got.revision != tc.wantRev || got.frameSeq != tc.wantFrame {
				t.Fatalf("got (revision=%d, frame_seq=%d), want (%d, %d)", got.revision, got.frameSeq, tc.wantRev, tc.wantFrame)
			}
			if msgs := drainRobotMessages(mh, 60*time.Millisecond); len(msgs) != 0 {
				t.Fatalf("非法/合法 trace.updated 均不应进机器人消息流水，got %d", len(msgs))
			}
		})
	}
}

// TestHandleAgentServerPush_DiagnosisPush 诊断事件剥离 event_type 后定向发送。
func TestHandleAgentServerPush_DiagnosisPush(t *testing.T) {
	for _, event := range []string{"trajectory.diagnosis.progress", "trajectory.diagnosis.status"} {
		t.Run(event, func(t *testing.T) {
			mh := createTestMessageHandlerWithTransport()
			sink := &fakeWebEventSink{}
			mh.SetWebEventSink(sink)
			wire := traceUpdatePushWire("sess-A", map[string]any{
				"event_type": event,
				"step":       "running",
				"percent":    50,
			})
			mh.handleAgentServerPush(wire)
			if len(sink.sent) != 1 {
				t.Fatalf("sent count = %d, want 1", len(sink.sent))
			}
			got := sink.sent[0]
			if got.sessionID != "sess-A" || got.event != event {
				t.Fatalf("sent = %+v, 与期望不符", got)
			}
			if _, ok := got.payload["event_type"]; ok {
				t.Fatalf("payload 不应含 event_type: %+v", got.payload)
			}
			if got.payload["step"] != "running" {
				t.Fatalf("payload.step = %v, want running", got.payload["step"])
			}
			if msgs := drainRobotMessages(mh, 60*time.Millisecond); len(msgs) != 0 {
				t.Fatalf("诊断事件不应进机器人消息流水，got %d", len(msgs))
			}
		})
	}
}
