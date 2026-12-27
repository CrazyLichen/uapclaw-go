package evolution

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	commonschema "github.com/uapclaw/uapclaw-go/internal/common/schema"
	ceinterface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/token"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	sessioninterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	agents "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/agents"
	saconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/config"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	ceconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/core/config"
	ceschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/schema"
	ceservice "github.com/uapclaw/uapclaw-go/internal/openuapclaw/extensions/context_evolver/service"
)

// ──────────────────────────── mock 实现 ────────────────────────────

// teamSummarizeCall 记录一次 Summarize 调用参数。
type teamSummarizeCall struct {
	userID       string
	matts        string
	query        string
	trajectories []string
	extra        map[string]any
}

// teamMockTaskMemoryService 团队 rail 测试用 memory service mock。
type teamMockTaskMemoryService struct {
	mu sync.Mutex

	loadCalls []string
	loadErr   error

	retrieveFn    func(ctx context.Context, userID string, query string) (*ceservice.RetrieveResult, error)
	retrieveCalls []teamRetrieveCall

	summarizeFn    func(ctx context.Context, userID string, matts string, query string, trajectories []string, extra map[string]any) (*ceservice.SummarizeResult, error)
	summarizeCalls []teamSummarizeCall

	summaryAlgorithm string
}

// teamRetrieveCall 记录一次 Retrieve 调用参数。
type teamRetrieveCall struct {
	userID string
	query  string
}

// Retrieve 实现 taskMemoryServicer。
func (m *teamMockTaskMemoryService) Retrieve(ctx context.Context, userID string, query string) (*ceservice.RetrieveResult, error) {
	m.mu.Lock()
	m.retrieveCalls = append(m.retrieveCalls, teamRetrieveCall{userID: userID, query: query})
	fn := m.retrieveFn
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, userID, query)
	}
	return &ceservice.RetrieveResult{UserID: userID, Query: query}, nil
}

// LoadMemories 实现 taskMemoryServicer。
func (m *teamMockTaskMemoryService) LoadMemories(_ context.Context, userID string) error {
	m.mu.Lock()
	m.loadCalls = append(m.loadCalls, userID)
	err := m.loadErr
	m.mu.Unlock()
	return err
}

// SummaryAlgorithm 实现 taskMemoryServicer。
func (m *teamMockTaskMemoryService) SummaryAlgorithm() string {
	if m.summaryAlgorithm == "" {
		return "ACE"
	}
	return m.summaryAlgorithm
}

// Summarize 实现 taskMemoryServicer。
func (m *teamMockTaskMemoryService) Summarize(
	ctx context.Context,
	userID string,
	matts string,
	query string,
	trajectories []string,
	extraKwargs ...map[string]any,
) (*ceservice.SummarizeResult, error) {
	extra := map[string]any{}
	for _, kw := range extraKwargs {
		for k, v := range kw {
			extra[k] = v
		}
	}
	m.mu.Lock()
	m.summarizeCalls = append(m.summarizeCalls, teamSummarizeCall{
		userID:       userID,
		matts:        matts,
		query:        query,
		trajectories: append([]string(nil), trajectories...),
		extra:        extra,
	})
	fn := m.summarizeFn
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, userID, matts, query, trajectories, extra)
	}
	return &ceservice.SummarizeResult{UserID: userID, Query: query}, nil
}

// teamFakeDeepAgent 在 fakeDeepAgentForWiring 基础上覆盖 ReactAgent 返回值。
type teamFakeDeepAgent struct {
	*fakeDeepAgentForWiring
	react *agents.ReActAgent
}

// ReactAgent 返回可配置的 ReActAgent。
func (f *teamFakeDeepAgent) ReactAgent() *agents.ReActAgent { return f.react }

// teamFakeContextEngine 最小 ContextEngine 测试替身。
type teamFakeContextEngine struct {
	modelCtx ceinterface.ModelContext
}

// CreateContext 返回预设 ModelContext。
func (f *teamFakeContextEngine) CreateContext(
	context.Context, string, sessioninterfaces.SessionFacade, ...ceinterface.CreateContextOption,
) (ceinterface.ModelContext, error) {
	return f.modelCtx, nil
}

// GetContext 返回预设 ModelContext。
func (f *teamFakeContextEngine) GetContext(string, string) ceinterface.ModelContext {
	return f.modelCtx
}

// CompressContext 空实现。
func (f *teamFakeContextEngine) CompressContext(
	context.Context, string, sessioninterfaces.SessionFacade, ...ceinterface.CompressContextOption,
) (*ceinterface.CompressContextResult, error) {
	return &ceinterface.CompressContextResult{}, nil
}

// ClearContext 空实现。
func (f *teamFakeContextEngine) ClearContext(context.Context, ...ceinterface.ClearContextOption) error {
	return nil
}

// SaveContexts 空实现。
func (f *teamFakeContextEngine) SaveContexts(
	context.Context, sessioninterfaces.SessionFacade, []string,
) (map[string]any, error) {
	return nil, nil
}

// UpdateModelContext 空实现。
func (f *teamFakeContextEngine) UpdateModelContext(string, int) {}

// RecoverFromModelException 空实现。
func (f *teamFakeContextEngine) RecoverFromModelException(
	context.Context, sessioninterfaces.SessionFacade, string, error, bool, int,
) bool {
	return false
}

// teamFakeModelContext 最小 ModelContext 测试替身。
type teamFakeModelContext struct {
	messages []llmschema.BaseMessage
	err      error
}

// Len 返回消息数量。
func (f *teamFakeModelContext) Len() int { return len(f.messages) }

// GetMessages 返回预设消息或错误。
func (f *teamFakeModelContext) GetMessages(int, bool) ([]llmschema.BaseMessage, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.messages, nil
}

// SetMessages 空实现。
func (f *teamFakeModelContext) SetMessages([]llmschema.BaseMessage, bool) {}

// PopMessages 空实现。
func (f *teamFakeModelContext) PopMessages(int, bool) []llmschema.BaseMessage { return nil }

// ClearMessages 空实现。
func (f *teamFakeModelContext) ClearMessages(context.Context, bool, ...ceinterface.Option) error {
	return nil
}

// AddMessages 空实现。
func (f *teamFakeModelContext) AddMessages(
	context.Context, []llmschema.BaseMessage, ...ceinterface.Option,
) ([]llmschema.BaseMessage, error) {
	return f.messages, nil
}

// GetContextWindow 空实现。
func (f *teamFakeModelContext) GetContextWindow(
	_ context.Context, sys []llmschema.BaseMessage, _ []commonschema.ToolInfoInterface, _, _ int, _ ...ceinterface.Option,
) (*ceinterface.ContextWindow, error) {
	return &ceinterface.ContextWindow{SystemMessages: sys, ContextMessages: f.messages}, nil
}

// Statistic 空实现。
func (f *teamFakeModelContext) Statistic() *ceinterface.ContextStats {
	return &ceinterface.ContextStats{}
}

