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
		Features: DiagnosisFeatures{
			Symptom: "推送收不到",
			Extras:  []string{"高峰期必现"},
		},
		GuidanceRounds: 1,
		History:        []HistoryEvent{{Role: "assistant", Stage: "kb_history", Text: "未命中"}},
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
	in := &DiagnosisState{GuidanceRounds: 2}
	out := FromMap(map[string]any{diagnosisStateKey: in.Serialize()})
	if out == nil || out.GuidanceRounds != 2 {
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

// TestDiagnosisState_SerializeGuidanceFields GuidanceRounds JSON 往返（31.8 瘦身
// 后 RecallCandidates/RewriteLatched 迁 kbsearch comp state，State 只留轮数）。
func TestDiagnosisState_SerializeGuidanceFields(t *testing.T) {
	st := &DiagnosisState{
		Features:       DiagnosisFeatures{Symptom: "收不到消息"},
		GuidanceRounds: 1,
	}
	got := FromMap(st.Serialize())
	if got == nil || got.GuidanceRounds != 1 {
		t.Fatalf("标量字段往返: %+v", got)
	}
}

// TestDiagnosisState_FromMapLegacyNoNewFields 旧 checkpoint（无新字段）恢复零值安全。
func TestDiagnosisState_FromMapLegacyNoNewFields(t *testing.T) {
	st := FromMap(map[string]any{"features": map[string]any{"symptom": "x", "component": "y"}})
	if st == nil || st.Conclusion.SourceScope != "" || len(st.Conclusion.Citations) != 0 {
		t.Fatalf("旧态恢复: %+v", st)
	}
}

// TestConclusionOverwrite 覆盖语义：永远最新（spec 31.8 §3.1）。
func TestConclusionOverwrite(t *testing.T) {
	st := &DiagnosisState{}
	st.Conclusion = DiagnosisConclusion{RootCause: "r1", SourceScope: ScopeHistory}
	st.Conclusion = DiagnosisConclusion{RootCause: "r2", SourceScope: ScopeAgent}
	if st.Conclusion.RootCause != "r2" || st.Conclusion.SourceScope != ScopeAgent {
		t.Fatalf("expected latest overwrite, got %+v", st.Conclusion)
	}
}

// TestSlimmedStateJSONRoundtrip 终版五字段 JSON 往返（checkpointer 契约）+
// 删除字段序列化键归零断言（spec 31.8 §3.2）。
func TestSlimmedStateJSONRoundtrip(t *testing.T) {
	st := &DiagnosisState{
		Features:        DiagnosisFeatures{Symptom: "s", Extras: []string{"e1"}},
		MachineFindings: MachineFindings{ErrorCodes: []string{"E1"}},
		GuidanceRounds:  1,
		History:         []HistoryEvent{{Role: "user", Text: "t1"}},
		Conclusion: DiagnosisConclusion{
			RootCause: "证书过期", Troubleshooting: "查日志", Solution: "换证书",
			Citations: []string{"case_001"}, SourceScope: ScopeHistory,
		},
	}
	m := st.Serialize()
	back := FromMap(m)
	if back == nil || back.Conclusion.RootCause != "证书过期" || back.Conclusion.SourceScope != ScopeHistory {
		t.Fatalf("roundtrip lost conclusion: %+v", back)
	}
	if _, has := m["scope"]; has {
		t.Fatal("scope key must be deleted")
	}
	for _, k := range []string{"hit_doc_ids", "query_text", "proposal", "proposal_source",
		"confirm_answer", "proposed_doc_ids", "recall_candidates", "rewrite_latched",
		"proposal_presented"} {
		if _, has := m[k]; has {
			t.Fatalf("slimmed field %s must be deleted", k)
		}
	}
}

// TestPhaseBackKb_枚举值 钉死 back_kb 取值与 JSON 往返保真（confirm back 重入
// 标记；spec 31.7b 决议 4）
func TestPhaseBackKb_枚举值(t *testing.T) {
	if PhaseBackKb != DiagnosisPhase("back_kb") {
		t.Fatalf("PhaseBackKb = %q, want back_kb", PhaseBackKb)
	}
	st := &DiagnosisState{Phase: PhaseBackKb}
	back := FromMap(st.Serialize())
	if back == nil || back.Phase != PhaseBackKb {
		t.Fatalf("roundtrip Phase = %q, want back_kb", back.Phase)
	}
}
