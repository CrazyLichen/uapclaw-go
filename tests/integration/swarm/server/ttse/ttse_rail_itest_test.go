//go:build integration

package ttse_itest

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/ttse"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/evolution"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/diagnosis"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

type TTSEIntegrationSuite struct {
	isuite.BaseIntegrationSuite
	dataDir string
}

func TestTTSEIntegrationSuite(t *testing.T) {
	suite.Run(t, new(TTSEIntegrationSuite))
}

func (s *TTSEIntegrationSuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()
	s.dataDir = s.T().TempDir()
	s.T().Setenv("UAPCLAW_DATA_DIR", s.dataDir)
	path.ResetCache()
	ttse.ResetSharedStoresForTest()
}

func (s *TTSEIntegrationSuite) TearDownSuite() {
	ttse.ResetSharedStoresForTest()
	path.ResetCache()
	s.BaseIntegrationSuite.TearDownSuite()
}

func testUsableModel() *llm.Model {
	return &llm.Model{ClientConfig: &llmschema.ModelClientConfig{
		APIKey:  "sk-test",
		APIBase: "https://api.openai.com/v1",
	}}
}

// TestA_Adapter装配读路径与卸载 覆盖 adapter→evolution→ttse 装配/工具注册/卸载。
func (s *TTSEIntegrationSuite) TestA_Adapter装配读路径与卸载() {
	ctx := context.Background()
	d := adapter.NewDeepAdapter()
	d.SetModelForTest(testUsableModel(), "test-model")
	agent := harness.NewDeepAgent(agentschema.NewAgentCard(agentschema.WithAgentName("ttse-itest")))
	d.SetInstanceForTest(agent)
	d.SetConfigSnapshotsForTest(map[string]any{}, map[string]any{
		"react": map[string]any{"ttse": map[string]any{"enabled": true, "evolve_enabled": true, "inject_enabled": true}},
	})

	d.UpdateAgentRails(ctx, "sess-it", "agent.work.normal")
	rail := d.ResolveTTSERail(ctx, "sess-it")
	require.NotNil(s.T(), rail)
	require.True(s.T(), rail.EvolveEnabled())
	require.True(s.T(), rail.Config().InjectEnabled)
	require.NotNil(s.T(), agent.AbilityManager().Get(ttse.TTSEConsultToolName), "ttse_consult 应已注册")

	// 关闭开关后卸载 rail 与工具。
	d.SetConfigSnapshotsForTest(map[string]any{}, map[string]any{
		"react": map[string]any{"ttse": map[string]any{"enabled": false}},
	})
	d.UpdateAgentRails(ctx, "sess-it", "agent.work.normal")
	require.Nil(s.T(), d.ResolveTTSERail(ctx, "sess-it"))
	require.Nil(s.T(), agent.AbilityManager().Get(ttse.TTSEConsultToolName))
}

type ttseSkipDetector struct {
	called chan struct{}
}

func (d *ttseSkipDetector) Detect(_ context.Context, _ *trajectory.Trajectory, _ []map[string]any, _ map[string]any, _ *ttse.SuccessDetectContext) (ttse.SuccessOutcome, error) {
	select {
	case <-d.called:
	default:
		close(d.called)
	}
	return ttse.SuccessOutcome{Outcome: "skip", Reason: "itest-skip"}, nil
}

// TestB_诊断触发真Rail与运行时查找 覆盖 diagnosis→runtime→evolution 真触发链。
func (s *TTSEIntegrationSuite) TestB_诊断触发真Rail与运行时查找() {
	ctx := context.Background()
	cfg := ttse.NewTTSEConfig()
	cfg.StorePath = filepath.Join(s.dataDir, ".ttse", "work", "bank.json")
	det := &ttseSkipDetector{called: make(chan struct{})}
	rail := evolution.NewTTSERail(testUsableModel(), "test-model", cfg, evolution.WithTTSESuccessDetector(det))

	// AgentManager 空表查找 → nil；runtime facade 零值解析 → nil。
	am := runtime.NewAgentManager()
	require.Nil(s.T(), am.GetAgentForSessionNowait("web", "sess-none"))
	var facade runtime.UapClawSwarm
	require.Nil(s.T(), facade.ResolveTTSERail(ctx, "sess-none"))

	resp := diagnosis.TriggerTtseInduction(ctx, am, "web", "sess-it-ttse", []map[string]any{{
		"id": "sig-1", "outcome": "success", "score": 0.9, "task_query": "fix it",
		"messages": []map[string]any{{"role": "user", "content": "fix it"}},
	}}, nil, func(context.Context, *runtime.UapClawSwarm, string) diagnosis.TTSERailHandle {
		return rail
	})
	require.Equal(s.T(), true, resp["ok"])
	select {
	case <-det.called:
	case <-time.After(2 * time.Second):
		s.T().Fatal("TTSE rail 归纳入口未被调用")
	}
	require.Equal(s.T(), "triggered", resp["payload"].(map[string]any)["results"].(map[string]any)["sig-1"].(map[string]any)["result"])

	// 无 rail → TTSE_UNAVAILABLE。
	unavailable := diagnosis.TriggerTtseInduction(ctx, am, "web", "sess-it-ttse", []map[string]any{{
		"id": "sig-1", "messages": []any{map[string]any{"role": "user", "content": "x"}},
	}}, nil, func(context.Context, *runtime.UapClawSwarm, string) diagnosis.TTSERailHandle { return nil })
	require.Equal(s.T(), false, unavailable["ok"])
	require.Equal(s.T(), "TTSE_UNAVAILABLE", unavailable["code"])
}
