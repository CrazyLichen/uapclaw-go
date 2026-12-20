package diagnosis

import (
	"fmt"
	"regexp"
)

// ──────────────────────────── 常量 ────────────────────────────

// MaxUserNoteChars 用户备注最大字符数（Python models.py:18 MAX_USER_NOTE_CHARS）
const MaxUserNoteChars = 2000

// MaxSelectionRanges 选择范围最大区间数（Python models.py:19 MAX_SELECTION_RANGES）
const MaxSelectionRanges = 50

// scope 判别 kind 闭集（Python Literal["full"]/["selection"]）
const (
	// ScopeKindFull 诊断每一个已记录步
	ScopeKindFull = "full"
	// ScopeKindSelection 诊断落入选中区间内的步
	ScopeKindSelection = "selection"
)

// locale 闭集（Python Literal["zh", "en"]）
const (
	// LocaleZh 中文
	LocaleZh = "zh"
	// LocaleEn 英文
	LocaleEn = "en"
)

var (
	// traceIDPattern trace_id 32 位小写十六进制（models.py:21）
	traceIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
	// spanIDPattern span_id 16 位小写十六进制（models.py:22）
	spanIDPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)
	// nanoPattern 十进制 Unix 纳秒串（models.py:23）
	nanoPattern = regexp.MustCompile(`^\d{1,19}$`)
)

// ──────────────────────────── 枚举 ────────────────────────────

// DiagnosisStatus 单条诊断记录的生命周期（Python models.py:26 DiagnosisStatus StrEnum）
type DiagnosisStatus string

const (
	// DiagnosisStatusRunning 运行中
	DiagnosisStatusRunning DiagnosisStatus = "running"
	// DiagnosisStatusCompleted 已完成
	DiagnosisStatusCompleted DiagnosisStatus = "completed"
	// DiagnosisStatusFailed 已失败
	DiagnosisStatusFailed DiagnosisStatus = "failed"
	// DiagnosisStatusCancelled 已取消
	DiagnosisStatusCancelled DiagnosisStatus = "cancelled"
	// DiagnosisStatusInterrupted 被中断（如进程重启时回写）
	DiagnosisStatusInterrupted DiagnosisStatus = "interrupted"
)

// IsTerminalStatus 返回是否终态（Python models.py:36 TERMINAL_STATUSES）
func IsTerminalStatus(status DiagnosisStatus) bool {
	switch status {
	case DiagnosisStatusCompleted, DiagnosisStatusFailed,
		DiagnosisStatusCancelled, DiagnosisStatusInterrupted:
		return true
	}
	return false
}

// StageStatus 引擎单阶段状态（Python models.py:46 StageStatus StrEnum）
type StageStatus string

const (
	// StageStatusRunning 运行中
	StageStatusRunning StageStatus = "running"
	// StageStatusCompleted 已完成
	StageStatusCompleted StageStatus = "completed"
	// StageStatusFailed 已失败
	StageStatusFailed StageStatus = "failed"
	// StageStatusSkipped 已跳过
	StageStatusSkipped StageStatus = "skipped"
)

// ModeProfile 由 host 从会话元数据推导的模式档位（Python models.py:55 ModeProfile StrEnum）
type ModeProfile string

const (
	// ModeProfileAgentWork 单 agent 工作模式
	ModeProfileAgentWork ModeProfile = "agent.work"
	// ModeProfileAgentCode 单 agent 代码模式
	ModeProfileAgentCode ModeProfile = "agent.code"
	// ModeProfileTeam 团队模式
	ModeProfileTeam ModeProfile = "team"
)

// TtseTriggerOutcome 把一条演化项交给经验管线的触发结果（Python models.py:63 TtseTriggerOutcome StrEnum）。
// triggered 只表示 TTSE 接受了工作，其后生成与落库由 TTSE 自行决定，不在此回报。
type TtseTriggerOutcome string

const (
	// TtseTriggerOutcomeTriggered 已触发
	TtseTriggerOutcomeTriggered TtseTriggerOutcome = "triggered"
	// TtseTriggerOutcomeFailed 触发失败
	TtseTriggerOutcomeFailed TtseTriggerOutcome = "failed"
)

