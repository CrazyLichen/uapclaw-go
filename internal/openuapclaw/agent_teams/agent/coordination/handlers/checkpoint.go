package handlers

import (
	"context"
	"math"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	agentteams "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams"
	types "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/agent/coordination/types"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/schema/events"
)

// ──────────────────────────── 结构体 ────────────────────────────

// CheckpointHandler 把成员创建的命名 checkpoint 通告投递进 leader 上下文。
//
// 成员存快照后发布 CHECKPOINT_CREATED 事件（专用 event_key，无 fan-out
// overlap），leader 在此把快照名渲染为框架 <team-event kind="checkpoint">
// 并附 announcement-only 注记。事件——而非 send_message——是刻意选择的投递
// 通道：成员的邮箱消息带 reply hint，可能引诱 leader 回答、污染其上下文；
// announcement-only 框架事件是纯信息性的、明确要求不回复。协调层在此不做
// 任何决策——它只为 fork 协作（list_checkpoints / fork="<name>"）转发名字。
//
// EVENT_METHOD_MAP 事件到方法映射：
//   - checkpoint_created → OnCheckpointCreated
//
// Python: CheckpointHandler (handlers/checkpoint.py:29-66)
type CheckpointHandler struct {
	BaseCoordinationHandler
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewCheckpointHandler 创建 CheckpointHandler 实例。
// Python: CheckpointHandler.__init__
func NewCheckpointHandler(
	host types.DispatcherHost,
	bp types.DispatcherBlueprint,
	inf types.DispatcherInfra,
	pollCtrl types.PollController,
) *CheckpointHandler {
	return &CheckpointHandler{
		BaseCoordinationHandler: NewBaseCoordinationHandler(host, bp, inf, pollCtrl),
	}
}

// GetCallbacks 返回 event_key → 回调方法注册表（1 项）。
// Python: CheckpointHandler.EVENT_METHOD_MAP = {CHECKPOINT_CREATED: on_checkpoint_created}
func (h *CheckpointHandler) GetCallbacks() map[string]types.EventCallbackFunc {
	return map[string]types.EventCallbackFunc{
		events.TeamEventCheckpointCreated: h.OnCheckpointCreated,
	}
}

// OnCheckpointCreated 渲染快照名并投递为 announcement。
// 仅 leader 处理；payload 解码失败 debug 返回。
// 追加投递（use_steer=False）：名字是信息性的，不打断 leader 当前轮，
// announcement-only 注记明确不要求回复。
// Python: on_checkpoint_created (handlers/checkpoint.py:36-66)
func (h *CheckpointHandler) OnCheckpointCreated(ctx context.Context, event types.CoordinationEvent) {
	// Python: if self._blueprint.role != TeamRole.LEADER: return
	if h.blueprint.Role() != schema.TeamRoleLeader {
		return
	}
	if event.IsInner() || event.Transport == nil {
		return
	}
	// Python: payload = event.get_payload()（pydantic CheckpointCreatedEvent 校验：
	// name/message_count 必填、team_name 基类必填、description 默认 ""；失败
	// 进 except → debug 日志直接 return，不投递）
	em := event.Transport
	payload, ok := decodeCheckpointCreatedPayload(em.Payload)
	if !ok {
		logger.Debug(logComponent).Msg("checkpoint_created payload decode failed")
		return
	}
	name := payload.Name
	memberName := payload.MemberName
	count := payload.MessageCount
	description := payload.Description

	// Python: body = t("checkpoint.created_body", name=..., member=..., count=..., description=...)
	descriptionSuffix := ""
	if description != "" {
		descriptionSuffix = " (" + description + ")"
	}
	body, err := agentteams.T("checkpoint.created_body", map[string]any{
		"name":        name,
		"member":      memberName,
		"count":       count,
		"description": descriptionSuffix,
	})
	if err != nil {
		logger.Debug(logComponent).Err(err).Msg("checkpoint_created body render failed")
		return
	}
	// Python: note_text = t("checkpoint.created_note")
	noteText, _ := agentteams.T("checkpoint.created_note", nil)
	// Python: render_event(kind="checkpoint", body=..., note_kind="announcement-only", note_text=...)
	content := agentteams.RenderEvent("checkpoint", body, agentteams.EventOptions{
		NoteKind: "announcement-only",
		NoteText: noteText,
	})
	// Python: deliver_input(..., use_steer=False)
	if err := h.round.DeliverInput(ctx, content, false, nil); err != nil {
		logger.Warn(logComponent).Err(err).
			Str("checkpoint", name).
			Msg("checkpoint_created announcement delivery failed")
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// decodeCheckpointCreatedPayload 按 CheckpointCreatedEvent schema 校验并解码
// payload：team_name/name/message_count 必填，description 缺省 ""，
// member_name 可选；任一形态不符返回 false（对应 pydantic 校验失败）。
// Python: EventMessage.get_payload → CheckpointCreatedEvent.model_validate
// (events.py:829-841, :193-200, :287-299)
func decodeCheckpointCreatedPayload(payload map[string]any) (events.CheckpointCreatedEvent, bool) {
	teamName, ok := payload["team_name"].(string)
	if !ok {
		return events.CheckpointCreatedEvent{}, false
	}
	name, ok := payload["name"].(string)
	if !ok || name == "" {
		return events.CheckpointCreatedEvent{}, false
	}
	var memberName string
	if rawMember, exists := payload["member_name"]; exists && rawMember != nil {
		member, ok := rawMember.(string)
		if !ok {
			return events.CheckpointCreatedEvent{}, false
		}
		memberName = member
	}
	rawCount, exists := payload["message_count"]
	if !exists {
		return events.CheckpointCreatedEvent{}, false
	}
	count, ok := checkpointPayloadInt(rawCount)
	if !ok {
		return events.CheckpointCreatedEvent{}, false
	}
	description := ""
	if rawDesc, exists := payload["description"]; exists {
		desc, ok := rawDesc.(string)
		if !ok {
			return events.CheckpointCreatedEvent{}, false
		}
		description = desc
	}
	return events.CheckpointCreatedEvent{
		BaseEventMessage: events.BaseEventMessage{
			TeamName:   teamName,
			MemberName: memberName,
		},
		Name:         name,
		MessageCount: count,
		Description:  description,
	}, true
}

// checkpointPayloadInt 校验 message_count 整数形态：进程内 int 与 JSON
// 往返得到的整值 float64 均接受，非整数/其余类型拒绝。
func checkpointPayloadInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int8:
		return int(n), true
	case int16:
		return int(n), true
	case int32:
		return int(n), true
	case int64:
		return int(n), true
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || n != math.Trunc(n) {
			return 0, false
		}
		return int(n), true
	default:
		return 0, false
	}
}
