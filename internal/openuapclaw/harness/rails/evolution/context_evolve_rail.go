package evolution

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/utils"
	evolving "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/optimizer/context_evolve_call/contracts"
	evoschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/signal"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/updater/single_dim"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/operator"
	cb "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	saprompts "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/prompts"
)

// ──────────────────────────── 结构体 ────────────────────────────

// OutcomeResolver 将任务回调上下文/轨迹归一化为任务结果词汇。
// Python: context_evolve_rail.py OutcomeResolver
type OutcomeResolver func(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext, traj *trajectory.Trajectory) string

// contextEvolveInvokeState 一次 invoke 的读侧状态（替代 Python ContextVar）。
type contextEvolveInvokeState struct {
	mu           sync.Mutex
	query        string
	retrievalKey string
	retrieval    *contracts.ContextRetrievalResult
}

// ContextEvolveRail 算法无关的语境演进在线驱动模板（首个算法 Metis）。
//
// 读侧：before_task_iteration 按 query 检索经注入的 ContextRetriever，
// before_model_call 将渲染 content 作为 prompt section 注入；
// 写侧：evolution trigger 时构建 signal 并跑标准在线契约
// （SingleDimUpdater -> execute_updates -> ContextEvolveRecord -> Store.commit）。
// 单写者：每个 (algorithm_id, scope_id) 每进程仅允许一个存活 rail。
//
// Python: harness/rails/evolution/context_evolve_rail.py:109 ContextEvolveRail
type ContextEvolveRail struct {
	*EvolutionRail

	// retriever 读侧检索器
	retriever contracts.ContextRetriever
	// store 状态边界
	store contracts.ContextStore
	// optimizer 优化器
	optimizer optimizer.BaseOptimizer
	// optimizerAlgorithmID 算法标识（记录来源）
	optimizerAlgorithmID string
	// operator 预览算子
	operator operator.Operator
	// targets 绑定目标列表
	targets []string
	// scopeID 稳定状态作用域
	scopeID string
	// sectionName 注入 prompt section 名
	sectionName string
	// sectionPriority 注入 prompt section 优先级
	sectionPriority int
	// signalType 演化信号类型
	signalType string
	// outcomeResolver 结果归一化回调
	outcomeResolver OutcomeResolver
	// injectContext 是否注入检索结果
	injectContext bool
	// autoEvolve 是否在任务完成后自动演进
	autoEvolve bool
	// updater 单维更新器
	updater *single_dim.SingleDimUpdater
	// systemPromptBuilder init 绑定的 prompt builder
	systemPromptBuilder saprompts.SystemPromptBuilderInterface
	// invokeStateKey cbc.extra 中的 per-invoke 状态键
	invokeStateKey string
	// writerKey (algorithm_id, scope_id) 单写者键
	writerKey [2]string
	// signalContextBuilder 算法自定义 signal 上下文字段构建
	signalContextBuilder func(*ContextEvolveFacts) map[string]any
	// closeMu 保护 closeScheduled
	closeMu sync.Mutex
	// closeScheduled close drain 是否已调度
	closeScheduled bool
	// stateMu 保护 invokeStates（跨 DeepAgent/task loop/ReAct 多 cbc 层共享同 invoke 读状态）
	stateMu sync.Mutex
	// invokeStates sessionID -> 该会话当前 invoke 读侧状态
	invokeStates map[string]*contextEvolveInvokeState
}

// ContextEvolveRailOption 构造选项函数。
type ContextEvolveRailOption func(*contextEvolveRailConfig)

// contextEvolveRailConfig 构造配置（内部）。
type contextEvolveRailConfig struct {
	signalType           string
	outcomeResolver      OutcomeResolver
	injectContext        bool
	autoEvolve           bool
	evolutionTrigger     EvolutionTriggerPoint
	asyncEvolution       bool
	maxConcurrent        int
	signalContextBuilder func(*ContextEvolveFacts) map[string]any
}

// ──────────────────────────── 常量 ────────────────────────────

// defaultContextEvolveMaxConcurrent 默认并发演化上限。
const defaultContextEvolveMaxConcurrent = 1

var (
	// contextEvolveWriterRegistry 单写者注册表：(algorithm_id, scope_id) -> rail。
	// Python: ContextEvolveRail._WRITER_REGISTRY
	contextEvolveWriterRegistry   = map[[2]string]*ContextEvolveRail{}
	contextEvolveWriterRegistryMu sync.Mutex
)

