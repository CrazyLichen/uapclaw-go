package attribution

import (
	"context"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
)

// TestFilterAttributionTools_开关闭集 测试开关摘除与 mark 工具联动（agent.py:374）。
func TestFilterAttributionTools_开关闭集(t *testing.T) {
	tools := BuildAttributionTools(newTestRuntime(), nil)
	assert.Len(t, FilterAttributionTools(tools, true, true), 15)
	assert.Len(t, FilterAttributionTools(tools, false, true), 13, "两件技能工具摘除")
	assert.Len(t, FilterAttributionTools(tools, true, false), 13, "两件经验工具摘除")
	assert.Len(t, FilterAttributionTools(tools, false, false), 10, "全关再摘 mark 工具")
	assert.Len(t, FilterSkillEvolutionTool(tools, false), 13)
}

// TestBuildAttributionSystemPrompt_块裁剪与重排 测试禁用块移除与目标重编号（agent.py:426）。
func TestBuildAttributionSystemPrompt_块裁剪与重排(t *testing.T) {
	prompt, err := BuildAttributionSystemPrompt("zh", false, true, true)
	require.NoError(t, err)
	assert.Contains(t, prompt, "输出语言：中文")
	disabled, err := BuildAttributionSystemPrompt("zh", false, false, false)
	require.NoError(t, err)
	assert.NotEqual(t, prompt, disabled, "禁用后 prompt 应变化")
	// 编号重排：禁用块之后的编号连续
	assert.Contains(t, disabled, "# 目标")
}

// TestStripNamedBlocks_标记语法 测试块标记移除（agent.py:396）。
func TestStripNamedBlocks_标记语法(t *testing.T) {
	prompt := "<!-- a:start -->保留块甲<!-- a:end -->\n<!-- b:start -->删除块<!-- b:end -->"
	result := stripNamedBlocks(prompt, map[string]bool{"b": true})
	assert.Equal(t, "保留块甲", result)
}

// TestRenderSignalBlock_Premark 测试信号行 JSON 与规则提示注入（agent.py:447）。
func TestRenderSignalBlock_Premark(t *testing.T) {
	signal := DiagnosticSignalCreate("错误", SignalSourceKeywordTool, nil, []string{"s:1"}, nil, int64Ptr(1), nil, nil, nil, nil)
	block := RenderSignalBlock([]*DiagnosticSignal{signal}, map[string][]string{signal.SignalID: {"xlsx读取"}})
	assert.Contains(t, block, `"rule_premark":["xlsx读取"]`)
	assert.Contains(t, block, `"source":"keyword_tool"`)
}

// TestBuildAttributionInitialPrompt_双语分节 测试中英分节与禁用开关丢失（agent.py:473）。
func TestBuildAttributionInitialPrompt_双语分节(t *testing.T) {
	signals := []*DiagnosticSignal{DiagnosticSignalCreate("错误", SignalSourceKeywordTool, nil, nil, nil, nil, nil, nil, nil, nil)}
	subjects := []*SubjectRef{{ID: "coder", DisplayName: "编码员", Kind: "member"}}
	usages := []*SkillUsage{{SkillKey: "xlsx读取", Kind: "tool", FirstNodeID: "s:1"}}
	zh := BuildAttributionInitialPrompt("整理数据", nil, signals, subjects, "zh", true, true, true, usages, nil)
	assert.Contains(t, zh, "## 任务描述")
	assert.Contains(t, zh, "## 本次轨迹使用的 Skill 清单")
	assert.Contains(t, zh, "## 经验判定（TTSE）提示")
	assert.Contains(t, zh, "xlsx读取")
	en := BuildAttributionInitialPrompt("task", nil, signals, subjects, "en", true, true, false, nil, nil)
	assert.Contains(t, en, "## Task Description")
	assert.NotContains(t, en, "Experience (TTSE) Hints", "禁用经验开关后分节丢失")
	// 无交付物范围说明
	noScope := BuildAttributionInitialPrompt("task", nil, signals, subjects, "zh", false, true, true, nil, nil)
	assert.Contains(t, noScope, "本次没有评估交付物")
}

// TestBuildWakeText_双语 测试 wake 文本组装（agent.py:621）。
func TestBuildWakeText_双语(t *testing.T) {
	check := map[string]any{"all_done": false, "missing_skill_globals": []string{"k"}}
	zh := BuildWakeText(check, "zh")
	assert.Contains(t, zh, "完成度检查未通过")
	assert.Contains(t, zh, "missing_skill_globals")
	en := BuildWakeText(check, "en")
	assert.Contains(t, en, "completion check did not pass")
}

// TestBuildTrajectorySummaryPrompts 测试摘要 agent 双提示（agent.py:651/:657）。
func TestBuildTrajectorySummaryPrompts(t *testing.T) {
	system, err := BuildTrajectorySummarySystemPrompt("zh")
	require.NoError(t, err)
	assert.Contains(t, system, "轨迹摘要 Agent")
	initial := BuildTrajectorySummaryInitialPrompt("线索", []*SubjectRef{{ID: "coder", DisplayName: "编码员", Kind: "member"}}, "zh")
	assert.Contains(t, initial, "任务线索")
	assert.Contains(t, initial, "coder | 编码员 | member")
}

// captureRailSink rail 状态汇测试桩。
type captureRailSink struct{ events []*LlmRequestEvent }

func (c *captureRailSink) Report(event *LlmRequestEvent) { c.events = append(c.events, event) }

