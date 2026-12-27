package metis

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/context_evolve_call/contracts"
)

func TestTipRoundTrip_三类(t *testing.T) {
	plan := &ExecutionPlan{
		BaseTip: BaseTip{
			ID:            "p1",
			SourceTaskIDs: []string{"t1"},
			Content:       "plan",
			Category:      TipCategoryExecutionPlan,
			IsInvalidated: false,
		},
		RelatedTasks:         []TaskReference{{TaskID: "t0", TaskQuery: "q0"}},
		CodifyCandidateTasks: []TaskReference{{TaskID: "t1", TaskQuery: "q1"}},
		DependentToolNames:   []string{"helper"},
	}
	d := TipToDict(plan)
	got := TipFromDict(d)
	p2, ok := got.(*ExecutionPlan)
	require.True(t, ok)
	assert.Equal(t, "p1", p2.ID)
	assert.Equal(t, "plan", p2.Content)
	assert.Equal(t, []TaskReference{{TaskID: "t0", TaskQuery: "q0"}}, p2.RelatedTasks)
	assert.Equal(t, []TaskReference{{TaskID: "t1", TaskQuery: "q1"}}, p2.CodifyCandidateTasks)
	assert.Equal(t, []string{"helper"}, p2.DependentToolNames)

	env := &EnvironmentTip{BaseTip: BaseTip{ID: "e1", SourceTaskIDs: []string{"t1"}, Content: "c", Category: TipCategoryEnvironment}}
	_, ok = TipFromDict(TipToDict(env)).(*EnvironmentTip)
	assert.True(t, ok)
	pit := &ExecutionPitfall{BaseTip: BaseTip{ID: "x1", Content: "c", Category: TipCategoryExecutionPitfall}}
	_, ok = TipFromDict(TipToDict(pit)).(*ExecutionPitfall)
	assert.True(t, ok)
	unknown := &BaseTip{ID: "u1", Content: "c", Category: "weird"}
	u, ok := TipFromDict(TipToDict(unknown)).(*BaseTip)
	require.True(t, ok)
	assert.Equal(t, "u1", u.ID)
}

func TestCodeToolRoundTrip(t *testing.T) {
	planID := "p1"
	tool := &CodeTool{
		ID:               "f",
		SourceTaskIDs:    []string{"t1"},
		FunctionName:     "f",
		Docstring:        "doc",
		Parameters:       map[string]any{"x": map[string]any{"type": "int"}},
		ReturnAnnotation: "int",
		Implementation:   "return 1",
		Dependencies:     []string{"g"},
		SourcePlanID:     &planID,
	}
	got := ToolFromDict(ToolToDict(tool))
	assert.Equal(t, "f", got.ID)
	assert.Equal(t, "f", got.FunctionName)
	assert.Equal(t, "return 1", got.Implementation)
	require.NotNil(t, got.SourcePlanID)
	assert.Equal(t, "p1", *got.SourcePlanID)

	minimal := ToolFromDict(map[string]any{"function_name": "g"})
	assert.Equal(t, "Any", minimal.ReturnAnnotation)
	assert.Equal(t, "pass", minimal.Implementation)
}

func TestCloneTipClonesDeep(t *testing.T) {
	orig := &ExecutionPlan{
		BaseTip:      BaseTip{ID: "p", SourceTaskIDs: []string{"t"}},
		RelatedTasks: []TaskReference{{TaskID: "t"}},
	}
	cp := CloneTip(orig).(*ExecutionPlan)
	cp.SourceTaskIDs[0] = "changed"
	cp.RelatedTasks[0].TaskID = "changed"
	assert.Equal(t, []string{"t"}, orig.SourceTaskIDs)
	assert.Equal(t, "t", orig.RelatedTasks[0].TaskID)
	assert.Equal(t, 2, len(CloneTips([]Tip{orig, orig})))
}

func makeDelta(userID string, tips []Tip, tools []*CodeTool, recent []string) *MetisMemoryDelta {
	newTips := make([]string, 0, len(tips))
	for _, tip := range tips {
		newTips = append(newTips, tip.Base().ID)
	}
	newTools := make([]string, 0, len(tools))
	for _, tool := range tools {
		newTools = append(newTools, tool.ID)
	}
	return &MetisMemoryDelta{
		UserID: userID, TaskID: "t1",
		State:     &EvolveState{Tips: tips, Tools: tools, RecentQueries: recent},
		NewTipIDs: newTips, NewToolIDs: newTools,
	}
}

func commitRecord(delta *MetisMemoryDelta) contracts.ContextEvolveRecord {
	return contracts.ContextEvolveRecord{ScopeID: delta.UserID, Algorithm: MetisAlgorithmID, Payload: delta}
}