// DiagnosisProgressKind 进度推送事件种类闭集（Python models.py:329-336 Literal 六值）
type DiagnosisProgressKind string

const (
	// DiagnosisProgressStageStarted 阶段开始
	DiagnosisProgressStageStarted DiagnosisProgressKind = "stage_started"
	// DiagnosisProgressOutputDelta 输出增量
	DiagnosisProgressOutputDelta DiagnosisProgressKind = "output_delta"
	// DiagnosisProgressStageFinished 阶段结束
	DiagnosisProgressStageFinished DiagnosisProgressKind = "stage_finished"
	// DiagnosisProgressReward 产物评价
	DiagnosisProgressReward DiagnosisProgressKind = "reward"
	// DiagnosisProgressRewardFailureCauses 失败原因整表替换
	DiagnosisProgressRewardFailureCauses DiagnosisProgressKind = "reward_failure_causes"
	// DiagnosisProgressEvolutionJudge 演化项整表替换
	DiagnosisProgressEvolutionJudge DiagnosisProgressKind = "evolution_judge"
)

// ──────────────────────────── 结构体 ────────────────────────────

// StepRef 单个轨迹步的 span 锚点（Python models.py:78 StepRef）。
// node_id 指明源 span 内确切的消息或工具行（<subject_id>:<seq>）；引擎必须填写，
// host 拒绝 node_id 缺失或形态非法的引用。
type StepRef struct {
	// TraceID 追踪 ID（32 位小写十六进制）
	TraceID string `json:"trace_id"`
	// SpanID span ID（16 位小写十六进制）
	SpanID string `json:"span_id"`
	// SubjectID 执行主体 ID
	SubjectID string `json:"subject_id"`
	// NodeID 源 span 内节点行（<subject_id>:<seq>）；可为空表示整 span
	NodeID *string `json:"node_id,omitempty"`
}

// Validate 字段级校验（Python field_validator _check_trace_id/_check_span_id + model_validator _check_node_id）
func (r StepRef) Validate() error {
	if !traceIDPattern.MatchString(r.TraceID) {
		return fmt.Errorf("trace_id must be 32 lowercase hex characters")
	}
	if !spanIDPattern.MatchString(r.SpanID) {
		return fmt.Errorf("span_id must be 16 lowercase hex characters")
	}
	return r.ValidateNodeID()
}

// ValidateNodeID node_id 形态校验（Python model_validator _check_node_id models.py:105-109）
func (r StepRef) ValidateNodeID() error {
	if r.NodeID != nil && !IsValidNodeID(*r.NodeID, r.SubjectID) {
		return fmt.Errorf("node_id must be '<subject_id>:<non-negative integer>'")
	}
	return nil
}

// Key 返回去重用的 trace_id:span_id 身份（Python property key models.py:111-114）
func (r StepRef) Key() string {
	return r.TraceID + ":" + r.SpanID
}

// IsValidNodeID 判定 node_id 是否为 <subject_id>:<sequence> 形态（Python models.py:117 is_valid_node_id）
func IsValidNodeID(nodeID string, subjectID string) bool {
	prefix := subjectID + ":"
	if len(nodeID) <= len(prefix) || nodeID[:len(prefix)] != prefix {
		return false
	}
	for _, ch := range nodeID[len(prefix):] {
		if ch < '0' || ch > '9' {
			return false
		}
	}
	return true
}

// SelectionRange 单个主体的闭区间（Python models.py:123 SelectionRange）。
// 时间点为十进制 Unix 纳秒串。
type SelectionRange struct {
	// SubjectID 执行主体 ID（非空）
	SubjectID string `json:"subject_id"`
	// StartUnixNano 区间起点（含）
	StartUnixNano string `json:"start_unix_nano"`
	// EndUnixNano 区间终点（含）
	EndUnixNano string `json:"end_unix_nano"`
}

// Validate 字段级校验（Python field_validator _check_nano models.py:130-135）
func (r SelectionRange) Validate() error {
	if r.SubjectID == "" {
		return fmt.Errorf("subject_id must not be empty")
	}
	if !nanoPattern.MatchString(r.StartUnixNano) || !nanoPattern.MatchString(r.EndUnixNano) {
		return fmt.Errorf("time point must be a decimal Unix-nanosecond string")
	}
	return nil
}

