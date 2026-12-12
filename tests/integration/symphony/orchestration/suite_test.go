//go:build integration

// Package symphonyorchestration 16.3 增量/全量构建集成套件
// （spec docs/superpowers/specs/2026-12-12-symphony-16.3-build-pipeline-design.md §8）。
// 真实跨子系统链路（≥3）：orchestration（service 装配/四缝真身）
// → orchestration/graph（六阶段管线 + 候选/物化/七索引）
// → orchestration/graph/matcher（LLM 裁决 + JSONL 缓存 + 共识）
// → orchestration/artifacts（stage → activate 原子发布）
// → shared/fingerprint（指纹真身库存）。
// fake 仅限 LLM 协议端（mock 边界规则：只 mock 网络协议端）。
package symphonyorchestration

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/suite"

	corellm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
)

// BuildPipelineSuite 16.3 构建管线集成套件。
type BuildPipelineSuite struct {
	suite.Suite
}

// TestBuildPipelineSuite 套件入口
func TestBuildPipelineSuite(t *testing.T) {
	suite.Run(t, new(BuildPipelineSuite))
}

// compactOK 合法 compact 判决
const compactOK = `{"matches":[{"id":"c1","direction":"forward","confidence":0.9,"reason":"same"}]}`

// scriptedClient 可脚本化响应的假客户端（协议端 mock 边界；16.3 审查拍板：
// matcher 持 core Model 具体类型，fake 落在 client 边界）
type scriptedClient struct {
	mu        sync.Mutex
	responses []string
	calls     int
}

func (c *scriptedClient) Invoke(_ context.Context, _ model_clients.MessagesParam, _ ...model_clients.InvokeOption) (*llmschema.AssistantMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	index := c.calls
	c.calls++
	content := `{"matches":[]}`
	if index < len(c.responses) {
		content = c.responses[index]
	}
	return llmschema.NewAssistantMessage(content), nil
}

func (c *scriptedClient) Stream(_ context.Context, _ model_clients.MessagesParam, _ ...model_clients.StreamOption) (<-chan *llmschema.AssistantMessageChunk, error) {
	return nil, nil
}

func (c *scriptedClient) GenerateImage(_ context.Context, _ []*llmschema.UserMessage, _ ...model_clients.GenerateImageOption) (*llmschema.ImageGenerationResponse, error) {
	return nil, nil
}

func (c *scriptedClient) GenerateSpeech(_ context.Context, _ []*llmschema.UserMessage, _ ...model_clients.GenerateSpeechOption) (*llmschema.AudioGenerationResponse, error) {
	return nil, nil
}

func (c *scriptedClient) GenerateVideo(_ context.Context, _ []*llmschema.UserMessage, _ ...model_clients.GenerateVideoOption) (*llmschema.VideoGenerationResponse, error) {
	return nil, nil
}

func (c *scriptedClient) Release(_ context.Context, _ ...model_clients.ReleaseOption) (bool, error) {
	return false, nil
}

func (c *scriptedClient) SupportsKVCacheRelease() bool  { return false }
func (c *scriptedClient) SupportsKVCacheAffinity() bool { return false }
func (c *scriptedClient) BuildKVCacheAffinityInvokeKwargs(_ any, _, _ string, _ int) map[string]any {
	return nil
}

// scriptedModelFromClient 由给定客户端构造 core Model
func scriptedModelFromClient(client *scriptedClient) *corellm.Model {
	model, err := corellm.NewModel(&llmschema.ModelClientConfig{ClientID: "it", ClientProvider: "llm_OpenAI", Timeout: 10},
		&llmschema.ModelRequestConfig{ModelName: "test-model"}, corellm.WithClient(client))
	if err != nil {
		panic(err)
	}
	return model
}

// fingerprintArtifact 指纹工件真身视图
type fingerprintArtifact struct{ fps []*fingerprint.Fingerprint }

func (a *fingerprintArtifact) Fingerprints() ([]*fingerprint.Fingerprint, []*models.CapabilityFingerprint) {
	return a.fps, nil
}
func (a *fingerprintArtifact) SourceSnapshot() *models.SourceSnapshot { return nil }