// SessionID 返回固定会话 ID。
func (f *teamFakeModelContext) SessionID() string { return "sess-1" }

// ContextID 返回固定上下文 ID。
func (f *teamFakeModelContext) ContextID() string { return "default_context_id" }

// TokenCounter 空实现。
func (f *teamFakeModelContext) TokenCounter() token.TokenCounter { return nil }

// ReloaderTool 空实现。
func (f *teamFakeModelContext) ReloaderTool() tool.Tool { return nil }

// WorkspaceDir 空实现。
func (f *teamFakeModelContext) WorkspaceDir() string { return "" }

// SetSessionRef 空实现。
func (f *teamFakeModelContext) SetSessionRef(sessioninterfaces.SessionFacade) {}

// GetSessionRef 空实现。
func (f *teamFakeModelContext) GetSessionRef() sessioninterfaces.SessionFacade { return nil }

// OffloadMessages 空实现。
func (f *teamFakeModelContext) OffloadMessages(string, []llmschema.BaseMessage) {}

// SaveState 空实现。
func (f *teamFakeModelContext) SaveState() map[string]any { return nil }

// LoadState 空实现。
func (f *teamFakeModelContext) LoadState(map[string]any) {}

// CompressContext 空实现。
func (f *teamFakeModelContext) CompressContext(
	context.Context, ...ceinterface.CompressContextOption,
) (*ceinterface.CompressContextResult, error) {
	return &ceinterface.CompressContextResult{}, nil
}

// ──────────────────────────── 辅助函数 ────────────────────────────

// newTeamRailForTest 用 mock 服务构造团队 rail。
func newTeamRailForTest(
	t *testing.T,
	personal taskMemoryServicer,
	shared taskMemoryServicer,
	opts ...TeamContextEvolutionRailOption,
) *TeamContextEvolutionRail {
	t.Helper()
	r, err := NewTeamContextEvolutionRail("team1", "developer", personal, shared, opts...)
	require.NoError(t, err)
	return r
}

// newTeamTestReActAgent 创建带提示词模板的真实 ReActAgent。
func newTeamTestReActAgent(t *testing.T, cfg *saconfig.ReActAgentConfig) *agents.ReActAgent {
	t.Helper()
	card := agentschema.NewAgentCard(agentschema.WithAgentID("team-test-agent"))
	return agents.NewReActAgent(card, cfg)
}

// newTeamTestDeepAgent 包装真实 ReActAgent 为 DeepAgentInterface 测试替身。
func newTeamTestDeepAgent(t *testing.T, react *agents.ReActAgent) *teamFakeDeepAgent {
	t.Helper()
	return &teamFakeDeepAgent{teammateDeepAgentBase(t), react}
}

// teammateDeepAgentBase 构造 wiring 测试替身底壳。
func teammateDeepAgentBase(t *testing.T) *fakeDeepAgentForWiring {
	t.Helper()
	return newFakeDeepAgentForWiring(t)
}

// newTeamTestConfig 构造带 system/user 模板的合法配置。
func newTeamTestConfig() *saconfig.ReActAgentConfig {
	return saconfig.NewReActAgentConfig(
		saconfig.WithModelName("test-model"),
		saconfig.WithPromptTemplate([]map[string]any{
			{"role": "system", "content": "你是团队助手。"},
			{"role": "user", "content": "请处理任务"},
		}),
	)
}

// ──────────────────────────── TeamInsightBuffer 测试 ────────────────────────────

// TestTeamInsightBuffer_AddDrain 验证缓冲添加、排空与 nil 安全。
func TestTeamInsightBuffer_AddDrain(t *testing.T) {
	var nilBuf *TeamInsightBuffer
	nilBuf.Add(TeamInsightEntry{Role: "x"})
	assert.Nil(t, nilBuf.Drain())

	buf := NewTeamInsightBuffer()
	buf.Add(TeamInsightEntry{Role: "a", Query: "q1", Content: "c1", TaskStatus: "resolved"})
	buf.Add(TeamInsightEntry{Role: "b", Query: "q2", Content: "c2", TaskStatus: "failed"})
	entries := buf.Drain()
	require.Len(t, entries, 2)
	assert.Equal(t, "a", entries[0].Role)
	assert.Equal(t, "failed", entries[1].TaskStatus)
	assert.Empty(t, buf.Drain())
}

// TestTeamInsightBuffer_并发安全 验证多 goroutine 并发写入不丢条目。
func TestTeamInsightBuffer_并发安全(t *testing.T) {
	buf := NewTeamInsightBuffer()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf.Add(TeamInsightEntry{Role: "r", Content: "c"})
		}()
	}
	wg.Wait()
	assert.Len(t, buf.Drain(), 20)
}

// ──────────────────────────── 构造测试 ────────────────────────────

// TestNewTeamContextEvolutionRail_默认与选项 验证默认命名空间、加载与选项覆盖。
func TestNewTeamContextEvolutionRail_默认与选项(t *testing.T) {
	personal := &teamMockTaskMemoryService{}
	shared := &teamMockTaskMemoryService{}
	buf := NewTeamInsightBuffer()
	tmp := t.TempDir()

	r := newTeamRailForTest(t, personal, shared,
		WithTeamMemoryDir(tmp),
		WithTeamPersonalAlgo("reme"),
		WithTeamSharedAlgo("ace"),
		WithTeamLeader(true),
		WithTeamInsightBuffer(buf),
		WithTeamInjectMemoriesInContext(false),
		WithTeamAutoSummarize(false),
	)

	assert.Equal(t, "team1:developer", r.PersonalNamespace())
	assert.Equal(t, "team1", r.SharedNamespace())
	assert.Equal(t, 50, r.Priority())
	assert.Equal(t, 0, r.MemoriesUsed())
	assert.Equal(t, "", r.CurrentQuery())
	assert.Equal(t, tmp, r.teamMemoryDir)
	assert.Equal(t, "reme", r.personalAlgo)
	assert.Equal(t, "ace", r.sharedAlgo)
	assert.True(t, r.isTeamLeader)
	assert.Same(t, buf, r.insightBuffer)
	assert.False(t, r.injectMemoriesInContext)
	assert.False(t, r.autoSummarize)
	assert.Equal(t, []string{"team1:developer"}, personal.loadCalls)
	assert.Equal(t, []string{"team1"}, shared.loadCalls)
}

// TestNewTeamContextEvolutionRail_加载失败仅告警 验证 LoadMemories 失败不返回错误。
func TestNewTeamContextEvolutionRail_加载失败仅告警(t *testing.T) {
	personal := &teamMockTaskMemoryService{loadErr: errors.New("load fail")}
	shared := &teamMockTaskMemoryService{loadErr: errors.New("load fail")}
	r := newTeamRailForTest(t, personal, shared)
	assert.NotNil(t, r)
}