// DiagnosisScope 诊断范围（Python models.py:163 FullScope | SelectionScope 判别联合）。
// Go 以 kind 判别的单结构表达：full 只含 kind，selection 另带 ranges；
// 序列化形态与 Python 判别联合逐字段一致（full={"kind":"full"}，selection={"kind":"selection","ranges":[...]}）。
type DiagnosisScope struct {
	// Kind 判别键："full" 或 "selection"
	Kind string `json:"kind"`
	// Ranges 选择区间（仅 selection；1..50 且每 subject 至多一个区间）
	Ranges []SelectionRange `json:"ranges,omitempty"`
}

// ValidateScope scope 联合校验（Python FullScope/SelectionScope 校验器 + SelectionScope._check_ranges models.py:150-160）
func ValidateScope(scope DiagnosisScope) error {
	switch scope.Kind {
	case ScopeKindFull:
		return nil
	case ScopeKindSelection:
		if len(scope.Ranges) < 1 {
			return fmt.Errorf("ranges must not be empty")
		}
		if len(scope.Ranges) > MaxSelectionRanges {
			return fmt.Errorf("ranges must have at most %d items", MaxSelectionRanges)
		}
		seen := map[string]bool{}
		for _, item := range scope.Ranges {
			if err := item.Validate(); err != nil {
				return err
			}
			if nanoLess(item.EndUnixNano, item.StartUnixNano) {
				return fmt.Errorf("start_unix_nano must not exceed end_unix_nano")
			}
			if seen[item.SubjectID] {
				return fmt.Errorf("each subject may have at most one range")
			}
			seen[item.SubjectID] = true
		}
		return nil
	default:
		return fmt.Errorf("unknown scope kind: %q", scope.Kind)
	}
}

// nanoLess 十进制纳秒串比较（等长前缀下按整数比较，避免大数溢出）
func nanoLess(a string, b string) bool {
	if len(a) != len(b) {
		return len(a) < len(b)
	}
	return a < b
}

// DiagnosisRunRequest run 端点请求体（Python models.py:166 DiagnosisRunRequest）
type DiagnosisRunRequest struct {
	// Scope 诊断范围（kind 判别）
	Scope DiagnosisScope `json:"scope"`
	// UserNote 调用方备注（可空；≤2000 字符）
	UserNote *string `json:"user_note,omitempty"`
	// Locale 用户可见文本语言（"zh"|"en"，默认 zh）
	Locale string `json:"locale"`
}

// Validate 请求体校验（Python 字段校验器 + locale Literal 闭集）
func (r DiagnosisRunRequest) Validate() error {
	if err := ValidateScope(r.Scope); err != nil {
		return err
	}
	if r.UserNote != nil && len(*r.UserNote) > MaxUserNoteChars {
		return fmt.Errorf("user_note must have at most %d characters", MaxUserNoteChars)
	}
	if r.Locale != LocaleZh && r.Locale != LocaleEn {
		return fmt.Errorf("locale must be 'zh' or 'en'")
	}
	return nil
}

// ModelInfo 所用模型选择；永不包含凭据或 URL（Python models.py:174 ModelInfo）
type ModelInfo struct {
	// Type 模型类型
	Type string `json:"type"`
	// ID 模型 ID
	ID string `json:"id"`
	// DisplayName 展示名（可空）
	DisplayName *string `json:"display_name,omitempty"`
}

// DiagnosisInput 与记录一同存储的已解析输入（Python models.py:182 DiagnosisInput）
type DiagnosisInput struct {
	// ModeProfile host 推导的模式档位
	ModeProfile ModeProfile `json:"mode_profile"`
	// Model 所用模型选择
	Model ModelInfo `json:"model"`
	// Scope 诊断范围（kind 判别）
	Scope DiagnosisScope `json:"scope"`
	// UserNote 调用方备注
	UserNote *string `json:"user_note,omitempty"`
	// EvaluateArtifact 是否评价产物
	EvaluateArtifact bool `json:"evaluate_artifact"`
	// Locale 用户可见文本语言
	Locale string `json:"locale"`
	// ResolvedSpanCount 解析出的 span 数
	ResolvedSpanCount int `json:"resolved_span_count"`
	// ResolvedRanges 解析出的选择区间
	ResolvedRanges []SelectionRange `json:"resolved_ranges"`
	// ExcludedRunning 被排除的运行中步引用
	ExcludedRunning []StepRef `json:"excluded_running"`
}

