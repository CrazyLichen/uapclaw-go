package observability

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	model_clients "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	intellirouter "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients/intellirouter"
	"reflect"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/utils"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	cb "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
	execsubject "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/execution_subject"
)

// ──────────────────────────── 结构体 ────────────────────────────

// OtelCallbackHandler 注册到 CallbackFramework 的 OTel 回调处理器。
// Python: OtelCallbackHandler (callback_handler.py)
//
// 设计为全局单例，在 init_observability 时创建并注册。
// 每个回调方法从 ctx 中读取 OtelSpanState 来追踪 span 栈。
type OtelCallbackHandler struct {
	// config 当前可观测性配置
	config *ObservabilityConfig
	// injectedTracer 可选显式注入的 tracer（测试用）
	injectedTracer trace.Tracer
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// tracerName OTel tracer 名称
	// Python: _TRACER_NAME = "uapclaw.agent_teams.observability"
	tracerName = "uapclaw.agent_teams.observability"
	// logComponent 日志组件
	logComponent = logger.ComponentTeam
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewOtelCallbackHandler 创建 OtelCallbackHandler。
// Python: OtelCallbackHandler(config, tracer=...)
func NewOtelCallbackHandler(config *ObservabilityConfig, tracer trace.Tracer) *OtelCallbackHandler {
	return &OtelCallbackHandler{
		config:         config,
		injectedTracer: tracer,
	}
}

// OnLLMInvokeInput LLM invoke 调用前：打开 LLM span 并附加 prompt 属性。
// Python: on_llm_invoke_input
func (h *OtelCallbackHandler) OnLLMInvokeInput(ctx context.Context, data *cb.LLMCallEventData) any {
	defer recoverCallback("on_llm_invoke_input")
	spanState := SpanStateFromCtx(ctx)
	if spanState == nil {
		return nil
	}
	h.openLlmSpan(ctx, data, spanState)
	return nil
}

// OnLLMStreamInput LLM stream 调用前：打开 LLM span（与 invoke_input 共享逻辑）。
// Python: on_llm_stream_input
func (h *OtelCallbackHandler) OnLLMStreamInput(ctx context.Context, data *cb.LLMCallEventData) any {
	defer recoverCallback("on_llm_stream_input")
	spanState := SpanStateFromCtx(ctx)
	if spanState == nil {
		return nil
	}
	h.openLlmSpan(ctx, data, spanState)
	return nil
}

// OnLLMInput 用 provider 归一后的请求增强已开的 LLM span。
// Python: on_llm_input（callback_handler.py:529-564）——LLM_*_INPUT 在
// 模型客户端归一请求前开 span，provider 的 LLM_INPUT 事件是附加结构化
// 请求字段的权威来源；它不关闭也不替换 span，不动旧扁平索引字段。
func (h *OtelCallbackHandler) OnLLMInput(ctx context.Context, data *cb.LLMCallEventData) any {
	defer recoverCallback("on_llm_input")
	spanState := SpanStateFromCtx(ctx)
	if spanState == nil {
		return nil
	}
	// Python: span = get_current_llm_span(); state = span.otel_llm_state
	state := spanState.PopLlmSpanState(true)
	if state == nil || !state.Span.IsRecording() {
		return nil
	}
	if data.Messages == nil || state.ContextWindowCommitted {
		return nil
	}
	providerMessages := normalizeMessages(data.Messages)
	if len(providerMessages) == len(state.MessageOccurrenceIDs) {
		h.recordStandardStructuredInput(state.Span, providerMessages)
		state.trajectoryMessagesCommitted = h.trajectoryMessages(providerMessages,
			state.MessageOccurrenceIDs, state.MessageMetadata)
	} else {
		state.trajectoryMessagesCommitted = cloneMessageMaps(state.InitialTrajectoryMessages)
	}
	// Python: publish_span_snapshot(state.span, "attributes")（:555，帧通道快照面）
	if ro := asReadOnlySpan(state.Span); ro != nil {
		GetSpanRecordProcessor().PublishSnapshot(ro, "attributes")
	}
	// Python: emit_context_window_commit(tracer, llm_span, messages, request_purpose)
	EmitContextWindowCommit(h.tracer(), state.Span, state.trajectoryMessagesCommitted,
		state.RequestPurpose)
	state.ContextWindowCommitted = true
	return nil
}

// OnLLMResponseStarted 响应头到达时记录首字节时延与 SDK 重试次数。
// Python: on_llm_response_started（callback_handler.py:608-624）。
func (h *OtelCallbackHandler) OnLLMResponseStarted(ctx context.Context, data *cb.LLMCallEventData) any {
	defer recoverCallback("on_llm_response_started")
	spanState := SpanStateFromCtx(ctx)
	if spanState == nil {
		return nil
	}
	state := spanState.PopLlmSpanState(true)
	if state == nil || !state.Span.IsRecording() || state.ResponseStartedNs != 0 {
		return nil
	}
	state.ResponseStartedNs = time.Now().UnixNano()
	state.Span.SetAttributes(attribute.Float64(UCGenAIResponseTimeToFirstByteMs,
		float64(state.ResponseStartedNs-state.StartNs)/1_000_000.0))
	if data.RetryCount != nil {
		state.Span.SetAttributes(attribute.Int(UCRequestRetryCount, *data.RetryCount))
	}
	return nil
}

// OnLLMRoute 把模型组请求实际路由到的模型名写在已开的 span 上。
// Python: on_llm_route（callback_handler.py:626-664）——span 在路由器选定
// 部署前打开，初名是逻辑 "*" 模型；LLM_ROUTE_ATTEMPT（请求发出，无论成败）
// 与 LLM_ROUTE（有路由应答）都在同一次调用内为 span 改名并回填记录的输入。
func (h *OtelCallbackHandler) OnLLMRoute(ctx context.Context, data map[string]any) any {
	defer recoverCallback("on_llm_route")
	spanState := SpanStateFromCtx(ctx)
	if spanState == nil {
		return nil
	}
	state := spanState.PopLlmSpanState(true)
	if state == nil || !state.Span.IsRecording() {
		return nil
	}
	routeMetadata, _ := data["route_metadata"].(map[string]any)
	if routeMetadata == nil {
		return nil
	}
	// Python: group_id = str(route_metadata.get("model_group_id") or "").strip()
	groupID := trimmedString(routeMetadata["model_group_id"])
	if groupID != "" {
		state.Span.SetAttributes(attribute.String(UCModelGroupID, groupID))
	}
	modelName := trimmedString(routeMetadata["model_name"])
	if modelName == "" {
		return nil
	}
	// Python: state.span.update_name(f"chat {model_name}")
	if namer, ok := state.Span.(interface{ SetName(string) }); ok {
		namer.SetName(fmt.Sprintf("chat %s", modelName))
	}
	state.Span.SetAttributes(attribute.String(GenAIRequestModel, modelName))
	routeID := trimmedString(routeMetadata["route_id"])
	if routeID != "" {
		state.Span.SetAttributes(attribute.String(UCModelGroupRouteID, routeID))
	}
	routedModel := trimmedString(routeMetadata["routed_model"])
	if routedModel == "" {
		return nil
	}
	// Python: self._fill_routed_model_in_input(state, routed_model)
	h.fillRoutedModelInInput(state, routedModel)
	return nil
}

// fillRoutedModelInInput 把 span 记录的输入中的路由模型占位符回填为实际路由。
// Python: _fill_routed_model_in_input（callback_handler.py:652-676）——覆盖
// 记录输入的两个位置：输入消息与（动态上下文以 system 文本发送的厂商的）
// system instructions；始终按首次记录的原值回填，每次尝试陈述它实际发往的模型。
func (h *OtelCallbackHandler) fillRoutedModelInInput(state *LlmSpanState, routedModel string) {
	if state.RoutedInputOriginal == nil {
		state.RoutedInputOriginal = map[string]string{}
		for key, value := range map[string]string{
			GenAIInputMessages:      state.initialInputMessagesJSON,
			GenAISystemInstructions: state.initialSystemInstructionsJSON,
		} {
			if value != "" && intellirouter.HasRoutedModelPlaceholder(value) {
				state.RoutedInputOriginal[key] = value
			}
		}
	}
	for key, value := range state.RoutedInputOriginal {
		state.Span.SetAttributes(attribute.String(key, intellirouter.FillRoutedModel(value, routedModel)))
	}
}

// OnLLMStreamCompleted 以累计结果关闭一次自然耗尽的流式调用。
// Python: on_llm_stream_completed（callback_handler.py:749-777）。
func (h *OtelCallbackHandler) OnLLMStreamCompleted(ctx context.Context, data *cb.LLMCallEventData) any {
	defer recoverCallback("on_llm_stream_completed")
	spanState := SpanStateFromCtx(ctx)
	if spanState == nil {
		return data.Response
	}
	state := spanState.PopLlmSpanState(false)
	if state == nil {
		return data.Response
	}
	h.closeLlmSpan(ctx, state, data.Response)
	return data.Response
}

// OnLLMOutput 应用 provider 输出事实并保留旧式终态事件行为。
// Python: on_llm_output（callback_handler.py:684-748）——经 Model 走统一
// 收尾的调用只增强未关 span；旧式手工开 span 的路径仍视其为终态。
func (h *OtelCallbackHandler) OnLLMOutput(ctx context.Context, data *cb.LLMCallEventData) any {
	defer recoverCallback("on_llm_output")
	spanState := SpanStateFromCtx(ctx)
	if spanState == nil {
		return nil
	}
	state := spanState.PopLlmSpanState(true)
	if state == nil {
		return nil
	}
	if !state.Span.IsRecording() {
		return nil
	}
	// Python: if usage_from_trigger is not None: self._record_usage_attrs(state, usage, skip_existing=True)
	if data.Usage != nil {
		h.recordUsageAttrs(state, data.Usage)
	}
	// Python: if expects_unified_llm_completion(): return
	if llm.ExpectsUnifiedLLMCompletion(ctx) {
		return nil
	}
	// 旧式手工开 span 路径：LLM_OUTPUT 仍为终态。
	state = spanState.PopLlmSpanState(false)
	if state == nil || !state.Span.IsRecording() {
		return nil
	}
	completionText := fmt.Sprintf("%v", data.Response)
	reasoningText := extractReasoningContent(data.Response)
	h.finalizeLlmSpanOutput(ctx, state, completionText, reasoningText, data.Response, data.Usage)
	return nil
}

// OnAgentStreamInput agent stream 调用前：与 invoke_input 同逻辑。
// Python: on_agent_stream_input（callback_handler.py:1052-1054）。
func (h *OtelCallbackHandler) OnAgentStreamInput(ctx context.Context, data *cb.GlobalAgentEventData) any {
	defer recoverCallback("on_agent_stream_input")
	return h.OnAgentInvokeInput(ctx, data)
}

// OnAgentStreamOutput agent stream 输出：与 invoke_output 同逻辑。
// Python: on_agent_stream_output（callback_handler.py:1056-1059）。
func (h *OtelCallbackHandler) OnAgentStreamOutput(ctx context.Context, data *cb.GlobalAgentEventData) any {
	defer recoverCallback("on_agent_stream_output")
	return h.OnAgentInvokeOutput(ctx, data)
}

// OnLLMStreamOutput LLM stream 每个 chunk：记录 per-chunk 事件和 TTFT。
// Python: on_llm_stream_output
func (h *OtelCallbackHandler) OnLLMStreamOutput(ctx context.Context, data *cb.LLMCallEventData) any {
	defer recoverCallback("on_llm_stream_output")
	spanState := SpanStateFromCtx(ctx)
	if spanState == nil {
		return nil
	}
	// Python: state = get_current_llm_span() → span.otel_llm_state（peek）
	state := spanState.PopLlmSpanState(true)
	if state == nil || !state.Span.IsRecording() {
		return nil
	}
	chunk := data.Response
	nowNs := time.Now().UnixNano()
	// Python: 首个 chunk 记录 TTFC（标准键以秒为单位；块可能是纯 framing）
	if state.FirstChunkNs == 0 {
		state.FirstChunkNs = nowNs
		state.Span.SetAttributes(attribute.Float64(GenAIResponseTimeToFirstChunk,
			float64(state.FirstChunkNs-state.StartNs)/1e9))
	}
	state.LastChunkNs = nowNs
	// Python: 首块可能是纯 framing（prefill 完成前的 role-only delta），
	// TTFT 等真正携带模型输出的块。
	if c, ok := chunk.(*llmschema.AssistantMessageChunk); ok && c.CarriesOutputToken() {
		if state.FirstTokenNs == 0 {
			state.FirstTokenNs = nowNs
			state.Span.SetAttributes(attribute.Float64(UCGenAIResponseTimeToFirstTokenMs,
				float64(nowNs-state.StartNs)/1e6))
		}
		state.LastTokenNs = nowNs
	}
	delta := coerceMessageContent(messageContent(chunk))
	// Python: reasoning 分帧计时（SDK chunk 无时间戳，monotonic_ns 是最佳点）
	reasoningChunk := extractReasoningContent(chunk)
	if reasoningChunk != "" {
		nowNs = time.Now().UnixNano()
		if state.ReasoningFirstNs == 0 {
			state.ReasoningFirstNs = nowNs
			state.ReasoningStartWallNs = time.Now().UnixNano()
		}
		state.ReasoningLastNs = nowNs
	}
	// Python: self._record_stream_event(state, chunk, delta, reasoning_chunk)
	h.recordStreamEvent(state, chunk, delta, reasoningChunk)
	// Python: self._maybe_record_response_attrs(state, chunk)
	h.maybeRecordResponseAttrs(state, chunk)
	return nil
}

// recordStreamEvent 发送一帧流事件并维护 span 的 phase 标记。
// Python: callback_handler.py:1441-1478 _record_stream_event
// （帧经 span_record_processor 的帧通道扇出——该处理器 Go 未移植，发布段
// ⤵️ 22.6/22.9 登记；span 本体的 phase 标记本批完整落地）
func (h *OtelCallbackHandler) recordStreamEvent(state *LlmSpanState, chunk any, textDelta, reasoningDelta string) {
	sequence := state.StreamEventSequence
	state.StreamEventSequence++
	kind, text, toolCallID, toolName, argumentsDelta := h.streamFrameFields(chunk, textDelta, reasoningDelta)
	// Python: self._publish_stream_frame(state, sequence=..., kind=..., ...)（:1521-1556）
	h.publishStreamFrame(state, sequence, kind, text, toolCallID, toolName, argumentsDelta)
	h.advanceStreamPhase(state, sequence, kind, toolCallID, toolName)
}

// publishStreamFrame 把一帧交给流帧通道。
// Python: callback_handler.py:1520-1556 _publish_stream_frame
func (h *OtelCallbackHandler) publishStreamFrame(state *LlmSpanState, sequence int, kind, text, toolCallID, toolName, argumentsDelta string) {
	spanContext := state.Span.SpanContext()
	attributes := spanAttributesOf(state.Span)
	recordedAt := time.Now().UnixNano()
	record := NewStreamFrameRecord()
	record.EventName = UCStreamFrameEvent
	record.TimestampUnixNano = recordedAt
	record.ObservedTimestampUnixNano = recordedAt
	record.TraceID = spanContext.TraceID().String()
	record.SpanID = spanContext.SpanID().String()
	record.Sequence = int64(sequence)
	record.Kind = kind
	record.SessionID = attributeTextPtr(attributes, GenAIConversationID)
	record.ExecutionSubjectID = attributeTextPtr(attributes, UCExecutionSubjectID)
	record.ExecutionSubjectSessionID = attributeTextPtr(attributes, UCExecutionSubjectSessionID)
	if text != "" {
		record.Text = &text
	}
	if toolCallID != "" {
		record.ToolCallID = &toolCallID
	}
	if toolName != "" {
		record.ToolName = &toolName
	}
	if argumentsDelta != "" {
		record.ArgumentsDelta = &argumentsDelta
	}
	GetSpanRecordProcessor().PublishStreamFrame(record)
}

// streamFrameFields 把一次流式回调解析成一帧的字段。
// Python: callback_handler.py:1479-1520 _stream_frame_fields
// 返回：kind / text / tool_call_id / tool_name / arguments_delta
func (h *OtelCallbackHandler) streamFrameFields(chunk any, textDelta, reasoningDelta string) (kind, text, toolCallID, toolName, argumentsDelta string) {
	toolCalls := fieldOf(chunk, "tool_calls")
	if reasoningDelta != "" {
		return "reasoning-delta", redactCompletionFn(h.config)(reasoningDelta), "", "", ""
	}
	if hasToolCalls(toolCalls) {
		var firstTool any
		if items, ok := toolCalls.([]any); ok && len(items) > 0 {
			firstTool = items[0]
		} else {
			firstTool = toolCalls
		}
		id := fieldOf(firstTool, "id")
		name := fieldOf(firstTool, "name")
		args := fieldOf(firstTool, "arguments")
		if args != nil && args != "" {
			argumentsDelta = redactCompletionFn(h.config)(coerceMessageContent(args))
		}
		if id != nil {
			toolCallID = fmt.Sprintf("%v", id)
		}
		if name != nil {
			toolName = fmt.Sprintf("%v", name)
		}
		return "tool-call-delta", "", toolCallID, toolName, argumentsDelta
	}
	if fieldOf(chunk, "usage_metadata") != nil && textDelta == "" {
		return "usage", "", "", "", ""
	}
	if textDelta != "" {
		text = redactCompletionFn(h.config)(textDelta)
	}
	return "text-delta", text, "", "", ""
}

// hasToolCalls 判断 tool_calls 字段是否非空。
func hasToolCalls(v any) bool {
	if v == nil {
		return false
	}
	if items, ok := v.([]any); ok {
		return len(items) > 0
	}
	return true
}

// advanceStreamPhase 让 span 的 phase 标记与帧流同步。
// Python: callback_handler.py:1559-1596 _advance_stream_phase
func (h *OtelCallbackHandler) advanceStreamPhase(state *LlmSpanState, sequence int, kind, toolCallID, toolName string) {
	if kind == "usage" {
		// Python: usage 不携带内容，不属于任何 phase
		return
	}
	if !state.StreamOpened {
		state.Span.AddEvent(UCStreamOpenEvent, trace.WithAttributes(attribute.Int(UCEventSequence, sequence)))
		state.StreamOpened = true
	}
	// Python: 一次工具调用自成 phase——连续调用同类但工作不同，读者需要边界
	samePhase := state.StreamPhase != nil &&
		state.StreamPhase.Kind == kind &&
		state.StreamPhase.ToolCallID == toolCallID
	if samePhase {
		state.StreamPhaseLastSequence = sequence
		return
	}
	closeStreamPhase(state)
	phaseAttrs := []attribute.KeyValue{
		attribute.String(UCStreamKind, kind),
		attribute.Int(UCStreamPhaseFirstSequence, sequence),
	}
	if toolCallID != "" {
		phaseAttrs = append(phaseAttrs, attribute.String(GenAIToolCallID, toolCallID))
	}
	if toolName != "" {
		phaseAttrs = append(phaseAttrs, attribute.String(GenAIToolName, toolName))
	}
	state.Span.AddEvent(UCStreamPhaseOpenEvent, trace.WithAttributes(phaseAttrs...))
	state.StreamPhase = &StreamPhaseState{Kind: kind, ToolCallID: toolCallID}
	state.StreamPhaseLastSequence = sequence
}

// closeStreamPhase 写刚结束 phase 的关闭标记。
// Python: callback_handler.py:1597-1616 _close_stream_phase —— phase 只有在
// 下一个 phase 开启或流结束（绝不可能是它自己的最后一帧）时才能确认关闭。
func closeStreamPhase(state *LlmSpanState) {
	if state.StreamPhase == nil {
		return
	}
	phaseAttrs := []attribute.KeyValue{
		attribute.String(UCStreamKind, state.StreamPhase.Kind),
		attribute.Int(UCStreamPhaseLastSequence, state.StreamPhaseLastSequence),
	}
	if state.StreamPhase.ToolCallID != "" {
		phaseAttrs = append(phaseAttrs, attribute.String(GenAIToolCallID, state.StreamPhase.ToolCallID))
	}
	state.Span.AddEvent(UCStreamPhaseCloseEvent, trace.WithAttributes(phaseAttrs...))
	state.StreamPhase = nil
}

// closeStreamMarkers 关闭未决 phase 并标记帧流结束。
// Python: callback_handler.py:1617-1626 _close_stream_markers
func closeStreamMarkers(state *LlmSpanState) {
	if !state.StreamOpened {
		return
	}
	closeStreamPhase(state)
	state.Span.AddEvent(UCStreamCloseEvent, trace.WithAttributes(attribute.Int(UCStreamFrameCount, state.StreamEventSequence)))
}

// OnLLMInvokeOutput LLM invoke 调用后：关闭 LLM span，可选生成 reasoning 子 span。
// Python: on_llm_invoke_output
func (h *OtelCallbackHandler) OnLLMInvokeOutput(ctx context.Context, data *cb.LLMCallEventData) any {
	defer recoverCallback("on_llm_invoke_output")
	spanState := SpanStateFromCtx(ctx)
	if spanState == nil {
		return nil
	}
	// Python: state = pop_llm_span_state()
	state := spanState.PopLlmSpanState(false)
	if state == nil {
		return nil
	}
	// Python: response = kwargs.get("result")
	h.closeLlmSpan(ctx, state, data.Response)
	return nil
}

// OnLLMCallError LLM 调用失败：标记 span 为 ERROR 并关闭。
// Python: on_llm_call_error
func (h *OtelCallbackHandler) OnLLMCallError(ctx context.Context, data *cb.LLMCallEventData) any {
	defer recoverCallback("on_llm_call_error")
	spanState := SpanStateFromCtx(ctx)
	if spanState == nil {
		return nil
	}
	// Python: state = pop_llm_span_state()
	state := spanState.PopLlmSpanState(false)
	if state == nil {
		return nil
	}
	// Python: exc = kwargs.get("error") or kwargs.get("exception")
	if data.Error != nil {
		// Python: state.span.record_exception(exc)
		state.Span.RecordError(data.Error)
		// Python: state.span.set_status(Status(StatusCode.ERROR, str(exc)))
		state.Span.SetStatus(codes.Error, data.Error.Error())
	} else {
		// Python: state.span.set_status(Status(StatusCode.ERROR, "llm call error"))
		state.Span.SetStatus(codes.Error, "llm call error")
	}
	// Python: state.span.end()
	state.Span.End()
	// Go 不需要 otel_context.detach（Python: if state.context_token is not None: otel_context.detach）
	return nil
}

// OnToolCallStarted Tool 调用启动：打开 tool span。
// Python: callback_handler.py:846-891 on_tool_call_started
func (h *OtelCallbackHandler) OnToolCallStarted(ctx context.Context, data *cb.ToolCallEventData) any {
	defer recoverCallback("on_tool_call_started")
	spanState := SpanStateFromCtx(ctx)
	if spanState == nil {
		return nil
	}
	toolName := data.ToolName
	if toolName == "" {
		toolName = "unknown"
	}
	// Python: authoritative = self._matching_authoritative_tool_span(tool_name, tool_id)
	//（tool_spans_suppressed 上游零生产者——suppress_tool_spans 全树无调用点，
	// 23.11 先例不移植，偏差登记 spec §4）
	if authoritative := spanState.AuthoritativeToolSpan(toolName, data.ToolID); authoritative != nil {
		// Python: 调用者已在自己的 lane 记录本调用——补资源 id 与参数即可
		if data.ToolID != "" {
			authoritative.Span.SetAttributes(attribute.String(UCToolResourceID, data.ToolID))
		}
		authoritative.Span.SetAttributes(attribute.String(GenAIToolCallArguments,
			RedactPrompt(serializeToolInputs(data.Inputs), h.config)))
		// Python: publish_span_snapshot(authoritative, "attributes")（:865）
		if ro := asReadOnlySpan(authoritative.Span); ro != nil {
			GetSpanRecordProcessor().PublishSnapshot(ro, "attributes")
		}
		return nil
	}
	// Python: parent_ctx = self._get_parent_context_for_llm_tool()
	llmSC := spanState.CurrentLLMSpanContext()
	parentCtx := ctx
	if llmSC.IsValid() {
		parentCtx = trace.ContextWithSpanContext(ctx, llmSC)
	}
	// Python: start_span(name=f"execute_tool {tool_name}", kind=INTERNAL)
	_, toolSpan := h.tracer().Start(parentCtx, "execute_tool "+toolName, trace.WithSpanKind(trace.SpanKindInternal))
	toolSpan.SetAttributes(attribute.String(GenAIOperationName, "execute_tool"))
	toolSpan.SetAttributes(attribute.String(UCTrajectorySchemaVersion, TrajectorySpanSchemaVersion))
	toolSpan.SetAttributes(attribute.String(UCTrajectoryRecordKind, "tool"))
	toolSpan.SetAttributes(attribute.String(GenAIToolName, toolName))
	// Python: if tool_id is not None: span.set_attribute(OJ_TOOL_RESOURCE_ID, str(tool_id))
	if data.ToolID != "" {
		toolSpan.SetAttributes(attribute.String(UCToolResourceID, data.ToolID))
	}
	toolSpan.SetAttributes(attribute.String(GenAIToolCallArguments,
		RedactPrompt(serializeToolInputs(data.Inputs), h.config)))
	// Python: self._propagate_session_context(span)
	h.propagateSessionContext(toolSpan, spanState, false)
	// Python: self._stamp_parent_member_name(span)
	h.stampParentMemberName(toolSpan, spanState)
	// Python: push_tool_span(tool_name, span)
	spanState.PushToolSpan(toolName, toolSpan)
	// Python: publish_span_snapshot(span, "attributes")（:889）
	if ro := asReadOnlySpan(toolSpan); ro != nil {
		GetSpanRecordProcessor().PublishSnapshot(ro, "attributes")
	}
	return nil
}

// OnToolCallFinished Tool 调用完成：附加 result 并按结果自身成败关闭。
// Python: callback_handler.py:893-940 on_tool_call_finished
func (h *OtelCallbackHandler) OnToolCallFinished(ctx context.Context, data *cb.ToolCallEventData) any {
	defer recoverCallback("on_tool_call_finished")
	spanState := SpanStateFromCtx(ctx)
	if spanState == nil {
		return nil
	}
	toolName := data.ToolName
	if toolName == "" {
		toolName = "unknown"
	}
	// Python: authoritative 分支——结果写给权威 span 后直接返回
	if authoritative := spanState.AuthoritativeToolSpan(toolName, data.ToolID); authoritative != nil {
		authoritative.Span.SetAttributes(attribute.String(GenAIToolCallResult,
			RedactCompletion(serializeToolResult(data.Result), h.config)))
		// Python: publish_span_snapshot(authoritative, "output")（:903）
		if ro := asReadOnlySpan(authoritative.Span); ro != nil {
			GetSpanRecordProcessor().PublishSnapshot(ro, "output")
		}
		return nil
	}
	span := spanState.PopToolSpan(toolName)
	if span == nil {
		return nil
	}
	// Python: span.set_attribute(GEN_AI_TOOL_CALL_RESULT, redact_completion(self._serialize_tool_result(result), ...))
	span.SetAttributes(attribute.String(GenAIToolCallResult,
		RedactCompletion(serializeToolResult(data.Result), h.config)))
	// Python: 返回 success=false 的工具从不抛异常，状态必须来自结果本身，
	// 否则失败调用会被记成 OK。
	if failureReason := ToolFailureReason(data.Result); failureReason == "" {
		span.SetStatus(codes.Ok, "")
	} else {
		span.SetAttributes(attribute.String(ErrorType, ToolReportedFailure))
		span.SetStatus(codes.Error, RedactErrorSummary(failureReason, h.config))
	}
	span.End()
	return nil
}

// OnToolCallError Tool 调用失败：镜像模型收到的结果文本并标记错误。
// Python: callback_handler.py:941-989 on_tool_call_error
func (h *OtelCallbackHandler) OnToolCallError(ctx context.Context, data *cb.ToolCallEventData) any {
	defer recoverCallback("on_tool_call_error")
	spanState := SpanStateFromCtx(ctx)
	if spanState == nil {
		return nil
	}
	toolName := data.ToolName
	if toolName == "" {
		toolName = "unknown"
	}
	// Python: 权威分支直接返回（错误由权威属主记录）
	if spanState.AuthoritativeToolSpan(toolName, data.ToolID) != nil {
		return nil
	}
	span := spanState.PopToolSpan(toolName)
	if span == nil {
		return nil
	}
	// Python: 抛出的调用 ability manager 仍会给模型一个工具结果文本，
	// 记录同款文本，避免 span 成为唯一"看起来什么都没返回"的地方。
	if data.Error != nil {
		span.SetAttributes(attribute.String(GenAIToolCallResult,
			RedactCompletion(ToolResultForException(data.Error), h.config)))
		// Python: record_span_error（error_reporting.py）——记录异常、设
		// error.type 与脱敏摘要状态并收口。
		recordSpanError(span, data.Error, "", "", "", h.config)
		return nil
	}
	span.SetStatus(codes.Error, "tool call error")
	span.End()
	return nil
}

// serializeToolResult 工具结果序列化。
// Python: callback_handler.py:2103-2111 _serialize_tool_result
func serializeToolResult(result any) string {
	if result == nil {
		return ""
	}
	if _, ok := result.(map[string]any); !ok {
		if s, ok := result.(string); ok {
			return s
		}
		if _, ok := result.(error); ok {
			return fmt.Sprintf("%v", result)
		}
	}
	return marshalJSONString(result)
}

// OnAgentInvokeInput Agent 调用前：打开 agent span。
// Python: on_agent_invoke_input
func (h *OtelCallbackHandler) OnAgentInvokeInput(ctx context.Context, data *cb.GlobalAgentEventData) any {
	defer recoverCallback("on_agent_invoke_input")
	spanState := SpanStateFromCtx(ctx)
	if spanState == nil {
		return nil
	}
	// Python: agent_id, role, query = self._unpack_agent_inputs(inputs)
	agentID, role, query := unpackAgentInputs(data.Inputs, data.AgentID)
	// 创建子 span 时，以当前 LLM span 为 parent
	// Python: span = self._tracer().start_span(name=f"agent.{agent_id}", kind=SpanKind.INTERNAL)
	llmSC := spanState.CurrentLLMSpanContext()
	parentCtx := ctx
	if llmSC.IsValid() {
		parentCtx = trace.ContextWithSpanContext(ctx, llmSC)
	}
	_, agentSpan := h.tracer().Start(parentCtx, "agent."+agentID, trace.WithSpanKind(trace.SpanKindInternal))
	// Python: span.set_attribute(AT_AGENT_ID, agent_id)
	agentSpan.SetAttributes(attribute.String(ATAgentID, agentID))
	// Python: if role: span.set_attribute(AT_AGENT_ROLE, role)
	if role != "" {
		agentSpan.SetAttributes(attribute.String(ATAgentRole, role))
	}
	// Python: if query: span.set_attribute(AT_AGENT_INPUT, redact_prompt(query, self._config))
	if query != "" {
		agentSpan.SetAttributes(attribute.String(ATAgentInput, RedactPrompt(query, h.config)))
	}
	// 成员执行主体归属盖章（Python: rail.py:1210 on_agent_invoke_input——
	// current_execution_subject() 非空时向 agent span 盖 execution_subject.*
	// 五属性，轨迹查看器据此主体化成员泳道；subject 由 TeamAgent 成员轮
	// 入口绑进 ctx，Go 以 ctx 值注入替代 ContextVar，D-22.9-14）。
	if subject := execsubject.ExecutionSubjectFromCtx(ctx); subject != nil {
		agentSpan.SetAttributes(attribute.String(UCExecutionSubjectID, subject.SubjectID))
		agentSpan.SetAttributes(attribute.String(UCExecutionSubjectDisplayName, subject.DisplayName))
		agentSpan.SetAttributes(attribute.String(UCExecutionSubjectKind, subject.Kind))
		if subject.ParentSubjectID != "" {
			agentSpan.SetAttributes(attribute.String(UCExecutionSubjectParentID, subject.ParentSubjectID))
		}
		if subject.SessionID != "" {
			agentSpan.SetAttributes(attribute.String(UCExecutionSubjectSessionID, subject.SessionID))
		}
	}
	// Python: push_agent_span(agent_id, span)
	spanState.PushAgentSpan(agentID, agentSpan)
	// 关联属性载体登记（Python 的 _propagate_session_context 从 agent span
	// 属性读取 GEN_AI_AGENT_*；Go 的 span 不可回读，写入侧同步登记——偏差 spec §4）
	spanState.SetCorrelation(GenAIAgentID, attribute.StringValue(agentID))
	spanState.SetCorrelation(GenAIAgentName, attribute.StringValue(agentID))
	if role != "" {
		spanState.SetCorrelation(ATAgentRole, attribute.StringValue(role))
	}
	// Python: current 槽位（get_current_agent_span）——Go 以 "current" 槽承载
	spanState.PushAgentSpan("current", agentSpan)
	return nil
}

// OnAgentInvokeOutput Agent 调用后：关闭 agent span。
// Python: on_agent_invoke_output
func (h *OtelCallbackHandler) OnAgentInvokeOutput(ctx context.Context, data *cb.GlobalAgentEventData) any {
	defer recoverCallback("on_agent_invoke_output")
	spanState := SpanStateFromCtx(ctx)
	if spanState == nil {
		return nil
	}
	// Python: agent_id, _, _ = self._unpack_agent_inputs(inputs)
	agentID, _, _ := unpackAgentInputs(data.Inputs, data.AgentID)
	// Python: span = pop_agent_span(agent_id)
	span := spanState.PopAgentSpan(agentID)
	if span == nil {
		return nil
	}
	// current 槽位同步弹出（get_current_agent_span 归零）
	spanState.PopAgentSpan("current")
	// Python: span.set_attribute(AT_AGENT_OUTPUT, redact_completion(output, self._config))
	span.SetAttributes(attribute.String(ATAgentOutput, RedactCompletion(data.Result, h.config)))
	// Python: span.set_status(Status(StatusCode.OK))
	span.SetStatus(codes.Ok, "")
	// Python: span.end()
	span.End()
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// tracer 解析 tracer。如果注入了显式 tracer 则使用，否则懒加载。
// Python: OtelCallbackHandler._tracer()
func (h *OtelCallbackHandler) tracer() trace.Tracer {
	if h.injectedTracer != nil {
		return h.injectedTracer
	}
	return GetTracer(tracerName)
}

// openLlmSpan 共享逻辑：打开 LLM span。
// Python: callback_handler.py:1064-1189 _open_llm_span(kwargs, is_streaming)
func (h *OtelCallbackHandler) openLlmSpan(ctx context.Context, data *cb.LLMCallEventData, spanState *OtelSpanState) {
	// Python: model_name = str(kwargs.get("model") or self._derive_model_name(kwargs) or "").strip()
	modelName := strings.TrimSpace(data.ModelName)
	if modelName == "" {
		modelName = strings.TrimSpace(deriveModelName(data.Extra))
	}
	// Python: call_id = get_current_llm_call_id()
	// —— 必须在回调仍处于调用方 LLM call scope 时读取，后续 chunk/usage/completion
	// 都靠它回配到本 span。
	callID := llm.GetCurrentLLMCallID(ctx)
	// 创建子 span 时，以当前 LLM span 为 parent（支持嵌套 LLM 调用）
	// Python: parent_ctx = self._get_parent_context_for_llm_tool()
	llmSC := spanState.CurrentLLMSpanContext()
	parentCtx := ctx
	if llmSC.IsValid() {
		parentCtx = trace.ContextWithSpanContext(ctx, llmSC)
	}
	// Python: span = start_span(name=f"chat {model_name}" if model_name else "chat", kind=CLIENT)
	spanName := "chat"
	if modelName != "" {
		spanName = "chat " + modelName
	}
	_, llmSpan := h.tracer().Start(parentCtx, spanName, trace.WithSpanKind(trace.SpanKindClient))
	// Python 不发射 gen_ai.system（Go 侧 OpenLLMetry 残留键已随 22.4 删除）。
	if callID != "" {
		llmSpan.SetAttributes(attribute.String(UCRequestID, callID))
	}
	// Python: span.set_attribute(OJ_INFERENCE_ID, f"{span.context.span_id:016x}")
	llmSpan.SetAttributes(attribute.String(UCInferenceID, fmt.Sprintf("%016x", llmSpan.SpanContext().SpanID())))
	// Python: span.set_attribute(GEN_AI_OPERATION_NAME, "chat")
	llmSpan.SetAttributes(attribute.String(GenAIOperationName, "chat"))
	// Python: span.set_attribute(OJ_TRAJECTORY_SCHEMA_VERSION, TRAJECTORY_SPAN_SCHEMA_VERSION)
	llmSpan.SetAttributes(attribute.String(UCTrajectorySchemaVersion, TrajectorySpanSchemaVersion))
	// Python: span.set_attribute(OJ_TRAJECTORY_RECORD_KIND, "inference")
	llmSpan.SetAttributes(attribute.String(UCTrajectoryRecordKind, TrajectoryRecordKindInference))
	// Python: span.set_attribute(GEN_AI_REQUEST_STREAM, is_streaming)
	llmSpan.SetAttributes(attribute.Bool(GenAIRequestStream, data.IsStream))
	// Python: provider_name = self._derive_provider_name(kwargs); if provider_name: ...
	if providerName := deriveProviderName(data); providerName != "" {
		llmSpan.SetAttributes(attribute.String(GenAIProviderName, providerName))
	}
	// Python: if model_name and model_name.lower() != "unknown": set GEN_AI_REQUEST_MODEL
	if modelName != "" && !strings.EqualFold(modelName, "unknown") {
		llmSpan.SetAttributes(attribute.String(GenAIRequestModel, modelName))
	}
	// Python: temperature / top_p / max_tokens（kwargs 取值，caster 失败静默跳过）
	if data.Temperature != nil {
		llmSpan.SetAttributes(attribute.Float64(GenAIRequestTemperature, *data.Temperature))
	}
	if data.TopP != nil {
		llmSpan.SetAttributes(attribute.Float64(GenAIRequestTopP, *data.TopP))
	}
	if data.MaxTokens != nil {
		llmSpan.SetAttributes(attribute.Int(GenAIRequestMaxTokens, *data.MaxTokens))
	}
	// Python: msg_count = len(messages); span.set_attribute(OJ_REQUEST_MESSAGE_COUNT, msg_count)
	// —— 无条件发射（含 messages 为空时的 0）。
	normalized := normalizeMessages(data.Messages)
	llmSpan.SetAttributes(attribute.Int(UCRequestMessageCount, len(normalized)))
	// Python: self._record_input_message_provenance(span, messages)
	if len(normalized) > 0 {
		h.recordInputMessageProvenance(llmSpan, normalized)
	}
	// Python: self._record_standard_structured_input(span, messages)
	// callback_handler.py:1730 —— 标准结构化输入属性是轨迹消息重放
	// （ReadLLMExchange）的数据源，缺它 TrajectoryToMessages 恒空。
	// 开 span 时捕获供后续 fill/commit 使用的属性值（Go 的 trace.Span 接口
	// 不支持属性回读，等价偏差登记 spec §4）。
	var structuredInputJSON, structuredSystemJSON string
	if len(normalized) > 0 {
		structuredInputJSON, structuredSystemJSON = h.recordStandardStructuredInput(llmSpan, normalized)
	}
	// Python: span.set_attribute(OJ_REQUEST_NUMBER, self._next_request_number())
	llmSpan.SetAttributes(attribute.Int(UCRequestNumber, nextRequestNumber(GetCurrentSessionID())))
	// Python: request_purpose 闭集归一，合法才发射
	requestPurpose := ""
	if v, ok := data.Extra["request_purpose"].(string); ok && (v == "assistant" || v == "compaction") {
		requestPurpose = v
		llmSpan.SetAttributes(attribute.String(UCRequestPurpose, requestPurpose))
	}
	if requestPurpose == "" {
		requestPurpose = "assistant"
	}
	// Python: 消息条数是展示事实，同时镜像到归属的 agent span
	// —— Go 的 trace.Span 不支持已开 span 的属性回读镜像，agent span 镜像
	// 经 correlation 载体（偏差登记 spec §4）。
	if agentSpan := spanState.PeekCurrentAgentSpan(); agentSpan != nil {
		agentSpan.SetAttributes(attribute.Int(UCRequestMessageCount, len(normalized)))
	}
	// Python: tools → GEN_AI_TOOL_DEFINITIONS（JSON 序列化，失败降级 _controlled_string）
	if data.Tools != nil {
		normalizedTools := jsonCompatible(data.Tools, 0, map[uintptr]bool{})
		serializedTools := marshalJSONString(normalizedTools)
		if serializedTools == "" {
			serializedTools = marshalJSONString(controlledString(data.Tools))
		}
		llmSpan.SetAttributes(attribute.String(GenAIToolDefinitions, serializedTools))
	}
	// Python: self._propagate_session_context(span, include_additive=True)
	h.propagateSessionContext(llmSpan, spanState, true)
	// Python: subject_id/session_id → OJ_EXECUTION_SUBJECT_REQUEST_NUMBER
	if subjectValue, ok := spanState.CorrelationValue(UCExecutionSubjectID); ok {
		if subjectID := subjectValue.AsString(); subjectID != "" && GetCurrentSessionID() != "" {
			llmSpan.SetAttributes(attribute.Int(
				UCExecutionSubjectRequestNumber,
				NextExecutionSubjectRequestNumber(GetCurrentSessionID(), subjectID),
			))
		}
	}
	// Python: self._stamp_parent_member_name(span)
	h.stampParentMemberName(llmSpan, spanState)
	// Python: message_occurrence_ids / message_metadata / initial_trajectory_messages
	occurrenceIDs := messageOccurrenceIDs(normalized)
	messageMetadata := make([]map[string]any, 0, len(normalized))
	for _, msg := range normalized {
		if md, ok := msg["metadata"].(map[string]any); ok {
			messageMetadata = append(messageMetadata, md)
		} else {
			messageMetadata = append(messageMetadata, nil)
		}
	}
	initialTrajectoryMessages := h.trajectoryMessages(normalized, occurrenceIDs, messageMetadata)
	// Python: push_llm_span_state(LlmSpanState(span=span, start_ns=time.monotonic_ns(), ...))
	// Go 不需要 context_token（不做 otel_context.attach/detach）
	spanState.PushLlmSpanState(&LlmSpanState{
		Span:                          llmSpan,
		StartNs:                       time.Now().UnixNano(),
		CallID:                        callID,
		IsStreaming:                   data.IsStream,
		RequestPurpose:                requestPurpose,
		MessageOccurrenceIDs:          occurrenceIDs,
		MessageMetadata:               messageMetadata,
		InitialTrajectoryMessages:     initialTrajectoryMessages,
		initialInputMessagesJSON:      structuredInputJSON,
		initialSystemInstructionsJSON: structuredSystemJSON,
		spanState:                     spanState,
	})
	// Python: self._stamp_llm_semantic_identity(_llm_st)
	stampLLMSemanticIdentity(llmSpan, callID, data.IsStream)
}

// closeLlmSpan 关闭 LLM span：流标记收口 + 响应属性 + 输出收尾。
// Python: callback_handler.py:1191-1228 _close_llm_span(state, response)
func (h *OtelCallbackHandler) closeLlmSpan(ctx context.Context, state *LlmSpanState, response any) {
	// Python: if not state.span.is_recording(): warn + return
	// Go 的 trace.Span 无法查询 recording 态，恒继续（偏差 spec §4）。
	// Python: self._close_stream_markers(state)
	closeStreamMarkers(state)
	// Python: raw_content / completion_text / reasoning_text
	rawContent := messageContent(response)
	completionText := coerceMessageContent(rawContent)
	reasoningText := extractReasoningContent(response)
	// Python: tool_calls 序列化；有 tool_calls 且 content 非字符串时清空 completion
	tcJSON := serializeToolCalls(fieldOf(response, "tool_calls"))
	if tcJSON != "" {
		if _, isStr := rawContent.(string); !isStr {
			completionText = ""
		}
	}
	// Python: self._maybe_record_response_attrs(state, response)
	h.maybeRecordResponseAttrs(state, response)
	// Python: self._finalize_llm_span_output(state, completion_text, reasoning_text, response=..., usage=...)
	usage := extractUsageMetadata(response)
	h.finalizeLlmSpanOutput(ctx, state, completionText, reasoningText, response, usage)
}

// maybeRecordResponseAttrs 写入 usage / finish_reason / model 属性（如果响应中存在）。
// Python: _maybe_record_response_attrs(state, response)
func (h *OtelCallbackHandler) maybeRecordResponseAttrs(state *LlmSpanState, response any) {
	if response == nil {
		return
	}
	// Python: usage = getattr(response, "usage_metadata", None)
	usage := extractUsageMetadata(response)
	if usage != nil {
		// Python: input_tokens → GEN_AI_USAGE_INPUT_TOKENS
		if usage.InputTokens > 0 {
			state.Span.SetAttributes(attribute.Int(GenAIUsageInputTokens, usage.InputTokens))
		}
		// Python: output_tokens → GEN_AI_USAGE_OUTPUT_TOKENS
		if usage.OutputTokens > 0 {
			state.Span.SetAttributes(attribute.Int(GenAIUsageOutputTokens, usage.OutputTokens))
		}
		// Python 不发射 total_tokens（usage total 键无标准载体，OpenLLMetry 残留已删）
		// Python: model_name → GEN_AI_RESPONSE_MODEL
		if usage.ModelName != "" {
			state.Span.SetAttributes(attribute.String(GenAIResponseModel, usage.ModelName))
		}
	}
	// Python: finish_reason = getattr(response, "finish_reason", None)
	// v2 标准键为 finish_reasons 列表（JSON）——Task 5 对齐 _record_usage_attrs 全量；
	// 此处最小切换保持单值语义。
	finishReason := extractFinishReason(response)
	if finishReason != "" && finishReason != "null" {
		state.Span.SetAttributes(attribute.String(GenAIResponseFinishReasons, marshalJSONString([]string{finishReason})))
	}
}

// recoverCallback 可观测性回调的异常兜底，保证不中断业务路径。
// Python: except Exception as exc: team_logger.warning("otel: xxx failed: {}", exc)
func recoverCallback(methodName string) {
	if r := recover(); r != nil {
		logger.Warn(logComponent).Any("error", r).Str("method", methodName).Msg("OTel callbackexception")
	}
}

// coerceMessageContent 将 content（string 或 list）强制转换为扁平字符串。
// Python: _coerce_message_content(content)
func coerceMessageContent(content any) string {
	if content == nil {
		return ""
	}
	if s, ok := content.(string); ok {
		return s
	}
	// 尝试 JSON 序列化
	b, err := json.Marshal(content)
	if err != nil {
		return fmt.Sprintf("%v", content)
	}
	return string(b)
}

// messageRole 从消息实例或 map 中提取 role。
// Python: _message_role(msg)
func messageRole(msg any) string {
	if m, ok := msg.(map[string]any); ok {
		if r, ok := m["role"]; ok {
			return fmt.Sprintf("%v", r)
		}
		return ""
	}
	// llmschema 消息：GetRole() RoleType（15.24a 集成首跑实证缺陷——
	// 旧断言 GetRole() string 永不匹配，角色恒空）。
	if r, ok := msg.(llmschema.BaseMessage); ok {
		return r.GetRole().String()
	}
	// 兜底：其他 GetRole() string 载体。
	type roleHolder interface{ GetRole() string }
	if r, ok := msg.(roleHolder); ok {
		return r.GetRole()
	}
	return ""
}

// messageContent 从消息实例或 map 中提取 content。
// Python: _message_content(msg)
func messageContent(msg any) any {
	if msg == nil {
		return nil
	}
	if m, ok := msg.(map[string]any); ok {
		return m["content"]
	}
	// llmschema 消息：GetContent() MessageContent（同上实证缺陷）。
	if m, ok := msg.(llmschema.BaseMessage); ok {
		return m.GetContent().String()
	}
	type contentHolder interface{ GetContent() any }
	if c, ok := msg.(contentHolder); ok {
		return c.GetContent()
	}
	return nil
}

// toMessageSlice 将 any 类型的 messages 转换为 []any 切片。
func toMessageSlice(messages any) ([]any, bool) {
	if m, ok := messages.([]any); ok {
		return m, true
	}
	// MessagesParam（model_clients 的消息载体，15.24a 集成首跑实证缺陷）：
	// 事件经 LLMStreamInput/LLMInvokeInput 携带的是本类型，旧实现只认 []any
	// 导致 prompt 属性恒空、轨迹重放不出消息。Python 侧 messages 为 dict/list
	// 直读，无此缝。三种模式归一为 []any。
	if mp, ok := messages.(model_clients.MessagesParam); ok {
		if mp.IsText() {
			// Python str 输入被 SDK 包成一条 UserMessage；此处取语义等价投影。
			return []any{map[string]any{"role": "user", "content": mp.Text()}}, true
		}
		if mp.IsMessages() {
			out := make([]any, 0, len(mp.Messages()))
			for _, m := range mp.Messages() {
				out = append(out, m)
			}
			return out, true
		}
		if dicts := mp.Dicts(); len(dicts) > 0 {
			out := make([]any, 0, len(dicts))
			for _, d := range dicts {
				out = append(out, d)
			}
			return out, true
		}
	}
	// BaseMessage 列表（个别直传路径）
	if m, ok := messages.([]llmschema.BaseMessage); ok {
		out := make([]any, 0, len(m))
		for _, item := range m {
			out = append(out, item)
		}
		return out, true
	}
	return nil, false
}

// extractUsageMetadata 从响应中提取 UsageMetadata。
// Python: usage = getattr(response, "usage_metadata", None)
func extractUsageMetadata(response any) *llmschema.UsageMetadata {
	if response == nil {
		return nil
	}
	if u, ok := response.(*llmschema.UsageMetadata); ok {
		return u
	}
	// Python: getattr(response, "usage_metadata", None)——AssistantMessage 与
	// 流式 AssistantMessageChunk 都携带 usage_metadata 属性。⚠️ 22.9 真链实证：
	// 此前仅处理 *UsageMetadata 与 usageHolder 接口，两类载体全部落 nil，
	// 流式 per-chunk 与 LLM_STREAM_COMPLETED 收尾路径的 usage 四键从未发射
	//（golden 对拍走 data.Usage 直传分支未覆盖此函数，D-22.9-13）。
	if m, ok := response.(*llmschema.AssistantMessage); ok {
		return m.UsageMetadata
	}
	if c, ok := response.(*llmschema.AssistantMessageChunk); ok {
		return c.UsageMetadata
	}
	// 尝试通过接口提取
	type usageHolder interface {
		GetUsageMetadata() *llmschema.UsageMetadata
	}
	if u, ok := response.(usageHolder); ok {
		return u.GetUsageMetadata()
	}
	return nil
}

// extractFinishReason 从响应中提取 finish_reason。
// Python: finish_reason = getattr(response, "finish_reason", None)
func extractFinishReason(response any) string {
	if response == nil {
		return ""
	}
	type finishReasonHolder interface{ GetFinishReason() string }
	if fr, ok := response.(finishReasonHolder); ok {
		return fr.GetFinishReason()
	}
	// 对 map 类型
	if m, ok := response.(map[string]any); ok {
		if fr, ok := m["finish_reason"]; ok {
			return fmt.Sprintf("%v", fr)
		}
	}
	return ""
}

// extractReasoningContent 从响应中提取 reasoning_content。
// Python: reasoning_text = str(getattr(response, "reasoning_content", "") or "")
func extractReasoningContent(response any) string {
	if response == nil {
		return ""
	}
	type reasoningHolder interface{ GetReasoningContent() string }
	if r, ok := response.(reasoningHolder); ok {
		rc := r.GetReasoningContent()
		if rc != "" {
			return rc
		}
	}
	if m, ok := response.(map[string]any); ok {
		if rc, ok := m["reasoning_content"]; ok {
			if s, ok := rc.(string); ok && s != "" {
				return s
			}
		}
	}
	return ""
}

// deriveModelName 从 extra 数据中推导模型名称。
// Python: _derive_model_name(kwargs)
func deriveModelName(extra map[string]any) string {
	if extra == nil {
		return ""
	}
	if mc, ok := extra["model_config"]; ok {
		type modelConfigHolder interface{ GetModel() string }
		if mch, ok := mc.(modelConfigHolder); ok {
			name := mch.GetModel()
			if name != "" {
				return name
			}
		}
		if m, ok := mc.(map[string]any); ok {
			if name, ok := m["model"]; ok {
				if s, ok := name.(string); ok && s != "" {
					return s
				}
			}
		}
	}
	return ""
}

// serializeToolInputs 渲染 tool inputs 为 JSON 字符串。
// Python: _serialize_tool_inputs(inputs)
func serializeToolInputs(inputs any) string {
	if inputs == nil {
		return ""
	}
	b, err := json.Marshal(inputs)
	if err != nil {
		return fmt.Sprintf("%v", inputs)
	}
	return string(b)
}

// unpackAgentInputs 从异构的 inputs payload 中提取 (agentID, role, query)。
// Python: _unpack_agent_inputs(inputs)
func unpackAgentInputs(inputs map[string]any, fallbackAgentID string) (string, string, string) {
	if inputs == nil {
		if fallbackAgentID != "" {
			return fallbackAgentID, "", ""
		}
		return "unknown", "", ""
	}
	// Python: agent_id = str(inputs.get("agent_id") or inputs.get("session_id") or "unknown")
	agentID := ""
	if a, ok := inputs["agent_id"]; ok && a != nil {
		agentID = fmt.Sprintf("%v", a)
	}
	if agentID == "" {
		if s, ok := inputs["session_id"]; ok && s != nil {
			agentID = fmt.Sprintf("%v", s)
		}
	}
	if agentID == "" {
		agentID = fallbackAgentID
	}
	if agentID == "" {
		agentID = "unknown"
	}
	// Python: role = str(inputs.get("role", "") or "")
	role := ""
	if r, ok := inputs["role"]; ok && r != nil {
		role = fmt.Sprintf("%v", r)
	}
	// Python: query = inputs.get("user_input") or inputs.get("query") or ""
	query := ""
	if q, ok := inputs["user_input"]; ok && q != nil {
		query = fmt.Sprintf("%v", q)
	}
	if query == "" {
		if q, ok := inputs["query"]; ok && q != nil {
			query = fmt.Sprintf("%v", q)
		}
	}
	return agentID, role, query
}

// ──────────────────────────── 15.11 三方法与结构化属性链子集（⤴️22.4） ────────────────────────────

// ContextWindowMessages 返回上下文窗口 commit 所陈述的规范形态消息。
// 与模型请求的 commit 使用同一套身份与脱敏规则，因此直接从上下文引擎
// 陈述的窗口（压缩后等）能接入下一次请求的 commit 延续链：
// 出现 id 来自每条消息的 context_message_id。
// Python: callback_handler.py:399-417 context_window_messages
func (h *OtelCallbackHandler) ContextWindowMessages(messages any) []map[string]any {
	return h.trajectoryMessages(messages, messageOccurrenceIDs(messages), nil)
}

// RecordRequestInput 在推理 span 上记录一次模型请求的消息。
// 写入框架模型调用同款的两个标准输入属性（gen_ai.system_instructions /
// gen_ai.input.messages、消息来源与计数），供在框架模型客户端之外
// 观测请求的宿主（如第三方 harness）使用。
// Python: callback_handler.py:419-434 record_request_input
func (h *OtelCallbackHandler) RecordRequestInput(span trace.Span, messages any) {
	normalized := normalizeMessages(messages)
	span.SetAttributes(attribute.Int(UCRequestMessageCount, len(normalized)))
	h.recordInputMessageProvenance(span, normalized)
	h.recordStandardStructuredInput(span, normalized)
}

// RecordResponseOutput 以 gen_ai.output.messages 记录模型回复。
// Python: callback_handler.py:436-445 record_response_output（无 fallback_text 实参）
func (h *OtelCallbackHandler) RecordResponseOutput(span trace.Span, message any) {
	h.recordStructuredOutput(span, message, "")
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// normalizeMessages 消息形参归一为 map 列表。
// 偏差 D-15.11-g：trajectory.py 整形产物恒为 map[string]any，
// Python 的 getattr 分支（对象消息）在 Go 侧不可达，仅保留 map 访问。
// Python: callback_handler.py:1853-1861 _normalize_messages
func normalizeMessages(messages any) []map[string]any {
	if messages == nil {
		return nil
	}
	switch v := messages.(type) {
	case string:
		return []map[string]any{{"role": "user", "content": v}}
	case model_clients.MessagesParam:
		// MessagesParam 消息载体（model.Invoke 事件路径，2026-12-20 22.8 实施期
		// 修复）：InvokeInput/LLMInput 事件携带此 struct——无此分支则落 default
		// 包成一条空 role 消息，窗口 commit 塞进非法消息（读回 contextMessage
		// 校验 role 必填 → v2.invalid_context_commit → 窗口永不冻结，投影恒走
		// raw prompt 回退）。Python: kwargs["messages"] 可为 str/list[dict]/
		// list[BaseMessage]，handler 均可归一——Go 的 struct 载体等价归一。
		if v.IsDicts() {
			return v.Dicts()
		}
		if v.IsMessages() {
			result := make([]map[string]any, 0, len(v.Messages()))
			for _, item := range v.Messages() {
				result = append(result, llmschema.BaseMessageToMap(item))
			}
			return result
		}
		if v.IsText() {
			return []map[string]any{{"role": "user", "content": v.Text()}}
		}
		return nil
	case []map[string]any:
		return v
	case []llmschema.BaseMessage:
		// BaseMessage 列表（模型客户端直传路径）：归一为 dict 形态，
		// role/content 经 BaseMessageToMap 保留（Python 对象消息的 getattr
		// 分支等价——15.24a 集成首跑实证该分支可达）。
		result := make([]map[string]any, 0, len(v))
		for _, item := range v {
			result = append(result, llmschema.BaseMessageToMap(item))
		}
		return result
	case []any:
		result := make([]map[string]any, 0, len(v))
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				result = append(result, m)
			} else if bm, ok := item.(llmschema.BaseMessage); ok {
				result = append(result, llmschema.BaseMessageToMap(bm))
			} else {
				result = append(result, map[string]any{"value": item})
			}
		}
		return result
	default:
		return []map[string]any{{"value": messages}}
	}
}

// messageFieldOf 取 map 消息字段（缺失返 nil）。
// Python: callback_handler.py:246-250 _get_field（dict 分支）
func messageFieldOf(message map[string]any, name string) any {
	return message[name]
}

// messageRoleOf 取消息角色。
// Python: callback_handler.py:216-220 _message_role
func messageRoleOf(message map[string]any) string {
	role, _ := message["role"].(string)
	return role
}

// messageContentOf 取消息内容。
// Python: callback_handler.py:222-226 _message_content
func messageContentOf(message map[string]any) any {
	value, ok := message["content"]
	if !ok {
		return ""
	}
	return value
}

// controlledString 有界字符串兜底，不触发用户代码异常。
// Python: callback_handler.py:304-313 _controlled_string（Go 值均为内置类型，无自定义 __str__ 面）
func controlledString(value any) string {
	rendered := fmt.Sprintf("%v", value)
	runes := []rune(rendered)
	if len(runes) > 1024 {
		return string(runes[:1024])
	}
	return rendered
}

// jsonCompatible 归一模型/工具 schema 值且不泄漏用户异常。
// 偏差 D-15.11-g：Go 侧输入恒为 JSON 可表达类型（map/切片/标量），
// Python 的 pydantic/dataclass/Enum 分支不可达。
// Python: callback_handler.py:315-383 _json_compatible
func jsonCompatible(value any, depth int, seen map[uintptr]bool) any {
	if depth > 20 {
		return fmt.Sprintf("<max-depth:%T>", value)
	}
	switch v := value.(type) {
	case nil, string, bool, int, int64, float64, uint64:
		return v
	case int32, uint32, uint, uint8, int8, int16, uint16, float32:
		return v
	case map[string]any:
		key := reflect.ValueOf(v).Pointer()
		if seen[key] {
			return fmt.Sprintf("<recursive:%T>", value)
		}
		seen[key] = true
		defer delete(seen, key)
		normalized := make(map[string]any, len(v))
		for k, item := range v {
			normalized[controlledString(k)] = jsonCompatible(item, depth+1, seen)
		}
		return normalized
	case []any:
		key := reflect.ValueOf(v).Pointer()
		if seen[key] {
			return fmt.Sprintf("<recursive:%T>", value)
		}
		seen[key] = true
		defer delete(seen, key)
		result := make([]any, 0, len(v))
		for _, item := range v {
			result = append(result, jsonCompatible(item, depth+1, seen))
		}
		return result
	default:
		// 具名切片/数组/字符串键 map（如 tool_calls 的 []map[string]any）按 JSON
		// 结构递归展开，不落入字符串化：Python _json_compatible 对 list/tuple/dict
		// 恒保留结构；Go 侧仅断言 []any/map[string]any 会把 typed slice 变成
		// fmt.Sprint 文本（真实服务 TTSE 链 CountToolCalls=0 根因）。
		rv := reflect.ValueOf(value)
		switch rv.Kind() {
		case reflect.Slice, reflect.Array:
			if rv.Kind() == reflect.Slice && rv.IsNil() {
				return nil
			}
			key := rv.Pointer()
			if rv.Kind() == reflect.Slice && key != 0 {
				if seen[key] {
					return fmt.Sprintf("<recursive:%T>", value)
				}
				seen[key] = true
				defer delete(seen, key)
			}
			result := make([]any, 0, rv.Len())
			for i := 0; i < rv.Len(); i++ {
				result = append(result, jsonCompatible(rv.Index(i).Interface(), depth+1, seen))
			}
			return result
		case reflect.Map:
			if rv.Type().Key().Kind() == reflect.String {
				key := rv.Pointer()
				if key != 0 {
					if seen[key] {
						return fmt.Sprintf("<recursive:%T>", value)
					}
					seen[key] = true
					defer delete(seen, key)
				}
				normalized := make(map[string]any, rv.Len())
				iter := rv.MapRange()
				for iter.Next() {
					normalized[controlledString(iter.Key().String())] = jsonCompatible(iter.Value().Interface(), depth+1, seen)
				}
				return normalized
			}
		}
		return controlledString(value)
	}
}

// jsonValueIfUnchanged 脱敏/截断未改变原文时保留 JSON 结构。
// Python: callback_handler.py:294-302 _json_value_if_unchanged
func jsonValueIfUnchanged(raw, redacted string) any {
	if redacted != raw {
		return redacted
	}
	var parsed any
	if err := json.Unmarshal([]byte(raw), &parsed); err == nil {
		return parsed
	}
	return redacted
}

// trajectoryMessageOrigin 返回显式来源事实，不窥探消息内容。
// Python: callback_handler.py:261-292 _trajectory_message_origin
func trajectoryMessageOrigin(message map[string]any, sourceMetadata map[string]any) map[string]string {
	metadata, _ := message["metadata"].(map[string]any)
	if metadata == nil {
		metadata = map[string]any{}
	}
	origin := ""
	if v, ok := metadata[llmschema.OpenjiuwenMessageOriginMetadata].(string); ok && v != "" {
		origin = v
	} else if sourceMetadata != nil {
		if v, ok := sourceMetadata[llmschema.OpenjiuwenMessageOriginMetadata].(string); ok {
			origin = v
		}
	}
	externalUser := messageRoleOf(message) == "user" &&
		origin == llmschema.OpenjiuwenMessageOriginExternalUser
	result := map[string]string{
		"origin": llmschema.OpenjiuwenMessageOriginHarnessInternal,
	}
	if externalUser {
		result["origin"] = llmschema.OpenjiuwenMessageOriginExternalUser
	}
	sourceKind := ""
	if v, ok := metadata[llmschema.OpenjiuwenMessageSourceKindMetadata].(string); ok {
		sourceKind = v
	} else if sourceMetadata != nil {
		if v, ok := sourceMetadata[llmschema.OpenjiuwenMessageSourceKindMetadata].(string); ok {
			sourceKind = v
		}
	}
	if externalUser && strings.TrimSpace(sourceKind) != "" {
		result["source_kind"] = strings.TrimSpace(sourceKind)
	}
	return result
}

// messageOccurrenceIDs 计算每条消息的出现 id。
// Python: callback_handler.py:1628-1652 _message_occurrence_ids
func messageOccurrenceIDs(messages any) []string {
	normalized := normalizeMessages(messages)
	seen := make(map[string]int, len(normalized))
	occurrenceIDs := make([]string, 0, len(normalized))
	systemSlot := 0
	for _, message := range normalized {
		metadata, _ := message["metadata"].(map[string]any)
		explicit := ""
		if metadata != nil {
			explicit, _ = metadata["context_message_id"].(string)
		}
		if explicit == "" {
			if v, ok := message["message_id"].(string); ok && v != "" {
				explicit = v
			} else if v, ok := message["id"].(string); ok && v != "" {
				explicit = v
			}
		}
		if explicit == "" && metadata != nil {
			if v, ok := metadata["message_id"].(string); ok && v != "" {
				explicit = v
			} else if v, ok := metadata["uapclaw.message_id"].(string); ok && v != "" {
				explicit = v
			}
		}
		if explicit == "" && messageRoleOf(message) == "system" {
			explicit = fmt.Sprintf("%s%d", RequestSystemSlotPrefix, systemSlot)
			systemSlot++
		}
		if explicit != "" {
			duplicateIndex := seen[explicit]
			seen[explicit] = duplicateIndex + 1
			if duplicateIndex == 0 {
				occurrenceIDs = append(occurrenceIDs, explicit)
			} else {
				occurrenceIDs = append(occurrenceIDs, fmt.Sprintf("%s#occurrence:%d", explicit, duplicateIndex))
			}
		} else {
			occurrenceIDs = append(occurrenceIDs, hexUUID())
		}
	}
	return occurrenceIDs
}

// trajectoryValue 递归脱敏一个轨迹值（system_prompt 时用系统提示词保护）。
// Python: callback_handler.py:1654-1669 _trajectory_value
func (h *OtelCallbackHandler) trajectoryValue(value any, systemPrompt bool) any {
	normalized := jsonCompatible(value, 0, map[uintptr]bool{})
	if text, ok := normalized.(string); ok {
		if systemPrompt {
			return RedactSystemPrompt(text, h.config)
		}
		return RedactPrompt(text, h.config)
	}
	if list, ok := normalized.([]any); ok {
		result := make([]any, 0, len(list))
		for _, item := range list {
			result = append(result, h.trajectoryValue(item, systemPrompt))
		}
		return result
	}
	if m, ok := normalized.(map[string]any); ok {
		result := make(map[string]any, len(m))
		for key, item := range m {
			result[key] = h.trajectoryValue(item, systemPrompt)
		}
		return result
	}
	return normalized
}

// isPromptAttachmentHistory 判断该 system 消息是否注入的动态上下文。
// prompt-attachment 快照与增量随运行写进对话，属聊天历史而非随行指令。
// Python: callback_handler.py:1716-1729 _is_prompt_attachment_history
func isPromptAttachmentHistory(message map[string]any) bool {
	metadata, _ := message["metadata"].(map[string]any)
	if metadata == nil {
		return false
	}
	flag, _ := metadata["_openjiuwen_prompt_attachment_history"].(bool)
	return flag
}

// trajectoryMessages 把消息转为规范轨迹消息列表。
// Python: callback_handler.py:1671-1714 _trajectory_messages
func (h *OtelCallbackHandler) trajectoryMessages(messages any, occurrenceIDs []string, sourceMetadata []map[string]any) []map[string]any {
	normalized := normalizeMessages(messages)
	if len(occurrenceIDs) != len(normalized) {
		occurrenceIDs = messageOccurrenceIDs(normalized)
	}
	result := make([]map[string]any, 0, len(normalized))
	for index, message := range normalized {
		role := messageRoleOf(message)
		systemPrompt := role == "system" && !isPromptAttachmentHistory(message)
		var sourceMessageMetadata map[string]any
		if index < len(sourceMetadata) {
			sourceMessageMetadata = sourceMetadata[index]
		}
		item := map[string]any{
			"message_id": occurrenceIDs[index],
			"role":       role,
			"content":    h.trajectoryValue(messageContentOf(message), systemPrompt),
		}
		for key, value := range trajectoryMessageOrigin(message, sourceMessageMetadata) {
			item[key] = value
		}
		for _, key := range []string{"tool_calls", "tool_call_id", "name"} {
			value := messageFieldOf(message, key)
			if value == nil || value == "" {
				continue
			}
			item[key] = h.trajectoryValue(value, false)
		}
		metadataValue := messageFieldOf(message, "metadata")
		if metadataValue == nil && sourceMessageMetadata != nil {
			metadataValue = sourceMessageMetadata
		}
		if metadataValue != nil {
			item["metadata"] = h.trajectoryValue(metadataValue, false)
		}
		result = append(result, item)
	}
	return result
}

// recordStandardStructuredInput 以两个标准输入属性记录请求。
// gen_ai.system_instructions 定义为对话历史之外单独提供的指令（稳定的
// system prompt）；注入对话的 system 轮（prompt-attachment history）保留在
// gen_ai.input.messages 的 system 条目里，其边界与历史标记得以存活。
// Python: callback_handler.py:1730-1766 _record_standard_structured_input
// recordStandardStructuredInput 记录标准结构化输入属性并返回两个属性的原文
// （gen_ai.input.messages / gen_ai.system_instructions），供路由占位符回填
// 捕获首记值（Python 惰性从 span.attributes 读，Go 的 trace.Span 接口不支持
// 属性回读，改为返回值捕获——偏差登记 spec §4）。
func (h *OtelCallbackHandler) recordStandardStructuredInput(span trace.Span, messages []map[string]any) (inputMessagesJSON, systemInstructionsJSON string) {
	var systemParts []map[string]any
	var inputMessages []map[string]any
	for _, message := range messages {
		role := messageRoleOf(message)
		if role == "system" && !isPromptAttachmentHistory(message) {
			structured := h.structuredContentParts(messageContentOf(message), redactSystemPromptFn(h.config))
			systemParts = append(systemParts, structured...)
			continue
		}
		inputMessages = append(inputMessages, h.structuredMessage(message, false))
	}
	if len(systemParts) > 0 {
		systemInstructionsJSON = marshalJSONString(systemParts)
		span.SetAttributes(attribute.String(GenAISystemInstructions, systemInstructionsJSON))
	}
	if len(inputMessages) > 0 {
		inputMessagesJSON = marshalJSONString(inputMessages)
		span.SetAttributes(attribute.String(GenAIInputMessages, inputMessagesJSON))
	}
	return inputMessagesJSON, systemInstructionsJSON
}

// recordInputMessageProvenance 记录输入消息来源（prompt 附件等）。
// Python: callback_handler.py:1767-1817 _record_input_message_provenance
func (h *OtelCallbackHandler) recordInputMessageProvenance(span trace.Span, messages []map[string]any) {
	var provenanceEntries []map[string]any
	inputMessageIndex := 0
	for requestMessageIndex, message := range messages {
		if messageRoleOf(message) == "system" {
			continue
		}
		metadata, _ := message["metadata"].(map[string]any)
		var provenance map[string]any
		if metadata != nil {
			provenance, _ = metadata[llmschema.OpenjiuwenMessageProvenanceMetadata].(map[string]any)
		}
		kind, _ := provenance["kind"].(string)
		scope, _ := provenance["scope"].(string)
		if provenance != nil && kind == "prompt_attachment" && scope == "request" {
			var items []map[string]any
			if rawItems, ok := provenance["items"].([]any); ok {
				for _, rawItem := range rawItems {
					item, ok := rawItem.(map[string]any)
					if !ok {
						continue
					}
					entry := map[string]any{}
					for _, key := range []string{"id", "section", "kind", "source"} {
						value, present := item[key]
						if !present {
							continue
						}
						if s, ok := value.(string); ok {
							entry[key] = s
						} else if key == "source" && value == nil {
							entry[key] = nil
						}
					}
					if priority, ok := item["priority"].(float64); ok {
						entry["priority"] = int(priority)
					} else if priority, ok := item["priority"].(int); ok {
						entry["priority"] = priority
					}
					items = append(items, entry)
				}
			}
			provenanceEntries = append(provenanceEntries, map[string]any{
				"request_message_index": requestMessageIndex,
				"input_message_index":   inputMessageIndex,
				"kind":                  "prompt_attachment",
				"scope":                 "request",
				"items":                 items,
			})
		}
		inputMessageIndex++
	}
	if len(provenanceEntries) > 0 {
		span.SetAttributes(attribute.String(UCGenAIInputMessageProvenance, marshalJSONString(provenanceEntries)))
	}
}

// recordStructuredOutput 以标准输出属性记录回复。
// response 为裸文本时由 fallbackText 承载回复（本调用面不传）。
// Python: callback_handler.py:1818-1852 _record_structured_output
// recordStructuredOutput 写入 gen_ai.output.messages 结构化输出属性。
// Python: callback_handler.py:1818 _record_structured_output(span, response, fallback_text="")
func (h *OtelCallbackHandler) recordStructuredOutput(span trace.Span, response any, fallbackText string) {
	if response == nil {
		return
	}
	// 偏差 D-15.11-g：本调用面（trajectory.go 的 messageDicts 产物）恒为 map，
	// Python 的对象消息分支在 Go 侧不可达，非 map 视为无内容返回
	message, ok := response.(map[string]any)
	if !ok {
		return
	}
	structured := h.structuredMessage(message, true)
	hasText := false
	parts, _ := structured["parts"].([]map[string]any)
	for _, part := range parts {
		if content, _ := part["content"].(string); content != "" {
			hasText = true
			break
		}
	}
	// Python: fallback_text —— 响应无结构化内容时以裸文本兜底成 assistant 消息
	if !hasText {
		if fallbackText == "" {
			return
		}
		structured = map[string]any{
			"role":  "assistant",
			"parts": []map[string]any{{"type": "text", "content": fallbackText}},
		}
	}
	span.SetAttributes(attribute.String(GenAIOutputMessages, marshalJSONString([]map[string]any{structured})))
}

// structuredMessage 把一条消息归一为 (role, parts) 结构。
// Python: callback_handler.py:1862-1933 _structured_message
func (h *OtelCallbackHandler) structuredMessage(message map[string]any, isOutput bool) map[string]any {
	role := messageRoleOf(message)
	if role == "" {
		if isOutput {
			role = "assistant"
		} else {
			role = "user"
		}
	}
	var redact func(string) string
	if isOutput {
		redact = redactCompletionFn(h.config)
	} else {
		redact = redactPromptFn(h.config)
	}
	var parts []map[string]any

	// 推理内容
	if reasoning := messageFieldOf(message, "reasoning_content"); reasoning != nil && reasoning != "" {
		parts = append(parts, map[string]any{
			"type":    "reasoning",
			"content": redact(coerceMessageContent(reasoning)),
		})
	}

	content := messageContentOf(message)
	rawContent := coerceMessageContent(content)
	if rawContent != "" {
		if role == "tool" {
			redactedContent := redact(rawContent)
			responseValue := jsonValueIfUnchanged(rawContent, redactedContent)
			part := map[string]any{
				"type":     "tool_call_response",
				"response": responseValue,
			}
			if toolCallID, _ := messageFieldOf(message, "tool_call_id").(string); toolCallID != "" {
				part["id"] = toolCallID
			}
			if name, _ := messageFieldOf(message, "name").(string); name != "" {
				part["name"] = name
			}
			parts = append(parts, part)
		} else {
			parts = append(parts, h.structuredContentParts(content, redact)...)
		}
	}

	// 工具调用（OpenAI 形状把 name/arguments 嵌在 function 下；原生的直接携带）
	// tool_calls 载体两种形态并存：BaseMessageToMap 产 []map[string]any
	//（schema/message.go:327），provider 归一路径产 []any——只断言 []any 会
	// 静默丢掉 assistant 工具调用（2026-12-20 技能演化触发链断裂根因，
	// 22.8 订阅化后经轨迹回放暴露）。
	var calls []map[string]any
	switch rawCalls := messageFieldOf(message, "tool_calls").(type) {
	case []any:
		calls = make([]map[string]any, 0, len(rawCalls))
		for _, rawCall := range rawCalls {
			call, ok := rawCall.(map[string]any)
			if !ok {
				call = map[string]any{}
			}
			calls = append(calls, call)
		}
	case []map[string]any:
		calls = rawCalls
	}
	for _, call := range calls {
		function, _ := call["function"].(map[string]any)
		var arguments any
		if call["arguments"] != nil {
			arguments = call["arguments"]
		} else if function != nil {
			arguments = function["arguments"]
		}
		rawArguments := coerceMessageContent(arguments)
		redactedArguments := redact(rawArguments)
		part := map[string]any{
			"type":      "tool_call",
			"arguments": jsonValueIfUnchanged(rawArguments, redactedArguments),
		}
		if toolID, _ := call["id"].(string); toolID != "" {
			part["id"] = toolID
		}
		toolName := ""
		if name, _ := call["name"].(string); name != "" {
			toolName = name
		} else if function != nil {
			toolName, _ = function["name"].(string)
		}
		if toolName != "" {
			part["name"] = toolName
		}
		parts = append(parts, part)
	}

	structured := map[string]any{"role": role, "parts": parts}
	// prompt-attachment history 的 system 输出消息标注 openjiuwen 事实
	if !isOutput && role == "system" {
		if metadata, ok := message["metadata"].(map[string]any); ok {
			if flag, _ := metadata["_openjiuwen_prompt_attachment_history"].(bool); flag {
				switch historyMode := metadata["mode"].(type) {
				case string:
					if historyMode == "snapshot" || historyMode == "delta" {
						structured["uapclaw"] = map[string]any{
							"kind": "prompt_attachment_history",
							"mode": historyMode,
						}
					}
				}
			}
		}
	}
	if name, _ := messageFieldOf(message, "name").(string); name != "" {
		structured["name"] = name
	}
	return structured
}

// structuredContentParts 归一有序的字符串/provider 内容且不丢载荷。
// 文本形状部件暴露可读 content；其余 dict 序列化为脱敏 JSON content，
// 图像/文档特定字段即便 UI 不认识该类型也存活在原始属性里。
// Python: callback_handler.py:1934-2007 _structured_content_parts
func (h *OtelCallbackHandler) structuredContentParts(content any, redact func(string) string) []map[string]any {
	if content == nil {
		return nil
	}
	var items []any
	switch v := content.(type) {
	case []any:
		items = v
	default:
		items = []any{content}
	}
	parts := make([]map[string]any, 0, len(items))
	for _, rawItem := range items {
		if text, ok := rawItem.(string); ok {
			parts = append(parts, map[string]any{"type": "text", "content": redact(text)})
			continue
		}
		item, ok := rawItem.(map[string]any)
		if !ok {
			parts = append(parts, map[string]any{"type": "unknown", "content": redact(coerceMessageContent(rawItem))})
			continue
		}
		partType := "unknown"
		if t, ok := item["type"].(string); ok && t != "" {
			partType = t
		}
		textValue := item["text"]
		if textValue == nil {
			textValue = item["content"]
		}
		isTextShape := false
		for _, shape := range []string{"text", "input_text", "output_text"} {
			if partType == shape {
				isTextShape = true
				break
			}
		}
		if isTextShape {
			if text, ok := textValue.(string); ok {
				part := map[string]any{"type": partType, "content": redact(text)}
				extras := map[string]any{}
				for key, value := range item {
					if key == "type" || key == "text" || key == "content" {
						continue
					}
					extras[key] = value
				}
				if len(extras) > 0 {
					rawExtras := marshalJSONString(extras)
					part["metadata"] = jsonValueIfUnchanged(rawExtras, redact(rawExtras))
				}
				parts = append(parts, part)
				continue
			}
		}
		payload := map[string]any{}
		for key, value := range item {
			if key == "type" {
				continue
			}
			payload[key] = value
		}
		part := map[string]any{"type": partType, "content": redact(marshalJSONString(payload))}
		// 保留 profile 识别的标量身份字段（独立脱敏，防旁路上面的 JSON content 保护）
		for _, key := range []string{"id", "name", "modality", "file_id", "uri"} {
			if value, ok := item[key].(string); ok && value != "" {
				part[key] = redact(value)
			}
		}
		parts = append(parts, part)
	}
	return parts
}

// redactPromptFn / redactCompletionFn / redactSystemPromptFn 供结构化链使用的脱敏闭包。
// Python 侧无对应实现：Python 直接传函数对象，Go 以闭包等价
func redactPromptFn(config *ObservabilityConfig) func(string) string {
	return func(text string) string { return RedactPrompt(text, config) }
}

func redactCompletionFn(config *ObservabilityConfig) func(string) string {
	return func(text string) string { return RedactCompletion(text, config) }
}

func redactSystemPromptFn(config *ObservabilityConfig) func(string) string {
	return func(text string) string { return RedactSystemPrompt(text, config) }
}

// marshalJSONString JSON 序列化，字节级对齐 Python json.dumps(value,
// ensure_ascii=False) 默认分隔符（", "/": "）。属性值是下游 prompt-diff/
// 哈希的输入（Langfuse projection、路由占位符回填），必须与 Python 字节
// 相等——紧凑形会让同内容属性哈希不一致（23.5 前科）。
func marshalJSONString(value any) string {
	data, err := utils.MarshalNoEscapeSpaced(value)
	if err != nil {
		return fmt.Sprintf("%v", value)
	}
	return string(data)
}

// recordUsageAttrs 记录 provider 用量属性（usage tokens / 缓存计数）。
// Python: _record_usage_attrs（callback_handler.py:1353-1396）。
// skip_existing 语义（Python 按已写属性跳过）无法在 Go 的 trace.Span 接口上
// 实现（不支持属性回读），Go 恒为覆盖写——重复记录的是同一事实，等价偏差
// 登记 spec §4。
func (h *OtelCallbackHandler) recordUsageAttrs(state *LlmSpanState, usage *llmschema.UsageMetadata) {
	if usage == nil {
		return
	}
	// Python: input/output/reasoning 三元组（cache 与 reasoning 是总量内的
	// 细分，不做厂商 carve-out）
	state.Span.SetAttributes(
		attribute.Int(GenAIUsageInputTokens, usage.InputTokens),
		attribute.Int(GenAIUsageOutputTokens, usage.OutputTokens),
		attribute.Int(GenAIUsageReasoningOutputTokens, intOrZero(usage.ReasoningTokens)),
	)
	// Python: cache_read_tokens = max(int(raw), 0)（nil=未上报不发射）
	if usage.CacheReadTokens != nil {
		v := *usage.CacheReadTokens
		if v < 0 {
			v = 0
		}
		state.Span.SetAttributes(attribute.Int(GenAIUsageCacheReadInputTokens, v))
	}
	// Python: cache_write_tokens = max(int(raw), 0)（nil=未上报不发射）
	if usage.CacheWriteTokens != nil {
		v := *usage.CacheWriteTokens
		if v < 0 {
			v = 0
		}
		state.Span.SetAttributes(attribute.Int(GenAIUsageCacheWriteInputTokens, v))
	} else if usage.CacheCreationTokens != nil {
		// 独立提取形态（schema/message.py:38 cache_creation_input_tokens）
		v := *usage.CacheCreationTokens
		if v < 0 {
			v = 0
		}
		state.Span.SetAttributes(attribute.Int(GenAIUsageCacheWriteInputTokens, v))
	}
	// Python: 费用三键（值为 0 不发射）
	if usage.InputCost != 0 {
		state.Span.SetAttributes(attribute.Float64(UCGenAIUsageInputCost, usage.InputCost))
	}
	if usage.OutputCost != 0 {
		state.Span.SetAttributes(attribute.Float64(UCGenAIUsageOutputCost, usage.OutputCost))
	}
	if usage.TotalCost != 0 {
		state.Span.SetAttributes(attribute.Float64(UCGenAIUsageTotalCost, usage.TotalCost))
	}
	// Python: TPOT —— 在携带 token 的 chunk 窗口上测量（纯 framing 首 chunk
	// 不折叠进解码时间）；输出 token >1 且窗口有效才发射。
	hasTokenWindow := state.FirstTokenNs != 0 && state.LastTokenNs != 0 && state.LastTokenNs >= state.FirstTokenNs
	if usage.OutputTokens > 1 && hasTokenWindow {
		tpotMs := float64(state.LastTokenNs-state.FirstTokenNs) / float64(usage.OutputTokens-1) / 1_000_000.0
		state.Span.SetAttributes(attribute.Float64(UCGenAIResponseTpotMs, tpotMs))
	}
	// Python: model_name → GEN_AI_RESPONSE_MODEL
	if usage.ModelName != "" {
		state.Span.SetAttributes(attribute.String(GenAIResponseModel, usage.ModelName))
	}
}

// intOrZero 解引用指针整数（nil=0）。
// Python: int(getattr(usage, "reasoning_tokens", 0) or 0)
func intOrZero(v *int) int {
	if v == nil {
		return 0
	}
	return *v
}

// providerMetadataAllowlist 允许进 provider_metadata 属性的白名单键。
// Python: callback_handler.py:191-198 _PROVIDER_METADATA_ALLOWLIST
var providerMetadataAllowlist = map[string]struct{}{
	"system_fingerprint": {},
	"service_tier":       {},
	"status":             {},
	"stop_reason":        {},
	"stop_sequence":      {},
	"incomplete_details": {},
}

// recordResponseDetails 写入响应明细属性（id/model/token ids/logprobs/解析器
// 结果/厂商元数据/厂商原始内容）。
// Python: callback_handler.py:2008-2052 _record_response_details
func (h *OtelCallbackHandler) recordResponseDetails(state *LlmSpanState, response any) {
	if response == nil {
		return
	}
	if responseID := fieldOf(response, "response_id"); responseID != nil {
		if s := trimmedString(responseID); s != "" {
			state.Span.SetAttributes(attribute.String(GenAIResponseID, s))
		}
	}
	if responseModel := fieldOf(response, "response_model"); responseModel != nil {
		if s := trimmedString(responseModel); s != "" {
			state.Span.SetAttributes(attribute.String(GenAIResponseModel, s))
		}
	}
	// Python: 四字段 JSON 序列化 + 脱敏（未改变则保留原文 JSON）
	for _, item := range []struct {
		name   string
		attr   string
		redact func(string) string
	}{
		{"prompt_token_ids", UCGenAIResponsePromptTokenIds, redactPromptFn(h.config)},
		{"completion_token_ids", UCGenAIResponseCompletionTokenIds, redactCompletionFn(h.config)},
		{"logprobs", UCGenAIResponseLogprobs, redactCompletionFn(h.config)},
		{"parser_content", UCGenAIResponseParserResult, redactCompletionFn(h.config)},
	} {
		value := fieldOf(response, item.name)
		if value == nil {
			continue
		}
		raw := marshalJSONString(value)
		protected := item.redact(raw)
		if protected != raw {
			raw = marshalJSONString(protected)
		}
		state.Span.SetAttributes(attribute.String(item.attr, raw))
	}
	// Python: provider_metadata 白名单过滤（dict 才处理）
	if metadata, ok := fieldOf(response, "provider_metadata").(map[string]any); ok {
		safeMetadata := map[string]any{}
		for key := range providerMetadataAllowlist {
			if v, present := metadata[key]; present {
				safeMetadata[key] = v
			}
		}
		if len(safeMetadata) > 0 {
			state.Span.SetAttributes(attribute.String(UCGenAIResponseProviderMetadata, marshalJSONString(safeMetadata)))
		}
	}
	// Python: provider_content → 脱敏后的扁平内容
	if providerContent := fieldOf(response, "provider_content"); providerContent != nil {
		raw := coerceMessageContent(providerContent)
		state.Span.SetAttributes(attribute.String(UCGenAIResponseProviderContent, RedactCompletion(raw, h.config)))
	}
}

// fieldOf 按 json tag / 字段名读取响应字段。
// Python: _get_field(value, name)
func fieldOf(value any, name string) any {
	if value == nil {
		return nil
	}
	if m, ok := value.(map[string]any); ok {
		return m[name]
	}
	rv := reflect.ValueOf(value)
	if rv.Kind() == reflect.Pointer {
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return nil
	}
	// 先按 json tag 匹配，再按字段名匹配
	t := rv.Type()
	for i := 0; i < t.NumField(); i++ {
		tag := t.Field(i).Tag.Get("json")
		if tag != "" && strings.Split(tag, ",")[0] == name {
			return rv.Field(i).Interface()
		}
	}
	for i := 0; i < t.NumField(); i++ {
		if strings.EqualFold(t.Field(i).Name, name) {
			return rv.Field(i).Interface()
		}
	}
	return nil
}

// cloneMessageMaps 深拷贝消息 map 列表（Python dict(item) 逐条浅拷贝等价）。
func cloneMessageMaps(messages []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(messages))
	for _, m := range messages {
		copied := make(map[string]any, len(m))
		for k, v := range m {
			copied[k] = v
		}
		out = append(out, copied)
	}
	return out
}

