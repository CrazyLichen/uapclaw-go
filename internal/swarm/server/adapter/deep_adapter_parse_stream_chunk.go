// Python 源：interface_deep.py 流式循环局部累加状态（usage / emitted_ask_user_ids /
// has_streamed_content / accumulated_text / accumulated_reasoning）+ :21155-21172
// _parse_stream_chunk 的 llm_output/llm_reasoning 分支 + :20760-20767
// _stream_text_payload。15.18 从 deep_adapter.go 流式 goroutine 内联提取，
// 循环与 external harness 投影共用（计划 Task 6，Q4 方案 A）。
package adapter

import (
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/utils"
)

// ──────────────────────────── 结构体 ────────────────────────────

// streamParseState 流式投影的跨块累加状态。
// Python: interface.py/interface_deep.py 流式循环局部变量。
type streamParseState struct {
	// usage usage 累加器（Python: usage accumulator）
	usage *utils.UsageAccumulator
	// emittedAskUserIDs askUser 去重集合（Python: emitted_ask_user_ids）
	emittedAskUserIDs map[string]bool
	// hasStreamedContent 是否已流式发出内容（Python: has_streamed_content）
	hasStreamedContent bool
	// accumulatedText 累积文本（Python: accumulated_text）
	accumulatedText string
	// accumulatedReasoning 累积推理（Python: accumulated_reasoning）
	accumulatedReasoning string
}

