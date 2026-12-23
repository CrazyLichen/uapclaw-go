package evolution

import (
	"context"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
)

// fakeEvaluatorLLM 评估器注入缝替身（边界允许）。
type fakeEvaluatorLLM struct {
	// response 固定响应（字符串按 JSON 文本返回；空则返回对象形态）
	response  string
	invokeErr error
	// invokeCount 调用计数
	invokeCount int
}

func (f *fakeEvaluatorLLM) Invoke(_ context.Context, messages interfaces.SymphonyMessages, _ *interfaces.InvokeOptions) (any, error) {
	f.invokeCount++
	if f.invokeErr != nil {
		return nil, f.invokeErr
	}
	if f.response != "" {
		return f.response, nil
	}
	return map[string]any{"status": "success", "reason": "直接对象响应"}, nil
}

// evaluatorCandidate 构造完整候选 fixture。
func evaluatorCandidate(traceID, sourceID, targetID, sourceName, targetName string) SymphonyEdgeCandidate {
	source := skillFragment(traceID, sourceID, sourceName)
	target := skillFragment(traceID, targetID, targetName)
	refs := []string{evidenceRef(traceID, sourceID), evidenceRef(traceID, targetID)}
	return SymphonyEdgeCandidate{
		CandidateID:      candidateIDOf(source, target),
		SourceFragment:   source,
		TargetFragment:   target,
		EvidenceRefs:     refs,
		CandidateReasons: []string{"planned"},
	}
}

// evaluatorSummary 构造摘要 fixture（JSON 事件行，键占位由调用方改写）。
func evaluatorSummary() map[string]SymphonyEdgeEvaluationSummary {
	return map[string]SymphonyEdgeEvaluationSummary{"": {
		EndpointA: SymphonyEdgeEndpointSummary{
			Fragment: `{"tool": "read", "ok": true}`,
			Output:   `{"tool": "run", "ok": true, "output": "数据"}`,
		},
		EndpointB: SymphonyEdgeEndpointSummary{
			Input: `{"tool": "run", "ok": true, "input": "数据"}`,
		},
	}}
}

// TestEvaluateSymphonyEdgeCandidates_接受与拒收 双候选判定。
func TestEvaluateSymphonyEdgeCandidates_接受与拒收(t *testing.T) {
	candidate := evaluatorCandidate("t", "a", "b", "甲", "乙")
	decisions := BuildModelEdgeDecisions([]SymphonyEdgeCandidate{candidate})
	summary := SymphonyEdgeEvaluationSummary{
		EndpointA: SymphonyEdgeEndpointSummary{Output: `{"tool": "run", "ok": true, "output": "x"}`},
		EndpointB: SymphonyEdgeEndpointSummary{Input: `{"tool": "run", "ok": true, "input": "x"}`},
	}
	llm := &fakeEvaluatorLLM{response: `{"status": "success", "reason": "目标使用了源输出"}`}
	result := EvaluateSymphonyEdgeCandidates(context.Background(), llm, "分析任务",
		[]SymphonyEdgeCandidate{candidate}, decisions, map[string]SymphonyEdgeEvaluationSummary{candidate.CandidateID: summary})
	if len(result) != 1 {
		t.Fatalf("want 1 decision")
	}
	if result[0].Status != EdgeStatusSuccess || result[0].Reason != "目标使用了源输出" {
		t.Fatalf("模型判定: %+v", result[0])
	}
	if result[0].EvidenceMethod != EvidenceMethodModelAssisted || result[0].EvidenceStrength != EvidenceStrengthLow {
		t.Fatalf("方法/强度: %+v", result[0])
	}
	if len(result[0].EvidenceRefs) != 2 {
		t.Fatalf("accepted 应带双端锚证据: %v", result[0].EvidenceRefs)
	}
}

