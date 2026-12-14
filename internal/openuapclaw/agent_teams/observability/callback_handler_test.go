package observability

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	cb "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
)

// newTestHandler 创建带 mock tracer 的测试 handler
func newTestHandler() (*OtelCallbackHandler, *sdktrace.TracerProvider, *tracetest.SpanRecorder) {
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	tracer := tp.Tracer(tracerName)
	cfg := &ObservabilityConfig{AttributeValueMaxLength: 1000}
	handler := NewOtelCallbackHandler(cfg, tracer)
	return handler, tp, recorder
}

func TestOtelCallbackHandler_OnLLMInvokeInput_生成span(t *testing.T) {
	handler, tp, recorder := newTestHandler()
	defer tp.Shutdown(context.Background())

	spanState := InitSpanState()
	ctx := WithSpanState(context.Background(), spanState)

	temp := 0.7
	topP := 0.9
	maxTokens := 4096
	data := &cb.LLMCallEventData{
		Event:         cb.LLMInvokeInput,
		ModelName:     "qwen-max",
		ModelProvider: "dashscope",
		Temperature:   &temp,
		TopP:          &topP,
		MaxTokens:     &maxTokens,
		IsStream:      false,
	}

	handler.OnLLMInvokeInput(ctx, data)

	// 栈中应有 1 个 LLM span
	state := spanState.PopLlmSpanState(true)
	require.NotNil(t, state)

	// 结束 span 以让 recorder 捕获
	state.Span.End()

	spans := recorder.Ended()
	require.Len(t, spans, 1)
	s := spans[0]
	// Python: name=f"chat {model_name}"（callback_handler.py:1084）
	assert.Equal(t, "chat qwen-max", s.Name())
}

func TestOtelCallbackHandler_OnLLMInvokeOutput_关闭span(t *testing.T) {
	handler, tp, recorder := newTestHandler()
	defer tp.Shutdown(context.Background())

	spanState := InitSpanState()
	ctx := WithSpanState(context.Background(), spanState)

	// 先打开 LLM span
	temp := 0.7
	inputData := &cb.LLMCallEventData{
		Event:       cb.LLMInvokeInput,
		ModelName:   "qwen-max",
		Temperature: &temp,
	}
	handler.OnLLMInvokeInput(ctx, inputData)

	// 再关闭
	outputData := &cb.LLMCallEventData{
		Event:     cb.LLMInvokeOutput,
		ModelName: "qwen-max",
	}
	handler.OnLLMInvokeOutput(ctx, outputData)

	// 栈应为空
	assert.Nil(t, spanState.PopLlmSpanState(false))

	// 应有已结束的 span
	spans := recorder.Ended()
	require.Len(t, spans, 1)
}

func TestOtelCallbackHandler_OnLLMCallError_标记错误(t *testing.T) {
	handler, tp, recorder := newTestHandler()
	defer tp.Shutdown(context.Background())

	spanState := InitSpanState()
	ctx := WithSpanState(context.Background(), spanState)

	// 先打开 LLM span
	inputData := &cb.LLMCallEventData{
		Event:     cb.LLMInvokeInput,
		ModelName: "qwen-max",
	}
	handler.OnLLMInvokeInput(ctx, inputData)

	// 调用错误回调
	errData := &cb.LLMCallEventData{
		Event: cb.LLMCallError,
		Error: assert.AnError,
	}
	handler.OnLLMCallError(ctx, errData)

	// 栈应为空
	assert.Nil(t, spanState.PopLlmSpanState(false))

	// 应有已结束的 span
	spans := recorder.Ended()
	require.Len(t, spans, 1)
}

func TestOtelCallbackHandler_SpanStateNil时返回nil(t *testing.T) {
	handler, _, _ := newTestHandler()
	ctx := context.Background() // 无 SpanState

	// 所有回调应返回 nil 而不 panic
	assert.Nil(t, handler.OnLLMInvokeInput(ctx, &cb.LLMCallEventData{}))
	assert.Nil(t, handler.OnLLMInvokeOutput(ctx, &cb.LLMCallEventData{}))
	assert.Nil(t, handler.OnLLMCallError(ctx, &cb.LLMCallEventData{}))
	assert.Nil(t, handler.OnToolCallStarted(ctx, &cb.ToolCallEventData{}))
	assert.Nil(t, handler.OnToolCallFinished(ctx, &cb.ToolCallEventData{}))
	assert.Nil(t, handler.OnToolCallError(ctx, &cb.ToolCallEventData{}))
	assert.Nil(t, handler.OnAgentInvokeInput(ctx, &cb.GlobalAgentEventData{}))
	assert.Nil(t, handler.OnAgentInvokeOutput(ctx, &cb.GlobalAgentEventData{}))
}

