package evaluation

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// ──────────────────────────── 测试辅助 ────────────────────────────

// testFingerprint 构造测试用能力指纹
func testFingerprint() *models.CapabilityFingerprint {
	return &models.CapabilityFingerprint{
		CapabilityDescriptor: &models.CapabilityDescriptor{
			CapabilityID:   "skill_flight",
			CapabilityType: "skill",
			Name:           "flight_booking",
			Description:    "预订机票",
			Classification: "travel",
			Tags:           []string{"机票"},
			ContentHash:    "hash_flight",
			Inputs:         []models.CapabilityIO{{Name: "city", Type: "string"}},
			Outputs:        []models.CapabilityIO{{Name: "ticket", Type: "string"}},
		},
	}
}

// testCase 构造测试用评估用例
func testCase() *models.EvaluationCase {
	output := "已为您预订"
	return &models.EvaluationCase{
		CaseID:         "case_1",
		CapabilityID:   "skill_flight",
		CapabilityType: "skill",
		Query:          "订明天去上海的机票",
		Output:         output,
		Message: []map[string]any{
			{"role": "user", "content": "订明天去上海的机票"},
			{"role": "assistant", "content": output},
		},
	}
}

// ──────────────────────────── 契约层测试 ────────────────────────────

// TestRedactedEvidenceReference_确定性前缀 验证 sha256 前 24 位引用形态
func TestRedactedEvidenceReference_确定性前缀(t *testing.T) {
	first := RedactedEvidenceReference("case", "case_1")
	second := RedactedEvidenceReference("case", "case_1")
	assert.Equal(t, first, second)
	assert.True(t, len(first) > len("case:sha256:"))
	assert.Equal(t, "case:sha256:", first[:len("case:sha256:")])
	// 长度：namespace:sha256: 后 24 位 hex
	assert.Len(t, first[len("case:sha256:"):], 24)
	assert.NotEqual(t, first, RedactedEvidenceReference("case", "case_2"))
}

// TestSanitizeText_截断与脱敏 验证码点截断与脱敏文本
func TestSanitizeText_截断与脱敏(t *testing.T) {
	// 恰好 maxLength 不截断
	assert.Equal(t, "abcd", sanitizeText("abcd", 4))
	// 超长截断加 ...
	assert.Equal(t, "abcd...", sanitizeText("abcde", 4))
	// 中文按码点截断（非字节）
	assert.Equal(t, "预订机...", sanitizeText("预订机票", 3))
	// 敏感赋值脱敏
	redacted := sanitizeText("api_key=abcd1234", 512)
	assert.Contains(t, redacted, "<redacted>")
	assert.NotContains(t, redacted, "abcd1234")
}

// TestSanitizePayload_敏感键与引用ID 验证递归脱敏边界
func TestSanitizePayload_敏感键与引用ID(t *testing.T) {
	input := map[string]any{
		"api_key":   "raw-value",
		"call_id":   "call_1",
		"case_id":   123,
		"nested":    map[string]any{"password": "p", "text": "api_key=zz"},
		"items":     []any{"plain", map[string]any{"token": "t"}},
		"count":     3,
		"flag":      true,
		"noneValue": nil,
	}
	out, ok := sanitizePayload(input, 512).(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "<redacted>", out["api_key"])
	assert.Equal(t, RedactedEvidenceReference("call", "call_1"), out["call_id"])
	// 非字符串引用值走普通递归（int 原样）
	assert.Equal(t, 123, out["case_id"])
	nested, ok := out["nested"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "<redacted>", nested["password"])
	assert.NotContains(t, nested["text"], "api_key=zz")
	items, ok := out["items"].([]any)
	require.True(t, ok)
	assert.Equal(t, "plain", items[0])
	assert.Equal(t, "<redacted>", items[1].(map[string]any)["token"])
	assert.Equal(t, 3, out["count"])
	assert.Equal(t, true, out["flag"])
	assert.Nil(t, out["noneValue"])
}

