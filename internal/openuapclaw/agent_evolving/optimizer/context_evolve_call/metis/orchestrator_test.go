package metis

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testPlan(tipID string, candidates ...[2]string) *ExecutionPlan {
	refs := make([]TaskReference, 0, len(candidates))
	for _, c := range candidates {
		refs = append(refs, TaskReference{TaskID: c[0], TaskQuery: c[1]})
	}
	return &ExecutionPlan{
		BaseTip: BaseTip{
			ID: tipID, SourceTaskIDs: []string{"t0"}, Content: "When doing X: (1) a, (2) b.",
			Category: TipCategoryExecutionPlan,
		},
		CodifyCandidateTasks: refs,
	}
}

func TestEvolveAfterTask_反思创建Tip(t *testing.T) {
	llm := &fakeReflectorLLM{reflectJSON: `[{"action": "create", "id": "env_page_size", "label": "ENVIRONMENT", "content": "Listing calls default to 10 items per page.", "source": "success"}]`}
	state := &EvolveState{}
	EvolveAfterTask(context.Background(), llm, EvolveAfterTaskOptions{
		TaskID: "t1", Query: "list all items", Trajectory: "[step 1 | tool]\ntool: list_items",
		SelectedTipIDs: []string{}, State: state, Threshold: 3,
	})
	require.Len(t, state.Tips, 1)
	assert.Equal(t, "env_page_size", state.Tips[0].Base().ID)
	_, ok := state.Tips[0].(*EnvironmentTip)
	assert.True(t, ok)
	assert.Equal(t, []string{"list all items"}, state.RecentQueries)
}

func TestEvolveAfterTask_默认id跨任务唯一(t *testing.T) {
	llm := &fakeReflectorLLM{reflectJSON: `[{"action": "create", "label": "ENVIRONMENT", "content": "A reusable environment fact.", "source": "success"}]`}
	state := &EvolveState{}
	for _, taskID := range []string{"task_1", "task_2"} {
		EvolveAfterTask(context.Background(), llm, EvolveAfterTaskOptions{
			TaskID: taskID, Query: "query for " + taskID, State: state, Threshold: 3,
		})
	}
	require.Len(t, state.Tips, 2)
	assert.Equal(t, "environment_task_1_0", state.Tips[0].Base().ID)
	assert.Equal(t, "environment_task_2_0", state.Tips[1].Base().ID)
}

func TestEvolveAfterTask_plan到手提阈值提炼CodeTool(t *testing.T) {
	codifyJSON := `[{"function_name": "fetch_all_pages", "docstring": "Fetch every page.", "parameters": {"page_size": {"type": "int", "description": "size", "default": 10}}, "return_annotation": "list", "implementation": "return []"}]`
	llm := &fakeReflectorLLM{reflectJSON: "[]", codifyJSON: codifyJSON}
	plan := testPlan("plan_1", [2]string{"t1", "first query"})
	state := &EvolveState{Tips: []Tip{plan}}
	EvolveAfterTask(context.Background(), llm, EvolveAfterTaskOptions{
		TaskID: "t2", Query: "second query", SelectedTipIDs: []string{plan.ID},
		State: state, Threshold: 2, Outcome: "Success",
	})
	require.Len(t, state.Tools, 1)
	assert.Equal(t, "fetch_all_pages", state.Tools[0].FunctionName)
	require.NotNil(t, state.Tools[0].SourcePlanID)
	assert.Equal(t, plan.ID, *state.Tools[0].SourcePlanID)
	assert.Empty(t, plan.CodifyCandidateTasks)
	related := map[string]struct{}{}
	for _, ref := range plan.RelatedTasks {
		related[ref.TaskID] = struct{}{}
	}
	assert.Contains(t, related, "t1")
	assert.Contains(t, related, "t2")
}

func TestEvolveAfterTask_不足阈值仅记候选(t *testing.T) {
	llm := &fakeReflectorLLM{reflectJSON: "[]", codifyJSON: "[]"}
	plan := testPlan("plan_1")
	state := &EvolveState{Tips: []Tip{plan}}
	EvolveAfterTask(context.Background(), llm, EvolveAfterTaskOptions{
		TaskID: "t1", Query: "only query", SelectedTipIDs: []string{plan.ID},
		State: state, Threshold: 3, Outcome: "Success",
	})
	assert.Empty(t, state.Tools)
	require.Len(t, plan.CodifyCandidateTasks, 1)
	assert.Equal(t, "t1", plan.CodifyCandidateTasks[0].TaskID)
}

func TestEvolveAfterTask_非成功不记候选(t *testing.T) {
	llm := &fakeReflectorLLM{reflectJSON: "[]"}
	for _, outcome := range []string{"Failure", "Unknown"} {
		plan := testPlan("plan_1")
		state := &EvolveState{Tips: []Tip{plan}}
		EvolveAfterTask(context.Background(), llm, EvolveAfterTaskOptions{
			TaskID: "t_" + outcome, Query: "some query", SelectedTipIDs: []string{plan.ID},
			State: state, Threshold: 3, Outcome: outcome,
		})
		assert.Empty(t, plan.CodifyCandidateTasks)
	}
}

