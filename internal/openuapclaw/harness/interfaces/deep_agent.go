package interfaces

import (
	"context"
	"reflect"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/controller"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/controller/modules"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	sessioninterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/agents"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	saprompt "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/prompts"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	hschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/subagent_runtime"
)

// ──────────────────────────── 结构体 ────────────────────────────

// DeepAgentInterface DeepAgent 运行时能力接口。
// 提供 Executor/Handler/Tool 所需的运行时访问。
// Python: DeepAgent 的公开方法集（TYPE_CHECKING 引用）。
// 由 *DeepAgent 直接实现此接口。
type DeepAgentInterface interface {
	// ReactAgent 返回内层 ReActAgent 实例
	ReactAgent() *agents.ReActAgent
	// AttachObservabilityContext 轮次消费侧注入可观测 SpanState（含 cwd/worktree
	// 会话态）。Python: contextvars 跨 asyncio task 自动继承；Go ctx 不跨事件队列，
	// 任务循环 executor 在消费 goroutine 上调此方法重建链路，否则 LLM/tool span
	// 永不闭合（22.2 e2e 实证缺口）。
	AttachObservabilityContext(ctx context.Context) context.Context
	// TeamIdentity 返回团队成员观测身份（22.3 W3）；nil = 单 agent。
	TeamIdentity() *TeamIdentity
	// SetTeamIdentity 注入团队成员观测身份（TeamAgent spawn 成员路径构造期调用）。
	SetTeamIdentity(ti *TeamIdentity)
	// Card 返回 Agent 身份卡片。
	// Python: DeepAgent.card 属性
	Card() *agentschema.AgentCard
	// AbilityManager 返回能力管理器。
	// Python: DeepAgent.ability_manager 属性（BaseAgent 扩展）
	AbilityManager() agentinterfaces.AbilityManagerInterface
	// SystemPromptBuilder 返回系统提示词构建器。
	// Python: DeepAgent.system_prompt_builder 属性（harness 层扩展）
	SystemPromptBuilder() saprompt.SystemPromptBuilderInterface
	// UapswarmProjectDir 返回项目目录。
	// Python: DeepAgent._jiuwenswarm_project_dir
	UapswarmProjectDir() string
	// SetUapswarmProjectDir 设置项目目录。
	// Python: setattr(instance, "_jiuwenswarm_project_dir", value)
	SetUapswarmProjectDir(dir string)
	// UapswarmCodeProjectDir 返回代码项目目录。
	// Python: DeepAgent._jiuwenswarm_code_project_dir
	UapswarmCodeProjectDir() string
	// SetUapswarmCodeProjectDir 设置代码项目目录。
	// Python: setattr(instance, "_jiuwenswarm_code_project_dir", value)
	SetUapswarmCodeProjectDir(dir string)
	// UapswarmAdapterMode 返回适配器模式。
	// Python: DeepAgent._jiuwenswarm_adapter_mode
	UapswarmAdapterMode() string
	// SetUapswarmAdapterMode 设置适配器模式。
	// Python: setattr(instance, "_jiuwenswarm_adapter_mode", value)
	SetUapswarmAdapterMode(mode string)
	// LoopCoordinator 返回循环协调器（可能为 nil）
	LoopCoordinator() LoopCoordinatorInterface
	// LoopController 返回任务循环控制器（对齐 Python: DeepAgent.loop_controller）
	LoopController() controller.ControllerInterface
	// EventHandler 返回事件处理器
	EventHandler() modules.EventHandler
	// LoadState 从会话加载 DeepAgentState
	LoadState(sess sessioninterfaces.SessionFacade) *hschema.DeepAgentState
	// DeepConfig 返回 DeepAgent 配置
	DeepConfig() *hschema.DeepAgentConfig
	// IsInvokeActive 判断是否有活跃的 invoke
	IsInvokeActive() bool
	// IsAutoInvokeScheduled 判断是否已调度自动 invoke
	IsAutoInvokeScheduled() bool
	// SetAutoInvokeScheduled 设置自动 invoke 调度标记
	SetAutoInvokeScheduled(scheduled bool)
	// ScheduleAutoInvokeOnSpawnDone 延迟调度自动 invoke。
	// Python: DeepAgent.schedule_auto_invoke_on_spawn_done(query, delay=0.5)
	ScheduleAutoInvokeOnSpawnDone(ctx context.Context, steerText string, delay float64) error
	// CreateSubagent 创建子 Agent 实例。
	// Python: DeepAgent.create_subagent
	CreateSubagent(ctx context.Context, subagentType string, subSessionID string) (DeepAgentInterface, error)
	// Invoke 执行 Agent：若 enable_task_loop=true 走完整多轮循环，否则走单轮 ReAct。
	// Python: DeepAgent.invoke
	Invoke(ctx context.Context, inputs map[string]any, opts ...agentinterfaces.AgentOption) (map[string]any, error)
	// SwitchMode 切换当前会话模式（normal/plan）。
	// Python: DeepAgent.switch_mode
	SwitchMode(sess sessioninterfaces.SessionFacade, mode string)
	// RestoreModeAfterPlanExit 退出 plan 模式后恢复之前模式。
	// Python: DeepAgent.restore_mode_after_plan_exit
	RestoreModeAfterPlanExit(sess sessioninterfaces.SessionFacade)
	// GetPlanFilePath 返回当前 plan 文件路径（空字符串表示无 plan）。
	// Python: DeepAgent.get_plan_file_path
	GetPlanFilePath(sess sessioninterfaces.SessionFacade) string
	// SaveState 保存 DeepAgentState 到会话。
	// Python: DeepAgent.save_state
	SaveState(sess sessioninterfaces.SessionFacade, state *hschema.DeepAgentState)
	// FindRailsByType 返回排队和已注册中匹配指定类型的 Rail。
	// Python: DeepAgent.find_rails_by_type(rail_types)
	FindRailsByType(railTypes ...reflect.Type) []agentinterfaces.AgentRail
	// AddRail 同步排队一个 Rail 以便延迟注册。
	// Python: DeepAgent.add_rail(rail)
	// M-02: 补齐接口面（customizer 回填后 team 层需通过接口调用 agent.add_rail）
	AddRail(r agentinterfaces.AgentRail)
	// PendingRails 返回尚未注册的待注册 Rail 列表。
	// Python: DeepAgent.configured_rails()（session_token_usage_rail.py attach 去重探测）
	PendingRails() []agentinterfaces.AgentRail
	// UnregisterRail 注销 Rail。
	// Python: DeepAgent.unregister_rail(rail)
	UnregisterRail(ctx context.Context, r agentinterfaces.AgentRail) error
	// InnerInvokeOverride 返回内层 invoke 覆写函数（仅测试使用）。
	// 在 TaskLoop 模式下，executor 调用此函数优先于 reactAgent.Invoke。
	// Python: 测试中通过 agent.set_react_agent(fake_react) 替换内层 Agent。
	InnerInvokeOverride() func(ctx context.Context, inputs map[string]any, opts ...agentinterfaces.AgentOption) (map[string]any, error)
	// ── 交互监督器（9.87）──
	// Start 绑定会话并启动会话级交互循环
	// Python: DeepAgent.start
	Start(ctx context.Context, sess *session.Session) error
	// Stop 终止交互循环
	// Python: DeepAgent.stop
	Stop(ctx context.Context) error
	// Phase 返回交互相位
	// Python: DeepAgent.phase
	Phase() hschema.InteractionPhase
	// InteractionStarted 返回交互循环是否已启动
	// Python: DeepAgent.interaction_started
	InteractionStarted() bool
	// HasOutputStream 返回是否已有输出消费者
	// Python: DeepAgent.has_output_stream
	HasOutputStream() bool
	// AttachOutput 抢占唯一输出租约（失败返回 nil）
	// Python: DeepAgent.attach_output
	AttachOutput(ctx context.Context) (*hschema.InteractionOutputStream, error)
	// DetachOutput 释放指定票号的租约
	// Python: DeepAgent.detach_output
	DetachOutput(ctx context.Context, token string, abortActiveRound bool)
	// SendInput 投递用户输入
	// Python: DeepAgent.send_input
	SendInput(ctx context.Context, req hschema.SendInputRequest) error
	// CancelRound 取消当前活跃轮
	// Python: DeepAgent.cancel_round
	CancelRound(ctx context.Context, reason string) (bool, error)
	// ── 持久化子代理控制表（25.8a）──
	// GetSubagentControl 获取或懒创建指定父会话的子代理控制表。
	// Python: DeepAgent._subagent_controls 字典 + tools/subagent/_control_registry.get_subagent_control
	GetSubagentControl(sessionID string) *subagent_runtime.SubagentControl
	// ReleaseSubagentControl 取消父会话下全部子代理并从控制表摘除该会话。
	// Python: tools/subagent/_control_registry.release_subagent_control
	ReleaseSubagentControl(sessionID, reason string) error
	// ReleaseAllSubagentControls 取消该 agent 全部父会话的子代理控制表。
	// Python: tools/subagent/_control_registry.release_all_subagent_controls
	ReleaseAllSubagentControls(reason string)
	// SubagentObservabilityPort 返回子代理运行时观测根 span 别名端口（harness 装配注入）。
	SubagentObservabilityPort() subagent_runtime.ObservabilityPort
}

