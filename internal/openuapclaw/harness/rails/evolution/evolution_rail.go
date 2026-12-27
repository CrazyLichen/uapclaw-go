package evolution

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/utils"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
	cb "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// ──────────────────────────── 结构体 ────────────────────────────

// EvolutionRail 所有演化轨道的基类。
// 嵌入 DeepAgentRail，4 个 final 回调自动完成轨迹收集，
// 通过 ext EvolutionExtension 接口实现子类多态分派。
// 核心设计（对齐 Python EvolutionRail）：
//   - 轨迹收集是自动的（由基类 4 个 final 回调处理）
//   - 扩展点：OnBeforeInvoke / OnAfterModelCall / OnAfterToolCall /
//     OnAfterInvoke / OnAfterTaskIteration / RunEvolution（方法名保持英文）
//   - 演化触发时机通过 evolution_trigger 参数配置
//
// Python: EvolutionRail(DeepAgentRail)
type EvolutionRail struct {
	rails.DeepAgentRail
	// ext 扩展点接口，实现多态分派
	ext EvolutionExtension
	// trajectoryStore 轨迹存储
	trajectoryStore trajectory.TrajectoryStore
	// scopeMu 窗口/订阅锁（Python: _window_lock + _subscription_lock 合一）
	scopeMu sync.Mutex
	// scopeWindows scope 键 → 窗口状态（Python: _scope_windows）
	scopeWindows map[string]*scopeWindowState
	// activeCaptures 活跃采集集（Python: _active_captures；共享 rail 并发会话按订阅区分）
	activeCaptures map[*invokeCapture]struct{}
	// currentCapture 最近一次 begin 的采集（保留给单会话读面/测试兼容；
	// 回调内按 cbc extra 中的 invoke 采集标记或会话/scope 定位解析，见 captureForCallback）
	currentCapture *invokeCapture
	// builder 轨迹构造器已删除（2026-12-20 22.8 采集面回收）：Python
	// EvolutionRail 无 builder（grep 全文 0 命中），窗口轨迹由 scope_windows
	// 累积订阅增量承载（_merge_clean_increment/_project_window）；Go 侧
	// 读面对应 projectWindow（rail_scope.go），手动组装面与 builder 游标同批删除。
	// maxTrajectorySteps 最大轨迹步骤数
	maxTrajectorySteps int
	// evolutionTrigger 演化触发时机
	evolutionTrigger EvolutionTriggerPoint
	// asyncEvolution 是否异步执行演化
	asyncEvolution bool
	// evolutionSem 演化并发控制信号量
	evolutionSem chan struct{}
	// disabledSkills 禁用的技能名称集合
	disabledSkills map[string]bool
	// teamID 团队标识
	teamID string
	// memberRole 成员角色
	memberRole string
	// teamScopeCapture 团队 rail 捕获路由标记（true = team scope，Python
	// _TeamTrajectoryCaptureMixin._capture_route 语义；agent rail 恒 false）
	teamScopeCapture bool
	// defaultMemberRole 默认成员角色。
	// Python: EvolutionRail._default_member_role
	defaultMemberRole string
	// bgTasks 后台任务集合（bgTasksMu 保护：共享 rail 多会话并发触发）
	bgTasksMu sync.Mutex
	bgTasks   map[*utils.BackgroundTask]bool
	// hostEventsMu 保护 pendingHostEvents（后台演进 goroutine 并发写入）
	hostEventsMu sync.Mutex
	// pendingHostEvents 待排空的主机事件缓冲
	pendingHostEvents []*stream.OutputSchema
}

// EvolutionRailOption EvolutionRail 构造选项函数。
type EvolutionRailOption func(*EvolutionRail)

// ──────────────────────────── 常量 ────────────────────────────

// logComponent 日志组件常量
const logComponent = logger.ComponentAgentCore

// invokeCaptureExtraKey 回调上下文 extra 中的 invoke 采集标记键（Go 侧对齐
// Python ContextVar 的每 invoke 采集定位，ForkForToolCall 会随 extra 快照继承）。
const invokeCaptureExtraKey = "__evolution_invoke_capture__"

// ──────────────────────────── 导出函数 ────────────────────────────

// NewEvolutionRail 创建演化轨道基类实例。
// ext 参数为扩展点接口，不能为 nil；opts 可选覆盖默认配置。
// Python: EvolutionRail.__init__(
//
//	trajectory_store=None, team_trajectory_store=None(已废弃),
//	max_trajectory_steps=200, evolution_trigger=AFTER_INVOKE,
//	async_evolution=True, max_concurrent_evolution=1, disabled_skills=None
//
//	Python: )
func NewEvolutionRail(ext EvolutionExtension, opts ...EvolutionRailOption) *EvolutionRail {
	r := &EvolutionRail{
		ext:                ext,
		trajectoryStore:    trajectory.NewInMemoryTrajectoryStore(),
		maxTrajectorySteps: 200,
		evolutionTrigger:   TriggerAfterInvoke,
		asyncEvolution:     true,
		evolutionSem:       make(chan struct{}, 1),
		disabledSkills:     make(map[string]bool),
		bgTasks:            make(map[*utils.BackgroundTask]bool),
		pendingHostEvents:  make([]*stream.OutputSchema, 0),
	}
	for _, opt := range opts {
		opt(r)
	}
	return r
}

