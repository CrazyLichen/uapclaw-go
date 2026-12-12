package models

import (
	"encoding/json"
	"testing"
)

// TestMetricStatus_成员全集 对齐四枚举成员完整映射
func TestMetricStatus_成员全集(t *testing.T) {
	if !MetricStatusPass.IsValid() || !MetricStatusFail.IsValid() || !MetricStatusNotApplicable.IsValid() ||
		!MetricStatusError.IsValid() || !MetricStatusObserved.IsValid() {
		t.Fatal("五个成员均应合法")
	}
	if MetricStatus("unknown").IsValid() {
		t.Fatal("未知值应非法")
	}
	if !QualityConfidenceNone.IsValid() || !QualityConfidenceHigh.IsValid() || QualityConfidence("x").IsValid() {
		t.Fatal("QualityConfidence 成员集异常")
	}
	if !FailureSeverityInfo.IsValid() || !FailureSeverityWarning.IsValid() || !FailureSeverityError.IsValid() {
		t.Fatal("FailureSeverity 成员集异常")
	}
	if !SuggestionPriorityLow.IsValid() || !SuggestionPriorityMedium.IsValid() || !SuggestionPriorityHigh.IsValid() {
		t.Fatal("SuggestionPriority 成员集异常")
	}
}

// TestEvidenceRef_别名解析 对齐 AliasChoices（evidence_type|type|kind / reference|ref|uri）
func TestEvidenceRef_别名解析(t *testing.T) {
	// 首名直用
	e := &EvidenceRef{}
	if err := json.Unmarshal([]byte(`{"evidence_type":"trace","reference":"ref-1"}`), e); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if e.EvidenceType != "trace" || e.Reference != "ref-1" {
		t.Fatalf("首名解析=%+v", e)
	}
	// 别名 type/kind
	e2 := &EvidenceRef{}
	if err := json.Unmarshal([]byte(`{"type":"kind-t","kind":"ignored","ref":"r2"}`), e2); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if e2.EvidenceType != "kind-t" || e2.Reference != "r2" {
		t.Fatalf("别名解析=%+v", e2)
	}
	// uri 别名
	e3 := &EvidenceRef{}
	if err := json.Unmarshal([]byte(`{"kind":"k","uri":"u3"}`), e3); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if e3.Reference != "u3" {
		t.Fatalf("uri 别名=%+v", e3)
	}
	// 空值拒绝
	if _, err := NewEvidenceRef("", "r", "", nil); err == nil {
		t.Fatal("空 evidence_type 应报错")
	}
}

// TestFailureReason_默认与脱敏 severity 默认 error；details/metadata 脱敏
func TestFailureReason_默认与脱敏(t *testing.T) {
	f, err := NewFailureReason("C1", "boom", "", nil, map[string]any{"password": "p"})
	if err != nil {
		t.Fatalf("构造: %v", err)
	}
	if f.Severity != FailureSeverityError {
		t.Fatalf("默认 severity=%q", f.Severity)
	}
	if f.Details["password"] != "<redacted>" {
		t.Fatalf("details 脱敏=%v", f.Details)
	}
	if _, err := NewFailureReason("C1", "boom", "critical", nil, nil); err == nil {
		t.Fatal("非法 severity 应报错")
	}
}

// TestImprovementSuggestion_默认与校验 priority 默认 medium；related_failures NonEmpty
func TestImprovementSuggestion_默认与校验(t *testing.T) {
	s, err := NewImprovementSuggestion("S1", "fix", "", []string{"C1", ""}, nil)
	if err == nil {
		t.Fatal("空 related failure 应报错")
	}
	s2, err := NewImprovementSuggestion("S1", "fix", "", []string{"C1"}, nil)
	if err != nil {
		t.Fatalf("构造: %v", err)
	}
	if s2.Priority != SuggestionPriorityMedium {
		t.Fatalf("默认 priority=%q", s2.Priority)
	}
	_ = s
}

// TestCapabilityCall_时序校验 对齐 _validate_timing：时区感知一致 + ended 不早于 started
func TestCapabilityCall_时序校验(t *testing.T) {
	awareStart := "2026-01-01T00:00:00Z"
	naiveEnd := "2026-01-01T01:00:00"
	awareEnd := "2026-01-01T01:00:00Z"
	neg := -1.0
	// naive/aware 混用拒绝
	if _, err := NewCapabilityCall("", "c1", "tool", nil, nil, nil, nil, &awareStart, &naiveEnd, nil, nil, nil); err == nil {
		t.Fatal("时区感知不一致应报错")
	}
	// ended 早于 started 拒绝
	earlyEnd := "2025-01-01T00:00:00Z"
	if _, err := NewCapabilityCall("", "c1", "tool", nil, nil, nil, nil, &awareStart, &earlyEnd, nil, nil, nil); err == nil {
		t.Fatal("ended 早于 started 应报错")
	}
	// 合法 + call_id 默认 uuid4 hex + latency 负数拒绝
	if _, latErr := NewCapabilityCall("", "c1", "tool", nil, nil, nil, nil, &awareStart, &awareEnd, &neg, nil, nil); latErr == nil {
		t.Fatal("latency 负数应报错")
	}
	pos := 1.5
	c2, err := NewCapabilityCall("", "c1", "tool", nil, nil, nil, nil, &awareStart, &awareEnd, &pos, nil, nil)
	if err != nil {
		t.Fatalf("合法构造: %v", err)
	}
	if len(c2.CallID) != 32 {
		t.Fatalf("call_id 默认应为 32 位 hex=%q", c2.CallID)
	}
	// error 文本脱敏
	errMsg := "failed with password=abc"
	c3, err := NewCapabilityCall("", "c1", "tool", nil, nil, nil, &errMsg, nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("构造: %v", err)
	}
	if c3.Error == nil || *c3.Error != "failed with password=<redacted>" {
		t.Fatalf("error 脱敏=%v", c3.Error)
	}
}

