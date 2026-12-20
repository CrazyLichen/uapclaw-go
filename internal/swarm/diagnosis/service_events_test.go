package diagnosis

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
)

// ──────────────────────────── 引擎事件链 ────────────────────────────

// emittingEngine 按序发事件再返回结果
type emittingEngine struct {
	events []EngineEvent
	result EngineResult
	err    error
}

func (e *emittingEngine) Run(ctx context.Context, inputs EngineInputs, emit EmitFn) (EngineResult, error) {
	for _, event := range e.events {
		if err := emit(ctx, event); err != nil {
			return EngineResult{}, err
		}
	}
	if e.err != nil {
		return EngineResult{}, e.err
	}
	return e.result, nil
}

// strPtr / floatPtr 构造助手
func strPtr(s string) *string     { return &s }
func floatPtr(f float64) *float64 { return &f }
func int64Ptr(i int64) *int64     { return &i }

// mkTrace 测试 trace 标识
const mkTrace = "0123456789abcdef0123456789abcdef"
const mkSpan = "0000000000000001"

// scopeForSub1 构造 sub1 的快照与区间
func scopeForSub1(t *testing.T) (*TrajectorySnapshot, *ScopeIndex, []SubjectRange) {
	t.Helper()
	snapshot := &TrajectorySnapshot{Subjects: []SubjectTrajectory{
		{SubjectID: "sub1", Records: []TrajectoryRecord{
			{TraceID: mkTrace, SpanID: mkSpan, StartNano: 0, EndNano: 100, OTLP: spanOTLP(mkTrace, mkSpan, "llm.chat", 0, 100, "")},
		}},
	}}
	ranges := []SubjectRange{{SubjectID: "sub1", StartNano: 0, EndNano: 100}}
	return snapshot, BuildScopeIndex(snapshot, ranges), ranges
}

