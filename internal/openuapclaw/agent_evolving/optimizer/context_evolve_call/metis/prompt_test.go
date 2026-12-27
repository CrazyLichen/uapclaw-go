package metis

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFormatExistingTips_分类顺序与排除(t *testing.T) {
	tips := []Tip{
		&ExecutionPitfall{BaseTip: BaseTip{ID: "x", Category: TipCategoryExecutionPitfall, Content: "pit"}},
		&EnvironmentTip{BaseTip: BaseTip{ID: "e", Category: TipCategoryEnvironment, Content: "env"}},
		&ExecutionPitfall{BaseTip: BaseTip{ID: "dead", Category: TipCategoryExecutionPitfall, Content: "dead", IsInvalidated: true}},
		&ExecutionPlan{BaseTip: BaseTip{ID: "p", Category: TipCategoryExecutionPlan, Content: "plan"}},
	}
	out := FormatExistingTips(tips, nil)
	assert.Contains(t, out, "## Existing Knowledge Library")
	assert.Less(t, strings.Index(out, "### ENVIRONMENT"), strings.Index(out, "### EXECUTION_PLAN"))
	assert.Less(t, strings.Index(out, "### EXECUTION_PLAN"), strings.Index(out, "### EXECUTION_PITFALL"))
	assert.Contains(t, out, "- [e] env")
	assert.NotContains(t, out, "dead")
	assert.Equal(t, "## Existing Knowledge Library\n(empty)\n", FormatExistingTips(nil, nil))
	assert.NotContains(t, FormatExistingTips(tips, []string{"e"}), "- [e] env")
}

func TestFormatExistingToolsAndRecentQueries(t *testing.T) {
	assert.Equal(t, "## Existing Distilled Tools\n(none)\n", FormatExistingTools(nil))
	fromOne := FormatExistingTools([]*CodeTool{{FunctionName: "f", Docstring: "  first line\nsecond"}})
	assert.Equal(t, "## Existing Distilled Tools\n- `f`: first line\n", fromOne)
	assert.Equal(t, "", FormatRecentQueries(nil))
	assert.Equal(t, "## Recent Task Queries\n- q1\n- q2\n", FormatRecentQueries([]string{"q1", "q2"}))
}

func TestFormatRecentlyCodified(t *testing.T) {
	assert.Equal(t, "", FormatRecentlyCodified(nil))
	plan := &ExecutionPlan{BaseTip: BaseTip{ID: "p1"}}
	out := FormatRecentlyCodified([]CodifiedPlanTools{
		{Plan: plan, Tools: []*CodeTool{{FunctionName: "f1"}, {FunctionName: "f2"}}},
		{Plan: plan, Tools: nil},
	})
	assert.Equal(t, "## Recently Codified Tools\n- plan [p1] -> `f1`, `f2`\n", out)
}

func TestBuildTextReflectPrompt_占位与大段(t *testing.T) {
	prompt := BuildTextReflectPrompt(TextReflectPromptOptions{
		Query:           "my query",
		Trajectory:      "[step 1 | tool]\ntool: x",
		ExistingTips:    []Tip{&EnvironmentTip{BaseTip: BaseTip{ID: "e1", Category: TipCategoryEnvironment, Content: "fact"}}},
		ExistingTools:   nil,
		RecentQueries:   []string{"prev"},
		Outcome:         "Success",
		ExecutorContext: "  custom env  ",
	})
	assert.Contains(t, prompt, "You analyze an agent's execution trajectory")
	assert.Contains(t, prompt, "## Knowledge Entry Categories")
	assert.Contains(t, prompt, "## Executor Environment\ncustom env")
	assert.Contains(t, prompt, "Task: my query")
	assert.Contains(t, prompt, "Outcome: Success")
	assert.Contains(t, prompt, "- [e1] fact")
	assert.NotContains(t, prompt, "Dependent tools:")

	withTools := BuildTextReflectPrompt(TextReflectPromptOptions{
		Query:            "q",
		ExistingTools:    []*CodeTool{{FunctionName: "f", Docstring: "d"}},
		RecentlyCodified: []CodifiedPlanTools{{Plan: &ExecutionPlan{BaseTip: BaseTip{ID: "p"}}, Tools: []*CodeTool{{FunctionName: "f"}}}},
	})
	assert.Contains(t, withTools, "Dependent tools:")
	assert.Contains(t, withTools, "## Recently Codified Tools")
	assert.Contains(t, withTools, "Outcome: Unknown")
}

func TestBuildCodeReflectPrompt(t *testing.T) {
	prompt := BuildCodeReflectPrompt(CodeReflectPromptOptions{
		PlanContent:      "do plan",
		CandidateQueries: []string{"q1", "q2"},
		RelatedQueries:   nil,
		ExistingTools:    []*CodeTool{{FunctionName: "f", Docstring: "d"}},
		ExecutorContext:  "env",
	})
	assert.Contains(t, prompt, "You distill reusable Python helper tools")
	assert.Contains(t, prompt, "## The Plan\ndo plan")
	assert.Contains(t, prompt, "- q1\n- q2")
	assert.Contains(t, prompt, "## Related queries (same plan, broader scope)\n(none)")
	assert.Contains(t, prompt, "## Executor Environment\nenv")
}
