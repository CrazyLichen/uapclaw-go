package attribution

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newTestRuntime 构造带两个主体的测试运行时（含已编号节点）。
func newTestRuntime() *NodeBackedRuntime {
	pool := map[string][]*TrajectoryNode{
		"coder": {
			{NodeID: "coder:0", SubagentKey: "coder", DisplayName: "编码员", Kind: "member", Role: "user", Content: strPtr("整理数据"), StartTsNs: 1},
			{NodeID: "coder:1", SubagentKey: "coder", DisplayName: "编码员", Kind: "member", Role: "tool", Name: strPtr("bash"), Content: strPtr("Permission denied"), Error: true, StartTsNs: 2},
		},
		"writer": func() []*TrajectoryNode {
			nodes := make([]*TrajectoryNode, 0, 501)
			for i := 0; i < 501; i++ {
				nodes = append(nodes, &TrajectoryNode{NodeID: "writer:" + strconv.Itoa(i), SubagentKey: "writer", DisplayName: "写手", Kind: "member", Role: "assistant", Content: strPtr("内容"), StartTsNs: int64(3 + i)})
			}
			return nodes
		}(),
	}
	return NewNodeBackedRuntime(pool, "zh")
}

// TestNodeBackedRuntime_Subjects 测试主体列表（run.py:97）。
func TestNodeBackedRuntime_Subjects(t *testing.T) {
	runtime := newTestRuntime()
	subjects := runtime.Subjects()
	require.Len(t, subjects, 2)
	assert.Equal(t, "coder", subjects[0].ID)
	assert.Equal(t, "编码员", subjects[0].DisplayName)
}

// TestNodeBackedRuntime_RenderTrajectory_路由 测试 >500 行走 overview、未找到报错。
func TestNodeBackedRuntime_RenderTrajectory_路由(t *testing.T) {
	runtime := newTestRuntime()
	view := runtime.RenderTrajectory("writer")
	assert.Equal(t, "overview", view["level"], ">500 行路由 overview")
	assert.Contains(t, runtime.RenderTrajectory("ghost")["error"], "subagent not found: ghost")
}

// TestNodeBackedRuntime_RenderPartialTrajectory 测试片段渲染与跨主体错误。
func TestNodeBackedRuntime_RenderPartialTrajectory(t *testing.T) {
	runtime := newTestRuntime()
	view := runtime.RenderPartialTrajectory("coder:0", "coder:1")
	assert.Equal(t, "summary", view["level"])
	cross := viewPartialTrajectoryTool(&attributionToolContext{runtime: runtime, signalIDs: map[string]bool{}})
	output := cross.Invoke(map[string]any{"node_id_from": "coder:0", "node_id_end": "writer:0"})
	require.Contains(t, output.Content, "不同 subagent")
}

// TestTools_ViewNodeField_校验 测试窗口参数校验链（tools.py:226 invoke）。
func TestTools_ViewNodeField_校验(t *testing.T) {
	runtime := newTestRuntime()
	context := &attributionToolContext{runtime: runtime, signalIDs: map[string]bool{}}
	tool := viewNodeFieldTool(context)
	// 非法字段
	output := tool.Invoke(map[string]any{"node_id": "coder:0", "field": "name"})
	assert.Equal(t, "field must be one of: content, tool_calls", output.Error)
	// 非法 start
	output = tool.Invoke(map[string]any{"node_id": "coder:0", "field": "content", "start": -1.0})
	assert.Equal(t, "start must be a non-negative integer", output.Error)
	// 超限 limit
	output = tool.Invoke(map[string]any{"node_id": "coder:0", "field": "content", "limit": float64(FieldWindowLimit + 1)})
	assert.Contains(t, output.Error, "limit must not exceed")
	// 节点缺失
	output = tool.Invoke(map[string]any{"node_id": "ghost:9", "field": "content"})
	assert.Contains(t, output.Content, "节点不存在：ghost:9")
	// 正常窗口
	output = tool.Invoke(map[string]any{"node_id": "coder:0", "field": "content"})
	require.True(t, output.Success)
	assert.Contains(t, output.Content, `"has_more":false`)
}

