package diagnosis

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/agent"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/kbsearch"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
)

// 依赖注桩：装配层单测只验证拓扑与接线（RetrievalDeps 零值不触网），
// 节点真实执行由集成套件真链覆盖。
func testAssemblyDeps(t *testing.T) (kbsearch.RetrievalDeps, kbsearch.RetrievalDeps) {
	t.Helper()
	return kbsearch.RetrievalDeps{History: true}, kbsearch.RetrievalDeps{}
}

// agentTestDeps 缺位 agent 依赖（本文件用例不经 agent 路径；BuildAgent 恒错
// → 节点失败出口经 confirm，图构造/拓扑断言不受影响）。
func agentTestDeps() *agent.Deps {
	return &agent.Deps{
		BuildAgent: func(ctx context.Context) (*harness.DeepAgent, error) {
			return nil, errors.New("agent node not exercised")
		},
		BuildInputs: func(ctx context.Context, st *diagstate.DiagnosisState) map[string]any {
			return map[string]any{"query": ""}
		},
	}
}

// TestNewDiagnosisWorkflow_拓扑完整性 三节点 + 终组件 + 起点断言。
func TestNewDiagnosisWorkflow_拓扑完整性(t *testing.T) {
	cfg := &state.WorkflowConfig{GuidanceRoundsLimit: 2}
	h, b := testAssemblyDeps(t)
	w, err := NewDiagnosisWorkflow(cfg, nil, h, b, nil, nil, nil, nil, agentTestDeps(), nil)
	require.NoError(t, err)
	require.NotNil(t, w)
	nodes := w.Internal().Graph().GetNodes()
	// 真实节点 + settle 终组件在图中（31.7 接回：confirm 入图）
	for _, id := range []string{"start", NodeIntent, NodeKBSearchHistory, NodeKBSearchBusiness, NodeAgent, NodeConfirm, NodeSettle} {
		assert.Contains(t, nodes, id, id+" 应已注册")
	}
	// agent 真节点在图中（31.6 接回）
	assert.Contains(t, nodes, NodeAgent)
}

// TestNewDiagnosisWorkflow_可重入 两次构造互不串状态。
func TestNewDiagnosisWorkflow_可重入(t *testing.T) {
	cfg := &state.WorkflowConfig{GuidanceRoundsLimit: 2}
	h, b := testAssemblyDeps(t)
	w1, err := NewDiagnosisWorkflow(cfg, nil, h, b, nil, nil, nil, nil, agentTestDeps(), nil)
	require.NoError(t, err)
	w2, err := NewDiagnosisWorkflow(cfg, nil, h, b, nil, nil, nil, nil, agentTestDeps(), nil)
	require.NoError(t, err)
	assert.NotSame(t, w1, w2)
}

// TestNewDiagnosisWorkflow_nilCfg 拒绝 nil 配置。
func TestNewDiagnosisWorkflow_nilCfg(t *testing.T) {
	h, b := testAssemblyDeps(t)
	_, err := NewDiagnosisWorkflow(nil, nil, h, b, nil, nil, nil, nil, agentTestDeps(), nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "workflow config is nil")
}