// TestLatency_负数拒绝
func TestLatency_负数拒绝(t *testing.T) {
	neg := -0.1
	if _, err := NewLatency(&neg, nil); err == nil {
		t.Fatal("ttft 负数应报错")
	}
	if _, err := NewLatency(nil, &neg); err == nil {
		t.Fatal("e2e 负数应报错")
	}
	if _, err := NewLatency(nil, nil); err != nil {
		t.Fatalf("nil 合法: %v", err)
	}
}

// TestEvaluationCase_legacy字段拒绝 对齐 _reject_legacy_trace_fields
func TestEvaluationCase_legacy字段拒绝(t *testing.T) {
	for _, legacy := range []string{"actual_output", "calls", "metadata"} {
		payload := `{"capability_id":"c1","capability_type":"tool","` + legacy + `":1}`
		c := &EvaluationCase{}
		if err := json.Unmarshal([]byte(payload), c); err == nil {
			t.Fatalf("legacy 字段 %s 应拒绝", legacy)
		}
	}
	c := &EvaluationCase{}
	if err := json.Unmarshal([]byte(`{"capability_id":"c1","capability_type":"tool"}`), c); err != nil {
		t.Fatalf("无 legacy 字段应通过: %v", err)
	}
	if len(c.CaseID) != 32 {
		t.Fatalf("case_id 默认 uuid4 hex=%q", c.CaseID)
	}
}

// TestEvaluationCase_message校验 对齐 _validate_openai_message 关键分支
func TestEvaluationCase_message校验(t *testing.T) {
	// 非法角色
	bad := []map[string]any{{"role": "robot", "content": "x"}}
	if _, err := NewEvaluationCase("", "c1", "tool", "", nil, nil, bad, nil, nil, nil, nil); err == nil {
		t.Fatal("非法角色应报错")
	}
	// user 空 content 拒绝
	bad2 := []map[string]any{{"role": "user", "content": nil}}
	if _, err := NewEvaluationCase("", "c1", "tool", "", nil, nil, bad2, nil, nil, nil, nil); err == nil {
		t.Fatal("user 空 content 应报错")
	}
	// assistant 无 content 无 tool_calls 拒绝
	bad3 := []map[string]any{{"role": "assistant"}}
	if _, err := NewEvaluationCase("", "c1", "tool", "", nil, nil, bad3, nil, nil, nil, nil); err == nil {
		t.Fatal("assistant 缺 content/tool_calls 应报错")
	}
	// tool_call 结构校验：type 非 function
	bad4 := []map[string]any{
		{"role": "assistant", "content": nil, "tool_calls": []any{
			map[string]any{"id": "1", "type": "other", "function": map[string]any{"name": "n", "arguments": "{}"}}}},
	}
	if _, err := NewEvaluationCase("", "c1", "tool", "", nil, nil, bad4, nil, nil, nil, nil); err == nil {
		t.Fatal("type 非 function 应报错")
	}
	// tool 应答引用未声明的 tool_call_id
	bad5 := []map[string]any{{"role": "tool", "content": "r", "tool_call_id": "ghost"}}
	if _, err := NewEvaluationCase("", "c1", "tool", "", nil, nil, bad5, nil, nil, nil, nil); err == nil {
		t.Fatal("引用前序 tool_call 应报错")
	}
	// 重复 tool_call id
	bad6 := []map[string]any{
		{"role": "assistant", "content": nil, "tool_calls": []any{
			map[string]any{"id": "1", "type": "function", "function": map[string]any{"name": "n", "arguments": "{}"}},
			map[string]any{"id": "1", "type": "function", "function": map[string]any{"name": "n", "arguments": "{}"}}}},
	}
	if _, err := NewEvaluationCase("", "c1", "tool", "", nil, nil, bad6, nil, nil, nil, nil); err == nil {
		t.Fatal("重复 tool_call id 应报错")
	}
	// 合法链：assistant tool_call → tool 应答；重复应答拒绝
	ok := []map[string]any{
		{"role": "assistant", "content": nil, "tool_calls": []any{
			map[string]any{"id": "1", "type": "function", "function": map[string]any{"name": "n", "arguments": "{}"}}}},
		{"role": "tool", "content": "r", "tool_call_id": "1"},
		{"role": "tool", "content": "r2", "tool_call_id": "1"},
	}
	if _, err := NewEvaluationCase("", "c1", "tool", "", nil, nil, ok, nil, nil, nil, nil); err == nil {
		t.Fatal("重复 tool 应答应报错")
	}
	okShort := ok[:2]
	if _, err := NewEvaluationCase("", "c1", "tool", "", nil, nil, okShort, nil, nil, nil, nil); err != nil {
		t.Fatalf("合法链不应报错: %v", err)
	}
}

