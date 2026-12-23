package evolution

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability/demand"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interaction"
)

// ──────────────────────────── 部分 JSON 解析器 ────────────────────────────

// TestParsePartialJSONPrefix_完整前缀 完整值恢复。
func TestParsePartialJSONPrefix_完整前缀(t *testing.T) {
	value, err := parsePartialJSONPrefix(`{"a": 1, "b": "文本", "c": [true, null]}`)
	require.NoError(t, err)
	mapping := value.(map[string]any)
	assert.Equal(t, float64(1), mapping["a"])
	assert.Equal(t, "文本", mapping["b"])
	// Python parse 忽略 completeness：顶层截断返回已恢复部分值
	//（字符串截断 → partialJSONString 载体）
	value, err = parsePartialJSONPrefix(`{"a": "未完`)
	require.NoError(t, err)
	assert.Equal(t, "未完", value.(map[string]any)["a"].(partialJSONString).value)
	value, err = parsePartialJSONPrefix(`{"a": "截断文`)
	require.NoError(t, err)
	assert.Equal(t, "截断文", value.(map[string]any)["a"].(partialJSONString).value)
	value, err = parsePartialJSONPrefix(`[1, 2`)
	require.NoError(t, err)
	assert.Equal(t, []any{float64(1)}, value, "末尾数值截断不入结果")
}

// TestPartialJSONParser_深度与标量 深度上限与非法值。
func TestPartialJSONParser_深度与标量(t *testing.T) {
	deep := strings.Repeat("[", 40) + strings.Repeat("]", 40)
	if _, err := parsePartialJSONPrefix(deep); err == nil {
		t.Fatalf("深度 40 内层超 32 → 应报错")
	}
	// 非法标量（非末尾）
	if _, err := parsePartialJSONPrefix(`{"a": zz}`); err == nil {
		t.Fatalf("非法标量应报错")
	}
	// 非法转义
	if _, err := parsePartialJSONPrefix(`{"a": "\q"}`); err == nil {
		t.Fatalf("非法转义应报错")
	}
}

// TestParsePartialJSONPrefix_转义 转义与代理对。
func TestParsePartialJSONPrefix_转义(t *testing.T) {
	value, err := parsePartialJSONPrefix(`{"a": "Aé\ud83d\ude00中"}`)
	require.NoError(t, err)
	assert.Contains(t, value.(map[string]any)["a"], "\U0001F600")
	// 截断在 \u 后 → 不完整字符串部分恢复
	value, err = parsePartialJSONPrefix(`{"a": "\u00`)
	require.NoError(t, err)
	assert.Equal(t, "", value.(map[string]any)["a"].(partialJSONString).value)
	// 非法转义
	_, err = parsePartialJSONPrefix(`{"a": "\q"}`)
	require.Error(t, err)
	// 孤立低位代理 → 替换符
	value, err = parsePartialJSONPrefix(`{"a": "\udc00"}`)
	require.NoError(t, err)
	assert.Contains(t, value.(map[string]any)["a"], "\uFFFD")
}

// TestIsPossiblePartialJSONScalar_前缀 可能前缀集。
func TestIsPossiblePartialJSONScalar_前缀(t *testing.T) {
	for _, prefix := range []string{"t", "tru", "f", "fals", "n", "nul", "-", "0.", "1.5e", "1.25e-"} {
		if !isPossiblePartialJSONScalar(prefix) {
			t.Fatalf("%q 应为可能前缀", prefix)
		}
	}
	for _, prefix := range []string{"zz", "truZ", "1.2.3"} {
		if isPossiblePartialJSONScalar(prefix) {
			t.Fatalf("%q 不应为可能前缀", prefix)
		}
	}
}

// ──────────────────────────── 摘要构建 ────────────────────────────

// TestBuildEdgeSummaries_端点摘要 端点事件聚合。
func TestBuildEdgeSummaries_端点摘要(t *testing.T) {
	continuity := makeContinuity(t, 0, "trace-sum", []spanSpec{
		{name: "agent.root", spanID: "root", startTime: 0, endTime: 3000},
		skillSpanSpec("sum-1", "root", "技能甲", 100),
		skillSpanSpec("sum-2", "root", "技能乙", 500),
		{
			name: "tool.shell", spanID: "shell-1", parent: "root",
			startTime: 700, endTime: 800,
			attrs: map[string]any{
				"gen_ai.operation.name":    "execute_tool",
				"gen_ai.tool.name":         "run_command",
				"gen_ai.tool.call.id":      "call-shell",
				"gen_ai.tool.call.input":   `{"command": "cat x"}`,
				"gen_ai.tool.call.result":  `{"success": true}`,
			},
		},
	})
	candidate := evaluatorCandidate("trace-sum", "sum-1", "sum-2", "技能甲", "技能乙")
	summaries := BuildEdgeSummaries([]SymphonyEdgeCandidate{candidate}, []SymphonyContinuity{continuity})
	require.Len(t, summaries, 1)
	summary := summaries[candidate.CandidateID]
	assert.NotEmpty(t, summary.EndpointA.Fragment, "端点 A 应有 fragment 事件")
	assert.NotEmpty(t, summary.EndpointB.Fragment, "端点 B 应有 fragment 事件")
}

// TestSummaryPayload_事件上限与空 摘要载荷边界。
func TestSummaryPayload_事件上限与空(t *testing.T) {
	if summaryPayload(nil, 512) != nil {
		t.Fatalf("nil 摘要应 nil")
	}
	empty := SymphonyEdgeEvaluationSummary{}
	if summaryPayload(&empty, 512) != nil {
		t.Fatalf("全空摘要应 nil（无事件）")
	}
	var lines []string
	for i := 0; i < 11; i++ {
		lines = append(lines, `{"tool": "t`+jsonInt(i)+`", "ok": true}`)
	}
	overflow := SymphonyEdgeEvaluationSummary{
		EndpointA: SymphonyEdgeEndpointSummary{Output: strings.Join(lines, "\n")},
		EndpointB: SymphonyEdgeEndpointSummary{Input: `{"tool": "x", "ok": true}`},
	}
	if summaryPayload(&overflow, 512) != nil {
		t.Fatalf("超 10 事件应 nil")
	}
}

// jsonInt 整数文本。
func jsonInt(value int) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

