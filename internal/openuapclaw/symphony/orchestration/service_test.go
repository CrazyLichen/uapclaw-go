// service.go 单元测试：配置助手、候选解析、版本号、构建短路/全量/单飞/取消。
package orchestration

import (
	"context"
	artifactstore "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/artifacts"
	"os"
	"path/filepath"
	"strings"
	"testing"

	corellm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
)

// ──────────────────────────── 测试替身（仅缝面，真实链见集成套件） ────────────────────────────

// scriptedServiceClient 可脚本化响应的假客户端（BaseModelClient 全实现）
type scriptedServiceClient struct{ content string }

func (c *scriptedServiceClient) Invoke(_ context.Context, _ model_clients.MessagesParam, _ ...model_clients.InvokeOption) (*llmschema.AssistantMessage, error) {
	return llmschema.NewAssistantMessage(c.content), nil
}

func (c *scriptedServiceClient) Stream(_ context.Context, _ model_clients.MessagesParam, _ ...model_clients.StreamOption) (<-chan *llmschema.AssistantMessageChunk, error) {
	return nil, nil
}

func (c *scriptedServiceClient) GenerateImage(_ context.Context, _ []*llmschema.UserMessage, _ ...model_clients.GenerateImageOption) (*llmschema.ImageGenerationResponse, error) {
	return nil, nil
}

func (c *scriptedServiceClient) GenerateSpeech(_ context.Context, _ []*llmschema.UserMessage, _ ...model_clients.GenerateSpeechOption) (*llmschema.AudioGenerationResponse, error) {
	return nil, nil
}

func (c *scriptedServiceClient) GenerateVideo(_ context.Context, _ []*llmschema.UserMessage, _ ...model_clients.GenerateVideoOption) (*llmschema.VideoGenerationResponse, error) {
	return nil, nil
}

func (c *scriptedServiceClient) Release(_ context.Context, _ ...model_clients.ReleaseOption) (bool, error) {
	return false, nil
}

func (c *scriptedServiceClient) SupportsKVCacheRelease() bool  { return false }
func (c *scriptedServiceClient) SupportsKVCacheAffinity() bool { return false }
func (c *scriptedServiceClient) BuildKVCacheAffinityInvokeKwargs(_ any, _, _ string, _ int) map[string]any {
	return nil
}

// fakeFingerprintArtifact 指纹工件替身
type fakeFingerprintArtifact struct{ fps []*fingerprint.Fingerprint }

func (a *fakeFingerprintArtifact) Fingerprints() ([]*fingerprint.Fingerprint, []*models.CapabilityFingerprint) {
	return a.fps, nil
}
func (a *fakeFingerprintArtifact) SourceSnapshot() *models.SourceSnapshot { return nil }

// fakeFingerprintService 恒返回同一批指纹
type fakeFingerprintService struct{ fps []*fingerprint.Fingerprint }

func (s *fakeFingerprintService) Build(_ context.Context, _ bool) (FingerprintArtifactLike, error) {
	return &fakeFingerprintArtifact{fps: s.fps}, nil
}

// mustServiceModel 由假客户端构造 core Model
func mustServiceModel(content string) *corellm.Model {
	model, err := corellm.NewModel(&llmschema.ModelClientConfig{ClientID: "test", ClientProvider: "llm_OpenAI", Timeout: 10},
		&llmschema.ModelRequestConfig{ModelName: "test-model"}, corellm.WithClient(&scriptedServiceClient{content: content}))
	if err != nil {
		panic(err)
	}
	return model
}

// testServiceFingerprint 双技能测试指纹
func testServiceFingerprints() []*fingerprint.Fingerprint {
	return []*fingerprint.Fingerprint{
		{Type: "skill", ID: "a", Name: "A", Outputs: []fingerprint.ArtifactSpec{{Name: "report", Type: "text"}}},
		{Type: "skill", ID: "b", Name: "B", Inputs: []fingerprint.ParameterSpec{{Name: "report", Type: "text"}}},
	}
}

// newTestService 构造测试服务（真实 store，fake LLM/指纹服务）
func newTestService(t *testing.T, forceCache bool) (*OrchestrationService, string) {
	t.Helper()
	root := t.TempDir()
	config, _ := DefaultOrchestrationConfig()
	service, err := NewOrchestrationService(ServiceParams{
		GraphArtifactRoot:  root,
		CapabilityProvider: nil,
		Model:              mustServiceModel(`{"matches":[{"id":"c1","direction":"forward","confidence":0.9}]}`),
		Config:             config,
		FingerprintService: &fakeFingerprintService{fps: testServiceFingerprints()},
	})
	if err != nil {
		t.Fatalf("构造失败: %v", err)
	}
	_ = forceCache
	return service, root
}

// ──────────────────────────── 配置助手 ────────────────────────────

