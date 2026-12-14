package observability

import (
	"reflect"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// error_reporting.go 错误成因到 OTel span 写入的集中归一。
// Python: extensions/observability/error_reporting.py。
// 异常的真实解释常在 str(exc) 之外（裸 asyncio.TimeoutError 渲染为空串，
// 而抛出层构造了带阶段/超时/块数的 error_message）。观测层写的每个错误
// span 都经本模块，使记录的成因遵循同一条优先链与同一脱敏策略：
// 1. 调用方 error_message 非空白；
// 2. 非空白 str(exception)；
// 3. 异常类型名（如 TimeoutError）；
// 4. 调用方兜底文本。

// ErrorReason 经共享优先链解析原始错误成因。
// Python: error_reporting.py:44-58 error_reason
func ErrorReason(exception error, errorMessage, defaultText string) string {
	if s := strings.TrimSpace(errorMessage); s != "" {
		return s
	}
	if exception != nil {
		if rendered := strings.TrimSpace(exception.Error()); rendered != "" {
			return rendered
		}
		return errorTypeName(exception)
	}
	return defaultText
}

// RecordSpanError 把一次错误结局写到 recording span 上并收口。
// 记录真实异常（保 traceback），status.description 写脱敏后的单行摘要，设
// error.type 与错误状态，然后收口。
// Python: error_reporting.py:61-119 record_span_error
// （Go 侧 stacktrace 脱敏未移植，RecordError 用原始异常——偏差 spec §4）
func RecordSpanError(span trace.Span, exception error, config *ObservabilityConfig) {
	recordSpanError(span, exception, "", "", "", config)
}

// recordSpanError 带完整参数的错误收口（error_message/default/error_type）。
// Python: error_reporting.py:61-119 record_span_error
func recordSpanError(span trace.Span, exception error, errorMessage, defaultText, errorType string, config *ObservabilityConfig) {
	if span == nil || !span.IsRecording() {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			logger.Warn(logComponent).Any("error", r).Msg("otel: record_span_error failed")
		}
	}()
	reason := RedactErrorSummary(ErrorReason(exception, errorMessage, defaultText), config)
	span.RecordError(exception)
	// Python: error_type 显式优先，否则取异常类名
	et := errorType
	if et == "" && exception != nil {
		et = errorTypeName(exception)
	}
	if et != "" {
		span.SetAttributes(attrString(ErrorType, et))
	}
	span.SetStatus(codes.Error, reason)
	span.End()
}

// attrString 组装字符串属性。
func attrString(key, value string) attribute.KeyValue {
	return attribute.String(key, value)
}

// errorTypeName 取错误的类型名。
// Python: type(exception).__name__
func errorTypeName(err error) string {
	if err == nil {
		return ""
	}
	// Go error 无类名——用动态类型的短名近似（偏差 spec §4）
	t := reflect.TypeOf(err)
	if t == nil {
		return "error"
	}
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Name() != "" {
		return t.Name()
	}
	return "error"
}
