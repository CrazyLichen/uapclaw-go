package message_handler

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/swarm/e2a"
	e2aacp "github.com/uapclaw/uapclaw-go/internal/swarm/e2a/acp"
	dupextasks "github.com/uapclaw/uapclaw-go/internal/swarm/extensions/duplex/tasks"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// ──────────────────────────── 非导出函数 ────────────────────────────

// handleAgentServerPush 处理 AgentServer 主动推送的消息。
// Python: _handle_agent_server_push (L1610-L1672)：
//  1. 解析 wire → AgentResponseChunk
//  2. session_id 回退：优先 wire["session_id"]，否则 streamSessions[requestID]
//  3. metadata 合并：requestMetadata + 响应 metadata（过滤内部键）
//  4. ACP session_id 解析（预留 TODO）
//  5. cron 判断：chunk.Payload["event_type"] == "cron.response"
//  6. 跳过终止 chunk
//  7. evolution chunk 处理
//  8. 消息块转完整消息 → 发布机器人消息
func (mh *MessageHandler) handleAgentServerPush(wire map[string]any) {
	if wire == nil {
		return
	}

	// 解析为 E2AResponse
	e2aResp := e2a.ResponseFromMap(wire)
	if e2aResp == nil {
		logger.Warn(logComponent).
			Str("event_type", "push_parse_error").
			Msg("failed to parse push message as E2AResponse")
		return
	}

	// E2A 响应转为 Agent 响应块
	chunk, err := e2a.E2AResponseToAgentChunk(e2aResp)
	if err != nil {
		logger.Warn(logComponent).
			Str("event_type", "push_chunk_parse_error").
			Err(err).
			Msg("failed to parse push chunk")
		return
	}

	// session_id 回退：优先 wire["session_id"]，否则 streamSessions[requestID]
	rid := chunk.RequestID
	sessionID := ""
	if sidRaw, ok := wire["session_id"]; ok {
		if s, isStr := sidRaw.(string); isStr && s != "" {
			sessionID = s
		}
	}
	if sessionID == "" {
		sessionID = mh.getStreamSessionID(rid)
	}

	// metadata 合并：请求 metadata 在前，响应 metadata 在后（响应优先）
	requestMetadata := mh.getStreamMetadata(rid)
	var respMetadata map[string]any
	if wmd, ok := wire["metadata"]; ok {
		if wmdMap, isMap := wmd.(map[string]any); isMap {
			// 过滤 E2A Wire 内部键
			respMetadata = make(map[string]any)
			for k, v := range wmdMap {
				if _, isInternal := e2a.E2AWireInternalMetadataKeys[k]; !isInternal {
					respMetadata[k] = v
				}
			}
		}
	}
	busMetadata := MergeAgentMetadata(requestMetadata, respMetadata)

	// ACP 会话别名出站解析（⑧ 回填，Python L1643-1644：chunk 渠道判定 + 三级回落）
	if chunk.ChannelID == acpChannelIDConst {
		sessionID = mh.resolveAcpExternalSessionID(sessionID, busMetadata)
	}

	// 语音任务检查点命令（23.9 复审批2 后半）：网关半边拦截并执行账本命令，
	// ACK 经 RPC 回 AgentServer（对齐 Python gateway/extensions/video_duplex 半边）
	if chunk.Payload != nil {
		if eventType, ok := chunk.Payload["event_type"].(string); ok && eventType == dupextasks.BridgeEvent {
			mh.handleVoiceTaskCommandPush(chunk.Payload, rid, chunk.ChannelID, sessionID)
			return
		}
	}

	// cron 判断：chunk.Payload["event_type"] == "cron.response"
	if chunk.Payload != nil {
		if eventType, ok := chunk.Payload["event_type"].(string); ok && eventType == "cron.response" {
			mh.handleCronPushPayload(chunk.Payload, rid, chunk.ChannelID, sessionID, busMetadata)
			return
		}
	}

	// kb_event 信封拦截（31.5 收编批，替代原 kb_task_event 单事件拦截）：
	// kbadmin 通用事件推送（kb.search.event 等）转对应 event 帧按 channelID
	// 定向（对齐 cron.response 拦截先例；不进机器人消息时间线）
	if chunk.Payload != nil {
		if envelope, ok := chunk.Payload["kb_event"].(map[string]any); ok {
			name, _ := envelope["event"].(string)
			if name == "" {
				logger.Warn(logComponent).Msg("kb_event envelope missing event name, dropped")
				return
			}
			data, _ := envelope["data"].(map[string]any)
			out := schema.NewEventMessage(chunk.ChannelID, sessionID, schema.EventType(name), data)
			out.ID = rid
			out.Timestamp = float64(time.Now().UnixNano()) / 1e9
			// enable_streaming=false：kb 事件不开启流式，避免被发送到群聊
			out.EnableStreaming = false
			mh.PublishRobotMessages(out)
			return
		}
	}

	// 27.3 回填：轨迹实时水位拦截（对齐 Python message_handler.py:3428-3430
	// _handle_trajectory_update_push；不进机器人消息时间线）。
	if chunk.Payload != nil {
		if eventType, ok := chunk.Payload["event_type"].(string); ok && eventType == "trace.updated" {
			mh.handleTraceUpdatedPush(chunk.Payload, sessionID)
			return
		}
	}

	// 27.3 回填：诊断进度/状态推送拦截（对齐 Python _handle_diagnosis_push；
	// 剥离 event_type 后按会话定向发送，不进机器人消息时间线）。
	if chunk.Payload != nil {
		if eventType, ok := chunk.Payload["event_type"].(string); ok &&
			(eventType == "trajectory.diagnosis.progress" || eventType == "trajectory.diagnosis.status") {
			mh.handleDiagnosisPush(chunk.Payload, sessionID, eventType)
			return
		}
	}

	// 跳过终止哨兵
	if IsTerminalStreamChunk(chunk) {
		logger.Debug(logComponent).
			Str("event_type", "push_terminal_chunk").
			Str("request_id", rid).
			Msg("ignoring server_push terminal chunk")
		return
	}

	// 演化块处理
	mh.handleEvolutionChunk(chunk, sessionID, busMetadata)

	// Agent 响应块转为消息再推送到机器人消息列表
	outMsg := ChunkToMessage(chunk, sessionID, busMetadata)
	mh.PublishRobotMessages(outMsg)

	logger.Info(logComponent).
		Str("event_type", "server_push_processed").
		Str("request_id", rid).
		Str("channel_id", chunk.ChannelID).
		Msg("server_push written to robot_messages")
}

