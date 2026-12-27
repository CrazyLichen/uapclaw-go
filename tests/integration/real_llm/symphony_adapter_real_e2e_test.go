//go:build integration && llm

package real_llm

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/evolution"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
	symphonyrails "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/rails/symphony"
	swarmtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
	swarmsymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// SymphonyAdapterRealSuite 真实模型 e2e：单 Agent 工具暴露 + Code plan 接线 + 真实模型 compose。
type SymphonyAdapterRealSuite struct {
	isuite.RealLLMSuite
}

// TestSymphonyAdapterRealSuite 套件入口。
func TestSymphonyAdapterRealSuite(t *testing.T) {
	suite.Run(t, new(SymphonyAdapterRealSuite))
}

// setupSymphonyRealEnv 写真实模型 + Symphony 配置的隔离数据目录与全局配置缝。
func (s *SymphonyAdapterRealSuite) setupSymphonyRealEnv() (string, string) {
	t := s.T()
	apiKey := os.Getenv("LLM_API_KEY")
	apiBase := os.Getenv("LLM_API_BASE")
	modelName := os.Getenv("LLM_MODEL_NAME")
	provider := os.Getenv("LLM_MODEL_PROVIDER")
	if apiKey == "" || apiBase == "" || modelName == "" {
		t.Fatal("需要 LLM_API_KEY/LLM_API_BASE/LLM_MODEL_NAME")
	}
	if provider == "" {
		provider = "OpenAI"
	}
	dataDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", dataDir)
	pathutil.ResetCache()
	// 保持点单例绑定旧 TempDir 会导致 PreRun 建表 disk I/O/缺表，按 AdapterTestEnv 先例重置。
	adapter.ResetPersistentCheckpointer()
	t.Cleanup(pathutil.ResetCache)
	resDir, err := filepath.Abs("../../../resources")
	s.Require().NoError(err)
	t.Setenv("UAPCLAW_RESOURCES_DIR", resDir)
	_, err = workspace.Prepare(workspace.InitOption{WorkspaceDir: dataDir, Language: "zh"})
	s.Require().NoError(err)

	skills := filepath.Join(dataDir, "agent", "workspace", "skills")
	graph := filepath.Join(dataDir, "graph")
	skillDir := filepath.Join(skills, "real-demo")
	s.Require().NoError(os.MkdirAll(skillDir, 0o755))
	s.Require().NoError(os.MkdirAll(graph, 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(skillDir, "SKILL.md"),
		[]byte("---\nname: real-demo\ndescription: 真实模型演示技能\n---\n# Real Demo\n"), 0o644))

	cfgYAML := fmt.Sprintf(`preferred_language: zh
symphony:
  enabled: true
  paths:
    skills_root: %s
    graph_dir: %s
  evolution:
    flow:
      enabled: true
models:
  defaults:
    - is_default: true
      model_client_config:
        client_provider: %s
        client_id: real_symphony_e2e
        model_name: %s
        api_key: %s
        api_base: %s
        timeout: 300
        verify_ssl: false
modes:
  code:
    tools: []
    rails: []
react:
  agent_name: main_agent
`, skills, graph, provider, modelName, apiKey, apiBase)
	cfgPath := filepath.Join(dataDir, "config", "config.yaml")
	s.Require().NoError(os.MkdirAll(filepath.Dir(cfgPath), 0o755))
	s.Require().NoError(os.WriteFile(cfgPath, []byte(cfgYAML), 0o600))

	rawCfg := map[string]any{
		"models": map[string]any{"defaults": []any{map[string]any{
			"is_default": true,
			"model_client_config": map[string]any{
				"client_provider": provider, "model_name": modelName,
				"api_key": apiKey, "api_base": apiBase, "client_id": "real_symphony_e2e",
			},
			"model_config_obj": map[string]any{"model_name": modelName},
		}}},
		"symphony": map[string]any{
			"enabled":   true,
			"paths":     map[string]any{"skills_root": skills, "graph_dir": graph},
			"evolution": map[string]any{"flow": map[string]any{"enabled": true}},
		},
	}
	swarmcommon.SetSymphonyConfigLoader(func() (map[string]any, error) { return rawCfg, nil })
	t.Cleanup(func() { swarmcommon.SetSymphonyConfigLoader(nil) })
	return dataDir, graph
}

// installRealSymphonyService 装配隔离真实 Symphony 服务单例。
func (s *SymphonyAdapterRealSuite) installRealSymphonyService(dataDir, graph string) {
	prev := swarmtools.GetSwarmSymphonyService()
	s.T().Cleanup(func() { swarmtools.SetSwarmSymphonyService(prev) })
	scfg := swarmcommon.SymphonyConfigFromDict(map[string]any{
		"enabled": true,
		"paths": map[string]any{
			"skills_root": filepath.Join(dataDir, "agent", "workspace", "skills"),
			"graph_dir":   graph,
		},
		"evolution": map[string]any{"flow": map[string]any{"enabled": true}},
	})
	svc := swarmsymphony.NewSwarmSymphonyService()
	svc.ConfigProvider = func() (*swarmcommon.SymphonyConfig, error) { return scfg, nil }
	s.T().Cleanup(func() { _ = svc.Close() })
	swarmtools.SetSwarmSymphonyService(svc)
}