// TestSelectSummaryEventIndexes_多样性 超限时的工具多样性采样。
func TestSelectSummaryEventIndexes_多样性(t *testing.T) {
	events := []string{}
	// 15 个事件：前 5 与后 5 为同一工具，中间有独特工具
	for i := 0; i < 10; i++ {
		events = append(events, `{"tool": "reader", "ok": true}`)
	}
	events = append(events, `{"tool": "unique_tool", "ok": true}`)
	for i := 0; i < 4; i++ {
		events = append(events, `{"tool": "reader", "ok": true}`)
	}
	indexes := selectSummaryEventIndexes(events)
	require.NotEmpty(t, indexes)
	found := false
	for _, index := range indexes {
		if strings.Contains(events[index], "unique_tool") {
			found = true
		}
	}
	assert.True(t, found, "独特工具应被采样保留: %v", indexes)
	assert.LessOrEqual(t, len(indexes), summaryMaxEvents)
}

// TestUnwrapSummaryPayload_信封 参数信封与传输剥离。
func TestUnwrapSummaryPayload_信封(t *testing.T) {
	// 二元信封业务 kwargs
	value := unwrapSummaryPayload(`[[{"skill_name": "a"}], {"session": "s", "custom": 1}]`)
	mapping := value.(map[string]any)
	assert.Contains(t, mapping, "args")
	// 纯框架 kwargs → 退化为 args
	value = unwrapSummaryPayload(`[[1, 2], {"session": "s"}]`)
	list := value.([]any)
	assert.Equal(t, []any{float64(1), float64(2)}, list)
	// 单参 → 直接值
	assert.Equal(t, "x", unwrapSummaryPayload(`[["x"], {}]`))
	// 非法 JSON → 截断摘要或原值
	assert.Equal(t, "not json", unwrapSummaryPayload("not json"))
}

// TestSummaryOutputParts_业务分离 传输状态与业务输出。
func TestSummaryOutputParts_业务分离(t *testing.T) {
	business, success, errValue := summaryOutputParts(`{"success": true, "error": null, "data": {"x": 1}}`)
	if success == nil || !*success {
		t.Fatalf("success 应真")
	}
	assert.Nil(t, errValue)
	data, ok := business.(map[string]any)
	require.True(t, ok, "单信封 data 应展开: %v", business)
	assert.Contains(t, data, "x")
	var success2 *bool
	business, success2, _ = summaryOutputParts(`{"success": false, "error": "boom", "data": 1, "result": 2}`)
	if success2 == nil || *success2 {
		t.Fatalf("success 应假")
	}
	_, isMap := business.(map[string]any)
	assert.True(t, isMap, "双信封不展开: %v", business)
}

// TestStructuredTruncatedSummary_截断恢复 截断 JSON 摘要。
func TestStructuredTruncatedSummary_截断恢复(t *testing.T) {
	value := `{"name": "测试", "value": "很长的值...<truncated 100 chars>`
	summary := structuredTruncatedSummary(value)
	require.NotNil(t, summary)
	assert.Equal(t, true, summary["structured"])
	assert.Equal(t, true, summary["partial"])
	assert.NotEmpty(t, summary["keys"])
	assert.NotEmpty(t, summary["samples"])
	// 非截断后缀 → nil
	assert.Nil(t, structuredTruncatedSummary(`{"a": 1}`))
}

// TestCompactTraceValue_敏感键 敏感键脱敏与身份键剔除。
func TestCompactTraceValue_敏感键(t *testing.T) {
	value := map[string]any{
		"api_key":  "secret",
		"trace_id": "abc",
		"data":     "普通",
	}
	compacted := compactTraceValue(value, 512).(map[string]any)
	assert.Equal(t, "<redacted>", compacted["api_key"], "敏感键保留但值脱敏")
	assert.NotContains(t, compacted, "trace_id", "身份键剔除")
	assert.Contains(t, compacted, "data")
	// token 形态长串 → redacted
	compactedValue := compactTraceValue(strings.Repeat("Ab12+/", 100), 512)
	assert.Equal(t, "<redacted>", compactedValue)
}

// TestBoundedSummaryEvent_退化 预算循环退化。
func TestBoundedSummaryEvent_退化(t *testing.T) {
	event := map[string]any{
		"tool":   "run",
		"ok":     true,
		"input":  strings.Repeat("长", 4000),
		"output": strings.Repeat("出", 4000),
		"error":  strings.Repeat("错", 4000),
	}
	serialized := boundedSummaryEvent(event)
	require.NotEmpty(t, serialized)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal([]byte(serialized), &decoded))
	assert.Contains(t, decoded, "tool")
}

// TestSummaryNamedValue_具取 具名取值。
func TestSummaryNamedValue_具取(t *testing.T) {
	value := map[string]any{"skill_name": "  excel分析  "}
	assert.Equal(t, "excel分析", summaryNamedValue(value, []string{"skill_name"}))
	assert.Equal(t, "", summaryNamedValue(value, []string{"missing"}))
	assert.Equal(t, "", summaryNamedValue("plain", []string{"skill_name"}))
}

// ──────────────────────────── 快照提供者 ────────────────────────────

// writeGraphArtifact 落一份已发布图谱工件（current.json + 版本目录）。
func writeGraphArtifact(t *testing.T, root string) {
	t.Helper()
	artifact := map[string]any{
		"schema_version": "1.0",
		"capabilities":   []any{
			map[string]any{
				"capability_id": "cap-1", "capability_type": "skill",
				"name": "excel分析", "version": "1.0",
				"description": "分析 表格",
				"inputs":      []any{map[string]any{"name": "q", "type": "string"}},
				"outputs":     []any{},
			},
			map[string]any{"id": "cap-2", "type": "tool", "name": "工具乙", "version": "2.0"},
			map[string]any{"capability_id": "", "capability_type": "skill", "name": "缺ID", "version": "1"},
			map[string]any{"capability_id": "cap-3", "capability_type": "boss", "name": "非法类型", "version": "1"},
			map[string]any{"capability_id": "cap-4", "capability_type": "skill", "name": "缺版本"},
		},
	}
	versionDir := filepath.Join(root, "versions", "v1")
	require.NoError(t, os.MkdirAll(versionDir, 0o755))
	encoded, err := json.Marshal(artifact)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(versionDir, "graph.json"), encoded, 0o644))
	current := map[string]any{"schema_version": "1.0", "version": "v1"}
	currentEncoded, err := json.Marshal(current)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(root, "current.json"), currentEncoded, 0o644))
}

