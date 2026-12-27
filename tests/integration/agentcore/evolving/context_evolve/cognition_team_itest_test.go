//go:build integration

package contextevolve_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	ceconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/config"
	ceschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/schema"
	ceservice "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/service"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	hconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/harness_config"
	obssetup "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/observability"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/evolution"
	"github.com/uapclaw/uapclaw-go/tests/integration/mockllm"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// CognitionTeamEvolutionITSuite 24.4 批2 Cognition quickstart + Team rail 确定性集成套件。
// 跨 extensions/context_evolver + harness/rails/evolution + core/single_agent 子系统；
// 网络边界仅 mock OpenAI HTTP 端点（/chat/completions 与 embedding 根路径）。
type CognitionTeamEvolutionITSuite struct {
	isuite.AgentSuite
}

func TestCognitionTeamEvolutionITSuite(t *testing.T) {
	suite.Run(t, new(CognitionTeamEvolutionITSuite))
}

func (s *CognitionTeamEvolutionITSuite) SetupSuite() {
	s.AgentSuite.SetupSuite()
}

func (s *CognitionTeamEvolutionITSuite) TearDownSuite() {
	s.AgentSuite.TearDownSuite()
}

// fakeOpenAIServer 最小 OpenAI 兼容 HTTP 端点：
//   - /chat/completions：按 prompt 关键字返回 Cognition 所需 JSON；
//   - 其他路径（embedding APIBase 直连）：返回固定 embedding。
type fakeOpenAIServer struct {
	server *httptest.Server
	mu     sync.Mutex
	paths  []string
}

func newFakeOpenAIServer(t *testing.T) *fakeOpenAIServer {
	t.Helper()
	f := &fakeOpenAIServer{}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.Path)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")

		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			prompt := string(body)
			content := "ok"
			switch {
			case strings.Contains(prompt, "JSON classification engine"):
				content = `{"domain":"python","intent":"debug","other":"pdb"}`
			case strings.Contains(prompt, "expert AI ontologist"):
				content = `{"domain":"python","intent":"debug","other":"pdb"}`
			case strings.Contains(prompt, "expert AI behavior analyst"):
				content = `{"description":"Debug Python with pdb.","experience":["Always use pdb for debugging Python.","Inspect variables with pbp."]}`
			}
			resp := map[string]any{
				"id": "chatcmpl-it", "object": "chat.completion", "created": 1, "model": "mock-model",
				"choices": []map[string]any{
					{"index": 0, "message": map[string]any{"role": "assistant", "content": content}, "finish_reason": "stop"},
				},
				"usage": map[string]any{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
			}
			_ = json.NewEncoder(w).Encode(resp)
			return
		}

		// embedding 响应：按 input 数量返回同数量向量
		var req struct {
			Input any `json:"input"`
		}
		_ = json.Unmarshal(body, &req)
		count := 1
		if arr, ok := req.Input.([]any); ok && len(arr) > 0 {
			count = len(arr)
		}
		data := make([]map[string]any, 0, count)
		for i := 0; i < count; i++ {
			data = append(data, map[string]any{"index": i, "embedding": []float64{0.6 + float64(i)*0.01, 0.8}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	return f
}

// pathCount 返回指定路径被访问次数。
func (f *fakeOpenAIServer) pathCount(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, p := range f.paths {
		if p == path {
			n++
		}
	}
	return n
}

// teamFakeMemoryService 团队集成测试用记忆服务（实现 taskMemoryServicer）。
type teamFakeMemoryService struct {
	mu sync.Mutex

	loadCalls []string
	retrieve  *ceservice.RetrieveResult
	summarize []*ceservice.SummarizeResult

	retrieveCalls []string
	summarizeArgs []teamSummarizeArg
}

// teamSummarizeArg 记录团队分工 summarize 调用参数。
type teamSummarizeArg struct {
	userID       string
	matts        string
	query        string
	trajectories []string
	extra        map[string]any
}

// Retrieve 实现 taskMemoryServicer。
func (f *teamFakeMemoryService) Retrieve(_ context.Context, userID string, _ string) (*ceservice.RetrieveResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.retrieveCalls = append(f.retrieveCalls, userID)
	if f.retrieve != nil {
		return f.retrieve, nil
	}
	return &ceservice.RetrieveResult{UserID: userID}, nil
}

// LoadMemories 实现 taskMemoryServicer。
func (f *teamFakeMemoryService) LoadMemories(_ context.Context, userID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loadCalls = append(f.loadCalls, userID)
	return nil
}

// SummaryAlgorithm 实现 taskMemoryServicer。
func (f *teamFakeMemoryService) SummaryAlgorithm() string { return "ACE" }

// Summarize 实现 taskMemoryServicer。
func (f *teamFakeMemoryService) Summarize(
	_ context.Context, userID string, matts string, query string, trajectories []string, extraKwargs ...map[string]any,
) (*ceservice.SummarizeResult, error) {
	extra := map[string]any{}
	for _, kw := range extraKwargs {
		for k, v := range kw {
			extra[k] = v
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.summarizeArgs = append(f.summarizeArgs, teamSummarizeArg{
		userID: userID, matts: matts, query: query,
		trajectories: append([]string(nil), trajectories...), extra: extra,
	})
	if len(f.summarize) > 0 {
		res := f.summarize[0]
		f.summarize = f.summarize[1:]
		return res, nil
	}
	return &ceservice.SummarizeResult{UserID: userID, Query: query}, nil
}

// summarizeCalls 返回 summarize 调用参数副本。
func (f *teamFakeMemoryService) summarizeCalls() []teamSummarizeArg {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]teamSummarizeArg(nil), f.summarizeArgs...)
}

// retrieveUsers 返回 retrieve 调用 userID 列表副本。
func (f *teamFakeMemoryService) retrieveUsers() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.retrieveCalls...)
}

