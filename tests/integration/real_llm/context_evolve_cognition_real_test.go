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
	ceschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/schema"
	ceservice "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/service"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	hconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/harness_config"
	obssetup "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/observability"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/evolution"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// CognitionRealSuite 24.4 批2 Cognition quickstart 真实 LLM + 真实 embedding 集成套件。
type CognitionRealSuite struct {
	isuite.RealLLMSuite
}

func TestCognitionRealSuite(t *testing.T) {
	suite.Run(t, new(CognitionRealSuite))
}

// setCognitionRealConfig 把 RealLLMSuite 的真实配置写入 context_evolver ceconfig。
func (s *CognitionRealSuite) setCognitionRealConfig() func() {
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

// newCognitionRealService 构造真实 LLM/embedding 的 Cognition TaskMemoryService。
func (s *CognitionRealSuite) newCognitionRealService(persistTemplate string) *ceservice.TaskMemoryService {
	s.T().Helper()
	svc, err := ceservice.NewTaskMemoryService(
		ceservice.WithRetrievalAlgo("cognition"),
		ceservice.WithSummaryAlgo("cognition"),
		ceservice.WithPersistType("json"),
		ceservice.WithPersistPath(persistTemplate),
		ceservice.WithAPIKey(s.RealClientConfig.APIKey),
		ceservice.WithAPIBase(s.RealClientConfig.APIBase),
		ceservice.WithLLMModel(s.RealModelConfig.ModelName),
		ceservice.WithEmbeddingModel(s.RealEmbeddingConfig.ModelName),
	)
	s.Require().NoError(err)
	return svc
}

// TestCognition_真实LLM_AddRetrieveSummarize 验证 Cognition 全链：add_memory(attributes)
// → JSON 落盘 → 新 service load → retrieve → summarize（CognitionMemory）。
func (s *CognitionRealSuite) TestCognition_真实LLM_AddRetrieveSummarize() {
	s.SkipIfNoRealLLM()
	s.SkipIfNoEmbedding()
	defer s.setCognitionRealConfig()()

	ctx, cancel := context.WithTimeout(s.Ctx, 4*time.Minute)
	defer cancel()
	userID := "cog_real_user"
	memoryRoot := s.T().TempDir()
	persistTemplate := filepath.Join(memoryRoot, "{algo_name}", "{user_id}.json")
	svc := s.newCognitionRealService(persistTemplate)

	query := "How to debug a Python script?"
	desc := "Debug Python using pdb"
	addResult, err := svc.AddMemory(ctx, userID, ceservice.AddMemoryRequest{
		Content:     "Use python -m pdb script.py to debug.",
		Query:       &query,
		Description: &desc,
		Attributes: map[string]any{
			"domain": "python",
			"intent": "debug",
			"other":  "pdb",
		},
	})
	s.Require().NoError(err)
	s.Equal("success", addResult.Status)
	s.Equal("Cognition", addResult.Algorithm)
	s.Contains(addResult.MemoryID, "cognition_"+userID+"_")
	// 第二次手动记忆（不同属性域）
	query2 := "How to benchmark Go code?"
	desc2 := "Benchmark Go code"
	_, err = svc.AddMemory(ctx, userID, ceservice.AddMemoryRequest{
		Content:     "Use go test -bench=. to benchmark.",
		Query:       &query2,
		Description: &desc2,
		Attributes: map[string]any{
			"domain": "go",
			"intent": "performance",
			"other":  "benchmark",
		},
	})
	s.Require().NoError(err)

	// JSON 落盘
	dataPath := filepath.Join(memoryRoot, "cognition", userID+".json")
	raw, err := os.ReadFile(dataPath)
	s.Require().NoError(err)
	s.Contains(string(raw), "exp_memory")
	s.Contains(string(raw), "python -m pdb")

	// 新 service 加载后检索
	svc2 := s.newCognitionRealService(persistTemplate)
	s.Require().NoError(svc2.LoadMemories(ctx, userID))
	playbook, err := svc2.GetPlaybook(ctx, userID)
	s.Require().NoError(err)
	s.Equal(2, playbook.MemoryCount)

	retrieved, err := svc2.Retrieve(ctx, userID, "debug python script with pdb")
	s.Require().NoError(err)
	s.Require().NotNil(retrieved)
	s.Equal("success", retrieved.Status)
	s.Equal("Cognition", retrieved.Algorithm)
	s.NotEmpty(retrieved.RetrievedMemory, "真实 LLM 检索应返回记忆")
	s.NotEmpty(strings.TrimSpace(retrieved.MemoryString))
	foundCognition := false
	for _, item := range retrieved.RetrievedMemory {
		if _, ok := item.(ceschema.CognitionRetrievedMemory); ok {
			foundCognition = true
			break
		}
	}
	s.True(foundCognition, "检索条目类型应为 CognitionRetrievedMemory")

	// 摘要生成真实 CognitionMemory
	summarized, err := svc2.Summarize(ctx, userID, "none", "debug python script with pdb",
		[]string{"USER: How to debug a Python script?\nTHOUGHT: Run python -m pdb script.py to debug.\nANSWER: Used pdb."},
		map[string]any{"is_correct": []bool{true}, "score": []float64{1.0}},
	)
	s.Require().NoError(err)
	s.Equal("success", summarized.Status)
	s.Require().NotEmpty(summarized.Memories, "Cognition summarize 应返回记忆对象")
	cogMem, ok := summarized.Memories[0].(ceschema.CognitionMemory)
	s.Require().True(ok)
	s.NotEmpty(cogMem.Description)
	s.NotEmpty(cogMem.Experience)
	s.NotEmpty(cogMem.Attributes, "LLM 自由字段只做非空断言")
}

// TestCognition_真实LLM_QuickstartRailInvoke 验证旧 ContextEvolutionRail + Cognition
// TaskMemoryService 装配真实 DeepAgent 跑一轮 invoke。
func (s *CognitionRealSuite) TestCognition_真实LLM_QuickstartRailInvoke() {
	s.SkipIfNoRealLLM()
	s.SkipIfNoEmbedding()
	defer s.setCognitionRealConfig()()

	model, err := s.NewRealModel()
	s.Require().NoError(err)
	ctx, cancel := context.WithTimeout(s.Ctx, 5*time.Minute)
	defer cancel()

	memoryRoot := s.T().TempDir()
	persistTemplate := filepath.Join(memoryRoot, "{algo_name}", "{user_id}.json")
	svc := s.newCognitionRealService(persistTemplate)
	userID := "cog_real_rail_user"
	query := "Reply with the single word ok."
	desc := "Reply ok"
	_, err = svc.AddMemory(ctx, userID, ceservice.AddMemoryRequest{
		Content:     "Reply with single word ok for connectivity checks.",
		Query:       &query,
		Description: &desc,
	})
	s.Require().NoError(err)

	rail := evolution.NewContextEvolutionRail(ctx, userID, svc, evolution.WithAutoSummarize(false))
	agent, err := harness.CreateDeepAgent(ctx, hconfig.CreateDeepAgentParams{
		Card:           agentschema.NewAgentCard(agentschema.WithAgentID("cognition_real_rail_" + userID)),
		Model:          model,
		Rails:          []agentinterfaces.AgentRail{rail},
		EnableTaskLoop: true,
		MaxIterations:  1,
	})
	s.Require().NoError(err)

	existed, err := obssetup.AcquireObservability(&obs.ObservabilityConfig{
		Enabled: true, Exporter: "file", SampleRate: 1.0, TracesDir: s.T().TempDir(),
	})
	s.Require().NoError(err)
	if !existed {
		defer obssetup.ReleaseObservability()
	}

	sess := session.NewSession(session.WithSessionID("cognition-real-rail-sess"), session.WithEnvs(map[string]any{}))
	s.Require().NoError(sess.PreRun(ctx))
	runCtx, rootSpan := obssetup.OpenAgentRunSpan(ctx, "cognition-real-rail-sess", "agent", "", "", "", 0, nil)
	answer := ""
	var runErr error
	defer func() { obssetup.CloseAgentRunSpan(rootSpan, "cognition-real-rail-sess", &answer, runErr, "", "") }()
	result, runErr := agent.Invoke(runCtx, map[string]any{"query": query}, agentinterfaces.WithSession(sess))
	s.Require().NoError(runErr)
	s.NotNil(result)
	if out, ok := result["output"].(string); ok {
		answer = out
	}
	s.NotEmpty(answer)
	s.GreaterOrEqual(rail.MemoriesUsed(), 0)
}
