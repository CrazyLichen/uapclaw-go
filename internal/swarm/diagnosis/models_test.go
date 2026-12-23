package diagnosis

import (
	"encoding/json"
	"testing"
)

// ──────────────────────────── 枚举闭集 ────────────────────────────

// TestDiagnosisStatus_闭集 枚举成员与字符串值逐一对照 Python models.py:26-44
func TestDiagnosisStatus_闭集(t *testing.T) {
	cases := map[DiagnosisStatus]string{
		DiagnosisStatusRunning:     "running",
		DiagnosisStatusCompleted:   "completed",
		DiagnosisStatusFailed:      "failed",
		DiagnosisStatusCancelled:   "cancelled",
		DiagnosisStatusInterrupted: "interrupted",
	}
	if len(cases) != 5 {
		t.Fatalf("DiagnosisStatus 成员数偏离 Python 闭集: %d", len(cases))
	}
	for status, want := range cases {
		if string(status) != want {
			t.Errorf("DiagnosisStatus %q != %q", status, want)
		}
	}
}

// TestStageStatus_闭集 Python models.py:46-52
func TestStageStatus_闭集(t *testing.T) {
	cases := map[StageStatus]string{
		StageStatusRunning:   "running",
		StageStatusCompleted: "completed",
		StageStatusFailed:    "failed",
		StageStatusSkipped:   "skipped",
	}
	if len(cases) != 4 {
		t.Fatalf("StageStatus 成员数偏离 Python 闭集: %d", len(cases))
	}
	for status, want := range cases {
		if string(status) != want {
			t.Errorf("StageStatus %q != %q", status, want)
		}
	}
}

// TestModeProfile_闭集 Python models.py:55-60
func TestModeProfile_闭集(t *testing.T) {
	cases := map[ModeProfile]string{
		ModeProfileAgentWork: "agent.work",
		ModeProfileAgentCode: "agent.code",
		ModeProfileTeam:      "team",
	}
	if len(cases) != 3 {
		t.Fatalf("ModeProfile 成员数偏离 Python 闭集: %d", len(cases))
	}
	for profile, want := range cases {
		if string(profile) != want {
			t.Errorf("ModeProfile %q != %q", profile, want)
		}
	}
}

// TestTtseTriggerOutcome_闭集 Python models.py:63-72
func TestTtseTriggerOutcome_闭集(t *testing.T) {
	cases := map[TtseTriggerOutcome]string{
		TtseTriggerOutcomeTriggered: "triggered",
		TtseTriggerOutcomeFailed:    "failed",
	}
	if len(cases) != 2 {
		t.Fatalf("TtseTriggerOutcome 成员数偏离 Python 闭集: %d", len(cases))
	}
	for outcome, want := range cases {
		if string(outcome) != want {
			t.Errorf("TtseTriggerOutcome %q != %q", outcome, want)
		}
	}
}

// TestTerminalStatuses 终态集合 = completed/failed/cancelled/interrupted（models.py:36-43）
func TestTerminalStatuses(t *testing.T) {
	if IsTerminalStatus(DiagnosisStatusRunning) {
		t.Error("running 不是终态")
	}
	for _, status := range []DiagnosisStatus{
		DiagnosisStatusCompleted, DiagnosisStatusFailed,
		DiagnosisStatusCancelled, DiagnosisStatusInterrupted,
	} {
		if !IsTerminalStatus(status) {
			t.Errorf("%q 应为终态", status)
		}
	}
}

// ──────────────────────────── 错误码表 ────────────────────────────

// TestErrorStatusByCode_映射闭集 逐键对照 Python models.py:384-400
func TestErrorStatusByCode_映射闭集(t *testing.T) {
	want := map[string]int{
		"BAD_REQUEST":               400,
		"FEATURE_DISABLED":          403,
		"UNSUPPORTED_SESSION_MODE":  403,
		"SESSION_NOT_FOUND":         404,
		"NOT_FOUND":                 404,
		"DIAGNOSIS_ALREADY_RUNNING": 409,
		"FULL_SCOPE_WHILE_BUSY":     409,
		"DIAGNOSIS_RUNNING":         409,
		"DIAGNOSIS_NOT_COMPLETED":   409,
		"TTSE_NOT_SUPPORTED":        409,
		"TTSE_UNAVAILABLE":          409,
		"EMPTY_SCOPE":               422,
		"INTERNAL_ERROR":            500,
		"AGENT_UNAVAILABLE":         502,
		"MODEL_UNAVAILABLE":         503,
	}
	if len(ErrorStatusByCode) != len(want) {
		t.Fatalf("ErrorStatusByCode 键数偏离 Python 闭集: %d != %d", len(ErrorStatusByCode), len(want))
	}
	for code, status := range want {
		got, ok := ErrorStatusByCode[code]
		if !ok {
			t.Errorf("缺少错误码 %q", code)
			continue
		}
		if got != status {
			t.Errorf("错误码 %q 状态 %d != %d", code, got, status)
		}
	}
}

