package settle

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	sessionconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/config"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/graph/stream_actor"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/tracer"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// ──────────────────────────── 测试基建（真实会话管线 + 边界替身） ────────────────────────────

// settleInnerSession 内层会话最小实现（真实 NodeSessionFacade 管线；kbsearch 同款）
type settleInnerSession struct {
	id string
}

func (f *settleInnerSession) Config() sessionconfig.SessionConfig {
	return sessionconfig.NewSessionConfig(context.Background())
}
func (f *settleInnerSession) State() state.SessionState { return state.NewInMemoryWorkflowState() }
func (f *settleInnerSession) Tracer() *tracer.Tracer    { return nil }
func (f *settleInnerSession) StreamWriterManager() *stream.StreamWriterManager {
	return nil
}
func (f *settleInnerSession) SessionID() string                              { return f.id }
func (f *settleInnerSession) Checkpointer() interfaces.Checkpointer          { return nil }
func (f *settleInnerSession) ActorManager() *stream_actor.ActorManager       { return nil }
func (f *settleInnerSession) Close() error                                   { return nil }

// newSettleTestSession 真实 NodeSessionFacade（kbsearch newTestSession 同款管线）
func newSettleTestSession(t *testing.T, nodeID string) *session.NodeSessionFacade {
	t.Helper()
	parent := &settleInnerSession{id: "s1"}
	vsess := session.NewWorkflowVertexSession(parent, nodeID, nodeID, false)
	compSess, err := session.NewComponentSession(vsess, false)
	if err != nil {
		t.Fatal(err)
	}
	return compSess
}

// readSettleState comp state 读回（先 CommitCmp——直返路径提交模拟）
func readSettleState(t *testing.T, sess *session.NodeSessionFacade) *diagstate.DiagnosisState {
	t.Helper()
	if ws, ok := sess.InnerNodeSession().State().(state.WorkflowState); ok {
		ws.CommitCmp()
	}
	v, err := sess.GetState(state.StringKey(diagstate.StateKey()))
	if err != nil || v == nil {
		t.Fatalf("settle 状态缺失: %v %v", v, err)
	}
	if m, ok := v.(map[string]any); ok {
		if st := diagstate.FromMap(m); st != nil {
			return st
		}
	}
	t.Fatalf("settle 状态形态不符: %T", v)
	return nil
}

// newSpyNode 构造带可观测 EvolveFn 的节点（复用 archive 桩 KB）
func newSpyNode(t *testing.T) (*SettleNode, *Deps, *session.NodeSessionFacade) {
	t.Helper()
	kb, _ := newArchiveKB(t)
	d := &Deps{KB: kb, Lookup: stubLookupEmpty(), SymptomNeighbor: stubNeighbor(), RootCauseNeighbor: stubNeighbor(),
		Extract: stubExtractRT()}
	return NewSettleNodeComponent(d), d, newSettleTestSession(t, "settle")
}

// ──────────────────────────── 用例 ────────────────────────────

// TestSettleNode_Execute_AgentPath 表驱动分流：agent 路径全量归档 + 演进信号 +
// settle_done 出口 + 状态落盘
func TestSettleNode_Execute_AgentPath(t *testing.T) {
	n, _, sess := newSpyNode(t)
	evolved := false
	n.deps.EvolveFn = func(ctx context.Context, st *diagstate.DiagnosisState) { evolved = true }
	out, err := n.Execute(context.Background(),
		map[string]any{"diagnosis_state": stubState(diagstate.ScopeAgent, nil)}, sess)
	require.NoError(t, err)
	assert.Equal(t, ActionOutSettleDone, out["action"])
	require.True(t, evolved, "agent 表项演进信号触发")
	st := readSettleState(t, sess)
	assert.Equal(t, diagstate.ScopeAgent, st.Conclusion.SourceScope)
	assert.NotEmpty(t, st.Trail)
}

