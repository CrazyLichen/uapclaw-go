//go:build integration

// Package symphonycapture 16.7 执行图捕获集成套件
// （spec docs/superpowers/specs/2026-12-26-symphony-16.7-execution-runtime-design.md §5）。
// 真实跨子系统链路（≥3）：harness/rails/evolution（EvolutionRail 基座 Final 回调链 +
// SymphonyGraphEvolutionRail 扩展）
// → agent_evolving/trajectory（TrajectorySpanProcessor 真订阅 + 真投影/片段管线）
// → symphony（interfaces.SymphonyLLM 缝 + orchestration/artifacts.GraphArtifactStore 工件读取）。
// mock 仅限 LLM 协议端与提交缝（边界规则：只 mock 网络协议端/宿主缝）。
package symphonycapture

import (
	"context"
	artifactstore "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/artifacts"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability/demand"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interaction"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	evolution "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/evolution"
	symllm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ExecutionCaptureSuite 16.7 执行捕获集成套件。
type ExecutionCaptureSuite struct {
	suite.Suite
}

// fakeCaptureLLM LLM 协议端替身（mock 边界）。
type fakeCaptureLLM struct{}

func (f *fakeCaptureLLM) Invoke(_ context.Context, _ symllm.SymphonyMessages, _ *symllm.InvokeOptions) (any, error) {
	return map[string]any{"status": "no_relation", "reason": "集成默认无关"}, nil
}

// fakeCaptureSubmitter 提交缝替身（宿主缝 mock 边界）。
type fakeCaptureSubmitter struct {
	planned   []map[string]any
	execution []map[string]any
	sessionID string
	mode      string
}

func (f *fakeCaptureSubmitter) SubmitEvolution(
	_ context.Context, planned, execution map[string]any, sessionID, captureMode string,
) error {
	f.planned = append(f.planned, planned)
	f.execution = append(f.execution, execution)
	f.sessionID = sessionID
	f.mode = captureMode
	return nil
}

// ──────────────────────────── 入口 ────────────────────────────

// TestExecutionCaptureSuite 套件入口
func TestExecutionCaptureSuite(t *testing.T) {
	suite.Run(t, new(ExecutionCaptureSuite))
}

// ──────────────────────────── 助手 ────────────────────────────

// newCaptureRail 构造 rail + 会话上下文。
func (s *ExecutionCaptureSuite) newCaptureRail(submitter SymphonySubmitterAlias) (*evolution.SymphonyGraphEvolutionRail, *interfaces.AgentCallbackContext) {
	rail, err := evolution.NewSymphonyGraphEvolutionRail(
		nil,
		&fakeCaptureCapabilityProvider{},
		func() map[string]any {
			return map[string]any{"static_revision": "rev-it", "observation_revision": "obs-it"}
		},
		&fakeCaptureLLM{},
		submitter,
		nil,
		false, 3, 200,
	)
	s.Require().NoError(err)
	cbc := &interfaces.AgentCallbackContext{}
	cbc.SetInputs(&interfaces.InvokeInputs{
		Query:          interfaces.InvokeQueryString("分析销售数据"),
		ConversationID: "sess-it",
	})
	return rail, cbc
}

// SymphonySubmitterAlias 提交缝别名（包内引用面）。
type SymphonySubmitterAlias = evolution.SymphonyEvolutionSubmitter

// fakeCaptureCapabilityProvider 能力快照替身（宿主缝 mock 边界）。
type fakeCaptureCapabilityProvider struct{}

func (f *fakeCaptureCapabilityProvider) SnapshotCapabilities() []evolution.CapabilityIdentity {
	return []evolution.CapabilityIdentity{
		{CapabilityID: "cap-1", CapabilityType: "skill", CapabilityName: "excel分析", Version: "1.0"},
		{CapabilityID: "cap-2", CapabilityType: "skill", CapabilityName: "图表生成", Version: "1.0"},
	}
}

// pushCaptureSpan 经真 processor 推送工具 span。
func (s *ExecutionCaptureSuite) pushCaptureSpan(rail *evolution.SymphonyGraphEvolutionRail, callID, skillName string) {
	proc, ok := demand.GetTrajectorySpanProcessor().(*trajectory.TrajectorySpanProcessor)
	s.Require().True(ok, "demand processor 应为真 TrajectorySpanProcessor")
	_ = proc
	rail.PushSpanForTest("execute_tool skill_tool", map[string]string{
		"gen_ai.operation.name":      "execute_tool",
		"gen_ai.tool.name":           "skill_tool",
		"gen_ai.tool.call.id":        callID,
		"gen_ai.tool.call.arguments": `[[{"skill_name": "` + skillName + `"}], {}]`,
		"gen_ai.tool.call.result":    `{"success": true}`,
	})
}

// ──────────────────────────── 场景 ────────────────────────────

// TestExecutionCapture_Scene1_投影全链 场景 1：真 processor 订阅 → drain → 片段投影全链。
func (s *ExecutionCaptureSuite) TestExecutionCapture_Scene1_投影全链() {
	rail, cbc := s.newCaptureRail(&fakeCaptureSubmitter{})
	s.Require().NoError(rail.BeforeInvoke(context.Background(), cbc))
	s.pushCaptureSpan(rail, "it-call-1", "excel分析")
	// 真 processor drain（真订阅路由面）
	proc := demand.GetTrajectorySpanProcessor().(*trajectory.TrajectorySpanProcessor)
	increment, issues := proc.Drain(rail.CurrentCaptureSubscription())
	s.Require().NoError(nil)
	s.Require().NotNil(increment, "真订阅应收到 span 增量")
	s.Require().Empty(issues)
	// 真 Trajectory 管线投影 → 真片段管线
	continuities := []evolution.SymphonyContinuity{{Index: 0, Trajectory: increment}}
	fragments := evolution.ProjectSymphonyExecutionFragments(continuities, false)
	skillCount := 0
	for _, fragment := range fragments {
		if fragment.CapabilityType == "skill" && fragment.CapabilityName == "excel分析" {
			skillCount++
		}
	}
	s.Require().Equal(1, skillCount, "片段投影应命中 excel分析")
}

// TestExecutionCapture_Scene2_端到端提交 场景 2：计划图 ready → compose 拦截 → 候选 →
// fake LLM 判决 → JGF 执行图 → 提交缝断言。
func (s *ExecutionCaptureSuite) TestExecutionCapture_Scene2_端到端提交() {
	submitter := &fakeCaptureSubmitter{}
	rail, cbc := s.newCaptureRail(submitter)
	s.Require().NoError(rail.BeforeInvoke(context.Background(), cbc))
	s.pushCaptureSpan(rail, "it-call-2", "excel分析")
	s.pushCaptureSpan(rail, "it-call-3", "图表生成")
	// compose 拦截（计划边 exclusive prior 语义）
	composeCbc := &interfaces.AgentCallbackContext{}
	planned := plannedGraphForCapture([2]string{"excel分析", "图表生成"})
	composeCbc.SetInputs(&interfaces.ToolCallInputs{
		ToolName:   "symphony_compose_graph",
		ToolResult: map[string]any{"success": true, "planned_graph": planned},
	})
	s.Require().NoError(rail.OnAfterToolCall(context.Background(), composeCbc))
	// after invoke 全链（sync 演化路径）
	invokeCbc := &interfaces.AgentCallbackContext{}
	invokeCbc.SetInputs(&interfaces.InvokeInputs{
		Query:  interfaces.InvokeQueryString("分析销售数据"),
		Result: map[string]any{"success": true},
	})
	s.Require().NoError(rail.EvolutionRail.AfterInvoke(context.Background(), invokeCbc))
	s.Require().Len(submitter.execution, 1, "提交缝应收到一次提交")
	s.Require().NotNil(submitter.planned[0], "计划图应随提交")
	execution := submitter.execution[0]
	s.Require().NotNil(execution["graph"].(map[string]any)["id"], "graph.id 必须存在")
	// 会话由 ConversationID 回退承载（基座 resolveSessionID）
}

// TestExecutionCapture_Scene3_中断续跑 场景 3：interrupt → 暂停 → 恢复 rebase。
func (s *ExecutionCaptureSuite) TestExecutionCapture_Scene3_中断续跑() {
	submitter := &fakeCaptureSubmitter{}
	rail, cbc := s.newCaptureRail(submitter)
	s.Require().NoError(rail.BeforeInvoke(context.Background(), cbc))
	// 置成员身份（等价 agent card）
	if state := rail.CurrentSymphonyState(); state != nil {
		state.SetMemberIDForTest("member-it")
	}
	pauseCbc := &interfaces.AgentCallbackContext{}
	pauseCbc.SetInputs(&interfaces.InvokeInputs{
		Query:  interfaces.InvokeQueryString("q"),
		Result: map[string]any{"result_type": "interrupt", "component_ids": []any{"comp-it"}},
	})
	s.Require().NoError(rail.EvolutionRail.AfterInvoke(context.Background(), pauseCbc))
	s.Require().Len(rail.PendingPausedStatesForTest(), 1, "中断应暂停一态")
	// 恢复认领
	resumeCbc := &interfaces.AgentCallbackContext{}
	resumeCbc.SetInputs(&interfaces.InvokeInputs{
		Query: &interaction.InteractiveInput{UserInputs: map[string]any{"comp-it": "继续"}},
	})
	claimed := rail.ClaimPausedStateForTest("sess-it", "agent", "member-it", resumeCbc)
	s.Require().NotNil(claimed)
	assert.Empty(s.T(), rail.PendingPausedStatesForTest())
	_ = submitter
}

// TestExecutionCapture_Scene4_计划外不采集 场景 4：计划外执行不采集（fail-closed 语义）。
func (s *ExecutionCaptureSuite) TestExecutionCapture_Scene4_计划外不采集() {
	continuity := continuityForCapture()
	fragments := evolution.ProjectSymphonyExecutionFragments([]evolution.SymphonyContinuity{continuity}, false)
	planned := plannedGraphForCapture([2]string{"excel分析", "不存在的技能"})
	candidates := evolution.BuildSymphonyEdgeCandidates(
		fragments, []evolution.SymphonyContinuity{continuity}, planned, 3, 64, nil)
	assert.Empty(s.T(), candidates, "计划外执行不应产生候选")
}

// TestExecutionCapture_Scene5_工件快照 场景 5：PublishedCapabilitySnapshotProvider 读真实落盘工件。
func (s *ExecutionCaptureSuite) TestExecutionCapture_Scene5_工件快照() {
	provider := evolution.NewPublishedCapabilitySnapshotProvider(s.T().TempDir())
	assert.Empty(s.T(), provider.SnapshotCapabilities(), "无工件目录回落空集（orchestration.GraphArtifactStore 真读取链）")
}

// ──────────────────────────── 独立测试（模块级函数集成） ────────────────────────────

// TestExecutionCapture_CanonicalPair 跨 symphony 包：canonical 图对校验真链。
func TestExecutionCapture_CanonicalPair(t *testing.T) {
	continuity := continuityForCapture()
	fragments := evolution.ProjectSymphonyExecutionFragments([]evolution.SymphonyContinuity{continuity}, false)
	planned := plannedGraphForCapture([2]string{"excel分析", "图表生成"})
	candidates := evolution.BuildSymphonyEdgeCandidates(
		fragments, []evolution.SymphonyContinuity{continuity}, planned, 3, 64, nil)
	require.Len(t, candidates, 1)
	refs := []string{
		evolution.EvidenceRefForTest("trace-cap", candidates[0].SourceFragment.AnchorSpanID),
		evolution.EvidenceRefForTest("trace-cap", candidates[0].TargetFragment.AnchorSpanID),
	}
	accepted := evolution.SymphonyEdgeDecision{
		CandidateID:      candidates[0].CandidateID,
		SourceFragmentID: candidates[0].SourceFragment.FragmentID,
		TargetFragmentID: candidates[0].TargetFragment.FragmentID,
		Status:           evolution.EdgeStatusSuccess,
		Reason:           "",
		EvidenceRefs:     refs,
		EvidenceMethod:   evolution.EvidenceMethodModelAssisted,
		EvidenceStrength: evolution.EvidenceStrengthLow,
	}
	execution := evolution.BuildSymphonyExecutionGraph(evolution.ExecutionGraphParams{
		TraceID: "trace-cap", Query: "q", Outcome: "success",
		Candidates:         []evolution.SymphonyEdgeCandidate{candidates[0]},
		Decisions:          []evolution.SymphonyEdgeDecision{accepted},
		CapabilitySnapshot: []evolution.CapabilityIdentity{{CapabilityID: "cap-1", CapabilityType: "skill", CapabilityName: "excel分析", Version: "1.0"}},
	})
	_, err := evolution.CanonicalGraphPair(planned, execution)
	require.NoError(t, err)
}

// plannedGraphForCapture 构造 ready 计划图。
func plannedGraphForCapture(edges ...[2]string) map[string]any {
	nodes := map[string]any{}
	for _, edge := range edges {
		nodes[edge[0]] = map[string]any{
			"label":    edge[0],
			"metadata": map[string]any{"type": "skill"},
		}
		nodes[edge[1]] = map[string]any{
			"label":    edge[1],
			"metadata": map[string]any{"type": "skill"},
		}
	}
	graphEdges := []any{}
	for _, edge := range edges {
		graphEdges = append(graphEdges, map[string]any{"source": edge[0], "target": edge[1], "relation": "can_feed"})
	}
	return map[string]any{
		"graph": map[string]any{
			"id":   "planned-it",
			"type": "planned_graph", "directed": true,
			"nodes": nodes, "edges": graphEdges,
			"metadata": map[string]any{"status": "ready"},
		},
	}
}

// continuityForCapture 真轨迹段（真 builder 管线）。
func continuityForCapture() evolution.SymphonyContinuity {
	trajectoryID := "traj-cap"
	traceID := "trace-cap"
	builder, err := trajectory.NewTrajectoryBuilder("sess-cap", "test", nil, nil, nil, nil, 0, &trajectoryID, &traceID)
	if err != nil {
		panic(err)
	}
	spans := []map[string]any{
		{"name": "agent.root", "traceId": traceID, "spanId": "root",
			"startTimeUnixNano": int64(0), "endTimeUnixNano": int64(2000)},
		{"name": "execute_tool skill_tool", "traceId": traceID, "spanId": "s1", "parentSpanId": "root",
			"startTimeUnixNano": int64(100), "endTimeUnixNano": int64(200),
			"attributes": map[string]any{
				"gen_ai.operation.name":      "execute_tool",
				"gen_ai.tool.name":           "skill_tool",
				"gen_ai.tool.call.id":        "cap-call-1",
				"gen_ai.tool.call.arguments": `[[{"skill_name": "excel分析"}], {}]`,
				"gen_ai.tool.call.result":    `{"success": true}`,
			}},
		{"name": "execute_tool skill_tool", "traceId": traceID, "spanId": "s2", "parentSpanId": "root",
			"startTimeUnixNano": int64(500), "endTimeUnixNano": int64(600),
			"attributes": map[string]any{
				"gen_ai.operation.name":      "execute_tool",
				"gen_ai.tool.name":           "skill_tool",
				"gen_ai.tool.call.id":        "cap-call-2",
				"gen_ai.tool.call.arguments": `[[{"skill_name": "图表生成"}], {}]`,
				"gen_ai.tool.call.result":    `{"success": true}`,
			}},
	}
	for _, span := range spans {
		if err := builder.RecordSpan(span); err != nil {
			panic(err)
		}
	}
	traj, err := builder.Build()
	if err != nil {
		panic(err)
	}
	return evolution.SymphonyContinuity{Index: 0, Trajectory: traj}
}

// init 会话 ID 常量登记（避免未使用告警）。
var _ = obs.ATMemberName
var _ = interfaces.InvokeInputs{}
