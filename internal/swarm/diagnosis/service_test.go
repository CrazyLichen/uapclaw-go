package diagnosis

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// ──────────────────────────── 测试桩 ────────────────────────────

// fakeMetaLoader 会话元数据装载桩
type fakeMetaLoader struct {
	mu    sync.Mutex
	meta  map[string]map[string]any
	errOn map[string]bool
}

func newFakeMetaLoader(entries map[string]map[string]any) *fakeMetaLoader {
	return &fakeMetaLoader{meta: entries, errOn: map[string]bool{}}
}

func (f *fakeMetaLoader) MetadataLoader(sessionID string) (map[string]any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.errOn[sessionID] {
		return nil, errors.New("lookup failed")
	}
	meta, ok := f.meta[sessionID]
	if !ok {
		return nil, nil
	}
	return meta, nil
}

// recordingPush 记录推送事件
type recordingPush struct {
	mu     sync.Mutex
	events []string
}

func (r *recordingPush) Push(ctx context.Context, sessionID string, event string, payload map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
	return nil
}

func (r *recordingPush) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.events)
}

// newTestService 构造测试服务（团队会话元数据 + 固定 reader + 桩引擎）
func newTestService(t *testing.T, engine DiagnosisEngine, subjects []map[string]any, pages map[string][]map[string]any) (*DiagnosisService, *recordingPush) {
	t.Helper()
	store := NewDiagnosisStore(fixedDir(t))
	push := &recordingPush{}
	reader := &fakeReader{subjects: subjects, pages: pages}
	service := NewDiagnosisService(
		store,
		func() SubjectReader { return reader },
		push.Push,
		func(sessionID string) bool { return false },
		newFakeMetaLoader(map[string]map[string]any{
			"sess-team": {"mode": "team", "team_name": "dev-team"},
			"sess-work": {"mode": "agent.work.normal"},
			"sess-code": {"mode": "agent.code"},
			"sess-bad":  {"mode": "workflow"},
		}).MetadataLoader,
		engine,
		func(ctx context.Context, sessionID string, teamName string) (*ResolvedDiagnosisModel, error) {
			return &ResolvedDiagnosisModel{Info: ModelInfo{Type: "stub", ID: "m1"}}, nil
		},
		nil,
		func() bool { return true },
	)
	return service, push
}

// singleRecordPages 单主体单页（一条完结 span）
func singleRecordPages(subjectID string, start, end int64) map[string][]map[string]any {
	trace := "0123456789abcdef0123456789abcdef"
	spanID := "0000000000000001"
	return map[string][]map[string]any{
		subjectID: {map[string]any{
			"records":  []any{row(trace, spanID, "committed", spanOTLP(trace, spanID, "llm.chat", start, end, ""))},
			"has_more": false,
		}},
	}
}

// fullRequest full scope 请求
func fullRequest() DiagnosisRunRequest {
	return DiagnosisRunRequest{Scope: DiagnosisScope{Kind: ScopeKindFull}, Locale: LocaleZh}
}