// TestTools_SubmitRewardFailure_校验链 测试 reward 归因的信号来源/suggestion/条目校验（tools.py:449）。
func TestTools_SubmitRewardFailure_校验链(t *testing.T) {
	runtime := newTestRuntime()
	signal := DiagnosticSignalCreate("评语", SignalSourceReward, nil, nil, nil, nil, nil, nil, nil, nil)
	toolSignal := DiagnosticSignalCreate("错误", SignalSourceKeywordTool, nil, nil, nil, nil, nil, nil, nil, nil)
	context := &attributionToolContext{
		runtime:   runtime,
		signals:   map[string]*DiagnosticSignal{signal.SignalID: signal, toolSignal.SignalID: toolSignal},
		signalIDs: map[string]bool{signal.SignalID: true, toolSignal.SignalID: true},
	}
	tool := submitRewardFailureTool(context)
	// 非 reward 信号拒绝
	output := tool.Invoke(map[string]any{"diag_signal_id": toolSignal.SignalID, "results": []any{map[string]any{"text_md": "x", "start_node_id": "coder:0", "suggestion": "s"}}})
	assert.Contains(t, output.Content, "only accepts reward-source signals")
	// 空 results
	output = tool.Invoke(map[string]any{"diag_signal_id": signal.SignalID, "results": []any{}})
	assert.Contains(t, output.Content, "results must be a non-empty list")
	// 缺 suggestion
	output = tool.Invoke(map[string]any{"diag_signal_id": signal.SignalID, "results": []any{map[string]any{"text_md": "x", "start_node_id": "coder:0"}}})
	assert.Contains(t, output.Content, "needs a non-empty suggestion")
	// 非法节点
	output = tool.Invoke(map[string]any{"diag_signal_id": signal.SignalID, "results": []any{map[string]any{"text_md": "x", "start_node_id": "ghost:1", "suggestion": "s"}}})
	assert.Contains(t, output.Content, "节点不存在")
	// 成功记录 + 重复覆盖
	output = tool.Invoke(map[string]any{"diag_signal_id": signal.SignalID, "results": []any{
		map[string]any{"text_md": "评分过低", "start_node_id": "coder:0", "suggestion": "补充图表"},
	}})
	assert.Contains(t, output.Content, `"status":"recorded"`)
	output = tool.Invoke(map[string]any{"diag_signal_id": signal.SignalID, "results": []any{
		map[string]any{"text_md": "第二轮", "start_node_id": "coder:0", "suggestion": "改格式"},
	}})
	assert.Contains(t, output.Content, `"status":"updated"`)
	require.Len(t, runtime.rewardAttributions[signal.SignalID], 1)
	assert.NotEmpty(t, runtime.rewardAttributions[signal.SignalID][0]["attr_id"], "attr_id 缺省补齐")
}

// TestTools_SubmitSkillEvolutionCause_标记前置 测试未标 skill 拒绝（tools.py:482）。
func TestTools_SubmitSkillEvolutionCause_标记前置(t *testing.T) {
	runtime := newTestRuntime()
	signal := DiagnosticSignalCreate("错误", SignalSourceKeywordTool, nil, nil, nil, nil, nil, nil, nil, nil)
	context := &attributionToolContext{
		runtime:   runtime,
		signals:   map[string]*DiagnosticSignal{signal.SignalID: signal},
		signalIDs: map[string]bool{signal.SignalID: true},
	}
	tool := submitSkillEvolutionCauseTool(context)
	output := tool.Invoke(map[string]any{"diag_signal_id": signal.SignalID, "results": []any{map[string]any{"text_md": "x", "start_node_id": "coder:0"}}})
	assert.Contains(t, output.Content, "signal is not marked skill")
	// 标记后放行
	runtime.MarkSignalTopic(signal.SignalID, MarkCategorySkill, strPtr("xlsx读取"), nil)
	output = tool.Invoke(map[string]any{"diag_signal_id": signal.SignalID, "results": []any{map[string]any{"text_md": "x", "start_node_id": "coder:0"}}})
	assert.Contains(t, output.Content, `"status":"recorded"`)
	// 标无效后拒绝
	runtime.MarkSignalInvalid(signal.SignalID)
	output = tool.Invoke(map[string]any{"diag_signal_id": signal.SignalID, "results": []any{map[string]any{"text_md": "x", "start_node_id": "coder:0"}}})
	assert.Contains(t, output.Content, "signal is marked invalid")
}

