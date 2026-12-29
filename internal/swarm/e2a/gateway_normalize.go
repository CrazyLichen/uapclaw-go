package e2a

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// e2aChatDeltaPassthroughKeys chat.delta 经 E2A 线传输时保留的字段
// （对齐 Python openjiuwen_protocol.gateway_normalize 与 Web 通道字段契约）。
var e2aChatDeltaPassthroughKeys = []string{
	"role", "member_name", "member_action", "source_channel", "user_id", "display_name",
	"request_id", "turn_request_id", "execution_id", "final_mode", "segment_id",
	"output_phase_id", "output_suppressed", "output_order", "timestamp",
	"steering_generation_start", "delivery_reconciled", "delivery_reconciliation_pending",
	"message_origin", "session_message_id", "cross_session",
	"team_name", "team_id",
	"source", "proactive_type", "proactive_target", "proactive_rec_id", "automation",
	"agent_template_name", "cron_session_stream",
}

// ──────────────────────────── 结构体 ────────────────────────────

type responseNormConfig struct {
	timestamp string
}

// ──────────────────────────── 枚举 ────────────────────────────

// AgentFieldOption E2A 请求字段的写入选项（键值对直接落到信封 map）。
type AgentFieldOption func(map[string]any)

// ResponseNormOption E2A 响应归一化的可选项。
type ResponseNormOption func(*responseNormConfig)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// e2aInternalContextKey 内部上下文键前缀（与 E2A-AgentRequest-log-migration.md §7.4 一致）
	e2aInternalContextKey = "_jiuwenswarm"
	// e2aFallbackFailedKey 兜底失败标记键
	e2aFallbackFailedKey = "normalize_failed"
	// e2aLegacyAgentRequestKey 旧版 Agent 请求键
	e2aLegacyAgentRequestKey = "legacy_agent_request"
	// maxLegacyAgentRequestJSONBytes 旧版请求 JSON 最大字节数
	maxLegacyAgentRequestJSONBytes = 512000
	// logComponent 日志组件
	logComponent = logger.ComponentChannel
)

// ──────────────────────────── 导出函数 ────────────────────────────

// MessageToLegacyAgentDict 把内部 Message 摊平成旧版 Agent 请求的 map 形状。
func MessageToLegacyAgentDict(msg *schema.Message) map[string]any {
	rmVal := reqMethodToString(msg.ReqMethod)

	params := map[string]any{}
	if msg.Params != nil {
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			// 反序列化失败时保留空 map
			params = map[string]any{}
		}
	}

	out := map[string]any{
		"request_id": msg.ID,
		"channel_id": msg.ChannelID,
		"session_id": msg.SessionID,
		"req_method": rmVal,
		"params":     params,
		"is_stream":  msg.IsStream,
		"timestamp":  msg.Timestamp,
	}
	if msg.Metadata != nil {
		meta := make(map[string]any, len(msg.Metadata))
		for k, v := range msg.Metadata {
			meta[k] = v
		}
		out["metadata"] = meta
	}
	return out
}

// BuildFallbackE2A 用旧版请求 map 构造兜底信封（归一化失败时保留原始载荷）。
func BuildFallbackE2A(legacy map[string]any) *E2AEnvelope {
	legacy = legacyPayloadWithinLimit(copyMap(legacy))

	rid, _ := legacy["request_id"].(string)

	internal := map[string]any{
		e2aFallbackFailedKey:     true,
		e2aLegacyAgentRequestKey: legacy,
	}
	cc := map[string]any{
		e2aInternalContextKey: internal,
	}

	chStr, _ := legacy["channel_id"].(string)
	sid := legacy["session_id"]
	isStream, _ := legacy["is_stream"].(bool)

	env := &E2AEnvelope{
		ProtocolVersion: E2AProtocolVersion,
		Channel:         chStr,
		SessionID:       fmt.Sprintf("%v", sid),
		Params:          map[string]any{},
		IsStream:        isStream,
		ChannelContext:  cc,
	}
	if rid != "" {
		env.RequestID = rid
	}
	return env
}

