package evaluation

import (
	"context"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// ──────────────────────────── 测试辅助 ────────────────────────────

// scriptEvaluator 脚本化评估器（可注入行为/签名/panic）
type scriptEvaluator struct {
	BaseEvaluator
	evaluateFn func(ctx context.Context, ev *EvaluationContext) *models.MetricResult
	signature  *string
	panicOnRun bool
}

// Evaluate 实现 Evaluator
func (s *scriptEvaluator) Evaluate(ctx context.Context, ev *EvaluationContext) *models.MetricResult {
	if s.panicOnRun {
		panic("evaluator panicked")
	}
	if s.evaluateFn != nil {
		return s.evaluateFn(ctx, ev)
	}
	score := 1.0
	return s.Result(ev, &score, models.MetricStatusPass, "ok", nil, nil, nil, nil)
}

// CacheSignature 可选签名接口（nil 表示未实现）
func (s *scriptEvaluator) CacheSignature() string {
	if s.signature == nil {
		panic("no signature")
	}
	return *s.signature
}

// unsignedEvaluator 不带签名扩展的评估器（仅 BaseEvaluator）
type unsignedEvaluator struct {
	BaseEvaluator
}

// Evaluate 实现 Evaluator
func (u *unsignedEvaluator) Evaluate(ctx context.Context, ev *EvaluationContext) *models.MetricResult {
	return u.Result(ev, nil, models.MetricStatusPass, "ok", nil, nil, nil, nil)
}

// signedLLM 带 CacheSignature 的假 LLM
type signedLLM struct {
	fakeSymphonyLLM
	signature string
}

// CacheSignature 实现扩展签名接口
func (l *signedLLM) CacheSignature() string { return l.signature }

// newTestSuite 构造默认套件（测试用）
func newTestSuite(t *testing.T, llm *fakeSymphonyLLM, enableLLM bool, limit int) *EvaluationSuite {
	t.Helper()
	suite, err := NewEvaluationSuite(nil, llm, enableLLM, limit)
	require.NoError(t, err)
	return suite
}

// scriptBase 构造脚本评估器基
func scriptBase(metricID string, scope EvaluationScope) BaseEvaluator {
	return BaseEvaluator{MetricIDValue: metricID, ScopeValue: scope}
}

// ptrString 字符串指针
func ptrString(value string) *string { return &value }

// ptrInt 整数指针
func ptrInt(value int) *int { return &value }

// ptrFloat 浮点指针
func ptrFloat(value float64) *float64 { return &value }

// eventCase 带事件时间的直接评估用例
func eventCase(caseID, eventTime string, success bool) models.EvaluationCase {
	return models.EvaluationCase{
		CaseID:         caseID,
		CapabilityID:   "skill_flight",
		CapabilityType: "skill",
		Query:          "订机票",
		Output:         "已预订",
		Success:        &success,
		EventTime:      &eventTime,
	}
}

// ──────────────────────────── 构造与注册 ────────────────────────────

// TestNewEvaluationSuite_参数校验 验证 evidence_text_limit 正整数校验
func TestNewEvaluationSuite_参数校验(t *testing.T) {
	_, err := NewEvaluationSuite(nil, nil, false, 0)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "evidence_text_limit must be a positive integer")
	_, err = NewEvaluationSuite(nil, nil, false, -3)
	require.Error(t, err)
	// nil evaluators → 9 内置
	suite, err := NewEvaluationSuite(nil, nil, false, 512)
	require.NoError(t, err)
	assert.Len(t, suite.Evaluators(), 9)
	assert.Len(t, suite.MetricIDs(), 9)
	// 显式空列表 → 0 评估器
	empty, err := NewEvaluationSuite([]Evaluator{}, nil, false, 512)
	require.NoError(t, err)
	assert.Empty(t, empty.Evaluators())
}

// TestRegister_校验与替换 验证非法评估器/重复注册/替换/注销
func TestRegister_校验与替换(t *testing.T) {
	suite, err := NewEvaluationSuite([]Evaluator{}, nil, false, 512)
	require.NoError(t, err)
	// 非法 metric_id
	bad := &unsignedEvaluator{BaseEvaluator: scriptBase(" x ", EvaluationScopeStatic)}
	assert.Error(t, suite.Register(bad, false))
	badScope := &unsignedEvaluator{BaseEvaluator: scriptBase("ok", EvaluationScope("unknown"))}
	assert.Error(t, suite.Register(badScope, false))
	var nilEvaluator *unsignedEvaluator
	assert.Error(t, suite.Register(nilEvaluator, false))
	assert.Error(t, suite.Register(nil, false))

	first := &unsignedEvaluator{BaseEvaluator: scriptBase("m1", EvaluationScopeStatic)}
	require.NoError(t, suite.Register(first, false))
	assert.Error(t, suite.Register(first, false))
	replacement := &unsignedEvaluator{BaseEvaluator: scriptBase("m1", EvaluationScopeTrace)}
	require.NoError(t, suite.Register(replacement, true))
	assert.Equal(t, EvaluationScopeTrace, suite.Evaluators()[0].Scope())
	// 注销
	removed := suite.Unregister("m1")
	require.NotNil(t, removed)
	assert.Nil(t, suite.Unregister("m1"))
	assert.Empty(t, suite.Evaluators())
	assert.Empty(t, suite.MetricIDs())
}

