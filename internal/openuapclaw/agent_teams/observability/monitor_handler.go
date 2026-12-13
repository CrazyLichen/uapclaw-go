package observability

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/utils"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/schema/events"
)

// ──────────────────────────── 结构体 ────────────────────────────

// OtelTeamMonitorHandler 消费 TeamAgent EventMessage 事件流的 OTel handler。
// Python: OtelTeamMonitorHandler (monitor_handler.py)
//
// 通过 TeamAgent.add_event_listener 注册，将团队/任务事件转换为 OTel span。
// mu 保护 teamSpans / taskSpans map 的并发访问（Python asyncio 单线程无此问题，Go 需要）。
type OtelTeamMonitorHandler struct {
	// mu 保护 teamSpans / taskSpans 的并发读写
	mu sync.RWMutex
	// config 当前可观测性配置
	config *ObservabilityConfig
	// injectedTracer 可选显式注入的 tracer（测试用）
	injectedTracer trace.Tracer
	// teamSpans 活跃的 team span（key=teamName）
	teamSpans map[string]trace.Span
	// taskSpans 活跃的 task span（key=taskID）
	taskSpans map[string]trace.Span
}

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// taskOpenTypes 任务开启事件类型集合
	// Python: _TASK_OPEN_TYPES = frozenset({TeamEvent.TASK_CREATED})
	taskOpenTypes = map[string]bool{
		events.TeamEventTaskCreated: true,
	}
	// taskCloseTypes 任务关闭事件类型集合
	// Python: _TASK_CLOSE_TYPES
	taskCloseTypes = map[string]bool{
		events.TeamEventTaskCompleted: true,
		events.TeamEventTaskCancelled: true,
		events.TeamEventTaskUnblocked: true,
	}
	// memberTypes 成员事件类型集合
	// Python: _MEMBER_TYPES
	memberTypes = map[string]bool{
		events.TeamEventMemberSpawned:          true,
		events.TeamEventMemberRestarted:        true,
		events.TeamEventMemberStatusChanged:    true,
		events.TeamEventMemberExecutionChanged: true,
		events.TeamEventMemberShutdown:         true,
		events.TeamEventMemberCanceled:         true,
	}
	// messageTypes 消息事件类型集合
	// Python: _MESSAGE_TYPES
	messageTypes = map[string]bool{
		events.TeamEventMessage:   true,
		events.TeamEventBroadcast: true,
	}
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewOtelTeamMonitorHandler 创建 OtelTeamMonitorHandler。
// Python: OtelTeamMonitorHandler(config, tracer=...)
func NewOtelTeamMonitorHandler(config *ObservabilityConfig, tracer trace.Tracer) *OtelTeamMonitorHandler {
	return &OtelTeamMonitorHandler{
		config:         config,
		injectedTracer: tracer,
		teamSpans:      make(map[string]trace.Span),
		taskSpans:      make(map[string]trace.Span),
	}
}