// MessageToE2A 把内部 Message 归一化为 E2A 信封。
func MessageToE2A(msg *schema.Message) (*E2AEnvelope, error) {
	params := map[string]any{}
	if msg.Params != nil {
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			logger.Warn(logComponent).Str("request_id", msg.ID).Err(err).Msg("params deserialization failed")
			params = map[string]any{}
		}
	}

	d := map[string]any{
		"request_id": msg.ID,
		"channel_id": msg.ChannelID,
		"session_id": msg.SessionID,
		"chat_id":    msg.ChatID,
		"params":     params,
		"is_stream":  msg.IsStream,
		"timestamp":  msg.Timestamp,
	}
	// agent_ref 透传（对齐 Python Message.agent_ref → env.agent_ref）
	if msg.AgentRef != nil {
		d["agent_ref"] = msg.AgentRef
	}

	if msg.ReqMethod != "" {
		d["method"] = string(msg.ReqMethod)
	}

	// 合并 metadata 和独立字段（enable_memory, group_digital_avatar 等）
	metadata := make(map[string]any)
	if msg.Metadata != nil {
		for k, v := range msg.Metadata {
			metadata[k] = v
		}
	}

	// enable_memory 逻辑：只有当 enable_memory=False 且 group_digital_avatar=True 且 is_group_chat=True 时才禁用记忆
	// is_group_chat 通过 metadata 中的 avatar_mode 判断
	isGroupChat := false
	if v, ok := metadata["avatar_mode"]; ok {
		isGroupChat = toBool(v)
	}
	shouldDisableMemory := !msg.EnableMemory && msg.GroupDigitalAvatar && isGroupChat
	// 默认启用记忆，只有在上述三个条件同时满足时才禁用
	finalEnableMemory := !shouldDisableMemory
	// Go 中 Message.EnableMemory 是 bool（零值 false），与 Python msg.enable_memory is False 行为一致
	// Python 中 msg.enable_memory is None 表示未设置，Go 中没有 None 概念，
	// 遵循用户要求：Go 中 EnableMemory 零值 false 与 Python 默认值 False 行为一致
	metadata["enable_memory"] = finalEnableMemory

	logger.Info(logComponent).
		Str("request_id", msg.ID).
		Bool("msg_enable_memory", msg.EnableMemory).
		Bool("msg_group_digital_avatar", msg.GroupDigitalAvatar).
		Bool("is_group_chat", isGroupChat).
		Bool("should_disable", shouldDisableMemory).
		Bool("final", finalEnableMemory).
		Msg("[E2A][enable_memory]")

	if msg.GroupDigitalAvatar {
		metadata["group_digital_avatar"] = msg.GroupDigitalAvatar
	}
	if len(metadata) > 0 {
		d["metadata"] = metadata
	}

	return EnvelopeFromMap(d), nil
}

// MessageToE2AOrFallback 归一化失败或 request_id 为空时退回旧版协议信封，保证消息不丢。
func MessageToE2AOrFallback(msg *schema.Message) *E2AEnvelope {
	env, err := MessageToE2A(msg)
	if err != nil {
		legacy := MessageToLegacyAgentDict(msg)
		logger.Warn(logComponent).
			Str("request_id", msg.ID).
			Err(err).
			Msg("[E2A][fallback] normalize failed")
		return BuildFallbackE2A(legacy)
	}
	if env.RequestID == "" || strings.TrimSpace(env.RequestID) == "" {
		legacy := MessageToLegacyAgentDict(msg)
		logger.Warn(logComponent).
			Str("request_id", msg.ID).
			Str("reason", "empty request_id").
			Msg("[E2A][fallback] normalize failed")
		return BuildFallbackE2A(legacy)
	}

	paramsKeys := make([]string, 0, 32)
	for k := range env.Params {
		paramsKeys = append(paramsKeys, k)
		if len(paramsKeys) >= 32 {
			break
		}
	}
	logger.Info(logComponent).
		Str("request_id", env.RequestID).
		Str("channel", env.Channel).
		Str("method", env.Method).
		Bool("is_stream", env.IsStream).
		Strs("params_keys", paramsKeys).
		Msg("[E2A][norm]")

	return env
}

// WithFieldChannelID 设置信封的 channel_id 字段。
func WithFieldChannelID(v string) AgentFieldOption {
	return func(d map[string]any) { d["channel_id"] = v }
}