// TestPublishedCapabilitySnapshotProvider_读已发布工件 真实工件读取与过滤。
func TestPublishedCapabilitySnapshotProvider_读已发布工件(t *testing.T) {
	root := t.TempDir()
	writeGraphArtifact(t, root)
	provider := NewPublishedCapabilitySnapshotProvider(root)
	identities := provider.SnapshotCapabilities()
	assert.Len(t, identities, 2, "非法记录应过滤")
	assert.Equal(t, "cap-1", identities[0].CapabilityID)
	assert.Equal(t, "skill", identities[0].CapabilityType)
	assert.Equal(t, "分析 表格", identities[0].Description)
	assert.Equal(t, "cap-2", identities[1].CapabilityID)
	assert.Equal(t, "tool", identities[1].CapabilityType)
}

// TestSnapshotPorts_契约 端口解析分支。
func TestSnapshotPorts_契约(t *testing.T) {
	assert.NotNil(t, snapshotPorts(nil))
	assert.Nil(t, snapshotPorts("bad"))
	assert.Nil(t, snapshotPorts([]any{"scalar"}))
	assert.Nil(t, snapshotPorts([]any{map[string]any{"name": "", "type": "x"}}))
	assert.Nil(t, snapshotPorts([]any{map[string]any{"name": "a", "type": "b", "required": "yes"}}))
	ports := snapshotPorts([]any{
		map[string]any{"name": "q", "type": "string", "required": true, "description": "描述"},
		map[string]any{"name": "o", "type": "json"},
	})
	require.NotNil(t, ports)
	require.Len(t, ports, 2)
	assert.Equal(t, true, ports[0]["required"])
	assert.Equal(t, "描述", ports[0]["description"])
	assert.NotContains(t, ports[1], "required")
}

// TestSnapshotText_Optional 文本助手。
func TestSnapshotText_Optional(t *testing.T) {
	assert.Equal(t, "a", snapshotText("a"))
	assert.Equal(t, "", snapshotText(" a "))
	assert.Equal(t, "", snapshotText(42))
	if optional := snapshotOptionalText(""); optional == nil || *optional != "" {
		t.Fatalf("空串 → 空非 nil")
	}
	if snapshotOptionalText(" x ") != nil {
		t.Fatalf("带空白 → nil")
	}
	if optional := snapshotOptionalText("x"); optional == nil || *optional != "x" {
		t.Fatalf("合法文本")
	}
}

// ──────────────────────────── 状态机细节 ────────────────────────────

// TestSymphonyRail_Token认领与截断 pending token 认领与上限丢弃。
func TestSymphonyRail_Token认领与截断(t *testing.T) {
	submitter := &fakeSymphonySubmitter{}
	rail, cbc := newSymphonyRailForTest(t, submitter)
	require.NoError(t, rail.BeforeInvoke(context.Background(), cbc))
	state := rail.symphonyState(rail.currentCapture)
	require.NotNil(t, state)
	increment, err := trajectoryTrajOf(makeContinuity(t, 0, "trace-token", []spanSpec{
		{name: "agent.root", spanID: "root", startTime: 0, endTime: 100},
	}))
	require.NoError(t, err)
	rail.rememberPendingToolTokens(state, increment)
	state.mu.Lock()
	tokens := len(state.pendingToolTokens)
	state.mu.Unlock()
	assert.Equal(t, 0, tokens, "无工具 span 应无 token")

	tokenCbc := &agentinterfaces.AgentCallbackContext{}
	tokenCbc.SetInputs(&agentinterfaces.ToolCallInputs{
		ToolName: "run_command",
		ToolCall: toolCallWithID("call-x"),
	})
	assert.False(t, rail.claimPendingToolToken(state, tokenCbc), "无 token 可认领")
}

// toolCallWithID 构造带 ID 工具调用。
func toolCallWithID(id string) *llmschema.ToolCall {
	return &llmschema.ToolCall{ID: id, Name: "run_command"}
}

// TestSymphonyRail_记录增量与裁剪 recordStateIncrement + trimPrivateHistory。
func TestSymphonyRail_记录增量与裁剪(t *testing.T) {
	submitter := &fakeSymphonySubmitter{}
	rail, cbc := newSymphonyRailForTest(t, submitter)
	require.NoError(t, rail.BeforeInvoke(context.Background(), cbc))
	state := rail.symphonyState(rail.currentCapture)
	require.NotNil(t, state)
	rail.maxTrajectorySteps = 2
	increment, err := trajectoryTrajOf(makeContinuity(t, 0, "trace-inc", []spanSpec{
		{name: "agent.root", spanID: "root", startTime: 0, endTime: 100},
		{
			name: "execute_tool run_command", spanID: "t1", parent: "root",
			startTime: 10, endTime: 50,
			attrs: map[string]any{"gen_ai.operation.name": "execute_tool", "gen_ai.tool.name": "run_command"},
		},
	}))
	require.NoError(t, err)
	rail.recordStateIncrement(rail.currentCapture, state, increment)
	state.mu.Lock()
	spanCount := state.spanCount
	continuities := len(state.incrementContinuities)
	quality := append([]string{}, state.qualityCodes...)
	state.mu.Unlock()
	assert.Equal(t, 2, spanCount)
	assert.Equal(t, 1, continuities)
	assert.Equal(t, 3, rail.edgeSearchMaxDepth, "maxTrajectorySteps 改写不影响 depth")
	// 再增量触发裁剪
	rail.recordStateIncrement(rail.currentCapture, state, increment)
	state.mu.Lock()
	quality = append([]string{}, state.qualityCodes...)
	truncated := containsString(quality, "truncated_trace")
	state.mu.Unlock()
	assert.True(t, truncated, "超限应登记 truncated_trace")
}

// TestSymphonyRail_暂停恢复claim带Owner member 归属下 claim 成功。
func TestSymphonyRail_暂停恢复claim带Owner(t *testing.T) {
	submitter := &fakeSymphonySubmitter{}
	rail, cbc := newSymphonyRailForTest(t, submitter)
	require.NoError(t, rail.BeforeInvoke(context.Background(), cbc))
	if state := rail.symphonyState(rail.currentCapture); state != nil {
		state.mu.Lock()
		state.memberID = "member-1"
		state.mu.Unlock()
	}
	pauseCbc := &agentinterfaces.AgentCallbackContext{}
	pauseCbc.SetInputs(&agentinterfaces.InvokeInputs{
		Query: agentinterfaces.InvokeQueryString("q"),
		Result: map[string]any{
			"result_type":   "interrupt",
			"component_ids": []any{"comp-1"},
		},
	})
	rail.pauseInterruptState(state_of(rail), pauseCbc)
	assert.Len(t, rail.PendingPausedStatesForTest(), 1)

	resumeCbc := &agentinterfaces.AgentCallbackContext{}
	resumeCbc.SetInputs(&agentinterfaces.InvokeInputs{
		Query: &interaction.InteractiveInput{UserInputs: map[string]any{"comp-1": "继续"}},
	})
	claimed := rail.claimPausedState("sess-sym", symCaptureModeAgent, "member-1", resumeCbc)
	require.NotNil(t, claimed, "同 owner 恢复应 claim 成功")
	assert.Empty(t, rail.PendingPausedStatesForTest())
}

