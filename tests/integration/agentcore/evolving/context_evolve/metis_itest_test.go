//go:build integration

package context_evolve_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	cecontracts "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/context_evolve_call/contracts"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/context_evolve_call/metis"
	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	hconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/harness_config"
	obssetup "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/observability"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/evolution"
	"github.com/uapclaw/uapclaw-go/tests/integration/mockllm"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// MetisContextEvolveITSuite 24.4 Metis 读注入+写落盘确定性集成套件。
// 跨 harness/DeepAgent + harness/rails/evolution + agent_evolving/optimizer + core/foundation/llm 子系统。
type MetisContextEvolveITSuite struct {
	isuite.AgentSuite
}

func TestMetisContextEvolveITSuite(t *testing.T) {
	suite.Run(t, new(MetisContextEvolveITSuite))
}

func (s *MetisContextEvolveITSuite) SetupSuite() {
	s.AgentSuite.SetupSuite()
}

func (s *MetisContextEvolveITSuite) TearDownSuite() {
	s.AgentSuite.TearDownSuite()
}

func (s *MetisContextEvolveITSuite) newMockModel() *llm.Model {
	s.T().Helper()
	model, err := llm.NewModel(s.ClientConfig, s.ModelConfig)
	s.Require().NoError(err)
	return model
}

func (s *MetisContextEvolveITSuite) newAgentWithRail(rail *evolution.MetisContextEvolveRail) *harness.DeepAgent {
	s.T().Helper()
	// 不传固定 Card：AgentSuite.NewDeepAgentForTest 生成全局唯一 ID，
	// 避免 callback 框架按 agentID 归集导致跨用例 rail 泄漏
	agent, err := s.NewDeepAgentForTest(s.Ctx, hconfig.CreateDeepAgentParams{
		Rails:          []agentinterfaces.AgentRail{rail},
		EnableTaskLoop: true,
		MaxIterations:  1,
	})
	s.Require().NoError(err)
	return agent
}

func (s *MetisContextEvolveITSuite) acquireObservability() {
	s.T().Helper()
	existed, err := obssetup.AcquireObservability(&obs.ObservabilityConfig{
		Enabled: true, Exporter: "file", SampleRate: 1.0, TracesDir: s.T().TempDir(),
	})
	s.Require().NoError(err)
	if !existed {
		s.T().Cleanup(obssetup.ReleaseObservability)
	}
}

func (s *MetisContextEvolveITSuite) invokeWithRootSpan(agent *harness.DeepAgent, sessionID, query string) {
	s.T().Helper()
	sess := s.NewTestSession(sessionID)
	runCtx, rootSpan := obssetup.OpenAgentRunSpan(s.Ctx, sessionID, "agent", "", "", "", 0, nil)
	answer := ""
	var runErr error
	defer func() { obssetup.CloseAgentRunSpan(rootSpan, sessionID, &answer, runErr, "", "") }()
	_, runErr = agent.Invoke(runCtx, map[string]any{"query": query}, agentinterfaces.WithSession(sess))
	s.Require().NoError(runErr)
}

func (s *MetisContextEvolveITSuite) observedPrompts() []string {
	s.T().Helper()
	prompts := []string{}
	for i := 0; i < s.MockLLM.InvokeCallCount(); i++ {
		if rec := s.MockLLM.GetInvokeCall(i); rec != nil {
			prompts = append(prompts, mockllm.FlattenMessages(rec.Messages))
		}
	}
	for i := 0; i < s.MockLLM.StreamCallCount(); i++ {
		if rec := s.MockLLM.GetStreamCall(i); rec != nil {
			prompts = append(prompts, mockllm.FlattenMessages(rec.Messages))
		}
	}
	return prompts
}

func (s *MetisContextEvolveITSuite) commitSeedTip(store *metis.MetisMemoryStore, userID, tipID, content string) {
	s.T().Helper()
	delta := &metis.MetisMemoryDelta{
		UserID: userID, TaskID: "seed-task",
		State: &metis.EvolveState{Tips: []metis.Tip{
			&metis.EnvironmentTip{BaseTip: metis.BaseTip{
				ID: tipID, SourceTaskIDs: []string{"seed-task"}, Content: content, Category: metis.TipCategoryEnvironment,
			}},
		}},
		NewTipIDs: []string{tipID},
	}
	s.Require().NoError(store.Commit(context.Background(), cecontracts.ContextEvolveRecord{
		ScopeID: userID, Algorithm: metis.MetisAlgorithmID, Payload: delta,
	}))
}

