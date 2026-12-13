package exporters

import (
	"testing"

	langfuseproj "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability/langfuseproj"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// spanWith 用属性表构造只读 span；root 决定是否有 parent。
func spanWith(name string, attrs []attribute.KeyValue, root bool) sdktrace.ReadOnlySpan {
	sc := tracetest.SpanStub{Name: name, Attributes: attrs}.Snapshot().SpanContext()
	stub := tracetest.SpanStub{Name: name, Attributes: attrs, SpanContext: sc}
	if !root {
		parent := tracetest.SpanStub{Name: "p", SpanContext: sc}.
			Snapshot().SpanContext()
		// parent 用独立 span id 的 context
		stub.Parent = newParentContext()
		_ = parent
	}
	return stub.Snapshot()
}

// newParentContext 构造合法 parent context（显式合法 trace/span id）。
func newParentContext() trace.SpanContext {
	traceID, _ := trace.TraceIDFromHex("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	spanID, _ := trace.SpanIDFromHex("bbbbbbbbbbbbbbbb")
	return trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID})
}

func attrsOf(span sdktrace.ReadOnlySpan, key string) (string, bool) {
	for _, kv := range span.Attributes() {
		if string(kv.Key) == key && kv.Value.Type() == attribute.STRING {
			return kv.Value.AsString(), true
		}
	}
	return "", false
}

func assertAttr(t *testing.T, span sdktrace.ReadOnlySpan, key, want string) {
	t.Helper()
	got, ok := attrsOf(span, key)
	require.True(t, ok, "缺属性 %s", key)
	assert.Equal(t, want, got, "属性 %s 不等", key)
}

// TestObservationTypeOf 六分支闭集。
func TestObservationTypeOf(t *testing.T) {
	cases := []struct {
		operation string
		kind      string
		want      string
	}{
		{"chat", "", "generation"},
		{"generate_content", "", "generation"},
		{"text_completion", "", "generation"},
		{"embeddings", "", "embedding"},
		{"execute_tool", "", "tool"},
		{"", "tool", "tool"},
		{"invoke_agent", "", "agent"},
		{"", "agent", "agent"},
		{"retrieval", "", "retriever"},
		{"", "retrieval", "retriever"},
		{"workflow", "", "chain"},
		{"", "workflow", "chain"},
		{"unknown-op", "unknown", "span"},
		{"", "", "span"},
	}
	for _, tc := range cases {
		attrs := []attribute.KeyValue{}
		if tc.operation != "" {
			attrs = append(attrs, attribute.String("gen_ai.operation.name", tc.operation))
		}
		if tc.kind != "" {
			attrs = append(attrs, attribute.String("openjiuwen.trajectory.record.kind", tc.kind))
		}
		assert.Equal(t, tc.want, observationTypeOf(attrs), "op=%q kind=%q", tc.operation, tc.kind)
	}
}

// TestObservationInput_Generation generation input 组装 system 头 + messages。
func TestObservationInput_Generation(t *testing.T) {
	attrs := []attribute.KeyValue{
		attribute.String("gen_ai.system.instructions", `[{"type":"text","content":"sys"}]`),
		attribute.String("gen_ai.input.messages", `[{"role":"user","parts":[{"type":"text","content":"hi"}]}]`),
	}
	got := observationInput(attrs, "generation", "")
	require.NotNil(t, got)
	assert.JSONEq(t,
		`[{"role":"system","parts":[{"type":"text","content":"sys"}]},{"role":"user","parts":[{"type":"text","content":"hi"}]}]`,
		*got)
}

// TestObservationInput_Tool tool input 直取 arguments 文本。
func TestObservationInput_Tool(t *testing.T) {
	attrs := []attribute.KeyValue{
		attribute.String("gen_ai.tool.call.arguments", `{"q":1}`),
	}
	got := observationInput(attrs, "tool", "")
	require.NotNil(t, got)
	assert.Equal(t, `{"q":1}`, *got)
}

// TestObservationInput_Agent与默认 agent/其余走 OJSpanInput；reasoning 无 input。
func TestObservationInput_Agent与默认(t *testing.T) {
	attrs := []attribute.KeyValue{attribute.String("openjiuwen.span.input", `{"x":1}`)}
	got := observationInput(attrs, "agent", "")
	require.NotNil(t, got)
	assert.Equal(t, `{"x":1}`, *got)

	got = observationInput(attrs, "span", "")
	require.NotNil(t, got)
	assert.Equal(t, `{"x":1}`, *got)

	// reasoning：无 input
	assert.Nil(t, observationInput(attrs, "generation", "reasoning"))
	assert.Nil(t, observationInput(nil, "span", "reasoning"))
}