// waitForFinish 等待运行态退出
func waitForFinish(t *testing.T, service *DiagnosisService, sessionID string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		service.mu.Lock()
		_, running := service.running[sessionID]
		service.mu.Unlock()
		if !running {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("诊断未在时限内结束")
}

// ──────────────────────────── DeriveModeProfile ────────────────────────────

// TestDeriveModeProfile_三档 team/agent.work/agent.code 与不支持模式（service.py:123-154）
func TestDeriveModeProfile_三档(t *testing.T) {
	ctx, err := DeriveModeProfile(map[string]any{"mode": "team", "team_name": "dev"})
	if err != nil || ctx.ModeProfile != ModeProfileTeam || ctx.TeamName == nil || *ctx.TeamName != "dev" {
		t.Fatalf("team 档漂移: %+v %v", ctx, err)
	}
	ctx, err = DeriveModeProfile(map[string]any{"mode": "agent.work.normal"})
	if err != nil || ctx.ModeProfile != ModeProfileAgentWork || ctx.TeamName != nil {
		t.Fatalf("agent.work 档漂移: %+v %v", ctx, err)
	}
	ctx, err = DeriveModeProfile(map[string]any{"mode": "agent.code.normal"})
	if err != nil || ctx.ModeProfile != ModeProfileAgentCode {
		t.Fatalf("agent.code 档漂移: %+v %v", ctx, err)
	}
	// legacy 简写 "agent" 不在单 agent canonical 集合内 → 不支持（对齐 Python）
	if _, err := DeriveModeProfile(map[string]any{"mode": "agent"}); err == nil {
		t.Fatal("legacy agent 串应不支持")
	}
	if _, err := DeriveModeProfile(map[string]any{"mode": "workflow"}); err == nil {
		t.Fatal("不支持模式应报错")
	} else {
		hostErr := err.(*DiagnosisHostError)
		if hostErr.Code != "UNSUPPORTED_SESSION_MODE" || hostErr.Status != 403 {
			t.Errorf("错误形态漂移: %v", hostErr)
		}
	}
	if _, err := DeriveModeProfile(map[string]any{}); err == nil {
		t.Fatal("缺 mode 应报错")
	}
	// team 模式无 team_name → 不支持
	if _, err := DeriveModeProfile(map[string]any{"mode": "team"}); err == nil {
		t.Fatal("team 无名应报错")
	}
	// 单 agent 带 team_name → 不支持
	if _, err := DeriveModeProfile(map[string]any{"mode": "agent", "team_name": "x"}); err == nil {
		t.Fatal("单 agent 带团队名应报错")
	}
}

// ──────────────────────────── 过滤函数 ────────────────────────────

// TestFilterRewardFailureCauses 维度门/scope 门/单主体门/建议门（service.py:195-221）
func TestFilterRewardFailureCauses(t *testing.T) {
	trace := "0123456789abcdef0123456789abcdef"
	node := "sub1:0"
	ref := StepRef{TraceID: trace, SpanID: "0000000000000001", SubjectID: "sub1", NodeID: &node}
	snapshot := &TrajectorySnapshot{Subjects: []SubjectTrajectory{
		{SubjectID: "sub1", Records: []TrajectoryRecord{{TraceID: trace, SpanID: "0000000000000001", StartNano: 0, EndNano: 100}}},
	}}
	index := BuildScopeIndex(snapshot, []SubjectRange{{SubjectID: "sub1", StartNano: 0, EndNano: 100}})
	reward := map[string]any{"dimensions": []any{map[string]any{"requirement": "correctness"}}}

	kept := FilterRewardFailureCauses([]RewardFailureCause{{
		ID: "c1", Dimension: "correctness", Summary: "s",
		Evidence: []StepRef{ref}, Suggestion: []string{"fix it"},
	}}, index, reward)
	if len(kept) != 1 {
		t.Fatalf("合法原因应保留: %d", len(kept))
	}
	// 维度不在 reward → 丢弃
	kept = FilterRewardFailureCauses([]RewardFailureCause{{
		ID: "c2", Dimension: "other", Summary: "s",
		Evidence: []StepRef{ref}, Suggestion: []string{"fix it"},
	}}, index, reward)
	if len(kept) != 0 {
		t.Fatal("维度不在 reward 应丢弃")
	}
	// 无 reward → 维度门不生效
	kept = FilterRewardFailureCauses([]RewardFailureCause{{
		ID: "c2", Dimension: "other", Summary: "s",
		Evidence: []StepRef{ref}, Suggestion: []string{"fix it"},
	}}, index, nil)
	if len(kept) != 1 {
		t.Fatal("无 reward 时维度门不生效")
	}
	// 空建议 → 丢弃
	kept = FilterRewardFailureCauses([]RewardFailureCause{{
		ID: "c3", Dimension: "correctness", Summary: "s",
		Evidence: []StepRef{ref}, Suggestion: []string{"  "},
	}}, index, reward)
	if len(kept) != 0 {
		t.Fatal("空建议应丢弃")
	}
	// 域外引用 → 丢弃
	badRef := StepRef{TraceID: trace, SpanID: "0000000000000099", SubjectID: "sub1", NodeID: &node}
	kept = FilterRewardFailureCauses([]RewardFailureCause{{
		ID: "c4", Dimension: "correctness", Summary: "s",
		Evidence: []StepRef{badRef}, Suggestion: []string{"fix"},
	}}, index, reward)
	if len(kept) != 0 {
		t.Fatal("域外引用应丢弃")
	}
}

// TestFilterEvolutionJudge skill 可跨主体/experience 单主体且唯一（service.py:224-259）
func TestFilterEvolutionJudge(t *testing.T) {
	trace := "0123456789abcdef0123456789abcdef"
	node := "sub1:0"
	ref := StepRef{TraceID: trace, SpanID: "0000000000000001", SubjectID: "sub1", NodeID: &node}
	snapshot := &TrajectorySnapshot{Subjects: []SubjectTrajectory{
		{SubjectID: "sub1", Records: []TrajectoryRecord{{TraceID: trace, SpanID: "0000000000000001", StartNano: 0, EndNano: 100}}},
	}}
	index := BuildScopeIndex(snapshot, []SubjectRange{{SubjectID: "sub1", StartNano: 0, EndNano: 100}})
	target := "skill-x"
	outcome := "success"

	// agent.work 允许 skill+experience
	judges := []EvolutionJudge{
		{ID: "j1", Category: "skill", Summary: "s", Evidence: []StepRef{ref}, Suggestion: []string{"do"}, Score: 0.8, Target: &target},
		{ID: "j2", Category: "experience", Summary: "s", Evidence: []StepRef{ref}, Outcome: &outcome},
	}
	kept := FilterEvolutionJudge(judges, index, ModeProfileAgentWork)
	if len(kept) != 2 {
		t.Fatalf("agent.work 应保留两条: %d", len(kept))
	}
	// team 只允许 skill
	kept = FilterEvolutionJudge(judges, index, ModeProfileTeam)
	if len(kept) != 1 || kept[0].Category != "skill" {
		t.Fatalf("team 应只留 skill: %d", len(kept))
	}
	// agent.code 全拒
	kept = FilterEvolutionJudge(judges, index, ModeProfileAgentCode)
	if len(kept) != 0 {
		t.Fatalf("agent.code 应全拒: %d", len(kept))
	}
	// experience 第二条丢弃
	experience2 := EvolutionJudge{ID: "j3", Category: "experience", Summary: "s", Evidence: []StepRef{ref}, Outcome: &outcome}
	kept = FilterEvolutionJudge([]EvolutionJudge{judges[1], experience2}, index, ModeProfileAgentWork)
	if len(kept) != 1 || kept[0].ID != "j2" {
		t.Fatalf("experience 只留首条: %d", len(kept))
	}
	// skill 缺 target 丢弃
	noTarget := EvolutionJudge{ID: "j4", Category: "skill", Summary: "s", Evidence: []StepRef{ref}, Suggestion: []string{"do"}, Score: 0.8}
	kept = FilterEvolutionJudge([]EvolutionJudge{noTarget}, index, ModeProfileAgentWork)
	if len(kept) != 0 {
		t.Fatal("skill 缺 target 应丢弃")
	}
	// experience 缺 outcome 丢弃
	noOutcome := EvolutionJudge{ID: "j5", Category: "experience", Summary: "s", Evidence: []StepRef{ref}}
	kept = FilterEvolutionJudge([]EvolutionJudge{noOutcome}, index, ModeProfileAgentWork)
	if len(kept) != 0 {
		t.Fatal("experience 缺 outcome 应丢弃")
	}
}

// TestFilterEngineResult_无Reward清空失败原因表（service.py:262-287）
func TestFilterEngineResult_无Reward清空失败原因表(t *testing.T) {
	trace := "0123456789abcdef0123456789abcdef"
	node := "sub1:0"
	ref := StepRef{TraceID: trace, SpanID: "0000000000000001", SubjectID: "sub1", NodeID: &node}
	snapshot := &TrajectorySnapshot{Subjects: []SubjectTrajectory{
		{SubjectID: "sub1", Records: []TrajectoryRecord{{TraceID: trace, SpanID: "0000000000000001", StartNano: 0, EndNano: 100}}},
	}}
	index := BuildScopeIndex(snapshot, []SubjectRange{{SubjectID: "sub1", StartNano: 0, EndNano: 100}})
	result := FilterEngineResult(EngineResult{
		RewardFailureCauses: []RewardFailureCause{{ID: "c", Dimension: "d", Summary: "s", Evidence: []StepRef{ref}, Suggestion: []string{"x"}}},
		Reward:              nil,
	}, index, ModeProfileTeam)
	if len(result.RewardFailureCauses) != 0 {
		t.Fatal("无 reward 应清空失败原因表")
	}
}

// ──────────────────────────── 生命周期 ────────────────────────────

// TestService_Start_单飞行约束 同会话并发第二次 start 报 409（service.py:394-400）
func TestService_Start_单飞行约束(t *testing.T) {
	// 阻塞引擎：emit 挂起直到放行
	release := make(chan struct{})
	blockingEngine := &manualEngine{onRun: func(ctx context.Context) {
		<-release
	}}
	subjects := []map[string]any{{"subject_id": "sub1", "kind": "team_member"}}
	service, _ := newTestService(t, blockingEngine, subjects, singleRecordPages("sub1", 0, 100))

	_, err := service.Start(context.Background(), "sess-team", fullRequest())
	if err != nil {
		t.Fatalf("首次 start 失败: %v", err)
	}
	_, err = service.Start(context.Background(), "sess-team", fullRequest())
	if err == nil {
		t.Fatal("第二次 start 应报 DIAGNOSIS_ALREADY_RUNNING")
	}
	if hostErr, ok := err.(*DiagnosisHostError); !ok || hostErr.Code != "DIAGNOSIS_ALREADY_RUNNING" || hostErr.Status != 409 {
		t.Fatalf("错误形态漂移: %v", err)
	}
	close(release)
	waitForFinish(t, service, "sess-team")
}

// TestService_Start_桩引擎终态 桩 ENGINE_UNAVAILABLE → 记录 failed 且错误在案（D-22.9-1）
func TestService_Start_桩引擎终态(t *testing.T) {
	subjects := []map[string]any{{"subject_id": "sub1", "kind": "team_member"}}
	service, push := newTestService(t, NewUnavailableEngine(), subjects, singleRecordPages("sub1", 0, 100))
	record, err := service.Start(context.Background(), "sess-team", fullRequest())
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if record.Status != DiagnosisStatusRunning {
		t.Fatalf("初始状态 = %q, want running", record.Status)
	}
	waitForFinish(t, service, "sess-team")
	got, err := service.GetRecord("sess-team", record.DiagnosisID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != DiagnosisStatusFailed {
		t.Errorf("终态 = %q, want failed", got.Status)
	}
	if got.Error == nil || got.Error.Code != "ENGINE_UNAVAILABLE" {
		t.Errorf("错误体漂移: %+v", got.Error)
	}
	// running 阶段收尾转 failed
	for _, stage := range got.Stages {
		if stage.Status == StageStatusRunning {
			t.Error("终态记录不应残留 running 阶段")
		}
	}
	if push.count() < 1 {
		t.Error("应推送状态事件")
	}
}

// TestService_CheckAccess_开关与错误形态 FEATURE_DISABLED/NOT_FOUND/BAD_REQUEST（service.py:328-346）
func TestService_CheckAccess_开关与错误形态(t *testing.T) {
	subjects := []map[string]any{{"subject_id": "sub1", "kind": "team_member"}}
	service, _ := newTestService(t, NewUnavailableEngine(), subjects, singleRecordPages("sub1", 0, 100))

	_, err := service.CheckAccess("sess-missing")
	if hostErr, ok := err.(*DiagnosisHostError); !ok || hostErr.Code != "SESSION_NOT_FOUND" {
		t.Fatalf("缺失会话错误漂移: %v", err)
	}
	if _, err := service.CheckAccess(" bad-id "); err == nil {
		t.Fatal("带空白 session_id 应报 BAD_REQUEST")
	}
	if _, err := service.CheckAccess("sess-bad"); err == nil {
		t.Fatal("不支持模式应报错")
	}
}

// TestService_CancelDelete_状态机 cancel running / delete running 拒绝 / delete 完结（service.py:714-739）
func TestService_CancelDelete_状态机(t *testing.T) {
	release := make(chan struct{})
	subjects := []map[string]any{{"subject_id": "sub1", "kind": "team_member"}}
	service, _ := newTestService(t, &manualEngine{onRun: func(ctx context.Context) { <-release }}, subjects, singleRecordPages("sub1", 0, 100))
	record, err := service.Start(context.Background(), "sess-team", fullRequest())
	if err != nil {
		t.Fatal(err)
	}
	// delete running → 409
	if err := service.Delete("sess-team", record.DiagnosisID); err == nil {
		t.Fatal("删除运行中应拒绝")
	} else if hostErr, ok := err.(*DiagnosisHostError); !ok || hostErr.Code != "DIAGNOSIS_RUNNING" {
		t.Fatalf("错误码漂移: %v", err)
	}
	// cancel → cancelled 终态
	cancelled, err := service.Cancel("sess-team", record.DiagnosisID)
	if err != nil {
		t.Fatal(err)
	}
	close(release)
	waitForFinish(t, service, "sess-team")
	// cancel 返回的记录在等待期可能仍为 running；终态以完成态为准
	got, _ := service.GetRecord("sess-team", record.DiagnosisID)
	if cancelled.Status != DiagnosisStatusCancelled && got.Status != DiagnosisStatusCancelled {
		t.Errorf("cancel 终态漂移: %q / %q", cancelled.Status, got.Status)
	}
	// delete 终态 → 成功
	if err := service.Delete("sess-team", record.DiagnosisID); err != nil {
		t.Fatalf("删除完结记录失败: %v", err)
	}
	// 再 delete → NOT_FOUND
	if err := service.Delete("sess-team", record.DiagnosisID); err == nil {
		t.Fatal("重复删除应 NOT_FOUND")
	}
}

// TestService_ListSummaries_活体合并 运行中记录并入摘要列表（service.py:350-361）
func TestService_ListSummaries_活体合并(t *testing.T) {
	release := make(chan struct{})
	subjects := []map[string]any{{"subject_id": "sub1", "kind": "team_member"}}
	service, _ := newTestService(t, &manualEngine{onRun: func(ctx context.Context) { <-release }}, subjects, singleRecordPages("sub1", 0, 100))
	record, err := service.Start(context.Background(), "sess-team", fullRequest())
	if err != nil {
		t.Fatal(err)
	}
	summaries, err := service.ListSummaries("sess-team")
	if err != nil {
		t.Fatal(err)
	}
	if len(summaries) != 1 || summaries[0].DiagnosisID != record.DiagnosisID {
		t.Fatalf("活体摘要未合并: %+v", summaries)
	}
	close(release)
	waitForFinish(t, service, "sess-team")
}

// TestService_Shutdown_标记Interrupted shutdown 时取消的运行记录转 interrupted（service.py:865-876）
func TestService_Shutdown_标记Interrupted(t *testing.T) {
	release := make(chan struct{})
	subjects := []map[string]any{{"subject_id": "sub1", "kind": "team_member"}}
	service, _ := newTestService(t, &manualEngine{onRun: func(ctx context.Context) { <-release }}, subjects, singleRecordPages("sub1", 0, 100))
	record, err := service.Start(context.Background(), "sess-team", fullRequest())
	if err != nil {
		t.Fatal(err)
	}
	service.Shutdown()
	close(release)
	waitForFinish(t, service, "sess-team")
	got, _ := service.GetRecord("sess-team", record.DiagnosisID)
	if got.Status != DiagnosisStatusInterrupted {
		t.Errorf("shutdown 终态 = %q, want interrupted", got.Status)
	}
}

// TestService_Finish_轮询读与finish并发 finishing 标志读写竞态回归（CI -race 实测：
// load 读 running.finishing 与 finish 置 state.finishing=true 并发，诊断单元测试包红）。
// 让 GetRecord 轮询与 finish 收尾重叠，-race 下必须零告警。
func TestService_Finish_轮询读与finish并发(t *testing.T) {
	release := make(chan struct{})
	subjects := []map[string]any{{"subject_id": "sub1", "kind": "team_member"}}
	service, _ := newTestService(t, &manualEngine{onRun: func(ctx context.Context) { <-release }}, subjects, singleRecordPages("sub1", 0, 100))
	record, err := service.Start(context.Background(), "sess-team", fullRequest())
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				_, _ = service.GetRecord("sess-team", record.DiagnosisID)
			}
		}
	}()
	time.Sleep(2 * time.Millisecond)
	close(release)
	waitForFinish(t, service, "sess-team")
	close(stop)
	<-done
}