// trimmedString 取 map 值的去除空白字符串形态（Python str(v or "").strip()）。
func trimmedString(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

// finalizeLlmSpanOutput 输出收尾共享路径。
// Python: callback_handler.py:1230-1340 _finalize_llm_span_output —— 由
// _close_llm_span（非流式）与 on_llm_output（流式终态）共用：结构化输出、
// 响应详情、总时延，随后主 llm span 恒被关闭（即使写属性出错也不成孤儿）；
// reasoning 子 span 在主 span 安全关闭后尽力创建。
func (h *OtelCallbackHandler) finalizeLlmSpanOutput(ctx context.Context, state *LlmSpanState, completionText, reasoningText string, response any, usage *llmschema.UsageMetadata) {
	// Python: self._record_structured_output(state.span, response, fallback_text=completion_text)
	// gen_ai.output.messages 是轨迹 completion 的数据源；消息对象经
	// BaseMessageToMap 归一后交由结构化输出记录。
	structuredResponse := response
	if bm, ok := response.(llmschema.BaseMessage); ok {
		structuredResponse = llmschema.BaseMessageToMap(bm)
	}
	h.recordStructuredOutput(state.Span, structuredResponse, completionText)
	// Python: self._record_response_details(state, response)
	h.recordResponseDetails(state, response)
	// Python: total_latency_ms = (time.monotonic_ns() - state.start_ns) / 1_000_000.0
	state.Span.SetAttributes(attribute.Float64(UCGenAIResponseTotalLatencyMs,
		float64(time.Now().UnixNano()-state.StartNs)/1_000_000.0))
	// Python finally: 主 llm.call span 恒被关闭——语义身份重戳 + OK + End
	//（即使上面写属性出错，span 也不得成孤儿）。
	stampLLMSemanticIdentity(state.Span, state.CallID, state.IsStreaming)
	state.Span.SetStatus(codes.Ok, "")
	state.Span.End()
	// Python: reasoning 子 span（尽力而为；在主 span 安全关闭后创建，此处的
	// 失败绝不会孤儿化主 span）。
	if reasoningText != "" {
		h.createReasoningSubSpan(ctx, state, reasoningText, usage)
	}
}

// createReasoningSubSpan 创建 reasoning 子 span（手动生命周期）。
// Python: callback_handler.py:1288-1338（_finalize_llm_span_output reasoning 段）
func (h *OtelCallbackHandler) createReasoningSubSpan(ctx context.Context, state *LlmSpanState, reasoningText string, usage *llmschema.UsageMetadata) {
	defer func() {
		if r := recover(); r != nil {
			logger.Warn(logComponent).Any("error", r).Msg("otel: _finalize_llm_span_output reasoning span failed")
		}
	}()
	// Python: start_time 优先 reasoning 首帧墙钟；无分帧时锚在 llm.call 起点
	//（默认起点会落在调用尾部，折叠成长度为 0 的 span）。
	// Go 的 trace.Span 无 start_time 查询面，无分帧时用当下时间兜底
	//（偏差 spec §4：零长度 reasoning span 风险，仅非流式路径且极短）。
	_ = state.ReasoningFirstNs
	_ = state.ReasoningLastNs
	_ = state.ReasoningStartWallNs
	reasoningCtx := trace.ContextWithSpan(ctx, state.Span)
	_, reasoningSpan := h.tracer().Start(reasoningCtx, "llm.reasoning", trace.WithSpanKind(trace.SpanKindInternal))
	// Python: GEN_AI_OUTPUT_MESSAGES = [{"role":"reasoning","parts":[text]}]（脱敏）
	reasoningSpan.SetAttributes(attribute.String(GenAIOutputMessages, marshalJSONString([]map[string]any{{
		"role":  "reasoning",
		"parts": []map[string]any{{"type": "text", "content": RedactCompletion(reasoningText, h.config)}},
	}})))
	reasoningSpan.SetAttributes(attribute.String(GenAIOperationName, "chat"))
	reasoningSpan.SetAttributes(attribute.String(UCTrajectorySchemaVersion, TrajectorySpanSchemaVersion))
	reasoningSpan.SetAttributes(attribute.String(UCTrajectoryRecordKind, "reasoning"))
	// Python: self._copy_correlation_attributes(state.span, reasoning_span)
	copyCorrelationAttributes(state.Span, reasoningSpan)
	// Python: reasoning_tokens 从 usage 直读（绝不计算），镜像到 reasoning span
	if usage != nil && usage.ReasoningTokens != nil && *usage.ReasoningTokens != 0 {
		reasoningSpan.SetAttributes(attribute.Int(GenAIUsageReasoningOutputTokens, *usage.ReasoningTokens))
	}
	// Python: self._stamp_parent_member_name(reasoning_span)
	h.stampParentMemberName(reasoningSpan, state.spanState)
	reasoningSpan.SetStatus(codes.Ok, "")
	// Python: 有分帧 → OJ_GEN_AI_REASONING_DURATION_MS + end(start+dur)；
	// 无分帧 → OJ_GEN_AI_REASONING_TIMING = unmeasured（零本身也是测量值）
	hasTiming := state.ReasoningFirstNs != 0 && state.ReasoningLastNs != 0 && state.ReasoningLastNs >= state.ReasoningFirstNs
	if hasTiming {
		durNs := state.ReasoningLastNs - state.ReasoningFirstNs
		reasoningSpan.SetAttributes(attribute.Float64(UCGenAIReasoningDurationMs, float64(durNs)/1_000_000.0))
	}
	reasoningSpan.SetAttributes(attribute.String(UCGenAIReasoningTiming, GenAIReasoningTimingUnmeasured))
	reasoningSpan.End()
}

// serializeToolCalls 工具调用列表序列化为 JSON 属性串。
// Python: callback_handler.py:228-244 _serialize_tool_calls
func serializeToolCalls(toolCalls any) string {
	if toolCalls == nil {
		return ""
	}
	rv := reflect.ValueOf(toolCalls)
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		if rv.Len() == 0 {
			return ""
		}
	case reflect.Pointer, reflect.Struct:
		if rv.IsZero() {
			return ""
		}
	}
	return marshalJSONString(toolCalls)
}

