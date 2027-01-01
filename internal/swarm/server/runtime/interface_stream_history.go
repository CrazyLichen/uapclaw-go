// 流式历史缓冲记录器（对齐 Python interface.py process_message_stream 内
// durable pending final/reasoning、output_phase_metadata、团队分桶等逻辑）。
//
// 负责把流式 chunk 序列聚合为历史记录：
//   - chat.delta / chat.reasoning 先缓冲，到 chat.final / 工具边界 / 输入边界 /
//     Goal 流结束才落盘（Python: durable_pending_final_chunks / durable_pending_reasoning_chunks）；
//   - chat.input_received 先冲刷已缓冲正文/推理再落补充输入 user 记录（media_items 归一）；
//   - chat.output_phase 根据 applied_input_ids 重置相位元数据并冲刷缓冲；
//   - 团队模式下 teammate 帧按 member_name 分桶，避免成员正文/推理错配。
package runtime

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/recommendation"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// ──────────────────────────── 结构体 ────────────────────────────

// memberSegment 单个 teammate 的流式缓冲段。
// Python: team_member_stream_history._MemberSegment
type memberSegment struct {
	identity             map[string]any
	textChunks           []string
	textStartedAt        float64
	textOrder            any
	reasoningChunks      []string
	reasoningStartedAtMs float64
	reasoningUpdatedAtMs float64
	reasoningOrder       any
	persistedText        string
}

// pendingMemberFinal 待落盘的成员正文段。
// Python: team_member_stream_history.PendingMemberFinal
type pendingMemberFinal struct {
	content   string
	startedAt float64
	extra     map[string]any
}

// teamMemberStreamHistory 团队模式按成员分桶的流式历史缓冲。
// Python: jiuwenswarm/server/runtime/agent_adapter/team_member_stream_history.py
type teamMemberStreamHistory struct {
	segments map[string]*memberSegment
	order    []string
}

// streamHistoryRecorder 单次流式请求的历史记录器。
// Python: interface.py process_message_stream 内 durable_pending_* /
// output_phase_metadata / team_member_history / saw_goal_stream_output。
type streamHistoryRecorder struct {
	sessionID   string
	requestID   string
	channelID   string
	mode        string
	params      map[string]any
	isTeamMode  bool
	teamMembers *teamMemberStreamHistory

	// pendingFinalChunks 已流式下发但待聚合落盘的正文片段
	pendingFinalChunks []string
	// pendingFinalStartedAt 段起始时刻（秒，0=未开始）
	pendingFinalStartedAt float64
	// pendingFinalOrder 段首个 output_order
	pendingFinalOrder any
	// pendingReasoningChunks 待落盘推理片段
	pendingReasoningChunks []string
	// pendingReasoningStartedAt 推理首帧时刻（毫秒，0=未开始）
	pendingReasoningStartedAt float64
	// pendingReasoningUpdatedAt 推理末帧时刻（毫秒）
	pendingReasoningUpdatedAt float64
	// pendingReasoningOrder 推理首帧 output_order
	pendingReasoningOrder any
	// durableFinalContent 已落盘最终正文（阻止重复冲刷同一正文）
	durableFinalContent string
	// outputPhaseID 当前输出相位 id
	outputPhaseID string
	// outputSuppressed 当前相位输出是否已标记抑制
	outputSuppressed bool
	// sawGoalStreamOutput 本流是否带过 Goal 输出（Goal 流结束时冲刷缓冲正文）
	sawGoalStreamOutput bool
}

// ──────────────────────────── 常量 ────────────────────────────

// memberIdentityKeys 成员落盘记录需要保留的身份字段。
// Python: team_member_stream_history._MEMBER_IDENTITY_KEYS
var memberIdentityKeys = []string{"role", "member_name", "team_id", "team_name", "rid"}

// memberSegmentBoundaryEvents 结束成员当前输出段的事件。
// Python: team_member_stream_history.MEMBER_SEGMENT_BOUNDARY_EVENTS
var memberSegmentBoundaryEvents = map[string]bool{
	"chat.tool_call":               true,
	"chat.ask_user_question":       true,
	"harness.activate_interaction": true,
	"plan.approval_required":       true,
}

// crossSessionHistoryFields 跨会话历史记录透传字段。
// Python: gateway/common/session_message.py _CROSS_SESSION_HISTORY_FIELDS
var crossSessionHistoryFields = []string{
	"message_id", "source_session_id", "source_title", "chain_id",
	"parent_message_id", "hop_count", "language",
}

// toolResultTerminalFields tool_result 终态字段集合。
// Python: session_history.py _TOOL_RESULT_TERMINAL_FIELDS
var toolResultTerminalFields = []string{"result", "error", "status", "success", "is_error"}

// ──────────────────────────── 全局变量 ────────────────────────────

// ──────────────────────────── 导出函数 ────────────────────────────

// ──────────────────────────── 非导出函数 ────────────────────────────

// newStreamHistoryRecorder 创建单次流式请求的历史记录器。
func newStreamHistoryRecorder(sessionID string, request *schema.AgentRequest, mode string) *streamHistoryRecorder {
	return &streamHistoryRecorder{
		sessionID:   sessionID,
		requestID:   request.RequestID,
		channelID:   request.ChannelID,
		mode:        mode,
		params:      parseRequestParams(request),
		isTeamMode:  isTeamMode(request),
		teamMembers: newTeamMemberStreamHistory(),
	}
}