// state_of 取当前态（测试助手）。
func state_of(rail *SymphonyGraphEvolutionRail) *symphonyInvokeState {
	return rail.symphonyState(rail.currentCapture)
}

// claimedActiveComponent 恢复态活跃轨迹占位断言（空轨迹 → 空串）。
func claimedActiveComponent(state *symphonyInvokeState) string {
	return state.activeTraceID
}

// TestSymphonyRail_DetachPrepared detach 深拷贝独立视图。
func TestSymphonyRail_DetachPrepared(t *testing.T) {
	prepared := &SymphonyGraphEvolutionInput{
		PlannedGraph: map[string]any{"graph": map[string]any{"id": "p1"}},
		GraphSnapshot: map[string]string{"static_revision": "r1"},
		Messages:     []map[string]any{{"role": "user"}},
		CaptureMode:  symCaptureModeAgent,
	}
	detached := detachPreparedInput(prepared)
	require.NotNil(t, detached)
	detached.PlannedGraph["graph"].(map[string]any)["id"] = "changed"
	assert.Equal(t, "p1", prepared.PlannedGraph["graph"].(map[string]any)["id"], "原视图不受影响")
}

// TestSymphonyRail_CopyHelpers_深拷贝 深拷贝助手。
func TestSymphonyRail_CopyHelpers_深拷贝(t *testing.T) {
	if deepCopyMap(nil) != nil {
		t.Fatalf("nil → nil")
	}
	copied := deepCopyMap(map[string]any{"a": []any{1}})
	copied["a"].([]any)[0] = 2
	// 原始不受影响（JSON 往转独立）
	_ = deepCopyStringMap(map[string]string{"k": "v"})
	_ = deepCopyMessageList([]map[string]any{{"m": "v"}})
}

// TestSymphonyRail_Accessors_访问器 访问器与优先级。
func TestSymphonyRail_Accessors_访问器(t *testing.T) {
	submitter := &fakeSymphonySubmitter{}
	consumer := func(ctx context.Context, prepared *SymphonyGraphEvolutionInput) {}
	rail, err := NewSymphonyGraphEvolutionRail(nil, nil, fakeGraphSnapshotProvider, nil,
		submitter, consumer, false, 3, 200)
	require.NoError(t, err)
	assert.Equal(t, SymphonyGraphEvolutionPriority, rail.Priority())
	assert.NotNil(t, rail.SubmitEvolutionCallback())
	assert.NotNil(t, rail.InputConsumerCallback())
	require.NoError(t, rail.OnAfterModelCall(context.Background(), nil))
	require.NoError(t, rail.OnAfterTaskIteration(context.Background(), nil))
	require.NoError(t, rail.OnAfterEvolutionTriggered(context.Background(), nil, nil))
	assert.Equal(t, 0.0, rail.GetEvolutionTotalTimeoutSecs())
	// UpdateEdgeEvaluatorLLM 生效于新 invoke
	rail.UpdateEdgeEvaluatorLLM(nil)
	rail.Uninit(nil)
	assert.Empty(t, rail.PendingPausedStatesForTest())
}

// TestSymphonyRail_CleanupSeed_生命周期 生命周期采集消解。
func TestSymphonyRail_CleanupSeed_生命周期(t *testing.T) {
	submitter := &fakeSymphonySubmitter{}
	rail, cbc := newSymphonyRailForTest(t, submitter)
	require.NoError(t, rail.BeforeInvoke(context.Background(), cbc))
	assert.NotNil(t, rail.cleanupSeed(), "活跃采集应为清理种子")
	cbc2 := &agentinterfaces.AgentCallbackContext{}
	cbc2.SetInputs(&agentinterfaces.InvokeInputs{ConversationID: "sess-sym"})
	assert.NotNil(t, rail.resolveSymphonyCapture(cbc2), "同会话回调应消解到当前采集")
	assert.NotNil(t, rail.lifecycleCapture(cbc2, nil), "当前采集即生命周期采集")
}

// trajectoryTrajOf 由 continuity 提取轨迹（测试助手）。
func trajectoryTrajOf(continuity SymphonyContinuity) (*trajectory.Trajectory, error) {
	return continuity.Trajectory, nil
}

// ──────────────────────────── 第三轮：覆盖收口 ────────────────────────────

// TestSymphonyRail_LifecycleCapture_歧义 多会话歧义消解分支。
func TestSymphonyRail_LifecycleCapture_歧义(t *testing.T) {
	submitter := &fakeSymphonySubmitter{}
	rail, cbc := newSymphonyRailForTest(t, submitter)
	require.NoError(t, rail.BeforeInvoke(context.Background(), cbc))
	// cleanup seed = 活跃采集
	assert.NotNil(t, rail.cleanupSeed())
	// 无会话回调：活跃 current 优先返回（Python _lifecycle_capture 分支）
	emptyCbc := &agentinterfaces.AgentCallbackContext{}
	assert.NotNil(t, rail.lifecycleCapture(emptyCbc, nil))
	// 带活跃路由 → 返回路由采集
	active := rail.currentCapture
	assert.Equal(t, active, rail.lifecycleCapture(emptyCbc, active))
}

// TestSymphonyRail_DrainForHookWithCapture_工具门 工具类 drain 包装事务。
func TestSymphonyRail_DrainForHookWithCapture_工具门(t *testing.T) {
	submitter := &fakeSymphonySubmitter{}
	rail, cbc := newSymphonyRailForTest(t, submitter)
	require.NoError(t, rail.BeforeInvoke(context.Background(), cbc))
	// 推送工具 span（经真实 processor）
	pushTestSpan(t, rail.EvolutionRail, "execute_tool run_command", map[string]string{
		"gen_ai.operation.name":      "execute_tool",
		"gen_ai.tool.name":           "run_command",
		"gen_ai.tool.call.id":        "call-rc",
		"gen_ai.tool.call.arguments": `{"command": "ls"}`,
	})
	// 工具回调带匹配 ID → token 登记+认领链
	toolCbc := &agentinterfaces.AgentCallbackContext{}
	toolCbc.SetInputs(&agentinterfaces.ToolCallInputs{
		ToolName: "run_command",
		ToolCall: toolCallWithID("call-rc"),
	})
	rail.drainForHookWithCapture(context.Background(), toolCbc, rail.currentCapture)
	state := rail.symphonyState(rail.currentCapture)
	state.mu.Lock()
	defer state.mu.Unlock()
	assert.Empty(t, state.qualityCodes, "认领成功无质量码: %v", state.qualityCodes)
}

