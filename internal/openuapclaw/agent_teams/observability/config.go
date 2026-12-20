package observability

// ──────────────────────────── 结构体 ────────────────────────────

// ObservabilityConfig 可观测性运行时配置。
// Python: ObservabilityConfig (pydantic BaseModel)
type ObservabilityConfig struct {
	// Enabled 总开关，为 false 时 InitObservability 为 no-op
	Enabled bool
	// ServiceName OTel resource 属性 service.name
	ServiceName string
	// Exporter 导出器类型："otlp_grpc" | "otlp_http" | "console" | "file" | "langfuse"
	Exporter string
	// Endpoint OTLP 端点 URL（gRPC 默认 localhost:4317；HTTP 4318）
	Endpoint string
	// SampleRate 采样率（0.0 - 1.0）
	SampleRate float64
	// MaxAttributes 单 span 属性数上限（SpanLimits.AttributeCountLimit）。
	// Python: extensions/observability/config.py:78 max_attributes（默认 200）；
	// runtime.py:154 SpanLimits(max_attributes=config.max_attributes)
	MaxAttributes int
	// RedactPrompts 为 true 时哈希/截断 prompt 内容
	RedactPrompts bool
	// RedactCompletions 为 true 时哈希/截断 completion 内容
	RedactCompletions bool
	// AttributeValueMaxLength 字符串属性值硬上限
	AttributeValueMaxLength int
	// ExportTimeoutMs Span 导出器关闭超时
	ExportTimeoutMs int
	// GlobalInstrumentEnable 进程级 OTel HTTP 埋点开关（traceparent 传播）。
	// Python: extensions/observability/config.py:89 global_instrument_enable（默认 false）
	GlobalInstrumentEnable bool
	// LangfuseIngestionVersion Langfuse 摄取协议主版本（v4 追加 x-langfuse-ingestion-version: 4 头）
	// Python: extensions/observability/config.py:79 langfuse_ingestion_version
	LangfuseIngestionVersion int
	// LangfuseLegacyPromptProjection 为 true 时在 Langfuse 适配器额外发射废弃的
	// gen_ai.prompt.{i}.* / gen_ai.completion.{i}.* 属性（旧自建 Langfuse 兼容）
	// Python: extensions/observability/config.py:80 langfuse_legacy_prompt_projection
	LangfuseLegacyPromptProjection bool
	// LangfusePublicKey Langfuse OTLP 摄取公钥（与私钥同时非空才生成 Basic auth 头）
	// Python: extensions/observability/config.py:83 langfuse_public_key
	LangfusePublicKey string
	// LangfuseSecretKey Langfuse OTLP 摄取私钥
	// Python: extensions/observability/config.py:84 langfuse_secret_key
	LangfuseSecretKey string
	// TracesDir file 导出器根目录：每天一个 append-only 的 traces-<YYYY-MM-DD>.jsonl，
	// 每行独立单 span OTLP JSON 请求；所有 trace 共享文件，摄取端按 traceId 拆分
	// Python: extensions/observability/config.py:86 traces_dir
	TracesDir string
	// FileRetentionDays file 导出器按 mtime 惰性清理阈值（天），0 表示永久保留
	// Python: extensions/observability/config.py:87 file_retention_days
	FileRetentionDays int
}

// ──────────────────────────── 导出函数 ────────────────────────────

// DefaultObservabilityConfig 创建默认配置。
// Python: ObservabilityConfig() 无参默认值
func DefaultObservabilityConfig() *ObservabilityConfig {
	return &ObservabilityConfig{
		Enabled:                 true,
		ServiceName:             "uapclaw-agent-teams",
		Exporter:                "otlp_grpc",
		Endpoint:                "http://localhost:4317",
		SampleRate:              1.0,
		MaxAttributes:           200,
		RedactPrompts:           false,
		RedactCompletions:       false,
		AttributeValueMaxLength: 8192,
		ExportTimeoutMs:         5000,
		// file / langfuse 导出器新字段默认值（Python config.py:79-87）
		LangfuseIngestionVersion: 4,
		LangfusePublicKey:        "",
		LangfuseSecretKey:        "",
		TracesDir:                "./traces",
		FileRetentionDays:        7,
	}
}