// copyCorrelationAttributes 把已解析的关联属性从源 trajectory span 复制到目标 span。
// Python: callback_handler.py:2237-2263 _copy_correlation_attributes（19 键全量，
// 从 source.attributes 读取；Go 以 ReadOnlySpan 等价读面，原 correlation 载体偏差已还原）
func copyCorrelationAttributes(source trace.Span, target trace.Span) {
	parentAttributes := spanAttributesOf(source)
	if parentAttributes == nil {
		return
	}
	for _, key := range correlationCopyKeys {
		if value, ok := parentAttributes[key]; ok {
			target.SetAttributes(attribute.KeyValue{Key: attribute.Key(key), Value: value})
		}
	}
}

// correlationCopyKeys Python _copy_correlation_attributes 的键序（callback_handler.py:2239-2258）
var correlationCopyKeys = []string{
	GenAIConversationID,
	GenAIAgentDescription,
	GenAIAgentID,
	GenAIAgentName,
	GenAIAgentVersion,
	UCInferenceID,
	UCRequestID,
	UCRunID,
	UCTurnID,
	UCTurnNumber,
	UCExecutionSubjectID,
	UCExecutionSubjectDisplayName,
	UCExecutionSubjectKind,
	UCExecutionSubjectParentID,
	UCExecutionSubjectRequestNumber,
	UCExecutionSubjectSessionID,
	UCStepID,
	UCStepNumber,
	UCRequestNumber,
}