// TestRegister_保持插入序 验证 dict 顺序语义
func TestRegister_保持插入序(t *testing.T) {
	suite, err := NewEvaluationSuite([]Evaluator{}, nil, false, 512)
	require.NoError(t, err)
	names := []string{"b", "a", "c"}
	for _, name := range names {
		require.NoError(t, suite.Register(&unsignedEvaluator{BaseEvaluator: scriptBase(name, EvaluationScopeStatic)}, false))
	}
	assert.Equal(t, []string{"b", "a", "c"}, suite.MetricIDs())
}

// ──────────────────────────── 缓存签名 ────────────────────────────

// TestCacheSignature_内建与开关 验证确定性/禁用/扩展签名
func TestCacheSignature_内建与开关(t *testing.T) {
	suite := newTestSuite(t, nil, false, 512)
	first := suite.CacheSignature()
	require.NotNil(t, first)
	second := suite.CacheSignature()
	assert.Equal(t, *first, *second)
	// limit 变化改变签名
	other := newTestSuite(t, nil, false, 513)
	assert.NotEqual(t, *first, *other.CacheSignature())

	// 非内建且无签名 → 禁用复用
	custom, err := NewEvaluationSuite([]Evaluator{}, nil, false, 512)
	require.NoError(t, err)
	require.NoError(t, custom.Register(&unsignedEvaluator{BaseEvaluator: scriptBase("custom", EvaluationScopeStatic)}, false))
	assert.Nil(t, custom.CacheSignature())

	// 扩展签名
	sig := "custom-v1"
	signed, err := NewEvaluationSuite([]Evaluator{}, nil, false, 512)
	require.NoError(t, err)
	require.NoError(t, signed.Register(&scriptEvaluator{
		BaseEvaluator: scriptBase("custom", EvaluationScopeStatic), signature: &sig,
	}, false))
	got := signed.CacheSignature()
	require.NotNil(t, got)
	sig2 := "custom-v2"
	require.NoError(t, signed.Register(&scriptEvaluator{
		BaseEvaluator: scriptBase("custom", EvaluationScopeStatic), signature: &sig2,
	}, true))
	assert.NotEqual(t, *got, *signed.CacheSignature())

	// 空签名视为无签名
	emptySig := "   "
	blank, err := NewEvaluationSuite([]Evaluator{}, nil, false, 512)
	require.NoError(t, err)
	require.NoError(t, blank.Register(&scriptEvaluator{
		BaseEvaluator: scriptBase("custom", EvaluationScopeStatic), signature: &emptySig,
	}, false))
	assert.Nil(t, blank.CacheSignature())
}

// TestCacheSignature_LLM启用 验证 LLM 签名三态
func TestCacheSignature_LLM启用(t *testing.T) {
	// enable_llm 但无 llm → nil
	noLLM := newTestSuite(t, nil, true, 512)
	assert.Nil(t, noLLM.CacheSignature())
	// llm 无签名 → nil
	unsigned := newTestSuite(t, &fakeSymphonyLLM{}, true, 512)
	assert.Nil(t, unsigned.CacheSignature())
	// llm 有签名 → 签名参与
	llm := &signedLLM{signature: "model-a"}
	withLLM := newTestSuite(t, &llm.fakeSymphonyLLM, true, 512)
	// 该套件 LLM 字段为 fakeSymphonyLLM（无签名）；用 signedLLM 直接构造
	signedSuite, err := NewEvaluationSuite(nil, llm, true, 512)
	require.NoError(t, err)
	sig := signedSuite.CacheSignature()
	require.NotNil(t, sig)
	llm2 := &signedLLM{signature: "model-b"}
	signedSuite2, err := NewEvaluationSuite(nil, llm2, true, 512)
	require.NoError(t, err)
	assert.NotEqual(t, *sig, *signedSuite2.CacheSignature())
	_ = withLLM
}

// ──────────────────────────── Evaluate 主链 ────────────────────────────