// WithTrajectoryStore 设置轨迹存储。
func WithTrajectoryStore(store trajectory.TrajectoryStore) EvolutionRailOption {
	return func(r *EvolutionRail) { r.trajectoryStore = store }
}

// WithMaxTrajectorySteps 设置最大轨迹步骤数。
func WithMaxTrajectorySteps(n int) EvolutionRailOption {
	return func(r *EvolutionRail) { r.maxTrajectorySteps = n }
}

// WithEvolutionTrigger 设置演化触发时机。
func WithEvolutionTrigger(trigger EvolutionTriggerPoint) EvolutionRailOption {
	return func(r *EvolutionRail) { r.evolutionTrigger = trigger }
}

// WithAsyncEvolution 设置是否异步执行演化。
func WithAsyncEvolution(async bool) EvolutionRailOption {
	return func(r *EvolutionRail) { r.asyncEvolution = async }
}

// WithMaxConcurrentEvolution 设置最大并发演化数。
func WithMaxConcurrentEvolution(n int) EvolutionRailOption {
	return func(r *EvolutionRail) { r.evolutionSem = make(chan struct{}, n) }
}

// WithDisabledSkills 设置禁用的技能名称列表。
func WithDisabledSkills(names []string) EvolutionRailOption {
	return func(r *EvolutionRail) { r.disabledSkills = normalizeSkillNames(names) }
}

// WithDefaultMemberRole 设置默认成员角色。
// Python: EvolutionRail(default_member_role=...)
func WithDefaultMemberRole(role string) EvolutionRailOption {
	return func(r *EvolutionRail) {
		r.defaultMemberRole = role
	}
}

// Priority 返回优先级 60。
// Python: EvolutionRail.priority = 60
func (r *EvolutionRail) Priority() int { return 60 }

// TrajectoryStore 返回轨迹存储。
func (r *EvolutionRail) TrajectoryStore() trajectory.TrajectoryStore {
	return r.trajectoryStore
}

// DisabledSkills 返回禁用技能集合。
func (r *EvolutionRail) DisabledSkills() map[string]bool {
	return r.disabledSkills
}

// CurrentWindowTrajectory 返回当前采集 scope 的窗口投影（子类跨包读面）。
// Python: 子类经继承读 _project_window(self._current_capture())（evolution_rail.py:578）；
// Go 跨包（rails/skills 子 rail）以导出方法承载同一归属
// （规则 12.3 偏差：Python 无对应公共方法，2026-12-20 22.8 采集面回收引入）。
func (r *EvolutionRail) CurrentWindowTrajectory() *trajectory.Trajectory {
	traj, err := r.projectScopeWindow(r.currentCaptureSnapshot())
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("scope window projection failed")
		return nil
	}
	return traj
}

// CurrentCaptureSessionID 返回当前采集会话 ID（子类跨包读面）。
// Python: 子类经继承读 self._current_capture().session_id；
// Go 跨包以导出方法承载同一归属（同上偏差登记）。
func (r *EvolutionRail) CurrentCaptureSessionID() string {
	capture := r.currentCaptureSnapshot()
	if capture == nil {
		return ""
	}
	return capture.sessionID
}

// PushSpanForTest 经真实 otel provider 推送一个 canonical span（跨包测试
// 注入面；22.8 采集面回收后 builder 注入面删除，订阅路由为唯一入口）。
// 注意：不 Shutdown provider——sdk Shutdown 会调 processor.Shutdown 清空
// 全部订阅（含 rail 的活跃订阅）。
func (r *EvolutionRail) PushSpanForTest(name string, attrs map[string]string) {
	proc, ok := r.scopeProcessor().(*trajectory.TrajectorySpanProcessor)
	if !ok {
		return
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(proc))
	opts := make([]trace.SpanStartOption, 0, len(attrs))
	for k, v := range attrs {
		opts = append(opts, trace.WithAttributes(attribute.String(k, v)))
	}
	_, span := tp.Tracer("evolution-test").Start(context.Background(), name, opts...)
	span.End()
}

// 【12-04 迁移注记】SetTrajectorySink / publishTrajectorySnapshot /
// MemberTrajectorySnapshot 已删除：上游 HEAD 无 set_trajectory_sink /
// publish_member_trajectory（registry 链为 Go 侧旧模型遗产，规则 8）。
// 跨成员轨迹可见性改由 TrajectorySpanProcessor 订阅窗口承载（25.2b）。

