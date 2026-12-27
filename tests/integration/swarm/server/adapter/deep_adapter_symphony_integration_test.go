//go:build integration

package adapter_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/evolution"
	symphonyrails "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/rails/symphony"
	swarmtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
	swarmsymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter"
	"github.com/uapclaw/uapclaw-go/tests/integration/mockllm"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
	"github.com/uapclaw/uapclaw-go/tests/integration/testhelpers"
)

// SymphonyAdapterIntegrationSuite 真实 adapter + 真实 SwarmSymphonyService 链路。
type SymphonyAdapterIntegrationSuite struct {
	isuite.BaseIntegrationSuite
	env *testhelpers.AdapterTestEnv
	svc *swarmsymphony.SwarmSymphonyService
}

// TestSymphonyAdapterIntegrationSuite 套件入口。
func TestSymphonyAdapterIntegrationSuite(t *testing.T) {
	suite.Run(t, new(SymphonyAdapterIntegrationSuite))
}

// SetupTest 隔离目录、真实服务与配置。
func (s *SymphonyAdapterIntegrationSuite) SetupTest() {
	s.env = testhelpers.NewAdapterTestEnv(s.T(), s.MockLLM, "mock_symphony_adapter")
	skills := filepath.Join(s.env.DataDir, "agent", "workspace", "skills")
	graph := filepath.Join(s.env.DataDir, "graph")
	skillDir := filepath.Join(skills, "demo")
	s.Require().NoError(os.MkdirAll(skillDir, 0o755))
	s.Require().NoError(os.MkdirAll(graph, 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(skillDir, "SKILL.md"),
		[]byte("---\nname: demo\ndescription: 演示技能\n---\n# Demo\n"), 0o644))

	cfgYAML := `models:
  defaults:
    - model_client_config:
        model_name: mock-model
        client_provider: ` + s.env.Provider + `
        api_key: mock-api-key
        api_base: http://127.0.0.1:1
        client_id: ` + s.env.Provider + `
      is_default: true
symphony:
  enabled: true
  paths:
    skills_root: ` + skills + `
    graph_dir: ` + graph + `
  evolution:
    flow:
      enabled: true
modes:
  code:
    tools: []
    rails: []
react:
  agent_name: main_agent
`
	s.Require().NoError(os.WriteFile(
		filepath.Join(s.env.DataDir, "config", "config.yaml"), []byte(cfgYAML), 0o644))

	rawCfg := map[string]any{
		"models": map[string]any{"defaults": []any{map[string]any{
			"is_default": true,
			"model_client_config": map[string]any{
				"client_provider": s.env.Provider, "model_name": "mock-model",
				"api_key": "mock-api-key", "api_base": "http://127.0.0.1:1", "client_id": s.env.Provider,
			},
			"model_config_obj": map[string]any{"model_name": "mock-model"},
		}}},
		"symphony": map[string]any{
			"enabled":   true,
			"paths":     map[string]any{"skills_root": skills, "graph_dir": graph},
			"evolution": map[string]any{"flow": map[string]any{"enabled": true}},
		},
	}
	swarmcommon.SetSymphonyConfigLoader(func() (map[string]any, error) { return rawCfg, nil })
	s.T().Cleanup(func() { swarmcommon.SetSymphonyConfigLoader(nil) })

	prev := swarmtools.GetSwarmSymphonyService()
	s.T().Cleanup(func() { swarmtools.SetSwarmSymphonyService(prev) })
	scfg := swarmcommon.SymphonyConfigFromDict(map[string]any{
		"enabled":   true,
		"paths":     map[string]any{"skills_root": skills, "graph_dir": graph},
		"evolution": map[string]any{"flow": map[string]any{"enabled": true}},
	})
	s.svc = swarmsymphony.NewSwarmSymphonyService()
	s.svc.ConfigProvider = func() (*swarmcommon.SymphonyConfig, error) { return scfg, nil }
	s.T().Cleanup(func() { _ = s.svc.Close() })
	swarmtools.SetSwarmSymphonyService(s.svc)
}

// newDeepAdapter 构造 session-scoped 真实 DeepAdapter。
func (s *SymphonyAdapterIntegrationSuite) newDeepAdapter() *adapter.DeepAdapter {
	d := adapter.NewDeepAdapter()
	d.MarkAsSessionScoped("itest-symphony")
	s.Require().NoError(d.CreateInstance(s.Ctx, map[string]any{}, "agent.work.plan", "", nil))
	s.T().Cleanup(func() { _ = d.Cleanup() })
	return d
}

// TestSymphonyAdapter_真实服务_工具与双rail装配 验证三工具与两 rail 挂载。
func (s *SymphonyAdapterIntegrationSuite) TestSymphonyAdapter_真实服务_工具与双rail装配() {
	d := s.newDeepAdapter()
	rails := d.Instance().FindRailsByType(
		reflect.TypeOf(&symphonyrails.SymphonyOrchestrationRail{}),
		reflect.TypeOf(&evolution.SymphonyGraphEvolutionRail{}),
	)
	s.Len(rails, 2, "应挂载编排 rail 与执行图演进 rail")
	names := map[string]bool{}
	for _, ability := range d.Instance().ReactAgent().AbilityManager().List() {
		names[ability.AbilityName()] = true
	}
	for _, want := range []string{"symphony_read_graph", "symphony_refresh_graph", "symphony_compose_graph"} {
		s.True(names[want], "工具应注册: %s", want)
	}
}

// TestSymphonyAdapter_真实服务_工具调用链 真实 tool_call 执行 SymphonyToolkit。
func (s *SymphonyAdapterIntegrationSuite) TestSymphonyAdapter_真实服务_工具调用链() {
	d := s.newDeepAdapter()
	s.MockLLM.SetResponses(
		mockllm.CreateToolCallResponse("symphony_read_graph", `{}`),
		mockllm.CreateTextResponse("图谱检查完成"),
	)
	params, err := json.Marshal(map[string]any{
		"query": "检查技能图谱状态", "mode": "agent.work.plan",
	})
	s.Require().NoError(err)
	req := schema.NewAgentRequest("req-symphony-itest", "itest-channel",
		schema.ReqMethodChatSend, params,
		schema.WithAgentSessionID("itest-symphony"))
	resp, err := d.ProcessMessageImpl(s.Ctx, req, map[string]any{
		"query": "检查技能图谱状态", "mode": "agent.work.plan",
	})
	s.Require().NoError(err)
	s.Require().NotNil(resp)
	s.True(resp.OK, "工具链响应应 ok: %+v", resp.Payload)
}
