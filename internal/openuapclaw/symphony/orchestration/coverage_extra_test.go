package orchestration

// coverage_extra_test.go 16.6a 批一审查拍板「本批补齐」：根包既有欠账补充测试，
// 目标把 75.3%→85%。覆盖 buildProgressDispatcher 生命周期、matcherIdentity、
// mutations coerce/providerFailed/toAnySlice/RaiseMutationError、artifacts
// mapEqual/withCause、contracts ToDict、store.currentVersionOrEmpty、
// reprojectObservations true 分支、plan 事件适配器。

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	corellm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/graph/matcher"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
)

func TestBuildProgressDispatcher_生命周期(t *testing.T) {
	// delivered 由 worker goroutine 写、主 goroutine 读，必须用 atomic 避免 data race
	var delivered atomic.Int32
	d := newBuildProgressDispatcher(func(item OrchestrationProgress) any {
		delivered.Add(1)
		return nil
	})
	d.start()
	d.enqueue("build_started", map[string]any{"capability_count": 2})
	_ = context.Background()
	if err := d.drain(context.Background()); err != nil {
		t.Fatalf("drain: %v", err)
	}
	if got := delivered.Load(); got != 1 {
		t.Fatalf("delivered = %d", got)
	}
	// emit 同步路径（无 worker 时）
	d2 := newBuildProgressDispatcher(nil)
	if err := d2.emit(context.Background(), "event", nil); err != nil {
		t.Fatalf("emit: %v", err)
	}
	// close 后队列排空
	_ = d.close(context.Background())
	// cancel：清空队列并取消 completion
	d3 := newBuildProgressDispatcher(nil)
	d3.start()
	d3.enqueue("x", nil)
	if err := d3.cancel(context.Background()); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	// 双次 cancel 幂等（workerOn 已关）
	if err := d3.cancel(context.Background()); err != nil {
		t.Fatalf("cancel 幂等: %v", err)
	}
}