// HandleEvent 事件分发入口。
// Python: OtelTeamMonitorHandler.__call__(self, event: EventMessage)
// 签名对齐 messager.MessagerHandler，9.55 回填时可直接传入 AddEventListener。
func (h *OtelTeamMonitorHandler) HandleEvent(ctx context.Context, event *events.EventMessage) error {
	defer func() {
		if r := recover(); r != nil {
			logger.Warn(logComponent).Any("error", r).Str("event_type", event.EventType).
				Msg("OTel monitor handler error")
		}
	}()

	etype := event.EventType
	payload := event.Payload
	if payload == nil {
		payload = make(map[string]any)
	}
	teamName := utils.StrVal(payload["team_name"])

	switch {
	case etype == events.TeamEventCreated:
		h.openTeamSpan(ctx, teamName, payload)
	case etype == events.TeamEventCleaned:
		h.closeTeamSpan(teamName)
	case etype == events.TeamEventStandby:
		h.recordTeamEvent(teamName, etype, map[string]any{ATEventType: etype})
	case taskOpenTypes[etype]:
		h.openTaskSpan(ctx, teamName, payload)
	case taskCloseTypes[etype]:
		h.closeTaskSpan(payload, etype)
	case etype == events.TeamEventTaskUpdated || etype == events.TeamEventTaskClaimed:
		h.recordTaskEvent(payload, etype)
	case memberTypes[etype]:
		h.recordMemberEvent(teamName, payload, etype)
	case messageTypes[etype]:
		h.recordMessageEvent(teamName, payload, etype)
	}
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// tracer 解析 tracer。
func (h *OtelTeamMonitorHandler) tracer() trace.Tracer {
	if h.injectedTracer != nil {
		return h.injectedTracer
	}
	return GetTracer("openjiuwen.agent_teams.observability.monitor")
}

// openTeamSpan 打开长生命周期的 team root span。
// Python: _open_team_span(team_name, payload)
func (h *OtelTeamMonitorHandler) openTeamSpan(ctx context.Context, teamName string, payload map[string]any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, exists := h.teamSpans[teamName]; exists {
		return
	}
	// Python: span = self._tracer().start_span(name=f"team.{team_name}", kind=SpanKind.INTERNAL)
	_, span := h.tracer().Start(ctx, "team."+teamName, trace.WithSpanKind(trace.SpanKindInternal))
	span.SetAttributes(
		attribute.String(ATTeamName, teamName),
		attribute.String(ATTeamDisplayName, utils.StrValDefault(payload["display_name"], teamName)),
		attribute.String(ATEventType, events.TeamEventCreated),
	)
	if leader := utils.StrVal(payload["leader_member_name"]); leader != "" {
		span.SetAttributes(attribute.String(ATTeamLeader, leader))
	}
	h.teamSpans[teamName] = span
	// 22.3 W4：同步进包级 team span 注册表（Python span_context.py set_team_span），
	// TeamObservabilityRail 的 leader 回填经 GetTeamSpan 解析。
	SetTeamSpan(teamName, span)
}

// closeTeamSpan 关闭 team root span。
// Python: _close_team_span(team_name)
func (h *OtelTeamMonitorHandler) closeTeamSpan(teamName string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	span, ok := h.teamSpans[teamName]
	if !ok {
		return
	}
	span.SetStatus(codes.Ok, "")
	span.End()
	delete(h.teamSpans, teamName)
	RemoveTeamSpan(teamName)
}

// recordTeamEvent 在 team span 上记录事件。
// Python: _record_team_event(team_name, name, attrs)
func (h *OtelTeamMonitorHandler) recordTeamEvent(teamName string, name string, attrs map[string]any) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	span, ok := h.teamSpans[teamName]
	if !ok {
		return
	}
	span.AddEvent(name, trace.WithAttributes(mapToAttributes(attrs)...))
}

// openTaskSpan 打开 per-task span。
// Python: _open_task_span(team_name, payload)
func (h *OtelTeamMonitorHandler) openTaskSpan(ctx context.Context, teamName string, payload map[string]any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	taskID := utils.StrVal(payload["task_id"])
	if taskID == "" {
		return
	}
	if _, exists := h.taskSpans[taskID]; exists {
		return
	}
	_, span := h.tracer().Start(ctx, "task."+taskID, trace.WithSpanKind(trace.SpanKindInternal))
	span.SetAttributes(attribute.String(ATTaskID, taskID))
	if teamName != "" {
		span.SetAttributes(attribute.String(ATTeamName, teamName))
	}
	if status := utils.StrVal(payload["status"]); status != "" {
		span.SetAttributes(attribute.String(ATTaskStatus, status))
	}
	assignee := utils.StrVal(payload["assignee"])
	if assignee == "" {
		assignee = utils.StrVal(payload["member_name"])
	}
	if assignee != "" {
		span.SetAttributes(attribute.String(ATTaskAssignee, assignee))
	}
	h.taskSpans[taskID] = span
}

// closeTaskSpan 关闭 task span。
// Python: _close_task_span(payload, etype)
func (h *OtelTeamMonitorHandler) closeTaskSpan(payload map[string]any, etype string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	taskID := utils.StrVal(payload["task_id"])
	span, ok := h.taskSpans[taskID]
	if !ok {
		return
	}
	// Python: span.set_attribute(AT_TASK_STATUS, etype.replace("task_", ""))
	span.SetAttributes(attribute.String(ATTaskStatus, strings.TrimPrefix(etype, "task_")))
	span.SetStatus(codes.Ok, "")
	span.End()
	delete(h.taskSpans, taskID)
}

