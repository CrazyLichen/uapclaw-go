package rails

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"reflect"
	"strconv"
	"strings"
	"syscall"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	cb "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/ability"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ToolCallResilienceRail 工具调用可重试失败重试 Rail。
// 挂在 @rail 重试循环上：ON_TOOL_EXCEPTION 时判定异常是否可重试、
// 本次调用预算是否剩余，是则 request_retry。
// Python: openjiuwen/harness/rails/tool_call_resilience_rail.py ToolCallResilienceRail
type ToolCallResilienceRail struct {
	DeepAgentRail

	// defaultMaxAttempts 默认单次调用最大尝试次数
	defaultMaxAttempts int
	// invokeRetryCount 本次 invoke 累计重试次数
	invokeRetryCount int
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// toolResiliencePriority Rail 优先级
	// Python: ToolCallResilienceRail.priority = 70
	toolResiliencePriority = 70

	// defaultToolResilienceMaxAttempts 默认最大尝试次数
	// Python: ToolCallResilienceRail.DEFAULT_MAX_ATTEMPTS = 3
	defaultToolResilienceMaxAttempts = 3
)

// ──────────────────────────── 全局变量 ────────────────────────────

// toolResilienceRetryableMarkers 可重试的传输/超时异常标记（类型名或消息命中即重试）。
// Python: tool_call_resilience_rail.py:40-62 _RETRYABLE_EXC_MARKERS
var toolResilienceRetryableMarkers = []string{
	"timed out",
	"timeout",
	"servertimeouterror",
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
	"connection reset",
	"connectionreseterror",
	"connectionaborted",
	"connectionabortederror",
	"broken pipe",
	"brokenpipeerror",
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewToolCallResilienceRail 创建 Rail；max_attempts 缺省 3，<1 返回错误。
// Python: ToolCallResilienceRail.__init__(*, max_attempts=DEFAULT_MAX_ATTEMPTS)
func NewToolCallResilienceRail(maxAttempts ...int) (*ToolCallResilienceRail, error) {
	attempts := defaultToolResilienceMaxAttempts
	if len(maxAttempts) > 1 {
		return nil, fmt.Errorf("max_attempts must be a single value")
	}
	if len(maxAttempts) == 1 {
		attempts = maxAttempts[0]
	}
	if attempts < 1 {
		return nil, fmt.Errorf("max_attempts must be >= 1")
	}
	r := &ToolCallResilienceRail{
		DeepAgentRail:      *NewDeepAgentRail(),
		defaultMaxAttempts: attempts,
	}
	r.WithPriority(toolResiliencePriority)
	return r, nil
}

// GetCallbacks 注册本 Rail 关心的 2 个事件。
func (r *ToolCallResilienceRail) GetCallbacks() map[agentinterfaces.AgentCallbackEvent]cb.PerAgentCallbackFunc {
	callbacks := r.DeepAgentRail.GetCallbacks()
	callbacks[agentinterfaces.CallbackBeforeToolCall] = func(ctx context.Context, railCtx any) error {
		cbc, ok := railCtx.(*agentinterfaces.AgentCallbackContext)
		if !ok || cbc == nil {
			return nil
		}
		return r.BeforeToolCall(ctx, cbc)
	}
	callbacks[agentinterfaces.CallbackOnToolException] = func(ctx context.Context, railCtx any) error {
		cbc, ok := railCtx.(*agentinterfaces.AgentCallbackContext)
		if !ok || cbc == nil {
			return nil
		}
		return r.OnToolException(ctx, cbc)
	}
	return callbacks
}

// BeforeToolCall 每次 invoke 开始前重置重试计数。
// Python: before_tool_call
func (r *ToolCallResilienceRail) BeforeToolCall(_ context.Context, _ *agentinterfaces.AgentCallbackContext) error {
	r.invokeRetryCount = 0
	return nil
}

// OnToolException 判定可重试性、预算并决定是否请求重试。
// Python: on_tool_exception
func (r *ToolCallResilienceRail) OnToolException(_ context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	if cbc == nil {
		return nil
	}
	exc := cbc.Exception()
	toolName := toolNameFromContext(cbc)
	maxAttempts := r.resolveMaxAttempts(cbc, toolName)

	inputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs)
	if !ok || inputs == nil {
		return nil
	}

	if inputs.ToolResult == nil {
		errorText := ""
		var abilityErr *ability.AbilityExecutionError
		if errors.As(exc, &abilityErr) && abilityErr.ToolMessage != nil {
			errorText = abilityErr.ToolMessage.GetContent().Text()
		} else if exc != nil {
			errorText = exc.Error()
		}
		inputs.ToolResult = map[string]any{
			"success": false,
			"error":   errorText,
		}
	}

	// Layer 0 — 非幂等工具永不重试
	if r.isNonIdempotent(cbc, toolName) {
		logger.Info(logComponent).
			Str("tool_name", toolName).
			Msg("[ToolResilience] non-idempotent tool skipped retry")
		return nil
	}

	// Layer 1 — 异常类型是否可重试
	if !isRetryableToolException(exc) {
		return nil
	}

	// Layer 2 — 单次调用预算
	if cbc.RetryAttempt()+1 >= maxAttempts {
		logger.Warn(logComponent).
			Str("tool_name", toolName).
			Int("attempts", cbc.RetryAttempt()+1).
			Msg("[ToolResilience] still failing, giving up")

		history := cbc.RetryHistory()
		if len(history) == 0 {
			return nil
		}
		lines := make([]string, 0, len(history))
		for _, record := range history {
			lines = append(lines, fmt.Sprintf("  Attempt %d: %s - %s",
				record.AttemptIndex+1, record.ExceptionType, record.ExceptionMessage))
		}
		start := cbc.InvokeStartTime()
		if start.IsZero() {
			start = history[0].Timestamp
		}
		totalElapsed := history[len(history)-1].Timestamp.Sub(start).Seconds()
		retrySummary := fmt.Sprintf("\n\n[Retry Summary] %d attempt(s) failed (total elapsed: %.1fs):\n%s",
			len(history), totalElapsed, strings.Join(lines, "\n"))

		toolCallID := ""
		if inputs.ToolCall != nil {
			toolCallID = inputs.ToolCall.ID
		}
		inputs.ToolMsg = llmschema.NewToolMessage(toolCallID, retrySummary)
		inputs.ToolResult = map[string]any{"success": false, "error": retrySummary}
		return nil
	}

	r.invokeRetryCount++
	logger.Warn(logComponent).
		Str("tool_name", toolName).
		Str("exception_type", toolResilienceExceptionTypeName(exc)).
		Int("attempt", cbc.RetryAttempt()+2).
		Int("max_attempts", maxAttempts).
		Msg("[ToolResilience] retrying tool call")
	cbc.RequestRetry(0)
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// toolNameFromContext 读取当前回调上下文的工具名。
// Python: _tool_name
func toolNameFromContext(cbc *agentinterfaces.AgentCallbackContext) string {
	if cbc == nil {
		return ""
	}
	inputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs)
	if !ok || inputs == nil {
		return ""
	}
	return inputs.ToolName
}