// newTeamMemberStreamHistory 创建团队分桶缓冲。
func newTeamMemberStreamHistory() *teamMemberStreamHistory {
	return &teamMemberStreamHistory{segments: make(map[string]*memberSegment)}
}

// handlePayload 处理一条带 event_type 的流式 payload（历史侧）。
// Python: interface.py process_message_stream 消费循环内事件处理段。
func (r *streamHistoryRecorder) handlePayload(payload map[string]any) {
	if r == nil || payload == nil {
		return
	}
	et, _ := payload["event_type"].(string)
	if et == "" {
		return
	}
	// Python: _note_goal_stream_payload
	if strings.HasPrefix(et, "goal.") || truthyAny(payload["goal_intermediate"]) {
		r.sawGoalStreamOutput = true
	}
	shouldRecord := strings.HasPrefix(et, "chat.") || et == "context.usage"
	if !shouldRecord && et == "team.message" {
		shouldRecord = true
	}
	content, _ := payload["content"].(string)

	// 输入/输出相位边界（Python interface.py:5024-5053）
	switch et {
	case "chat.input_received":
		r.persistInputBoundary(payload)
		r.outputSuppressed = true
		return
	case "chat.output_phase":
		if len(appliedInputIDsOf(payload["applied_input_ids"])) > 0 {
			r.persistPendingFinalText(nil)
			r.persistPendingReasoning("")
			r.outputPhaseID = ""
			r.outputSuppressed = false
			r.durableFinalContent = ""
		}
		if pid, _ := payload["output_phase_id"].(string); pid != "" {
			r.outputPhaseID = pid
		}
		return
	}
	// 非相位块携带 output_phase_id：同步相位元数据；从被抑制切到可见前先冲刷
	// 隐藏缓冲（Python interface.py:5041-5053）。
	if pid, ok := payload["output_phase_id"].(string); ok && pid != "" {
		payloadSuppressed, _ := payload["output_suppressed"].(bool)
		if r.outputSuppressed && !payloadSuppressed {
			r.persistPendingFinalText(nil)
			r.persistPendingReasoning("")
		}
		r.outputPhaseID = pid
		r.outputSuppressed = payloadSuppressed
	}

	memberKey := ""
	if r.isTeamMode {
		memberKey = teamMemberStreamKey(payload)
	}
	finalSegmentStartedAt := 0.0
	var finalSegmentOrder any
	if memberKey != "" {
		if et == "chat.final" {
			finalSegmentStartedAt, _ = r.teamMembers.textSegmentStart(memberKey)
		}
		recordMember := r.noteTeamMemberEvent(memberKey, et, payload, content)
		shouldRecord = shouldRecord && recordMember
	} else {
		switch {
		case et == "chat.delta":
			r.noteDurablePendingFinalDelta(content, payload)
			shouldRecord = false
		case et == "chat.reasoning":
			r.noteDurableReasoningDelta(payload)
			r.pendingReasoningChunks = append(r.pendingReasoningChunks, content)
			shouldRecord = false
		case et == "chat.tool_call" || recommendation.UserInteractionEvents[et]:
			r.persistPendingFinalText(nil)
			if recommendation.UserInteractionEvents[et] {
				r.persistPendingReasoning("")
			}
		case et == "chat.final":
			finalSegmentStartedAt = r.pendingFinalStartedAt
			finalSegmentOrder = r.pendingFinalOrder
			if content != "" {
				r.resetDurablePendingFinal()
			} else {
				// 空 final 只是收尾/拆气泡信号，先把之前流式正文落盘
				r.persistPendingFinalText(nil)
				finalSegmentStartedAt = 0
			}
		}
	}

	if shouldRecord {
		r.recordAssistantEvent(et, payload, content, memberKey, finalSegmentStartedAt, finalSegmentOrder)
	}
}

// finish 流结束时冲刷缓冲（对齐 Python interface.py finally 段）。
func (r *streamHistoryRecorder) finish() {
	if r == nil {
		return
	}
	if r.sawGoalStreamOutput {
		r.persistPendingFinalText(nil)
	} else {
		// 非 Goal 异常结束只落推理，不把半截正文当 chat.final 写入
		r.persistPendingReasoning("")
	}
}

