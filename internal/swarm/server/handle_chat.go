package server

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	harnessobs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/observability"
	swruntime "github.com/uapclaw/uapclaw-go/internal/swarm/runtime"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter"
	"go.opentelemetry.io/otel/trace"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// keepaliveInterval 流式心跳间隔（对齐 Python _StreamKeepalive 默认 10s）
	keepaliveInterval = 10 * time.Second
)

// ──────────────────────────── 非导出函数 ────────────────────────────

// handleUnary 处理非流式请求，对齐 Python _handle_unary。
// Python: agent_ws_server.py:3913 `_handle_unary` → `_handle_unary_impl`
func (s *AgentServer) handleUnary(ctx context.Context, request *schema.AgentRequest) {
	s.handleUnaryImpl(ctx, request)
}

// handleUnaryImpl 非流式处理：特殊方法分流 → runtime.Invoke → 逐事件发帧。
// Python: agent_ws_server.py:3941 _handle_unary_impl
func (s *AgentServer) handleUnaryImpl(ctx context.Context, request *schema.AgentRequest) {
	// 1. 特殊方法分流（对齐上游 _handle_initialize / _handle_session_create /
	// _handle_session_fork / _handle_acp_tool_response 的 4 个前置 return）
	switch request.ReqMethod {
	case schema.ReqMethodInitialize:
		resp, err := s.handleInitialize(ctx, request)
		if err != nil {
			s.writeErrorResponse(request.RequestID, request.ChannelID, err.Error(), "INITIALIZE_ERROR")
			return
		}
		s.writeResponse(request.RequestID, request.ChannelID, resp)
		return
	case schema.ReqMethodSessionCreate:
		resp, err := s.handleSessionCreate(ctx, request)
		if err != nil {
			s.writeErrorResponse(request.RequestID, request.ChannelID, err.Error(), "SESSION_CREATE_ERROR")
			return
		}
		s.writeResponse(request.RequestID, request.ChannelID, resp)
		return
	case schema.ReqMethodSessionFork:
		resp, err := s.handleSessionFork(ctx, request)
		if err != nil {
			s.writeErrorResponse(request.RequestID, request.ChannelID, err.Error(), "SESSION_FORK_ERROR")
			return
		}
		s.writeResponse(request.RequestID, request.ChannelID, resp)
		return
	case schema.ReqMethodACPToolResponse:
		resp, err := s.handleACPToolResponse(ctx, request)
		if err != nil {
			s.writeErrorResponse(request.RequestID, request.ChannelID, err.Error(), "ACP_TOOL_RESPONSE_ERROR")
			return
		}
		s.writeResponse(request.RequestID, request.ChannelID, resp)
		return
	case schema.ReqMethodProactiveTick:
		// Python: server/dispatch.py:157 PROACTIVE_TICK → handlers/ops.py:handle_proactive_tick。
		// payload 里的 error（引擎未初始化/参数非法）由前端据此报错，故始终 Ok 透传外层。
		resp, err := s.handleProactiveTick(ctx, request)
		if err != nil {
			s.writeErrorResponse(request.RequestID, request.ChannelID, err.Error(), "PROACTIVE_TICK_ERROR")
			return
		}
		s.writeResponse(request.RequestID, request.ChannelID, resp)
		return
	case schema.ReqMethodProactiveFeedback:
		// Python: server/dispatch.py PROACTIVE_FEEDBACK → handlers/ops.py:handle_proactive_feedback
		resp, err := s.handleProactiveFeedback(request)
		if err != nil {
			s.writeErrorResponse(request.RequestID, request.ChannelID, err.Error(), "PROACTIVE_FEEDBACK_ERROR")
			return
		}
		s.writeResponse(request.RequestID, request.ChannelID, resp)
		return
	}

	// 1b. 文件域短路（27.8）：media/document/path/file 十 method 由
	// WorkspaceFileAdapter 等价物承接，不经 agentRuntime.Invoke。
	// Python: workspace_file_adapter.py:129 handle（GatewayAdapter 链先于 agent invoke）。
	if adapter.HandlesWorkspaceFileMethod(request.ReqMethod) {
		var params map[string]any
		if len(request.Params) > 0 {
			if err := json.Unmarshal(request.Params, &params); err != nil {
				s.writeErrorResponse(request.RequestID, request.ChannelID, "invalid params", "BAD_REQUEST")
				return
			}
		}
		sessionID := ""
		if request.SessionID != nil {
			sessionID = *request.SessionID
		}
		payload, ok, code, fileErr := s.handleWorkspaceFiles(request.ReqMethod, params, sessionID)
		if fileErr != nil {
			s.writeErrorResponse(request.RequestID, request.ChannelID, fileErr.Error(), code)
			return
		}
		if !ok {
			s.writeErrorResponse(request.RequestID, request.ChannelID, "unsupported method", code)
			return
		}
		s.writeResponse(request.RequestID, request.ChannelID, &schema.AgentResponse{
			RequestID: request.RequestID,
			ChannelID: request.ChannelID,
			OK:        true,
			Payload:   payload,
		})
		return
	}

	// 2. 观测根 span：单 agent 运行根（22.3 宿主接线）。
	// Python: interface_deep.py:18426 open_agent_run_span（invoke 路径同位）——
	// sync_agent_observability 后、runtime invoke 前；收口在 finally。
	// root span 织入请求 ctx 下传 runtime（Python contextvar 继承的 Go 等价物）。
	runSpanCtx, obsCtx := s.openRunSpanForRequest(ctx, request)
	ctx = obsCtx

	// 3-7. 交给 AgentRuntime（选 agent → ensure_state → 执行 → check_exit → 控制事件）
	// Python: agent_ws_server.py:3941 _handle_unary_impl → runtime.invoke(...)
	// root span 收口对齐 Python finally close_agent_run_span：错误分支提前
	// return 也必须收口（BatchSpanProcessor 只导出已 End 的 span）。
	var (
		events []*swruntime.RuntimeEvent
		err    error
	)
	defer func() { runSpanCtx.close(events, err) }()
	events, err = s.agentRuntime.Invoke(ctx, request)
	if err != nil {
		logger.Error(logComponent).
			Err(err).
			Str("request_id", request.RequestID).
			Msg("agent failed to process request")
		s.writeErrorResponse(request.RequestID, request.ChannelID, err.Error(), "AGENT_PROCESS_ERROR")
		return
	}
	for _, ev := range events {
		if ev.Payload == nil {
			continue
		}
		if !s.sendRuntimeEvent(ev, false, 0) {
			logger.Warn(logComponent).
				Str("request_id", request.RequestID).
				Msg("unary response send failed")
		}
	}
	logger.Info(logComponent).
		Str("request_id", request.RequestID).
		Msg("unary response sent")
}

