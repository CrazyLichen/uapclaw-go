package rails

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	cschema "github.com/uapclaw/uapclaw-go/internal/common/schema"
	"github.com/uapclaw/uapclaw-go/internal/common/utils"
	cecontext "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/context"
	ceiface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	ceschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/schema"
	usage_snapshot "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/usage"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	sessioninterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	sainterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	hschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// todoToolLoader TodoTool 的最小接口，用于依赖注入和可测试性
//
// 通过接口而非具体类型引用，允许测试中注入 fake 实现，避免真实 TodoTool 的外部依赖。
type todoToolLoader interface {
	LoadTodos(ctx context.Context, sessionID string) ([]hschema.TodoItem, error)
}

// ──────────────────────────── 导出函数 ────────────────────────────
// FormatTodosForFrontend 将 TodoItem 列表格式化为前端兼容格式，对齐 Python: _format_todos_for_frontend
//
// 映射内部 TodoStatus 到前端 status 字符串，过滤已取消项。
// 导出供 adapter 等跨包消费方复用，避免各自复制一份映射逻辑。
func FormatTodosForFrontend(todosData []hschema.TodoItem) []map[string]any {
	statusMapping := map[hschema.TodoStatus]string{
		hschema.TodoStatusPending:    "pending",
		hschema.TodoStatusInProgress: "in_progress",
		hschema.TodoStatusCompleted:  "completed",
	}

	result := make([]map[string]any, 0, len(todosData))
	for _, item := range todosData {
		if item.Status == hschema.TodoStatusCancelled {
			continue
		}
		statusStr, ok := statusMapping[item.Status]
		if !ok {
			statusStr = item.Status.String()
		}
		result = append(result, map[string]any{
			"id":         item.ID,
			"content":    item.Content,
			"activeForm": item.ActiveForm,
			"status":     statusStr,
		})
	}
	return result
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// emitToolCall 发送 tool_call 事件，对齐 Python: _emit_tool_call
//
// 在 before_model_call 钩子中调用，通知前端 Agent 正在发起工具调用。
func emitToolCall(ctx context.Context, session sessioninterfaces.SessionFacade, toolCall *llmschema.ToolCall) {
	if session == nil {
		return
	}
	payload := map[string]any{
		"tool_call": map[string]any{
			"name":         toolCallName(toolCall),
			"arguments":    toolCallArguments(toolCall),
			"tool_call_id": toolCallID(toolCall),
		},
	}
	if err := session.WriteStream(ctx, &stream.OutputSchema{
		Type:    "tool_call",
		Index:   0,
		Payload: payload,
	}); err != nil {
		logger.Debug(logComponent).Err(err).Msg("tool_call emit failed")
	}
}

// emitToolResult 发送 tool_result 事件，对齐 Python: _emit_tool_result
//
// 在 after_tool_call 钩子中调用，通知前端工具执行结果。
func emitToolResult(ctx context.Context, session sessioninterfaces.SessionFacade, toolCall *llmschema.ToolCall, result any) {
	if session == nil {
		return
	}
	rawOutput := structuredToolResultPayload(result)
	// 展示文本：nil → ""、string 原样、其余紧凑 JSON。
	// 曾是 fmt.Sprintf("%v")，Go 对 map 打印成 `map[k:v]`，前端与日志里全是
	// `map[...]` 前缀；改用 utils.PyText（展示专用，不参与机器解析）。
	resultText := truncateString(utils.PyText(result), 60000)
	toolName := toolCallName(toolCall)
	toolResultPayload := map[string]any{
		"tool_name":    toolName,
		"tool_call_id": toolCallID(toolCall),
		"result":       resultText,
	}
	if rawOutput != nil {
		toolResultPayload["raw_output"] = rawOutput
	}
	// Python: stream_event_rail.py:1409-1415 ttse_consult 纯文本结果不按失败扫描。
	// Go 工具结果经 structToMap 把字符串包为 map{"result": text}，故按等价形态判定。
	if strings.EqualFold(strings.TrimSpace(toolName), "ttse_consult") && isTTSEConsultPlainTextResult(result) {
		toolResultPayload["success"] = true
	} else {
		errorState := inferToolResultError(rawOutput)
		if rawOutput == nil {
			errorState = inferToolResultError(result)
		}
		if errorState != nil {
			toolResultPayload["success"] = !*errorState
			if *errorState {
				toolResultPayload["status"] = "error"
				toolResultPayload["is_error"] = true
			}
		}
	}
	if err := session.WriteStream(ctx, &stream.OutputSchema{
		Type:    "tool_result",
		Index:   0,
		Payload: map[string]any{"tool_result": toolResultPayload},
	}); err != nil {
		logger.Debug(logComponent).Err(err).Msg("tool_result emit failed")
	}
}

// emitToolUpdate 发送 tool_update 事件，对齐 Python: _emit_tool_update
//
// 在工具执行过程中发送状态更新（如 in_progress/completed/cancelled）。
func emitToolUpdate(ctx context.Context, session sessioninterfaces.SessionFacade, toolCall *llmschema.ToolCall, status string) {
	if session == nil {
		return
	}
	s := strings.TrimSpace(status)
	if s == "" {
		s = "in_progress"
	}
	payload := map[string]any{
		"tool_update": map[string]any{
			"tool_name":    toolCallName(toolCall),
			"tool_call_id": toolCallID(toolCall),
			"arguments":    toolCallArguments(toolCall),
			"status":       s,
		},
	}
	if err := session.WriteStream(ctx, &stream.OutputSchema{
		Type:    "tool_update",
		Index:   0,
		Payload: payload,
	}); err != nil {
		logger.Debug(logComponent).Err(err).Msg("tool_update emit failed")
	}
}

// emitTodoUpdated 加载主 Agent 的 todo 列表并推送 todo.updated 事件，对齐 Python: _emit_todo_updated
func emitTodoUpdated(ctx context.Context, session sessioninterfaces.SessionFacade, todoTool todoToolLoader, sessionID string) {
	if session == nil || todoTool == nil {
		return
	}
	todosData, err := todoTool.LoadTodos(ctx, sessionID)
	if err != nil {
		logger.Debug(logComponent).Err(err).Msg("Failed to load todos")
		return
	}
	todos := FormatTodosForFrontend(todosData)
	if err := session.WriteStream(ctx, &stream.OutputSchema{
		Type:    "todo.updated",
		Index:   0,
		Payload: map[string]any{"todos": todos},
	}); err != nil {
		logger.Debug(logComponent).Err(err).Msg("todo.updated emit failed")
	}
}

// emitContextUsage 发送 context.usage 事件（context-usage.v1 快照）。
// 载荷必须是完整快照：前端 parseContextUsageSnapshot 校验不过会整条丢弃，
// 旧扁平 {rate, context_max, tokens_used} 板会让上下文指示器彻底失效。
// Python: react_agent._emit_context_usage → OutputSchema(payload=snapshot.model_dump())
func emitContextUsage(ctx context.Context, cbCtx *sainterfaces.AgentCallbackContext) {
	session := cbCtx.Session()
	if session == nil {
		return
	}
	modelCtx := cbCtx.ModelContext()
	if modelCtx == nil {
		return
	}

	// 获取模型名称与上下文引擎配置，对齐 Python: agent._config.model_name
	var modelName string
	var ceConfig ceschema.ContextEngineConfig
	func() {
		defer func() {
			if r := recover(); r != nil {
				logger.Debug(logComponent).Any("recover", r).Msg("Failed to get model_name from ctx.agent")
			}
		}()
		if agent := cbCtx.Agent(); agent != nil {
			if config := agent.Config(); config != nil {
				modelName = config.ModelName()
				ceConfig = config.GetContextEngineConfig()
			}
		}
	}()

	// 计算上下文窗口上限：优先级 fallback > 模型映射 > 内置表 > 200000。
	// 对齐 Python: ContextUtils.resolve_context_max(model_name=model_name,
	//                fallback_context_window_tokens=..., model_context_window_tokens=...)
	fallbackWindow := ceConfig.ContextWindowTokens
	if fallbackWindow == 0 {
		fallbackWindow = ceConfig.ModelContextWindowTokensOverride
	}
	limitTokens := cecontext.ResolveContextMax(
		modelName, fallbackWindow, ceConfig.ModelContextWindowTokens)

	// 分类用量：独立计数，不读 usage 基线的早退结果（有基线时 Statistic 的分类字段恒为 0）
	var contextMessages []llmschema.BaseMessage
	var contextTools []cschema.ToolInfoInterface
	if inputs := cbCtx.Inputs(); inputs != nil {
		if mcInputs, ok := inputs.(*sainterfaces.ModelCallInputs); ok {
			contextMessages = mcInputs.Messages
			contextTools = mcInputs.Tools
		}
	}
	// provider 上报的用量（权威总量）
	var usage *llmschema.UsageMetadata
	if inputs := cbCtx.Inputs(); inputs != nil {
		if mcInputs, ok := inputs.(*sainterfaces.ModelCallInputs); ok && mcInputs.Response != nil {
			usage = mcInputs.Response.UsageMetadata
		}
	}

	// 兜底快照走 analyzer 现量路径（Python legacy rail 语义；Task 7 降兜底后
	// 仅在 core 未发帧时触发）。窗口上限 >0 时传入，否则 nil 表示未知。
	var limitPtr *int
	if limitTokens > 0 {
		limit := limitTokens
		limitPtr = &limit
	}
	var providerInput *int
	if usage != nil && usage.InputTokens > 0 {
		input := usage.InputTokens
		providerInput = &input
	}
	analyzer := usage_snapshot.NewContextUsageAnalyzer(
		modelCtx.TokenCounter(), modelName, limitPtr)
	snapshot := analyzer.Analyze(&ceiface.ContextWindow{
		ContextMessages: contextMessages,
		Tools:           contextTools,
	}, usage_snapshot.AnalyzeParams{
		Phase: usage_snapshot.PhasePostCall,
		// 前端只要求非空字符串；用"会话 id + 纳秒"保证同会话内可区分轮次
		RequestID:           session.GetSessionID() + "-" + strconv.FormatInt(time.Now().UnixNano(), 10),
		SessionID:           session.GetSessionID(),
		ProviderInputTokens: providerInput,
		Usage:               usage,
		// 归属：owner 与调用血缘由内层 ReActAgent 解析后挂在回调上下文上
		Attribution: cbCtx.ContextUsageAttribution(),
	})

	// Payload 用 map 形态：ParseStreamChunk 只认 map[string]any（结构体会被断言丢弃），
	// 且前端按 v1 字段逐项校验。map 由快照的 json tag 直接驱动（usage.ContextUsageSnapshot.ToMap）。
	payload := snapshot.ToMap()
	if err := session.WriteStream(ctx, &stream.OutputSchema{
		Type:    usage_snapshot.EventTypeContextUsage,
		Index:   0,
		Payload: payload,
	}); err != nil {
		logger.Debug(logComponent).Err(err).Msg("context_usage emit failed")
	}
}

// isTTSEConsultPlainTextResult ttse_consult 纯文本结果判定。
// Python 原始条件是 isinstance(result, str)；Go 工具框架把字符串结果包成
// map{"result": text}，两者等价。真实失败是带 success 字段的结构化对象。
func isTTSEConsultPlainTextResult(result any) bool {
	switch v := result.(type) {
	case string:
		return true
	case map[string]any:
		if _, hasSuccess := v["success"]; hasSuccess {
			return false
		}
		if _, hasError := v["error"]; hasError {
			return false
		}
		text, isString := v["result"].(string)
		return isString && len(v) == 1 && text != ""
	default:
		return false
	}
}
