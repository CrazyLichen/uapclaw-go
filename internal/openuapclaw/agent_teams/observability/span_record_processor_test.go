package observability

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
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

// fakeRecordSink 三能力齐备的 fake consumer（记录调用顺序，线程安全）。
type fakeRecordSink struct {
	mu      sync.Mutex
	records []OtlpSpanRecord
	snaps   []OtlpSpanSnapshotRecord
	frames  []StreamFrameRecord
	// onConsume 可注入回调（返回 error 模拟 consumer 失败无法在接口面表达——
	// Python 侧 consumer 内部吞异常后告警，Go 同构：consumer 内自行处理）
	onConsume func()
}

func (f *fakeRecordSink) Consume(r OtlpSpanRecord) {
	if f.onConsume != nil {
		f.onConsume()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records = append(f.records, r)
}

func (f *fakeRecordSink) ConsumeSnapshot(r OtlpSpanSnapshotRecord) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.snaps = append(f.snaps, r)
}

func (f *fakeRecordSink) ConsumeStreamFrame(r StreamFrameRecord) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.frames = append(f.frames, r)
}

func (f *fakeRecordSink) counts() (int, int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.records), len(f.snaps), len(f.frames)
}

// newTestEndedSpan 开一个带数组属性的已结束测试 span 并等待采集。
func newTestEndedSpan(t *testing.T, tracer trace.Tracer) sdktrace.ReadOnlySpan {
	t.Helper()
	span := startFixedSpan(t, tracer)
	span.SetAttributes(
		attribute.String(GenAIInputMessages, `[{"role":"user","content":"hi"}]`),
		attribute.String(GenAIConversationID, "sess-1"),
		attribute.String(UCRunID, "run-1"),
	)
	span.End()
	spans := recorderOf(t, tracer).Ended()
	if len(spans) == 0 {
		t.Fatal("应采集到已结束 span")
	}
	return spans[len(spans)-1]
}

// recorderOf 从 provider 导出器回收 recorder（测试桩装配用）。
func recorderOf(t *testing.T, tracer trace.Tracer) *tracetest.SpanRecorder {
	t.Helper()
	rec := tracerSpans[tracer]
	if rec == nil {
		t.Fatal("未注册 tracer 的 recorder")
	}
	return rec
}

// tracerSpans 测试桩：tracer → recorder（包级注册，recorderOf 读取）
var tracerSpans = map[trace.Tracer]*tracetest.SpanRecorder{}

// TestSpanRecordProcessor_OnEnd_整Record编码扇出 结束 span → consumer 收到
// 带寻址引用的完整 record，路由属性进路由字段。
func TestSpanRecordProcessor_OnEnd_整Record编码扇出(t *testing.T) {
	exp := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(exp))
	defer func() { _ = tp.Shutdown(testCtx()) }()
	tracer := tp.Tracer("t")
	tracerSpans[tracer] = exp

	ended := newTestEndedSpan(t, tracer)
	processor := NewSpanRecordProcessor()
	sink := &fakeRecordSink{}
	processor.AddConsumer(sink)

	processor.OnEnd(ended)
	records, _, _ := sink.counts()
	if records != 1 {
		t.Fatalf("应收到 1 条 record，实际 %d", records)
	}
	record := sink.records[0]
	if record.TraceID != ended.SpanContext().TraceID().String() {
		t.Fatal("trace_id 不符")
	}
	if record.SessionID == nil || *record.SessionID != "sess-1" {
		t.Fatalf("session 路由字段不符: %v", record.SessionID)
	}
	if record.RunID == nil || *record.RunID != "run-1" {
		t.Fatalf("run 路由字段不符: %v", record.RunID)
	}
	assert.Len(t, record.Sequences(), 1, "payload 应带寻址序列")
	if !strings.Contains(string(record.RawJSON()), SequenceReferencePrefix) {
		t.Fatal("raw json 应含 @oj-seq 引用")
	}
	if record.RecordRevision != 1 || record.Lifecycle != "final" {
		t.Fatalf("revision/lifecycle 默认不符: %d/%s", record.RecordRevision, record.Lifecycle)
	}
}