// TestEvaluateSymphonyEdgeCandidates_解析失败FailClosed 非 JSON 响应拒收。
func TestEvaluateSymphonyEdgeCandidates_解析失败FailClosed(t *testing.T) {
	candidate := evaluatorCandidate("t", "a", "b", "甲", "乙")
	decisions := BuildModelEdgeDecisions([]SymphonyEdgeCandidate{candidate})
	llm := &fakeEvaluatorLLM{response: "这不是 JSON"}
	result := EvaluateSymphonyEdgeCandidates(context.Background(), llm, "q",
		[]SymphonyEdgeCandidate{candidate}, decisions, evaluatorSummaryFor(candidate))
	if result[0].Status != EdgeStatusInsufficientEvidence || result[0].Reason != "awaiting_model_evidence" {
		t.Fatalf("解析失败应 fail-closed: %+v", result[0])
	}
	if len(result[0].EvidenceRefs) != 0 {
		t.Fatalf("fail-closed 无证据")
	}
}

// TestEvaluateSymphonyEdgeCandidates_双端点证据覆盖 accepted 决策自动带双端锚。
func TestEvaluateSymphonyEdgeCandidates_双端点证据覆盖(t *testing.T) {
	candidate := evaluatorCandidate("t", "a", "b", "甲", "乙")
	decisions := BuildModelEdgeDecisions([]SymphonyEdgeCandidate{candidate})
	llm := &fakeEvaluatorLLM{response: `{"status": "failure", "reason": "未使用"}`}
	result := EvaluateSymphonyEdgeCandidates(context.Background(), llm, "q",
		[]SymphonyEdgeCandidate{candidate}, decisions, evaluatorSummaryFor(candidate))
	if result[0].Status != EdgeStatusFailure || len(result[0].EvidenceRefs) != 2 {
		t.Fatalf("failure 也带双端锚: %+v", result[0])
	}
}

// TestEvaluateSymphonyEdgeCandidates_candidateId对账 决策与候选错位整体 fail-closed。
func TestEvaluateSymphonyEdgeCandidates_candidateId对账(t *testing.T) {
	candidate := evaluatorCandidate("t", "a", "b", "甲", "乙")
	decisions := []SymphonyEdgeDecision{{
		CandidateID:      "edge-wrong",
		SourceFragmentID: candidate.SourceFragment.FragmentID,
		TargetFragmentID: candidate.TargetFragment.FragmentID,
		Status:           EdgeStatusInsufficientEvidence,
	}}
	llm := &fakeEvaluatorLLM{response: `{"status": "success", "reason": "x"}`}
	result := EvaluateSymphonyEdgeCandidates(context.Background(), llm, "q",
		[]SymphonyEdgeCandidate{candidate}, decisions, evaluatorSummaryFor(candidate))
	if result[0].Status != EdgeStatusInsufficientEvidence {
		t.Fatalf("对账失败应整体 fail-closed: %+v", result[0])
	}
}

// TestEvaluateSymphonyEdgeCandidates_LLM缺失 无 LLM 直接 fail-closed。
func TestEvaluateSymphonyEdgeCandidates_LLM缺失(t *testing.T) {
	candidate := evaluatorCandidate("t", "a", "b", "甲", "乙")
	decisions := BuildModelEdgeDecisions([]SymphonyEdgeCandidate{candidate})
	result := EvaluateSymphonyEdgeCandidates(context.Background(), nil, "q",
		[]SymphonyEdgeCandidate{candidate}, decisions, evaluatorSummaryFor(candidate))
	if result[0].Status != EdgeStatusInsufficientEvidence {
		t.Fatalf("nil LLM 应 fail-closed")
	}
}

// TestEvaluateSymphonyEdgeCandidates_noRelation 无证据引用。
func TestEvaluateSymphonyEdgeCandidates_noRelation(t *testing.T) {
	candidate := evaluatorCandidate("t", "a", "b", "甲", "乙")
	decisions := BuildModelEdgeDecisions([]SymphonyEdgeCandidate{candidate})
	llm := &fakeEvaluatorLLM{response: `{"status": "no_relation", "reason": "无关"}`}
	result := EvaluateSymphonyEdgeCandidates(context.Background(), llm, "q",
		[]SymphonyEdgeCandidate{candidate}, decisions, evaluatorSummaryFor(candidate))
	if result[0].Status != EdgeStatusNoRelation || len(result[0].EvidenceRefs) != 0 {
		t.Fatalf("no_relation 无证据: %+v", result[0])
	}
}

