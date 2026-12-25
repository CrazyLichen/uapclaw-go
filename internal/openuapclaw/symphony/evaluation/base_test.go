package evaluation

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