// EmitHostEvent 缓存一个主机事件。
// Python: EvolutionRail.emit_host_event(event)
func (r *EvolutionRail) EmitHostEvent(event *stream.OutputSchema) {
	if event == nil {
		return
	}
	r.hostEventsMu.Lock()
	r.pendingHostEvents = append(r.pendingHostEvents, event)
	r.hostEventsMu.Unlock()
}

// DrainPendingHostEvents 返回并清空主机事件缓冲。
// 如果 wait=true，先等待所有未完成的后台任务；timeout 控制最大等待时间。
// timeout=nil 时自动回退到 GetEvolutionTotalTimeoutSecs；timeout > 0 时精确超时，超时后返回已收集的事件。
// Python: EvolutionRail.drain_pending_host_events(wait, timeout)
// Python 在 timeout=None 时回退：timeout = self._get_evolution_total_timeout_secs()
func (r *EvolutionRail) DrainPendingHostEvents(wait bool, timeout *time.Duration) []*stream.OutputSchema {
	if wait {
		// 筛选未完成的任务
		pending := r.pendingBackgroundTasks()
		if len(pending) > 0 {
			// Python: if timeout is None: timeout = self._get_evolution_total_timeout_secs()
			effectiveTimeout := timeout
			if effectiveTimeout == nil {
				timeoutSecs := r.ext.GetEvolutionTotalTimeoutSecs()
				if timeoutSecs > 0 {
					d := time.Duration(timeoutSecs * float64(time.Second))
					effectiveTimeout = &d
				}
			}

			if effectiveTimeout != nil && *effectiveTimeout > 0 {
				// 精确超时等待
				ctx, cancel := context.WithTimeout(context.Background(), *effectiveTimeout)
				defer cancel()
				for _, task := range pending {
					select {
					case <-task.Done():
						// 任务在超时前完成
					case <-ctx.Done():
						// 超时，停止等待后续任务
						goto collectEvents
					}
				}
			} else {
				// 无超时限制，等待所有任务完成
				for _, task := range pending {
					_ = task.Wait()
				}
			}
			// 清理已完成任务
			r.pruneDoneBackgroundTasks()
		}
	}

collectEvents:
	drainedList := r.collectPendingHostEvents()

	logger.Debug(logComponent).
		Int("drained_count", len(drainedList)).
		Msg("DrainPendingHostEvents completed")

	return drainedList
}

// DrainPendingApprovalEvents 兼容别名，返回并清空主机事件缓冲。
// Python: EvolutionRail.drain_pending_approval_events(wait, timeout)
func (r *EvolutionRail) DrainPendingApprovalEvents(wait bool, timeout *time.Duration) []*stream.OutputSchema {
	return r.DrainPendingHostEvents(wait, timeout)
}

// CleanupBackgroundTasks 取消并清空所有后台任务。
// Python: EvolutionRail.cleanup_background_tasks()
func (r *EvolutionRail) CleanupBackgroundTasks() error {
	r.bgTasksMu.Lock()
	tasks := make([]*utils.BackgroundTask, 0, len(r.bgTasks))
	for task := range r.bgTasks {
		tasks = append(tasks, task)
	}
	r.bgTasks = map[*utils.BackgroundTask]bool{}
	r.bgTasksMu.Unlock()
	for _, task := range tasks {
		select {
		case <-task.Done():
			// 任务已完成
		default:
			_ = task.Stop(5 * time.Second)
		}
	}
	return nil
}

// GetCallbacks 合并 DeepAgent 基础事件 + Evolution 扩展事件的回调映射。
// 注册 5 个事件：BeforeInvoke / AfterModelCall / AfterToolCall / AfterInvoke / AfterTaskIteration。
// Python: EvolutionRail 注册 before_invoke / after_model_call / after_tool_call / after_invoke / after_task_iteration
func (r *EvolutionRail) GetCallbacks() map[agentinterfaces.AgentCallbackEvent]cb.PerAgentCallbackFunc {
	callbacks := r.DeepAgentRail.GetCallbacks()

	callbacks[agentinterfaces.CallbackBeforeInvoke] = func(ctx context.Context, railCtx any) error {
		return r.BeforeInvoke(ctx, railCtx.(*agentinterfaces.AgentCallbackContext))
	}
	callbacks[agentinterfaces.CallbackAfterModelCall] = func(ctx context.Context, railCtx any) error {
		return r.AfterModelCall(ctx, railCtx.(*agentinterfaces.AgentCallbackContext))
	}
	callbacks[agentinterfaces.CallbackAfterToolCall] = func(ctx context.Context, railCtx any) error {
		return r.AfterToolCall(ctx, railCtx.(*agentinterfaces.AgentCallbackContext))
	}
	callbacks[agentinterfaces.CallbackAfterInvoke] = func(ctx context.Context, railCtx any) error {
		return r.AfterInvoke(ctx, railCtx.(*agentinterfaces.AgentCallbackContext))
	}
	callbacks[agentinterfaces.CallbackAfterTaskIteration] = func(ctx context.Context, railCtx any) error {
		return r.AfterTaskIteration(ctx, railCtx.(*agentinterfaces.AgentCallbackContext))
	}

	return callbacks
}

