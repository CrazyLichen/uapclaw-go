package diagnosis

import (
	"encoding/json"
	"reflect"
	"testing"
)

// TestDiagnosisState_图状态映射 唯一映射点 roundtrip（决议 22①：禁 map 魔法键）。
func TestDiagnosisState_图状态映射(t *testing.T) {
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
	gs := ToGraphState(in)
	if len(gs) != 1 {
		t.Fatalf("图状态应仅一个键承载结构体，实际 %d 键", len(gs))
	}
	out, err := FromGraphState(gs)
	if err != nil {
		t.Fatalf("FromGraphState: %v", err)
	}
	if !reflect.DeepEqual(in, out) {
		t.Fatalf("roundtrip 不等：in=%+v out=%+v", in, out)
	}
}

// TestDiagnosisState_序列化边界 checkpointer（JSON）序列化 roundtrip。
// 注：图状态 map 经 JSON 反解后指针断言会失败，故此处对 *DiagnosisState 单独序列化；
// 图状态 map 的 JSON 化仅供阅读，不再反解进 FromGraphState。
func TestDiagnosisState_序列化边界(t *testing.T) {
	in := &DiagnosisState{Scope: ScopeHistory, GuidanceRounds: 2, QueryText: "q"}
	blob, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var out *DiagnosisState
	if err := json.Unmarshal(blob, &out); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if in.Scope != out.Scope || in.GuidanceRounds != out.GuidanceRounds || in.QueryText != out.QueryText {
		t.Fatalf("JSON roundtrip 字段漂移：in=%+v out=%+v", in, out)
	}
}

// TestDiagnosisState_非法图状态 缺键与键值类型不符报错。
func TestDiagnosisState_非法图状态(t *testing.T) {
	if _, err := FromGraphState(map[string]any{}); err == nil {
		t.Fatal("缺键应返回错误")
	}
	if _, err := FromGraphState(map[string]any{diagnosisGraphStateKey: "not-a-state"}); err == nil {
		t.Fatal("键值类型不符应返回错误")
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

// TestToGraphStateCarriesMachineFindings 图状态映射携带机器池（唯一映射点不变）。
func TestToGraphStateCarriesMachineFindings(t *testing.T) {
	st := &DiagnosisState{MachineFindings: MachineFindings{ErrorCodes: []string{"E1"}}}
	gs := ToGraphState(st)
	back, err := FromGraphState(gs)
	if err != nil || len(back.MachineFindings.ErrorCodes) != 1 {
		t.Fatalf("机器池未随图状态往返: %+v %v", back, err)
	}
}
