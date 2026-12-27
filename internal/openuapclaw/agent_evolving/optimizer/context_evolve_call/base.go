package context_evolve_call

import (
	"context"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer"
	evoschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/signal"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/operator"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ContextEvolveOptimizerBase 语境演进维度优化器骨架。
//
// 公共行为：
//   - algorithmID 必填（记录来源标识，构造期校验）；
//   - Backward 按 supportedSignalTypes 过滤信号（维度默认 task_completed）
//     后委托 evolve 回调；
//   - Bind 读取维度级 scope_states 配置（{scope_id: state} 快照）。
//
// 基类不约束更新 mode/effect（由各算法 Step 决定）。
// Go 侧由于嵌入方法不做虚分派，子类通过 SetHooks 注入 Evolve/Step 实现，
// 对齐 Python 子类实现 _evolve/_step 的语义。
//
// Python: openjiuwen/agent_evolving/optimizer/context_evolve_call/base.py:29
type ContextEvolveOptimizerBase struct {
	optimizer.BaseOptimizerMixin

	// algorithmID 算法标识（记录来源）
	algorithmID string
	// supportedSignalTypes 支持的信号类型列表
	supportedSignalTypes []string
	// scopeStates 每次 Bind 传入的 {scope_id: state} 快照
	scopeStates map[string]any
	// evolveFunc 子类 Evolve 实现（Python _evolve）
	evolveFunc func(ctx context.Context, trajectories []*trajectory.Trajectory, signals []*signal.EvolutionSignal) error
	// stepFunc 子类 Step 实现（Python _step）
	stepFunc func() (map[evoschema.UpdateKey]any, error)
}

// ──────────────────────────── 常量 ────────────────────────────

// logComponent 本包日志组件常量。
const logComponent = logger.ComponentAgentCore

// ──────────────────────────── 导出函数 ────────────────────────────

// NewContextEvolveOptimizerBase 创建语境演进优化器基类。
// Python: ContextEvolveOptimizerBase.__init_subclass__ 校验 algorithm_id 非空
func NewContextEvolveOptimizerBase(algorithmID string, supportedSignalTypes []string) (*ContextEvolveOptimizerBase, error) {
	if algorithmID == "" {
		return nil, exception.NewBaseError(
			exception.StatusToolchainAgentParamError,
			exception.WithMsg("ContextEvolveOptimizerBase must declare a non-empty algorithm_id"),
		)
	}
	if len(supportedSignalTypes) == 0 {
		supportedSignalTypes = []string{evoschema.TaskCompletedSignal}
	}
	return &ContextEvolveOptimizerBase{
		algorithmID:          algorithmID,
		supportedSignalTypes: append([]string(nil), supportedSignalTypes...),
		scopeStates:          map[string]any{},
	}, nil
}

// SetHooks 注入子类的 Evolve/Step 实现。
func (b *ContextEvolveOptimizerBase) SetHooks(
	evolve func(ctx context.Context, trajectories []*trajectory.Trajectory, signals []*signal.EvolutionSignal) error,
	step func() (map[evoschema.UpdateKey]any, error),
) {
	b.evolveFunc = evolve
	b.stepFunc = step
}

// AlgorithmID 返回算法标识。
func (b *ContextEvolveOptimizerBase) AlgorithmID() string {
	return b.algorithmID
}

// Domain 返回优化器域 "context"。
// Python: ContextEvolveOptimizerBase.domain = "context"
func (b *ContextEvolveOptimizerBase) Domain() string {
	return "context"
}

// RequiresForwardData 返回是否需要框架前向推理数据（默认 true）。
func (b *ContextEvolveOptimizerBase) RequiresForwardData() bool {
	return true
}

// DefaultTargets 基类默认目标列表为空（子类覆写返回自身目标）。
// Python: BaseOptimizer.default_targets() 返回 []
func (b *ContextEvolveOptimizerBase) DefaultTargets() []string {
	return nil
}

// SupportedSignalTypes 返回支持的信号类型副本。
func (b *ContextEvolveOptimizerBase) SupportedSignalTypes() []string {
	return append([]string(nil), b.supportedSignalTypes...)
}

// ScopeStates 返回 scope_states 快照副本。
// Python: ContextEvolveOptimizerBase.scope_states property
func (b *ContextEvolveOptimizerBase) ScopeStates() map[string]any {
	result := make(map[string]any, len(b.scopeStates))
	for k, v := range b.scopeStates {
		result[k] = v
	}
	return result
}

// Bind 绑定 Operator 并捕获每次 bind 的 scope_states 配置。
// Python: ContextEvolveOptimizerBase.bind
func (b *ContextEvolveOptimizerBase) Bind(
	operators map[string]operator.Operator,
	targets []string,
	config map[string]any,
) int {
	b.scopeStates = map[string]any{}
	if config != nil {
		if raw, ok := config[ScopeStatesConfigKey]; ok && raw != nil {
			switch v := raw.(type) {
			case map[string]any:
				for k, s := range v {
					b.scopeStates[k] = s
				}
			}
		}
	}
	return b.BaseOptimizerMixin.Bind(operators, targets, config)
}

// Backward 过滤匹配信号并委托 Evolve 实现。
// Python: ContextEvolveOptimizerBase._backward
func (b *ContextEvolveOptimizerBase) Backward(ctx context.Context, signals []*signal.EvolutionSignal) error {
	return b.BaseOptimizerMixin.BackwardTemplate(ctx, signals, func(ctx context.Context, all []*signal.EvolutionSignal) error {
		selected := make([]*signal.EvolutionSignal, 0, len(all))
		supported := make(map[string]struct{}, len(b.supportedSignalTypes))
		for _, typ := range b.supportedSignalTypes {
			supported[typ] = struct{}{}
		}
		for _, sig := range all {
			if sig == nil {
				continue
			}
			if _, ok := supported[sig.SignalType]; ok {
				selected = append(selected, sig)
			}
		}
		if len(selected) == 0 {
			logger.Info(logComponent).
				Strs("supported_signal_types", b.supportedSignalTypes).
				Msg("no signal matched supported_signal_types; skipping")
			return nil
		}
		if b.evolveFunc == nil {
			return nil
		}
		return b.evolveFunc(ctx, b.GetTrajectories(), selected)
	})
}

// Step 执行子类 Step 回调并清理轨迹缓存。
// Python: BaseOptimizer.step -> _step
func (b *ContextEvolveOptimizerBase) Step() (map[evoschema.UpdateKey]any, error) {
	return b.BaseOptimizerMixin.StepTemplate(func() (map[evoschema.UpdateKey]any, error) {
		if b.stepFunc == nil {
			return map[evoschema.UpdateKey]any{}, nil
		}
		return b.stepFunc()
	})
}