// DiagnosisStage 单个引擎阶段；数量、标题与顺序由引擎决定（Python models.py:196 DiagnosisStage）
type DiagnosisStage struct {
	// StageID 阶段标识
	StageID string `json:"stage_id"`
	// Title 标题
	Title string `json:"title"`
	// Status 阶段状态
	Status StageStatus `json:"status"`
	// Summary 阶段摘要（可空）
	Summary *string `json:"summary,omitempty"`
	// Output 阶段输出
	Output string `json:"output"`
	// SkipReason 跳过原因（可空）
	SkipReason *string `json:"skip_reason,omitempty"`
	// StartedAt 开始时间（可空）
	StartedAt *string `json:"started_at,omitempty"`
	// ElapsedMs 耗时毫秒（可空）
	ElapsedMs *int64 `json:"elapsed_ms,omitempty"`
}

// SignalRef 失败原因回应的诊断信号（Python models.py:209 SignalRef）。
// reward 信号带 tier/score/category；rule 信号只带来源与 tier。
// 这是接口的展示扩展（前端徽标），每条原因可选。
type SignalRef struct {
	// ID 信号标识
	ID string `json:"id"`
	// Source 信号来源
	Source string `json:"source"`
	// Tier 信号层级
	Tier string `json:"tier"`
	// Score 分数（reward 信号；可空）
	Score *float64 `json:"score,omitempty"`
	// Category 类别（可空）
	Category *string `json:"category,omitempty"`
	// NodeIDs 关联节点行
	NodeIDs []string `json:"node_ids"`
	// Text 原始信号文本（旧根因的证据；未知为空）
	Text string `json:"text"`
}

// RelatedSignalAttribution 单条演化项背后的逐信号明细（Python models.py:227 RelatedSignalAttribution；仅前端展开用）
type RelatedSignalAttribution struct {
	// SignalID 信号标识
	SignalID string `json:"signal_id"`
	// Source 信号来源
	Source string `json:"source"`
	// Tier 信号层级
	Tier string `json:"tier"`
	// Category 类别（可空）
	Category *string `json:"category,omitempty"`
	// Score 分数（可空）
	Score *float64 `json:"score,omitempty"`
	// NodeIDs 关联节点行
	NodeIDs []string `json:"node_ids"`
	// Entries 明细条目
	Entries []map[string]any `json:"entries"`
}

// RewardFailureCause 一条产物评价失败原因（接口 4.3 节；Python models.py:239 RewardFailureCause）
type RewardFailureCause struct {
	// ID 原因标识
	ID string `json:"id"`
	// Dimension 归属维度
	Dimension string `json:"dimension"`
	// Summary 原因摘要
	Summary string `json:"summary"`
	// Evidence 证据引用（至少一条）
	Evidence []StepRef `json:"evidence"`
	// Suggestion 建议列表
	Suggestion []string `json:"suggestion"`
	// Signal 关联诊断信号（可空）
	Signal *SignalRef `json:"signal,omitempty"`
}

// EvolutionJudge 一条演化项（接口 4.4 节；Python models.py:250 EvolutionJudge）
type EvolutionJudge struct {
	// ID 演化项标识
	ID string `json:"id"`
	// Category 类别："skill" 或 "experience"
	Category string `json:"category"`
	// Summary 摘要
	Summary string `json:"summary"`
	// Evidence 证据引用（至少一条）
	Evidence []StepRef `json:"evidence"`
	// Suggestion 建议列表
	Suggestion []string `json:"suggestion"`
	// Score 分数（0.0..1.0）
	Score float64 `json:"score"`
	// Target 目标（可空）
	Target *string `json:"target,omitempty"`
	// Outcome 结局："success"|"partial"|"fail"（可空）
	Outcome *string `json:"outcome,omitempty"`
	// RelatedSignals 逐信号明细
	RelatedSignals []RelatedSignalAttribution `json:"related_signals"`
}