func TestOtelCallbackHandler_OnToolCallStarted_生成span(t *testing.T) {
	handler, tp, recorder := newTestHandler()
	defer tp.Shutdown(context.Background())

	spanState := InitSpanState()
	ctx := WithSpanState(context.Background(), spanState)

	data := &cb.ToolCallEventData{
		Event:    cb.ToolCallStarted,
		ToolName: "bash",
		ToolID:   "tool-123",
		Inputs:   map[string]any{"command": "ls"},
	}
	handler.OnToolCallStarted(ctx, data)

	// 从 map 中取出并关闭 span 以让 recorder 捕获
	span := spanState.PopToolSpan("bash")
	require.NotNil(t, span)
	span.End()

	spans := recorder.Ended()
	require.Len(t, spans, 1)
	// Python: name=f"execute_tool {tool_name}"（callback_handler.py:873）
	assert.Equal(t, "execute_tool bash", spans[0].Name())
}

func TestOtelCallbackHandler_OnAgentInvokeInput_生成span(t *testing.T) {
	handler, tp, recorder := newTestHandler()
	defer tp.Shutdown(context.Background())

	spanState := InitSpanState()
	ctx := WithSpanState(context.Background(), spanState)

	data := &cb.GlobalAgentEventData{
		Event:     cb.GlobalAgentInvokeInput,
		AgentID:   "leader",
		AgentName: "leader-agent",
		Inputs:    map[string]any{"user_input": "hello"},
	}
	handler.OnAgentInvokeInput(ctx, data)

	span := spanState.PopAgentSpan("leader")
	require.NotNil(t, span)
	span.End()

	spans := recorder.Ended()
	require.Len(t, spans, 1)
	assert.Contains(t, spans[0].Name(), "agent.leader")
}

func TestCoerceMessageContent(t *testing.T) {
	assert.Equal(t, "", coerceMessageContent(nil))
	assert.Equal(t, "hello", coerceMessageContent("hello"))
	assert.Equal(t, `[1,2,3]`, coerceMessageContent([]int{1, 2, 3}))
}

func TestSerializeToolInputs(t *testing.T) {
	assert.Equal(t, "", serializeToolInputs(nil))
	assert.Equal(t, `{"key":"value"}`, serializeToolInputs(map[string]string{"key": "value"}))
}

func TestUnpackAgentInputs(t *testing.T) {
	// dict 类型
	agentID, role, query := unpackAgentInputs(map[string]any{
		"agent_id":   "leader",
		"role":       "leader",
		"user_input": "hello",
	}, "")
	assert.Equal(t, "leader", agentID)
	assert.Equal(t, "leader", role)
	assert.Equal(t, "hello", query)

	// fallbackAgentID 回退标识
	agentID, _, _ = unpackAgentInputs(nil, "fallback-id")
	assert.Equal(t, "fallback-id", agentID)

	// 空 inputs
	agentID, _, _ = unpackAgentInputs(nil, "")
	assert.Equal(t, "unknown", agentID)
}

func TestDeriveModelName(t *testing.T) {
	assert.Equal(t, "", deriveModelName(nil))
	assert.Equal(t, "", deriveModelName(map[string]any{}))
	// map 类型 model_config
	assert.Equal(t, "my-model", deriveModelName(map[string]any{
		"model_config": map[string]any{"model": "my-model"},
	}))
}

func TestOtelCallbackHandler_OnLLMStreamInput_生成span(t *testing.T) {
	handler, tp, recorder := newTestHandler()
	defer tp.Shutdown(context.Background())

	spanState := InitSpanState()
	ctx := WithSpanState(context.Background(), spanState)

	data := &cb.LLMCallEventData{
		Event:         cb.LLMStreamInput,
		ModelName:     "qwen-max",
		ModelProvider: "dashscope",
	}
	handler.OnLLMStreamInput(ctx, data)

	state := spanState.PopLlmSpanState(true)
	require.NotNil(t, state)
	state.Span.End()

	spans := recorder.Ended()
	require.Len(t, spans, 1)
	// Python: name=f"chat {model_name}"（callback_handler.py:1084）
	assert.Equal(t, "chat qwen-max", spans[0].Name())
}