// WithFieldSessionID 设置信封的 session_id 字段。
func WithFieldSessionID(v string) AgentFieldOption {
	return func(d map[string]any) { d["session_id"] = v }
}

// WithFieldReqMethod 设置信封的 method 字段（请求方法名）。
func WithFieldReqMethod(v string) AgentFieldOption {
	return func(d map[string]any) { d["method"] = v }
}

// WithFieldParams 设置信封的 params 字段（请求参数）。
func WithFieldParams(v map[string]any) AgentFieldOption {
	return func(d map[string]any) { d["params"] = v }
}

// WithFieldIsStream 设置信封的 is_stream 字段（是否流式请求）。
func WithFieldIsStream(v bool) AgentFieldOption {
	return func(d map[string]any) { d["is_stream"] = v }
}

// WithFieldTimestamp 设置信封的 timestamp 字段。
func WithFieldTimestamp(v float64) AgentFieldOption {
	return func(d map[string]any) { d["timestamp"] = v }
}

// WithFieldUserID 设置信封的 user_id 字段（对齐 Python e2a_from_agent_fields 的 user_id 参数）。
func WithFieldUserID(v string) AgentFieldOption {
	return func(d map[string]any) { d["user_id"] = v }
}

// WithFieldMetadata 设置信封的 metadata 字段。
func WithFieldMetadata(v map[string]any) AgentFieldOption {
	return func(d map[string]any) { d["metadata"] = v }
}

// E2AFromAgentFields 用函数式选项逐字段构造 E2A 信封（缺省字段留空值）。
func E2AFromAgentFields(requestID string, opts ...AgentFieldOption) *E2AEnvelope {
	d := map[string]any{
		"request_id": requestID,
		"channel_id": "",
		"session_id": nil,
		"params":     map[string]any{},
		"is_stream":  false,
		"timestamp":  0.0,
	}
	for _, opt := range opts {
		opt(d)
	}
	return EnvelopeFromMap(d)
}

// ChannelContextForChannelReply 复制通道上下文并剔除内部键，供回包复用。
func ChannelContextForChannelReply(env *E2AEnvelope) map[string]any {
	ctx := make(map[string]any)
	if env.ChannelContext != nil {
		for k, v := range env.ChannelContext {
			ctx[k] = v
		}
	}
	delete(ctx, e2aInternalContextKey)
	if len(ctx) == 0 {
		return nil
	}
	return ctx
}

// WithNormTimestamp 指定响应里的时间戳（不传则用当前时间）。
func WithNormTimestamp(ts string) ResponseNormOption {
	return func(c *responseNormConfig) { c.timestamp = ts }
}

// E2AResponseFromAgentResponse 把 Agent 完整响应包装为 E2A 响应（非流式）。
func E2AResponseFromAgentResponse(resp *schema.AgentResponse, responseID string, sequence int, opts ...ResponseNormOption) *E2AResponse {
	cfg := &responseNormConfig{}
	for _, opt := range opts {
		opt(cfg)
	}

	ts := cfg.timestamp
	if ts == "" {
		ts = UTCNowISO()
	}

	prov := E2AProvenance{
		SourceProtocol: E2ASourceProtocolE2A,
		Converter:      "e2a.gateway_normalize:E2AResponseFromAgentResponse",
		ConvertedAt:    ts,
		Details:        map[string]any{"kind": "legacy_agent_response", "ok": resp.OK},
	}

	// 元数据复制一份再往下传，不直接复用调用方的 map。
	meta := map[string]any{}
	if resp.Metadata != nil {
		for k, v := range resp.Metadata {
			meta[k] = v
		}
	}

	// 按成功/失败分两条路生成响应体：成功带 result，失败带错误码与错误信息。
	var body map[string]any
	var status, kind string

	if resp.OK {
		payload := map[string]any{}
		if resp.Payload != nil {
			payload = resp.Payload
		}
		body = map[string]any{"result": payload}
		status = E2AResponseStatusSucceeded
		kind = E2AResponseKindE2AComplete
	} else {
		payload := map[string]any{}
		if resp.Payload != nil {
			payload = resp.Payload
		}
		errMsg := "Agent error"
		if v, ok := payload["error"]; ok {
			errMsg = fmt.Sprintf("%v", v)
		} else if v, ok := payload["message"]; ok {
			errMsg = fmt.Sprintf("%v", v)
		}
		body = map[string]any{
			"code":    "E2A.AGENT_ERROR",
			"message": errMsg,
			"details": payload,
		}
		status = E2AResponseStatusFailed
		kind = E2AResponseKindE2AError
	}

	ch := resp.ChannelID

	return &E2AResponse{
		ProtocolVersion: E2AProtocolVersion,
		ResponseID:      responseID,
		RequestID:       resp.RequestID,
		Sequence:        sequence,
		IsFinal:         true,
		Status:          status,
		ResponseKind:    kind,
		Timestamp:       ts,
		Provenance:      prov,
		Body:            body,
		Channel:         ch,
		Metadata:        meta,
		IdentityOrigin:  IdentityOriginAgent,
		IsStream:        false,
		AgentRef:        resp.AgentRef, // V2 透传回带（Python encode_agent_response_for_wire 携带）
	}
}

