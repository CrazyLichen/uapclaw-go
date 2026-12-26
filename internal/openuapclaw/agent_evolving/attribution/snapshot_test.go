package attribution

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
)

// attrKV 单个 OTLP 属性条目（字符串值）。
func attrKV(key, value string) map[string]any {
	return map[string]any{"key": key, "value": map[string]any{"stringValue": value}}
}

// eventSpan 构造一个 v2 事件 span（context.window.commit）。
func eventSpan(messages []map[string]any) map[string]any {
	payload, _ := json.Marshal(map[string]any{"messages": messages})
	return map[string]any{
		"name": "context.window.commit",
		"attributes": []any{
			attrKV(obs.UCTrajectoryEventKind, "context.window.commit"),
			attrKV(obs.UCTrajectoryEventID, "evt-1"),
			attrKV(obs.UCTrajectorySubjectID, "coder"),
			attrKV(obs.UCTrajectorySequenceEpoch, "epoch-1"),
			attrKV(obs.UCTrajectorySubjectSequence, "1"),
			attrKV(obs.UCTrajectoryRecordedAtUnixNano, "50"),
			attrKV(obs.UCTrajectoryPayload, string(payload)),
		},
		"startTimeUnixNano": int64(50),
		"endTimeUnixNano":   int64(60),
	}
}

// llmSpanFixture 构造一个 llm.call span：产出带 tool_call 的 assistant 消息。
func llmSpanFixture() map[string]any {
	completions := []map[string]any{{
		"role":       "assistant",
		"message_id": "m1",
		"content":    "已完成整理",
		"tool_calls": []map[string]any{{"id": "c1", "type": "function", "function": map[string]any{"name": "bash"}}},
	}}
	encoded, _ := json.Marshal(completions)
	return map[string]any{
		"name":              "llm.call",
		"attributes":        []any{attrKV(obs.GenAIOutputMessages, string(encoded))},
		"startTimeUnixNano": int64(100),
		"endTimeUnixNano":   int64(200),
	}
}

// toolSpanFixture 构造一个 execute_tool span（c1，错误态）。
func toolSpanFixture() map[string]any {
	return map[string]any{
		"name": "execute_tool",
		"attributes": []any{
			attrKV(obs.GenAIToolCallID, "c1"),
			attrKV(obs.GenAIToolName, "bash"),
			attrKV(obs.GenAIToolCallArguments, `{"command": "cat /data/q3.xlsx"}`),
		},
		"startTimeUnixNano": int64(210),
		"endTimeUnixNano":   int64(300),
		"status":            map[string]any{"code": "ERROR"},
	}
}

// turnSpanFixture 构造一个 record.kind=turn span（input/output 兜底载体）。
func turnSpanFixture() map[string]any {
	return map[string]any{
		"name": "turn.main",
		"attributes": []any{
			attrKV(obs.UCTrajectoryRecordKind, "turn"),
			attrKV(obs.UCSpanInput, "帮我整理数据"),
			attrKV(obs.UCSpanOutput, "周报已生成"),
		},
		"startTimeUnixNano": int64(400),
		"endTimeUnixNano":   int64(500),
	}
}

// coderRecords 组装单主体记录集。
func coderRecords() []map[string]any {
	commitMessage := map[string]any{
		"role":       "assistant",
		"message_id": "m1",
		"content":    "已完成整理",
		"tool_calls": []map[string]any{{"id": "c1", "type": "function", "function": map[string]any{"name": "bash"}}},
	}
	userMessage := map[string]any{"role": "user", "message_id": "m0", "content": "帮我整理数据"}
	return []map[string]any{llmSpanFixture(), toolSpanFixture(), eventSpan([]map[string]any{userMessage, commitMessage}), turnSpanFixture()}
}

// TestBuildSubjectNodes_全链投影 测试消息/工具/llm 来源挂接与 turn 兜底。
func TestBuildSubjectNodes_全链投影(t *testing.T) {
	nodes := BuildSubjectNodes(coderRecords(), "coder", "编码员", "member", "sess-1")
	require.NotEmpty(t, nodes)

	roles := make(map[string]*TrajectoryNode)
	for _, node := range nodes {
		roles[node.Role+":"+node.SourceKind] = node
	}
	// 工具行：来源 tool、call_id、错误态、工具 span 时间
	toolNode := roles["tool:tool"]
	require.NotNil(t, toolNode, "应有 tool 行（来源 tool span）")
	require.NotNil(t, toolNode.CallID)
	assert.Equal(t, "c1", *toolNode.CallID)
	assert.True(t, toolNode.Error)
	assert.Equal(t, int64(210), toolNode.StartTsNs)
	assert.Equal(t, int64(300), toolNode.EndTsNs)
	// assistant 行：提交身份 + llm 产出时间窗优先
	assistantMsg := roles["assistant:msg"]
	require.NotNil(t, assistantMsg, "应有 assistant 行（来源窗口提交）")
	require.NotNil(t, assistantMsg.MessageID)
	assert.Equal(t, "m1", *assistantMsg.MessageID)
	assert.Equal(t, int64(100), assistantMsg.StartTsNs, "时间应取 llm span 产出窗而非提交窗")
	assert.Equal(t, int64(200), assistantMsg.EndTsNs)
	// turn 兜底：从未提交的最终答复以 assistant/turn 行出现
	fallback := roles["assistant:turn"]
	require.NotNil(t, fallback, "turn span 的 output 应兜底为 assistant/turn 行")
	assert.Equal(t, "周报已生成", *fallback.Content)
	assert.Equal(t, int64(500), fallback.StartTsNs)
}

