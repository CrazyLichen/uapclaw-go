package evolution

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	cecontracts "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/context_evolve_call/contracts"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/context_evolve_call/metis"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	saprompts "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/prompts"
)

type metisFakeReflector struct {
	mu          sync.Mutex
	selectedTip []string
	reflectJSON string
	prompts     []string
}

func (f *metisFakeReflector) AsyncGenerate(_ context.Context, prompt string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prompts = append(f.prompts, prompt)
	if strings.Contains(prompt, "Task Orchestrator") {
		raw, _ := json.Marshal(map[string]any{
			"selected_tip_ids":  f.selectedTip,
			"selected_tool_ids": []string{},
		})
		return string(raw), nil
	}
	if strings.Contains(prompt, "## Knowledge Entry Categories") {
		jsonArr := f.reflectJSON
		if jsonArr == "" {
			jsonArr = "[]"
		}
		return "analysis...\n```json\n" + jsonArr + "\n```", nil
	}
	return "```json\n[]\n```", nil
}

func seedMetisTip(t *testing.T, store *metis.MetisMemoryStore, userID, tipID, content string) {
	t.Helper()
	delta := &metis.MetisMemoryDelta{
		UserID: userID,
		TaskID: "t0",
		State: &metis.EvolveState{
			Tips: []metis.Tip{
				&metis.EnvironmentTip{BaseTip: metis.BaseTip{
					ID: tipID, SourceTaskIDs: []string{"t0"}, Content: content, Category: metis.TipCategoryEnvironment,
				}},
			},
		},
		NewTipIDs: []string{tipID},
	}
	require.NoError(t, store.Commit(context.Background(), cecontracts.ContextEvolveRecord{
		ScopeID: userID, Algorithm: metis.MetisAlgorithmID, Payload: delta,
	}))
}

func TestMetisContextEvolveRail_构造默认与校验(t *testing.T) {
	_, err := NewMetisContextEvolveRail(MetisContextEvolveRailOptions{UserID: "", LLM: nil})
	require.Error(t, err)
	_, err = NewMetisContextEvolveRail(MetisContextEvolveRailOptions{UserID: "u1"})
	require.Error(t, err)

	store := metis.NewMetisMemoryStore(metis.WithPersistDir(nil))
	reflector := &metisFakeReflector{}
	rail, err := NewMetisContextEvolveRail(MetisContextEvolveRailOptions{
		UserID: "u1", Store: store, Reflector: reflector,
	})
	require.NoError(t, err)
	defer rail.Close()
	assert.Equal(t, "u1", rail.ScopeID())
	assert.Equal(t, metisMemorySectionName, rail.sectionName)
	assert.Equal(t, metisMemorySectionPriority, rail.sectionPriority)
	assert.Equal(t, []string{"task_memory"}, rail.targets)
	assert.True(t, rail.injectContext)
	assert.True(t, rail.autoEvolve)
	assert.Equal(t, metisMemorySectionPriority, 87)
}

func TestMetisContextEvolveRail_读侧注入与快照脱离(t *testing.T) {
	store := metis.NewMetisMemoryStore(metis.WithPersistDir(nil))
	seedMetisTip(t, store, "u1", "seed_tip", "Seeded fact.")
	reflector := &metisFakeReflector{selectedTip: []string{"seed_tip"}, reflectJSON: "[]"}
	rail, err := NewMetisContextEvolveRail(MetisContextEvolveRailOptions{
		UserID: "u1", Store: store, Reflector: reflector,
		OutcomeResolver: DefaultOutcomeResolver,
	})
	require.NoError(t, err)
	defer rail.Close()
	builder := saprompts.NewSystemPromptBuilder()
	agent := &railFakeAgent{builder: builder}
	require.NoError(t, rail.Init(context.Background(), agent))

	cbc := taskCBC(agent, "do something", map[string]any{"status": "completed"})
	require.NoError(t, rail.BeforeTaskIteration(context.Background(), cbc))
	require.NoError(t, rail.BeforeModelCall(context.Background(), cbc))
	sec := builder.GetSection(metisMemorySectionName)
	require.NotNil(t, sec)
	assert.Contains(t, sec.Content["cn"], "Seeded fact.")
	require.Len(t, reflector.prompts, 1)

	// Snapshot 抓取 facts 后修改 LastRetrieval 不应影响已抓 facts（深拷贝）
	snapshot := rail.SnapshotForEvolution(context.Background(), nil, cbc)
	require.NotNil(t, snapshot)
	require.NotNil(t, snapshot.ContextEvolve)
	assert.Equal(t, "do something", snapshot.ContextEvolve.Query)
	assert.Equal(t, "Success", snapshot.ContextEvolve.Outcome)
	assert.Equal(t, []string{"seed_tip"}, snapshot.ContextEvolve.EvolutionContext["selected_tip_ids"])
	retrieval := rail.LastRetrieval(cbc)
	require.NotNil(t, retrieval)
	retrieval.EvolutionContext["selected_tip_ids"] = []string{"late"}
	assert.Equal(t, []string{"seed_tip"}, snapshot.ContextEvolve.EvolutionContext["selected_tip_ids"])

	// 空 query 移除 section
	cbc.SetInputs(&agentinterfaces.TaskIterationInputs{Query: ""})
	require.NoError(t, rail.BeforeTaskIteration(context.Background(), cbc))
	require.NoError(t, rail.BeforeModelCall(context.Background(), cbc))
	assert.Nil(t, builder.GetSection(metisMemorySectionName))
}

