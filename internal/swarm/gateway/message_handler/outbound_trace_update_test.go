package message_handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/channel_manager/web"
	"github.com/uapclaw/uapclaw-go/internal/swarm/transport"
)

// traceUpdatePushWire 构造与 AgentServer sendPushDelivered 完全同形的 server_push wire。
func traceUpdatePushWire(sessionID string, payload map[string]any) map[string]any {
	return transport.BuildServerPushWire(map[string]any{
		"request_id":  "trajectory:" + sessionID,
		"channel_id":  "web",
		"session_id":  sessionID,
		"payload":     payload,
		"is_complete": false,
	})
}

// newTraceUpdateWebChannel 起真实 WebChannel + WS 测试服务，用于验证会话定向事件真实下发。
func newTraceUpdateWebChannel(t *testing.T) (*web.WebChannel, string) {
	t.Helper()
	wc := web.NewWebChannel(web.WebChannelConfig{Enabled: true}, nil, nil)
	web.RegisterWebHandlers(&web.WebHandlersBindParams{Channel: wc})
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", wc.HandleWebSocket)
	srv := httptest.NewServer(mux)
	t.Cleanup(func() {
		_ = wc.Stop(context.Background())
		srv.Close()
	})
	return wc, "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
}

// dialTestSessionConn 建立 WS 连接并发送带 session_id 的 channel.get，触发连接会话登记。
func dialTestSessionConn(t *testing.T, wsURL, sessionID string) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("WebSocket 连接失败: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	frame := map[string]any{
		"type": "req", "id": "bind-" + sessionID, "method": "channel.get",
		"params": map[string]any{"session_id": sessionID},
	}
	data, _ := json.Marshal(frame)
	if err := conn.WriteMessage(websocket.TextMessage, data); err != nil {
		t.Fatalf("发送 channel.get 失败: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, err := conn.ReadMessage(); err != nil {
		t.Fatalf("读取 channel.get 响应失败: %v", err)
	}
	return conn
}

// testWSFrameReader 异步读取 WS 帧，避免读超时粘性影响事件帧等待。
type testWSFrameReader struct {
	frames chan map[string]any
}

// newTestWSFrameReader 启动读取协程。
func newTestWSFrameReader(t *testing.T, conn *websocket.Conn) *testWSFrameReader {
	t.Helper()
	reader := &testWSFrameReader{frames: make(chan map[string]any, 16)}
	go func() {
		defer close(reader.frames)
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var frame map[string]any
			if json.Unmarshal(data, &frame) != nil {
				continue
			}
			reader.frames <- frame
		}
	}()
	return reader
}

// waitEvent 等待指定 event 帧。
func (r *testWSFrameReader) waitEvent(t *testing.T, event string, timeout time.Duration) map[string]any {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case frame, ok := <-r.frames:
			if !ok {
				t.Fatalf("WS 连接已关闭，未收到 event=%s", event)
			}
			if frame["type"] == "event" && frame["event"] == event {
				return frame
			}
		case <-deadline:
			t.Fatalf("超时未收到 event=%s", event)
		}
	}
}

// expectNoEvent 在等待窗口内断言没有 event 帧到达。
func (r *testWSFrameReader) expectNoEvent(t *testing.T, wait time.Duration) {
	t.Helper()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		select {
		case frame, ok := <-r.frames:
			if !ok {
				return
			}
			if frame["type"] == "event" {
				t.Fatalf("不应收到 event 帧: %+v", frame)
			}
		case <-timer.C:
			return
		}
	}
}