// TestObservationOutput generation/reasoning→output messages；tool→result；默认→OJSpanOutput。
func TestObservationOutput(t *testing.T) {
	outputs := []attribute.KeyValue{
		attribute.String("gen_ai.output.messages", `[{"role":"assistant","parts":[{"content":"ok"}]}]`),
	}
	got := observationOutput(outputs, "generation", "")
	require.NotNil(t, got)
	assert.Contains(t, *got, "assistant")

	tools := []attribute.KeyValue{attribute.String("gen_ai.tool.call.result", "r1")}
	got = observationOutput(tools, "tool", "")
	require.NotNil(t, got)
	assert.Equal(t, "r1", *got)

	others := []attribute.KeyValue{attribute.String("openjiuwen.span.output", "out")}
	got = observationOutput(others, "span", "")
	require.NotNil(t, got)
	assert.Equal(t, "out", *got)
}

// TestPartsText parts 数组拼接 / content 直取 / 非 Mapping part。
func TestPartsText(t *testing.T) {
	assert.Equal(t, "abc", partsText(map[string]any{
		"parts": []any{
			map[string]any{"content": "a"},
			"b",
			map[string]any{"content": "c"},
		},
	}))
	assert.Equal(t, "direct", partsText(map[string]any{"content": "direct"}))
	assert.Equal(t, "", partsText(map[string]any{}))
}

// TestProjectLangfuseAttributes_Root trace name/tags 只挂根。
func TestProjectLangfuseAttributes_Root(t *testing.T) {
	rootAttrs := []attribute.KeyValue{
		attribute.String("gen_ai.conversation.id", "s1"),
		attribute.String("agentteam.team.name", "t1"),
	}
	derived := ProjectLangfuseAttributes(spanWith("root", rootAttrs, true), nil)
	found := map[string]string{}
	for _, kv := range derived {
		if kv.Value.Type() == attribute.STRING {
			found[string(kv.Key)] = kv.Value.AsString()
		}
	}
	assert.Equal(t, "root", found[LangfuseTraceName])
	assert.Equal(t, "s1", found[LangfuseSessionID])

	// 非 root：无 trace name/tags
	derivedChild := ProjectLangfuseAttributes(spanWith("child", rootAttrs, false), nil)
	for _, kv := range derivedChild {
		assert.NotEqual(t, LangfuseTraceName, string(kv.Key))
		assert.NotEqual(t, LangfuseTraceTags, string(kv.Key))
	}
}

// TestLegacyPromptProjection 开关开时发射带序号属性。
func TestLegacyPromptProjection(t *testing.T) {
	attrs := []attribute.KeyValue{
		attribute.String("gen_ai.input.messages",
			`[{"role":"user","parts":[{"type":"text","content":"hi"}]}]`),
		attribute.String("gen_ai.output.messages",
			`[{"role":"assistant","parts":[{"type":"text","content":"yo"}]}]`),
	}
	base := ProjectLangfuseAttributes(spanWith("s", attrs, true), nil)
	for _, kv := range base {
		assert.NotContains(t, string(kv.Key), "gen_ai.prompt.")
	}

	legacy := ProjectLangfuseAttributes(spanWith("s", attrs, true),
		&langfuseproj.ExporterConfig{IngestionVersion: 4, LegacyPromptProjection: true})
	found := map[string]string{}
	for _, kv := range legacy {
		if kv.Value.Type() == attribute.STRING {
			found[string(kv.Key)] = kv.Value.AsString()
		}
	}
	assert.Equal(t, "user", found["gen_ai.prompt.0.role"])
	assert.Equal(t, "hi", found["gen_ai.prompt.0.content"])
	assert.Equal(t, "assistant", found["gen_ai.completion.0.role"])
	assert.Equal(t, "yo", found["gen_ai.completion.0.content"])
}

// TestProjectLangfuseSpan_不突变输入 投影后原 span 无 langfuse 键。
func TestProjectLangfuseSpan_不突变输入(t *testing.T) {
	attrs := []attribute.KeyValue{attribute.String("gen_ai.conversation.id", "s")}
	span := spanWith("s", attrs, true)
	projected := ProjectLangfuseSpan(span, nil)
	_, ok := attrsOf(projected, LangfuseObservationType)
	assert.True(t, ok)
	_, ok = attrsOf(span, LangfuseObservationType)
	assert.False(t, ok, "原 span 不应被突变")
}

// TestBuildLangfuseAuthHeaders 双 key→Basic + v4 头；缺一→无 auth；v3→无 ingestion 头。
func TestBuildLangfuseAuthHeaders(t *testing.T) {
	headers := BuildLangfuseAuthHeaders("pk", "sk", 4)
	assert.Contains(t, headers["authorization"], "Basic ")
	assert.Equal(t, "4", headers["x-langfuse-ingestion-version"])

	missing := BuildLangfuseAuthHeaders("pk", "", 4)
	assert.NotContains(t, missing, "authorization")

	v3 := BuildLangfuseAuthHeaders("pk", "sk", 3)
	assert.Contains(t, v3["authorization"], "Basic ")
	assert.NotContains(t, v3, "x-langfuse-ingestion-version")
}