// TestTools_MarkSignalTopic_全闭集 测试类别/开关/skill_key 校验（tools.py:561）。
func TestTools_MarkSignalTopic_全闭集(t *testing.T) {
	runtime := newTestRuntime()
	runtime.SetSkillInventory([]*SkillUsage{{SkillKey: "xlsx读取", Kind: "tool", FirstNodeID: "coder:1"}})
	signal := DiagnosticSignalCreate("错误", SignalSourceKeywordTool, nil, nil, nil, nil, nil, nil, nil, nil)
	context := &attributionToolContext{
		runtime:   runtime,
		signals:   map[string]*DiagnosticSignal{signal.SignalID: signal},
		signalIDs: map[string]bool{signal.SignalID: true},
	}
	tool := markSignalTopicTool(context)
	// 未知信号
	output := tool.Invoke(map[string]any{"diag_signal_id": "x", "category": "skill", "skill_key": "xlsx读取"})
	assert.Contains(t, output.Content, "signal_id is not part of this run")
	// 非法类别
	output = tool.Invoke(map[string]any{"diag_signal_id": signal.SignalID, "category": "other"})
	assert.Contains(t, output.Content, "category must be skill or experience")
	// skill 缺 key
	output = tool.Invoke(map[string]any{"diag_signal_id": signal.SignalID, "category": "skill"})
	assert.Contains(t, output.Content, "skill_key is required")
	// skill_key 不在清单
	output = tool.Invoke(map[string]any{"diag_signal_id": signal.SignalID, "category": "skill", "skill_key": "不存在"})
	assert.Contains(t, output.Content, "skill_key 不在本次轨迹的 Skill 清单中")
	// 成功
	output = tool.Invoke(map[string]any{"diag_signal_id": signal.SignalID, "category": "skill", "skill_key": "xlsx读取", "relation": "caused_by_skill"})
	assert.Contains(t, output.Content, `"status":"recorded"`)
	// 同类重复 → updated
	output = tool.Invoke(map[string]any{"diag_signal_id": signal.SignalID, "category": "skill", "skill_key": "xlsx读取"})
	assert.Contains(t, output.Content, `"status":"updated"`)
	// 非法 relation
	output = tool.Invoke(map[string]any{"diag_signal_id": signal.SignalID, "category": "experience", "relation": "bad"})
	assert.Contains(t, output.Content, "relation must be uses_skill or caused_by_skill")
	// experience 成功（不给 key；experience 首标 → recorded）
	output = tool.Invoke(map[string]any{"diag_signal_id": signal.SignalID, "category": "experience"})
	assert.Contains(t, output.Content, `"status":"recorded"`)
}

// TestTools_SubmitSkillEvolution_未标记拒绝 测试提案前置条件（tools.py:689）。
func TestTools_SubmitSkillEvolution_未标记拒绝(t *testing.T) {
	runtime := newTestRuntime()
	runtime.SetSkillInventory([]*SkillUsage{{SkillKey: "xlsx读取"}})
	context := &attributionToolContext{runtime: runtime, signalIDs: map[string]bool{}}
	tool := submitSkillEvolutionTool(context)
	output := tool.Invoke(map[string]any{"skill_name_or_filename": "不在清单", "md_string": "m"})
	assert.Contains(t, output.Content, "skill 不在本次轨迹的 Skill 清单中")
	output = tool.Invoke(map[string]any{"skill_name_or_filename": "xlsx读取", "md_string": "m"})
	assert.Contains(t, output.Content, "no signal is marked for this skill")
	// 非法 confidence
	output = tool.Invoke(map[string]any{"skill_name_or_filename": "xlsx读取", "md_string": "m", "confidence": 1.5})
	assert.Equal(t, "confidence must be a number within [0, 1]", output.Error)
	// 标记+成因后成功
	signal := DiagnosticSignalCreate("错误", SignalSourceKeywordTool, nil, nil, nil, nil, nil, nil, nil, nil)
	runtime.marks[signal.SignalID] = map[string]SignalMark{MarkCategorySkill: {Category: MarkCategorySkill, SkillKey: strPtr("xlsx读取")}}
	output = tool.Invoke(map[string]any{"skill_name_or_filename": "xlsx读取", "md_string": "m", "confidence": 0.8})
	assert.Contains(t, output.Content, `"status":"recorded"`)
	assert.Equal(t, 0.8, runtime.skillEvolutions["xlsx读取"]["confidence"])
}