// BeforeInvoke 在每次 invoke 开始时创建 invoke 局部 processor 订阅。
// Final 回调——子类不应覆写，通过 ext.OnBeforeInvoke 扩展。
// Python: EvolutionRail.before_invoke(ctx)（"Create one invoke-local
// processor subscription"）；2026-12-20 22.8 采集面回收：builder 构造/
// 复用段删除（Python 无 builder），订阅面 beginScopeCapture 承载。
func (r *EvolutionRail) BeforeInvoke(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	inputs, ok := cbc.Inputs().(*agentinterfaces.InvokeInputs)
	if !ok {
		return nil
	}

	sessionID := r.resolveSessionID(cbc, inputs)
	if sessionID == "" {
		// 偏差 D-25.2b-9：Go harness 在 BeforeInvoke 时会话 ID 可为空（旧实现
		// 容忍空串）；上游 offline/builder.py 校验 session_id 必填。此处回退
		// "unknown" 保持收集不中断，回收条件=无。
		sessionID = "unknown"
	}

	// Python: 捕获 member_id 用于团队轨迹聚合
	_, memberID, teamID := r.captureRouteForCallback(cbc)

	capture := r.beginScopeCapture(sessionID, memberID, teamID)
	if cbc != nil {
		cbc.SetExtra(invokeCaptureExtraKey, capture)
	}

	logger.Debug(logComponent).
		Str("session_id", sessionID).
		Str("member_id", memberID).
		Str("member_role", r.memberRole).
		Msg("trajectory capture subscription created")

	if err := r.ext.OnBeforeInvoke(ctx, cbc); err != nil {
		r.endScopeCapture(capture)
		if cbc != nil {
			cbc.DeleteExtra(invokeCaptureExtraKey)
		}
		return err
	}
	return nil
}

// AfterModelCall 在每次模型调用后排空订阅增量并触发演化扩展点。
// Final 回调——子类不应覆写，通过 ext.OnAfterModelCall 扩展。
// Python: EvolutionRail.after_model_call(ctx)（"Drain the current subscription,
// enrich RL fields, then hook"）。
func (r *EvolutionRail) AfterModelCall(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	inputs, ok := cbc.Inputs().(*agentinterfaces.ModelCallInputs)
	if !ok {
		return nil
	}

	// Python: after_model_call 以 merge=False drain，随后把 enrich 后的
	// increment 合并回 scope 窗口（evolution_rail.py:400-407）——
	// 消费 + 回并缺一不可：只消费不合并会让窗口丢失全部 llm span
	//（15.24a 集成实证，main 既有红根因之一）。
	capture := r.captureForCallback(cbc)
	window, increment, issues, derr := r.drainForHook(capture, "llm", false)
	if derr != nil {
		logger.Warn(logComponent).Err(derr).Msg("scope window drain failed")
	}
	logCaptureIssues(issues)
	if capture != nil && increment != nil && len(issues) == 0 {
		// Python: enriched_increment = self._enrich_latest_llm(increment, inputs.response)
		enriched := enrichLatestLLM(increment, inputs.Response)
		// Python: trajectory = self._merge_clean_increment(capture, enriched_increment)
		if merged, merr := r.mergeIncrement(capture, enriched); merr == nil {
			window = merged
		} else {
			logger.Warn(logComponent).Err(merr).Msg("llm increment window merge failed")
		}
	}

	// Python: 触发扩展点
	if err := r.ext.OnAfterModelCall(ctx, cbc); err != nil {
		return err
	}

	// Python: if trigger == AFTER_MODEL_CALL and _allow_evolution_trigger → _trigger_evolution
	if r.evolutionTrigger == TriggerAfterModelCall &&
		r.ext.AllowEvolutionTrigger(TriggerAfterModelCall, cbc) {
		if window != nil {
			return r.triggerEvolution(ctx, window, cbc)
		}
	}

	return nil
}

// AfterToolCall 在每次工具调用后排空订阅增量并触发演化扩展点。
// Final 回调——子类不应覆写，通过 ext.OnAfterToolCall 扩展。
// Python: EvolutionRail.after_tool_call(ctx)（"Drain the current subscription,
// then invoke the tool hook"）。
func (r *EvolutionRail) AfterToolCall(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	// 12-04：scope 窗口增量。2026-11-21 审计修复：改经 drainForHook（required="tool"）。
	// 2026-12-20 22.8 采集面回收：手动组装的 execute_tool span 段删除——
	// 工具 span 经 processor 订阅（llm/tool/event 全类别）进入增量，与 Python 一致。
	capture := r.captureForCallback(cbc)
	window, _, issues, derr := r.drainForHook(capture, "tool", true)
	if derr != nil {
		logger.Warn(logComponent).Err(derr).Msg("scope window drain failed")
	}
	logCaptureIssues(issues)

	// Python: 触发扩展点
	if err := r.ext.OnAfterToolCall(ctx, cbc); err != nil {
		return err
	}

	// Python: if trigger == AFTER_TOOL_CALL → _trigger_evolution
	if r.evolutionTrigger == TriggerAfterToolCall &&
		r.ext.AllowEvolutionTrigger(TriggerAfterToolCall, cbc) {
		if window != nil {
			return r.triggerEvolution(ctx, window, cbc)
		}
	}

	return nil
}