// TestEvaluate_无轨迹默认 验证 9 指标聚合与默认降级
func TestEvaluate_无轨迹默认(t *testing.T) {
	suite := newTestSuite(t, nil, false, 512)
	fp := testFingerprint()
	quality, err := suite.Evaluate(context.Background(), fp, nil, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, "skill_flight", quality.CapabilityID)
	assert.Equal(t, "skill", quality.CapabilityType)
	assert.Nil(t, quality.Score)
	assert.Equal(t, 0, quality.SampleCount)
	assert.Equal(t, models.QualityConfidenceNone, quality.Confidence)
	assert.Equal(t, "per_metric", quality.Details["aggregation"])
	assert.Equal(t, "not_computed", quality.Details["composite_score"])
	require.Len(t, quality.Metrics, 9)
	// 顺序对齐 BUILTIN_EVALUATORS
	wantIDs := []string{"structure_conformance", "description_quality", "classification_consistency",
		"success_rate", "latency", "accuracy", "completeness", "capability_selection", "composition_effectiveness"}
	for i, metric := range quality.Metrics {
		assert.Equal(t, wantIDs[i], metric.MetricID)
	}
	// 结构合规本地通过（不调 LLM）
	assert.Equal(t, models.MetricStatusPass, quality.Metrics[0].Status)
	// 静态 LLM 指标禁用降级
	assert.Equal(t, models.MetricStatusNotApplicable, quality.Metrics[1].Status)
	assert.Equal(t, "evaluation_llm_unavailable", quality.Metrics[1].Details["not_applicable_code"])
	assert.Equal(t, models.MetricStatusNotApplicable, quality.Metrics[2].Status)
	// 轨迹指标缺用例
	for _, metric := range quality.Metrics[3:] {
		assert.Equal(t, models.MetricStatusNotApplicable, metric.Status)
		assert.Equal(t, "missing_trace_case", metric.Details["not_applicable_code"])
	}
	// 单样本聚合：details 合并计数
	assert.Equal(t, 1, quality.Metrics[0].Details["window_result_count"])
	assert.Equal(t, 1, quality.Metrics[0].Details["pass_count"])
}

// TestEvaluate_带轨迹聚合 验证逐 case 评估/case_reference/多结果聚合
func TestEvaluate_带轨迹聚合(t *testing.T) {
	suite := newTestSuite(t, nil, false, 512)
	fp := testFingerprint()
	cases := []models.EvaluationCase{
		eventCase("c1", "2026-12-20T10:00:00+00:00", true),
		eventCase("c2", "2026-12-21T10:00:00+00:00", false),
	}
	quality, err := suite.Evaluate(context.Background(), fp, cases, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, 2, quality.SampleCount)
	assert.Equal(t, models.QualityConfidenceNormal, quality.Confidence)
	byID := map[string]models.MetricResult{}
	for _, metric := range quality.Metrics {
		byID[metric.MetricID] = metric
	}
	success := byID["success_rate"]
	assert.Equal(t, models.MetricStatusFail, success.Status)
	require.NotNil(t, success.Score)
	assert.Equal(t, 0.5, *success.Score)
	assert.Equal(t, "Metric results were aggregated across the supplied window.", success.Reason)
	assert.Equal(t, 2, success.Details["window_result_count"])
	assert.Equal(t, 1, success.Details["pass_count"])
	assert.Equal(t, 1, success.Details["fail_count"])
	caseRefs, ok := success.Details["case_references"].([]string)
	require.True(t, ok)
	require.Len(t, caseRefs, 2)
	wantRefs := []string{RedactedEvidenceReference("case", "c1"), RedactedEvidenceReference("case", "c2")}
	sort.Strings(wantRefs)
	assert.Equal(t, wantRefs, caseRefs)

	// 单独看一条 case 的 details 带 case_reference（以 EvaluateCase 验证）
	results, err := suite.EvaluateCase(context.Background(), fp, cases[0], []string{"success_rate"})
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, models.MetricStatusPass, results[0].Status)
}