// TestEvaluationContext_属性与载荷 验证 CapabilityID/CapabilityType/MatchingCalls/Payload
func TestEvaluationContext_属性与载荷(t *testing.T) {
	fp := testFingerprint()
	ev := NewEvaluationContext(fp)
	assert.Equal(t, 512, ev.EvidenceTextLimit)
	assert.Equal(t, "skill_flight", ev.CapabilityID())
	assert.Equal(t, "skill", ev.CapabilityType())
	// 无 case 时 MatchingCalls 为空
	assert.Empty(t, ev.MatchingCalls())
	payload := ev.Payload()
	fpPayload, ok := payload["fingerprint"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "skill_flight", fpPayload["capability_id"])
	_, hasCase := payload["case"]
	assert.False(t, hasCase)

	// 带 case 时引用工具调用匹配
	c := testCase()
	c.Message = append(c.Message, map[string]any{
		"role": "assistant",
		"tool_calls": []any{
			map[string]any{
				"id":       "tc1",
				"function": map[string]any{"name": "flight_booking", "arguments": "{}"},
			},
		},
	})
	ev.Case = c
	calls := ev.MatchingCalls()
	require.Len(t, calls, 1)
	assert.Equal(t, "tc1", calls[0].ToolCallID)
	payload = ev.Payload()
	casePayload, ok := payload["case"].(map[string]any)
	require.True(t, ok)
	// case_id 按 _sanitize_payload 转为脱敏证据引用
	assert.Equal(t, RedactedEvidenceReference("case", "case_1"), casePayload["case_id"])
}

// TestEvaluationContext_空指纹守卫 验证 nil 指纹不 panic
func TestEvaluationContext_空指纹守卫(t *testing.T) {
	ev := &EvaluationContext{}
	assert.Equal(t, "", ev.CapabilityID())
	assert.Equal(t, "", ev.CapabilityType())
	assert.Empty(t, ev.MatchingCalls())
}

// TestBaseEvaluator_三个助手 验证 result/not_applicable/error 形态
func TestBaseEvaluator_三个助手(t *testing.T) {
	base := &BaseEvaluator{MetricIDValue: "demo", ScopeValue: EvaluationScopeStatic}
	ev := NewEvaluationContext(testFingerprint())

	score := 1.0
	res := base.Result(ev, &score, models.MetricStatusPass, "ok", map[string]any{"api_key": "x"},
		[]models.EvidenceRef{{EvidenceType: "t", Reference: "r", Description: "d"}}, nil, nil)
	assert.Equal(t, "demo", res.MetricID)
	assert.Equal(t, "skill_flight", res.CapabilityID)
	assert.Equal(t, "skill", res.CapabilityType)
	require.NotNil(t, res.Score)
	assert.Equal(t, 1.0, *res.Score)
	assert.Equal(t, models.MetricStatusPass, res.Status)
	assert.NotEmpty(t, res.EvaluatedAt)
	assert.Equal(t, "<redacted>", res.Details["api_key"])

	// not_applicable 默认 code
	na := base.NotApplicable(ev, "no input", "")
	assert.Equal(t, models.MetricStatusNotApplicable, na.Status)
	assert.Nil(t, na.Score)
	assert.Equal(t, "missing_evaluation_input", na.Details["not_applicable_code"])
	// 显式 code
	na2 := base.NotApplicable(ev, "no case", "missing_trace_case")
	assert.Equal(t, "missing_trace_case", na2.Details["not_applicable_code"])

	// error 默认 code 与 evidence 引用
	errRes := base.Error(ev, "boom", "", "")
	assert.Equal(t, models.MetricStatusError, errRes.Status)
	assert.Nil(t, errRes.Score)
	require.Len(t, errRes.Evidence, 1)
	assert.Equal(t, "evaluation_error", errRes.Evidence[0].EvidenceType)
	assert.Equal(t, "evaluator", errRes.Evidence[0].Reference)
	require.Len(t, errRes.Failures, 1)
	assert.Equal(t, "evaluation_failed", errRes.Failures[0].Code)
	require.Len(t, errRes.Suggestions, 1)
	assert.Equal(t, "retry_evaluation", errRes.Suggestions[0].Code)
	assert.Equal(t, []string{"evaluation_failed"}, errRes.Suggestions[0].RelatedFailures)

	// 显式 code/引用
	errRes2 := base.Error(ev, "contract", "evaluation_llm_failed", "llm:demo")
	assert.Equal(t, "evaluation_llm_failed", errRes2.Failures[0].Code)
	assert.Equal(t, "llm:demo", errRes2.Evidence[0].Reference)
}

