package usage

import (
	"encoding/json"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ContextPartUsage 单个类别的用量。
// Python: ContextPartUsage
type ContextPartUsage struct {
	// Category 类别标识（与 map 键一致）
	Category string `json:"category"`
	// Tokens 该类别的 token 数
	Tokens int `json:"tokens"`
	// PercentageOfWindow 占窗口比例（0~1），窗口未知为 nil
	PercentageOfWindow *float64 `json:"percentage_of_window"`
	// PercentageOfInput 占权威输入总量比例（0~1），窗口未知为 nil
	// Python: ContextPartUsage.percentage_of_input (models.py L29)
	PercentageOfInput *float64 `json:"percentage_of_input"`
	// Estimated 是否为估算值
	Estimated bool `json:"estimated"`
	// Tokenizer 计分器标识
	// Python: ContextPartUsage.tokenizer (models.py L31)
	Tokenizer string `json:"tokenizer,omitempty"`
	// Carrier 承载体（system_message / context_message / tools）
	// Python: ContextPartUsage.carrier (models.py L32)
	Carrier string `json:"carrier,omitempty"`
	// Source 计量来源（tokenizer / provider_usage）
	Source string `json:"source"`
	// MeasurementSource 计量来源
	// Python: ContextPartUsage.measurement_source (models.py L34)
	MeasurementSource string `json:"measurement_source"`
	// FallbackReason 降级原因
	// Python: ContextPartUsage.fallback_reason (models.py L35)
	FallbackReason string `json:"fallback_reason,omitempty"`
	// FallbackTokenizerModel 降级计分器模型
	// Python: ContextPartUsage.fallback_tokenizer_model (models.py L36)
	FallbackTokenizerModel string `json:"fallback_tokenizer_model,omitempty"`
}

// ContextWindowUsage 上下文窗口用量。
// Python: ContextWindowUsage
type ContextWindowUsage struct {
	// LimitTokens 窗口上限，nil 表示未知
	LimitTokens *int `json:"limit_tokens"`
	// InputTokens 本轮输入 token，nil 表示未上报
	InputTokens *int `json:"input_tokens"`
	// OccupancyRate 占用率（0~1），窗口未知为 nil
	OccupancyRate *float64 `json:"occupancy_rate"`
	// TokensSource 输入量来源（provider_usage / local_estimate）
	TokensSource string `json:"tokens_source"`
	// LocalEstimatedInputTokens 本地估算输入量
	// Python: ContextWindowUsage.local_estimated_input_tokens (models.py L46)
	LocalEstimatedInputTokens int `json:"local_estimated_input_tokens"`
	// ReconciliationDeltaTokens provider 总量 − 本地估算，nil 表示无 provider 总量
	// Python: ContextWindowUsage.reconciliation_delta_tokens (models.py L47)
	ReconciliationDeltaTokens *int `json:"reconciliation_delta_tokens"`
	// ContextSnapshotID 快照标识
	// Python: ContextWindowUsage.context_snapshot_id (models.py L48)
	ContextSnapshotID string `json:"context_snapshot_id,omitempty"`
}

// RequestKVCacheUsage 单次请求的 KV cache 用量。
// Python: RequestKVCacheUsage
type RequestKVCacheUsage struct {
	// InputTokens provider 上报的输入 token
	InputTokens *int `json:"input_tokens"`
	// CacheReadTokens 缓存命中读入 token
	CacheReadTokens *int `json:"cache_read_tokens"`
	// CacheMissTokens 未命中 token（输入 − 命中）
	CacheMissTokens *int `json:"cache_miss_tokens"`
	// CacheWriteTokens 缓存写 token 数（nil=未上报）
	// Python: RequestKVCacheUsage.cache_write_tokens (models.py L58)
	CacheWriteTokens *int `json:"cache_write_tokens"`
	// HitRate 命中率（0~1）
	HitRate *float64 `json:"hit_rate"`
	// Status 上报状态（reported / not_reported）
	Status string `json:"status"`
	// Source 数据来源
	Source string `json:"source"`
	// Authoritative 是否为 provider 权威值
	// Python: RequestKVCacheUsage.authoritative (models.py L61)
	Authoritative bool `json:"authoritative"`
	// MissTokensDerived miss 是否为派生值（input − read）
	// Python: RequestKVCacheUsage.miss_tokens_derived (models.py L62)
	MissTokensDerived bool `json:"miss_tokens_derived"`
	// CacheMode 缓存模式
	// Python: RequestKVCacheUsage.cache_mode (models.py L63)
	CacheMode string `json:"cache_mode,omitempty"`
	// CacheScope 缓存作用域
	// Python: RequestKVCacheUsage.cache_scope (models.py L64)
	CacheScope string `json:"cache_scope,omitempty"`
	// InvalidReason 无效原因（聚合器据此记 invalid）
	// Python: RequestKVCacheUsage.invalid_reason (models.py L65)
	InvalidReason string `json:"invalid_reason,omitempty"`
}

// SessionKVCacheUsage 会话级 KV cache 聚合。
// Python: SessionKVCacheUsage
type SessionKVCacheUsage struct {
	// Scope 聚合范围，固定 "session"
	// Python: SessionKVCacheUsage.scope (models.py L71)
	Scope string `json:"scope"`
	// AggregationMethod 聚合方式，固定 "token_weighted"
	// Python: SessionKVCacheUsage.aggregation_method (models.py L72)
	AggregationMethod string `json:"aggregation_method"`
	// AggregationKey 聚合作用域键（13 键展开）
	// Python: SessionKVCacheUsage.aggregation_key (models.py L73)
	AggregationKey map[string]any `json:"aggregation_key"`
	// CallsTotal 调用总次数
	CallsTotal int `json:"calls_total"`
	// CallsObserved 上报完整的次数
	CallsObserved int `json:"calls_observed"`
	// CallsPartial 只上报了输入的次数
	CallsPartial int `json:"calls_partial"`
	// CallsNotReported 完全未上报的次数
	CallsNotReported int `json:"calls_not_reported"`
	// InputTokensTotal 输入 token 合计
	InputTokensTotal int `json:"input_tokens_total"`
	// CacheReadTokensTotal 命中 token 合计
	CacheReadTokensTotal int `json:"cache_read_tokens_total"`
	// CacheMissTokensTotal 未命中 token 合计
	// Python: SessionKVCacheUsage.cache_miss_tokens_total (models.py L79)
	CacheMissTokensTotal int `json:"cache_miss_tokens_total"`
	// CacheWriteTokensTotal 缓存写 token 合计（仅全量覆盖时非 nil）
	// Python: SessionKVCacheUsage.cache_write_tokens_total (models.py L80)
	CacheWriteTokensTotal *int `json:"cache_write_tokens_total"`
	// CacheWriteCoverage 写覆盖度（none / partial / complete）
	// Python: SessionKVCacheUsage.cache_write_coverage (models.py L81)
	CacheWriteCoverage string `json:"cache_write_coverage"`
	// AverageInputPerCall 单次平均输入
	// Python: SessionKVCacheUsage.average_input_per_call (models.py L82)
	AverageInputPerCall *float64 `json:"average_input_per_call"`
	// WeightedHitRate token 加权命中率
	WeightedHitRate *float64 `json:"weighted_hit_rate"`
	// AverageCacheReadPerCall 单次平均命中
	// Python: SessionKVCacheUsage.average_cache_read_per_call (models.py L84)
	AverageCacheReadPerCall *float64 `json:"average_cache_read_per_call"`
	// AverageCacheMissPerCall 单次平均未命中
	// Python: SessionKVCacheUsage.average_cache_miss_per_call (models.py L85)
	AverageCacheMissPerCall *float64 `json:"average_cache_miss_per_call"`
	// Status 聚合状态
	Status string `json:"status"`
	// DataQuality 数据完整度（full / partial / not_reported）
	DataQuality string `json:"data_quality"`
}

// ContextUsageSnapshot 上下文用量快照（context-usage.v1）。
// 字段名与前端校验一一对应：缺 event_type / schema_version / phase /
// request_id / product_session_id / context_window / parts 中任一项，前端整条丢弃。
// Python: ContextUsageSnapshot
type ContextUsageSnapshot struct {
	// EventType 事件类型，固定 context.usage
	EventType string `json:"event_type"`
	// SchemaVersion 协议版本，固定 context-usage.v1
	SchemaVersion string `json:"schema_version"`
	// Phase 采集时点（pre_call / post_call / post_compact）
	Phase string `json:"phase"`
	// RequestID 请求标识
	RequestID string `json:"request_id"`
	// SessionID 会话标识
	SessionID string `json:"session_id"`
	// ProductSessionID 产品侧会话标识（前端靠它归属）
	ProductSessionID string `json:"product_session_id"`
	// ExecutionSessionID 执行侧会话标识（团队成员共享产品会话时用它区分）
	// Python: ContextUsageSnapshot.execution_session_id（models.py L108）
	ExecutionSessionID string `json:"execution_session_id,omitempty"`
	// ContextOwnerID 上下文归属方（team|member|session|context 拼接）
	// Python: ContextUsageSnapshot.context_owner_id（models.py L109）
	ContextOwnerID string `json:"context_owner_id,omitempty"`
	// AgentID agent 标识
	AgentID string `json:"agent_id,omitempty"`
	// TeamID 团队标识（无团队为空串）
	TeamID string `json:"team_id"`
	// MemberName 团队成员名（非团队为空串）
	MemberName string `json:"member_name"`
	// Role 团队角色（leader / teammate，非团队为空）
	Role string `json:"role,omitempty"`
	// InvocationID 本次 agent 执行标识
	// Python: ContextUsageSnapshot.invocation_id（models.py L111）
	InvocationID string `json:"invocation_id,omitempty"`
	// ParentInvocationID 父级执行标识
	// Python: ContextUsageSnapshot.parent_invocation_id（models.py L112）
	ParentInvocationID string `json:"parent_invocation_id,omitempty"`
	// DelegationID 委派链上的任务标识
	// Python: ContextUsageSnapshot.delegation_id（models.py L113）
	DelegationID string `json:"delegation_id,omitempty"`
	// AgentPath 调用链路径
	AgentPath []string `json:"agent_path"`
	// Depth 调用深度
	Depth int `json:"depth"`
	// CacheIdentity provider 侧缓存身份
	// Python: ContextUsageSnapshot.cache_identity（models.py L116）
	CacheIdentity string `json:"cache_identity,omitempty"`
	// ParentCacheIdentity 父级缓存身份
	// Python: ContextUsageSnapshot.parent_cache_identity（models.py L117）
	ParentCacheIdentity string `json:"parent_cache_identity,omitempty"`
	// CacheMode 缓存模式（provider / ...）
	// Python: ContextUsageSnapshot.cache_mode（models.py L118）
	CacheMode string `json:"cache_mode,omitempty"`
	// CacheScope 缓存作用域（session / ...）
	// Python: ContextUsageSnapshot.cache_scope（models.py L119）
	CacheScope string `json:"cache_scope,omitempty"`
	// ContextWindow 窗口用量
	ContextWindow ContextWindowUsage `json:"context_window"`
	// Parts 分类用量
	Parts map[string]ContextPartUsage `json:"parts"`
	// SessionKVCacheHitRate 会话级加权命中率，nil 输出 null
	SessionKVCacheHitRate *float64 `json:"session_kv_cache_hit_rate"`
	// RequestCache 本轮 KV cache 用量
	RequestCache RequestKVCacheUsage `json:"request_kv_cache"`
	// SessionCache 会话级 KV cache 聚合
	SessionCache *SessionKVCacheUsage `json:"session_kv_cache,omitempty"`
	// Sequence 会话内自增序号
	// Python: ContextUsageSnapshot.sequence (models.py L128)
	Sequence int `json:"sequence"`
	// Provider 模型提供方
	// Python: ContextUsageSnapshot.provider (models.py L129)
	Provider string `json:"provider,omitempty"`
	// Model 模型名
	// Python: ContextUsageSnapshot.model (models.py L130)
	Model string `json:"model,omitempty"`
	// Deployment 部署端点
	// Python: ContextUsageSnapshot.deployment (models.py L131)
	Deployment string `json:"deployment,omitempty"`
	// Timestamp ISO8601 UTC 时间戳
	// Python: ContextUsageSnapshot.timestamp (models.py L132)
	Timestamp string `json:"timestamp"`
	// ContextSnapshotID 上下文快照标识
	// Python: ContextUsageSnapshot.context_snapshot_id (models.py L133)
	ContextSnapshotID string `json:"context_snapshot_id,omitempty"`
	// ContextChanges 上下文变化段
	// Python: ContextUsageSnapshot.context_changes (models.py L134)
	ContextChanges map[string]any `json:"context_changes"`
	// MeasurementCache 缓存命中公共信息
	// Python: ContextUsageSnapshot.measurement_cache (models.py L135)
	MeasurementCache map[string]any `json:"measurement_cache"`
	// KVCache KV cache 四段（request/session/measurement_cache/context_changes/management/diagnostics）
	// Python: ContextUsageSnapshot.kv_cache (models.py L138)
	KVCache map[string]any `json:"kv_cache"`
	// Measurement 计量元数据段
	// Python: ContextUsageSnapshot.measurement (models.py L143)
	Measurement *ContextUsageMeasurement `json:"measurement"`
}

// ContextUsageMeasurement 快照的计量元数据段。
// Python: usage/models.py ContextUsageMeasurement (L121)
type ContextUsageMeasurement struct {
	// CategorySource 分类计量的合并来源
	CategorySource string `json:"category_source"`
	// TotalSource 总量来源
	TotalSource string `json:"total_source"`
	// Tokenizer 计分器标识，nil 输出 null
	Tokenizer *string `json:"tokenizer"`
	// Estimated 是否含估算分类
	Estimated bool `json:"estimated"`
	// AuthoritativeTotal provider 总量是否为权威
	AuthoritativeTotal bool `json:"authoritative_total"`
	// MeasurementVersion 计量协议版本
	// Python: ContextUsageMeasurement.measurement_version (models.py L126)
	MeasurementVersion string `json:"measurement_version"`
	// ContextSnapshotID 上下文快照标识
	ContextSnapshotID string `json:"context_snapshot_id,omitempty"`
}

// ContextWindowTokenReport 请求级上下文窗口 token 报表（调模型前冻结）。
// Python: usage/models.py ContextWindowTokenReport (L143+)
type ContextWindowTokenReport struct {
	// ContextSnapshotID 快照标识
	ContextSnapshotID string `json:"context_snapshot_id"`
	// ContextID 上下文标识
	ContextID string `json:"context_id"`
	// SessionID 会话标识
	SessionID string `json:"session_id"`
	// ProductSessionID 产品侧会话标识
	ProductSessionID string `json:"product_session_id,omitempty"`
	// ExecutionSessionID 执行侧会话标识
	ExecutionSessionID string `json:"execution_session_id,omitempty"`
	// ContextOwnerID 上下文归属方
	ContextOwnerID string `json:"context_owner_id,omitempty"`
	// AgentID agent 标识
	AgentID string `json:"agent_id,omitempty"`
	// TeamID 团队标识
	TeamID string `json:"team_id,omitempty"`
	// MemberName 团队成员名
	MemberName string `json:"member_name,omitempty"`
	// InvocationID 本次 agent 执行标识
	InvocationID string `json:"invocation_id,omitempty"`
	// ParentInvocationID 父级执行标识
	ParentInvocationID string `json:"parent_invocation_id,omitempty"`
	// DelegationID 委派链任务标识
	DelegationID string `json:"delegation_id,omitempty"`
	// AgentPath 调用链路径
	AgentPath []string `json:"agent_path"`
	// Depth 调用深度
	Depth int `json:"depth"`
	// CacheIdentity provider 侧缓存身份
	CacheIdentity string `json:"cache_identity,omitempty"`
	// ParentCacheIdentity 父级缓存身份
	ParentCacheIdentity string `json:"parent_cache_identity,omitempty"`
	// CacheMode 缓存模式
	CacheMode string `json:"cache_mode,omitempty"`
	// CacheScope 缓存作用域
	CacheScope string `json:"cache_scope,omitempty"`
	// MessageRevision 保留消息的单调修订号
	MessageRevision int `json:"message_revision"`
	// PromptRevision 系统提示词组件修订号
	PromptRevision int `json:"prompt_revision"`
	// SkillsRevision 技能组件修订号
	SkillsRevision int `json:"skills_revision"`
	// AttachmentRevision 附件组件修订号
	AttachmentRevision int `json:"attachment_revision"`
	// ToolsSignature 工具签名
	ToolsSignature string `json:"tools_signature"`
	// TokenizerIdentity 计分器标识
	TokenizerIdentity string `json:"tokenizer_identity"`
	// ComponentSignatures 组件签名（system_prompt/skills/attachments/tools/messages）
	ComponentSignatures map[string]string `json:"component_signatures"`
	// Parts 各分类计量结果
	Parts map[string]ContextPartUsage `json:"parts"`
	// ContextWindow 窗口用量
	ContextWindow ContextWindowUsage `json:"context_window"`
	// ContextStats 窗口统计
	ContextStats map[string]any `json:"context_stats"`
	// Measurement 计量元数据
	Measurement ContextUsageMeasurement `json:"measurement"`
	// MeasurementCache 量测缓存公共信息（hit/reused_parts/recomputed_parts）
	MeasurementCache map[string]any `json:"measurement_cache"`
	// ContextChanges 相对上次报表的变化
	ContextChanges map[string]any `json:"context_changes"`
}

// ──────────────────────────── 枚举 ────────────────────────────

// 快照采集时点。
const (
	// PhasePreCall 模型调用前
	PhasePreCall = "pre_call"
	// PhasePostCall 模型调用后
	PhasePostCall = "post_call"
	// PhasePostCompact 压缩后
	PhasePostCompact = "post_compact"
)

// ──────────────────────────── 常量 ────────────────────────────

// 上下文用量分类。
const (
	// CategorySystemPrompt 系统提示词
	CategorySystemPrompt = "system_prompt"
	// CategoryTools 工具定义
	CategoryTools = "tools"
	// CategorySkills 技能
	CategorySkills = "skills"
	// CategoryMessages 消息
	CategoryMessages = "messages"
	// CategoryMemory 记忆分类（归一后折叠进 system_prompt）
	// Python: ContextCategory.MEMORY (models.py L16)
	CategoryMemory = "memory"
)

// MeasurementVersionV1 计量协议版本。
const MeasurementVersionV1 = "1"

// SchemaVersion 事件协议版本。
const SchemaVersion = "context-usage.v1"

// EventTypeContextUsage 事件类型。
const EventTypeContextUsage = "context.usage"

// ToMap 把快照转成流载荷 map（json tag 直接驱动，无字段映射）。
// 存在原因：ParseStreamChunk 对 context.usage 只认 map[string]any（WS 协议约束，
// 结构体会被断言丢成空载荷），且前端按 v1 字段名逐项校验。
// Python: snapshot.model_dump(mode="json")——pydantic 的 dict 出口即本方法。
// （2026-12-30 用户裁决：收敛此前 engine/rail 两处各自的 marshal→unmarshal
// 重复实现为本单点，json tag 是唯一事实源。）
func (s ContextUsageSnapshot) ToMap() map[string]any {
	raw, err := json.Marshal(s)
	if err != nil {
		// ContextUsageSnapshot 全字段可序列化（string/int/map），marshal 不会失败；
		// 兜底空 map 语义同 Python model_dump 失败面（上层 Warn 后丢帧）。
		return map[string]any{}
	}
	payload := map[string]any{}
	_ = json.Unmarshal(raw, &payload)
	return payload
}

// upstreamUsage 判断模型是否上报了可用的输入量。
func providerInputTokens(meta *schema.UsageMetadata) *int {
	if meta == nil || meta.InputTokens <= 0 {
		return nil
	}
	input := meta.InputTokens
	return &input
}