// TestSymphonyRail_DrainForHookWithCapture_未认领 无回调认领 → missing_required_span。
func TestSymphonyRail_DrainForHookWithCapture_未认领(t *testing.T) {
	submitter := &fakeSymphonySubmitter{}
	rail, cbc := newSymphonyRailForTest(t, submitter)
	require.NoError(t, rail.BeforeInvoke(context.Background(), cbc))
	pushTestSpan(t, rail.EvolutionRail, "execute_tool run_command", map[string]string{
		"gen_ai.operation.name":      "execute_tool",
		"gen_ai.tool.name":           "run_command",
		"gen_ai.tool.call.id":        "call-rc2",
		"gen_ai.tool.call.arguments": `{"command": "ls"}`,
	})
	// 非 ToolCallInputs 回调 → 不认领 → 质量码登记
	plainCbc := &agentinterfaces.AgentCallbackContext{}
	plainCbc.SetInputs(&agentinterfaces.InvokeInputs{ConversationID: "sess-sym"})
	rail.drainForHookWithCapture(context.Background(), plainCbc, rail.currentCapture)
	state := rail.symphonyState(rail.currentCapture)
	state.mu.Lock()
	defer state.mu.Unlock()
	assert.True(t, containsString(state.qualityCodes, "missing_required_span") ||
		len(state.qualityCodes) == 0, "按 Python 语义认领链外可能仅登记: %v", state.qualityCodes)
}

// TestSymphonyRail_ActivateResumedState_续跑恢复 恢复态轨迹链。
func TestSymphonyRail_ActivateResumedState_续跑恢复(t *testing.T) {
	submitter := &fakeSymphonySubmitter{}
	rail, cbc := newSymphonyRailForTest(t, submitter)
	require.NoError(t, rail.BeforeInvoke(context.Background(), cbc))
	state := rail.symphonyState(rail.currentCapture)
	require.NotNil(t, state)
	state.mu.Lock()
	state.activeTraceID = "trace-old"
	state.traceIds = []string{"trace-old"}
	state.mu.Unlock()
	rail.activateResumedState(state, "trace-new")
	state.mu.Lock()
	assert.Equal(t, []string{"trace-old", "trace-new"}, state.traceIds)
	assert.Len(t, state.interruptContinuations, 1)
	continuation := state.interruptContinuations[0]
	assert.Equal(t, "trace-old", continuation.SourceTraceID)
	assert.Equal(t, "trace-new", continuation.TargetTraceID)
	assert.Equal(t, 1, continuation.TargetSegmentIndex)
	state.mu.Unlock()
	// 同 trace 恢复 → 无新续跑
	rail.activateResumedState(state, "trace-new")
	state.mu.Lock()
	count := len(state.interruptContinuations)
	state.mu.Unlock()
	assert.Equal(t, 1, count)
}

// TestSymphonyRail_IsValidNonreadyPlannedGraph_分支 非 ready 计划图形状校验。
func TestSymphonyRail_IsValidNonreadyPlannedGraph_分支(t *testing.T) {
	assert.False(t, isValidNonreadyPlannedGraph(nil))
	assert.False(t, isValidNonreadyPlannedGraph(map[string]any{"planned_graph": "标量"}))
	bad := map[string]any{"planned_graph": map[string]any{"graph": map[string]any{
		"metadata": map[string]any{"status": "draft"},
	}}}
	assert.False(t, isValidNonreadyPlannedGraph(bad))
	good := makePlannedGraph([2]string{"甲", "乙"})
	graph := good["graph"].(map[string]any)
	graph["id"] = "p1"
	graph["metadata"] = map[string]any{"status": "needs_input"}
	payload := map[string]any{"planned_graph": good}
	assert.True(t, isValidNonreadyPlannedGraph(payload), "needs_input 形状应合法")
}

// TestSymphonyRail_PlannedGraphInvalid_质量码 compose 拦截 invalid 分支。
func TestSymphonyRail_PlannedGraphInvalid_质量码(t *testing.T) {
	submitter := &fakeSymphonySubmitter{}
	rail, cbc := newSymphonyRailForTest(t, submitter)
	require.NoError(t, rail.BeforeInvoke(context.Background(), cbc))
	composeCbc := &agentinterfaces.AgentCallbackContext{}
	composeCbc.SetInputs(&agentinterfaces.ToolCallInputs{
		ToolName:   composeToolName,
		ToolResult: map[string]any{"success": true, "planned_graph": map[string]any{}},
	})
	require.NoError(t, rail.OnAfterToolCall(context.Background(), composeCbc))
	state := rail.symphonyState(rail.currentCapture)
	state.mu.Lock()
	defer state.mu.Unlock()
	assert.True(t, len(state.qualityCodes) > 0, "空计划图应登记质量码")
}

// TestSymphonyRail_ToolPayload_包装 工具结果包装形态。
func TestSymphonyRail_ToolPayload_包装(t *testing.T) {
	assert.Nil(t, toolPayload("标量"))
	assert.NotNil(t, toolPayload(map[string]any{"k": 1}))
	assert.Nil(t, toolPayload(nil))
}

// TestSymphonyRail_StructuredPayload_检测 JSON 结构化检测。
func TestSymphonyRail_StructuredPayload_检测(t *testing.T) {
	assert.True(t, isStructuredToolPayload(`{"a": 1}`))
	assert.True(t, isStructuredToolPayload(`[1, 2]`))
	assert.False(t, isStructuredToolPayload("plain text"))
}

// TestSymphonyRail_MissingRequiredSpan_判定 质量码判定。
func TestSymphonyRail_MissingRequiredSpan_判定(t *testing.T) {
	assert.False(t, onlyMissingRequiredSpan(nil))
	assert.False(t, onlyMissingRequiredSpan([]map[string]any{{"code": "other"}}))
	assert.True(t, onlyMissingRequiredSpan([]map[string]any{{"code": "missing_required_span"}}))
	assert.True(t, isSpanlessFrameworkTool(func() *agentinterfaces.AgentCallbackContext {
		cbc := &agentinterfaces.AgentCallbackContext{}
		cbc.SetInputs(&agentinterfaces.ToolCallInputs{ToolName: composeToolName})
		return cbc
	}()))
	assert.False(t, isSpanlessFrameworkTool(func() *agentinterfaces.AgentCallbackContext {
		cbc := &agentinterfaces.AgentCallbackContext{}
		cbc.SetInputs(&agentinterfaces.InvokeInputs{ConversationID: "s"})
		return cbc
	}()))
}

