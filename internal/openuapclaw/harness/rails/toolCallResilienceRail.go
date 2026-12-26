package rails

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	ability "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/ability"
)

// toolCallResilienceRail.go —— 有界预算内重试可重试的工具调用失败。
// Python: openjiuwen/harness/rails/tool_call_resilience_rail.py（全文 259 行，一比一）。
//
// 挂接既有 @rail 重试循环（rail/base.py:616-682 的 Go 等价 RailExecutor.Execute）：
// on_tool_exception 时判定失败是否可重试（传输/超时标记，而非业务/逻辑错误）
// 以及 per-invoke 重试预算是否尚有余额；可重试则 ctx.request_retry()，
// 装饰器透明地重跑该工具调用。用于恢复瞬时传输/超时失败
// （如调用级超时打在半死的 MCP 传输上），而不是让整轮卡死。
//
// 24.3c 裁决：仅挂到 PersonalContext 内部 agent_use 面（推翻/收窄
// 2026-11-07 D-B-1「不做重试」，范围仅限本面；其他 agent 默认 rails 不变）。

const railLogComponent = logger.ComponentAgentCore

// ──────────────────────────── 结构体 ────────────────────────────

// ToolCallResilienceRail 有界 per-invoke 预算内重试可重试的工具调用失败。
//
// 重试机制本身由包裹 AbilityManager._railed_execute_single_tool_call 的
// @rail 装饰器提供：本 rail 在 on_tool_exception 中调用 ctx.request_retry()
// 时，装饰器消费该请求并重跑调用。本 rail 只负责「决策」（异常可重试？
// 预算耗尽？）与「记账」（before_invoke 重置 per-invoke 计数器）。
//
// 可重试性分层判定：非幂等工具永不重试（写/shell/spawn 失败后重跑会重复
// 副作用）；然后传输/超时标记可重试；参数/逻辑/权限错误不可重试。
// Python: ToolCallResilienceRail (tool_call_resilience_rail.py L24-256)
type ToolCallResilienceRail struct {
	DeepAgentRail
	// defaultMaxAttempts 构造期注入的最大尝试次数预算
	defaultMaxAttempts int
	// invokeRetryCount per-invoke 累计重试计数；before_invoke 重置。
	// Python: self._invoke_retry_count
	invokeRetryCount int
}

// ──────────────────────────── 常量 ────────────────────────────

// retryableExcMarkers 可重试的传输/超时标记——异常类型名或消息文本命中任一即判定可重试。
// Python: _RETRYABLE_EXC_MARKERS (tool_call_resilience_rail.py L44-68)
var retryableExcMarkers = []string{
	// anyio fail_after / asyncio 超时（调用级超时路径）
	"timed out",
	"timeout",
	// aiohttp 服务端超时类名
	"servertimeouterror",
	// anyio / MCP 传输标记（对齐 reconnect.py）
	"session terminated",
	"closedresourceerror",
	"brokenresourceerror",
	"endofstream",
	"stream closed",
	"connection closed",
	"remoteprotocolerror",
	"readerror",
	"writeerror",
	"not connected",
	// socket 级重置 / 中止
	"connection reset",
	"connectionreseterror",
	"connectionaborted",
	"connectionabortederror",
	"broken pipe",
	"brokenpipeerror",
}

// DEFAULT_MAX_ATTEMPTS 默认最大尝试次数。
// Python: DEFAULT_MAX_ATTEMPTS = 3 (tool_call_resilience_rail.py L92)
const DefaultMaxAttempts = 3

// ──────────────────────────── 导出函数 ────────────────────────────

// NewToolCallResilienceRail 创建工具韧性 rail。
// Python: ToolCallResilienceRail.__init__ (tool_call_resilience_rail.py L94-100)
func NewToolCallResilienceRail(maxAttempts int) (*ToolCallResilienceRail, error) {
	if maxAttempts < 1 {
		return nil, exception.BuildError(exception.StatusDeepagentInputParamError,
			exception.WithMsg("max_attempts must be >= 1"))
	}
	rail := &ToolCallResilienceRail{
		DeepAgentRail:      *NewDeepAgentRail(),
		defaultMaxAttempts: maxAttempts,
	}
	rail.BaseRail.WithPriority(70)
	return rail, nil
}

