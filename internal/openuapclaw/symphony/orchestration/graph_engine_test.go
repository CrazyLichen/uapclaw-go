package orchestration

import (
	"context"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// newFacadeTestService 门面测试用真实编排服务（临时工件根；无模型/库存 → 各方法走
// 真实错误路径；feedback-real-chain-testing：门面转发由具体类型编译保证，测试断言
// 门面结果与直调服务结果一致）
func newFacadeTestService(t *testing.T) (*OrchestrationService, *SymphonyGraphEngine) {
	t.Helper()
	config, err := DefaultOrchestrationConfig()
	if err != nil {
		t.Fatalf("配置构造失败: %v", err)
	}
	svc, err := NewOrchestrationService(ServiceParams{
		GraphArtifactRoot:  t.TempDir(),
		CapabilityProvider: nil,
		Config:             config,
	})
	if err != nil {
		t.Fatalf("服务构造失败: %v", err)
	}
	return svc, NewSymphonyGraphEngine(svc, false)
}

// TestSymphonyGraphEngine_AddSkills_转发与重投影降级 门面转发真身（mutate→reproject False=no-op）
func TestSymphonyGraphEngine_AddSkills_转发与重投影降级(t *testing.T) {
	svc, engine := newFacadeTestService(t)
	_, engineErr := engine.AddSkills(context.Background(), []string{"s1"}, "r1", "rev1")
	_, directErr := svc.ApplySkillGraphMutation(context.Background(), "add_skills", []string{"s1"}, "r2", "rev1")
	if engineErr == nil || directErr == nil {
		t.Fatalf("无模型场景应双侧报错: %v / %v", engineErr, directErr)
	}
	if engineErr.Error() != directErr.Error() {
		t.Fatalf("门面转发结果应与直调一致: %v / %v", engineErr, directErr)
	}
}

// TestSymphonyGraphEngine_UpdateDeleteSkills_转发 update/delete 走同一 mutate 链
func TestSymphonyGraphEngine_UpdateDeleteSkills_转发(t *testing.T) {
	_, engine := newFacadeTestService(t)
	if _, err := engine.UpdateSkills(context.Background(), []string{"s1"}, "r", "rev"); err == nil {
		t.Fatal("update 无模型应报错")
	}
	if _, err := engine.DeleteSkills(context.Background(), []string{"s1"}, "r", "rev"); err == nil {
		t.Fatal("delete 无模型应报错")
	}
}

// TestSymphonyGraphEngine_StatusReadCancelBuild_透传 门面与直调结果一致
func TestSymphonyGraphEngine_StatusReadCancelBuild_透传(t *testing.T) {
	svc, engine := newFacadeTestService(t)
	_, engineErr := engine.Status(nil)
	_, directErr := svc.Status(nil, false)
	if (engineErr == nil) != (directErr == nil) {
		t.Fatalf("status 双侧结果不一致: %v / %v", engineErr, directErr)
	}
	_, engineReadErr := engine.Read("")
	_, directReadErr := svc.Read("")
	if (engineReadErr == nil) != (directReadErr == nil) {
		t.Fatalf("read 双侧结果不一致: %v / %v", engineReadErr, directReadErr)
	}
	if _, err := engine.CancelBuild(context.Background()); err != nil {
		t.Fatalf("cancel: %v", err)
	}
}

// TestSymphonyGraphEngine_Build_force透传 force 透传（无模型错误双侧一致）
func TestSymphonyGraphEngine_Build_force透传(t *testing.T) {
	svc, engine := newFacadeTestService(t)
	_, engineErr := engine.Build(context.Background(), true, nil, nil, nil)
	_, directErr := svc.Build(context.Background(), true, nil, nil, nil)
	if engineErr == nil || directErr == nil {
		t.Fatalf("无模型应双侧报错: %v / %v", engineErr, directErr)
	}
	if engineErr.Error() != directErr.Error() {
		t.Fatalf("force 构建错误应一致: %v / %v", engineErr, directErr)
	}
	if !strings.Contains(engineErr.Error(), "requires a model") {
		t.Fatalf("应为模型缺失错误: %v", engineErr)
	}
}

// TestSymphonyGraphEngine_Plan_false路径不触观测 dynamicGraphEnabled=false →
// 不触观测快照，错误来自 service.Plan 真身链（16.6a 批一 D-16-2-c 已回收）
func TestSymphonyGraphEngine_Plan_false路径不触观测(t *testing.T) {
	_, engine := newFacadeTestService(t)
	_, err := engine.Plan(context.Background(), "q", nil, "cn", nil, nil, "default", "", "", "", nil)
	if err == nil {
		t.Fatal("无 artifact 应报错")
	}
	if strings.Contains(err.Error(), "observation") {
		t.Fatalf("false 路径不应触观测: %v", err)
	}
}

// TestSymphonyGraphEngine_Plan_true路径降级Warn dynamicGraphEnabled=true（观测桩）
func TestSymphonyGraphEngine_Plan_true路径降级Warn(t *testing.T) {
	svc, _ := newFacadeTestService(t)
	engine := NewSymphonyGraphEngine(svc, true)
	// mergedRevision 为空 → Warn 降级继续（落到 plan 转发桩错误）
	if _, err := engine.Plan(context.Background(), "q", nil, "cn", nil, nil, "default", "", "", "", nil); err == nil {
		t.Fatal("降级路径应仍报 plan 未实现")
	}
	// mergedRevision 非空 → 错误上抛（对齐 Python raise）
	_, err := engine.Plan(context.Background(), "q", nil, "cn", nil, nil, "default", "rev-1", "", "", nil)
	if err == nil {
		t.Fatal("带 mergedRevision 的快照失败应上抛")
	}
}

// TestSymphonyGraphEngine_观测桩_不panic且返回未实现
// 16.8a D-16.8a-1：SubmitObservation 改受理降级（收下+合成 receipt），其余桩不变。
func TestSymphonyGraphEngine_观测桩_不panic且返回未实现(t *testing.T) {
	_, engine := newFacadeTestService(t)
	if receipt, err := engine.SubmitObservation(GraphEvolutionInput{}); err != nil || receipt == nil || !receipt.Accepted {
		t.Fatalf("SubmitObservation 应受理降级: %+v %v", receipt, err)
	}
	if _, err := engine.GetSnapshot("default", ""); err == nil {
		t.Fatal("GetSnapshot 桩应返回未实现")
	}
	if err := engine.FlushObservations(30); err == nil {
		t.Fatal("FlushObservations 桩应返回未实现")
	}
	if err := engine.Close(); err != nil {
		t.Fatalf("Close 零 worker 排空应 nil: %v", err)
	}
}

// 编译期守卫：GraphMutationResult 引用保持（避免 models 包引用退化）
var _ = models.GraphMutationResult{}