// TestPositiveGraphInt 正整数校验边界
func TestPositiveGraphInt(t *testing.T) {
	if value, err := positiveGraphInt(map[string]any{}, "batch_size", 12); err != nil || value != 12 {
		t.Errorf("缺省应 12: %v %v", value, err)
	}
	if _, err := positiveGraphInt(map[string]any{"batch_size": true}, "batch_size", 12); err == nil {
		t.Error("bool 应报 TypeError 等价错误")
	}
	if _, err := positiveGraphInt(map[string]any{"batch_size": 0}, "batch_size", 12); err == nil {
		t.Error("0 应报错")
	}
}

// TestGraphBool 布尔校验
func TestGraphBool(t *testing.T) {
	if value, err := graphBool(map[string]any{}, "require_consensus", true); err != nil || !value {
		t.Errorf("缺省应 true: %v %v", value, err)
	}
	if _, err := graphBool(map[string]any{"require_consensus": "yes"}, "require_consensus", true); err == nil {
		t.Error("字符串应报错")
	}
}

// TestGraphWorkers 双键取值
func TestGraphWorkers(t *testing.T) {
	if value, _ := graphWorkers(map[string]any{"workers": 4}); value != 4 {
		t.Errorf("workers 键应生效: %v", value)
	}
	if value, _ := graphWorkers(map[string]any{"max_workers": 2, "workers": 4}); value != 2 {
		t.Errorf("max_workers 键应优先: %v", value)
	}
}

// TestNormalizedGraphConfig 六键归一
func TestNormalizedGraphConfig(t *testing.T) {
	normalized, err := normalizedGraphConfig(map[string]any{})
	if err != nil {
		t.Fatalf("默认归一失败: %v", err)
	}
	for _, key := range []string{"batch_size", "max_workers", "require_consensus",
		"max_candidates_per_skill_relation", "max_port_mappings_per_candidate", "max_exact_io_pair_fanout"} {
		if _, ok := normalized[key]; !ok {
			t.Errorf("缺键 %s: %v", key, normalized)
		}
	}
}

// ──────────────────────────── 候选解析与版本号 ────────────────────────────

// TestInputCandidateSummary 四态 fallback_reason
func TestInputCandidateSummary(t *testing.T) {
	capabilities := []map[string]any{{"id": "a", "name": "Alpha"}}
	_, summary := inputCandidateSummary(nil, capabilities)
	if summary["fallback_reason"] != "candidate_ids not provided" {
		t.Errorf("nil 态不符: %v", summary)
	}
	_, summary = inputCandidateSummary([]string{}, capabilities)
	if summary["fallback_reason"] != "candidate_ids is empty" {
		t.Errorf("空态不符: %v", summary)
	}
	_, summary = inputCandidateSummary([]string{"ghost"}, capabilities)
	if summary["fallback_reason"] != "candidate_ids did not match current graph" {
		t.Errorf("不匹配态不符: %v", summary)
	}
	selected, summary := inputCandidateSummary([]string{"a", "Alpha"}, capabilities)
	if len(selected) != 1 || selected[0] != "a" {
		t.Errorf("id 与唯一同名应归并为 a: %v", selected)
	}
	if summary["used"] != true {
		t.Errorf("used 应 true: %v", summary)
	}
}

// TestVersionID 版本号格式
func TestVersionID(t *testing.T) {
	version, err := versionID("2026-12-12T08:00:00.123456+00:00", map[string]any{"k": 1})
	if err != nil {
		t.Fatalf("versionID 失败: %v", err)
	}
	if !strings.HasPrefix(version, "20261212T080000") && !startsWith(version, "20261212T08") {
		t.Errorf("时间戳格式不符: %v", version)
	}
	if len(version) < 20 {
		t.Errorf("应含哈希后缀: %v", version)
	}
}

func startsWith(s, prefix string) bool {
	return len(s) >= len(prefix) && s[:len(prefix)] == prefix
}

// ──────────────────────────── 构建行为 ────────────────────────────

// TestBuild_ModelMissing 无模型报错
func TestBuild_ModelMissing(t *testing.T) {
	root := t.TempDir()
	config, _ := DefaultOrchestrationConfig()
	service, err := NewOrchestrationService(ServiceParams{
		GraphArtifactRoot:  root,
		CapabilityProvider: nil,
		Config:             config,
		FingerprintService: &fakeFingerprintService{fps: testServiceFingerprints()},
	})
	if err != nil {
		t.Fatalf("构造失败: %v", err)
	}
	_, err = service.Build(context.Background(), true, nil, nil, nil)
	if err == nil || err.Error() != "Graph build requires a model for internal ontology matching." {
		t.Errorf("应报模型缺失: %v", err)
	}
}