// TestService_Prepare_快照读失败上抛 读失败转 INTERNAL_ERROR 500（service.py:430-432）
func TestService_Prepare_快照读失败上抛(t *testing.T) {
	store := NewDiagnosisStore(fixedDir(t))
	push := &recordingPush{}
	service := NewDiagnosisService(
		store,
		func() SubjectReader { return &fakeReader{listErr: errors.New("db down")} },
		push.Push,
		func(string) bool { return false },
		newFakeMetaLoader(map[string]map[string]any{"sess-team": {"mode": "team", "team_name": "d"}}).MetadataLoader,
		NewUnavailableEngine(),
		func(ctx context.Context, sessionID, teamName string) (*ResolvedDiagnosisModel, error) {
			return &ResolvedDiagnosisModel{Info: ModelInfo{}}, nil
		},
		nil, func() bool { return true },
	)
	_, err := service.Start(context.Background(), "sess-team", fullRequest())
	hostErr, ok := err.(*DiagnosisHostError)
	if !ok || hostErr.Code != "INTERNAL_ERROR" || hostErr.Status != 500 {
		t.Fatalf("读失败错误形态漂移: %v", err)
	}
}

// TestService_TtseTrigger_桩下AGENT_UNAVAILABLE ttseTrigger 未配置时 502（service.py:802-803）
func TestService_TtseTrigger_桩下AGENT_UNAVAILABLE(t *testing.T) {
	subjects := []map[string]any{{"subject_id": "sub1", "kind": "team_member"}}
	service, _ := newTestService(t, NewUnavailableEngine(), subjects, singleRecordPages("sub1", 0, 100))
	// 需要一条 completed 记录 + experience 演化项：先制造一条
	record := fixtureRecord("dg_0000000000000001", "sess-work", DiagnosisStatusCompleted)
	outcome := "success"
	record.Input.ModeProfile = ModeProfileAgentWork
	record.EvolutionJudge = []EvolutionJudge{{ID: "j1", Category: "experience", Outcome: &outcome}}
	if err := service.store.Save(record); err != nil {
		t.Fatal(err)
	}
	_, err := service.TriggerTtse(context.Background(), "sess-work", "dg_0000000000000001", "j1")
	hostErr, ok := err.(*DiagnosisHostError)
	if !ok || hostErr.Code != "AGENT_UNAVAILABLE" || hostErr.Status != 502 {
		t.Fatalf("TTSE 未配置错误形态漂移: %v", err)
	}
}

