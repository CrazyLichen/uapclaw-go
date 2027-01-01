package evolution

import (
	"context"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/checkpointing"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/experience"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
) // ──────────────────────────── 结构体 ────────────────────────────

// ApprovalManager 审批管理器窄接口。
// ExperienceManager 隐式满足此接口：
//   - ApproveRequest(ctx, requestID) → (ExperienceApplyResult, error) ✅
//   - RejectRequest(ctx, requestID) → (ExperienceApplyResult, error) ✅
type ApprovalManager interface {
	// ApproveRequest 持久化或应用一个暂存的审批请求。
	// approvedRecordIDs：部分批准集（variadic 空参 = Python None 语义，
	// all-or-nothing；15.24d 对齐 Python approve_record 的 approved_record_ids 转发）。
	ApproveRequest(ctx context.Context, requestID string, approvedRecordIDs ...string) (experience.ExperienceApplyResult, error)
	// RejectRequest 拒绝一个暂存的审批请求。
	RejectRequest(ctx context.Context, requestID string) (experience.ExperienceApplyResult, error)
}

// EvolutionHostEventMeta 演化事件元数据，携带于 OutputSchema.Payload["_evolution_meta"] 中。
type EvolutionHostEventMeta struct {
	// EventKind 事件类型
	EventKind EvolutionEventKind
	// RailKind 轨道类型（可选）
	RailKind *string
	// Stage 阶段（可选）
	Stage *string
	// SkillName 技能名称（可选）
	SkillName *string
	// RequestID 请求标识（可选）
	RequestID *string
	// SignalType 信号类型（可选）
	SignalType *string
	// Source 来源（可选）
	Source *string
	// Status 状态（可选）
	Status *string
}

// TTSEPreparedInput TTSERail 异步演化捕获的脱离输入。
// 24.5b D-24.5b-9：Python snapshot 为动态 dict；Go 基类 snapshot 强类型，
// 需承载 capabilities/task_query/tool_calls/score 等 TTSE 捕获字段（其他 rail 为 nil）。
type TTSEPreparedInput struct {
	// Trajectory 本轮轨迹
	Trajectory *trajectory.Trajectory
	// Messages 本轮 clean-window 消息（深拷贝）
	Messages []map[string]any
	// Capabilities 能力枚举文本
	Capabilities string
	// TaskQuery 任务 query
	TaskQuery string
	// InvokeToolCalls 本轮工具调用次数
	InvokeToolCalls int
	// TaskID 任务标识（可选）
	TaskID string
	// DimScores 维度分（可选）
	DimScores map[string]any
	// Score 显式任务分（可选）
	Score *float64
}

// EvolutionSnapshot 异步演化快照，在回调上下文仍活跃时捕获。
// ContextEvolveFacts 一次任务结束时的脱离快照事实（Python _ContextEvolvePreparedInput.facts 类型化）。
// Python: context_evolve_rail.py _build_facts/_ContextEvolvePreparedInput
type ContextEvolveFacts struct {
	// TaskID 本次任务唯一标识
	TaskID string
	// Query 捕获的任务 query
	Query string
	// Outcome 归一化后的任务结果（Success/Failure/Unknown/自定义状态）
	Outcome string
	// EvolutionContext 检索阶段携带的算法私有上下文（如 selected_tip_ids）
	EvolutionContext map[string]any
	// invokeState 同 invoke 的读侧状态指针（后台演进成功后原地失效缓存，
	// 对齐 Python ContextVar 在后台任务中继承同一状态对象的语义）
	invokeState *contextEvolveInvokeState
}

// EvolutionSnapshot 一次演进任务所需的输入快照：对话轨迹、消息与技能/会话上下文。
type EvolutionSnapshot struct {
	// Trajectory 对话轨迹
	Trajectory *trajectory.Trajectory
	// Messages 消息列表
	Messages []map[string]any
	// SkillName 技能名称（可选）
	SkillName *string
	// PresentedEntries 评估状态条目（可选，用于异步演进后消费）
	// 对齐 Python: snapshot["presented_entries"]
	PresentedEntries []experience.PresentedRecordEntry
	// SessionID 会话标识（可选）
	// 对齐 Python: snapshot["session_id"]
	SessionID string
	// IncrementalMessages 增量消息（可选，用于 sharing download）
	// 对齐 Python: snapshot["incremental_messages"]
	IncrementalMessages []map[string]any
	// ContextEvolve 语境演进任务的脱离事实（仅 ContextEvolveRail 填充；其他 rail 为 nil）
	ContextEvolve *ContextEvolveFacts
	// TTSE TTSE 演化捕获输入（仅 TTSERail 填充；D-24.5b-9）
	TTSE *TTSEPreparedInput
}

// EvolutionRequestResult 主动用户触发的演化 API 返回的结构化结果。
type EvolutionRequestResult struct {
	// SkillName 技能名称
	SkillName string
	// Mode 请求模式（agent_prompt；Python 缺省）
	// Python: mode（contracts.py:53）
	Mode string
	// FollowupPrompt 宿主投递的演进提示词（可选）
	// Python: followup_prompt
	FollowupPrompt *string
	// RequestID 请求标识（可选）
	RequestID *string
	// ApprovalEvent 审批事件（可选）
	ApprovalEvent *stream.OutputSchema
	// Records 演进记录列表
	Records []checkpointing.EvolutionRecord
	// AutoApproved 是否自动审批
	AutoApproved bool
	// Status 编排状态（可选）
	// Python: status
	Status *string
	// Message 附加消息
	// Python: message
	Message string
}

