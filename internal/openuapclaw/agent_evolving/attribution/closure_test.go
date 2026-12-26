package attribution

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeCompletionRuntime 收口判定的测试桩（closure.go CompletionRuntime）。
type fakeCompletionRuntime struct {
	rewardAttributions     map[string][]map[string]any
	skillAttributions      map[string][]map[string]any
	experienceAttributions map[string][]map[string]any
	marks                  map[string]map[string]SignalMark
	invalidSignals         map[string]bool
	skillEvolutions        map[string]map[string]any
	experienceEvolution    map[string]any
	trajectorySummary      string
}

func (f *fakeCompletionRuntime) RewardAttributions() map[string][]map[string]any {
	return f.rewardAttributions
}
func (f *fakeCompletionRuntime) SkillAttributions() map[string][]map[string]any {
	return f.skillAttributions
}
func (f *fakeCompletionRuntime) ExperienceAttributions() map[string][]map[string]any {
	return f.experienceAttributions
}
func (f *fakeCompletionRuntime) Marks() map[string]map[string]SignalMark    { return f.marks }
func (f *fakeCompletionRuntime) InvalidSignals() map[string]bool            { return f.invalidSignals }
func (f *fakeCompletionRuntime) SkillEvolutions() map[string]map[string]any { return f.skillEvolutions }
func (f *fakeCompletionRuntime) ExperienceEvolution() map[string]any        { return f.experienceEvolution }
func (f *fakeCompletionRuntime) TrajectorySummary() string                  { return f.trajectorySummary }

// TestCompletionState_全空全收口 测试无信号、无标记时全部组为空且 all_done 为真。
func TestCompletionState_全空全收口(t *testing.T) {
	runtime := &fakeCompletionRuntime{trajectorySummary: "总结"}
	state := CompletionState(runtime, nil, true, true)
	require.True(t, state["all_done"].(bool))
	assert.Empty(t, state["pending_reward_signal_ids"])
	assert.Empty(t, state["pending_skill_cause_signal_ids"])
	assert.Empty(t, state["pending_experience_cause_signal_ids"])
	assert.Empty(t, state["missing_skill_globals"])
	assert.False(t, state["missing_experience_evolution"].(bool))
	assert.False(t, state["missing_trajectory_summary"].(bool))
}

// TestCompletionState_Reward待收口 测试 reward 来源信号未写台账时进入 pending。
func TestCompletionState_Reward待收口(t *testing.T) {
	signal := DiagnosticSignalCreate("评语", SignalSourceReward, nil, nil, nil, nil, nil, nil, nil, nil)
	runtime := &fakeCompletionRuntime{}
	state := CompletionState(runtime, []*DiagnosticSignal{signal}, false, false)
	require.False(t, state["all_done"].(bool))
	assert.Equal(t, []string{signal.SignalID}, state["pending_reward_signal_ids"])

	// 写入台账后收口
	runtime.rewardAttributions = map[string][]map[string]any{signal.SignalID: {{"text_md": "x"}}}
	state = CompletionState(runtime, []*DiagnosticSignal{signal}, false, false)
	assert.Empty(t, state["pending_reward_signal_ids"])
}

// TestCompletionState_Skill义务链 测试标记→成因→全局提案三层待办与开关关闭豁免。
func TestCompletionState_Skill义务链(t *testing.T) {
	signal := DiagnosticSignalCreate("错误", SignalSourceKeywordTool, nil, nil, nil, nil, nil, nil, nil, nil)
	skillKey := "xlsx读取"
	runtime := &fakeCompletionRuntime{
		marks: map[string]map[string]SignalMark{
			signal.SignalID: {MarkCategorySkill: {Category: MarkCategorySkill, SkillKey: &skillKey, Source: "agent"}},
		},
	}
	// 开关关闭：skill 组无义务
	state := CompletionState(runtime, []*DiagnosticSignal{signal}, false, true)
	assert.Empty(t, state["pending_skill_cause_signal_ids"])
	assert.Empty(t, state["missing_skill_globals"])

	// 开关开启：成因与全局提案双待办
	state = CompletionState(runtime, []*DiagnosticSignal{signal}, true, true)
	assert.Equal(t, []string{signal.SignalID}, state["pending_skill_cause_signal_ids"])
	assert.Equal(t, []string{skillKey}, state["missing_skill_globals"])

	// 成因写入后仅剩全局提案待办
	runtime.skillAttributions = map[string][]map[string]any{signal.SignalID: {{"text_md": "权限"}}}
	state = CompletionState(runtime, []*DiagnosticSignal{signal}, true, true)
	assert.Empty(t, state["pending_skill_cause_signal_ids"])
	assert.Equal(t, []string{skillKey}, state["missing_skill_globals"])

	// 全局提案写入后全收口（经验/总结均空但无标记义务）
	runtime.skillEvolutions = map[string]map[string]any{skillKey: {"md_string": "x"}}
	runtime.trajectorySummary = "总结"
	state = CompletionState(runtime, []*DiagnosticSignal{signal}, true, true)
	require.True(t, state["all_done"].(bool))
}

// TestCompletionState_Experience义务链 测试经验标记→成因→演化提案义务与缺失判定。
func TestCompletionState_Experience义务链(t *testing.T) {
	signal := DiagnosticSignalCreate("追问", SignalSourceUser, nil, nil, nil, nil, nil, nil, nil, nil)
	runtime := &fakeCompletionRuntime{
		marks: map[string]map[string]SignalMark{
			signal.SignalID: {MarkCategoryExperience: {Category: MarkCategoryExperience, Source: "agent"}},
		},
	}
	state := CompletionState(runtime, []*DiagnosticSignal{signal}, false, true)
	assert.Equal(t, []string{signal.SignalID}, state["pending_experience_cause_signal_ids"])
	assert.True(t, state["missing_experience_evolution"].(bool))

	// 成因与演化提案写入后收口
	runtime.experienceAttributions = map[string][]map[string]any{signal.SignalID: {{"text_md": "y"}}}
	runtime.experienceEvolution = map[string]any{"outcome": "fail"}
	runtime.trajectorySummary = "总结"
	state = CompletionState(runtime, []*DiagnosticSignal{signal}, false, true)
	require.True(t, state["all_done"].(bool))
}

// TestCompletionState_无效信号豁免 测试判无效信号不再产生任何待办。
func TestCompletionState_无效信号豁免(t *testing.T) {
	rewardSignal := DiagnosticSignalCreate("评语", SignalSourceReward, nil, nil, nil, nil, nil, nil, nil, nil)
	skillSignal := DiagnosticSignalCreate("错误", SignalSourceKeywordTool, nil, nil, nil, nil, nil, nil, nil, nil)
	skillKey := "k"
	runtime := &fakeCompletionRuntime{
		marks: map[string]map[string]SignalMark{
			skillSignal.SignalID: {MarkCategorySkill: {Category: MarkCategorySkill, SkillKey: &skillKey}},
		},
		invalidSignals:    map[string]bool{rewardSignal.SignalID: true, skillSignal.SignalID: true},
		trajectorySummary: "总结",
	}
	state := CompletionState(runtime, []*DiagnosticSignal{rewardSignal, skillSignal}, true, true)
	require.True(t, state["all_done"].(bool))
}
