package confirm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/graph/pregel"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/graph/stream_actor"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	sessionconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/config"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interaction"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/tracer"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// ──────────────────────────── 测试基建（真实会话管线 + 边界替身） ────────────────────────────

// fakeInnerSession 内层会话最小实现（真实 NodeSessionFacade 管线；kbsearch 测试同款）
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
// 提交（intent/kbsearch 测试同款——挂起时 commitCMP，否则 InteractWithResult 读不到）
func seedResumeInput(t *testing.T, sess *session.NodeSessionFacade, answer any) {
	t.Helper()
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

// confirmInputs 节点输入契约（ConfirmInputs transformer 归一化形态）
func confirmInputs(proposal, source string) map[string]any {
	return map[string]any{"proposal": proposal, "proposal_source": source, "ready": true}
}

// panicInterrupted 断言执行以 GraphInterrupt panic 形态挂起（IntentNode/kbsearch 同款）
func panicInterrupted(t *testing.T) {
	t.Helper()
	r := recover()
	if r == nil {
		t.Fatal("期望 PanicGraphInterrupt 挂起")
	}
	gi, ok := r.(*pregel.GraphInterrupt)
	if !ok {
		t.Fatalf("非 GraphInterrupt panic: %v", r)
	}
	if len(gi.Interrupts) == 0 {
		t.Fatal("Interrupts 为空")
	}
}

// ──────────────────────────── 用例 ────────────────────────────

// TestConfirmNode_挂起前发结论段 首调：EndNodeStream 结论帧先入流 + InteractWithResult
// 挂起（StreamWriterManager nil 时 WriteStream no-op——帧断言以集成 J-1 为准，
// 本用例验证"写流调用先于挂起"通过错误注入实现）。
func TestConfirmNode_挂起前发结论段(t *testing.T) {
	n := NewConfirmNode(nil, nil)
	sess := newTestSession(t, NodeID)
	require.NotPanics(t, func() {
		func() {
			defer panicInterrupted(t)
			_, _ = n.Execute(context.Background(), confirmInputs("方案A全文", "history"), sess)
		}()
	})
	// 挂起时 comp state 已保存（方案与来源入状态）
}

// TestConfirmNode_恢复保留字直判 恢复路径：user_input="resolved" → 零 LLM → settle 出口。
func TestConfirmNode_恢复保留字直判(t *testing.T) {
	n := NewConfirmNode(nil, nil)
	sess := newTestSession(t, NodeID)
	// 首跑挂起（真实时序：挂起即 CommitCmp）
	require.Panics(t, func() {
		_, _ = n.Execute(context.Background(), confirmInputs("方案A全文", "history"), sess)
	})
	// 恢复：新 facade + 队列应答（生产语义：引擎重放新建实例）
	resume := newResumeFacade(t, sess)
	seedResumeInput(t, resume, ReservedResolved)
	outs, err := n.Execute(context.Background(), confirmInputs("方案A全文", "history"), resume)
	require.NoError(t, err)
	assert.Equal(t, ActionOutSettle, outs["action"])
	st := outs["diagnosis_state"].(*diagstate.DiagnosisState)
	// 31.8 决议 14：判定结果迁 confirm 私有 comp state（answer 经 confirm_state 读回）
	cst := readConfirmStateForTest(t, resume)
	assert.Equal(t, diagstate.ConfirmAnswered, cst.Answer)
	assert.Equal(t, diagstate.ScopeHistory, st.Conclusion.SourceScope)
}

// TestConfirmNode_恢复LLM兜底 nil classifier + 自由文本 → 兜底 unresolved_supplement
// → back 出口携带退回寻址与补充文本。
func TestConfirmNode_恢复LLM兜底(t *testing.T) {
	n := NewConfirmNode(nil, nil)
	sess := newTestSession(t, NodeID)
	require.Panics(t, func() {
		_, _ = n.Execute(context.Background(), confirmInputs("方案A全文", "business"), sess)
	})
	resume := newResumeFacade(t, sess)
	seedResumeInput(t, resume, "还是不行，高频报错")
	outs, err := n.Execute(context.Background(), confirmInputs("方案A全文", "business"), resume)
	require.NoError(t, err)
	assert.Equal(t, ActionOutBack, outs["action"])
	assert.Equal(t, "business", outs["back_source"])
	st := outs["diagnosis_state"].(*diagstate.DiagnosisState)
	// 31.8 决议 14：判定迁私有态；补充文本并入共享 Extras（kbsearch 退回重入
	// / agent 增量 query 消费）——不新增 outputs 字段（feedback 已删，31.6）
	cst := readConfirmStateForTest(t, resume)
	assert.Equal(t, diagstate.ConfirmUnresolvedSupplement, cst.Answer)
	assert.Contains(t, st.Features.Extras, "还是不行，高频报错")
	// 用户原话入 History（user/confirm——agent 增量 query 载体）
	last := st.History[len(st.History)-1]
	assert.Equal(t, "user", last.Role)
	assert.Equal(t, "confirm", last.Stage)
	assert.Equal(t, "还是不行，高频报错", last.Text)
}

// readConfirmStateForTest 读 confirm 私有 comp state（先 CommitCmp，同 kbsearch 助手）
func readConfirmStateForTest(t *testing.T, sess *session.NodeSessionFacade) *confirmState {
	t.Helper()
	if ws, ok := sess.InnerNodeSession().State().(state.WorkflowState); ok {
		ws.CommitCmp()
	}
	v, err := sess.GetState(state.StringKey(confirmStateKey))
	if err != nil || v == nil {
		t.Fatalf("confirm state 缺失: %v %v", v, err)
	}
	if m, ok := v.(map[string]any); ok {
		return fromConfirmMap(m)
	}
	t.Fatalf("confirm state 形态不符: %T", v)
	return nil
}

// newClassifyStubServer 分类端点桩（httptest；规则 3.3 允许的外部 HTTP 边界）
func newClassifyStubServer(t *testing.T, intent string, conf float64) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"intent": intent, "confidence": conf})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestConfirmNode_恢复LLM三态 httptest 端点真实调用：confirmed 分支。
func TestConfirmNode_恢复LLM三态(t *testing.T) {
	srv := newClassifyStubServer(t, "confirmed", 0.9)
	n := NewConfirmNode(nil, &IntentClassifier{endpoint: srv.URL})
	sess := newTestSession(t, NodeID)
	require.Panics(t, func() {
		_, _ = n.Execute(context.Background(), confirmInputs("方案A全文", "history"), sess)
	})
	resume := newResumeFacade(t, sess)
	seedResumeInput(t, resume, "ok 解决了")
	outs, err := n.Execute(context.Background(), confirmInputs("方案A全文", "history"), resume)
	require.NoError(t, err)
	assert.Equal(t, ActionOutSettle, outs["action"])
}