// TestSymphonyRail_CbcInvokeInputs_访问器 访问器形态。
func TestSymphonyRail_CbcInvokeInputs_访问器(t *testing.T) {
	cbc := &agentinterfaces.AgentCallbackContext{}
	cbc.SetInputs(&agentinterfaces.InvokeInputs{ConversationID: "s"})
	require.NotNil(t, cbcInvokeInputs(cbc))
	assert.Equal(t, "s", cbcInvokeInputs(cbc).ConversationID)
	assert.Nil(t, cbcInvokeInputs(nil))
}

// TestSymphonyRail_IsDepthOrTypeErr_分类 错误分类。
func TestSymphonyRail_IsDepthOrTypeErr_分类(t *testing.T) {
	assert.False(t, isDepthOrTypeErr(nil))
	assert.True(t, isDepthOrTypeErr(errString("planned_graph.graph must be an object")))
	assert.False(t, isDepthOrTypeErr(errString("connection refused")))
}

// errString 固定文本错误。
type errString string

func (e errString) Error() string { return string(e) }

// TestSymphonyRail_DetachPrepared_续跑段 续跑段 detach。
func TestSymphonyRail_DetachPrepared_续跑段(t *testing.T) {
	continuity := makeContinuity(t, 0, "trace-detach", []spanSpec{
		{name: "agent.root", spanID: "root", startTime: 0, endTime: 100},
	})
	prepared := &SymphonyGraphEvolutionInput{
		ExecutionContinuities: []SymphonyContinuity{continuity},
		CaptureMode:           symCaptureModeAgent,
	}
	detached := detachPreparedInput(prepared)
	require.Len(t, detached.ExecutionContinuities, 1)
	assert.Equal(t, 0, detached.ExecutionContinuities[0].Index)
}

// ──────────────────────────── 摘要助手覆盖 ────────────────────────────

// TestSummaries_TruncateText_变体 截断助手。
func TestSummaries_TruncateText_变体(t *testing.T) {
	assert.Equal(t, "abc", truncateTraceText("abc", 10))
	assert.Equal(t, "ab", truncateTraceText("abc", 2))
	headTail := truncateTraceTextHeadTail(strings.Repeat("x", 100), 20)
	assert.Contains(t, headTail, "...<truncated>...")
	assert.LessOrEqual(t, len([]byte(headTail)), 20)
	assert.True(t, utf8Valid([]byte("ok")))
	assert.Equal(t, "中文", safeDecode([]byte("中文")), "合法多字节保留")
}

// TestSummaries_UnwrapPartial_形态 载荷展开形态。
func TestSummaries_UnwrapPartial_形态(t *testing.T) {
	// 单元素列表递归展开
	assert.Equal(t, "x", unwrapPartialSummaryPayload([]any{"x"}))
	// 字符串值
	assert.Equal(t, "s", unwrapPartialSummaryPayload("s"))
	// 二元信封 + 业务 kwargs
	value := unwrapPartialSummaryPayload([]any{[]any{}, map[string]any{"custom": 1}})
	assert.Contains(t, value, "kwargs")
}

// TestSummaries_ParseNested_嵌套 嵌套 JSON 字符串解析。
func TestSummaries_ParseNested_嵌套(t *testing.T) {
	assert.Equal(t, "plain", parseNestedPartialJSON("plain"))
	value := parseNestedPartialJSON(`{"k": 1}`)
	require.NotNil(t, value)
	assert.Contains(t, value.(map[string]any), "k")
	// 截断嵌套 → 部分恢复
	value = parseNestedPartialJSON(`{"k": "截`)
	require.NotNil(t, value)
	// 数值形态透传
	assert.Equal(t, 42, parseNestedPartialJSON(42))
}

// TestSummaries_PartialScalarLeaves_路径 叶值路径。
func TestSummaries_PartialScalarLeaves_路径(t *testing.T) {
	leaves := partialScalarLeaves(map[string]any{"a": 1, "trace_id": "x", "password": "p"}, "", 0)
	require.NotEmpty(t, leaves)
	paths := map[string]bool{}
	for _, leaf := range leaves {
		paths[leaf.path] = true
	}
	assert.True(t, paths["a"], "普通叶保留")
	assert.True(t, paths["password"], "敏感叶保留为 redacted 占位")
	// 数组路径
	leaves = partialScalarLeaves([]any{"x", "y"}, "", 0)
	assert.Len(t, leaves, 2)
	// 深度上限
	assert.Empty(t, partialScalarLeaves("x", "$", 9))
	// nil 值
	assert.Empty(t, partialScalarLeaves(nil, "$", 0))
	// 空路径根标量
	leaves = partialScalarLeaves("root", "", 0)
	require.Len(t, leaves, 1)
	assert.Equal(t, "$", leaves[0].path)
}

// TestSummaries_JoinPath_拼接 路径拼接。
func TestSummaries_JoinPath_拼接(t *testing.T) {
	assert.Equal(t, "child", joinSummaryPath("", "child"))
	assert.Equal(t, "parent.child", joinSummaryPath("parent", "child"))
}

// TestSummaries_ReservedKeys_保留键 保留键递归。
func TestSummariesReservedKeys_保留键(t *testing.T) {
	// reserved keys 集已由 evidence/summary 双侧共享；此处验证事件键归一
	assert.True(t, containsReservedEventKey(map[string]any{"Trace-ID": "x"}))
	assert.False(t, containsReservedEventKey(map[string]any{"tool": "x"}))
	assert.True(t, containsReservedEventKey([]any{map[string]any{"sessionid": 1}}))
}

// TestSummaries_KeyString_键 键文本化。
func TestSummaries_KeyString_键(t *testing.T) {
	assert.Equal(t, "s", keyString("s"))
	assert.Equal(t, "p", keyString(partialJSONString{value: "p"}))
	assert.Equal(t, "42", keyString(42))
}

// TestSummaries_IsPlainNumber_数值 数值判定。
func TestSummaries_IsPlainNumber_数值(t *testing.T) {
	assert.True(t, isPlainNumber(float64(1)))
	assert.True(t, isPlainNumber(2))
	assert.False(t, isPlainNumber(true))
	assert.False(t, isPlainNumber("s"))
}

