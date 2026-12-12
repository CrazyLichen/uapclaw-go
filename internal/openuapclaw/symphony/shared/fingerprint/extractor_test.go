package fingerprint

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// fakeLLM 注入式 LLM 替身（真实调用面：Invoke 返回预置响应）
type fakeLLM struct {
	response   any
	err        error
	lastText   string
	invokeCall bool
}

// Invoke 实现 SymphonyLLM
func (f *fakeLLM) Invoke(_ context.Context, messages interfaces.SymphonyMessages,
	temperature, maxTokens, timeout *float64) (any, error) {
	f.invokeCall = true
	// 记录用户消息文本（结构校验用）
	if !messages.IsText {
		for _, m := range messages.Items {
			if role, _ := m["role"].(string); role == "user" {
				f.lastText, _ = m["content"].(string)
			}
		}
	}
	if f.err != nil {
		return nil, f.err
	}
	return f.response, nil
}

// extractorTestDescriptor 构造测试描述符
func extractorTestDescriptor(t *testing.T) *models.CapabilityDescriptor {
	t.Helper()
	d, err := models.NewCapabilityDescriptor("c1", "tool", "Tool A", "base desc", "skill-folder", true,
		[]models.CapabilityIO{mkIO("query", "text")}, []models.CapabilityIO{mkIO("result", "text")},
		"", []string{"tag1"}, "", "---\nname: x\n---\nbody text", nil)
	if err != nil {
		t.Fatalf("descriptor: %v", err)
	}
	return d
}

// llmPayload LLM 成功响应
func llmPayload() map[string]any {
	return map[string]any{
		"description":    "llm desc",
		"classification": "llm.class",
		"tags":           []any{"llm-tag"},
		"semantic_profile": map[string]any{
			"summary":     "llm summary",
			"keywords":    []any{"kw"},
			"use_cases":   []any{"use"},
			"limitations": []any{"limit"},
		},
		"inputs":  []any{map[string]any{"name": "semantic_in", "type": "text"}},
		"outputs": []any{map[string]any{"name": "semantic_out", "type": "text"}},
	}
}

// TestExtractor_静态路径 对齐无 LLM 抽取全字段
func TestExtractor_静态路径(t *testing.T) {
	extractor, err := NewCapabilityFingerprintExtractor(DefaultFingerprintSettings(), nil, nil)
	if err != nil {
		t.Fatalf("构造: %v", err)
	}
	outcome, err := extractor.Extract(extractorTestDescriptor(t), nil)
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	fp := outcome.Fingerprint
	if fp.CapabilityID != "c1" || fp.CapabilityType != "tool" {
		t.Fatalf("身份=%+v", fp)
	}
	if fp.Description != "base desc" {
		t.Fatalf("描述=%q", fp.Description)
	}
	if fp.SemanticProfile.Summary != "base desc" {
		t.Fatalf("画像 summary=%q", fp.SemanticProfile.Summary)
	}
	// 关键词 = tags 去重并入
	if len(fp.SemanticProfile.Keywords) != 1 || fp.SemanticProfile.Keywords[0] != "tag1" {
		t.Fatalf("keywords=%v", fp.SemanticProfile.Keywords)
	}
	if len(fp.Evidence) != 1 || fp.Evidence[0].EvidenceType != "capability_definition" {
		t.Fatalf("evidence=%v", fp.Evidence)
	}
	if outcome.UsedLLM {
		t.Fatal("静态路径 used_llm=false")
	}
	// 重放状态保留
	if outcome.NormalizationInputs == nil {
		t.Fatal("normalization_inputs")
	}
	// content hash 确定
	h1 := CapabilityContentHash(extractorTestDescriptor(t))
	h2 := CapabilityContentHash(extractorTestDescriptor(t))
	if h1 != h2 || len(h1) != 64 {
		t.Fatalf("hash=%q/%q", h1, h2)
	}
}