func TestOtelCallbackHandler_OnLLMStreamOutput_记录chunk(t *testing.T) {
	handler, tp, _ := newTestHandler()
	defer tp.Shutdown(context.Background())

	spanState := InitSpanState()
	ctx := WithSpanState(context.Background(), spanState)

	// 先打开 stream LLM span
	inputData := &cb.LLMCallEventData{
		Event:     cb.LLMStreamInput,
		ModelName: "qwen-max",
	}
	handler.OnLLMStreamInput(ctx, inputData)

	// stream chunk — 通过 Response 字段传递内容
	outputData := &cb.LLMCallEventData{
		Event: cb.LLMStreamOutput,
		Extra: map[string]any{"chunk_index": 1},
	}
	handler.OnLLMStreamOutput(ctx, outputData)

	// 栈顶应有 span 且 FirstChunkNs 已被设置；帧计数走 stream_event_sequence
	//（Python 已废除 llm.chunk span 事件，帧走 phase 标记，22.4 对齐）
	state := spanState.PopLlmSpanState(true)
	require.NotNil(t, state)
	assert.NotEqual(t, int64(0), state.FirstChunkNs)
	assert.Equal(t, 1, state.StreamEventSequence)
	assert.True(t, state.StreamOpened)
	state.Span.End()
}

func TestMessageRole(t *testing.T) {
	assert.Equal(t, "user", messageRole(map[string]any{"role": "user"}))
	assert.Equal(t, "", messageRole(map[string]any{}))
	assert.Equal(t, "", messageRole(nil))
	// 纯字符串不匹配 map[string]any 或 roleHolder 接口
	assert.Equal(t, "", messageRole("system"))
}

func TestToMessageSlice(t *testing.T) {
	msgs, ok := toMessageSlice([]any{map[string]any{"role": "user", "content": "hi"}})
	assert.True(t, ok)
	require.Len(t, msgs, 1)
	msg, _ := msgs[0].(map[string]any)
	assert.Equal(t, "user", msg["role"])

	_, ok = toMessageSlice(nil)
	assert.False(t, ok)

	_, ok = toMessageSlice("not a slice")
	assert.False(t, ok)
}

func TestExtractUsageMetadata(t *testing.T) {
	meta := map[string]any{
		"input_token_count":  100,
		"output_token_count": 50,
	}
	result := extractUsageMetadata(meta)
	if result != nil {
		assert.Equal(t, 100, result.InputTokens)
		assert.Equal(t, 50, result.OutputTokens)
	}

	// meta 为 nil
	result = extractUsageMetadata(nil)
	assert.Nil(t, result)
}

func TestExtractFinishReason(t *testing.T) {
	// 字符串不实现 finishReasonHolder 接口
	assert.Equal(t, "", extractFinishReason("stop"))
	assert.Equal(t, "", extractFinishReason(nil))
	assert.Equal(t, "length", extractFinishReason(map[string]any{"finish_reason": "length"}))
}

func TestOtelCallbackHandler_OnToolCallFinished_关闭span(t *testing.T) {
	handler, tp, recorder := newTestHandler()
	defer tp.Shutdown(context.Background())

	spanState := InitSpanState()
	ctx := WithSpanState(context.Background(), spanState)

	// 先创建 tool span
	startData := &cb.ToolCallEventData{
		Event:    cb.ToolCallStarted,
		ToolName: "bash",
		ToolID:   "tool-456",
		Inputs:   map[string]any{"command": "ls"},
	}
	handler.OnToolCallStarted(ctx, startData)

	// 关闭
	finishData := &cb.ToolCallEventData{
		Event:    cb.ToolCallFinished,
		ToolName: "bash",
		ToolID:   "tool-456",
		Result:   map[string]any{"output": "file1.txt\nfile2.txt"},
	}
	handler.OnToolCallFinished(ctx, finishData)

	// tool span 应已关闭
	assert.Nil(t, spanState.PopToolSpan("bash"))
	spans := recorder.Ended()
	require.Len(t, spans, 1)
}

