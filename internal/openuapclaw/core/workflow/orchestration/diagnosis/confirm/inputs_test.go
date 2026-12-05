package confirm

import (
	"context"
	"testing"

	graph "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/graph"
	graphexe "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/graph/executable"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ──────────────────────────── 测试桩 ────────────────────────────

// fakeReadable 探测输入桩：内存 map 直读（与 io_state transformer 视图同键形态——
// 真实链校准用例 TestConfirmInputs_RealChain 钉死单层平铺形态，本桩保持同构）。
type fakeReadable struct{ data map[string]any }

func (f *fakeReadable) Get(key state.StateKey) any { return f.data[key.String()] }

func (f *fakeReadable) GetByPrefix(key state.StateKey, nested string) any {
	return f.data[key.String()]
}

// nodeOuts 构造单节点 io_state 形态（单层平铺：键=节点 id，值=outputs——
// 真实链校准 TestConfirmInputs_RealChain 实证，引擎 preInvoke 取数链已解包）。
func nodeOuts(outputs map[string]any, nodeID string) map[string]any {
	return map[string]any{nodeID: outputs}
}

// stMap diagnosis_state 序列化形态快捷构造（31.8：结论载体 Solution）。
func stMap(proposal string, src diagstate.DiagnosisScope) map[string]any {
	st := diagstate.DiagnosisState{Conclusion: diagstate.DiagnosisConclusion{Solution: proposal, SourceScope: src}}
	return st.Serialize()
}

// ──────────────────────────── 表驱动用例 ────────────────────────────

// TestProbeProposal_深度序探测 深度优先序（agent→business→history）：深层非空
// 即最新（单调链只进不退），浅层陈旧值落选；全空 = 缺位。
func TestProbeProposal_深度序探测(t *testing.T) {
	agentState := stMap("agent 结论", diagstate.ScopeAgent)
	bizState := stMap("业务库方案", diagstate.ScopeBusiness)
	histState := stMap("历史旧方案", diagstate.ScopeHistory)

	data := map[string]any{}
	for k, v := range nodeOuts(map[string]any{diagstate.StateKey(): agentState}, scopeNodeID[diagstate.ScopeAgent]) {
		data[k] = v
	}
	for k, v := range nodeOuts(map[string]any{diagstate.StateKey(): bizState}, scopeNodeID[diagstate.ScopeBusiness]) {
		data[k] = v
	}
	for k, v := range nodeOuts(map[string]any{diagstate.StateKey(): histState}, scopeNodeID[diagstate.ScopeHistory]) {
		data[k] = v
	}

	cases := []struct {
		name    string
		data    map[string]any
		wantSrc diagstate.DiagnosisScope
		wantTxt string
		wantOK  bool
	}{
		{"agent 命中优先于深层序", data, diagstate.ScopeAgent, "agent 结论", true},
		{"仅 business 命中", onlyScope(data, diagstate.ScopeBusiness), diagstate.ScopeBusiness, "业务库方案", true},
		{"仅 history 命中", onlyScope(data, diagstate.ScopeHistory), diagstate.ScopeHistory, "历史旧方案", true},
		{"全空缺位", map[string]any{}, "", "", false},
		{"空 proposal 视为缺位", nodeOuts(map[string]any{diagstate.StateKey(): stMap("", diagstate.ScopeHistory)}, scopeNodeID[diagstate.ScopeHistory]), "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			proposal, src, _, ok := ProbeProposal(&fakeReadable{data: tc.data})
			if ok != tc.wantOK || src != tc.wantSrc {
				t.Fatalf("src=%q ok=%v want=%q/%v", src, ok, tc.wantSrc, tc.wantOK)
			}
			if proposal != tc.wantTxt {
				t.Fatalf("proposal=%q want=%q", proposal, tc.wantTxt)
			}
		})
	}
}

// onlyScope 只保留指定 scope 的节点命名空间（其余键删除）。
func onlyScope(data map[string]any, keep diagstate.DiagnosisScope) map[string]any {
	out := map[string]any{}
	for k, v := range data {
		if k == scopeNodeID[keep] {
			out[k] = v
		}
	}
	return out
}