// TestHandleAgentServerPush_TraceUpdated 验证 trace.updated 校验与转发，且不进机器人消息流水。
func TestHandleAgentServerPush_TraceUpdated(t *testing.T) {
	wc, wsURL := newTraceUpdateWebChannel(t)
	mh := createTestMessageHandlerWithTransport()
	mh.SetWebChannel(wc)
	conn := dialTestSessionConn(t, wsURL, "sess-A")
	reader := newTestWSFrameReader(t, conn)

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

	frame := reader.waitEvent(t, "trace.updated", 2*time.Second)
	payload, ok := frame["payload"].(map[string]any)
	if !ok {
		t.Fatalf("payload 类型异常: %+v", frame["payload"])
	}
	if payload["session_id"] != "sess-A" || payload["trace_id"] != "trace-1" ||
		payload["revision"] != float64(3) || payload["frame_seq"] != float64(7) ||
		payload["store_epoch"] != epoch || payload["lifecycle"] != "final" {
		t.Fatalf("trace.updated payload = %+v, 与期望不符", payload)
	}
	if msgs := drainRobotMessages(mh, 100*time.Millisecond); len(msgs) != 0 {
		t.Fatalf("trace.updated 不应进机器人消息流水，got %d", len(msgs))
	}
}

// TestHandleAgentServerPush_TraceUpdatedValidation 校验矩阵：非法 revision 丢弃，frame_seq 非法容错按 0。
func TestHandleAgentServerPush_TraceUpdatedValidation(t *testing.T) {
	cases := []struct {
		name      string
		payload   map[string]any
		wantRev   int64
		wantFrame int64
		wantDrop  bool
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
			wc, wsURL := newTraceUpdateWebChannel(t)
			mh := createTestMessageHandlerWithTransport()
			mh.SetWebChannel(wc)
			conn := dialTestSessionConn(t, wsURL, "sess-A")
			reader := newTestWSFrameReader(t, conn)

			mh.handleAgentServerPush(traceUpdatePushWire("sess-A", tc.payload))
			if tc.wantDrop {
				reader.expectNoEvent(t, 100*time.Millisecond)
			} else {
				frame := reader.waitEvent(t, "trace.updated", 2*time.Second)
				payload, _ := frame["payload"].(map[string]any)
				if payload["revision"] != float64(tc.wantRev) || payload["frame_seq"] != float64(tc.wantFrame) {
					t.Fatalf("payload = %+v, want revision=%d frame_seq=%d", payload, tc.wantRev, tc.wantFrame)
				}
			}
			if msgs := drainRobotMessages(mh, 60*time.Millisecond); len(msgs) != 0 {
				t.Fatalf("trace.updated 不应进机器人消息流水，got %d", len(msgs))
			}
		})
	}
}

// TestHandleAgentServerPush_DiagnosisPush 诊断事件剥离 event_type 后定向发送。
func TestHandleAgentServerPush_DiagnosisPush(t *testing.T) {
	for _, event := range []string{"trajectory.diagnosis.progress", "trajectory.diagnosis.status"} {
		t.Run(event, func(t *testing.T) {
			wc, wsURL := newTraceUpdateWebChannel(t)
			mh := createTestMessageHandlerWithTransport()
			mh.SetWebChannel(wc)
			connA := dialTestSessionConn(t, wsURL, "sess-A")
			readerA := newTestWSFrameReader(t, connA)
			connB := dialTestSessionConn(t, wsURL, "sess-B")
			readerB := newTestWSFrameReader(t, connB)

			wire := traceUpdatePushWire("sess-A", map[string]any{
				"event_type": event,
				"step":       "running",
				"percent":    50,
			})
			mh.handleAgentServerPush(wire)

			frame := readerA.waitEvent(t, event, 2*time.Second)
			got, ok := frame["payload"].(map[string]any)
			if !ok {
				t.Fatalf("payload 类型异常: %+v", frame["payload"])
			}
			if _, ok := got["event_type"]; ok {
				t.Fatalf("payload 不应含 event_type: %+v", got)
			}
			if got["step"] != "running" {
				t.Fatalf("payload.step = %v, want running", got["step"])
			}
			readerB.expectNoEvent(t, 100*time.Millisecond)
			if msgs := drainRobotMessages(mh, 60*time.Millisecond); len(msgs) != 0 {
				t.Fatalf("诊断事件不应进机器人消息流水，got %d", len(msgs))
			}
		})
	}
}
