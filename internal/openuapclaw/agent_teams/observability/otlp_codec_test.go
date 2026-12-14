package observability

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/instrumentation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// goldenSpans 按基准生成脚本（Python /tmp/gen_otlp_golden.py）同参数构造三条 ReadOnlySpan。
// 时间戳与属性顺序与 testdata/otlp_golden.jsonl 逐字段对齐。
func goldenSpans() []sdktrace.ReadOnlySpan {
	// 固定时间戳（与 Python 侧生成时的 time.time_ns() 产物一致）
	t0 := time.Unix(0, 1797088143511545681)
	t1 := time.Unix(0, 1797088143512545681)
	evtT := time.Unix(0, 1797088143511546181)

	traceID, _ := trace.TraceIDFromHex("11111111111111111111111111111111")
	rootID, _ := trace.SpanIDFromHex("2222222222222222")
	childID, _ := trace.SpanIDFromHex("3333333333333333")
	toolID, _ := trace.SpanIDFromHex("4444444444444444")

	rootCtx := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: traceID, SpanID: rootID, TraceFlags: trace.FlagsSampled,
	})
	childCtx := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: traceID, SpanID: childID, TraceFlags: trace.FlagsSampled,
	})
	toolCtx := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: traceID, SpanID: toolID, TraceFlags: trace.FlagsSampled,
	})

	res := resource.NewSchemaless(attribute.String("service.name", "openjiuwen-agent-teams"))
	scope := instrumentation.Scope{Name: "test-scope", Version: "v0.1.0"}

	sysInstructions := `[{"type": "text", "content": "你是助手"}]`
	inputMessages := `[{"role": "user", "parts": [{"type": "text", "content": "你好"}]}]`
	outputMessages := `[{"role": "assistant", "parts": [{"type": "text", "content": "好的"}]}]`

	rootAttrs := []attribute.KeyValue{
		attribute.String(GenAIConversationID, "sess-001"),
		attribute.String(ATTeamName, "research-team"),
		attribute.String(GenAISystemInstructions, sysInstructions),
		attribute.String(GenAIInputMessages, inputMessages),
		attribute.String(GenAIOutputMessages, outputMessages),
		attribute.String(UCSpanInput, `{"query":"你好"}`),
		attribute.String(UCSpanOutput, `{"answer":"好的"}`),
	}
	childAttrs := []attribute.KeyValue{
		attribute.String(GenAIOperationName, "chat"),
		attribute.String(GenAIConversationID, "sess-001"),
		attribute.String(GenAIInputMessages, inputMessages),
		attribute.String(GenAIOutputMessages, outputMessages),
		attribute.String(GenAISystemInstructions, sysInstructions),
		attribute.String(GenAIToolCallArguments, `{"tool":"web_search"}`),
		attribute.String(UCTrajectoryRecordKind, "inference"),
	}
	toolAttrs := []attribute.KeyValue{
		attribute.String(GenAIOperationName, "execute_tool"),
		attribute.String(GenAIToolCallArguments, `{"query":"天气"}`),
		attribute.String(GenAIToolCallResult, `{"temp":25}`),
		attribute.String(UCTrajectoryRecordKind, "tool"),
	}

	stub := func(name string, sc trace.SpanContext, parent trace.SpanContext, attrs []attribute.KeyValue,
		kind trace.SpanKind, status codes.Code, withEvent bool) tracetest.SpanStub {
		var events []sdktrace.Event
		if withEvent {
			events = []sdktrace.Event{{
				Name:       "evt",
				Attributes: []attribute.KeyValue{attribute.String("k", "v")},
				Time:       evtT,
			}}
		}
		parentCtx := parent
		if !parentCtx.IsValid() {
			parentCtx = trace.SpanContext{}
		}
		return tracetest.SpanStub{
			Name: name, SpanContext: sc, Parent: parentCtx,
			Attributes: attrs, Events: events, Links: nil, SpanKind: kind,
			Status:    sdktrace.Status{Code: status},
			StartTime: t0, EndTime: t1,
			Resource:             res,
			InstrumentationScope: scope,
		}
	}

	return []sdktrace.ReadOnlySpan{
		stub("team-root", rootCtx, trace.SpanContext{}, rootAttrs, trace.SpanKindInternal, codes.Ok, true).Snapshot(),
		stub("llm-call", childCtx, rootCtx, childAttrs, trace.SpanKindClient, codes.Unset, false).Snapshot(),
		stub("tool-execute", toolCtx, rootCtx, toolAttrs, trace.SpanKindInternal, codes.Ok, false).Snapshot(),
	}
}

