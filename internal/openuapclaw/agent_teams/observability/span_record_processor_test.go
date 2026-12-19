package observability

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// TestLazyOtlpPayload_一次编码 raw_json/sequences/logical_size 三读面共享
// 同一次编码结果（Python _LazyOtlpPayload._encode_once：惰性 + 单次）。
// Python: span_record_processor.py:41-101
func TestLazyOtlpPayload_一次编码(t *testing.T) {
	exp := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(exp))
	defer func() { _ = tp.Shutdown(testCtx()) }()
	tracer := tp.Tracer("t")
	span := startFixedSpan(t, tracer)
	span.SetAttributes(attribute.String(GenAIInputMessages, `[{"role":"user","content":"hi"}]`))
	span.End()

	var encodeCalls int
	payload := newLazyOtlpPayload(func() ([]byte, []AddressedSequence) {
		encodeCalls++
		return EncodeSpanWithAddressedSequences(exp.Ended()[0])
	})

	assert.Equal(t, 0, encodeCalls, "构造不触发编码")
	_ = payload.RawJSON()
	assert.Equal(t, 1, encodeCalls)
	assert.Len(t, payload.Sequences(), 1)
	_ = payload.LogicalSizeBytes()
	assert.Equal(t, 1, encodeCalls, "三读面共享同一次编码")
	_ = payload.RawJSON()
	assert.Equal(t, 1, encodeCalls)
}

// TestLazyOtlpPayload_并发一次编码 并发读面下编码函数只执行一次（-race）。
func TestLazyOtlpPayload_并发一次编码(t *testing.T) {
	exp := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(exp))
	defer func() { _ = tp.Shutdown(testCtx()) }()
	tracer := tp.Tracer("t")
	span := startFixedSpan(t, tracer)
	span.End()

	var encodeCalls int
	var mu sync.Mutex
	payload := newLazyOtlpPayload(func() ([]byte, []AddressedSequence) {
		mu.Lock()
		encodeCalls++
		mu.Unlock()
		return EncodeSpanWithAddressedSequences(exp.Ended()[0])
	})
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = payload.RawJSON()
		}()
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 1, encodeCalls)
}

// TestOtlpSpanRecord_身份等价 身份字段相等则记录等价，payload 不参与比较
// （Python dataclass compare=False：payload 是身份的派生物，比较它会强制提前编码）。
// Python: span_record_processor.py:103-127
func TestOtlpSpanRecord_身份等价(t *testing.T) {
	lazyA := newLazyOtlpPayload(func() ([]byte, []AddressedSequence) { return []byte("a"), nil })
	lazyB := newLazyOtlpPayload(func() ([]byte, []AddressedSequence) { return []byte("b"), nil })
	a := OtlpSpanRecord{payload: lazyA, TraceID: "t1", SpanID: "s1", StartTimeUnixNano: 1, EndTimeUnixNano: 2}
	b := OtlpSpanRecord{payload: lazyB, TraceID: "t1", SpanID: "s1", StartTimeUnixNano: 1, EndTimeUnixNano: 2}
	c := OtlpSpanRecord{payload: lazyA, TraceID: "t1", SpanID: "s2", StartTimeUnixNano: 1, EndTimeUnixNano: 2}
	assert.True(t, a.IdentityEqual(b), "同身份不同 payload 应等价")
	assert.False(t, a.IdentityEqual(c), "不同 span_id 不等价")
}

// TestStreamFrameRecord_字段与默认值 schema_version 默认 "1"。
// Python: span_record_processor.py:187-241 StreamFrameRecord
func TestStreamFrameRecord_字段与默认值(t *testing.T) {
	frame := NewStreamFrameRecord()
	assert.Equal(t, "1", frame.SchemaVersion)
	frame.SchemaVersion = "2"
	assert.Equal(t, "2", frame.SchemaVersion)
}

// TestSnapshotRecord_运行期生命周期 快照记录默认 lifecycle="running"。
// Python: span_record_processor.py:145-181
func TestSnapshotRecord_运行期生命周期(t *testing.T) {
	record := NewOtlpSpanSnapshotRecord()
	assert.Equal(t, "running", record.Lifecycle)
}