// TestSettleNode_Execute_HitCountPath history 命中路径：bump 分流（零新案例）+
// 出口动作一致
func TestSettleNode_Execute_HitCountPath(t *testing.T) {
	kb, idx := newArchiveKB(t)
	existingEdge := edgeTriple("推送收不到", "归类", "证书过期")
	existingEdge.Metadata = map[string]any{"case_doc_id": "case_001", "hit_count": 3}
	n := NewSettleNodeComponent(&Deps{KB: kb,
		Lookup: stubLookup(map[string][]common.Triple{"case_001": {existingEdge}}),
		SymptomNeighbor: stubNeighbor(), RootCauseNeighbor: stubNeighbor()})
	out, err := n.Execute(context.Background(),
		map[string]any{"diagnosis_state": stubState(diagstate.ScopeHistory, []string{"case_001"})},
		newSettleTestSession(t, "settle"))
	require.NoError(t, err)
	assert.Equal(t, ActionOutSettleDone, out["action"])
	require.Len(t, idx.calls, 1, "hit_count 路径零新案例（仅边 bump 副本）")
}

// TestSettleNode_EvolveFnNil_跳过 EvolveFn nil（未装配）→ 不 panic 照常归档
func TestSettleNode_EvolveFnNil_跳过(t *testing.T) {
	kb, idx := newArchiveKB(t)
	n := NewSettleNodeComponent(&Deps{KB: kb, Lookup: stubLookupEmpty(),
		SymptomNeighbor: stubNeighbor(), RootCauseNeighbor: stubNeighbor(), Extract: stubExtractRT()})
	out, err := n.Execute(context.Background(),
		map[string]any{"diagnosis_state": stubState(diagstate.ScopeAgent, nil)},
		newSettleTestSession(t, "settle"))
	require.NoError(t, err)
	assert.Equal(t, ActionOutSettleDone, out["action"])
	assert.NotEmpty(t, idx.calls)
}

// TestSettleNode_缺位装配跳过 deps/KB nil（缺位装配形态）→ 沉淀跳过终态照常
func TestSettleNode_缺位装配跳过(t *testing.T) {
	n := NewSettleNodeComponent(&Deps{KB: nil})
	out, err := n.Execute(context.Background(),
		map[string]any{"diagnosis_state": stubState(diagstate.ScopeAgent, nil)},
		newSettleTestSession(t, "settle"))
	require.NoError(t, err)
	assert.Equal(t, ActionOutSettleDone, out["action"])
}

// TestSettleNode_降级路径 抽取运行时 nil → 降级归档不中断（运行时验证 degraded 标记）
func TestSettleNode_降级路径(t *testing.T) {
	kb, _ := newArchiveKB(t)
	n := NewSettleNodeComponent(&Deps{KB: kb, Lookup: stubLookupEmpty(), SymptomNeighbor: stubNeighbor(), RootCauseNeighbor: stubNeighbor()})
	sess := newSettleTestSession(t, "settle")
	out, err := n.Execute(context.Background(),
		map[string]any{"diagnosis_state": stubState(diagstate.ScopeAgent, nil)}, sess)
	require.NoError(t, err)
	assert.Equal(t, ActionOutSettleDone, out["action"])
	st := readSettleState(t, sess)
	assert.Contains(t, st.Trail[len(st.Trail)-1], "degraded=true")
}

// TestSettleNode_空结论不沉淀 agent 缺位直达 settle（Conclusion 空）→ 跳过归档
// 零写入（"确认解决即沉淀"语义要求存在被确认的结论）
func TestSettleNode_空结论不沉淀(t *testing.T) {
	kb, idx := newArchiveKB(t)
	n := NewSettleNodeComponent(&Deps{KB: kb, Lookup: stubLookupEmpty(),
		SymptomNeighbor: stubNeighbor(), RootCauseNeighbor: stubNeighbor(), Extract: stubExtractRT()})
	st := &diagstate.DiagnosisState{
		Features: diagstate.DiagnosisFeatures{Symptom: "推送收不到"},
		Input:    diagstate.ProblemInput{Title: "推送收不到"},
		// Conclusion 零值（agent 缺位）
	}
	sess := newSettleTestSession(t, "settle")
	out, err := n.Execute(context.Background(), map[string]any{"diagnosis_state": st}, sess)
	require.NoError(t, err)
	assert.Equal(t, ActionOutSettleDone, out["action"])
	assert.Empty(t, idx.calls, "空结论零写入")
	fin := readSettleState(t, sess)
	assert.Contains(t, fin.Trail[len(fin.Trail)-1], "skipped")
}