// newCallbackContext 构造带 ModelCallInputs 的回调上下文。
func newCallbackContext(response *llmschema.AssistantMessage, iteration int) *interfaces.AgentCallbackContext {
	cbc := &interfaces.AgentCallbackContext{}
	cbc.SetInputs(&interfaces.ModelCallInputs{Response: response, ReactIteration: iteration})
	return cbc
}

// TestContextBudgetRail_计数与收口 测试用量累计与超预算收口（agent.py:73）。
func TestContextBudgetRail_计数与收口(t *testing.T) {
	budget := 10
	rail, err := NewContextBudgetRail(&budget, "attribution")
	require.NoError(t, err)
	response := &llmschema.AssistantMessage{UsageMetadata: &llmschema.UsageMetadata{InputTokens: 6, OutputTokens: 3}}
	require.NoError(t, rail.AfterModelCall(context.TODO(), newCallbackContext(response, 1)))
	assert.Equal(t, 9, rail.Spent)
	assert.False(t, rail.Exceeded)
	// 再一轮累计 12 > 10 → 超限
	require.NoError(t, rail.AfterModelCall(context.TODO(), newCallbackContext(response, 2)))
	assert.Equal(t, 18, rail.Spent)
	assert.True(t, rail.Exceeded)
	// 零预算构造报错
	zero := 0
	_, err = NewContextBudgetRail(&zero, "attribution")
	assert.Contains(t, err.Error(), "budget_tokens must be greater than zero")
	// nil 预算只计数
	countOnly, err := NewContextBudgetRail(nil, "attribution")
	require.NoError(t, err)
	require.NoError(t, countOnly.AfterModelCall(context.TODO(), newCallbackContext(response, 1)))
	assert.False(t, countOnly.Exceeded)
}

// TestLlmStatusRail_事件流 测试 running→succeeded/failed 事件序列（agent.py:175）。
func TestLlmStatusRail_事件流(t *testing.T) {
	sink := &captureRailSink{}
	rail := NewLlmStatusRail(sink, "attribution", "attribution-agent", "m1", []int{0})
	cbc := &interfaces.AgentCallbackContext{}
	cbc.SetInputs(&interfaces.ModelCallInputs{ReactIteration: 3})
	require.NoError(t, rail.BeforeModelCall(context.TODO(), cbc))
	require.Len(t, sink.events, 1)
	assert.Equal(t, "running", sink.events[0].Status)
	assert.Equal(t, "attribution", sink.events[0].Stage)
	assert.Equal(t, 3, *sink.events[0].Iteration)
	// 成功终态
	response := &llmschema.AssistantMessage{UsageMetadata: &llmschema.UsageMetadata{InputTokens: 5, TotalTokens: 7}}
	cbc.SetInputs(&interfaces.ModelCallInputs{Response: response, ReactIteration: 3})
	require.NoError(t, rail.AfterModelCall(context.TODO(), cbc))
	require.Len(t, sink.events, 2)
	assert.Equal(t, "succeeded", sink.events[1].Status)
	assert.Equal(t, 5, sink.events[1].TokenUsage["input_tokens"])
	assert.Nil(t, sink.events[1].TokenUsage["output_tokens"])
	// 异常终态：running + failed 共 4 事件
	require.NoError(t, rail.BeforeModelCall(context.TODO(), cbc))
	exCbc := &interfaces.AgentCallbackContext{}
	exCbc.SetInputs(&interfaces.ModelCallInputs{})
	exCbc.SetException(assert.AnError)
	require.NoError(t, rail.OnModelException(context.TODO(), exCbc))
	require.Len(t, sink.events, 4)
	assert.Equal(t, "failed", sink.events[3].Status)
	assert.Equal(t, "assert.AnError general error for testing", *sink.events[3].Error)
}

// TestUsageTokens_口径 测试 total 优先、input+output 回退（agent.py:57）。
func TestUsageTokens_口径(t *testing.T) {
	assert.Equal(t, 0, UsageTokens(nil))
	assert.Equal(t, 0, UsageTokens(&llmschema.AssistantMessage{}))
	assert.Equal(t, 7, UsageTokens(&llmschema.AssistantMessage{UsageMetadata: &llmschema.UsageMetadata{TotalTokens: 7}}))
	assert.Equal(t, 9, UsageTokens(&llmschema.AssistantMessage{UsageMetadata: &llmschema.UsageMetadata{InputTokens: 4, OutputTokens: 5}}))
}

// TestWithoutTimeLimits_配置改写 测试时限清除与副本独立性（agent.py:42）。
func TestWithoutTimeLimits_配置改写(t *testing.T) {
	timeout := 360.0
	chunk := 30.0
	idle := 60.0
	model, err := llm.NewModel(&llmschema.ModelClientConfig{ClientProvider: "llm_OpenAI", ClientID: "test-client", Timeout: timeout, StreamFirstChunkTimeout: &chunk, StreamIdleTimeout: &idle}, nil)
	require.NoError(t, err)
	adjusted := WithoutTimeLimits(model)
	require.NotNil(t, adjusted.ClientConfig)
	assert.InDelta(t, noLimitSeconds, adjusted.ClientConfig.Timeout, 1e-9)
	assert.Nil(t, adjusted.ClientConfig.StreamFirstChunkTimeout)
	assert.Nil(t, adjusted.ClientConfig.StreamIdleTimeout)
	assert.InDelta(t, 360.0, model.ClientConfig.Timeout, 1e-9, "原模型不被改写")
	// 非 Model 载体原样返回
	assert.Nil(t, WithoutTimeLimits(nil))
}