// UnimplementedDeepAgentInteraction DeepAgentInterface 交互方法的空实现，供测试替身嵌入。
// 生产实现（*DeepAgent）必须自己实现这 10 个方法；测试替身若与交互无关，
// 嵌入本结构即可满足接口，不必逐个空写。gRPC 的 UnimplementedXxxServer 同款用法。
// Python: 无对应物（Python 用 unittest.mock 的动态属性）
type UnimplementedDeepAgentInteraction struct{}

// PendingRails 空实现：替身无待注册 Rail。
func (UnimplementedDeepAgentInteraction) PendingRails() []agentinterfaces.AgentRail { return nil }

// AttachObservabilityContext 空实现：ctx 原样返回（替身无观测态）。
func (UnimplementedDeepAgentInteraction) AttachObservabilityContext(ctx context.Context) context.Context {
	return ctx
}

// TeamIdentity 空实现：替身无团队身份（nil = 单 agent）。
func (UnimplementedDeepAgentInteraction) TeamIdentity() *TeamIdentity {
	return nil
}

// SetTeamIdentity 空实现：替身不承载团队身份。
func (UnimplementedDeepAgentInteraction) SetTeamIdentity(ti *TeamIdentity) {}

// Start 空实现，返回未启动
func (UnimplementedDeepAgentInteraction) Start(context.Context, *session.Session) error { return nil }