// TestSpanRecordProcessor_消费者身份去重 同一 consumer add 两次只注册一份。
func TestSpanRecordProcessor_消费者身份去重(t *testing.T) {
	processor := NewSpanRecordProcessor()
	sink := &fakeRecordSink{}
	processor.AddConsumer(sink)
	processor.AddConsumer(sink)
	processor.OnEnd(newTestEndedSpan(t, newTracedTracer(t)))
	records, _, _ := sink.counts()
	if records != 1 {
		t.Fatalf("身份去重失败，收到 %d 条", records)
	}
}

// TestSpanRecordProcessor_注销进行中拒绝注册 remove 未完成窗口内 add 报错
// （Python :348-356 accepting=false 期间再注册 → RuntimeError）。
func TestSpanRecordProcessor_注销进行中拒绝注册(t *testing.T) {
	processor := NewSpanRecordProcessor()
	sink := &fakeRecordSink{}
	processor.AddConsumer(sink)
	// 阻塞 onConsume 以制造 in_flight 窗口
	release := make(chan struct{})
	sink.onConsume = func() { <-release }
	done := make(chan struct{})
	go func() {
		processor.OnEnd(newTestEndedSpan(t, newTracedTracer(t)))
		close(done)
	}()
	// 等 consumer 进入回调
	time.Sleep(50 * time.Millisecond)
	// 注销（等待在途回调，由另一 goroutine 释放）
	removeDone := make(chan struct{})
	go func() {
		_ = processor.RemoveConsumer(sink, 500)
		close(removeDone)
	}()
	// 注销进行中（accepting=false）再注册 → 报错；
	// 轮询等待注销侧进入 accepting=false 窗口（OnEnd 仍阻塞，窗口必在）
	var err error
	for i := 0; i < 100; i++ {
		err = processor.AddConsumer(sink)
		if err != nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(release)
	<-removeDone
	<-done
	if err == nil {
		t.Fatal("注销进行中再注册应报错")
	}
}

// TestSpanRecordProcessor_快照Revision单调 on_start/publish_snapshot 逐次递增；
// 结束后 revision 表清空。
func TestSpanRecordProcessor_快照Revision单调(t *testing.T) {
	exp := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(exp))
	defer func() { _ = tp.Shutdown(testCtx()) }()
	tracer := tp.Tracer("t")
	tracerSpans[tracer] = exp

	processor := NewSpanRecordProcessor()
	sink := &fakeRecordSink{}
	processor.AddConsumer(sink)

	_, sdkSpan := tracer.Start(testCtx(), "golden-span",
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(attribute.String(GenAIConversationID, "sess-2")))
	rwSpan := sdkSpan.(sdktrace.ReadWriteSpan)
	processor.OnStart(testCtx(), rwSpan)
	processor.PublishSnapshot(rwSpan, "attributes")
	_, snaps, _ := sink.counts()
	if snaps != 2 {
		t.Fatalf("started+attributes 应产生 2 份快照，实际 %d", snaps)
	}
	if sink.snaps[0].RecordRevision >= sink.snaps[1].RecordRevision {
		t.Fatalf("revision 应单调递增: %d -> %d", sink.snaps[0].RecordRevision, sink.snaps[1].RecordRevision)
	}
	if sink.snaps[0].Lifecycle != "running" || sink.snaps[1].UpdateKind != "attributes" {
		t.Fatal("快照 lifecycle/update_kind 不符")
	}
	rwSpan.End()
	processor.OnEnd(rwSpan)
	records, _, _ := sink.counts()
	if records != 1 {
		t.Fatalf("结束应产生 1 条 record，实际 %d", records)
	}
}

// TestSpanRecordProcessor_流帧直通 publish_stream_frame 逐帧到达，不经 revision。
func TestSpanRecordProcessor_流帧直通(t *testing.T) {
	processor := NewSpanRecordProcessor()
	sink := &fakeRecordSink{}
	processor.AddConsumer(sink)
	for i := 0; i < 3; i++ {
		frame := NewStreamFrameRecord()
		frame.Sequence = int64(i)
		frame.Kind = "text-delta"
		frame.SpanID = "s1"
		frame.TraceID = "t1"
		processor.PublishStreamFrame(frame)
	}
	_, _, frames := sink.counts()
	if frames != 3 {
		t.Fatalf("应收到 3 帧，实际 %d", frames)
	}
	for i, frame := range sink.frames {
		if frame.Sequence != int64(i) {
			t.Fatalf("帧序漂移 at %d", i)
		}
	}
}