func TestMetisMemoryStore_CommitLoadAndPersist(t *testing.T) {
	dir := t.TempDir()
	store := NewMetisMemoryStore(WithPersistDir(&dir))
	env := &EnvironmentTip{BaseTip: BaseTip{ID: "e1", SourceTaskIDs: []string{"t0"}, Content: "alpha fact", Category: TipCategoryEnvironment}}
	delta := makeDelta("u/../x", []Tip{env}, nil, []string{"q1"})
	require.NoError(t, store.Commit(context.Background(), commitRecord(delta)))

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.NotContains(t, entries[0].Name(), "/")
	assert.True(t, filepath.Ext(entries[0].Name()) == ".json")
	raw, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	require.NoError(t, err)
	var snapshot map[string]any
	require.NoError(t, json.Unmarshal(raw, &snapshot))
	assert.Equal(t, float64(2), snapshot["version"])
	assert.Len(t, snapshot["tips"], 1)

	reloaded := NewMetisMemoryStore(WithPersistDir(&dir))
	rawState, err := reloaded.LoadState(context.Background(), "u/../x")
	require.NoError(t, err)
	state, ok := rawState.(*EvolveState)
	require.True(t, ok)
	require.Len(t, state.Tips, 1)
	assert.Equal(t, "e1", state.Tips[0].Base().ID)
	assert.Equal(t, []string{"q1"}, state.RecentQueries)

	// deep copy: mutate loaded state does not affect store
	state.Tips[0].Base().Content = "mutated"
	again, err := reloaded.LoadStateTyped("u/../x")
	require.NoError(t, err)
	assert.Equal(t, "alpha fact", again.Tips[0].Base().Content)

	tips, tools, err := reloaded.LoadCandidates(context.Background(), "u/../x")
	require.NoError(t, err)
	require.Len(t, tips, 1)
	assert.Empty(t, tools)

	// custom dir
	customDir := filepath.Join(t.TempDir(), "custom")
	custom := NewMetisMemoryStore(WithPersistDir(&customDir))
	require.NoError(t, custom.Commit(context.Background(), commitRecord(makeDelta("u2", nil, nil, nil))))
	_, err = os.Stat(filepath.Join(customDir, "u2.json"))
	require.NoError(t, err)
}

func TestMetisMemoryStore_CommitRejects(t *testing.T) {
	store := NewMetisMemoryStore(WithPersistDir(nil))
	delta := makeDelta("u1", nil, nil, nil)
	err := store.Commit(context.Background(), contracts.ContextEvolveRecord{ScopeID: "u1", Algorithm: "other", Payload: delta})
	require.Error(t, err)
	err = store.Commit(context.Background(), contracts.ContextEvolveRecord{ScopeID: "u1", Algorithm: "metis", Payload: "bad"})
	require.Error(t, err)
	err = store.Commit(context.Background(), contracts.ContextEvolveRecord{ScopeID: "other", Algorithm: "metis", Payload: delta})
	require.Error(t, err)
}

func TestMetisMemoryStore_InMemoryNilPersistDir(t *testing.T) {
	store := NewMetisMemoryStore(WithPersistDir(nil))
	require.NoError(t, store.Commit(context.Background(), commitRecord(makeDelta("u1", nil, nil, []string{"q"}))))
	state, err := store.LoadStateTyped("u1")
	require.NoError(t, err)
	assert.Equal(t, []string{"q"}, state.RecentQueries)
}

func TestMetisMemoryStore_CorruptSnapshotEmptyAndWarn(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "u1.json"), []byte("{bad"), 0o644))
	store := NewMetisMemoryStore(WithPersistDir(&dir))
	state, err := store.LoadStateTyped("u1")
	require.NoError(t, err)
	assert.Empty(t, state.Tips)
	assert.Empty(t, state.Tools)
}

func TestMetisMemoryStore_LoadCandidatesFiltersInvalidated(t *testing.T) {
	store := NewMetisMemoryStore(WithPersistDir(nil))
	live := &EnvironmentTip{BaseTip: BaseTip{ID: "live", Content: "alpha", Category: TipCategoryEnvironment}}
	dead := &EnvironmentTip{BaseTip: BaseTip{ID: "dead", Content: "beta", Category: TipCategoryEnvironment, IsInvalidated: true}}
	tools := []*CodeTool{{ID: "f", FunctionName: "f"}}
	require.NoError(t, store.Commit(context.Background(), commitRecord(makeDelta("u1", []Tip{live, dead}, tools, nil))))
	tips, gotTools, err := store.LoadCandidates(context.Background(), "u1")
	require.NoError(t, err)
	require.Len(t, tips, 1)
	assert.Equal(t, "live", tips[0].Base().ID)
	assert.Len(t, gotTools, 1)
}