// TestExtractor_LLM路径 对齐 LLM 成功/坏 JSON/异常三分支 + finish_reason=length
func TestExtractor_LLM路径(t *testing.T) {
	settings := DefaultFingerprintSettings()
	settings.EnableLLMExtraction = true
	// 成功
	fake := &fakeLLM{response: llmPayload()}
	extractor, _ := NewCapabilityFingerprintExtractor(settings, fake, nil)
	outcome, err := extractor.Extract(extractorTestDescriptor(t), nil)
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if !outcome.UsedLLM {
		t.Fatal("used_llm 应 true")
	}
	if outcome.Fingerprint.Description != "base desc" { // 描述符已有描述优先
		t.Fatalf("描述优先级=%q", outcome.Fingerprint.Description)
	}
	if outcome.Fingerprint.SemanticProfile.Summary != "llm summary" {
		t.Fatalf("LLM 画像=%q", outcome.Fingerprint.SemanticProfile.Summary)
	}
	if !strings.Contains(fake.lastText, "capability_id") {
		t.Fatal("上下文 JSON 应含能力字段")
	}
	// LLM 语义 I/O 归一化
	// Python 真值：描述符已有声明 inputs 时 LLM inputs 不参与
	if outcome.Fingerprint.CapabilityDescriptor.Inputs[0].Name != "query" {
		t.Fatalf("声明 inputs 优先=%v", outcome.Fingerprint.CapabilityDescriptor.Inputs)
	}
	// 坏 JSON → LLM_RESPONSE_INVALID + RETRY 建议
	badFake := &fakeLLM{response: "not json at all {"}
	extractor2, _ := NewCapabilityFingerprintExtractor(settings, badFake, nil)
	outcome2, err := extractor2.Extract(extractorTestDescriptor(t), nil)
	if err != nil {
		t.Fatalf("坏 JSON extract: %v", err)
	}
	if outcome2.UsedLLM {
		t.Fatal("坏 JSON 不应 used_llm")
	}
	foundInvalid := false
	for _, f := range outcome2.Fingerprint.Failures {
		if f.Code == "LLM_RESPONSE_INVALID" {
			foundInvalid = true
		}
	}
	if !foundInvalid {
		t.Fatalf("失败=%v", outcome2.Fingerprint.Failures)
	}
	// 异常 → LLM_EXTRACTION_FAILED + CHECK 建议
	errFake := &fakeLLM{err: os.ErrInvalid}
	extractor3, _ := NewCapabilityFingerprintExtractor(settings, errFake, nil)
	outcome3, err := extractor3.Extract(extractorTestDescriptor(t), nil)
	if err != nil {
		t.Fatalf("异常 extract: %v", err)
	}
	foundFailed := false
	for _, f := range outcome3.Fingerprint.Failures {
		if f.Code == "LLM_EXTRACTION_FAILED" {
			foundFailed = true
		}
	}
	if !foundFailed {
		t.Fatalf("异常失败=%v", outcome3.Fingerprint.Failures)
	}
	// finish_reason=length → BaseError
	truncated := &fakeLLM{response: map[string]any{"finish_reason": "length"}}
	extractor4, _ := NewCapabilityFingerprintExtractor(settings, truncated, nil)
	if _, err := extractor4.Extract(extractorTestDescriptor(t), nil); err == nil ||
		!strings.Contains(err.Error(), "truncated") {
		t.Fatalf("截断应报错: %v", err)
	}
}

