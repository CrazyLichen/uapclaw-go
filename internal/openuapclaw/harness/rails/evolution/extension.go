package evolution

import (
	"context"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
)

// ──────────────────────────── 结构体 ────────────────────────────

// EvolutionExtension 演化轨道扩展点接口。
// EvolutionRail 的 4 个 final 回调内部完成轨迹收集后，
// 通过此接口将控制权交给子类实现的自定义逻辑。
// Go 嵌入无虚方法分派，必须通过接口实现多态。
// Python: EvolutionRail._on_xxx + run_evolution 系列扩展点。
type EvolutionExtension interface {
	// OnBeforeInvoke 在每次 invoke 开始时调用（轨迹 builder 已初始化或复用）。
	// Python: _on_before_invoke(ctx)
	OnBeforeInvoke(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error

	// OnAfterModelCall 在每次模型调用后调用（LLM 步骤已记录到 builder）。
	// Python: _on_after_model_call(ctx)
	OnAfterModelCall(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error

	// OnAfterToolCall 在每次工具调用后调用（Tool 步骤已记录到 builder）。
	// Python: _on_after_tool_call(ctx)
	OnAfterToolCall(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error

	// OnAfterInvoke 在每次 invoke 结束时调用（轨迹已保存，builder 仍可用）。
	// Python: _on_after_invoke(ctx)
	OnAfterInvoke(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error

	// OnAfterTaskIteration 在每次任务循环迭代后调用。
	// Python: _on_after_task_iteration(ctx)
	OnAfterTaskIteration(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error

	// OnAfterEvolutionTriggered 在 after_invoke 演化触发完成后调用。
	// 子类可覆写此方法消费对 AllowEvolutionTrigger 和快照可见的状态。
	// Python: _on_after_evolution_triggered(trajectory, ctx)
	OnAfterEvolutionTriggered(ctx context.Context, traj *trajectory.Trajectory, cbc *agentinterfaces.AgentCallbackContext) error

	// AllowEvolutionTrigger 返回当前触发点是否允许启动演化。
	// Python: _allow_evolution_trigger(trigger_point, ctx) -> bool
	AllowEvolutionTrigger(trigger EvolutionTriggerPoint, cbc *agentinterfaces.AgentCallbackContext) bool

	// SnapshotForEvolution 同步捕获快照（cbc 仍活跃），供后台演化任务使用。
	// Python: _snapshot_for_evolution(trajectory, ctx) -> Optional[dict]
	SnapshotForEvolution(ctx context.Context, traj *trajectory.Trajectory, cbc *agentinterfaces.AgentCallbackContext) *EvolutionSnapshot

	// RunEvolution 执行演化逻辑。
	// 异步模式下 cbc 不可用，数据来自 snapshot。
	// Python: run_evolution(trajectory, ctx=None, *, snapshot=None)
	RunEvolution(ctx context.Context, traj *trajectory.Trajectory, snapshot *EvolutionSnapshot) error

	// GetEvolutionTotalTimeoutSecs 获取演进总超时秒数。
	// Python: EvolutionExtension.get_evolution_total_timeout_secs()
	GetEvolutionTotalTimeoutSecs() float64
}

// executionIncrementRecorder 可选扩展：执行增量归档记录。
// Python: evolution_rail.py:816 _record_execution_increment 覆写点——基类空
// 实现，TrajectoryRail 覆写做归档累积。Go Final 回调设计下经可选接口断言
// 分派（与 ext 接口同源偏差），实现方按需挂载；capture 由 drainForHook
// 解析后显式传入（对齐 Python _record_execution_increment(capture, increment)）。
type executionIncrementRecorder interface {
	// archiveExecutionIncrement 收到一次增量轨迹（含带质量问题的增量，
	// Python 注释：receives every normalizable increment）。方法名不复用
	// EvolutionRail.recordExecutionIncrement，避免嵌入基类的其他 rail 被
	// 类型断言命中造成递归分派（Go 嵌入方法提升陷阱）。
	archiveExecutionIncrement(capture *invokeCapture, increment *trajectory.Trajectory)
}

// CaptureIssueObserver 可选扩展：采集质量问题观察。
// Python: RSITrajectoryRail._drain_for_hook 覆写收集 capture_issues
// （rsi/harness_rsi/evaluator/runtime_adapters.py:64）；Go Final 回调设计下
// 经可选接口断言分派，由 drainForHook 在 issues 计算后回调。
type CaptureIssueObserver interface {
	// ObserveCaptureIssues 收到一次 drain 的质量问题清单（可为空切片或 nil）。
	ObserveCaptureIssues(issues []map[string]any)
}

// noOpExtension 空扩展实现。
type noOpExtension struct{}

// ──────────────────────────── 枚举 ────────────────────────────
// noOpExtension EvolutionExtension 的默认空实现。
// TrajectoryRail 直接使用此实例；子类可嵌入后只覆写需要的方法。
// NoOpExtension 空扩展导出别名（集成装配与外部消费的最小桩；对齐 Python
// NoOpExtension）。内部实现与 noOpExtension 共享。
type NoOpExtension = noOpExtension

// EvolutionTriggerPoint 演化触发时机枚举。
// Python: EvolutionTriggerPoint
type EvolutionTriggerPoint string

// ──────────────────────────── 常量 ────────────────────────────
const (
	// TriggerAfterInvoke 在 invoke 完成后触发
	TriggerAfterInvoke EvolutionTriggerPoint = "after_invoke"
	// TriggerAfterModelCall 在每次模型调用后触发
	TriggerAfterModelCall EvolutionTriggerPoint = "after_model_call"
	// TriggerAfterToolCall 在每次工具调用后触发
	TriggerAfterToolCall EvolutionTriggerPoint = "after_tool_call"
	// TriggerAfterTaskIteration 在每次任务循环迭代后触发
	TriggerAfterTaskIteration EvolutionTriggerPoint = "after_task_iteration"
	// TriggerNone 不自动触发（子类手动调用 run_evolution）
	TriggerNone EvolutionTriggerPoint = "none"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// OnBeforeInvoke 空实现，对齐 Python NoOpExtension.on_before_invoke
func (noOpExtension) OnBeforeInvoke(_ context.Context, _ *agentinterfaces.AgentCallbackContext) error {
	return nil
}

// OnAfterModelCall 空实现，对齐 Python NoOpExtension.on_after_model_call
func (noOpExtension) OnAfterModelCall(_ context.Context, _ *agentinterfaces.AgentCallbackContext) error {
	return nil
}

// OnAfterToolCall 空实现，对齐 Python NoOpExtension.on_after_tool_call
func (noOpExtension) OnAfterToolCall(_ context.Context, _ *agentinterfaces.AgentCallbackContext) error {
	return nil
}

// OnAfterInvoke 空实现，对齐 Python NoOpExtension.on_after_invoke
func (noOpExtension) OnAfterInvoke(_ context.Context, _ *agentinterfaces.AgentCallbackContext) error {
	return nil
}

// OnAfterTaskIteration 空实现，对齐 Python NoOpExtension.on_after_task_iteration
func (noOpExtension) OnAfterTaskIteration(_ context.Context, _ *agentinterfaces.AgentCallbackContext) error {
	return nil
}

// OnAfterEvolutionTriggered 空实现，对齐 Python NoOpExtension.on_after_evolution_triggered
func (noOpExtension) OnAfterEvolutionTriggered(_ context.Context, _ *trajectory.Trajectory, _ *agentinterfaces.AgentCallbackContext) error {
	return nil
}

// AllowEvolutionTrigger 空实现，始终允许，对齐 Python NoOpExtension.allow_evolution_trigger
func (noOpExtension) AllowEvolutionTrigger(_ EvolutionTriggerPoint, _ *agentinterfaces.AgentCallbackContext) bool {
	return true
}

// SnapshotForEvolution 空实现，对齐 Python NoOpExtension.snapshot_for_evolution
func (noOpExtension) SnapshotForEvolution(_ context.Context, traj *trajectory.Trajectory, _ *agentinterfaces.AgentCallbackContext) *EvolutionSnapshot {
	messages := trajectoryToMessages(traj)
	return &EvolutionSnapshot{Trajectory: traj, Messages: messages}
}

// RunEvolution 空实现，对齐 Python NoOpExtension.run_evolution
func (noOpExtension) RunEvolution(_ context.Context, _ *trajectory.Trajectory, _ *EvolutionSnapshot) error {
	return nil
}

// GetEvolutionTotalTimeoutSecs 空实现，返回 0 表示不限时。
// Python: EvolutionRail._get_evolution_total_timeout_secs() -> None
func (noOpExtension) GetEvolutionTotalTimeoutSecs() float64 { return 0 }