// TestTools_SubmitExperienceEvolution_未标记拒绝 测试经验判定前置（tools.py:757）。
func TestTools_SubmitExperienceEvolution_未标记拒绝(t *testing.T) {
	runtime := newTestRuntime()
	context := &attributionToolContext{runtime: runtime, signalIDs: map[string]bool{}}
	tool := submitExperienceEvolutionTool(context)
	output := tool.Invoke(map[string]any{"outcome": "fail", "suggestions": []any{"提示1"}})
	assert.Contains(t, output.Content, "no signal is marked experience")
	// 非法 outcome
	output = tool.Invoke(map[string]any{"outcome": "bad"})
	assert.Equal(t, "outcome must be one of: success, partial, fail", output.Error)
	// 非列表 suggestions
	output = tool.Invoke(map[string]any{"outcome": "fail", "suggestions": "x"})
	assert.Equal(t, "suggestions must be a list of strings", output.Error)
	// 标记后成功
	signal := DiagnosticSignalCreate("追问", SignalSourceUser, nil, nil, nil, nil, nil, nil, nil, nil)
	runtime.marks[signal.SignalID] = map[string]SignalMark{MarkCategoryExperience: {Category: MarkCategoryExperience}}
	output = tool.Invoke(map[string]any{"outcome": "fail", "suggestions": []any{"提示1", " "}})
	assert.Contains(t, output.Content, `"status":"recorded"`)
	assert.Equal(t, []string{"提示1"}, runtime.experienceEvolution["suggestions"], "空串剔除")
}

// TestTools_CheckAttributionComplete 测试收口校验贯通（tools.py:845）。
func TestTools_CheckAttributionComplete(t *testing.T) {
	runtime := newTestRuntime()
	signal := DiagnosticSignalCreate("错误", SignalSourceKeywordTool, nil, nil, nil, nil, nil, nil, nil, nil)
	context := &attributionToolContext{
		runtime:   runtime,
		signals:   map[string]*DiagnosticSignal{signal.SignalID: signal},
		signalIDs: map[string]bool{signal.SignalID: true},
	}
	tool := checkAttributionCompleteTool(context)
	output := tool.Invoke(map[string]any{})
	assert.Contains(t, output.Content, `"all_done":false`)
	// 标无效 + 总结 → 收口
	runtime.MarkSignalInvalid(signal.SignalID)
	runtime.RecordTrajectorySummary("总结")
	output = tool.Invoke(map[string]any{})
	assert.Contains(t, output.Content, `"all_done":true`)
}

// TestTools_BuildAttributionTools_十五件 测试工具全集闭集（tools.py:872）。
func TestTools_BuildAttributionTools_十五件(t *testing.T) {
	tools := BuildAttributionTools(newTestRuntime(), nil)
	require.Len(t, tools, 15)
	names := make([]string, 0)
	for _, tool := range tools {
		names = append(names, tool.ToolName)
		assert.Equal(t, ToolIDPrefix+"."+tool.ToolName, tool.ToolID)
	}
	assert.Equal(t, []string{
		"keyword_reg", "view_trajectory", "view_partial_trajectory", "view_node_detail", "view_node_field",
		"submit_reward_failure", "submit_skill_evolution_cause", "submit_experience_cause",
		"mark_signal_topic", "mark_signal_invalid", "submit_skill_evolution", "submit_experience_evolution",
		"submit_artifact_improvement", "submit_trajectory_summary", "check_attribution_complete",
	}, names)
	summaryTools := BuildSummaryTools(newTestRuntime())
	require.Len(t, summaryTools, 6)
}

// TestTools_SubmitArtifactImprovement_义务位 测试无交付物时拒绝（tools.py:649）。
func TestTools_SubmitArtifactImprovement_义务位(t *testing.T) {
	runtime := newTestRuntime()
	context := &attributionToolContext{runtime: runtime, signalIDs: map[string]bool{}}
	tool := submitArtifactImprovementTool(context)
	output := tool.Invoke(map[string]any{"md_string": "改进"})
	assert.True(t, output.Success, "默认必须提交 → 接受")
	runtime.SetArtifactImprovementRequired(false)
	output = tool.Invoke(map[string]any{"md_string": "改进"})
	assert.Contains(t, output.Content, "本次没有评估交付物")
}

// TestRenderPartialView_范围与方向 测试两端顺序无关与缺失节点（tools.py:918）。
func TestRenderPartialView_范围与方向(t *testing.T) {
	nodes := []*TrajectoryNode{
		{NodeID: "s:0", Role: "user", Content: strPtr("一")},
		{NodeID: "s:1", Role: "tool", Content: strPtr("二")},
		{NodeID: "s:2", Role: "assistant", Content: strPtr("三")},
	}
	view := RenderPartialView(nodes, "s:2", "s:0", "zh")
	assert.Equal(t, 3, view["node_count"], "两端倒序也应覆盖全段")
	missing := RenderPartialView(nodes, "s:0", "s:9", "zh")
	assert.Contains(t, missing["error"], "s:9")
}