// AfterTaskIteration 在每次任务循环迭代后触发扩展点。
// Python: EvolutionRail.after_task_iteration(ctx)
func (r *EvolutionRail) AfterTaskIteration(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	// 2026-11-21 审计修复：最终 drain（Python after_task_iteration 的 _drain_for_hook）。
	capture := r.captureForCallback(cbc)
	window, _, issues, derr := r.drainForHook(capture, "", true)
	if derr != nil {
		logger.Warn(logComponent).Err(derr).Msg("scope window drain failed")
	}
	logCaptureIssues(issues)

	// Python: await self._on_after_task_iteration(ctx)
	if err := r.ext.OnAfterTaskIteration(ctx, cbc); err != nil {
		return err
	}

	// Python: if trigger == AFTER_TASK_ITERATION → _trigger_evolution
	if r.evolutionTrigger == TriggerAfterTaskIteration &&
		r.ext.AllowEvolutionTrigger(TriggerAfterTaskIteration, cbc) {
		if window != nil {
			return r.triggerEvolution(ctx, window, cbc)
		}
	}

	return nil
}

// AfterInvoke 在每次 invoke 结束后保存轨迹并触发演化。
// Final 回调——子类不应覆写，通过 ext.OnAfterInvoke 扩展。
// Python: EvolutionRail.after_invoke(ctx)
func (r *EvolutionRail) AfterInvoke(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	// 2026-11-21 审计修复（17.6 基座缺口 1-6）：对齐 Python after_invoke——
	// 最终 drain（gate 生效）→ ext 扩展点（TrajectoryRail 归档挂点）→
	// 触发（trajectory 非 nil 才触发）→ finally 释放订阅。
	// Python 基类 after_invoke 不落 store（归档属 TrajectoryRail 覆写），
	// 原 Go 无条件 saveTrajectory 为结构漂移，已删除。
	capture := r.captureForCallback(cbc)
	defer func() {
		r.endScopeCapture(capture)
		if cbc != nil {
			cbc.DeleteExtra(invokeCaptureExtraKey)
		}
	}()

	window, _, issues, derr := r.drainForHook(capture, "", true)
	if derr != nil {
		logger.Warn(logComponent).Err(derr).Msg("scope window final drain failed")
	}
	logCaptureIssues(issues)

	// Python: await self._on_after_invoke(ctx)
	if err := r.ext.OnAfterInvoke(ctx, cbc); err != nil {
		return err
	}

	// Python: if trigger == AFTER_INVOKE and _allow_evolution_trigger:
	//     if trajectory is not None: await _trigger_evolution + _on_after_evolution_triggered
	if r.evolutionTrigger == TriggerAfterInvoke &&
		r.ext.AllowEvolutionTrigger(TriggerAfterInvoke, cbc) {
		if window != nil {
			if err := r.triggerEvolution(ctx, window, cbc); err != nil {
				return err
			}
			if err := r.ext.OnAfterEvolutionTriggered(ctx, window, cbc); err != nil {
				return err
			}
		}
	}

	return nil
}

// resolveSessionID 解析运行时 session ID。
// Python: _resolve_trajectory_session_id(ctx, inputs)
// Python 实现：从 ctx.session 获取 session_id，回退到 inputs.conversation_id
func (r *EvolutionRail) resolveSessionID(cbc *agentinterfaces.AgentCallbackContext, inputs *agentinterfaces.InvokeInputs) string {
	sess := cbc.Session()
	if sess != nil {
		if sid := sess.GetSessionID(); sid != "" {
			return sid
		}
	}
	if inputs != nil && inputs.ConversationID != "" {
		return inputs.ConversationID
	}
	return ""
}

// ──────────────────────────── 非导出函数（drain/gate 链） ────────────────────────────

