package attribution

import (
	"context"
	"strings"
	"testing"

	"fmt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	llm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
)

// ──────────────────────────── 测试替身 ────────────────────────────

// fakeRunner 编排面测试替身：每轮触发回调注入 runtime 状态，模拟 agent 行为。
type fakeRunner struct {
	rounds  []string
	runtime AttributionAgentRuntime
	onRound func(runtime AttributionAgentRuntime, prompt string, round int)
	spent   int
	err     error
}

func (f *fakeRunner) RunRound(_ context.Context, prompt string) error {
	f.rounds = append(f.rounds, prompt)
	if f.err != nil {
		return f.err
	}
	if f.onRound != nil && f.runtime != nil {
		f.onRound(f.runtime, prompt, len(f.rounds))
	}
	return nil
}

func (f *fakeRunner) Spent() int     { return f.spent }
func (f *fakeRunner) Exceeded() bool { return false }

// ──────────────────────────── 测试 ────────────────────────────

func goldenPool() map[string][]*TrajectoryNode {
	return map[string][]*TrajectoryNode{
		"main": {
			{NodeID: "main:0", SubagentKey: "main", DisplayName: "main", Kind: "main_agent", Role: "user", Content: strPtr("整理数据"), StartTsNs: 1},
			{NodeID: "main:1", SubagentKey: "main", DisplayName: "main", Kind: "main_agent", Role: "assistant", Content: strPtr("完成"), StartTsNs: 2},
		},
	}
}

// TestRunDiagnosis_全降级矩阵 RunDiagnosis 编排：无交付物 skip reward / reward
// 桩失败回落 / rule 关键词腿（run.py:312 编排 + 降级链）。
func TestRunDiagnosis_全降级矩阵(t *testing.T) {
	taskParse := &TaskParseResult{TaskDescription: "任务", UserRequest: "请求"}

	// ① 无交付物 → reward skipped
	result, diagErr := RunDiagnosis("run1", "zh", goldenPool(), nil, "", taskParse, nil, KeywordModeRule, nil, 0.8, 8, nil, nil, nil)
	require.NoError(t, diagErr)
	require.NotNil(t, result)
	assert.Equal(t, SignalModeRuleJev, result.SignalMode)
	if rewardMeta, ok := result.RunMeta["reward"].(map[string]any); ok {
		assert.Equal(t, "no artifacts", rewardMeta["skipped"])
	}

	// ② 有交付物但引擎 nil → no model injected
	taskParse.MessageArtifacts = [][2]string{{"main:1", "正文"}}
	result, diagErr = RunDiagnosis("run2", "zh", goldenPool(), nil, "", taskParse, nil, KeywordModeRule, nil, 0.8, 8, nil, nil, nil)
	require.NoError(t, diagErr)
	require.NotNil(t, result)
	if rewardMeta, ok := result.RunMeta["reward"].(map[string]any); ok {
		assert.Equal(t, "no model injected", rewardMeta["skipped"])
	}

	// ③ RewardEnabled + 失败引擎 → 失败回落（D-22.10-10 真身失败同语义）
	require.True(t, RewardEnabled())
	failingEngine := failingRewardEngine{}
	result, diagErr = RunDiagnosis("run3", "zh", goldenPool(), nil, "", taskParse, nil, KeywordModeRule, nil, 0.8, 8, failingEngine, stubModelRoute(), nil)
	require.NoError(t, diagErr)
	require.NotNil(t, result)
	assert.Equal(t, SignalModeRuleJev, result.SignalMode)
	if rewardMeta, ok := result.RunMeta["reward"].(map[string]any); ok {
		assert.Equal(t, "reward", rewardMeta["engine"])
		assert.Equal(t, "RewardError", rewardMeta["failed"])
	}

	// ④ 非空用户备注 → uncertain/user 信号追加
	result, diagErr = RunDiagnosis("run4", "zh", goldenPool(), nil, "用户备注内容", taskParse, nil, KeywordModeRule, nil, 0.8, 8, nil, nil, nil)
	require.NoError(t, diagErr)
	require.NotNil(t, result)
	foundUser := false
	for _, signal := range result.Signals {
		if signal.Source == SignalSourceUser {
			foundUser = true
		}
	}
	assert.True(t, foundUser, "用户备注应降级为 user 信号")
}

// failingRewardEngine 测试用恒失败引擎（22.10a 桩删除后的
// 失败语义载体）。
type failingRewardEngine struct{}

// Run 恒失败。
func (failingRewardEngine) Run(task string, artifacts []string, config map[string]any, options map[string]any) (map[string]any, error) {
	return nil, fmt.Errorf("boom")
}

// stubModelRoute 测试路由（RouteFromModel 消费面）。
func stubModelRoute() RewardModelRoute { return stubRoute{} }

