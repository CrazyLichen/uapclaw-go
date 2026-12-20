//go:build integration && llm

// 16.6a 批二服务级 e2e：拉起 uapclaw 服务运行态（RealLLMSuite/RunnerSuite 真实
// Runner），以真实模型完成 SwarmSymphonyService 全链：
// probe → 构建（16.3 管线）→ graph_status → needs_build 判定 → plan 委派。
// 运行方式: go test -tags="integration llm" ./tests/integration/real_llm/ -run TestSymphonyWrapperE2E
package real_llm

import (
	"context"
	"testing"

	"github.com/stretchr/testify/suite"

	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
	"github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// SymphonyWrapperE2ESuite 服务级编排包装层 e2e。
type SymphonyWrapperE2ESuite struct {
	isuite.RealLLMSuite
}

// TestSymphonyWrapperE2ESuite 套件入口。
func TestSymphonyWrapperE2ESuite(t *testing.T) {
	suite.Run(t, new(SymphonyWrapperE2ESuite))
}

// TestWrapperBuildStatusPlanRealService 真模型全链。
func (s *SymphonyWrapperE2ESuite) TestWrapperBuildStatusPlanRealService() {
	s.SkipIfNoRealLLM()
	// 真端点 LLMConfig（probe/构建/plan 全走真实协议端）
	s.Require().NotNil(s.RealClientConfig)
	llmConfig := &symphony.LLMConfig{
		Model:             s.RealModelConfig.ModelName,
		ModelClientConfig: map[string]any{"client_provider": "llm_OpenAI", "api_key": s.RealClientConfig.APIKey, "api_base": s.RealClientConfig.APIBase},
		ModelConfigObj:    map[string]any{"model_name": s.RealModelConfig.ModelName},
	}
	root := s.T().TempDir()
	svc := symphony.NewSwarmSymphonyService()
	// 真模型注入：ConfigProvider 提供路径 + probe/构建/plan 全走真模型
	config := swarmcommon.DefaultSymphonyConfig()
	config.Paths.SkillsRoot = root + "/skills"
	config.Paths.GraphDir = root + "/graph"
	svc.ConfigProvider = func() (*swarmcommon.SymphonyConfig, error) {
		return config, nil
	}
	// 真模型连接探测 + 构建（写探针契约到真实端点）
	s.Require().NoError(svc.Start(context.Background()))
	buildPayload := svc.RefreshGraph(context.Background(), true, nil, llmConfig)
	s.Require().Equal(true, buildPayload["success"], "真模型构建应成功: %v", buildPayload["detail"])
	statusPayload, statusErr := svc.GraphStatus(context.Background())
	s.Require().NoError(statusErr)
	s.NotNil(statusPayload["build_progress"])
	planPayload := svc.Plan(context.Background(), "generate a report", "fast", nil, nil, llmConfig)
	s.Require().Equal(true, planPayload["success"], "真模型 plan 应成功: %v", planPayload["detail"])
	if plannedGraph, ok := planPayload["planned_graph"].(map[string]any); ok {
		s.Equal("planned_graph", plannedGraph["graph"].(map[string]any)["type"])
	}
	s.Require().NoError(svc.Close())
}