// TtseTriggerResult 以一条演化项触发 TTSE 的结果（Python models.py:264 TtseTriggerResult）
type TtseTriggerResult struct {
	// Result 触发结果
	Result TtseTriggerOutcome `json:"result"`
	// Message 附加消息（可空）
	Message *string `json:"message,omitempty"`
	// TriggeredAt 触发时间
	TriggeredAt string `json:"triggered_at"`
}

// DiagnosisError 存储在失败记录上的失败描述（Python models.py:272 DiagnosisError）
type DiagnosisError struct {
	// Code 错误码
	Code string `json:"code"`
	// Message 错误消息
	Message string `json:"message"`
}

// DiagnosisSummary list 端点使用的记录摘要（Python models.py:279 DiagnosisSummary）
type DiagnosisSummary struct {
	// DiagnosisID 诊断记录 ID
	DiagnosisID string `json:"diagnosis_id"`
	// Ordinal 会话内递增序号
	Ordinal int `json:"ordinal"`
	// Status 生命周期状态
	Status DiagnosisStatus `json:"status"`
	// CreatedAt 创建时间
	CreatedAt string `json:"created_at"`
	// FinishedAt 结束时间（可空）
	FinishedAt *string `json:"finished_at,omitempty"`
	// ScopeKind 范围种类："full"|"selection"
	ScopeKind string `json:"scope_kind"`
	// EvaluateArtifact 是否请求产物评价
	EvaluateArtifact bool `json:"evaluate_artifact"`
	// ArtifactEvalApplied 是否实际应用了产物评价
	ArtifactEvalApplied bool `json:"artifact_eval_applied"`
	// TrajectorySummary 轨迹摘要（可空）
	TrajectorySummary *string `json:"trajectory_summary,omitempty"`
}

// DiagnosisRecord 完整持久化诊断记录（Python models.py:293 DiagnosisRecord 继承 DiagnosisSummary）
type DiagnosisRecord struct {
	// DiagnosisSummary 继承的摘要字段（JSON 扁平同层，对齐 pydantic 继承）
	DiagnosisSummary

	// SessionID 会话 ID
	SessionID string `json:"session_id"`
	// Input 已解析输入
	Input DiagnosisInput `json:"input"`
	// Seq 事件序号
	Seq int `json:"seq"`
	// Stages 引擎阶段列表
	Stages []DiagnosisStage `json:"stages"`
	// RewardFailureCauses 失败原因表
	RewardFailureCauses []RewardFailureCause `json:"reward_failure_causes"`
	// EvolutionJudge 演化项表
	EvolutionJudge []EvolutionJudge `json:"evolution_judge"`
	// ArtifactImprovement 产物改进建议（可空）
	ArtifactImprovement *string `json:"artifact_improvement,omitempty"`
	// TtseTrigger 按演化项 ID 索引的 TTSE 触发结果
	TtseTrigger map[string]TtseTriggerResult `json:"ttse_trigger"`
	// Error 失败描述（可空）
	Error *DiagnosisError `json:"error,omitempty"`
	// Reward 产物评价（可空）
	Reward map[string]any `json:"reward,omitempty"`
}

// ToSummary 返回 list 端点投影（Python models.py:307 to_summary）
func (r *DiagnosisRecord) ToSummary() DiagnosisSummary {
	return DiagnosisSummary{
		DiagnosisID:         r.DiagnosisID,
		Ordinal:             r.Ordinal,
		Status:              r.Status,
		CreatedAt:           r.CreatedAt,
		FinishedAt:          r.FinishedAt,
		ScopeKind:           r.ScopeKind,
		EvaluateArtifact:    r.EvaluateArtifact,
		ArtifactEvalApplied: r.ArtifactEvalApplied,
		TrajectorySummary:   r.TrajectorySummary,
	}
}