// TestSpanRecordProcessor_无消费者时清revision表 零 consumer 的 on_end 只清理
// revision 簿记（Python :479-492）。
func TestSpanRecordProcessor_无消费者时清revision表(t *testing.T) {
	processor := NewSpanRecordProcessor()
	ended := newTestEndedSpan(t, newTracedTracer(t))
	assert.NotPanics(t, func() { processor.OnEnd(ended) })
	processor.mu.Lock()
	defer processor.mu.Unlock()
	if len(processor.spanRevisions) != 0 {
		t.Fatalf("revision 表应清空，实际 %d 项", len(processor.spanRevisions))
	}
}

// newTracedTracer 带 recorder 的 tracer（tracerSpans 注册）。
func newTracedTracer(t *testing.T) trace.Tracer {
	t.Helper()
	exp := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(exp))
	t.Cleanup(func() { _ = tp.Shutdown(testCtx()) })
	tracer := tp.Tracer("t")
	tracerSpans[tracer] = exp
	return tracer
}

// TestRecordReadFaces_包装转发 record 的 RawJSON/Sequences/LogicalSizeBytes 三读面
// 转发到 payload（Python properties :129-142/:173-181）。
func TestRecordReadFaces_包装转发(t *testing.T) {
	exp := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(exp))
	defer func() { _ = tp.Shutdown(testCtx()) }()
	tracer := tp.Tracer("t")
	span := startFixedSpan(t, tracer)
	span.SetAttributes(attribute.String(GenAIInputMessages, `[{"role":"user","content":"hi"}]`))
	span.End()

	record, err := NewSpanRecordProcessor().buildRecord(exp.Ended()[0], 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(record.RawJSON()) == 0 {
		t.Fatal("RawJSON 应非空")
	}
	if len(record.Sequences()) != 1 {
		t.Fatalf("Sequences 应 1 条，实际 %d", len(record.Sequences()))
	}
	if record.LogicalSizeBytes() != int64(len(`[{"role":"user","content":"hi"}]`)) {
		t.Fatalf("LogicalSizeBytes 不符: %d", record.LogicalSizeBytes())
	}
	if record.RecordRevision != 3 {
		t.Fatal("revision 不符")
	}
	if record.SchemaVersion == "" || record.Lifecycle != "final" {
		t.Fatal("默认字段不符")
	}
}

// TestPublishSnapshot_非RecordingSpan span 已结束/非 recording → 释放租约零扇出
// （Python :426-431 not span.is_recording() 分支）。
func TestPublishSnapshot_非RecordingSpan(t *testing.T) {
	exp := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(exp))
	defer func() { _ = tp.Shutdown(testCtx()) }()
	tracer := tp.Tracer("t")
	span := startFixedSpan(t, tracer)
	span.End()

	processor := NewSpanRecordProcessor()
	sink := &fakeRecordSink{}
	if err := processor.AddConsumer(sink); err != nil {
		t.Fatal(err)
	}
	// 已结束 span 不产生快照（ReadOnlySpan 直传）
	ended := exp.Ended()[0]
	processor.PublishSnapshot(ended, "attributes")
	_, snaps, _ := sink.counts()
	if snaps != 0 {
		t.Fatalf("非 recording 不应扇出快照，实际 %d", snaps)
	}
}

// TestAgentModeOf_Team推断 显式 mode 缺失时按 Team 身份推断 "team"。
// Python: :303-311 _agent_mode
func TestAgentModeOf_Team推断(t *testing.T) {
	attrs := map[string]attribute.Value{
		ATTeamID: attribute.StringValue("team-1"),
	}
	mode := agentModeOf(attrs)
	if mode == nil || *mode != "team" {
		t.Fatalf("Team 身份应推断 team，实际 %v", mode)
	}
	explicit := map[string]attribute.Value{
		UCAgentMode: attribute.StringValue("agent"),
		ATTeamID:    attribute.StringValue("team-1"),
	}
	if mode := agentModeOf(explicit); mode == nil || *mode != "agent" {
		t.Fatal("显式 mode 优先于 Team 推断")
	}
}