// fakeEvaluator 最小结构评估器（契约测试用）
type fakeEvaluator struct {
	BaseEvaluator
}

// Evaluate 实现 Evaluator
func (f *fakeEvaluator) Evaluate(ctx context.Context, ev *EvaluationContext) *models.MetricResult {
	return f.Result(ev, nil, models.MetricStatusNotApplicable, "stub", nil, nil, nil, nil)
}

// TestEvaluator_接口满足 验证嵌入 BaseEvaluator 即可满足 Evaluator 接口
func TestEvaluator_接口满足(t *testing.T) {
	var _ Evaluator = (*fakeEvaluator)(nil)
	ev := NewEvaluationContext(testFingerprint())
	result := (&fakeEvaluator{BaseEvaluator{MetricIDValue: "x", ScopeValue: EvaluationScopeTrace}}).Evaluate(context.Background(), ev)
	assert.Equal(t, "x", result.MetricID)
}

// ──────────────────────────── LLM 判分机器测试 ────────────────────────────

// fakeSymphonyLLM 脚本化 LLM 载体（记录提示词与调用次数）
type fakeSymphonyLLM struct {
	responses []any
	errs      []error
	prompts   []string
	calls     int
}

// Invoke 实现 interfaces.SymphonyLLM
func (f *fakeSymphonyLLM) Invoke(ctx context.Context, messages interfaces.SymphonyMessages, options *interfaces.InvokeOptions) (any, error) {
	index := f.calls
	f.calls++
	if len(messages.Items) > 0 {
		if content, ok := messages.Items[0]["content"].(string); ok {
			f.prompts = append(f.prompts, content)
		}
	}
	if index < len(f.errs) && f.errs[index] != nil {
		return nil, f.errs[index]
	}
	if index < len(f.responses) {
		return f.responses[index], nil
	}
	return nil, assert.AnError
}

// fakeAssistantMessage 对象形态模型响应（对齐 assistant-message）
type fakeAssistantMessage struct {
	Content       string
	ParserContent any
}

// fakeTextItem 列表元素对象形态
type fakeTextItem struct {
	Text string
}

// fakeJudge 判分评估器测试载体
type fakeJudge struct {
	LLMJudgeEvaluator
}

// newFakeJudge 构造判分评估器
func newFakeJudge() *fakeJudge {
	return &fakeJudge{LLMJudgeEvaluator{
		BaseEvaluator:       BaseEvaluator{MetricIDValue: "demo", ScopeValue: EvaluationScopeStatic, RequiresLLMValue: true},
		ResponseInstruction: "INSTR",
		Rubric:              "RUBRIC",
	}}
}

// TestLLMJudge_成功判分 验证 score=1/0 映射 pass/fail 与证据
func TestLLMJudge_成功判分(t *testing.T) {
	ev := NewEvaluationContext(testFingerprint())
	ev.LLMEnabled = true
	ev.LLM = &fakeSymphonyLLM{responses: []any{map[string]any{"score": 1.0, "reason": "好"}}}
	judge := newFakeJudge()
	result := judge.Evaluate(context.Background(), ev)
	assert.Equal(t, models.MetricStatusPass, result.Status)
	require.NotNil(t, result.Score)
	assert.Equal(t, 1.0, *result.Score)
	assert.Equal(t, "好", result.Reason)
	assert.Equal(t, "llm", result.Details["evaluation_method"])
	require.Len(t, result.Evidence, 1)
	assert.Equal(t, "llm_judgment", result.Evidence[0].EvidenceType)
	assert.Equal(t, "metric:demo", result.Evidence[0].Reference)
	// 提示词首轮模板
	fake := ev.LLM.(*fakeSymphonyLLM)
	require.Len(t, fake.prompts, 1)
	assert.True(t, strings.HasPrefix(fake.prompts[0], "RUBRIC\nINSTR\nEvaluation data:\n"))
	assert.Contains(t, fake.prompts[0], "\"fingerprint\"")

	// score=0 → fail
	ev2 := NewEvaluationContext(testFingerprint())
	ev2.LLMEnabled = true
	ev2.LLM = &fakeSymphonyLLM{responses: []any{map[string]any{"score": 0.0, "reason": "差"}}}
	result2 := judge.Evaluate(context.Background(), ev2)
	assert.Equal(t, models.MetricStatusFail, result2.Status)
	require.NotNil(t, result2.Score)
	assert.Equal(t, 0.0, *result2.Score)
}