// acquireObservability 开启 OTel 文件导出（与 Metis 集成套件一致）。
func (s *CognitionTeamEvolutionITSuite) acquireObservability() {
	s.T().Helper()
	existed, err := obssetup.AcquireObservability(&obs.ObservabilityConfig{
		Enabled: true, Exporter: "file", SampleRate: 1.0, TracesDir: s.T().TempDir(),
	})
	s.Require().NoError(err)
	if !existed {
		s.T().Cleanup(obssetup.ReleaseObservability)
	}
}

// newTeamAgent 创建挂载 Team rail 的 DeepAgent。
func (s *CognitionTeamEvolutionITSuite) newTeamAgent(rail *evolution.TeamContextEvolutionRail) *harness.DeepAgent {
	s.T().Helper()
	agent, err := s.NewDeepAgentForTest(s.Ctx, hconfig.CreateDeepAgentParams{
		Rails:          []agentinterfaces.AgentRail{rail},
		EnableTaskLoop: true,
		MaxIterations:  1,
	})
	s.Require().NoError(err)
	return agent
}

// runAgentTurn 运行一轮带运行根 span 的 Invoke。
func (s *CognitionTeamEvolutionITSuite) runAgentTurn(agent *harness.DeepAgent, sessionID, query string) {
	s.T().Helper()
	sess := s.NewTestSession(sessionID)
	s.Require().NoError(sess.PreRun(s.Ctx))
	runCtx, rootSpan := obssetup.OpenAgentRunSpan(s.Ctx, sessionID, "agent", "", "", "", 0, nil)
	answer := ""
	var runErr error
	defer func() {
		obssetup.CloseAgentRunSpan(rootSpan, sessionID, &answer, runErr, "", "")
		sess.PostRun(s.Ctx)
	}()
	_, runErr = agent.Invoke(runCtx, map[string]any{"query": query}, agentinterfaces.WithSession(sess))
	s.Require().NoError(runErr)
}