// TestEncodeSpanToOTLPJSON_Properties 校验编码四性质：枚举整数/int64 字符串/hex id/信封结构。
func TestEncodeSpanToOTLPJSON_Properties(t *testing.T) {
	spans := goldenSpans()
	line := EncodeSpanToOTLPJSON(spans[1])
	require.NotEmpty(t, line)

	var payload map[string]any
	require.NoError(t, json.Unmarshal(line, &payload))
	rsList, ok := payload["resourceSpans"].([]any)
	require.True(t, ok)
	require.Len(t, rsList, 1)
	rs := rsList[0].(map[string]any)
	require.Contains(t, rs, "resource")
	scopeSpans := rs["scopeSpans"].([]any)[0].(map[string]any)
	require.Contains(t, scopeSpans, "scope")
	sp := scopeSpans["spans"].([]any)[0].(map[string]any)

	assert.EqualValues(t, 3, sp["kind"], "SpanKind.CLIENT 应编码为整数 3")
	assert.Regexp(t, `^[0-9a-f]{32}$`, sp["traceId"], "traceId 应为小写 hex")
	assert.Regexp(t, `^[0-9a-f]{16}$`, sp["spanId"], "spanId 应为小写 hex")
	assert.Equal(t, "2222222222222222", sp["parentSpanId"])
	assert.Regexp(t, `^[0-9]{19}$`, sp["startTimeUnixNano"], "int64 应输出为字符串")
	assert.EqualValues(t, 256, sp["flags"], "TraceFlags.SAMPLED 应编码为 256")
	assert.Equal(t, map[string]any{}, sp["status"], "UNSET 应输出空 status 对象（对齐 Python）")
	assert.Equal(t, "llm-call", sp["name"])
}

// TestEncodeSpanToOTLPJSON_Golden 与 Python otlp_codec 产物逐字段对拍。
func TestEncodeSpanToOTLPJSON_Golden(t *testing.T) {
	golden, err := readFileLines("testdata/otlp_golden.jsonl")
	require.NoError(t, err)
	require.Len(t, golden, 3)
	spans := goldenSpans()
	for i, span := range spans {
		want, werr := normalizeJSON(golden[i])
		require.NoError(t, werr)
		got, gerr := normalizeJSON(string(EncodeSpanToOTLPJSON(span)))
		require.NoError(t, gerr)
		assert.Equal(t, want, got, "golden span #%d(%s) 逐字段不等", i, span.Name())
	}
}

// TestSnapshotReadableSpan_Frozen 断言快照 end 为零且为拷贝（recording 快照语义）。
func TestSnapshotReadableSpan_Frozen(t *testing.T) {
	spans := goldenSpans()
	// recording 快照：用零值 end 的只读 span 模拟运行中状态
	recording := spans[0]

	snapshot := snapshotOf(recording)
	assert.True(t, snapshot.EndTime().IsZero(), "快照 end 应为零值（recording 中）")
	assert.Equal(t, recording.Name(), snapshot.Name())
	assert.Equal(t, recording.SpanContext(), snapshot.SpanContext())

	// EncodeRecordingSpanSnapshotToOTLPJSON 产出仍具 OTLP JSON 形状
	line := EncodeRecordingSpanSnapshotToOTLPJSON(recording)
	var payload map[string]any
	require.NoError(t, json.Unmarshal(line, &payload))
	assert.Contains(t, payload, "resourceSpans")
}

// readFileLines 逐行读取文本文件（去空行）。
func readFileLines(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	return lines, nil
}

// normalizeJSON 解析 JSON 为 map（顺序无关归一化）。
func normalizeJSON(text string) (map[string]any, error) {
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		return nil, err
	}
	// golden 真相源为 Python 真跑产物（键名保持 openjiuwen.*）；Go 侧品牌改名
	// uapclaw.*（spec D-3）。比对前对 Python 侧键名做前缀映射，尾缀逐字保留。
	mapBrandKeys(out)
	return out, nil
}

// mapBrandKeys 递归把形如键的 "openjiuwen.<尾缀>" 字符串值改写为
// "uapclaw.<尾缀>"（仅匹配键形状：尾缀为 [a-z_.0-9]+，避免误伤内容文本）。
func mapBrandKeys(v any) {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			t[k] = mapBrandValue(val)
		}
	case []any:
		for i, item := range t {
			t[i] = mapBrandValue(item)
		}
	}
}

// mapBrandValue 返回键映射后的值（string 按键形状改前缀，容器递归）。
func mapBrandValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		mapBrandKeys(t)
		return t
	case []any:
		for i, item := range t {
			t[i] = mapBrandValue(item)
		}
		return t
	case string:
		if strings.HasPrefix(t, "openjiuwen.") && isKeyLike(t[len("openjiuwen."):]) {
			return "uapclaw." + t[len("openjiuwen."):]
		}
		return t
	default:
		return v
	}
}

// isKeyLike 尾缀是否为键形状。
func isKeyLike(rest string) bool {
	for _, r := range rest {
		// De Morgan 展开：不在 [a-z0-9._] 内即非键字符
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '.' && r != '_' {
			return false
		}
	}
	return rest != ""
}
