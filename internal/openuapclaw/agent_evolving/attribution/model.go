package attribution

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/google/uuid"
)

// ──────────────────────────── 结构体 ────────────────────────────

// DiagnosticSignal 一条供归因 agent 消费的诊断输出（model.py:76）。
// NodeIDs 是问题浮现处的锚点（lead anchor），不是成因定位——
// 归因 agent 自行定位致因节点。
type DiagnosticSignal struct {
	// SignalID 信号唯一标识（内容稳定或随机）
	SignalID string `json:"signal_id"`
	// Source 信号来源
	Source SignalSource `json:"source"`
	// Text 信号文本
	Text string `json:"text"`
	// Tier 诊断档位
	Tier string `json:"tier"`
	// NodeIDs 锚点节点 id 列表
	NodeIDs []string `json:"node_ids"`
	// Score 分值（可空）
	Score *float64 `json:"score,omitempty"`
	// TsNs 信号时间戳（纳秒，可空）
	TsNs *int64 `json:"ts_ns,omitempty"`
	// MessageID 关联消息 id（可空）
	MessageID *string `json:"message_id,omitempty"`
	// Confidence 置信度（可空）
	Confidence *float64 `json:"confidence,omitempty"`
	// Metadata 附加元数据
	Metadata map[string]any `json:"metadata,omitempty"`
}

// Create 构造信号；未提供 signal_id 时按内容派生稳定 id（model.py:93）。
func DiagnosticSignalCreate(
	text string,
	source SignalSource,
	tier *string,
	nodeIDs []string,
	score *float64,
	tsNs *int64,
	messageID *string,
	confidence *float64,
	metadata map[string]any,
	signalID *string,
) *DiagnosticSignal {
	tierValue := ruleTier
	if tier != nil {
		tierValue = *tier
	}
	id := MakeSignalID(text, source, derefInt64OrZero(tsNs))
	if signalID != nil {
		id = *signalID
	}
	return &DiagnosticSignal{
		SignalID:   id,
		Source:     source,
		Text:       text,
		Tier:       tierValue,
		NodeIDs:    append([]string(nil), nodeIDs...),
		Score:      score,
		TsNs:       tsNs,
		MessageID:  messageID,
		Confidence: confidence,
		Metadata:   copyMap(metadata),
	}
}

// ToDict 返回 JSON 友好的映射（model.py:119）。
func (s *DiagnosticSignal) ToDict() map[string]any {
	return map[string]any{
		"signal_id":  s.SignalID,
		"source":     string(s.Source),
		"text":       s.Text,
		"tier":       s.Tier,
		"node_ids":   append([]string(nil), s.NodeIDs...),
		"score":      s.Score,
		"ts_ns":      s.TsNs,
		"message_id": s.MessageID,
		"confidence": s.Confidence,
		"metadata":   copyMap(s.Metadata),
	}
}

// RewardOverall Reward 总分（仅展示用）与整体评语（model.py:173）。
type RewardOverall struct {
	// Comment 整体评语
	Comment string `json:"comment"`
	// TotalScore 总分
	TotalScore int `json:"total_score"`
}

// ToDict 返回映射（model.py:176）。
func (r *RewardOverall) ToDict() map[string]any {
	return map[string]any{"comment": r.Comment, "total_score": r.TotalScore}
}

// RewardOverallFromDict 从映射还原（model.py:180）；total_score 缺失或非法归 0。
func RewardOverallFromDict(data map[string]any) *RewardOverall {
	return &RewardOverall{
		Comment:    stringValueOrEmpty(data["comment"]),
		TotalScore: optionalInt(data["total_score"]),
	}
}

// SubjectRef 一个参与 subagent 的身份（model.py:193）。
type SubjectRef struct {
	// ID 主体 id（subagent 名）
	ID string `json:"id"`
	// DisplayName 展示名
	DisplayName string `json:"display_name"`
	// Kind 主体种类
	Kind string `json:"kind"`
}

// ToDict 返回映射（model.py:196）。
func (s *SubjectRef) ToDict() map[string]any {
	return map[string]any{"id": s.ID, "display_name": s.DisplayName, "kind": s.Kind}
}

// TaskParseRequest 阶段一输入：切片后的节点池 + 语言提示（model.py:205）。
type TaskParseRequest struct {
	// NodesBySubagent 按 subagent 分组的节点池（Python 刻意用 Any 弱类型，Go 镜像）
	NodesBySubagent map[string][]any `json:"nodes_by_subagent"`
	// Language 语言（"zh"|"en"）
	Language string `json:"language"`
	// Workspace 工作区路径（可空）
	Workspace *string `json:"workspace,omitempty"`
}

