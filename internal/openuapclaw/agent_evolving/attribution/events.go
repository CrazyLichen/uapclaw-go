package attribution

import (
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// logComponent 日志组件常量。
const logComponent = logger.ComponentAgentCore

// EmitSingleLLMEvent 上报一条单调用 LLM 状态事件（task parse / keyword Jev
// 共享，events.py:13）。状态汇缺失即零开销；状态汇异常只降级记录，不中断管线。
func EmitSingleLLMEvent(
	sink StatusSink,
	stage string,
	model string,
	counter []int,
	startedAtNs int64,
	endedAtNs int64,
	preview *string,
	toolCalls []string,
	tokenUsage map[string]any,
	retryIndex int,
	errMsg *string,
) {
	if sink == nil {
		return
	}
	counter[0]++
	var previewValue *string
	if preview != nil {
		clipped := clipString(*preview, 100)
		previewValue = &clipped
	}
	var errorValue *string
	status := "succeeded"
	if errMsg != nil {
		status = "failed"
		clipped := clipString(*errMsg, 200)
		errorValue = &clipped
	}
	event := &LlmRequestEvent{
		RequestID:       fmt.Sprintf("llm-%d", counter[0]),
		Stage:           stage,
		CallKind:        "single_llm",
		Status:          status,
		StartedAtNs:     startedAtNs,
		EndedAtNs:       &endedAtNs,
		Model:           strPtrOrNil(model),
		ResponsePreview: previewValue,
		ToolCalls:       append([]string(nil), toolCalls...),
		TokenUsage:      copyMap(tokenUsage),
		RetryIndex:      retryIndex,
		Error:           errorValue,
	}
	// 状态丢失不得打断管线（events.py except 分支等价）
	defer func() {
		if r := recover(); r != nil {
			logger.Debug(logComponent).Str("stage", stage).Msg("status sink raised; ignored")
		}
	}()
	sink.Report(event)
}

// clipString 按字符数截断（Python 切片语义，按 rune 计）。
func clipString(s string, limit int) string {
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit])
}

// strPtrOrNil 非空字符串转指针，空串转 nil（Python None 语义）。
func strPtrOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