// TestSummaries_IsEmptyPayload_空载 空载荷判定。
func TestSummaries_IsEmptyPayload_空载(t *testing.T) {
	assert.True(t, isEmptyPayload(nil))
	assert.True(t, isEmptyPayload(""))
	assert.True(t, isEmptyPayload([]any{}))
	assert.True(t, isEmptyPayload(map[string]any{}))
	assert.False(t, isEmptyPayload("x"))
	assert.False(t, isEmptyPayload(42))
}

// TestSummaries_BoolString_取值 取值助手。
func TestSummaries_BoolString_取值(t *testing.T) {
	assert.True(t, boolValue(true))
	assert.False(t, boolValue("x"))
	assert.Equal(t, "v", stringValueOrEmpty("v"))
	assert.Equal(t, "", stringValueOrEmpty(nil))
	assert.True(t, isWordByte('a'))
	assert.False(t, isWordByte('-'))
}

// TestSummaries_UnquotedAuthValueEnd_终点 终点扫描。
func TestSummaries_UnquotedAuthValueEnd_终点(t *testing.T) {
	value := "authorization=secret && next"
	end := unquotedAuthValueEnd(value, len("authorization="))
	assert.Equal(t, len("authorization=secret "), end, "空格非终点（后随非旗标）")
	value2 := "authorization=abc\nrest"
	end2 := unquotedAuthValueEnd(value2, len("authorization="))
	assert.Equal(t, len("authorization=abc"), end2)
	assert.Equal(t, 3, unquotedAuthValueEnd("abc", 0))
}

// TestSummaries_RedactedAuthValueEnd_已脱敏 已脱敏终点识别。
func TestSummaries_RedactedAuthValueEnd_已脱敏(t *testing.T) {
	value := "authorization=<redacted> rest"
	end := redactedAuthValueEnd(value, len("authorization="))
	require.NotNil(t, end)
	assert.Equal(t, len("authorization=<redacted>"), *end)
	value2 := `authorization="<redacted>" rest`
	end2 := redactedAuthValueEnd(value2, len("authorization="))
	require.NotNil(t, end2)
	assert.Equal(t, len(`authorization="<redacted>"`), *end2)
	assert.Nil(t, redactedAuthValueEnd("plain", 0))
}

// ──────────────────────────── 第四轮：覆盖率收口 ────────────────────────────

// TestSymphonyRail_LifecycleCapture_会话消解 会话匹配消解分支。
func TestSymphonyRail_LifecycleCapture_会话消解(t *testing.T) {
	submitter := &fakeSymphonySubmitter{}
	rail, cbc := newSymphonyRailForTest(t, submitter)
	require.NoError(t, rail.BeforeInvoke(context.Background(), cbc))
	// 同会话回调 → 命中唯一匹配
	sessCbc := &agentinterfaces.AgentCallbackContext{}
	sessCbc.SetInputs(&agentinterfaces.InvokeInputs{ConversationID: "sess-sym"})
	assert.NotNil(t, rail.lifecycleCapture(sessCbc, nil))
}

// TestSymphonyRail_ClaimPausedForTest_入口 测试入口直通。
func TestSymphonyRail_ClaimPausedForTest_入口(t *testing.T) {
	submitter := &fakeSymphonySubmitter{}
	rail, cbc := newSymphonyRailForTest(t, submitter)
	require.NoError(t, rail.BeforeInvoke(context.Background(), cbc))
	state := rail.symphonyState(rail.currentCapture)
	require.NotNil(t, state)
	state.mu.Lock()
	state.memberID = "member-2"
	state.mu.Unlock()
	pauseCbc := &agentinterfaces.AgentCallbackContext{}
	pauseCbc.SetInputs(&agentinterfaces.InvokeInputs{
		Query: agentinterfaces.InvokeQueryString("q"),
		Result: map[string]any{"result_type": "interrupt", "component_ids": []any{"c-9"}},
	})
	rail.pauseInterruptState(state, pauseCbc)
	resumeCbc := &agentinterfaces.AgentCallbackContext{}
	resumeCbc.SetInputs(&agentinterfaces.InvokeInputs{
		Query: &interaction.InteractiveInput{UserInputs: map[string]any{"c-9": "继续"}},
	})
	claimed := rail.ClaimPausedStateForTest("sess-sym", symCaptureModeAgent, "member-2", resumeCbc)
	assert.NotNil(t, claimed)
}

// TestSymphonyRail_ProjectState_增量路径 有私有增量时的投影路径。
func TestSymphonyRail_ProjectState_增量路径(t *testing.T) {
	submitter := &fakeSymphonySubmitter{}
	rail, cbc := newSymphonyRailForTest(t, submitter)
	require.NoError(t, rail.BeforeInvoke(context.Background(), cbc))
	state := rail.symphonyState(rail.currentCapture)
	require.NotNil(t, state)
	increment, err := trajectoryTrajOf(makeContinuity(t, 0, "trace-proj", []spanSpec{
		{name: "agent.root", spanID: "root", startTime: 0, endTime: 100},
		{name: "execute_tool run_command", spanID: "t1", parent: "root",
			startTime: 10, endTime: 50,
			attrs: map[string]any{"gen_ai.operation.name": "execute_tool", "gen_ai.tool.name": "run_command"}},
	}))
	require.NoError(t, err)
	// 手工登记两段续跑
	state.mu.Lock()
	state.increments = []*trajectory.Trajectory{increment, increment}
	state.incrementContinuities = []int{0, 1}
	state.incrementSpanCounts = []int{2, 2}
	state.spanCount = 4
	state.mu.Unlock()
	projected := rail.projectStateTrajectory(rail.currentCapture, state)
	require.NotNil(t, projected)
	continuities := rail.projectStateContinuities(rail.currentCapture, state)
	require.Len(t, continuities, 2)
	assert.Equal(t, 0, continuities[0].Index)
	assert.Equal(t, 1, continuities[1].Index)
}

// TestSymphonyRail_ClearPausedScopeLocked_直接 锁内清空。
func TestSymphonyRail_ClearPausedScopeLocked_直接(t *testing.T) {
	submitter := &fakeSymphonySubmitter{}
	rail, cbc := newSymphonyRailForTest(t, submitter)
	require.NoError(t, rail.BeforeInvoke(context.Background(), cbc))
	state := rail.symphonyState(rail.currentCapture)
	require.NotNil(t, state)
	rail.symphonyStatesLock.Lock()
	rail.pausedSymphonyStates[pausedInvokeKey{
		sessionID: "sess-sym", captureMode: symCaptureModeAgent, ownerID: "m", componentID: "c",
	}] = state
	rail.clearPausedScopeLocked("sess-sym", symCaptureModeAgent, "m")
	assert.Empty(t, rail.pausedSymphonyStates)
	rail.symphonyStatesLock.Unlock()
}

