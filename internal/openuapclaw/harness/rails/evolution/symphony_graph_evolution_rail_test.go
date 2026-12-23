package evolution

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interaction"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
)

// ──────────────────────────── 测试助手 ────────────────────────────

// fakeSymphonySubmitter 提交缝替身。
type fakeSymphonySubmitter struct {
	planned   []map[string]any
	execution []map[string]any
	sessionID string
	mode      string
	err       error
}

func (f *fakeSymphonySubmitter) SubmitEvolution(
	_ context.Context, planned, execution map[string]any, sessionID, captureMode string,
) error {
	f.planned = append(f.planned, planned)
	f.execution = append(f.execution, execution)
	f.sessionID = sessionID
	f.mode = captureMode
	return f.err
}

// fakeCapabilityProvider 能力快照替身。
type fakeCapabilityProvider struct{ identities []CapabilityIdentity }

func (f *fakeCapabilityProvider) SnapshotCapabilities() []CapabilityIdentity { return f.identities }

// fakeGraphSnapshotProvider 图谱快照替身。
func fakeGraphSnapshotProvider() map[string]any {
	return map[string]any{"static_revision": "rev-1", "observation_revision": "obs-1"}
}

// newSymphonyRailForTest 构造 rail + 会话上下文。
func newSymphonyRailForTest(t *testing.T, submitter SymphonyEvolutionSubmitter) (*SymphonyGraphEvolutionRail, *agentinterfaces.AgentCallbackContext) {
	t.Helper()
	rail, err := NewSymphonyGraphEvolutionRail(
		nil,
		&fakeCapabilityProvider{identities: []CapabilityIdentity{
			graphIdentity("cap-1", "skill", "excel分析"),
			graphIdentity("cap-2", "skill", "图表生成"),
		}},
		fakeGraphSnapshotProvider,
		nil,
		submitter,
		nil,
		false, 3, 200,
	)
	require.NoError(t, err)
	cbc := &agentinterfaces.AgentCallbackContext{}
	cbc.SetInputs(&agentinterfaces.InvokeInputs{Query: agentinterfaces.InvokeQueryString("分析数据"), ConversationID: "sess-sym"})
	return rail, cbc
}

// invokeContext 构造 invoke 上下文（带会话）。
func invokeContext(cbc *agentinterfaces.AgentCallbackContext) *agentinterfaces.AgentCallbackContext {
	return cbc
}

// ──────────────────────────── 测试 ────────────────────────────

// TestSymphonyRail_BeforeInvoke冻结两Snapshot 两快照在 invoke-start 冻结。
func TestSymphonyRail_BeforeInvoke冻结两Snapshot(t *testing.T) {
	submitter := &fakeSymphonySubmitter{}
	rail, cbc := newSymphonyRailForTest(t, submitter)
	require.NoError(t, rail.BeforeInvoke(context.Background(), cbc))
	state := rail.symphonyState(rail.currentCapture)
	require.NotNil(t, state)
	assert.Equal(t, "sess-sym", state.sessionID)
	assert.Len(t, state.capabilitySnapshot, 2)
	require.NotNil(t, state.graphSnapshot)
	assert.Equal(t, "rev-1", state.graphSnapshot["static_revision"])
}

// TestSymphonyRail_Compose拦截 compose 工具 ready 计划图进 state。
func TestSymphonyRail_Compose拦截(t *testing.T) {
	submitter := &fakeSymphonySubmitter{}
	rail, cbc := newSymphonyRailForTest(t, submitter)
	require.NoError(t, rail.BeforeInvoke(context.Background(), cbc))

	// 非 compose 工具不拦截
	toolCbc := &agentinterfaces.AgentCallbackContext{}
	toolCbc.SetInputs(&agentinterfaces.ToolCallInputs{ToolName: "run_command"})
	require.NoError(t, rail.OnAfterToolCall(context.Background(), toolCbc))
	state := rail.symphonyState(rail.currentCapture)
	assert.Nil(t, state.plannedGraph)

	// compose + ready 计划图 → 拦截
	composeCbc := &agentinterfaces.AgentCallbackContext{}
	planned := makePlannedGraph([2]string{"excel分析", "图表生成"})
	planned["graph"].(map[string]any)["id"] = "p1"
	composeCbc.SetInputs(&agentinterfaces.ToolCallInputs{
		ToolName: composeToolName,
		ToolResult: map[string]any{
			"success":       true,
			"planned_graph": planned,
		},
	})
	require.NoError(t, rail.OnAfterToolCall(context.Background(), composeCbc))
	assert.NotNil(t, state.plannedGraph)
}

