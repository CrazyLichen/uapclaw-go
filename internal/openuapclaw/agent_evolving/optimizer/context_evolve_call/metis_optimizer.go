package context_evolve_call

import (
	"context"
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/context_evolve_call/metis"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/llm_resilience"
	evoschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/signal"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/operator"
)

// ──────────────────────────── 结构体 ────────────────────────────

// MetisContextEvolveOptimizer 将 Metis 任务记忆演进实现为 context 维度优化器。
// 消费一条 task_completed 信号（signal.context 携带任务事实）与 bind(scope_states=...)
// 传入的作用域库快照，运行 evolve_after_task 并产出携带 MetisMemoryDelta 的 UpdateValue；
// 持久化由 Rail 在 execute_updates 之后提交到 MetisMemoryStore。
// Python: metis_optimizer.py:41 MetisContextEvolveOptimizer
type MetisContextEvolveOptimizer struct {
	*ContextEvolveOptimizerBase

	// reflector Manager/反射器 LLM 适配
	reflector metis.PromptLLM
	// threshold 执行方案触发 CodeTool 提炼所需成功任务数
	threshold int
	// executorContext 提供给反射模型的额外执行环境说明
	executorContext string
	// boundOperators 最近一次 Bind 的算子表（用于按 op_id 读取 scope_id）
	boundOperators map[string]operator.Operator
}

// MetisOptimizerOption 构造选项函数。
type MetisOptimizerOption func(*metisOptimizerConfig)

// metisOptimizerConfig 内部配置（延迟构造用）。
type metisOptimizerConfig struct {
	threshold       int
	executorContext string
	llmPolicy       llm_resilience.LLMInvokePolicy
	usePolicy       bool
	reflector       metis.PromptLLM
}

// ──────────────────────────── 常量 ────────────────────────────

// metisOptimizerLogComponent 本文件日志组件。
const metisOptimizerLogComponent = logger.ComponentAgentCore

// ──────────────────────────── 导出函数 ────────────────────────────

// WithMetisOptimizerThreshold 设置 plan 提炼阈值（默认 3）。
func WithMetisOptimizerThreshold(threshold int) MetisOptimizerOption {
	return func(c *metisOptimizerConfig) { c.threshold = threshold }
}

// WithMetisOptimizerExecutorContext 设置执行环境附加说明。
func WithMetisOptimizerExecutorContext(executorContext string) MetisOptimizerOption {
	return func(c *metisOptimizerConfig) { c.executorContext = executorContext }
}

// WithMetisOptimizerLLMPolicy 设置 Metis LLM 调用重试策略。
func WithMetisOptimizerLLMPolicy(policy llm_resilience.LLMInvokePolicy) MetisOptimizerOption {
	return func(c *metisOptimizerConfig) {
		c.llmPolicy = policy
		c.usePolicy = true
	}
}

// WithMetisOptimizerReflector 注入自定义反射器（测试/复用场景）。
func WithMetisOptimizerReflector(reflector metis.PromptLLM) MetisOptimizerOption {
	return func(c *metisOptimizerConfig) { c.reflector = reflector }
}

// NewMetisContextEvolveOptimizer 创建 Metis 任务记忆演进优化器。
// Python: metis_optimizer.py:41 __init__(llm, model, *, threshold=3, executor_context="", llm_policy=METIS_LLM_POLICY)
func NewMetisContextEvolveOptimizer(
	llmModel *llm.Model,
	model string,
	opts ...MetisOptimizerOption,
) (*MetisContextEvolveOptimizer, error) {
	cfg := &metisOptimizerConfig{
		threshold: 3,
		llmPolicy: metis.MetisLLMPolicy,
	}
	for _, opt := range opts {
		opt(cfg)
	}
	base, err := NewContextEvolveOptimizerBase(metis.MetisAlgorithmID, []string{evoschema.TaskCompletedSignal})
	if err != nil {
		return nil, err
	}
	base.SetDefaultTargets([]string{evoschema.TaskMemoryTarget})
	m := &MetisContextEvolveOptimizer{
		ContextEvolveOptimizerBase: base,
		threshold:                  cfg.threshold,
		executorContext:            cfg.executorContext,
	}
	if cfg.reflector != nil {
		m.reflector = cfg.reflector
	} else {
		var policy []llm_resilience.LLMInvokePolicy
		if cfg.usePolicy {
			policy = append(policy, cfg.llmPolicy)
		}
		m.reflector = metis.NewMetisReflectorLLM(llmModel, model, policy...)
	}
	base.SetHooks(m.evolve, m.step)
	return m, nil
}

// DefaultTargets 返回 Metis 拥有的任务记忆目标。
// Python: metis_optimizer.py:74 default_targets() -> [TASK_MEMORY_TARGET]
func (m *MetisContextEvolveOptimizer) DefaultTargets() []string {
	return []string{evoschema.TaskMemoryTarget}
}

// Bind 保存算子表并委托基类 Bind（捕获 scope_states）。
func (m *MetisContextEvolveOptimizer) Bind(
	operators map[string]operator.Operator,
	targets []string,
	config map[string]any,
) int {
	if len(targets) == 0 {
		targets = m.DefaultTargets()
	}
	m.boundOperators = operators
	return m.ContextEvolveOptimizerBase.Bind(operators, targets, config)
}

// 编译期校验实现 BaseOptimizer 接口。
var _ optimizer.BaseOptimizer = (*MetisContextEvolveOptimizer)(nil)

// ──────────────────────────── 非导出函数 ────────────────────────────