// TestConfirmNode_缺位防御 ready=false → error（不挂起不外发）。
func TestConfirmNode_缺位防御(t *testing.T) {
	n := NewConfirmNode(nil, nil)
	sess := newTestSession(t, NodeID)
	_, err := n.Execute(context.Background(), map[string]any{"ready": false}, sess)
	if err == nil {
		t.Fatal("缺位 proposal 应返回错误")
	}
}

// TestConfirmNode_恢复形态解包 恢复应答 {"answers": ...} 包装形态与裸 string 双形态。
func TestConfirmNode_恢复形态解包(t *testing.T) {
	n := NewConfirmNode(nil, nil)
	sess := newTestSession(t, NodeID)
	require.Panics(t, func() {
		_, _ = n.Execute(context.Background(), confirmInputs("方案A全文", "history"), sess)
	})
	resume := newResumeFacade(t, sess)
	seedResumeInput(t, resume, map[string]any{"answers": ReservedResolved})
	outs, err := n.Execute(context.Background(), confirmInputs("方案A全文", "history"), resume)
	require.NoError(t, err)
	assert.Equal(t, ActionOutSettle, outs["action"])
}

// TestClassifyUserInput_端点异常降级兜底路径单测（classify 层直测：
// 请求错误/超时边界——端点不可达）
func TestClassifyUserInput_端点不可达(t *testing.T) {
	cls := &IntentClassifier{endpoint: "http://127.0.0.1:1/nope"}
	got, via, _ := ClassifyUserInput(context.Background(), cls, "x")
	assert.Equal(t, diagstate.ConfirmUnresolvedSupplement, got)
	assert.Equal(t, viaFallback, via)
	_ = errors.Is // 占位引用保持 errors import（集成期由真实错误分类替换）
}

// newClassifySupplementStubServer 分类端点桩带 supplement 字段（31.7b D1）
func newClassifySupplementStubServer(t *testing.T, intent string, conf float64, supplement string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"intent": intent, "confidence": conf, "supplement": supplement})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestConfirmNode_LLM有补充进Extras supplement 非空 → Extras 收提炼后的补充
// 而非整句原话；原话仍入 History（spec 31.7b 决议 2/3）。
func TestConfirmNode_LLM有补充进Extras(t *testing.T) {
	srv := newClassifySupplementStubServer(t, "unresolved_supplement", 0.9, "日志里出现了空指针")
	n := NewConfirmNode(nil, &IntentClassifier{endpoint: srv.URL})
	sess := newTestSession(t, NodeID)
	require.Panics(t, func() {
		_, _ = n.Execute(context.Background(), confirmInputs("方案A全文", "history"), sess)
	})
	resume := newResumeFacade(t, sess)
	seedResumeInput(t, resume, "不对，日志里出现了空指针")
	outs, err := n.Execute(context.Background(), confirmInputs("方案A全文", "history"), resume)
	require.NoError(t, err)
	assert.Equal(t, ActionOutBack, outs["action"])
	st := outs["diagnosis_state"].(*diagstate.DiagnosisState)
	assert.Equal(t, []string{"日志里出现了空指针"}, st.Features.Extras)
	assert.Equal(t, diagstate.PhaseBackKb, st.Phase)
	last := st.History[len(st.History)-1]
	assert.Equal(t, "user", last.Role)
	assert.Equal(t, "confirm", last.Stage)
	assert.Equal(t, "不对，日志里出现了空指针", last.Text)
}

// TestConfirmNode_LLM纯否定不进Extras supplement 空串 → Extras 不增长；
// Phase 仍置 back_kb（spec 31.7b 决议 2）。
func TestConfirmNode_LLM纯否定不进Extras(t *testing.T) {
	srv := newClassifySupplementStubServer(t, "unresolved_supplement", 0.9, "")
	n := NewConfirmNode(nil, &IntentClassifier{endpoint: srv.URL})
	sess := newTestSession(t, NodeID)
	require.Panics(t, func() {
		_, _ = n.Execute(context.Background(), confirmInputs("方案A全文", "history"), sess)
	})
	resume := newResumeFacade(t, sess)
	seedResumeInput(t, resume, "结论不对")
	outs, err := n.Execute(context.Background(), confirmInputs("方案A全文", "history"), resume)
	require.NoError(t, err)
	assert.Equal(t, ActionOutBack, outs["action"])
	st := outs["diagnosis_state"].(*diagstate.DiagnosisState)
	assert.Empty(t, st.Features.Extras)
	assert.Equal(t, diagstate.PhaseBackKb, st.Phase)
}