// TestLLMJudge_未启用或不配模型 验证 not_applicable evaluation_llm_unavailable
func TestLLMJudge_未启用或不配模型(t *testing.T) {
	ev := NewEvaluationContext(testFingerprint())
	fake := &fakeSymphonyLLM{}
	ev.LLM = fake
	// llm_enabled=false
	result := newFakeJudge().Evaluate(context.Background(), ev)
	assert.Equal(t, models.MetricStatusNotApplicable, result.Status)
	assert.Equal(t, "evaluation_llm_unavailable", result.Details["not_applicable_code"])
	assert.Equal(t, 0, fake.calls)
	// llm 为 nil
	ev.LLMEnabled = true
	ev.LLM = nil
	result = newFakeJudge().Evaluate(context.Background(), ev)
	assert.Equal(t, models.MetricStatusNotApplicable, result.Status)
	assert.Equal(t, "evaluation_llm_unavailable", result.Details["not_applicable_code"])
}

// TestLLMJudge_空值三值评分 验证 allows_null_score 两分支
func TestLLMJudge_空值三值评分(t *testing.T) {
	nullResp := map[string]any{"score": nil, "reason": "不适用说明"}
	ev := NewEvaluationContext(testFingerprint())
	ev.LLMEnabled = true
	ev.LLM = &fakeSymphonyLLM{responses: []any{nullResp, nullResp}}
	judge := newFakeJudge()
	judge.AllowsNullScore = true
	result := judge.Evaluate(context.Background(), ev)
	assert.Equal(t, models.MetricStatusNotApplicable, result.Status)
	assert.Nil(t, result.Score)
	assert.Equal(t, "llm_not_applicable", result.Details["not_applicable_code"])
	assert.Equal(t, "llm", result.Details["evaluation_method"])
	assert.Equal(t, "不适用说明", result.Reason)

	// 不允许 null：契约失败重试一次后 fail-soft error
	ev2 := NewEvaluationContext(testFingerprint())
	fake := &fakeSymphonyLLM{responses: []any{nullResp, nullResp}}
	ev2.LLMEnabled = true
	ev2.LLM = fake
	result2 := newFakeJudge().Evaluate(context.Background(), ev2)
	assert.Equal(t, models.MetricStatusError, result2.Status)
	assert.Equal(t, "Semantic evaluation failed (TypeError).", result2.Reason)
	require.Len(t, result2.Failures, 1)
	assert.Equal(t, "evaluation_llm_failed", result2.Failures[0].Code)
	assert.Equal(t, "llm:demo", result2.Evidence[0].Reference)
	assert.Equal(t, 2, fake.calls)
}

// TestLLMJudge_响应形态解析 验证 fence/列表/对象/parser_content 分支
func TestLLMJudge_响应形态解析(t *testing.T) {
	cases := []struct {
		name     string
		response any
		want     models.MetricStatus
	}{
		{"fenced", "\n```json\n{\"score\":1,\"reason\":\"ok\"}\n```\n", models.MetricStatusPass},
		{"单元素列表映射", []any{map[string]any{"score": 0.0, "reason": "no"}}, models.MetricStatusFail},
		{"多元素拼接", []any{
			map[string]any{"text": "{\"score\":1,"},
			&fakeTextItem{Text: "\"reason\":\"拼接\"}"},
		}, models.MetricStatusPass},
		{"对象content", &fakeAssistantMessage{Content: "{\"score\":1,\"reason\":\"ok\"}"}, models.MetricStatusPass},
		{"对象parser_content", &fakeAssistantMessage{ParserContent: map[string]any{"score": 1.0, "reason": "ok"}}, models.MetricStatusPass},
		{"字符串列表", []string{"{\"score\":1,", "\"reason\":\"ok\"}"}, models.MetricStatusPass},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev := NewEvaluationContext(testFingerprint())
			ev.LLMEnabled = true
			ev.LLM = &fakeSymphonyLLM{responses: []any{tc.response}}
			result := newFakeJudge().Evaluate(context.Background(), ev)
			assert.Equal(t, tc.want, result.Status, "reason=%s", result.Reason)
		})
	}
}