// ──────────────────────────── 导出函数 ────────────────────────────

// WithContextEvolveSignalType 设置发出的演化信号类型。
func WithContextEvolveSignalType(signalType string) ContextEvolveRailOption {
	return func(c *contextEvolveRailConfig) { c.signalType = signalType }
}

// WithContextEvolveOutcomeResolver 设置任务结果归一化回调。
func WithContextEvolveOutcomeResolver(resolver OutcomeResolver) ContextEvolveRailOption {
	return func(c *contextEvolveRailConfig) { c.outcomeResolver = resolver }
}

// WithContextEvolveInjectContext 设置是否注入检索上下文。
func WithContextEvolveInjectContext(v bool) ContextEvolveRailOption {
	return func(c *contextEvolveRailConfig) { c.injectContext = v }
}

// WithContextEvolveAutoEvolve 设置是否自动演进。
func WithContextEvolveAutoEvolve(v bool) ContextEvolveRailOption {
	return func(c *contextEvolveRailConfig) { c.autoEvolve = v }
}

// WithContextEvolveEvolutionTrigger 设置演化触发时机。
func WithContextEvolveEvolutionTrigger(trigger EvolutionTriggerPoint) ContextEvolveRailOption {
	return func(c *contextEvolveRailConfig) { c.evolutionTrigger = trigger }
}

// WithContextEvolveAsyncEvolution 设置是否后台演化。
func WithContextEvolveAsyncEvolution(async bool) ContextEvolveRailOption {
	return func(c *contextEvolveRailConfig) { c.asyncEvolution = async }
}

// WithContextEvolveMaxConcurrentEvolution 设置并发演化上限。
func WithContextEvolveMaxConcurrentEvolution(n int) ContextEvolveRailOption {
	return func(c *contextEvolveRailConfig) { c.maxConcurrent = n }
}

// WithContextEvolveSignalContextBuilder 设置算法自定义 signal 上下文构建器。
func WithContextEvolveSignalContextBuilder(builder func(*ContextEvolveFacts) map[string]any) ContextEvolveRailOption {
	return func(c *contextEvolveRailConfig) { c.signalContextBuilder = builder }
}

// DefaultOutcomeResolver 将框架结果形状归一化为 Metis 任务结果。
// Python: context_evolve_rail.py:83 default_outcome_resolver
func DefaultOutcomeResolver(_ context.Context, cbc *agentinterfaces.AgentCallbackContext, _ *trajectory.Trajectory) string {
	if cbc == nil {
		return "Unknown"
	}
	var result map[string]any
	switch inputs := cbc.Inputs().(type) {
	case *agentinterfaces.TaskIterationInputs:
		if inputs != nil {
			result = inputs.Result
		}
	case *agentinterfaces.InvokeInputs:
		if inputs != nil {
			result = inputs.Result
		}
	}
	if result == nil {
		return "Unknown"
	}
	status := firstTruthy(result["status"], result["outcome"])
	normalizedStatus := ""
	if status != nil && anyToStr(status) != "" {
		normalizedStatus = strings.ToLower(strings.TrimSpace(anyToStr(status)))
	}
	resultType := ""
	if rt, exists := result["result_type"]; exists && rt != nil {
		resultType = strings.ToLower(strings.TrimSpace(anyToStr(rt)))
	}
	errVal, hasErr := result["error"]
	hasError := hasErr && errVal != nil

	successStatuses := map[string]bool{
		"success": true, "succeeded": true, "completed": true, "ok": true, "resolved": true, "done": true,
	}
	failureStatuses := map[string]bool{
		"failure": true, "failed": true, "error": true, "cancelled": true, "canceled": true,
		"timeout": true, "aborted": true,
	}
	if failureStatuses[normalizedStatus] || resultType == "error" || hasError {
		return "Failure"
	}
	if successStatuses[normalizedStatus] || resultType == "answer" {
		return "Success"
	}
	if success, ok := result["success"].(bool); ok {
		if success {
			return "Success"
		}
		return "Failure"
	}
	if status != nil && anyToStr(status) != "" {
		return anyToStr(status)
	}
	return "Unknown"
}