// persistInputBoundary 落盘补充输入 user 记录并在写入前冲刷已缓冲正文/推理。
// Python: interface.py _persist_input_boundary（:4677-4706）
func (r *streamHistoryRecorder) persistInputBoundary(payload map[string]any) {
	completedAt := 0.0
	if ts, ok := floatValue(payload["timestamp"]); ok && ts > 0 {
		// payload.timestamp 为毫秒（PublishInputReceived 对齐 Python time.time()*1000），此处转秒。
		completedAt = ts / 1000.0
	}
	var completedPtr *float64
	if completedAt > 0 {
		completedPtr = &completedAt
	}
	// 先冲刷已可见正文/推理（与浏览器收到同一顺序），再写补充输入 user 记录
	r.persistPendingFinalText(completedPtr)
	r.persistPendingReasoning("")
	r.persistTeamMemberPendingFinal("", completedPtr)

	inputRequestID, _ := payload["input_request_id"].(string)
	if inputRequestID == "" {
		logger.Warn(logComponent).
			Str("session_id", r.sessionID).
			Msg("[JiuWenSwarm] chat.input_received missing input_request_id; skip history record")
		return
	}
	content, _ := payload["content"].(string)
	timestamp := nowUnixSeconds()
	if completedAt > 0 {
		timestamp = completedAt
	}
	extra := map[string]any{"is_supplemental_input": true}
	if mediaExtra, ok := historyUserMediaExtra(payload["media_items"]); ok {
		extra["media_items"] = mediaExtra
	}
	if v, exists := payload["output_order"]; exists && v != nil {
		extra["output_order"] = v
	}
	for _, key := range []string{"message_origin", "session_message_id", "cross_session"} {
		if v, exists := payload[key]; exists && v != nil {
			extra[key] = v
		}
	}
	session.AppendHistoryRecord(r.sessionID, inputRequestID, r.channelID,
		"user", content, timestamp, "", extra, nil, r.mode)
}

// recordAssistantEvent 落盘一条 assistant 历史记录（含 Python extra 归一与过滤）。
// Python: interface.py should_record 分支 + append_history_record 空壳过滤。
func (r *streamHistoryRecorder) recordAssistantEvent(
	et string, payload map[string]any, content, memberKey string,
	finalSegmentStartedAt float64, finalSegmentOrder any,
) {
	extra := payloadExtras(payload)
	extra = mergeTeamEventExtras(extra, payload)
	if _, hasPhase := payload["output_phase_id"]; hasPhase {
		// 流内时钟毫秒不作为历史时间戳；chat.final 另存 completed_at
		if ts, exists := extra["timestamp"]; exists {
			delete(extra, "timestamp")
			if et == "chat.final" {
				if f, ok := floatValue(ts); ok {
					extra["completed_at"] = f / 1000.0
				}
			}
		}
	}
	if et == "chat.final" && !isNilOrder(finalSegmentOrder) {
		extra["output_order"] = finalSegmentOrder
	}
	if et == "chat.final" || et == "chat.tool_call" {
		if memberKey != "" {
			extra = r.teamMembers.attachReasoning(memberKey, extra)
		} else {
			extra = r.attachReasoningContent(extra)
		}
	}
	// 透传 proactive 标记（刷新页面时前端靠 source 识别卡片）
	for _, key := range []string{"source", "proactive_type", "proactive_target", "automation", "proactive_rec_id"} {
		if _, exists := extra[key]; !exists {
			if v, ok := r.params[key]; ok {
				extra[key] = v
			}
		}
	}
	extra = withHeartbeatHistoryMetadata(extra, r.params)
	extra = withWebAgentTemplateMetadata(extra, r.params, r.channelID, et, payload, r.isTeamMode)
	extra = withCrossSessionHistoryMetadata(extra, r.params)

	msgContent := content
	if msgContent == "" {
		msgContent, _ = payload["error"].(string)
	}
	if !hasPersistableAssistantPayload(msgContent, et, extra) {
		return
	}
	recordTimestamp := resolveFinalRecordTimestamp(et, finalSegmentStartedAt, extra)
	session.AppendHistoryRecord(r.sessionID, r.requestID, r.channelID,
		"assistant", msgContent, recordTimestamp, et, extra, nil, r.mode)
	if et == "chat.final" && memberKey == "" {
		r.durableFinalContent, _ = payload["content"].(string)
	}
}

// noteDurablePendingFinalDelta 缓冲 chat.delta 正文片段。
// Python: interface.py _note_durable_pending_final_delta
func (r *streamHistoryRecorder) noteDurablePendingFinalDelta(content string, payload map[string]any) {
	if r.pendingFinalStartedAt == 0 {
		r.pendingFinalStartedAt = nowUnixSeconds()
		r.pendingFinalOrder = payload["output_order"]
	}
	r.pendingFinalChunks = append(r.pendingFinalChunks, content)
}

// noteDurableReasoningDelta 记录 chat.reasoning 首末帧时刻与首帧顺序。
// Python: interface.py _note_durable_reasoning_delta
func (r *streamHistoryRecorder) noteDurableReasoningDelta(payload map[string]any) {
	if r.pendingReasoningStartedAt == 0 {
		r.pendingReasoningOrder = payload["output_order"]
		r.pendingReasoningStartedAt = nowUnixMillis()
	}
	r.pendingReasoningUpdatedAt = nowUnixMillis()
}

// resetDurablePendingFinal 清空待落盘正文缓冲。
// Python: interface.py _reset_durable_pending_final
func (r *streamHistoryRecorder) resetDurablePendingFinal() {
	r.pendingFinalOrder = nil
	r.pendingFinalChunks = nil
	r.pendingFinalStartedAt = 0
}

// consumeDurableReasoningContent 取出并清空待落盘推理缓冲。
// Python: interface.py _consume_durable_reasoning_content
func (r *streamHistoryRecorder) consumeDurableReasoningContent() (string, float64, float64) {
	text := strings.Join(r.pendingReasoningChunks, "")
	startedAt := r.pendingReasoningStartedAt
	updatedAt := r.pendingReasoningUpdatedAt
	r.pendingReasoningChunks = nil
	r.pendingReasoningStartedAt = 0
	r.pendingReasoningUpdatedAt = 0
	return text, startedAt, updatedAt
}