// TestService_TtseTrigger_模式与状态门 team 会话不支持 / 未完成拒绝（service.py:772-775）
func TestService_TtseTrigger_模式与状态门(t *testing.T) {
	subjects := []map[string]any{{"subject_id": "sub1", "kind": "team_member"}}
	service, _ := newTestService(t, NewUnavailableEngine(), subjects, singleRecordPages("sub1", 0, 100))
	running := fixtureRecord("dg_0000000000000002", "sess-work", DiagnosisStatusRunning)
	running.Input.ModeProfile = ModeProfileAgentWork
	if err := service.store.Save(running); err != nil {
		t.Fatal(err)
	}
	_, err := service.TriggerTtse(context.Background(), "sess-work", "dg_0000000000000002", "j1")
	if hostErr, ok := err.(*DiagnosisHostError); !ok || hostErr.Code != "DIAGNOSIS_NOT_COMPLETED" {
		t.Fatalf("未完成门漂移: %v", err)
	}
	teamRecord := fixtureRecord("dg_0000000000000003", "sess-team", DiagnosisStatusCompleted)
	teamRecord.Input.ModeProfile = ModeProfileTeam
	if err := service.store.Save(teamRecord); err != nil {
		t.Fatal(err)
	}
	_, err = service.TriggerTtse(context.Background(), "sess-team", "dg_0000000000000003", "j1")
	if hostErr, ok := err.(*DiagnosisHostError); !ok || hostErr.Code != "TTSE_NOT_SUPPORTED" {
		t.Fatalf("team 模式门漂移: %v", err)
	}
}