// TestEvaluate_metric子集与未知 验证 metric_ids 过滤与错误
func TestEvaluate_metric子集与未知(t *testing.T) {
	suite := newTestSuite(t, nil, false, 512)
	fp := testFingerprint()
	quality, err := suite.Evaluate(context.Background(), fp, nil, nil, []string{"structure_conformance", "structure_conformance"})
	require.NoError(t, err)
	// Python 按 metric_ids 顺序逐个运行（重复保留），聚合按首见序
	require.NotEmpty(t, quality.Metrics)
	assert.Equal(t, "structure_conformance", quality.Metrics[0].MetricID)

	_, err = suite.Evaluate(context.Background(), fp, nil, nil, []string{"nope", "bad"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown evaluation metrics: nope, bad")
}

// TestEvaluateStatic_EvaluateCase 验证作用域过滤与身份校验
func TestEvaluateStatic_EvaluateCase(t *testing.T) {
	suite := newTestSuite(t, nil, false, 512)
	fp := testFingerprint()
	staticResults, err := suite.EvaluateStatic(context.Background(), fp, nil)
	require.NoError(t, err)
	require.Len(t, staticResults, 3)
	for _, result := range staticResults {
		assert.Contains(t, []string{"structure_conformance", "description_quality", "classification_consistency"}, result.MetricID)
	}

	c1 := eventCase("c1", "", true)
	c1.EventTime = nil
	traceResults, err := suite.EvaluateCase(context.Background(), fp, c1, nil)
	require.NoError(t, err)
	require.Len(t, traceResults, 6)
	for _, result := range traceResults {
		assert.NotEqual(t, models.MetricStatusError, result.Status)
	}

	// 身份不匹配
	other := c1
	other.CapabilityID = "skill_other"
	_, err = suite.EvaluateCase(context.Background(), fp, other, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "evaluation case identity does not match fingerprint")

	// 消息引用匹配（间接）
	indirect := models.EvaluationCase{
		CaseID: "c_indirect", CapabilityID: "skill_child", CapabilityType: "skill",
		Message: []map[string]any{
			{"role": "user", "content": "订机票"},
			{"role": "assistant", "tool_calls": []any{map[string]any{
				"id": "tc1", "type": "function",
				"function": map[string]any{"name": "flight_booking", "arguments": "{}"},
			}}},
			{"role": "tool", "tool_call_id": "tc1", "content": "结果"},
		},
	}
	_, err = suite.EvaluateCase(context.Background(), fp, indirect, []string{"success_rate"})
	require.NoError(t, err)
}

// TestEvaluate_入参非法 验证指纹/用例校验错误
func TestEvaluate_入参非法(t *testing.T) {
	suite := newTestSuite(t, nil, false, 512)
	bad := &models.CapabilityFingerprint{CapabilityDescriptor: &models.CapabilityDescriptor{}}
	_, err := suite.Evaluate(context.Background(), bad, nil, nil, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "capability fingerprint is invalid")

	_, err = suite.Evaluate(context.Background(), testFingerprint(), []models.EvaluationCase{{
		CaseID: "c1", CapabilityID: "", CapabilityType: "skill",
	}}, nil, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "evaluation cases are invalid")

	// nil 指纹
	_, err = suite.Evaluate(context.Background(), nil, nil, nil, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "capability fingerprint is invalid")
}

// ──────────────────────────── 窗口 ────────────────────────────

// TestEvaluate_窗口过滤 验证半开区间/无 event_time 跳过/窗口载荷
func TestEvaluate_窗口过滤(t *testing.T) {
	suite := newTestSuite(t, nil, false, 512)
	fp := testFingerprint()
	cases := []models.EvaluationCase{
		eventCase("in_start", "2026-12-20T00:00:00+00:00", true),
		eventCase("in_middle", "2026-12-25T12:00:00+00:00", true),
		eventCase("at_end", "2026-12-26T00:00:00+00:00", true),
		eventCase("before", "2026-12-19T23:59:59+00:00", true),
	}
	noTime := eventCase("no_time", "", true)
	noTime.EventTime = nil
	cases = append(cases, noTime)

	start := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	label := "测试周"
	window := &EvaluationWindow{Start: &start, End: &end, Label: &label}
	quality, err := suite.Evaluate(context.Background(), fp, cases, window, []string{"success_rate"})
	require.NoError(t, err)
	assert.Equal(t, 2, quality.SampleCount)
	require.Len(t, quality.Metrics, 1)
	assert.Equal(t, models.MetricStatusPass, quality.Metrics[0].Status)
	windowDetails, ok := quality.Details["window"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "测试周", windowDetails["label"])
	assert.Contains(t, windowDetails["start"], "2026-12-20T00:00:00")
	assert.Contains(t, windowDetails["end"], "2026-12-26T00:00:00")

	// 仅 end（< end 才保留）
	onlyEnd := &EvaluationWindow{End: &end}
	quality2, err := suite.Evaluate(context.Background(), fp, cases, onlyEnd, []string{"success_rate"})
	require.NoError(t, err)
	assert.Equal(t, 3, quality2.SampleCount)
}

// TestEvaluate_窗口时区与边界错误 验证时区感知一致性与 end<start
func TestEvaluate_窗口时区与边界错误(t *testing.T) {
	suite := newTestSuite(t, nil, false, 512)
	fp := testFingerprint()
	// 窗口内部 awareness 不一致（字符串映射形态）
	_, err := suite.coerceWindowMap(map[string]any{
		"start": "2026-12-20T00:00:00+00:00",
		"end":   "2026-12-26T00:00:00",
	})
	require.NoError(t, err)
	_, err = suite.Evaluate(context.Background(), fp, nil, &EvaluationWindow{
		Start:      timePtr(time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)),
		End:        timePtr(time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)),
		startAware: boolPtr(true), endAware: boolPtr(true),
	}, []string{"success_rate"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "window end precedes start")

	// coerce 出的 naive/aware 混合 → validateWindow 报 awareness 不匹配
	mixed, err := suite.coerceWindowMap(map[string]any{
		"start": "2026-12-20T00:00:00+00:00",
		"end":   "2026-12-26T00:00:00",
	})
	require.NoError(t, err)
	assert.Error(t, validateWindow(mixed))

	// 窗口带偏移、case 事件时间为 naive → 比较时报 awareness 不一致
	awareWindow := &EvaluationWindow{Start: timePtr(time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)),
		startAware: boolPtr(true)}
	naiveCase := eventCase("naive", "2026-12-21T00:00:00", true)
	_, err = suite.Evaluate(context.Background(), fp, []models.EvaluationCase{naiveCase}, awareWindow, []string{"success_rate"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "window and event_time timezone awareness must match")
}

// TestCoerceWindowMap_映射形态 验证 map 窗口归一与非字符串 label/非法边界
func TestCoerceWindowMap_映射形态(t *testing.T) {
	suite := newTestSuite(t, nil, false, 512)
	window, err := suite.coerceWindowMap(map[string]any{
		"start": "2026-12-20T00:00:00+00:00",
		"label": "L",
	})
	require.NoError(t, err)
	require.NotNil(t, window.Start)
	require.NotNil(t, window.Label)
	assert.Equal(t, "L", *window.Label)
	assert.Nil(t, window.End)

	// 非法 label
	_, err = suite.coerceWindowMap(map[string]any{"label": 42})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "window label must be text")
	// 非法边界
	_, err = suite.coerceWindowMap(map[string]any{"start": 42})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid evaluation window")
}