// attachReasoningContent 把已缓冲推理合并进 extra（消费掉缓冲）。
// Python: interface.py _attach_reasoning_content
func (r *streamHistoryRecorder) attachReasoningContent(extra map[string]any) map[string]any {
	reasoningText, startedAt, updatedAt := r.consumeDurableReasoningContent()
	if strings.TrimSpace(reasoningText) == "" {
		return extra
	}
	merged := extra
	if merged == nil {
		merged = map[string]any{}
	}
	merged["reasoning_content"] = reasoningText
	if r.pendingReasoningOrder != nil {
		merged["reasoning_output_order"] = r.pendingReasoningOrder
	}
	merged["reasoning_updated_at"] = firstPositiveFloat(updatedAt, startedAt, nowUnixMillis())
	return merged
}

// persistPendingFinalText 把待落盘正文缓冲聚合为一条 chat.final 历史记录。
// Python: interface.py _persist_pending_final_text
func (r *streamHistoryRecorder) persistPendingFinalText(completedAt *float64) {
	pendingText := strings.Join(r.pendingFinalChunks, "")
	segmentStartedAt := r.pendingFinalStartedAt
	segmentOrder := r.pendingFinalOrder
	r.resetDurablePendingFinal()
	if pendingText == "" || pendingText == r.durableFinalContent {
		return
	}
	extra := map[string]any{}
	if r.outputPhaseID != "" {
		extra["output_phase_id"] = r.outputPhaseID
	}
	if r.outputSuppressed {
		extra["output_suppressed"] = true
	}
	if !isNilOrder(segmentOrder) {
		extra["output_order"] = segmentOrder
	}
	if completedAt != nil {
		extra["completed_at"] = *completedAt
	}
	for _, key := range []string{"source", "proactive_type", "proactive_target", "automation", "proactive_rec_id"} {
		if v, ok := r.params[key]; ok {
			extra[key] = v
		}
	}
	extra = r.attachReasoningContent(extra)
	extra = withHeartbeatHistoryMetadata(extra, r.params)
	extra = withWebAgentTemplateMetadata(extra, r.params, r.channelID, "chat.final", nil, r.isTeamMode)
	extra = withCrossSessionHistoryMetadata(extra, r.params)
	recordTimestamp := resolveFinalRecordTimestamp("chat.final", segmentStartedAt, extra)
	session.AppendHistoryRecord(r.sessionID, r.requestID, r.channelID,
		"assistant", pendingText, recordTimestamp, "chat.final", extra, nil, r.mode)
	r.durableFinalContent = pendingText
}

// persistPendingReasoning 把未附着到正文的推理单独落盘（事件边界/流结束）。
// Python: interface.py _persist_pending_reasoning
func (r *streamHistoryRecorder) persistPendingReasoning(memberKey string) {
	nowMs := nowUnixMillis()
	if memberKey != "" {
		startedAt, extra, ok := r.teamMembers.takePendingReasoning(memberKey)
		if !ok {
			return
		}
		extra = withWebAgentTemplateMetadata(extra, r.params, r.channelID, "chat.reasoning", nil, r.isTeamMode)
		timestamp := firstPositiveFloat(startedAt, nowMs) / 1000.0
		session.AppendHistoryRecord(r.sessionID, r.requestID, r.channelID,
			"assistant", "", timestamp, "chat.reasoning", extra, nil, r.mode)
		return
	}
	reasoningText, startedAt, updatedAt := r.consumeDurableReasoningContent()
	if strings.TrimSpace(reasoningText) == "" {
		return
	}
	extra := map[string]any{}
	if r.outputPhaseID != "" {
		extra["output_phase_id"] = r.outputPhaseID
	}
	if r.outputSuppressed {
		extra["output_suppressed"] = true
	}
	if r.pendingReasoningOrder != nil {
		extra["reasoning_output_order"] = r.pendingReasoningOrder
	}
	extra["reasoning_content"] = reasoningText
	extra["reasoning_updated_at"] = firstPositiveFloat(updatedAt, startedAt, nowMs)
	extra = withWebAgentTemplateMetadata(extra, r.params, r.channelID, "chat.reasoning", nil, r.isTeamMode)
	timestamp := firstPositiveFloat(startedAt, nowMs) / 1000.0
	session.AppendHistoryRecord(r.sessionID, r.requestID, r.channelID,
		"assistant", "", timestamp, "chat.reasoning", extra, nil, r.mode)
}

// persistTeamMemberPendingFinal 冲刷团队成员待落盘正文（memberKey="" 冲刷全部）。
// Python: interface.py _persist_team_member_pending_final
func (r *streamHistoryRecorder) persistTeamMemberPendingFinal(memberKey string, completedAt *float64) {
	if r.teamMembers == nil {
		return
	}
	var items []*pendingMemberFinal
	if memberKey == "" {
		items = r.teamMembers.takeAllPendingFinals(completedAt)
	} else if item := r.teamMembers.takePendingFinal(memberKey, completedAt); item != nil {
		items = []*pendingMemberFinal{item}
	}
	for _, item := range items {
		extra := copyMapAny(item.extra)
		recordTimestamp := resolveFinalRecordTimestamp("chat.final", item.startedAt, extra)
		session.AppendHistoryRecord(r.sessionID, r.requestID, r.channelID,
			"assistant", item.content, recordTimestamp, "chat.final", extra, nil, r.mode)
	}
}

