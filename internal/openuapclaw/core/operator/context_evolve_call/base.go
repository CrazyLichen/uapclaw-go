package context_evolve_call

import (
	"maps"

	evoschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/operator"
)

// ──────────────────────────── 结构体 ────────────────────────────

// UpdatePolicy 单个 target 允许的 (mode, effect) 对集合与约束元信息。
// 以 pair 集合而非独立集合校验，避免同一 target 内出现非法笛卡尔组合。
// Python: openjiuwen/core/operator/context_evolve_call/base.py:25 UpdatePolicy
type UpdatePolicy struct {
	// Allowed 允许的 (mode, effect) 对集合
	Allowed [][2]string
	// Kind 可调类型（缺省取 target）
	Kind string
	// Path 参数路径（缺省取 target）
	Path string
	// Constraint 可选约束（缺省 {"type": "delta"}）
	Constraint map[string]any
}

// ContextEvolveOperator 无状态预览算子；tunables 由 update_policies 派生。
// Python: openjiuwen/core/operator/context_evolve_call/base.py:37 ContextEvolveOperator
type ContextEvolveOperator struct {
	// scopeID 被演化状态的稳定作用域标识
	scopeID string
	// onParameterUpdated 兼容直接调用的参数更新回调
	onParameterUpdated operator.ParameterUpdatedCallback
	// updatePolicies target → 策略
	updatePolicies map[string]UpdatePolicy
	// operatorIDPrefix OperatorID 前缀
	operatorIDPrefix string
}

// ContextEvolveOperatorOption 构造选项函数。
type ContextEvolveOperatorOption func(*ContextEvolveOperator)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// defaultOperatorIDPrefix 默认 OperatorID 前缀。
	// Python: ContextEvolveOperator.operator_id_prefix = "context_evolve_"
	defaultOperatorIDPrefix = "context_evolve_"

	// defaultConstraintType delta 约束类型。
	// Python: constraint 缺省 {"type": "delta"}
	defaultConstraintType = "delta"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewContextEvolveOperator 创建默认无策略的预览算子。
// Python: ContextEvolveOperator(scope_id, on_parameter_updated=None)
func NewContextEvolveOperator(scopeID string, onParameterUpdated operator.ParameterUpdatedCallback) *ContextEvolveOperator {
	return &ContextEvolveOperator{
		scopeID:            scopeID,
		onParameterUpdated: onParameterUpdated,
		updatePolicies:     map[string]UpdatePolicy{},
		operatorIDPrefix:   defaultOperatorIDPrefix,
	}
}

// NewContextEvolveOperatorWithPolicies 创建带策略的预览算子。
// Python: 子类以类属性 update_policies 声明策略后走基类 __init__
func NewContextEvolveOperatorWithPolicies(
	scopeID string,
	policies map[string]UpdatePolicy,
	opts ...ContextEvolveOperatorOption,
) *ContextEvolveOperator {
	o := &ContextEvolveOperator{
		scopeID:          scopeID,
		updatePolicies:   cloneUpdatePolicies(policies),
		operatorIDPrefix: defaultOperatorIDPrefix,
	}
	for _, opt := range opts {
		opt(o)
	}
	return o
}

// WithParameterUpdatedCallback 设置参数更新回调。
func WithParameterUpdatedCallback(cb operator.ParameterUpdatedCallback) ContextEvolveOperatorOption {
	return func(o *ContextEvolveOperator) { o.onParameterUpdated = cb }
}

// WithOperatorIDPrefix 设置 OperatorID 前缀。
func WithOperatorIDPrefix(prefix string) ContextEvolveOperatorOption {
	return func(o *ContextEvolveOperator) { o.operatorIDPrefix = prefix }
}

// ScopeID 返回算子拥有的状态作用域标识。
// Python: ContextEvolveOperator.scope_id property
func (o *ContextEvolveOperator) ScopeID() string {
	return o.scopeID
}

// OperatorID 返回稳定算子标识（前缀 + scope_id）。
// Python: ContextEvolveOperator.operator_id property
func (o *ContextEvolveOperator) OperatorID() string {
	return o.operatorIDPrefix + o.scopeID
}

// GetTunables 根据 update_policies 构建可调参数描述。
// Python: ContextEvolveOperator.get_tunables
func (o *ContextEvolveOperator) GetTunables() map[string]operator.TunableSpec {
	tunables := make(map[string]operator.TunableSpec, len(o.updatePolicies))
	for target, policy := range o.updatePolicies {
		kind := policy.Kind
		if kind == "" {
			kind = target
		}
		path := policy.Path
		if path == "" {
			path = target
		}
		constraint := map[string]any{"type": defaultConstraintType}
		if policy.Constraint != nil {
			constraint = cloneMap(policy.Constraint)
		}
		tunables[target] = operator.TunableSpec{
			Name:       target,
			Kind:       operator.TunableKind(kind),
			Path:       path,
			Constraint: constraint,
		}
	}
	return tunables
}

