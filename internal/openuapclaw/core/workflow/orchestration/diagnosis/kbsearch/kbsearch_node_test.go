package kbsearch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	// 31.5b 恢复注入新契约：workflow_state 域按节点路由 {nodeID: answer}
	nodeID := ""
	if ep, ok := sess.InnerNodeSession().(interfaces.ExecutableIDProvider); ok {
		nodeID = ep.ExecutableID()
	}
	ws.UpdateAndCommitWorkflowState(map[string]any{interaction.InteractiveInputKey: map[string]any{nodeID: answer}})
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

// tripleResult 三元组 chunk 检索结果（metadata.triple 契约：graph_kb.go:427）
func tripleResult(docID, subject, predicate, object string, text string) common.RetrievalResult {
	tr := common.Triple{Subject: subject, Predicate: predicate, Object: object,
		Metadata: map[string]any{"doc_id": docID, "chunk_id": "c-" + docID}}
	tj, _ := json.Marshal(tr)
	return common.RetrievalResult{Text: text, Score: 0.9, DocID: docID,
		Metadata: map[string]any{"triple": string(tj)}}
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

// TestHistoryKBSearchNode_多向挂起恢复 双根因 → 判别卡挂起 → 恢复（引擎重放，
// Interact 同一调用点同步取应答）→ 归并 → 重检索单向（自然中断流程，零节点级挂起状态）
func TestHistoryKBSearchNode_多向挂起恢复(t *testing.T) {
	r := &stubRetriever{responses: [][]common.RetrievalResult{
		// 第一轮：双方向（挂起）
		{tripleResult("d1", "收不到消息", "根因", "证书过期", "方案A"),
			tripleResult("d2", "收不到消息", "根因", "下游限流", "方案B")},
		// 恢复重放首轮：仍双方向（确定性检索；引擎重放到 Interact 调用点同步取应答）
		{tripleResult("d1", "收不到消息", "根因", "证书过期", "方案A"),
			tripleResult("d2", "收不到消息", "根因", "下游限流", "方案B")},
		// 归并后重检索：单向
		{tripleResult("d1", "收不到消息", "根因", "证书过期", "方案：更换证书")},
	}}
	cfg := diagstate.LoadWorkflowConfig(t.TempDir())
	cfg.GuidanceRoundsLimit = 3 // 2 轮引导余量（恢复轮 rounds=1 < limit-1=2 → 再引导）
	deps := RetrievalDeps{KB: newTestGraphKB(t, r), History: true}
	g := guidance.NewGuidanceRuntimeWithInvoke(func(ctx context.Context, prompt string) (string, error) {
		return `{"questions":[{"question":"偶发还是必现？","options":[{"label":"偶发","value":"偶发"},{"label":"必现","value":"必现"}],"multi_select":false,"header":"频率"}]}`, nil
	})
	n := NewHistoryKBSearchNode(cfg, deps, g, nil)
	sess := newTestSession(t, "kbsearch_h")
	st := &diagstate.DiagnosisState{Features: diagstate.DiagnosisFeatures{Symptom: "收不到消息"}}

	func() {
		defer assertInterrupt(t, nil)()
		_, _ = n.Execute(context.Background(), stateInput(st), sess) // 首调挂起（panic）
	}()
	saved := readState(t, sess)
	loop := readLoopState(t, sess)
	require.Equal(t, 1, saved.GuidanceRounds) // 挂起路径轮数保留
	require.Len(t, loop.RecallCandidates, 2)

	// 恢复（2026-12-16 语义修正）：Phase 快道消费应答归并 Extras → 主流程
	// 重检索（BatchRetrieve 弹序：恢复轮仍返回双案例多向）→ 判定树发卡循环
	// → 第二张兜底卡挂起（正确行为：SentRootCauses 过滤推进 + 轮数守卫约束）
	sess2 := newResumeFacade(t, sess)
	seedResumeInput(t, sess2, map[string]any{"answers": map[string]any{"偶发还是必现？": "偶发"}})
	_, suspendErr := func() (o map[string]any, e error) {
		defer func() {
			if r := recover(); r != nil {
				e = fmt.Errorf("suspended: %v", r)
			}
		}()
		return n.Execute(context.Background(), stateInput(saved), sess2)
	}()
	require.Error(t, suspendErr, "恢复轮第二张兜底卡挂起（发卡循环）")
	saved2 := readState(t, sess2)
	require.Contains(t, saved2.Features.Extras, "偶发") // 应答并入 Extras
	require.Equal(t, 1, saved2.GuidanceRounds)        // ++/-- 配对回退保持
	loop2 := readLoopState(t, sess2)
	require.Contains(t, strings.Join(loop2.SentRootCauses, ","), "证书过期") // 发卡游标推进
	require.Equal(t, diagstate.PhaseCardPending, saved2.Phase)           // Phase 停在挂起
	require.NotNil(t, loop2.LastCard, "第二张卡快照已缓存")                       // 重放缓存就位
}

// TestHistoryKBSearchNode_无命中改写升级 Extras 非空 → 改写重查一次 → 仍无命中升级
func TestHistoryKBSearchNode_无命中改写升级(t *testing.T) {
	r := &stubRetriever{responses: [][]common.RetrievalResult{{}, {}}}
	rewriteCalled := 0
	n := newTestNode(t, true, r, func(ctx context.Context, q string) (string, error) {
		rewriteCalled++
		return q + "（改写：高峰期 推送服务 TLS）", nil
	})
	st := &diagstate.DiagnosisState{Features: diagstate.DiagnosisFeatures{
		Symptom: "收不到消息", Extras: []string{"偶发"}}}
	sess := newTestSession(t, "kbsearch_h")
	out, err := n.Execute(context.Background(), stateInput(st), sess)
	require.NoError(t, err)
	require.Equal(t, "upgrade_business", out["action"])
	require.Equal(t, 1, rewriteCalled)                              // 改写恰好一次
	require.Equal(t, 2, len(r.queries))                             // 原查询 + 改写查询各检索一次
	require.Contains(t, readLoopState(t, sess).RewrittenCore, "改写") // 改写产物入 loop state
	require.True(t, readLoopState(t, sess).RewriteLatched)
}

// TestHistoryKBSearchNode_无命中无补充直接升级 Extras 空 → skip 改写（no_supplement）直接升级
func TestHistoryKBSearchNode_无命中无补充直接升级(t *testing.T) {
	r := &stubRetriever{responses: [][]common.RetrievalResult{{}}}
	rewriteCalled := 0
	n := newTestNode(t, true, r, func(ctx context.Context, q string) (string, error) {
		rewriteCalled++
		return q, nil
	})
	st := &diagstate.DiagnosisState{Features: diagstate.DiagnosisFeatures{Symptom: "收不到消息"}}
	out, err := n.Execute(context.Background(), stateInput(st), newTestSession(t, "kbsearch_h"))
	require.NoError(t, err)
	require.Equal(t, "upgrade_business", out["action"])
	require.Equal(t, 0, rewriteCalled) // 无补充不改写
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

// TestAggregateCandidates_归类谓词 主 spec §5.3 合法边表谓词"归类"（表象→根因类别）
// 必须命中聚合——SettleNode 沉淀构造的标准谓词形态
func TestAggregateCandidates_归类谓词(t *testing.T) {
	res := []common.RetrievalResult{
		tripleResult("d1", "收不到消息", "归类", "证书过期", "方案：更换证书"),
		tripleResult("d2", "收不到消息", "影响", "证书过期", "组件关系"),
	}
	cands := AggregateCandidates(res)
	require.Equal(t, []string{"证书过期"}, candidateRoots(cands), "归类命中、影响不产候选")
}

// candidateRoots 候选根因值列表（断言助手）
func candidateRoots(cands []diagstate.RootCauseCandidate) []string {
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
	n := newTestNode(t, true, r, func(ctx context.Context, q string) (string, error) {
		rewriteCalled++
		return q + "（改写）", nil
	})
	st := &diagstate.DiagnosisState{
		Features: diagstate.DiagnosisFeatures{Symptom: "收不到消息",
			Extras: []string{"补充：高峰期必现，错误码 E-401"}}, // confirm 已并入
		Conclusion: diagstate.DiagnosisConclusion{Solution: "旧方案", SourceScope: diagstate.ScopeHistory},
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
	// 31.5b 契约更新（J7_2 实证）：business 域去自 dedup——提交幂等支撑
	// ConfirmNode 挂起引擎全图重放（二次执行不得把刚提交结论误判"无新结论"
	// →agent 缺位→方案段丢失）；"已提出转升级"语义由上游 history 层 dedup
	// 承担。business 重入照常重新提交（ConfirmNode Presented 防重播兜底）。
	require.Equal(t, "confirm", out["action"])
	require.Equal(t, "业务库方案", out["proposal"])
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