func TestOtelCallbackHandler_OnToolCallError_标记错误(t *testing.T) {
	handler, tp, recorder := newTestHandler()
	defer tp.Shutdown(context.Background())

	spanState := InitSpanState()
	ctx := WithSpanState(context.Background(), spanState)

	// 先创建 tool span
	startData := &cb.ToolCallEventData{
		Event:    cb.ToolCallStarted,
		ToolName: "bash",
		ToolID:   "tool-err",
	}
	handler.OnToolCallStarted(ctx, startData)

	// 错误回调
	errData := &cb.ToolCallEventData{
		Event:    cb.ToolCallError,
		ToolName: "bash",
		ToolID:   "tool-err",
		Error:    assert.AnError,
	}
	handler.OnToolCallError(ctx, errData)

	// tool span 应已关闭
	assert.Nil(t, spanState.PopToolSpan("bash"))
	spans := recorder.Ended()
	require.Len(t, spans, 1)
}

func TestOtelCallbackHandler_OnAgentInvokeOutput_关闭span(t *testing.T) {
	handler, tp, recorder := newTestHandler()
	defer tp.Shutdown(context.Background())

	spanState := InitSpanState()
	ctx := WithSpanState(context.Background(), spanState)

	// 先创建 agent span
	inputData := &cb.GlobalAgentEventData{
		Event:     cb.GlobalAgentInvokeInput,
		AgentID:   "worker",
		AgentName: "worker-agent",
		Inputs:    map[string]any{"query": "test"},
	}
	handler.OnAgentInvokeInput(ctx, inputData)

	// 关闭
	outputData := &cb.GlobalAgentEventData{
		Event:     cb.GlobalAgentInvokeOutput,
		AgentID:   "worker",
		AgentName: "worker-agent",
		Result:    "result",
	}
	handler.OnAgentInvokeOutput(ctx, outputData)

	// agent span 应已关闭
	assert.Nil(t, spanState.PopAgentSpan("worker"))
	spans := recorder.Ended()
	require.Len(t, spans, 1)
}

func TestMessageContent(t *testing.T) {
	// map 类型
	assert.Equal(t, "hello", messageContent(map[string]any{"content": "hello"}))
	// nil 输入
	assert.Nil(t, messageContent(nil))
	// 空 map（无 content 键）
	assert.Nil(t, messageContent(map[string]any{}))
}

func TestExtractReasoningContent(t *testing.T) {
	// map 类型
	assert.Equal(t, "thinking...", extractReasoningContent(map[string]any{"reasoning_content": "thinking..."}))
	// nil 输入
	assert.Equal(t, "", extractReasoningContent(nil))
}

func TestMaybeRecordResponseAttrs(t *testing.T) {
	handler, tp, _ := newTestHandler()
	defer tp.Shutdown(context.Background())

	spanState := InitSpanState()
	ctx := WithSpanState(context.Background(), spanState)

	// 打开 LLM span
	inputData := &cb.LLMCallEventData{
		Event:     cb.LLMInvokeInput,
		ModelName: "qwen-max",
	}
	handler.OnLLMInvokeInput(ctx, inputData)

	state := spanState.PopLlmSpanState(true)
	require.NotNil(t, state)

	// 带 Response 和 Usage 的关闭
	outputData := &cb.LLMCallEventData{
		Event:     cb.LLMInvokeOutput,
		ModelName: "qwen-max",
		Extra:     map[string]any{"response": map[string]any{"content": "result"}},
	}
	handler.OnLLMInvokeOutput(ctx, outputData)
}

func TestOtelCallbackHandler_OnLLMInvokeOutput_带Usage(t *testing.T) {
	handler, tp, recorder := newTestHandler()
	defer tp.Shutdown(context.Background())

	spanState := InitSpanState()
	ctx := WithSpanState(context.Background(), spanState)

	// 先打开 LLM span
	inputData := &cb.LLMCallEventData{
		Event:     cb.LLMInvokeInput,
		ModelName: "qwen-max",
	}
	handler.OnLLMInvokeInput(ctx, inputData)

	// 带 Usage 关闭
	usage := &llmschema.UsageMetadata{
		InputTokens:  100,
		OutputTokens: 50,
		TotalTokens:  150,
	}
	outputData := &cb.LLMCallEventData{
		Event:     cb.LLMInvokeOutput,
		ModelName: "qwen-max",
		Usage:     usage,
		Extra:     map[string]any{"finish_reason": "stop"},
	}
	handler.OnLLMInvokeOutput(ctx, outputData)

	// 栈应为空
	assert.Nil(t, spanState.PopLlmSpanState(false))

	// 应有已结束的 span
	spans := recorder.Ended()
	require.Len(t, spans, 1)
}