// TestExtractor_ExtractMany_批序与隔离 对齐 batch + 隔离 + is_cancelled
func TestExtractor_ExtractMany_批序与隔离(t *testing.T) {
	settings := DefaultFingerprintSettings()
	settings.BatchSize = 2
	settings.MaxConcurrency = 2
	extractor, _ := NewCapabilityFingerprintExtractor(settings, nil, nil)
	descriptors := []*models.CapabilityDescriptor{
		extractorTestDescriptor(t),
		mustDesc(t, "c2", "h2"),
		mustDesc(t, "c3", "h3"),
	}
	completions := 0
	outcomes := extractor.ExtractMany(descriptors, nil, nil, func(_ *ExtractionOutcome) { completions++ })
	if len(outcomes) != 3 {
		t.Fatalf("结果数=%d", len(outcomes))
	}
	if completions != 3 {
		t.Fatalf("完成回调=%d", completions)
	}
	if outcomes[0].Fingerprint.CapabilityID != "c1" || outcomes[2].Fingerprint.CapabilityID != "c3" {
		t.Fatalf("顺序=%v/%v", outcomes[0].Fingerprint.CapabilityID, outcomes[2].Fingerprint.CapabilityID)
	}
	// 取消
	count := 0
	cancelled := func() bool { count++; return count > 0 }
	outcomes2 := extractor.ExtractMany(descriptors, nil, cancelled, nil)
	_ = outcomes2
	// 空清单
	if got := extractor.ExtractMany(nil, nil, nil, nil); len(got) != 0 {
		t.Fatalf("空清单=%d", len(got))
	}
}

// TestRenormalize_词汇表调和 对齐 hash 相同直通/不同重归一
func TestRenormalize_词汇表调和(t *testing.T) {
	extractor, _ := NewCapabilityFingerprintExtractor(DefaultFingerprintSettings(), nil, nil)
	outcome, err := extractor.Extract(extractorTestDescriptor(t), nil)
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	// 同 hash 直通
	same, err := Renormalize(outcome, outcome.IONameVocabulary)
	if err != nil || same != outcome {
		t.Fatalf("同 hash 应直通: %v", err)
	}
	// 不同 hash：以空词汇表重归一
	renamed, err := Renormalize(outcome, EmptyIONameVocabulary())
	if err != nil {
		t.Fatalf("renormalize: %v", err)
	}
	if renamed.IONameVocabulary.ContentHash != EmptyIONameVocabulary().ContentHash {
		t.Fatal("词汇表应切换")
	}
	if renamed.Fingerprint.CapabilityID != "c1" {
		t.Fatal("身份保留")
	}
}

// TestWithoutFrontmatter_形态 对齐三态
func TestWithoutFrontmatter_形态(t *testing.T) {
	if got := withoutFrontmatter("---\na: 1\n---\nbody"); got != "body" {
		t.Fatalf("frontmatter=%q", got)
	}
	if got := withoutFrontmatter("plain"); got != "plain" {
		t.Fatalf("无 frontmatter=%q", got)
	}
	if got := withoutFrontmatter("---\nno end"); got != "---\nno end" {
		t.Fatalf("未终止=%q", got)
	}
}

// numStr 数值宽容字符串化（repair 库可能返回 int 或 float64）
func numStr(v any) string {
	s := valueString(v)
	return strings.TrimSuffix(s, ".0")
}

// TestResponsePayload_双形态 对齐 dict/文本/结构体形态
func TestResponsePayload_双形态(t *testing.T) {
	// dict 直取
	if m := ResponsePayload(map[string]any{"a": 1}); m["a"] != 1 {
		t.Fatalf("dict=%v", m)
	}
	// parser_content 优先
	if m := ResponsePayload(map[string]any{"parser_content": `{"b":2}`, "content": `{"c":3}`}); numStr(m["b"]) != "2" {
		t.Fatalf("parser_content 优先=%v", m)
	}
	// 纯文本走 repair
	if m := ResponsePayload("not json {broken"); m == nil {
		// repair 失败 nil 合法
		_ = m
	}
	if m := ResponsePayload(`{"d": 4,}`); numStr(m["d"]) != "4" {
		t.Fatalf("repair=%v", m)
	}
	// 空文本
	if m := ResponsePayload(""); m != nil {
		t.Fatal("空文本 nil")
	}
}

