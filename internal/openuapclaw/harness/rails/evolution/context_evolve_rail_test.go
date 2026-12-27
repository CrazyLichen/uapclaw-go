package evolution

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/common/utils"
	ceopt "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/context_evolve_call"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/context_evolve_call/contracts"
	evoschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/signal"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	contextevolveop "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/operator/context_evolve_call"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	saprompts "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/prompts"
)

type railFakeRetriever struct {
	mu     sync.Mutex
	calls  int
	byQ    map[string]string
	err    error
	evoCtx map[string]any
}

func (f *railFakeRetriever) Retrieve(_ context.Context, _ string, query string) (*contracts.ContextRetrievalResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	content := ""
	if f.byQ != nil {
		content = f.byQ[query]
	}
	return contracts.NewContextRetrievalResult(content, f.evoCtx, nil), nil
}

type railFakeStore struct {
	mu      sync.Mutex
	state   any
	loads   int
	commits []contracts.ContextEvolveRecord
}

func (s *railFakeStore) LoadState(_ context.Context, _ string) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loads++
	if s.state == nil {
		return "state", nil
	}
	return s.state, nil
}

func (s *railFakeStore) Commit(_ context.Context, record contracts.ContextEvolveRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.commits = append(s.commits, record)
	return nil
}

type railFakeAgent struct {
	agentinterfaces.BaseAgent
	builder saprompts.SystemPromptBuilderInterface
}

func (a *railFakeAgent) SystemPromptBuilder() saprompts.SystemPromptBuilderInterface {
	return a.builder
}

func newRailForTest(
	t *testing.T,
	retriever contracts.ContextRetriever,
	store contracts.ContextStore,
	scopeID string,
	opts ...ContextEvolveRailOption,
) (*ContextEvolveRail, *ceopt.ContextEvolveOptimizerBase, *contextevolveop.MetisContextEvolveOperator) {
	t.Helper()
	oper := contextevolveop.NewMetisContextEvolveOperator(scopeID)
	opt, err := ceopt.NewContextEvolveOptimizerBase("metis", nil)
	require.NoError(t, err)
	rail, err := NewContextEvolveRail(
		retriever, store, opt, oper, scopeID, []string{evoschema.TaskMemoryTarget},
		"metis_task_memory", 87, opts...,
	)
	require.NoError(t, err)
	t.Cleanup(func() { rail.Close() })
	return rail, opt, oper
}

func taskCBC(agent agentinterfaces.BaseAgent, query string, result map[string]any) *agentinterfaces.AgentCallbackContext {
	inputs := &agentinterfaces.TaskIterationInputs{Query: query, Result: result}
	return agentinterfaces.NewAgentCallbackContext(agent, inputs, nil)
}

func TestContextEvolveRail_读侧注入与空query清理(t *testing.T) {
	retriever := &railFakeRetriever{byQ: map[string]string{"q1": "Seeded fact."}}
	store := &railFakeStore{}
	rail, _, _ := newRailForTest(t, retriever, store, "u-read")
	builder := saprompts.NewSystemPromptBuilder()
	agent := &railFakeAgent{builder: builder}
	require.NoError(t, rail.Init(context.Background(), agent))

	cbc := taskCBC(agent, "q1", nil)
	require.NoError(t, rail.BeforeTaskIteration(context.Background(), cbc))
	require.Equal(t, 1, retriever.calls)
	require.NoError(t, rail.BeforeModelCall(context.Background(), cbc))
	sec := builder.GetSection("metis_task_memory")
	require.NotNil(t, sec)
	assert.Equal(t, "Seeded fact.", sec.Content["cn"])
	assert.Equal(t, "Seeded fact.", sec.Content["en"])
	assert.Equal(t, 87, sec.Priority)

	require.NoError(t, rail.BeforeTaskIteration(context.Background(), cbc))
	assert.Equal(t, 1, retriever.calls)

	cbc.SetInputs(&agentinterfaces.TaskIterationInputs{Query: ""})
	require.NoError(t, rail.BeforeTaskIteration(context.Background(), cbc))
	require.NoError(t, rail.BeforeModelCall(context.Background(), cbc))
	assert.Nil(t, builder.GetSection("metis_task_memory"))
	assert.Nil(t, rail.LastRetrieval(cbc))
}