// TestBuild_ForcePublish force 全量构建发布
func TestBuild_ForcePublish(t *testing.T) {
	service, root := newTestService(t, true)
	result, err := service.Build(context.Background(), true, nil, nil, nil)
	if err != nil {
		t.Fatalf("Build 失败: %v", err)
	}
	if result.Version == "" || result.GeneratedAt == "" {
		t.Errorf("发布结果缺字段: %v", result)
	}
	if _, err := os.Stat(filepath.Join(root, "current.json")); err != nil {
		t.Errorf("current.json 指针应存在: %v", err)
	}
}

// TestBuild_SnapshotShortCircuit 非 force 且快照一致 → 直接返回现版本
func TestBuild_SnapshotShortCircuit(t *testing.T) {
	service, _ := newTestService(t, false)
	first, err := service.Build(context.Background(), true, nil, nil, nil)
	if err != nil {
		t.Fatalf("首次构建失败: %v", err)
	}
	second, err := service.Build(context.Background(), false, nil, nil, nil)
	if err != nil {
		t.Fatalf("二次构建失败: %v", err)
	}
	if second.Version != first.Version {
		t.Errorf("快照未变应短路返回同版本: %v vs %v", second.Version, first.Version)
	}
}

// TestBuild_SingleFlight 单飞互斥
func TestBuild_SingleFlight(t *testing.T) {
	service, _ := newTestService(t, false)
	service.buildMu.Lock()
	service.building = true
	service.buildMu.Unlock()
	_, err := service.Build(context.Background(), false, nil, nil, nil)
	if err == nil || err.Error() != "A Symphony graph build is already running." {
		t.Errorf("应报单飞冲突: %v", err)
	}
	service.buildMu.Lock()
	service.building = false
	service.buildMu.Unlock()
}

// TestCancelBuild 取消空闲构建返回状态
func TestCancelBuild(t *testing.T) {
	service, _ := newTestService(t, false)
	status, err := service.CancelBuild(context.Background())
	if err != nil {
		t.Fatalf("CancelBuild 失败: %v", err)
	}
	if status == nil {
		t.Fatal("应返回状态")
	}
}

// TestPlanRequiresModel model 缺失报错（16.6a 批一：D-16-2-c 桩已回收）
func TestPlanRequiresModel(t *testing.T) {
	root := t.TempDir()
	config, _ := DefaultOrchestrationConfig()
	service, err := NewOrchestrationService(ServiceParams{
		GraphArtifactRoot:  root,
		CapabilityProvider: nil,
		Model:              nil,
		Config:             config,
	})
	if err != nil {
		t.Fatalf("构造失败: %v", err)
	}
	_, err = service.Plan(context.Background(), "q", nil, "cn", nil, nil, nil, "", nil, "", "", nil)
	if err == nil || err.Error() != "Symphony planning requires a model." {
		t.Errorf("plan 应报模型缺失: %v", err)
	}
}

// TestOrchestrationStatus_Expected快照合并构建身份 DEFECT-16.6a-b2-4 复现：
// Python service.py:118-121 status 的 else 分支必须把 expected_snapshot 与
// matcher_identity 合并（_merge_build_identity）后再交 store.status 判定；
// 构建期写入产物的 source_snapshot 恒含 symphony_graph_build 身份键，
// expected 缺该键则永不相等 → 恒 stale。Go 侧缺失该合并分支即本缺陷。
func TestOrchestrationStatus_Expected快照合并构建身份(t *testing.T) {
	root := t.TempDir()
	config, err := DefaultOrchestrationConfig()
	if err != nil {
		t.Fatalf("配置: %v", err)
	}
	service, err := NewOrchestrationService(ServiceParams{
		GraphArtifactRoot: root,
		Model:             nil,
		Config:            config,
	})
	if err != nil {
		t.Fatalf("构造: %v", err)
	}
	// 模拟构建期：产物 source_snapshot = 基础快照 + 构建身份合并（同 config/model）
	baseSnapshot := map[string]any{"snapshot_id": "snap1"}
	identity, err := service.matcherIdentity()
	if err != nil {
		t.Fatalf("matcherIdentity: %v", err)
	}
	merged, err := service.mergeBuildIdentity(baseSnapshot, identity)
	if err != nil {
		t.Fatalf("mergeBuildIdentity: %v", err)
	}
	store := artifactstore.NewGraphArtifactStore(root)
	payload := minimalGraphPayload("v1")
	payload["source_snapshot"] = merged
	if _, err := store.Publish(payload, "v1"); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	// expected 只含基础快照（status 调用方形态，同 build.py:209-233）
	status, err := service.Status(baseSnapshot, false)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !status.Fresh {
		t.Fatalf("合并构建身份后应 fresh，实得 stale（DEFECT-16.6a-b2-4）: %+v", status)
	}
}
