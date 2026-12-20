package evolution

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
)

// drain_test.go 增量排空与 clean-window gate 测试。
// 2026-12-20 22.8 采集面回收：注入面从 builder.RecordSpan 改为 processor
// OnEnd 推送（pushTestSpan），增量权威源=processor.Drain 订阅。

// recordRawToolSpan 经 processor 推送带原始 arguments/result 的 tool span。
func recordRawToolSpan(t *testing.T, rail *EvolutionRail, args, result string) {
	t.Helper()
	attrs := map[string]string{
		"gen_ai.operation.name": "execute_tool",
		"gen_ai.tool.name":      "t",
		"gen_ai.tool.call.id":   "",
	}
	if args != "" {
		attrs["gen_ai.tool.call.arguments"] = args
	}
	if result != "" {
		attrs["gen_ai.tool.call.result"] = result
	}
	pushTestSpan(t, rail, "execute_tool t", attrs)
}

// drainSubscription 排空当前订阅，返回增量轨迹（对齐 Python processor.drain）。
func drainSubscription(rail *EvolutionRail) (*trajectory.Trajectory, []map[string]any) {
	proc, ok := rail.scopeProcessor().(*trajectory.TrajectorySpanProcessor)
	if !ok {
		return nil, nil
	}
	return proc.Drain(rail.currentCapture.subscription)
}

// TestCaptureQualityIssues_合法JSON无问题 合法 JSON 载荷不产出 issue。
func TestCaptureQualityIssues_合法JSON无问题(t *testing.T) {
	rail := newScopeTestRail(t, "sess-quality-ok")
	recordRawToolSpan(t, rail, `{"k":1}`, `["ok"]`)
	increment, _ := drainSubscription(rail)
	require.NotNil(t, increment)
	assert.Empty(t, captureQualityIssues(increment))
}

// TestCaptureQualityIssues_畸形JSON产出issue 非法 JSON 载荷产出 tool_payload_json_error。
// Python: evolution_rail.py:754 _capture_quality_issues。
func TestCaptureQualityIssues_畸形JSON产出issue(t *testing.T) {
	rail := newScopeTestRail(t, "sess-quality-bad")
	recordRawToolSpan(t, rail, `{"k":`, `{bad`)
	increment, _ := drainSubscription(rail)
	require.NotNil(t, increment)
	issues := captureQualityIssues(increment)
	require.Len(t, issues, 2)
	assert.Equal(t, "tool_payload_json_error", issues[0]["code"])
	assert.Equal(t, "gen_ai.tool.call.arguments", issues[0]["attribute"])
	assert.Equal(t, "gen_ai.tool.call.result", issues[1]["attribute"])
	// 非 JSON 形态（非 [/{ 开头）不校验。
	rail2 := newScopeTestRail(t, "sess-quality-plain")
	recordRawToolSpan(t, rail2, "plain text", "")
	increment2, _ := drainSubscription(rail2)
	assert.Empty(t, captureQualityIssues(increment2))
}

// TestDrainForHook_gate 生效 带质量问题的增量不入 clean 窗口。
// Python: _drain_for_hook `if issues: return None, increment, issues`。
func TestDrainForHook_gate生效(t *testing.T) {
	rail := newScopeTestRail(t, "sess-gate")
	recordRawToolSpan(t, rail, `{"k":`, "")
	window, increment, issues, err := rail.drainForHook(rail.currentCapture, "", true)
	require.NoError(t, err)
	assert.Nil(t, window, "gate 生效时窗口应为 nil")
	require.NotNil(t, increment)
	require.Len(t, issues, 1)
	// 窗口未被污染。
	projection, perr := rail.projectScopeWindow(rail.currentCapture)
	require.NoError(t, perr)
	assert.Empty(t, trajectory.IterSpans(projection))
}

// TestDrainForHook_missingRequiredSpan 模型/工具回调缺对应 ended span 报 issue。
// Python: _drain_for_hook required_category 分支。
func TestDrainForHook_missingRequiredSpan(t *testing.T) {
	rail := newScopeTestRail(t, "sess-missing")
	recordRawToolSpan(t, rail, "{}", "{}")
	// required=llm 但增量只有 tool span → missing_required_span。
	window, increment, issues, err := rail.drainForHook(rail.currentCapture, "llm", true)
	require.NoError(t, err)
	assert.Nil(t, window)
	require.NotNil(t, increment)
	require.Len(t, issues, 1)
	assert.Equal(t, "missing_required_span", issues[0]["code"])
	assert.Equal(t, "llm", issues[0]["category"])
	// required=tool 命中 → 正常合并。
	recordRawToolSpan(t, rail, "{}", "{}")
	window, _, issues, err = rail.drainForHook(rail.currentCapture, "tool", true)
	require.NoError(t, err)
	assert.Nil(t, issues)
	assert.NotNil(t, window)
}

// TestDrainForHook_事件类别进增量 context.window.commit event span 经订阅
// 进入增量（22.8 采集面回收的回归锚点：事件类不丢）。
func TestDrainForHook_事件类别进增量(t *testing.T) {
	rail := newScopeTestRail(t, "sess-event")
	pushTestSpan(t, rail, "context.window.commit", map[string]string{
		"uapclaw.trajectory.record.kind": "event",
		"uapclaw.trajectory.event_kind":  "context.window.commit",
	})
	_, increment, issues, err := rail.drainForHook(rail.currentCapture, "", true)
	require.NoError(t, err)
	assert.Nil(t, issues)
	require.NotNil(t, increment)
	found := false
	for _, span := range trajectory.IterSpans(increment.ToOTLP()) {
		if trajectory.SpanAttributes(span)["uapclaw.trajectory.event_kind"] == "context.window.commit" {
			found = true
		}
	}
	assert.True(t, found, "event 类 span 应进入订阅增量")
}

// TestDrainForHook_跨钩子增量合并 llm/event/tool 多类别合并进同一窗口。
// Python: _merge_clean_increment。
func TestDrainForHook_跨钩子增量合并(t *testing.T) {
	rail := newScopeTestRail(t, "sess-multi")
	pushTestSpan(t, rail, "chat m", map[string]string{"gen_ai.operation.name": "chat"})
	recordRawToolSpan(t, rail, "{}", "{}")
	window, _, issues, err := rail.drainForHook(rail.currentCapture, "", true)
	require.NoError(t, err)
	assert.Nil(t, issues)
	require.NotNil(t, window)
	cats := map[string]int{}
	for _, span := range trajectory.IterSpans(window.ToOTLP()) {
		cats[trajectory.SpanCategory(span)]++
	}
	assert.GreaterOrEqual(t, cats["llm"], 1, "窗口应含 llm span")
	assert.GreaterOrEqual(t, cats["tool"], 1, "窗口应含 tool span")
}

// TestBeforeInvoke_无订阅时drain为空 未订阅 capture 的 drain 返回空。
func TestBeforeInvoke_无订阅时drain为空(t *testing.T) {
	rail := NewEvolutionRail(noOpExtension{})
	window, increment, issues, err := rail.drainForHook(nil, "", true)
	require.NoError(t, err)
	assert.Nil(t, window)
	assert.Nil(t, increment)
	assert.Nil(t, issues)
}

// cbcToolCallInputs 构造工具回调上下文（保留旧测试的接口面引用）。
func cbcToolCallInputs(toolName string) *agentinterfaces.AgentCallbackContext {
	cbc := &agentinterfaces.AgentCallbackContext{}
	cbc.SetInputs(&agentinterfaces.ToolCallInputs{ToolName: toolName})
	return cbc
}