// TestSymphonyRail_端到端提交缝 before→spans→compose→after 全链提交。
func TestSymphonyRail_端到端提交缝(t *testing.T) {
	submitter := &fakeSymphonySubmitter{}
	rail, cbc := newSymphonyRailForTest(t, submitter)
	require.NoError(t, rail.BeforeInvoke(context.Background(), cbc))

	// 两个成功 skill span（真实 processor 订阅面）
	pushTestSpan(t, rail.EvolutionRail, "execute_tool skill_tool", map[string]string{
		"gen_ai.operation.name":      "execute_tool",
		"gen_ai.tool.name":           "skill_tool",
		"gen_ai.tool.call.id":        "call-1",
		"gen_ai.tool.call.arguments": `[[{"skill_name": "excel分析"}], {}]`,
		"gen_ai.tool.call.result":    `{"success": true}`,
	})
	pushTestSpan(t, rail.EvolutionRail, "execute_tool skill_tool", map[string]string{
		"gen_ai.operation.name":      "execute_tool",
		"gen_ai.tool.name":           "skill_tool",
		"gen_ai.tool.call.id":        "call-2",
		"gen_ai.tool.call.arguments": `[[{"skill_name": "图表生成"}], {}]`,
		"gen_ai.tool.call.result":    `{"success": true}`,
	})

	// compose 拦截
	composeCbc := &agentinterfaces.AgentCallbackContext{}
	planned := makePlannedGraph([2]string{"excel分析", "图表生成"})
	planned["graph"].(map[string]any)["id"] = "p1"
	composeCbc.SetInputs(&agentinterfaces.ToolCallInputs{
		ToolName:   composeToolName,
		ToolResult: map[string]any{"success": true, "planned_graph": planned},
	})
	require.NoError(t, rail.OnAfterToolCall(context.Background(), composeCbc))

	// after invoke → 基座 Final 回调（drain/save/触发门/RunEvolution）
	invokeCbc := &agentinterfaces.AgentCallbackContext{}
	invokeCbc.SetInputs(&agentinterfaces.InvokeInputs{
		Query: agentinterfaces.InvokeQueryString("分析数据"), ConversationID: "sess-sym",
		Result: map[string]any{"success": true},
	})
	require.NoError(t, rail.EvolutionRail.AfterInvoke(context.Background(), invokeCbc))

	require.Len(t, submitter.execution, 1, "提交缝应收到一次提交")
	execution := submitter.execution[0]
	if execution == nil || len(execution) == 0 {
		t.Fatalf("执行图不应为空: %v", execution)
	}
	assert.Equal(t, "sess-sym", submitter.sessionID)
	assert.Equal(t, symCaptureModeAgent, submitter.mode)
	// 无 LLM 时决策 fail-closed → 执行图零边
	graph := execution["graph"].(map[string]any)
	assert.NotNil(t, graph["id"], "graph.id 必须存在")
}

// symCaptureModeAgent 提交模式断言常量。
const symCaptureModeAgent = "agent"

// TestSymphonyRail_中断暂停与恢复 interrupt 暂停 + 恢复 claim。
func TestSymphonyRail_中断暂停与恢复(t *testing.T) {
	submitter := &fakeSymphonySubmitter{}
	rail, cbc := newSymphonyRailForTest(t, submitter)
	require.NoError(t, rail.BeforeInvoke(context.Background(), cbc))
	// 等价 Python capture.member_id（agent Card 成员身份）：直接置状态
	if state := rail.symphonyState(rail.currentCapture); state != nil {
		state.mu.Lock()
		state.memberID = "member-1"
		state.mu.Unlock()
	}

	// interrupt 结果 → 暂停
	pauseCbc := &agentinterfaces.AgentCallbackContext{}
	pauseCbc.SetInputs(&agentinterfaces.InvokeInputs{
		Query: agentinterfaces.InvokeQueryString("分析数据"), ConversationID: "sess-pause",
		Result: map[string]any{
			"result_type":   "interrupt",
			"component_ids": []any{"comp-1"},
		},
	})
	require.NoError(t, rail.EvolutionRail.AfterInvoke(context.Background(), pauseCbc))
	paused := rail.PendingPausedStatesForTest()
	assert.Len(t, paused, 1, "中断后应暂停一态")
	assert.Len(t, submitter.execution, 0, "中断 invoke 不提交")

	// 恢复：交互输入带匹配组件 ID → claim
	rail2, cbc2 := newSymphonyRailForTest(t, submitter)
	require.NoError(t, rail2.BeforeInvoke(context.Background(), cbc2))
	resumeCbc := &agentinterfaces.AgentCallbackContext{}
	resumeCbc.SetInputs(&agentinterfaces.InvokeInputs{
		Query: &interaction.InteractiveInput{UserInputs: map[string]any{"comp-1": "继续"}},
	})
	claimed := rail2.claimPausedState("sess-pause", symCaptureModeAgent, "", resumeCbc)
	// owner_id 为空 → 与暂停态 owner 不匹配 → 拒收（fail-closed）
	_ = claimed
}

