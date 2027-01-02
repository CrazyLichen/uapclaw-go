package subagent_runtime

import (
	"fmt"
	"strings"
	"time"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ActivityProjector 将子代理流 chunk 投影为有界活动里程碑。
// Python: ActivityProjector (activity.py:63)
type ActivityProjector struct {
	// subagentID 子代理标识
	subagentID string
	// config 运行时配置
	config SubagentRuntimeConfig
	// seq 活动序号（跨轮单调递增）
	seq int
	// turnCount 本轮已发射活动计数
	turnCount int
	// truncated 本轮是否已截断
	truncated bool
	// thinkingBuffer 待发射的思考缓冲
	thinkingBuffer string
	// lastThinkingEmitMs 上次思考发射时间（Unix 毫秒）
	lastThinkingEmitMs float64
	// currentTaskID 当前 task 标识
	currentTaskID string
	// phaseID 思考阶段标识（跨轮不重置）
	phaseID int
	// phaseOpen 当前阶段是否开启
	phaseOpen bool
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// persistableKinds 可持久化活动类别集合
	// Python: _PERSISTABLE_KINDS (activity.py:16)
	persistableKindToolCall   = "tool_call"
	persistableKindToolResult = "tool_result"
	persistableKindError      = "error"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewActivityProjector 创建活动投影器。
// Python: ActivityProjector.__init__ (activity.py:66)
func NewActivityProjector(subagentID string, config SubagentRuntimeConfig) *ActivityProjector {
	return &ActivityProjector{subagentID: subagentID, config: config}
}

// ResetForTurn 为新一轮任务重置轮内状态（phase_id 不重置）。
// Python: ActivityProjector.reset_for_turn (activity.py:81)
func (p *ActivityProjector) ResetForTurn(taskID string) {
	p.currentTaskID = taskID
	p.turnCount = 0
	p.truncated = false
	p.thinkingBuffer = ""
	p.lastThinkingEmitMs = 0
	p.phaseOpen = false
}

// PhaseID 返回当前思考阶段标识。
// Python: ActivityProjector.phase_id (activity.py:90)
func (p *ActivityProjector) PhaseID() int {
	return p.phaseID
}

// Project 将单个流 chunk 映射为活动列表（按发射顺序）。
// Python: ActivityProjector.project (activity.py:93)
func (p *ActivityProjector) Project(chunk any, taskID string) []SubagentActivity {
	if taskID != "" && taskID != p.currentTaskID {
		p.ResetForTurn(taskID)
	}
	chunkType, payload := parseStreamChunkLike(chunk)
	if payload == nil {
		payload = map[string]any{}
	}
	if chunkType == "llm_reasoning" {
		return p.projectReasoning(payload, taskID)
	}
	switch chunkType {
	case persistableKindToolCall, persistableKindToolResult, persistableKindError:
		return p.projectBoundary(chunkType, payload, taskID)
	}
	return nil
}

// FlushPending 在轮次结束时发射仍然缓冲的思考尾部。
// Python: ActivityProjector.flush_pending (activity.py:100)
func (p *ActivityProjector) FlushPending(taskID string) []SubagentActivity {
	if taskID == "" {
		taskID = p.currentTaskID
	}
	tail := p.flushThinking(taskID)
	p.phaseOpen = false
	if tail == nil {
		return nil
	}
	return []SubagentActivity{*tail}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// projectReasoning 投影 llm_reasoning chunk 为思考活动（带节流与截断）。
func (p *ActivityProjector) projectReasoning(payload map[string]any, taskID string) []SubagentActivity {
	if p.truncated {
		return nil
	}
	content, ok := payload["content"].(string)
	if !ok || content == "" {
		return nil
	}
	if marker := p.enterTruncated(taskID); marker != nil {
		return []SubagentActivity{*marker}
	}
	if !p.phaseOpen {
		p.phaseID++
		p.phaseOpen = true
	}
	p.thinkingBuffer += content

	nowMs := nowMsFloat()
	bufferFull := len([]rune(p.thinkingBuffer)) >= p.config.ActivityTextMaxLen
	throttleElapsed := nowMs-p.lastThinkingEmitMs >= p.config.ActivityThrottleMs
	if !bufferFull && !throttleElapsed {
		return nil
	}
	return []SubagentActivity{p.emitThinking(taskID, nowMs)}
}

// projectBoundary 投影阶段边界 chunk（tool_call/tool_result/error）。
func (p *ActivityProjector) projectBoundary(chunkType string, payload map[string]any, taskID string) []SubagentActivity {
	activities := make([]SubagentActivity, 0, 2)
	if tail := p.flushThinking(taskID); tail != nil {
		activities = append(activities, *tail)
	}
	p.phaseOpen = false
	if marker := p.enterTruncated(taskID); marker != nil {
		activities = append(activities, *marker)
		return activities
	}
	switch chunkType {
	case persistableKindToolCall:
		activities = append(activities, p.emit(p.projectToolCall(payload, taskID)))
	case persistableKindToolResult:
		activities = append(activities, p.emit(p.projectToolResult(payload, taskID)))
	default:
		activities = append(activities, p.emit(p.projectError(payload, taskID)))
	}
	return activities
}

// enterTruncated 检查是否超过单轮活动上限并生成截断标记。
func (p *ActivityProjector) enterTruncated(taskID string) *SubagentActivity {
	maxPerTurn := p.config.ActivityQueueSize
	if p.truncated || p.turnCount < maxPerTurn {
		return nil
	}
	p.truncated = true
	dropped := p.turnCount - maxPerTurn + 1
	a := p.makeActivity("truncated", taskID, "activity stream truncated for this turn", nil, nil, nil, &dropped)
	return &a
}

// emit 递增轮内活动计数并返回活动。
func (p *ActivityProjector) emit(a SubagentActivity) SubagentActivity {
	p.turnCount++
	return a
}

// nextSeq 返回下一个活动序号。
func (p *ActivityProjector) nextSeq() int {
	p.seq++
	return p.seq
}

// makeActivity 构造活动值（summary 截断，时间取当前毫秒）。
func (p *ActivityProjector) makeActivity(
	kind, taskID, summary string,
	toolName, toolCallID *string,
	ok *bool,
	dropped *int,
) SubagentActivity {
	return SubagentActivity{
		SubagentID: p.subagentID,
		TaskID:     taskID,
		Seq:        p.nextSeq(),
		Kind:       kind,
		Summary:    truncateText(summary, p.config.ActivityTextMaxLen),
		ToolName:   toolName,
		ToolCallID: toolCallID,
		OK:         ok,
		AtMs:       nowMsFloat(),
		Dropped:    dropped,
		PhaseID:    p.phaseID,
	}
}

// projectToolCall 投影 tool_call chunk。
func (p *ActivityProjector) projectToolCall(payload map[string]any, taskID string) SubagentActivity {
	info := toolInfo(payload)
	toolName := pickStr(info, "tool_name", "name")
	if toolName == nil {
		fallback := "tool"
		toolName = &fallback
	}
	toolCallID := pickStr(info, "tool_call_id", "toolCallId")
	arguments := firstTruthy(info, "arguments", "args", "input")
	argText := ""
	if argMap, ok := arguments.(map[string]any); ok {
		parts := make([]string, 0, len(argMap))
		for key, value := range argMap {
			parts = append(parts, fmt.Sprintf("%s=%v", key, value))
		}
		argText = strings.Join(parts, ", ")
	} else if arguments != nil {
		argText = strings.TrimSpace(fmt.Sprintf("%v", arguments))
	}
	summary := *toolName
	if argText != "" {
		summary = fmt.Sprintf("%s(%s)", *toolName, argText)
	}
	return p.makeActivity(persistableKindToolCall, taskID, summary, toolName, toolCallID, nil, nil)
}

// projectToolResult 投影 tool_result chunk。
func (p *ActivityProjector) projectToolResult(payload map[string]any, taskID string) SubagentActivity {
	info := toolInfo(payload)
	toolName := pickStr(info, "tool_name", "name")
	if toolName == nil {
		fallback := "tool"
		toolName = &fallback
	}
	toolCallID := pickStr(info, "tool_call_id", "toolCallId")
	var ok *bool
	if v, exists := info["success"]; exists && v != nil {
		b := pythonTruthy(v)
		ok = &b
	}
	if ok == nil {
		if v, exists := info["is_error"]; exists {
			b := !pythonTruthy(v)
			ok = &b
		}
	}
	if ok == nil && info["status"] != nil {
		status := strings.ToLower(fmt.Sprintf("%v", info["status"]))
		b := status != "error" && status != "failed" && status != "failure"
		ok = &b
	}
	summaryPtr := pickStr(info, "summary", "rendered_result", "result")
	summary := ""
	if summaryPtr != nil {
		summary = *summaryPtr
	}
	if summary == "" {
		summary = *toolName
	}
	return p.makeActivity(persistableKindToolResult, taskID, summary, toolName, toolCallID, ok, nil)
}

// projectError 投影 error chunk。
func (p *ActivityProjector) projectError(payload map[string]any, taskID string) SubagentActivity {
	summaryPtr := pickStr(payload, "error", "message")
	summary := "subagent error"
	if summaryPtr != nil {
		summary = *summaryPtr
	}
	return p.makeActivity(persistableKindError, taskID, summary, nil, nil, nil, nil)
}

// emitThinking 发射并清空当前思考缓冲。
func (p *ActivityProjector) emitThinking(taskID string, nowMs float64) SubagentActivity {
	summary := p.thinkingBuffer
	p.thinkingBuffer = ""
	p.lastThinkingEmitMs = nowMs
	return p.emit(p.makeActivity("thinking", taskID, summary, nil, nil, nil, nil))
}

// flushThinking 发射缓冲中的思考尾部；无缓冲返回 nil。
func (p *ActivityProjector) flushThinking(taskID string) *SubagentActivity {
	if p.thinkingBuffer == "" {
		return nil
	}
	if p.truncated {
		p.thinkingBuffer = ""
		return nil
	}
	a := p.emitThinking(taskID, nowMsFloat())
	return &a
}

// ──────────────────────────── 包内助手 ────────────────────────────

// nowMsFloat 返回当前 Unix 毫秒（浮点）。
func nowMsFloat() float64 {
	return float64(time.Now().UnixNano()) / 1e6
}

// truncateText 按最大长度截断文本（超长保留尾部 "..."）。
// Python: activity.py _truncate (activity.py:25)
func truncateText(text string, maxLen int) string {
	runes := []rune(text)
	if len(runes) <= maxLen {
		return text
	}
	if maxLen <= 3 {
		return string(runes[:maxLen])
	}
	return string(runes[:maxLen-3]) + "..."
}

// pickStr 按候选键顺序取首个非空字符串字段。
// Python: activity.py _pick_str (activity.py:32)
func pickStr(payload map[string]any, keys ...string) *string {
	for _, key := range keys {
		value, ok := payload[key]
		if !ok || value == nil {
			continue
		}
		text := strings.TrimSpace(stringifyValue(value))
		if text != "" {
			return &text
		}
	}
	return nil
}

// toolInfo 从 payload 取 tool_call / tool_result / payload 中的工具信息字典。
// Python: activity.py _tool_info (activity.py:56)
func toolInfo(payload map[string]any) map[string]any {
	for _, key := range []string{"tool_call", "tool_result"} {
		if m, ok := payload[key].(map[string]any); ok && len(m) > 0 {
			return m
		}
	}
	return payload
}

// firstTruthy 返回首个 Python 真值字段值。
func firstTruthy(payload map[string]any, keys ...string) any {
	for _, key := range keys {
		if v, ok := payload[key]; ok && pythonTruthy(v) {
			return v
		}
	}
	return nil
}

// pythonTruthy 对应 Python 真值判定（None/False/0/空串/空容器为假）。
func pythonTruthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case int:
		return v != 0
	case int32:
		return v != 0
	case int64:
		return v != 0
	case float32:
		return v != 0
	case float64:
		return v != 0
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	}
	return true
}
