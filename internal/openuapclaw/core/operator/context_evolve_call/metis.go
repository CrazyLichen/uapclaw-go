package context_evolve_call

import (
	evoschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/operator"
)

// ──────────────────────────── 结构体 ────────────────────────────

// MetisContextEvolveOperator Metis 任务记忆库的仅预览参数句柄。
// Python: openjiuwen/core/operator/context_evolve_call/metis.py:18 MetisContextEvolveOperator
type MetisContextEvolveOperator struct {
	*ContextEvolveOperator
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// metisOperatorIDPrefix Metis 算子标识前缀。
	// Python: MetisContextEvolveOperator.operator_id_prefix = "metis_context_evolve_"
	metisOperatorIDPrefix = "metis_context_evolve_"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewMetisContextEvolveOperator 创建 Metis 任务记忆预览算子。
// Python: MetisContextEvolveOperator(scope_id)
func NewMetisContextEvolveOperator(scopeID string, onParameterUpdated ...operator.ParameterUpdatedCallback) *MetisContextEvolveOperator {
	opts := []ContextEvolveOperatorOption{
		WithOperatorIDPrefix(metisOperatorIDPrefix),
	}
	if len(onParameterUpdated) > 0 && onParameterUpdated[0] != nil {
		opts = append(opts, WithParameterUpdatedCallback(onParameterUpdated[0]))
	}
	policies := map[string]UpdatePolicy{
		evoschema.TaskMemoryTarget: {
			Allowed: [][2]string{{evoschema.AppendMode, evoschema.StateEffect}},
			Kind:    "task_memory",
			Path:    "library",
			Constraint: map[string]any{
				"type": "delta",
			},
		},
	}
	return &MetisContextEvolveOperator{
		ContextEvolveOperator: NewContextEvolveOperatorWithPolicies(scopeID, policies, opts...),
	}
}

// 编译期校验 Metis 算子满足预览算子接口。
var _ operator.PreviewableOperator = (*MetisContextEvolveOperator)(nil)