// BeforeToolCall 每次 invoke 开始时重置 per-invoke 重试计数。
// Python: before_tool_call (tool_call_resilience_rail.py L102-104)
func (r *ToolCallResilienceRail) BeforeToolCall(_ context.Context, _ *agentinterfaces.AgentCallbackContext) error {
	r.invokeRetryCount = 0
	return nil
}

// OnToolException 工具调用失败时判定可重试性与预算。
//
// 仅当异常可重试且 per-call 尝试预算尚有余额时才请求重试；否则将异常
// 留给 @rail 装饰器传播。
// Python: on_tool_exception (tool_call_resilience_rail.py L106-196)
func (r *ToolCallResilienceRail) OnToolException(_ context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	exc := cbc.Exception()
	toolName := toolCallResilienceToolName(cbc)
	maxAttempts := r.resolveMaxAttempts(cbc, toolName)

	inputs, _ := cbc.Inputs().(*agentinterfaces.ToolCallInputs)
	if inputs == nil {
		return nil
	}
	if inputs.ToolResult == nil {
		var errorText string
		var abilityErr *ability.AbilityExecutionError
		switch {
		case errors.As(exc, &abilityErr) && abilityErr.ToolMessage != nil:
			errorText = abilityErr.ToolMessage.Content.Text()
		case exc != nil:
			errorText = exc.Error()
		default:
			errorText = "<nil>"
		}
		// Python: ToolTimeoutResult(success=False, data=None, error=...)
		// Go 工具结果契约为 map（偏差 D-24.3c-4）。
		inputs.ToolResult = map[string]any{
			"success": false,
			"data":    nil,
			"error":   errorText,
		}
	}
	// 第 0 层 —— 非幂等工具永不重试。是否豁免由本 rail 拥有
	// （经注册卡片的 ToolCard.idempotent），与 AbilityManager
	// _resolve_call_timeout 的调用级超时解耦。
	if r.isNonIdempotent(cbc, toolName) {
		logger.Info(railLogComponent).
			Str("tool_name", toolName).
			Msg("[ToolResilience] non-idempotent tool, skipping retry")
		return nil
	}

	// 第 1 层 —— 异常类型可重试？
	if !isRetryableException(exc) {
		return nil
	}

	// 第 2 层 —— per-call 预算。
	if cbc.RetryAttempt()+1 >= maxAttempts {
		logger.Warn(railLogComponent).
			Str("tool_name", toolName).
			Int("attempts", cbc.RetryAttempt()+1).
			Msg("[ToolResilience] still failing, giving up")

		// 构造重试摘要，_execute_tool_call_batch 据此丰富错误消息，
		// LLM 得知实际尝试了几次。
		history := cbc.RetryHistory()
		if len(history) == 0 {
			return nil
		}
		historyLines := make([]string, 0, len(history))
		for _, rec := range history {
			historyLines = append(historyLines,
				fmt.Sprintf("  Attempt %d: %s - %s", rec.AttemptIndex+1, rec.ExceptionType, rec.ExceptionMessage))
		}
		var totalElapsed float64
		startTs := history[0].Timestamp
		if cbc.InvokeStartTime() > 0 {
			startTs = cbc.InvokeStartTime()
		}
		totalElapsed = history[len(history)-1].Timestamp - startTs
		retrySummary := fmt.Sprintf(
			"\n\n[Retry Summary] %d attempt(s) failed (total elapsed: %.1fs):\n%s",
			len(history), totalElapsed, strings.Join(historyLines, "\n"))

		toolCallID := ""
		if inputs.ToolCall != nil {
			toolCallID = inputs.ToolCall.ID
		}
		inputs.ToolMsg = llmschema.NewToolMessage(toolCallID, retrySummary)
		inputs.ToolResult = map[string]any{
			"success": false,
			"data":    nil,
			"error":   retrySummary,
		}
		return nil
	}

	r.invokeRetryCount++
	logger.Warn(railLogComponent).
		Str("tool_name", toolName).
		Str("exception_type", railExceptionTypeName(exc)).
		Int("attempt", cbc.RetryAttempt()+2).
		Int("max_attempts", maxAttempts).
		Msg("[ToolResilience] retrying tool call")
	cbc.RequestRetry(0)
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// isRetryableException 返回 exc 是否形似可重试的传输/超时失败。
// Python: _is_retryable_exception (tool_call_resilience_rail.py L198-215)
//
// Go 无内置异常类型分层（偏差 D-24.3c-12）：
//   - 非 BaseError 的参数/逻辑类错误无从类型系统判别，统一走标记匹配；
//   - BaseError 分类为 Validation 的错误等价 Python 参数/逻辑异常，判不可重试。
func isRetryableException(exc error) bool {
	if exc == nil {
		return false
	}
	// 等价 Python _NON_RETRYABLE_EXC_TYPES：参数/逻辑/权限类错误重试无益。
	var baseErr *exception.BaseError
	if errors.As(exc, &baseErr) && baseErr.Category() == exception.ErrorCategoryValidation {
		return false
	}
	// 快路径：类型级可重试（覆盖 anyio.TimeoutError、asyncio.TimeoutError
	// 与 socket 级重置的 Go 等价——context 超时与 OS 超时错误）。
	if errors.Is(exc, context.DeadlineExceeded) || errors.Is(exc, os.ErrDeadlineExceeded) {
		return true
	}
	// 回退：对包装异常做字符串匹配（如消息含 "timed out" 的
	// AbilityExecutionError）。
	name := strings.ToLower(railExceptionTypeName(exc))
	text := strings.ToLower(exc.Error())
	for _, marker := range retryableExcMarkers {
		if strings.Contains(name, marker) || strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

// toolCallResilienceToolName 从回调上下文提取工具名。
// Python: _tool_name (tool_call_resilience_rail.py L217-220)
func toolCallResilienceToolName(cbc *agentinterfaces.AgentCallbackContext) string {
	if inputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs); ok {
		return inputs.ToolName
	}
	return ""
}

// isNonIdempotent 返回该工具是否有副作用且不可重试。
//
// 仅由注册卡片上显式的 ToolCard.idempotent 字段判定（安全优先：False）。
// tool_name 下未注册卡片的工具视为可重试——需要抑制的调用方必须注册
// idempotent=false 的卡片。
// Python: _is_non_idempotent (tool_call_resilience_rail.py L222-242)
func (r *ToolCallResilienceRail) isNonIdempotent(cbc *agentinterfaces.AgentCallbackContext, toolName string) bool {
	if toolName == "" {
		return false
	}
	agent := cbc.Agent()
	if agent == nil {
		return false
	}
	abilityMgr := agent.AbilityManager()
	if abilityMgr == nil {
		return false
	}
	ability := abilityMgr.Get(toolName)
	card, ok := ability.(*tool.ToolCard)
	// Python: isinstance(ability, ToolCard) and ability.idempotent is False
	return ok && !card.Idempotent
}

// resolveMaxAttempts 解析本次工具调用的最大尝试次数预算。
//
// 解决本次工具调用的最大尝试次数预算问题。当前返回整个 rail 的默认值；
// 将来会通过 agent 的能力管理器读取 ToolCard.properties["resilience"]
// ["max_attempts"] 的 per-tool 覆盖设置。
// Python: _resolve_max_attempts (tool_call_resilience_rail.py L244-256)
func (r *ToolCallResilienceRail) resolveMaxAttempts(_ *agentinterfaces.AgentCallbackContext, _ string) int {
	return r.defaultMaxAttempts
}

// railExceptionTypeName 提取错误类型名（Python type(e).__name__ 等价）。
func railExceptionTypeName(err error) string {
	if err == nil {
		return ""
	}
	return fmt.Sprintf("%T", err)
}
