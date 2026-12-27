//go:build integration && llm

package real_llm

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/context_evolve_call/metis"
	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	hconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/harness_config"
	obssetup "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/observability"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/evolution"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// MetisContextEvolveRealSuite 24.4 Metis 真实 LLM agent 级集成套件。
type MetisContextEvolveRealSuite struct {
	isuite.RealLLMSuite
}

func TestMetisContextEvolveRealSuite(t *testing.T) {
	suite.Run(t, new(MetisContextEvolveRealSuite))
}

func (s *MetisContextEvolveRealSuite) TestMetis_真实LLM_读注入与写落盘() {
	s.SkipIfNoRealLLM()
	model, err := s.NewRealModel()
	s.Require().NoError(err)

	persistDir := s.T().TempDir()
	userID := "metis_real_" + time.Now().Format("150405.000000")
	store := metis.NewMetisMemoryStore(metis.WithPersistDir(&persistDir))
	rail, err := evolution.NewMetisContextEvolveRail(evolution.MetisContextEvolveRailOptions{
		LLM:             model,
		Model:           s.RealModelConfig.ModelName,
		UserID:          userID,
		Store:           store,
		AsyncEvolution:  evolution.MetisBoolPtr(false),
		OutcomeResolver: evolution.DefaultOutcomeResolver,
	})
	s.Require().NoError(err)
	defer rail.Close()

	ctx, cancel := context.WithTimeout(s.Ctx, 4*time.Minute)
	defer cancel()
	existed, err := obssetup.AcquireObservability(&obs.ObservabilityConfig{
		Enabled: true, Exporter: "file", SampleRate: 1.0, TracesDir: s.T().TempDir(),
	})
	s.Require().NoError(err)
	if !existed {
		defer obssetup.ReleaseObservability()
	}

	agent, err := harness.CreateDeepAgent(ctx, hconfig.CreateDeepAgentParams{
		Card:           agentschema.NewAgentCard(agentschema.WithAgentID("metis_real_"+userID), agentschema.WithAgentName("MetisRealAgent")),
		Model:          model,
		Rails:          []agentinterfaces.AgentRail{rail},
		EnableTaskLoop: true,
		MaxIterations:  1,
	})
	s.Require().NoError(err)

	runTurn := func(sessionID, query string) {
		s.T().Helper()
		sess := session.NewSession(session.WithSessionID(sessionID), session.WithEnvs(map[string]any{}))
		s.Require().NoError(sess.PreRun(ctx))
		runCtx, rootSpan := obssetup.OpenAgentRunSpan(ctx, sessionID, "agent", "", "", "", 0, nil)
		answer := ""
		var runErr error
		defer func() { obssetup.CloseAgentRunSpan(rootSpan, sessionID, &answer, runErr, "", "") }()
		result, invokeErr := agent.Invoke(runCtx, map[string]any{"query": query}, agentinterfaces.WithSession(sess))
		runErr = invokeErr
		s.Require().NoError(invokeErr)
		s.NotNil(result)
		if out, ok := result["output"].(string); ok {
			answer = out
		}
	}

	query1 := "Reply with the single word alpha."
	runTurn("metis-real-s1-"+userID, query1)

	state, err := store.LoadStateTyped(userID)
	s.Require().NoError(err)
	s.Require().NotEmpty(state.RecentQueries)
	s.Contains(state.RecentQueries[0], "alpha")

	query2 := "Reply with the single word beta."
	runTurn("metis-real-s2-"+userID, query2)
	state2, err := store.LoadStateTyped(userID)
	s.Require().NoError(err)
	s.GreaterOrEqual(len(state2.RecentQueries), 2)
	s.Contains(joinStrings(state2.RecentQueries), "beta")

	// 快照 JSON v2 落盘核对
	files, err := os.ReadDir(persistDir)
	s.Require().NoError(err)
	s.Require().NotEmpty(files)
	raw, err := os.ReadFile(filepath.Join(persistDir, files[0].Name()))
	s.Require().NoError(err)
	var snapshot map[string]any
	s.Require().NoError(json.Unmarshal(raw, &snapshot))
	s.Equal(float64(2), snapshot["version"])
	s.IsType([]any{}, snapshot["tips"])
	s.IsType([]any{}, snapshot["tools"])

	// Close 释放单写者槽位后可重建同用户 rail
	rail.Close()
	rail2, err := evolution.NewMetisContextEvolveRail(evolution.MetisContextEvolveRailOptions{
		LLM: model, Model: s.RealModelConfig.ModelName, UserID: userID, Store: store,
	})
	s.Require().NoError(err)
	rail2.Close()
}

func joinStrings(items []string) string {
	out := ""
	for _, item := range items {
		out += item + "\n"
	}
	return out
}
