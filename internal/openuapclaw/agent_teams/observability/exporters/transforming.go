// Package exporters 提供 exporter 侧投影适配器：span 变换包装器与 Langfuse 投影。
// Python: openjiuwen/extensions/observability/exporters/（transforming.py / langfuse.py）
//
// 文件目录：
//
//	exporters/
//	├── doc.go           # 包文档
//	├── transforming.go  # TransformingSpanExporter + CloneReadableSpan
//	└── langfuse.go     # Langfuse 七映射投影与 OTLP HTTP 发运
//
// 对应 Python 代码：openjiuwen/extensions/observability/exporters/
package exporters

import (
	"context"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// ──────────────────────────── 结构体 ────────────────────────────

// TransformingSpanExporter 用逐 span 只读变换包裹一个 exporter。
// 每个已结束 span 被拷贝后交给 transform；被包裹 exporter 只见投影副本。
// 变换失败绝不丢遥测：记 Warn 后导出原始未变换 span。
// 只有被包裹 exporter 受影响——processor 链上其他订阅者看不到投影 span。
// Python: transforming.py:53 TransformingSpanExporter(SpanExporter)
type TransformingSpanExporter struct {
	inner     sdktrace.SpanExporter
	transform SpanTransform
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewTransformingSpanExporter 构造包装器。
// Python: transforming.py:__init__
func NewTransformingSpanExporter(inner sdktrace.SpanExporter, transform SpanTransform) *TransformingSpanExporter {
	return &TransformingSpanExporter{inner: inner, transform: transform}
}

// Exporter 返回被包裹的 exporter。
// Python: transforming.py:exporter property
func (e *TransformingSpanExporter) Exporter() sdktrace.SpanExporter { return e.inner }

// Export 导出每个 span 的变换副本，失败回退原始。
// Python: transforming.py:export()
func (e *TransformingSpanExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	projected := make([]sdktrace.ReadOnlySpan, 0, len(spans))
	for _, span := range spans {
		out, err := e.transform(span)
		if err != nil {
			logger.Warn(logger.ComponentTeam).
				Str("span_name", span.Name()).Err(err).
				Msg("otel: span transform failed - exporting original")
			out = span
		}
		projected = append(projected, out)
	}
	return e.inner.ExportSpans(ctx, projected)
}

// Shutdown 委托被包裹 exporter。
// 偏差：otel-go SpanExporter 接口无 ForceFlush（Python force_flush 只服务于缓冲型
// exporter；Go 侧 BatchSpanProcessor 不暴露 flush 面，file 分支直写盘无缓冲），故不实现。
// Python: transforming.py:force_flush
func (e *TransformingSpanExporter) Shutdown(ctx context.Context) error {
	return e.inner.Shutdown(ctx)
}

// CloneReadableSpan 返回 span 全量拷贝，仅以 attributes 替换其自身属性。
// 身份逐字保留：trace/span id、parent、resource、events、links、kind、status、
// 时间戳与 instrumentation scope 全部沿用原值，只替换属性映射。
// Python: transforming.py:27 clone_readable_span
func CloneReadableSpan(span sdktrace.ReadOnlySpan, attributes []attribute.KeyValue) sdktrace.ReadOnlySpan {
	stub := tracetest.SpanStubFromReadOnlySpan(span)
	stub.Attributes = attributes
	// Snapshot 拷贝属性切片，防后续突变；end time 沿用原值（已结束语义）
	return stub.Snapshot()
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// SpanTransform 只读 span 变换签名：返回新 span 不突变输入。
// Python 用 Callable[[ReadableSpan], ReadableSpan] + try/except；Go 显式 error 语义对齐回退分支。
// Python: transforming.py:23 SpanTransform
type SpanTransform func(span sdktrace.ReadOnlySpan) (sdktrace.ReadOnlySpan, error)