// noteTeamMemberEvent 处理 teammate 帧：delta/reasoning 入桶，边界冲刷，final 记录。
// Python: interface.py _note_team_member_stream_event
func (r *streamHistoryRecorder) noteTeamMemberEvent(memberKey, et string, payload map[string]any, content string) bool {
	switch et {
	case "chat.delta":
		r.teamMembers.noteDelta(memberKey, content, payload)
		return false
	case "chat.reasoning":
		r.teamMembers.noteReasoning(memberKey, content, payload)
		return false
	case "chat.final":
		if content != "" {
			r.teamMembers.discardText(memberKey, content)
		} else {
			r.persistTeamMemberPendingFinal(memberKey, nil)
		}
		return true
	}
	if memberSegmentBoundaryEvents[et] {
		r.persistTeamMemberPendingFinal(memberKey, nil)
		if recommendation.UserInteractionEvents[et] {
			r.persistPendingReasoning(memberKey)
		}
	}
	return true
}

// teamMemberStreamKey 提取 teammate 帧的成员桶键（非 teammate 返回空串）。
// Python: team_member_stream_history.team_member_stream_key
func teamMemberStreamKey(payload map[string]any) string {
	role, _ := payload["role"].(string)
	if strings.ToLower(strings.TrimSpace(role)) != "teammate" {
		return ""
	}
	if memberName, _ := payload["member_name"].(string); strings.TrimSpace(memberName) != "" {
		return strings.TrimSpace(memberName)
	}
	return "teammate"
}

// segment 取/建成员桶并同步身份字段。
func (h *teamMemberStreamHistory) segment(memberKey string, payload map[string]any) *memberSegment {
	seg, ok := h.segments[memberKey]
	if !ok {
		seg = &memberSegment{identity: map[string]any{}}
		h.segments[memberKey] = seg
		h.order = append(h.order, memberKey)
	}
	for _, key := range memberIdentityKeys {
		value, exists := payload[key]
		if !exists || value == nil {
			continue
		}
		if s, isStr := value.(string); isStr && s == "" {
			continue
		}
		seg.identity[key] = value
	}
	return seg
}

// noteDelta 缓冲成员正文片段。
func (h *teamMemberStreamHistory) noteDelta(memberKey, content string, payload map[string]any) {
	seg := h.segment(memberKey, payload)
	if seg.textStartedAt == 0 {
		seg.textStartedAt = nowUnixSeconds()
		seg.textOrder = payload["output_order"]
	}
	seg.textChunks = append(seg.textChunks, content)
}

// noteReasoning 缓冲成员推理片段。
func (h *teamMemberStreamHistory) noteReasoning(memberKey, content string, payload map[string]any) {
	seg := h.segment(memberKey, payload)
	nowMs := nowUnixMillis()
	if seg.reasoningStartedAtMs == 0 {
		seg.reasoningStartedAtMs = nowMs
		seg.reasoningOrder = payload["output_order"]
	}
	seg.reasoningUpdatedAtMs = nowMs
	seg.reasoningChunks = append(seg.reasoningChunks, content)
}

// textSegmentStart 返回成员待落盘正文段的 (startedAt, order)。
func (h *teamMemberStreamHistory) textSegmentStart(memberKey string) (float64, any) {
	seg, ok := h.segments[memberKey]
	if !ok {
		return 0, nil
	}
	return seg.textStartedAt, seg.textOrder
}

// attachReasoning 把成员缓冲推理附着到 extra 并消费。
// Python: TeamMemberStreamHistory.attach_reasoning
func (h *teamMemberStreamHistory) attachReasoning(memberKey string, extra map[string]any) map[string]any {
	seg, ok := h.segments[memberKey]
	if !ok {
		return extra
	}
	reasoningText := strings.Join(seg.reasoningChunks, "")
	startedAt := seg.reasoningStartedAtMs
	updatedAt := seg.reasoningUpdatedAtMs
	order := seg.reasoningOrder
	seg.reasoningChunks = nil
	seg.reasoningStartedAtMs = 0
	seg.reasoningUpdatedAtMs = 0
	seg.reasoningOrder = nil
	if strings.TrimSpace(reasoningText) == "" {
		return extra
	}
	merged := extra
	if merged == nil {
		merged = map[string]any{}
	}
	merged["reasoning_content"] = reasoningText
	if order != nil {
		merged["reasoning_output_order"] = order
	}
	merged["reasoning_updated_at"] = firstPositiveFloat(updatedAt, startedAt, nowUnixMillis())
	return merged
}

// discardText 清空成员待落盘正文（非空 final 取代旧缓冲）。
func (h *teamMemberStreamHistory) discardText(memberKey, finalContent string) {
	seg, ok := h.segments[memberKey]
	if !ok {
		return
	}
	seg.textChunks = nil
	seg.textStartedAt = 0
	seg.textOrder = nil
	if finalContent != "" {
		seg.persistedText = finalContent
	}
}