// NewContextEvolveRail 创建语境演进 rail 并注册单写者槽位。
// Python: ContextEvolveRail.__init__
func NewContextEvolveRail(
	retriever contracts.ContextRetriever,
	store contracts.ContextStore,
	opt optimizer.BaseOptimizer,
	oper operator.Operator,
	scopeID string,
	targets []string,
	sectionName string,
	sectionPriority int,
	opts ...ContextEvolveRailOption,
) (*ContextEvolveRail, error) {
	cfg := &contextEvolveRailConfig{
		signalType:       evoschema.TaskCompletedSignal,
		injectContext:    true,
		autoEvolve:       true,
		evolutionTrigger: TriggerAfterInvoke,
		asyncEvolution:   true,
		maxConcurrent:    defaultContextEvolveMaxConcurrent,
	}
	for _, optFn := range opts {
		if optFn != nil {
			optFn(cfg)
		}
	}
	if cfg.outcomeResolver == nil {
		cfg.outcomeResolver = DefaultOutcomeResolver
	}
	if cfg.maxConcurrent <= 0 {
		cfg.maxConcurrent = defaultContextEvolveMaxConcurrent
	}
	// Python: operator.scope_id != scope_id → 快速失败
	if scoped, ok := oper.(interface{ ScopeID() string }); ok {
		if scoped.ScopeID() != scopeID {
			return nil, exception.NewBaseError(
				exception.StatusToolchainAgentParamError,
				exception.WithMsg(fmt.Sprintf(
					"operator scope_id %q does not match rail scope_id %q", scoped.ScopeID(), scopeID)),
			)
		}
	}
	// Python: signal_type not in optimizer.supported_signal_types → 快速失败
	if supported, ok := opt.(interface{ SupportedSignalTypes() []string }); ok {
		found := false
		for _, typ := range supported.SupportedSignalTypes() {
			if typ == cfg.signalType {
				found = true
				break
			}
		}
		if !found {
			return nil, exception.NewBaseError(
				exception.StatusToolchainAgentParamError,
				exception.WithMsg(fmt.Sprintf(
					"signal_type %q not in optimizer.supported_signal_types %v",
					cfg.signalType, supported.SupportedSignalTypes())),
			)
		}
	}
	algorithmID := ""
	if provider, ok := opt.(interface{ AlgorithmID() string }); ok {
		algorithmID = provider.AlgorithmID()
	}
	if algorithmID == "" {
		return nil, exception.NewBaseError(
			exception.StatusToolchainAgentParamError,
			exception.WithMsg("ContextEvolveRail requires optimizer with non-empty AlgorithmID"),
		)
	}
	tunables := oper.GetTunables()
	resolvedTargets := []string{}
	if targets == nil {
		for target := range tunables {
			resolvedTargets = append(resolvedTargets, target)
		}
		sort.Strings(resolvedTargets)
	} else {
		resolvedTargets = append(resolvedTargets, targets...)
	}
	if len(resolvedTargets) == 0 {
		return nil, exception.NewBaseError(
			exception.StatusToolchainAgentParamError,
			exception.WithMsg("targets must not be empty"),
		)
	}
	for _, target := range resolvedTargets {
		if _, ok := tunables[target]; !ok {
			return nil, exception.NewBaseError(
				exception.StatusToolchainAgentParamError,
				exception.WithMsg(fmt.Sprintf(
					"targets %v not supported by operator tunables %v", resolvedTargets, tunableKeys(tunables))),
			)
		}
	}

	writerKey := [2]string{algorithmID, scopeID}
	r := &ContextEvolveRail{
		retriever:            retriever,
		store:                store,
		optimizer:            opt,
		optimizerAlgorithmID: algorithmID,
		operator:             oper,
		targets:              resolvedTargets,
		scopeID:              scopeID,
		sectionName:          sectionName,
		sectionPriority:      sectionPriority,
		signalType:           cfg.signalType,
		outcomeResolver:      cfg.outcomeResolver,
		injectContext:        cfg.injectContext,
		autoEvolve:           cfg.autoEvolve,
		updater:              single_dim.NewSingleDimUpdater(opt),
		writerKey:            writerKey,
		signalContextBuilder: cfg.signalContextBuilder,
	}
	r.invokeStateKey = fmt.Sprintf("context_evolve_state:%p", r)
	r.EvolutionRail = NewEvolutionRail(
		r,
		WithEvolutionTrigger(cfg.evolutionTrigger),
		WithAsyncEvolution(cfg.asyncEvolution),
		WithMaxConcurrentEvolution(cfg.maxConcurrent),
	)

	contextEvolveWriterRegistryMu.Lock()
	if existing, ok := contextEvolveWriterRegistry[writerKey]; ok && existing != nil {
		contextEvolveWriterRegistryMu.Unlock()
		return nil, exception.NewBaseError(
			exception.StatusToolchainAgentParamError,
			exception.WithMsg(fmt.Sprintf(
				"duplicate context-evolve writer for %v: one rail instance per (algorithm_id, scope_id); close() the previous rail first",
				writerKey)),
		)
	}
	contextEvolveWriterRegistry[writerKey] = r
	contextEvolveWriterRegistryMu.Unlock()
	return r, nil
}