// TestAdapterReal_单Agent工具暴露与真实模型调用
func (s *SymphonyAdapterRealSuite) TestAdapterReal_单Agent工具暴露与真实模型调用() {
	s.SkipIfNoRealLLM()
	dataDir, graph := s.setupSymphonyRealEnv()
	s.installRealSymphonyService(dataDir, graph)
	ctx, cancel := context.WithTimeout(s.Ctx, 10*time.Minute)
	defer cancel()

	d := adapter.NewDeepAdapter()
	d.MarkAsSessionScoped("real-symphony-e2e")
	s.Require().NoError(d.CreateInstance(ctx, map[string]any{}, "agent.work.plan", "", nil))
	defer func() { _ = d.Cleanup() }()
	rails := d.Instance().FindRailsByType(
		reflect.TypeOf(&symphonyrails.SymphonyOrchestrationRail{}),
		reflect.TypeOf(&evolution.SymphonyGraphEvolutionRail{}),
	)
	s.Len(rails, 2)
	names := map[string]bool{}
	for _, ability := range d.Instance().ReactAgent().AbilityManager().List() {
		names[ability.AbilityName()] = true
	}
	for _, want := range []string{"symphony_read_graph", "symphony_refresh_graph", "symphony_compose_graph"} {
		s.True(names[want], "真实模型环境应暴露工具 %s", want)
	}
	params, err := json.Marshal(map[string]any{
		"query": "请先调用 symphony_read_graph 工具，然后只回复工具结果显示的图谱是否存在（存在/不存在）。",
		"mode":  "agent.work.plan",
	})
	s.Require().NoError(err)
	req := schema.NewAgentRequest("req-real-symphony", "web",
		schema.ReqMethodChatSend, params,
		schema.WithAgentSessionID("real-symphony-e2e"))
	resp, err := d.ProcessMessageImpl(ctx, req, map[string]any{
		"query": "请先调用 symphony_read_graph 工具，然后只回复工具结果显示的图谱是否存在（存在/不存在）。",
		"mode":  "agent.work.plan",
	})
	s.Require().NoError(err)
	s.Require().NotNil(resp)
	s.True(resp.OK, "真实模型调用应成功: %+v", resp.Payload)
}

// TestAdapterReal_CodePlans工具接线 CodeAdapter 真实配置可装配且暴露 Symphony 工具。
func (s *SymphonyAdapterRealSuite) TestAdapterReal_CodePlans工具接线() {
	s.SkipIfNoRealLLM()
	dataDir, graph := s.setupSymphonyRealEnv()
	s.installRealSymphonyService(dataDir, graph)
	ctx, cancel := context.WithTimeout(s.Ctx, 5*time.Minute)
	defer cancel()

	c := adapter.NewCodeAdapter()
	c.MarkAsSessionScoped("real-code-e2e")
	s.Require().NoError(c.CreateInstance(ctx, map[string]any{}, "agent.code.plan", "plan", nil))
	defer func() { _ = c.Cleanup() }()
	names := map[string]bool{}
	for _, ability := range c.Instance().ReactAgent().AbilityManager().List() {
		names[ability.AbilityName()] = true
	}
	for _, want := range []string{"symphony_read_graph", "symphony_refresh_graph", "symphony_compose_graph"} {
		s.True(names[want], "CodeAdapter 应暴露工具 %s", want)
	}
	rails := c.Instance().FindRailsByType(reflect.TypeOf(&symphonyrails.SymphonyOrchestrationRail{}))
	s.Len(rails, 1, "CodeAdapter 应挂载编排 rail")
}

// e2eFakeFingerprintService 服务级 compose 真实模型测试用指纹替身。
type e2eFakeFingerprintService struct{}

func (s *e2eFakeFingerprintService) Build(_ context.Context, _ bool) (orchestration.FingerprintArtifactLike, error) {
	return &e2eFakeFingerprintArtifact{}, nil
}

type e2eFakeFingerprintArtifact struct{}

func (a *e2eFakeFingerprintArtifact) Fingerprints() ([]*fingerprint.Fingerprint, []*models.CapabilityFingerprint) {
	return []*fingerprint.Fingerprint{
		{Type: "skill", ID: "reporter", Name: "Reporter", Outputs: []fingerprint.ArtifactSpec{{Name: "report", Type: "text"}}},
		{Type: "skill", ID: "summarizer", Name: "Summarizer", Inputs: []fingerprint.ParameterSpec{{Name: "report", Type: "text"}}},
	}, nil
}

func (a *e2eFakeFingerprintArtifact) SourceSnapshot() *models.SourceSnapshot { return nil }

// TestAdapterReal_ComposePlannedGraph 真实模型服务级 compose planned_graph JGF 结构。
func (s *SymphonyAdapterRealSuite) TestAdapterReal_ComposePlannedGraph() {
	s.SkipIfNoRealLLM()
	model, err := s.NewRealModel()
	s.Require().NoError(err)
	root := s.T().TempDir()
	cfg, err := orchestration.DefaultOrchestrationConfig()
	s.Require().NoError(err)
	svc, err := orchestration.NewOrchestrationService(orchestration.ServiceParams{
		GraphArtifactRoot:  root,
		CapabilityProvider: nil,
		Model:              model,
		Config:             cfg,
		FingerprintService: &e2eFakeFingerprintService{},
	})
	s.Require().NoError(err)
	_, err = svc.Build(s.Ctx, true, nil, nil, nil)
	s.Require().NoError(err)
	result, err := svc.Plan(s.Ctx, "please generate a report", nil, "cn", nil, nil, nil, "", nil, "", "fast", nil)
	s.Require().NoError(err)
	planned, ok := result["planned_graph"].(map[string]any)
	s.Require().True(ok, "应有 planned_graph: %v", result)
	graph, ok := planned["graph"].(map[string]any)
	s.Require().True(ok)
	s.Equal("planned_graph", graph["type"])
	s.Equal(true, graph["directed"])
}
