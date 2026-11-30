package diagnosis

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/kbsearch"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// 依赖注桩：装配层单测只验证拓扑与接线（RetrievalDeps 零值不触网），
// 节点真实执行由集成套件真链覆盖。
func testAssemblyDeps(t *testing.T) kbsearch.RetrievalDeps {
	t.Helper()
	return kbsearch.RetrievalDeps{}
}

// TestNewDiagnosisWorkflow_拓扑完整性 三节点 + 终组件 + 起点断言。
func TestNewDiagnosisWorkflow_拓扑完整性(t *testing.T) {
	cfg := &state.WorkflowConfig{GuidanceRoundsLimit: 2}
	w, err := NewDiagnosisWorkflow(cfg, nil, testAssemblyDeps(t), nil, nil)
	require.NoError(t, err)
	require.NotNil(t, w)
	nodes := w.Internal().Graph().GetNodes()
	// 真实三节点 + settle 终组件在图中
	for _, id := range []string{NodeIntent, NodeKBSearchHistory, NodeKBSearchBusiness, NodeSettle} {
		assert.Contains(t, nodes, id, id+" 应已注册")
	}
	// 缺位节点不在图中（占位仅注释 + router 表项直达 settle）
	assert.NotContains(t, nodes, NodeAgent)
	assert.NotContains(t, nodes, NodeConfirm)
}

// TestNewDiagnosisWorkflow_可重入 两次构造互不串状态。
func TestNewDiagnosisWorkflow_可重入(t *testing.T) {
	cfg := &state.WorkflowConfig{GuidanceRoundsLimit: 2}
	w1, err := NewDiagnosisWorkflow(cfg, nil, testAssemblyDeps(t), nil, nil)
	require.NoError(t, err)
	w2, err := NewDiagnosisWorkflow(cfg, nil, testAssemblyDeps(t), nil, nil)
	require.NoError(t, err)
	assert.NotSame(t, w1, w2)
}

// TestNewDiagnosisWorkflow_nilCfg 拒绝 nil 配置。
func TestNewDiagnosisWorkflow_nilCfg(t *testing.T) {
	_, err := NewDiagnosisWorkflow(nil, nil, testAssemblyDeps(t), nil, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "workflow config is nil")
}