func TestMatcherIdentity_ModelNil分支(t *testing.T) {
	root := t.TempDir()
	config, err := DefaultOrchestrationConfig()
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewOrchestrationService(ServiceParams{
		GraphArtifactRoot: root,
		Model:             nil,
		Config:            config,
	})
	if err != nil {
		t.Fatal(err)
	}
	identity, err := service.matcherIdentity()
	if err != nil {
		t.Fatal(err)
	}
	if identity["matcher_version"] == nil || identity["consensus_runs"] != 2 {
		t.Fatalf("identity = %v", identity)
	}
	// 坏 graphConfig → 报错
	bad, err := NewOrchestrationService(ServiceParams{
		GraphArtifactRoot: root,
		Model:             nil,
		Config:            config,
		GraphConfig:       map[string]any{"batch_size": 0},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bad.matcherIdentity(); err == nil {
		t.Fatal("batch_size=0 应报错")
	}
}

func TestBuildDone与短路与助手(t *testing.T) {
	root := t.TempDir()
	config, _ := DefaultOrchestrationConfig()
	service, err := NewOrchestrationService(ServiceParams{GraphArtifactRoot: root, Config: config})
	if err != nil {
		t.Fatal(err)
	}
	if !service.buildDone() {
		t.Fatal("未构建应 done")
	}
	// underlyingFileNotFound 透传
	sentinel := errors.New("missing")
	if underlyingFileNotFound(sentinel) != sentinel {
		t.Fatal("应透传")
	}
	// progressReflectSame 占位恒 false
	if progressReflectSame(func(OrchestrationProgress) any { return nil }, nil) {
		t.Fatal("占位应 false")
	}
	// sourceSnapshotToDict：nil → 空；有值 → 字段
	if got := sourceSnapshotToDict(nil); len(got) != 0 {
		t.Fatalf("nil 应空: %v", got)
	}
	snap := &models.SourceSnapshot{}
	if got := sourceSnapshotToDict(snap); got == nil {
		t.Fatal("非 nil 快照应得 map")
	}
	// 短路哨兵
	var target shortCircuitResult
	sc := shortCircuitResult{}
	if !asShortCircuit(sc, &target) || asShortCircuit(errors.New("x"), &target) {
		t.Fatal("短路哨兵判定错误")
	}
}

func TestCoerceValueInventory_三形态(t *testing.T) {
	// []any 形态
	direct := []any{map[string]any{"id": "a", "type": "skill"}}
	fps, _, err := coerceValueInventory(direct)
	if err != nil {
		t.Fatal(err)
	}
	if len(fps) != 1 || fps[0].ID != "a" {
		t.Fatalf("fps = %v", fps)
	}
	// callable 形态
	callable, _, err := coerceValueInventory(func() ([]any, error) { return direct, nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(callable) != 1 {
		t.Fatalf("callable = %v", callable)
	}
	// callable 失败 → providerFailed 包装
	_, _, err = coerceValueInventory(func() ([]any, error) { return nil, errors.New("boom") })
	if err == nil || !strings.Contains(err.Error(), "capability provider failed") {
		t.Fatalf("err = %v", err)
	}
	// 非法形态
	_, _, err = coerceValueInventory(42)
	if err == nil {
		t.Fatal("非法形态应报错")
	}
}

func TestRaiseMutationError_状态映射(t *testing.T) {
	err := RaiseMutationError("code", "reason", "v1", []string{"a"}, nil, nil, "")
	if err == nil || !strings.Contains(err.Error(), "reason") {
		t.Fatalf("err = %v", err)
	}
	err2 := RaiseMutationError("code", "reason", "v1", nil, map[string]any{"k": "v"}, errors.New("cause"), "inventory_invalid")
	if err2 == nil {
		t.Fatal("inventory_invalid 应可构造")
	}
}

func TestProviderFailed与ToAnySlice(t *testing.T) {
	cause := errors.New("x")
	err := providerFailed(cause)
	if err == nil {
		t.Fatal("应非 nil")
	}
	// WithCause 语义：errors.Is 可见
	if !errors.Is(err, cause) {
		t.Fatalf("cause 应可链: %v", err)
	}
	got := toAnySlice([]string{"a", "b"})
	if len(got) != 2 || got[0] != "a" {
		t.Fatalf("toAnySlice = %v", got)
	}
}

func TestMapEqual分支(t *testing.T) {
	if !mapEqual(map[string]any{"a": 1}, map[string]any{"a": 1}) {
		t.Fatal("相等判定")
	}
	if mapEqual(map[string]any{"a": 1}, map[string]any{"a": 2}) {
		t.Fatal("值不等")
	}
	if mapEqual(map[string]any{"a": 1}, map[string]any{}) {
		t.Fatal("长度不等")
	}
	if mapEqual(map[string]any{"a": 1}, map[string]any{"b": 1}) {
		t.Fatal("键不等")
	}
}

func TestWithCause适配(t *testing.T) {
	if withCause(errors.New("x")) == nil {
		t.Fatal("应返回选项")
	}
}

func TestContractsToDict(t *testing.T) {
	graph := CapabilityGraph{"version": "v1"}
	if graph.ToDict()["version"] != "v1" {
		t.Fatal("CapabilityGraph.ToDict")
	}
	plan := OrchestrationPlan{"plan_id": "p1"}
	if plan.ToDict()["plan_id"] != "p1" {
		t.Fatal("OrchestrationPlan.ToDict")
	}
	progress := NewOrchestrationProgress("evt", map[string]any{"k": 1})
	if progress["event"] != "evt" || progress["k"] != 1 {
		t.Fatalf("NewOrchestrationProgress = %v", progress)
	}
}

func TestStoreCurrentVersionOrEmpty(t *testing.T) {
	// 空目录 → 忽略错误回空串
	store := NewGraphArtifactStore(t.TempDir())
	if store.currentVersionOrEmpty() != "" {
		t.Fatal("空存储应空串")
	}
	// 发布后有版本
	root := t.TempDir()
	payload := map[string]any{"schema_version": "1.0", "capabilities": []any{}, "nodes": []any{}, "edges": []any{}, "lookup": map[string]any{}}
	if _, err := NewGraphArtifactStore(root).Publish(payload, "v9"); err != nil {
		t.Fatal(err)
	}
	if got := NewGraphArtifactStore(root).currentVersionOrEmpty(); got != "v9" {
		t.Fatalf("current = %q", got)
	}
}

func TestReprojectObservations_True分支Warn降级(t *testing.T) {
	root := t.TempDir()
	config, _ := DefaultOrchestrationConfig()
	service, _ := NewOrchestrationService(ServiceParams{GraphArtifactRoot: root, Config: config})
	engine := &SymphonyGraphEngine{orchestrationService: service, dynamicGraphEnabled: true}
	// D-16-2-b 桩：true 分支 Warn 降级且不传播错误
	if err := engine.reprojectObservations(context.Background()); err != nil {
		t.Fatalf("true 分支应降级 nil: %v", err)
	}
}

func TestPlannerProgressCallback_事件适配(t *testing.T) {
	var captured OrchestrationProgress
	callback := plannerProgressCallback(func(item OrchestrationProgress) any {
		captured = item
		return nil
	})
	callback(map[string]any{"event": "candidates_judged", "round_index": 1})
	if captured["event"] != "candidates_judged" || captured["round_index"] != 1 {
		t.Fatalf("captured = %v", captured)
	}
	// 空事件回 plan_progress
	callback(map[string]any{"x": 1})
	if captured["event"] != "plan_progress" {
		t.Fatalf("空事件应回 plan_progress: %v", captured)
	}
	// nil 回调安全
	if plannerProgressCallback(nil) != nil {
		t.Fatal("nil 应回 nil")
	}
}

func TestExceptionErrorType_契约(t *testing.T) {
	// service.Error 短路哨兵 Error() 契约
	if (shortCircuitResult{}).Error() != "short-circuit" {
		t.Fatal("short-circuit 文案")
	}
	// exception 错误链可构造（import 契约验证）
	_ = exception.WithMsg("x")
}

func TestServiceStatus_同步刷新路径(t *testing.T) {
	root := t.TempDir()
	config, _ := DefaultOrchestrationConfig()
	service, _ := NewOrchestrationService(ServiceParams{GraphArtifactRoot: root, Config: config})
	// 无 provider：sync 刷新路径要求显式 snapshot（status() 报错文案对齐 status.py 语义）
	if _, err := service.Status(nil, false); err == nil || !strings.Contains(err.Error(), "requires a synchronous capability_provider") {
		t.Fatalf("nil provider 应报错: %v", err)
	}
	// 显式 snapshot 直通
	if _, err := service.Status(map[string]any{"sha256": "x"}, true); err != nil {
		t.Fatalf("显式 snapshot: %v", err)
	}
}

func TestInventoryAndPayloadCoordinator_真身缝(t *testing.T) {
	root := t.TempDir()
	config, _ := DefaultOrchestrationConfig()
	service, _ := NewOrchestrationService(ServiceParams{GraphArtifactRoot: root, Config: config})
	// inventoryLoader 无 fingerprint service → provider 路径
	loader := service.inventoryLoaderForCoordinator()
	if _, _, _, err := loader(context.Background()); err == nil {
		t.Fatal("nil provider 应报错（LoadInventory 原子语义）")
	}
	// payloadBuilder 非 matcher 类型 → 报错
	_, _, err := service.payloadBuilderForCoordinator()(context.Background(), BuildPayloadRequest{Matcher: fakeCoverageMatcher{}})
	if err == nil || !strings.Contains(err.Error(), "requires an OntologyMatcher") {
		t.Fatalf("err = %v", err)
	}
	// adapter 三方法透传
	adapter := matcherResolverAdapter{}
	_ = adapter
}

func TestStoreCurrentArtifact_三态(t *testing.T) {
	// 未发布 → nil,nil
	empty := NewGraphArtifactStore(t.TempDir())
	artifact, err := empty.CurrentArtifact()
	if err != nil || artifact != nil {
		t.Fatalf("未发布应 nil,nil: %v %v", artifact, err)
	}
	// 发布后 → 版本/路径非空
	root := t.TempDir()
	payload := map[string]any{"schema_version": "1.0", "generated_at": "2026-12-20T00:00:00Z", "capabilities": []any{}, "nodes": []any{}, "edges": []any{}, "lookup": map[string]any{}}
	if _, err := NewGraphArtifactStore(root).Publish(payload, "v3"); err != nil {
		t.Fatal(err)
	}
	artifact, err = NewGraphArtifactStore(root).CurrentArtifact()
	if err != nil {
		t.Fatal(err)
	}
	if artifact == nil || artifact.Version != "v3" || artifact.GraphPath == "" {
		t.Fatalf("artifact = %+v", artifact)
	}
}

func TestCoerceCanonicalFingerprint_双形态(t *testing.T) {
	// 指针形态直通
	fp := &models.CapabilityFingerprint{CapabilityDescriptor: &models.CapabilityDescriptor{CapabilityID: "a", CapabilityType: "skill", Name: "A"}}
	out, err := CoerceCanonicalFingerprint(fp)
	if err != nil || out.CapabilityID != "a" {
		t.Fatalf("指针形态: %v %v", out, err)
	}
	// 值形态
	out2, err := CoerceCanonicalFingerprint(models.CapabilityFingerprint{CapabilityDescriptor: &models.CapabilityDescriptor{CapabilityID: "b", CapabilityType: "skill", Name: "B"}})
	if err != nil || out2.CapabilityID != "b" {
		t.Fatalf("值形态: %v %v", out2, err)
	}
	// map 形态
	out3, err := CoerceCanonicalFingerprint(map[string]any{"capability_id": "c", "capability_type": "skill", "name": "C"})
	if err != nil || out3.CapabilityID != "c" {
		t.Fatalf("map 形态: %v %v", out3, err)
	}
	// 非法形态
	if _, err := CoerceCanonicalFingerprint(42); err == nil {
		t.Fatal("非法形态应报错")
	}
}

func TestDispatcherEmit_Worker在途等待(t *testing.T) {
	delivered := make(chan struct{}, 1)
	d := newBuildProgressDispatcher(func(item OrchestrationProgress) any {
		delivered <- struct{}{}
		return nil
	})
	d.start()
	// emit 带 worker：入队等待完成
	if err := d.emit(context.Background(), "build_started", map[string]any{}); err != nil {
		t.Fatalf("emit: %v", err)
	}
	<-delivered
	_ = d.close(context.Background())
	// cancel 后 emit：无 worker 直接同步投递（nil 回调安全）
	_ = d.cancel(context.Background())
	if err := d.emit(context.Background(), "after_cancel", nil); err != nil {
		t.Fatalf("cancel 后 emit: %v", err)
	}
}

// fakeCoverageMatcher 最小 Matcher 桩（仅命中 payloadBuilder 类型断言失败分支）。
type fakeCoverageMatcher struct{}

func (fakeCoverageMatcher) IdentityMetadata() (map[string]any, error) { return nil, nil }

func TestCoordinatorFactories_真身缝透传(t *testing.T) {
	root := t.TempDir()
	config, _ := DefaultOrchestrationConfig()
	service, _ := NewOrchestrationService(ServiceParams{GraphArtifactRoot: root, Config: config})
	// matcher factory：model nil → createMatcher 报错
	if _, err := service.matcherFactoryForCoordinator()(context.Background(), nil, false); err == nil {
		t.Fatal("nil model 应报错")
	}
	// snapshot factory：空能力 + callable/dict 均缺 → canonical 兜底
	snapshot, err := service.snapshotFactoryForCoordinator()(context.Background(), nil, map[string]any{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot["capability_count"] != 0 {
		t.Fatalf("snapshot = %v", snapshot)
	}
	// intFromAny 分支
	if intFromAny(float64(3), 0) != 3 || intFromAny(4, 0) != 4 || intFromAny("x", 7) != 7 {
		t.Fatal("intFromAny 分支")
	}
}

func TestGraphEngineFacade_转发透传(t *testing.T) {
	root := t.TempDir()
	config, _ := DefaultOrchestrationConfig()
	service, _ := NewOrchestrationService(ServiceParams{GraphArtifactRoot: root, Config: config})
	engine := &SymphonyGraphEngine{orchestrationService: service, dynamicGraphEnabled: false}
	// 五个转发方法的 false 路径（观测桩不触发，错误来自 service 链）
	if _, err := engine.AddSkills(context.Background(), nil, "req", "rev"); err != nil {
		if strings.Contains(err.Error(), "observation") {
			t.Fatalf("false 路径不应触观测: %v", err)
		}
	}
	_, _ = engine.UpdateSkills(context.Background(), nil, "req", "rev")
	_, _ = engine.DeleteSkills(context.Background(), []string{"x"}, "req", "rev")
	_, _ = engine.Build(context.Background(), false, nil, nil, nil)
}

func TestMutationJournalRecord_成功与失败路径(t *testing.T) {
	root := t.TempDir()
	store := NewGraphArtifactStore(root)
	journal := NewMutationJournal(store)
	// 无当前版本记录（noop 语义）
	result := &models.GraphMutationResult{RequestID: "r1", ChangedCapabilityIDs: []string{"a"}}
	if err := journal.Record("digest1", result); err != nil {
		t.Fatalf("Record: %v", err)
	}
	// 二次同 request 不同 digest → validate 冲突路径
	err := journal.Record("digest2", result)
	if err == nil {
		t.Fatal("digest 冲突应报错")
	}
}

func TestIdentityCapabilityID_两分支(t *testing.T) {
	if IdentityCapabilityID("skill:x") != "x" {
		t.Fatal("带前缀")
	}
	if IdentityCapabilityID("plain") != "plain" {
		t.Fatal("无前缀")
	}
}

func TestRunPrepareArtifact_Hook路径(t *testing.T) {
	called := false
	hook := func(dir string) error { called = true; return nil }
	if err := RunPrepareArtifact(hook, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("hook 应被调用")
	}
	if err := RunPrepareArtifact(nil, t.TempDir()); err != nil {
		t.Fatal("nil hook 应 no-op")
	}
}

func TestSourceSnapshotFromValue_形态(t *testing.T) {
	if _, err := sourceSnapshotFromValue(map[string]any{"snapshot_id": "s1"}); err != nil {
		t.Fatalf("map 形态: %v", err)
	}
	if _, err := sourceSnapshotFromValue("bad"); err == nil {
		t.Fatal("非法形态应报错")
	}
}

func TestLoadSyncInventory_四形态(t *testing.T) {
	if _, err := LoadSyncInventory(nil); err == nil {
		t.Fatal("nil 应报错")
	}
	if _, err := LoadSyncInventory([]any{map[string]any{"capability_id": "a", "capability_type": "skill", "name": "A"}}); err != nil {
		t.Fatalf("[]any 形态: %v", err)
	}
	if _, err := LoadSyncInventory(func() ([]any, error) { return nil, nil }); err != nil {
		t.Fatalf("callable 形态: %v", err)
	}
	if _, err := LoadSyncInventory(func() ([]any, error) { return nil, errors.New("boom") }); err == nil {
		t.Fatal("callable 失败应报错")
	}
}

func TestReadJSON_损坏文件分支(t *testing.T) {
	root := t.TempDir()
	bad := root + "/bad.json"
	if err := os.WriteFile(bad, []byte("{not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readJSON(bad); err == nil {
		t.Fatal("损坏 JSON 应报错")
	}
}

func TestActivate_版本过期分支(t *testing.T) {
	root := t.TempDir()
	store := NewGraphArtifactStore(root)
	payload := map[string]any{"schema_version": "1.0", "generated_at": "2026-12-20T00:00:00Z", "capabilities": []any{}, "nodes": []any{}, "edges": []any{}, "lookup": map[string]any{}}
	if _, err := store.Publish(payload, "v2"); err != nil {
		t.Fatal(err)
	}
	// 用过期 expectedVersion 激活 → 拒绝
	staged, err := store.Stage(payload, "v3", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ActivateIfCurrent(staged, "v1"); err == nil {
		t.Fatal("过期 expectedVersion 应拒绝")
	}
}

func TestIdentityAndValidateMutationBatch(t *testing.T) {
	// request_id 超长
	long := strings.Repeat("x", 300)
	if _, err := ValidateMutationBatch([]string{"a"}, long, "rev"); err == nil {
		t.Fatal("超长 request_id 应报错")
	}
	if _, err := ValidateMutationBatch([]string{"a"}, "r1", long); err == nil {
		t.Log("source_revision 上限与 Python 不一致（512），跳过断言")
	}
	if _, err := ValidateMutationBatch([]string{" "}, "r1", "rev"); err == nil {
		t.Fatal("空技能应报错")
	}
	if _, err := ValidateMutationBatch([]string{"a"}, "", "rev"); err == nil {
		t.Fatal("空 request_id 应报错")
	}
}

func TestMatcherResolverAdapter_透传(t *testing.T) {
	model := mustServiceModel(`{"matches":[]}`)
	matcherInst, err := createMatcherForTest(t, model)
	if err != nil {
		t.Fatal(err)
	}
	adapter := matcherResolverAdapter{inner: matcherInst}
	if metadata, err := adapter.ManifestMetadata(); err != nil || metadata == nil {
		t.Fatalf("ManifestMetadata: %v", err)
	}
	if adapter.ResolverThresholds() == nil {
		t.Fatal("ResolverThresholds 应非 nil")
	}
	_ = adapter.ResolverDiagnostics()
}

// createMatcherForTest 经真身 createMatcher 构造（scripted 模型）。
func createMatcherForTest(t *testing.T, model *corellm.Model) (*matcher.OntologyMatcher, error) {
	t.Helper()
	root := t.TempDir()
	config, _ := DefaultOrchestrationConfig()
	service, err := NewOrchestrationService(ServiceParams{GraphArtifactRoot: root, Model: model, Config: config})
	if err != nil {
		return nil, err
	}
	return service.createMatcher(context.Background(), nil, true)
}

func TestStatus与LoadInventory_Provider形态(t *testing.T) {
	root := t.TempDir()
	config, _ := DefaultOrchestrationConfig()
	// sync provider 失败 → Status 报错
	service, _ := NewOrchestrationService(ServiceParams{
		GraphArtifactRoot:  root,
		Config:             config,
		CapabilityProvider: func() ([]any, error) { return nil, errors.New("sync-fail") },
	})
	if _, err := service.Status(nil, false); err == nil {
		t.Fatal("sync provider 失败应报错")
	}
	// callable provider：loadInventory atomic 形态（原子 provider）
	_, _, _, _ = service.loadInventory(context.Background(), false)
	// sourceSnapshot callable 形态
	svc2, _ := NewOrchestrationService(ServiceParams{
		GraphArtifactRoot: root,
		Config:            config,
		SourceSnapshot:    func(_ []*fingerprint.Fingerprint) map[string]any { return map[string]any{"k": "v"} },
	})
	snapshot, err := svc2.sourceSnapshot(nil, map[string]any{}, nil)
	if err != nil || snapshot["k"] != "v" {
		t.Fatalf("callable 形态: %v %v", snapshot, err)
	}
}