// takePendingReasoning 取出成员独立推理（startedAtMs, extra, 是否有内容）。
func (h *teamMemberStreamHistory) takePendingReasoning(memberKey string) (float64, map[string]any, bool) {
	seg, ok := h.segments[memberKey]
	if !ok {
		return 0, nil, false
	}
	startedAt := seg.reasoningStartedAtMs
	extra := h.attachReasoning(memberKey, copyMapAny(seg.identity))
	if extra == nil {
		return 0, nil, false
	}
	if text, _ := extra["reasoning_content"].(string); text == "" {
		return 0, nil, false
	}
	return startedAt, extra, true
}

// takePendingFinal 取出成员待落盘正文（含身份与推理）。
func (h *teamMemberStreamHistory) takePendingFinal(memberKey string, completedAt *float64) *pendingMemberFinal {
	seg, ok := h.segments[memberKey]
	if !ok {
		return nil
	}
	text := strings.Join(seg.textChunks, "")
	startedAt := seg.textStartedAt
	order := seg.textOrder
	h.discardText(memberKey, "")
	if text == "" || text == seg.persistedText {
		return nil
	}
	seg.persistedText = text
	extra := copyMapAny(seg.identity)
	if _, hasRole := extra["role"]; !hasRole {
		extra["role"] = "teammate"
	}
	if !isNilOrder(order) {
		extra["output_order"] = order
	}
	if completedAt != nil {
		extra["completed_at"] = *completedAt
	}
	extra = h.attachReasoning(memberKey, extra)
	return &pendingMemberFinal{content: text, startedAt: startedAt, extra: extra}
}

// takeAllPendingFinals 取出全部成员待落盘正文（按首次出现顺序）。
func (h *teamMemberStreamHistory) takeAllPendingFinals(completedAt *float64) []*pendingMemberFinal {
	var pending []*pendingMemberFinal
	for _, memberKey := range h.order {
		if item := h.takePendingFinal(memberKey, completedAt); item != nil {
			pending = append(pending, item)
		}
	}
	return pending
}

// historyUserMediaExtra 归一 media_items 为 Python 历史形状
// （{"items": [...], "scope": "current_turn"}）。
// Python: interface.py _history_user_extra + _history_media_record
func historyUserMediaExtra(raw any) (map[string]any, bool) {
	items := asAnySlice(raw)
	if items == nil {
		return nil, false
	}
	normalized := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if rec := normalizeHistoryMediaRecord(item); rec != nil {
			normalized = append(normalized, rec)
		}
	}
	if len(normalized) == 0 {
		return nil, false
	}
	return map[string]any{"items": normalized, "scope": "current_turn"}, true
}

// normalizeHistoryMediaRecord 归一单条媒体记录。
// Python: interface.py _history_media_record
func normalizeHistoryMediaRecord(value any) map[string]any {
	item, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	path := firstHistoryMediaString(item, "path")
	url := firstHistoryMediaString(item, "url")
	if path == "" && url == "" {
		return nil
	}
	mediaType := firstHistoryMediaString(item, "type")
	if mediaType == "" {
		mediaType = "image"
	}
	filename := firstHistoryMediaString(item, "filename", "name")
	if filename == "" {
		if path != "" {
			filename = filepath.Base(path)
		} else {
			filename = "image"
		}
	}
	record := map[string]any{"type": mediaType, "filename": filename}
	if mimeType := firstHistoryMediaString(item, "mime_type", "mimeType"); mimeType != "" {
		record["mime_type"] = mimeType
	}
	if path != "" {
		record["path"] = path
	}
	if url != "" {
		record["url"] = url
	}
	for _, key := range []string{"size_bytes", "sizeBytes"} {
		if v, ok := item[key]; ok {
			if f, ok2 := floatValue(v); ok2 && f >= 0 {
				record["size_bytes"] = v
				break
			}
		}
	}
	if clientID := firstHistoryMediaString(item, "clientId", "client_id"); clientID != "" {
		record["client_id"] = clientID
	}
	return record
}