// handleVoiceTaskCommandPush 网关半边：执行语音任务检查点命令并回 ACK。
// 对齐 gateway/extensions/video_duplex/backend/tasks/bridge.py:77-107 handle_checkpoint_push。
// Python 侧无对应注册点差异：Python 由 WebChannel 注册 EVENT 处理器，Go 统一在
// handleAgentServerPush 按 event_type 拦截（与 cron.response 同款）。
func (mh *MessageHandler) handleVoiceTaskCommandPush(payload map[string]any, requestID, channelID, sessionID string) {
	frame := dupextasks.CheckpointFrame{
		EventType: dupextasks.BridgeEvent,
		ChannelID: channelID,
		RequestID: requestID,
		SessionID: sessionID,
		Payload:   payload,
	}
	dupextasks.HandleCheckpointPush(frame, func(params map[string]any) error {
		// 对齐 bridge.py:104-113：ACK 信封 user_id 取命令 owner
		commandID, _ := params["command_id"].(string)
		owner, _ := payload["owner"].(string)
		env := e2a.E2AFromAgentFields("ack-"+commandID,
			e2a.WithFieldChannelID("video_tool"),
			e2a.WithFieldSessionID(sessionID),
			e2a.WithFieldUserID(owner),
			e2a.WithFieldReqMethod(string(schema.ReqMethodVoiceTaskCheckpointAck)),
			e2a.WithFieldParams(params),
			e2a.WithFieldIsStream(false),
			e2a.WithFieldTimestamp(float64(time.Now().UnixMilli())/1e6))
		resp, err := mh.agentClient.SendRequest(context.Background(), env)
		if err != nil {
			return err
		}
		if resp != nil && !resp.OK {
			logger.Warn(logComponent).Msg("语音任务检查点 ACK 被拒")
		}
		return nil
	})
}

// handleCronPushPayload 处理 cron 推送消息。
// Python: _handle_cron_push_payload (L1677-L1737)：
// action 路由到 CronController，结果以 chat.tool_result event_type 回发。
// create 时从 _stream_modes 取 mode 覆盖 LLM 工具调用的默认值。
func (mh *MessageHandler) handleCronPushPayload(payload map[string]any, requestID, channelID, sessionID string, metadata map[string]any) {
	if payload == nil {
		return
	}
	cc := mh.cronController
	if cc == nil {
		return
	}
	action := strings.TrimSpace(strVal(payload["action"]))
	params, _ := payload["data"].(map[string]any)
	if params == nil {
		params = map[string]any{}
	}

	var data any
	var err error
	switch action {
	case "list":
		data, err = cc.ListJobs()
	case "get":
		data, err = cc.GetJob(strings.TrimSpace(strVal(params["job_id"])))
	case "create":
		// 从原始请求中获取 mode，覆盖 LLM 工具调用的默认值
		// Python: request_mode = self._stream_modes.get(request_id)
		if mode := mh.getStreamMode(requestID); mode != "" {
			params["mode"] = mode
		}
		data, err = cc.CreateJob(params)
	case "update":
		patch, _ := params["patch"].(map[string]any)
		if patch == nil {
			// 对齐 Python: dict(params.get("patch") or {})
			patch = map[string]any{}
		}
		data, err = cc.UpdateJob(strings.TrimSpace(strVal(params["job_id"])), patch)
	case "delete":
		var deleted bool
		deleted, err = cc.DeleteJob(strings.TrimSpace(strVal(params["job_id"])))
		data = map[string]any{"deleted": deleted}
	case "toggle":
		data, err = cc.ToggleJob(strings.TrimSpace(strVal(params["job_id"])), toBool(params["enabled"]))
	case "preview":
		count := 5
		if v, ok := params["count"].(float64); ok {
			count = int(v)
		}
		data, err = cc.PreviewJob(strings.TrimSpace(strVal(params["job_id"])), count)
	case "run_now":
		var runID string
		runID, err = cc.RunNow(strings.TrimSpace(strVal(params["job_id"])))
		data = map[string]any{"run_id": runID}
	default:
		data = map[string]any{"error": fmt.Sprintf("unknown cron action: %s", action)}
	}
	if err != nil {
		data = map[string]any{"error": err.Error()}
	}

	out := schema.NewEventMessage(channelID, sessionID, schema.EventTypeChatToolResult,
		map[string]any{
			"event_type": "chat.tool_result",
			"tool_name":  "cron",
			"result":     data,
		},
		schema.WithMetadata(metadata),
	)
	out.ID = requestID
	out.Timestamp = float64(time.Now().UnixNano()) / 1e9
	// enable_streaming=false：工具结果不开启流式，避免被发送到群聊
	// （NewEventMessage 默认 true，显式关闭对齐 Python enable_streaming=False）
	out.EnableStreaming = false
	mh.PublishRobotMessages(out)
}

