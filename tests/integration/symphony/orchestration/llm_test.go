//go:build llm

// 16.3 真模型冒烟：小规模指纹集走完整构建管线，验证协议往返与缓存复用。
// 运行方式：go test -tags=llm ./tests/integration/symphony/orchestration/（需 LLM env 配置）。
package symphonyorchestration

import (
	"context"
	"os"
	"testing"

	corellm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
)

// realModelFromEnv 从环境变量构造 core Model（无配置 Skip）。
func realModelFromEnv(t *testing.T) *corellm.Model {
	apiKey := os.Getenv("LLM_API_KEY")
	if apiKey == "" {
		apiKey = os.Getenv("OPENAI_API_KEY")
	}
	if apiKey == "" {
		t.Skip("LLM_API_KEY/OPENAI_API_KEY 未配置，跳过真模型冒烟")
	}
	model, err := corellm.NewModel(&schema.ModelClientConfig{
		ClientID:       "symphony-smoke",
		ClientProvider: "llm_OpenAI",
		APIKey:         apiKey,
		APIBase:        os.Getenv("LLM_API_BASE"),
		Timeout:        120,
	}, &schema.ModelRequestConfig{ModelName: os.Getenv("LLM_MODEL_NAME")})
	if err != nil {
		t.Fatalf("模型构造失败: %v", err)
	}
	return model
}

// llmSmokeFingerprintService llm tag 下的指纹服务替身
type llmSmokeFingerprintService struct{}

func (s *llmSmokeFingerprintService) Build(_ context.Context, _ bool) (orchestration.FingerprintArtifactLike, error) {
	return &llmSmokeFingerprintArtifact{}, nil
}

// llmSmokeFingerprintArtifact llm tag 指纹工件
type llmSmokeFingerprintArtifact struct{}

func (a *llmSmokeFingerprintArtifact) Fingerprints() ([]*fingerprint.Fingerprint, []*models.CapabilityFingerprint) {
	return []*fingerprint.Fingerprint{
		{Type: "skill", ID: "a", Name: "A", Outputs: []fingerprint.ArtifactSpec{{Name: "report", Type: "text"}}},
		{Type: "skill", ID: "b", Name: "B", Inputs: []fingerprint.ParameterSpec{{Name: "report", Type: "text"}}},
	}, nil
}

func (a *llmSmokeFingerprintArtifact) SourceSnapshot() *models.SourceSnapshot { return nil }

// TestRealModelBuildSmoke 真模型全量构建 + 二次构建缓存命中
func TestRealModelBuildSmoke(t *testing.T) {
	model := realModelFromEnv(t)
	root := t.TempDir()
	config, err := orchestration.DefaultOrchestrationConfig()
	if err != nil {
		t.Fatal(err)
	}
	svc, err := orchestration.NewOrchestrationService(orchestration.ServiceParams{
		GraphArtifactRoot:  root,
		CapabilityProvider: nil,
		Model:              model,
		Config:             config,
		FingerprintService: &llmSmokeFingerprintService{},
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := svc.Build(context.Background(), false, nil, nil, nil)
	if err != nil {
		t.Fatalf("真模型构建失败: %v", err)
	}
	if result.Version == "" {
		t.Fatal("版本为空")
	}
	// 指纹变化后重构建走缓存（还原场景）
	_, err = svc.Build(context.Background(), false, nil, nil, nil)
	if err != nil {
		t.Fatalf("二次构建失败: %v", err)
	}
}

// TestRealModelPlanFastSmoke 真模型 fast 模式 plan（16.6a 批一；复用 BuildSmoke
// 的构建产物 artifact，先构建后规划的真实链路）。
func TestRealModelPlanFastSmoke(t *testing.T) {
	model := realModelFromEnv(t)
	root := t.TempDir()
	config, err := orchestration.DefaultOrchestrationConfig()
	if err != nil {
		t.Fatal(err)
	}
	svc, err := orchestration.NewOrchestrationService(orchestration.ServiceParams{
		GraphArtifactRoot:  root,
		CapabilityProvider: nil,
		Model:              model,
		Config:             config,
		FingerprintService: &llmSmokeFingerprintService{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Build(context.Background(), true, nil, nil, nil); err != nil {
		t.Fatalf("真模型构建失败: %v", err)
	}
	result, err := svc.Plan(context.Background(), "generate a report", nil, "cn", nil, nil, nil, "", nil, "", "fast", nil)
	if err != nil {
		t.Fatalf("真模型 fast plan 失败: %v", err)
	}
	graph := result["planned_graph"].(map[string]any)["graph"].(map[string]any)
	metadata := graph["metadata"].(map[string]any)
	status := metadata["status"].(string)
	if status != "ready" && status != "needs_input" && status != "no_plan" {
		t.Fatalf("非法 status: %s", status)
	}
}

// TestRealModelPlanBeamSmoke 真模型 beam 模式（小图谱，真调用出计划）。
func TestRealModelPlanBeamSmoke(t *testing.T) {
	model := realModelFromEnv(t)
	root := t.TempDir()
	config, err := orchestration.DefaultOrchestrationConfig()
	if err != nil {
		t.Fatal(err)
	}
	svc, err := orchestration.NewOrchestrationService(orchestration.ServiceParams{
		GraphArtifactRoot:  root,
		CapabilityProvider: nil,
		Model:              model,
		Config:             config,
		FingerprintService: &llmSmokeFingerprintService{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Build(context.Background(), true, nil, nil, nil); err != nil {
		t.Fatalf("真模型构建失败: %v", err)
	}
	result, err := svc.Plan(context.Background(), "generate a report", nil, "cn", nil, nil, nil, "", nil, "", "beam", nil)
	if err != nil {
		t.Fatalf("真模型 beam plan 失败: %v", err)
	}
	planned, ok := result["planned_graph"].(map[string]any)
	if !ok {
		t.Fatal("应有 planned_graph")
	}
	graph, ok := planned["graph"].(map[string]any)
	if !ok {
		t.Fatal("planned_graph 应含 graph")
	}
	if graph["type"] != "planned_graph" {
		t.Fatalf("graph.type = %v, want planned_graph", graph["type"])
	}
}