// TestCoerceWindow_typed输入 验证 nil/值/指针窗口归一
func TestCoerceWindow_typed输入(t *testing.T) {
	suite := newTestSuite(t, nil, false, 512)
	assert.Nil(t, mustCoerceWindow(t, suite, nil))
	valueWindow := EvaluationWindow{Label: ptrString("x")}
	coercedValue := mustCoerceWindow(t, suite, &valueWindow)
	require.NotNil(t, coercedValue)
	assert.Equal(t, "x", *coercedValue.Label)
	pointer := &EvaluationWindow{Label: ptrString("y")}
	coercedPointer := mustCoerceWindow(t, suite, pointer)
	require.NotNil(t, coercedPointer)
	assert.Equal(t, "y", *coercedPointer.Label)
}

// mustCoerceWindow 测试辅助：转换并断言无错
func mustCoerceWindow(t *testing.T, suite *EvaluationSuite, window *EvaluationWindow) *EvaluationWindow {
	t.Helper()
	coerced, err := suite.coerceWindow(window)
	require.NoError(t, err)
	return coerced
}

// timePtr 时间指针
func timePtr(value time.Time) *time.Time { return &value }

// ──────────────────────────── fail-soft _run ────────────────────────────

// TestRun_失败降级 验证 panic/错误返回/身份不符/空返回
func TestRun_失败降级(t *testing.T) {
	suite := newTestSuite(t, nil, false, 512)
	fp := testFingerprint()
	ev := &EvaluationContext{Fingerprint: fp, EvidenceTextLimit: 512}

	// panic
	panicEval := &scriptEvaluator{BaseEvaluator: scriptBase("boom", EvaluationScopeStatic), panicOnRun: true}
	result := suite.run(context.Background(), panicEval, ev)
	assert.Equal(t, models.MetricStatusError, result.Status)
	assert.Equal(t, "Evaluator failed (RuntimeError).", result.Reason)
	require.Len(t, result.Failures, 1)
	assert.Equal(t, "evaluator_failed", result.Failures[0].Code)
	assert.Equal(t, "RuntimeError", result.Failures[0].Details["error_type"])
	assert.Equal(t, "evaluator:boom", result.Evidence[0].Reference)
	require.Len(t, result.Suggestions, 1)
	assert.Equal(t, "inspect_evaluator", result.Suggestions[0].Code)

	// 空返回 → TypeError
	nilEval := &scriptEvaluator{BaseEvaluator: scriptBase("nilreturn", EvaluationScopeStatic),
		evaluateFn: func(ctx context.Context, ev *EvaluationContext) *models.MetricResult { return nil }}
	result2 := suite.run(context.Background(), nilEval, ev)
	assert.Equal(t, models.MetricStatusError, result2.Status)
	assert.Equal(t, "Evaluator failed (TypeError).", result2.Reason)

	// metric_id 不符 → ValueError
	wrongID := &scriptEvaluator{BaseEvaluator: scriptBase("registered", EvaluationScopeStatic),
		evaluateFn: func(ctx context.Context, ev *EvaluationContext) *models.MetricResult {
			score := 1.0
			return &models.MetricResult{MetricID: "other", CapabilityID: "skill_flight", CapabilityType: "skill",
				Score: &score, Status: models.MetricStatusPass, Reason: "ok"}
		}}
	result3 := suite.run(context.Background(), wrongID, ev)
	assert.Equal(t, models.MetricStatusError, result3.Status)
	assert.Equal(t, "Evaluator failed (ValueError).", result3.Reason)

	// 身份不符 → ValueError
	wrongIdentity := &scriptEvaluator{BaseEvaluator: scriptBase("identity", EvaluationScopeStatic),
		evaluateFn: func(ctx context.Context, ev *EvaluationContext) *models.MetricResult {
			return &models.MetricResult{MetricID: "identity", CapabilityID: "other", CapabilityType: "skill",
				Status: models.MetricStatusPass, Reason: "ok"}
		}}
	result4 := suite.run(context.Background(), wrongIdentity, ev)
	assert.Equal(t, models.MetricStatusError, result4.Status)
	assert.Equal(t, "Evaluator failed (ValueError).", result4.Reason)
}