// TestParseResponse_严格性 字段集与理由归一。
func TestParseResponse_严格性(t *testing.T) {
	candidate := evaluatorCandidate("t", "a", "b", "甲", "乙")
	// 字段集必须恰为 {status, reason}
	if _, err := parseResponse(map[string]any{"status": "success", "reason": "r", "extra": 1}, candidate); err == nil {
		t.Fatalf("多余字段应拒")
	}
	// 理由带控制字符
	if _, err := parseResponse(map[string]any{"status": "success", "reason": "a\u0000b"}, candidate); err == nil {
		t.Fatalf("控制字符理由应拒")
	}
	// 理由超长截断
	longReason := strings.Repeat("长", 400) // 1200 bytes
	decision, err := parseResponse(map[string]any{"status": "success", "reason": longReason}, candidate)
	if err != nil {
		t.Fatalf("超长理由应截断不拒: %v", err)
	}
	if len([]byte(decision.Reason)) > maxReasonBytes+3 {
		t.Fatalf("截断后应 ≤ 515 字节: %d", len([]byte(decision.Reason)))
	}
	if !strings.HasSuffix(decision.Reason, "...") {
		t.Fatalf("截断应有省略号")
	}
}

// TestParseStrictJSON_重复键与尾随 严格解析。
func TestParseStrictJSON_重复键与尾随(t *testing.T) {
	if _, err := parseStrictJSON(`{"status": "success", "status": "failure", "reason": "r"}`); err == nil {
		t.Fatalf("重复键应拒")
	}
	if _, err := parseStrictJSON(`{"status": "success", "reason": "r"} {"x": 1}`); err == nil {
		t.Fatalf("尾随内容应拒")
	}
	if _, err := parseStrictJSON(`{"status": NaN}`); err == nil {
		t.Fatalf("非标准常量应拒")
	}
	if _, err := parseStrictJSON(`{"status": "success", "reason": "r"}`); err != nil {
		t.Fatalf("合法对象: %v", err)
	}
	if _, err := parseStrictJSON(`[1, 2]`); err == nil {
		t.Fatalf("数组应拒（须对象）")
	}
}

// TestJoinContentParts_片段形态 内容片段拼接。
func TestJoinContentParts_片段形态(t *testing.T) {
	joined, err := joinContentParts([]any{`{"a":`, `1}`})
	if err != nil || joined != `{"a":1}` {
		t.Fatalf("字符串拼接: %v %v", joined, err)
	}
	joined, err = joinContentParts([]any{map[string]any{"text": `{"a":1}`}})
	if err != nil {
		t.Fatalf("text 形态: %v", err)
	}
	joined, err = joinContentParts([]any{map[string]any{"type": "text", "text": `x`}})
	if err != nil {
		t.Fatalf("type/text 形态: %v", err)
	}
	if _, err := joinContentParts([]any{map[string]any{"other": 1}}); err == nil {
		t.Fatalf("畸形形态应拒")
	}
	if _, err := joinContentParts([]any{}); err == nil {
		t.Fatalf("空应拒")
	}
}

// TestStrictResponseObject_双形态 对象/字符串双形态。
func TestStrictResponseObject_双形态(t *testing.T) {
	if payload, err := strictResponseObject(map[string]any{"status": "success", "reason": "r"}); err != nil || payload["status"] != "success" {
		t.Fatalf("映射直取: %v %v", payload, err)
	}
	if payload, err := strictResponseObject(map[string]any{"parser_content": map[string]any{"status": "failure", "reason": "r"}}); err != nil || payload["status"] != "failure" {
		t.Fatalf("parser_content 剥壳: %v %v", payload, err)
	}
	if payload, err := strictResponseObject(`{"status": "no_relation", "reason": "r"}`); err != nil || payload["status"] != "no_relation" {
		t.Fatalf("字符串 JSON: %v %v", payload, err)
	}
	if _, err := strictResponseObject(42); err == nil {
		t.Fatalf("数字形态应拒")
	}
}