// Init 绑定 agent 的 system prompt builder（对齐 Python init）。
func (r *ContextEvolveRail) Init(_ context.Context, agent agentinterfaces.BaseAgent) error {
	if agent != nil {
		r.systemPromptBuilder = agent.SystemPromptBuilder()
	}
	return nil
}

// Uninit 移除注入 section、清理读侧状态并关闭单写者槽位。
// Python: context_evolve_rail.py:268 uninit
func (r *ContextEvolveRail) Uninit(agent agentinterfaces.BaseAgent) error {
	if r.systemPromptBuilder != nil {
		r.systemPromptBuilder.RemoveSection(r.sectionName)
		r.systemPromptBuilder = nil
	}
	r.Close()
	return nil
}

// Close 释放本 rail 的单写者槽位；存在未完成后台演化时等待其达到终态再释放，
// 不取消任务（对齐 Python close/_drain_then_release）。可重复调用。
func (r *ContextEvolveRail) Close() {
	r.closeMu.Lock()
	if r.closeScheduled {
		r.closeMu.Unlock()
		return
	}
	pending := []*utils.BackgroundTask{}
	if r.EvolutionRail != nil {
		pending = r.pendingBackgroundTasks()
	}
	if len(pending) == 0 {
		r.releaseWriterSlot()
		r.closeMu.Unlock()
		return
	}
	r.closeScheduled = true
	r.closeMu.Unlock()
	go func() {
		for _, task := range pending {
			<-task.Done()
		}
		r.releaseWriterSlot()
	}()
}

// Store 返回 rail 持有的状态边界。
func (r *ContextEvolveRail) Store() contracts.ContextStore { return r.store }

// ScopeID 返回 rail 拥有的状态作用域。
func (r *ContextEvolveRail) ScopeID() string { return r.scopeID }

// LastRetrieval 返回本次 invoke 最近一次检索结果；需传入当次回调上下文（读 cbc.extra）。
// Python: ContextEvolveRail.last_retrieval property
func (r *ContextEvolveRail) LastRetrieval(cbc ...*agentinterfaces.AgentCallbackContext) *contracts.ContextRetrievalResult {
	if len(cbc) > 0 && cbc[0] != nil {
		return r.invokeState(cbc[0]).getRetrieval()
	}
	return nil
}

// GetCallbacks 在基座最终回调表上追加 before_task_iteration / before_model_call。
func (r *ContextEvolveRail) GetCallbacks() map[agentinterfaces.AgentCallbackEvent]cb.PerAgentCallbackFunc {
	callbacks := r.EvolutionRail.GetCallbacks()
	callbacks[agentinterfaces.CallbackBeforeTaskIteration] = func(ctx context.Context, railCtx any) error {
		cbc, _ := railCtx.(*agentinterfaces.AgentCallbackContext)
		return r.BeforeTaskIteration(ctx, cbc)
	}
	callbacks[agentinterfaces.CallbackBeforeModelCall] = func(ctx context.Context, railCtx any) error {
		cbc, _ := railCtx.(*agentinterfaces.AgentCallbackContext)
		return r.BeforeModelCall(ctx, cbc)
	}
	return callbacks
}

// BeforeTaskIteration 捕获任务 query 并检索上下文（按 scope+query 缓存）。
// Python: context_evolve_rail.py:319 before_task_iteration
func (r *ContextEvolveRail) BeforeTaskIteration(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	if cbc == nil {
		return nil
	}
	state := r.invokeState(cbc)
	inputs, ok := cbc.Inputs().(*agentinterfaces.TaskIterationInputs)
	if !ok || inputs == nil {
		return nil
	}
	query := inputs.Query
	if query == "" {
		// 空 query 轮不得注入/演化上一任务
		state.setQuery("")
		state.invalidate()
		return nil
	}
	state.setQuery(query)
	if !r.injectContext {
		return nil
	}
	key := r.scopeID + "\x00" + query
	if state.getRetrievalKey() == key && state.getRetrieval() != nil {
		return nil
	}
	result, err := r.retriever.Retrieve(ctx, r.scopeID, query)
	if err != nil {
		logger.Warn(logComponent).
			Err(err).
			Str("scope_id", r.scopeID).
			Msg("context evolve retrieval failed")
		state.setRetrieval("", nil)
		return nil
	}
	state.setRetrieval(key, result)
	return nil
}

