package metis

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeManagerLLM struct {
	response string
	err      error
	calls    int
	last     string
}

func (f *fakeManagerLLM) AsyncGenerate(_ context.Context, prompt string) (string, error) {
	f.calls++
	f.last = prompt
	if f.err != nil {
		return "", f.err
	}
	return f.response, nil
}

func TestManagerRules_格式化(t *testing.T) {
	tool := &CodeTool{
		ID: "f", FunctionName: "fetch_all_pages", Docstring: "Fetch every page.\nDetails.",
		Parameters: map[string]any{
			"page_size": map[string]any{"type": "int", "default": 10},
			"url":       map[string]any{"type": "str"},
		},
		ReturnAnnotation: "list",
	}
	sig := ToolSignature(tool)
	assert.Contains(t, sig, "url: str")
	assert.Contains(t, sig, "page_size: int = 10")
	assert.Contains(t, sig, "-> list")
	assert.Equal(t, "fetch_all_pages(page_size: int = 10, url: str) -> list", sig)

	empty := FormatTipsForFilter(nil)
	assert.Equal(t, "(none)", empty)
	tips := []Tip{
		&EnvironmentTip{BaseTip: BaseTip{ID: "e1", Category: TipCategoryEnvironment, Content: "fact"}},
		&EnvironmentTip{BaseTip: BaseTip{ID: "dead", Category: TipCategoryEnvironment, Content: "gone", IsInvalidated: true}},
	}
	assert.Equal(t, "- e1 [ENVIRONMENT]: fact", FormatTipsForFilter(tips))
	assert.Equal(t, "(none)", FormatToolsForFilter(nil))
	assert.Contains(t, FormatToolsForFilter([]*CodeTool{tool}), "- f: `fetch_all_pages(page_size: int = 10, url: str) -> list` — Fetch every page.")

	prompt := BuildManagerPrompt("do it", tips, []*CodeTool{tool})
	assert.Contains(t, prompt, "# Task\ndo it")
	assert.Contains(t, prompt, "- e1 [ENVIRONMENT]: fact")
	assert.Contains(t, prompt, "fetch_all_pages")
}

func TestParseUnifiedResponse_取最后合法选择对象(t *testing.T) {
	text := `Reasoning with an unrelated code block:
` + "```json" + `
{"stage": "analysis"}
` + "```" + `
An intermediate selection:
` + "```json" + `
{"selected_tip_ids": ["tip_old"], "selected_tool_ids": []}
` + "```" + `
Final answer:
` + "```json" + `
{"selected_tip_ids": ["tip_final"], "selected_tool_ids": ["tool_final"]}
` + "```" + `
Trailing malformed output:
` + "```json" + `
{"selected_tip_ids":
` + "```"
	ids, toolIDs := ParseUnifiedResponse(text)
	assert.Equal(t, []string{"tip_final"}, ids)
	assert.Equal(t, []string{"tool_final"}, toolIDs)
	noneTips, noneTools := ParseUnifiedResponse(`nothing`)
	assert.Equal(t, []string{}, noneTips)
	assert.Equal(t, []string{}, noneTools)
}

func TestManagerSelect_校验与空候选(t *testing.T) {
	llm := &fakeManagerLLM{}
	tips, tools, err := ManagerSelect(context.Background(), llm, "q", nil, nil)
	require.NoError(t, err)
	assert.Empty(t, tips)
	assert.Empty(t, tools)
	assert.Equal(t, 0, llm.calls, "空候选不调用 LLM")

	visible := []Tip{
		&EnvironmentTip{BaseTip: BaseTip{ID: "t1", Category: TipCategoryEnvironment, Content: "c1"}},
		&EnvironmentTip{BaseTip: BaseTip{ID: "dead", Category: TipCategoryEnvironment, Content: "c2", IsInvalidated: true}},
	}
	tool := &CodeTool{ID: "f1", FunctionName: "f1"}
	rawResp, _ := json.Marshal(map[string]any{
		"selected_tip_ids":  []string{"t1", "hallucinated", "dead"},
		"selected_tool_ids": []string{"f1", "bad_tool"},
	})
	llm.response = string(rawResp)
	tips2, tools2, err := ManagerSelect(context.Background(), llm, "q", visible, []*CodeTool{tool})
	require.NoError(t, err)
	assert.Equal(t, []string{"t1"}, tips2)
	assert.Equal(t, []string{"f1"}, tools2)
	assert.Equal(t, 1, llm.calls)
	assert.NotContains(t, llm.last, "c2", "失效 tip 不应提供给 Manager")

	llm.err = errors.New("boom")
	_, _, err = ManagerSelect(context.Background(), llm, "q", visible, nil)
	require.Error(t, err)
}
