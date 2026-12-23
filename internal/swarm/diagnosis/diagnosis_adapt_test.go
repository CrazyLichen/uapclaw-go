package diagnosis

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/attribution"
	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
)

// attrKVSingle 单属性条目。
func attrKVSingle(key, value string) map[string]any {
	return map[string]any{"key": key, "value": map[string]any{"stringValue": value}}
}

// anchorLLMSpan 产出 assistant 答复与工具调用的 llm span。
func anchorLLMSpan(traceID, spanID, reply, callID string) map[string]any {
	completions := []map[string]any{{
		"role":       "assistant",
		"content":    reply,
		"tool_calls": []map[string]any{{"id": callID, "type": "function", "function": map[string]any{"name": "bash"}}},
	}}
	encoded := jsonMarshal(completions)
	return map[string]any{
		"name":    "llm.call",
		"traceId": traceID,
		"spanId":  spanID,
		"attributes": []any{
			attrKVSingle(obs.GenAIOutputMessages, encoded),
		},
	}
}

// jsonMarshalBytes 测试序列化助手。
func jsonMarshalBytes(value any) (string, error) {
	data, err := json.Marshal(value)
	return string(data), err
}

// jsonMarshal 序列化（忽略错误）。
func jsonMarshal(value any) string {
	text, _ := jsonMarshalBytes(value)
	return text
}

// TestAnchorAssistantNodes_重锚 测试 msg/turn 节点重锚到产出调用（node_anchor.py:95）。
func TestAnchorAssistantNodes_重锚(t *testing.T) {
	records := []map[string]any{anchorLLMSpan("trace-2", "span-2", "第一版答复", "c1")}
	// turn span 的最终答复（并入轮内答复的形态）
	turnSpan := map[string]any{
		"name": "turn.main",
		"attributes": []any{
			attrKVSingle(obs.UCTrajectoryRecordKind, "turn"),
			attrKVSingle(obs.UCSpanOutput, "完整输出：第一版答复 尾部补充"),
		},
	}
	snapshot := map[string]any{
		"subjects": []any{map[string]any{"subject_id": "coder", "records": append(records, turnSpan)}},
	}
	nodes := map[string][]*attribution.TrajectoryNode{
		"coder": {
			// msg 来源，正文与 llm 产出一致 → 重锚到 trace-2/span-2
			{NodeID: "coder:0", Role: "assistant", SourceKind: "msg", Content: strPtr("第一版答复"), TraceID: strPtr("trace-1"), SpanID: strPtr("span-1")},
			// turn 来源，输出并入轮内答复 → 重锚
			{NodeID: "coder:1", Role: "assistant", SourceKind: "turn", Content: strPtr("完整输出：第一版答复 尾部补充"), TraceID: strPtr("trace-turn"), SpanID: strPtr("span-turn")},
			// tool 行不动
			{NodeID: "coder:2", Role: "tool", SourceKind: "tool", Content: strPtr("x"), TraceID: strPtr("t"), SpanID: strPtr("s")},
			// msg 但找不到产出调用 → 保留原 span
			{NodeID: "coder:3", Role: "assistant", SourceKind: "msg", Content: strPtr("无源答复"), TraceID: strPtr("keep-t"), SpanID: strPtr("keep-s")},
		},
	}
	anchored := AnchorAssistantNodes(nodes, snapshot)
	result := anchored["coder"]
	require.Len(t, result, 4)
	assert.Equal(t, "trace-2", *result[0].TraceID)
	assert.Equal(t, "span-2", *result[0].SpanID)
	assert.Equal(t, "trace-2", *result[1].TraceID, "turn 输出并入答复 → 重锚到闭合答复的调用")
	assert.Equal(t, "t", *result[2].TraceID, "tool 行不动")
	assert.Equal(t, "keep-t", *result[3].TraceID, "无源节点保留原 span")
}

// TestAnchorAssistantNodes_同锚保留 测试产出调用与现锚一致时不动。
func TestAnchorAssistantNodes_同锚保留(t *testing.T) {
	records := []map[string]any{anchorLLMSpan("trace-1", "span-1", "答复", "c1")}
	snapshot := map[string]any{"subjects": []any{map[string]any{"subject_id": "s", "records": records}}}
	nodes := map[string][]*attribution.TrajectoryNode{
		"s": {{NodeID: "s:0", Role: "assistant", SourceKind: "msg", Content: strPtr("答复"), TraceID: strPtr("trace-1"), SpanID: strPtr("span-1")}},
	}
	anchored := AnchorAssistantNodes(nodes, snapshot)
	assert.Equal(t, "trace-1", *anchored["s"][0].TraceID, "同锚不改写")
}

// TestResolveDiagnosisModel_未选模型 测试无会话选择时 MODEL_UNAVAILABLE（model_resolver.py:113）。
func TestResolveDiagnosisModel_未选模型(t *testing.T) {
	_, err := ResolveDiagnosisModel("无选择的会话", nil)
	require.Error(t, err)
	hostErr, ok := err.(*DiagnosisHostError)
	require.True(t, ok)
	assert.Equal(t, "MODEL_UNAVAILABLE", hostErr.Code)
	assert.Equal(t, 503, hostErr.Status)
}