func TestOtelCallbackHandler_OnLLMInvokeOutput_流式完整流程(t *testing.T) {
	handler, tp, recorder := newTestHandler()
	defer tp.Shutdown(context.Background())

	spanState := InitSpanState()
	ctx := WithSpanState(context.Background(), spanState)

	// 打开流式 LLM span
	inputData := &cb.LLMCallEventData{
		Event:     cb.LLMStreamInput,
		ModelName: "qwen-max",
	}
	handler.OnLLMStreamInput(ctx, inputData)

	// 多个 stream chunk
	for i := 0; i < 3; i++ {
		chunkData := &cb.LLMCallEventData{
			Event: cb.LLMStreamOutput,
			Extra: map[string]any{"chunk_index": i},
		}
		handler.OnLLMStreamOutput(ctx, chunkData)
	}

	// 带 Usage 关闭
	usage := &llmschema.UsageMetadata{
		InputTokens:  100,
		OutputTokens: 50,
		TotalTokens:  150,
	}
	outputData := &cb.LLMCallEventData{
		Event:     cb.LLMInvokeOutput,
		ModelName: "qwen-max",
		Usage:     usage,
	}
	handler.OnLLMInvokeOutput(ctx, outputData)

	assert.Nil(t, spanState.PopLlmSpanState(false))
	spans := recorder.Ended()
	require.Len(t, spans, 1)
}

// TestOnLLMInvokeInput_请求侧属性齐套 22.4：请求参数族与结构化消息属性对齐
// Python _open_llm_span（callback_handler.py:1064-1189）。
func TestOnLLMInvokeInput_请求侧属性齐套(t *testing.T) {
	handler, tp, recorder := newTestHandler()
	defer func() { _ = tp.Shutdown(context.Background()) }()

	spanState := InitSpanState()
	ctx := WithSpanState(context.Background(), spanState)
	temp := 0.7
	maxTokens := 1024
	data := &cb.LLMCallEventData{
		Event:         cb.LLMInvokeInput,
		ModelName:     "qwen-max",
		ModelProvider: "DashScope",
		Temperature:   &temp,
		MaxTokens:     &maxTokens,
		IsStream:      true,
		Messages: []any{
			map[string]any{"role": "system", "content": "稳定系统提示"},
			map[string]any{"role": "user", "content": "你好"},
		},
	}
	handler.OnLLMInvokeInput(ctx, data)

	state := spanState.PopLlmSpanState(true)
	require.NotNil(t, state)
	state.Span.End()

	spans := recorder.Ended()
	require.Len(t, spans, 1)
	attrs := map[string]attribute.Value{}
	for _, kv := range spans[0].Attributes() {
		attrs[string(kv.Key)] = kv.Value
	}
	assert.Equal(t, "chat qwen-max", spans[0].Name())
	assert.Equal(t, "chat", attrs[GenAIOperationName].AsString())
	assert.Equal(t, "dashscope", attrs[GenAIProviderName].AsString())
	assert.Equal(t, "qwen-max", attrs[GenAIRequestModel].AsString())
	assert.InDelta(t, 0.7, attrs[GenAIRequestTemperature].AsFloat64(), 1e-9)
	assert.Equal(t, int64(1024), attrs[GenAIRequestMaxTokens].AsInt64())
	assert.Equal(t, true, attrs[GenAIRequestStream].AsBool())
	assert.Equal(t, int64(2), attrs[UCRequestMessageCount].AsInt64())
	// 全局请求序号计数器跨用例共享，只断言已分配（≥1）
	assert.GreaterOrEqual(t, attrs[UCRequestNumber].AsInt64(), int64(1))
	// Python 语义：request_purpose 仅在合法闭集（assistant/compaction）时发射；
	// 未提供时不发射属性。
	_, hasPurpose := attrs[UCRequestPurpose]
	assert.False(t, hasPurpose, "未提供 request_purpose 时不得发射")
	assert.NotEmpty(t, attrs[GenAIInputMessages].AsString())
	assert.NotEmpty(t, attrs[GenAISystemInstructions].AsString())
	assert.NotEmpty(t, attrs[UCInferenceID].AsString())
	assert.Equal(t, TrajectorySpanSchemaVersion, attrs[UCTrajectorySchemaVersion].AsString())
	assert.Equal(t, "inference", attrs[UCTrajectoryRecordKind].AsString())
}

