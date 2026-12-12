package exporters

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// stubExporter 收集收到的 span 批次，供断言。
type stubExporter struct {
	batches [][]sdktrace.ReadOnlySpan
	flushed bool
	closed  bool
}

func (s *stubExporter) ExportSpans(_ context.Context, spans []sdktrace.ReadOnlySpan) error {
	s.batches = append(s.batches, spans)
	return nil
}
func (s *stubExporter) ForceFlush(_ context.Context) error { s.flushed = true; return nil }
func (s *stubExporter) Shutdown(_ context.Context) error   { s.closed = true; return nil }

// makeSpan 构造带一个属性、固定身份的只读 span。
func makeSpan(name string) sdktrace.ReadOnlySpan {
	return tracetest.SpanStub{
		Name:       name,
		Attributes: []attribute.KeyValue{attribute.String("k", "v")},
	}.Snapshot()
}

// TestCloneReadableSpan_仅属性被替换 身份字段逐项相等，attributes 全量替换。
func TestCloneReadableSpan_仅属性被替换(t *testing.T) {
	span := makeSpan("team-root")
	replacement := []attribute.KeyValue{attribute.String("new", "attrs")}

	clone := CloneReadableSpan(span, replacement)

	assert.Equal(t, span.Name(), clone.Name())
	assert.Equal(t, span.SpanContext(), clone.SpanContext())
	assert.Equal(t, span.Parent(), clone.Parent())
	assert.Equal(t, span.SpanKind(), clone.SpanKind())
	assert.Equal(t, span.StartTime(), clone.StartTime())
	assert.Equal(t, span.EndTime(), clone.EndTime())
	assert.Equal(t, span.Resource(), clone.Resource())
	assert.Equal(t, []attribute.KeyValue{attribute.String("new", "attrs")}, clone.Attributes())
	// 原 span 不突变
	assert.Equal(t, []attribute.KeyValue{attribute.String("k", "v")}, span.Attributes())
}

// TestTransformingSpanExporter_投影失败回退原始 transform 报错时导出原始 span。
func TestTransformingSpanExporter_投影失败回退原始(t *testing.T) {
	inner := &stubExporter{}
	exporter := NewTransformingSpanExporter(inner, func(span sdktrace.ReadOnlySpan) (sdktrace.ReadOnlySpan, error) {
		return nil, errors.New("boom")
	})
	span := makeSpan("llm-call")
	require.NoError(t, exporter.ExportSpans(t.Context(), []sdktrace.ReadOnlySpan{span}))
	require.Len(t, inner.batches, 1)
	require.Len(t, inner.batches[0], 1)
	// 回退为原始 span（未加 langfuse 键）
	assert.Equal(t, span.Name(), inner.batches[0][0].Name())
	assert.Equal(t, []attribute.KeyValue{attribute.String("k", "v")}, inner.batches[0][0].Attributes())
}

// TestTransformingSpanExporter_成功投影 transform 成功时导出投影副本。
func TestTransformingSpanExporter_成功投影(t *testing.T) {
	inner := &stubExporter{}
	exporter := NewTransformingSpanExporter(inner, func(span sdktrace.ReadOnlySpan) (sdktrace.ReadOnlySpan, error) {
		attrs := append(span.Attributes(), attribute.String("langfuse.observation.type", "span"))
		return CloneReadableSpan(span, attrs), nil
	})
	require.NoError(t, exporter.ExportSpans(t.Context(), []sdktrace.ReadOnlySpan{makeSpan("s")}))
	require.Len(t, inner.batches[0][0].Attributes(), 2)
}

// TestTransformingSpanExporter_委托 Exporter 访问器与 Shutdown 委托。
func TestTransformingSpanExporter_委托(t *testing.T) {
	inner := &stubExporter{}
	exporter := NewTransformingSpanExporter(inner, func(span sdktrace.ReadOnlySpan) (sdktrace.ReadOnlySpan, error) {
		return span, nil
	})
	assert.Same(t, inner, exporter.Exporter())
	require.NoError(t, exporter.Shutdown(t.Context()))
	assert.True(t, inner.closed)
}