// TestNewTeamContextEvolutionRail_自建服务 验证缺省服务按 JSON 持久化路径自建。
func TestNewTeamContextEvolutionRail_自建服务(t *testing.T) {
	ceconfig.Set("API_KEY", "team-test-key")
	defer ceconfig.Delete("API_KEY")

	tmp := t.TempDir()
	r, err := NewTeamContextEvolutionRail("team2", "researcher", nil, nil,
		WithTeamMemoryDir(tmp),
		WithTeamPersonalAlgo("cognition"),
		WithTeamSharedAlgo("cognition"),
	)
	require.NoError(t, err)
	personal, ok := r.personalService.(*ceservice.TaskMemoryService)
	require.True(t, ok)
	shared, ok := r.sharedService.(*ceservice.TaskMemoryService)
	require.True(t, ok)
	assert.Equal(t, tmp+"/team2/researcher.json", personal.PersistPath())
	assert.Equal(t, tmp+"/team2/shared.json", shared.PersistPath())
	assert.Equal(t, "Cognition", personal.SummaryAlgorithm())
	assert.Equal(t, "Cognition", shared.SummaryAlgorithm())
}

// TestNewTeamContextEvolutionRail_自建服务失败 验证服务创建失败返回错误。
func TestNewTeamContextEvolutionRail_自建服务失败(t *testing.T) {
	ceconfig.Delete("API_KEY")
	orig := os.Getenv("API_KEY")
	os.Unsetenv("API_KEY")
	defer func() {
		if orig != "" {
			os.Setenv("API_KEY", orig)
		}
	}()

	_, err := NewTeamContextEvolutionRail("team3", "role", nil, nil, WithTeamMemoryDir(t.TempDir()))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "create personal TaskMemoryService")
}

// ──────────────────────────── 回调与访问器测试 ────────────────────────────

// TestTeamRail_回调与状态 验证 GetCallbacks 注册、SetTaskStatus 与 nil 上下文防护。
func TestTeamRail_回调与状态(t *testing.T) {
	personal := &teamMockTaskMemoryService{}
	shared := &teamMockTaskMemoryService{}
	r := newTeamRailForTest(t, personal, shared)

	callbacks := r.GetCallbacks()
	_, hasBefore := callbacks[agentinterfaces.CallbackBeforeTaskIteration]
	_, hasAfter := callbacks[agentinterfaces.CallbackAfterTaskIteration]
	assert.True(t, hasBefore)
	assert.True(t, hasAfter)
	// 非 *AgentCallbackContext 被包装层忽略
	assert.NoError(t, callbacks[agentinterfaces.CallbackBeforeTaskIteration](context.Background(), "bad"))
	assert.NoError(t, callbacks[agentinterfaces.CallbackAfterTaskIteration](context.Background(), 123))
	assert.NoError(t, r.BeforeTaskIteration(context.Background(), nil))
	assert.NoError(t, r.AfterTaskIteration(context.Background(), nil))

	r.SetTaskStatus("resolved")
	require.NotNil(t, r.nextTaskStatus)
	assert.Equal(t, "resolved", *r.nextTaskStatus)
}

// ──────────────────────────── BeforeTaskIteration 测试 ────────────────────────────

// TestTeamRail_BeforeTaskIteration_空查询跳过 验证空 query 与 MapInputs 不触发检索。
func TestTeamRail_BeforeTaskIteration_空查询跳过(t *testing.T) {
	personal := &teamMockTaskMemoryService{}
	shared := &teamMockTaskMemoryService{}
	r := newTeamRailForTest(t, personal, shared)

	cbc := &agentinterfaces.AgentCallbackContext{}
	cbc.SetInputs(&agentinterfaces.TaskIterationInputs{Query: ""})
	require.NoError(t, r.BeforeTaskIteration(context.Background(), cbc))
	assert.Empty(t, personal.retrieveCalls)
	assert.Empty(t, shared.retrieveCalls)

	cbc2 := &agentinterfaces.AgentCallbackContext{}
	cbc2.SetInputs(&agentinterfaces.MapInputs{Data: map[string]any{"query": "ignored"}})
	require.NoError(t, r.BeforeTaskIteration(context.Background(), cbc2))
	assert.Empty(t, personal.retrieveCalls)
}

// TestTeamRail_BeforeTaskIteration_双库合并 验证并发检索、合并块格式与 memoriesUsed。
func TestTeamRail_BeforeTaskIteration_双库合并(t *testing.T) {
	personal := &teamMockTaskMemoryService{
		retrieveFn: func(_ context.Context, userID string, query string) (*ceservice.RetrieveResult, error) {
			return &ceservice.RetrieveResult{
				UserID: userID,
				Query:  query,
				RetrievedMemory: []ceschema.MemoryItem{
					ceschema.ACERetrievedMemory{ID: "p1", Section: "general", Content: "经验A"},
					ceschema.ReMeRetrievedMemory{WhenToUse: "遇到错误", Content: "经验B"},
				},
			}, nil
		},
	}
	shared := &teamMockTaskMemoryService{
		retrieveFn: func(_ context.Context, userID string, query string) (*ceservice.RetrieveResult, error) {
			return &ceservice.RetrieveResult{
				UserID: userID,
				Query:  query,
				RetrievedMemory: []ceschema.MemoryItem{
					ceschema.CognitionRetrievedMemory{
						ID: "s1", Query: "q", Description: "d", Experience: []string{"洞察1", "洞察2"},
					},
				},
			}, nil
		},
	}
	r := newTeamRailForTest(t, personal, shared)
	cbc := &agentinterfaces.AgentCallbackContext{}
	cbc.SetInputs(&agentinterfaces.TaskIterationInputs{Query: "如何做"})

	require.NoError(t, r.BeforeTaskIteration(context.Background(), cbc))
	assert.Equal(t, 3, r.MemoriesUsed())
	assert.Equal(t, "如何做", r.CurrentQuery())
	require.Len(t, personal.retrieveCalls, 1)
	require.Len(t, shared.retrieveCalls, 1)
	assert.Equal(t, "team1:developer", personal.retrieveCalls[0].userID)
	assert.Equal(t, "team1", shared.retrieveCalls[0].userID)
	assert.Equal(t, "如何做", personal.retrieveCalls[0].query)
	assert.Equal(t, "如何做", shared.retrieveCalls[0].query)

	// 无 DeepAgent 时跳过注入但计数/查询保留
	assert.Nil(t, r.originalPromptTemplate)

	// 直接验证合并结果文本
	merged := r.mergeMemories(
		&ceservice.RetrieveResult{RetrievedMemory: []ceschema.MemoryItem{
			ceschema.ACERetrievedMemory{ID: "p1", Section: "general", Content: "经验A"},
			ceschema.ReMeRetrievedMemory{WhenToUse: "遇到错误", Content: "经验B"},
		}},
		&ceservice.RetrieveResult{RetrievedMemory: []ceschema.MemoryItem{
			ceschema.CognitionRetrievedMemory{ID: "s1", Description: "d", Experience: []string{"洞察1", "洞察2"}},
		}},
	)
	assert.Equal(t, "Personal Experience [developer]:\n  • 经验A\n  • 经验B\n\nTeam Insights:\n  • 洞察1; 洞察2", merged.MemoryString)
	assert.Len(t, merged.PersonalItems, 2)
	assert.Len(t, merged.SharedItems, 1)
	assert.Equal(t, []string{"洞察1", "洞察2"}, merged.SharedItems[0].Experience)
	assert.Equal(t, "team1:developer", merged.PersonalNamespace)
	assert.Equal(t, "team1", merged.SharedNamespace)
	assert.NotEmpty(t, merged.RetrievedAt)
}