// ──────────────────────────── 22.4 对齐助手 ────────────────────────────

// fallbackRequestSequences 无根 span 时按 session 兜底的请求序号表。
// Python: callback_handler.py:185-192 _FALLBACK_REQUEST_SEQUENCES
// （根 span 属性计数臂在 Go 不可实现——trace.Span 无属性槽，等价偏差：
// 恒走 per-session 兜底，登记 spec §4）。
var (
	fallbackRequestSequences   = map[string]int{}
	fallbackRequestSequencesMu sync.Mutex
	// maxFallbackRequestSequences 兜底表容量。
	// Python: _MAX_FALLBACK_REQUEST_SEQUENCES = 256
	maxFallbackRequestSequences = 256
)

// nextRequestNumber 分配本次运行内的请求序号。
// Python: callback_handler.py:2114-2140 _next_request_number
// （root span 属性计数臂在 Go 不可实现，恒走 session 兜底；偏差登记 spec §4）
func nextRequestNumber(sessionID string) int {
	key := sessionID
	if key == "" {
		key = "unknown"
	}
	fallbackRequestSequencesMu.Lock()
	defer fallbackRequestSequencesMu.Unlock()
	n := fallbackRequestSequences[key] + 1
	fallbackRequestSequences[key] = n
	// Python: LRU 逐出（move_to_end + popitem(last=False)）——Go 以删除
	// 最旧插入序等价；这里简化为超容量时整表清零后重计（序号短暂回卷，
	// 只影响展示序号连续性，偏差登记 spec §4）。
	if len(fallbackRequestSequences) > maxFallbackRequestSequences {
		fallbackRequestSequences = map[string]int{key: n}
	}
	return n
}