// strVal 安全取字符串（nil/非字符串返回空串）。
func strVal(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// strScalar 取标量并转字符串（对齐 Python str(x or "").strip()）。
// 会话别名解析读的是外部 sessionId，Python 侧经 str() 收敛，数字也能落成
// "123"；strVal 只认 string，会让数字形态静默变空串。
func strScalar(v any) string {
	return e2aacp.NormalizeJSONRPCID(v)
}

// parsePushInt 解析推送水位整数，对齐 Python int(payload.get(key, 0)) 的类型收敛与失败判定。
func parsePushInt(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		if n != float64(int64(n)) {
			return 0, false
		}
		return int64(n), true
	case int:
		return int64(n), true
	case int64:
		return n, true
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}

// handleTraceUpdatedPush 校验 trace.updated 六字段并转 WebChannel 合并调度。
// Python: message_handler.py _handle_trajectory_update_push。
func (mh *MessageHandler) handleTraceUpdatedPush(payload map[string]any, wireSessionID string) {
	if mh.webEventSink == nil {
		logger.Debug(logComponent).Str("event_type", "trace_updated_skipped").Msg("trajectory update skipped because web channel is unavailable")
		return
	}
	sid := strings.TrimSpace(strScalar(payload["session_id"]))
	if sid == "" {
		sid = strings.TrimSpace(wireSessionID)
	}
	traceID := strings.TrimSpace(strVal(payload["trace_id"]))
	if sid == "" || traceID == "" {
		logger.Warn(logComponent).Str("event_type", "trace_updated_invalid").Msg("invalid trajectory update push ignored")
		return
	}
	revision, ok := parsePushInt(payload["revision"])
	if !ok {
		logger.Warn(logComponent).Str("event_type", "trace_updated_invalid").Any("revision", payload["revision"]).Msg("invalid trajectory update revision ignored")
		return
	}
	if revision < 1 {
		logger.Warn(logComponent).Str("event_type", "trace_updated_invalid").Int64("revision", revision).Msg("non-positive trajectory update revision ignored")
		return
	}
	frameSeq, ok := parsePushInt(payload["frame_seq"])
	if !ok {
		// 帧水位损坏不牵连记录水位（对齐 Python 注释）。
		logger.Warn(logComponent).Str("event_type", "trace_updated_invalid").Any("frame_seq", payload["frame_seq"]).Msg("invalid trajectory frame_seq ignored")
		frameSeq = 0
	}
	if frameSeq < 0 {
		frameSeq = 0
	}
	var storeEpoch *string
	if ep := strVal(payload["store_epoch"]); ep != "" {
		storeEpoch = &ep
	}
	lifecycle := strScalar(payload["lifecycle"])
	if lifecycle == "" {
		lifecycle = "final"
	}
	mh.webEventSink.ScheduleTrajectoryUpdate(sid, traceID, revision, frameSeq, storeEpoch, lifecycle)
}

// handleDiagnosisPush 剥离 event_type 后按会话定向发送诊断进度/状态事件。
// Python: message_handler.py _handle_diagnosis_push。
func (mh *MessageHandler) handleDiagnosisPush(payload map[string]any, wireSessionID, event string) {
	if mh.webEventSink == nil {
		logger.Debug(logComponent).Str("event_type", "diagnosis_push_skipped").Msg("diagnosis push skipped because web channel is unavailable")
		return
	}
	sid := strings.TrimSpace(strScalar(payload["session_id"]))
	if sid == "" {
		sid = strings.TrimSpace(wireSessionID)
	}
	if sid == "" {
		logger.Warn(logComponent).Str("event_type", "diagnosis_push_invalid").Msg("diagnosis push without session_id ignored")
		return
	}
	body := make(map[string]any, len(payload))
	for k, v := range payload {
		if k != "event_type" {
			body[k] = v
		}
	}
	mh.webEventSink.SendSessionEvent(sid, event, body)
}
