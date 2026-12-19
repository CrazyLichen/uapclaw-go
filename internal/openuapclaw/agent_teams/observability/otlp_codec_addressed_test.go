package observability

import (
	"context"
	encodingHex "encoding/hex"
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// testCtx 测试上下文。
func testCtx() context.Context { return context.Background() }

// fixedTraceID/fixedSpanID golden 与单测共用的固定标识（确保 Python/Go 两侧一致）
var (
	fixedTraceID = mustTraceID("11111111111111111111111111111111")
	fixedSpanID  = mustSpanID("2222222222222222")
)

// mustTraceID 固定 trace id（16 字节 hex）
func mustTraceID(hex string) trace.TraceID {
	var id trace.TraceID
	b, _ := encodingHex.DecodeString(hex)
	copy(id[:], b)
	return id
}

// mustSpanID 固定 span id（8 字节 hex）
func mustSpanID(hex string) trace.SpanID {
	var id trace.SpanID
	b, _ := encodingHex.DecodeString(hex)
	copy(id[:], b)
	return id
}

// startFixedSpan 以固定 trace/span id 开启测试 span。
func startFixedSpan(t *testing.T, tracer trace.Tracer) trace.Span {
	t.Helper()
	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    fixedTraceID,
		SpanID:     fixedSpanID,
		TraceFlags: trace.FlagsSampled,
	})
	_, span := tracer.Start(
		trace.ContextWithSpanContext(context.Background(), sc),
		"golden-span",
		trace.WithSpanKind(trace.SpanKindInternal),
	)
	return span
}

// extractFirstSpan 取 payload 的第一个 span 节点（键序无关比较用）。
func extractFirstSpan(t *testing.T, payload map[string]any) any {
	t.Helper()
	resourceSpans, _ := payload["resourceSpans"].([]any)
	if len(resourceSpans) == 0 {
		t.Fatal("payload 缺 resourceSpans")
	}
	scopeSpans, _ := resourceSpans[0].(map[string]any)["scopeSpans"].([]any)
	if len(scopeSpans) == 0 {
		t.Fatal("payload 缺 scopeSpans")
	}
	spans, _ := scopeSpans[0].(map[string]any)["spans"].([]any)
	if len(spans) == 0 {
		t.Fatal("payload 缺 spans")
	}
	return spans[0]
}

// stripVolatileSpanFields 剔除两侧 SDK 各自生成的可变字段。
func stripVolatileSpanFields(spanNode any) {
	node, ok := spanNode.(map[string]any)
	if !ok {
		return
	}
	for _, key := range []string{"spanId", "startTimeUnixNano", "endTimeUnixNano"} {
		delete(node, key)
	}
}

// payloadSpanAttrs 取 span 节点的属性键值表。
func payloadSpanAttrs(t *testing.T, spanNode any) map[string]string {
	t.Helper()
	out := map[string]string{}
	node, _ := spanNode.(map[string]any)
	attrs, _ := node["attributes"].([]any)
	for _, a := range attrs {
		entry, _ := a.(map[string]any)
		key, _ := entry["key"].(string)
		value, _ := entry["value"].(map[string]any)
		text, _ := value["stringValue"].(string)
		out[key] = text
	}
	return out
}

