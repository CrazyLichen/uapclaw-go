package evaluation

import (
	"context"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// ──────────────────────────── 确定性评估器测试 ────────────────────────────

// TestStructureConformance_合法指纹 验证 pass 与 checked_fields
func TestStructureConformance_合法指纹(t *testing.T) {
	ev := NewEvaluationContext(testFingerprint())
	result := NewStructureConformanceEvaluator().Evaluate(context.Background(), ev)
	assert.Equal(t, models.MetricStatusPass, result.Status)
	require.NotNil(t, result.Score)
	assert.Equal(t, 1.0, *result.Score)
	assert.Equal(t, "The fingerprint conforms to the public structure contract.", result.Reason)
	assert.Equal(t, 7, result.Details["checked_fields"])
	require.Len(t, result.Evidence, 1)
	assert.Equal(t, "capability_fingerprint", result.Evidence[0].EvidenceType)
	assert.Equal(t, "capability:skill_flight", result.Evidence[0].Reference)
}

// TestStructureConformance_非法指纹 验证失败明细/失败原因/建议
func TestStructureConformance_非法指纹(t *testing.T) {
	fp := testFingerprint()
	fp.Description = ""
	fp.Name = "  "
	fp.ContentHash = ""
	fp.Inputs = []models.CapabilityIO{{Name: ""}, {Name: "city"}}
	fp.Outputs = []models.CapabilityIO{{Name: "dup"}, {Name: "dup"}}
	ev := NewEvaluationContext(fp)
	result := NewStructureConformanceEvaluator().Evaluate(context.Background(), ev)
	assert.Equal(t, models.MetricStatusFail, result.Status)
	require.NotNil(t, result.Score)
	assert.Equal(t, 0.0, *result.Score)
	assert.Equal(t, "The fingerprint has 4 structural issue(s).", result.Reason)
	invalidFields, ok := result.Details["invalid_fields"].([]any)
	require.True(t, ok)
	assert.Equal(t, []any{"name", "content_hash", "inputs", "outputs"}, invalidFields)
	require.Len(t, result.Failures, 4)
	assert.Equal(t, "invalid_name", result.Failures[0].Code)
	assert.Equal(t, "name must be a non-empty string", result.Failures[0].Message)
	assert.Equal(t, models.FailureSeverityWarning, result.Failures[0].Severity)
	assert.Equal(t, "invalid_inputs", result.Failures[2].Code)
	assert.Equal(t, "inputs entries must have non-empty names", result.Failures[2].Message)
	assert.Equal(t, "invalid_outputs", result.Failures[3].Code)
	assert.Equal(t, "outputs names must be unique", result.Failures[3].Message)
	require.Len(t, result.Suggestions, 4)
	assert.Equal(t, "fix_name", result.Suggestions[0].Code)
	assert.Equal(t, "Normalize the fingerprint name field before evaluation.", result.Suggestions[0].Message)
	assert.Equal(t, models.SuggestionPriorityHigh, result.Suggestions[0].Priority)
	assert.Equal(t, []string{"invalid_name"}, result.Suggestions[0].RelatedFailures)
}

// TestStructureConformance_序列三字段通过判定 验证 tags/IO 序列判定语义
func TestStructureConformance_序列三字段通过判定(t *testing.T) {
	// 合法指纹（head 字段值来自嵌入描述符）经嵌入字段访问均有值
	fp := testFingerprint()
	fp.Tags = nil
	ev := NewEvaluationContext(fp)
	result := NewStructureConformanceEvaluator().Evaluate(context.Background(), ev)
	assert.Equal(t, models.MetricStatusPass, result.Status)
}

// TestSuccessRate_直接评估分支 验证 true/false/nil 三态
func TestSuccessRate_直接评估分支(t *testing.T) {
	evaluator := NewSuccessRateEvaluator()
	trueValue := true
	falseValue := false

	okCase := testCase()
	okCase.Success = &trueValue
	ev := NewEvaluationContext(testFingerprint())
	ev.Case = okCase
	result := evaluator.Evaluate(context.Background(), ev)
	assert.Equal(t, models.MetricStatusPass, result.Status)
	require.NotNil(t, result.Score)
	assert.Equal(t, 1.0, *result.Score)
	assert.Equal(t, "The execution succeeded.", result.Reason)
	require.Len(t, result.Evidence, 1)
	assert.Equal(t, "evaluation_case", result.Evidence[0].EvidenceType)
	assert.Equal(t, RedactedEvidenceReference("case", "case_1"), result.Evidence[0].Reference)

	failCase := testCase()
	failCase.Success = &falseValue
	ev2 := NewEvaluationContext(testFingerprint())
	ev2.Case = failCase
	result2 := evaluator.Evaluate(context.Background(), ev2)
	assert.Equal(t, models.MetricStatusFail, result2.Status)
	require.NotNil(t, result2.Score)
	assert.Equal(t, 0.0, *result2.Score)
	assert.Equal(t, "The execution did not succeed.", result2.Reason)
	require.Len(t, result2.Failures, 1)
	assert.Equal(t, "execution_unsuccessful", result2.Failures[0].Code)
	assert.Equal(t, models.FailureSeverityWarning, result2.Failures[0].Severity)
	require.Len(t, result2.Suggestions, 1)
	assert.Equal(t, "inspect_execution_failure", result2.Suggestions[0].Code)

	nilCase := testCase()
	ev3 := NewEvaluationContext(testFingerprint())
	ev3.Case = nilCase
	result3 := evaluator.Evaluate(context.Background(), ev3)
	assert.Equal(t, models.MetricStatusNotApplicable, result3.Status)
	assert.Equal(t, "missing_success_outcome", result3.Details["not_applicable_code"])
	assert.Equal(t, "The trace does not contain an execution outcome.", result3.Reason)
}

// TestSuccessRate_间接与缺用例 验证间接评估不打分与缺失用例
func TestSuccessRate_间接与缺用例(t *testing.T) {
	evaluator := NewSuccessRateEvaluator()
	// 缺用例
	ev := NewEvaluationContext(testFingerprint())
	result := evaluator.Evaluate(context.Background(), ev)
	assert.Equal(t, models.MetricStatusNotApplicable, result.Status)
	assert.Equal(t, "missing_trace_case", result.Details["not_applicable_code"])
	assert.Equal(t, "No evaluation trace case was supplied.", result.Reason)

	// 间接（case 身份指向其他能力）→ success 按 None 处理
	trueValue := true
	otherCase := testCase()
	otherCase.CapabilityID = "skill_other"
	otherCase.Success = &trueValue
	ev2 := NewEvaluationContext(testFingerprint())
	ev2.Case = otherCase
	result2 := evaluator.Evaluate(context.Background(), ev2)
	assert.Equal(t, models.MetricStatusNotApplicable, result2.Status)
	assert.Equal(t, "missing_success_outcome", result2.Details["not_applicable_code"])
}

// TestLatency_观测分支 验证 ttft/e2e 观测与 observed 状态
func TestLatency_观测分支(t *testing.T) {
	evaluator := NewLatencyEvaluator()
	ttft, e2e := 120.5, 900.0
	// 两者皆有
	caseBoth := testCase()
	caseBoth.Latency = &models.Latency{TTFT: &ttft, E2E: &e2e}
	ev := NewEvaluationContext(testFingerprint())
	ev.Case = caseBoth
	result := evaluator.Evaluate(context.Background(), ev)
	assert.Equal(t, models.MetricStatusObserved, result.Status)
	assert.Nil(t, result.Score)
	assert.Equal(t, "Latency was observed without applying a target or admission threshold.", result.Reason)
	assert.Equal(t, 120.5, result.Details["ttft_ms"])
	assert.Equal(t, 900.0, result.Details["e2e_ms"])

	// 仅 ttft
	caseTTFT := testCase()
	caseTTFT.Latency = &models.Latency{TTFT: &ttft}
	ev2 := NewEvaluationContext(testFingerprint())
	ev2.Case = caseTTFT
	result2 := evaluator.Evaluate(context.Background(), ev2)
	assert.Equal(t, models.MetricStatusObserved, result2.Status)
	assert.Equal(t, 120.5, result2.Details["ttft_ms"])
	_, hasE2E := result2.Details["e2e_ms"]
	assert.False(t, hasE2E)

	// 延迟对象存在但两值皆空
	caseEmpty := testCase()
	caseEmpty.Latency = &models.Latency{}
	ev3 := NewEvaluationContext(testFingerprint())
	ev3.Case = caseEmpty
	result3 := evaluator.Evaluate(context.Background(), ev3)
	assert.Equal(t, models.MetricStatusNotApplicable, result3.Status)
	assert.Equal(t, "missing_latency_observation", result3.Details["not_applicable_code"])
	assert.Equal(t, "The trace has no latency observations.", result3.Reason)

	// latency 对象缺失
	caseNil := testCase()
	caseNil.Latency = nil
	ev4 := NewEvaluationContext(testFingerprint())
	ev4.Case = caseNil
	result4 := evaluator.Evaluate(context.Background(), ev4)
	assert.Equal(t, models.MetricStatusNotApplicable, result4.Status)
	assert.Equal(t, "missing_latency_observation", result4.Details["not_applicable_code"])
	assert.Equal(t, "The trace has no latency value.", result4.Reason)

	// 间接评估
	caseIndirect := testCase()
	caseIndirect.CapabilityID = "skill_other"
	caseIndirect.Latency = &models.Latency{TTFT: &ttft}
	ev5 := NewEvaluationContext(testFingerprint())
	ev5.Case = caseIndirect
	result5 := evaluator.Evaluate(context.Background(), ev5)
	assert.Equal(t, models.MetricStatusNotApplicable, result5.Status)
	assert.Equal(t, "missing_latency_observation", result5.Details["not_applicable_code"])
	assert.Equal(t, "The trace does not contain latency for the evaluated child capability.", result5.Reason)

	// 缺用例
	ev6 := NewEvaluationContext(testFingerprint())
	result6 := evaluator.Evaluate(context.Background(), ev6)
	assert.Equal(t, models.MetricStatusNotApplicable, result6.Status)
	assert.Equal(t, "missing_trace_case", result6.Details["not_applicable_code"])
}

// TestLatencyStatistics_分布统计 验证分位插值与过滤
func TestLatencyStatistics_分布统计(t *testing.T) {
	assert.Empty(t, LatencyStatistics(nil))
	// 全无效样本
	assert.Empty(t, LatencyStatistics([]float64{math.NaN(), math.Inf(1), -1}))

	stats := LatencyStatistics([]float64{100, 200, 300})
	require.NotEmpty(t, stats)
	assert.Equal(t, 200.0, stats["avg_ms"])
	assert.Equal(t, 200.0, stats["p50_ms"])
	assert.Equal(t, 290.0, stats["p95_ms"])
	assert.Equal(t, 300.0, stats["max_ms"])
	assert.Equal(t, 3, stats["count"])
	assert.Equal(t, []float64{100, 200, 300}, stats["samples_ms"])

	// 两样本
	stats2 := LatencyStatistics([]float64{100, 300})
	assert.Equal(t, 200.0, stats2["p50_ms"])
	assert.Equal(t, 290.0, stats2["p95_ms"])
	// 单样本：分位恒为自身
	stats3 := LatencyStatistics([]float64{50})
	assert.Equal(t, 50.0, stats3["p50_ms"])
	assert.Equal(t, 50.0, stats3["p95_ms"])
	// 无效样本被过滤后保留有效值
	stats4 := LatencyStatistics([]float64{math.NaN(), -5, math.Inf(1), 10})
	assert.Equal(t, 1, stats4["count"])
	assert.Equal(t, 10.0, stats4["avg_ms"])
}

// TestHasOutputEvidence_证据判定 验证空串/空容器/标量
func TestHasOutputEvidence_证据判定(t *testing.T) {
	assert.False(t, hasOutputEvidence(nil))
	assert.False(t, hasOutputEvidence("   "))
	assert.True(t, hasOutputEvidence("ok"))
	assert.False(t, hasOutputEvidence(map[string]any{}))
	assert.True(t, hasOutputEvidence(map[string]any{"a": 1}))
	assert.False(t, hasOutputEvidence([]any{}))
	assert.True(t, hasOutputEvidence([]any{1}))
	assert.True(t, hasOutputEvidence(42))
	assert.False(t, hasOutputEvidence([]string{}))
}

// TestChildHasInputContext_输入上下文 验证 query 与消息前序用户输入
func TestChildHasInputContext_输入上下文(t *testing.T) {
	// 无 case
	assert.False(t, childHasInputContext(NewEvaluationContext(testFingerprint())))
	// query 有效
	queryCase := testCase()
	ev := NewEvaluationContext(testFingerprint())
	ev.Case = queryCase
	assert.True(t, childHasInputContext(ev))
	// query 空但匹配调用前有用户消息
	emptyQuery := testCase()
	emptyQuery.Query = ""
	emptyQuery.Message = []map[string]any{
		{"role": "user", "content": "查航班"},
		{"role": "assistant", "tool_calls": []any{map[string]any{
			"id": "tc1", "function": map[string]any{"name": "flight_booking", "arguments": "{}"},
		}}},
	}
	ev2 := NewEvaluationContext(testFingerprint())
	ev2.Case = emptyQuery
	assert.True(t, childHasInputContext(ev2))
	// query 空且无用户消息
	noInput := testCase()
	noInput.Query = ""
	noInput.Message = []map[string]any{{"role": "assistant", "content": "hi"}}
	ev3 := NewEvaluationContext(testFingerprint())
	ev3.Case = noInput
	assert.False(t, childHasInputContext(ev3))
}
