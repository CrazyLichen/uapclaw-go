package orchestration

import (
	"context"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// fakeService 记录调用序的编排服务替身
type fakeService struct {
	calls       []string
	mutateCalls int
	buildForce  bool
}

func (f *fakeService) Status(expectedSnapshot map[string]any, building bool) (*GraphArtifactStatus, error) {
	f.calls = append(f.calls, "status")
	return &GraphArtifactStatus{Exists: true, Fresh: true, Version: "v1"}, nil
}

func (f *fakeService) Read(version string) (CapabilityGraph, error) {
	f.calls = append(f.calls, "read")
	return CapabilityGraph{"version": "v1"}, nil
}

func (f *fakeService) Build(_ context.Context, force bool, _, _ ProgressCallback, _ PrepareArtifactHook) (*GraphBuildResult, error) {
	f.calls = append(f.calls, "build")
	f.buildForce = force
	return &GraphBuildResult{Version: "v2"}, nil
}

func (f *fakeService) CancelBuild(context.Context) (*GraphArtifactStatus, error) {
	f.calls = append(f.calls, "cancel")
	return &GraphArtifactStatus{Exists: true}, nil
}

func (f *fakeService) ApplySkillGraphMutation(_ context.Context, _ MutationOperation, _ []string, _, _ string) (*models.GraphMutationResult, error) {
	f.calls = append(f.calls, "mutate")
	f.mutateCalls++
	return &models.GraphMutationResult{RequestID: "r1", Status: "noop"}, nil
}

func (f *fakeService) Plan(context.Context, string, []string, string, ProgressCallback, []string, string, string, string, string, ProgressCallback, *GraphSnapshot) (OrchestrationPlan, error) {
	f.calls = append(f.calls, "plan")
	return OrchestrationPlan{"steps": []any{}}, nil
}

// TestSymphonyGraphEngine_AddSkills_转发与重投影降级 调用序 mutate→reproject(False=no-op)
func TestSymphonyGraphEngine_AddSkills_转发与重投影降级(t *testing.T) {
	svc := &fakeService{}
	engine := NewSymphonyGraphEngine(svc, false)
	result, err := engine.AddSkills(context.Background(), []string{"s1"}, "r1", "rev1")
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if result.Status != "noop" {
		t.Fatalf("result=%+v", result)
	}
	if svc.calls[0] != "mutate" {
		t.Fatalf("调用序=%v", svc.calls)
	}
	if svc.mutateCalls != 1 {
		t.Fatalf("mutate 次数=%d", svc.mutateCalls)
	}
}

// TestSymphonyGraphEngine_UpdateDeleteSkills_转发
func TestSymphonyGraphEngine_UpdateDeleteSkills_转发(t *testing.T) {
	svc := &fakeService{}
	engine := NewSymphonyGraphEngine(svc, false)
	if _, err := engine.UpdateSkills(context.Background(), []string{"s1"}, "r", "rev"); err != nil {
		t.Fatalf("update: %v", err)
	}
	if _, err := engine.DeleteSkills(context.Background(), []string{"s1"}, "r", "rev"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if svc.mutateCalls != 2 {
		t.Fatalf("mutate 次数=%d", svc.mutateCalls)
	}
}

// TestSymphonyGraphEngine_StatusReadCancelBuild_透传
func TestSymphonyGraphEngine_StatusReadCancelBuild_透传(t *testing.T) {
	svc := &fakeService{}
	engine := NewSymphonyGraphEngine(svc, false)
	st, err := engine.Status(nil)
	if err != nil || !st.Exists {
		t.Fatalf("status=(%+v,%v)", st, err)
	}
	g, err := engine.Read("")
	if err != nil || g["version"] != "v1" {
		t.Fatalf("read=(%v,%v)", g, err)
	}
	if _, err := engine.CancelBuild(context.Background()); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if len(svc.calls) != 3 {
		t.Fatalf("调用=%v", svc.calls)
	}
}

// TestSymphonyGraphEngine_Build_force透传
func TestSymphonyGraphEngine_Build_force透传(t *testing.T) {
	svc := &fakeService{}
	engine := NewSymphonyGraphEngine(svc, false)
	if _, err := engine.Build(context.Background(), true, nil, nil, nil); err != nil {
		t.Fatalf("build: %v", err)
	}
	if !svc.buildForce {
		t.Fatal("force 应透传")
	}
}

// TestSymphonyGraphEngine_Plan_false路径不触观测 dynamicGraphEnabled=false
func TestSymphonyGraphEngine_Plan_false路径不触观测(t *testing.T) {
	svc := &fakeService{}
	engine := NewSymphonyGraphEngine(svc, false)
	plan, err := engine.Plan(context.Background(), "q", nil, "cn", nil, nil, "default", "", "", "", nil)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if _, ok := plan["steps"]; !ok {
		t.Fatalf("plan=%v", plan)
	}
	if svc.calls[len(svc.calls)-1] != "plan" {
		t.Fatalf("调用=%v", svc.calls)
	}
}

// TestSymphonyGraphEngine_Plan_true路径降级Warn dynamicGraphEnabled=true（观测桩）
func TestSymphonyGraphEngine_Plan_true路径降级Warn(t *testing.T) {
	svc := &fakeService{}
	engine := NewSymphonyGraphEngine(svc, true)
	// mergedRevision 为空 → Warn 降级继续
	if _, err := engine.Plan(context.Background(), "q", nil, "cn", nil, nil, "default", "", "", "", nil); err != nil {
		t.Fatalf("plan(降级): %v", err)
	}
	// mergedRevision 非空 → 错误上抛（对齐 Python raise）
	_, err := engine.Plan(context.Background(), "q", nil, "cn", nil, nil, "default", "rev-1", "", "", nil)
	if err == nil {
		t.Fatal("带 mergedRevision 的快照失败应上抛")
	}
}

// TestSymphonyGraphEngine_观测桩_不panic且返回未实现
func TestSymphonyGraphEngine_观测桩_不panic且返回未实现(t *testing.T) {
	svc := &fakeService{}
	engine := NewSymphonyGraphEngine(svc, false)
	if _, err := engine.SubmitObservation(GraphEvolutionInput{}); err == nil {
		t.Fatal("SubmitObservation 桩应返回未实现")
	}
	if _, err := engine.GetSnapshot("default", ""); err == nil {
		t.Fatal("GetSnapshot 桩应返回未实现")
	}
	if err := engine.FlushObservations(30); err == nil {
		t.Fatal("FlushObservations 桩应返回未实现")
	}
	if err := engine.Close(); err == nil {
		t.Fatal("Close 桩应返回未实现")
	}
}
