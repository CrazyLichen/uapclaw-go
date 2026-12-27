package metis

import (
	"context"
	"encoding/json"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/context_evolve_call/contracts"
)

type fakeManagerSelectLLM struct {
	tipIDs  []string
	toolIDs []string
}

func (f *fakeManagerSelectLLM) AsyncGenerate(_ context.Context, prompt string) (string, error) {
	tips := f.tipIDs
	if tips == nil {
		re := regexp.MustCompile(`(?m)^- (\S+) \[`)
		matches := re.FindAllStringSubmatch(prompt, -1)
		tips = make([]string, 0, len(matches))
		for _, m := range matches {
			tips = append(tips, m[1])
		}
	}
	raw, _ := json.Marshal(map[string]any{
		"selected_tip_ids":  tips,
		"selected_tool_ids": f.toolIDs,
	})
	return string(raw), nil
}

func TestQueryService_空库(t *testing.T) {
	store := NewMetisMemoryStore(WithPersistDir(nil))
	svc := NewMetisQueryService(store, &fakeManagerSelectLLM{})
	res, err := svc.Retrieve(context.Background(), "u1", "anything")
	require.NoError(t, err)
	assert.Equal(t, "", res.Content)
	assert.Equal(t, []string{}, res.EvolutionContext["selected_tip_ids"])
}

func TestQueryService_Manager选择与渲染(t *testing.T) {
	store := NewMetisMemoryStore(WithPersistDir(nil))
	live := &EnvironmentTip{BaseTip: BaseTip{ID: "e_alpha", SourceTaskIDs: []string{"t0"}, Content: "alpha fact", Category: TipCategoryEnvironment}}
	live2 := &EnvironmentTip{BaseTip: BaseTip{ID: "e_beta", SourceTaskIDs: []string{"t0"}, Content: "beta fact", Category: TipCategoryEnvironment}}
	dead := &EnvironmentTip{BaseTip: BaseTip{ID: "dead", Content: "dead fact", Category: TipCategoryEnvironment, IsInvalidated: true}}
	tool := &CodeTool{ID: "helper_a", FunctionName: "helper_a", Docstring: "helper_a helper.", ReturnAnnotation: "int", Implementation: "return 1", Parameters: map[string]any{}}
	require.NoError(t, store.Commit(context.Background(), contracts.ContextEvolveRecord{
		ScopeID: "u1", Algorithm: MetisAlgorithmID,
		Payload: makeDelta("u1", []Tip{live, live2, dead}, []*CodeTool{tool}, nil),
	}))

	service := NewMetisQueryService(store, &fakeManagerSelectLLM{tipIDs: []string{"e_beta"}})
	result, err := service.Retrieve(context.Background(), "u1", "alpha question")
	require.NoError(t, err)
	assert.Equal(t, []string{"e_beta"}, result.EvolutionContext["selected_tip_ids"])
	assert.Contains(t, result.Content, "beta fact")
	assert.NotContains(t, result.Content, "alpha fact")
}

func TestQueryService_扩展plan与代码依赖(t *testing.T) {
	store := NewMetisMemoryStore(WithPersistDir(nil))
	plan := &ExecutionPlan{
		BaseTip:            BaseTip{ID: "plan_1", SourceTaskIDs: []string{"t0"}, Content: "When alpha: use helper_a.", Category: TipCategoryExecutionPlan},
		RelatedTasks:       []TaskReference{{TaskID: "t0", TaskQuery: "alpha q"}},
		DependentToolNames: []string{"helper_a"},
	}
	helperA := &CodeTool{ID: "helper_a", FunctionName: "helper_a", Docstring: "A", Implementation: "return helper_b()", Dependencies: []string{"helper_b"}, ReturnAnnotation: "int", Parameters: map[string]any{}}
	helperB := &CodeTool{ID: "helper_b", FunctionName: "helper_b", Docstring: "B", Implementation: "return 1", ReturnAnnotation: "int", Parameters: map[string]any{}}
	require.NoError(t, store.Commit(context.Background(), contracts.ContextEvolveRecord{
		ScopeID: "u1", Algorithm: MetisAlgorithmID,
		Payload: makeDelta("u1", []Tip{plan}, []*CodeTool{helperA, helperB}, nil),
	}))
	service := NewMetisQueryService(store, &fakeManagerSelectLLM{tipIDs: []string{"plan_1"}})
	result, err := service.Retrieve(context.Background(), "u1", "alpha task")
	require.NoError(t, err)
	assert.Equal(t, []string{"plan_1"}, result.EvolutionContext["selected_tip_ids"])
	assert.Equal(t, []string{"helper_a", "helper_b"}, result.Metadata["selected_tool_ids"])
	assert.Contains(t, result.Content, "When alpha")
	assert.Contains(t, result.Content, "## Distilled Knowledge")
	assert.Contains(t, result.Content, "## Distilled Tools")
	assert.Contains(t, result.Content, "helper_a() -> int")
}

func TestRenderMemoryString_分类顺序(t *testing.T) {
	tips := []Tip{
		&ExecutionPitfall{BaseTip: BaseTip{ID: "x", Content: "pit", Category: TipCategoryExecutionPitfall}},
		&EnvironmentTip{BaseTip: BaseTip{ID: "e", Content: "env", Category: TipCategoryEnvironment}},
		&ExecutionPlan{BaseTip: BaseTip{ID: "p", Content: "plan", Category: TipCategoryExecutionPlan}},
	}
	out := RenderMemoryString(tips, nil)
	assert.Contains(t, out, "### ENVIRONMENT")
	assert.Less(t, indexOf(out, "### ENVIRONMENT"), indexOf(out, "### EXECUTION_PLAN"))
	assert.Less(t, indexOf(out, "### EXECUTION_PLAN"), indexOf(out, "### EXECUTION_PITFALL"))
	assert.Contains(t, out, "[1] env")
	assert.Contains(t, out, "[2] plan")
	assert.Contains(t, out, "[3] pit")
}

func indexOf(s, sub string) int {
	return regexp.MustCompile(regexp.QuoteMeta(sub)).FindStringIndex(s)[0]
}