// evolve 执行一次 Metis 任务后演进 pass，写梯度到 parameters。
// Python: metis_optimizer.py:80 _evolve
func (m *MetisContextEvolveOptimizer) evolve(
	ctx context.Context,
	trajectories []*trajectory.Trajectory,
	signals []*signal.EvolutionSignal,
) error {
	if len(signals) == 0 {
		return nil
	}
	sig := signals[0]
	ctxMap := sig.Context
	if ctxMap == nil {
		ctxMap = map[string]any{}
	}
	taskID := stringOr(ctxMap["task_id"], "task")
	query := stringOr(ctxMap["query"], sig.Excerpt)
	outcome := stringOr(ctxMap["outcome"], "Unknown")
	selectedTipIDs := stringSliceFromAny(ctxMap["selected_tip_ids"])
	trajectoryText := stringOr(ctxMap["trajectory_text"], "")
	if trajectoryText == "" && len(trajectories) > 0 {
		trajectoryText = metis.RenderTrajectoryText(trajectories[len(trajectories)-1])
	}

	scopeStates := m.ScopeStates()
	params := m.Parameters()
	for opID, param := range params {
		op := m.boundOperators[opID]
		scopeID := ""
		if scoped, ok := op.(interface{ ScopeID() string }); ok {
			scopeID = scoped.ScopeID()
		}
		stateRaw, exists := scopeStates[scopeID]
		if !exists || stateRaw == nil {
			return exception.NewBaseError(
				exception.StatusToolchainAgentParamError,
				exception.WithMsg(fmt.Sprintf(
					"scope_states missing entry for scope %q; MetisContextEvolveOptimizer requires the library snapshot from MetisMemoryStore.load_state",
					scopeID,
				)),
			)
		}
		state, ok := stateRaw.(*metis.EvolveState)
		if !ok || state == nil {
			return exception.NewBaseError(
				exception.StatusToolchainAgentParamError,
				exception.WithMsg(fmt.Sprintf(
					"scope_states entry for scope %q has unsupported type %T; want *metis.EvolveState",
					scopeID, stateRaw,
				)),
			)
		}
		beforeTipIDs := map[string]struct{}{}
		for _, tip := range state.Tips {
			if tip != nil {
				beforeTipIDs[tip.Base().ID] = struct{}{}
			}
		}
		beforeToolIDs := map[string]struct{}{}
		for _, tool := range state.Tools {
			if tool != nil {
				beforeToolIDs[tool.ID] = struct{}{}
			}
		}
		metis.EvolveAfterTask(ctx, m.reflector, metis.EvolveAfterTaskOptions{
			TaskID:          taskID,
			Query:           query,
			Trajectory:      trajectoryText,
			SelectedTipIDs:  selectedTipIDs,
			State:           state,
			Threshold:       m.threshold,
			Outcome:         outcome,
			ExecutorContext: m.executorContext,
		})
		newTipIDs := []string{}
		for _, tip := range state.Tips {
			if tip == nil {
				continue
			}
			if _, existed := beforeTipIDs[tip.Base().ID]; !existed {
				newTipIDs = append(newTipIDs, tip.Base().ID)
			}
		}
		newToolIDs := []string{}
		for _, tool := range state.Tools {
			if tool == nil {
				continue
			}
			if _, existed := beforeToolIDs[tool.ID]; !existed {
				newToolIDs = append(newToolIDs, tool.ID)
			}
		}
		delta := &metis.MetisMemoryDelta{
			UserID:     scopeID,
			TaskID:     taskID,
			State:      state,
			NewTipIDs:  newTipIDs,
			NewToolIDs: newToolIDs,
		}
		param.SetGradient(evoschema.TaskMemoryTarget, delta)
		logger.Info(metisOptimizerLogComponent).
			Str("scope_id", scopeID).
			Str("task_id", taskID).
			Int("new_tips", len(newTipIDs)).
			Int("new_tools", len(newToolIDs)).
			Msg("[MetisContextEvolveOptimizer] evolved")
	}
	return nil
}

// step 将梯度转换为结构化更新映射。
// Python: metis_optimizer.py:124 _step
func (m *MetisContextEvolveOptimizer) step() (map[evoschema.UpdateKey]any, error) {
	updates := map[evoschema.UpdateKey]any{}
	changeType := evoschema.TaskMemoryEntry
	for opID, param := range m.Parameters() {
		raw := param.GetGradient(evoschema.TaskMemoryTarget)
		if raw == nil {
			continue
		}
		delta, ok := raw.(*metis.MetisMemoryDelta)
		if !ok || delta == nil {
			continue
		}
		updates[evoschema.UpdateKey{opID, evoschema.TaskMemoryTarget}] = evoschema.UpdateValue{
			Payload:    delta,
			Mode:       evoschema.UpdateModeAppend,
			Effect:     evoschema.UpdateEffectState,
			ChangeType: &changeType,
			Metadata: map[string]any{
				"scope_id": delta.UserID,
				"task_id":  delta.TaskID,
			},
		}
	}
	return updates, nil
}

// stringOr 读取字符串字段，缺失/空串回落默认值。
func stringOr(v any, fallback string) string {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	if v != nil {
		if s := fmt.Sprint(v); s != "" {
			return s
		}
	}
	return fallback
}

// stringSliceFromAny 将 []string / []any 转为 []string。
func stringSliceFromAny(raw any) []string {
	switch v := raw.(type) {
	case []string:
		return append([]string(nil), v...)
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if item != nil {
				out = append(out, fmt.Sprint(item))
			}
		}
		return out
	default:
		return []string{}
	}
}
