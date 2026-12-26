package attribution

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
)

// TestRuntimeAccessorCoverage NodeBackedRuntime 访问器与 record 闭集
// （run.py:60-203 台账语义）。
func TestRuntimeAccessorCoverage(t *testing.T) {
	runtime := NewNodeBackedRuntime(map[string][]*TrajectoryNode{
		"coder": {
			{NodeID: "coder:0", Role: "user", Kind: "main_agent", Content: strPtr("用户请求内容"), StartTsNs: 1},
			{NodeID: "coder:1", Role: "assistant", Kind: "main_agent", Content: strPtr("助手答复"), StartTsNs: 2,
				ToolCalls: []map[string]any{{"name": "bash", "arguments": map[string]any{"command": "ls /x"}}}},
		},
	}, "zh")
	_ = runtime.SearchKeyword("用户")
	_ = runtime.RenderTrajectory("coder")
	_ = runtime.RenderPartialTrajectory("coder:0", "coder:1")
	_ = runtime.RenderNodeDetail("coder:1")
	_ = runtime.RenderNodeField("coder:1", "content", 0, 10)
	runtime.SetUserRequests([]*TrajectoryNode{{NodeID: "coder:0", Content: strPtr("用户请求内容")}})
	assert.NotEmpty(t, runtime.Subjects())
	assert.NotNil(t, runtime.RewardAttributions())
	assert.NotNil(t, runtime.SkillAttributions())
	assert.NotNil(t, runtime.ExperienceAttributions())
	assert.NotNil(t, runtime.Marks())
	assert.NotNil(t, runtime.InvalidSignals())
	assert.NotNil(t, runtime.SkillEvolutions())
	assert.Nil(t, runtime.ExperienceEvolution())
	assert.Empty(t, runtime.TrajectorySummary())
	runtime.OnProgress()

	// record 全闭集
	assert.Contains(t, runtime.RecordRewardFailure("s1", []map[string]any{{"step": "a"}}), "recorded")
	assert.Contains(t, runtime.RecordSkillCause("s1", []map[string]any{{"step": "b"}}), "recorded")
	assert.Contains(t, runtime.RecordExperienceCause("s1", []map[string]any{{"step": "c"}}), "recorded")
	assert.Contains(t, runtime.RecordArtifactImprovement("改进建议"), "recorded")
	assert.Contains(t, runtime.RecordSkillEvolution("skill", "md", 0.7), "recorded")
	runtime.SetSkillInventory([]*SkillUsage{{SkillKey: "skill", Kind: "tool", FirstNodeID: "coder:1"}})
	assert.Equal(t, map[string]bool{"skill": true}, runtime.SkillKeys())
	assert.Len(t, runtime.SkillUsages(), 1)
	assert.Contains(t, runtime.RecordExperienceEvolution("fail", []string{"建议"}), "recorded")
	assert.Contains(t, runtime.RecordTrajectorySummary("总结"), "recorded")
	assert.Len(t, runtime.RewardAttributions()["s1"], 1)
	assert.Len(t, runtime.SkillAttributions()["s1"], 1)
	assert.Len(t, runtime.ExperienceAttributions()["s1"], 1)
	assert.NotNil(t, runtime.ArtifactImprovement())
	// ToDict 面
	signal := DiagnosticSignalCreate("text", SignalSourceKeywordTool, strPtrOrNil(TierWeak), nil, nil, nil, nil, nil, nil, nil)
	assert.NotEmpty(t, signal.ToDict())
	overall := &RewardOverall{TotalScore: 3, Comment: "ok"}
	dimension := &RewardDimension{Category: "content", Score: 2.5}
	assert.NotEmpty(t, dimension)
	assert.NotEmpty(t, overall.ToDict())
}

// TestRailsPriorityCoverage 双 rail 的优先级与调用点（agent.py:73/175）。
func TestRailsPriorityCoverage(t *testing.T) {
	budget, err := NewContextBudgetRail(nil, "attribution")
	require.NoError(t, err)
	assert.Equal(t, contextBudgetRailPriority, budget.Priority())
	cbc := &interfaces.AgentCallbackContext{}
	cbc.SetInputs(&interfaces.ModelCallInputs{})
	require.NoError(t, budget.BeforeModelCall(context.Background(), cbc))
	require.NoError(t, budget.AfterModelCall(context.Background(), cbc))
	assert.Equal(t, 0, budget.Spent)

	status := NewLlmStatusRail(&recordingSink{}, "task_parse", "agent", "model", []int{0})
	assert.Equal(t, llmStatusRailPriority, status.Priority())
	require.NoError(t, status.BeforeModelCall(context.Background(), cbc))
	require.NoError(t, status.AfterModelCall(context.Background(), cbc))

	// 带用量响应走 token 计数
	withUsage := &interfaces.AgentCallbackContext{}
	withUsage.SetInputs(&interfaces.ModelCallInputs{Response: &llmschema.AssistantMessage{
		UsageMetadata: &llmschema.UsageMetadata{InputTokens: 3, OutputTokens: 5, TotalTokens: 8},
	}})
	budget2, err := NewContextBudgetRail(intPtr(100), "test")
	require.NoError(t, err)
	require.NoError(t, budget2.AfterModelCall(context.Background(), withUsage))
	assert.Equal(t, 8, budget2.Spent)
}