// TestLLMJudge_修复重试一次 验证契约失败带 previous output 重试成功/再失败
func TestLLMJudge_修复重试一次(t *testing.T) {
	ev := NewEvaluationContext(testFingerprint())
	fake := &fakeSymphonyLLM{responses: []any{
		"not json api_key=abcd1234",
		map[string]any{"score": 1.0, "reason": "ok"},
	}}
	ev.LLMEnabled = true
	ev.LLM = fake
	result := newFakeJudge().Evaluate(context.Background(), ev)
	assert.Equal(t, models.MetricStatusPass, result.Status)
	require.Len(t, fake.prompts, 2)
	retryPrompt := fake.prompts[1]
	assert.Contains(t, retryPrompt, "The previous response did not satisfy the response contract.")
	assert.Contains(t, retryPrompt, "Validation error:")
	assert.Contains(t, retryPrompt, "JSONDecodeError")
	assert.Contains(t, retryPrompt, "<previous_invalid_output>")
	assert.Contains(t, retryPrompt, "</previous_invalid_output>")
	assert.Contains(t, retryPrompt, "Re-evaluate against the original rubric and data")
	// 上轮输出脱敏（敏感赋值被替换）
	assert.NotContains(t, retryPrompt, "abcd1234")

	// 再失败：第二次仍契约错误 → error（仅重试一次）
	ev2 := NewEvaluationContext(testFingerprint())
	fake2 := &fakeSymphonyLLM{responses: []any{"bad", "still bad"}}
	ev2.LLMEnabled = true
	ev2.LLM = fake2
	result2 := newFakeJudge().Evaluate(context.Background(), ev2)
	assert.Equal(t, models.MetricStatusError, result2.Status)
	assert.Equal(t, "Semantic evaluation failed (JSONDecodeError).", result2.Reason)
	assert.Equal(t, 2, fake2.calls)
}

// TestLLMJudge_调用异常不重试 验证首次 Invoke 报错直接 fail-soft
func TestLLMJudge_调用异常不重试(t *testing.T) {
	ev := NewEvaluationContext(testFingerprint())
	fake := &fakeSymphonyLLM{errs: []error{assert.AnError, nil},
		responses: []any{nil, map[string]any{"score": 1.0, "reason": "ok"}}}
	ev.LLMEnabled = true
	ev.LLM = fake
	result := newFakeJudge().Evaluate(context.Background(), ev)
	assert.Equal(t, models.MetricStatusError, result.Status)
	assert.Contains(t, result.Reason, "Semantic evaluation failed (")
	assert.Equal(t, 1, fake.calls)
}

// TestLLMJudge_前置校验短路 验证 ValidateContext 提前返回不调模型
type shortCircuitJudge struct {
	fakeJudge
}

// ValidateContext 覆写提前返回失败结果
func (s *shortCircuitJudge) ValidateContext(ev *EvaluationContext) *models.MetricResult {
	return s.Result(ev, nil, models.MetricStatusFail, "missing", nil, nil, nil, nil)
}

