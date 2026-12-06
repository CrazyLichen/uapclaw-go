package intent

import (
	"context"
	"errors"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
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
	cfg := diagstate.LoadWorkflowConfig(t.TempDir())
	cfg.Components = newTestComponents() // 组件清单（漏斗①可命中）
	return NewIntentNodeComponent(cfg, nil, nil)
}

// testProblemInput 节点输入契约（inputs 整体即 diagstate.ProblemInput 形态，顶层平铺——
// 用户拍板 2026-11-30 终版：diagnose_problem 工具参数/图编排 io_state 同形态）
func testProblemInput() map[string]any {
	return map[string]any{
		"title":       "收不到消息",
		"description": "发送消息后无任何响应，高峰期必现",
	}
}

// readNodeState 从 comp state 读回诊断状态（挂起恢复可见路径；Serialize 存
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
	// 引擎恢复投递真实通道：UserInputs 节点域直写（checkpointer
	// processInteractiveInputs 对齐 Python NodeSession update 同款）
	ws, ok := sess.InnerNodeSession().State().(state.WorkflowState)
	if !ok {
		t.Fatalf("state 类型: %T", sess.InnerNodeSession().State())
	}
	// 恢复注入节点域契约（对齐 Python NodeSession update 直写本体；
	// 2026-12-05 语义对齐——checkpointer UserInputs 同款）
	nodeID := ""
	if ep, ok := sess.InnerNodeSession().(interfaces.ExecutableIDProvider); ok {
		nodeID = ep.ExecutableID()
	}
	nodeView := ws.CreateNodeState(nodeID, "")
	_ = nodeView.Update(map[string]any{interaction.InteractiveInputKey: []any{answer}})
	if nws, ok := nodeView.(state.WorkflowState); ok {
		nws.CommitCmp()
	}
}

// executeForTest 模拟首跑挂起（捕获 panic）+ 变更状态（模拟外部流转），供恢复用例
// 预置。saveState 落在暂存层，GetState 只读已提交层——提交对齐生产时序（挂起
// commitCMP / 节点完成引擎 Commit），测试显式 CommitCmp。
func (n *IntentNode) executeForTest(t *testing.T, sess *session.NodeSessionFacade, inputs map[string]any, mutate func(*diagstate.DiagnosisState)) {
	t.Helper()
	func() {
		defer func() { _ = recover() }()
		_, _ = n.Execute(context.Background(), inputs, sess)
	}()
	st := readNodeState(t, sess)
	mutate(st)
	n.saveState(sess, st)
	ws, ok := sess.InnerNodeSession().State().(state.WorkflowState)
	if !ok {
		t.Fatalf("state 类型: %T", sess.InnerNodeSession().State())
	}
	ws.CommitCmp()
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
	// 31.8 决议 12：State 不携带 QueryText（kbsearch 现拼）
}

