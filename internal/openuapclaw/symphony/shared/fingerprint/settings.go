package fingerprint

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// ──────────────────────────── 常量 ────────────────────────────

// FingerprintSettings 显式的、与应用无关的指纹构建设置。
// 对齐 settings.py:14（frozen dataclass）：LLM 抽取/评估为显式开关（额外模型调用），
// 确定性元数据抽取与静态评估始终可用。
type FingerprintSettings struct {
	// EnableLLMExtraction 是否启用 LLM 抽取（默认 false）
	EnableLLMExtraction bool
	// EnableLLMEvaluation 是否启用 LLM 评估（默认 false）
	EnableLLMEvaluation bool
	// BatchSize 批大小（默认 16）
	BatchSize int
	// MaxConcurrency 最大并发（默认 4）
	MaxConcurrency int
	// BodyLimit 请求体上限（默认 16000）
	BodyLimit int
	// LLMMaxTokens LLM 最大 token（默认 2048；None→nil）
	LLMMaxTokens *int
	// LLMTimeout LLM 超时秒（None→nil）
	LLMTimeout *float64
	// EvidenceTextLimit 证据文本上限（默认 512）
	EvidenceTextLimit int
	// CacheEnabled 是否启用缓存（默认 true）
	CacheEnabled bool
	// ExtractionProtocolVersion 抽取协议版本（默认常量）
	ExtractionProtocolVersion string
	// EvaluationProtocolVersion 评估协议版本（默认常量）
	EvaluationProtocolVersion string
	// ConfigurationSignature 配置签名（默认空）
	ConfigurationSignature string
}

// ──────────────────────────── 常量 ────────────────────────────
// FingerprintSchemaVersion 指纹产物 schema 版本（对齐 settings.py:9）
const FingerprintSchemaVersion = "1.0"

// ExtractionProtocolVersion 抽取协议版本（对齐 settings.py:10）
const ExtractionProtocolVersion = "symphony-capability-extraction-v3"

// EvaluationProtocolVersion 评估协议版本（对齐 settings.py:11）
const EvaluationProtocolVersion = "symphony-capability-evaluation-v1"

// fingerprintSchemaVersionKey 签名载荷中的 schema 版本键
const fingerprintSchemaVersionKey = "schema_version"

// ──────────────────────────── 导出函数 ────────────────────────────
// NewFingerprintSettings 构造入口：零值字段补齐 Python dataclass 默认（validate_default 语义）
func NewFingerprintSettings(enableLLMExtraction, enableLLMEvaluation bool, batchSize, maxConcurrency, bodyLimit int,
	llmMaxTokens *int, llmTimeout *float64, evidenceTextLimit int, cacheEnabled bool,
	extractionProtocolVersion, evaluationProtocolVersion, configurationSignature string) (*FingerprintSettings, error) {
	s := &FingerprintSettings{
		EnableLLMExtraction:       enableLLMExtraction,
		EnableLLMEvaluation:       enableLLMEvaluation,
		BatchSize:                 batchSize,
		MaxConcurrency:            maxConcurrency,
		BodyLimit:                 bodyLimit,
		LLMMaxTokens:              llmMaxTokens,
		LLMTimeout:                llmTimeout,
		EvidenceTextLimit:         evidenceTextLimit,
		CacheEnabled:              cacheEnabled,
		ExtractionProtocolVersion: extractionProtocolVersion,
		EvaluationProtocolVersion: evaluationProtocolVersion,
		ConfigurationSignature:    configurationSignature,
	}
	s.applyDefaults()
	return s, nil
}

// DefaultFingerprintSettings 默认设置（对齐 dataclass 默认值：cache_enabled 默认 true）
func DefaultFingerprintSettings() *FingerprintSettings {
	s := &FingerprintSettings{CacheEnabled: true}
	s.applyDefaults()
	return s
}

// Signature 增量缓存校验的确定性签名。
// 对齐 settings.py:31 signature：schema_version + asdict 按 key 序紧凑 JSON 后 SHA256。
func (s *FingerprintSettings) Signature() string {
	payload := map[string]any{
		"schema_version":              FingerprintSchemaVersion,
		"enable_llm_extraction":       s.EnableLLMExtraction,
		"enable_llm_evaluation":       s.EnableLLMEvaluation,
		"batch_size":                  s.BatchSize,
		"max_concurrency":             s.MaxConcurrency,
		"body_limit":                  s.BodyLimit,
		"evidence_text_limit":         s.EvidenceTextLimit,
		"cache_enabled":               s.CacheEnabled,
		"extraction_protocol_version": s.ExtractionProtocolVersion,
		"evaluation_protocol_version": s.EvaluationProtocolVersion,
		"configuration_signature":     s.ConfigurationSignature,
	}
	if s.LLMMaxTokens != nil {
		payload["llm_max_tokens"] = *s.LLMMaxTokens
	} else {
		payload["llm_max_tokens"] = nil
	}
	if s.LLMTimeout != nil {
		payload["llm_timeout"] = *s.LLMTimeout
	} else {
		payload["llm_timeout"] = nil
	}
	canonical := canonicalJSONSorted(payload)
	sum := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(sum[:])
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// applyDefaults 补齐 dataclass 默认（零值字段未显式设置时）
func (s *FingerprintSettings) applyDefaults() {
	if s.BatchSize == 0 {
		s.BatchSize = 16
	}
	if s.MaxConcurrency == 0 {
		s.MaxConcurrency = 4
	}
	if s.BodyLimit == 0 {
		s.BodyLimit = 16000
	}
	if s.LLMMaxTokens == nil {
		tokens := 2048
		s.LLMMaxTokens = &tokens
	}
	if s.EvidenceTextLimit == 0 {
		s.EvidenceTextLimit = 512
	}
	if s.ExtractionProtocolVersion == "" {
		s.ExtractionProtocolVersion = ExtractionProtocolVersion
	}
	if s.EvaluationProtocolVersion == "" {
		s.EvaluationProtocolVersion = EvaluationProtocolVersion
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// canonicalJSONSorted 键序排序紧凑 JSON（ensure_ascii=True 等价：Go json.Marshal 默认转义非 ASCII 且 map 按 key 排序）
func canonicalJSONSorted(payload map[string]any) string {
	data, _ := json.Marshal(payload)
	return string(data)
}