// TestLLMJudge_前置校验短路 验证 ValidateContext 命中即返回
func TestLLMJudge_前置校验短路(t *testing.T) {
	ev := NewEvaluationContext(testFingerprint())
	fake := &fakeSymphonyLLM{}
	ev.LLMEnabled = true
	ev.LLM = fake
	judge := &shortCircuitJudge{fakeJudge: *newFakeJudge()}
	// Go 嵌入无虚方法分发：构造时绑定外层覆写方法（对齐 BaseScanner 先例）
	judge.LLMJudgeEvaluator.validateContextHook = judge.ValidateContext
	result := judge.Evaluate(context.Background(), ev)
	assert.Equal(t, models.MetricStatusFail, result.Status)
	assert.Equal(t, "missing", result.Reason)
	assert.Equal(t, 0, fake.calls)
}

// TestValidateLLMResponse_契约错误文案 验证各契约失败消息逐字
func TestValidateLLMResponse_契约错误文案(t *testing.T) {
	cases := []struct {
		name       string
		response   any
		allowsNull bool
		wantDetail string
	}{
		{"缺score", map[string]any{"reason": "r"}, false, "TypeError: the response score is missing"},
		{"缺reason", map[string]any{"score": 1.0}, false, "TypeError: the response reason is missing"},
		{"reason空白", map[string]any{"score": 1.0, "reason": "  "}, false, "TypeError: the response reason is missing"},
		{"null不允许", map[string]any{"score": nil, "reason": "r"}, false, "TypeError: the response score is not numeric"},
		{"bool分数", map[string]any{"score": true, "reason": "r"}, false, "TypeError: the response score is not numeric"},
		{"字符串分数", map[string]any{"score": "1", "reason": "r"}, false, "TypeError: the response score is not numeric"},
		{"非二值", map[string]any{"score": 0.5, "reason": "r"}, false, "ValueError: the response score is not binary"},
		{"空列表", []any{}, false, "ValueError: the model returned no response"},
		{"非映射", 123, true, "TypeError: the model response is not a mapping"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, _, err := validateLLMResponse(tc.response, tc.allowsNull)
			require.Error(t, err)
			contract, ok := err.(*llmResponseContractError)
			require.True(t, ok)
			assert.Equal(t, tc.wantDetail, contract.detail)
		})
	}
	// JSON 语法错误含行/列明细
	_, _, _, _, err := validateLLMResponse("{bad", false)
	require.Error(t, err)
	contract := err.(*llmResponseContractError)
	assert.Equal(t, "JSONDecodeError", contract.publicType)
	assert.Contains(t, contract.detail, "line 1, column")
	assert.Equal(t, "{bad", contract.previousOutput)
}

// TestSanitizeLLMResponsePreview_截断脱敏 验证 2000 上限与脱敏
func TestSanitizeLLMResponsePreview_截断脱敏(t *testing.T) {
	assert.Equal(t, "ok", sanitizeLLMResponsePreview("ok"))
	redacted := sanitizeLLMResponsePreview("api_key=secret123")
	assert.NotContains(t, redacted, "secret123")
	long := strings.Repeat("a", llmResponsePreviewLimit+10)
	preview := sanitizeLLMResponsePreview(long)
	assert.Len(t, preview, llmResponsePreviewLimit)
	assert.True(t, strings.HasSuffix(preview, "..."))
}

// fakeTextContent 对齐 core schema.MessageContent（Stringer 文本承载）
type fakeTextContent struct{ text string }

// String 返回纯文本
func (c fakeTextContent) String() string { return c.text }

// fakeCoreMessage 对齐 core AssistantMessage 对象形态（Content 为 Stringer 值）
type fakeCoreMessage struct {
	Content fakeTextContent
}

// TestLLMJudge_CoreAssistantMessage形态 验证 MessageContent Stringer 文本解析
func TestLLMJudge_CoreAssistantMessage形态(t *testing.T) {
	ev := NewEvaluationContext(testFingerprint())
	ev.LLMEnabled = true
	ev.LLM = &fakeSymphonyLLM{responses: []any{&fakeCoreMessage{
		Content: fakeTextContent{text: `{"score":1,"reason":"ok"}`},
	}}}
	result := newFakeJudge().Evaluate(context.Background(), ev)
	assert.Equal(t, models.MetricStatusPass, result.Status)
	require.NotNil(t, result.Score)
	assert.Equal(t, 1.0, *result.Score)
}
