package schema

// ──────────────────────────── 结构体 ────────────────────────────

// UsageMetadata 模型调用用量元数据，记录 token 消耗、延迟和费用信息。
// 所有数值字段默认为零值，保证实例化时无需提供任何参数。
// Python: openjiuwen/core/foundation/llm/schema/message.py (UsageMetadata)
type UsageMetadata struct {
	// Code 状态码，0 表示成功
	Code int `json:"code"`
	// ErrMsg 错误消息
	ErrMsg string `json:"err_msg"`
	// Prompt 提示词
	Prompt string `json:"prompt"`
	// TaskID 任务 ID
	TaskID string `json:"task_id"`
	// ModelName 模型名称
	ModelName string `json:"model_name"`
	// TotalLatency 总延迟（秒）
	TotalLatency float64 `json:"total_latency"`
	// FirstTokenTime 首个 token 时间
	FirstTokenTime string `json:"first_token_time"`
	// RequestStartTime 请求开始时间
	RequestStartTime string `json:"request_start_time"`
	// InputTokens 输入 token 数
	InputTokens int `json:"input_tokens"`
	// OutputTokens 输出 token 数
	OutputTokens int `json:"output_tokens"`
	// TotalTokens 总 token 数
	TotalTokens int `json:"total_tokens"`
	// CacheTokens 缓存 token 数
	CacheTokens int `json:"cache_tokens"`
	// CacheReadTokens 缓存读 token 数（nil=provider 未上报；与 CacheWriteTokens 分离的归一形态）
	CacheReadTokens *int `json:"cache_read_tokens,omitempty"`
	// CacheMissTokens 缓存 miss token 数（nil=未上报）
	CacheMissTokens *int `json:"cache_miss_tokens,omitempty"`
	// CacheWriteTokens 缓存写 token 数（nil=未上报）
	CacheWriteTokens *int `json:"cache_write_tokens,omitempty"`
	// CacheCreationTokens 缓存创建（写）token 数，独立提取形态（nil=未暴露）
	// Python: schema/message.py:38 UsageMetadata.cache_creation_input_tokens
	CacheCreationTokens *int `json:"cache_creation_input_tokens,omitempty"`
	// ReasoningTokens 推理/思考 token 数（output_tokens 的子集；nil=未上报）
	ReasoningTokens *int `json:"reasoning_tokens,omitempty"`
	// CacheStatus 缓存用量观测状态（"observed"=已观测到缓存用量）
	CacheStatus string `json:"cache_status,omitempty"`
	// CacheSource 缓存用量来源（"provider_usage"）
	CacheSource string `json:"cache_source,omitempty"`
	// CacheAuthoritative 缓存读值是否权威（legacy cache_tokens 不具权威性）
	CacheAuthoritative bool `json:"cache_authoritative,omitempty"`
	// InputCost 输入费用
	InputCost float64 `json:"input_cost"`
	// OutputCost 输出费用
	OutputCost float64 `json:"output_cost"`
	// TotalCost 总费用
	TotalCost float64 `json:"total_cost"`
	// TtftSeconds 首 chunk 的相对延迟（秒）。与 FirstTokenTime 是两种东西：
	// 后者是「首 token 时刻」（与 RequestStartTime 同族的时刻字符串），
	// 这里是「等了多久」。分开之后 OTel 侧与按字段名理解的下游不会对同一
	// 字段给出两种解释。
	// Python: schema/message.py:44 UsageMetadata.ttft_seconds
	TtftSeconds *float64 `json:"ttft_seconds,omitempty"`
	// InterTokenLatencyMs 流式时延指标，由流式生产者（ReAct 引擎按调用回填
	// TTFT / inter-token 时延）写回；OTel 消费方读这些键打 span 属性。
	// Python: schema/message.py:46（毫秒，与 TtftSeconds 的秒不可混用）
	InterTokenLatencyMs *float64 `json:"inter_token_latency_ms,omitempty"`
	// ReasoningDurationMs 推理时长（毫秒）。上游零生产者字段落位（D-22.4-2
	// 先例）：Python 全仓无生产者，仅 legacy tracer_otel 读取（该发射面按
	// D-22.4-1 不移植）。
	// Python: schema/message.py:47
	ReasoningDurationMs *float64 `json:"reasoning_duration_ms,omitempty"`
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewUsageMetadata 创建 UsageMetadata 实例，所有数值字段默认为零值。
// Python: UsageMetadata() — Pydantic BaseModel 默认值即零值
func NewUsageMetadata() *UsageMetadata {
	return &UsageMetadata{}
}