// TestSemanticProfile_回退链 对齐 summary 回退链
func TestSemanticProfile_回退链(t *testing.T) {
	// 无描述 → name
	d, _ := models.NewCapabilityDescriptor("c1", "tool", "Name Only", "", "", true, nil, nil, "", nil, "", "", nil)
	p := semanticProfile(d, map[string]any{})
	if p.Summary != "Name Only" {
		t.Fatalf("回退=%q", p.Summary)
	}
	// LLM profile 命中
	p2 := semanticProfile(d, map[string]any{"semantic_profile": map[string]any{"summary": "llm"}})
	if p2.Summary != "llm" {
		t.Fatalf("LLM=%q", p2.Summary)
	}
}

// TestObserver_异常吞掉 对齐 observer panic 仅告警
func TestObserver_异常吞掉(t *testing.T) {
	settings := DefaultFingerprintSettings()
	settings.EnableLLMExtraction = true
	observer := func(_ any, _, _ string) error { panic("observer boom") }
	fake := &fakeLLM{response: llmPayload()}
	extractor, _ := NewCapabilityFingerprintExtractor(settings, fake, observer)
	outcome, err := extractor.Extract(extractorTestDescriptor(t), nil)
	if err != nil || outcome == nil {
		t.Fatalf("观察者 panic 不应影响抽取: %v", err)
	}
}

// TestStringsList_形态 对齐字符串/列表/空
func TestStringsList_形态(t *testing.T) {
	if got := stringsList("  x  "); len(got) != 1 || got[0] != "x" {
		t.Fatalf("字符串=%v", got)
	}
	if got := stringsList("   "); len(got) != 0 {
		t.Fatalf("空白=%v", got)
	}
	if got := stringsList([]any{"a", 1, " b "}); len(got) != 2 || got[1] != "b" {
		t.Fatalf("列表=%v", got)
	}
	if got := stringsList(42); len(got) != 0 {
		t.Fatalf("标量=%v", got)
	}
}

// TestClassificationValue_形态 对齐串/列表首值
func TestClassificationValue_形态(t *testing.T) {
	if classificationValue(" a ") != "a" {
		t.Fatal("串")
	}
	if classificationValue([]any{"first", "second"}) != "first" {
		t.Fatal("列表首值")
	}
	if classificationValue(nil) != "" {
		t.Fatal("nil")
	}
}

// TestFailedExtractionOutcome_降级 对齐失败指纹全字段
func TestFailedExtractionOutcome_降级(t *testing.T) {
	desc := extractorTestDescriptor(t)
	outcome := failedExtractionOutcome(desc, os.ErrInvalid, EmptyIONameVocabulary())
	fp := outcome.Fingerprint
	if len(fp.Failures) != 1 || fp.Failures[0].Code != "FINGERPRINT_EXTRACTION_FAILED" {
		t.Fatalf("失败=%v", fp.Failures)
	}
	if len(fp.Evidence) != 1 || fp.Evidence[0].EvidenceType != "extraction_error" {
		t.Fatalf("证据=%v", fp.Evidence)
	}
	if len(fp.Suggestions) != 1 || fp.Suggestions[0].Code != "CHECK_CAPABILITY_DEFINITION" {
		t.Fatalf("建议=%v", fp.Suggestions)
	}
	if fp.SemanticProfile.Summary != "base desc" {
		t.Fatalf("降级 summary=%q", fp.SemanticProfile.Summary)
	}
	if fp.ContentHash == "" {
		t.Fatal("降级内容哈希")
	}
}

// TestExtract_NilDescriptor 对齐防御
func TestExtract_NilDescriptor(t *testing.T) {
	extractor, _ := NewCapabilityFingerprintExtractor(DefaultFingerprintSettings(), nil, nil)
	if _, err := extractor.Extract(nil, nil); err == nil {
		t.Fatal("nil 描述符应报错")
	}
}
