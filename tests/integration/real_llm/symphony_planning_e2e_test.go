//go:build integration && llm

// 16.6a 批一服务级 e2e（spec §5.4 批一形态）：拉起 uapclaw 服务运行态
// （RealLLMSuite/RunnerSuite 真实 Runner），在真实服务内以真实模型完成
// 图谱构建（16.3 管线）→ service.Plan（fast/beam）→ planned_graph 校验全链。
// 运行方式: go test -tags="integration llm" ./tests/integration/real_llm/ -run TestSymphonyPlanningServiceE2E
package real_llm

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// SymphonyPlanningE2ESuite 服务级编排规划 e2e。
type SymphonyPlanningE2ESuite struct {
	isuite.RealLLMSuite
}

// TestSymphonyPlanningServiceE2E 套件入口。
func TestSymphonyPlanningServiceE2E(t *testing.T) {
	suite.Run(t, new(SymphonyPlanningE2ESuite))
}

// e2eFingerprints 小指纹集（双技能链）。
func e2eFingerprints() []*fingerprint.Fingerprint {
	return []*fingerprint.Fingerprint{
		{Type: "skill", ID: "reporter", Name: "Reporter", Outputs: []fingerprint.ArtifactSpec{{Name: "report", Type: "text"}}},
		{Type: "skill", ID: "summarizer", Name: "Summarizer", Inputs: []fingerprint.ParameterSpec{{Name: "report", Type: "text"}}},
	}
}

// e2eFingerprintService 指纹服务替身（LLM 为真身，指纹集静态）。
type e2eFingerprintService struct{}

func (s *e2eFingerprintService) Build(_ context.Context, _ bool) (orchestration.FingerprintArtifactLike, error) {
	return &e2eFingerprintArtifact{}, nil
}

type e2eFingerprintArtifact struct{}

func (a *e2eFingerprintArtifact) Fingerprints() ([]*fingerprint.Fingerprint, []*models.CapabilityFingerprint) {
	return e2eFingerprints(), nil
}

func (a *e2eFingerprintArtifact) SourceSnapshot() *models.SourceSnapshot { return nil }

// TestPlanning_FastRealService 服务运行态内 fast 模式全链：
// 真模型构建 → service.Plan(fast) → planned_graph 结构校验。
func (s *SymphonyPlanningE2ESuite) TestPlanning_FastRealService() {
	s.SkipIfNoRealLLM()
	model, err := s.NewRealModel()
	s.Require().NoError(err)
	root := s.T().TempDir()
	config, cfgErr := orchestration.DefaultOrchestrationConfig()
	s.Require().NoError(cfgErr)
	service, svcErr := orchestration.NewOrchestrationService(orchestration.ServiceParams{
		GraphArtifactRoot:  root,
		CapabilityProvider: nil,
		Model:              model,
		Config:             config,
		FingerprintService: &e2eFingerprintService{},
	})
	s.Require().NoError(svcErr)

	// 真模型构建图谱（16.3 管线：matcher LLM 裁决 + 原子发布）
	_, buildErr := service.Build(s.Ctx, true, nil, nil, nil)
	s.Require().NoError(buildErr)

	// fast 规划全链
	result, planErr := service.Plan(s.Ctx, "please generate a report", nil, "cn", nil, nil, nil, "", nil, "", "fast", nil)
	s.Require().NoError(planErr)
	graph := result["planned_graph"].(map[string]any)["graph"].(map[string]any)
	s.Equal("planned_graph", graph["type"])
	s.Equal(true, graph["directed"])
	metadata := graph["metadata"].(map[string]any)
	status := metadata["status"].(string)
	s.Contains([]string{"ready", "needs_input", "no_plan"}, status)
	// plan_id 唯一性：两次调用 id 不同
	firstID := graph["id"].(string)
	second, secondErr := service.Plan(s.Ctx, "please generate a report", nil, "cn", nil, nil, nil, "", nil, "", "fast", nil)
	s.Require().NoError(secondErr)
	secondID := second["planned_graph"].(map[string]any)["graph"].(map[string]any)["id"].(string)
	s.NotEqual(firstID, secondID)
}

// TestPlanning_BeamRealService 服务运行态内 beam 模式全链：
// 真模型构建 → service.Plan(beam) → plans/beam_search 快照/进度事件校验。
func (s *SymphonyPlanningE2ESuite) TestPlanning_BeamRealService() {
	s.SkipIfNoRealLLM()
	model, err := s.NewRealModel()
	s.Require().NoError(err)
	root := s.T().TempDir()
	config, cfgErr := orchestration.DefaultOrchestrationConfig()
	s.Require().NoError(cfgErr)
	service, svcErr := orchestration.NewOrchestrationService(orchestration.ServiceParams{
		GraphArtifactRoot:  root,
		CapabilityProvider: nil,
		Model:              model,
		Config:             config,
		FingerprintService: &e2eFingerprintService{},
	})
	s.Require().NoError(svcErr)
	_, buildErr := service.Build(s.Ctx, true, nil, nil, nil)
	s.Require().NoError(buildErr)

	events := []string{}
	result, planErr := service.Plan(s.Ctx, "generate a report and summarize it", nil, "cn", nil, nil, nil, "", nil, "", "beam", func(item orchestration.OrchestrationProgress) any {
		if event, ok := item["event"].(string); ok {
			events = append(events, event)
		}
		return nil
	})
	s.Require().NoError(planErr)
	s.Require().Contains(result, "planned_graph", "public plan 应返回 planned_graph（对齐 service.py:302）")
	plannedGraph, ok := result["planned_graph"].(map[string]any)
	s.Require().True(ok)
	graph, ok := plannedGraph["graph"].(map[string]any)
	s.Require().True(ok)
	s.Equal("planned_graph", graph["type"])
	s.Equal(true, graph["directed"])
	metadata := graph["metadata"].(map[string]any)
	status := metadata["status"].(string)
	s.Contains([]string{"ready", "needs_input", "no_plan"}, status)
	if len(events) == 0 || events[0] != "plan_started" || events[len(events)-1] != "plan_completed" {
		s.Require().Failf("进度事件序列异常: %s", fmt.Sprint(events))
	}
}