// deriveProviderName 归一小写的 provider 名。
// Python: callback_handler.py:2172-2184 _derive_provider_name
// （Python 从 model_client_config/model_config 嵌套对象读 client_provider；
// Go 的事件载体已解析为 ModelProvider 字符串，等价偏差登记 spec §4）
func deriveProviderName(data *cb.LLMCallEventData) string {
	if data == nil || data.ModelProvider == "" {
		return ""
	}
	return strings.ToLower(data.ModelProvider)
}

// correlationBaseKeys 根/agent span 向子 span 传播的基础关联键集合。
// Python: callback_handler.py:2197-2210 _propagate_session_context 基础段
var correlationBaseKeys = []string{
	GenAIConversationID,
	UCRequestID,
	UCRunID,
	UCTurnID,
	UCTurnNumber,
	UCExecutionSubjectID,
	UCExecutionSubjectDisplayName,
	UCExecutionSubjectKind,
	UCExecutionSubjectParentID,
	UCExecutionSubjectSessionID,
	UCStepID,
	UCStepNumber,
}

// correlationAdditiveKeys 追加段（include_additive=True 时）。
// Python: callback_handler.py:2211-2218
var correlationAdditiveKeys = []string{
	GenAIAgentDescription,
	GenAIAgentID,
	GenAIAgentName,
	GenAIAgentVersion,
}