// fingerprintService 指纹服务替身（可变指纹集，模拟磁盘上技能变化）
type fingerprintService struct {
	mu  sync.Mutex
	fps []*fingerprint.Fingerprint
}

func (s *fingerprintService) Build(_ context.Context, _ bool) (orchestration.FingerprintArtifactLike, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &fingerprintArtifact{fps: s.fps}, nil
}

// Set 模拟技能集变化
func (s *fingerprintService) Set(fps []*fingerprint.Fingerprint) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fps = fps
}

// testFingerprint 双技能测试指纹
func testFingerprint() []*fingerprint.Fingerprint {
	return []*fingerprint.Fingerprint{
		{Type: "skill", ID: "a", Name: "A", Outputs: []fingerprint.ArtifactSpec{{Name: "report", Type: "text"}}},
		{Type: "skill", ID: "b", Name: "B", Inputs: []fingerprint.ParameterSpec{{Name: "report", Type: "text"}}},
	}
}

// newService 构造真实装配服务（真实 store/管线/缓存/共识；fake 仅 LLM 协议端）
func (s *BuildPipelineSuite) newService(root string) (*orchestration.OrchestrationService, *scriptedClient) {
	config, err := orchestration.DefaultOrchestrationConfig()
	s.Require().NoError(err)
	llm := &scriptedClient{responses: []string{compactOK, compactOK}}
	service, err := orchestration.NewOrchestrationService(orchestration.ServiceParams{
		GraphArtifactRoot:  root,
		CapabilityProvider: nil,
		Model:              scriptedModelFromClient(llm),
		Config:             config,
		FingerprintService: &fingerprintService{fps: testFingerprint()},
	})
	s.Require().NoError(err)
	return service, llm
}

// TestFullBuildAndPublish 场景 1：全量构建 → 发布 → 工件断言
func (s *BuildPipelineSuite) TestFullBuildAndPublish() {
	root := s.T().TempDir()
	service, _ := s.newService(root)
	result, err := service.Build(context.Background(), true, nil, nil, nil)
	s.Require().NoError(err)
	s.Require().NotEmpty(result.Version)
	s.Require().NotEmpty(result.GeneratedAt)

	// current.json 指针存在
	_, err = os.Stat(filepath.Join(root, "current.json"))
	s.Require().NoError(err)

	// 读回工件：nodes/edges/lookup/config 完整
	graph, err := service.Read("")
	s.Require().NoError(err)
	// capabilities 为 to_internal_dict 形态（id/type 键）
	capabilities, ok := graph["capabilities"].([]any)
	s.Require().True(ok)
	s.Require().Len(capabilities, 2)
	first, ok := capabilities[0].(map[string]any)
	s.Require().True(ok)
	s.Require().Equal("a", first["id"])
	s.Require().Equal("skill", first["type"])
	nodes, ok := graph["nodes"].([]any)
	s.Require().True(ok)
	s.Require().Len(nodes, 2)
	edges, ok := graph["edges"].([]any)
	s.Require().True(ok)
	s.Require().Len(edges, 1, "report→report 精确匹配应产出 can_feed 边")
	lookup, ok := graph["lookup"].(map[string]any)
	s.Require().True(ok)
	byOutput, ok := lookup["by_output"].(map[string]any)
	s.Require().True(ok)
	s.Require().Contains(byOutput, "report")
}

// TestIncrementalShortCircuit 场景 2：同指纹二次构建零执行短路
func (s *BuildPipelineSuite) TestIncrementalShortCircuit() {
	root := s.T().TempDir()
	service, _ := s.newService(root)
	first, err := service.Build(context.Background(), true, nil, nil, nil)
	s.Require().NoError(err)
	second, err := service.Build(context.Background(), false, nil, nil, nil)
	s.Require().NoError(err)
	s.Require().Equal(first.Version, second.Version, "快照未变应短路返回同版本")
}

