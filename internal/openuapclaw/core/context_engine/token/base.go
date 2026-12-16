package token

import (
	"github.com/uapclaw/uapclaw-go/internal/common/schema"
	llm_schema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// TokenCounter Token 计数器抽象接口。
// 提供文本、消息列表和工具定义的 Token 计数能力，
// 供 ContextStats 统计和 ContextWindow 构建时使用。
// 所有方法返回 (int, error)，调用方应检查 error 决定是否降级。
// Python: openjiuwen/core/context_engine/token/base.py (TokenCounter)
type TokenCounter interface {
	// Count 计算文本的 Token 数量
	Count(text string, model string) (int, error)
	// CountMessages 计算消息列表的 Token 数量
	CountMessages(messages []llm_schema.BaseMessage, model string) (int, error)
	// CountTools 计算工具定义的 Token 数量
	CountTools(tools []schema.ToolInfoInterface, model string) (int, error)
}

// ──────────────────────────── 结构体（计量元数据） ────────────────────────────

// TokenMeasurement 单次计量的完整结果（token 数 + 计量元数据）。
// Python: openjiuwen/core/context_engine/token/base.py TokenMeasurement
type TokenMeasurement struct {
	// Tokens 计得的 token 数
	Tokens int
	// Source 计量来源（native_tokenizer / string_length_fallback / not_reported）
	Source string
	// Estimated 是否为估算值
	Estimated bool
	// Tokenizer 计分器标识（native_tokenizer 时为 tokenizer 模型名）
	Tokenizer string
	// Model 计量所用模型名
	Model string
	// FallbackReason 降级原因，非降级为空
	FallbackReason string
	// FallbackTokenizerModel 降级时使用的计分器模型
	FallbackTokenizerModel string
}

// MeasurementReporter 可选元数据接口：声明计量来源与计分器标识。
// Python 的 TokenCounter 类属性 measurement_source / measurement_tokenizer。
// 计数器实现可选择性实现；analyzer 用类型探测读取（对齐 Python getattr）。
type MeasurementReporter interface {
	// MeasurementSource 计量来源标识
	MeasurementSource() string
	// MeasurementTokenizer 计分器标识
	MeasurementTokenizer() string
	// MeasurementEstimated 是否估算
	MeasurementEstimated() bool
	// MeasurementFallbackReason 降级原因
	MeasurementFallbackReason() string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NotReportedMeasurement 未上报计量的零值构造。
// Python: TokenMeasurement(tokens=0, source="not_reported")
func NotReportedMeasurement() TokenMeasurement {
	return TokenMeasurement{Source: "not_reported"}
}

// Measure 把一次 (int, error) 计数包装成带元数据的计量结果。
// Python: TokenCounter.measure/measure_messages/measure_tools 的默认实现（base.py L40-60）
func Measure(counter TokenCounter, fn func() (int, error), model string) TokenMeasurement {
	tokens, err := fn()
	if err != nil {
		return TokenMeasurement{Source: "not_reported", Model: model, FallbackReason: "count_error"}
	}
	m := TokenMeasurement{Tokens: tokens, Source: "not_reported", Model: model}
	if reporter, ok := counter.(MeasurementReporter); ok {
		m.Source = reporter.MeasurementSource()
		m.Tokenizer = reporter.MeasurementTokenizer()
		m.Estimated = reporter.MeasurementEstimated()
		m.FallbackReason = reporter.MeasurementFallbackReason()
	}
	return m
}