func TestMetisContextEvolveRail_写侧演进与单写者(t *testing.T) {
	store := metis.NewMetisMemoryStore(metis.WithPersistDir(nil))
	seedMetisTip(t, store, "u1", "seed_tip", "Seeded fact.")
	reflector := &metisFakeReflector{
		selectedTip: []string{"seed_tip"},
		reflectJSON: `[{"action":"create","id":"new_tip","label":"ENVIRONMENT","content":"new fact","source":"success"}]`,
	}
	rail, err := NewMetisContextEvolveRail(MetisContextEvolveRailOptions{
		UserID: "u1", Store: store, Reflector: reflector,
		AsyncEvolution:  MetisBoolPtr(false),
		OutcomeResolver: DefaultOutcomeResolver,
	})
	require.NoError(t, err)
	builder := saprompts.NewSystemPromptBuilder()
	agent := &railFakeAgent{builder: builder}
	require.NoError(t, rail.Init(context.Background(), agent))

	cbc := taskCBC(agent, "solve task", map[string]any{"result_type": "answer"})
	require.NoError(t, rail.BeforeTaskIteration(context.Background(), cbc))
	snapshot := rail.SnapshotForEvolution(context.Background(), nil, cbc)
	require.NoError(t, rail.RunEvolution(context.Background(), nil, snapshot))
	state, err := store.LoadStateTyped("u1")
	require.NoError(t, err)
	assert.Equal(t, []string{"solve task"}, state.RecentQueries)
	assert.Len(t, state.Tips, 2)
	assert.Nil(t, rail.LastRetrieval(cbc), "提交成功后读缓存应失效")

	// 同 user 重复构造失败；不同 user 可共存
	store2 := metis.NewMetisMemoryStore(metis.WithPersistDir(nil))
	_, err = NewMetisContextEvolveRail(MetisContextEvolveRailOptions{
		UserID: "u1", Store: store2, Reflector: &metisFakeReflector{},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "duplicate context-evolve writer")
	other, err := NewMetisContextEvolveRail(MetisContextEvolveRailOptions{
		UserID: "u2", Store: metis.NewMetisMemoryStore(metis.WithPersistDir(nil)), Reflector: &metisFakeReflector{},
	})
	require.NoError(t, err)
	other.Close()

	// close 后可重建
	rail.Close()
	again, err := NewMetisContextEvolveRail(MetisContextEvolveRailOptions{
		UserID: "u1", Store: store, Reflector: &metisFakeReflector{},
	})
	require.NoError(t, err)
	again.Close()
}

func TestMetisBuildSignalContext(t *testing.T) {
	facts := &ContextEvolveFacts{
		Query: "q", Outcome: "Success",
		EvolutionContext: map[string]any{"selected_tip_ids": []string{"a", "b"}},
	}
	out := buildMetisSignalContext(facts)
	assert.Equal(t, "q", out["query"])
	assert.Equal(t, "Success", out["outcome"])
	assert.Equal(t, []string{"a", "b"}, out["selected_tip_ids"])
	empty := buildMetisSignalContext(&ContextEvolveFacts{})
	assert.Equal(t, "Unknown", empty["outcome"])
	assert.Equal(t, []string{}, empty["selected_tip_ids"])
}
