package confirm

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow"
	flow "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/components/flow"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// ──────────────────────────── 测试基建 ────────────────────────────

// actionComp / actionComposable 复用 inputs_test.go 同名桩（真实链 harness 同款）。

// confirmOuts confirm 节点产出形态（action + back_source）
func confirmOuts(action, backSource string) map[string]any {
	outs := map[string]any{"action": action}
	if backSource != "" {
		outs["back_source"] = backSource
	}
	return outs
}

// ──────────────────────────── 用例 ────────────────────────────

// TestConfirmRouter_Select 两行表 + ProposalSource 寻址（真实链：confirm 节点
// 提交 outputs → NewConfirmRouter.Select 查表）。
func TestConfirmRouter_Select(t *testing.T) {
	cases := []struct {
		name string
		outs map[string]any
		want string
	}{
		{"confirmed→settle", confirmOuts(ActionOutSettle, ""), NodeSettle},
		{"未解决退回 history", confirmOuts(ActionOutBack, string(diagstate.ScopeHistory)), NodeKBSearchHistory},
		{"未解决退回 business", confirmOuts(ActionOutBack, string(diagstate.ScopeBusiness)), NodeKBSearchBusiness},
		{"agent 退回真节点（31.6 接回）", confirmOuts(ActionOutBack, string(diagstate.ScopeAgent)), NodeAgent},
		{"未知 action 降级 settle", confirmOuts("bogus", ""), NodeSettle},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := NewConfirmRouter()
			w := workflow.NewWorkflow(nil)
			w.SetStartComp(NodeID, &actionComposable{exec: &actionComp{outs: tc.outs}},
				nil, nil, nil)
			// 退回目标 dummy 节点 + settle 终组件（路由可达性；graph_router_test 同款）
			w.AddWorkflowComp(NodeKBSearchHistory, &actionComposable{exec: &actionComp{outs: map[string]any{}}}, nil, nil, nil, nil, nil, nil, 0, -1.0, nil, nil)
			w.AddWorkflowComp(NodeKBSearchBusiness, &actionComposable{exec: &actionComp{outs: map[string]any{}}}, nil, nil, nil, nil, nil, nil, 0, -1.0, nil, nil)
			w.AddWorkflowComp(NodeAgent, &actionComposable{exec: &actionComp{outs: map[string]any{}}}, nil, nil, nil, nil, nil, nil, 0, -1.0, nil, nil) // 31.6 接回
			endCfg, cfgErr := flow.NewEndConfig("completed")
			require.NoError(t, cfgErr)
			endComp, compErr := flow.NewEnd(endCfg)
			require.NoError(t, compErr)
			w.SetEndComp(NodeSettle, endComp, nil, nil, nil, nil, "batch", nil)
			w.AddConditionalConnection(NodeID, r)
			sess := session.NewSession(session.WithEnvs(map[string]any{}))
			_, err := w.Invoke(context.Background(), map[string]any{}, sess, nil, nil)
			require.NoError(t, err)
			targets, serr := r.Select(context.Background(), nil)
			require.NoError(t, serr)
			assert.Equal(t, []string{tc.want}, targets)
		})
	}
}
