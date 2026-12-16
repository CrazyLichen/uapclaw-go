package token

import (
	"testing"

	common_schema "github.com/uapclaw/uapclaw-go/internal/common/schema"
	llm_schema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

// TestStringLengthCounter_Count 按 Python len(str)//3 语义（码点数）
func TestStringLengthCounter_Count(t *testing.T) {
	c := NewStringLengthCounter("", "")
	got, err := c.Count("abcdef", "")
	if err != nil || got != 2 {
		t.Fatalf("期望 2，得 %d err=%v", got, err)
	}
	// 中文字符按码点计数：3 个汉字 → 1
	if got, _ := c.Count("一二三", ""); got != 1 {
		t.Fatalf("中文按码点计数失败: %d", got)
	}
}

// TestStringLengthCounter_Metadata 计量元数据为 fallback 形态
func TestStringLengthCounter_Metadata(t *testing.T) {
	var reporter MeasurementReporter = NewStringLengthCounter("", "counter_unavailable")
	if reporter.MeasurementSource() != "string_length_fallback" {
		t.Fatalf("source = %s", reporter.MeasurementSource())
	}
	if !reporter.MeasurementEstimated() || reporter.MeasurementTokenizer() != "unicode_codepoints" {
		t.Fatalf("tokenizer/estimated 不符")
	}
	if reporter.MeasurementFallbackReason() != "counter_unavailable" {
		t.Fatalf("fallback_reason = %s", reporter.MeasurementFallbackReason())
	}
}

// TestStringLengthCounter_CountMessages 逐消息 <|start|>role\ncontent<|end|> + 3
func TestStringLengthCounter_CountMessages(t *testing.T) {
	c := NewStringLengthCounter("", "")
	msgs := []llm_schema.BaseMessage{llm_schema.NewUserMessage("hello world")}
	// "<|start|>user\nhello world<|end|>" = 30 字符 → 10；+3 尾加
	got, err := c.CountMessages(msgs, "")
	if err != nil || got != 13 {
		t.Fatalf("期望 13，得 %d err=%v", got, err)
	}
	if got, _ := c.CountMessages(nil, ""); got != 0 {
		t.Fatalf("空列表期望 0，得 %d", got)
	}
}

// TestStringLengthCounter_CountTools 工具定义计数 + 3 尾加
func TestStringLengthCounter_CountTools(t *testing.T) {
	c := NewStringLengthCounter("", "")
	tools := []common_schema.ToolInfoInterface{&testToolInfo{name: "get_weather"}}
	got, err := c.CountTools(tools, "")
	if err != nil || got <= 3 {
		t.Fatalf("工具计数异常: %d err=%v", got, err)
	}
	if got, _ := c.CountTools(nil, ""); got != 0 {
		t.Fatalf("空工具列表期望 0，得 %d", got)
	}
}

// TestMeasure_FallbackCounter 包装后元数据为 fallback 形态
func TestMeasure_FallbackCounter(t *testing.T) {
	counter := NewStringLengthCounter("", "")
	m := Measure(counter, func() (int, error) { return 42, nil }, "gpt-test")
	if m.Tokens != 42 || m.Source != "string_length_fallback" || !m.Estimated {
		t.Fatalf("measure 包装失败: %+v", m)
	}
	if m.Tokenizer != "unicode_codepoints" {
		t.Fatalf("tokenizer = %s", m.Tokenizer)
	}
}

// TestMeasure_CountError 计数错误降级为 not_reported
func TestMeasure_CountError(t *testing.T) {
	counter := NewTiktokenCounter("gpt-4")
	m := Measure(counter, func() (int, error) { return 0, errStub }, "gpt-test")
	if m.Source != "not_reported" || m.FallbackReason == "" {
		t.Fatalf("error 路径未降级: %+v", m)
	}
}

// errStub 测试用错误
var errStub = errStubType{}

type errStubType struct{}

func (errStubType) Error() string { return "stub" }

// testToolInfo 测试用工具信息桩
type testToolInfo struct{ name string }

func (t *testToolInfo) GetType() string                  { return "function" }
func (t *testToolInfo) GetName() string                  { return t.name }
func (t *testToolInfo) GetDescription() string           { return "desc" }
func (t *testToolInfo) GetParameters() map[string]any    { return map[string]any{"type": "object"} }