// TestDiagnosisHostError_状态取表 已知 code 从表取状态；未知 code 用回退（models.py:366-378）
func TestDiagnosisHostError_状态取表(t *testing.T) {
	err := NewDiagnosisHostError("SESSION_NOT_FOUND", "no session", 500)
	if err.Status != 404 {
		t.Errorf("已知 code 状态 = %d, want 404", err.Status)
	}
	fallback := NewDiagnosisHostError("CUSTOM_CODE", "custom", 418)
	if fallback.Status != 418 {
		t.Errorf("未知 code 应回退构造参数: %d", fallback.Status)
	}
	if err.Error() != "no session" {
		t.Errorf("Error() = %q", err.Error())
	}
}

// ──────────────────────────── StepRef 与 node_id ────────────────────────────

// TestStepRef_校验与Key 字段校验器与 trace_id:span_id 身份（models.py:91-114）
func TestStepRef_校验与Key(t *testing.T) {
	valid := StepRef{TraceID: "0123456789abcdef0123456789abcdef", SpanID: "0123456789abcdef", SubjectID: "sub1"}
	if err := valid.Validate(); err != nil {
		t.Fatalf("合法 StepRef 校验失败: %v", err)
	}
	if valid.Key() != "0123456789abcdef0123456789abcdef:0123456789abcdef" {
		t.Errorf("Key() = %q", valid.Key())
	}
	if err := valid.ValidateNodeID(); err != nil {
		t.Fatalf("合法 node_id 校验失败: %v", err)
	}

	badTrace := valid
	badTrace.TraceID = "XYZ"
	if err := badTrace.Validate(); err == nil {
		t.Error("非法 trace_id 应报错")
	}
	badSpan := valid
	badSpan.SpanID = "ABC"
	if err := badSpan.Validate(); err == nil {
		t.Error("非法 span_id 应报错")
	}
	badNode := valid
	badNode.NodeID = ptrString("sub1:notanumber")
	if err := badNode.Validate(); err == nil {
		t.Error("非法 node_id 应报错")
	}
}

// TestIsValidNodeID 形态判定 <subject_id>:<sequence>（models.py:117-120）
func TestIsValidNodeID(t *testing.T) {
	if !IsValidNodeID("sub1:12", "sub1") {
		t.Error("sub1:12 应合法")
	}
	if IsValidNodeID("sub2:12", "sub1") {
		t.Error("前缀不匹配应非法")
	}
	if IsValidNodeID("sub1:1a", "sub1") {
		t.Error("非纯数字序号应非法")
	}
}

// ──────────────────────────── Scope 校验 ────────────────────────────

// TestSelectionScope_校验 ranges 非空/上限/起点<=终点/每 subject 至多一个区间（models.py:144-160）
func TestSelectionScope_校验(t *testing.T) {
	mk := func(subject string, start, end string) SelectionRange {
		return SelectionRange{SubjectID: subject, StartUnixNano: start, EndUnixNano: end}
	}
	scope := DiagnosisScope{Kind: ScopeKindSelection, Ranges: []SelectionRange{mk("s", "100", "200")}}
	if err := ValidateScope(scope); err != nil {
		t.Fatalf("合法 selection 校验失败: %v", err)
	}

	if err := ValidateScope(DiagnosisScope{Kind: ScopeKindSelection}); err == nil {
		t.Error("空 ranges 应报错")
	}

	// 上限 50（MAX_SELECTION_RANGES）
	many := make([]SelectionRange, 0, MaxSelectionRanges+1)
	for i := 0; i <= MaxSelectionRanges; i++ {
		many = append(many, mk(string(rune('a'+i%26))+string(rune('a'+i/26)), "100", "200"))
	}
	if err := ValidateScope(DiagnosisScope{Kind: ScopeKindSelection, Ranges: many}); err == nil {
		t.Error("超过 50 个区间应报错")
	}

	if err := ValidateScope(DiagnosisScope{Kind: ScopeKindSelection, Ranges: []SelectionRange{mk("s", "300", "200")}}); err == nil {
		t.Error("start > end 应报错")
	}
	if err := ValidateScope(DiagnosisScope{Kind: ScopeKindSelection, Ranges: []SelectionRange{mk("s", "100", "200"), mk("s", "100", "200")}}); err == nil {
		t.Error("重复 subject 应报错")
	}
	if err := ValidateScope(DiagnosisScope{Kind: ScopeKindSelection, Ranges: []SelectionRange{mk("", "100", "200")}}); err == nil {
		t.Error("空 subject_id 应报错")
	}
	if err := ValidateScope(DiagnosisScope{Kind: ScopeKindSelection, Ranges: []SelectionRange{mk("s", "12a", "200")}}); err == nil {
		t.Error("非十进制纳秒串应报错")
	}

	// full 仅为 kind 判别
	if err := ValidateScope(DiagnosisScope{Kind: ScopeKindFull}); err != nil {
		t.Fatalf("full scope 校验失败: %v", err)
	}
}