type stubRoute struct{}

// RewardRoute route 字段。
func (stubRoute) RewardRoute() (string, string, string, string, map[string]any, *bool, error) {
	return "model", "http://fake", "key", "OpenAI", nil, nil, nil
}

// Build 编译面（agent 路径不触达）。
func (stubRoute) Build() (*llm.Model, error) { return nil, fmt.Errorf("unused") }

// TestKeepUserFeedback 反馈过滤（run.py:432）。
func TestKeepUserFeedback(t *testing.T) {
	feedbackText := strings.Repeat("反馈", 3)
	signals := []*DiagnosticSignal{
		DiagnosticSignalCreate(feedbackText, SignalSourceKeywordUser, strPtrOrNil(TierWeak), nil, nil, nil, nil, nil, nil, nil),
		DiagnosticSignalCreate("工具报错", SignalSourceKeywordTool, strPtrOrNil(TierWeak), nil, nil, nil, nil, nil, nil, nil),
	}
	// feedback 命中的用户信号保留、未命中的剔除（Python: text in texts → keep）。
	kept, dropped := KeepUserFeedback(signals, []string{"其它反馈文本"})
	assert.Equal(t, 1, dropped, "未命中 feedback 的 user 信号应剔除")
	assert.Len(t, kept, 1)
	assert.Equal(t, SignalSourceKeywordTool, kept[0].Source)

	// 命中 feedback → user 信号保留
	kept2, dropped2 := KeepUserFeedback(signals, []string{feedbackText})
	assert.Equal(t, 0, dropped2)
	assert.Len(t, kept2, 2)
}

// TestRunAttribution_成功收口 RunAttribution 编排：零信号 → perfect 全跳过 +
// 确定性兜底总结；有信号 → fake runner 标记+提交 → completed（run.py:567）。
func TestRunAttribution_成功收口(t *testing.T) {
	// ① 零信号（全 perfect）
	signals := []*DiagnosticSignal{
		DiagnosticSignalCreate("perfect 信号", SignalSourceReward, strPtrOrNil(TierPerfect), nil, nil, nil, nil, nil, nil, nil),
	}
	outcome := RunAttribution(context.Background(), nil, goldenPool(), signals, "任务", nil, "zh", false, false, false,
		NewNodeBackedRuntime(goldenPool(), "zh"), "model",
		func(_ string, _ []*AttributionTool) (AttributionAgentRunner, error) {
			return &fakeRunner{}, nil
		})
	require.NotNil(t, outcome)
	assert.Equal(t, OutcomeSuccess, outcome.Status)
	assert.True(t, outcome.Completed)
	assert.Len(t, outcome.SkippedSignalIDs, 1)
	require.NotNil(t, outcome.TrajectorySummary)
	assert.Contains(t, *outcome.TrajectorySummary, summaryFallbacks["zh"]["perfect"])

	// ② 有信号 + fake runner 一轮完成（标记→提交→总结→收口）
	active := []*DiagnosticSignal{
		DiagnosticSignalCreate("工具失败", SignalSourceKeywordTool, strPtrOrNil(TierWeak), nil, nil, nil, nil, nil, nil, nil),
	}
	runtime := NewNodeBackedRuntime(goldenPool(), "zh")
	runner := &fakeRunner{runtime: runtime, onRound: func(rt AttributionAgentRuntime, _ string, round int) {
		r := rt.(*NodeBackedRuntime)
		signal := active[0]
		if r.Marks()[signal.SignalID] == nil {
			r.MarkSignalTopic(signal.SignalID, "experience", nil, nil)
			r.RecordExperienceCause(signal.SignalID, []map[string]any{{"step_ref": "main:1"}})
			r.RecordExperienceEvolution("fail", []string{"建议"})
		}
		r.RecordTrajectorySummary("本轮总结")
	}}
	outcome = RunAttribution(context.Background(), nil, goldenPool(), active, "任务", nil, "zh", false, false, true,
		runtime, "model",
		func(_ string, _ []*AttributionTool) (AttributionAgentRunner, error) {
			return runner, nil
		})
	require.NotNil(t, outcome)
	assert.Equal(t, OutcomeSuccess, outcome.Status)
	assert.True(t, outcome.Completed)
	assert.False(t, outcome.WakeAttempted)
	assert.NotEmpty(t, runner.rounds)
	if tokenUsage, ok := outcome.TokenUsage["attribution"]; ok {
		assert.Equal(t, 0, tokenUsage)
	}

	// ③ runner 错误 → attributionFailure 保部分结果
	failing := &fakeRunner{err: assert.AnError}
	outcome = RunAttribution(context.Background(), nil, goldenPool(), active, "任务", nil, "zh", false, false, false,
		NewNodeBackedRuntime(goldenPool(), "zh"), "model",
		func(_ string, _ []*AttributionTool) (AttributionAgentRunner, error) {
			return failing, nil
		})
	require.NotNil(t, outcome)
	assert.Equal(t, OutcomeFailed, outcome.Status)
	require.NotNil(t, outcome.FailureKind)
	assert.Equal(t, FailureKindError, *outcome.FailureKind)
	require.NotNil(t, outcome.TrajectorySummary, "错误也应带部分结果兜底总结")
}

