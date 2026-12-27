package metis

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestScanToolDependencies_排序与自身排除(t *testing.T) {
	assert.Equal(t, []string{"helper", "other"}, ScanToolDependencies(`def f(): helper(); other(); helper()`, []string{"helper", "other", "f"}, "f"))
	assert.Empty(t, ScanToolDependencies("x", nil, "f"))
	assert.Empty(t, ScanToolDependencies("x", []string{"f"}, "f"))
}

func TestPopulateDependencies(t *testing.T) {
	tools := []*CodeTool{
		{ID: "a", FunctionName: "a", Implementation: "return b()"},
		{ID: "b", FunctionName: "b", Implementation: "return 1"},
	}
	total := PopulateDependencies(tools)
	assert.Equal(t, 1, total)
	assert.Equal(t, []string{"b"}, tools[0].Dependencies)
	assert.Empty(t, tools[1].Dependencies)
}

func TestExpandPlanToTools(t *testing.T) {
	plan := &ExecutionPlan{
		BaseTip:            BaseTip{ID: "plan_1", Category: TipCategoryExecutionPlan},
		DependentToolNames: []string{"helper_a", "missing", "helper_b", "already"},
	}
	tools := []*CodeTool{
		{ID: "helper_a", FunctionName: "helper_a"},
		{ID: "helper_b", FunctionName: "helper_b"},
		{ID: "already", FunctionName: "already"},
	}
	pulled := ExpandPlanToTools([]string{"plan_1"}, []Tip{plan}, []string{"already"}, tools)
	assert.Equal(t, []string{"helper_a", "helper_b"}, pulled)
	// 未选中的 plan 不拉取
	assert.Empty(t, ExpandPlanToTools(nil, []Tip{plan}, []string{"already"}, tools))
	assert.Empty(t, ExpandPlanToTools([]string{"plan_1"}, []Tip{&BaseTip{ID: "plan_1"}}, nil, tools))
}

func TestExpandCodeDependencies_BFS(t *testing.T) {
	a := &CodeTool{ID: "a", FunctionName: "a", Dependencies: []string{"b"}}
	b := &CodeTool{ID: "b", FunctionName: "b", Dependencies: []string{"c", "missing"}}
	c := &CodeTool{ID: "c", FunctionName: "c"}
	expanded, added := ExpandCodeDependencies([]*CodeTool{a}, []*CodeTool{a, b, c})
	assert.Equal(t, []string{"b", "c"}, added)
	assert.Equal(t, []*CodeTool{a, b, c}, expanded)
}