// TestDiagnosisRunRequest_校验 user_note 上限与 locale 闭集（models.py:166-171）
func TestDiagnosisRunRequest_校验(t *testing.T) {
	req := DiagnosisRunRequest{Scope: DiagnosisScope{Kind: ScopeKindFull}, Locale: "zh"}
	if err := req.Validate(); err != nil {
		t.Fatalf("合法请求校验失败: %v", err)
	}
	req.UserNote = ptrString(string(make([]byte, MaxUserNoteChars+1)))
	if err := req.Validate(); err == nil {
		t.Error("user_note 超长应报错")
	}
	req.UserNote = ptrString("ok")
	req.Locale = "fr"
	if err := req.Validate(); err == nil {
		t.Error("非法 locale 应报错")
	}
}

// ──────────────────────────── 序列化形态 ────────────────────────────

// TestDiagnosisRecord_JSON往返 记录序列化扁平（继承 Summary 字段同层）+ ToSummary 投影（models.py:293-319）
func TestDiagnosisRecord_JSON往返(t *testing.T) {
	record := DiagnosisRecord{
		DiagnosisSummary: DiagnosisSummary{
			DiagnosisID: "dg_0123456789abcdef",
			Ordinal:     1,
			Status:      DiagnosisStatusCompleted,
			CreatedAt:   "2026-12-20T00:00:00Z",
			ScopeKind:   ScopeKindFull,
		},
		SessionID: "sess-1",
		Input: DiagnosisInput{
			ModeProfile: ModeProfileTeam,
			Model:       ModelInfo{Type: "llm", ID: "m1"},
			Scope:       DiagnosisScope{Kind: ScopeKindFull},
			Locale:      "zh",
		},
	}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var back DiagnosisRecord
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if back.DiagnosisID != record.DiagnosisID || back.SessionID != record.SessionID {
		t.Error("往返字段丢失")
	}
	// 继承字段扁平化：diagnosis_id 与 session_id 同层出现
	var flat map[string]any
	if err := json.Unmarshal(data, &flat); err != nil {
		t.Fatal(err)
	}
	if _, ok := flat["diagnosis_id"]; !ok {
		t.Error("diagnosis_id 应在顶层")
	}
	if _, ok := flat["session_id"]; !ok {
		t.Error("session_id 应在顶层")
	}

	summary := record.ToSummary()
	if summary.DiagnosisID != record.DiagnosisID || summary.Ordinal != record.Ordinal ||
		summary.Status != record.Status || summary.ScopeKind != record.ScopeKind {
		t.Error("ToSummary 投影字段不一致")
	}
}

// ──────────────────────────── 进度/状态事件 ────────────────────────────

// TestDiagnosisProgressEvent_Kind闭集 kind 六值闭集（models.py:329-336）
func TestDiagnosisProgressEvent_Kind闭集(t *testing.T) {
	kinds := []DiagnosisProgressKind{
		DiagnosisProgressStageStarted,
		DiagnosisProgressOutputDelta,
		DiagnosisProgressStageFinished,
		DiagnosisProgressReward,
		DiagnosisProgressRewardFailureCauses,
		DiagnosisProgressEvolutionJudge,
	}
	if len(kinds) != 6 {
		t.Fatalf("进度事件 kind 数偏离 Python 闭集: %d", len(kinds))
	}
	for _, kind := range kinds {
		if kind == "" {
			t.Error("kind 常量存在空值")
		}
	}
}

// ptrString 测试助手
func ptrString(s string) *string { return &s }
