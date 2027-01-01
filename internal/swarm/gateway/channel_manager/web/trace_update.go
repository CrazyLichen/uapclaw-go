package web

import (
	"encoding/json"
	"time"

	"github.com/gorilla/websocket"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/wswrite"
)

// ──────────────────────────── 结构体 ────────────────────────────

// CommittedTraceUpdate 轨迹提交提示。
// 对齐 Python gateway/channel_manager/web/trace_update.py CommittedTraceUpdate。
type CommittedTraceUpdate struct {
	// SessionID 会话 ID
	SessionID string
	// TraceID 轨迹 ID
	TraceID string
	// Revision 记录水位
	Revision int64
	// StoreEpoch 存储纪元（可空）
	StoreEpoch *string
	// Lifecycle 生命周期标签（缺省 final）
	Lifecycle string
	// FrameSeq 帧水位
	FrameSeq int64
}

// trajectoryUpdateKey 轨迹合并键（session_id, trace_id）。
type trajectoryUpdateKey struct {
	// SessionID 会话 ID
	SessionID string
	// TraceID 轨迹 ID
	TraceID string
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// traceUpdateCoalesceWindow 16ms 合并窗口，对齐 Python _TRAJECTORY_HINT_COALESCE_SECONDS=0.016
	traceUpdateCoalesceWindow = 16 * time.Millisecond
	// traceUpdatedEventName 前端订阅的事件名
	traceUpdatedEventName = "trace.updated"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// ScheduleTrajectoryUpdate 以 (session_id, trace_id) 合并提示，保留最大 (revision, frame_seq)。
// 记录与帧双水位独立推进：同 revision 下更高 frame_seq 也应覆盖（对齐 Python >= 判定）。
// Python: gateway/channel_manager/web/web_connect.py schedule_trajectory_updates。
func (wc *WebChannel) ScheduleTrajectoryUpdate(sessionID, traceID string, revision, frameSeq int64, storeEpoch *string, lifecycle string) {
	if sessionID == "" || traceID == "" {
		return
	}
	if lifecycle == "" {
		lifecycle = "final"
	}
	key := trajectoryUpdateKey{sessionID, traceID}
	wc.trajectoryMu.Lock()
	prev, exists := wc.trajectoryUpdates[key]
	heldRev, heldFrame := int64(-1), int64(-1)
	if exists {
		heldRev, heldFrame = prev.Revision, prev.FrameSeq
	}
	if revision > heldRev || (revision == heldRev && frameSeq >= heldFrame) {
		wc.trajectoryUpdates[key] = CommittedTraceUpdate{
			SessionID: sessionID, TraceID: traceID, Revision: revision,
			FrameSeq: frameSeq, StoreEpoch: storeEpoch, Lifecycle: lifecycle,
		}
	}
	empty := len(wc.trajectoryUpdates) == 0
	wc.trajectoryMu.Unlock()
	if !empty {
		select {
		case wc.trajectoryWake <- struct{}{}:
		default:
		}
	}
}

// SendSessionEvent 只向注册了 sessionID 的在线 WS 连接定向发送 event 帧。
// Python: web_connect.py send_session_event / _clients_for_session。
func (wc *WebChannel) SendSessionEvent(sessionID, event string, payload map[string]any) {
	if sessionID == "" {
		return
	}
	wc.connSessionsMu.Lock()
	targets := make([]*websocket.Conn, 0)
	for conn, sessions := range wc.connSessions {
		if _, ok := sessions[sessionID]; ok {
			targets = append(targets, conn)
		}
	}
	wc.connSessionsMu.Unlock()
	if len(targets) == 0 {
		return
	}

	frame := map[string]any{"type": "event", "event": event, "payload": payload}
	data, err := json.Marshal(frame)
	if err != nil {
		logger.Error(logComponent).Str("event", event).Err(err).Msg("failed to encode session event frame")
		return
	}
	wc.clientsMu.RLock()
	defer wc.clientsMu.RUnlock()
	for _, conn := range targets {
		if !wc.clients[conn] {
			continue
		}
		if err := wswrite.Write(conn, data); err != nil {
			logger.Warn(logComponent).Err(err).Str("event", event).Msg("failed to send session event frame")
		}
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// startTrajectoryUpdateDrain 启动单一 drain goroutine。
func (wc *WebChannel) startTrajectoryUpdateDrain() {
	wc.trajectoryUpdates = make(map[trajectoryUpdateKey]CommittedTraceUpdate)
	wc.trajectoryWake = make(chan struct{}, 1)
	wc.trajectoryStop = make(chan struct{})
	go wc.drainTrajectoryUpdates()
}

// drainTrajectoryUpdates 16ms 窗口合并后按会话定向发送 trace.updated。
// 对齐 Python _drain_trajectory_updates：单一 drain 避免并发发送积压。
func (wc *WebChannel) drainTrajectoryUpdates() {
	ticker := time.NewTicker(traceUpdateCoalesceWindow)
	defer ticker.Stop()
	for {
		select {
		case <-wc.trajectoryStop:
			return
		case <-wc.trajectoryWake:
			wc.flushTrajectoryUpdates()
		case <-ticker.C:
			wc.flushTrajectoryUpdates()
		}
	}
}

// flushTrajectoryUpdates 取出并清空待发队列，逐条定向发送。
// Python: _send_trajectory_updates。
func (wc *WebChannel) flushTrajectoryUpdates() {
	wc.trajectoryMu.Lock()
	pending := wc.trajectoryUpdates
	wc.trajectoryUpdates = make(map[trajectoryUpdateKey]CommittedTraceUpdate)
	wc.trajectoryMu.Unlock()
	for _, u := range pending {
		payload := map[string]any{
			"session_id":  u.SessionID,
			"trace_id":    u.TraceID,
			"revision":    u.Revision,
			"frame_seq":   u.FrameSeq,
			"store_epoch": u.StoreEpoch,
			"lifecycle":   u.Lifecycle,
		}
		wc.SendSessionEvent(u.SessionID, traceUpdatedEventName, payload)
	}
}

// stopTrajectoryUpdates 停止 drain 并清空待发队列（对齐 Python _stop_trajectory_hints）。
func (wc *WebChannel) stopTrajectoryUpdates() {
	if wc.trajectoryStop == nil {
		return
	}
	close(wc.trajectoryStop)
	wc.trajectoryMu.Lock()
	wc.trajectoryUpdates = make(map[trajectoryUpdateKey]CommittedTraceUpdate)
	wc.trajectoryMu.Unlock()
}