// resolveMaxAttempts 解析最大尝试次数（当前固定默认值）。
// Python: _resolve_max_attempts
func (r *ToolCallResilienceRail) resolveMaxAttempts(_ *agentinterfaces.AgentCallbackContext, _ string) int {
	return r.defaultMaxAttempts
}

// isNonIdempotent 判断工具卡片是否显式声明非幂等。
// Python: _is_non_idempotent（仅 ToolCard.idempotent is False 非幂等）
func (r *ToolCallResilienceRail) isNonIdempotent(cbc *agentinterfaces.AgentCallbackContext, toolName string) bool {
	if toolName == "" || cbc == nil {
		return false
	}
	agent := cbc.Agent()
	if agent == nil {
		return false
	}
	manager := agent.AbilityManager()
	if manager == nil {
		return false
	}
	capability := manager.Get(toolName)
	card, ok := capability.(*tool.ToolCard)
	return ok && !card.IsIdempotent()
}

// isRetryableToolException 判断异常是否属于可重试的传输/超时失败。
// Python: _is_retryable_exception
func isRetryableToolException(exc error) bool {
	if exc == nil {
		return false
	}
	if isNonRetryableToolException(exc) {
		return false
	}
	if isRetryableToolErrorType(exc) {
		return true
	}
	name := strings.ToLower(toolResilienceExceptionTypeName(exc))
	text := strings.ToLower(exc.Error())
	for _, marker := range toolResilienceRetryableMarkers {
		if strings.Contains(name, marker) || strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

// isNonRetryableToolException Go 侧参数/逻辑/权限类不可重试判定。
// Python: _NON_RETRYABLE_EXC_TYPES（ValueError/TypeError/KeyError/AttributeError/
// PermissionError/FileNotFoundError/IsADirectoryError）
func isNonRetryableToolException(exc error) bool {
	if errors.Is(exc, os.ErrPermission) || errors.Is(exc, os.ErrNotExist) ||
		errors.Is(exc, syscall.EISDIR) || errors.Is(exc, syscall.EINVAL) {
		return true
	}
	var pathErr *os.PathError
	if errors.As(exc, &pathErr) {
		switch {
		case errors.Is(pathErr.Err, syscall.EACCES),
			errors.Is(pathErr.Err, syscall.EPERM),
			errors.Is(pathErr.Err, syscall.ENOENT),
			errors.Is(pathErr.Err, syscall.EISDIR):
			return true
		}
	}
	var numErr *strconv.NumError
	if errors.As(exc, &numErr) {
		return true
	}
	var unmarshalTypeErr *json.UnmarshalTypeError
	if errors.As(exc, &unmarshalTypeErr) {
		return true
	}
	var syntaxErr *json.SyntaxError
	if errors.As(exc, &syntaxErr) {
		return true
	}
	return false
}

// isRetryableToolErrorType 类型层面的可重试快速路径。
// Python: _RETRYABLE_EXC_TYPES（TimeoutError/ConnectionResetError/
// BrokenPipeError/ConnectionAbortedError）
func isRetryableToolErrorType(exc error) bool {
	if errors.Is(exc, context.DeadlineExceeded) || errors.Is(exc, os.ErrDeadlineExceeded) ||
		errors.Is(exc, syscall.ETIMEDOUT) || errors.Is(exc, syscall.ECONNRESET) ||
		errors.Is(exc, syscall.EPIPE) || errors.Is(exc, syscall.ECONNABORTED) ||
		errors.Is(exc, io.ErrUnexpectedEOF) {
		return true
	}
	var netErr net.Error
	if errors.As(exc, &netErr) && netErr.Timeout() {
		return true
	}
	var opErr *net.OpError
	if errors.As(exc, &opErr) && opErr.Timeout() {
		return true
	}
	return false
}

// toolResilienceExceptionTypeName 返回异常类型名（对齐 Python type(e).__name__）。
func toolResilienceExceptionTypeName(err error) string {
	if err == nil {
		return ""
	}
	t := reflect.TypeOf(err)
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.Name()
}