// TestTeamRail_BeforeTaskIteration_检索错误 验证任一库检索失败时记录错误并返回。
func TestTeamRail_BeforeTaskIteration_检索错误(t *testing.T) {
	t.Run("personal 错误", func(t *testing.T) {
		personal := &teamMockTaskMemoryService{retrieveFn: func(context.Context, string, string) (*ceservice.RetrieveResult, error) {
			return nil, errors.New("p fail")
		}}
		shared := &teamMockTaskMemoryService{}
		r := newTeamRailForTest(t, personal, shared)
		cbc := &agentinterfaces.AgentCallbackContext{}
		cbc.SetInputs(&agentinterfaces.TaskIterationInputs{Query: "q"})
		require.NoError(t, r.BeforeTaskIteration(context.Background(), cbc))
		assert.Equal(t, 0, r.MemoriesUsed())
		assert.Len(t, shared.retrieveCalls, 1)
	})
	t.Run("shared 错误", func(t *testing.T) {
		personal := &teamMockTaskMemoryService{}
		shared := &teamMockTaskMemoryService{retrieveFn: func(context.Context, string, string) (*ceservice.RetrieveResult, error) {
			return nil, errors.New("s fail")
		}}
		r := newTeamRailForTest(t, personal, shared)
		cbc := &agentinterfaces.AgentCallbackContext{}
		cbc.SetInputs(&agentinterfaces.TaskIterationInputs{Query: "q"})
		require.NoError(t, r.BeforeTaskIteration(context.Background(), cbc))
		assert.Equal(t, 0, r.MemoriesUsed())
	})
	t.Run("service 为 nil", func(t *testing.T) {
		r := newTeamRailForTest(t, &teamMockTaskMemoryService{}, &teamMockTaskMemoryService{})
		r.personalService = nil
		cbc := &agentinterfaces.AgentCallbackContext{}
		cbc.SetInputs(&agentinterfaces.TaskIterationInputs{Query: "q"})
		require.NoError(t, r.BeforeTaskIteration(context.Background(), cbc))
		assert.Equal(t, 0, r.MemoriesUsed())
	})
}

// TestTeamRail_BeforeTaskIteration_提示词注入与恢复 验证注入 MEMORY CONTEXT 并在 after 恢复。
func TestTeamRail_BeforeTaskIteration_提示词注入与恢复(t *testing.T) {
	personal := &teamMockTaskMemoryService{
		retrieveFn: func(context.Context, string, string) (*ceservice.RetrieveResult, error) {
			return &ceservice.RetrieveResult{RetrievedMemory: []ceschema.MemoryItem{
				ceschema.ACERetrievedMemory{ID: "p1", Section: "general", Content: "个人经验"},
			}}, nil
		},
	}
	shared := &teamMockTaskMemoryService{
		retrieveFn: func(context.Context, string, string) (*ceservice.RetrieveResult, error) {
			return &ceservice.RetrieveResult{RetrievedMemory: []ceschema.MemoryItem{
				ceschema.CognitionRetrievedMemory{ID: "s1", Description: "d", Experience: []string{"团队洞察"}},
			}}, nil
		},
	}
	r := newTeamRailForTest(t, personal, shared)

	cfg := newTeamTestConfig()
	react := newTeamTestReActAgent(t, cfg)
	deepAgent := newTeamTestDeepAgent(t, react)
	inputs := &agentinterfaces.TaskIterationInputs{Query: "分析数据", Result: map[string]any{}}
	cbc := agentinterfaces.NewAgentCallbackContext(deepAgent, inputs, nil)

	require.NoError(t, r.BeforeTaskIteration(context.Background(), cbc))
	assert.Equal(t, 2, r.MemoriesUsed())
	require.NotNil(t, r.originalPromptTemplate)

	gotCfg, ok := react.Config().(*saconfig.ReActAgentConfig)
	require.True(t, ok)
	require.Len(t, gotCfg.PromptTemplate, 2)
	sysContent, _ := gotCfg.PromptTemplate[0]["content"].(string)
	assert.Contains(t, sysContent, "[MEMORY CONTEXT]")
	assert.Contains(t, sysContent, "Personal Experience [developer]:")
	assert.Contains(t, sysContent, "Team Insights:")
	assert.Contains(t, sysContent, "个人经验")
	assert.Contains(t, sysContent, "团队洞察")
	assert.Equal(t, "请处理任务", gotCfg.PromptTemplate[1]["content"])
	// 原始 config 调用方保持不变？ReActAgent.Configure 会替换其 cfg
	assert.Equal(t, "你是团队助手。", cfg.PromptTemplate[0]["content"])

	// AfterTaskIteration 恢复并写回 memories_used
	require.NoError(t, r.AfterTaskIteration(context.Background(), cbc))
	assert.Equal(t, 2, inputs.Result["memories_used"])
	assert.Nil(t, r.originalPromptTemplate)
	restoredCfg, ok := react.Config().(*saconfig.ReActAgentConfig)
	require.True(t, ok)
	assert.Equal(t, "你是团队助手。", restoredCfg.PromptTemplate[0]["content"])
	assert.Equal(t, "请处理任务", restoredCfg.PromptTemplate[1]["content"])
}

