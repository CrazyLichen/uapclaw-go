package flow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
)

// blockingNarrativeLLM 在 Invoke 上阻塞直到释放，用于观察 Flush 等待在途蒸馏。
type blockingNarrativeLLM struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingNarrativeLLM) Invoke(_ context.Context, _ interfaces.SymphonyMessages, _ *interfaces.InvokeOptions) (any, error) {
	b.once.Do(func() { close(b.entered) })
	<-b.release
	return narrativeResponse, nil
}

// newTestEngine fake LLM + t.TempDir 引擎（SkillPackAdapter 形态对齐装配）。
func newTestEngine(t *testing.T, llm *fakeNarrativeLLM) *SymphonyFlowEngine {
	t.Helper()
	cfg := DefaultSymphonyFlowConfig()
	cfg.MinSuccesses = 1
	cfg.MinPackSuccessRate = 0.8
	return NewSymphonyFlowEngine(
		t.TempDir(), &cfg, llm, nil, nil,
		NewPackageReviewGate(nil),
		SkillPackAdapter{},
	)
}

// successPayload 两节点链成功执行图。
func successPayload(traceID string) map[string]any {
	return map[string]any{
		"trace_id": traceID, "query": "做海报加二维码", "outcome": "success",
		"graph": map[string]any{
			"id": "g-" + traceID, "type": "execution_graph", "directed": true,
			"nodes": map[string]any{
				"skill:docx": map[string]any{"label": "docx", "metadata": map[string]any{"version": "1.0", "capability_type": "skill", "skill_type": "skill", "description": "文档"}},
				"skill:qr":   map[string]any{"label": "qr", "metadata": map[string]any{"version": "1.0", "capability_type": "skill", "skill_type": "skill", "description": "二维码"}},
			},
			"edges": []any{
				map[string]any{"source": "skill:docx", "target": "skill:qr", "relation": "can_feed", "metadata": map[string]any{"success": true}},
			},
		},
	}
}

// TestEngine_Ingest幂等 同 trace_id 二次 False；失败结局不入库。
func TestEngine_Ingest幂等(t *testing.T) {
	engine := newTestEngine(t, &fakeNarrativeLLM{})
	if !engine.Ingest(successPayload("t1")) {
		t.Fatalf("首次应成功")
	}
	if engine.Ingest(successPayload("t1")) {
		t.Fatalf("重复应 False")
	}
	if engine.Ingest(map[string]any{"trace_id": "t2", "outcome": "failed"}) {
		t.Fatalf("非 success 应 False")
	}
	if engine.Ingest(map[string]any{"trace_id": "t3", "outcome": "success", "graph": "bad"}) {
		t.Fatalf("坏 graph 应 False")
	}
}

// TestEngine_Submit蒸馏候选 全链：ingest→submit→候选。
func TestEngine_Submit蒸馏候选(t *testing.T) {
	engine := newTestEngine(t, &fakeNarrativeLLM{Response: narrativeResponse})
	candidates, err := engine.Submit(successPayload("t1"))
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(candidates) != 1 {
		t.Fatalf("候选数 = %d", len(candidates))
	}
	candidate := candidates[0]
	if candidate.ExecutionCount != 1 || candidate.SuccessCount != 1 || candidate.SuccessRate != 1.0 {
		t.Fatalf("candidate stats = %+v", candidate)
	}
	if len(candidate.Structure) != 1 || candidate.Structure[0] != [3]string{"docx", "qr", "can_feed"} {
		t.Fatalf("structure = %v", candidate.Structure)
	}
	if candidate.Name != "poster-qr-combo" {
		t.Fatalf("name = %s", candidate.Name)
	}
	// 未插入且无变化 → 未确认候选重发
	again, err := engine.Submit(successPayload("t1"))
	if err != nil || len(again) != 1 {
		t.Fatalf("重发 = %v %v", again, err)
	}
}

// TestEngine_Submit非success空候选。
func TestEngine_Submit非success空候选(t *testing.T) {
	engine := newTestEngine(t, &fakeNarrativeLLM{})
	candidates, err := engine.Submit(map[string]any{"trace_id": "t", "outcome": "failed"})
	if err != nil || len(candidates) != 0 {
		t.Fatalf("非 success 应空候选: %v %v", candidates, err)
	}
}

// TestEngine_Start懒恢复 持久化证据重启后经 Start 恢复候选。
func TestEngine_Start懒恢复(t *testing.T) {
	flowDir := t.TempDir()
	cfg := DefaultSymphonyFlowConfig()
	engine := NewSymphonyFlowEngine(flowDir, &cfg, &fakeNarrativeLLM{Response: narrativeResponse}, nil, nil, NewPackageReviewGate(nil), SkillPackAdapter{})
	if _, err := engine.Submit(successPayload("t1")); err != nil {
		t.Fatalf("submit: %v", err)
	}
	// 新引擎同 flow_dir
	engine2 := NewSymphonyFlowEngine(flowDir, &cfg, nil, nil, nil, NewPackageReviewGate(nil), SkillPackAdapter{})
	candidates, err := engine2.Start()
	if err != nil || len(candidates) != 1 {
		t.Fatalf("start 恢复 = %v %v", candidates, err)
	}
}