// BeforeModelCall 将检索内容作为 prompt section 注入系统提示词。
// Python: context_evolve_rail.py:356 before_model_call
func (r *ContextEvolveRail) BeforeModelCall(_ context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	if cbc == nil {
		return nil
	}
	builder := r.builderFromContext(cbc)
	if builder == nil {
		return nil
	}
	builder.RemoveSection(r.sectionName)
	retrieval := r.invokeState(cbc).getRetrieval()
	if !r.injectContext || retrieval == nil {
		return nil
	}
	content := retrieval.Content
	if content == "" {
		return nil
	}
	builder.AddSection(saprompts.NewPromptSection(
		r.sectionName,
		map[string]string{"cn": content, "en": content},
		r.sectionPriority,
	))
	return nil
}

// OnBeforeInvoke EvolutionExtension：开始一次新的 invoke 读侧状态。
// Python: ContextEvolveRail._on_before_invoke
func (r *ContextEvolveRail) OnBeforeInvoke(_ context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	if cbc == nil {
		return nil
	}
	if sid := sessionIDOf(cbc); sid != "" {
		r.stateMu.Lock()
		if r.invokeStates == nil {
			r.invokeStates = map[string]*contextEvolveInvokeState{}
		}
		r.invokeStates[sid] = &contextEvolveInvokeState{}
		r.stateMu.Unlock()
		return nil
	}
	cbc.SetExtra(r.invokeStateKey, &contextEvolveInvokeState{})
	return nil
}

// OnAfterModelCall EvolutionExtension 空实现。
func (r *ContextEvolveRail) OnAfterModelCall(_ context.Context, _ *agentinterfaces.AgentCallbackContext) error {
	return nil
}

// OnAfterToolCall EvolutionExtension 空实现。
func (r *ContextEvolveRail) OnAfterToolCall(_ context.Context, _ *agentinterfaces.AgentCallbackContext) error {
	return nil
}

// OnAfterInvoke EvolutionExtension 空实现。
func (r *ContextEvolveRail) OnAfterInvoke(_ context.Context, _ *agentinterfaces.AgentCallbackContext) error {
	return nil
}

// OnAfterTaskIteration EvolutionExtension 空实现。
func (r *ContextEvolveRail) OnAfterTaskIteration(_ context.Context, _ *agentinterfaces.AgentCallbackContext) error {
	return nil
}

// OnAfterEvolutionTriggered EvolutionExtension 空实现。
func (r *ContextEvolveRail) OnAfterEvolutionTriggered(_ context.Context, _ *trajectory.Trajectory, _ *agentinterfaces.AgentCallbackContext) error {
	return nil
}

// AllowEvolutionTrigger 始终允许当前触发点启动演化。
func (r *ContextEvolveRail) AllowEvolutionTrigger(_ EvolutionTriggerPoint, _ *agentinterfaces.AgentCallbackContext) bool {
	return true
}

// GetEvolutionTotalTimeoutSecs 未设置总超时（返回 0 表示不设限）。
func (r *ContextEvolveRail) GetEvolutionTotalTimeoutSecs() float64 { return 0 }

// SnapshotForEvolution 在 ctx 仍存活时同步抓取脱离任务事实。
// Python: context_evolve_rail.py:432 _prepare_evolution_input / _build_facts
func (r *ContextEvolveRail) SnapshotForEvolution(
	ctx context.Context,
	traj *trajectory.Trajectory,
	cbc *agentinterfaces.AgentCallbackContext,
) *EvolutionSnapshot {
	if !r.autoEvolve {
		return nil
	}
	state := r.invokeState(cbc)
	retrieval := state.getRetrieval()
	evoCtx := map[string]any{}
	if retrieval != nil && retrieval.EvolutionContext != nil {
		evoCtx = deepCopyAnyMap(retrieval.EvolutionContext)
	}
	facts := &ContextEvolveFacts{
		TaskID:           r.nextTaskID(traj),
		Query:            state.getQuery(),
		Outcome:          r.outcomeResolver(ctx, cbc, traj),
		EvolutionContext: evoCtx,
		invokeState:      state,
	}
	return &EvolutionSnapshot{
		Trajectory:    traj,
		ContextEvolve: facts,
	}
}