// TestAssignNodeIDs_稳定性 测试同池重跑保持 id 稳定、新节点续编。
func TestAssignNodeIDs_稳定性(t *testing.T) {
	first := BuildSubjectNodes(coderRecords(), "coder", "编码员", "member", "sess-1")
	assigned, mapping := AssignNodeIDs(map[string][]*TrajectoryNode{"coder": first}, nil)
	require.NotEmpty(t, assigned["coder"])
	firstIDs := make([]string, 0)
	for _, node := range assigned["coder"] {
		firstIDs = append(firstIDs, node.NodeID)
		require.Regexp(t, `^coder:\d+$`, node.NodeID)
	}
	// 同池再跑（带既有映射）：id 序列完全一致
	assigned2, _ := AssignNodeIDs(map[string][]*TrajectoryNode{"coder": first}, mapping)
	secondIDs := make([]string, 0)
	for _, node := range assigned2["coder"] {
		secondIDs = append(secondIDs, node.NodeID)
	}
	assert.Equal(t, firstIDs, secondIDs)
}

// TestNodeNativeKey_各来源 测试四种来源的复合键形态（snapshot.py:466）。
func TestNodeNativeKey_各来源(t *testing.T) {
	traceID, spanID, callID, messageID := "t1", "s1", "c1", "m1"
	assert.Equal(t, "msg:m1", NodeNativeKey(&TrajectoryNode{SourceKind: "msg", MessageID: &messageID}))
	assert.Equal(t, "tool:t1:s1:c1", NodeNativeKey(&TrajectoryNode{SourceKind: "tool", TraceID: &traceID, SpanID: &spanID, CallID: &callID}))
	assert.Equal(t, "llm:t1:s1", NodeNativeKey(&TrajectoryNode{SourceKind: "llm", TraceID: &traceID, SpanID: &spanID}))
	assert.Equal(t, "turn:t1:s1:user", NodeNativeKey(&TrajectoryNode{SourceKind: "turn", TraceID: &traceID, SpanID: &spanID, Role: "user"}))
	fallback := NodeNativeKey(&TrajectoryNode{SubagentKey: "coder", Role: "tool", StartTsNs: 7})
	assert.Equal(t, "hash:coder:tool:7", fallback)
}

// TestSliceNodesByRange_闭窗口 测试完整覆盖判定/无终点按起点/未选主体出局。
func TestSliceNodesByRange_闭窗口(t *testing.T) {
	pool := map[string][]*TrajectoryNode{
		"coder": {
			{NodeID: "n1", StartTsNs: 10, EndTsNs: 20},
			{NodeID: "n2", StartTsNs: 15, EndTsNs: 40}, // 结束晚于窗口端点 → 排除
			{NodeID: "n3", StartTsNs: 30, EndTsNs: 0},  // 无终点 → 按起点判定
			{NodeID: "n4", StartTsNs: 5, EndTsNs: 8},   // 起点早于窗口 → 排除
		},
		"writer": {{NodeID: "w1", StartTsNs: 10, EndTsNs: 20}}, // 未选主体 → 出局
	}
	sliced := SliceNodesByRange(pool, []NodeRange{{SubjectID: "coder", StartTs: 10, EndTs: 35}})
	ids := make([]string, 0)
	for _, node := range sliced.Nodes["coder"] {
		ids = append(ids, node.NodeID)
	}
	assert.Equal(t, []string{"n1", "n3"}, ids)
	assert.Empty(t, sliced.Nodes["writer"])
	require.Len(t, sliced.Whole["writer"], 1, "whole 保留切片前全量")
}

// TestSliceNodesByRange_UserRequests 测试用户原话在切片前从全池采集。
func TestSliceNodesByRange_UserRequests(t *testing.T) {
	pool := map[string][]*TrajectoryNode{
		"coder": {{NodeID: "n1", Role: "user", Kind: "main_agent", Content: strPtr("任务"), StartTsNs: 100}},
	}
	sliced := SliceNodesByRange(pool, []NodeRange{{SubjectID: "coder", StartTs: 0, EndTs: 50}})
	require.Len(t, sliced.UserRequests, 1, "切片窗口外的用户请求仍进入 user_requests")
	assert.Equal(t, "任务", *sliced.UserRequests[0].Content)
}