// E2AResponseFromAgentChunk 把流式响应分片包装为 E2A 响应（isStream 标记流式片段）。
func E2AResponseFromAgentChunk(chunk *schema.AgentResponseChunk, responseID string, sequence int, isStream bool, opts ...ResponseNormOption) *E2AResponse {
	cfg := &responseNormConfig{}
	for _, opt := range opts {
		opt(cfg)
	}

	ts := cfg.timestamp
	if ts == "" {
		ts = UTCNowISO()
	}

	prov := E2AProvenance{
		SourceProtocol: E2ASourceProtocolE2A,
		Converter:      "e2a.gateway_normalize:E2AResponseFromAgentChunk",
		ConvertedAt:    ts,
		Details:        map[string]any{"kind": "legacy_agent_response_chunk", "is_complete": chunk.IsComplete},
	}

	pl := map[string]any{}
	if chunk.Payload != nil {
		pl = chunk.Payload
	}

	// 终止帧: is_complete=true 且 payload=={"is_complete":true}
	if chunk.IsComplete && isTerminalPayload(pl) {
		return &E2AResponse{
			ProtocolVersion: E2AProtocolVersion,
			ResponseID:      responseID,
			RequestID:       chunk.RequestID,
			Sequence:        sequence,
			IsFinal:         true,
			Status:          E2AResponseStatusSucceeded,
			ResponseKind:    E2AResponseKindE2AComplete,
			Timestamp:       ts,
			Provenance:      prov,
			Body:            map[string]any{"result": map[string]any{}},
			Channel:         chunk.ChannelID,
			IdentityOrigin:  IdentityOriginAgent,
			IsStream:        isStream,
			AgentRef:        chunk.AgentRef, // V2 透传回带（终止哨兵帧）
		}
	}

	// 错误帧: is_complete=true 且 event_type=="chat.error"
	if chunk.IsComplete {
		et, _ := pl["event_type"].(string)
		if et == "chat.error" {
			return &E2AResponse{
				ProtocolVersion: E2AProtocolVersion,
				ResponseID:      responseID,
				RequestID:       chunk.RequestID,
				Sequence:        sequence,
				IsFinal:         true,
				Status:          E2AResponseStatusFailed,
				ResponseKind:    E2AResponseKindE2AError,
				Timestamp:       ts,
				Provenance:      prov,
				Body: map[string]any{
					"code":    "chat.error",
					"message": fmt.Sprintf("%v", pl["error"]),
					"details": pl,
				},
				Channel:        chunk.ChannelID,
				IdentityOrigin: IdentityOriginAgent,
				IsStream:       isStream,
				AgentRef:       chunk.AgentRef, // V2 透传回带（chat.error 帧，ws_handler.py:127-141 同款）
			}
		}
	}

	// 业务结束帧: is_complete=true 且非上述
	if chunk.IsComplete {
		return &E2AResponse{
			ProtocolVersion: E2AProtocolVersion,
			ResponseID:      responseID,
			RequestID:       chunk.RequestID,
			Sequence:        sequence,
			IsFinal:         true,
			Status:          E2AResponseStatusSucceeded,
			ResponseKind:    E2AResponseKindE2AComplete,
			Timestamp:       ts,
			Provenance:      prov,
			Body:            map[string]any{"result": pl},
			Channel:         chunk.ChannelID,
			IdentityOrigin:  IdentityOriginAgent,
			IsStream:        isStream,
			AgentRef:        chunk.AgentRef, // V2 透传回带（业务结束帧）
		}
	}

	// 中间帧: is_complete=false
	eventType, _ := pl["event_type"].(string)
	var bodyChunk map[string]any

	if eventType == "chat.delta" {
		sct := pl["source_chunk_type"]
		deltaKind := "text"
		if fmt.Sprintf("%v", sct) == "llm_reasoning" {
			deltaKind = "reasoning"
		}
		bodyChunk = map[string]any{
			"delta_kind":        deltaKind,
			"delta":             pl["content"],
			"event_type":        eventType,
			"source_chunk_type": sct,
		}
		// 保留相位/顺序/抑制/跨会话/proactive/team 等透传字段（对齐 Python
		// gateway_normalize 与 Web _build_event_payload 的外部可见字段契约）
		for _, key := range e2aChatDeltaPassthroughKeys {
			if v, ok := pl[key]; ok {
				bodyChunk[key] = v
			}
		}
	} else {
		bodyChunk = map[string]any{
			"delta_kind": "custom",
			"delta":      pl,
			"event_type": eventType,
		}
	}

	return &E2AResponse{
		ProtocolVersion: E2AProtocolVersion,
		ResponseID:      responseID,
		RequestID:       chunk.RequestID,
		Sequence:        sequence,
		IsFinal:         false,
		Status:          E2AResponseStatusInProgress,
		ResponseKind:    E2AResponseKindE2AChunk,
		Timestamp:       ts,
		Provenance:      prov,
		Body:            bodyChunk,
		Channel:         chunk.ChannelID,
		IdentityOrigin:  IdentityOriginAgent,
		IsStream:        isStream,
		AgentRef:        chunk.AgentRef, // V2 透传回带（中间帧）
	}
}