// TestTeamRail_BeforeTaskIteration_注入跳过分支 覆盖注入关闭/无 ReactAgent/配置类型/Configure 失败。
func TestTeamRail_BeforeTaskIteration_注入跳过分支(t *testing.T) {
	newResultMocks := func() (*teamMockTaskMemoryService, *teamMockTaskMemoryService) {
		personal := &teamMockTaskMemoryService{
			retrieveFn: func(context.Context, string, string) (*ceservice.RetrieveResult, error) {
				return &ceservice.RetrieveResult{RetrievedMemory: []ceschema.MemoryItem{
					ceschema.ACERetrievedMemory{ID: "p1", Content: "经验"},
				}}, nil
			},
		}
		shared := &teamMockTaskMemoryService{
			retrieveFn: func(context.Context, string, string) (*ceservice.RetrieveResult, error) {
				return &ceservice.RetrieveResult{}, nil
			},
		}
		return personal, shared
	}

	t.Run("注入关闭", func(t *testing.T) {
		personal, shared := newResultMocks()
		r := newTeamRailForTest(t, personal, shared, WithTeamInjectMemoriesInContext(false))
		react := newTeamTestReActAgent(t, newTeamTestConfig())
		deepAgent := newTeamTestDeepAgent(t, react)
		cbc := agentinterfaces.NewAgentCallbackContext(deepAgent,
			&agentinterfaces.TaskIterationInputs{Query: "q"}, nil)
		require.NoError(t, r.BeforeTaskIteration(context.Background(), cbc))
		assert.Nil(t, r.originalPromptTemplate)
		cfg, ok := react.Config().(*saconfig.ReActAgentConfig)
		require.True(t, ok)
		assert.Equal(t, "你是团队助手。", cfg.PromptTemplate[0]["content"])
	})

	t.Run("无 DeepAgent 实现", func(t *testing.T) {
		personal, shared := newResultMocks()
		r := newTeamRailForTest(t, personal, shared)
		cbc := &agentinterfaces.AgentCallbackContext{}
		cbc.SetInputs(&agentinterfaces.TaskIterationInputs{Query: "q"})
		require.NoError(t, r.BeforeTaskIteration(context.Background(), cbc))
		assert.Nil(t, r.originalPromptTemplate)
	})

	t.Run("ReactAgent 为 nil", func(t *testing.T) {
		personal, shared := newResultMocks()
		r := newTeamRailForTest(t, personal, shared)
		deepAgent := newTeamTestDeepAgent(t, nil)
		cbc := agentinterfaces.NewAgentCallbackContext(deepAgent,
			&agentinterfaces.TaskIterationInputs{Query: "q"}, nil)
		require.NoError(t, r.BeforeTaskIteration(context.Background(), cbc))
		assert.Nil(t, r.originalPromptTemplate)
	})

	t.Run("配置为 nil", func(t *testing.T) {
		personal, shared := newResultMocks()
		r := newTeamRailForTest(t, personal, shared)
		react := newTeamTestReActAgent(t, nil)
		deepAgent := newTeamTestDeepAgent(t, react)
		cbc := agentinterfaces.NewAgentCallbackContext(deepAgent,
			&agentinterfaces.TaskIterationInputs{Query: "q"}, nil)
		require.NoError(t, r.BeforeTaskIteration(context.Background(), cbc))
		assert.Nil(t, r.originalPromptTemplate)
	})

	t.Run("Configure 失败", func(t *testing.T) {
		personal, shared := newResultMocks()
		r := newTeamRailForTest(t, personal, shared)
		// 非法配置（ModelName 为空）使 Configure 校验失败
		invalidCfg := &saconfig.ReActAgentConfig{
			PromptTemplate: []map[string]any{{"role": "system", "content": "sys"}},
		}
		react := newTeamTestReActAgent(t, invalidCfg)
		deepAgent := newTeamTestDeepAgent(t, react)
		cbc := agentinterfaces.NewAgentCallbackContext(deepAgent,
			&agentinterfaces.TaskIterationInputs{Query: "q"}, nil)
		require.NoError(t, r.BeforeTaskIteration(context.Background(), cbc))
		assert.Nil(t, r.originalPromptTemplate)
	})
}

// ──────────────────────────── AfterTaskIteration 测试 ────────────────────────────

// newTeamTrajectoryAgent 构造可提取非空轨迹的 Agent 与 cbc。
func newTeamTrajectoryAgent(t *testing.T, inputs *agentinterfaces.TaskIterationInputs) (*teamFakeDeepAgent, *agentinterfaces.AgentCallbackContext) {
	t.Helper()
	react := newTeamTestReActAgent(t, newTeamTestConfig())
	mc := &teamFakeModelContext{messages: []llmschema.BaseMessage{
		llmschema.NewUserMessage("帮我处理数据"),
		llmschema.NewAssistantMessage("已完成处理"),
	}}
	react.SetContextEngine(&teamFakeContextEngine{modelCtx: mc})
	deepAgent := newTeamTestDeepAgent(t, react)
	cbc := agentinterfaces.NewAgentCallbackContext(deepAgent, inputs, &fakeSessionFacade{sessionID: "sess-1"})
	return deepAgent, cbc
}

// TestTeamRail_AfterTaskIteration_写个人库并交接 验证轨迹总结、缓冲交接与状态参数。
func TestTeamRail_AfterTaskIteration_写个人库并交接(t *testing.T) {
	personal := &teamMockTaskMemoryService{
		summarizeFn: func(context.Context, string, string, string, []string, map[string]any) (*ceservice.SummarizeResult, error) {
			return &ceservice.SummarizeResult{Memories: []ceschema.MemoryInterface{
				ceschema.ACEMemory{ID: "ace1", Content: "ACE 经验"},
				&ceschema.ReasoningBankMemory{Memory: []ceschema.ReasoningBankMemoryItem{
					{Title: "t1", Content: "RB 经验1"},
					{Title: "t2", Content: "RB 经验2"},
				}},
				ceschema.CognitionMemory{ID: "c1", Experience: []string{"认知经验1", "认知经验2"}},
				ceschema.ReMeMemory{Content: "ReMe 经验"},
			}}, nil
		},
	}
	shared := &teamMockTaskMemoryService{}
	buf := NewTeamInsightBuffer()
	r := newTeamRailForTest(t, personal, shared, WithTeamInsightBuffer(buf))

	r.currentQuery = "帮我处理数据"
	r.SetTaskStatus("resolved")
	inputs := &agentinterfaces.TaskIterationInputs{Query: "帮我处理数据", TaskStatus: "failed"}
	_, cbc := newTeamTrajectoryAgent(t, inputs)
	require.NoError(t, r.AfterTaskIteration(context.Background(), cbc))

	// 预置 resolved 优先于 inputs.TaskStatus=failed，且消费后清空
	assert.Nil(t, r.nextTaskStatus)
	require.Len(t, personal.summarizeCalls, 1)
	call := personal.summarizeCalls[0]
	assert.Equal(t, "team1:developer", call.userID)
	assert.Equal(t, "none", call.matts)
	assert.Equal(t, "帮我处理数据", call.query)
	require.Len(t, call.trajectories, 1)
	assert.Contains(t, call.trajectories[0], "USER: 帮我处理数据")
	assert.Contains(t, call.trajectories[0], "THOUGHT: 已完成处理")
	assert.Equal(t, []bool{true}, call.extra["is_correct"])
	assert.Equal(t, []float64{1.0}, call.extra["score"])
	assert.Nil(t, inputs.Result)

	entries := buf.Drain()
	require.Len(t, entries, 5)
	contentSet := map[string]bool{}
	for _, e := range entries {
		contentSet[e.Content] = true
		assert.Equal(t, "developer", e.Role)
		assert.Equal(t, "帮我处理数据", e.Query)
		assert.Equal(t, "resolved", e.TaskStatus)
	}
	for _, want := range []string{"ACE 经验", "RB 经验1", "RB 经验2", "认知经验1; 认知经验2", "ReMe 经验"} {
		assert.True(t, contentSet[want], "缺少缓冲条目 %q", want)
	}
	assert.Empty(t, shared.summarizeCalls)
}

