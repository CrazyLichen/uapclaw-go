package message_handler

// ──────────────────────────── 结构体 ────────────────────────────

// WebEventSink 会话定向事件下发消费面（由 web.WebChannel 实现，NewAppGatewayServer 注入）。
// Go 包依赖方向：web 已引用 message_handler（app_web_handlers.go），故在此定义窄接口避免循环依赖（偏差 D-27.3-3）。
// 对齐 Python message_handler.py _resolve_web_channel() + web_channel.send_session_event / schedule_trajectory_updates。
type WebEventSink interface {
	// ScheduleTrajectoryUpdate 合并调度 trace.updated 提示
	ScheduleTrajectoryUpdate(sessionID, traceID string, revision, frameSeq int64, storeEpoch *string, lifecycle string)
	// SendSessionEvent 按会话定向发送 event 帧
	SendSessionEvent(sessionID, event string, payload map[string]any)
}

// ──────────────────────────── 导出函数 ────────────────────────────

// SetWebEventSink 注入会话定向事件下发器（对齐 Python set_channel_manager / _resolve_web_channel）。
func (mh *MessageHandler) SetWebEventSink(sink WebEventSink) {
	mh.webEventSink = sink
}