// TestSummaryEvent_结构化门 结构化事件键白名单。
func TestSummaryEvent_结构化门(t *testing.T) {
	if event := summaryEvent(`{"tool": "run", "ok": true}`, "input"); event == nil {
		t.Fatalf("合法事件应通过")
	}
	if event := summaryEvent(`{"tool": "run", "ok": true, "extra": 1}`, "input"); event != nil {
		t.Fatalf("白名单外键应拒")
	}
	if event := summaryEvent(`{"tool": "", "ok": true}`, "input"); event != nil {
		t.Fatalf("空 tool 应拒")
	}
	if event := summaryEvent(`{"tool": "run", "ok": "yes"}`, "input"); event != nil {
		t.Fatalf("ok 非 bool 应拒")
	}
	if event := summaryEvent(`{"tool": "run", "ok": true, "traceid": "x"}`, "input"); event != nil {
		t.Fatalf("保留键应拒")
	}
	if event := summaryEvent(`plain text`, "error"); event == nil || event["error"] == nil {
		t.Fatalf("非 JSON 错误行应合成: %v", event)
	}
	if event := summaryEvent(`plain text`, "fragment"); event == nil || event["input"] == nil {
		t.Fatalf("非 JSON 片段行应合成 input: %v", event)
	}
	if event := summaryEvent(`plain`, "output"); event == nil || event["output"] == nil {
		t.Fatalf("非 JSON 输出行应合成 output: %v", event)
	}
}

// TestSafeQuery_信封剥壳 查询信封剥壳。
func TestSafeQuery_信封剥壳(t *testing.T) {
	if got := safeQuery(`你收到一条消息：{"content": " 真实任务 "}`); got != "真实任务" {
		t.Fatalf("信封剥壳: %s", got)
	}
	if got := safeQuery("普通任务"); got != "普通任务" {
		t.Fatalf("普通查询: %s", got)
	}
}

// TestTruncateUTF8_字符边界 字节截断不破字符。
func TestTruncateUTF8_字符边界(t *testing.T) {
	value := strings.Repeat("长", 300)
	truncated := truncateUTF8(value, 10)
	if !isValidUTF8(truncated) || len([]byte(truncated)) > 10 {
		t.Fatalf("截断应保字符边界: %q", truncated)
	}
	if truncateUTF8("short", 100) != "short" {
		t.Fatalf("不超限应原样")
	}
}

// TestIsCompleteCandidate_门控 候选完整性门。
func TestIsCompleteCandidate_门控(t *testing.T) {
	candidate := evaluatorCandidate("t", "a", "b", "甲", "乙")
	if !isCompleteCandidate(candidate) {
		t.Fatalf("完整候选应通过")
	}
	noRefs := candidate
	noRefs.EvidenceRefs = nil
	if isCompleteCandidate(noRefs) {
		t.Fatalf("无证据应拒")
	}
	badRef := candidate
	badRef.EvidenceRefs = []string{evidenceRef("t", "a"), evidenceRef("t", "ghost")}
	if isCompleteCandidate(badRef) {
		t.Fatalf("越界证据应拒")
	}
	// 空名片段
	nameless := evaluatorCandidate("t", "a", "b", "", "乙")
	if isCompleteCandidate(nameless) {
		t.Fatalf("空能力名应拒")
	}
}

// evaluatorSummaryFor 按候选 ID 键控的摘要 fixture。
func evaluatorSummaryFor(candidate SymphonyEdgeCandidate) map[string]SymphonyEdgeEvaluationSummary {
	return map[string]SymphonyEdgeEvaluationSummary{candidate.CandidateID: {
		EndpointA: SymphonyEdgeEndpointSummary{Output: `{"tool": "run", "ok": true, "output": "x"}`},
		EndpointB: SymphonyEdgeEndpointSummary{Input: `{"tool": "run", "ok": true, "input": "x"}`},
	}}
}
