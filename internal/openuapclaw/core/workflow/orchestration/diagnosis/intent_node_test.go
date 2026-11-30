package diagnosis

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/graph/pregel"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/graph/stream_actor"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/config"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interaction"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/tracer"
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

// newTestIntentNode 默认配置节点（无视觉无漏斗——纯规则路径）
func newTestIntentNode(t *testing.T) *IntentNode {
	t.Helper()
	cfg := LoadWorkflowConfig(t.TempDir())
	cfg.Components = newTestComponents() // 组件清单（漏斗①可命中）
	return NewIntentNodeComponent(cfg, nil, nil)
}

func testProblemInput() map[string]any {
	return map[string]any{"problem_input": &ProblemInput{
		Title:       "收不到消息",
		Description: "发送消息后无任何响应，高峰期必现",
	}}
}

// readNodeState 从 comp state 读回诊断状态（挂起恢复可见路径）
func readNodeState(t *testing.T, sess *session.NodeSessionFacade) *DiagnosisState {
	t.Helper()
	v, err := sess.GetState(state.StringKey(diagnosisGraphStateKey))
	if err != nil || v == nil {
		t.Fatalf("节点状态缺失: %v %v", v, err)
	}
	st, ok := v.(*DiagnosisState)
	if !ok {
		t.Fatalf("状态类型不符: %T", v)
	}
	return st
}

// assertGraphInterrupt 断言 err 链含 *pregel.GraphInterrupt
func assertGraphInterrupt(t *testing.T, err error) {
	t.Helper()
	var gi *pregel.GraphInterrupt
	if !errors.As(err, &gi) {
		t.Fatalf("应抛 GraphInterrupt 挂起，实际: %v", err)
	}
}