// propagateSessionContext 把根/agent 关联属性传播到子 span。
// Python: callback_handler.py:2186-2235 _propagate_session_context
// （源 span 属性读取改为 correlation 载体快照，偏差登记 spec §4）
func (h *OtelCallbackHandler) propagateSessionContext(span trace.Span, spanState *OtelSpanState, includeAdditive bool) {
	defer func() {
		if r := recover(); r != nil {
			logger.Warn(logComponent).Any("error", r).Msg("callback_handler: failed to propagate session context")
		}
	}()
	keys := append([]string{}, correlationBaseKeys...)
	if includeAdditive {
		keys = append(keys, correlationAdditiveKeys...)
	}
	for key, value := range spanState.CorrelationKeys(keys) {
		span.SetAttributes(attribute.KeyValue{Key: attribute.Key(key), Value: value})
	}
	// Python: 根/agent 会话是轨迹属主——嵌套 subagent 的隔离会话只进
	// OJ_EXECUTION_SUBJECT_SESSION_ID，不得把子记录挪进别的轨迹分区。
	ownerSessionID, ownerOK := spanState.CorrelationValue(GenAIConversationID)
	sid := ""
	if ownerOK {
		sid = ownerSessionID.AsString()
	}
	if sid == "" {
		sid = GetCurrentSessionID()
	}
	if sid != "" {
		span.SetAttributes(attribute.String(GenAIConversationID, sid))
	}
}