// TestEngine_Flush等待在途蒸馏 Flush 在在途蒸馏完成前阻塞，完成后返回。
func TestEngine_Flush等待在途蒸馏(t *testing.T) {
	llm := &blockingNarrativeLLM{entered: make(chan struct{}), release: make(chan struct{})}
	cfg := DefaultSymphonyFlowConfig()
	engine := NewSymphonyFlowEngine(t.TempDir(), &cfg, llm, nil, nil, NewPackageReviewGate(nil), SkillPackAdapter{})
	submitDone := make(chan error, 1)
	go func() {
		_, err := engine.Submit(successPayload("t1"))
		submitDone <- err
	}()
	select {
	case <-llm.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("蒸馏未进入 LLM 调用")
	}
	flushDone := make(chan error, 1)
	go func() { flushDone <- engine.Flush() }()
	select {
	case err := <-flushDone:
		t.Fatalf("Flush 应在在途蒸馏完成前阻塞，实际提前返回: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(llm.release)
	select {
	case err := <-submitDone:
		if err != nil {
			t.Fatalf("submit: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Submit 未返回")
	}
	select {
	case err := <-flushDone:
		if err != nil {
			t.Fatalf("flush: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Flush 未返回")
	}
}

// TestEngine_Distill失败后再次提交重建worker 失败分支复位 workerActive，后续提交不挂死。
func TestEngine_Distill失败后再次提交重建worker(t *testing.T) {
	engine := newTestEngine(t, &fakeNarrativeLLM{Response: narrativeResponse})
	if _, err := engine.Submit(successPayload("t1")); err != nil {
		t.Fatalf("首次 submit: %v", err)
	}
	// 注入一次蒸馏失败
	engine.distillFn = func() (*DistillReport, error) {
		return nil, errors.New("boom")
	}
	failDone := make(chan error, 1)
	go func() {
		_, err := engine.Submit(successPayload("t2"))
		failDone <- err
	}()
	select {
	case err := <-failDone:
		if err == nil {
			t.Fatal("预期蒸馏失败")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("失败提交未返回")
	}
	// 恢复正常后再次提交应重建 worker 并成功
	engine.distillFn = nil
	okDone := make(chan error, 1)
	go func() {
		_, err := engine.Submit(successPayload("t2"))
		okDone <- err
	}()
	select {
	case err := <-okDone:
		if err != nil {
			t.Fatalf("恢复后提交失败: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Distill 失败后 worker 未重建，提交挂死")
	}
}

// TestEngine_Close后Submit拒绝。
func TestEngine_Close后Submit拒绝(t *testing.T) {
	engine := newTestEngine(t, &fakeNarrativeLLM{})
	if err := engine.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := engine.Submit(successPayload("t1")); err == nil || err.Error() != "SymphonyFlowEngine is closed" {
		t.Fatalf("closed submit err = %v", err)
	}
}

// TestEngine_ReviewAndPrepareInstallapproved 端到端：评审→发布→产物断言。
func TestEngine_ReviewAndPrepareInstallapproved(t *testing.T) {
	flowDir := t.TempDir()
	cfg := DefaultSymphonyFlowConfig()
	engine := NewSymphonyFlowEngine(flowDir, &cfg, &fakeNarrativeLLM{Response: narrativeResponse}, nil, nil,
		NewPackageReviewGate(&fakeReviewAgent{Verdict: VerdictApproved}), SkillPackAdapter{})
	if _, err := engine.Submit(successPayload("t1")); err != nil {
		t.Fatalf("submit: %v", err)
	}
	recipeID := engine.ListRecipes()[0]
	prep := engine.ReviewAndPrepareInstall(recipeID, 1, TargetKindSkill)
	if prep.Verdict != VerdictApproved {
		t.Fatalf("verdict = %s reasons=%v", prep.Verdict, prep.Reasons)
	}
	// 产物断言：SKILL.md/swarmflow 目录
	entries, _ := os.ReadDir(prep.ArtifactDir)
	names := []string{}
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if len(names) == 0 {
		t.Fatalf("产物目录为空")
	}
	// 包清单落盘
	if engine.Store.ReadPackage(filepath.Base(prep.Package["package_id"].(string))) == nil {
		t.Fatalf("包清单未落盘")
	}
}

// TestEngine_ReviewAndPrepareInstall版本门 stale/缺失。
func TestEngine_ReviewAndPrepareInstall版本门(t *testing.T) {
	engine := newTestEngine(t, &fakeNarrativeLLM{})
	prep := engine.ReviewAndPrepareInstall("recipe_missing00001", 1, TargetKindSkill)
	if prep.Verdict != VerdictRejected || len(prep.Reasons) != 1 || !strings.Contains(prep.Reasons[0], "recipe not found") {
		t.Fatalf("缺失配方 = %+v", prep)
	}
	if prep := engine.ReviewAndPrepareInstall("recipe_missing00001", 1, "plugin"); prep.Verdict != VerdictRejected {
		t.Fatalf("不支持 target 应拒绝")
	}
}

// TestEngine_AcknowledgeRelease 确认/释放状态机。
func TestEngine_AcknowledgeRelease(t *testing.T) {
	engine := newTestEngine(t, &fakeNarrativeLLM{Response: narrativeResponse})
	if _, err := engine.Submit(successPayload("t1")); err != nil {
		t.Fatalf("submit: %v", err)
	}
	recipeID := engine.ListRecipes()[0]
	if !engine.AcknowledgeCandidate(recipeID, 1) {
		t.Fatalf("确认应成功")
	}
	if engine.AcknowledgeCandidate(recipeID, 1) {
		t.Fatalf("重复确认应 False")
	}
	if len(engine.unacknowledgedCurrentCandidates()) != 0 {
		t.Fatalf("确认后未确认候选应空")
	}
	if !engine.ReleaseCandidate(recipeID, 1) {
		t.Fatalf("释放应成功")
	}
	if !engine.AcknowledgeCandidate(recipeID, 1) {
		t.Fatalf("释放后可再确认")
	}
	if engine.AcknowledgeCandidate("recipe_missing00001", 1) {
		t.Fatalf("缺失配方应 False")
	}
}

// TestEngine_ListCandidates空库 空列表。
func TestEngine_ListCandidates空库(t *testing.T) {
	engine := newTestEngine(t, nil)
	if len(engine.ListCandidates()) != 0 {
		t.Fatalf("空库候选应为空")
	}
	if engine.GetRecipe("recipe_x00000000001") != nil {
		t.Fatalf("缺失配方应 nil")
	}
}

// TestEngine_candidateFromRecipe摘要 " — " 连接。
func TestEngine_candidateFromRecipe摘要(t *testing.T) {
	recipe := verifiedRecipe("recipe_000000000001")
	candidate := candidateFromRecipe(recipe)
	if candidate.Applicability != "生成带二维码的海报 — 用户请求海报且需二维码" {
		t.Fatalf("summary = %q", candidate.Applicability)
	}
}

// TestEngine_边缘分支 Flush 空闲/ReviewHistory/GetCandidate 拒绝分支/版本门缺版本。
func TestEngine_边缘分支(t *testing.T) {
	engine := newTestEngine(t, &fakeNarrativeLLM{Response: narrativeResponse})
	if err := engine.Flush(); err != nil {
		t.Fatalf("空闲 flush: %v", err)
	}
	if _, err := engine.Submit(successPayload("t1")); err != nil {
		t.Fatalf("submit: %v", err)
	}
	recipeID := engine.ListRecipes()[0]
	// 非 active 配方不进候选
	recipe := engine.GetRecipe(recipeID)
	recipe.Status = RecipeStatusDraft
	if _, err := engine.Store.UpdateRecipeCurrent(recipe); err != nil {
		t.Fatalf("update: %v", err)
	}
	if engine.GetCandidate(recipeID, 0) != nil || len(engine.ListCandidates()) != 0 {
		t.Fatalf("draft 不应进候选")
	}
	if engine.AcknowledgeCandidate(recipeID, 1) {
		t.Fatalf("draft 不应可确认")
	}
	// ReviewHistory
	pkg, _ := engine.Packager.BuildPackage(verifiedRecipe(recipeID), TargetKindSkill)
	draft := verifiedRecipe(recipeID)
	draft.Status = RecipeStatusActive
	if _, err := engine.Store.SavePackage(pkg); err != nil {
		t.Fatalf("save package: %v", err)
	}
	if len(engine.ReviewHistory(pkg["package_id"].(string))) != 0 {
		t.Fatalf("无评审应空")
	}
}

// TestEngine_PrepareInstall别名 PrepareInstall 转发。
func TestEngine_PrepareInstall别名(t *testing.T) {
	engine := newTestEngine(t, nil)
	prep := engine.PrepareInstall("recipe_missing00001", 1, TargetKindSkill)
	if prep.Verdict != VerdictRejected {
		t.Fatalf("verdict = %s", prep.Verdict)
	}
}

// TestEngine_versionedRead GetCandidate 指定版本。
func TestEngine_versionedRead(t *testing.T) {
	engine := newTestEngine(t, &fakeNarrativeLLM{Response: narrativeResponse})
	if _, err := engine.Submit(successPayload("t1")); err != nil {
		t.Fatalf("submit: %v", err)
	}
	recipeID := engine.ListRecipes()[0]
	if engine.GetCandidate(recipeID, 1) == nil {
		t.Fatalf("v1 应可读候选")
	}
	if engine.GetCandidate(recipeID, 9) != nil {
		t.Fatalf("v9 应 nil")
	}
}
