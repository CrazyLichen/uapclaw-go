package diagnosis

import (
	"context"
)

// EngineEventKind 引擎事件种类（Python engine.py:31 EngineEventKind Literal 六值，
// 与 DiagnosisProgressKind 同闭集）
type EngineEventKind = DiagnosisProgressKind

const (
	// EngineEventStageStarted 阶段开始
	EngineEventStageStarted = DiagnosisProgressStageStarted
	// EngineEventOutputDelta 输出增量
	EngineEventOutputDelta = DiagnosisProgressOutputDelta
	// EngineEventStageFinished 阶段结束
	EngineEventStageFinished = DiagnosisProgressStageFinished
	// EngineEventReward 产物评价（诊断一出评分即发，host 先于归因流式展示该卡片）
	EngineEventReward = DiagnosisProgressReward
	// EngineEventRewardFailureCauses 失败原因整表替换（目前全部已知项）
	EngineEventRewardFailureCauses = DiagnosisProgressRewardFailureCauses
	// EngineEventEvolutionJudge 演化项整表替换（目前全部已知项）
	EngineEventEvolutionJudge = DiagnosisProgressEvolutionJudge
)

// 引擎命名错误码（Python raise 处字面量）
const (
	// EngineCodeUnavailable 引擎不可用（本批桩终态；正式引擎 22.10 落位）
	EngineCodeUnavailable = "ENGINE_UNAVAILABLE"
	// EngineCodeEmptyScope 节点池为空（snapshot.py EMPTY_SCOPE 中转）
	EngineCodeEmptyScope = "EMPTY_SCOPE"
)

// ──────────────────────────── 结构体 ────────────────────────────

// EngineEvent 引擎产出的一条进度通知（Python engine.py:42 EngineEvent）
type EngineEvent struct {
	// StageID 阶段标识
	StageID string
	// Kind 事件种类
	Kind EngineEventKind
	// Title 标题（可空）
	Title *string
	// TextDelta 输出增量（可空）
	TextDelta *string
	// Status 阶段状态："completed"|"failed"|"skipped"（可空）
	Status *string
	// Summary 摘要（可空）
	Summary *string
	// SkipReason 跳过原因（可空）
	SkipReason *string
	// Reward 产物评价（可空）
	Reward map[string]any
	// RewardFailureCauses 失败原因整表（可空）
	RewardFailureCauses []RewardFailureCause
	// EvolutionJudge 演化项整表（可空）
	EvolutionJudge []EvolutionJudge
}

// EmitFn 进度回调；必须按序调用（Python EmitFn Awaitable 按序 await）
type EmitFn func(ctx context.Context, event EngineEvent) error

// EngineError 引擎可命名终态失败；host 存为诊断错误（Python engine.py:70 EngineError）
type EngineError struct {
	// Code 契约错误码
	Code string
	// Message 错误消息
	Message string
}

// Error 实现 error 接口
func (e *EngineError) Error() string {
	return e.Message
}

// EngineInputs 引擎可读的全部输入（Python engine.py:77 EngineInputs）
type EngineInputs struct {
	// SessionID 被诊断会话
	SessionID string
	// ModeProfile 决定哪些输出有意义的模式档位
	ModeProfile ModeProfile
	// Locale 用户可见文本语言（"zh"|"en"）
	Locale string
	// UserNote 调用方备注（可空）
	UserNote *string
	// Snapshot 会话每个主体的已完结记录快照
	Snapshot *TrajectorySnapshot
	// Ranges 每个被诊断主体至多一个闭时间区间
	Ranges []SubjectRange
	// Model 引擎应调用的已解析模型（D-22.9-3：model_resolver 不移植，
	// 本批为 ModelInfo 轻量载体；22.10 接入 ResolvedDiagnosisModel 编译面时替换）
	Model ModelInfo
	// SkillEvolution host 开关：本地技能演化与整合是否开启
	SkillEvolution bool
	// TtseAdvice host 开关：本地经验（TTSE）演化是否开启
	TtseAdvice bool
}

// EngineResult 结构化引擎输出，host 侧过滤前形态（Python engine.py:104 EngineResult）。
// Error 携带引擎希望 host 连同部分结果一并保留的终态失败
// （如归因超预算但已报出部分原因）：host 存到记录上并标记失败阶段，记录仍为 completed。
type EngineResult struct {
	// TrajectorySummary 轨迹摘要
	TrajectorySummary string
	// RewardFailureCauses 失败原因表
	RewardFailureCauses []RewardFailureCause
	// EvolutionJudge 演化项表
	EvolutionJudge []EvolutionJudge
	// ArtifactImprovement 产物改进建议（可空）
	ArtifactImprovement *string
	// Error 终态失败（可空）
	Error *DiagnosisError
	// Reward 产物评价（可空）
	Reward map[string]any
}

// DiagnosisEngine host 与任意诊断引擎之间的契约（Python engine.py:121 DiagnosisEngine Protocol）
type DiagnosisEngine interface {
	// Run 分析 scope 并返回结构化结果。
	// 入参为轨迹快照、逐主体区间、已解析模型与调用方备注；节点构建、产物评价与
	// 模型调用都留在引擎内。经 emit 上报进度；可命名失败以 *EngineError 返回
	// （例如 TASK_INCOMPLETE）。
	Run(ctx context.Context, inputs EngineInputs, emit EmitFn) (EngineResult, error)
}

// unavailableEngine 本批引擎桩：任何运行都以 ENGINE_UNAVAILABLE 命名终态（D-22.9-1）。
// 22.10 由 server/diagnosis 的 build_diagnosis_engine 选型点替换为正式引擎。
type unavailableEngine struct{}

// NewUnavailableEngine 构造引擎桩
func NewUnavailableEngine() DiagnosisEngine {
	return &unavailableEngine{}
}

// Run 桩实现：不产生事件，直接返回命名终态
func (e *unavailableEngine) Run(ctx context.Context, inputs EngineInputs, emit EmitFn) (EngineResult, error) {
	return EngineResult{}, &EngineError{Code: EngineCodeUnavailable, Message: "diagnosis engine lands in 22.10"}
}