// E2AResponseToAgentResponse 把 E2A 响应解包回内部 AgentResponse（供本地消费方使用）。
func E2AResponseToAgentResponse(e2a *E2AResponse) (*schema.AgentResponse, error) {
	// 请求号与通道原样带回，供本地消费方判断这条响应属于哪个请求
	rid := e2a.RequestID
	ch := e2a.Channel

	// 元数据与响应体都做浅拷贝，避免下游改动污染信封本身
	var meta map[string]any
	if e2a.Metadata != nil {
		meta = make(map[string]any, len(e2a.Metadata))
		for k, v := range e2a.Metadata {
			meta[k] = v
		}
	}

	kind := e2a.ResponseKind
	body := make(map[string]any)
	if e2a.Body != nil {
		for k, v := range e2a.Body {
			body[k] = v
		}
	}

	// 正常完成：把 result 当作业务载荷直接带回
	if kind == E2AResponseKindE2AComplete && e2a.Status == E2AResponseStatusSucceeded {
		res := body["result"]
		pl := map[string]any{}
		if m, ok := res.(map[string]any); ok {
			pl = m
		}
		return &schema.AgentResponse{
			RequestID: rid,
			ChannelID: ch,
			OK:        true,
			Payload:   pl,
			Metadata:  meta,
		}, nil
	}

	// 失败：优先用 details 里的详情，缺失时退回状态码 + 消息拼一个最小载荷
	if kind == E2AResponseKindE2AError || e2a.Status == E2AResponseStatusFailed {
		details := body["details"]
		var pl map[string]any
		if m, ok := details.(map[string]any); ok {
			pl = m
		} else {
			errMsg := "Agent error"
			if v, ok := body["message"]; ok {
				errMsg = fmt.Sprintf("%v", v)
			}
			pl = map[string]any{
				"error": errMsg,
				"code":  body["code"],
			}
		}
		return &schema.AgentResponse{
			RequestID: rid,
			ChannelID: ch,
			OK:        false,
			Payload:   pl,
			Metadata:  meta,
		}, nil
	}

	// 其余组合（如流式帧）不能当作完整响应返回，交由调用方改走 chunk 路径
	return nil, fmt.Errorf(
		"e2a_response_to_agent_response: unsupported response_kind=%q status=%q",
		kind, e2a.Status,
	)
}