// TestRun_结果脱敏 验证证据/建议/文本截断
func TestRun_结果脱敏(t *testing.T) {
	suite := newTestSuite(t, nil, false, 8)
	fp := testFingerprint()
	ev := &EvaluationContext{Fingerprint: fp, EvidenceTextLimit: 8}
	evaluator := &scriptEvaluator{BaseEvaluator: scriptBase("longtext", EvaluationScopeStatic),
		evaluateFn: func(ctx context.Context, ev *EvaluationContext) *models.MetricResult {
			score := 1.0
			return &models.MetricResult{
				MetricID: "longtext", CapabilityID: "skill_flight", CapabilityType: "skill",
				Score: &score, Status: models.MetricStatusPass, Reason: "api_key=secret_verylong",
				Details:  map[string]any{"api_key": "raw"},
				Evidence: []models.EvidenceRef{{EvidenceType: "t", Reference: "1234567890", Description: "d"}},
			}
		}}
	result := suite.run(context.Background(), evaluator, ev)
	assert.Equal(t, models.MetricStatusPass, result.Status)
	assert.NotContains(t, result.Reason, "secret_verylong")
	assert.Equal(t, "<redacted>", result.Details["api_key"])
	assert.Equal(t, "12345678...", result.Evidence[0].Reference)
}

// ──────────────────────────── Aggregate ────────────────────────────

// metricResult 构造指定状态的指标结果
func metricResult(metricID, capabilityID, capabilityType string, status models.MetricStatus, score *float64,
	details map[string]any) models.MetricResult {
	return models.MetricResult{
		MetricID: metricID, CapabilityID: capabilityID, CapabilityType: capabilityType,
		Score: score, Status: status, Reason: "r", Details: details,
	}
}

// TestAggregate_单结果保详情 验证单样本分支 details 合并
func TestAggregate_单结果保详情(t *testing.T) {
	suite := newTestSuite(t, nil, false, 512)
	result := metricResult("m", "skill_flight", "skill", models.MetricStatusPass, ptrFloat(1.0),
		map[string]any{"evaluation_method": "llm", "case_reference": "case:sha256:x"})
	quality, err := suite.Aggregate([]models.MetricResult{result}, nil, nil, nil, nil)
	require.NoError(t, err)
	require.Len(t, quality.Metrics, 1)
	metric := quality.Metrics[0]
	assert.Equal(t, "llm", metric.Details["evaluation_method"])
	assert.Equal(t, "case:sha256:x", metric.Details["case_reference"])
	assert.Equal(t, 1, metric.Details["window_result_count"])
	assert.Equal(t, 1, metric.Details["pass_count"])
	assert.Equal(t, 1, quality.SampleCount)
	assert.Equal(t, models.QualityConfidenceLow, quality.Confidence)
}