// CloseAllSpans 结束所有仍未关闭的 team/task span（退出时调用）。
// 未 End 的 span 不会被 BatchSpanProcessor 导出，进程退出即丢失；正常收尾的团队
// 会收到 CLEANED/任务终态事件，但异常退出、热重载或事件缺失时会留下悬挂 span。
// 此处统一以 ERROR 状态收口，明确标注"非正常结束"，避免冒充成功。
// Python: 无对应实现（shutdown 时直接丢弃 handler）
func (h *OtelTeamMonitorHandler) CloseAllSpans() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for teamName, span := range h.teamSpans {
		span.SetStatus(codes.Error, "closed at shutdown")
		span.End()
		delete(h.teamSpans, teamName)
	}
	for taskID, span := range h.taskSpans {
		span.SetStatus(codes.Error, "closed at shutdown")
		span.End()
		delete(h.taskSpans, taskID)
	}
}

// recordTaskEvent 在 task span 上记录事件。
// Python: _record_task_event(payload, etype)
func (h *OtelTeamMonitorHandler) recordTaskEvent(payload map[string]any, etype string) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	taskID := utils.StrVal(payload["task_id"])
	span, ok := h.taskSpans[taskID]
	if !ok {
		return
	}
	attrs := map[string]any{ATEventType: etype, ATTaskID: taskID}
	if member := utils.StrVal(payload["member_name"]); member != "" {
		attrs[ATTaskAssignee] = member
	}
	span.AddEvent(etype, trace.WithAttributes(mapToAttributes(attrs)...))
}

// recordMemberEvent 在 team span 上记录 member 事件。
// Python: _record_member_event(team_name, payload, etype)
func (h *OtelTeamMonitorHandler) recordMemberEvent(teamName string, payload map[string]any, etype string) {
	attrs := map[string]any{
		ATEventType:  etype,
		ATMemberName: utils.StrVal(payload["member_name"]),
	}
	if _, ok := payload["old_status"]; ok {
		attrs[ATMemberStatusOld] = utils.StrVal(payload["old_status"])
	}
	if _, ok := payload["new_status"]; ok {
		attrs[ATMemberStatusNew] = utils.StrVal(payload["new_status"])
	}
	if _, ok := payload["reason"]; ok {
		attrs[ATMemberRestartReason] = utils.StrVal(payload["reason"])
	}
	if rc, ok := payload["restart_count"]; ok {
		attrs[ATMemberRestartCount] = toInt(rc)
	}
	if f, ok := payload["force"]; ok {
		attrs[ATMemberShutdownForce] = toBool(f)
	}
	h.recordTeamEvent(teamName, etype, attrs)
}

// recordMessageEvent 在 team span 上记录 message/broadcast 事件。
// Python: _record_message_event(team_name, payload, etype)
func (h *OtelTeamMonitorHandler) recordMessageEvent(teamName string, payload map[string]any, etype string) {
	attrs := map[string]any{
		ATEventType:        etype,
		ATMessageID:        utils.StrVal(payload["message_id"]),
		ATMessageFrom:      utils.StrVal(payload["from_member_name"]),
		ATMessageTo:        utils.StrVal(payload["to_member_name"]),
		ATMessageBroadcast: etype == events.TeamEventBroadcast,
	}
	h.recordTeamEvent(teamName, etype, attrs)
}

// toInt 将 any 转换为 int。
func toInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return 0
	}
}

// toBool 将 any 转换为 bool。
func toBool(v any) bool {
	switch b := v.(type) {
	case bool:
		return b
	default:
		return false
	}
}

// mapToAttributes 将 map[string]any 转换为 []attribute.KeyValue。
func mapToAttributes(m map[string]any) []attribute.KeyValue {
	attrs := make([]attribute.KeyValue, 0, len(m))
	for k, v := range m {
		switch val := v.(type) {
		case string:
			attrs = append(attrs, attribute.String(k, val))
		case int:
			attrs = append(attrs, attribute.Int(k, val))
		case int64:
			attrs = append(attrs, attribute.Int64(k, val))
		case float64:
			attrs = append(attrs, attribute.Float64(k, val))
		case bool:
			attrs = append(attrs, attribute.Bool(k, val))
		default:
			attrs = append(attrs, attribute.String(k, fmt.Sprintf("%v", v)))
		}
	}
	return attrs
}