// drainForHook 排空一次订阅增量并应用 clean-window quality gate。
// Python: evolution_rail.py:777 _drain_for_hook。
// 返回 (窗口轨迹, 增量轨迹, 质量问题清单, 错误)；gate 生效时窗口为 nil。
// 2026-12-20 22.8 采集面回收（原 D-25.2b-11 偏差销账）：增量权威源=
// processor.Drain 订阅（Python: _trajectory_span_processor.drain(capture.subscription)，
// 含全部订阅类别 llm/tool/event——context.window.commit 事件由此进窗口），
// 原 builder 游标增量源（collectScopeIncrement）与手动组装面删除。
func (r *EvolutionRail) drainForHook(capture *invokeCapture, requiredCategory string,
	merge bool) (*trajectory.Trajectory, *trajectory.Trajectory, []map[string]any, error) {
	if capture == nil {
		return nil, nil, nil, nil
	}
	// Python: increment, issues = self._trajectory_span_processor.drain(capture.subscription)
	processor := r.scopeProcessor()
	if processor == nil {
		return nil, nil, nil, nil
	}
	increment, drainIssues := processor.Drain(capture.subscription)
	issues := drainIssues
	if increment != nil {
		// Python: self._record_execution_increment(capture, increment)
		r.recordExecutionIncrement(capture, increment)
		// Python: issues = tuple(issues) + self._capture_quality_issues(increment)
		issues = append(issues, captureQualityIssues(increment)...)
	}
	// Python: RSITrajectoryRail._drain_for_hook 覆写收集 capture_issues——
	// Go 经可选观察接口在 gate 判定前回调（含空清单）。
	if observer, ok := r.ext.(CaptureIssueObserver); ok {
		observer.ObserveCaptureIssues(issues)
	}
	if len(issues) > 0 {
		// Python: if issues: return None, increment, issues——clean-window gate。
		return nil, increment, issues, nil
	}
	if requiredCategory != "" {
		// Python: 增量中不存在对应类别 ended span → missing_required_span
		// （捕获质量失败，非业务错误）。
		hasRequired := false
		if increment != nil {
			for _, span := range trajectory.IterSpans(increment.ToOTLP()) {
				if trajectory.SpanCategory(span) == requiredCategory {
					hasRequired = true
					break
				}
			}
		}
		if !hasRequired {
			return nil, increment, []map[string]any{
				{"code": "missing_required_span", "category": requiredCategory},
			}, nil
		}
	}
	if increment != nil && merge {
		window, err := r.mergeIncrement(capture, increment)
		if err != nil {
			return nil, increment, nil, err
		}
		return window, increment, nil, nil
	}
	// Python: return self._project_window(capture), None-or-increment, ()
	projection, err := r.projectScopeWindow(capture)
	if err != nil {
		return nil, increment, nil, err
	}
	return projection, increment, nil, nil
}

// captureQualityIssues 报告 processor 无法推断的解析/连续性失败。
// Python: evolution_rail.py:754 _capture_quality_issues——tool span 的
// arguments/result 形似 JSON（[/{ 开头）时必须可解析，否则记
// tool_payload_json_error。
func captureQualityIssues(traj *trajectory.Trajectory) []map[string]any {
	if traj == nil {
		return nil
	}
	var issues []map[string]any
	for _, span := range trajectory.IterSpans(traj.ToOTLP()) {
		if trajectory.SpanCategory(span) != "tool" {
			continue
		}
		attrs := trajectory.SpanAttributes(span)
		for _, key := range []string{
			obs.GenAIToolCallArguments,
			obs.GenAIToolCallResult,
		} {
			value, ok := attrs[key].(string)
			if !ok {
				continue
			}
			trimmed := strings.TrimSpace(value)
			if trimmed == "" || (trimmed[0] != '[' && trimmed[0] != '{') {
				continue
			}
			var probe any
			if err := json.Unmarshal([]byte(trimmed), &probe); err != nil {
				issues = append(issues, map[string]any{
					"code": "tool_payload_json_error", "attribute": key,
				})
			}
		}
	}
	return issues
}

// logCaptureIssues 记录采集质量问题（Python gate 丢弃轨迹的可见性日志）。
func logCaptureIssues(issues []map[string]any) {
	for _, issue := range issues {
		code, _ := issue["code"].(string)
		logger.Warn(logComponent).
			Str("issue_code", code).
			Msg("trajectory capture quality issue; increment excluded from clean window")
	}
}

// recordExecutionIncrement 执行增量记录扩展点（基类不归档）。
// Python: evolution_rail.py:816 _record_execution_increment——基类空实现，
// TrajectoryRail 覆写归档；Go 经可选接口 executionIncrementRecorder 分派
// （偏差登记：Python 方法覆写 → Go 可选接口断言，与 Final 回调设计同源）。
func (r *EvolutionRail) recordExecutionIncrement(capture *invokeCapture, increment *trajectory.Trajectory) {
	if recorder, ok := r.ext.(executionIncrementRecorder); ok {
		recorder.archiveExecutionIncrement(capture, increment)
	}
}