func TestContextEvolveRail_检索异常不阻塞(t *testing.T) {
	retriever := &railFakeRetriever{err: errors.New("boom")}
	store := &railFakeStore{}
	rail, _, _ := newRailForTest(t, retriever, store, "u-err")
	builder := saprompts.NewSystemPromptBuilder()
	agent := &railFakeAgent{builder: builder}
	require.NoError(t, rail.Init(context.Background(), agent))
	cbc := taskCBC(agent, "q", nil)
	require.NoError(t, rail.BeforeTaskIteration(context.Background(), cbc))
	require.NoError(t, rail.BeforeModelCall(context.Background(), cbc))
	assert.Nil(t, builder.GetSection("metis_task_memory"))
	assert.Nil(t, rail.LastRetrieval(cbc))
}

func TestContextEvolveRail_并发invoke状态隔离(t *testing.T) {
	retriever := &railFakeRetriever{byQ: map[string]string{"first": "one", "second": "two"}}
	store := &railFakeStore{}
	rail, _, _ := newRailForTest(t, retriever, store, "u-concurrent")
	agent := &railFakeAgent{builder: saprompts.NewSystemPromptBuilder()}

	var wg sync.WaitGroup
	cbc1 := taskCBC(agent, "first", nil)
	cbc2 := taskCBC(agent, "second", nil)
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = rail.BeforeTaskIteration(context.Background(), cbc1)
	}()
	go func() {
		defer wg.Done()
		_ = rail.BeforeTaskIteration(context.Background(), cbc2)
	}()
	wg.Wait()
	r1 := rail.LastRetrieval(cbc1)
	r2 := rail.LastRetrieval(cbc2)
	require.NotNil(t, r1)
	require.NotNil(t, r2)
	assert.Equal(t, "one", r1.Content)
	assert.Equal(t, "two", r2.Content)
}

func TestContextEvolveRail_单写者与Close后可重建(t *testing.T) {
	retriever := &railFakeRetriever{byQ: map[string]string{}}
	store := &railFakeStore{}
	rail, _, _ := newRailForTest(t, retriever, store, "u-writer")
	// 重复写者：同算法同 scope 拒绝
	otherOpt, err := ceopt.NewContextEvolveOptimizerBase("metis", nil)
	require.NoError(t, err)
	_, err = NewContextEvolveRail(
		retriever, store, otherOpt, contextevolveop.NewMetisContextEvolveOperator("u-writer"),
		"u-writer", []string{evoschema.TaskMemoryTarget}, "s", 87,
	)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "duplicate context-evolve writer")
	// 不同 scope 可共存
	railOther, _, _ := newRailForTest(t, retriever, store, "u-other")
	require.NotNil(t, railOther)

	rail.Close()
	rail2, _, _ := newRailForTest(t, retriever, store, "u-writer")
	require.NotNil(t, rail2)
	rail2.Close()
}