// TestCacheIncrementalReuse 场景 3：缓存增量——非 force 构建（缓存 ON）判决复用
func (s *BuildPipelineSuite) TestCacheIncrementalReuse() {
	root := s.T().TempDir()
	config, err := orchestration.DefaultOrchestrationConfig()
	s.Require().NoError(err)
	llm := &scriptedClient{responses: []string{compactOK, compactOK, compactOK, compactOK}}
	fpsSource := &fingerprintService{fps: testFingerprint()}
	svc, err := orchestration.NewOrchestrationService(orchestration.ServiceParams{
		GraphArtifactRoot:  root,
		CapabilityProvider: nil,
		Model:              scriptedModelFromClient(llm),
		Config:             config,
		FingerprintService: fpsSource,
	})
	s.Require().NoError(err)

	// 首次构建（无既有工件 → 管线执行；非 force → 缓存路径开启）
	_, err = svc.Build(context.Background(), false, nil, nil, nil)
	s.Require().NoError(err)
	_, err = os.Stat(filepath.Join(root, "cache", "relation_matches.json"))
	s.Require().NoError(err)
	callsAfterFirst := llm.calls
	s.Require().Greater(callsAfterFirst, 0, "首次构建应调用 LLM")

	// 同指纹再构建（快照一致 → 短路，零 LLM 调用）
	_, err = svc.Build(context.Background(), false, nil, nil, nil)
	s.Require().NoError(err)
	s.Require().Equal(callsAfterFirst, llm.calls)

	// 指纹变化（B 名称改动）→ 快照失配 → 管线重跑，指纹哈希变化 → 缓存 miss → 再次调用
	fpsSource.Set([]*fingerprint.Fingerprint{
		{Type: "skill", ID: "a", Name: "A", Outputs: []fingerprint.ArtifactSpec{{Name: "report", Type: "text"}}},
		{Type: "skill", ID: "b", Name: "B2", Inputs: []fingerprint.ParameterSpec{{Name: "report", Type: "text"}}},
	})
	_, err = svc.Build(context.Background(), false, nil, nil, nil)
	s.Require().NoError(err)
	s.Require().Greater(llm.calls, callsAfterFirst, "指纹变化应重新裁决")

	// 还原指纹 → 图身份与首轮一致 → 缓存命中 → 零 LLM 调用
	callsBeforeRestore := llm.calls
	fpsSource.Set(testFingerprint())
	_, err = svc.Build(context.Background(), false, nil, nil, nil)
	s.Require().NoError(err)
	s.Require().Equal(callsBeforeRestore, llm.calls, "图身份还原应命中首轮缓存")
}

// TestMutationTriggeredRebuild 场景 4：mutation 触发重建（四真身回调）
func (s *BuildPipelineSuite) TestMutationTriggeredRebuild() {
	root := s.T().TempDir()
	service, _ := s.newService(root)
	_, err := service.Build(context.Background(), true, nil, nil, nil)
	s.Require().NoError(err)
	// apply_skill_graph_mutation 走 Coordinator 四真身回调：真身库存（fingerprint
	// 服务工件无 provider 原子快照）按 Python 语义返回 119010 要求 force 重建——
	// 验证真身装配下不再返回"未实装"，错误链路与 Python load_inventory(require_atomic) 一致
	_, err = service.ApplySkillGraphMutation(context.Background(), "add_skills", []string{"a"}, "req-1", "rev-1")
	s.Require().Error(err)
	s.Require().Contains(err.Error(), "atomic provider snapshot")
}

// TestCancelBuildRecovery 场景 5：cancel_build 中断恢复
func (s *BuildPipelineSuite) TestCancelBuildRecovery() {
	root := s.T().TempDir()
	service, _ := s.newService(root)
	// 预发布一版
	_, err := service.Build(context.Background(), true, nil, nil, nil)
	s.Require().NoError(err)
	// 空闲取消（无构建在跑）→ 返回旧版本状态
	status, err := service.CancelBuild(context.Background())
	s.Require().NoError(err)
	s.Require().NotNil(status)
	// 再次构建仍可发布（未被取消路径污染）
	again, err := service.Build(context.Background(), true, nil, nil, nil)
	s.Require().NoError(err)
	s.Require().NotEmpty(again.Version)
}