// newStreamParseState 构造零值状态。
func newStreamParseState() *streamParseState {
	return &streamParseState{
		usage:             &utils.UsageAccumulator{},
		emittedAskUserIDs: make(map[string]bool),
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// streamTextPayload 构造文本事件；空内容丢弃（不丢格式化片段之外的空帧）。
// Python: interface_deep.py:20760-20767 _stream_text_payload。
func streamTextPayload(eventType, content string) map[string]any {
	if content == "" {
		return nil
	}
	return map[string]any{"event_type": eventType, "content": content}
}

// parseAccumulatingChunk 处理三类跨块累加块（llm_usage/llm_reasoning/llm_output）。
// Python: _parse_stream_chunk 的对应分支（:21161-21172）+ 循环内联 usage 累加段。
// 返回 (payloads, handled)：handled=false 时调用方继续走 utils.ParseStreamChunk；
// payloads 内各帧按序 yield（Python 单 return，Go 侧 usage 累加后直接产出帧等价）。
// sessionID 用于 usage 帧 stamping（Go 循环既有行为，Python 循环同义）。
func parseAccumulatingChunk(output *stream.OutputSchema, st *streamParseState, sessionID string) ([]map[string]any, bool) {
	payload := payloadToMap(output.Payload)
	switch output.Type {
	case "llm_usage":
		// Python: 循环内联 — 累加 usage → yield chat.usage_metadata
		utils.AccumulateUsage(st.usage, payload)
		usagePayload := map[string]any{
			"event_type":    "chat.usage_metadata",
			"input_tokens":  st.usage.InputTokens,
			"output_tokens": st.usage.OutputTokens,
			"total_tokens":  st.usage.TotalTokens,
			"input_cost":    st.usage.InputCost,
			"output_cost":   st.usage.OutputCost,
			"total_cost":    st.usage.TotalCost,
		}
		if metadata, ok := payload["metadata"]; ok {
			usagePayload["metadata"] = metadata
		}
		if sessionID != "" {
			usagePayload["session_id"] = sessionID
		}
		return []map[string]any{usagePayload}, true
	case "llm_reasoning":
		// Python: :20260-20285 — 空内容跳过（_stream_text_payload :20765），直转发不累加。
		// 修正（2026-11-22 对齐复核）：Python 循环从不累加（accumulated_reasoning 在
		// :18926 函数内 write-never，flush 块为上游死代码）；Go 原实现的累加属移植期
		// 多余逻辑，会造成 answer/default flush 重复发 reasoning，随本对齐删除。
		reasoningContent := extractReasoningContent(payload)
		if frame := streamTextPayload("chat.reasoning", reasoningContent); frame != nil {
			return []map[string]any{frame}, true
		}
		return nil, true
	case "llm_output":
		// Python: :20290-20327 — flush 累积 reasoning（emit 后清空；恒空无操作）→
		// 发 chat.delta；置位 has_streamed_content；不累加 accumulated_text。
		textContent := extractTextContent(payload)
		st.hasStreamedContent = true
		var frames []map[string]any
		if reasoning, ok := st.flushAccumulatedReasoning(); ok {
			frames = append(frames, map[string]any{
				"event_type": "chat.reasoning",
				"content":    reasoning,
			})
		}
		if frame := streamTextPayload("chat.delta", textContent); frame != nil {
			frames = append(frames, frame)
		}
		if frames == nil {
			return nil, true
		}
		return frames, true
	default:
		return nil, false
	}
}

// flushAccumulatedText 累积文本 flush 并清空（Python: 先 emit 再置空）。
func (st *streamParseState) flushAccumulatedText() (string, bool) {
	if st.accumulatedText == "" {
		return "", false
	}
	text := st.accumulatedText
	st.accumulatedText = ""
	return text, true
}

// flushAccumulatedReasoning 累积推理 flush 并清空（Python: 先 emit 再置空）。
func (st *streamParseState) flushAccumulatedReasoning() (string, bool) {
	if st.accumulatedReasoning == "" {
		return "", false
	}
	reasoning := st.accumulatedReasoning
	st.accumulatedReasoning = ""
	return reasoning, true
}

// ──────────────────────────── 会话输出流门控 ────────────────────────────

// sessionOutputStreamGate 适配器流出口的输入/输出边界门控。
// Python: interface_deep.process_message_stream_impl 内 note_chat_payload +
// chunk_type in ("session_input_received", "session_output_phase") 分支
// （interface_deep.py:19460-19535 / :20174-20192）。
//
// 职责：
//  1. 把 Guard 写入的 session_input_received/session_output_phase 标记翻译成
//     前端可见的 chat.input_received / chat.output_phase；
//  2. 跟踪 pending_input_ids：新补充输入边界后的旧阶段输出打
//     output_suppressed（前端忽略，不算可见交付）；
//  3. 给 chat.* 输出盖 output_phase_id / output_order / timestamp；
//  4. 消费 SessionInputGuard 的代次边界标记，给下一个可见 delta/final 打
//     steering_generation_start。
type sessionOutputStreamGate struct {
	// requestID 本轮请求标识（output_order.request_id）
	requestID string
	// outputPhaseID 当前输出相位 id（session_output_phase 标记更新）
	outputPhaseID string
	// pendingInputIDs 已发布输入边界但尚未被新输出相位应用的补充输入请求 id
	pendingInputIDs map[string]struct{}
	// outputSequence 当前流内 chat.* 输出序号（从 1 开始）
	outputSequence int
	// guard 会话补充输入守卫（取一次 generation boundary 标记；可 nil）
	guard *SessionInputGuard
	// hadAssistantOutput 是否出现过 assistant 可见/流式输出（Python: had_assistant_output）
	hadAssistantOutput bool
	// hadToolOutput 是否出现过工具事件（Python: had_tool_output）
	hadToolOutput bool
	// emittedTerminalChatFinal 是否发过未被抑制的最终 chat.final（Python: emitted_terminal_chat_final）
	emittedTerminalChatFinal bool
	// visibleAnswerDeltas 前端实际渲染过的 delta 文本（Python: visible_answer_deltas）
	visibleAnswerDeltas []string
}

// newSessionOutputStreamGate 创建流出口门控。
func newSessionOutputStreamGate(requestID string, guard *SessionInputGuard) *sessionOutputStreamGate {
	return &sessionOutputStreamGate{
		requestID:       requestID,
		pendingInputIDs: make(map[string]struct{}),
		guard:           guard,
	}
}

// handleMarker 处理 session_input_received / session_output_phase 标记块，
// 返回对应 chat.* 事件载荷；非标记返回 nil。
// Python: interface_deep.py:20174-20192
func (g *sessionOutputStreamGate) handleMarker(chunkType string, payload map[string]any, inputTimestampMs float64) map[string]any {
	if g == nil {
		return nil
	}
	event := copyMap(payload)
	switch chunkType {
	case "session_input_received":
		if id, _ := payload["input_request_id"].(string); id != "" {
			g.pendingInputIDs[id] = struct{}{}
		}
		event["event_type"] = "chat.input_received"
		return event
	case "session_output_phase":
		if id, _ := payload["output_phase_id"].(string); id != "" {
			g.outputPhaseID = id
		}
		for _, id := range appliedInputIDsFromAny(payload["applied_input_ids"]) {
			delete(g.pendingInputIDs, id)
		}
		event["event_type"] = "chat.output_phase"
		event["input_timestamp"] = inputTimestampMs
		return event
	default:
		return nil
	}
}

// noteChatPayload 输出路径统一盖章/抑制。
// Python: interface_deep.py:19481-19535 note_chat_payload
func (g *sessionOutputStreamGate) noteChatPayload(payload map[string]any, streamEnd bool) map[string]any {
	if payload == nil {
		return nil
	}
	if g == nil {
		return payload
	}
	eventType, _ := payload["event_type"].(string)
	out := payload
	cloned := false
	if g.outputPhaseID != "" && strings.HasPrefix(eventType, "chat.") {
		g.outputSequence++
		out = copyMap(payload)
		cloned = true
		out["output_phase_id"] = g.outputPhaseID
		out["output_order"] = map[string]any{
			"request_id": g.requestID,
			"sequence":   g.outputSequence,
		}
		out["timestamp"] = float64(time.Now().UnixMilli())
		if len(g.pendingInputIDs) > 0 && !streamEnd &&
			eventType != "chat.input_received" && eventType != "chat.output_phase" {
			out["output_suppressed"] = true
		}
	}
	if eventType == "chat.delta" || eventType == "chat.reasoning" || eventType == "chat.final" {
		g.hadAssistantOutput = true
	}
	if eventType == "chat.tool_call" || eventType == "chat.tool_update" || eventType == "chat.tool_result" {
		g.hadToolOutput = true
	}
	content, _ := payload["content"].(string)
	if eventType == "chat.delta" || (eventType == "chat.final" && content != "") {
		if g.guard != nil && g.guard.ConsumeGenerationBoundary() {
			if !cloned {
				out = copyMap(payload)
				cloned = true
			}
			out["steering_generation_start"] = true
		}
	}
	// Python: chat.final 且未被抑制 → 记录已发终态 final；
	// chat.delta 且内容非空且未被抑制 → 记入 visible_answer_deltas（兜底 final 正文）。
	suppressedOut, _ := out["output_suppressed"].(bool)
	if eventType == "chat.final" && !suppressedOut {
		g.emittedTerminalChatFinal = true
	}
	if eventType == "chat.delta" && content != "" && !suppressedOut {
		g.visibleAnswerDeltas = append(g.visibleAnswerDeltas, content)
	}
	return out
}

// isEmptyLLMRun 判定 0-token 空 LLM 运行（Issue #1447）。
// Python: interface_deep.py:15665 _detect_empty_llm_run
func isEmptyLLMRun(
	st *streamParseState, gate *sessionOutputStreamGate, status string,
	consumerCancelled bool, goalActive, activeGoalRound, railAborted bool,
) bool {
	if st == nil || gate == nil {
		return false
	}
	if st.usage.TotalTokens > 0 || gate.hadAssistantOutput || gate.hadToolOutput {
		return false
	}
	if status == "error" || consumerCancelled {
		return false
	}
	if len(st.emittedAskUserIDs) > 0 {
		return false
	}
	if goalActive || activeGoalRound || railAborted {
		return false
	}
	return true
}

// shouldEmitStreamEndChatFinal 判定流末尾是否补发收尾 chat.final。
// Python: interface_deep.py:15638 _should_emit_stream_end_chat_final
func (g *sessionOutputStreamGate) shouldEmitStreamEndChatFinal(
	emptyRunGuardArmed, goalActive, runFailed, consumerCancelled bool,
) bool {
	if g == nil || g.emittedTerminalChatFinal || emptyRunGuardArmed {
		return false
	}
	if runFailed || consumerCancelled {
		return false
	}
	return !goalActive
}

// appliedInputIDsFromAny 归一 []string / []any / 单 string 形态的 applied_input_ids。
func appliedInputIDsFromAny(raw any) []string {
	switch v := raw.(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		if v != "" {
			return []string{v}
		}
	}
	return nil
}
