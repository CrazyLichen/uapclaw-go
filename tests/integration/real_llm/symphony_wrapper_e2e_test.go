//go:build integration && llm

// 16.6a 批二服务级 e2e：拉起 uapclaw 服务运行态（RealLLMSuite/RunnerSuite 真实
// Runner），以真实模型完成 SwarmSymphonyService 全链：
// probe → 构建（16.3 管线）→ graph_status → needs_build 判定 → plan 委派。
// 运行方式: go test -tags="integration llm" ./tests/integration/real_llm/ -run TestSymphonyWrapperE2E
package real_llm

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/common/dotenv"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
	"github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/control/configpanel"
)

// SymphonyWrapperE2ESuite 服务级编排包装层 e2e。
type SymphonyWrapperE2ESuite struct {
	suite.Suite
}

// TestSymphonyWrapperE2ESuite 套件入口。
func TestSymphonyWrapperE2ESuite(t *testing.T) {
	suite.Run(t, new(SymphonyWrapperE2ESuite))
}

// TestWrapperBuildStatusPlanRealService 真模型全链。
func (s *SymphonyWrapperE2ESuite) TestWrapperBuildStatusPlanRealService() {
	// 三档真模型（31.6b KReal 契约同款）：LLM_API_KEY/LLM_API_BASE/LLM_MODEL env
	// → 本机部署 .env（ark coding deepseek-v4.1-flash，对齐 swarm config get_config
	// 的 env 装载语义）→ 内置智谱免费档 glm-4.5-flash
	apiKey := os.Getenv("LLM_API_KEY")
	apiBase := os.Getenv("LLM_API_BASE")
	modelName := os.Getenv("LLM_MODEL")
	if apiKey == "" {
		envConfig := loadSwarmEnvConfig()
		if envConfig.apiKey != "" {
			apiKey = envConfig.apiKey
			apiBase = envConfig.apiBase
			modelName = envConfig.modelName
		}
	}
	if apiKey == "" {
		apiKey = configpanel.ZhipuBuiltinAPIKey
		apiBase = configpanel.ZhipuAPIBase
		modelName = "glm-4.5-flash"
	}
	llmConfig := &symphony.LLMConfig{
		Model:             modelName,
		ModelClientConfig: map[string]any{"client_provider": "llm_OpenAI", "api_key": apiKey, "api_base": apiBase},
		ModelConfigObj:    map[string]any{"model_name": modelName},
	}
	root := s.T().TempDir()
	// 技能目录 fixture（scanner 需要 skills_root 存在且含 SKILL.md）
	for _, name := range []string{"alpha", "beta"} {
		dir := filepath.Join(root, "skills", name)
		s.Require().NoError(os.MkdirAll(dir, 0o755))
		s.Require().NoError(os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: "+name+"\ndescription: D\n---\nbody"), 0o644))
	}
	svc := symphony.NewSwarmSymphonyService()
	// 真模型注入：ConfigProvider 提供路径 + models.defaults（LLMConfigFromDefaultModel 消费）
	config := swarmcommon.SymphonyConfigFromDict(map[string]any{
		"paths": map[string]any{"skills_root": root + "/skills", "graph_dir": root + "/graph"},
		"models": map[string]any{"defaults": []any{map[string]any{
			"is_default":          true,
			"model_client_config": map[string]any{"client_provider": "llm_OpenAI", "api_key": apiKey, "api_base": apiBase},
			"model_config_obj":    map[string]any{"model_name": modelName},
		}}},
	})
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

// loadSwarmEnvConfig 读本机部署 .env 的模型端点（对齐 swarm config env 装载；
// key 只在本进程内存使用，不落日志）。
func loadSwarmEnvConfig() (result struct{ apiKey, apiBase, modelName string }) {
	candidates := []string{
		"/root/.uapclaw/config/.env",
		os.Getenv("HOME") + "/.uapclaw/config/.env",
	}
	for _, path := range candidates {
		if _, statErr := os.Stat(path); statErr != nil {
			continue
		}
		_ = dotenv.Load(path)
		apiKey := strings.TrimSpace(os.Getenv("API_KEY"))
		apiBase := strings.TrimSpace(os.Getenv("API_BASE"))
		modelName := strings.TrimSpace(os.Getenv("MODEL_NAME"))
		if apiKey != "" && apiBase != "" && modelName != "" {
			result.apiKey = apiKey
			result.apiBase = apiBase
			result.modelName = modelName
			return result
		}
	}
	return result
}
