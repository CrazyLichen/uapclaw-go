package attribution

import (
	"testing"

	"fmt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	llm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
)

// validPayload 合法载荷样例。
func validPayload() map[string]any {
	return map[string]any{
		"schema_version": SchemaVersion,
		"overall":        map[string]any{"comment": "整体完成", "total_score": 88.0},
		"categories":     []any{map[string]any{"name": "内容", "comment": "齐备", "score": 90.0}},
		"dimensions": []any{
			map[string]any{"category": "内容", "requirement": "有图表", "comment": "缺图表", "score": 50.0, "related_signal_ids": []any{"sig1"}},
			map[string]any{"category": "格式", "requirement": "md 格式", "comment": "达标", "score": 95.0},
		},
	}
}

// TestValidateRewardPayload_闭集 测试校验错误逐项（reward_schema.py:26）。
func TestValidateRewardPayload_闭集(t *testing.T) {
	assert.Empty(t, ValidateRewardPayload(validPayload()))
	assert.Equal(t, []string{"payload must be an object"}, ValidateRewardPayload("x"))
	assert.Contains(t, ValidateRewardPayload(map[string]any{}), "overall is required and must be an object")
	bad := validPayload()
	bad["overall"] = map[string]any{"comment": "", "total_score": 120.0}
	errors := ValidateRewardPayload(bad)
	assert.Contains(t, errors, "overall.comment is required")
	assert.Contains(t, errors, "overall.total_score must be within [0, 100]")
	noDims := validPayload()
	noDims["dimensions"] = []any{}
	assert.Contains(t, ValidateRewardPayload(noDims), "dimensions is required and must be a non-empty list")
	dimBad := validPayload()
	dimBad["dimensions"] = []any{map[string]any{"category": "", "requirement": " ", "comment": "c", "score": true}}
	errors = ValidateRewardPayload(dimBad)
	assert.Contains(t, errors, "dimensions[0].category is required")
	assert.Contains(t, errors, "dimensions[0].score is required and must be a number")
}

// TestParseRewardPayload_往返 测试解析与 ToPayload 往返（reward_schema.py:79/:168）。
func TestParseRewardPayload_往返(t *testing.T) {
	overall, dimensions, err := ParseRewardPayload(validPayload())
	require.NoError(t, err)
	assert.Equal(t, "整体完成", overall.Comment)
	assert.Equal(t, 88, overall.TotalScore)
	require.Len(t, dimensions, 2)
	assert.Equal(t, 50.0, dimensions[0].Score)
	assert.Equal(t, []string{"sig1"}, dimensions[0].RelatedSignalIDs)
	result, err := RewardResultFromPayload(validPayload())
	require.NoError(t, err)
	require.Len(t, result.Categories, 1)
	roundTrip := result.ToPayload()
	assert.Equal(t, SchemaVersion, roundTrip["schema_version"])
	_, err = RewardResultFromPayload(map[string]any{})
	require.Error(t, err)
	var schemaErr *RewardSchemaError
	require.ErrorAs(t, err, &schemaErr)
}

// TestRewardToSignals_锚点收集 测试维度→信号转换（reward_schema.py:189）。
func TestRewardToSignals_锚点收集(t *testing.T) {
	related := []*DiagnosticSignal{
		DiagnosticSignalCreate("错误", SignalSourceKeywordTool, nil, []string{"s:1", "s:2"}, nil, int64Ptr(5), strPtr("m1"), nil, nil, nil),
	}
	result := &RewardResult{
		Overall: &RewardOverall{Comment: "c", TotalScore: 60},
		Dimensions: []*RewardDimension{{
			Category: "内容", Requirement: "有图表", Comment: "缺", Score: 50,
			RelatedSignalIDs: []string{related[0].SignalID, "缺失信号"},
		}},
	}
	signals := RewardToSignals(result, related)
	require.Len(t, signals, 1)
	assert.Equal(t, SignalSourceReward, signals[0].Source)
	assert.Equal(t, TierWeak, signals[0].Tier)
	assert.Equal(t, []string{"s:1", "s:2"}, signals[0].NodeIDs)
	require.NotNil(t, signals[0].TsNs)
	assert.Equal(t, int64(5), *signals[0].TsNs)
	assert.Equal(t, "m1", *signals[0].MessageID)
	assert.Equal(t, "内容", signals[0].Metadata["category"])
}