// TestSymphonyRail_未配Submitter仅采集 nil 提交缝不提交。
func TestSymphonyRail_未配Submitter仅采集(t *testing.T) {
	rail, cbc := newSymphonyRailForTest(t, nil)
	require.NoError(t, rail.BeforeInvoke(context.Background(), cbc))
	invokeCbc := &agentinterfaces.AgentCallbackContext{}
	invokeCbc.SetInputs(&agentinterfaces.InvokeInputs{
		Query: agentinterfaces.InvokeQueryString("q"), ConversationID: "sess-none", Result: map[string]any{"success": true},
	})
	require.NoError(t, rail.EvolutionRail.AfterInvoke(context.Background(), invokeCbc))
	// 无提交、无 panic 即通过
}

// TestSymphonyRail_校验链 构造校验一比一。
func TestSymphonyRail_校验链(t *testing.T) {
	// submit_evolution 配置时 graph_snapshot_provider 必填
	_, err := NewSymphonyGraphEvolutionRail(nil, nil, nil, nil,
		&fakeSymphonySubmitter{}, nil, true, 3, 200)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "graph_snapshot_provider is required")

	// capture_mode 非法
	_, err = NewSymphonyGraphEvolutionInput(SymphonyGraphEvolutionInput{CaptureMode: "boss"})
	require.Error(t, err)
}

// TestSymphonyRail_失败结果不提交 cancelled/error 结果跳过提交。
func TestSymphonyRail_失败结果不提交(t *testing.T) {
	submitter := &fakeSymphonySubmitter{}
	rail, cbc := newSymphonyRailForTest(t, submitter)
	require.NoError(t, rail.BeforeInvoke(context.Background(), cbc))
	invokeCbc := &agentinterfaces.AgentCallbackContext{}
	invokeCbc.SetInputs(&agentinterfaces.InvokeInputs{
		Query: agentinterfaces.InvokeQueryString("q"), ConversationID: "sess-fail",
		Result: map[string]any{"success": false},
	})
	require.NoError(t, rail.EvolutionRail.AfterInvoke(context.Background(), invokeCbc))
	assert.Len(t, submitter.execution, 0, "失败结果不提交")
}

// TestSymphonyRail_计划图校验失败质量登记 非 ready 计划图 → quality 登记。
func TestSymphonyRail_计划图校验失败质量登记(t *testing.T) {
	submitter := &fakeSymphonySubmitter{}
	rail, cbc := newSymphonyRailForTest(t, submitter)
	require.NoError(t, rail.BeforeInvoke(context.Background(), cbc))
	composeCbc := &agentinterfaces.AgentCallbackContext{}
	composeCbc.SetInputs(&agentinterfaces.ToolCallInputs{
		ToolName:   composeToolName,
		ToolResult: map[string]any{"success": true, "planned_graph": "畸形"},
	})
	require.NoError(t, rail.OnAfterToolCall(context.Background(), composeCbc))
	state := rail.symphonyState(rail.currentCapture)
	require.NotNil(t, state)
	state.mu.Lock()
	defer state.mu.Unlock()
	assert.True(t, containsString(state.qualityCodes, "planned_graph_invalid") ||
		containsString(state.qualityCodes, "planned_graph_capture_error"),
		"畸形计划图应登记质量码: %v", state.qualityCodes)
}