// triggerEvolution 根据配置异步或同步触发演化。
// Python: _trigger_evolution(trajectory, ctx)
// Python 实现：
//   - 异步模式：快照 → 创建后台任务 → _safe_run_evolution
//   - 同步模式：直接调用 run_evolution(trajectory, ctx)
func (r *EvolutionRail) triggerEvolution(ctx context.Context, traj *trajectory.Trajectory, cbc *agentinterfaces.AgentCallbackContext) error {
	if r.asyncEvolution {
		// Python: Phase 1 — 同步捕获快照
		snapshot := r.ext.SnapshotForEvolution(ctx, traj, cbc)
		if snapshot == nil {
			return nil
		}

		// Python: Phase 2 — 启动后台任务
		skillName := formatSkillName(snapshot)
		// Python: asyncio.create_task(_safe_run_evolution(...)) 是独立任务，
		// 不随调用方请求取消；Go 传 context.WithoutCancel 保留值但剥离取消/截止时间，
		// 否则并发会话排队等 evolution_sem 时会被已结束 invoke 的 ctx 取消而丢演进。
		taskCtx := context.Background()
		if ctx != nil {
			taskCtx = context.WithoutCancel(ctx)
		}
		bgTask, err := utils.CreateBackgroundTask(
			taskCtx,
			func(bgCtx context.Context) error {
				return r.safeRunEvolution(bgCtx, snapshot)
			},
			"evolution-"+skillName, "evolution",
		)
		if err != nil {
			logger.Warn(logComponent).Err(err).Msg("Failed to create evolution background task")
			return err
		}
		r.bgTasksMu.Lock()
		r.bgTasks[bgTask] = true
		r.bgTasksMu.Unlock()

		// Python: 清理已完成任务
		r.pruneDoneBackgroundTasks()
	} else {
		// Python: 同步模式 — 对齐 Python 双层异常保护，也走 safeRunEvolution
		// Python 的 sync 路径由 run_evolution 内部 try/except（静默捕获）+
		// _safe_run_evolution 外部 try/except（emit 事件）共同保护
		snapshot := r.ext.SnapshotForEvolution(ctx, traj, cbc)
		if snapshot == nil {
			return nil
		}
		return r.safeRunEvolution(ctx, snapshot)
	}
	return nil
}

// safeRunEvolution 后台安全执行演化（信号量 + 异常捕获）。
// Python: _safe_run_evolution(snapshot)
// Python 实现：
//   - 获取 evolution_sem 信号量
//   - 调用 run_evolution(trajectory, ctx=None, snapshot=snapshot)
//   - 捕获异常 → _emit_background_outcome_event
func (r *EvolutionRail) safeRunEvolution(ctx context.Context, snapshot *EvolutionSnapshot) error {
	// Python: total_timeout = self._get_evolution_total_timeout_secs()
	timeoutSecs := r.ext.GetEvolutionTotalTimeoutSecs()
	if timeoutSecs > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(timeoutSecs*float64(time.Second)))
		defer cancel()
	}

	// Python: async with self._evolution_sem
	select {
	case r.evolutionSem <- struct{}{}:
		defer func() { <-r.evolutionSem }()
	case <-ctx.Done():
		logger.Warn(logComponent).Err(ctx.Err()).Msg("safeRunEvolution: semaphore acquisition canceled")
		return ctx.Err()
	}

	traj := snapshot.Trajectory
	err := r.ext.RunEvolution(ctx, traj, snapshot)
	if err != nil {
		// Python: except TimeoutError → outcome = {"status": "timed_out", "message": f"background evolution timed out after {timeout}s"}
		if ctx.Err() == context.DeadlineExceeded {
			timeoutText := formatTimeoutSecs(timeoutSecs)
			outcome := map[string]string{
				"status":  "timed_out",
				"message": "background evolution timed out after " + timeoutText + "s",
			}
			logger.Warn(logComponent).Str("timeout_secs", timeoutText).Msg("Background evolution execution timed out")
			r.emitBackgroundOutcomeEvent(outcome)
			return err
		}
		// Python: except Exception as exc → outcome = {"status": "failed", "message": str(exc)}
		outcome := map[string]string{
			"status":  "failed",
			"message": err.Error(),
		}
		logger.Warn(logComponent).Err(err).Msg("Background evolution execution failed")
		r.emitBackgroundOutcomeEvent(outcome)
	}
	return err
}

// emitBackgroundOutcomeEvent 将后台执行结果写入主机事件缓冲。
// Python: _emit_background_outcome_event(outcome)
// Python 实现：构建 EvolutionHostEventMeta + OutputSchema → emit_host_event
func (r *EvolutionRail) emitBackgroundOutcomeEvent(outcome map[string]string) {
	status := outcome["status"]
	if status == "" {
		status = "unknown"
	}
	meta := EvolutionHostEventMeta{
		EventKind:  EvolutionEventKindOutcome,
		RailKind:   stringPtr(outcome["rail_kind"]),
		Stage:      stringPtr(outcome["stage"]),
		SkillName:  stringPtr(outcome["skill_name"]),
		RequestID:  stringPtr(outcome["request_id"]),
		SignalType: stringPtr(outcome["signal_type"]),
		Source:     stringPtr(outcome["source"]),
		Status:     &status,
	}

	// Python: content = f"[Evolution] {outcome['message']}\n"
	message := outcome["message"]
	if message == "" {
		message = "background evolution completed with unknown outcome"
	}

	r.EmitHostEvent(&stream.OutputSchema{
		Type:  "llm_reasoning",
		Index: 0,
		Payload: map[string]any{
			"content":         "[Evolution] " + message + "\n",
			"_evolution_meta": meta.ToPayload(),
		},
	})
}