// TestConfirmInputs_Transformer 装配注册形态：统一 inputs map + ready 标记。
func TestConfirmInputs_Transformer(t *testing.T) {
	data := nodeOuts(map[string]any{diagstate.StateKey(): stMap("方案X", diagstate.ScopeBusiness)}, scopeNodeID[diagstate.ScopeBusiness])
	inputs := ConfirmInputs()(&fakeReadable{data: data})
	if inputs["proposal"] != "方案X" || inputs["ready"] != true {
		t.Fatalf("inputs=%+v", inputs)
	}
	if inputs["proposal_source"] != string(diagstate.ScopeBusiness) {
		t.Fatalf("source=%v", inputs["proposal_source"])
	}
	empty := ConfirmInputs()(&fakeReadable{data: map[string]any{}})
	if empty["ready"] != false || empty["proposal"] != "" {
		t.Fatalf("缺位形态=%+v", empty)
	}
}

// ──────────────────────────── 真实链校准基建 ────────────────────────────

// actionComp 叶组件桩：invoke 原样返回预置 outputs（graph_router_test.go 同款，
// 包内自足复制）。
type actionComp struct {
	graphexe.BaseExecutable[map[string]any, map[string]any]
	outs map[string]any
}

// OnInvoke 返回预置 outputs。
func (c *actionComp) OnInvoke(ctx context.Context, inputs map[string]any,
	sess session.InnerSession, kwargs map[string]any) (map[string]any, error) {
	return c.outs, nil
}

// actionComposable 组合面：AddComponent 直注册 + ToExecutable 自返回。
type actionComposable struct {
	exec *actionComp
}

// AddComponent 将自身注册进图。
func (f *actionComposable) AddComponent(g *graph.PregelGraph, nodeID string, waitForAll bool) error {
	opts := []graph.AddNodeOption{}
	if waitForAll {
		opts = append(opts, graph.WithWaitForAll())
	}
	g.AddNode(nodeID, f.exec, opts...)
	return nil
}

// ToExecutable 产出可执行体。
func (f *actionComposable) ToExecutable() graphexe.GeneralExecutor { return f.exec }

// ──────────────────────────── 真实链校准 ────────────────────────────

// TestConfirmInputs_RealChain 真实引擎链校准（graph_router_test.go 同款 harness）：
// 上游节点 outputs 经 io_state 提交（SetOutputs 双层嵌套），confirm 侧
// inputsSchema=ConfirmInputs() 经引擎 preInvoke 取数——钉死键形态与取数语义。
func TestConfirmInputs_RealChain(t *testing.T) {
	captured := map[string]any{}
	capComp := &captureComposable{capture: &captured}
	st := diagstate.DiagnosisState{Conclusion: diagstate.DiagnosisConclusion{
		Solution: "真实链方案", SourceScope: diagstate.ScopeBusiness}}

	w := workflow.NewWorkflow(nil)
	// 上游节点用真实探测序内的 id（kbsearch_business）——ProbeProposal 只认
	// 三上游命名空间（scopeNodeID）
	w.SetStartComp(scopeNodeID[diagstate.ScopeBusiness], &actionComposable{exec: &actionComp{outs: map[string]any{
		diagstate.StateKey(): st.Serialize(),
	}}}, nil, nil, nil)
	w.AddWorkflowComp(NodeID, capComp, nil, ConfirmInputs(), nil, nil, nil, nil, 0, -1.0, nil, nil)
	w.AddConnection([]string{scopeNodeID[diagstate.ScopeBusiness]}, NodeID)
	sess := session.NewSession(session.WithEnvs(map[string]any{}))
	_, err := w.Invoke(context.Background(), map[string]any{}, sess, nil, nil)
	require.NoError(t, err)

	assert.Equal(t, "真实链方案", captured["proposal"])
	assert.Equal(t, string(diagstate.ScopeBusiness), captured["proposal_source"])
	assert.Equal(t, true, captured["ready"])
}

// captureComposable 捕获 inputs 的叶组件桩（真实引擎取数链钉死用）。
type captureComposable struct {
	graphexe.BaseExecutable[map[string]any, map[string]any]
	capture *map[string]any
}

// OnInvoke 捕获引擎归一化后的 inputs。
func (c *captureComposable) OnInvoke(_ context.Context, inputs map[string]any,
	_ session.InnerSession, _ map[string]any) (map[string]any, error) {
	*c.capture = inputs
	return map[string]any{}, nil
}

// AddComponent 注册进图。
func (c *captureComposable) AddComponent(g *graph.PregelGraph, nodeID string, waitForAll bool) error {
	opts := []graph.AddNodeOption{}
	if waitForAll {
		opts = append(opts, graph.WithWaitForAll())
	}
	g.AddNode(nodeID, c, opts...)
	return nil
}

// ToExecutable 产出可执行体。
func (c *captureComposable) ToExecutable() graphexe.GeneralExecutor { return c }
