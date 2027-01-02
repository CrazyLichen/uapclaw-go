package subagent_runtime

import (
	"context"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SubagentUpdatedPayloadParams build_subagent_updated_payload 的入参集合
// （对应 Python 关键字参数）。
type SubagentUpdatedPayloadParams struct {
	// SubagentID 子代理标识
	SubagentID string
	// SubagentType 子代理类型
	SubagentType string
	// DisplayName 展示名称
	DisplayName string
	// Role 角色描述
	Role string
	// ParentSessionID 父会话标识
	ParentSessionID string
	// TaskDescription 任务描述
	TaskDescription string
	// CreatedAtMs 创建时间（Unix 毫秒）
	CreatedAtMs float64
	// UpdatedAtMs 更新时间（Unix 毫秒）
	UpdatedAtMs float64
	// ClosedAtMs 关闭时间（Unix 毫秒）
	ClosedAtMs *float64
	// Status 状态快照
	Status SubagentStatus
	// Revision 状态修订号
	Revision int
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// SubagentUpdatedEventType 状态更新事件类型
	// Python: SUBAGENT_UPDATED_EVENT_TYPE (status_events.py:21)
	SubagentUpdatedEventType = "subagent_updated"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// parentEndedCloseReasons 归一为 parent_ended 的关闭原因集合。
// Python: _PARENT_ENDED_CLOSE_REASONS (status_events.py:23)
var parentEndedCloseReasons = map[string]struct{}{
	"parent_ended":     {},
	"stream_cancelled": {},
	"aborted":          {},
	"rail_uninit":      {},
	"spawn_failed":     {},
	"test_cleanup":     {},
}

// ──────────────────────────── 导出函数 ────────────────────────────

// ResolveTurnOutcome 将内部状态映射为持久化轮次结果（SubagentTurn.closed_reason）。
// Python: resolve_turn_outcome (status_events.py:35)
func ResolveTurnOutcome(status SubagentStatus) *string {
	var out string
	switch status.Kind {
	case SubagentStatusCompleted:
		out = "completed"
	case SubagentStatusInterrupted:
		out = "cancelled"
	case SubagentStatusErrored:
		out = "failed"
	default:
		return nil
	}
	return &out
}

// MapStatusToView 将内部状态映射为外部视图字段。
// Python: map_status_to_view (status_events.py:46)
func MapStatusToView(status SubagentStatus) map[string]any {
	switch status.Kind {
	case SubagentStatusPendingInit, SubagentStatusRunning:
		return map[string]any{
			"status":        "running",
			"turn_outcome":  nil,
			"closed_reason": nil,
			"error":         nil,
		}
	case SubagentStatusCompleted:
		return map[string]any{
			"status":        "idle",
			"turn_outcome":  "completed",
			"closed_reason": nil,
			"error":         nil,
		}
	case SubagentStatusInterrupted:
		return map[string]any{
			"status":        "idle",
			"turn_outcome":  "cancelled",
			"closed_reason": nil,
			"error":         nil,
		}
	case SubagentStatusErrored:
		code := "ERROR"
		if status.ErrorCode != nil && *status.ErrorCode != "" {
			code = *status.ErrorCode
		}
		message := code
		if status.Message != nil && *status.Message != "" {
			message = *status.Message
		}
		return map[string]any{
			"status":        "idle",
			"turn_outcome":  "failed",
			"closed_reason": nil,
			"error":         map[string]any{"code": code, "message": message},
		}
	case SubagentStatusClosed:
		reason := "manual"
		if status.CloseReason != nil && *status.CloseReason != "" {
			reason = *status.CloseReason
		}
		return map[string]any{
			"status":        "closed",
			"turn_outcome":  nil,
			"closed_reason": normalizeCloseReason(reason),
			"error":         nil,
		}
	case SubagentStatusNotFound:
		return map[string]any{
			"status":        "closed",
			"turn_outcome":  nil,
			"closed_reason": "manual",
			"error":         nil,
		}
	}
	return map[string]any{
		"status":        "running",
		"turn_outcome":  nil,
		"closed_reason": nil,
		"error":         nil,
	}
}

// IsTurnFinished 状态是否为本轮终态（归档并发射）。
// Python: is_turn_finished (status_events.py:101)
func IsTurnFinished(status SubagentStatus) bool {
	switch status.Kind {
	case SubagentStatusCompleted, SubagentStatusInterrupted, SubagentStatusErrored, SubagentStatusClosed:
		return true
	}
	return false
}

// IsInstanceClosed 实例是否已关闭（非仅空闲）。
// Python: is_instance_closed (status_events.py:111)
func IsInstanceClosed(status SubagentStatus) bool {
	switch status.Kind {
	case SubagentStatusClosed, SubagentStatusNotFound:
		return true
	}
	return false
}

// IsExternallyClosed 是否外部关闭（当前与实例关闭等价）。
// Python: is_externally_closed (status_events.py:119)
func IsExternallyClosed(status SubagentStatus) bool {
	return IsInstanceClosed(status)
}

// BuildSubagentUpdatedPayload 构建外部状态更新载荷。
// Python: build_subagent_updated_payload (status_events.py:155)
func BuildSubagentUpdatedPayload(p SubagentUpdatedPayloadParams) map[string]any {
	view := MapStatusToView(p.Status)
	lifecycle := lifecycleFields(view)
	var closedAt any
	if view["status"] == "closed" && p.ClosedAtMs != nil {
		closedAt = *p.ClosedAtMs
	}
	payload := map[string]any{
		"subagent_id":       p.SubagentID,
		"sub_session_id":    p.SubagentID,
		"parent_session_id": p.ParentSessionID,
		"subagent_type":     p.SubagentType,
		"display_name":      p.DisplayName,
		"role":              p.Role,
		"task_description":  p.TaskDescription,
		"status":            view["status"],
		"turn_outcome":      view["turn_outcome"],
		"closed_at":         closedAt,
		"closed_reason":     view["closed_reason"],
		"error":             view["error"],
		"created_at":        p.CreatedAtMs,
		"updated_at":        p.UpdatedAtMs,
		"revision":          p.Revision,
	}
	for k, v := range lifecycle {
		payload[k] = v
	}
	return payload
}

// EmitSubagentUpdated 将一条子代理状态更新写入父会话流；失败仅告警。
// Python: emit_subagent_updated (status_events.py:192)
func EmitSubagentUpdated(ctx context.Context, session StreamWriter, projection map[string]any) {
	if session == nil {
		return
	}
	err := session.WriteStream(ctx, stream.OutputSchema{
		Type:    SubagentUpdatedEventType,
		Index:   0,
		Payload: map[string]any{"subagent_updated": projection},
	})
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("subagent_updated emit failed")
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// lifecycleFields 根据外部状态计算 lifecycle/can_send_input/needs_resume。
func lifecycleFields(view map[string]any) map[string]any {
	externalStatus, _ := view["status"].(string)
	switch externalStatus {
	case "closed":
		return map[string]any{"lifecycle": "closed", "can_send_input": false, "needs_resume": true}
	case "idle":
		return map[string]any{"lifecycle": "live", "can_send_input": true, "needs_resume": false}
	default:
		return map[string]any{"lifecycle": "live", "can_send_input": false, "needs_resume": false}
	}
}

// normalizeCloseReason 归一关闭原因（未知原因统一归为 parent_ended）。
// Python: _normalize_close_reason (status_events.py:145)
func normalizeCloseReason(reason string) string {
	if reason == "manual" {
		return "manual"
	}
	if reason == "evicted" {
		return "evicted"
	}
	return "parent_ended"
}