// newResumeFacade 共享同一 inner 新建 facade（生产恢复语义：引擎重放新建会话实例）
func newResumeFacade(t *testing.T, sess *session.NodeSessionFacade) *session.NodeSessionFacade {
	t.Helper()
	f, err := session.NewComponentSession(sess.InnerNodeSession(), false)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// seedResumeInput 预置恢复应答：写 comp state 暂存后按引擎语义 CommitCmp 提交
// （挂起时 commitCMP 同款；否则 Get 读不到暂存更新）
func seedResumeInput(t *testing.T, sess *session.NodeSessionFacade, answer string) {
	t.Helper()
	sess.UpdateState(map[string]any{interaction.InteractiveInputKey: []any{answer}})
	ws, ok := sess.InnerNodeSession().State().(state.WorkflowState)
	if !ok {
		t.Fatalf("state 类型: %T", sess.InnerNodeSession().State())
	}
	ws.CommitCmp()
}

// executeForTest 模拟首跑挂起（捕获 panic）+ 变更状态（模拟外部流转），供恢复用例预置
func (n *IntentNode) executeForTest(t *testing.T, sess *session.NodeSessionFacade, inputs map[string]any, mutate func(*DiagnosisState)) {
	t.Helper()
	func() {
		defer func() { _ = recover() }()
		_, _ = n.Execute(context.Background(), inputs, sess)
	}()
	st := readNodeState(t, sess)
	mutate(st)
	n.saveState(sess, st)
}

// ──────────────────────────── 用例 ────────────────────────────

// TestIntentNode_FirstRunNotReady 首跑缺组件 → InteractWithResult 挂起，
// rounds+1，Symptom 已归一化写入（spec §3/§6）
func TestIntentNode_FirstRunNotReady(t *testing.T) {
	node := newTestIntentNode(t)
	sess := newIntentTestSession(t)
	// InteractWithResult 首调 panic GraphInterrupt（questioner 同款）——
	// 挂起以 panic 传播，经 vertex.Call 转 error；本层直调捕获 panic 断言
	func() {
		defer func() {
			r := recover()
			if r == nil {
				t.Fatal("应 panic GraphInterrupt")
			}
			gi, ok := r.(*pregel.GraphInterrupt)
			if !ok {
				t.Fatalf("panic 类型: %T", r)
			}
			_ = gi
		}()
		_, _ = node.Execute(context.Background(), testProblemInput(), sess)
	}()
	st := readNodeState(t, sess)
	if st.GuidanceRounds != 1 || st.Features.Component != "" {
		t.Fatalf("挂起态: %+v", st)
	}
	if st.Features.Symptom != "收不到消息 发送消息后无任何响应，高峰期必现" {
		t.Fatalf("Symptom 归一化合成: %q", st.Features.Symptom)
	}
	if st.QueryText != "" {
		t.Fatalf("挂起时不应合成 QueryText: %q", st.QueryText)
	}
}

// TestIntentNode_ResumeReady 恢复并入组件 → 就绪返回：rounds 不再 +1，QueryText 合成
func TestIntentNode_ResumeReady(t *testing.T) {
	node := newTestIntentNode(t)
	sess := newIntentTestSession(t)
	// 预置挂起后状态 + 用户应答（模拟恢复：InteractiveInputKey 队列预置，
	// interaction WaitUserInputs getNextInteractiveInput 消费——真实恢复路径）
	node.executeForTest(t, sess, testProblemInput(), func(st *DiagnosisState) {
		st.GuidanceRounds = 1
		node.saveState(sess, st)
	})
	seedResumeInput(t, sess, "推送服务")
	// 按生产恢复语义新建 facade（引擎重放新建会话；否则 facade 缓存的首个
	// interaction 实例不重读 state 队列）
	resumeSess := newResumeFacade(t, sess)
	res, err := node.Execute(context.Background(), testProblemInput(), resumeSess)
	if err != nil {
		t.Fatalf("恢复就绪不应报错: %v", err)
	}
	if res["ready"] != true {
		t.Fatalf("应就绪: %v", res)
	}
	st := res["diagnosis_state"].(*DiagnosisState)
	if st.Features.Component != "推送服务" {
		t.Fatalf("组件归属: %+v", st)
	}
	if st.GuidanceRounds != 1 {
		t.Fatalf("就绪轮不再 +1: %d", st.GuidanceRounds)
	}
	// QueryText 按 spec 合成序不含组件（组件是过滤维度非查询文本，spec 31.3 §3 第 6 条）
	if !strings.Contains(st.QueryText, "收不到消息") {
		t.Fatalf("QueryText: %q", st.QueryText)
	}
}

// TestIntentNode_RoundLimit 轮数超限 → 不再抛卡放行（ready=false 兜底进 KBSearch）
func TestIntentNode_RoundLimit(t *testing.T) {
	node := newTestIntentNode(t)
	sess := newIntentTestSession(t)
	node.executeForTest(t, sess, testProblemInput(), func(st *DiagnosisState) {
		st.GuidanceRounds = node.cfg.GuidanceRoundsLimit // 已达上限
		node.saveState(sess, st)
	})
	res, err := node.Execute(context.Background(), testProblemInput(), sess)
	if err != nil {
		t.Fatalf("超限放行不应报错/挂起: %v", err)
	}
	if res["ready"] != false {
		t.Fatalf("超限应放行未就绪: %v", res)
	}
	st := res["diagnosis_state"].(*DiagnosisState)
	if st.QueryText == "" {
		t.Fatal("放行路径也应合成 QueryText（空字段跳过）")
	}
}

// TestIntentNode_ResumeAgainNotReady 恢复自由文本（非组件）→ 并入 Extras，
// 重判不通过再挂起（rounds 累加）
func TestIntentNode_ResumeAgainNotReady(t *testing.T) {
	node := newTestIntentNode(t)
	sess := newIntentTestSession(t)
	node.executeForTest(t, sess, testProblemInput(), func(st *DiagnosisState) {
		st.GuidanceRounds = 1
		node.saveState(sess, st)
	})
	seedResumeInput(t, sess, "高峰期才出现")
	func() {
		defer func() {
			r := recover()
			if r == nil {
				t.Fatal("重判不通过应再挂起")
			}
			if _, ok := r.(*pregel.GraphInterrupt); !ok {
				t.Fatalf("panic 类型: %T", r)
			}
		}()
		_, _ = node.Execute(context.Background(), testProblemInput(), newResumeFacade(t, sess))
	}()
	st := readNodeState(t, sess)
	if len(st.Features.Extras) != 1 || st.Features.Extras[0] != "高峰期才出现" {
		t.Fatalf("自由文本并入 Extras: %+v", st)
	}
	if st.GuidanceRounds != 2 {
		t.Fatalf("第二轮挂起 rounds 累加: %d", st.GuidanceRounds)
	}
}

// TestIntentNode_BuildIntentCard 卡形态：组件项带清单 options + custom_input 入口
func TestIntentNode_BuildIntentCard(t *testing.T) {
	st := &DiagnosisState{Features: DiagnosisFeatures{Symptom: "s"}}
	card := buildIntentCard(st, nil)
	qs := card["questions"].([]map[string]any)
	if len(qs) != 1 {
		t.Fatalf("只缺组件一项: %v", qs)
	}
	q := qs[0]
	opts := q["options"].([]string)
	if len(opts) != 1 || opts[0] != customOptionLabel {
		t.Fatalf("空清单仅 custom 入口: %v", opts)
	}
	if q["custom_input"] != true {
		t.Fatal("应允许 custom_input")
	}
	// 组件已归属 → 卡无 questions（不产空卡）
	st2 := &DiagnosisState{Features: DiagnosisFeatures{Symptom: "s", Component: "推送服务"}}
	card2 := buildIntentCard(st2, nil)
	if len(card2["questions"].([]map[string]any)) != 0 {
		t.Fatal("全就绪不应产卡")
	}
}

// TestIntentNode_MissingProblemInput 缺 problem_input 报错（首跑必传）
func TestIntentNode_MissingProblemInput(t *testing.T) {
	node := newTestIntentNode(t)
	sess := newIntentTestSession(t)
	if _, err := node.Execute(context.Background(), map[string]any{}, sess); err == nil {
		t.Fatal("缺 problem_input 应报错")
	}
}

// TestIntentNode_FullPipeline 视觉+漏斗②全链：图片附件进 MachineFindings、
// embedding 命中组件、就绪返回（真实 Model.Invoke 链 + 真实 EmbeddingMatch 计算）
func TestIntentNode_FullPipeline(t *testing.T) {
	img := writeTempVisionImage(t, "error.png")
	// 视觉 stub：返回坏 JSON（尾逗号）验证修复链在节点链路生效
	visionModel := newVisionTestModel(t, func(_ context.Context, _ model_clients.MessagesParam, _ ...model_clients.InvokeOption) (*llmschema.AssistantMessage, error) {
		return llmschema.NewAssistantMessage(`{"error_code": "500", "error_messages": ["timeout",]}`), nil
	})
	fr := &FunnelRuntime{
		Components: newTestComponents(),
		Vecs:       map[string][]float64{"推送服务": {1, 0}, "消息服务": {0, 1}},
		Embedder:   &deterministicEmbedder{},
		FunnelCfg:  FunnelConfig{MatchThreshold: 0.5, MatchMargin: 0.10},
	}
	node := NewIntentNodeComponent(LoadWorkflowConfig(t.TempDir()), NewVisionExtractor(visionModel), fr)
	sess := newIntentTestSession(t)
	inputs := map[string]any{"problem_input": &ProblemInput{
		Title:       "推送失败",
		Description: "消息推送 500",
		Attachments: []ProblemAttachment{{Kind: "image", Path: img, Filename: "error.png", MimeType: "image/png"}},
	}}
	// 挂起（组件未归属：Symptom 不含"推送"？——含！漏斗②只对恢复输入跑，首跑不走漏斗）
	func() {
		defer func() { _ = recover() }()
		_, _ = node.Execute(context.Background(), inputs, sess)
	}()
	st := readNodeState(t, sess)
	if len(st.MachineFindings.ErrorCodes) != 1 || st.MachineFindings.ErrorCodes[0] != "500" {
		t.Fatalf("MachineFindings: %+v", st.MachineFindings)
	}
	if len(st.MachineFindings.Sources) != 1 {
		t.Fatalf("provenance: %v", st.MachineFindings.Sources)
	}
	// 恢复：自由文本含"推送"→ 漏斗②命中组件 → 就绪
	seedResumeInput(t, sess, "推送服务有问题")
	res, err := node.Execute(context.Background(), inputs, newResumeFacade(t, sess))
	if err != nil {
		t.Fatalf("恢复不应报错: %v", err)
	}
	if res["ready"] != true {
		t.Fatalf("漏斗②命中应就绪: %v", res)
	}
	final := res["diagnosis_state"].(*DiagnosisState)
	if final.Features.Component != "推送服务" {
		t.Fatalf("组件: %+v", final)
	}
	if !strings.Contains(final.QueryText, "500") {
		t.Fatalf("QueryText 应含机器池错误码: %q", final.QueryText)
	}
}

// TestIntentNode_CardOptionsPreSort funnel 有向量面时卡 options 按相似度预排序 + custom 入口在尾
func TestIntentNode_CardOptionsPreSort(t *testing.T) {
	fr := &FunnelRuntime{
		Components: []ComponentConfig{{Name: "消息服务"}, {Name: "推送服务"}},
		Vecs:       map[string][]float64{"推送服务": {1, 0}, "消息服务": {0, 1}},
		Embedder:   &deterministicEmbedder{},
	}
	st := &DiagnosisState{Features: DiagnosisFeatures{Symptom: "推送相关"}} // deterministic → (1,0)
	opts := cardOptions(st, fr)
	if len(opts) != 3 || opts[0] != "推送服务" || opts[len(opts)-1] != customOptionLabel {
		t.Fatalf("预排序+custom 尾部: %v", opts)
	}
}
