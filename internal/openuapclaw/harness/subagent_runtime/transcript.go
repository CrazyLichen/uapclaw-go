package subagent_runtime

import (
	"encoding/json"
	"fmt"
	"strings"
)

// ──────────────────────────── 结构体 ────────────────────────────

// TranscriptProjector 将子代理流 chunk 投影为完整保真转写消息。
// Python: TranscriptProjector (transcript.py:17)
type TranscriptProjector struct {
	// subagentID 子代理标识
	subagentID string
	// parentSessionID 父会话标识
	parentSessionID string
	// seq 消息序号
	seq int
	// reasoningParts 当前阶段累积的推理片段
	reasoningParts []string
	// currentTaskID 当前 task 标识
	currentTaskID string
	// phaseID 思考阶段标识（跨轮不重置）
	phaseID int
	// phaseOpen 当前阶段是否开启
	phaseOpen bool
	// sawReasoning 本轮是否见过推理
	sawReasoning bool
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewTranscriptProjector 创建转写投影器。
// Python: TranscriptProjector.__init__ (transcript.py:20)
func NewTranscriptProjector(subagentID, parentSessionID string) *TranscriptProjector {
	return &TranscriptProjector{subagentID: subagentID, parentSessionID: parentSessionID}
}

// ResetForTurn 为新一轮任务重置轮内状态（phase_id 不重置）。
// Python: TranscriptProjector.reset_for_turn (transcript.py:34)
func (p *TranscriptProjector) ResetForTurn(taskID string) {
	p.currentTaskID = taskID
	p.reasoningParts = nil
	p.phaseOpen = false
	p.sawReasoning = false
}

// PhaseID 返回当前思考阶段标识。
// Python: TranscriptProjector.phase_id (transcript.py:43)
func (p *TranscriptProjector) PhaseID() int {
	return p.phaseID
}

// BeginTurn 生成本轮用户查询消息。
// Python: TranscriptProjector.begin_turn (transcript.py:46)
func (p *TranscriptProjector) BeginTurn(taskID, userQuery string) SubagentMessage {
	if taskID != p.currentTaskID {
		p.ResetForTurn(taskID)
	}
	return p.makeMessage(taskID, "user", "", userQuery, nil, nil, nil, nil, nil)
}

// Project 将单个流 chunk 投影为转写消息（无可投影消息时返回 nil）。
// Python: TranscriptProjector.project (transcript.py:59)
func (p *TranscriptProjector) Project(chunk any, taskID string) *SubagentMessage {
	if taskID != "" && taskID != p.currentTaskID {
		p.ResetForTurn(taskID)
	}
	chunkType, payload := parseStreamChunkLike(chunk)
	if payload == nil {
		payload = map[string]any{}
	}
	switch chunkType {
	case persistableKindToolCall:
		msg := p.projectToolCall(payload, taskID)
		return &msg
	case persistableKindToolResult:
		msg := p.projectToolResult(payload, taskID)
		return &msg
	case "llm_reasoning":
		p.accumulateReasoning(payload)
		return nil
	case persistableKindError:
		msg := p.projectError(payload, taskID)
		return &msg
	}
	return nil
}

// EndTurn 生成轮次结束的最终助手消息（含错误场景）。
// Python: TranscriptProjector.end_turn (transcript.py:88)
func (p *TranscriptProjector) EndTurn(taskID string, aggregator *TurnOutputAggregator) SubagentMessage {
	reasoning := p.takePhaseReasoning()
	if reasoning == nil && !p.sawReasoning {
		text := strings.TrimSpace(aggregator.ReasoningText())
		if text != "" {
			reasoning = &text
		}
	}
	if aggregator.IsError() {
		content := aggregator.Output()
		if content == "" {
			content = "subagent error"
		}
		return p.makeMessage(taskID, "assistant", "chat.error", content, reasoning, nil, nil, nil, nil)
	}
	return p.makeMessage(taskID, "assistant", "chat.final", aggregator.Output(), reasoning, nil, nil, nil, nil)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// nextSeq 返回下一个消息序号。
func (p *TranscriptProjector) nextSeq() int {
	p.seq++
	return p.seq
}

// makeMessage 构造转写消息（时间取当前毫秒）。
func (p *TranscriptProjector) makeMessage(
	taskID, role, eventType, content string,
	reasoningContent *string,
	toolName, toolCallID *string,
	success *bool,
	extra map[string]any,
) SubagentMessage {
	return SubagentMessage{
		SubagentID:       p.subagentID,
		ParentSessionID:  p.parentSessionID,
		TaskID:           taskID,
		Seq:              p.nextSeq(),
		Role:             role,
		EventType:        eventType,
		Content:          content,
		ReasoningContent: reasoningContent,
		ToolName:         toolName,
		ToolCallID:       toolCallID,
		Success:          success,
		Extra:            extra,
		AtMs:             nowMsFloat(),
		PhaseID:          p.phaseID,
	}
}

// accumulateReasoning 累积推理内容并在阶段首块推进 phase_id。
func (p *TranscriptProjector) accumulateReasoning(payload map[string]any) {
	content, ok := payload["content"].(string)
	if !ok || content == "" {
		return
	}
	if !p.phaseOpen {
		p.phaseID++
		p.phaseOpen = true
	}
	p.sawReasoning = true
	p.reasoningParts = append(p.reasoningParts, content)
}

// takePhaseReasoning 取出并清空自上次边界以来累积的推理文本。
func (p *TranscriptProjector) takePhaseReasoning() *string {
	text := strings.TrimSpace(strings.Join(p.reasoningParts, ""))
	p.reasoningParts = nil
	p.phaseOpen = false
	if text == "" {
		return nil
	}
	return &text
}

// formatArguments 将工具参数格式化为文本（dict 为 k=v 列表，其它 str.strip）。
func formatArguments(arguments any) string {
	if argMap, ok := arguments.(map[string]any); ok {
		parts := make([]string, 0, len(argMap))
		for key, value := range argMap {
			parts = append(parts, fmt.Sprintf("%s=%v", key, value))
		}
		return strings.Join(parts, ", ")
	}
	if arguments == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprintf("%v", arguments))
}

// projectToolCall 投影 tool_call chunk 为消息。
func (p *TranscriptProjector) projectToolCall(payload map[string]any, taskID string) SubagentMessage {
	info := toolInfo(payload)
	toolName := pickStr(info, "tool_name", "name")
	if toolName == nil {
		fallback := "tool"
		toolName = &fallback
	}
	toolCallID := pickStr(info, "tool_call_id", "toolCallId")
	arguments := firstTruthy(info, "arguments", "args", "input")
	argText := formatArguments(arguments)
	content := *toolName
	if argText != "" {
		content = fmt.Sprintf("%s(%s)", *toolName, argText)
	}
	return p.makeMessage(taskID, "assistant", "chat.tool_call", content,
		p.takePhaseReasoning(), toolName, toolCallID, nil,
		map[string]any{"tool_call": info})
}

// projectToolResult 投影 tool_result chunk 为消息。
func (p *TranscriptProjector) projectToolResult(payload map[string]any, taskID string) SubagentMessage {
	info := toolInfo(payload)
	toolName := pickStr(info, "tool_name", "name")
	if toolName == nil {
		fallback := "tool"
		toolName = &fallback
	}
	toolCallID := pickStr(info, "tool_call_id", "toolCallId")
	var success *bool
	if v, exists := info["success"]; exists && v != nil {
		b := pythonTruthy(v)
		success = &b
	}
	if success == nil {
		if v, exists := info["is_error"]; exists {
			b := !pythonTruthy(v)
			success = &b
		}
	}
	if success == nil && info["status"] != nil {
		status := strings.ToLower(fmt.Sprintf("%v", info["status"]))
		b := status != "error" && status != "failed" && status != "failure"
		success = &b
	}
	resultText := ""
	if ptr := pickStr(info, "summary", "rendered_result", "result"); ptr != nil {
		resultText = *ptr
	}
	if resultText == "" {
		if len(info) > 0 {
			if raw, err := json.Marshal(info); err == nil {
				resultText = string(raw)
			}
		} else {
			resultText = *toolName
		}
	}
	if resultText == "" {
		resultText = *toolName
	}
	return p.makeMessage(taskID, "assistant", "chat.tool_result", resultText,
		p.takePhaseReasoning(), toolName, toolCallID, success,
		map[string]any{"tool_result": info})
}

// projectError 投影 error chunk 为消息。
func (p *TranscriptProjector) projectError(payload map[string]any, taskID string) SubagentMessage {
	summaryPtr := pickStr(payload, "error", "message")
	summary := "subagent error"
	if summaryPtr != nil {
		summary = *summaryPtr
	}
	return p.makeMessage(taskID, "assistant", "chat.error", summary,
		p.takePhaseReasoning(), nil, nil, nil, nil)
}