// RunEvolution 对已完成任务执行一次演进 pass（只读快照事实）。
// Python: context_evolve_rail.py:432 run_evolution
func (r *ContextEvolveRail) RunEvolution(ctx context.Context, traj *trajectory.Trajectory, snapshot *EvolutionSnapshot) error {
	if snapshot == nil || snapshot.ContextEvolve == nil {
		return nil
	}
	facts := snapshot.ContextEvolve
	query := facts.Query
	if query == "" {
		logger.Info(logComponent).Msg("no task query captured; skipping evolution")
		return nil
	}
	taskID := facts.TaskID
	if taskID == "" {
		taskID = r.nextTaskID(traj)
	}
	signalContext := map[string]any{
		"task_id":  taskID,
		"scope_id": r.scopeID,
	}
	if r.signalContextBuilder != nil {
		for k, v := range r.signalContextBuilder(facts) {
			signalContext[k] = v
		}
	}
	sig := signal.MakeEvolutionSignal(r.signalType, "", query, signal.WithContext(signalContext))

	state, err := r.store.LoadState(ctx, r.scopeID)
	if err != nil {
		return err
	}
	operators := map[string]operator.Operator{}
	if r.operator != nil {
		operators[r.operator.OperatorID()] = r.operator
	}
	bound := r.updater.Bind(operators, r.targets, r.bindConfig(state))
	if bound == 0 {
		logger.Warn(logComponent).Msg("no operator bound; skipping evolution")
		return nil
	}
	trajectories := []*trajectory.Trajectory{}
	if traj != nil {
		trajectories = append(trajectories, traj)
	}
	updateMaps, err := r.updater.Process(ctx, trajectories, []*signal.EvolutionSignal{sig}, map[string]any{})
	if err != nil {
		return err
	}
	committed := 0
	for _, updates := range updateMaps {
		results := evolving.ExecuteUpdates(operators, updates)
		for _, result := range results {
			if !result.Applied || len(result.Records) == 0 {
				continue
			}
			metadata := evoschema.MetadataClone(result.Metadata)
			if metadata == nil {
				metadata = map[string]any{}
			}
			metadata["task_id"] = taskID
			record := contracts.ContextEvolveRecord{
				ScopeID:   r.scopeID,
				Algorithm: r.optimizerAlgorithmID,
				Payload:   result.Records[0],
				Metadata:  metadata,
				EntryType: result.ChangeType,
			}
			if err := r.store.Commit(ctx, record); err != nil {
				return err
			}
			committed++
			// 每条成功提交后立即失效读侧缓存：若后续 commit 失败，Store 已变
			if facts.invokeState != nil {
				facts.invokeState.invalidate()
			}
		}
	}
	logger.Info(logComponent).
		Str("scope_id", r.scopeID).
		Int("records_committed", committed).
		Msg("context evolve evolution done")
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// invokeState 读取/创建当前 invoke 对应的读侧状态。
// Python: context_evolve_rail.py _invoke_state（ContextVar -> Go 以 SessionID 跨
// DeepAgent外包cbc/task loop cbCtx/ReAct cbc 三层共享；无 session 时回落 cbc.extra）
func (r *ContextEvolveRail) invokeState(cbc *agentinterfaces.AgentCallbackContext) *contextEvolveInvokeState {
	if cbc == nil {
		return &contextEvolveInvokeState{}
	}
	if sid := sessionIDOf(cbc); sid != "" {
		r.stateMu.Lock()
		defer r.stateMu.Unlock()
		if r.invokeStates == nil {
			r.invokeStates = map[string]*contextEvolveInvokeState{}
		}
		state := r.invokeStates[sid]
		if state == nil {
			state = &contextEvolveInvokeState{}
			r.invokeStates[sid] = state
		}
		return state
	}
	if raw, ok := cbc.GetExtra(r.invokeStateKey); ok {
		if state, ok := raw.(*contextEvolveInvokeState); ok && state != nil {
			return state
		}
	}
	state := &contextEvolveInvokeState{}
	cbc.SetExtra(r.invokeStateKey, state)
	return state
}

// sessionIDOf 取回调上下文绑定的会话标识（无 session 返回空串）。
func sessionIDOf(cbc *agentinterfaces.AgentCallbackContext) string {
	if cbc == nil || cbc.Session() == nil {
		return ""
	}
	return cbc.Session().GetSessionID()
}

// builderFromContext 取系统提示词构建器：agent.SystemPromptBuilder() → init 保存引用。
func (r *ContextEvolveRail) builderFromContext(cbc *agentinterfaces.AgentCallbackContext) saprompts.SystemPromptBuilderInterface {
	if cbc != nil && cbc.Agent() != nil {
		if builder := cbc.Agent().SystemPromptBuilder(); builder != nil {
			return builder
		}
	}
	return r.systemPromptBuilder
}

// bindConfig 构造 scope_states bind 配置。
// Python: ContextEvolveRail.bind_config
func (r *ContextEvolveRail) bindConfig(state any) map[string]any {
	return map[string]any{
		contracts.ScopeStatesConfigKey: map[string]any{r.scopeID: state},
	}
}

// nextTaskID 由规范轨迹身份生成执行唯一任务标识。
// Python: context_evolve_rail.py:408 _next_task_id
func (r *ContextEvolveRail) nextTaskID(traj *trajectory.Trajectory) string {
	base := "task"
	if traj != nil {
		if sessionID := traj.SessionID(); sessionID != nil && *sessionID != "" {
			base = *sessionID
		} else if trajectoryID := traj.TrajectoryID(); trajectoryID != "" {
			base = trajectoryID
		}
	}
	return base + "-" + strings.ReplaceAll(uuid.NewString(), "-", "")
}

// releaseWriterSlot 释放单写者槽位（仅当注册表仍指向自身时删除）。
func (r *ContextEvolveRail) releaseWriterSlot() {
	contextEvolveWriterRegistryMu.Lock()
	defer contextEvolveWriterRegistryMu.Unlock()
	if contextEvolveWriterRegistry[r.writerKey] == r {
		delete(contextEvolveWriterRegistry, r.writerKey)
	}
}

// tunableKeys 返回 tunables 键列表（错误信息展示用）。
func tunableKeys(tunables map[string]operator.TunableSpec) []string {
	keys := make([]string, 0, len(tunables))
	for key := range tunables {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// firstTruthy 返回首个非空/非零值。
func firstTruthy(values ...any) any {
	for _, v := range values {
		if v == nil {
			continue
		}
		if s, ok := v.(string); ok {
			if strings.TrimSpace(s) != "" {
				return v
			}
			continue
		}
		return v
	}
	return nil
}

// anyToStr 将结果字段转为字符串。
func anyToStr(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

// deepCopyAnyMap 递归复制 JSON-like map。
func deepCopyAnyMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = deepCopyAnyValue(v)
	}
	return out
}

// deepCopyAnyValue 递归复制 JSON-like 值。
func deepCopyAnyValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		return deepCopyAnyMap(val)
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = deepCopyAnyValue(item)
		}
		return out
	case []string:
		return append([]string(nil), val...)
	default:
		return v
	}
}

