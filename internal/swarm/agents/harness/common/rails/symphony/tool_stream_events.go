// tool_stream_events.go —— Symphony 编排工具的流式生命周期（16.6b）。
// 一比一对齐 jiuwenswarm/agents/harness/common/rails/symphony/tool_stream_events.py（124 行）：
// compose 进度帧（tool_update + beam_search_event）与 direct_display 直显收束。
// 对应 Python 代码：jiuwenswarm/agents/harness/common/rails/symphony/tool_stream_events.py
package symphony

import (
	"context"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	sessionstream "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	teamtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SymphonyToolStreamHandler 持有 Symphony 专属的流式进度与收束行为。
// Python: SymphonyToolStreamHandler (tool_stream_events.py:20)
type SymphonyToolStreamHandler struct{}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// composeToolNameStream compose 工具名（Python COMPOSE_TOOL_NAME :23）
	composeToolNameStream = "symphony_compose_graph"
	// progressTokenKey 进度 token extra 键（Python _PROGRESS_TOKEN_KEY :24）
	progressTokenKey = "_symphony_tool_progress_token"
	// resultFields 透传字段（Python _RESULT_FIELDS :25-28）
	resultFields = "graph_status\x00graph_build"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSymphonyToolStreamHandler 构造 handler。
func NewSymphonyToolStreamHandler() *SymphonyToolStreamHandler {
	return &SymphonyToolStreamHandler{}
}

// Matches compose 调用判定（Python matches :30-32）。
func (h *SymphonyToolStreamHandler) Matches(toolCall *llmschema.ToolCall) bool {
	return toolCallName(toolCall) == composeToolNameStream
}

// BindProgress 绑定 compose 进度回调（Python bind_progress :34-50）。
// Python ContextVar token → Go 调用级 extra 承载（D-16.6b-5）。
func (h *SymphonyToolStreamHandler) BindProgress(
	cbc *agentinterfaces.AgentCallbackContext,
	toolCall *llmschema.ToolCall,
) {
	if !h.Matches(toolCall) {
		return
	}
	progressCallback := func(event map[string]any) {
		// Python async 回调经 event loop 携带调用上下文；Go 流写出为同步，
		// 以进程内 context.Background() 承载（D-16.6b-1 同族）。
		h.emitProgress(context.Background(), cbc, toolCall, event)
	}
	cbc.SetExtra(teamtools.SymphonyToolProgressExtraKey, teamtools.ToolProgressCallback(progressCallback))
}

// ResetProgress 复位进度绑定（Python reset_progress :52-53）。
func (h *SymphonyToolStreamHandler) ResetProgress(cbc *agentinterfaces.AgentCallbackContext) {
	cbc.DeleteExtra(teamtools.SymphonyToolProgressExtraKey)
}

// EnrichResultPayload 透传图状态/构建字段（Python enrich_result_payload :55-66）。
func (h *SymphonyToolStreamHandler) EnrichResultPayload(
	toolCall *llmschema.ToolCall,
	payload map[string]any,
	rawOutput any,
) {
	if !h.Matches(toolCall) {
		return
	}
	rawDict, ok := rawOutput.(map[string]any)
	if !ok {
		return
	}
	for _, key := range strings.Split(resultFields, "\x00") {
		if value, present := rawDict[key]; present {
			payload[key] = value
		}
	}
}

// RequestForceFinish 直显结果不再回模型（Python request_force_finish :67-79）。
func (h *SymphonyToolStreamHandler) RequestForceFinish(
	cbc *agentinterfaces.AgentCallbackContext,
	toolCall *llmschema.ToolCall,
	result any,
) {
	if !h.Matches(toolCall) {
		return
	}
	content := directDisplayContent(result)
	if content == "" || continuesAfterDisplay(result) {
		return
	}
	cbc.RequestForceFinish(map[string]any{"output": content, "result_type": "answer"})
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// directDisplayContent 直显文案（Python _direct_display_content :81-85）。
func directDisplayContent(result any) string {
	resultMap, ok := result.(map[string]any)
	if !ok || resultMap["direct_display"] != true {
		return ""
	}
	content := pythonStrOrEmpty(firstNonEmptyAny(resultMap["content"], resultMap["result"]))
	return strings.TrimSpace(content)
}

// continuesAfterDisplay 展示后继续判定（Python _continues_after_display :87-89）。
func continuesAfterDisplay(result any) bool {
	resultMap, ok := result.(map[string]any)
	if !ok {
		return false
	}
	v, isBool := resultMap["continue_after_display"].(bool)
	return isBool && v
}

// toolCallName 工具名（Python _tool_name :91-93）。
func toolCallName(toolCall *llmschema.ToolCall) string {
	if toolCall == nil {
		return ""
	}
	return strings.TrimSpace(toolCall.Name)
}

// emitProgress 进度帧直写会话流（Python _emit_progress :95-121）。
// 仅透传 graph 事件；失败 Debug 日志吞异常。
func (h *SymphonyToolStreamHandler) emitProgress(
	ctx context.Context,
	cbc *agentinterfaces.AgentCallbackContext,
	toolCall *llmschema.ToolCall,
	event map[string]any,
) {
	if _, ok := event["graph"].(map[string]any); !ok {
		return
	}
	name := ""
	callID := ""
	if toolCall != nil {
		name = toolCall.Name
		callID = toolCall.ID
	}
	payload := map[string]any{
		"tool_name":         name,
		"tool_call_id":      callID,
		"status":            "in_progress",
		"beam_search_event": event,
	}
	defer func() {
		if rec := recover(); rec != nil {
			logger.Debug(logComponent).
				Str("event_type", "symphony_tool_progress_emit_failed").
				Msg("Symphony tool progress emit failed")
		}
	}()
	sess := cbc.Session()
	if sess == nil {
		return
	}
	_ = sess.WriteStream(ctx, sessionstream.OutputSchema{
		Type:    "tool_update",
		Index:   0,
		Payload: map[string]any{"tool_update": payload},
	})
}