func intPtr(value int) *int { return &value }

type recordingSink struct{ events int }

func (s *recordingSink) Report(event *LlmRequestEvent) { s.events++ }

var _ = strings.TrimSpace

// TestSmallClosureCoverage 零散小函数补测（node/tool/reward 辅助面）。
func TestSmallClosureCoverage(t *testing.T) {
	// briefToolCall / firstFileArg / toString（nodes.go）
	node := &TrajectoryNode{ToolCalls: []map[string]any{{"name": "bash", "arguments": map[string]any{"command": "ls /x"}}}}
	assert.Contains(t, briefToolCall(node), "bash")
	assert.Equal(t, "/x/a.md", firstFileArg(map[string]any{"arguments": map[string]any{"path": "/x/a.md"}}))
	assert.Equal(t, "x", toString("x"))
	assert.Equal(t, "True", toString(true))
	assert.Equal(t, "", toString(nil))

	// pendingOf（run.py:534）：未收口信号并集
	runtime := NewNodeBackedRuntime(goldenPool(), "zh")
	signal := DiagnosticSignalCreate("待收口", SignalSourceReward, strPtrOrNil(TierWeak), nil, nil, nil, nil, nil, nil, nil)
	// reward 源信号未提交 reward_failure 归因 → pending 非空（run.py:534）
	pending := pendingOf(runtime, []*DiagnosticSignal{signal}, false, false)
	assert.Len(t, pending, 1, "reward 信号未归因应入 pending")
	runtime.RecordRewardFailure(signal.SignalID, []map[string]any{{"step_ref": "main:1"}})
	assert.Empty(t, pendingOf(runtime, []*DiagnosticSignal{signal}, false, false), "归因后收口")

	// TaskParseError.Error（task_parse.py:1070）
	parseErr := &TaskParseError{ErrorType: "incomplete_task", Message: "未完整"}
	assert.Contains(t, parseErr.Error(), "未完整", "Error() 含 message（task_parse.py:1070 形状）")

	// RewardSubmitRail（reward_agent.py 提交门）：submit_reward 工具提交后 rail 收口
	gate := NewSubmitGate()
	rail := NewRewardSubmitRail(gate)
	assert.Equal(t, 900, rail.Priority())
	assert.False(t, gate.Submitted())

	// attributionCompletedFailed / summaryFailure 路径
	rt := NewNodeBackedRuntime(goldenPool(), "zh")
	outcome := attributionCompletedFailed(rt, "zh", nil, &fakeRunner{spent: 42})
	assert.Equal(t, OutcomeFailed, outcome.Status)
	require.NotNil(t, outcome.FailureKind)
	assert.Equal(t, FailureKindTokensExceeded, *outcome.FailureKind)
	assert.Equal(t, 42, outcome.TokenUsage["attribution"])
	sumFail := summaryFailure(rt, "zh", assert.AnError, true)
	assert.Equal(t, OutcomeFailed, sumFail.Status)
	assert.True(t, sumFail.WakeAttempted)
	assert.NotNil(t, sumFail.ErrorDetail)
	assert.NotNil(t, sumFail.TrajectorySummary)
}

// TestWindowsRuleCoverage Windows cmd/PowerShell 路径规则（task_parse.py:446-503）。
func TestWindowsRuleCoverage(t *testing.T) {
	// cmdPaths：copy / fsutil / md
	assert.NotEmpty(t, cmdPaths("copy /y C:\\src.txt C:\\dst.txt"))
	assert.NotEmpty(t, cmdPaths("fsutil file createnew C:\\big.bin 1024"))
	// psAppendPaths：Add-Content
	assert.NotEmpty(t, psAppendPaths("Add-Content -Path C:\\log.txt -Value x"))
	// psCreatePaths：Set-Content / Out-File
	assert.NotEmpty(t, psCreatePaths("Set-Content -Path C:\\out.txt -Value x"))
	assert.NotEmpty(t, psCreatePaths("Get-Process | Out-File C:\\p.txt"))

	// DeliveryRound.delivers：答复字符数达标（task_parse.py:1130）
	whole := map[string][]*TrajectoryNode{
		"main": {
			{NodeID: "main:0", Kind: "main_agent", Role: "user", StartTsNs: 1},
			{NodeID: "main:1", Kind: "main_agent", Role: "assistant", Content: strPtr(strings.Repeat("答", shortReplyChars)), StartTsNs: 2},
		},
	}
	round := &DeliveryRound{Start: whole["main"][0], whole: whole}
	assert.True(t, round.delivers(), "足长答复视为交付")

	// SubjectRef.ToDict / RewardSubmitRail.AfterToolCall
	ref := &SubjectRef{ID: "main", DisplayName: "main", Kind: "main_agent"}
	assert.Equal(t, "main", ref.ToDict()["id"])
	gate := NewSubmitGate()
	gate.Mark()
	rail := NewRewardSubmitRail(gate)
	cbc := &interfaces.AgentCallbackContext{}
	cbc.SetInputs(&interfaces.ModelCallInputs{})
	require.NoError(t, rail.AfterToolCall(context.Background(), cbc))
	runtime := NewNodeBackedRuntime(goldenPool(), "zh")
	runtime.OnProgress()
	assert.NotEmpty(t, runtime.Subjects()[0].ToDict())
}