// TestOnLLMInvokeInput_unknown模型不发RequestModel unknown 模型名不得发射
// GEN_AI_REQUEST_MODEL（Python callback_handler.py:1113 model_name.lower() != "unknown" 守卫）。
func TestOnLLMInvokeInput_unknown模型不发RequestModel(t *testing.T) {
	handler, tp, recorder := newTestHandler()
	defer func() { _ = tp.Shutdown(context.Background()) }()
	spanState := InitSpanState()
	ctx := WithSpanState(context.Background(), spanState)
	handler.OnLLMInvokeInput(ctx, &cb.LLMCallEventData{Event: cb.LLMInvokeInput})
	state := spanState.PopLlmSpanState(true)
	require.NotNil(t, state)
	state.Span.End()
	spans := recorder.Ended()
	require.Len(t, spans, 1)
	for _, kv := range spans[0].Attributes() {
		assert.NotEqual(t, GenAIRequestModel, string(kv.Key), "unknown 模型不得发射 request.model")
	}
}

// TestCloseLlmSpan_响应侧属性齐套 22.4：usage/cache/成本/响应详情对齐
// Python _record_usage_attrs（callback_handler.py:1353-1428）与
// _record_response_details（:2008-2052）。
func TestCloseLlmSpan_响应侧属性齐套(t *testing.T) {
	handler, tp, recorder := newTestHandler()
	defer func() { _ = tp.Shutdown(context.Background()) }()
	spanState := InitSpanState()
	ctx := WithSpanState(context.Background(), spanState)
	handler.OnLLMInvokeInput(ctx, &cb.LLMCallEventData{
		Event:     cb.LLMInvokeInput,
		ModelName: "qwen-max",
		Messages:  []any{map[string]any{"role": "user", "content": "hi"}},
	})
	state := spanState.PopLlmSpanState(true)
	require.NotNil(t, state)
	cacheRead := 30
	cacheWrite := 5
	reasoning := 2
	state.Span.SetAttributes(attribute.String(GenAIOutputMessages, `[{"role":"assistant","parts":[{"type":"text","content":"ok"}]}]`))
	// 直接驱动收尾链：usage 属性 + 响应详情
	state.FirstTokenNs = state.StartNs + 1_000_000
	state.LastTokenNs = state.StartNs + 5_000_000
	handler.recordUsageAttrs(state, &llmschema.UsageMetadata{
		InputTokens: 10, OutputTokens: 3,
		CacheReadTokens: &cacheRead, CacheWriteTokens: &cacheWrite,
		ReasoningTokens: &reasoning,
		InputCost:       0.01, OutputCost: 0.02, TotalCost: 0.03,
		ModelName: "qwen-max-served",
	})
	handler.recordResponseDetails(state, map[string]any{
		"response_id":    "resp-1",
		"response_model": "qwen-max-served",
		"provider_metadata": map[string]any{
			"system_fingerprint": "fp1",
			"raw_secret":         "should-not-leak",
		},
	})
	state.Span.End()

	spans := recorder.Ended()
	require.Len(t, spans, 1)
	attrs := map[string]attribute.Value{}
	for _, kv := range spans[0].Attributes() {
		attrs[string(kv.Key)] = kv.Value
	}
	assert.Equal(t, int64(10), attrs[GenAIUsageInputTokens].AsInt64())
	assert.Equal(t, int64(3), attrs[GenAIUsageOutputTokens].AsInt64())
	assert.Equal(t, int64(30), attrs[GenAIUsageCacheReadInputTokens].AsInt64())
	assert.Equal(t, int64(5), attrs[GenAIUsageCacheWriteInputTokens].AsInt64())
	assert.Equal(t, int64(2), attrs[GenAIUsageReasoningOutputTokens].AsInt64())
	assert.InDelta(t, 0.01, attrs[UCGenAIUsageInputCost].AsFloat64(), 1e-9)
	assert.InDelta(t, 0.03, attrs[UCGenAIUsageTotalCost].AsFloat64(), 1e-9)
	assert.Equal(t, "qwen-max-served", attrs[GenAIResponseModel].AsString())
	assert.Equal(t, "resp-1", attrs[GenAIResponseID].AsString())
	// 白名单过滤：system_fingerprint 存活，raw_secret 不落属性
	assert.Contains(t, attrs[UCGenAIResponseProviderMetadata].AsString(), "fp1")
	assert.NotContains(t, attrs[UCGenAIResponseProviderMetadata].AsString(), "raw_secret")
}