// TestBuildNodesFromSnapshot_多主体 测试快照载荷解析与非法项跳过。
func TestBuildNodesFromSnapshot_多主体(t *testing.T) {
	snapshot := map[string]any{
		"session_id": "sess-1",
		"subjects": []any{
			map[string]any{"subject_id": "coder", "display_name": "编码员", "kind": "member", "records": coderRecords()},
			map[string]any{"subject_id": "", "records": []any{}},         // 无 id → 跳过
			map[string]any{"subject_id": "bad", "records": "not-a-list"}, // records 非列表 → 跳过
			"not-a-mapping", // 非映射主体 → 跳过
		},
	}
	result, err := BuildNodesFromSnapshot(snapshot)
	require.NoError(t, err)
	require.Contains(t, result, "coder")
	assert.NotEmpty(t, result["coder"])
	assert.NotContains(t, result, "bad")
	// 空主体兜底名 = subject_id
	empty := map[string]any{"subjects": []any{map[string]any{"subject_id": "solo", "records": []any{}}}}
	result2, err2 := BuildNodesFromSnapshot(empty)
	require.NoError(t, err2)
	require.Contains(t, result2, "solo")
	// 非映射载荷报错
	_, err3 := BuildNodesFromSnapshot(nil)
	assert.Error(t, err3)
}

// TestDetectTrajectoryLanguage_采样 测试有界采样判语言。
func TestDetectTrajectoryLanguage_采样(t *testing.T) {
	pool := map[string][]*TrajectoryNode{
		"a": {{Content: strPtr("这是一段中文内容")}},
		"b": {{Content: strPtr("plain english")}},
	}
	assert.Equal(t, "zh", DetectTrajectoryLanguage(pool))
	english := map[string][]*TrajectoryNode{"a": {{Content: strPtr("plain english only")}}}
	assert.Equal(t, "en", DetectTrajectoryLanguage(english))
}

// TestUnwrapSpanIO_包装形态 测试单键包装映射与字面量串的解开（snapshot.py:185）。
func TestUnwrapSpanIO_包装形态(t *testing.T) {
	// 已解码单键映射
	decoded := unwrapSpanIO(map[string]any{"output": "结果文本"})
	require.NotNil(t, decoded)
	assert.Equal(t, "结果文本", *decoded)
	// Python 字面量串形态（JSON 对象串）
	text := unwrapSpanIO(`{"output": "结果文本"}`)
	require.NotNil(t, text)
	assert.Equal(t, "结果文本", *text)
	// 纯文本直通
	plain := unwrapSpanIO("普通输出")
	require.NotNil(t, plain)
	assert.Equal(t, "普通输出", *plain)
	// 空串 → nil
	assert.Nil(t, unwrapSpanIO(""))
	// 非 map 非串 → nil
	assert.Nil(t, unwrapSpanIO(42))
}

// TestMessageSignatureOf_签名稳定性 测试三段签名的确定性（snapshot.py:42）。
func TestMessageSignatureOf_签名稳定性(t *testing.T) {
	message := map[string]any{
		"role": "assistant", "message_id": "m1", "content": "文本",
		"tool_calls": []map[string]any{{"id": "c2"}, {"id": "c1"}},
	}
	signature := messageSignatureOf(message)
	assert.Equal(t, "assistant", signature.role)
	assert.Equal(t, "c1,c2", signature.callIDs, "call id 应排序拼接")
	// 同内容乱序键序 JSON 相同
	alt := map[string]any{"content": "文本", "role": "assistant", "tool_calls": []map[string]any{{"id": "c1"}, {"id": "c2"}}}
	assert.Equal(t, signature, messageSignatureOf(alt))
	// tool 行签名取 tool_call_id
	toolSignature := messageSignatureOf(map[string]any{"role": "tool", "tool_call_id": "c1", "content": "输出"})
	assert.Equal(t, "c1", toolSignature.callIDs)
	assert.Empty(t, toolSignature.contentJSON)
}

// TestCommitWindowMessages_跳过非提交 测试非提交事件与无 message_id 消息被过滤。
func TestCommitWindowMessages_跳过非提交(t *testing.T) {
	records := []map[string]any{eventSpan([]map[string]any{{"role": "user", "content": "无 id"}})}
	entries := commitWindowMessages(records)
	assert.Empty(t, entries, "缺 message_id 的消息不进入提交链")
	records2 := []map[string]any{eventSpan([]map[string]any{{"role": "user", "message_id": "m0", "content": "任务"}})}
	entries2 := commitWindowMessages(records2)
	require.Len(t, entries2, 1)
	assert.Equal(t, "m0", entries2[0].message["message_id"])
}