func TestContextEvolveRail_Close等待未完成后台任务再释放槽位(t *testing.T) {
	retriever := &railFakeRetriever{byQ: map[string]string{}}
	store := &railFakeStore{}
	rail, _, _ := newRailForTest(t, retriever, store, "u-drain")
	release := make(chan struct{})
	task, err := utils.CreateBackgroundTask(context.Background(), func(_ context.Context) error {
		<-release
		return nil
	}, "evolution-test", "evolution")
	require.NoError(t, err)
	rail.bgTasks = map[*utils.BackgroundTask]bool{task: true}
	rail.Close()

	opt2, err := ceopt.NewContextEvolveOptimizerBase("metis", nil)
	require.NoError(t, err)
	_, err = NewContextEvolveRail(
		retriever, store, opt2, contextevolveop.NewMetisContextEvolveOperator("u-drain"),
		"u-drain", []string{evoschema.TaskMemoryTarget}, "s", 87,
	)
	require.Error(t, err, "后台任务未终态前不得释放单写者槽位")
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for {
		opt3, _ := ceopt.NewContextEvolveOptimizerBase("metis", nil)
		r3, e := NewContextEvolveRail(
			retriever, store, opt3, contextevolveop.NewMetisContextEvolveOperator("u-drain"),
			"u-drain", []string{evoschema.TaskMemoryTarget}, "s", 87,
		)
		if e == nil {
			r3.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("后台任务终态后槽位未释放: %v", e)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestContextEvolveRail_写侧提交与缓存失效(t *testing.T) {
	retriever := &railFakeRetriever{
		byQ:    map[string]string{"q1": "fact"},
		evoCtx: map[string]any{"selected_tip_ids": []string{"t1"}},
	}
	store := &railFakeStore{}
	rail, opt, oper := newRailForTest(t, retriever, store, "u-write")
	builder := saprompts.NewSystemPromptBuilder()
	agent := &railFakeAgent{builder: builder}
	require.NoError(t, rail.Init(context.Background(), agent))

	cbc := taskCBC(agent, "q1", map[string]any{"status": "completed"})
	require.NoError(t, rail.BeforeTaskIteration(context.Background(), cbc))
	require.NotNil(t, rail.LastRetrieval(cbc))

	ct := evoschema.TaskMemoryEntry
	var capturedSignal *signal.EvolutionSignal
	opt.SetHooks(
		func(_ context.Context, _ []*trajectory.Trajectory, sigs []*signal.EvolutionSignal) error {
			capturedSignal = sigs[0]
			return nil
		},
		func() (map[evoschema.UpdateKey]any, error) {
			return map[evoschema.UpdateKey]any{
				{oper.OperatorID(), evoschema.TaskMemoryTarget}: evoschema.UpdateValue{
					Payload: "delta-payload", Mode: evoschema.UpdateModeAppend, Effect: evoschema.UpdateEffectState,
					ChangeType: &ct, Metadata: map[string]any{"k": "v"},
				},
			}, nil
		},
	)
	snapshot := rail.SnapshotForEvolution(context.Background(), nil, cbc)
	require.NotNil(t, snapshot)
	require.NotNil(t, snapshot.ContextEvolve)
	assert.Equal(t, "q1", snapshot.ContextEvolve.Query)
	assert.Equal(t, "Success", snapshot.ContextEvolve.Outcome)
	assert.Equal(t, []string{"t1"}, snapshot.ContextEvolve.EvolutionContext["selected_tip_ids"])
	require.NoError(t, rail.RunEvolution(context.Background(), nil, snapshot))
	require.Len(t, store.commits, 1)
	rec := store.commits[0]
	assert.Equal(t, "u-write", rec.ScopeID)
	assert.Equal(t, "metis", rec.Algorithm)
	assert.Equal(t, "delta-payload", rec.Payload)
	assert.Equal(t, "u-write", rec.Metadata["scope_id"])
	assert.NotEmpty(t, rec.Metadata["task_id"])
	assert.Nil(t, rail.LastRetrieval(cbc), "成功提交后读缓存应失效")
	require.NotNil(t, capturedSignal)
	assert.Equal(t, "q1", capturedSignal.Excerpt)
	assert.Equal(t, "u-write", capturedSignal.Context["scope_id"])
}

func TestContextEvolveRail_autoEvolve关闭时不快照(t *testing.T) {
	retriever := &railFakeRetriever{byQ: map[string]string{}}
	store := &railFakeStore{}
	rail, _, _ := newRailForTest(t, retriever, store, "u-noauto", WithContextEvolveAutoEvolve(false))
	agent := &railFakeAgent{builder: saprompts.NewSystemPromptBuilder()}
	cbc := taskCBC(agent, "q", nil)
	assert.Nil(t, rail.SnapshotForEvolution(context.Background(), nil, cbc))
}

func TestDefaultOutcomeResolver(t *testing.T) {
	cases := []struct {
		name   string
		result map[string]any
		want   string
	}{
		{"completed", map[string]any{"status": "completed"}, "Success"},
		{"answer", map[string]any{"result_type": "answer"}, "Success"},
		{"errorType", map[string]any{"result_type": "error"}, "Failure"},
		{"errorVal", map[string]any{"error": "aborted"}, "Failure"},
		{"failed", map[string]any{"status": "failed"}, "Failure"},
		{"successBoolTrue", map[string]any{"success": true}, "Success"},
		{"successBoolFalse", map[string]any{"success": false}, "Failure"},
		{"rawStatus", map[string]any{"status": "Custom"}, "Custom"},
		{"nilResult", nil, "Unknown"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cbc := taskCBC(nil, "q", c.result)
			assert.Equal(t, c.want, DefaultOutcomeResolver(context.Background(), cbc, nil))
			assert.Equal(t, "Unknown", DefaultOutcomeResolver(context.Background(), nil, nil))
		})
	}
}
