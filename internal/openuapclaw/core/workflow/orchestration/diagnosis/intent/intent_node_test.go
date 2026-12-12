package intent

// 2026-12-06 收窄勘误：组件归属三级漏斗/组件卡/恢复归并整体退役（用户拍板——
// intent 只接收数据，首跑即就绪）。原漏斗/卡/恢复用例随符号删除；
// 本文件保留：会话管线基建、入口校验、特征归集（视觉链）、History 忠实重放。

import (
	"context"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/graph/stream_actor"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/config"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/tracer"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// ──────────────────────────── 测试会话管线 ────────────────────────────

// fakeDiagnosisInnerSession 最小 InnerSession（仿 components/llm testutil 惯例；
// 真实 NodeSession/状态管线经 NewWorkflowVertexSession 构造，非替身）
type fakeDiagnosisInnerSession struct {
	cfg config.SessionConfig
	id  string
}

func (f *fakeDiagnosisInnerSession) Config() config.SessionConfig { return f.cfg }
func (f *fakeDiagnosisInnerSession) State() state.SessionState {
	return state.NewInMemoryWorkflowState()
}
func (f *fakeDiagnosisInnerSession) Tracer() *tracer.Tracer                           { return nil }
func (f *fakeDiagnosisInnerSession) StreamWriterManager() *stream.StreamWriterManager { return nil }
func (f *fakeDiagnosisInnerSession) SessionID() string                                { return f.id }
func (f *fakeDiagnosisInnerSession) Checkpointer() interfaces.Checkpointer            { return nil }
func (f *fakeDiagnosisInnerSession) ActorManager() *stream_actor.ActorManager         { return nil }
func (f *fakeDiagnosisInnerSession) Close() error                                     { return nil }

// newIntentTestSession 构造真实 NodeSessionFacade（经 NewComponentSession 管线）
func newIntentTestSession(t *testing.T) *session.NodeSessionFacade {
	t.Helper()
	parent := &fakeDiagnosisInnerSession{cfg: config.NewSessionConfig(context.Background()), id: "s1"}
	vsess := session.NewWorkflowVertexSession(parent, "intent_node", "IntentNode", false)
	compSess, err := session.NewComponentSession(vsess, false)
	if err != nil {
		t.Fatal(err)
	}
	return compSess
}

// newTestIntentNode 默认配置节点（无视觉——纯规则路径）
func newTestIntentNode(t *testing.T) *IntentNode {
	t.Helper()
	return NewIntentNodeComponent(diagstate.LoadWorkflowConfig(t.TempDir()), nil)
}

// testProblemInput 节点输入契约（inputs 整体即 diagstate.ProblemInput 形态，顶层平铺——
// 用户拍板 2026-11-30 终版：diagnose_problem 工具参数/图编排 io_state 同形态）
func testProblemInput() map[string]any {
	return map[string]any{
		"title":       "收不到消息",
		"description": "发送消息后无任何响应，高峰期必现",
	}
}

// commitNodeState 显式提交节点暂存（生产时序：节点完成引擎 Commit；测试对齐——
// saveState 落暂存层，GetState 只读已提交层）
func commitNodeState(t *testing.T, sess *session.NodeSessionFacade) {
	t.Helper()
	ws, ok := sess.InnerNodeSession().State().(state.WorkflowState)
	if !ok {
		t.Fatalf("state 类型: %T", sess.InnerNodeSession().State())
	}
	ws.CommitCmp()
}

// readNodeState 从 comp state 读回诊断状态（跨节点流转可见路径；Serialize 存
// map 形态，diagstate.FromMap 还原）
func readNodeState(t *testing.T, sess *session.NodeSessionFacade) *diagstate.DiagnosisState {
	t.Helper()
	v, err := sess.GetState(state.StringKey(diagstate.StateKey()))
	if err != nil || v == nil {
		t.Fatalf("节点状态缺失: %v %v", v, err)
	}
	if m, ok := v.(map[string]any); ok {
		if st := diagstate.FromMap(m); st != nil {
			return st
		}
	}
	if st, ok := v.(*diagstate.DiagnosisState); ok {
		return st
	}
	t.Fatalf("状态形态不符: %T", v)
	return nil
}

// ──────────────────────────── 用例 ────────────────────────────

// TestIntentNode_FirstRunReady 首跑即就绪（2026-12-06 收窄）：Symptom 合成、
// 无挂起、返回 diagnosis_state（spec 31.3 收窄勘误）
func TestIntentNode_FirstRunReady(t *testing.T) {
	node := newTestIntentNode(t)
	sess := newIntentTestSession(t)
	res, err := node.Execute(context.Background(), testProblemInput(), sess)
	if err != nil {
		t.Fatalf("首跑不应挂起/报错: %v", err)
	}
	commitNodeState(t, sess)
	st := res["diagnosis_state"].(*diagstate.DiagnosisState)
	if st.Features.Symptom == "" {
		t.Fatalf("Symptom 应合成: %+v", st)
	}
	if !diagstate.IsReady(st) {
		t.Fatalf("收窄后首跑应就绪: %+v", st)
	}
	if st.GuidanceRounds != 0 {
		t.Fatalf("无挂起轮次: %d", st.GuidanceRounds)
	}
	// 状态落 comp state（下游经状态链消费）
	if got := readNodeState(t, sess); got.Features.Symptom != st.Features.Symptom {
		t.Fatalf("状态落盘不符: %+v vs %+v", got, st)
	}
}

// TestIntentNode_MissingProblemInput 缺契约字段报错（零挂起路径仍守入口校验）
func TestIntentNode_MissingProblemInput(t *testing.T) {
	node := newTestIntentNode(t)
	sess := newIntentTestSession(t)
	if _, err := node.Execute(context.Background(), map[string]any{}, sess); err == nil {
		t.Fatal("缺 problem_input 应报错")
	}
}

// TestIntentNode_VisionFeatureCollection 视觉全链：图片附件进 MachineFindings
// （真实 Model.Invoke 链，坏 JSON 走修复链——与组件无关的保留语义）
func TestIntentNode_VisionFeatureCollection(t *testing.T) {
	img := writeTempVisionImage(t, "error.png")
	visionModel := newVisionTestModel(t, func(_ context.Context, _ model_clients.MessagesParam, _ ...model_clients.InvokeOption) (*llmschema.AssistantMessage, error) {
		return llmschema.NewAssistantMessage(`{"error_code": "500", "error_messages": ["timeout",]}`), nil
	})
	node := NewIntentNodeComponent(diagstate.LoadWorkflowConfig(t.TempDir()), NewVisionExtractor(visionModel))
	sess := newIntentTestSession(t)
	inputs := map[string]any{
		"title":       "推送失败",
		"description": "消息推送 500",
		"attachments": []map[string]any{{"kind": "image", "path": img, "filename": "error.png", "mime_type": "image/png"}},
	}
	res, err := node.Execute(context.Background(), inputs, sess)
	if err != nil {
		t.Fatalf("不应报错: %v", err)
	}
	commitNodeState(t, sess)
	final := res["diagnosis_state"].(*diagstate.DiagnosisState)
	if len(final.MachineFindings.ErrorCodes) != 1 || final.MachineFindings.ErrorCodes[0] != "500" {
		t.Fatalf("diagstate.MachineFindings: %+v", final.MachineFindings)
	}
	if len(final.MachineFindings.Sources) != 1 {
		t.Fatalf("provenance: %v", final.MachineFindings.Sources)
	}
}

// TestIntentNode_History不含首问 2026-12-07 用户拍板：History 只放处理记录，
// intent 不再写入首问/附件事件——首问由 AgentNode 首轮 content 承载（聊天
// 模式 content=用户 query 同构），附件 path 由 files JSON 承载。
func TestIntentNode_History不含首问(t *testing.T) {
	node := newTestIntentNode(t)
	sess := newIntentTestSession(t)
	if _, err := node.Execute(context.Background(), testProblemInput(), sess); err != nil {
		t.Fatalf("不应报错: %v", err)
	}
	commitNodeState(t, sess)
	st := readNodeState(t, sess)
	if len(st.History) != 0 {
		t.Fatalf("intent 不应写 History（History 只放处理记录）: %+v", st.History)
	}
	// 首问仍随状态链携带（AgentNode content 消费）
	if !strings.Contains(st.Features.Symptom, "收不到消息") {
		t.Fatalf("Symptom 应含首问原文: %q", st.Features.Symptom)
	}
}