// TestIntentNode_ResumeReady 恢复并入组件 → 就绪返回：rounds 不再 +1，QueryText 合成
func TestIntentNode_ResumeReady(t *testing.T) {
	node := newTestIntentNode(t)
	sess := newIntentTestSession(t)
	// 预置挂起后状态 + 用户应答（模拟恢复：InteractiveInputKey 队列预置，
	// interaction WaitUserInputs getNextInteractiveInput 消费——真实恢复路径）
	node.executeForTest(t, sess, testProblemInput(), func(st *diagstate.DiagnosisState) {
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
	// 31.5b 决议 6：ready 键删除——就绪实证=组件归属（diagnosis_state 消费）
	st := res["diagnosis_state"].(*diagstate.DiagnosisState)
	if st.Features.Component == "" {
		t.Fatalf("应就绪（组件归属非空）: %+v", st)
	}
	if st.Features.Component != "推送服务" {
		t.Fatalf("组件归属: %+v", st)
	}
	if st.GuidanceRounds != 1 {
		t.Fatalf("就绪轮不再 +1: %d", st.GuidanceRounds)
	}
	// 31.8 决议 12：State 不携带 QueryText——就绪路径不再合成（kbsearch 现拼）
}

// TestIntentNode_RoundLimit 轮数超限 → 不再抛卡放行（ready=false 兜底进 KBSearch）
func TestIntentNode_RoundLimit(t *testing.T) {
	node := newTestIntentNode(t)
	sess := newIntentTestSession(t)
	node.executeForTest(t, sess, testProblemInput(), func(st *diagstate.DiagnosisState) {
		st.GuidanceRounds = node.cfg.GuidanceRoundsLimit // 已达上限
		node.saveState(sess, st)
	})
	res, err := node.Execute(context.Background(), testProblemInput(), sess)
	if err != nil {
		t.Fatalf("超限放行不应报错/挂起: %v", err)
	}
	// 31.5b 决议 6：ready 键删除——未就绪实证=组件为空
	if st := res["diagnosis_state"].(*diagstate.DiagnosisState); st.Features.Component != "" {
		t.Fatalf("超限放行应未归属组件: %+v", st)
	}
	st := res["diagnosis_state"].(*diagstate.DiagnosisState)
	// 31.8 决议 12：State 不携带 QueryText——超限放行路径同样不合成（kbsearch 现拼）
	_ = st
}

// TestIntentNode_ResumeAgainNotReady 恢复自由文本（非组件）→ 并入 Extras，
// 重判不通过再挂起（rounds 累加）
func TestIntentNode_ResumeAgainNotReady(t *testing.T) {
	node := newTestIntentNode(t)
	sess := newIntentTestSession(t)
	node.executeForTest(t, sess, testProblemInput(), func(st *diagstate.DiagnosisState) {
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

// TestIntentNode_BuildIntentCard 卡形态：options 为 [{label, description}] map
// 形态（converter 契约 helpers.go:282-291，字符串选项会被丢弃）；Other 由
// converter 自动追加不在此自造
func TestIntentNode_BuildIntentCard(t *testing.T) {
	ctx := context.Background()
	st := &diagstate.DiagnosisState{Features: diagstate.DiagnosisFeatures{Symptom: "s"}}
	card := buildIntentCard(ctx, st, newTestComponents(), nil)
	qs := card["questions"].([]map[string]any)
	if len(qs) != 1 {
		t.Fatalf("只缺组件一项: %v", qs)
	}
	q := qs[0]
	opts := q["options"].([]map[string]any)
	if len(opts) != 2 || opts[0]["label"] != "推送服务" || opts[0]["description"] != "推送下发" {
		t.Fatalf("清单回落 cfg.Components: %v", opts)
	}
	if _, exists := q["custom_input"]; exists {
		t.Fatal("custom_input 非 converter 契约字段，不应存在")
	}
	// funnel 提供向量面 → options 按相似度预排序（清单由调用方 componentList
	// 收敛后传入：funnel.Components 优先回落 cfg.Components，n.componentList 同款）
	fr := &FunnelRuntime{
		Components: []diagstate.ComponentConfig{{Name: "推送服务", Description: "推送下发"}, {Name: "消息服务"}},
		Vecs:       map[string][][]float64{"推送服务": {{1, 0}}, "消息服务": {{0, 1}}},
		Embedder:   &deterministicEmbedder{},
	}
	cardF := buildIntentCard(ctx, st, fr.Components, fr)
	qf := cardF["questions"].([]map[string]any)[0]
	optF := qf["options"].([]map[string]any)
	if len(optF) != 2 || optF[0]["label"] != "推送服务" {
		t.Fatalf("向量面预排序: %v", optF)
	}
	// 组件已归属 → 卡无 questions（不产空卡）
	st2 := &diagstate.DiagnosisState{Features: diagstate.DiagnosisFeatures{Symptom: "s", Component: "推送服务"}}
	card2 := buildIntentCard(ctx, st2, newTestComponents(), nil)
	if len(card2["questions"].([]map[string]any)) != 0 {
		t.Fatal("全就绪不应产卡")
	}
	// 组件清单为空（无静态配置且库内聚合无果）→ plain 降级卡：
	// tool_name=ask_user + message，无 questions——converter 走
	// buildPlainAskUserQuestion 自由文本分支（空 options 结构化卡连 Other
	// 也会被 converter 吞掉，前端无输入入口）
	cardEmpty := buildIntentCard(ctx, st, nil, nil)
	if _, has := cardEmpty["questions"]; has {
		t.Fatalf("空清单应降级 plain 卡（无 questions）: %v", cardEmpty)
	}
	if cardEmpty["tool_name"] != "ask_user" {
		t.Fatalf("plain 卡 tool_name=ask_user（converter 判别式）: %v", cardEmpty)
	}
	if msg, _ := cardEmpty["message"].(string); msg == "" {
		t.Fatalf("plain 卡应携带问题文案: %v", cardEmpty)
	}
	if cardQuestionText(cardEmpty) == "" {
		t.Fatal("plain 卡 History 文案应回退 message")
	}
}

// TestExtractUserAnswer 双形态：点卡 map（answers dict，含 __free_text__ 与多选）
// 与文本直答 string（对齐聊天模式拍板 2026-11-30）
func TestExtractUserAnswer(t *testing.T) {
	// 形态①：点卡 map
	got := ExtractUserAnswer(map[string]any{"answers": map[string]any{
		"请选择出现问题的组件（可选 Other 手动填写）：": "推送服务",
	}})
	if len(got) != 1 || got[0] != "推送服务" {
		t.Fatalf("点卡单选: %v", got)
	}
	got = ExtractUserAnswer(map[string]any{"answers": map[string]any{
		"__free_text__": "高峰期才出现",
		"多问":            []any{"偶发", "仅工作时间"},
	}})
	// answers 为 map 迭代序不固定——只断言集合内容
	if len(got) != 2 {
		t.Fatalf("free_text+多选段数: %v", got)
	}
	set := map[string]bool{}
	for _, seg := range got {
		set[seg] = true
	}
	if !set["高峰期才出现"] || !set["偶发, 仅工作时间"] {
		t.Fatalf("free_text+多选内容: %v", got)
	}
	// 形态②：文本直答
	got = ExtractUserAnswer("推送服务")
	if len(got) != 1 || got[0] != "推送服务" {
		t.Fatalf("文本直答: %v", got)
	}
	// 空值不产出
	if ExtractUserAnswer(nil) != nil || ExtractUserAnswer("  ") != nil {
		t.Fatal("空值不产出段")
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

// TestIntentNode_FullPipeline 视觉+漏斗②全链：图片附件进 diagstate.MachineFindings、
// embedding 命中组件、就绪返回（真实 Model.Invoke 链 + 真实 EmbeddingMatch 计算）
func TestIntentNode_FullPipeline(t *testing.T) {
	img := writeTempVisionImage(t, "error.png")
	// 视觉 stub：返回坏 JSON（尾逗号）验证修复链在节点链路生效
	visionModel := newVisionTestModel(t, func(_ context.Context, _ model_clients.MessagesParam, _ ...model_clients.InvokeOption) (*llmschema.AssistantMessage, error) {
		return llmschema.NewAssistantMessage(`{"error_code": "500", "error_messages": ["timeout",]}`), nil
	})
	fr := &FunnelRuntime{
		Components: newTestComponents(),
		Vecs:       map[string][][]float64{"推送服务": {{1, 0}}, "消息服务": {{0, 1}}},
		Embedder:   &deterministicEmbedder{},
		FunnelCfg:  diagstate.FunnelConfig{MatchThreshold: 0.5, MatchMargin: 0.10},
		// ②③交叉一致（2026-11-30 勘误①：②候选须③抽取一致才采信）
		HintInvoker: func(string) (string, bool) { return "推送服务", true },
	}
	node := NewIntentNodeComponent(diagstate.LoadWorkflowConfig(t.TempDir()), NewVisionExtractor(visionModel), fr)
	sess := newIntentTestSession(t)
	inputs := map[string]any{
		"title":       "推送失败",
		"description": "消息推送 500",
		"attachments": []map[string]any{{"kind": "image", "path": img, "filename": "error.png", "mime_type": "image/png"}},
	}
	// 挂起（组件未归属：Symptom 不含"推送"？——含！漏斗②只对恢复输入跑，首跑不走漏斗）
	func() {
		defer func() { _ = recover() }()
		_, _ = node.Execute(context.Background(), inputs, sess)
	}()
	st := readNodeState(t, sess)
	if len(st.MachineFindings.ErrorCodes) != 1 || st.MachineFindings.ErrorCodes[0] != "500" {
		t.Fatalf("diagstate.MachineFindings: %+v", st.MachineFindings)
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
	// 31.5b 决议 6：ready 键删除——就绪实证=组件归属
	final := res["diagnosis_state"].(*diagstate.DiagnosisState)
	if final.Features.Component == "" {
		t.Fatalf("漏斗②命中应就绪: %+v", final)
	}
	if final.Features.Component != "推送服务" {
		t.Fatalf("组件: %+v", final)
	}
	// 31.8 决议 12：机器池错误码由 kbsearch 现拼进查询（State 不携带 QueryText）——
	// 此处只断言机器池已在状态内（标签版合成见 state 包 TestBuildQueryText_标签版）
	if len(final.MachineFindings.ErrorCodes) == 0 {
		t.Fatalf("机器池错误码应在状态内: %+v", final.MachineFindings)
	}
}

// TestIntentNode_CardOptionsPreSort funnel 有向量面时卡 options 按相似度预排序
// （[{label, description}] 形态；Other 由 converter 自动追加不在 options 内）
func TestIntentNode_CardOptionsPreSort(t *testing.T) {
	fr := &FunnelRuntime{
		Components: []diagstate.ComponentConfig{{Name: "消息服务"}, {Name: "推送服务", Description: "推送下发"}},
		Vecs:       map[string][][]float64{"推送服务": {{1, 0}}, "消息服务": {{0, 1}}},
		Embedder:   &deterministicEmbedder{},
	}
	st := &diagstate.DiagnosisState{Features: diagstate.DiagnosisFeatures{Symptom: "推送相关"}} // deterministic → (1,0)
	opts := cardOptions(context.Background(), st, fr.Components, fr)
	if len(opts) != 2 || opts[0]["label"] != "推送服务" || opts[1]["label"] != "消息服务" {
		t.Fatalf("预排序: %v", opts)
	}
	if opts[0]["description"] != "推送下发" {
		t.Fatalf("description 透传: %v", opts[0])
	}
}

// TestIntentNode_ResumeWithMapAnswer 点卡 map 形态恢复：answers dict 里的组件
// 选项命中漏斗① → 就绪（点卡主链，runtime 转换产出形态）
func TestIntentNode_ResumeWithMapAnswer(t *testing.T) {
	node := newTestIntentNode(t)
	sess := newIntentTestSession(t)
	node.executeForTest(t, sess, testProblemInput(), func(st *diagstate.DiagnosisState) {
		st.GuidanceRounds = 1
		node.saveState(sess, st)
	})
	// 预置 map 形态恢复应答（runtime buildInteractiveInputFromAnswers 产出形态）
	sess.UpdateState(map[string]any{interaction.InteractiveInputKey: []any{map[string]any{
		"answers": map[string]any{"请选择出现问题的组件（可选 Other 手动填写）：": "推送服务"},
	}}})
	ws, ok := sess.InnerNodeSession().State().(state.WorkflowState)
	if !ok {
		t.Fatalf("state 类型: %T", sess.InnerNodeSession().State())
	}
	ws.CommitCmp()
	resumeSess := newResumeFacade(t, sess)
	res, err := node.Execute(context.Background(), testProblemInput(), resumeSess)
	if err != nil {
		t.Fatalf("map 形态恢复不应报错: %v", err)
	}
	// 31.5b 决议 6：ready 键删除——就绪实证=组件归属
	if st := res["diagnosis_state"].(*diagstate.DiagnosisState); st.Features.Component != "推送服务" {
		t.Fatalf("组件归属: %+v", st)
	}
}

// TestIntentNode_ResumeFunnel2CrossValidation 单节点级集成（真实会话管线）：
// freetext 恢复 → 漏斗①未中 → ②高分候选 → ③交叉一致 → Component 采信 → 就绪放行
// （2026-11-30 勘误①的节点级链路验证；Deterministic embedder + 注入缝真实链计算）
func TestIntentNode_ResumeFunnel2CrossValidation(t *testing.T) {
	node := newTestIntentNode(t)
	node.funnel = &FunnelRuntime{
		Components:  []diagstate.ComponentConfig{{Name: "推送服务", Description: "推送下发"}},
		Vecs:        map[string][][]float64{"推送服务": {{1, 0}}},
		Embedder:    &deterministicEmbedder{},
		HintInvoker: func(string) (string, bool) { return "推送服务", true },
	}
	sess := newIntentTestSession(t)
	node.executeForTest(t, sess, testProblemInput(), func(st *diagstate.DiagnosisState) {
		st.GuidanceRounds = 1
	})
	seedResumeInput(t, sess, "推送有问题高峰期必现")
	res, err := node.Execute(context.Background(), testProblemInput(), newResumeFacade(t, sess))
	if err != nil {
		t.Fatalf("恢复不应报错: %v", err)
	}
	// 31.5b 决议 6：ready 键删除——就绪实证=组件归属
	final := res["diagnosis_state"].(*diagstate.DiagnosisState)
	if final.Features.Component == "" {
		t.Fatalf("②③交叉采信后应就绪: %+v", final)
	}
	if final.Features.Component != "推送服务" {
		t.Fatalf("组件归属: %+v", final.Features)
	}
}

// TestIntentNode_History首问与附件 31.6：fresh 装载即写入首问/附件 History 事件
// （忠实重放——AgentNode/改写器对话史必须携带；KReal4 真模型实证缺失缺陷回归锚）。
func TestIntentNode_History首问与附件(t *testing.T) {
	node := newTestIntentNode(t)
	sess := newIntentTestSession(t)
	func() {
		defer func() { _ = recover() }()
		_, _ = node.Execute(context.Background(), testProblemInput(), sess)
	}()
	st := readNodeState(t, sess)
	if st == nil {
		t.Fatal("state nil")
	}
	if len(st.History) == 0 {
		t.Fatalf("首问 History 事件缺失: %+v", st.History)
	}
	if st.History[0].Role != "user" || st.History[0].Stage != "intent" {
		t.Fatalf("首问事件形态: %+v", st.History[0])
	}
	if !strings.Contains(st.History[0].Text, "收不到消息") {
		t.Fatalf("首问原文: %q", st.History[0].Text)
	}
}