// TestService_Start_FullScopeBusy 全量诊断要求空闲会话（service.py:401-406）
func TestService_Start_FullScopeBusy(t *testing.T) {
	store := NewDiagnosisStore(fixedDir(t))
	push := &recordingPush{}
	service := NewDiagnosisService(
		store,
		func() SubjectReader { return &fakeReader{} },
		push.Push,
		func(string) bool { return true },
		newFakeMetaLoader(map[string]map[string]any{"sess-team": {"mode": "team", "team_name": "d"}}).MetadataLoader,
		NewUnavailableEngine(),
		func(ctx context.Context, sessionID, teamName string) (*ResolvedDiagnosisModel, error) {
			return &ResolvedDiagnosisModel{Info: ModelInfo{}}, nil
		},
		nil, func() bool { return true },
	)
	_, err := service.Start(context.Background(), "sess-team", fullRequest())
	if hostErr, ok := err.(*DiagnosisHostError); !ok || hostErr.Code != "FULL_SCOPE_WHILE_BUSY" || hostErr.Status != 409 {
		t.Fatalf("忙碌门错误形态漂移: %v", err)
	}
}

// TestService_构造清扫Interrupted 构造时把遗留 running 回写 interrupted（service.py:319-324）
func TestService_构造清扫Interrupted(t *testing.T) {
	dir := t.TempDir()
	dirFunc := func() string { return dir }
	store := NewDiagnosisStore(dirFunc)
	stale := fixtureRecord("dg_0000000000000001", "sess-ok-1", DiagnosisStatusRunning)
	if err := store.Save(stale); err != nil {
		t.Fatal(err)
	}
	NewDiagnosisService(store, func() SubjectReader { return &fakeReader{} }, nil,
		func(string) bool { return false },
		newFakeMetaLoader(nil).MetadataLoader,
		NewUnavailableEngine(),
		func(ctx context.Context, sessionID, teamName string) (*ResolvedDiagnosisModel, error) {
			return &ResolvedDiagnosisModel{Info: ModelInfo{}}, nil
		},
		nil, nil)
	got, _ := store.Load("sess-ok-1", "dg_0000000000000001")
	if got == nil || got.Status != DiagnosisStatusInterrupted {
		t.Fatalf("遗留记录未清扫: %+v", got)
	}
}