// TestAggregate_多样本状态分支 验证 scored/error/observed/not_applicable 聚合
func TestAggregate_多样本状态分支(t *testing.T) {
	suite := newTestSuite(t, nil, false, 512)
	// 有分且全 pass
	quality, err := suite.Aggregate([]models.MetricResult{
		metricResult("m", "skill_flight", "skill", models.MetricStatusPass, ptrFloat(1.0), map[string]any{"case_reference": "case:b"}),
		metricResult("m", "skill_flight", "skill", models.MetricStatusPass, ptrFloat(1.0), map[string]any{"case_reference": "case:a"}),
	}, nil, nil, nil, nil)
	require.NoError(t, err)
	metric := quality.Metrics[0]
	assert.Equal(t, models.MetricStatusPass, metric.Status)
	require.NotNil(t, metric.Score)
	assert.Equal(t, 1.0, *metric.Score)
	assert.Equal(t, "Metric results were aggregated across the supplied window.", metric.Reason)
	refs, ok := metric.Details["case_references"].([]string)
	require.True(t, ok)
	assert.Equal(t, []string{"case:a", "case:b"}, refs)

	// 有分混合 + error 计数 → FAIL 且 reason 排除说明
	quality2, err := suite.Aggregate([]models.MetricResult{
		metricResult("m", "skill_flight", "skill", models.MetricStatusPass, ptrFloat(1.0), nil),
		metricResult("m", "skill_flight", "skill", models.MetricStatusFail, ptrFloat(0.0), nil),
		metricResult("m", "skill_flight", "skill", models.MetricStatusError, nil, nil),
	}, nil, nil, nil, nil)
	require.NoError(t, err)
	metric2 := quality2.Metrics[0]
	assert.Equal(t, models.MetricStatusFail, metric2.Status)
	require.NotNil(t, metric2.Score)
	assert.Equal(t, 0.5, *metric2.Score)
	assert.Equal(t, "Available scored metric results were aggregated; failed evaluations without scores were excluded.", metric2.Reason)
	assert.Equal(t, 1, metric2.Details["error_count"])

	// 纯 error
	quality3, err := suite.Aggregate([]models.MetricResult{
		metricResult("m", "skill_flight", "skill", models.MetricStatusError, nil, nil),
		metricResult("m", "skill_flight", "skill", models.MetricStatusError, nil, nil),
	}, nil, nil, nil, nil)
	require.NoError(t, err)
	metric3 := quality3.Metrics[0]
	assert.Equal(t, models.MetricStatusError, metric3.Status)
	assert.Nil(t, metric3.Score)
	assert.Equal(t, "At least one metric evaluation failed in the aggregation window.", metric3.Reason)

	// 含 observed（无 error）
	quality4, err := suite.Aggregate([]models.MetricResult{
		metricResult("m", "skill_flight", "skill", models.MetricStatusObserved, nil, nil),
		metricResult("m", "skill_flight", "skill", models.MetricStatusNotApplicable, nil, map[string]any{"not_applicable_code": "x"}),
	}, nil, nil, nil, nil)
	require.NoError(t, err)
	metric4 := quality4.Metrics[0]
	assert.Equal(t, models.MetricStatusObserved, metric4.Status)
	assert.Nil(t, metric4.Score)
	assert.Equal(t, "Raw observations were aggregated without a target or admission threshold.", metric4.Reason)
	codes, ok := metric4.Details["not_applicable_codes"].([]string)
	require.True(t, ok)
	assert.Equal(t, []string{"x"}, codes)

	// 纯 not_applicable
	quality5, err := suite.Aggregate([]models.MetricResult{
		metricResult("m", "skill_flight", "skill", models.MetricStatusNotApplicable, nil, nil),
		metricResult("m", "skill_flight", "skill", models.MetricStatusNotApplicable, nil, nil),
	}, nil, nil, nil, nil)
	require.NoError(t, err)
	metric5 := quality5.Metrics[0]
	assert.Equal(t, models.MetricStatusNotApplicable, metric5.Status)
	assert.Equal(t, "No applicable metric result was available in the aggregation window.", metric5.Reason)
}

// TestAggregate_延迟分位聚合 验证 latency 特殊统计与 samples_ms 移除
func TestAggregate_延迟分位聚合(t *testing.T) {
	suite := newTestSuite(t, nil, false, 512)
	quality, err := suite.Aggregate([]models.MetricResult{
		metricResult("latency", "skill_flight", "skill", models.MetricStatusObserved, nil,
			map[string]any{"ttft_ms": 100.0, "e2e_ms": 500.0}),
		metricResult("latency", "skill_flight", "skill", models.MetricStatusObserved, nil,
			map[string]any{"ttft_ms": 300.0, "e2e_ms": 900.0}),
		metricResult("latency", "skill_flight", "skill", models.MetricStatusObserved, nil,
			map[string]any{"ttft_ms": true}),
	}, nil, nil, nil, nil)
	require.NoError(t, err)
	metric := quality.Metrics[0]
	assert.Equal(t, models.MetricStatusObserved, metric.Status)
	ttft, ok := metric.Details["ttft"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, 200.0, ttft["avg_ms"])
	assert.Equal(t, 200.0, ttft["p50_ms"])
	assert.Equal(t, 290.0, ttft["p95_ms"])
	assert.Equal(t, 300.0, ttft["max_ms"])
	assert.Equal(t, 2, ttft["count"])
	_, hasSamples := ttft["samples_ms"]
	assert.False(t, hasSamples)
	e2e, ok := metric.Details["e2e"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, 700.0, e2e["avg_ms"])
}