// TestTeamRail_AfterTaskIteration_状态分支 验证 failed/unknown/inputs 回退与 autoSummarize=false。
func TestTeamRail_AfterTaskIteration_状态分支(t *testing.T) {
	makeService := func() *teamMockTaskMemoryService {
		return &teamMockTaskMemoryService{
			summarizeFn: func(context.Context, string, string, string, []string, map[string]any) (*ceservice.SummarizeResult, error) {
				return &ceservice.SummarizeResult{Memories: []ceschema.MemoryInterface{
					ceschema.ACEMemory{ID: "ace1", Content: "经验"},
				}}, nil
			},
		}
	}

	t.Run("failed 状态", func(t *testing.T) {
		personal := makeService()
		buf := NewTeamInsightBuffer()
		r := newTeamRailForTest(t, personal, &teamMockTaskMemoryService{}, WithTeamInsightBuffer(buf))
		r.currentQuery = "q"
		r.SetTaskStatus("failed")
		_, cbc := newTeamTrajectoryAgent(t, &agentinterfaces.TaskIterationInputs{})
		require.NoError(t, r.AfterTaskIteration(context.Background(), cbc))
		require.Len(t, personal.summarizeCalls, 1)
		assert.Equal(t, []bool{false}, personal.summarizeCalls[0].extra["is_correct"])
		assert.Equal(t, []float64{0.0}, personal.summarizeCalls[0].extra["score"])
		entries := buf.Drain()
		require.Len(t, entries, 1)
		assert.Equal(t, "failed", entries[0].TaskStatus)
	})

	t.Run("inputs.TaskStatus 回退", func(t *testing.T) {
		personal := makeService()
		buf := NewTeamInsightBuffer()
		r := newTeamRailForTest(t, personal, &teamMockTaskMemoryService{}, WithTeamInsightBuffer(buf))
		r.currentQuery = "q"
		_, cbc := newTeamTrajectoryAgent(t, &agentinterfaces.TaskIterationInputs{TaskStatus: "resolved"})
		require.NoError(t, r.AfterTaskIteration(context.Background(), cbc))
		assert.Len(t, buf.Drain(), 1)
	})

	t.Run("unknown 状态跳过交接", func(t *testing.T) {
		personal := makeService()
		buf := NewTeamInsightBuffer()
		r := newTeamRailForTest(t, personal, &teamMockTaskMemoryService{}, WithTeamInsightBuffer(buf))
		r.currentQuery = "q"
		_, cbc := newTeamTrajectoryAgent(t, &agentinterfaces.TaskIterationInputs{})
		require.NoError(t, r.AfterTaskIteration(context.Background(), cbc))
		require.Len(t, personal.summarizeCalls, 1)
		assert.Equal(t, []any{nil}, personal.summarizeCalls[0].extra["is_correct"])
		assert.Equal(t, []float64{0.0}, personal.summarizeCalls[0].extra["score"])
		assert.Empty(t, buf.Drain())
	})

	t.Run("autoSummarize=false 跳过写入", func(t *testing.T) {
		personal := makeService()
		r := newTeamRailForTest(t, personal, &teamMockTaskMemoryService{}, WithTeamAutoSummarize(false))
		r.currentQuery = "q"
		inputs := &agentinterfaces.TaskIterationInputs{Result: map[string]any{}}
		_, cbc := newTeamTrajectoryAgent(t, inputs)
		r.memoriesUsed = 4
		require.NoError(t, r.AfterTaskIteration(context.Background(), cbc))
		assert.Equal(t, 4, inputs.Result["memories_used"])
		assert.Empty(t, personal.summarizeCalls)
	})

	t.Run("currentQuery 为空跳过写入", func(t *testing.T) {
		personal := makeService()
		r := newTeamRailForTest(t, personal, &teamMockTaskMemoryService{})
		inputs := &agentinterfaces.TaskIterationInputs{Result: map[string]any{}}
		_, cbc := newTeamTrajectoryAgent(t, inputs)
		r.memoriesUsed = 2
		require.NoError(t, r.AfterTaskIteration(context.Background(), cbc))
		assert.Equal(t, 2, inputs.Result["memories_used"])
		assert.Empty(t, personal.summarizeCalls)
	})
}

// TestTeamRail_AfterTaskIteration_写入异常 覆盖 summarize 错误、返回 nil、无缓冲与个人服务 nil。
func TestTeamRail_AfterTaskIteration_写入异常(t *testing.T) {
	t.Run("summarize 返回错误", func(t *testing.T) {
		personal := &teamMockTaskMemoryService{
			summarizeFn: func(context.Context, string, string, string, []string, map[string]any) (*ceservice.SummarizeResult, error) {
				return nil, errors.New("summarize fail")
			},
		}
		buf := NewTeamInsightBuffer()
		r := newTeamRailForTest(t, personal, &teamMockTaskMemoryService{}, WithTeamInsightBuffer(buf))
		r.currentQuery = "q"
		r.SetTaskStatus("resolved")
		_, cbc := newTeamTrajectoryAgent(t, &agentinterfaces.TaskIterationInputs{})
		require.NoError(t, r.AfterTaskIteration(context.Background(), cbc))
		assert.Empty(t, buf.Drain())
	})

	t.Run("summarize 返回 nil", func(t *testing.T) {
		personal := &teamMockTaskMemoryService{
			summarizeFn: func(context.Context, string, string, string, []string, map[string]any) (*ceservice.SummarizeResult, error) {
				return nil, nil
			},
		}
		buf := NewTeamInsightBuffer()
		r := newTeamRailForTest(t, personal, &teamMockTaskMemoryService{}, WithTeamInsightBuffer(buf))
		r.currentQuery = "q"
		r.SetTaskStatus("resolved")
		_, cbc := newTeamTrajectoryAgent(t, &agentinterfaces.TaskIterationInputs{})
		require.NoError(t, r.AfterTaskIteration(context.Background(), cbc))
		assert.Empty(t, buf.Drain())
	})

	t.Run("无缓冲不交接", func(t *testing.T) {
		personal := &teamMockTaskMemoryService{
			summarizeFn: func(context.Context, string, string, string, []string, map[string]any) (*ceservice.SummarizeResult, error) {
				return &ceservice.SummarizeResult{Memories: []ceschema.MemoryInterface{
					ceschema.ACEMemory{ID: "a", Content: "c"},
				}}, nil
			},
		}
		r := newTeamRailForTest(t, personal, &teamMockTaskMemoryService{})
		r.currentQuery = "q"
		r.SetTaskStatus("resolved")
		_, cbc := newTeamTrajectoryAgent(t, &agentinterfaces.TaskIterationInputs{})
		require.NoError(t, r.AfterTaskIteration(context.Background(), cbc))
		assert.Len(t, personal.summarizeCalls, 1)
	})

	t.Run("个人服务为 nil", func(t *testing.T) {
		buf := NewTeamInsightBuffer()
		r := newTeamRailForTest(t, &teamMockTaskMemoryService{}, &teamMockTaskMemoryService{}, WithTeamInsightBuffer(buf))
		r.personalService = nil
		r.currentQuery = "q"
		r.SetTaskStatus("resolved")
		_, cbc := newTeamTrajectoryAgent(t, &agentinterfaces.TaskIterationInputs{})
		require.NoError(t, r.AfterTaskIteration(context.Background(), cbc))
		assert.Empty(t, buf.Drain())
	})
}

