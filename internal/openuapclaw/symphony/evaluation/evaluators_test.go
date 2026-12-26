package evaluation

import (
	"context"
	"math"
	"strings"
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

// ──────────────────────────── 语义 LLM 评估器测试 ────────────────────────────

// llmEnabledContext 构造启用 fake LLM 的上下文
func llmEnabledContext(fp *models.CapabilityFingerprint, fake *fakeSymphonyLLM) *EvaluationContext {
	ev := NewEvaluationContext(fp)
	ev.LLMEnabled = true
	ev.LLM = fake
	return ev
}

// TestDescriptionQuality_空描述与判分 验证确定性失败与 LLM 判分
func TestDescriptionQuality_空描述与判分(t *testing.T) {
	evaluator := NewDescriptionQualityEvaluator()
	fp := testFingerprint()
	fp.Description = "  "
	result := evaluator.Evaluate(context.Background(), llmEnabledContext(fp, &fakeSymphonyLLM{}))
	assert.Equal(t, models.MetricStatusFail, result.Status)
	assert.Equal(t, "The capability description is empty.", result.Reason)
	require.Len(t, result.Failures, 1)
	assert.Equal(t, "missing_description", result.Failures[0].Code)
	require.Len(t, result.Suggestions, 1)
	assert.Equal(t, "add_capability_description", result.Suggestions[0].Code)

	fp2 := testFingerprint()
	fake := &fakeSymphonyLLM{responses: []any{map[string]any{"score": 1.0, "reason": "ok"}}}
	result2 := evaluator.Evaluate(context.Background(), llmEnabledContext(fp2, fake))
	assert.Equal(t, models.MetricStatusPass, result2.Status)
}

// TestClassificationConsistency_全空与判分 验证分类一致性前置判定
func TestClassificationConsistency_全空与判分(t *testing.T) {
	evaluator := NewClassificationConsistencyEvaluator()
	fp := testFingerprint()
	fp.Classification = ""
	fp.Tags = nil
	result := evaluator.Evaluate(context.Background(), llmEnabledContext(fp, &fakeSymphonyLLM{}))
	assert.Equal(t, models.MetricStatusFail, result.Status)
	assert.Equal(t, "The fingerprint has neither a classification nor tags.", result.Reason)
	require.Len(t, result.Failures, 1)
	assert.Equal(t, "missing_classification", result.Failures[0].Code)
	require.Len(t, result.Suggestions, 1)
	assert.Equal(t, "add_classification", result.Suggestions[0].Code)
	assert.Equal(t, models.SuggestionPriorityMedium, result.Suggestions[0].Priority)

	// 分类空但 tags 非空 → 进 LLM 判分
	fp2 := testFingerprint()
	fp2.Classification = ""
	fake := &fakeSymphonyLLM{responses: []any{map[string]any{"score": 0.0, "reason": "不一致"}}}
	result2 := evaluator.Evaluate(context.Background(), llmEnabledContext(fp2, fake))
	assert.Equal(t, models.MetricStatusFail, result2.Status)
}

// TestAccuracy_精确匹配短路 验证 exact_match 分支不调模型
func TestAccuracy_精确匹配短路(t *testing.T) {
	evaluator := NewAccuracyEvaluator()
	traceCase := testCase()
	traceCase.Output = map[string]any{"ticket": "MU5101"}
	traceCase.ExpectedOutput = map[string]any{"ticket": "MU5101"}
	fake := &fakeSymphonyLLM{}
	ev := llmEnabledContext(testFingerprint(), fake)
	ev.Case = traceCase
	result := evaluator.Evaluate(context.Background(), ev)
	assert.Equal(t, models.MetricStatusPass, result.Status)
	require.NotNil(t, result.Score)
	assert.Equal(t, 1.0, *result.Score)
	assert.Equal(t, "Output exactly matches the supplied expected output.", result.Reason)
	assert.Equal(t, "exact_match", result.Details["evaluation_method"])
	assert.Equal(t, 0, fake.calls)
}

// TestAccuracy_缺失输出与判分载荷 验证 missing_output 与 reference_time 注入
func TestAccuracy_缺失输出与判分载荷(t *testing.T) {
	evaluator := NewAccuracyEvaluator()
	// 无可用输入证据 → not_applicable missing_output
	emptyCase := &models.EvaluationCase{
		CaseID: "case_empty", CapabilityID: "skill_flight", CapabilityType: "skill",
	}
	ev := llmEnabledContext(testFingerprint(), &fakeSymphonyLLM{})
	ev.Case = emptyCase
	result := evaluator.Evaluate(context.Background(), ev)
	assert.Equal(t, models.MetricStatusNotApplicable, result.Status)
	assert.Equal(t, "missing_output", result.Details["not_applicable_code"])
	assert.Equal(t, "The trace has no usable message or output.", result.Reason)

	// 事件时间来源
	eventTime := "2026-12-25T10:00:00+08:00"
	okCase := testCase()
	okCase.EventTime = &eventTime
	fake := &fakeSymphonyLLM{responses: []any{map[string]any{"score": 1.0, "reason": "准确"}}}
	ev2 := llmEnabledContext(testFingerprint(), fake)
	ev2.Case = okCase
	result2 := evaluator.Evaluate(context.Background(), ev2)
	assert.Equal(t, models.MetricStatusPass, result2.Status)
	require.Len(t, fake.prompts, 1)
	assert.Contains(t, fake.prompts[0], `"reference_time":"2026-12-25T10:00:00+08:00"`)
	assert.Contains(t, fake.prompts[0], `"reference_time_source":"event_time"`)

	// 无事件时间 → 评估时间
	noTimeCase := testCase()
	fake2 := &fakeSymphonyLLM{responses: []any{map[string]any{"score": 0.0, "reason": "错"}}}
	ev3 := llmEnabledContext(testFingerprint(), fake2)
	ev3.Case = noTimeCase
	result3 := evaluator.Evaluate(context.Background(), ev3)
	assert.Equal(t, models.MetricStatusFail, result3.Status)
	require.Len(t, fake2.prompts, 1)
	assert.Contains(t, fake2.prompts[0], `"reference_time_source":"evaluation_time"`)
	assert.Contains(t, fake2.prompts[0], "+00:00")
}

// TestCompleteness_缺失输出失败与判分 验证 fail/suggest 与 LLM 判分
func TestCompleteness_缺失输出失败与判分(t *testing.T) {
	evaluator := NewCompletenessEvaluator()
	emptyCase := &models.EvaluationCase{
		CaseID: "case_empty", CapabilityID: "skill_flight", CapabilityType: "skill",
	}
	ev := llmEnabledContext(testFingerprint(), &fakeSymphonyLLM{})
	ev.Case = emptyCase
	result := evaluator.Evaluate(context.Background(), ev)
	assert.Equal(t, models.MetricStatusFail, result.Status)
	assert.Equal(t, "The trace contains no usable message or output.", result.Reason)
	require.Len(t, result.Failures, 1)
	assert.Equal(t, "missing_output", result.Failures[0].Code)
	require.Len(t, result.Suggestions, 1)
	assert.Equal(t, "produce_complete_output", result.Suggestions[0].Code)

	fake := &fakeSymphonyLLM{responses: []any{map[string]any{"score": 1.0, "reason": "完成"}}}
	ev2 := llmEnabledContext(testFingerprint(), fake)
	ev2.Case = testCase()
	result2 := evaluator.Evaluate(context.Background(), ev2)
	assert.Equal(t, models.MetricStatusPass, result2.Status)
	// 载荷来自 _outputEvaluationPayload（直接评估原样）
	require.Len(t, fake.prompts, 1)
	assert.Contains(t, fake.prompts[0], `"query":"订明天去上海的机票"`)
}

// TestCapabilitySelection_调用判定 验证无调用不适用与有调用判分
func TestCapabilitySelection_调用判定(t *testing.T) {
	evaluator := NewCapabilitySelectionEvaluator()
	noCallCase := testCase()
	ev := llmEnabledContext(testFingerprint(), &fakeSymphonyLLM{})
	ev.Case = noCallCase
	result := evaluator.Evaluate(context.Background(), ev)
	assert.Equal(t, models.MetricStatusNotApplicable, result.Status)
	assert.Equal(t, "missing_capability_calls", result.Details["not_applicable_code"])

	withCall := testCase()
	withCall.Message = append(withCall.Message, map[string]any{
		"role": "assistant",
		"tool_calls": []any{map[string]any{
			"id": "tc1", "function": map[string]any{"name": "flight_booking", "arguments": "{}"},
		}},
	})
	fake := &fakeSymphonyLLM{responses: []any{map[string]any{"score": 1.0, "reason": "合适"}}}
	ev2 := llmEnabledContext(testFingerprint(), fake)
	ev2.Case = withCall
	result2 := evaluator.Evaluate(context.Background(), ev2)
	assert.Equal(t, models.MetricStatusPass, result2.Status)
}

// TestCompositionEffectiveness_调用数门槛 验证 <2 不适用与 >=2 判分
func TestCompositionEffectiveness_调用数门槛(t *testing.T) {
	evaluator := NewCompositionEffectivenessEvaluator()
	oneCall := testCase()
	oneCall.Message = append(oneCall.Message, map[string]any{
		"role": "assistant",
		"tool_calls": []any{map[string]any{
			"id": "tc1", "function": map[string]any{"name": "a", "arguments": "{}"},
		}},
	})
	ev := llmEnabledContext(testFingerprint(), &fakeSymphonyLLM{})
	ev.Case = oneCall
	result := evaluator.Evaluate(context.Background(), ev)
	assert.Equal(t, models.MetricStatusNotApplicable, result.Status)
	assert.Equal(t, "insufficient_composition_calls", result.Details["not_applicable_code"])
	assert.Equal(t, "Composition evaluation requires at least two observed capability calls.", result.Reason)

	twoCalls := testCase()
	twoCalls.Message = append(twoCalls.Message, map[string]any{
		"role": "assistant",
		"tool_calls": []any{
			map[string]any{"id": "tc1", "function": map[string]any{"name": "a", "arguments": "{}"}},
			map[string]any{"id": "tc2", "function": map[string]any{"name": "b", "arguments": "{}"}},
		},
	})
	fake := &fakeSymphonyLLM{responses: []any{map[string]any{"score": 1.0, "reason": "有效"}}}
	ev2 := llmEnabledContext(testFingerprint(), fake)
	ev2.Case = twoCalls
	result2 := evaluator.Evaluate(context.Background(), ev2)
	assert.Equal(t, models.MetricStatusPass, result2.Status)
}

// TestOutputEvaluationPayload_间接裁剪 验证子能力片段筛选与置空
func TestOutputEvaluationPayload_间接裁剪(t *testing.T) {
	traceCase := &models.EvaluationCase{
		CaseID:         "case_child",
		CapabilityID:   "skill_child",
		CapabilityType: "skill",
		Query:          "订机票",
		Output:         "子能力输出",
		ExpectedOutput: "期望",
		Success:        boolPtr(true),
		Message: []map[string]any{
			{"role": "user", "content": "订机票"},
			{"role": "assistant", "tool_calls": []any{
				map[string]any{"id": "tc1", "function": map[string]any{"name": "flight_booking", "arguments": "{}"}},
				map[string]any{"id": "tc2", "function": map[string]any{"name": "other_tool", "arguments": "{}"}},
			}},
			{"role": "tool", "tool_call_id": "tc1", "content": "航班结果"},
			{"role": "tool", "tool_call_id": "tc2", "content": "其他结果"},
		},
	}
	ev := NewEvaluationContext(testFingerprint())
	ev.Case = traceCase
	payload := outputEvaluationPayload(ev)
	casePayload, ok := payload["case"].(map[string]any)
	require.True(t, ok)
	assert.Nil(t, casePayload["expected_output"])
	assert.Nil(t, casePayload["output"])
	assert.Nil(t, casePayload["success"])
	message, ok := casePayload["message"].([]any)
	require.True(t, ok)
	require.Len(t, message, 3)
	assert.Equal(t, "user", message[0].(map[string]any)["role"])
	assistant := message[1].(map[string]any)
	assert.Equal(t, "assistant", assistant["role"])
	assert.Nil(t, assistant["content"])
	toolCalls, ok := assistant["tool_calls"].([]any)
	require.True(t, ok)
	require.Len(t, toolCalls, 1)
	assert.Equal(t, "tc1", toolCalls[0].(map[string]any)["id"])
	toolMsg := message[2].(map[string]any)
	assert.Equal(t, "tool", toolMsg["role"])
	assert.Equal(t, "tc1", toolMsg["tool_call_id"])

	// 直接评估原样返回
	directCase := testCase()
	ev2 := NewEvaluationContext(testFingerprint())
	ev2.Case = directCase
	directPayload := outputEvaluationPayload(ev2)
	directCasePayload := directPayload["case"].(map[string]any)
	assert.Equal(t, "已为您预订", directCasePayload["output"])
}

// TestCompactAccuracyPayload_裁剪空字段 验证 None/空 query/空 message 删除
func TestCompactAccuracyPayload_裁剪空字段(t *testing.T) {
	payload := map[string]any{
		"case": map[string]any{
			"query":           "",
			"message":         []any{},
			"output":          nil,
			"expected_output": nil,
			"success":         true,
			"output_note":     "keep",
		},
	}
	compacted := compactAccuracyPayload(payload)
	casePayload := compacted["case"].(map[string]any)
	_, hasQuery := casePayload["query"]
	assert.False(t, hasQuery)
	_, hasMessage := casePayload["message"]
	assert.False(t, hasMessage)
	_, hasOutput := casePayload["output"]
	assert.False(t, hasOutput)
	assert.Equal(t, true, casePayload["success"])
	assert.Equal(t, "keep", casePayload["output_note"])
	// 无 case 原样
	plain := map[string]any{"fingerprint": map[string]any{}}
	assert.Equal(t, plain, compactAccuracyPayload(plain))
}

// TestRubricVerbatim_逐字复制 验证 rubric 常量与 Python 源码字符数一致
func TestRubricVerbatim_逐字复制(t *testing.T) {
	counts := map[string]struct {
		text  string
		runes int
	}{
		"description":              {descriptionQualityRubric, 153},
		"classification":           {classificationConsistencyRubric, 128},
		"accuracy":                 {accuracyRubric, 1685},
		"accuracyInstruction":      {accuracyResponseInstruction, 141},
		"completeness":             {completenessRubric, 213},
		"capabilitySelection":      {capabilitySelectionRubric, 163},
		"compositionEffectiveness": {compositionEffectivenessRubric, 132},
	}
	for name, item := range counts {
		assert.Equal(t, item.runes, len([]rune(item.text)), name)
	}
	assert.Contains(t, accuracyRubric, "准确性三值评分标准：")
	assert.Contains(t, accuracyRubric, "只要存在事实性错误即判定为不及格。")
	assert.True(t, strings.HasPrefix(accuracyResponseInstruction, "Return only JSON with score 0, 1, or null"))
}

// TestBuiltinEvaluators_顺序与形态 验证 9 内置评估器顺序/作用域/LLM 标志
func TestBuiltinEvaluators_顺序与形态(t *testing.T) {
	evaluators := BuiltinEvaluators()
	require.Len(t, evaluators, 9)
	wantIDs := []string{
		"structure_conformance", "description_quality", "classification_consistency",
		"success_rate", "latency", "accuracy", "completeness",
		"capability_selection", "composition_effectiveness",
	}
	wantScopes := []EvaluationScope{
		EvaluationScopeStatic, EvaluationScopeStatic, EvaluationScopeStatic,
		EvaluationScopeTrace, EvaluationScopeTrace, EvaluationScopeTrace, EvaluationScopeTrace,
		EvaluationScopeTrace, EvaluationScopeTrace,
	}
	wantLLM := []bool{false, true, true, false, false, true, true, true, true}
	for i, evaluator := range evaluators {
		assert.Equal(t, wantIDs[i], evaluator.MetricID())
		assert.Equal(t, wantScopes[i], evaluator.Scope())
		assert.Equal(t, wantLLM[i], evaluator.RequiresLLM())
	}
}

// boolPtr 布尔指针
func boolPtr(value bool) *bool { return &value }