// DiagnosisProgressEvent trajectory.diagnosis.progress 推送载荷（Python models.py:322 DiagnosisProgressEvent）
type DiagnosisProgressEvent struct {
	// SessionID 会话 ID
	SessionID string `json:"session_id"`
	// DiagnosisID 诊断记录 ID
	DiagnosisID string `json:"diagnosis_id"`
	// Seq 事件序号
	Seq int `json:"seq"`
	// StageID 阶段标识
	StageID string `json:"stage_id"`
	// Kind 事件种类（六值闭集）
	Kind DiagnosisProgressKind `json:"kind"`
	// Title 标题（可空）
	Title *string `json:"title,omitempty"`
	// TextDelta 输出增量（可空）
	TextDelta *string `json:"text_delta,omitempty"`
	// Status 阶段状态："completed"|"failed"|"skipped"（可空）
	Status *string `json:"status,omitempty"`
	// Summary 摘要（可空）
	Summary *string `json:"summary,omitempty"`
	// SkipReason 跳过原因（可空）
	SkipReason *string `json:"skip_reason,omitempty"`
	// ElapsedMs 耗时毫秒（可空）
	ElapsedMs *int64 `json:"elapsed_ms,omitempty"`
	// Reward 产物评价；诊断完成评分时发送一次
	Reward map[string]any `json:"reward,omitempty"`
	// RewardFailureCauses 失败原因整表替换事件：目前全部已知项
	RewardFailureCauses []RewardFailureCause `json:"reward_failure_causes,omitempty"`
	// EvolutionJudge 演化项整表替换事件：目前全部已知项
	EvolutionJudge []EvolutionJudge `json:"evolution_judge,omitempty"`
}

// DiagnosisStatusEvent trajectory.diagnosis.status 推送载荷（Python models.py:350 DiagnosisStatusEvent）
type DiagnosisStatusEvent struct {
	// SessionID 会话 ID
	SessionID string `json:"session_id"`
	// DiagnosisID 诊断记录 ID
	DiagnosisID string `json:"diagnosis_id"`
	// Seq 事件序号
	Seq int `json:"seq"`
	// Status 生命周期状态
	Status DiagnosisStatus `json:"status"`
	// Summary 记录摘要
	Summary DiagnosisSummary `json:"summary"`
}

// TtseTriggerRequest TTSE 触发端点请求体（Python models.py:360 TtseTriggerRequest）
type TtseTriggerRequest struct {
	// EvolutionJudgeID 选中的演化项 ID（非空）
	EvolutionJudgeID string `json:"evolution_judge_id"`
}

// DiagnosisHostError 携带 HTTP 状态与契约错误码的业务错误（Python models.py:366 DiagnosisHostError）。
// 已知 code 的状态取自 ErrorStatusByCode；status 参数只是表外 code 的回退，
// raise 处的字面量必须与表一致。
type DiagnosisHostError struct {
	// Code 契约错误码
	Code string
	// Message 错误消息
	Message string
	// Status HTTP 状态（已知 code 从表取，未知 code 用构造回退值）
	Status int
}

// Error 实现 error 接口
func (e *DiagnosisHostError) Error() string {
	return e.Message
}

// ──────────────────────────── 全局变量 ────────────────────────────

// ErrorStatusByCode 诊断请求每个错误码的 HTTP 状态（Python models.py:384 ERROR_STATUS_BY_CODE）。
// DiagnosisHostError 对已知 code 复制该值，host 据此转发状态；改动此表即改动线上的状态码。
var ErrorStatusByCode = map[string]int{
	"BAD_REQUEST":               400,
	"FEATURE_DISABLED":          403,
	"UNSUPPORTED_SESSION_MODE":  403,
	"SESSION_NOT_FOUND":         404,
	"NOT_FOUND":                 404,
	"DIAGNOSIS_ALREADY_RUNNING": 409,
	"FULL_SCOPE_WHILE_BUSY":     409,
	"DIAGNOSIS_RUNNING":         409,
	"DIAGNOSIS_NOT_COMPLETED":   409,
	"TTSE_NOT_SUPPORTED":        409,
	"TTSE_UNAVAILABLE":          409,
	"EMPTY_SCOPE":               422,
	"INTERNAL_ERROR":            500,
	"AGENT_UNAVAILABLE":         502,
	"MODEL_UNAVAILABLE":         503,
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// NewDiagnosisHostError 构造业务错误；状态查表回退（Python __init__ models.py:374-378）
func NewDiagnosisHostError(code string, message string, status int) *DiagnosisHostError {
	if mapped, ok := ErrorStatusByCode[code]; ok {
		status = mapped
	}
	return &DiagnosisHostError{Code: code, Message: message, Status: status}
}