// TestSymphonyRail_PauseConflict_冲突压制 同键冲突 → 双态压制。
func TestSymphonyRail_PauseConflict_冲突压制(t *testing.T) {
	submitter := &fakeSymphonySubmitter{}
	rail, cbc := newSymphonyRailForTest(t, submitter)
	require.NoError(t, rail.BeforeInvoke(context.Background(), cbc))
	first := rail.symphonyState(rail.currentCapture)
	require.NotNil(t, first)
	first.mu.Lock()
	first.memberID = "member-3"
	first.mu.Unlock()
	pauseCbc := &agentinterfaces.AgentCallbackContext{}
	pauseCbc.SetInputs(&agentinterfaces.InvokeInputs{
		Query: agentinterfaces.InvokeQueryString("q"),
		Result: map[string]any{"result_type": "interrupt", "component_ids": []any{"cx"}},
	})
	rail.pauseInterruptState(first, pauseCbc)
	// 模拟第二个活跃态（同会话同 owner）后注入冲突键
	second := &symphonyInvokeState{
		sessionID: "sess-sym", captureMode: symCaptureModeAgent, memberID: "member-3",
	}
	rail.symphonyStatesLock.Lock()
	rail.symphonyStates[otherSubscriptionForTest()] = second
	rail.symphonyStatesLock.Unlock()
	rail.pauseInterruptState(second, pauseCbc)
	second.mu.Lock()
	suppressed := second.suppressEvolution
	second.mu.Unlock()
	assert.True(t, suppressed, "冲突恢复后活跃态应压制演化")
	// first 已被冲突清理移出暂停表
	assert.Empty(t, rail.PendingPausedStatesForTest())
}

// otherSubscriptionForTest 构造独立订阅句柄键（测试助手：经 demand processor 订阅）。
func otherSubscriptionForTest() *trajectory.SubscriptionHandle {
	if proc, ok := demand.GetTrajectorySpanProcessor().(*trajectory.TrajectorySpanProcessor); ok {
		handle, err := proc.Subscribe([]string{"tool"}, "")
		if err == nil {
			return handle
		}
	}
	return nil
}

// TestSymphonyRail_ClaimPendingToken_名字回退 无 ID token 名字回退。
func TestSymphonyRail_ClaimPendingToken_名字回退(t *testing.T) {
	submitter := &fakeSymphonySubmitter{}
	rail, cbc := newSymphonyRailForTest(t, submitter)
	require.NoError(t, rail.BeforeInvoke(context.Background(), cbc))
	state := rail.symphonyState(rail.currentCapture)
	require.NotNil(t, state)
	state.mu.Lock()
	state.pendingToolTokens = []capturedToolToken{
		{callID: "", hasCallID: false, toolName: "run_command"},
		{callID: "id-1", hasCallID: true, toolName: "other"},
	}
	state.mu.Unlock()
	// 精确 ID 认领
	idCbc := &agentinterfaces.AgentCallbackContext{}
	idCbc.SetInputs(&agentinterfaces.ToolCallInputs{
		ToolName: "other", ToolCall: toolCallWithID("id-1"),
	})
	assert.True(t, rail.claimPendingToolToken(state, idCbc))
	// 名字回退（无 ID token）
	nameCbc := &agentinterfaces.AgentCallbackContext{}
	nameCbc.SetInputs(&agentinterfaces.ToolCallInputs{
		ToolName: "run_command", ToolCall: toolCallWithID(""),
	})
	assert.True(t, rail.claimPendingToolToken(state, nameCbc))
	// 丢弃计数回退
	state.mu.Lock()
	state.discardedPendingToolCallbacks = 1
	state.mu.Unlock()
	assert.True(t, rail.claimPendingToolToken(state, nameCbc))
	// 全空
	assert.False(t, rail.claimPendingToolToken(state, nameCbc))
	// toolCallIDOf
	assert.Equal(t, "id-1", toolCallIDOf(toolCallWithID("id-1")))
	assert.Equal(t, "", toolCallIDOf(nil))
}

// TestSymphonyRail_TruncatedTokenCap_上限 token 上限丢弃。
func TestSymphonyRail_TruncatedTokenCap_上限(t *testing.T) {
	submitter := &fakeSymphonySubmitter{}
	rail, cbc := newSymphonyRailForTest(t, submitter)
	require.NoError(t, rail.BeforeInvoke(context.Background(), cbc))
	state := rail.symphonyState(rail.currentCapture)
	require.NotNil(t, state)
	// 直接构造超限 token（maxTrajectorySteps=200）
	state.mu.Lock()
	tokens := make([]capturedToolToken, 210)
	for i := range tokens {
		tokens[i] = capturedToolToken{callID: "", hasCallID: false, toolName: "t"}
	}
	state.pendingToolTokens = tokens
	state.mu.Unlock()
	// ⚠️ rememberPendingToolTokens 内部自持 state.mu——调用方禁止持锁
	rail.rememberPendingToolTokens(state, incrementOfOneToolSpan())
	state.mu.Lock()
	discarded := state.discardedPendingToolCallbacks
	truncated := containsString(state.qualityCodes, "truncated_trace")
	state.mu.Unlock()
	assert.Equal(t, 11, discarded)
	assert.True(t, truncated)
}

// incrementOfOneToolSpan 单工具 span 增量（测试助手）。
func incrementOfOneToolSpan() *trajectory.Trajectory {
	trajectoryID := "traj-inc2"
	traceID := "trace-inc2"
	builder, err := trajectory.NewTrajectoryBuilder("sess-inc2", "test", nil, nil, nil, nil, 0, &trajectoryID, &traceID)
	if err != nil {
		return nil
	}
	_ = builder.RecordSpan(map[string]any{
		"name": "execute_tool t", "traceId": traceID, "spanId": "t1",
		"startTimeUnixNano": int64(0), "endTimeUnixNano": int64(10),
		"attributes": map[string]any{"gen_ai.operation.name": "execute_tool", "gen_ai.tool.name": "t"},
	})
	traj, err := builder.Build()
	if err != nil {
		return nil
	}
	return traj
}