// TaskParseResult 阶段一产出，供诊断与归因两阶段消费（model.py:214）。
type TaskParseResult struct {
	// TaskDescription 任务描述
	TaskDescription string `json:"task_description"`
	// MessageArtifacts 消息交付物 [(标题, 正文)]
	MessageArtifacts [][2]string `json:"message_artifacts"`
	// FileArtifacts 文件交付物
	FileArtifacts []string `json:"file_artifacts"`
	// FileCandidates 文件候选 [(来源, 路径, 摘要)]
	FileCandidates [][3]string `json:"file_candidates"`
	// RunMeta 运行元数据
	RunMeta map[string]any `json:"run_meta,omitempty"`
	// UserRequest 用户原话（逐字、按序）：用户自己陈述的任务
	UserRequest string `json:"user_request"`
	// UserFeedback 被判定为工作反馈的用户追问（纠正/抱怨/补充要求）；
	// 任务解析未做判定时为 nil（model.py:222）
	UserFeedback []string `json:"user_feedback,omitempty"`
	// Requirements 全部用户消息汇聚的现行需求列表 [{"text","corrected"}]；
	// 后到覆盖先到；任务解析未报出时为空（model.py:225）
	Requirements []map[string]any `json:"requirements,omitempty"`
	// DeliveryRound 最近一次交付所在轮的起始用户消息（nil：未知）（model.py:228）
	DeliveryRound *string `json:"delivery_round,omitempty"`
	// DeliveryRoundSelected 该轮选择是否仍是 leader（主 agent）：仅此时交付物才被评审（model.py:231）
	DeliveryRoundSelected *bool `json:"delivery_round_selected,omitempty"`
}

// DiagnosisRequest 阶段二输入（model.py:237）。
type DiagnosisRequest struct {
	// RunID 运行标识
	RunID string `json:"run_id"`
	// Language 语言
	Language string `json:"language"`
	// NodesBySubagent 节点池
	NodesBySubagent map[string][]any `json:"nodes_by_subagent"`
	// UserAttribution 用户自述归因
	UserAttribution string `json:"user_attribution"`
	// TaskParse 阶段一产出
	TaskParse *TaskParseResult `json:"task_parse"`
	// Workspace 工作区路径（可空）
	Workspace *string `json:"workspace,omitempty"`
	// KeywordMode 关键词诊断模式（"rule"|"jev"，默认 rule）
	KeywordMode string `json:"keyword_mode"`
}

// DiagnosisResult 阶段二产出：Reward 维度信号或关键词/JEV 信号（model.py:248）。
// RewardPayload 携带完整校验通过的 Reward 提交（attribution.reward.v1：
// overall + categories + dimensions）供宿主整段展示；RewardOverall 保留为
// 紧凑展示摘要。
type DiagnosisResult struct {
	// RewardOverall Reward 摘要（可空）
	RewardOverall *RewardOverall `json:"reward_overall,omitempty"`
	// Signals 信号列表
	Signals []*DiagnosticSignal `json:"signals"`
	// SignalMode 信号模式（"reward"|"rule_jev"）
	SignalMode string `json:"signal_mode"`
	// RunMeta 运行元数据
	RunMeta map[string]any `json:"run_meta,omitempty"`
	// RewardPayload 完整 Reward 提交（可空）
	RewardPayload map[string]any `json:"reward_payload,omitempty"`
}

// SignalMark 归因 agent 在诊断信号上打的一个主题标记（model.py:282）。
// skill 标记必须携带 skill_key（工具层校验）；experience 标记留空。
// Relation 是 agent 对技能参与方式的备注，宿主不持久化。
type SignalMark struct {
	// Category 标记类别（"skill"|"experience"）
	Category string `json:"category"`
	// SkillKey 技能键（experience 标记为 nil）
	SkillKey *string `json:"skill_key,omitempty"`
	// Relation 参与方式备注（"uses_skill"|"caused_by_skill"，可空）
	Relation *string `json:"relation,omitempty"`
	// Source 标记来源（"rule"|"agent"，默认 agent）
	Source string `json:"source"`
}

// AttributionEntry 一条定位完成的归因条目（节点级或 span 级）（model.py:296）。
type AttributionEntry struct {
	// TextMD 条目正文（markdown）
	TextMD string `json:"text_md"`
	// StartNodeID 起始节点
	StartNodeID string `json:"start_node_id"`
	// EndNodeID 结束节点（可空）
	EndNodeID *string `json:"end_node_id,omitempty"`
	// AttrID 条目 id
	AttrID string `json:"attr_id"`
}

// ToDict 返回映射（model.py:300）。
func (a *AttributionEntry) ToDict() map[string]any {
	return map[string]any{
		"attr_id":       a.AttrID,
		"text_md":       a.TextMD,
		"start_node_id": a.StartNodeID,
		"end_node_id":   a.EndNodeID,
	}
}

