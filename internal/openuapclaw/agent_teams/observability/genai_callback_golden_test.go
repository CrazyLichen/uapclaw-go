package observability

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	cb "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
)

// genaiCallbackGoldenFixture 以与 Python 基准脚本（/tmp/gen_22_4_golden.py，
// 一次性不入仓）相同的夹具驱动 Go 发射链，产出已结束的 llm span。
func genaiCallbackGoldenFixture(t *testing.T) sdktrace.ReadOnlySpan {
	t.Helper()
	handler, tp, recorder := newTestHandler()
	defer func() { _ = tp.Shutdown(context.Background()) }()
	spanState := InitSpanState()
	ctx := WithSpanState(context.Background(), spanState)

	temp := 0.7
	maxTokens := 1024
	handler.OnLLMInvokeInput(ctx, &cb.LLMCallEventData{
		Event:         cb.LLMInvokeInput,
		ModelName:     "qwen-max",
		ModelProvider: "DashScope",
		Temperature:   &temp,
		MaxTokens:     &maxTokens,
		IsStream:      true,
		Messages: []any{
			map[string]any{"role": "system", "content": "稳定系统提示"},
			map[string]any{"role": "user", "content": "你好"},
		},
	})
	state := spanState.PopLlmSpanState(true)
	require.NotNil(t, state)
	state.FirstTokenNs = state.StartNs + 1_000_000
	state.LastTokenNs = state.StartNs + 5_000_000
	cacheRead, cacheWrite, reasoning := 30, 5, 2
	handler.recordUsageAttrs(state, &llmschema.UsageMetadata{
		InputTokens: 10, OutputTokens: 3,
		CacheReadTokens: &cacheRead, CacheWriteTokens: &cacheWrite,
		ReasoningTokens: &reasoning,
		InputCost:       0.01, OutputCost: 0.02, TotalCost: 0.03,
		ModelName: "qwen-max-served",
	})
	handler.recordResponseDetails(state, map[string]any{
		"response_id":    "resp-1",
		"response_model": "qwen-max-served",
		"provider_metadata": map[string]any{
			"system_fingerprint": "fp1",
			"raw_secret":         "x",
		},
	})
	// Python 基准经 _record_structured_output(msg, fallback_text="好的")
	handler.recordStructuredOutput(state.Span, map[string]any{
		"role": "assistant", "content": "好的",
	}, "好的")
	state.Span.SetAttributes(attribute.String(UCSpanOutput, `{"answer":"好的"}`))
	state.Span.End()

	spans := recorder.Ended()
	require.Len(t, spans, 1)
	return spans[0]
}

// goldenAttrMap 从 golden 行提取 span 属性（键→OTLP 值形 map）。
func goldenAttrMap(t *testing.T, line string) map[string]map[string]any {
	t.Helper()
	var payload map[string]any
	require.NoError(t, json.Unmarshal([]byte(line), &payload))
	rs := payload["resourceSpans"].([]any)[0].(map[string]any)
	sp := rs["scopeSpans"].([]any)[0].(map[string]any)["spans"].([]any)[0].(map[string]any)
	out := map[string]map[string]any{}
	for _, rawKV := range sp["attributes"].([]any) {
		kv := rawKV.(map[string]any)
		out[kv["key"].(string)] = kv["value"].(map[string]any)
	}
	return out
}

// goAttrMap 从 Go span 提取属性值形 map（值形与 OTLP JSON 对齐：
// stringValue/intValue(string)/doubleValue/boolValue）。
func goAttrMap(t *testing.T, stub sdktrace.ReadOnlySpan) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for _, kv := range stub.Attributes() {
		switch kv.Value.Type() {
		case attribute.STRING:
			out[string(kv.Key)] = map[string]any{"stringValue": kv.Value.AsString()}
		case attribute.INT64:
			out[string(kv.Key)] = map[string]any{"intValue": kv.Value.AsInt64()}
		case attribute.FLOAT64:
			out[string(kv.Key)] = map[string]any{"doubleValue": kv.Value.AsFloat64()}
		case attribute.BOOL:
			out[string(kv.Key)] = map[string]any{"boolValue": kv.Value.AsBool()}
		default:
			out[string(kv.Key)] = map[string]any{"stringValue": kv.Value.String()}
		}
	}
	return out
}

// mapGoldenKeyToGo 将 golden（Python 原样键）映射为 Go wire 键。
func mapGoldenKeyToGo(key string) string {
	return strings.Replace(key, "openjiuwen.", "uapclaw.", 1)
}

// TestGenAICallbackGolden_Python对拍 Go 发射段经键映射后与 Python 真跑
// golden 逐属性相等（确定性键全集；id/时间戳类键不在发射面，天然缺席）。
func TestGenAICallbackGolden_Python对拍(t *testing.T) {
	lines, err := readFileLines("testdata/genai_callback_golden.jsonl")
	require.NoError(t, err)
	require.Len(t, lines, 1)
	golden := goldenAttrMap(t, lines[0])
	goAttrs := goAttrMap(t, genaiCallbackGoldenFixture(t))

	// golden 的每个属性键都必须在 Go 发射面出现且值相等
	for key, wantValue := range golden {
		goKey := mapGoldenKeyToGo(key)
		got, ok := goAttrs[goKey]
		require.True(t, ok, "golden 键 %s（Go: %s）在 Go 发射面缺席", key, goKey)
		// intValue：golden 是字符串化的 int64
		if iv, ok := wantValue["intValue"]; ok {
			var want int64
			switch v := iv.(type) {
			case string:
				var f float64
				require.NoError(t, json.Unmarshal([]byte(v), &f))
				want = int64(f)
			case float64:
				want = int64(v)
			}
			assert.Equal(t, want, got["intValue"], "键 %s 值不等", goKey)
			continue
		}
		// JSON 字符串值做语义比较（解析后逐值相等）——键序偏差 D-22.4-6：
		// Go map 序列化为字母序，Python dict 为插入序，消费面均为同语言
		// 解析器，无跨语言哈希面，字节形差异登记 spec §7。
		wantStr, isStr := wantValue["stringValue"].(string)
		gotStr, gotIsStr := got["stringValue"].(string)
		if isStr && gotIsStr && strings.HasPrefix(wantStr, "[{\"") {
			var wantAny, gotAny any
			if json.Unmarshal([]byte(wantStr), &wantAny) == nil && json.Unmarshal([]byte(gotStr), &gotAny) == nil {
				assert.Equal(t, wantAny, gotAny, "键 %s JSON 语义不等", goKey)
				continue
			}
		}
		assert.Equal(t, wantValue, got, "键 %s 值不等", goKey)
	}
}
