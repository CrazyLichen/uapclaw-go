package attribution

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDetectSkillUsage_工具与文件 测试 tool/file 两类使用与列举排除（skill_inventory.py:130）。
func TestDetectSkillUsage_工具与文件(t *testing.T) {
	pool := map[string][]*TrajectoryNode{
		"s": {
			{NodeID: "s:2", Role: "assistant", StartTsNs: 20, ToolCalls: []map[string]any{
				{"name": "list_skill", "arguments": `{}`}, // 列举不算
			}},
			{NodeID: "s:3", Role: "assistant", StartTsNs: 30, ToolCalls: []map[string]any{
				{"name": "skill_tool", "arguments": `{"skill_name": "xlsx读取"}`},
			}},
			{NodeID: "s:4", Role: "assistant", StartTsNs: 40, ToolCalls: []map[string]any{
				{"name": "read_file", "arguments": `{"file_path": "/skills/note/SKILL.md"}`},
			}},
			{NodeID: "s:1", Role: "assistant", StartTsNs: 10, ToolCalls: []map[string]any{
				{"name": "read_file", "arguments": `{"file_path": "/a/重复.md"}`}, // 非技能
			}},
		},
	}
	usages := DetectSkillUsage(pool)
	require.Len(t, usages, 2)
	assert.Equal(t, "/skills/note/SKILL.md", usages[0].SkillKey, "按键排序（Python sorted(earliest.items()) 同行为）")
	assert.Equal(t, "file", usages[0].Kind)
	assert.Equal(t, "xlsx读取", usages[1].SkillKey)
	assert.Equal(t, "tool", usages[1].Kind)
	assert.Equal(t, "s:3", usages[1].FirstNodeID)
}

// TestDetectSkillUsage_最早节点 测试同技能多节点取最早（skill_inventory.py:135）。
func TestDetectSkillUsage_最早节点(t *testing.T) {
	pool := map[string][]*TrajectoryNode{
		"s": {
			{NodeID: "s:5", Role: "assistant", StartTsNs: 50, ToolCalls: []map[string]any{
				{"name": "skill_tool", "arguments": `{"skill": "图表"}`},
			}},
			{NodeID: "s:2", Role: "assistant", StartTsNs: 20, ToolCalls: []map[string]any{
				{"name": "skill_tool", "arguments": `{"skill_name": "图表"}`},
			}},
		},
	}
	usages := DetectSkillUsage(pool)
	require.Len(t, usages, 1)
	assert.Equal(t, "s:2", usages[0].FirstNodeID)
}

// TestRulePremarks_同轮提示 测试锚点向前找 user 行的窗口提示（skill_inventory.py:149）。
func TestRulePremarks_同轮提示(t *testing.T) {
	pool := map[string][]*TrajectoryNode{
		"coder": {
			{NodeID: "coder:0", Role: "user", Content: strPtr("第一轮"), StartTsNs: 1},
			{NodeID: "coder:1", Role: "assistant", StartTsNs: 2, ToolCalls: []map[string]any{
				{"name": "skill_tool", "arguments": `{"skill_name": "xlsx读取"}`},
			}},
			{NodeID: "coder:2", Role: "user", Content: strPtr("第二轮"), StartTsNs: 3},
			{NodeID: "coder:3", Role: "assistant", StartTsNs: 4, ToolCalls: []map[string]any{
				{"name": "skill_tool", "arguments": `{"skill_name": "周报"}`},
			}},
		},
	}
	signal := DiagnosticSignalCreate("错误", SignalSourceKeywordTool, nil, []string{"coder:3"}, nil, int64Ptr(4), nil, nil, nil, nil)
	premarks := RulePremarks([]*DiagnosticSignal{signal}, pool)
	require.Contains(t, premarks, signal.SignalID)
	assert.Equal(t, []string{"周报"}, premarks[signal.SignalID], "只取锚点所在轮（最后一个 user 行之后）")
	// 无锚点信号 → 无提示
	orphan := DiagnosticSignalCreate("x", SignalSourceKeywordTool, nil, nil, nil, nil, nil, nil, nil, nil)
	assert.Empty(t, RulePremarks([]*DiagnosticSignal{orphan}, pool))
}

// TestSplitNodeID_形态 测试合法/非法节点 id 拆分（skill_inventory.py:29）。
func TestSplitNodeID_形态(t *testing.T) {
	require.NotNil(t, splitNodeID("coder:12"))
	assert.Equal(t, []string{"coder", "12"}, splitNodeID("coder:12"))
	assert.Nil(t, splitNodeID("无冒号"))
	assert.Nil(t, splitNodeID("coder:abc"))
	assert.Nil(t, splitNodeID(""))
}