// TestEncodeSpanWithAddressedSequences_Golden Python 真跑逐字段对拍
// （testdata/addressed_span_golden.jsonl；键序差异按 D-22.4-6 口径：解码为 map 后逐键比对）。
// Python: otlp_codec.py:83-123 encode_span_with_addressed_sequences
func TestEncodeSpanWithAddressedSequences_Golden(t *testing.T) {
	data, err := os.ReadFile("testdata/addressed_span_golden.jsonl")
	assert.NoError(t, err)
	var golden struct {
		RawJSON   string `json:"raw_json"`
		Sequences []struct {
			Key          string `json:"key"`
			SeqHash      string `json:"seq_hash"`
			Depth        int    `json:"depth"`
			LogicalBytes int64  `json:"logical_bytes"`
			Nodes        []struct {
				SeqHash  string `json:"seq_hash"`
				PrevHash string `json:"prev_hash"`
				BlobHash string `json:"blob_hash"`
				Depth    int    `json:"depth"`
			} `json:"nodes"`
			Blobs map[string]string `json:"blobs"`
		} `json:"sequences"`
	}
	assert.NoError(t, json.Unmarshal(data, &golden))
	assert.Len(t, golden.Sequences, 1, "golden 应恰含一条被寻址序列")

	// 同输入 span（固定 id）
	exp := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(exp))
	defer func() { _ = tp.Shutdown(testCtx()) }()
	tracer := tp.Tracer("golden-tracer")
	span := startFixedSpan(t, tracer)
	span.SetAttributes(
		attribute.String(GenAIInputMessages, `[{"role":"system","content":"inst"},{"role":"user","content":"hi"}]`),
		attribute.String(GenAISystemInstructions, "plain non-array text"),
	)
	span.End()

	raw, sequences := EncodeSpanWithAddressedSequences(exp.Ended()[0])
	assert.NotNil(t, raw)
	assert.Len(t, sequences, 1)

	// 键序无关比较：两侧解码为 map，逐键比对。
	// spanId/start/end 为两侧 SDK 各自生成的可变字段（Python start_span
	// 不接受 span_id 入参），比较前剔除；哈希/引用/属性全量可比。
	var wantPayload, gotPayload map[string]any
	assert.NoError(t, json.Unmarshal([]byte(golden.RawJSON), &wantPayload))
	assert.NoError(t, json.Unmarshal(raw, &gotPayload))
	wantSpan := extractFirstSpan(t, wantPayload)
	gotSpan := extractFirstSpan(t, gotPayload)
	stripVolatileSpanFields(wantSpan)
	stripVolatileSpanFields(gotSpan)
	assert.Equal(t, wantSpan, gotSpan, "span 子树应与 Python golden 逐键相等")

	// sequences 逐字段
	gs := sequences[0]
	ws := golden.Sequences[0]
	assert.Equal(t, ws.Key, gs.Key)
	assert.Equal(t, ws.SeqHash, gs.SeqHash)
	assert.Equal(t, ws.Depth, gs.Depth)
	assert.Equal(t, ws.LogicalBytes, gs.LogicalBytes)
	assert.Len(t, gs.Nodes, len(ws.Nodes))
	for i, wn := range ws.Nodes {
		assert.Equal(t, wn.SeqHash, gs.Nodes[i].SeqHash)
		assert.Equal(t, wn.PrevHash, gs.Nodes[i].PrevHash)
		assert.Equal(t, wn.BlobHash, gs.Nodes[i].BlobHash)
		assert.Equal(t, wn.Depth, gs.Nodes[i].Depth)
	}
	assert.Len(t, gs.Blobs, len(ws.Blobs))
	for hash, blob := range ws.Blobs {
		assert.Equal(t, blob, string(gs.Blobs[hash]))
	}
}

// TestEncodeSpanWithAddressedSequences_引用替换 数组属性替换为 @oj-seq 引用，非数组原值保留。
func TestEncodeSpanWithAddressedSequences_引用替换(t *testing.T) {
	exp := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(exp))
	defer func() { _ = tp.Shutdown(testCtx()) }()
	tracer := tp.Tracer("t")
	span := startFixedSpan(t, tracer)
	span.SetAttributes(
		attribute.String(GenAIInputMessages, `[{"role":"user","content":"hi"}]`),
		attribute.String(GenAISystemInstructions, "plain non-array text"),
		attribute.String("other.key", `["looks-like-array"]`),
	)
	span.End()

	raw, sequences := EncodeSpanWithAddressedSequences(exp.Ended()[0])
	assert.Len(t, sequences, 1, "只有闭集内的数组属性被寻址")
	assert.Equal(t, GenAIInputMessages, sequences[0].Key)

	var payload map[string]any
	assert.NoError(t, json.Unmarshal(raw, &payload))
	gotSpan := extractFirstSpan(t, payload)
	attrs := payloadSpanAttrs(t, gotSpan)
	// messages 被 @oj-seq 引用替换
	ref := attrs[GenAIInputMessages]
	hash, depth, ok := ParseSequenceReference(ref)
	assert.True(t, ok, "messages 应为 @oj-seq 引用: %q", ref)
	assert.Equal(t, sequences[0].SeqHash, hash)
	assert.Equal(t, sequences[0].Depth, depth)
	// 非数组字符串与非闭集键保持原值
	assert.Equal(t, "plain non-array text", attrs[GenAISystemInstructions])
	assert.Equal(t, `["looks-like-array"]`, attrs["other.key"])
}
