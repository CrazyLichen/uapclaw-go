package schema

// ──────────────────────────── 常量 ────────────────────────────

const (
	// ApproveAction 审批通过动作。
	// Python: APPROVE_ACTION = "approve"
	ApproveAction = "approve"

	// AppendMode 追加模式。
	// Python: APPEND_MODE = "append"
	AppendMode = "append"

	// ConversationReviewSignal 对话审查信号。
	// Python: CONVERSATION_REVIEW_SIGNAL = "conversation_review"
	ConversationReviewSignal = "conversation_review"

	// ExecutionFailureSignal 执行失败信号。
	// Python: EXECUTION_FAILURE_SIGNAL = "execution_failure"
	ExecutionFailureSignal = "execution_failure"

	// ExperiencesTarget 经验目标名。
	// Python: EXPERIENCES_TARGET = "experiences"
	ExperiencesTarget = "experiences"

	// ExperienceEntry 经验条目类型。
	// Python: EXPERIENCE_ENTRY = "experience_entry"
	ExperienceEntry = "experience_entry"

	// LocalApplyCompleted 本地应用完成阶段。
	// Python: LOCAL_APPLY_COMPLETED = "local_apply_completed"
	LocalApplyCompleted = "local_apply_completed"

	// MergeMode 合并模式。
	// Python: MERGE_MODE = "merge"
	MergeMode = "merge"

	// PendingChangeEffect 暂存变更效果。
	// Python: PENDING_CHANGE_EFFECT = "pending_change"
	PendingChangeEffect = "pending_change"

	// RejectAction 审批拒绝动作。
	// Python: REJECT_ACTION = "reject"
	RejectAction = "reject"

	// ReplaceMode 替换模式。
	// Python: REPLACE_MODE = "replace"
	ReplaceMode = "replace"

	// RetryAction 重试动作。
	// Python: RETRY_ACTION = "retry"
	RetryAction = "retry"

	// SkillExperienceEntry 技能经验条目类型。
	// Python: SKILL_EXPERIENCE_ENTRY = "skill_experience_entry"
	SkillExperienceEntry = "skill_experience_entry"

	// StateEffect 状态效果。
	// Python: STATE_EFFECT = "state"
	StateEffect = "state"

	// TaskCompletedSignal 任务完成信号。
	// Python: TASK_COMPLETED_SIGNAL = "task_completed"
	TaskCompletedSignal = "task_completed"

	// TaskMemoryEntry 任务记忆条目类型。
	// Python: TASK_MEMORY_ENTRY = "task_memory_entry"
	TaskMemoryEntry = "task_memory_entry"

	// TaskMemoryTarget 任务记忆目标名。
	// Python: TASK_MEMORY_TARGET = "task_memory"
	TaskMemoryTarget = "task_memory"

	// ToolFailureSignal 工具失败信号。
	// Python: TOOL_FAILURE_SIGNAL = "tool_failure"
	ToolFailureSignal = "tool_failure"

	// TrajectoryIssueSignal 轨迹问题信号。
	// Python: TRAJECTORY_ISSUE_SIGNAL = "trajectory_issue"
	TrajectoryIssueSignal = "trajectory_issue"

	// UserIntentSignal 用户意图信号。
	// Python: USER_INTENT_SIGNAL = "user_intent"
	UserIntentSignal = "user_intent"
)

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// EvolutionSubjectKindValues 演进 subject kind 合法取值。
	// Python: EVOLUTION_SUBJECT_KIND_VALUES (protocols.py:31)
	EvolutionSubjectKindValues = []string{"skill", "team-skill", "swarm-skill"}

	// EvolutionTargetValues 演进目标层合法取值。
	// Python: EVOLUTION_TARGET_VALUES (protocols.py:30)
	EvolutionTargetValues = []string{"description", "body", "script"}

	// SimplifyActionValues 精简动作合法取值。
	// Python: SIMPLIFY_ACTION_VALUES (protocols.py:32)
	SimplifyActionValues = []string{"DELETE", "MERGE", "REFINE", "KEEP"}

	// ValidPatchActions 有效的补丁动作集合。
	// Python: VALID_PATCH_ACTIONS = frozenset({"append", "merge", "replace", "skip"})
	ValidPatchActions = map[string]bool{
		AppendMode:  true,
		MergeMode:   true,
		ReplaceMode: true,
		"skip":      true,
	}

	// ValidSections 有效的 SKILL.md 区域集合。
	// Python: VALID_SECTIONS = frozenset({"Instructions", "Examples", ...})
	ValidSections = map[string]bool{
		"Instructions":    true,
		"Examples":        true,
		"Troubleshooting": true,
		"Scripts":         true,
		"Collaboration":   true,
		"Roles":           true,
		"Constraints":     true,
		"Workflow":        true,
	}
)