// TestCognitionQuickstart_AddRetrieveSummarizeAndRail 验证 Cognition quickstart 完整链路与 JSON 落盘。
func (s *CognitionTeamEvolutionITSuite) TestCognitionQuickstart_AddRetrieveSummarizeAndRail() {
	ctx := s.Ctx
	server := newFakeOpenAIServer(s.T())
	defer server.server.Close()

	// 固定 embedding 配置指向 mock HTTP 服务
	ceconfig.Set("API_KEY", "test-llm-key")
	ceconfig.Set("EMBEDDING_API_KEY", "test-embed-key")
	ceconfig.Set("EMBEDDING_API_BASE", server.server.URL)
	defer func() {
		ceconfig.Delete("API_KEY")
		ceconfig.Delete("EMBEDDING_API_KEY")
		ceconfig.Delete("EMBEDDING_API_BASE")
	}()

	memoryRoot := s.T().TempDir()
	persistTemplate := filepath.Join(memoryRoot, "{algo_name}", "{user_id}.json")
	newSvc := func() *ceservice.TaskMemoryService {
		svc, err := ceservice.NewTaskMemoryService(
			ceservice.WithRetrievalAlgo("cognition"),
			ceservice.WithSummaryAlgo("cognition"),
			ceservice.WithPersistType("json"),
			ceservice.WithPersistPath(persistTemplate),
			ceservice.WithAPIKey("test-llm-key"),
			ceservice.WithAPIBase(server.server.URL),
			ceservice.WithLLMModel("mock-model"),
			ceservice.WithEmbeddingModel("mock-embed"),
		)
		s.Require().NoError(err)
		return svc
	}

	svc := newSvc()
	query := "How to debug python?"
	desc := "Debug Python with pdb"
	addResult, err := svc.AddMemory(ctx, "user1", ceservice.AddMemoryRequest{
		Content:     "Use pdb to debug Python tasks.",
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
	s.Contains(addResult.MemoryID, "cognition_user1_")

	// 落盘 JSON: memories/cognition/user1.json
	dataPath := filepath.Join(memoryRoot, "cognition", "user1.json")
	raw, err := os.ReadFile(dataPath)
	s.Require().NoError(err)
	s.Contains(string(raw), "exp_memory")
	s.Contains(string(raw), "Use pdb to debug Python tasks.")

	// 新建 service 从 JSON 加载后检索
	svc2 := newSvc()
	s.Require().NoError(svc2.LoadMemories(ctx, "user1"))
	playbook, err := svc2.GetPlaybook(ctx, "user1")
	s.Require().NoError(err)
	s.Equal(1, playbook.MemoryCount)
	s.Equal("user1", playbook.UserID)

	retrieved, err := svc2.Retrieve(ctx, "user1", "debug python")
	s.Require().NoError(err)
	s.NotNil(retrieved)
	s.Equal("success", retrieved.Status)
	s.Equal("Cognition", retrieved.Algorithm)
	s.Require().Len(retrieved.RetrievedMemory, 1)
	cogRetrieved, ok := retrieved.RetrievedMemory[0].(ceschema.CognitionRetrievedMemory)
	s.Require().True(ok)
	s.Contains(cogRetrieved.Description, "pdb")
	s.Contains(cogRetrieved.Experience, "Use pdb to debug Python tasks.")
	s.Contains(retrieved.MemoryString, "Use pdb to debug Python tasks.")

	// 摘要（Cognition 真实流程 + mock HTTP LLM/embedding）
	summarized, err := svc2.Summarize(ctx, "user1", "none", "debug python",
		[]string{"USER: debug python\nTHOUGHT: use pdb\nANSWER: done"},
		map[string]any{"is_correct": []bool{true}, "score": []float64{1.0}},
	)
	s.Require().NoError(err)
	s.Equal("success", summarized.Status)
	s.Require().Len(summarized.Memories, 1)
	cogMem, ok := summarized.Memories[0].(ceschema.CognitionMemory)
	s.Require().True(ok)
	s.NotEmpty(cogMem.Description)
	s.Contains(cogMem.Experience, "Always use pdb for debugging Python.")
	s.Equal("python", cogMem.Attributes["domain"])

	// 旧 ContextEvolutionRail quickstart 装配可跑 Before/After 任务迭代
	rail := evolution.NewContextEvolutionRail(ctx, "user1", svc2)
	callbacks := rail.GetCallbacks()
	inputs := &agentinterfaces.TaskIterationInputs{Query: "debug python", Result: map[string]any{}}
	cbc := agentinterfaces.NewAgentCallbackContext(nil, inputs, nil)
	s.Require().NoError(callbacks[agentinterfaces.CallbackBeforeTaskIteration](ctx, cbc))
	s.GreaterOrEqual(rail.MemoriesUsed(), 1)
	s.Require().NoError(callbacks[agentinterfaces.CallbackAfterTaskIteration](ctx, cbc))
	s.Equal(rail.MemoriesUsed(), inputs.Result["memories_used"])
}

// TestTeamRail_SpecialistLeaderHandoff 验证团队双层记忆：specialist 写个人库+交接，
// leader 额外合成共享库；共享库唯一写者语义。
func (s *CognitionTeamEvolutionITSuite) TestTeamRail_SpecialistLeaderHandoff() {
	s.acquireObservability()
	s.MockLLM.ResetCalls()

	buffer := evolution.NewTeamInsightBuffer()
	personalSpec := &teamFakeMemoryService{
		retrieve: &ceservice.RetrieveResult{
			RetrievedMemory: []ceschema.MemoryItem{
				ceschema.ACERetrievedMemory{ID: "spec-p1", Content: "specialist personal exp"},
			},
		},
		summarize: []*ceservice.SummarizeResult{
			{Memories: []ceschema.MemoryInterface{
				ceschema.ACEMemory{ID: "spec-a1", Content: "specialist insight"},
			}},
		},
	}
	sharedSpec := &teamFakeMemoryService{}
	personalLeader := &teamFakeMemoryService{
		retrieve: &ceservice.RetrieveResult{
			RetrievedMemory: []ceschema.MemoryItem{
				ceschema.ACERetrievedMemory{ID: "leader-p1", Content: "leader personal exp"},
			},
		},
		summarize: []*ceservice.SummarizeResult{
			{Memories: []ceschema.MemoryInterface{
				ceschema.ACEMemory{ID: "leader-a1", Content: "leader insight"},
			}},
		},
	}
	sharedLeader := &teamFakeMemoryService{}

	specRail, err := evolution.NewTeamContextEvolutionRail(
		"it_team", "specialist", personalSpec, sharedSpec,
		evolution.WithTeamInsightBuffer(buffer),
	)
	s.Require().NoError(err)
	leaderRail, err := evolution.NewTeamContextEvolutionRail(
		"it_team", "leader", personalLeader, sharedLeader,
		evolution.WithTeamInsightBuffer(buffer),
		evolution.WithTeamLeader(true),
	)
	s.Require().NoError(err)
	s.Equal("it_team:specialist", specRail.PersonalNamespace())
	s.Equal("it_team", leaderRail.SharedNamespace())

	// 模型响应：每个 agent 一轮文本回复
	s.MockLLM.SetResponses(
		mockllm.CreateTextResponse("specialist done"),
		mockllm.CreateTextResponse("leader done"),
	)

	specialistAgent := s.newTeamAgent(specRail)
	leaderAgent := s.newTeamAgent(leaderRail)

	specRail.SetTaskStatus("resolved")
	s.runAgentTurn(specialistAgent, "team-spec-"+time.Now().Format("150405.000000"), "diagnose the failing test")

	specSummaries := personalSpec.summarizeCalls()
	s.Require().Len(specSummaries, 1)
	s.Equal("it_team:specialist", specSummaries[0].userID)
	s.Equal("diagnose the failing test", specSummaries[0].query)
	s.Equal("none", specSummaries[0].matts)
	s.Require().Len(specSummaries[0].trajectories, 1)
	s.Contains(specSummaries[0].trajectories[0], "diagnose the failing test")
	s.Equal([]bool{true}, specSummaries[0].extra["is_correct"])
	s.Equal([]float64{1.0}, specSummaries[0].extra["score"])
	// specialist 不写共享库
	s.Empty(sharedSpec.summarizeCalls())
	// specialist 双库检索命名空间
	s.Equal([]string{"it_team:specialist"}, personalSpec.retrieveUsers())
	s.Equal([]string{"it_team"}, sharedSpec.retrieveUsers())

	// leader 一轮：写个人库 + 交接 + drain buffer 合成共享库
	leaderRail.SetTaskStatus("resolved")
	s.runAgentTurn(leaderAgent, "team-leader-"+time.Now().Format("150405.000000"), "synthesize team experience")

	leaderSummaries := personalLeader.summarizeCalls()
	s.Require().Len(leaderSummaries, 1)
	s.Equal("it_team:leader", leaderSummaries[0].userID)
	s.Equal([]bool{true}, leaderSummaries[0].extra["is_correct"])

	sharedSummaries := sharedLeader.summarizeCalls()
	s.Require().Len(sharedSummaries, 1)
	sharedCall := sharedSummaries[0]
	s.Equal("it_team", sharedCall.userID)
	s.Equal("none", sharedCall.matts)
	s.Equal("synthesize team experience", sharedCall.query)
	s.Equal("resolved", sharedCall.extra["task_status"])
	s.Require().Len(sharedCall.trajectories, 1)
	synthesis := sharedCall.trajectories[0]
	s.Contains(synthesis, "Team synthesis — consolidated from 2 specialist contributions:")
	s.Contains(synthesis, "- [specialist]")
	s.Contains(synthesis, "specialist insight")
	s.Contains(synthesis, "- [leader]")
	s.Contains(synthesis, "leader insight")
	// buffer 已排空
	s.Empty(buffer.Drain())
}