// TestTeamRail_AfterTaskIteration_恢复提示词失败路径 验证 Configure 恢复失败仍清理状态。
func TestTeamRail_AfterTaskIteration_恢复提示词失败路径(t *testing.T) {
	r := newTeamRailForTest(t, &teamMockTaskMemoryService{}, &teamMockTaskMemoryService{})
	// 非法配置：Configure 恢复会校验失败
	invalidCfg := &saconfig.ReActAgentConfig{
		PromptTemplate: []map[string]any{{"role": "system", "content": "sys"}},
	}
	react := newTeamTestReActAgent(t, invalidCfg)
	deepAgent := newTeamTestDeepAgent(t, react)
	r.originalPromptTemplate = []map[string]any{{"role": "system", "content": "old"}}
	cbc := agentinterfaces.NewAgentCallbackContext(deepAgent, &agentinterfaces.TaskIterationInputs{}, nil)
	require.NoError(t, r.AfterTaskIteration(context.Background(), cbc))
	assert.Nil(t, r.originalPromptTemplate)
}

// ──────────────────────────── SynthesizeTeamSummary 测试 ────────────────────────────

// TestTeamRail_SynthesizeTeamSummary 验证 leader 校验、状态门、缓冲排空与合成文本。
func TestTeamRail_SynthesizeTeamSummary(t *testing.T) {
	t.Run("非 leader 仅告警", func(t *testing.T) {
		shared := &teamMockTaskMemoryService{}
		buf := NewTeamInsightBuffer()
		buf.Add(TeamInsightEntry{Role: "a", Content: "c"})
		r := newTeamRailForTest(t, &teamMockTaskMemoryService{}, shared, WithTeamInsightBuffer(buf))
		r.SynthesizeTeamSummary(context.Background(), "resolved", nil)
		assert.Empty(t, shared.summarizeCalls)
		assert.Len(t, buf.Drain(), 1)
	})

	t.Run("状态非 resolved/failed 跳过", func(t *testing.T) {
		shared := &teamMockTaskMemoryService{}
		buf := NewTeamInsightBuffer()
		buf.Add(TeamInsightEntry{Role: "a", Content: "c"})
		r := newTeamRailForTest(t, &teamMockTaskMemoryService{}, shared,
			WithTeamInsightBuffer(buf), WithTeamLeader(true))
		r.SynthesizeTeamSummary(context.Background(), "unknown", nil)
		assert.Empty(t, shared.summarizeCalls)
		assert.Len(t, buf.Drain(), 1)
	})

	t.Run("无缓冲", func(t *testing.T) {
		shared := &teamMockTaskMemoryService{}
		r := newTeamRailForTest(t, &teamMockTaskMemoryService{}, shared, WithTeamLeader(true))
		r.SynthesizeTeamSummary(context.Background(), "resolved", nil)
		assert.Empty(t, shared.summarizeCalls)
	})

	t.Run("空缓冲不写共享库", func(t *testing.T) {
		shared := &teamMockTaskMemoryService{}
		r := newTeamRailForTest(t, &teamMockTaskMemoryService{}, shared,
			WithTeamInsightBuffer(NewTeamInsightBuffer()), WithTeamLeader(true))
		r.SynthesizeTeamSummary(context.Background(), "resolved", nil)
		assert.Empty(t, shared.summarizeCalls)
	})

	t.Run("共享库 summarize 失败", func(t *testing.T) {
		shared := &teamMockTaskMemoryService{
			summarizeFn: func(context.Context, string, string, string, []string, map[string]any) (*ceservice.SummarizeResult, error) {
				return nil, errors.New("shared fail")
			},
		}
		buf := NewTeamInsightBuffer()
		buf.Add(TeamInsightEntry{Role: "a", Content: "c"})
		r := newTeamRailForTest(t, &teamMockTaskMemoryService{}, shared,
			WithTeamInsightBuffer(buf), WithTeamLeader(true))
		r.SynthesizeTeamSummary(context.Background(), "resolved", nil)
		require.Len(t, shared.summarizeCalls, 1)
		assert.Empty(t, buf.Drain())
	})

	t.Run("共享服务为 nil", func(t *testing.T) {
		buf := NewTeamInsightBuffer()
		buf.Add(TeamInsightEntry{Role: "a", Content: "c"})
		r := newTeamRailForTest(t, &teamMockTaskMemoryService{}, &teamMockTaskMemoryService{},
			WithTeamInsightBuffer(buf), WithTeamLeader(true))
		r.sharedService = nil
		r.SynthesizeTeamSummary(context.Background(), "resolved", nil)
		assert.Empty(t, buf.Drain())
	})

	t.Run("成功合成", func(t *testing.T) {
		shared := &teamMockTaskMemoryService{}
		buf := NewTeamInsightBuffer()
		longQuery := strings.Repeat("长", 85)
		buf.Add(TeamInsightEntry{Role: "beta", Query: longQuery, Content: "洞察B", TaskStatus: "failed"})
		buf.Add(TeamInsightEntry{Role: "alpha", Query: "短查询", Content: "洞察A", TaskStatus: "resolved"})
		r := newTeamRailForTest(t, &teamMockTaskMemoryService{}, shared,
			WithTeamInsightBuffer(buf), WithTeamLeader(true))
		q := "汇总查询"
		r.SynthesizeTeamSummary(context.Background(), "resolved", &q)
		assert.Equal(t, "汇总查询", r.CurrentQuery())
		require.Len(t, shared.summarizeCalls, 1)
		call := shared.summarizeCalls[0]
		assert.Equal(t, "team1", call.userID)
		assert.Equal(t, "none", call.matts)
		assert.Equal(t, "汇总查询", call.query)
		require.Len(t, call.trajectories, 1)
		text := call.trajectories[0]
		assert.True(t, strings.HasPrefix(text, "Team synthesis — consolidated from 2 specialist contributions:\n"))
		assert.Contains(t, text, `- [beta] (status=failed, task: "`+strings.Repeat("长", 80)+`...") 洞察B`)
		assert.Contains(t, text, `- [alpha] (status=resolved, task: "短查询") 洞察A`)
		assert.Equal(t, "resolved", call.extra["task_status"])
		assert.Empty(t, buf.Drain())

		// 再调一次：buffer 已空，不应重复写
		r.SynthesizeTeamSummary(context.Background(), "failed", nil)
		assert.Len(t, shared.summarizeCalls, 1)
	})
}

