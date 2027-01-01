package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

// newTraceUpdateTestChannel 起一个真实 WS 测试通道。
func newTraceUpdateTestChannel(t *testing.T) (*WebChannel, string, func()) {
	t.Helper()
	wc := NewWebChannel(WebChannelConfig{Enabled: true}, nil, nil)
	RegisterWebHandlers(&WebHandlersBindParams{Channel: wc})
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", wc.HandleWebSocket)
	srv := httptest.NewServer(mux)
	return wc, "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws", srv.Close
}

// dialSessionConn 建立 WS 连接并发送带 session_id 的 req，触发 trackConnSession。
func dialSessionConn(t *testing.T, wsURL, sessionID string) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	require.NoError(t, err)
	frame := map[string]any{
		"type": "req", "id": "bind-" + sessionID, "method": "channel.get",
		"params": map[string]any{"session_id": sessionID},
	}
	data, _ := json.Marshal(frame)
	require.NoError(t, conn.WriteMessage(websocket.TextMessage, data))
	// 读掉绑定请求的 res 帧
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _, err = conn.ReadMessage()
	require.NoError(t, err)
	return conn
}

// readEventFrame 读取一条 WS event 帧，跳过非 event 帧。
func readEventFrame(t *testing.T, conn *websocket.Conn, event string, wait time.Duration) map[string]any {
	t.Helper()
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
		_, data, err := conn.ReadMessage()
		if err != nil {
			continue
		}
		var frame map[string]any
		if err := json.Unmarshal(data, &frame); err != nil {
			continue
		}
		if frame["type"] == "event" && frame["event"] == event {
			return frame
		}
	}
	t.Fatalf("超时未收到 event=%s", event)
	return nil
}

// TestScheduleTrajectoryUpdate_MergeWatermarks 验证双水位合并：低水位不覆盖高水位，帧水位独立推进。
func TestScheduleTrajectoryUpdate_MergeWatermarks(t *testing.T) {
	wc := NewWebChannel(WebChannelConfig{Enabled: true}, nil, nil)
	wc.ScheduleTrajectoryUpdate("sess-A", "trace-1", 5, 10, nil, "final")
	wc.ScheduleTrajectoryUpdate("sess-A", "trace-1", 3, 20, nil, "final")
	got := lookupTrajectoryUpdate(t, wc, trajectoryUpdateKey{"sess-A", "trace-1"})
	require.Equal(t, int64(5), got.Revision)
	require.Equal(t, int64(10), got.FrameSeq, "低 revision 不得覆盖高水位，即便其 frame_seq 更高")
	// 同 revision 但更高 frame_seq 应覆盖
	wc.ScheduleTrajectoryUpdate("sess-A", "trace-1", 5, 25, nil, "final")
	got = lookupTrajectoryUpdate(t, wc, trajectoryUpdateKey{"sess-A", "trace-1"})
	require.Equal(t, int64(5), got.Revision)
	require.Equal(t, int64(25), got.FrameSeq)
	// 不同 trace 独立
	wc.ScheduleTrajectoryUpdate("sess-A", "trace-2", 1, 1, nil, "final")
	wc.trajectoryMu.Lock()
	defer wc.trajectoryMu.Unlock()
	require.Len(t, wc.trajectoryUpdates, 2)
}

// lookupTrajectoryUpdate 加锁读取合并表中的轨迹提示，避免与 drain goroutine 并发读写。
func lookupTrajectoryUpdate(t *testing.T, wc *WebChannel, key trajectoryUpdateKey) CommittedTraceUpdate {
	t.Helper()
	wc.trajectoryMu.Lock()
	defer wc.trajectoryMu.Unlock()
	return wc.trajectoryUpdates[key]
}

// TestSendSessionEvent_Isolation 验证会话定向：仅目标 session 的连接收到，其他连接不收到。
func TestSendSessionEvent_Isolation(t *testing.T) {
	wc, wsURL, closeSrv := newTraceUpdateTestChannel(t)
	defer closeSrv()
	connA := dialSessionConn(t, wsURL, "sess-A")
	defer connA.Close()
	connB := dialSessionConn(t, wsURL, "sess-B")
	defer connB.Close()

	wc.SendSessionEvent("sess-A", "trace.updated", map[string]any{"session_id": "sess-A", "revision": 1})
	frame := readEventFrame(t, connA, "trace.updated", 2*time.Second)
	require.Equal(t, "sess-A", frame["payload"].(map[string]any)["session_id"])

	_ = connB.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
	_, data, err := connB.ReadMessage()
	if err == nil {
		var f map[string]any
		_ = json.Unmarshal(data, &f)
		require.NotEqual(t, "trace.updated", f["event"], "B 会话不得收到 A 的 trace.updated")
	}
}

// TestScheduleTrajectoryUpdate_DrainEmitsFinalWatermark 验证 16ms 合并窗口只发最终水位。
func TestScheduleTrajectoryUpdate_DrainEmitsFinalWatermark(t *testing.T) {
	wc, wsURL, closeSrv := newTraceUpdateTestChannel(t)
	defer closeSrv()
	conn := dialSessionConn(t, wsURL, "sess-A")
	defer conn.Close()

	epoch := "epoch-1"
	wc.ScheduleTrajectoryUpdate("sess-A", "trace-1", 1, 1, nil, "running")
	wc.ScheduleTrajectoryUpdate("sess-A", "trace-1", 2, 3, &epoch, "final")
	wc.ScheduleTrajectoryUpdate("sess-A", "trace-1", 3, 5, &epoch, "final")
	frame := readEventFrame(t, conn, "trace.updated", 2*time.Second)
	payload := frame["payload"].(map[string]any)
	require.Equal(t, float64(3), payload["revision"])
	require.Equal(t, float64(5), payload["frame_seq"])
	require.Equal(t, "final", payload["lifecycle"])
	require.Equal(t, "epoch-1", payload["store_epoch"])
}

// TestSendSessionEvent_ConnCleanup 验证断连后反向索引清理，不再向已关闭连接投递。
func TestSendSessionEvent_ConnCleanup(t *testing.T) {
	wc, wsURL, closeSrv := newTraceUpdateTestChannel(t)
	defer closeSrv()
	conn := dialSessionConn(t, wsURL, "sess-A")
	_ = conn.Close()
	// 等待断连 defer 执行
	require.Eventually(t, func() bool {
		wc.connSessionsMu.Lock()
		defer wc.connSessionsMu.Unlock()
		return len(wc.connSessions) == 0
	}, 2*time.Second, 20*time.Millisecond)
	require.NotPanics(t, func() {
		wc.SendSessionEvent("sess-A", "trace.updated", map[string]any{"revision": 1})
	})
}