// SetParameter 兼容直接调用的参数变更通知；不暂存状态。
// Python: ContextEvolveOperator.set_parameter
func (o *ContextEvolveOperator) SetParameter(target string, value any) {
	if _, ok := o.updatePolicies[target]; !ok || value == nil {
		return
	}
	if o.onParameterUpdated != nil {
		o.onParameterUpdated(target, value)
	}
}

// PreviewUpdate 按 target 策略校验并透传 payload 为预览记录。
// Python: ContextEvolveOperator.preview_update
func (o *ContextEvolveOperator) PreviewUpdate(target string, update evoschema.UpdateValue) evoschema.ApplyResult {
	policy, ok := o.updatePolicies[target]
	if !ok {
		return o.rejected(target, update, "unsupported target for ContextEvolveOperator: "+target)
	}
	if !policyAllows(policy, string(update.Mode), string(update.Effect)) {
		return o.rejected(
			target,
			update,
			"unsupported mode/effect for target "+target+": "+string(update.Mode)+"/"+string(update.Effect),
		)
	}

	records := []any{}
	if update.Payload != nil {
		records = append(records, update.Payload)
	}
	metadata := evoschema.MetadataClone(update.Metadata)
	if metadata == nil {
		metadata = map[string]any{}
	}
	metadata["scope_id"] = o.scopeID
	stage := evoschema.LocalApplyCompleted
	return evoschema.ApplyResult{
		OperatorID:     o.OperatorID(),
		Target:         target,
		Applied:        len(records) > 0,
		Mode:           update.Mode,
		Effect:         update.Effect,
		Value:          update.Payload,
		Records:        records,
		ChangeType:     update.ChangeType,
		LifecycleStage: &stage,
		Errors:         []string{},
		Metadata:       metadata,
	}
}

// ApplyUpdate 将标准更新执行路由到预览语义。
// Python: PreviewableOperator.apply_update
func (o *ContextEvolveOperator) ApplyUpdate(target string, update evoschema.UpdateValue) evoschema.ApplyResult {
	return o.PreviewUpdate(target, update)
}

// GetState 返回空状态（持久化归 Store 所有）。
// Python: ContextEvolveOperator.get_state
func (o *ContextEvolveOperator) GetState() map[string]any {
	return map[string]any{}
}

// LoadState 忽略算子状态加载（权威数据在 Store）。
// Python: ContextEvolveOperator.load_state
func (o *ContextEvolveOperator) LoadState(_ map[string]any) {}

// ──────────────────────────── 编译期接口校验 ────────────────────────────

var _ operator.PreviewableOperator = (*ContextEvolveOperator)(nil)

// ──────────────────────────── 非导出函数 ────────────────────────────

// rejected 构造校验失败结果。
// Python: ContextEvolveOperator._rejected
func (o *ContextEvolveOperator) rejected(target string, update evoschema.UpdateValue, reason string) evoschema.ApplyResult {
	metadata := evoschema.MetadataClone(update.Metadata)
	if metadata == nil {
		metadata = map[string]any{}
	}
	return evoschema.ApplyResult{
		OperatorID: o.OperatorID(),
		Target:     target,
		Applied:    false,
		Mode:       update.Mode,
		Effect:     update.Effect,
		Value:      update.Payload,
		Records:    []any{},
		ChangeType: update.ChangeType,
		Errors:     []string{reason},
		Metadata:   metadata,
	}
}

// policyAllows 判断 policy 是否允许给定 (mode, effect) 对。
func policyAllows(policy UpdatePolicy, mode, effect string) bool {
	for _, pair := range policy.Allowed {
		if pair[0] == mode && pair[1] == effect {
			return true
		}
	}
	return false
}

// cloneUpdatePolicies 复制策略表（含 Allowed/Constraint 深复制）。
func cloneUpdatePolicies(src map[string]UpdatePolicy) map[string]UpdatePolicy {
	dst := make(map[string]UpdatePolicy, len(src))
	for k, v := range src {
		cp := v
		cp.Allowed = append([][2]string(nil), v.Allowed...)
		cp.Constraint = cloneMap(v.Constraint)
		dst[k] = cp
	}
	return dst
}

// cloneMap 复制 map（nil 返回 nil）。
func cloneMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	dst := make(map[string]any, len(src))
	maps.Copy(dst, src)
	return dst
}