// stampParentMemberName 从当前 agent span 戳记成员名，保证子 span 可归属。
// Python: callback_handler.py:2265-2291 _stamp_parent_member_name
// （源属性读取改为 correlation 载体，偏差登记 spec §4）
func (h *OtelCallbackHandler) stampParentMemberName(span trace.Span, spanState *OtelSpanState) {
	defer func() {
		if r := recover(); r != nil {
			logger.Warn(logComponent).Any("error", r).Msg("callback_handler: failed to stamp member name")
		}
	}()
	// Python: 迭代/invoke 期正常有 agent span；迭代前的 LLM 调用（初始化期
	// 图片探测等）合法地没有 agent span，直接跳过。
	if spanState.PeekCurrentAgentSpan() == nil {
		return
	}
	if raw, ok := spanState.CorrelationValue(ATMemberName); ok {
		span.SetAttributes(attribute.String(ATMemberName, raw.AsString()))
	}
}

// stampLLMSemanticIdentity 有界属性 FIFO 逐出后仍保住推理身份。
// Python: callback_handler.py:1341-1351 _stamp_llm_semantic_identity
func stampLLMSemanticIdentity(span trace.Span, callID string, isStreaming bool) {
	if callID != "" {
		span.SetAttributes(attribute.String(UCRequestID, callID))
	}
	span.SetAttributes(attribute.String(UCInferenceID, fmt.Sprintf("%016x", span.SpanContext().SpanID())))
	span.SetAttributes(attribute.String(GenAIOperationName, "chat"))
	span.SetAttributes(attribute.String(UCTrajectorySchemaVersion, TrajectorySpanSchemaVersion))
	span.SetAttributes(attribute.String(UCTrajectoryRecordKind, TrajectoryRecordKindInference))
	span.SetAttributes(attribute.Bool(GenAIRequestStream, isStreaming))
}