// E2AResponseToAgentChunk 将 E2A 响应转为 Agent 响应块。
// 覆盖：流式 e2a.chunk、终止 e2a.complete / e2a.error、cron、acp.output_request。
// Python: e2a_response_to_agent_chunk(e2a)
func E2AResponseToAgentChunk(e2a *E2AResponse) (*schema.AgentResponseChunk, error) {
	// 请求号、通道与响应类型决定后续走哪个分支
	rid := e2a.RequestID
	ch := e2a.Channel
	kind := e2a.ResponseKind

	// 响应体浅拷贝一份，下面各分支只读不写回信封
	body := make(map[string]any)
	if e2a.Body != nil {
		for k, v := range e2a.Body {
			body[k] = v
		}
	}

	// e2a.complete + is_final 条件分支
	// 空完成标记（只有 is_complete=true）→ 生成纯结束帧；带数据 → 数据原样作为最后一帧
	if kind == E2AResponseKindE2AComplete && e2a.IsFinal {
		res := body["result"]
		if emptyCompleteMarker(body, res) {
			return &schema.AgentResponseChunk{
				RequestID:  rid,
				ChannelID:  ch,
				Payload:    map[string]any{"is_complete": true},
				IsComplete: true,
			}, nil
		}
		pl := map[string]any{}
		if m, ok := res.(map[string]any); ok {
			pl = m
		}
		return &schema.AgentResponseChunk{
			RequestID:  rid,
			ChannelID:  ch,
			Payload:    pl,
			IsComplete: true,
		}, nil
	}

	// e2a.error + is_final 条件分支
	// 有 details 用 details，没有就把整个 body 当作错误载荷
	if kind == E2AResponseKindE2AError && e2a.IsFinal {
		det := body["details"]
		var pl map[string]any
		if m, ok := det.(map[string]any); ok {
			pl = m
		} else {
			pl = make(map[string]any, len(body))
			for k, v := range body {
				pl[k] = v
			}
		}
		return &schema.AgentResponseChunk{
			RequestID:  rid,
			ChannelID:  ch,
			Payload:    pl,
			IsComplete: true,
		}, nil
	}

	// e2a.chunk + !is_final 条件分支
	// 先按增量类型分流：文本/思考走 chat.delta，其余按自定义事件原样透传
	if kind == E2AResponseKindE2AChunk && !e2a.IsFinal {
		dk, _ := body["delta_kind"].(string)
		et, _ := body["event_type"].(string)
		delta := body["delta"]
		sctIn := body["source_chunk_type"]

		if et == "chat.delta" || dk == "text" || dk == "reasoning" {
			sct := sctIn
			if dk == "reasoning" {
				sct = "llm_reasoning"
			}
			pl := map[string]any{
				"event_type": "chat.delta",
				"content":    delta,
			}
			if sct != nil {
				pl["source_chunk_type"] = sct
			}
			// 还原 chat.delta 透传字段（相位/顺序/抑制/跨会话/proactive/team）
			for _, key := range e2aChatDeltaPassthroughKeys {
				if v, ok := body[key]; ok {
					pl[key] = v
				}
			}
			return &schema.AgentResponseChunk{
				RequestID:  rid,
				ChannelID:  ch,
				Payload:    pl,
				IsComplete: false,
			}, nil
		}

		// custom 或其它 delta_kind
		var pl2 map[string]any
		if m, ok := delta.(map[string]any); ok {
			pl2 = m
		} else {
			pl2 = map[string]any{}
			if et != "" {
				pl2["event_type"] = et
			}
			if delta != nil {
				pl2["content"] = delta
			}
		}
		if et != "" {
			if _, has := pl2["event_type"]; !has {
				pl2["event_type"] = et
			}
		}
		return &schema.AgentResponseChunk{
			RequestID:  rid,
			ChannelID:  ch,
			Payload:    pl2,
			IsComplete: false,
		}, nil
	}

	// 定时任务：包装成一次性 cron.response 帧
	if kind == E2AResponseKindCron {
		bodyPayload := map[string]any{
			"event_type": "cron.response",
			"action":     body["action"],
			"status":     body["status"],
			"data":       body["data"],
			"message":    body["message"],
		}
		return &schema.AgentResponseChunk{
			RequestID:  rid,
			ChannelID:  ch,
			Payload:    bodyPayload,
			IsComplete: true,
		}, nil
	}

	// acp.output_request 请求：整个 body 作为 jsonrpc 对象透传给 ACP 客户端
	if kind == E2AResponseKindACPOutputRequest {
		jsonrpc := map[string]any{}
		if e2a.Body != nil {
			for k, v := range e2a.Body {
				jsonrpc[k] = v
			}
		}
		return &schema.AgentResponseChunk{
			RequestID:  rid,
			ChannelID:  ch,
			Payload:    map[string]any{"event_type": "acp.output_request", "jsonrpc": jsonrpc},
			IsComplete: false,
		}, nil
	}

	return nil, fmt.Errorf(
		"e2a_response_to_agent_chunk: unsupported response_kind=%q is_final=%v",
		kind, e2a.IsFinal,
	)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// reqMethodToString 把请求方法转成字符串；空方法返回 nil（落盘时表现为字段缺失）。
func reqMethodToString(rm schema.ReqMethod) any {
	if rm == "" {
		return nil
	}
	return string(rm)
}

// legacyPayloadWithinLimit 旧版请求载荷超过字节上限时丢弃，返回 nil 表示不携带。
func legacyPayloadWithinLimit(legacy map[string]any) map[string]any {
	raw, err := json.Marshal(legacy)
	if err != nil {
		return map[string]any{
			"request_id": fmt.Sprintf("%v", legacy["request_id"]),
			"channel_id": fmt.Sprintf("%v", legacy["channel_id"]),
			"session_id": legacy["session_id"],
			"req_method": nil,
			"params":     map[string]any{"_e2a_fallback_error": "legacy not json-serializable"},
			"is_stream":  false,
			"timestamp":  0.0,
		}
	}
	if len(raw) <= maxLegacyAgentRequestJSONBytes {
		return legacy
	}
	logger.Error(logComponent).
		Int("max_bytes", maxLegacyAgentRequestJSONBytes).
		Msg("[E2A][fallback] legacy_agent_request exceeds bytes, stripping params")
	slim := make(map[string]any, len(legacy))
	for k, v := range legacy {
		slim[k] = v
	}
	slim["params"] = map[string]any{"_e2a_fallback_error": "legacy payload too large"}
	return slim
}

// isTerminalPayload 判断这个负载是不是一次会话的终态事件。
func isTerminalPayload(pl map[string]any) bool {
	if len(pl) != 1 {
		return false
	}
	v, ok := pl["is_complete"]
	if !ok {
		return false
	}
	b, ok := v.(bool)
	return ok && b
}

// emptyCompleteMarker 判断负载既是「完成」标记又没有实际内容，这类帧要丢弃。
func emptyCompleteMarker(body map[string]any, res any) bool {
	// body 等于 {"result": {}} 判断
	if len(body) == 1 {
		if v, ok := body["result"]; ok {
			if m, ok := v.(map[string]any); ok && len(m) == 0 {
				return true
			}
		}
	}
	// result 不是 dict 或非空 dict → 非终止帧
	if m, ok := res.(map[string]any); ok {
		if len(m) > 0 {
			return false
		}
	} else {
		return false
	}
	// result 是空 dict，检查 body 键列表是否仅有 "result"
	keys := make([]string, 0, len(body))
	for k := range body {
		keys = append(keys, k)
	}
	return len(keys) == 1 && keys[0] == "result"
}

// copyMap 浅拷贝一个字典，避免调用方改动影响原始数据。
func copyMap(m map[string]any) map[string]any {
	return maps.Clone(m)
}

// toBool 把任意值按真假语义转成布尔，无法判断时返回 false。
func toBool(v any) bool {
	if v == nil {
		return false
	}
	switch val := v.(type) {
	case bool:
		return val
	case string:
		return val != ""
	case int:
		return val != 0
	case float64:
		return val != 0
	default:
		return true
	}
}