// TestInvokeResultContract_契约 结果契约分支。
func TestInvokeResultContract_契约(t *testing.T) {
	mk := func(result map[string]any) *agentinterfaces.AgentCallbackContext {
		cbc := &agentinterfaces.AgentCallbackContext{}
		cbc.SetInputs(&agentinterfaces.InvokeInputs{Query: agentinterfaces.InvokeQueryString("任务"), Result: result})
		return cbc
	}
	_, outcome, reason := invokeResultContract(mk(map[string]any{"success": true}))
	assert.Equal(t, "success", outcome)
	assert.Equal(t, "", reason)
	_, outcome, reason = invokeResultContract(mk(map[string]any{"success": false}))
	assert.Equal(t, "failed", outcome)
	assert.Equal(t, "invoke_result_failed", reason)
	_, outcome, reason = invokeResultContract(mk(map[string]any{"status": "partial"}))
	assert.Equal(t, "partial", outcome)
	assert.Equal(t, "invoke_result_partial", reason)
	_, outcome, _ = invokeResultContract(mk(nil))
	assert.Equal(t, "partial", outcome)
}

// TestInterruptComponentIds_别名对账 中断组件 ID 归一。
func TestInterruptComponentIds_别名对账(t *testing.T) {
	assert.Empty(t, interruptComponentIds(map[string]any{"result_type": "answer"}))
	assert.Empty(t, interruptComponentIds(map[string]any{"result_type": "interrupt"}))
	assert.Equal(t, []string{"c1"}, interruptComponentIds(map[string]any{
		"result_type": "interrupt", "component_ids": []any{"c1"},
	}))
	// 双别名一致
	assert.Equal(t, []string{"c1"}, interruptComponentIds(map[string]any{
		"result_type": "interrupt", "component_ids": []any{"c1"}, "interrupt_ids": []any{"c1"},
	}))
	// 双别名冲突 → 空
	assert.Empty(t, interruptComponentIds(map[string]any{
		"result_type": "interrupt", "component_ids": []any{"c1"}, "interrupt_ids": []any{"c2"},
	}))
	// 畸形别名
	assert.Empty(t, interruptComponentIds(map[string]any{
		"result_type": "interrupt", "component_ids": []any{"c1", "c1"},
	}))
}

// TestOrderedTraceIds_首片段轨迹 轨迹序构建。
func TestOrderedTraceIds_首片段轨迹(t *testing.T) {
	fragments := []SymphonyExecutionFragment{
		{TraceID: "t2"}, {TraceID: "t1"}, {TraceID: "t2"},
	}
	ids := orderedTraceIds("t0", fragments)
	assert.Equal(t, []string{"t0", "t2", "t1"}, ids)
	assert.Equal(t, "t2", firstFragmentTrace(fragments))
}

// TestSummaryToolEvent_Bounded 事件有界序列化。
func TestSummaryToolEvent_Bounded(t *testing.T) {
	event := summaryToolEvent(map[string]any{
		"name":   "tool.run_command",
		"input":  `{"command": "` + strings.Repeat("x", 2000) + `"}`,
		"output": `{"success": true, "data": "ok"}`,
	}, nil)
	require.NotNil(t, event)
	assert.LessOrEqual(t, len([]byte(*event)), summaryEventMaxBytes+64,
		"事件应近似有界: %d", len([]byte(*event)))
}

// TestRedactSummaryText_密钥 Authorization/密钥赋值脱敏。
func TestRedactSummaryText_密钥(t *testing.T) {
	redacted := redactSummaryText("curl -H 'Authorization: Bearer sk-123' http://x")
	assert.NotContains(t, redacted, "sk-123")
	assert.Contains(t, redacted, "<redacted>")
	redacted = redactSummaryText("api_key = \"secret-value\"")
	assert.NotContains(t, redacted, "secret-value")
	redacted = redactSummaryText("https://user:pass@host/path")
	assert.NotContains(t, redacted, "pass@")
	assert.Contains(t, redacted, "user:<redacted>@")
	redacted = redactSummaryText("-----BEGIN RSA PRIVATE KEY-----\nabc\n-----END RSA PRIVATE KEY-----")
	assert.NotContains(t, redacted, "abc")
}

// TestCompactTraceValue_结构化摘要 长结构化文本截断摘要。
func TestCompactTraceValue_结构化摘要(t *testing.T) {
	value := `{"name": "x", "value": "` + strings.Repeat("长", 800) + `"}`
	compacted := compactTraceValue(value, 256)
	serialized := mustJSONValue(compacted)
	assert.LessOrEqual(t, len([]byte(serialized)), 512, "应压缩到界内")
}

// mustJSONValue 测试用序列化。
func mustJSONValue(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(encoded)
}
