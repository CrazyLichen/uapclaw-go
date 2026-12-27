//go:build integration && llm

package real_llm

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	ceconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/config"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	hconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/harness_config"
	obssetup "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/observability"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/evolution"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// TeamContextEvolutionRealSuite 24.4 批2 TeamContextEvolutionRail 真实 LLM 集成套件。
type TeamContextEvolutionRealSuite struct {
	isuite.RealLLMSuite
}

func TestTeamContextEvolutionRealSuite(t *testing.T) {
	suite.Run(t, new(TeamContextEvolutionRealSuite))
}

// setTeamRealConfig 把真实配置写入 context_evolver ceconfig。
func (s *TeamContextEvolutionRealSuite) setTeamRealConfig() func() {
	s.T().Helper()
	s.Require().NotNil(s.RealClientConfig)
	s.Require().NotNil(s.RealModelConfig)
	s.Require().NotNil(s.RealEmbeddingConfig)
	ceconfig.Set("API_KEY", s.RealClientConfig.APIKey)
	ceconfig.Set("API_BASE", s.RealClientConfig.APIBase)
	ceconfig.Set("MODEL_NAME", s.RealModelConfig.ModelName)
	ceconfig.Set("EMBEDDING_API_KEY", s.RealEmbeddingConfig.APIKey)
	ceconfig.Set("EMBEDDING_API_BASE", s.RealEmbeddingConfig.BaseURL)
	ceconfig.Set("EMBEDDING_MODEL", s.RealEmbeddingConfig.ModelName)
	return func() {
		for _, k := range []string{
			"API_KEY", "API_BASE", "MODEL_NAME",
			"EMBEDDING_API_KEY", "EMBEDDING_API_BASE", "EMBEDDING_MODEL",
		} {
			ceconfig.Delete(k)
		}
	}
}

// TestTeamContextEvolution_真实LLM_LeaderSpecialist 验证真实 TaskMemoryService
// 自建双层 JSON 落盘：specialist 写个人库并交接 buffer，leader 合成写共享库。
func (s *TeamContextEvolutionRealSuite) TestTeamContextEvolution_真实LLM_LeaderSpecialist() {
	s.SkipIfNoRealLLM()
	s.SkipIfNoEmbedding()
	defer s.setTeamRealConfig()()

	model, err := s.NewRealModel()
	s.Require().NoError(err)
	ctx, cancel := context.WithTimeout(s.Ctx, 10*time.Minute)
	defer cancel()

	existed, err := obssetup.AcquireObservability(&obs.ObservabilityConfig{
		Enabled: true, Exporter: "file", SampleRate: 1.0, TracesDir: s.T().TempDir(),
	})
	s.Require().NoError(err)
	if !existed {
		defer obssetup.ReleaseObservability()
	}

	memoryRoot := s.T().TempDir()
	teamID := "real_team_" + time.Now().Format("150405")
	buffer := evolution.NewTeamInsightBuffer()

	specRail, err := evolution.NewTeamContextEvolutionRail(
		teamID, "specialist", nil, nil,
		evolution.WithTeamMemoryDir(memoryRoot),
		evolution.WithTeamInsightBuffer(buffer),
	)
	s.Require().NoError(err)
	leaderRail, err := evolution.NewTeamContextEvolutionRail(
		teamID, "leader", nil, nil,
		evolution.WithTeamMemoryDir(memoryRoot),
		evolution.WithTeamInsightBuffer(buffer),
		evolution.WithTeamLeader(true),
	)
	s.Require().NoError(err)

	newAgent := func(id string, rail *evolution.TeamContextEvolutionRail) *harness.DeepAgent {
		s.T().Helper()
		agent, err := harness.CreateDeepAgent(ctx, hconfig.CreateDeepAgentParams{
			Card:           agentschema.NewAgentCard(agentschema.WithAgentID(id)),
			Model:          model,
			Rails:          []agentinterfaces.AgentRail{rail},
			EnableTaskLoop: true,
			MaxIterations:  1,
		})
		s.Require().NoError(err)
		return agent
	}
	runTurn := func(agent *harness.DeepAgent, rail *evolution.TeamContextEvolutionRail, sessionID, query string) string {
		s.T().Helper()
		rail.SetTaskStatus("resolved")
		sess := session.NewSession(session.WithSessionID(sessionID), session.WithEnvs(map[string]any{}))
		s.Require().NoError(sess.PreRun(ctx))
		runCtx, rootSpan := obssetup.OpenAgentRunSpan(ctx, sessionID, "agent", "", "", "", 0, nil)
		answer := ""
		var runErr error
		defer func() {
			obssetup.CloseAgentRunSpan(rootSpan, sessionID, &answer, runErr, "", "")
			sess.PostRun(ctx)
		}()
		result, err := agent.Invoke(runCtx, map[string]any{"query": query}, agentinterfaces.WithSession(sess))
		runErr = err
		s.Require().NoError(err)
		s.Require().NotNil(result)
		if out, ok := result["output"].(string); ok {
			answer = out
		}
		return answer
	}

	// 第 1 轮：specialist 写个人库 JSON 并交接 insight 到 buffer
	specAgent := newAgent("team_real_spec_"+teamID, specRail)
	specialistAnswer := runTurn(specAgent, specRail, "team-real-spec-"+teamID, "Diagnose why the unit tests fail.")
	s.Require().NotEmpty(strings.TrimSpace(specialistAnswer))

	specJSON := filepath.Join(memoryRoot, teamID, "specialist.json")
	s.Require().FileExists(specJSON, "specialist 个人库 JSON 应落盘")
	specRaw, err := os.ReadFile(specJSON)
	s.Require().NoError(err)
	s.NotEmpty(strings.TrimSpace(string(specRaw)))

	handedOff := buffer.Drain()
	s.NotEmpty(handedOff, "specialist 应向团队 buffer 交接 insight")
	// 放回 buffer 供 leader 合成（测试探针不消耗交接语义）
	for _, entry := range handedOff {
		buffer.Add(entry)
	}

	// 第 2 轮：leader 写个人库 + drain buffer 合成共享库 JSON
	leaderAgent := newAgent("team_real_leader_"+teamID, leaderRail)
	leaderAnswer := runTurn(leaderAgent, leaderRail, "team-real-leader-"+teamID, "Synthesize team findings into shared playbook.")
	s.Require().NotEmpty(strings.TrimSpace(leaderAnswer))

	leaderJSON := filepath.Join(memoryRoot, teamID, "leader.json")
	sharedJSON := filepath.Join(memoryRoot, teamID, "shared.json")
	s.Require().FileExists(leaderJSON)
	s.Require().FileExists(sharedJSON, "leader 合成后共享库 JSON 应落盘")
	sharedRaw, err := os.ReadFile(sharedJSON)
	s.Require().NoError(err)
	s.NotEmpty(strings.TrimSpace(string(sharedRaw)))
	s.Empty(buffer.Drain(), "leader 合成后 buffer 应排空")
}
