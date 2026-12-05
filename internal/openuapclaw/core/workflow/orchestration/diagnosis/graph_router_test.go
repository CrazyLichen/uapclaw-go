package diagnosis

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	graph "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/graph"
	graphexe "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/graph/executable"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow"
	flow "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/components/flow"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/kbsearch"
)

// actionComp 叶组件桩：invoke 原样返回预置 outputs（仅承载 action 契约，
// 引擎调度/io_state 提交/条件边路由全真实链）。
type actionComp struct {
	graphexe.BaseExecutable[map[string]any, map[string]any]
	outs map[string]any
}

// OnInvoke 返回预置 outputs（action 契约载体）。
func (c *actionComp) OnInvoke(ctx context.Context, inputs map[string]any,
	sess session.InnerSession, kwargs map[string]any) (map[string]any, error) {
	return c.outs, nil
}

// actionComposable 组合面：AddComponent 直注册 + ToExecutable 自返回
// （WorkflowComponent 基座同形，测试内联避免依赖组件基座构造链）。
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

// TestRouter_表驱动分发 逐 action 断言目标（真 Workflow Invoke 链：
// 节点 outputs 经 io_state 提交，router SetSession 捕获会话后 Select 查表）。
func TestRouter_表驱动分发(t *testing.T) {
	cases := []struct {
		action  string
		wantHit []string // 命中的路由目标（缺位/非法 → settle 终组件占位 = 边界出口）
	}{
		{kbsearch.ActionOutConfirm, []string{NodeConfirm}}, // 31.7 接回：confirm 真节点
		{kbsearch.ActionOutUpgradeBusiness, []string{"kbsearch_business"}},
		{kbsearch.ActionOutAgent, []string{NodeAgent}}, // 31.6 接回：agent 真节点
		{"bogus", []string{"settle"}},
	}
	for _, tc := range cases {
		t.Run(tc.action, func(t *testing.T) {
			r := NewDiagnosisRouter("kbsearch_history")
			w := workflow.NewWorkflow(nil)
			w.SetStartComp(NodeKBSearchHistory, &actionComposable{exec: &actionComp{outs: map[string]any{
				"action": tc.action,
			}}}, nil, nil, nil)
			// 缺位出口落点：settle 终组件占位（flow.End no-op；31.6 起 agent
			// 已接回，agent 表项落点=NodeAgent——测试图注册占位节点可达性）
			endCfg, err := flow.NewEndConfig("completed")
			require.NoError(t, err)
			endComp, err := flow.NewEnd(endCfg)
			require.NoError(t, err)
			w.SetEndComp("settle", endComp, nil, nil, nil, nil, "batch", nil)
			// upgrade_business / confirm 目标节点注册（路由可达性；31.7 confirm 接回）
			w.AddWorkflowComp(NodeKBSearchBusiness, &actionComposable{exec: &actionComp{outs: map[string]any{}}}, nil, nil, nil, nil, nil, nil, 0, -1.0, nil, nil)
			w.AddWorkflowComp(NodeConfirm, &actionComposable{exec: &actionComp{outs: map[string]any{}}}, nil, nil, nil, nil, nil, nil, 0, -1.0, nil, nil)
			w.AddWorkflowComp(NodeAgent, &actionComposable{exec: &actionComp{outs: map[string]any{}}}, nil, nil, nil, nil, nil, nil, 0, -1.0, nil, nil)
			w.AddConditionalConnection(NodeKBSearchHistory, r)
			sess := session.NewSession(session.WithEnvs(map[string]any{}))
			_, err = w.Invoke(context.Background(), map[string]any{}, sess, nil, nil)
			require.NoError(t, err)
			targets, serr := r.Select(context.Background(), nil)
			require.NoError(t, serr)
			assert.Equal(t, tc.wantHit, targets)
		})
	}
}

// TestRouter_重入两实例互不串 两次构造的 router 表各自独立。
func TestRouter_重入两实例互不串(t *testing.T) {
	r1 := NewDiagnosisRouter("kbsearch_history")
	r2 := NewDiagnosisRouter("kbsearch_business")
	assert.NotSame(t, r1, r2)
	// history 源含升级表项；business 源无
	_, has := r1.targets[kbsearch.ActionOutUpgradeBusiness]
	assert.True(t, has)
	_, has = r2.targets[kbsearch.ActionOutUpgradeBusiness]
	assert.False(t, has)
}