// collectPendingHostEvents 返回并清空主机事件缓冲。
// Python: _collect_pending_host_events()
func (r *EvolutionRail) collectPendingHostEvents() []*stream.OutputSchema {
	r.hostEventsMu.Lock()
	defer r.hostEventsMu.Unlock()
	events := r.pendingHostEvents
	r.pendingHostEvents = make([]*stream.OutputSchema, 0)
	return events
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// pendingBackgroundTasks 取当前未完成后台任务快照并移除已完成项。
func (r *EvolutionRail) pendingBackgroundTasks() []*utils.BackgroundTask {
	r.bgTasksMu.Lock()
	defer r.bgTasksMu.Unlock()
	pending := make([]*utils.BackgroundTask, 0, len(r.bgTasks))
	for task := range r.bgTasks {
		select {
		case <-task.Done():
			delete(r.bgTasks, task)
		default:
			pending = append(pending, task)
		}
	}
	return pending
}

// pruneDoneBackgroundTasks 清理已完成后台任务。
func (r *EvolutionRail) pruneDoneBackgroundTasks() {
	r.bgTasksMu.Lock()
	defer r.bgTasksMu.Unlock()
	for task := range r.bgTasks {
		select {
		case <-task.Done():
			delete(r.bgTasks, task)
		default:
		}
	}
}

// stringPtr 返回字符串指针，空字符串返回 nil。
func stringPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// isSkillDisabled 检查技能是否被禁用。
// Python: skill_name in self._disabled_skills
func (r *EvolutionRail) isSkillDisabled(skillName string) bool {
	return r.disabledSkills[skillName]
}

// getAgentIDStr 从回调上下文获取 agent ID 字符串。
func getAgentIDStr(cbc *agentinterfaces.AgentCallbackContext) string {
	if cbc == nil || cbc.Agent() == nil {
		return "unknown"
	}
	if card := cbc.Agent().Card(); card != nil {
		return card.GetID()
	}
	return "unknown"
}

// formatTimeoutSecs 将超时秒数格式化为字符串，去除尾部无意义的零。
// Python: f"{total_timeout:.2f}".rstrip("0").rstrip(".")
func formatTimeoutSecs(secs float64) string {
	s := fmt.Sprintf("%.2f", secs)
	s = strings.TrimRight(s, "0")
	s = strings.TrimRight(s, ".")
	return s
}

// responseToTextAttr 从响应字典提取回复文本（LLM span completion 属性）。
// 12-04 注记：Python 侧 window 增量收集由观测链完成；Go 在 rail 内手工
// 构造 span（collector 风格，与 Python offline/builder.py 的 write_llm_exchange
// 路径同一套属性 schema）。
func responseToTextAttr(response map[string]any) string {
	if response == nil {
		return ""
	}
	if choices, ok := response["choices"].([]any); ok && len(choices) > 0 {
		if choice, ok := choices[0].(map[string]any); ok {
			if message, ok := choice["message"].(map[string]any); ok {
				if content, ok := message["content"].(string); ok {
					return content
				}
			}
		}
	}
	if content, ok := response["content"].(string); ok {
		return content
	}
	return ""
}

// argsToJSONAttr 参数/结果 → JSON 字符串属性（工具 span 约定）。
func argsToJSONAttr(value any) string {
	if value == nil {
		return ""
	}
	if m, ok := value.(map[string]any); ok && len(m) == 0 {
		return "{}"
	}
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%v", value)
	}
	return string(data)
}

// DefaultMemberRole 返回默认成员角色（测试观测面）。
func (r *EvolutionRail) DefaultMemberRole() string { return r.defaultMemberRole }

// SetExtension 换装扩展点实现（TrajectoryRail/RSITrajectoryRail ext 包装挂载用；
// 跨包导出——RSI evaluator 子包构造时换装）。
func (r *EvolutionRail) SetExtension(ext EvolutionExtension) { r.ext = ext }

// GetExtension 读取当前扩展点实现。
func (r *EvolutionRail) GetExtension() EvolutionExtension { return r.ext }

// TrajectoryToMessages 基类级轨迹消息投影（子类跨包访问入口）。
// Python: EvolutionRail._trajectory_to_messages（evolution_rail.py:1008）——
// Python 子类经继承访问；Go 跨包（rails/skills 子 rail）以导出方法承载同一归属。
func (r *EvolutionRail) TrajectoryToMessages(traj *trajectory.Trajectory) []map[string]any {
	return trajectoryToMessages(traj)
}