// TestRunTrajectorySummary_路径 摘要专用运行：一次提交成功 / 二轮兜底。
func TestRunTrajectorySummary_路径(t *testing.T) {
	// ① 一轮提交
	runtime := NewNodeBackedRuntime(goldenPool(), "zh")
	runner := &fakeRunner{runtime: runtime, onRound: func(rt AttributionAgentRuntime, _ string, _ int) {
		rt.(*NodeBackedRuntime).RecordTrajectorySummary("轨迹总结产出")
	}}
	outcome := RunTrajectorySummary(context.Background(), goldenPool(), "zh", runtime, "model", "线索",
		func(_ string) (AttributionAgentRunner, error) { return runner, nil })
	require.NotNil(t, outcome)
	assert.Equal(t, OutcomeSuccess, outcome.Status)
	require.NotNil(t, outcome.TrajectorySummary)
	assert.Equal(t, "轨迹总结产出", *outcome.TrajectorySummary)

	// ② 两轮仍不提交 → failed incomplete + 确定性兜底
	runtime2 := NewNodeBackedRuntime(goldenPool(), "zh")
	outcome = RunTrajectorySummary(context.Background(), goldenPool(), "zh", runtime2, "model", "",
		func(_ string) (AttributionAgentRunner, error) { return &fakeRunner{}, nil })
	require.NotNil(t, outcome)
	assert.Equal(t, OutcomeFailed, outcome.Status)
	assert.True(t, outcome.WakeAttempted)
	assert.Nil(t, outcome.TrajectorySummary, "未提交时 summary 为 nil（Python run.py:919 同行为），上层兜底文案由引擎 summaryOnly 注入")
}

// TestBuildRewardUserPrompt_双语 Reward 用户提示组装（run.py:226）。
func TestBuildRewardUserPrompt_双语(t *testing.T) {
	signals := []*DiagnosticSignal{
		DiagnosticSignalCreate("信号文本", SignalSourceKeywordTool, strPtrOrNil(TierWeak), nil, nil, nil, nil, nil, nil, nil),
	}
	zh := BuildRewardUserPrompt("任务描述", [][2]string{{"main:1", "正文"}}, []string{"/x/a.md"}, signals, "备注", "zh", "请求原文")
	assert.Contains(t, zh, "## 任务描述\n任务描述")
	assert.Contains(t, zh, "## 用户本人的请求（原文，按它评价）\n请求原文")
	assert.Contains(t, zh, "/x/a.md")
	assert.Contains(t, zh, "信号文本")

	en := BuildRewardUserPrompt("Task", [][2]string{{"main:1", "body"}}, nil, signals, "", "en", "")
	assert.Contains(t, en, "## Task Description\nTask")
	assert.Contains(t, en, "(none)", "英文空段占位（Python or '(none)' 同行为）")
	assert.NotContains(t, en, "Reward Overall", "Python build_reward_user_prompt 无 Reward 段（run.py:236）")
}

// TestRewardDiagnosis_reward维度 Reward 维度信号融合（run.py:442）。
func TestRewardDiagnosis_reward维度(t *testing.T) {
	reward := &RewardResult{
		Overall: &RewardOverall{TotalScore: 2, Comment: "一般"},
		Dimensions: []*RewardDimension{{
			Category: "content", Score: 2.5, RelatedSignalIDs: []string{"s1"},
		}},
	}
	runMeta := map[string]any{}
	process := []*DiagnosticSignal{
		DiagnosticSignalCreate("过程信号", SignalSourceKeywordTool, strPtrOrNil(TierWeak), nil, nil, nil, nil, nil, nil, nil),
	}
	result := RewardDiagnosis(reward, process, runMeta, []string{"weak"})
	require.NotNil(t, result)
	assert.Equal(t, SignalModeReward, result.SignalMode)
	require.NotNil(t, result.RewardOverall)
	assert.Equal(t, 2, result.RewardOverall.TotalScore)
	assert.Equal(t, 1, runMeta["process_signals_kept"])
}

// TestRuleJevResult_备注降级 RuleJevResult 空白备注不加信号（run.py:279）。
func TestRuleJevResult_备注降级(t *testing.T) {
	result := RuleJevResult(nil, map[string]any{}, "")
	assert.Empty(t, result.Signals)
	assert.NotContains(t, result.RunMeta, "user_note_signal")
}