// handleStream 处理流式请求，对齐 Python _handle_stream。
// Python: agent_ws_server.py:4627 `_handle_stream` → `_handle_stream_impl`
func (s *AgentServer) handleStream(ctx context.Context, request *schema.AgentRequest) {
	s.handleStreamImpl(ctx, request)
}

// handleStreamImpl 流式处理：登记流任务 → 心跳 → runtime.Stream → 逐 chunk 发帧。
// Python: agent_ws_server.py:4654 _handle_stream_impl
func (s *AgentServer) handleStreamImpl(ctx context.Context, request *schema.AgentRequest) {
	// 1. 会话键
	sessionID := ""
	if request.SessionID != nil {
		sessionID = *request.SessionID
	}
	// 2. 归一化参数
	request = swruntime.NormalizeRequest(request)
	// 3. 登记流任务（Go 的取消链路依赖该登记：handleCancel → cancelStreamTask 才能
	//    打断本次流的 ctx。上游 `_session_stream_tasks` 只登记 targeted_expert/非
	//    session-runtime 请求，但其取消走 adapter interrupt；Go 两者都要保留，
	//    故此处始终登记，见 spec §13 偏差）
	streamCtx, finish := s.beginStreamTask(ctx, sessionID, request.RequestID)
	ctx = streamCtx
	defer finish()

	// 4. 心跳
	interval := s.streamKeepaliveInterval
	if interval <= 0 {
		interval = keepaliveInterval
	}
	keepalive := NewStreamKeepalive(func() {
		s.sendKeepalive(request.RequestID, request.ChannelID, request.AgentRef)
	}, interval)
	keepalive.Start()

	// 4b. 观测根 span：流式路径同位（Python interface_deep.py:19733）。
	// 收口对齐 Python finally：defer 保证错误分支提前 return 也 End root span。
	runSpanCtx, obsCtx := s.openRunSpanForRequest(ctx, request)
	ctx = obsCtx
	var streamErr error
	defer func() { runSpanCtx.close(nil, streamErr) }()

	// 5-6. 流式执行：控制事件不占 sequence、不重置心跳
	chunkCount := 0
	streamErr = s.agentRuntime.Stream(ctx, request, func(ev *swruntime.RuntimeEvent) bool {
		runSpanCtx.record(ev)
		// 控制事件正常经 AgentRuntime 的 on_control_event 回调直接推 push 帧；
		// 此处分流对齐上游 _handle_stream_impl 对自定义 Runtime 的兼容分支
		// （agent_ws_server.py:4711-4716）。
		if ev.EventType() == swruntime.PlanModeExitedEvent {
			s.sendRuntimeEvent(ev, true, chunkCount)
			return true
		}
		chunkCount++
		keepalive.NotifyActivity(ev.IsComplete)
		if !s.sendRuntimeEvent(ev, true, chunkCount-1) {
			logger.Warn(logComponent).
				Str("request_id", request.RequestID).
				Int("sequence", chunkCount-1).
				Msg("streaming response stopped: chunk send failed")
			keepalive.SignalStop()
			return false
		}
		return true
	})

	// 7. 收尾：先阻止新心跳，再等 goroutine 退出
	keepalive.SignalStop()
	keepalive.Stop()

	if streamErr != nil {
		logger.Error(logComponent).
			Err(streamErr).
			Str("request_id", request.RequestID).
			Msg("agent stream processing failed")
		s.writeErrorResponse(request.RequestID, request.ChannelID, streamErr.Error(), "AGENT_STREAM_ERROR")
		return
	}

	logger.Debug(logComponent).
		Str("request_id", request.RequestID).
		Int("chunk_count", chunkCount).
		Msg("stream processing completed")
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// （22.3 观测根 span 接线辅助，追加于文件尾段）

// handleCancel 处理取消/中断请求，对齐 Python _handle_cancel。
// 流式任务取消留在 server 层（对齐上游 _handle_message 的 intent 判定），
// agent 选取与 process_message 交给 runtime.CancelRequest。
func (s *AgentServer) handleCancel(ctx context.Context, request *schema.AgentRequest) {
	sessionID := ""
	if request.SessionID != nil {
		sessionID = *request.SessionID
	}

	// 1. 取消流式 goroutine（对齐 Python：仅 cancel/supplement 时取消流式任务，pause/resume 不取消）
	intent := "cancel"
	if len(request.Params) > 0 {
		var params map[string]any
		if json.Unmarshal(request.Params, &params) == nil {
			if i, ok := params["intent"].(string); ok && i != "" {
				intent = i
			}
		}
	}
	if intent == "cancel" || intent == "supplement" {
		s.cancelStreamTask(sessionID)
	}

	// 2. 经 Runtime 取消（team 分支 + fallback + 协调器取消 + 暂停完成，
	//    对齐 Python AgentRuntime.cancel_request service.py:1299-1493；
	//    25.6 批二：RPC→真实控制入口切换）
	resp, err := s.agentRuntime.CancelRequestWithIntent(ctx, request)
	if err != nil {
		logger.Error(logComponent).
			Err(err).
			Str("request_id", request.RequestID).
			Msg("agent interrupt processing failed")
		s.writeErrorResponse(request.RequestID, request.ChannelID, err.Error(), "AGENT_INTERRUPT_ERROR")
		return
	}
	s.writeResponse(request.RequestID, request.ChannelID, resp)
}

// sendRuntimeEvent 按事件类型选择 push 帧或响应/流帧。
// Python: agent_ws_server.py:5024 _send_runtime_event
func (s *AgentServer) sendRuntimeEvent(ev *swruntime.RuntimeEvent, streaming bool, sequence int) bool {
	if ev.EventType() == swruntime.PlanModeExitedEvent {
		// SendPush 内部按 Python 语义吞掉所有发送异常并记日志，这里不重复处理错误
		_ = s.SendPush(context.Background(), map[string]any{
			"channel_id": ev.ChannelID,
			"session_id": ev.SessionID,
			"payload":    ev.Payload,
		})
		return true
	}
	if streaming {
		return s.writeChunk(ev.RequestID, ev.ChannelID, ev.ToChunk(), sequence, true)
	}
	return s.writeResponse(ev.RequestID, ev.ChannelID, &schema.AgentResponse{
		RequestID: ev.RequestID,
		ChannelID: ev.ChannelID,
		OK:        ev.OK,
		Payload:   ev.Payload,
	})
}

// runSpanContext 一次运行根 span 的生命周期上下文（22.3 宿主接线）。
// Python: interface_deep.py invoke/streaming 的 _run_span / collected_content /
// _run_error_type 局部变量组；Go 收进结构体以跨越事件回调。
type runSpanContext struct {
	span         trace.Span
	sessionID    string
	content      strings.Builder
	finalOutput  string
	hasFinal     bool
	errorType    string
	errorMessage string
	closed       bool
}

// record 从运行事件流提取输出与终态错误（对齐 Python 收集分支：
// interface_deep.py:18505-18555 —— llm_output/answer 累积 content；
// chat.error/error/execution.error 提取 error_type 与错误文本）。
func (r *runSpanContext) record(ev *swruntime.RuntimeEvent) {
	if ev == nil || r.span == nil {
		return
	}
	eventType := ev.EventType()
	if swruntime.IsTerminalErrorEvent(ev) {
		if r.errorType == "" {
			text, _ := ev.Payload["content"].(string)
			errObj, _ := ev.Payload["error"].(string)
			r.errorMessage = firstNonEmpty(errObj, text, eventType)
			etype, _ := ev.Payload["error_type"].(string)
			r.errorType = firstNonEmpty(etype, eventType)
		}
		return
	}
	if eventType != string(schema.EventTypeChatDelta) && eventType != string(schema.EventTypeChatFinal) {
		return
	}
	text, _ := ev.Payload["content"].(string)
	if text == "" {
		return
	}
	if eventType == string(schema.EventTypeChatFinal) {
		r.finalOutput, r.hasFinal = text, true
		return
	}
	r.content.WriteString(text)
}

// close 收口运行根 span（Python finally close_agent_run_span 同位；
// output= "".join(collected_content)，exception/error_type 为运行失败）。
func (r *runSpanContext) close(events []*swruntime.RuntimeEvent, err error) {
	if r == nil || r.closed {
		return
	}
	r.closed = true
	for _, ev := range events {
		r.record(ev)
	}
	output := r.finalOutput
	if !r.hasFinal {
		output = r.content.String()
	}
	harnessobs.CloseAgentRunSpan(r.span, r.sessionID, &output, err, r.errorType, r.errorMessage)
}

// openRunSpanForRequest 打开单 agent 运行根 span 并解析轨迹轮次。
// Python: interface_deep.py:18420-18437 —— sync_agent_observability →
// deprecate_mode → _resolve_trajectory_turn → open_agent_run_span(session_id,
// mode, request_id, run_id, turn_id, turn_number)；观测未初始化时句柄为 nil，
// 记录/收口全部 no-op（OpenAgentRunSpan/CloseAgentRunSpan 内建守卫）。
func (s *AgentServer) openRunSpanForRequest(ctx context.Context, request *schema.AgentRequest) (*runSpanContext, context.Context) {
	// sync_agent_observability：每次 run 前同步观测状态（Python: agent_observability.py
	// sync_agent_observability；三条宿主路径——invoke/streaming/compact——开根前同位）。
	harnessobs.SyncAgentObservability()
	sessionID := ""
	if request.SessionID != nil {
		sessionID = *request.SessionID
	}
	params := map[string]any{}
	if len(request.Params) > 0 {
		_ = json.Unmarshal(request.Params, &params)
	}
	// mode：Python deprecate_mode(request.params.get("mode"))。请求流继续用
	// 原串（adapter 选择语义不变）；轨迹 root span 的 uapclaw.agent_mode 以
	// 归一后的 canonical 值盖戳（22.7 修复：旧串 "agent" 无法通过轨迹
	// eligible_traces 资格判定，与 Python deprecate_mode 行为漂移）。
	mode, _ := params["mode"].(string)
	spanMode := schema.DeprecateMode(strings.TrimSpace(mode))
	turnIdentity := s.ResolveTrajectoryTurn(request, params)
	spanCtx, span := harnessobs.OpenAgentRunSpan(
		ctx,
		sessionID,
		spanMode,
		request.RequestID,
		request.RequestID,
		turnIdentity.TurnID,
		turnIdentity.TurnNumber,
		nil,
	)
	s.SyncTrajectoryTurn(request)
	return &runSpanContext{span: span, sessionID: sessionID}, spanCtx
}