// TestOnLLMStreamOutput_流式时延与phase标记 22.4：TTFC/TTFT/TPOT 与
// stream phase 事件对齐（callback_handler.py:566-606 / :1441-1626）。
func TestOnLLMStreamOutput_流式时延与phase标记(t *testing.T) {
	handler, tp, recorder := newTestHandler()
	defer func() { _ = tp.Shutdown(context.Background()) }()
	spanState := InitSpanState()
	ctx := WithSpanState(context.Background(), spanState)
	handler.OnLLMStreamInput(ctx, &cb.LLMCallEventData{Event: cb.LLMStreamInput, ModelName: "m1"})
	// TTFB
	handler.OnLLMResponseStarted(ctx, &cb.LLMCallEventData{})
	// 两个携带输出的 chunk
	handler.OnLLMStreamOutput(ctx, &cb.LLMCallEventData{
		Event:    cb.LLMStreamOutput,
		Response: llmschema.NewAssistantMessageChunk("你"),
	})
	handler.OnLLMStreamOutput(ctx, &cb.LLMCallEventData{
		Event:    cb.LLMStreamOutput,
		Response: llmschema.NewAssistantMessageChunk("好"),
	})
	state := spanState.PopLlmSpanState(true)
	require.NotNil(t, state)
	// 模拟 token 窗口（TPOT 需要 first/last token + output tokens>1）
	state.FirstTokenNs = state.StartNs + 2_000_000
	state.LastTokenNs = state.StartNs + 6_000_000
	handler.recordUsageAttrs(state, &llmschema.UsageMetadata{InputTokens: 10, OutputTokens: 5})
	handler.closeLlmSpan(ctx, state, llmschema.NewAssistantMessage("你好"))
	state.Span.End()

	spans := recorder.Ended()
	require.Len(t, spans, 1)
	attrs := map[string]attribute.Value{}
	for _, kv := range spans[0].Attributes() {
		attrs[string(kv.Key)] = kv.Value
	}
	// TTFB / TTFT 已发射
	assert.NotZero(t, attrs[UCGenAIResponseTimeToFirstByteMs].AsFloat64())
	assert.NotZero(t, attrs[UCGenAIResponseTimeToFirstTokenMs].AsFloat64())
	// TTFC 标准秒键已发射
	assert.NotZero(t, attrs[GenAIResponseTimeToFirstChunk].AsFloat64())
	// TPOT = (6-2)ms / (5-1) = 1ms
	assert.InDelta(t, 1.0, attrs[UCGenAIResponseTpotMs].AsFloat64(), 1e-6)
	// phase 标记：open + phase.open（text-delta）… close 由收尾写
	var events []string
	for _, e := range spans[0].Events() {
		events = append(events, e.Name)
	}
	assert.Contains(t, events, UCStreamOpenEvent)
	assert.Contains(t, events, UCStreamPhaseOpenEvent)
	assert.Contains(t, events, UCStreamPhaseCloseEvent)
	assert.Contains(t, events, UCStreamCloseEvent)
}

// TestOnToolCallFinished_结果失败报错状态 22.4：success=false 的结果必须把
// span 置为 ERROR（error.type=ToolReportedFailure），对齐
// callback_handler.py:927-934 + tool_outcome.py。
func TestOnToolCallFinished_结果失败报错状态(t *testing.T) {
	handler, tp, recorder := newTestHandler()
	defer func() { _ = tp.Shutdown(context.Background()) }()
	spanState := InitSpanState()
	ctx := WithSpanState(context.Background(), spanState)
	handler.OnToolCallStarted(ctx, &cb.ToolCallEventData{
		Event: cb.ToolCallStarted, ToolName: "bash", ToolID: "call-1",
		Inputs: map[string]any{"cmd": "ls"},
	})
	handler.OnToolCallFinished(ctx, &cb.ToolCallEventData{
		Event: cb.ToolCallFinished, ToolName: "bash",
		Result: map[string]any{"success": false, "error": "exit code 1"},
	})
	spans := recorder.Ended()
	require.Len(t, spans, 1)
	attrs := map[string]attribute.Value{}
	for _, kv := range spans[0].Attributes() {
		attrs[string(kv.Key)] = kv.Value
	}
	assert.Equal(t, "execute_tool bash", spans[0].Name())
	assert.Equal(t, "execute_tool", attrs[GenAIOperationName].AsString())
	assert.Equal(t, "bash", attrs[GenAIToolName].AsString())
	assert.Equal(t, "call-1", attrs[UCToolResourceID].AsString())
	assert.Equal(t, TrajectorySpanSchemaVersion, attrs[UCTrajectorySchemaVersion].AsString())
	assert.Equal(t, "tool", attrs[UCTrajectoryRecordKind].AsString())
	assert.Equal(t, ToolReportedFailure, attrs[ErrorType].AsString())
	assert.Equal(t, "exit code 1", spans[0].Status().Description)
}