// TestTeamRail_AfterTaskIteration_Leader自动合成 验证 leader 在 after 中自动排空缓冲写共享库。
func TestTeamRail_AfterTaskIteration_Leader自动合成(t *testing.T) {
	personal := &teamMockTaskMemoryService{}
	shared := &teamMockTaskMemoryService{}
	buf := NewTeamInsightBuffer()
	buf.Add(TeamInsightEntry{Role: "developer", Query: "q", Content: "洞察", TaskStatus: "resolved"})
	r := newTeamRailForTest(t, personal, shared,
		WithTeamInsightBuffer(buf), WithTeamLeader(true))
	r.currentQuery = "q"
	_, cbc := newTeamTrajectoryAgent(t, &agentinterfaces.TaskIterationInputs{TaskStatus: "resolved"})
	require.NoError(t, r.AfterTaskIteration(context.Background(), cbc))
	require.Len(t, shared.summarizeCalls, 1)
	assert.Contains(t, shared.summarizeCalls[0].trajectories[0], "Team synthesis")
	assert.Empty(t, buf.Drain())
}

// ──────────────────────────── merge/format 测试 ────────────────────────────

// TestTeamRail_MergeMemories_边界 验证空结果、nil 与格式化块。
func TestTeamRail_MergeMemories_边界(t *testing.T) {
	r := newTeamRailForTest(t, &teamMockTaskMemoryService{}, &teamMockTaskMemoryService{})

	empty := r.mergeMemories(nil, nil)
	assert.Equal(t, "", empty.MemoryString)
	assert.Empty(t, empty.PersonalItems)
	assert.Empty(t, empty.SharedItems)

	personalOnly := r.mergeMemories(&ceservice.RetrieveResult{RetrievedMemory: []ceschema.MemoryItem{
		ceschema.ACERetrievedMemory{ID: "p", Section: "s", Content: "个人"},
	}}, &ceservice.RetrieveResult{})
	assert.Equal(t, "Personal Experience [developer]:\n  • 个人", personalOnly.MemoryString)

	sharedOnly := r.mergeMemories(&ceservice.RetrieveResult{}, &ceservice.RetrieveResult{RetrievedMemory: []ceschema.MemoryItem{
		ceschema.ReMeRetrievedMemory{WhenToUse: "w", Content: "共享"},
	}})
	assert.Equal(t, "Team Insights:\n  • 共享", sharedOnly.MemoryString)

	// nil 记忆项安全
	withNil := r.mergeMemories(&ceservice.RetrieveResult{RetrievedMemory: []ceschema.MemoryItem{nil}}, nil)
	require.Len(t, withNil.PersonalItems, 1)
	assert.Equal(t, "", withNil.PersonalItems[0].Content)

	// Cognition experience 含空串时过滤
	item := toMergedItem(ceschema.CognitionRetrievedMemory{
		ID: "c", Description: "d", Query: "q", Experience: []string{"a", "", "b"},
	}, "shared", "team1")
	assert.Equal(t, "a; b", item.Content)
	assert.Equal(t, "shared", item.Source)
	assert.Equal(t, "team1", item.Namespace)
	assert.Equal(t, "d", item.Title)
	assert.Equal(t, "q", item.Query)
	assert.Equal(t, []string{"a", "", "b"}, item.Experience)
	assert.Equal(t, "", r.formatBlock(nil, nil))
}

// ──────────────────────────── extractTrajectory 测试 ────────────────────────────

// TestTeamRail_extractTrajectory 覆盖无 Agent、无引擎、无会话、查询失败与成功轨迹。
func TestTeamRail_extractTrajectory(t *testing.T) {
	r := newTeamRailForTest(t, &teamMockTaskMemoryService{}, &teamMockTaskMemoryService{})
	assert.Equal(t, "", r.extractTrajectory(&agentinterfaces.AgentCallbackContext{}))

	// ReactAgent 为 nil
	nilReact := newTeamTestDeepAgent(t, nil)
	cbc := agentinterfaces.NewAgentCallbackContext(nilReact, &agentinterfaces.TaskIterationInputs{}, &fakeSessionFacade{sessionID: "s"})
	assert.Equal(t, "", r.extractTrajectory(cbc))

	// ContextEngine 为 nil
	noEngine := newTeamTestDeepAgent(t, newTeamTestReActAgent(t, newTeamTestConfig()))
	cbc = agentinterfaces.NewAgentCallbackContext(noEngine, &agentinterfaces.TaskIterationInputs{}, &fakeSessionFacade{sessionID: "s"})
	assert.Equal(t, "", r.extractTrajectory(cbc))

	// ModelContext 为 nil
	react := newTeamTestReActAgent(t, newTeamTestConfig())
	react.SetContextEngine(&teamFakeContextEngine{modelCtx: nil})
	deepAgent := newTeamTestDeepAgent(t, react)
	cbc = agentinterfaces.NewAgentCallbackContext(deepAgent, &agentinterfaces.TaskIterationInputs{}, &fakeSessionFacade{sessionID: "s"})
	assert.Equal(t, "", r.extractTrajectory(cbc))

	// Session 为 nil
	mc := &teamFakeModelContext{messages: []llmschema.BaseMessage{llmschema.NewUserMessage("hi")}}
	react.SetContextEngine(&teamFakeContextEngine{modelCtx: mc})
	cbc = agentinterfaces.NewAgentCallbackContext(deepAgent, &agentinterfaces.TaskIterationInputs{}, nil)
	assert.Equal(t, "", r.extractTrajectory(cbc))

	// GetMessages 报错
	react.SetContextEngine(&teamFakeContextEngine{modelCtx: &teamFakeModelContext{err: errors.New("msg fail")}})
	cbc = agentinterfaces.NewAgentCallbackContext(deepAgent, &agentinterfaces.TaskIterationInputs{}, &fakeSessionFacade{sessionID: "s"})
	assert.Equal(t, "", r.extractTrajectory(cbc))

	// 成功提取
	react.SetContextEngine(&teamFakeContextEngine{modelCtx: &teamFakeModelContext{messages: []llmschema.BaseMessage{
		llmschema.NewUserMessage("hello task"),
		llmschema.NewAssistantMessage("hello answer"),
	}}})
	cbc = agentinterfaces.NewAgentCallbackContext(deepAgent, &agentinterfaces.TaskIterationInputs{}, &fakeSessionFacade{sessionID: "s"})
	traj := r.extractTrajectory(cbc)
	assert.Contains(t, traj, "USER: hello task")
	assert.Contains(t, traj, "hello answer")
}