// AttributionRunOutcome 归因运行终态，供宿主与前端消费（model.py:310）。
type AttributionRunOutcome struct {
	// Status 终态（"success"|"failed"）
	Status string `json:"status"`
	// FailureKind 失败种类（可空）
	FailureKind *string `json:"failure_kind,omitempty"`
	// ErrorDetail 失败详情（可空）
	ErrorDetail *string `json:"error_detail,omitempty"`
	// Completed 是否完整收口
	Completed bool `json:"completed"`
	// PendingSignalIDs 未收口信号
	PendingSignalIDs []string `json:"pending_signal_ids,omitempty"`
	// SkippedSignalIDs 被跳过信号（perfect 档）
	SkippedSignalIDs []string `json:"skipped_signal_ids,omitempty"`
	// WakeAttempted 是否发起过唤醒
	WakeAttempted bool `json:"wake_attempted"`
	// Counts 各台账写入计数
	Counts map[string]any `json:"counts,omitempty"`
	// TokenUsage 各阶段 token 用量
	TokenUsage map[string]any `json:"token_usage,omitempty"`
	// TrajectorySummary 轨迹叙述；成功运行恒非空（agent 提交或兜底文本）
	TrajectorySummary *string `json:"trajectory_summary,omitempty"`
}

// RewardDimension 转化为诊断信号前的一个 Reward 子维度（model.py:330）。
type RewardDimension struct {
	// Category 维度类别
	Category string `json:"category"`
	// Requirement 对应需求
	Requirement string `json:"requirement"`
	// Comment 评语
	Comment string `json:"comment"`
	// Score 分值
	Score float64 `json:"score"`
	// RelatedSignalIDs 关联信号
	RelatedSignalIDs []string `json:"related_signal_ids,omitempty"`
}

// LlmRequestEvent 一次 LLM 请求的实时状态（请求级粒度，model.py:341）。
type LlmRequestEvent struct {
	// RequestID 请求标识
	RequestID string `json:"request_id"`
	// Stage 所属阶段
	Stage string `json:"stage"`
	// CallKind 调用种类
	CallKind string `json:"call_kind"`
	// Status 状态（"succeeded"|"failed"）
	Status string `json:"status"`
	// StartedAtNs 开始时间（纳秒）
	StartedAtNs int64 `json:"started_at_ns"`
	// EndedAtNs 结束时间（纳秒，可空）
	EndedAtNs *int64 `json:"ended_at_ns,omitempty"`
	// AgentID agent 标识（可空）
	AgentID *string `json:"agent_id,omitempty"`
	// Iteration 迭代序号（可空）
	Iteration *int `json:"iteration,omitempty"`
	// Model 模型名（可空）
	Model *string `json:"model,omitempty"`
	// ResponsePreview 响应预览（可空）
	ResponsePreview *string `json:"response_preview,omitempty"`
	// ToolCalls 工具调用名列表
	ToolCalls []string `json:"tool_calls,omitempty"`
	// TokenUsage token 用量
	TokenUsage map[string]any `json:"token_usage,omitempty"`
	// RetryIndex 重试序号
	RetryIndex int `json:"retry_index"`
	// Error 错误（可空）
	Error *string `json:"error,omitempty"`
}

// ToDict 返回映射（model.py:359）。
func (e *LlmRequestEvent) ToDict() map[string]any {
	return map[string]any{
		"request_id":       e.RequestID,
		"stage":            e.Stage,
		"call_kind":        e.CallKind,
		"status":           e.Status,
		"started_at_ns":    e.StartedAtNs,
		"ended_at_ns":      e.EndedAtNs,
		"agent_id":         e.AgentID,
		"iteration":        e.Iteration,
		"model":            e.Model,
		"response_preview": e.ResponsePreview,
		"tool_calls":       append([]string(nil), e.ToolCalls...),
		"token_usage":      copyMap(e.TokenUsage),
		"retry_index":      e.RetryIndex,
		"error":            e.Error,
	}
}

// StatusSink 宿主注入的实时状态汇（model.py:383 Protocol）；不注入即零开销。
type StatusSink interface {
	// Report 接收一条 LLM 请求事件（不得向管线抛错）。
	Report(event *LlmRequestEvent)
}

// ──────────────────────────── 枚举 ────────────────────────────

// SignalSource 诊断信号来源枚举（model.py:21 SignalSource）。
type SignalSource string

const (
	// SignalSourceKeywordTool 工具错误关键词命中
	SignalSourceKeywordTool SignalSource = "keyword_tool"
	// SignalSourceKeywordUser 用户追问关键词命中
	SignalSourceKeywordUser SignalSource = "keyword_user"
	// SignalSourceReward Reward 维度转化
	SignalSourceReward SignalSource = "reward"
	// SignalSourceUser 用户显式反馈
	SignalSourceUser SignalSource = "user"
)