// TestMetricResult_别名与scoreless状态 对齐 metric 别名 + scoreless 三状态校验
func TestMetricResult_别名与scoreless状态(t *testing.T) {
	r := &MetricResult{}
	if err := json.Unmarshal([]byte(`{"metric":"m1","capability_id":"c1","capability_type":"tool","score":0.5,"status":"pass"}`), r); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if r.MetricID != "m1" || r.Score == nil || *r.Score != 0.5 {
		t.Fatalf("解析=%+v", r)
	}
	// scoreless 状态携带 score 拒绝
	score := 0.9
	if _, err := NewMetricResult("m1", "c1", "tool", &score, MetricStatusNotApplicable, "", nil, nil, nil, nil, ""); err == nil {
		t.Fatal("not_applicable 携带 score 应报错")
	}
	if _, err := NewMetricResult("m1", "c1", "tool", &score, MetricStatusError, "", nil, nil, nil, nil, ""); err == nil {
		t.Fatal("error 携带 score 应报错")
	}
	// score 越界
	over := 1.5
	if _, err := NewMetricResult("m1", "c1", "tool", &over, MetricStatusPass, "", nil, nil, nil, nil, ""); err == nil {
		t.Fatal("score>1 应报错")
	}
	// 默认 evaluated_at（now UTC）与 status 默认
	r2, err := NewMetricResult("m1", "c1", "tool", nil, "", "", nil, nil, nil, nil, "")
	if err != nil {
		t.Fatalf("构造: %v", err)
	}
	if r2.Status != MetricStatusNotApplicable {
		t.Fatalf("默认 status=%q", r2.Status)
	}
	if r2.EvaluatedAt == "" {
		t.Fatal("evaluated_at 应有默认值")
	}
	if r2.Metric() != "m1" {
		t.Fatal("metric() 兼容访问器")
	}
	// reason 公共文本脱敏
	r3, err := NewMetricResult("m1", "c1", "tool", nil, MetricStatusPass, "password = abc", nil, nil, nil, nil, "")
	if err != nil {
		t.Fatalf("构造: %v", err)
	}
	if r3.Reason != "password=<redacted>" {
		t.Fatalf("reason 脱敏=%q", r3.Reason)
	}
}

// TestQualityResult_metric身份一致性 对齐 _validate_metric_identity
func TestQualityResult_metric身份一致性(t *testing.T) {
	metric, err := NewMetricResult("m1", "c1", "tool", nil, MetricStatusPass, "", nil, nil, nil, nil, "")
	if err != nil {
		t.Fatalf("metric 构造: %v", err)
	}
	if _, err := NewQualityResult("other", "tool", nil, []MetricResult{*metric}, "", 0, "", nil); err == nil {
		t.Fatal("metric 身份不一致应报错")
	}
	q, err := NewQualityResult("c1", "tool", nil, []MetricResult{*metric}, "", 0, "", nil)
	if err != nil {
		t.Fatalf("构造: %v", err)
	}
	if q.Confidence != QualityConfidenceNone {
		t.Fatalf("默认 confidence=%q", q.Confidence)
	}
	if _, err := NewQualityResult("c1", "tool", nil, nil, "extreme", 0, "", nil); err == nil {
		t.Fatal("非法 confidence 应报错")
	}
}

// TestGraphMutationResult_字面量校验 对齐 operation/status Literal 集合
func TestGraphMutationResult_字面量校验(t *testing.T) {
	delta, err := NewGraphMutationDelta(1, 2, 0, 3, 1)
	if err != nil {
		t.Fatalf("delta: %v", err)
	}
	r, err := NewGraphMutationResult("req1", "add", "published", "v1", "v2", "snap1", []string{"c1"}, *delta, nil)
	if err != nil {
		t.Fatalf("构造: %v", err)
	}
	if _, err := NewGraphMutationResult("req1", "merge", "published", "", "", "", nil, *delta, nil); err == nil {
		t.Fatal("非法 operation 应报错")
	}
	if _, err := NewGraphMutationResult("req1", "add", "partial", "", "", "", nil, *delta, nil); err == nil {
		t.Fatal("非法 status 应报错")
	}
	// 往返
	data := mustJSON(t, r)
	back := &GraphMutationResult{}
	if err := json.Unmarshal(data, back); err != nil {
		t.Fatalf("往返: %v", err)
	}
	if back.Delta.AddedNodeCount != 1 || back.Operation != "add" {
		t.Fatalf("往返不一致=%+v", back)
	}
	if _, err := NewGraphMutationDelta(-1, 0, 0, 0, 0); err == nil {
		t.Fatal("负计数应报错")
	}
}