// Stop 空实现
func (UnimplementedDeepAgentInteraction) Stop(context.Context) error { return nil }

// Phase 空实现，恒返回 idle
func (UnimplementedDeepAgentInteraction) Phase() hschema.InteractionPhase {
	return hschema.InteractionPhaseIdle
}

// InteractionStarted 空实现，恒返回 false
func (UnimplementedDeepAgentInteraction) InteractionStarted() bool { return false }

// HasOutputStream 空实现，恒返回 false
func (UnimplementedDeepAgentInteraction) HasOutputStream() bool { return false }

// AttachOutput 空实现，恒返回 (nil, nil)
func (UnimplementedDeepAgentInteraction) AttachOutput(context.Context) (*hschema.InteractionOutputStream, error) {
	return nil, nil
}

// DetachOutput 空实现
func (UnimplementedDeepAgentInteraction) DetachOutput(context.Context, string, bool) {}

// SendInput 空实现
func (UnimplementedDeepAgentInteraction) SendInput(context.Context, hschema.SendInputRequest) error {
	return nil
}

// CancelRound 空实现，恒返回未取消
func (UnimplementedDeepAgentInteraction) CancelRound(context.Context, string) (bool, error) {
	return false, nil
}

// GetSubagentControl 空实现：替身无控制表，恒返回 nil。
func (UnimplementedDeepAgentInteraction) GetSubagentControl(string) *subagent_runtime.SubagentControl {
	return nil
}

// ReleaseSubagentControl 空实现
func (UnimplementedDeepAgentInteraction) ReleaseSubagentControl(string, string) error { return nil }

// ReleaseAllSubagentControls 空实现
func (UnimplementedDeepAgentInteraction) ReleaseAllSubagentControls(string) {}

// SubagentObservabilityPort 空实现：替身无观测端口。
func (UnimplementedDeepAgentInteraction) SubagentObservabilityPort() subagent_runtime.ObservabilityPort {
	return subagent_runtime.ObservabilityPort{}
}

// LoopCoordinatorInterface 循环协调器接口（最小集）。
// 仅包含 DeepAgentInterface 消费者实际调用的方法。
// Python: LoopCoordinator 的消费者方法子集。
type LoopCoordinatorInterface interface {
	// Iteration 返回当前迭代次数
	Iteration() int
	// RequestAbort 请求中止循环
	RequestAbort()
	// GetCompletionPromiseEvaluator 返回第一个 CompletionPromiseEvaluator（可能为 nil）
	// Python: LoopCoordinator.get_completion_promise_evaluator
	GetCompletionPromiseEvaluator() CompletionPromiseEvaluatorInterface
}

// CompletionPromiseEvaluatorInterface 完成承诺评估器接口（最小集）。
// 仅包含 TaskCompletionRail.notifyEvaluator 实际调用的方法。
// Python: CompletionPromiseEvaluator 的消费者方法子集。
type CompletionPromiseEvaluatorInterface interface {
	// NotifyFulfilled 标记 promise 已满足
	// Python: CompletionPromiseEvaluator.notify_fulfilled
	NotifyFulfilled(matchedText string)
}