func TestEvolveAfterTask_update失效并追加(t *testing.T) {
	llm := &fakeReflectorLLM{reflectJSON: `[{"action": "update", "target_ids": ["env_old"], "id": "env_new", "content": "Merged and corrected fact.", "source": "failure"}]`}
	old := &EnvironmentTip{BaseTip: BaseTip{ID: "env_old", SourceTaskIDs: []string{"t0"}, Content: "Stale fact.", Category: TipCategoryEnvironment}}
	state := &EvolveState{Tips: []Tip{old}}
	EvolveAfterTask(context.Background(), llm, EvolveAfterTaskOptions{
		TaskID: "t1", Query: "q", State: state, Threshold: 3,
	})
	assert.True(t, old.IsInvalidated)
	live := state.LiveTips()
	require.Len(t, live, 1)
	assert.Equal(t, "env_new", live[0].Base().ID)
	assert.Equal(t, []string{"t0", "t1"}, live[0].Base().SourceTaskIDs)
}

func TestApplyTipUpdates_校验与合并(t *testing.T) {
	old1 := &EnvironmentTip{BaseTip: BaseTip{ID: "e1", SourceTaskIDs: []string{"t1"}, Content: "c1", Category: TipCategoryEnvironment}}
	old2 := &EnvironmentTip{BaseTip: BaseTip{ID: "e2", SourceTaskIDs: []string{"t2"}, Content: "c2", Category: TipCategoryEnvironment}}
	plan := testPlan("p1")
	planComp := testPlan("p2")
	planComp.BaseTip.Category = TipCategoryExecutionPlan
	tool := &CodeTool{ID: "f", FunctionName: "f", SourcePlanID: stringPtr("p1")}
	tips := []Tip{old1, old2, plan, planComp}
	// 跨分类 round 丢弃
	applied := ApplyTipUpdates(&tips, []*CodeTool{tool}, []*TipUpdate{
		{TargetIDs: []string{"e1", "p1"}, NewID: "bad", NewContent: "x", SourceTaskIDs: []string{"t3"}},
		{TargetIDs: []string{"missing"}, NewID: "bad2", NewContent: "x"},
		{TargetIDs: []string{"e1", "e2"}, NewID: "p1", NewContent: "x"}, // 新 id 与存活 plan 冲突
	})
	assert.Equal(t, 0, applied)
	assert.False(t, old1.IsInvalidated)

	applied = ApplyTipUpdates(&tips, []*CodeTool{tool}, []*TipUpdate{
		{TargetIDs: []string{"e1", "e2"}, NewID: "e_new", NewContent: "merged", SourceTaskIDs: []string{"t3", "t1"}},
		{TargetIDs: []string{"p1"}, NewID: "p_new", NewContent: "new plan", NewDependentToolNames: []string{"f", "unknown"}, SourceTaskIDs: []string{"t4"}},
	})
	assert.Equal(t, 2, applied)
	assert.True(t, old1.IsInvalidated)
	assert.True(t, old2.IsInvalidated)
	assert.True(t, plan.IsInvalidated)
	liveIDs := map[string]Tip{}
	for _, tip := range tips {
		if !tip.Base().IsInvalidated {
			liveIDs[tip.Base().ID] = tip
		}
	}
	envNew, ok := liveIDs["e_new"].(*EnvironmentTip)
	require.True(t, ok)
	assert.Equal(t, "merged", envNew.Content)
	assert.Equal(t, []string{"t1", "t2", "t3"}, envNew.SourceTaskIDs)
	planNew, ok := liveIDs["p_new"].(*ExecutionPlan)
	require.True(t, ok)
	assert.Equal(t, []string{"f"}, planNew.DependentToolNames)
	require.NotNil(t, tool.SourcePlanID)
	assert.Equal(t, "p_new", *tool.SourcePlanID)
}

func TestSanitizeQuery和候选消费与分组(t *testing.T) {
	assert.Equal(t, "a b c", SanitizeQuery("  a\n b\tc  "))
	long := strings.Repeat("x", 305)
	out := SanitizeQuery(long)
	assert.Equal(t, 300, len(out))
	assert.True(t, strings.HasSuffix(out, "..."))

	plan := testPlan("p1")
	for i := 0; i < 25; i++ {
		ConsumeCodifyCandidates(plan, []TaskReference{{TaskID: "x" + string(rune('a'+i)), TaskQuery: "q"}})
	}
	assert.Len(t, plan.RelatedTasks, 20)

	plan2 := testPlan("p2")
	tools := []*CodeTool{
		{ID: "a", FunctionName: "a", SourcePlanID: stringPtr("p1")},
		{ID: "b", FunctionName: "b", SourcePlanID: stringPtr("p2")},
		{ID: "c", FunctionName: "c"},
	}
	groups := GroupCodifyByPlan(tools, []Tip{plan2, testPlan("p1")})
	require.Len(t, groups, 2)
	assert.Equal(t, "p1", groups[0].Plan.Base().ID)
	assert.Len(t, groups[0].Tools, 1)
	assert.Equal(t, "p2", groups[1].Plan.Base().ID)
}

func stringPtr(s string) *string { return &s }