// TestService_OnEngineEvent_阶段生命周期 stage_started→output_delta→stage_finished 全链（service.py:541-597）
func TestService_OnEngineEvent_阶段生命周期(t *testing.T) {
	subjects := []map[string]any{{"subject_id": "sub1", "kind": "team_member"}}
	node := "sub1:0"
	target := "skill-x"
	engine := &emittingEngine{
		events: []EngineEvent{
			{StageID: "parse", Kind: EngineEventStageStarted, Title: strPtr("任务解析")},
			{StageID: "parse", Kind: EngineEventOutputDelta, TextDelta: strPtr("解析中")},
			{StageID: "parse", Kind: EngineEventStageFinished, Status: strPtr("completed"), Summary: strPtr("完成")},
			{StageID: "reward", Kind: EngineEventReward, Reward: map[string]any{"dimensions": []any{map[string]any{"requirement": "correctness"}}}},
			{StageID: "cause", Kind: EngineEventRewardFailureCauses, RewardFailureCauses: []RewardFailureCause{{
				ID: "c1", Dimension: "correctness", Summary: "s", Suggestion: []string{"fix"},
				Evidence: []StepRef{{TraceID: mkTrace, SpanID: mkSpan, SubjectID: "sub1", NodeID: &node}},
			}}},
			{StageID: "judge", Kind: EngineEventEvolutionJudge, EvolutionJudge: []EvolutionJudge{{
				ID: "j1", Category: "skill", Summary: "s", Score: 0.9, Target: &target, Suggestion: []string{"do"},
				Evidence: []StepRef{{TraceID: mkTrace, SpanID: mkSpan, SubjectID: "sub1", NodeID: &node}},
			}}},
		},
		result: EngineResult{
			TrajectorySummary: "总结",
			Reward:            map[string]any{"dimensions": []any{map[string]any{"requirement": "correctness"}}},
			RewardFailureCauses: []RewardFailureCause{{
				ID: "c1", Dimension: "correctness", Summary: "s", Suggestion: []string{"fix"},
				Evidence: []StepRef{{TraceID: mkTrace, SpanID: mkSpan, SubjectID: "sub1", NodeID: &node}},
			}},
			EvolutionJudge: []EvolutionJudge{{
				ID: "j1", Category: "skill", Summary: "s", Score: 0.9, Target: &target, Suggestion: []string{"do"},
				Evidence: []StepRef{{TraceID: mkTrace, SpanID: mkSpan, SubjectID: "sub1", NodeID: &node}},
			}},
		},
	}
	service, push := newTestService(t, engine, subjects, singleRecordPages("sub1", 0, 100))
	record, err := service.Start(context.Background(), "sess-team", fullRequest())
	if err != nil {
		t.Fatal(err)
	}
	waitForFinish(t, service, "sess-team")
	got, err := service.GetRecord("sess-team", record.DiagnosisID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != DiagnosisStatusCompleted {
		t.Fatalf("终态 = %q", got.Status)
	}
	if got.TrajectorySummary == nil || *got.TrajectorySummary != "总结" {
		t.Error("轨迹摘要未落记录")
	}
	if len(got.Stages) != 1 {
		t.Fatalf("阶段数 = %d", len(got.Stages))
	}
	stage := got.Stages[0]
	if stage.Status != StageStatusCompleted || stage.Title != "任务解析" {
		t.Errorf("阶段终态漂移: %+v", stage)
	}
	if stage.Output != "解析中\n" {
		t.Errorf("输出增量应补换行: %q", stage.Output)
	}
	if stage.ElapsedMs == nil {
		t.Error("耗时应回填")
	}
	if len(got.RewardFailureCauses) != 1 || got.RewardFailureCauses[0].ID != "c1" {
		t.Errorf("失败原因表漂移: %+v", got.RewardFailureCauses)
	}
	if len(got.EvolutionJudge) != 1 || got.EvolutionJudge[0].ID != "j1" {
		t.Errorf("演化项表漂移: %+v", got.EvolutionJudge)
	}
	if got.ArtifactEvalApplied {
		t.Error("artifact_eval_applied 应保持 false")
	}
	if push.count() < 6 {
		t.Errorf("进度事件数 = %d", push.count())
	}
}

// TestService_OnEngineEvent_未知阶段事件丢弃 未开始阶段的 delta/finish 丢弃（service.py:562-563）
func TestService_OnEngineEvent_未知阶段事件丢弃(t *testing.T) {
	subjects := []map[string]any{{"subject_id": "sub1", "kind": "team_member"}}
	engine := &emittingEngine{
		events: []EngineEvent{
			{StageID: "ghost", Kind: EngineEventOutputDelta, TextDelta: strPtr("x")},
			{StageID: "ghost", Kind: EngineEventStageFinished, Status: strPtr("completed")},
		},
	}
	service, _ := newTestService(t, engine, subjects, singleRecordPages("sub1", 0, 100))
	record, err := service.Start(context.Background(), "sess-team", fullRequest())
	if err != nil {
		t.Fatal(err)
	}
	waitForFinish(t, service, "sess-team")
	got, _ := service.GetRecord("sess-team", record.DiagnosisID)
	if len(got.Stages) != 0 {
		t.Errorf("未开始阶段不应建档: %+v", got.Stages)
	}
}

// TestService_OnEngineEvent_跳过阶段 skipped 状态与 skip_reason（service.py:570-573）
func TestService_OnEngineEvent_跳过阶段(t *testing.T) {
	subjects := []map[string]any{{"subject_id": "sub1", "kind": "team_member"}}
	engine := &emittingEngine{
		events: []EngineEvent{
			{StageID: "s1", Kind: EngineEventStageStarted},
			{StageID: "s1", Kind: EngineEventStageFinished, Status: strPtr("skipped"), SkipReason: strPtr("no nodes")},
		},
	}
	service, _ := newTestService(t, engine, subjects, singleRecordPages("sub1", 0, 100))
	record, err := service.Start(context.Background(), "sess-team", fullRequest())
	if err != nil {
		t.Fatal(err)
	}
	waitForFinish(t, service, "sess-team")
	got, _ := service.GetRecord("sess-team", record.DiagnosisID)
	if got.Stages[0].Status != StageStatusSkipped || got.Stages[0].SkipReason == nil || *got.Stages[0].SkipReason != "no nodes" {
		t.Errorf("跳过阶段漂移: %+v", got.Stages[0])
	}
}

// TestService_EngineError_命名终态引擎 EngineError → failed 且记录错误（service.py:510-513）
func TestService_EngineError_命名终态引擎(t *testing.T) {
	subjects := []map[string]any{{"subject_id": "sub1", "kind": "team_member"}}
	engine := &emittingEngine{err: &EngineError{Code: "TASK_INCOMPLETE", Message: "empty node pool"}}
	service, _ := newTestService(t, engine, subjects, singleRecordPages("sub1", 0, 100))
	record, err := service.Start(context.Background(), "sess-team", fullRequest())
	if err != nil {
		t.Fatal(err)
	}
	waitForFinish(t, service, "sess-team")
	got, _ := service.GetRecord("sess-team", record.DiagnosisID)
	if got.Status != DiagnosisStatusFailed || got.Error == nil || got.Error.Code != "TASK_INCOMPLETE" {
		t.Errorf("命名终态漂移: %q %+v", got.Status, got.Error)
	}
}

// TestService_EngineError_意外错误 普通错误 → INTERNAL_ERROR（service.py:514-517）
func TestService_EngineError_意外错误(t *testing.T) {
	subjects := []map[string]any{{"subject_id": "sub1", "kind": "team_member"}}
	engine := &emittingEngine{err: errors.New("boom")}
	service, _ := newTestService(t, engine, subjects, singleRecordPages("sub1", 0, 100))
	record, err := service.Start(context.Background(), "sess-team", fullRequest())
	if err != nil {
		t.Fatal(err)
	}
	waitForFinish(t, service, "sess-team")
	got, _ := service.GetRecord("sess-team", record.DiagnosisID)
	if got.Error == nil || got.Error.Code != "INTERNAL_ERROR" || got.Error.Message != "boom" {
		t.Errorf("意外错误形态漂移: %+v", got.Error)
	}
}

// TestService_Cancel_MarkInterruptedOnLoad 无任务 running 记录 cancel → interrupted（service.py:724-730）
func TestService_Cancel_MarkInterruptedOnLoad(t *testing.T) {
	subjects := []map[string]any{{"subject_id": "sub1", "kind": "team_member"}}
	service, _ := newTestService(t, NewUnavailableEngine(), subjects, singleRecordPages("sub1", 0, 100))
	stale := fixtureRecord("dg_00000000000000aa", "sess-team", DiagnosisStatusRunning)
	stale.Input.ModeProfile = ModeProfileTeam
	if err := service.store.Save(stale); err != nil {
		t.Fatal(err)
	}
	got, err := service.Cancel("sess-team", "dg_00000000000000aa")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != DiagnosisStatusInterrupted || got.FinishedAt == nil {
		t.Errorf("无任务 running cancel 漂移: %+v", got)
	}
}

// ──────────────────────────── TTSE 触发 ────────────────────────────

// inferencePages 带用户输入与助手输出的推理页（供 TTSE 投影测试）
func inferencePages(subjectID string) map[string][]map[string]any {
	otlp := spanOTLP(mkTrace, mkSpan, "llm.chat", 0, 100, "")
	span := otlp["resourceSpans"].([]any)[0].(map[string]any)["scopeSpans"].([]any)[0].(map[string]any)["spans"].([]any)[0].(map[string]any)
	span["attributes"] = []any{
		map[string]any{"key": "gen_ai.operation.name", "value": map[string]any{"stringValue": "chat"}},
		map[string]any{"key": "gen_ai.input.messages", "value": map[string]any{"stringValue": `[{"role":"user","parts":[{"type":"text","content":"帮我修 bug"}]}]`}},
		map[string]any{"key": "gen_ai.output.messages", "value": map[string]any{"stringValue": `[{"role":"assistant","parts":[{"type":"text","content":"好的"}]}]`}},
	}
	return map[string][]map[string]any{
		subjectID: {map[string]any{
			"records":  []any{row(mkTrace, mkSpan, "committed", otlp)},
			"has_more": false,
		}},
	}
}

// TestService_TriggerTtse_全链 配置触发器：载荷构造/结果解析/重试语义（service.py:743-861）
func TestService_TriggerTtse_全链(t *testing.T) {
	subjects := []map[string]any{{"subject_id": "sub1", "kind": "team_member"}}
	pages := inferencePages("sub1")
	var triggerPayloads []map[string]any
	responseResults := map[string]any{
		"j1": map[string]any{"result": "triggered", "message": "ok"},
	}
	service, _ := newTestService(t, NewUnavailableEngine(), subjects, pages)
	// 注入触发器
	service.ttseTrigger = func(ctx context.Context, sessionID string, payloads []map[string]any) (bool, map[string]any, error) {
		triggerPayloads = payloads
		return true, map[string]any{"results": responseResults}, nil
	}
	record := fixtureRecord("dg_00000000000000bb", "sess-work", DiagnosisStatusCompleted)
	record.Input.ModeProfile = ModeProfileAgentWork
	record.Input.Scope = DiagnosisScope{Kind: ScopeKindFull}
	record.Input.ResolvedRanges = []SelectionRange{{SubjectID: "sub1", StartUnixNano: "0", EndUnixNano: "100"}}
	outcome := "success"
	record.EvolutionJudge = []EvolutionJudge{{
		ID: "j1", Category: "experience", Summary: "s", Outcome: &outcome,
		Evidence: []StepRef{{TraceID: mkTrace, SpanID: mkSpan, SubjectID: "sub1"}},
	}}
	if err := service.store.Save(record); err != nil {
		t.Fatal(err)
	}
	results, err := service.TriggerTtse(context.Background(), "sess-work", "dg_00000000000000bb", "j1")
	if err != nil {
		t.Fatal(err)
	}
	if results["j1"].Result != TtseTriggerOutcomeTriggered || results["j1"].Message == nil || *results["j1"].Message != "ok" {
		t.Fatalf("触发结果漂移: %+v", results["j1"])
	}
	if len(triggerPayloads) != 1 {
		t.Fatalf("载荷数 = %d", len(triggerPayloads))
	}
	if triggerPayloads[0]["id"] != "j1" || triggerPayloads[0]["outcome"] != "success" {
		t.Errorf("载荷字段漂移: %+v", triggerPayloads[0])
	}
	// 已触发的项不再触发：清空载荷记录二次调用
	triggerPayloads = nil
	results, err = service.TriggerTtse(context.Background(), "sess-work", "dg_00000000000000bb", "j1")
	if err != nil {
		t.Fatal(err)
	}
	if triggerPayloads != nil {
		t.Error("已触发项不应重复触发")
	}
	if results["j1"].Result != TtseTriggerOutcomeTriggered {
		t.Error("已触发结果应保留")
	}
}

// TestService_TriggerTtse_失败重试 上次失败可重试；透传码与未知码映射（service.py:836-861）
func TestService_TriggerTtse_失败重试(t *testing.T) {
	subjects := []map[string]any{{"subject_id": "sub1", "kind": "team_member"}}
	service, _ := newTestService(t, NewUnavailableEngine(), subjects, inferencePages("sub1"))
	record := fixtureRecord("dg_00000000000000cc", "sess-work", DiagnosisStatusCompleted)
	record.Input.ModeProfile = ModeProfileAgentWork
	record.Input.ResolvedRanges = []SelectionRange{{SubjectID: "sub1", StartUnixNano: "0", EndUnixNano: "100"}}
	outcome := "fail"
	record.EvolutionJudge = []EvolutionJudge{{
		ID: "j1", Category: "experience", Summary: "s", Outcome: &outcome,
		Evidence: []StepRef{{TraceID: mkTrace, SpanID: mkSpan, SubjectID: "sub1"}},
	}}
	if err := service.store.Save(record); err != nil {
		t.Fatal(err)
	}
	// 首次：TTSE_UNAVAILABLE 透传
	service.ttseTrigger = func(ctx context.Context, sessionID string, payloads []map[string]any) (bool, map[string]any, error) {
		return false, map[string]any{"code": "TTSE_UNAVAILABLE", "error": "pipeline down"}, nil
	}
	_, err := service.TriggerTtse(context.Background(), "sess-work", "dg_00000000000000cc", "j1")
	hostErr, ok := err.(*DiagnosisHostError)
	if !ok || hostErr.Code != "TTSE_UNAVAILABLE" || hostErr.Status != 409 {
		t.Fatalf("透传码漂移: %v", err)
	}
	// 未知 code → AGENT_UNAVAILABLE
	service.ttseTrigger = func(ctx context.Context, sessionID string, payloads []map[string]any) (bool, map[string]any, error) {
		return false, map[string]any{"code": "WEIRD", "error": "x"}, nil
	}
	_, err = service.TriggerTtse(context.Background(), "sess-work", "dg_00000000000000cc", "j1")
	if hostErr, ok := err.(*DiagnosisHostError); !ok || hostErr.Code != "AGENT_UNAVAILABLE" {
		t.Fatalf("未知码映射漂移: %v", err)
	}
	// 重试：改触发器为成功
	service.ttseTrigger = func(ctx context.Context, sessionID string, payloads []map[string]any) (bool, map[string]any, error) {
		return true, map[string]any{"results": map[string]any{"j1": map[string]any{"result": "triggered"}}}, nil
	}
	results, err := service.TriggerTtse(context.Background(), "sess-work", "dg_00000000000000cc", "j1")
	if err != nil {
		t.Fatal(err)
	}
	if results["j1"].Result != TtseTriggerOutcomeTriggered || results["j1"].Message == nil || *results["j1"].Message != "no result returned" {
		t.Fatalf("重试结果漂移: %+v", results["j1"])
	}
}

// TestService_TriggerTtse_未知判别ID BAD_REQUEST 400（service.py:784-789）
func TestService_TriggerTtse_未知判别ID(t *testing.T) {
	subjects := []map[string]any{{"subject_id": "sub1", "kind": "team_member"}}
	service, _ := newTestService(t, NewUnavailableEngine(), subjects, singleRecordPages("sub1", 0, 100))
	record := fixtureRecord("dg_00000000000000dd", "sess-work", DiagnosisStatusCompleted)
	record.Input.ModeProfile = ModeProfileAgentWork
	if err := service.store.Save(record); err != nil {
		t.Fatal(err)
	}
	_, err := service.TriggerTtse(context.Background(), "sess-work", "dg_00000000000000dd", "nope")
	if hostErr, ok := err.(*DiagnosisHostError); !ok || hostErr.Code != "BAD_REQUEST" || hostErr.Status != 400 {
		t.Fatalf("未知判别 ID 漂移: %v", err)
	}
}

// ──────────────────────────── TTSE 对话投影 ────────────────────────────

// TestBuildTtseConversation_投影 user/assistant/tool 消息形态（ttse_evidence.py:19-79）
func TestBuildTtseConversation_投影(t *testing.T) {
	// 推理 span：输入用户文本 + 输出带工具调用
	inferenceOTLP := spanOTLP(mkTrace, mkSpan, "llm.chat", 0, 100, "")
	inferenceSpan := inferenceOTLP["resourceSpans"].([]any)[0].(map[string]any)["scopeSpans"].([]any)[0].(map[string]any)["spans"].([]any)[0].(map[string]any)
	inferenceSpan["attributes"] = []any{
		map[string]any{"key": "gen_ai.operation.name", "value": map[string]any{"stringValue": "chat"}},
		map[string]any{"key": "gen_ai.input.messages", "value": map[string]any{"stringValue": `[{"role":"user","parts":[{"type":"text","content":"帮我修 bug"}]}]`}},
		map[string]any{"key": "gen_ai.output.messages", "value": map[string]any{"stringValue": `[{"role":"assistant","parts":[{"type":"tool_call","id":"call1","name":"fix","arguments":"{}"},{"type":"text","content":"好的"}]}]`}},
	}
	toolOTLP := spanOTLP(mkTrace, "0000000000000002", "tool.fix", 120, 200, mkSpan)
	toolSpan := toolOTLP["resourceSpans"].([]any)[0].(map[string]any)["scopeSpans"].([]any)[0].(map[string]any)["spans"].([]any)[0].(map[string]any)
	toolSpan["attributes"] = []any{
		map[string]any{"key": "gen_ai.tool.name", "value": map[string]any{"stringValue": "fix"}},
		map[string]any{"key": "gen_ai.tool.call.id", "value": map[string]any{"stringValue": "call1"}},
		map[string]any{"key": "gen_ai.tool.call.result", "value": map[string]any{"stringValue": "done"}},
	}
	snapshot := &TrajectorySnapshot{Subjects: []SubjectTrajectory{
		{SubjectID: "sub1", Records: []TrajectoryRecord{
			{TraceID: mkTrace, SpanID: mkSpan, StartNano: 0, EndNano: 100, OTLP: inferenceOTLP},
			{TraceID: mkTrace, SpanID: "0000000000000002", StartNano: 120, EndNano: 200, OTLP: toolOTLP},
		}},
	}}
	taskQuery, messages := BuildTtseConversation(snapshot, "sub1", 0, 300)
	if taskQuery != "帮我修 bug" {
		t.Fatalf("任务查询漂移: %q", taskQuery)
	}
	if len(messages) != 3 {
		t.Fatalf("消息数 = %d, want 3", len(messages))
	}
	if messages[0]["role"] != "user" || messages[0]["content"] != "帮我修 bug" {
		t.Errorf("用户消息漂移: %+v", messages[0])
	}
	assistant := messages[1]
	if assistant["role"] != "assistant" || assistant["content"] != "好的" {
		t.Errorf("助手消息漂移: %+v", assistant)
	}
	calls := assistant["tool_calls"].([]map[string]any)
	if len(calls) != 1 || calls[0]["id"] != "call1" || calls[0]["type"] != "function" {
		t.Errorf("工具调用投影漂移: %+v", calls)
	}
	toolMsg := messages[2]
	if toolMsg["role"] != "tool" || toolMsg["tool_call_id"] != "call1" || toolMsg["content"] != "done" || toolMsg["name"] != "fix" {
		t.Errorf("工具消息投影漂移: %+v", toolMsg)
	}
	// 空窗：全空
	taskQuery, messages = BuildTtseConversation(snapshot, "sub1", 999, 1000)
	if taskQuery != "" || len(messages) != 0 {
		t.Errorf("空窗漂移: %q %d", taskQuery, len(messages))
	}
}

// ──────────────────────────── 快照分页与链解析 ────────────────────────────

// seqRecord 构造带 @oj-seq 引用的记录信封
func seqRecord() map[string]any {
	otlp := spanOTLP(mkTrace, mkSpan, "llm.chat", 0, 10, "")
	span := otlp["resourceSpans"].([]any)[0].(map[string]any)["scopeSpans"].([]any)[0].(map[string]any)["spans"].([]any)[0].(map[string]any)
	span["attributes"] = []any{map[string]any{
		"key":   "long.attr",
		"value": map[string]any{"stringValue": "@oj-seq:head1"},
	}}
	r := row(mkTrace, mkSpan, "committed", otlp)
	r["sequences"] = map[string]any{"long.attr": map[string]any{"hash": "head1"}}
	return r
}

// TestLoadTrajectorySnapshot_分页与链解析 多页 + sequences 还原 + 游标推进（snapshot.py:303-332）
func TestLoadTrajectorySnapshot_分页与链解析(t *testing.T) {
	// 页 1 带 has_more + sequences 引用；页 2 终止
	longContent := "LONG"
	page1 := map[string]any{
		"records":             []any{seqRecord()},
		"has_more":            true,
		"next_since_revision": int64(1),
	}
	page2 := map[string]any{
		"records":  []any{},
		"has_more": false,
	}
	reader := &fakeReader{
		subjects: []map[string]any{{"subject_id": "sub1"}},
		pages:    map[string][]map[string]any{"sub1": {page1, page2}},
		resolved: map[string]any{
			"sequences": map[string]any{"head1": []any{"blob1"}},
			"blobs":     map[string]any{"blob1": longContent},
		},
	}
	snapshot, _, err := LoadTrajectorySnapshot(context.Background(), reader, "sess-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Subjects[0].Records) != 1 {
		t.Fatalf("记录数 = %d", len(snapshot.Subjects[0].Records))
	}
	// @oj-seq 已还原
	attr := snapshot.Subjects[0].Records[0].OTLP["resourceSpans"].([]any)[0].(map[string]any)["scopeSpans"].([]any)[0].(map[string]any)["spans"].([]any)[0].(map[string]any)["attributes"].([]any)[0].(map[string]any)
	if attr["value"].(map[string]any)["stringValue"] != "[LONG]" {
		t.Errorf("长内容未还原: %v", attr)
	}
}

// TestLoadTrajectorySnapshot_Monitor过滤_团队泳道 monitor 主体被过滤不装载
func TestLoadTrajectorySnapshot_Monitor过滤_团队泳道(t *testing.T) {
	reader := &fakeReader{
		subjects: []map[string]any{
			{"subject_id": "mon", "kind": "monitor"},
			{"subject_id": "member", "kind": "team_member"},
		},
		pages: map[string][]map[string]any{
			"mon":    {map[string]any{"records": []any{}, "has_more": false}},
			"member": {map[string]any{"records": []any{}, "has_more": false}},
		},
	}
	snapshot, _, err := LoadTrajectorySnapshot(context.Background(), reader, "sess-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Subjects) != 1 || snapshot.Subjects[0].SubjectID != "member" {
		t.Errorf("monitor 应被过滤: %+v", snapshot.Subjects)
	}
}

// ──────────────────────────── 规则扫描 ────────────────────────────

// TestScanRules_工具与Span错误 工具 [ERROR]: 前缀判定与 span_error（spans.py:318-332）
func TestScanRules_工具与Span错误(t *testing.T) {
	errMsg := "[ERROR]: something failed"
	toolFact := SpanFact{
		Ref:  StepRef{TraceID: mkTrace, SpanID: mkSpan, SubjectID: "sub1"},
		Name: "tool.fix", Kind: "tool", HasError: true,
		ToolName: strPtr("fix"), ToolResult: &errMsg,
	}
	findings := ScanRules([]SpanFact{toolFact})
	if len(findings) != 1 || findings[0].Code != "tool_error" {
		t.Fatalf("工具错误规则漂移: %+v", findings)
	}
	if !contains(findings[0].Message, "fix") || !contains(findings[0].Message, "something failed") {
		t.Errorf("消息内容漂移: %q", findings[0].Message)
	}
	spanFact := SpanFact{
		Ref:  StepRef{TraceID: mkTrace, SpanID: "0000000000000009", SubjectID: "sub1"},
		Name: "llm.chat", Kind: "inference", HasError: true,
		StatusMessage: strPtr("timeout"),
	}
	findings = ScanRules([]SpanFact{spanFact})
	if len(findings) != 1 || findings[0].Code != "span_error" {
		t.Fatalf("span 错误规则漂移: %+v", findings)
	}
}

// TestSpansFromRecord_分类与抽取 推理/工具分类与字段抽取（spans.py:229-315）
func TestSpansFromRecord_分类与抽取(t *testing.T) {
	inferenceOTLP := spanOTLP(mkTrace, mkSpan, "llm.chat", 0, 100, "")
	inferenceSpan := inferenceOTLP["resourceSpans"].([]any)[0].(map[string]any)["scopeSpans"].([]any)[0].(map[string]any)["spans"].([]any)[0].(map[string]any)
	inferenceSpan["status"] = map[string]any{"code": int64(2), "message": "boom"}
	inferenceSpan["attributes"] = []any{
		map[string]any{"key": "gen_ai.operation.name", "value": map[string]any{"stringValue": "chat"}},
		map[string]any{"key": "openjiuwen.turn.number", "value": map[string]any{"intValue": "3"}},
		map[string]any{"key": "gen_ai.output.messages", "value": map[string]any{"stringValue": `[{"role":"assistant","parts":[{"type":"text","content":"回复"},{"type":"tool_call","id":"c1","name":"t","arguments":"{}"}]}]`}},
	}
	envelope := map[string]any{"trace_id": mkTrace, "span_id": mkSpan, "lifecycle": "committed"}
	facts := SpansFromRecord(envelope, inferenceOTLP, "sub1")
	if len(facts) != 1 {
		t.Fatalf("事实数 = %d", len(facts))
	}
	fact := facts[0]
	if fact.Kind != "inference" || !fact.HasError {
		t.Errorf("分类/错误漂移: %+v", fact)
	}
	if fact.StatusMessage == nil || *fact.StatusMessage != "boom" {
		t.Errorf("状态消息漂移: %+v", fact.StatusMessage)
	}
	if fact.TurnNumber == nil || *fact.TurnNumber != 3 {
		t.Errorf("轮次号漂移: %+v", fact.TurnNumber)
	}
	if fact.OutputText == nil || *fact.OutputText != "回复" {
		t.Errorf("输出文本漂移: %+v", fact.OutputText)
	}
	if len(fact.OutputToolCalls) != 1 || fact.OutputToolCalls[0].CallID != "c1" {
		t.Errorf("工具调用抽取漂移: %+v", fact.OutputToolCalls)
	}
	// 非法标识跳过
	facts = SpansFromRecord(envelope, spanOTLP("BAD", mkSpan, "x", 0, 1, ""), "sub1")
	if len(facts) != 0 {
		t.Error("非法标识应跳过")
	}
}

// TestSpanInterval 区间聚合
func TestSpanInterval(t *testing.T) {
	start, end := SpanInterval([]SpanFact{
		{StartNano: 10, EndNano: 20},
		{StartNano: 5, EndNano: 40},
	})
	if start != 5 || end != 40 {
		t.Errorf("区间 = %d..%d", start, end)
	}
}

// contains 子串判定
func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}

// 编译期引用避免 unused
var (
	_ = fmt.Sprintf
	_ = sync.Mutex{}
	_ = errors.New
)