// TestAggregate_去重与身份 验证证据去重/身份唯一性/sample_count 校验
func TestAggregate_去重与身份(t *testing.T) {
	suite := newTestSuite(t, nil, false, 512)
	evidence := models.EvidenceRef{EvidenceType: "t", Reference: "r", Description: "d"}
	failure := models.FailureReason{Code: "f", Message: "m", Severity: models.FailureSeverityWarning}
	suggestion := models.ImprovementSuggestion{Code: "s", Message: "m", Priority: models.SuggestionPriorityHigh}
	r1 := metricResult("m", "skill_flight", "skill", models.MetricStatusPass, ptrFloat(1.0), nil)
	r1.Evidence = []models.EvidenceRef{evidence}
	r1.Failures = []models.FailureReason{failure}
	r1.Suggestions = []models.ImprovementSuggestion{suggestion}
	r2 := r1
	quality, err := suite.Aggregate([]models.MetricResult{r1, r2}, nil, nil, nil, nil)
	require.NoError(t, err)
	metric := quality.Metrics[0]
	assert.Len(t, metric.Evidence, 1)
	assert.Len(t, metric.Failures, 1)
	assert.Len(t, metric.Suggestions, 1)

	// 多能力身份 → schema 错误
	_, err = suite.Aggregate([]models.MetricResult{
		metricResult("m", "skill_flight", "skill", models.MetricStatusPass, ptrFloat(1.0), nil),
		metricResult("m", "skill_other", "skill", models.MetricStatusPass, ptrFloat(1.0), nil),
	}, nil, nil, nil, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "metric results must share exactly one capability identity")

	// 身份为空 → 错误
	_, err = suite.Aggregate(nil, nil, nil, nil, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "metric results must share exactly one capability identity")

	// 显式能力身份可支持空结果集
	quality2, err := suite.Aggregate(nil, nil, ptrInt(0), ptrString("skill_flight"), ptrString("skill"))
	require.NoError(t, err)
	assert.Empty(t, quality2.Metrics)
	assert.Equal(t, 0, quality2.SampleCount)
	assert.Equal(t, models.QualityConfidenceNone, quality2.Confidence)

	// 负样本数 → 错误
	_, err = suite.Aggregate(nil, nil, ptrInt(-1), ptrString("skill_flight"), ptrString("skill"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "sample_count must be non-negative")
}

// TestAggregate_非法结果 验证指标结果校验失败
func TestAggregate_非法结果(t *testing.T) {
	suite := newTestSuite(t, nil, false, 512)
	// 非终止状态带 score → validate 报错
	bad := metricResult("m", "skill_flight", "skill", models.MetricStatusNotApplicable, ptrFloat(1.0), nil)
	_, err := suite.Aggregate([]models.MetricResult{bad}, nil, nil, nil, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "metric results are invalid")
}

// TestEvaluate_Details数字类型保真 验证直校验保留 int（不经 JSON 往返转 float64）
func TestEvaluate_Details数字类型保真(t *testing.T) {
	suite := newTestSuite(t, nil, false, 512)
	quality, err := suite.Evaluate(context.Background(), testFingerprint(), nil, nil, nil)
	require.NoError(t, err)
	byID := map[string]models.MetricResult{}
	for _, metric := range quality.Metrics {
		byID[metric.MetricID] = metric
	}
	structure := byID["structure_conformance"]
	assert.Equal(t, 7, structure.Details["checked_fields"])
	assert.IsType(t, 0, structure.Details["checked_fields"])
	assert.Equal(t, 1, structure.Details["window_result_count"])
}

// TestValidateMetricResult_直校验 验证非终止状态带分被拒且保留数字类型
func TestValidateMetricResult_直校验(t *testing.T) {
	score := 1.0
	valid := models.MetricResult{
		MetricID: "m", CapabilityID: "c", CapabilityType: "skill", Score: &score,
		Status: models.MetricStatusPass, Reason: "ok", Details: map[string]any{"count": 3},
	}
	validated, err := validateMetricResult(valid)
	require.NoError(t, err)
	assert.Equal(t, 3, validated.Details["count"])
	assert.IsType(t, 0, validated.Details["count"])

	invalid := valid
	invalid.Status = models.MetricStatusNotApplicable
	_, err = validateMetricResult(invalid)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must not include a score")
}

// TestQualityConfidence_阶梯 验证 confidence 4 档
func TestQualityConfidence_阶梯(t *testing.T) {
	assert.Equal(t, models.QualityConfidenceNone, qualityConfidence(0))
	assert.Equal(t, models.QualityConfidenceLow, qualityConfidence(1))
	assert.Equal(t, models.QualityConfidenceNormal, qualityConfidence(2))
	assert.Equal(t, models.QualityConfidenceNormal, qualityConfidence(9))
	assert.Equal(t, models.QualityConfidenceHigh, qualityConfidence(10))
}

// TestExtensionCacheSignature_异常与空白 验证接口签名异常吞掉与空白归一
func TestExtensionCacheSignature_异常与空白(t *testing.T) {
	panicking := &scriptEvaluator{BaseEvaluator: scriptBase("p", EvaluationScopeStatic)}
	assert.Nil(t, extensionCacheSignature(panicking))
	blank := "   "
	assert.Nil(t, extensionCacheSignature(&scriptEvaluator{BaseEvaluator: scriptBase("q", EvaluationScopeStatic), signature: &blank}))
	good := " sig "
	sig := extensionCacheSignature(&scriptEvaluator{BaseEvaluator: scriptBase("r", EvaluationScopeStatic), signature: &good})
	require.NotNil(t, sig)
	assert.Equal(t, "sig", *sig)
}
