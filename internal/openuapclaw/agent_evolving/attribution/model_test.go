package attribution

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestJevTier_边界 测试 JEV 置信度到档位的三段映射（model.py:39）。
func TestJevTier_边界(t *testing.T) {
	assert.Equal(t, TierWeak, JevTier(100.0))
	assert.Equal(t, TierWeak, JevTier(90.0))
	assert.Equal(t, TierUncertain, JevTier(89.9))
	assert.Equal(t, TierUncertain, JevTier(70.0))
	assert.Equal(t, TierFair, JevTier(69.9))
	assert.Equal(t, TierFair, JevTier(0.0))
}

// TestRewardTier_区间 测试 Reward 分到档位的左闭右开映射（model.py:48）。
func TestRewardTier_区间(t *testing.T) {
	assert.Equal(t, TierPerfect, RewardTier(100.0))
	assert.Equal(t, TierPerfect, RewardTier(90.0))
	assert.Equal(t, TierFair, RewardTier(89.9))
	assert.Equal(t, TierFair, RewardTier(75.0))
	assert.Equal(t, TierWeak, RewardTier(74.9))
	assert.Equal(t, TierWeak, RewardTier(0.0))
}

// TestIsSignalTier_闭集 测试层级闭集判定。
func TestIsSignalTier_闭集(t *testing.T) {
	for _, tier := range []string{TierPerfect, TierFair, TierWeak, TierUncertain} {
		assert.True(t, IsSignalTier(tier))
	}
	assert.False(t, IsSignalTier("bad"))
}

// TestMakeSignalID_内容稳定 测试同一内容与时间戳得到同一 id，内容变化则 id 变化。
func TestMakeSignalID_内容稳定(t *testing.T) {
	first := MakeSignalID("工具失败", SignalSourceKeywordTool, 123)
	second := MakeSignalID("工具失败", SignalSourceKeywordTool, 123)
	assert.Equal(t, first, second)
	assert.Len(t, first, len("diag-")+24)
	assert.NotEqual(t, first, MakeSignalID("工具失败", SignalSourceKeywordTool, 124))
	assert.NotEqual(t, first, MakeSignalID("其他文本", SignalSourceKeywordTool, 123))
	assert.NotEqual(t, first, MakeSignalID("工具失败", SignalSourceUser, 123))
}

// TestNewSignalID_AttrID_格式 测试随机 id 前缀与长度。
func TestNewSignalID_AttrID_格式(t *testing.T) {
	signalID := NewSignalID()
	attrID := NewAttrID()
	require.Len(t, signalID, len("diag-")+24)
	require.Len(t, attrID, len("attr-")+8)
	assert.NotEqual(t, signalID, NewSignalID())
}

// TestDiagnosticSignalCreate_默认档位 测试未传 tier 时回落 uncertain、
// 未传 signal_id 时按内容派生。
func TestDiagnosticSignalCreate_默认档位(t *testing.T) {
	ts := int64(456)
	signal := DiagnosticSignalCreate("文本", SignalSourceKeywordUser, nil, []string{"n1"}, nil, &ts, nil, nil, nil, nil)
	assert.Equal(t, TierUncertain, signal.Tier)
	assert.Equal(t, MakeSignalID("文本", SignalSourceKeywordUser, 456), signal.SignalID)
	assert.Equal(t, []string{"n1"}, signal.NodeIDs)
	assert.NotNil(t, signal.TsNs)
}

// TestDiagnosticSignalCreate_显式覆盖 测试显式 tier/signal_id 覆盖默认派生。
func TestDiagnosticSignalCreate_显式覆盖(t *testing.T) {
	tier := TierWeak
	signal := DiagnosticSignalCreate("文本", SignalSourceUser, &tier, nil, nil, nil, nil, nil, map[string]any{"k": "v"}, strPtrOrNil("diag-custom"))
	assert.Equal(t, TierWeak, signal.Tier)
	assert.Equal(t, "diag-custom", signal.SignalID)
	assert.Equal(t, "v", signal.Metadata["k"])
}

// TestDiagnosticSignal_ToDict 测试映射键与 Python to_dict 逐键一致。
func TestDiagnosticSignal_ToDict(t *testing.T) {
	score := 0.7
	ts := int64(1)
	signal := DiagnosticSignalCreate("文本", SignalSourceReward, nil, nil, &score, &ts, nil, &score, nil, nil)
	dict := signal.ToDict()
	for _, key := range []string{"signal_id", "source", "text", "tier", "node_ids", "score", "ts_ns", "message_id", "confidence", "metadata"} {
		assert.Contains(t, dict, key)
	}
	assert.Equal(t, "reward", dict["source"])
	assert.Equal(t, score, *dict["score"].(*float64))
}

// TestRewardOverall_FromDict 测试还原与缺失字段归零（model.py:180）。
func TestRewardOverall_FromDict(t *testing.T) {
	overall := RewardOverallFromDict(map[string]any{"comment": "整体尚可", "total_score": 88})
	assert.Equal(t, "整体尚可", overall.Comment)
	assert.Equal(t, 88, overall.TotalScore)
	empty := RewardOverallFromDict(map[string]any{})
	assert.Empty(t, empty.Comment)
	assert.Zero(t, empty.TotalScore)
	assert.Equal(t, map[string]any{"comment": "整体尚可", "total_score": 88}, overall.ToDict())
}

// TestLlmRequestEvent_ToDict 测试事件映射键齐全。
func TestLlmRequestEvent_ToDict(t *testing.T) {
	ended := int64(9)
	event := &LlmRequestEvent{
		RequestID: "llm-1", Stage: "task_parse", CallKind: "single_llm", Status: "succeeded",
		StartedAtNs: 1, EndedAtNs: &ended, Model: strPtrOrNil("m"), RetryIndex: 1,
		ToolCalls: []string{"read_file"}, TokenUsage: map[string]any{"input": 10},
	}
	dict := event.ToDict()
	for _, key := range []string{"request_id", "stage", "call_kind", "status", "started_at_ns", "ended_at_ns", "agent_id", "iteration", "model", "response_preview", "tool_calls", "token_usage", "retry_index", "error"} {
		assert.Contains(t, dict, key)
	}
}