func (s *MetisContextEvolveITSuite) TestMetisContextEvolveIT_读注入与写落盘闭环() {
	s.acquireObservability()
	s.MockLLM.ResetCalls()
	persistDir := s.T().TempDir()
	store := metis.NewMetisMemoryStore(metis.WithPersistDir(&persistDir))
	s.commitSeedTip(store, "it_user", "seeded_tip", "Seeded deterministic fact.")
	model := s.newMockModel()
	rail, err := evolution.NewMetisContextEvolveRail(evolution.MetisContextEvolveRailOptions{
		LLM:             model,
		Model:           "mock-model",
		UserID:          "it_user",
		Store:           store,
		AsyncEvolution:  evolution.MetisBoolPtr(false),
		OutcomeResolver: evolution.DefaultOutcomeResolver,
	})
	s.Require().NoError(err)
	defer rail.Close()

	managerJSON, _ := json.Marshal(map[string]any{
		"selected_tip_ids":  []string{"seeded_tip"},
		"selected_tool_ids": []string{},
	})
	reflectJSON := `[{"action":"create","id":"reflected_tip","label":"ENVIRONMENT","content":"learned deterministic fact","source":"success"}]`
	s.MockLLM.SetResponses(
		mockllm.CreateTextResponse(string(managerJSON)),
		mockllm.CreateTextResponse("done"),
		mockllm.CreateTextResponse("analysis...\n```json\n"+reflectJSON+"\n```"),
	)

	agent := s.newAgentWithRail(rail)
	s.invokeWithRootSpan(agent, "metis_itest_"+time.Now().Format("150405.000000"), "run deterministic task")

	state, err := store.LoadStateTyped("it_user")
	s.Require().NoError(err)
	ids := []string{}
	for _, tip := range state.Tips {
		ids = append(ids, tip.Base().ID)
	}
	s.Contains(ids, "seeded_tip")
	s.Contains(ids, "reflected_tip")
	s.Contains(state.RecentQueries, "run deterministic task")

	prompts := s.observedPrompts()
	s.Require().NotEmpty(prompts)
	joined := strings.Join(prompts, "\n---\n")
	s.Contains(joined, "Seeded deterministic fact.")
	s.Contains(joined, "## Distilled Knowledge", "会话 LLM 系统提示词应含注入的 Metis 知识块")

	// 快照 JSON 落盘核对
	rawState, err := store.LoadState(s.Ctx, "it_user")
	s.Require().NoError(err)
	s.NotNil(rawState)
}

func (s *MetisContextEvolveITSuite) TestMetisContextEvolveIT_空库不调Manager仍演进落盘() {
	s.acquireObservability()
	s.MockLLM.ResetCalls()
	persistDir := s.T().TempDir()
	store := metis.NewMetisMemoryStore(metis.WithPersistDir(&persistDir))
	model := s.newMockModel()
	rail, err := evolution.NewMetisContextEvolveRail(evolution.MetisContextEvolveRailOptions{
		LLM:             model,
		Model:           "mock-model",
		UserID:          "it_empty",
		Store:           store,
		AsyncEvolution:  evolution.MetisBoolPtr(false),
		OutcomeResolver: evolution.DefaultOutcomeResolver,
	})
	s.Require().NoError(err)
	defer rail.Close()

	// 空库时 before_task_iteration 不调 Manager：队列首项直接给会话 LLM
	reflectJSON := `[{"action":"create","id":"first_tip","label":"ENVIRONMENT","content":"first learned fact","source":"success"}]`
	s.MockLLM.SetResponses(
		mockllm.CreateTextResponse("done"),
		mockllm.CreateTextResponse("```json\n"+reflectJSON+"\n```"),
	)
	agent := s.newAgentWithRail(rail)
	s.invokeWithRootSpan(agent, "metis_itest_empty_"+time.Now().Format("150405.000000"), "fresh task")

	state, err := store.LoadStateTyped("it_empty")
	s.Require().NoError(err)
	s.Contains(state.RecentQueries, "fresh task")
	found := false
	for _, tip := range state.Tips {
		if tip.Base().ID == "first_tip" {
			found = true
		}
	}
	s.True(found, "应产生 first_tip")
}
