package kbsearch

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/graph/pregel"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/graph/stream_actor"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/knowledgebase"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/retriever"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	sessionconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/config"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interaction"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/tracer"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/guidance"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// ──────────────────────────── 测试基建（真实会话管线 + 边界替身） ────────────────────────────

// fakeInnerSession 内层会话最小实现（真实 NodeSessionFacade 管线；intent 测试同款）
type fakeInnerSession struct {
	cfg sessionconfig.SessionConfig
	id  string
}

func (f *fakeInnerSession) Config() sessionconfig.SessionConfig { return f.cfg }
func (f *fakeInnerSession) State() state.SessionState {
	return state.NewInMemoryWorkflowState()
}
func (f *fakeInnerSession) Tracer() *tracer.Tracer                           { return nil }
func (f *fakeInnerSession) StreamWriterManager() *stream.StreamWriterManager { return nil }
func (f *fakeInnerSession) SessionID() string                                { return f.id }
func (f *fakeInnerSession) Checkpointer() interfaces.Checkpointer            { return nil }
func (f *fakeInnerSession) ActorManager() *stream_actor.ActorManager         { return nil }
func (f *fakeInnerSession) Close() error                                     { return nil }

// newTestSession 真实 NodeSessionFacade（NewComponentSession 管线）
func newTestSession(t *testing.T, nodeID string) *session.NodeSessionFacade {
	t.Helper()
	parent := &fakeInnerSession{cfg: sessionconfig.NewSessionConfig(context.Background()), id: "s1"}
	vsess := session.NewWorkflowVertexSession(parent, nodeID, nodeID, false)
	compSess, err := session.NewComponentSession(vsess, false)
	if err != nil {
		t.Fatal(err)
	}
	return compSess
}