// firstHistoryMediaString 取首个非空字符串字段并去空白。
func firstHistoryMediaString(item map[string]any, keys ...string) string {
	for _, key := range keys {
		if v, ok := item[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// hasPersistableAssistantPayload 过滤空 assistant 壳记录。
// Python: session_history.py _has_persistable_assistant_payload
func hasPersistableAssistantPayload(content, eventType string, extra map[string]any) bool {
	trimmed := strings.TrimSpace(content)
	if trimmed == "HEALTH_CHECK_OK" || trimmed == "HEARTBEAT_OK" {
		return false
	}
	et := strings.TrimSpace(eventType)
	payload := extra
	if payload == nil {
		payload = map[string]any{}
	}
	if et == "chat.tool_result" {
		return isStructurallyValidToolResult(payload)
	}
	if trimmed != "" {
		return true
	}
	if s, _ := payload["reasoning_content"].(string); strings.TrimSpace(s) != "" {
		return true
	}
	if et == "context.usage" {
		_, hasWindow := payload["context_window"].(map[string]any)
		_, hasParts := payload["parts"].(map[string]any)
		return hasWindow && hasParts
	}
	if et == "chat.usage_summary" {
		if usage, ok := payload["usage"].(map[string]any); ok {
			return len(usage) > 0
		}
	}
	if et == "chat.file" && nonEmptyValue(payload["files"]) {
		return true
	}
	if et == "chat.tool_call" && (nonEmptyValue(payload["tool_call"]) || nonEmptyValue(payload["tool_calls"])) {
		return true
	}
	if nonEmptyValue(payload["error"]) || nonEmptyValue(payload["files"]) {
		return true
	}
	if nonEmptyValue(payload["tool_call"]) || nonEmptyValue(payload["tool_calls"]) {
		return true
	}
	if et == "chat.subagent_activity" {
		if _, ok := payload["subagent_activity"].(map[string]any); ok {
			return true
		}
	}
	if et == "chat.subtask_update" {
		for _, key := range []string{"subagent_id", "subagentId", "description"} {
			if s, _ := payload[key].(string); strings.TrimSpace(s) != "" {
				return true
			}
		}
		return false
	}
	if et == "chat.ask_user_question" {
		return nonEmptyList(payload["questions"])
	}
	if et == "chat.ask_user_answer" {
		return nonEmptyList(payload["answers"])
	}
	if et == "chat.llm_call_start" {
		if s, _ := payload["prompt"].(string); strings.TrimSpace(s) != "" {
			return true
		}
	}
	if et == "chat.usage_metadata" {
		return nonEmptyValue(payload["metadata"])
	}
	if et == "chat.llm_call_end" {
		return true
	}
	if strings.HasPrefix(et, "chat.") || et == "" || et == "chat.final" {
		return false
	}
	return len(payload) > 0
}

// isStructurallyValidToolResult 校验 tool_result 结构与终态字段。
// Python: session_history.py _is_structurally_valid_tool_result
func isStructurallyValidToolResult(payload map[string]any) bool {
	nestedRaw, hasNested := payload["tool_result"]
	nested, nestedIsMap := nestedRaw.(map[string]any)
	if hasNested && !nestedIsMap {
		return false
	}
	flatID, flatValid := candidateToolCallID(payload)
	nestedPayload := map[string]any{}
	if nestedIsMap {
		nestedPayload = nested
	}
	nestedID, nestedValid := candidateToolCallID(nestedPayload)
	if !flatValid || !nestedValid {
		return false
	}
	if flatID != "" && nestedID != "" && flatID != nestedID {
		return false
	}
	isComplete := func(candidate map[string]any, toolCallID string) bool {
		if toolCallID == "" {
			return false
		}
		for _, field := range toolResultTerminalFields {
			if _, ok := candidate[field]; ok {
				return true
			}
		}
		return false
	}
	if hasNested {
		return isComplete(nestedPayload, nestedID)
	}
	return isComplete(payload, flatID)
}

// candidateToolCallID 读取候选 tool_call_id（缺失合法，非法/空串不合法）。
func candidateToolCallID(candidate map[string]any) (string, bool) {
	raw, exists := candidate["tool_call_id"]
	if !exists {
		return "", true
	}
	s, ok := raw.(string)
	if !ok || strings.TrimSpace(s) == "" {
		return "", false
	}
	return strings.TrimSpace(s), true
}

// resolveFinalRecordTimestamp chat.final 用气泡出现时刻，completed_at 另存。
// Python: session_history.py resolve_final_record_timestamp
func resolveFinalRecordTimestamp(eventType string, segmentStartedAt float64, extra map[string]any) float64 {
	completedAt := nowUnixSeconds()
	if eventType == "chat.llm_call_start" || eventType == "chat.usage_metadata" {
		if extra != nil {
			if startTS, ok := floatValue(extra["llm_start_ts"]); ok && startTS > 0 && startTS <= completedAt {
				return startTS
			}
		}
		return completedAt
	}
	if eventType != "chat.final" || segmentStartedAt <= 0 {
		return completedAt
	}
	if segmentStartedAt >= completedAt {
		return completedAt
	}
	if extra != nil {
		if _, exists := extra["completed_at"]; !exists {
			extra["completed_at"] = completedAt
		}
	}
	return segmentStartedAt
}

// withHeartbeatHistoryMetadata 把 Heartbeat 自动轮 automation 标记写入 metadata。
// Python: interface.py _with_heartbeat_history_metadata
func withHeartbeatHistoryMetadata(extra map[string]any, params map[string]any) map[string]any {
	if extra == nil {
		extra = map[string]any{}
	}
	if params == nil {
		return extra
	}
	automation, ok := params["automation"].(map[string]any)
	if !ok {
		return extra
	}
	if kind, _ := automation["kind"].(string); kind != "heartbeat" {
		return extra
	}
	metadata, _ := extra["metadata"].(map[string]any)
	if metadata == nil {
		metadata = map[string]any{}
	} else {
		metadata = copyMapAny(metadata)
	}
	metadata["automation"] = automation
	extra["metadata"] = metadata
	return extra
}

// withWebAgentTemplateMetadata 附加 Web 单 Agent 回合选中的 agent_template_name。
// Python: interface.py _with_web_agent_template_metadata
func withWebAgentTemplateMetadata(
	extra map[string]any, params map[string]any, channelID, eventType string,
	payload map[string]any, isTeam bool,
) map[string]any {
	if extra == nil {
		extra = map[string]any{}
	}
	switch eventType {
	case "chat.delta", "chat.final", "chat.reasoning", "chat.tool_call":
	default:
		return extra
	}
	source, _ := payload["source"].(string)
	if truthyAny(payload["slash_command"]) || source == "proactive_recommendation" || source == "session_task_summary" {
		return extra
	}
	paramSource, _ := params["source"].(string)
	if truthyAny(params["slash_command"]) || paramSource == "proactive_recommendation" || paramSource == "session_task_summary" {
		return extra
	}
	for _, candidate := range []map[string]any{payload, params} {
		if candidate == nil {
			continue
		}
		if automation, ok := candidate["automation"].(map[string]any); ok {
			if kind, _ := automation["kind"].(string); kind == "heartbeat" {
				return extra
			}
		}
	}
	name := webAgentTemplateName(params, channelID, isTeam)
	if name != "" {
		extra["agent_template_name"] = name
	}
	return extra
}

// webAgentTemplateName 解析 Web 单 Agent 回合的 agent_template_name。
func webAgentTemplateName(params map[string]any, channelID string, isTeam bool) string {
	if strings.ToLower(strings.TrimSpace(channelID)) != "web" {
		return ""
	}
	if params == nil {
		return ""
	}
	mode, _ := params["mode"].(string)
	if strings.ToLower(strings.TrimSpace(mode)) == "auto_harness" || isTeam {
		return ""
	}
	raw, ok := params["agent_template_name"].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(raw)
}

// withCrossSessionHistoryMetadata 透传跨会话来源元数据到 assistant 历史记录。
// Python: gateway/common/session_message.py with_cross_session_history_metadata
func withCrossSessionHistoryMetadata(extra map[string]any, params map[string]any) map[string]any {
	if extra == nil {
		extra = map[string]any{}
	}
	marker, ok := params[schema.CrossSessionInternalKey].(map[string]any)
	if !ok {
		return extra
	}
	crossSession := map[string]any{}
	for _, key := range crossSessionHistoryFields {
		if v, exists := marker[key]; exists {
			crossSession[key] = v
		}
	}
	extra["message_origin"] = "cross_session_agent"
	extra["cross_session"] = crossSession
	if messageID, _ := crossSession["message_id"].(string); strings.TrimSpace(messageID) != "" {
		extra["session_message_id"] = strings.TrimSpace(messageID)
	}
	return extra
}

// appliedInputIDsOf 归一 applied_input_ids（[]string / []any / 单 string）。
func appliedInputIDsOf(raw any) []string {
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

// asAnySlice 把 []any / []map[string]any 归一为 []any。
func asAnySlice(raw any) []any {
	switch v := raw.(type) {
	case []any:
		return v
	case []map[string]any:
		out := make([]any, 0, len(v))
		for _, item := range v {
			out = append(out, item)
		}
		return out
	}
	return nil
}

// copyMapAny 浅拷贝 map（nil 返回空 map）。
func copyMapAny(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// truthyAny 判断动态值是否为真（非 nil/空串/false/0/空集合）。
func truthyAny(v any) bool {
	switch val := v.(type) {
	case nil:
		return false
	case bool:
		return val
	case string:
		return val != ""
	case float64:
		return val != 0
	case int:
		return val != 0
	case int64:
		return val != 0
	default:
		return true
	}
}

// floatValue 尝试把数值转 float64。
func floatValue(v any) (float64, bool) {
	switch val := v.(type) {
	case float64:
		return val, true
	case float32:
		return float64(val), true
	case int:
		return float64(val), true
	case int64:
		return float64(val), true
	case int32:
		return float64(val), true
	default:
		return 0, false
	}
}

// nonEmptyValue 判断值是否非空（nil/空串/false/空集合为假）。
func nonEmptyValue(v any) bool {
	switch val := v.(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(val) != ""
	case []any:
		return len(val) > 0
	case []string:
		return len(val) > 0
	case []map[string]any:
		return len(val) > 0
	case map[string]any:
		return len(val) > 0
	default:
		return truthyAny(v)
	}
}

// nonEmptyList 判断是否为非空列表（[]any/[]string/[]map）。
func nonEmptyList(v any) bool {
	switch val := v.(type) {
	case []any:
		return len(val) > 0
	case []string:
		return len(val) > 0
	case []map[string]any:
		return len(val) > 0
	default:
		return false
	}
}

// isNilOrder 判断 output_order 是否为空。
func isNilOrder(v any) bool {
	if v == nil {
		return true
	}
	if m, ok := v.(map[string]any); ok && len(m) == 0 {
		return true
	}
	return false
}

// firstPositiveFloat 返回首个 >0 的浮点值，否则返回最后一个值。
func firstPositiveFloat(values ...float64) float64 {
	for _, v := range values {
		if v > 0 {
			return v
		}
	}
	if len(values) > 0 {
		return values[len(values)-1]
	}
	return 0
}

// nowUnixSeconds 当前 Unix 秒（浮点）。
func nowUnixSeconds() float64 {
	return float64(time.Now().UnixNano()) / 1e9
}

// nowUnixMillis 当前 Unix 毫秒（浮点）。
func nowUnixMillis() float64 {
	return float64(time.Now().UnixNano()) / 1e6
}
