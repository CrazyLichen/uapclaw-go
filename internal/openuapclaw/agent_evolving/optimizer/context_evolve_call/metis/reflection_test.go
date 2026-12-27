package metis

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeReflectorLLM struct {
	reflectJSON string
	codifyJSON  string
	prompts     []string
}

func (f *fakeReflectorLLM) AsyncGenerate(_ context.Context, prompt string) (string, error) {
	f.prompts = append(f.prompts, prompt)
	if strings.Contains(prompt, "You distill reusable Python helper tools") {
		return "analysis...\n```json\n" + f.codifyJSON + "\n```", nil
	}
	if strings.Contains(prompt, "## Knowledge Entry Categories") {
		return "analysis...\n```json\n" + f.reflectJSON + "\n```", nil
	}
	return "```json\n[]\n```", nil
}

func TestParseFencedArray_取最后合法数组(t *testing.T) {
	text := "前置\n```json\n[{\"a\":1}]\n```\n中间\n```json\nnot json\n```\n```json\n[{\"a\":2}]\n```"
	arr, ok := parseFencedArray(text)
	require.True(t, ok)
	require.Len(t, arr, 1)
	assert.Equal(t, float64(2), arr[0].(map[string]any)["a"])
	_, ok = parseFencedArray("无围栏")
	assert.False(t, ok)
	_, ok = parseFencedArray("```json\n{\"a\":1}\n```")
	assert.False(t, ok)
}

func TestParseReflection_create与update(t *testing.T) {
	parsed := []any{
		map[string]any{
			"action": "create", "label": "ENVIRONMENT", "content": "fact", "source": "success",
		},
		map[string]any{
			"action": "create", "id": "p1", "label": "execution_plan", "content": "plan",
			"dependent_tools": []any{"known", "unknown"},
		},
		map[string]any{
			"action": "update", "target_ids": []any{"env_old", "env_old2"}, "id": "env_new",
			"content": "merged", "dependent_tools": []any{"known"},
		},
		map[string]any{"action": "create", "label": "BAD", "content": "x"},
		map[string]any{"action": "create", "label": "ENVIRONMENT", "content": ""},
		map[string]any{"action": "update", "id": "x"},
		map[string]any{"action": "unknown"},
		"not-a-map",
	}
	items := ParseReflection(parsed, "t1", "q1", []string{"known"})
	require.Len(t, items, 3)

	var env *EnvironmentTip
	for _, item := range items {
		if tip, ok := item.(*EnvironmentTip); ok && tip.ID != "" {
			env = tip
		}
	}
	require.NotNil(t, env)
	assert.Equal(t, "environment_t1_0", env.ID, "缺省 id = category_taskId_index（空 id 使用 index 0）")
	assert.Equal(t, []string{"t1"}, env.SourceTaskIDs)

	var plan *ExecutionPlan
	for _, item := range items {
		if p, ok := item.(*ExecutionPlan); ok {
			plan = p
		}
	}
	require.NotNil(t, plan)
	assert.Equal(t, "p1", plan.ID)
	assert.Equal(t, []string{"known"}, plan.DependentToolNames)
	assert.Equal(t, []TaskReference{{TaskID: "t1", TaskQuery: "q1"}}, plan.CodifyCandidateTasks)

	var upd *TipUpdate
	for _, item := range items {
		if u, ok := item.(*TipUpdate); ok {
			upd = u
		}
	}
	require.NotNil(t, upd)
	assert.Equal(t, []string{"env_old", "env_old2"}, upd.TargetIDs)
	assert.Equal(t, "env_new", upd.NewID)
	assert.Equal(t, "merged", upd.NewContent)
	assert.Equal(t, []string{"known"}, upd.NewDependentToolNames)
	assert.Equal(t, []string{"t1"}, upd.SourceTaskIDs)
}

func TestParseCodeTools(t *testing.T) {
	planID := "plan_1"
	parsed := []any{
		map[string]any{
			"function_name":     "fetch_all_pages",
			"docstring":         "Fetch every page.",
			"parameters":        map[string]any{"page_size": map[string]any{"type": "int", "default": 10}},
			"return_annotation": "list",
			"implementation":    "return []",
		},
		map[string]any{},
		"bad",
	}
	tools := ParseCodeTools(parsed, []string{"t1", "t2"}, &planID)
	require.Len(t, tools, 2)
	assert.Equal(t, "fetch_all_pages", tools[0].ID)
	assert.Equal(t, "fetch_all_pages", tools[0].FunctionName)
	assert.Equal(t, []string{"t1", "t2"}, tools[0].SourceTaskIDs)
	require.NotNil(t, tools[0].SourcePlanID)
	assert.Equal(t, "plan_1", *tools[0].SourcePlanID)
	assert.Equal(t, "tool_1", tools[1].FunctionName)
	assert.Equal(t, "Any", tools[1].ReturnAnnotation)
	assert.Equal(t, "pass", tools[1].Implementation)
}

func TestReflectText_与ReflectCodePlanOnly_调用契约(t *testing.T) {
	llm := &fakeReflectorLLM{reflectJSON: `[{"action":"create","id":"e1","label":"ENVIRONMENT","content":"fact"}]`, codifyJSON: `[]`}
	items, err := ReflectText(context.Background(), llm, ReflectTextOptions{
		TaskID: "t1", Query: "q1", Trajectory: "steps", ExistingTips: []Tip{}, ExistingTools: []*CodeTool{}, RecentQueries: []string{},
	})
	require.NoError(t, err)
	require.Len(t, items, 1)
	_, ok := items[0].(*EnvironmentTip)
	assert.True(t, ok)
	require.Len(t, llm.prompts, 1)
	assert.Contains(t, llm.prompts[0], "## Knowledge Entry Categories")

	tools, err := ReflectCodePlanOnly(context.Background(), llm, ReflectCodePlanOnlyOptions{
		Plan:           &ExecutionPlan{BaseTip: BaseTip{ID: "p1", Content: "plan"}},
		CandidatePairs: [][2]string{{"t1", "q1"}},
		ExistingTools:  []*CodeTool{},
	})
	require.NoError(t, err)
	assert.Empty(t, tools)
	// 空候选不调 LLM
	llm.prompts = nil
	tools, err = ReflectCodePlanOnly(context.Background(), llm, ReflectCodePlanOnlyOptions{Plan: &ExecutionPlan{}})
	require.NoError(t, err)
	assert.Empty(t, tools)
	assert.Empty(t, llm.prompts)
}