// TestFinalReply_回退链 测试交付物→最后答复→团队消息跳过（reward_adapter.py:162）。
func TestFinalReply_回退链(t *testing.T) {
	pool := map[string][]*TrajectoryNode{
		"s": {
			{NodeID: "member:0", Role: "assistant", Kind: "team_member", Content: strPtr("内部消息"), StartTsNs: 5},
			{NodeID: "m:1", Role: "assistant", Kind: "main_agent", Content: strPtr("给用户的最终答复"), StartTsNs: 10},
		},
	}
	// 有消息交付物
	taskParse := &TaskParseResult{MessageArtifacts: [][2]string{{"x:0", "交付文本"}}}
	assert.Equal(t, "交付文本", FinalReply(taskParse, pool))
	// 无交付物 → 主 agent 最后答复
	taskParse = &TaskParseResult{}
	assert.Equal(t, "给用户的最终答复", FinalReply(taskParse, pool))
	// 交付轮已判定且无交付物 → 空
	taskParse = &TaskParseResult{DeliveryRound: strPtr("r1")}
	assert.Empty(t, FinalReply(taskParse, pool))
}

// TestWithSentFiles_附件注记 测试发送文件注记（reward_adapter.py:187）。
func TestWithSentFiles_附件注记(t *testing.T) {
	taskParse := &TaskParseResult{FileCandidates: [][3]string{
		{"/tmp/报告.md", "n1", "send_file_to_user"},
		{"/tmp/图.png", "n2", "send_file_to_user"},
		{"/tmp/其他.md", "n3", "write_file:create"},
	}}
	note := WithSentFiles("答复正文", taskParse, "zh")
	assert.Contains(t, note, "答复正文")
	assert.Contains(t, note, "报告.md、图.png")
	assert.NotContains(t, note, "其他.md")
	assert.Contains(t, WithSentFiles("", taskParse, "zh"), "报告.md", "空答复时注记单独成文")
}

// TestReviewTask_分节与排序 测试备注/清单/原话分节与纠正优先（reward_adapter.py:203）。
func TestReviewTask_分节与排序(t *testing.T) {
	taskParse := &TaskParseResult{
		UserRequest:     "整理数据",
		TaskDescription: "描述",
		Requirements:    []map[string]any{{"text": "要图表", "corrected": true}, {"text": "周五前"}},
	}
	review := ReviewTask(taskParse, "图表不能是空的", "zh")
	assert.Contains(t, review, "## 用户补充")
	assert.Contains(t, review, "## 当前有效的需求清单")
	assert.Contains(t, review, "（用户纠正过）")
	assert.Contains(t, review, "## 用户原话")
	// 无备注无清单 → 仅原话
	plain := ReviewTask(&TaskParseResult{UserRequest: "任务"}, "", "zh")
	assert.Equal(t, "任务", plain)
}