// TestDeepCopyRecord_隔离 深拷贝与原对象互不影响
func TestDeepCopyRecord_隔离(t *testing.T) {
	record := fixtureRecord("dg_0000000000000001", "sess-ok-1", DiagnosisStatusRunning)
	record.Stages = []DiagnosisStage{{StageID: "s1"}}
	copied := deepCopyRecord(record)
	copied.Stages[0].StageID = "changed"
	if record.Stages[0].StageID != "s1" {
		t.Error("深拷贝未隔离")
	}
}

// TestPayloadMap_编码 无字段丢失
func TestPayloadMap_编码(t *testing.T) {
	event := DiagnosisProgressEvent{SessionID: "s", DiagnosisID: "d", Seq: 1, StageID: "st", Kind: DiagnosisProgressReward}
	payload := payloadMap(event)
	if payload["session_id"] != "s" || payload["kind"] != "reward" {
		t.Errorf("载荷编码漂移: %v", payload)
	}
	if _, ok := payload["reward"]; ok {
		t.Error("nil 字段不应出现（exclude_none）")
	}
}

// TestExcerptText 截断语义
func TestExcerptText(t *testing.T) {
	long := strings.Repeat("a", 300)
	got := excerptText(&long, 200)
	if len(got) != 203 || !strings.HasSuffix(got, "...") {
		t.Errorf("截断形态漂移: len=%d", len(got))
	}
	empty := ""
	if excerptText(&empty, 200) != "" {
		t.Error("空文本应空")
	}
	if excerptText(nil, 200) != "" {
		t.Error("nil 应空")
	}
}

// manualEngine 手控引擎：onRun 回调在 Run 内执行（用于阻塞生命周期）
type manualEngine struct {
	onRun func(ctx context.Context)
}

func (m *manualEngine) Run(ctx context.Context, inputs EngineInputs, emit EmitFn) (EngineResult, error) {
	m.onRun(ctx)
	return EngineResult{}, &EngineError{Code: "TASK_INCOMPLETE", Message: "manual"}
}

// 编译期检查：ensure strings/time imports used
var (
	_ = strings.Contains
	_ = time.Second
)
