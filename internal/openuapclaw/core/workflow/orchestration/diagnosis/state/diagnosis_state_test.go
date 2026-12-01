package state

import (
	"encoding/json"
	"reflect"
	"testing"
)

// TestDiagnosisState_SerializeRoundtrip comp state 序列化边界（questioner Serialize
// 同款：checkpointer JSON 往返后指针退化为 map，存 Serialize 纯数据 + FromMap 还原）。
func TestDiagnosisState_SerializeRoundtrip(t *testing.T) {
	in := &DiagnosisState{
		Scope: ScopeBusiness,
		Features: DiagnosisFeatures{
			Symptom:   "推送收不到",
			Component: "push",
			Extras:    []string{"高峰期必现"},
		},
		GuidanceRounds: 1,
		HitDocIDs:      []string{"doc-1"},
		QueryText:      "推送 收不到 push",
		Trail:          []string{"KBSearch: 未命中"},
	}
	m := in.Serialize()
	if len(m) == 0 {
		t.Fatal("Serialize 应产出字段 map")
	}
	// 模拟 checkpoint JSON 往返：map 经 Marshal/Unmarshal（指针退化路径）
	blob, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var restored map[string]any
	if err := json.Unmarshal(blob, &restored); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	out := FromMap(restored)
	if out == nil {
		t.Fatal("FromMap 应从退化 map 还原")
	}
	if !reflect.DeepEqual(in, out) {
		t.Fatalf("roundtrip 不等：in=%+v out=%+v", in, out)
	}
}

// TestDiagnosisState_FromMap_Wrapped 兼容键包裹形态（存的是 {key: fields}）。
func TestDiagnosisState_FromMap_Wrapped(t *testing.T) {
	in := &DiagnosisState{Scope: ScopeHistory, GuidanceRounds: 2}
	out := FromMap(map[string]any{diagnosisStateKey: in.Serialize()})
	if out == nil || out.GuidanceRounds != 2 || out.Scope != ScopeHistory {
		t.Fatalf("键包裹形态应还原: %+v", out)
	}
}

// TestDiagnosisState_FromMap_Invalid nil/坏形态返回零值态外处理由调用方判断——
// 坏 JSON 形态字段不致命（零值态），这里验证 nil 入参与可解析性。
func TestDiagnosisState_FromMap_Invalid(t *testing.T) {
	if FromMap(nil) != nil {
		t.Fatal("nil map 应返回 nil")
	}
	if st := FromMap(map[string]any{"symptom": 123}); st == nil {
		t.Fatal("类型漂移字段应容忍并产出态")
	}
}

// TestStateKey 统一键契约（comp state 与 io_state 共用）。
func TestStateKey(t *testing.T) {
	if StateKey() != "diagnosis_state" {
		t.Fatalf("StateKey = %q", StateKey())
	}
}

// TestMachineFindingsJSONRoundtrip 机器池序列化往返（checkpointer JSON 承载契约，
// spec 2026-11-29-domain31-31.3 §4）。
func TestMachineFindingsJSONRoundtrip(t *testing.T) {
	mf := MachineFindings{
		ErrorCodes:    []string{"500"},
		Messages:      []string{"timeout at 2026-01-01"},
		StackSnippets: []string{"com.example.db.getConnection"},
		UIState:       "订单页红色告警",
		Sources:       []string{"error.png", "log.png"},
	}
	data, err := json.Marshal(mf)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var back MachineFindings
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if !reflect.DeepEqual(mf, back) {
		t.Fatalf("往返不等: %+v vs %+v", mf, back)
	}
}

// TestMachineFindingsCarriedBySerialize Serialize 携带机器池。
func TestMachineFindingsCarriedBySerialize(t *testing.T) {
	st := &DiagnosisState{MachineFindings: MachineFindings{ErrorCodes: []string{"E1"}}}
	back := FromMap(map[string]any{diagnosisStateKey: st.Serialize()})
	if back == nil || len(back.MachineFindings.ErrorCodes) != 1 {
		t.Fatalf("机器池未随 Serialize 往返: %+v", back)
	}
}

// TestDiagnosisState_SerializeGuidanceFields 31.4 新字段 JSON 往返（checkpointer
// 持久化路径：Serialize→FromMap 后强类型字段无损）。
func TestDiagnosisState_SerializeGuidanceFields(t *testing.T) {
	st := &DiagnosisState{
		Features:       DiagnosisFeatures{Symptom: "收不到消息", Component: "推送服务"},
		GuidanceRounds: 1,
		RecallCandidates: []RootCauseCandidate{
			{RootCause: "下游限流", HitCount: 12, Discriminative: []string{"仅高峰期"}, CaseSummary: "案例A"},
			{RootCause: "证书过期", HitCount: 5},
		},
		RewriteLatched: true,
	}
	got := FromMap(st.Serialize())
	if got == nil || got.RewriteLatched != true || got.GuidanceRounds != 1 {
		t.Fatalf("标量字段往返: %+v", got)
	}
	if len(got.RecallCandidates) != 2 || got.RecallCandidates[0].RootCause != "下游限流" ||
		got.RecallCandidates[0].HitCount != 12 || len(got.RecallCandidates[0].Discriminative) != 1 {
		t.Fatalf("候选往返: %+v", got.RecallCandidates)
	}
}

// TestDiagnosisState_FromMapLegacyNoNewFields 旧 checkpoint（无新字段）恢复零值安全。
func TestDiagnosisState_FromMapLegacyNoNewFields(t *testing.T) {
	st := FromMap(map[string]any{"scope": "history", "features": map[string]any{"symptom": "x", "component": "y"}})
	if st == nil || st.RewriteLatched || len(st.RecallCandidates) != 0 {
		t.Fatalf("旧态恢复: %+v", st)
	}
}

// TestDiagnosisState_ProposalFields 31.7 新字段：Proposal 链式携带 + 来源标记 +
// 确认应答枚举 + 已提方案分桶（JSON 往返指针退化安全）。
func TestDiagnosisState_ProposalFields(t *testing.T) {
	st := &DiagnosisState{
		Proposal:       "重启网关进程即可恢复",
		ProposalSource: ScopeHistory,
		ConfirmAnswer:  ConfirmAnswered,
		ProposedDocIDs: map[DiagnosisScope][]string{
			ScopeHistory:  {"doc-1"},
			ScopeBusiness: nil,
		},
	}
	m := st.Serialize()
	got := FromMap(m)
	if got == nil {
		t.Fatal("FromMap 返回 nil")
	}
	if got.Proposal != st.Proposal || got.ProposalSource != ScopeHistory {
		t.Fatalf("proposal 往返失真: %+v", got)
	}
	if got.ConfirmAnswer != ConfirmAnswered {
		t.Fatalf("confirm_answer 往返失真: %q", got.ConfirmAnswer)
	}
	if ids := got.ProposedDocIDs[ScopeHistory]; len(ids) != 1 || ids[0] != "doc-1" {
		t.Fatalf("proposed_doc_ids 往返失真: %v", got.ProposedDocIDs)
	}
	// 旧态兼容：无新字段时零值语义不变
	old := FromMap(map[string]any{"scope": "history", "features": map[string]any{"symptom": "x"}})
	if old == nil || old.Proposal != "" || old.ConfirmAnswer != "" || old.ProposedDocIDs != nil {
		t.Fatalf("旧态零值失真: %+v", old)
	}
}