// TestOnToolCallFinished_成功结果OK状态 正常结果记 OK。
func TestOnToolCallFinished_成功结果OK状态(t *testing.T) {
	handler, tp, recorder := newTestHandler()
	defer func() { _ = tp.Shutdown(context.Background()) }()
	spanState := InitSpanState()
	ctx := WithSpanState(context.Background(), spanState)
	handler.OnToolCallStarted(ctx, &cb.ToolCallEventData{Event: cb.ToolCallStarted, ToolName: "ls"})
	handler.OnToolCallFinished(ctx, &cb.ToolCallEventData{
		Event: cb.ToolCallFinished, ToolName: "ls",
		Result: map[string]any{"success": true},
	})
	spans := recorder.Ended()
	require.Len(t, spans, 1)
	assert.Equal(t, codes.Ok, spans[0].Status().Code)
}

// TestOnToolCallError_异常镜像结果文本 22.4：抛异常的调用也要记工具结果
// （callback_handler.py:968-973，镜像 ability manager 给模型的文本）。
func TestOnToolCallError_异常镜像结果文本(t *testing.T) {
	handler, tp, recorder := newTestHandler()
	defer func() { _ = tp.Shutdown(context.Background()) }()
	spanState := InitSpanState()
	ctx := WithSpanState(context.Background(), spanState)
	handler.OnToolCallStarted(ctx, &cb.ToolCallEventData{Event: cb.ToolCallStarted, ToolName: "bash"})
	handler.OnToolCallError(ctx, &cb.ToolCallEventData{
		Event: cb.ToolCallError, ToolName: "bash",
		Error: assertError("boom"),
	})
	spans := recorder.Ended()
	require.Len(t, spans, 1)
	attrs := map[string]attribute.Value{}
	for _, kv := range spans[0].Attributes() {
		attrs[string(kv.Key)] = kv.Value
	}
	assert.Contains(t, attrs[GenAIToolCallResult].AsString(), "Ability execution error: boom")
	assert.Equal(t, "assertError", attrs[ErrorType].AsString())
}

// assertError 测试用错误类型。
type assertError string

func (e assertError) Error() string { return string(e) }

// TestPropagateSessionContext_关联传播 22.4：agent span 关联属性向 LLM 子
// span 传播（_propagate_session_context，callback_handler.py:2186-2235）。
func TestPropagateSessionContext_关联传播(t *testing.T) {
	handler, tp, recorder := newTestHandler()
	defer func() { _ = tp.Shutdown(context.Background()) }()
	spanState := InitSpanState()
	ctx := WithSpanState(context.Background(), spanState)
	// 根会话关联（宿主开根 span 时登记）
	spanState.SetCorrelation(GenAIConversationID, attribute.StringValue("sess-1"))
	// agent span 打开并登记关联
	handler.OnAgentInvokeInput(ctx, &cb.GlobalAgentEventData{
		Event:   cb.GlobalAgentInvokeInput,
		AgentID: "planner",
	})
	// 其后打开的 LLM span 应带 agent 关联属性
	handler.OnLLMInvokeInput(ctx, &cb.LLMCallEventData{
		Event:     cb.LLMInvokeInput,
		ModelName: "m",
		Messages:  []any{map[string]any{"role": "user", "content": "q"}},
	})
	state := spanState.PopLlmSpanState(true)
	require.NotNil(t, state)
	state.Span.End()
	spans := recorder.Ended()
	// agent span 未关闭不入 Ended，只找 llm span
	var llmSpan sdktrace.ReadOnlySpan
	for _, s := range spans {
		if s.Name() == "chat m" {
			llmSpan = s
		}
	}
	require.NotNil(t, llmSpan)
	attrs := map[string]attribute.Value{}
	for _, kv := range llmSpan.Attributes() {
		attrs[string(kv.Key)] = kv.Value
	}
	assert.Equal(t, "planner", attrs[GenAIAgentID].AsString())
	assert.Equal(t, "planner", attrs[GenAIAgentName].AsString())
	assert.Equal(t, "sess-1", attrs[GenAIConversationID].AsString())
}