// newResumeFacade 共享同一 inner 新建 facade（生产恢复语义：引擎重放新建实例）
func newResumeFacade(t *testing.T, sess *session.NodeSessionFacade) *session.NodeSessionFacade {
	t.Helper()
	f, err := session.NewComponentSession(sess.InnerNodeSession(), false)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// seedResumeInput 预置恢复应答：写 interaction 输入队列暂存后按引擎语义 CommitCmp
// 提交（intent 测试同款——挂起时 commitCMP，否则 InteractWithResult 读不到）
func seedResumeInput(t *testing.T, sess *session.NodeSessionFacade, answer any) {
	t.Helper()
	// 引擎恢复投递真实通道：workflow_state INTERACTIVE_INPUT（同集成侧）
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

// stubRetriever 检索引擎边界替身（外部服务边界，规则 3.3 允许；GraphKB 真链路
// 保留：Retrieve→rerank 跳过→判定全程真实）
type stubRetriever struct {
	responses [][]common.RetrievalResult
	queries   []string
}

func (s *stubRetriever) Retrieve(ctx context.Context, query string, topK int,
	scoreThreshold *float64, mode retriever.RetrievalMode, opts ...retriever.RetrieveOption,
) ([]common.RetrievalResult, error) {
	s.queries = append(s.queries, query)
	if len(s.responses) == 0 {
		return nil, nil
	}
	r := s.responses[0]
	s.responses = s.responses[1:]
	return r, nil
}

func (s *stubRetriever) BatchRetrieve(ctx context.Context, queries []string, topK int,
	opts ...retriever.RetrieveOption) ([][]common.RetrievalResult, error) {
	return nil, errors.New("not used")
}
func (s *stubRetriever) RetrieveSearchResults(ctx context.Context, query string, topK int,
	mode retriever.RetrievalMode, opts ...retriever.RetrieveOption) ([]common.SearchResult, error) {
	return nil, errors.New("not used")
}
func (s *stubRetriever) Close() error { return nil }

// tripleResult 案例 chunk 检索结果（2026-12-07 改源：判定树根因集走结果行
// metadata root_cause(_brief)/title——原 metadata.triple JSON 形态随 TripleProbe
// 退役；object 参数语义=根因类别文本）
func tripleResult(docID, subject, predicate, object string, text string) common.RetrievalResult {
	return common.RetrievalResult{Text: text, Score: 0.9, DocID: docID,
		Metadata: map[string]any{"root_cause": object, "title": subject,
			"hit_count": 1, "doc_id": docID, "chunk_id": "c-" + docID}}
}

// newTestGraphKB 真实 GraphKnowledgeBase（stub 检索引擎注入——SetGraphRetriever
// 导出缝即 Python kb.graph_retriever = r 对应物）
func newTestGraphKB(t *testing.T, r retriever.Retriever) *knowledgebase.GraphKnowledgeBase {
	t.Helper()
	kb, err := knowledgebase.NewGraphKnowledgeBase(
		common.KnowledgeBaseConfig{KBID: "sys-test", UseGraph: true}, nil, nil,
		knowledgebase.WithStrictValidationFalse())
	require.NoError(t, err)
	kb.SetGraphRetriever(r)
	return kb
}

// newTestNode 默认配置节点（guidance invoke 注入确定性 JSON；rewrite 可注入）
func newTestNode(t *testing.T, history bool, r retriever.Retriever,
	rewrite QueryRewriteFunc) *KBSearchNode {
	t.Helper()
	cfg := diagstate.LoadWorkflowConfig(t.TempDir())
	kb := newTestGraphKB(t, r)
	deps := RetrievalDeps{KB: kb, History: history}
	g := guidance.NewGuidanceRuntimeWithInvoke(func(ctx context.Context, prompt string) (string, error) {
		return `{"questions":[{"question":"偶发还是必现？","options":[{"label":"偶发","value":"偶发"},{"label":"必现","value":"必现"}],"multi_select":false,"header":"频率"}]}`, nil
	})
	if history {
		return NewHistoryKBSearchNode(cfg, deps, g, rewrite)
	}
	return NewBusinessKBSearchNode(cfg, deps, g, rewrite)
}

// readState 从 comp state 读回诊断状态（先 CommitCmp——生产语义引擎 postInvoke
// 提交；测试直调模拟）
func readState(t *testing.T, sess *session.NodeSessionFacade) *diagstate.DiagnosisState {
	t.Helper()
	if ws, ok := sess.InnerNodeSession().State().(state.WorkflowState); ok {
		ws.CommitCmp()
	}
	v, err := sess.GetState(state.StringKey(diagstate.StateKey()))
	if err != nil || v == nil {
		t.Fatalf("节点状态缺失: %v %v", v, err)
	}
	if m, ok := v.(map[string]any); ok {
		if st := diagstate.FromMap(m); st != nil {
			return st
		}
	}
	t.Fatalf("状态形态不符: %T", v)
	return nil
}

func assertInterrupt(t *testing.T, err error) func() {
	t.Helper()
	return func() {
		if r := recover(); r != nil {
			gi, ok := r.(*pregel.GraphInterrupt)
			require.True(t, ok, "挂起 panic 应为 *pregel.GraphInterrupt，实际: %v", r)
			_ = gi
			return
		}
		if err != nil {
			var gi *pregel.GraphInterrupt
			if errors.As(err, &gi) {
				return
			}
		}
		t.Fatalf("应抛 GraphInterrupt 挂起")
	}
}

func stateInput(st *diagstate.DiagnosisState) map[string]any {
	return map[string]any{"diagnosis_state": st}
}

// readLoopState 从 comp state 读回节点私有循环态（31.8：候选/去重桶/闩锁迁入；
// 先 CommitCmp 同 readState）
func readLoopState(t *testing.T, sess *session.NodeSessionFacade) *kbsearchLoopState {
	t.Helper()
	if ws, ok := sess.InnerNodeSession().State().(state.WorkflowState); ok {
		ws.CommitCmp()
	}
	v, err := sess.GetState(state.StringKey(loopStateKey))
	if err != nil || v == nil {
		return &kbsearchLoopState{}
	}
	if m, ok := v.(map[string]any); ok {
		return FromLoopMap(m)
	}
	t.Fatalf("loop state 形态不符: %T", v)
	return nil
}

// seedLoopState 预置私有循环态（confirm 退回重入场景：生产语义=confirm 侧已写；
// 预置后 CommitCmp 落盘，与挂起提交语义一致）
func seedLoopState(t *testing.T, sess *session.NodeSessionFacade, l *kbsearchLoopState) {
	t.Helper()
	sess.UpdateState(map[string]any{loopStateKey: l.Serialize()})
	if ws, ok := sess.InnerNodeSession().State().(state.WorkflowState); ok {
		ws.CommitCmp()
	}
}

// ──────────────────────────── 节点测试 ────────────────────────────

// TestHistoryKBSearchNode_单向提交 单根因 → 结论提交（Citations=命中文档集落状态）
func TestHistoryKBSearchNode_单向提交(t *testing.T) {
	r := &stubRetriever{responses: [][]common.RetrievalResult{{
		tripleResult("d1", "收不到消息", "根因", "证书过期", "方案：更换 TLS 证书并重启推送服务"),
	}}}
	n := newTestNode(t, true, r, nil)
	sess := newTestSession(t, "kbsearch_h")
	out, err := n.Execute(context.Background(), stateInput(&diagstate.DiagnosisState{
		Features: diagstate.DiagnosisFeatures{Symptom: "收不到消息"},
	}), sess)
	require.NoError(t, err)
	require.Equal(t, "confirm", out["action"])
	require.Contains(t, out["proposal"], "更换 TLS 证书")
	require.Empty(t, out["citations"]) // history 节点检索结果无 ticket_no → 引用空串（不出现空节）
	outSt := out["diagnosis_state"].(*diagstate.DiagnosisState)
	require.Equal(t, []string{"d1"}, outSt.Conclusion.Citations)
	require.Equal(t, "证书过期", outSt.Conclusion.RootCause)
	require.Equal(t, diagstate.ScopeHistory, outSt.Conclusion.SourceScope)
	loop := readLoopState(t, sess)
	require.Equal(t, []string{"证书过期"}, candidateRoots(loop.RecallCandidates))
	require.True(t, loop.ProposedDigest)
}

// TestHistoryKBSearchNode_多向Top1直答与过滤推进（2026-12-16 用户定稿）：
// 单表象多根因不发排查卡——Top1 直接出结论走 confirm（正常返回）；
// back 重入（Extras 带用户输入）后 SentRootCauses 过滤推进下一个 Top1；
// 全部发完 → 无新结果 → 升级（confirm 循环不受 round 限制）。
func TestHistoryKBSearchNode_多向挂起恢复(t *testing.T) {
	r := &stubRetriever{responses: [][]common.RetrievalResult{
		// 首轮：双根因多向
		{tripleResult("d1", "收不到消息", "根因", "证书过期", "方案：更换 TLS 证书"),
			tripleResult("d2", "收不到消息", "根因", "下游限流", "方案：扩容限流阈值")},
		// back 重入轮：重检索单向（下游限流——SentRootCauses 过滤证书过期后推进）
		{tripleResult("d2", "收不到消息", "根因", "下游限流", "方案：扩容限流阈值")},
		// 第三轮：stub 弹尽 → 空响应 → 无新结果 → 升级
		{},
	}}
	cfg := diagstate.LoadWorkflowConfig(t.TempDir())
	deps := RetrievalDeps{KB: newTestGraphKB(t, r), History: true}
	n := NewHistoryKBSearchNode(cfg, deps, nil, nil)
	sess := newTestSession(t, "kbsearch_h")

	// 首轮：多向 → Top1（证书过期）直答 → confirm outputs（正常返回不挂起）
	out, err := n.Execute(context.Background(), stateInput(&diagstate.DiagnosisState{
		Features: diagstate.DiagnosisFeatures{Symptom: "收不到消息"},
	}), sess)
	require.NoError(t, err)
	require.Equal(t, "confirm", out["action"])
	outSt := out["diagnosis_state"].(*diagstate.DiagnosisState)
	require.Equal(t, "证书过期", outSt.Conclusion.RootCause, "Top1 直答")
	require.True(t, outSt.Phase == diagstate.PhaseRetrieved, "提交后 Phase 清回")
	loop1 := readLoopState(t, sess)
	require.Equal(t, []string{"证书过期"}, loop1.SentRootCauses, "发卡游标推进")
	require.True(t, loop1.ProposedDigest)

	// back 重入（模拟 confirm 未解决退回：Extras 已由 confirm 并入共享态、
	// Phase 已清回）→ 重检索 → SentRootCauses 过滤 → 下一 Top1（下游限流）
	st2 := &diagstate.DiagnosisState{
		Features: diagstate.DiagnosisFeatures{Symptom: "收不到消息", Extras: []string{"还是不行"}},
		Phase:    diagstate.PhaseBackKb, // 31.7b：confirm 退回重入标记
	}
	loop2 := readLoopState(t, sess)
	loop2.ProposedDigest = true
	saveLoopState(sess, loop2)
	out2, err := n.Execute(context.Background(), stateInput(st2), sess)
	require.NoError(t, err)
	require.Equal(t, "confirm", out2["action"])
	out2St := out2["diagnosis_state"].(*diagstate.DiagnosisState)
	require.Equal(t, "下游限流", out2St.Conclusion.RootCause, "过滤推进下一 Top1")
	require.Contains(t, strings.Join(readLoopState(t, sess).SentRootCauses, ","), "下游限流")

	// 第三轮：无新结果（全部根因已提出，stub 弹尽空响应）→ 无新 → 升级
	st3 := &diagstate.DiagnosisState{
		Features: diagstate.DiagnosisFeatures{Symptom: "收不到消息", Extras: []string{"还是不行2"}},
		Phase:    diagstate.PhaseBackKb, // 31.7b：confirm 退回重入标记
	}
	out3, err := n.Execute(context.Background(), stateInput(st3), sess)
	require.NoError(t, err)
	require.NotEqual(t, "confirm", out3["action"], "无新结果应升级")
}

// TestHistoryKBSearchNode_首轮改写检索_仍无命中升级 首轮检索先改写（2026-12-06
// 用户拍板：所有检索先走查询改写，WeKnora rewrite_query 固定第一步对齐）→
// 改写产物即首轮检索查询 → 仍无命中升级（同轮不重复改写）
func TestHistoryKBSearchNode_首轮改写检索_仍无命中升级(t *testing.T) {
	r := &stubRetriever{responses: [][]common.RetrievalResult{{}}}
	rewriteCalled := 0
	n := newTestNode(t, true, r, func(ctx context.Context, st *diagstate.DiagnosisState, q string) (string, error) {
		rewriteCalled++
		return q + "（改写：高峰期 推送服务 TLS）", nil
	})
	st := &diagstate.DiagnosisState{Features: diagstate.DiagnosisFeatures{
		Symptom: "收不到消息", Extras: []string{"偶发"}}}
	sess := newTestSession(t, "kbsearch_h")
	out, err := n.Execute(context.Background(), stateInput(st), sess)
	require.NoError(t, err)
	require.Equal(t, "upgrade_business", out["action"])
	require.Equal(t, 1, rewriteCalled) // 首轮改写恰好一次，无命中不再重复改写
	require.Equal(t, 1, len(r.queries))
	require.Contains(t, r.queries[0], "改写", "首轮检索查询=改写产物")
	require.Contains(t, readLoopState(t, sess).RewrittenCore, "改写") // 改写产物入 loop state
}

// TestHistoryKBSearchNode_首轮改写失败降级 首轮改写失败 → 确定性查询照跑（31.4
// §4.2 失败降级纪律），检索仍发生一次
func TestHistoryKBSearchNode_首轮改写失败降级(t *testing.T) {
	r := &stubRetriever{responses: [][]common.RetrievalResult{{}}}
	rewriteCalled := 0
	n := newTestNode(t, true, r, func(ctx context.Context, st *diagstate.DiagnosisState, q string) (string, error) {
		rewriteCalled++
		return "", errors.New("rewrite unavailable")
	})
	st := &diagstate.DiagnosisState{Features: diagstate.DiagnosisFeatures{
		Symptom: "收不到消息", Extras: []string{"偶发"}}}
	out, err := n.Execute(context.Background(), stateInput(st), newTestSession(t, "kbsearch_h"))
	require.NoError(t, err)
	require.Equal(t, "upgrade_business", out["action"])
	require.Equal(t, 1, rewriteCalled)
	require.Equal(t, 1, len(r.queries))
	require.Contains(t, r.queries[0], "表象", "降级走确定性查询（标签段合成）")
}

// TestBusinessKBSearchNode_无果放行Agent business 无命中+无补充 → action=agent
func TestBusinessKBSearchNode_无果放行Agent(t *testing.T) {
	r := &stubRetriever{responses: [][]common.RetrievalResult{{}}}
	n := newTestNode(t, false, r, nil)
	st := &diagstate.DiagnosisState{Features: diagstate.DiagnosisFeatures{Symptom: "收不到消息"}}
	out, err := n.Execute(context.Background(), stateInput(st), newTestSession(t, "kbsearch_b"))
	require.NoError(t, err)
	require.Equal(t, "agent", out["action"])
}

// TestBusinessKBSearchNode_命中含业务引用 business 命中 → proposal+citations 业务文档形态
func TestBusinessKBSearchNode_命中含业务引用(t *testing.T) {
	r := &stubRetriever{responses: [][]common.RetrievalResult{{
		{Text: "方案正文：重连退避配置", Score: 0.9, DocID: "d9",
			Metadata: map[string]any{"doc_name": "推送服务手册", "section_path": "3.2 重连机制"}},
	}}}
	n := newTestNode(t, false, r, nil)
	st := &diagstate.DiagnosisState{Features: diagstate.DiagnosisFeatures{Symptom: "推送断连"}}
	out, err := n.Execute(context.Background(), stateInput(st), newTestSession(t, "kbsearch_b"))
	require.NoError(t, err)
	require.Equal(t, "confirm", out["action"])
	require.Contains(t, out["citations"], "[业务文档 推送服务手册] 3.2 重连机制")
}

// TestAggregateCandidates_根因键聚合 候选聚合按结果行根因键（root_cause/
// root_cause_brief 双形态）聚合，无根因键的行不产候选——2026-12-07 改源后契约
func TestAggregateCandidates_根因键聚合(t *testing.T) {
	res := []common.RetrievalResult{
		tripleResult("d1", "收不到消息", "归类", "证书过期", "方案：更换证书"),
		{Text: "普通文档", Score: 0.8, DocID: "d2", Metadata: map[string]any{}},
	}
	cands := AggregateCandidates(res)
	require.Equal(t, []string{"证书过期"}, rootValues(cands), "带根因键命中、无键行不产候选")
}

// rootValues 候选根因值列表（断言助手）
func rootValues(cands []diagstate.RootCauseCandidate) []string {
	out := make([]string, 0, len(cands))
	for _, c := range cands {
		out = append(out, c.RootCause)
	}
	return out
}

// TestActionOut常量与outputs字面量一致 出口动作常量锚点（31.9：条件边 router
// 表驱动消费，节点与装配层不得各写字面量）。
func TestActionOut常量与outputs字面量一致(t *testing.T) {
	assert.Equal(t, "confirm", string(ActionOutConfirm))
	assert.Equal(t, "upgrade_business", string(ActionOutUpgradeBusiness))
	assert.Equal(t, "agent", string(ActionOutAgent))
}

// ──────────────────────────── confirm 重入（31.7） ────────────────────────────

// TestKBSearchNode_ConfirmReentry_NewConclusion confirm 未解决退回（31.8 决议 14：
// 重入感知=loop.ProposedDigest；补充文本由 confirm 侧并入 Extras，此处预置模拟）
// → 查询现拼（新特征并入）→ 改写重检索 → 新 top1（未提出过）→ 登记分桶
// → 再进 confirm（spec 31.7 §5.1 终版顺序：先重写后比对）。
func TestKBSearchNode_ConfirmReentry_NewConclusion(t *testing.T) {
	r := &stubRetriever{responses: [][]common.RetrievalResult{{
		tripleResult("d-new", "收不到消息", "根因", "下游限流", "方案：扩容限流阈值"),
	}}}
	rewriteCalled := 0
	n := newTestNode(t, true, r, func(ctx context.Context, st *diagstate.DiagnosisState, q string) (string, error) {
		rewriteCalled++
		return q + "（改写）", nil
	})
	st := &diagstate.DiagnosisState{
		Features: diagstate.DiagnosisFeatures{Symptom: "收不到消息",
			Extras: []string{"补充：高峰期必现，错误码 E-401"}}, // confirm 已并入
		Conclusion: diagstate.DiagnosisConclusion{Solution: "旧方案", SourceScope: diagstate.ScopeHistory},
		Phase:      diagstate.PhaseBackKb, // 31.7b：confirm 退回重入标记
	}
	sess := newTestSession(t, "kbsearch_h")
	seedLoopState(t, sess, &kbsearchLoopState{
		ProposedDigest:  true, // 退回重入感知键
		ProposedByScope: map[string][]string{"history": {"d-old"}},
	})
	out, err := n.Execute(context.Background(), stateInput(st), sess)
	require.NoError(t, err)
	require.Equal(t, "confirm", out["action"])
	require.Equal(t, 1, rewriteCalled) // 改写重检索发生
	loop := readLoopState(t, sess)
	require.Contains(t, loop.RewrittenCore, "改写") // 改写产物入 loop state
	// 新结论登记入桶；已提集合为累积语义（d-old 保留）——去重只在提交前判定
	require.Contains(t, loop.ProposedByScope["history"], "d-new")
	require.Contains(t, loop.ProposedByScope["history"], "d-old")
}

// TestKBSearchNode_ConfirmReentry_DedupDowngrade 重检索 top1 已提出过（同库
// doc_id 命中）→ 无新结论 → scope 升级下行（history→business；business→agent）。
func TestKBSearchNode_ConfirmReentry_DedupDowngrade(t *testing.T) {
	r := &stubRetriever{responses: [][]common.RetrievalResult{{
		tripleResult("d-old", "收不到消息", "根因", "证书过期", "方案A（已提出过）"),
	}}}
	n := newTestNode(t, true, r, nil)
	st := &diagstate.DiagnosisState{
		Features:   diagstate.DiagnosisFeatures{Symptom: "收不到消息", Extras: []string{"还是不行"}},
		Conclusion: diagstate.DiagnosisConclusion{Solution: "旧方案", SourceScope: diagstate.ScopeHistory},
		Phase:      diagstate.PhaseBackKb, // 31.7b：confirm 退回重入标记
	}
	sess := newTestSession(t, "kbsearch_h")
	seedLoopState(t, sess, &kbsearchLoopState{
		ProposedDigest:  true,
		ProposedByScope: map[string][]string{"history": {"d-old"}},
	})
	out, err := n.Execute(context.Background(), stateInput(st), sess)
	require.NoError(t, err)
	require.Equal(t, "upgrade_business", out["action"]) // 无新结论 → 升级下行
	require.NotContains(t, out, "proposal")             // 旧空 proposal 键已随 settle 双键拆除
}

// TestKBSearchNode_ConfirmReentry_BusinessDowngrade business 桶独立：top1 在
// business 桶命中 → 下行 agent（跨桶不比对——history 桶不影响 business 判定）。
func TestKBSearchNode_ConfirmReentry_BusinessDowngrade(t *testing.T) {
	r := &stubRetriever{responses: [][]common.RetrievalResult{{
		tripleResult("d-b1", "网关 5xx", "根因", "证书过期", "业务库方案"),
	}}}
	n := newTestNode(t, false, r, nil)
	st := &diagstate.DiagnosisState{
		Features:   diagstate.DiagnosisFeatures{Symptom: "网关 5xx", Extras: []string{"还不行"}},
		Conclusion: diagstate.DiagnosisConclusion{Solution: "旧方案", SourceScope: diagstate.ScopeBusiness},
		Phase:      diagstate.PhaseBackKb, // 31.7b：confirm 退回重入标记
	}
	sess := newTestSession(t, "kbsearch_b")
	seedLoopState(t, sess, &kbsearchLoopState{
		ProposedDigest: true,
		ProposedByScope: map[string][]string{
			"business": {"d-b1"},
			"history":  {"d-h1"}, // 跨桶不比对
		},
	})
	out, err := n.Execute(context.Background(), stateInput(st), sess)
	require.NoError(t, err)
	// 31.7b 决议 9：business 恢复 docID 去重——重放已由缓存放案快道接管
	// （不再经过检索/提交分支，J7_2 误伤前提消失），真重入重复命中同 doc
	// → 升级 agent 兜底，堵死"否定结论→同结论反复提交"残余循环。
	require.Equal(t, "agent", out["action"])
}

// TestKBSearchNode_Business已输出过滤_部分命中（2026-12-18 用户拍板）：business
// 整体渲染覆盖全部命中——confirm 未解决退回重检索时已输出 doc_id 作为二次查询
// 输出过滤条件；部分新命中 → 只基于新命中出结论并全量登记已输出。
func TestKBSearchNode_Business已输出过滤_部分命中(t *testing.T) {
	r := &stubRetriever{responses: [][]common.RetrievalResult{{
		{Text: "旧文档正文", Score: 0.9, DocID: "d-b1",
			Metadata: map[string]any{"doc_id": "d-b1", "doc_name": "旧手册"}},
		{Text: "新文档正文：检查证书有效期并更换", Score: 0.85, DocID: "d-b2",
			Metadata: map[string]any{"doc_id": "d-b2", "doc_name": "新手册"}},
	}}}
	n := newTestNode(t, false, r, nil)
	st := &diagstate.DiagnosisState{
		Features:   diagstate.DiagnosisFeatures{Symptom: "网关 5xx", Extras: []string{"还不行，报新错误"}},
		Conclusion: diagstate.DiagnosisConclusion{Solution: "旧方案", SourceScope: diagstate.ScopeBusiness},
		Phase:      diagstate.PhaseBackKb, // confirm 退回重入标记（Extras 指纹已变 → 走正常流）
	}
	sess := newTestSession(t, "kbsearch_bp")
	seedLoopState(t, sess, &kbsearchLoopState{
		ProposedDigest:  true,
		ProposedByScope: map[string][]string{"business": {"d-b1"}},
	})
	out, err := n.Execute(context.Background(), stateInput(st), sess)
	require.NoError(t, err)
	require.Equal(t, "confirm", out["action"])
	loop := readLoopState(t, sess)
	require.Contains(t, loop.ProposedByScope["business"], "d-b2", "新命中登记已输出")
	require.Contains(t, loop.ProposedByScope["business"], "d-b1", "旧命中保持登记")
	require.NotContains(t, out["proposal"], "旧文档正文", "结论只基于过滤后的新命中")
}

// TestKBSearchNode_FirstRunNoDedupGate 首跑保底：无已提记录、集合为空
// → 命中照常提交（去重闸门不拦首跑——spec 31.7 §5.1 保底一次执行）。
func TestKBSearchNode_FirstRunNoDedupGate(t *testing.T) {
	r := &stubRetriever{responses: [][]common.RetrievalResult{{
		tripleResult("d1", "收不到消息", "根因", "证书过期", "方案：更换证书"),
	}}}
	n := newTestNode(t, true, r, nil)
	st := &diagstate.DiagnosisState{Features: diagstate.DiagnosisFeatures{Symptom: "收不到消息"}}
	sess := newTestSession(t, "kbsearch_h")
	out, err := n.Execute(context.Background(), stateInput(st), sess)
	require.NoError(t, err)
	require.Equal(t, "confirm", out["action"])
	require.Contains(t, readLoopState(t, sess).ProposedByScope["history"], "d1") // 首跑即登记
}

// TestKBSearchNode_无根因案例直答（2026-12-17 拍板）：无根因键命中行（无根因
// 案例归档形态）不再降级升级——统一走 LLM 渲染正文直答（结论 RootCause 空），
// 过滤去重照常（topDoc 登记桶）。
func TestKBSearchNode_无根因案例直答(t *testing.T) {
	r := &stubRetriever{responses: [][]common.RetrievalResult{{
		{Text: "无根因案例正文：排查步骤说明", Score: 0.92, DocID: "d-nrc",
			Metadata: map[string]any{"doc_id": "d-nrc", "title": "无根因案例"}},
	}}}
	n := newTestNode(t, true, r, nil)
	st := &diagstate.DiagnosisState{
		Features:   diagstate.DiagnosisFeatures{Symptom: "收不到消息"},
		Conclusion: diagstate.DiagnosisConclusion{SourceScope: diagstate.ScopeHistory},
	}
	sess := newTestSession(t, "kbsearch_h")
	out, err := n.Execute(context.Background(), stateInput(st), sess)
	require.NoError(t, err)
	require.Equal(t, "confirm", out["action"], "无根因命中应直答渲染（不降级升级）")
	proposal, _ := out["proposal"].(string)
	require.Contains(t, proposal, "无根因案例正文", "proposal=渲染/降级原文")
	conc := readState(t, sess).Conclusion
	assert.Empty(t, conc.RootCause, "无根因案例结论不带根因段")
	loop := readLoopState(t, sess)
	require.Contains(t, loop.ProposedByScope["history"], "d-nrc", "去重桶照常登记")
}

// TestExtrasDigest_指纹 指纹拼接与空集语义（spec 31.7b 决议 5）
func TestExtrasDigest_指纹(t *testing.T) {
	st := &diagstate.DiagnosisState{}
	st.Features.Extras = []string{"日志空指针", "双机部署"}
	if extrasDigest(st) != "日志空指针\x1f双机部署" {
		t.Fatalf("extrasDigest = %q", extrasDigest(st))
	}
	if extrasDigest(&diagstate.DiagnosisState{}) != "" {
		t.Fatal("empty extras digest should be empty")
	}
	if extrasDigest(nil) != "" {
		t.Fatal("nil state digest should be empty")
	}
}

// TestKBSearchExecute_重放缓存放案 spec 31.7b 决议 6：ProposedDigest 且非重入
// 且本轮未消费卡 → 缓存放案幂等重提交，零检索零改写零 LLM。
func TestKBSearchExecute_重放缓存放案(t *testing.T) {
	r := &stubRetriever{responses: [][]common.RetrievalResult{{
		tripleResult("d1", "收不到消息", "根因", "证书过期", "方案：更换证书"),
	}}}
	rewriteCalled := 0
	n := newTestNode(t, true, r, func(ctx context.Context, st *diagstate.DiagnosisState, q string) (string, error) {
		rewriteCalled++
		return q, nil
	})
	sess := newTestSession(t, "kbsearch_h")
	seedLoopState(t, sess, &kbsearchLoopState{
		ProposedDigest: true,
		LastConclusion: diagstate.DiagnosisConclusion{
			Solution:      "缓存方案全文",
			CitationsText: "来源文本",
		},
	})
	st := &diagstate.DiagnosisState{Features: diagstate.DiagnosisFeatures{Symptom: "收不到消息"}}
	out, err := n.Execute(context.Background(), stateInput(st), sess)
	require.NoError(t, err)
	require.Equal(t, "confirm", out["action"])
	require.Equal(t, "缓存方案全文", out["proposal"])
	require.Equal(t, "来源文本", out["citations"])
	require.Empty(t, r.queries, "重放零检索")
	require.Equal(t, 0, rewriteCalled, "重放零改写")
}

// TestKBSearchExecute_无新增缓存推进 spec 31.7b 决议 7：back 重入且 Extras
// 指纹未变 → 缓存继续——history 用 LastRes 跑判定树推进下一根因；business
// 直达 agent。均零检索零改写。
func TestKBSearchExecute_无新增缓存推进(t *testing.T) {
	t.Run("history_过滤推进下一根因", func(t *testing.T) {
		r := &stubRetriever{}
		n := newTestNode(t, true, r, nil)
		sess := newTestSession(t, "kbsearch_h")
		st := &diagstate.DiagnosisState{
			Features: diagstate.DiagnosisFeatures{Symptom: "收不到消息", Extras: []string{"还是不行"}},
			Phase:    diagstate.PhaseBackKb,
		}
		seedLoopState(t, sess, &kbsearchLoopState{
			ProposedDigest:  true,
			ExtrasDigest:    extrasDigest(st), // 指纹相同=无新增补充
			SentRootCauses:  []string{"证书过期"},
			ProposedByScope: map[string][]string{"history": {"d1"}},
			LastRes: []common.RetrievalResult{
				tripleResult("d1", "收不到消息", "根因", "证书过期", "方案：更换证书"),
				tripleResult("d2", "收不到消息", "根因", "下游限流", "方案：扩容限流阈值"),
			},
		})
		out, err := n.Execute(context.Background(), stateInput(st), sess)
		require.NoError(t, err)
		require.Equal(t, "confirm", out["action"], "SentRootCauses 过滤推进下一根因")
		require.Contains(t, out["proposal"], "扩容限流阈值")
		require.Empty(t, r.queries, "缓存推进零检索")
	})
	t.Run("business_直达agent", func(t *testing.T) {
		r := &stubRetriever{}
		n := newTestNode(t, false, r, nil)
		sess := newTestSession(t, "kbsearch_b")
		st := &diagstate.DiagnosisState{
			Features: diagstate.DiagnosisFeatures{Symptom: "网关 5xx", Extras: []string{"还不行"}},
			Phase:    diagstate.PhaseBackKb,
		}
		seedLoopState(t, sess, &kbsearchLoopState{
			ProposedDigest: true,
			ExtrasDigest:   extrasDigest(st),
		})
		out, err := n.Execute(context.Background(), stateInput(st), sess)
		require.NoError(t, err)
		require.Equal(t, "agent", out["action"])
		require.Empty(t, r.queries, "缓存推进零检索")
	})
}

// TestKBSearchExecute_真补充重检索 spec 31.7b 决议 7：back 重入且 Extras 指纹
// 已变（confirm 产出 supplement 并入）→ 正常改写+重检索。
func TestKBSearchExecute_真补充重检索(t *testing.T) {
	r := &stubRetriever{responses: [][]common.RetrievalResult{{
		tripleResult("d-new", "收不到消息", "根因", "下游限流", "方案：扩容限流阈值"),
	}}}
	rewriteCalled := 0
	n := newTestNode(t, true, r, func(ctx context.Context, st *diagstate.DiagnosisState, q string) (string, error) {
		rewriteCalled++
		return q + "（改写）", nil
	})
	sess := newTestSession(t, "kbsearch_h")
	st := &diagstate.DiagnosisState{
		Features: diagstate.DiagnosisFeatures{Symptom: "收不到消息",
			Extras: []string{"还不行", "高峰期必现，错误码 E-401"}}, // 新补充并入
		Phase: diagstate.PhaseBackKb,
	}
	seedLoopState(t, sess, &kbsearchLoopState{
		ProposedDigest: true,
		ExtrasDigest:   "还不行", // 旧指纹——新增后不同
	})
	out, err := n.Execute(context.Background(), stateInput(st), sess)
	require.NoError(t, err)
	require.Equal(t, "confirm", out["action"])
	require.Equal(t, 1, rewriteCalled, "真补充触发改写")
	require.Equal(t, 1, len(r.queries), "真补充触发重检索")
	loop := readLoopState(t, sess)
	require.Equal(t, extrasDigest(st), loop.ExtrasDigest, "新指纹登记")
}