// ──────────────────────────── 常量 ────────────────────────────

// 信号层级闭集（model.py:28 SIGNAL_TIERS）与各档位常量。
const (
	// TierPerfect 完美（Reward 90-100 分）
	TierPerfect = "perfect"
	// TierFair 尚可
	TierFair = "fair"
	// TierWeak 薄弱
	TierWeak = "weak"
	// TierUncertain 不确定（规则信号默认档）
	TierUncertain = "uncertain"
)

// 归因运行终态与失败种类闭集（model.py:294 AttributionRunOutcome）。
const (
	// OutcomeSuccess 归因运行成功
	OutcomeSuccess = "success"
	// OutcomeFailed 归因运行失败（部分结果已保留）
	OutcomeFailed = "failed"
	// FailureKindTimeout 整体超时
	FailureKindTimeout = "timeout"
	// FailureKindTokensExceeded token 预算超限
	FailureKindTokensExceeded = "tokens_exceeded"
	// FailureKindError 运行错误
	FailureKindError = "error"
	// FailureKindIncomplete 迭代耗尽未收口
	FailureKindIncomplete = "incomplete"
)

// 信号模式闭集（model.py:264 signal_mode 二值）。
const (
	// SignalModeReward Reward 维度信号
	SignalModeReward = "reward"
	// SignalModeRuleJev 关键词/JEV 信号
	SignalModeRuleJev = "rule_jev"
)

// 关键词诊断模式闭集（model.py:250 keyword_mode 二值）。
const (
	// KeywordModeRule 规则模式
	KeywordModeRule = "rule"
	// KeywordModeJev JEV 判定模式
	KeywordModeJev = "jev"
)

// 信号标记类别闭集（model.py:283 SignalMark.category 二值）。
const (
	// MarkCategorySkill 技能标记
	MarkCategorySkill = "skill"
	// MarkCategoryExperience 经验标记
	MarkCategoryExperience = "experience"
)

const (
	// ruleTier 规则信号默认档位（model.py:30 _RULE_TIER）
	ruleTier = TierUncertain
	// jevWeakMin JEV 置信度 → weak 档下界（model.py:35）
	jevWeakMin = 90.0
	// jevUncertainMin JEV 置信度 → uncertain 档下界（model.py:36）
	jevUncertainMin = 70.0
)

// ──────────────────────────── 全局变量 ────────────────────────────

// signalTiers 信号层级闭集（model.py:28 SIGNAL_TIERS）
var signalTiers = map[string]bool{TierPerfect: true, TierFair: true, TierWeak: true, TierUncertain: true}

// ──────────────────────────── 导出函数 ────────────────────────────

// JevTier 把 JEV 置信度 [0,100] 映射到诊断档位（model.py:39）：
// [90,100] → weak，[70,90) → uncertain，<70 → fair。
func JevTier(confidence float64) string {
	if confidence >= jevWeakMin {
		return TierWeak
	}
	if confidence >= jevUncertainMin {
		return TierUncertain
	}
	return TierFair
}

// RewardTier 把 Reward 子维度分映射到档位（model.py:48，左闭右开区间）：
// 90-100 → perfect，75-90 → fair，其余 → weak。
func RewardTier(score float64) string {
	if score >= 90.0 && score <= 100.0 {
		return TierPerfect
	}
	if score >= 75.0 && score < 90.0 {
		return TierFair
	}
	return TierWeak
}

// IsSignalTier 判断层级是否在闭集内。
func IsSignalTier(tier string) bool {
	return signalTiers[tier]
}

// MakeSignalID 生成内容稳定的 diag-<24hex> 信号 id（model.py:57）：
// sha256(source \0 ts \0 text) 取前 24 位十六进制；ts 缺省按 0。
func MakeSignalID(text string, source SignalSource, tsNs int64) string {
	digest := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%s", string(source), tsNs, text)))
	return "diag-" + hex.EncodeToString(digest[:])[:24]
}

// NewSignalID 为手工创建的信号生成新随机 id（model.py:63）：diag-<24hex>。
func NewSignalID() string {
	return "diag-" + uuid.NewString()[:24]
}

// NewAttrID 为一条归因条目生成新 attr-<8hex> id（model.py:68）。
func NewAttrID() string {
	return "attr-" + uuid.NewString()[:8]
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// derefInt64OrZero 解引用可空 int64，nil 返回 0。
func derefInt64OrZero(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}

// stringValueOrEmpty 把 any 转字符串，nil 返回空串。
func stringValueOrEmpty(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// optionalInt 把 any 宽松转 int（浮点截断），非法返回 0（model.py:154 _optional_int 等价）。
func optionalInt(v any) int {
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

// copyMap 拷贝 map[string]any，nil 返回空表。
func copyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