// contextEvolveInvokeState 方法集合

// setQuery 设置本轮查询文本（加锁保护）。
func (s *contextEvolveInvokeState) setQuery(query string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.query = query
}

// getQuery 读取本轮查询文本（s.mu 保护）。
func (s *contextEvolveInvokeState) getQuery() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.query
}

// getRetrievalKey 读取当前缓存检索结果的键。
func (s *contextEvolveInvokeState) getRetrievalKey() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.retrievalKey
}

// setRetrieval 记录本轮检索结果的键与结果。
func (s *contextEvolveInvokeState) setRetrieval(key string, result *contracts.ContextRetrievalResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.retrievalKey = key
	s.retrieval = result
}

// getRetrieval 读取缓存的检索结果（可能为 nil）。
func (s *contextEvolveInvokeState) getRetrieval() *contracts.ContextRetrievalResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.retrieval
}

// invalidate 清空缓存的检索键与结果。
func (s *contextEvolveInvokeState) invalidate() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.retrievalKey = ""
	s.retrieval = nil
}

// 编译期校验 ContextEvolveRail 满足 EvolutionExtension 与 AgentRail 接口。
var (
	_ EvolutionExtension        = (*ContextEvolveRail)(nil)
	_ agentinterfaces.AgentRail = (*ContextEvolveRail)(nil)
)