// TestToRewardPayload_维度与计数 测试 tier 映射/排序/未知计数（reward_adapter.py:342）。
func TestToRewardPayload_维度与计数(t *testing.T) {
	result := map[string]any{
		"total": map[string]any{"score": 87.4, "summary": "大体完成"},
		"categories": []any{
			map[string]any{"category_id": "looks", "category_name": "画面", "unscored": "blind"},
		},
		"sub_category_items": []any{
			map[string]any{"category_id": "content", "category_name": "内容", "type": "requirement", "status": "met", "rubric": "有数据"},
			map[string]any{"category_id": "content", "type": "requirement", "status": "unmet", "rubric": "有图表"},
			map[string]any{"category_id": "extra", "type": "proactive_challenge", "status": "partial", "rubric": "自测"},
			map[string]any{"category_id": "looks", "type": "requirement", "status": "met", "rubric": "好看"},
			map[string]any{"category_id": "x", "type": "requirement", "status": "unknown", "rubric": "?"},
		},
		"meta": map[string]any{
			"models": map[string]any{"judge": "m1"},
			"vision": map[string]any{"judge": false},
		},
	}
	payload, err := ToRewardPayload(result, "zh")
	require.NoError(t, err)
	dimensions := listOfAny(payload["dimensions"])
	require.Len(t, dimensions, 3)
	dim := func(i int) map[string]any { return dimensions[i].(map[string]any) }
	// 未满足要求（weak）排最前
	assert.Contains(t, dim(0)["requirement"], "[要求] 有图表")
	assert.Equal(t, "weak", dim(0)["tier"])
	assert.Equal(t, 0.0, dim(0)["score"])
	// 挑战 partial → fair + 80
	assert.Contains(t, dim(1)["requirement"], "[挑战]")
	assert.Equal(t, "fair", dim(1)["tier"])
	assert.Equal(t, 80.0, dim(1)["score"])
	// blind 维度被剔除
	assert.NotContains(t, dim(0)["requirement"], "好看")
	overall := payload["overall"].(map[string]any)
	assert.Equal(t, 87, overall["total_score"], "四舍五入")
	comment := overall["comment"].(string)
	assert.Contains(t, comment, "要求 1/2 满足")
	assert.Contains(t, comment, "1 项因证据不足未能判定")
	assert.Contains(t, comment, "不支持读图")
}

// TestRunReward_引擎失败上抛 测试引擎失败经 RunReward 上抛（桩删除后由
// 调用方记 RewardError 回落，D-22.10-10 真身语义）。
func TestRunReward_引擎失败上抛(t *testing.T) {
	taskParse := &TaskParseResult{TaskDescription: "T"}
	_, _, err := RunReward(taskParse, nil, "备注", failingEngine{}, failingRoute{}, "zh")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "boom")
}

// failingEngine 恒失败引擎。
type failingEngine struct{}

// Run 恒失败。
func (failingEngine) Run(task string, artifacts []string, config map[string]any, options map[string]any) (map[string]any, error) {
	return nil, fmt.Errorf("boom")
}

// failingRoute 测试路由。
type failingRoute struct{}

// RewardRoute route 字段。
func (failingRoute) RewardRoute() (string, string, string, string, map[string]any, *bool, error) {
	return "model", "http://fake", "key", "OpenAI", nil, nil, nil
}

// Build 编译面。
func (failingRoute) Build() (*llm.Model, error) { return nil, fmt.Errorf("unused") }

// TestRewardEnabled_环境开关 测试 ATTRIBUTION_REWARD=agent 切换（reward_adapter.py:108）。
func TestRewardEnabled_环境开关(t *testing.T) {
	t.Setenv("ATTRIBUTION_REWARD", "reward")
	assert.True(t, RewardEnabled())
	t.Setenv("ATTRIBUTION_REWARD", "agent")
	assert.False(t, RewardEnabled())
}

// TestSubmitRewardTool_校验与门 测试提交工具与门联动（reward_agent.py:109）。
func TestSubmitRewardTool_校验与门(t *testing.T) {
	gate := NewSubmitGate()
	sink := &memoryRewardSink{}
	tool := NewSubmitRewardTool(sink, gate)
	assert.False(t, gate.Submitted())
	// 非法载荷
	output := tool.Invoke(map[string]any{"payload": map[string]any{}})
	assert.Equal(t, "error", output["status"])
	// 合法载荷
	output = tool.Invoke(map[string]any{"payload": validPayload()})
	assert.Equal(t, "recorded", output["status"])
	assert.True(t, gate.Submitted())
	assert.NotNil(t, sink.payload)
	// 重复提交 → updated
	output = tool.Invoke(map[string]any{"payload": validPayload()})
	assert.Equal(t, "updated", output["status"])
}

// TestLoadRewardPrompt_双语 测试 prompt 读取与语言指令（reward_agent.py:40）。
func TestLoadRewardPrompt_双语(t *testing.T) {
	loader := func(name string) (string, error) { return "REWARD:" + name, nil }
	zh, err := LoadRewardPrompt("zh", loader)
	require.NoError(t, err)
	assert.Contains(t, zh, "REWARD:reward_zh.md")
	assert.Contains(t, zh, "输出语言：中文")
}