// SimplifyRequestResult 主动精简请求 API 返回的结构化结果。
type SimplifyRequestResult struct {
	// SkillName 技能名称
	SkillName string
	// Mode 请求模式（agent_prompt；Python 缺省）
	// Python: mode（contracts.py:71）
	Mode string
	// FollowupPrompt 宿主投递的精简提示词（可选）
	// Python: followup_prompt
	FollowupPrompt *string
	// RequestID 请求标识（可选）
	RequestID *string
	// ApprovalEvent 审批事件（可选）
	ApprovalEvent *stream.OutputSchema
	// Actions 精简操作列表
	Actions []map[string]any
}

// TeamSkillQuestion 团队技能审批问题。
type TeamSkillQuestion struct {
	// Section 章节
	Section string
	// Content 内容
	Content string
}

// ──────────────────────────── 枚举 ────────────────────────────

// EvolutionEventKind 演化事件类型。
type EvolutionEventKind = string

// PendingApprovalSnapshotStore 暂存审批快照映射。
type PendingApprovalSnapshotStore = map[string]*experience.PendingChange

// ──────────────────────────── 常量 ────────────────────────────

const (
	// EvolutionEventKindApproval 审批事件
	EvolutionEventKindApproval EvolutionEventKind = "approval"
	// EvolutionEventKindProgress 进度事件
	EvolutionEventKindProgress EvolutionEventKind = "progress"
	// EvolutionEventKindOutcome 结果事件
	EvolutionEventKindOutcome EvolutionEventKind = "outcome"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// HasChanges 是否有变更。
func (r EvolutionRequestResult) HasChanges() bool {
	// Python: bool(self.records or self.approval_event or self.followup_prompt)
	return len(r.Records) > 0 || r.ApprovalEvent != nil || r.FollowupPrompt != nil
}

// HasChanges 是否有变更。
func (r SimplifyRequestResult) HasChanges() bool {
	// Python: bool(self.actions or self.approval_event or self.followup_prompt)
	return len(r.Actions) > 0 || r.ApprovalEvent != nil || r.FollowupPrompt != nil
}

// ToPayload 返回 JSON payload 形态，跳过空字段。
func (m EvolutionHostEventMeta) ToPayload() map[string]string {
	payload := map[string]string{"event_kind": m.EventKind}
	if m.RailKind != nil {
		payload["rail_kind"] = *m.RailKind
	}
	if m.Stage != nil {
		payload["stage"] = *m.Stage
	}
	if m.SkillName != nil {
		payload["skill_name"] = *m.SkillName
	}
	if m.RequestID != nil {
		payload["request_id"] = *m.RequestID
	}
	if m.SignalType != nil {
		payload["signal_type"] = *m.SignalType
	}
	if m.Source != nil {
		payload["source"] = *m.Source
	}
	if m.Status != nil {
		payload["status"] = *m.Status
	}
	return payload
}

// ToLegacyDict 返回供轨道钩子和测试使用的 dict 形态。
func (s EvolutionSnapshot) ToLegacyDict() map[string]any {
	snapshot := map[string]any{
		"trajectory": s.Trajectory,
		"messages":   s.Messages,
	}
	if s.SkillName != nil {
		snapshot["skill_name"] = *s.SkillName
	}
	if s.SessionID != "" {
		snapshot["session_id"] = s.SessionID
	}
	if s.PresentedEntries != nil {
		snapshot["presented_entries"] = s.PresentedEntries
	}
	if s.IncrementalMessages != nil {
		snapshot["incremental_messages"] = s.IncrementalMessages
	}
	return snapshot
}

// FromLegacyDict 从 dict 恢复 EvolutionSnapshot。
func FromLegacyDict(snapshot map[string]any) EvolutionSnapshot {
	var traj *trajectory.Trajectory
	if t, ok := snapshot["trajectory"]; ok {
		if typed, ok := t.(*trajectory.Trajectory); ok {
			traj = typed
		}
	}

	messages := []map[string]any{}
	if m, ok := snapshot["messages"]; ok {
		if typed, ok := m.([]map[string]any); ok {
			messages = typed
		}
	}

	var skillName *string
	if sn, ok := snapshot["skill_name"]; ok {
		if typed, ok := sn.(string); ok {
			skillName = &typed
		}
	}

	sessionID := ""
	if sid, ok := snapshot["session_id"]; ok {
		if typed, ok := sid.(string); ok {
			sessionID = typed
		}
	}

	var presentedEntries []experience.PresentedRecordEntry
	if pe, ok := snapshot["presented_entries"]; ok {
		if typed, ok := pe.([]experience.PresentedRecordEntry); ok {
			presentedEntries = typed
		}
	}

	var incrementalMessages []map[string]any
	if im, ok := snapshot["incremental_messages"]; ok {
		if typed, ok := im.([]map[string]any); ok {
			incrementalMessages = typed
		}
	}

	return EvolutionSnapshot{
		Trajectory:          traj,
		Messages:            messages,
		SkillName:           skillName,
		SessionID:           sessionID,
		PresentedEntries:    presentedEntries,
		IncrementalMessages: incrementalMessages,
	}
}
