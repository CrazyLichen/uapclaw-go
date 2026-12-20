// Package symphony —— Symphony 编排会话外壳 rail 三件（16.6b）。
// 一比一对齐 jiuwenswarm/agents/harness/common/rails/symphony/ 包：
// orchestration_rail.py（1149 行）/ tool_stream_events.py（124 行）/
// retrieval_context_processor.py（240 行）。
// 对应 Python 代码：jiuwenswarm/agents/harness/common/rails/symphony/
package symphony

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	cschema "github.com/uapclaw/uapclaw-go/internal/common/schema"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	cb "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interaction"
	sessionstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interrupt"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/prompts"
	saschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	harnessrails "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails"
	teamtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
	swarmsymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
)

// ──────────────────────────── 结构体 ────────────────────────────

// invokeScope 外层 DeepAgent 与内层 ReActAgent 共享的路由。
// Python: _InvokeScope (orchestration_rail.py:77)
type invokeScope struct {
	sessionID   string
	captureMode string
	ownerID     string
}

// pausedInvokeKey 一次挂起 compose 的精确身份，无 query/时钟兜底。
// Python: _PausedInvokeKey (:86)
type pausedInvokeKey struct {
	scope       invokeScope
	componentID string
}

// symphonyInvokeState 带用户应答重排原任务所需的状态。
// Python: _SymphonyInvokeState (:94)
type symphonyInvokeState struct {
	scope             invokeScope
	originalQuery     string
	candidateSkillIDs []string
	answers           []string
	awaitingInput     bool
	pendingRecompose  bool
	generation        int
	valid             bool
	routeToken        string
}

// SymphonyOrchestrationRail 管理 Symphony 指引、候选注入与已查看技能。
// Python: SymphonyOrchestrationRail(DeepAgentRail) (:108)
type SymphonyOrchestrationRail struct {
	harnessrails.DeepAgentRail
	// sectionName 提示词节名（:112）
	sectionName string
	// sectionPriority 节优先级（SystemPromptPriority.SYMPHONY = 42，priority_registry.py:30）
	sectionPriority int
	// configBase 配置基座（dict 或回调，Python _ConfigBaseProvider :37）
	configBase any
	// configBaseFn 回调形态配置基座
	configBaseFn func() map[string]any
	// systemPromptBuilder 系统提示词构建器（init 缓存）
	systemPromptBuilder prompts.SystemPromptBuilderInterface
	// pausedStates 挂起状态表（:120）
	pausedStates map[pausedInvokeKey]*symphonyInvokeState
	// activeStates 活跃状态表（:121）
	activeStates map[invokeScope]*symphonyInvokeState
	// activeRouteStates 路由 token → 活跃状态（:122）
	activeRouteStates map[string]*symphonyInvokeState
	// outerStates 外层调用上下文 → 状态（:123；Python id(ctx) → Go cbc 指针）
	outerStates map[*agentinterfaces.AgentCallbackContext]*symphonyInvokeState
	// scopeGenerations scope 世代（:124）
	scopeGenerations map[invokeScope]int
	// quarantinedScopes 冲突隔离区（:125）
	quarantinedScopes map[invokeScope]map[*agentinterfaces.AgentCallbackContext]struct{}
	// pausedStatesLock 状态表锁（Python threading.RLock :126；Go sync.Mutex，D-16.6b-3）
	pausedStatesLock sync.Mutex
	// shortlists 路由 token → 候选短名单（Python ctx.extra 共享 dict 承载；
	// Go ForkForToolCall extra 快照隔离，改 rail 内部承载，D-16.6b-5b）
	shortlists map[string][]string
	// graphTimeoutFlags 路由 token → 图谱构建超时标记（同上承载，D-16.6b-5b）
	graphTimeoutFlags map[string]bool
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// shortlistExtraKey 候选短名单 extra 键（:38）
	shortlistExtraKey = "symphony_candidate_skill_ids"
	// graphBuildTimeoutExtraKey 图谱构建超时标记 extra 键（:39）
	graphBuildTimeoutExtraKey = "symphony_graph_build_timeout"
	// invokeRouteKey 路由 token 键（:73）
	invokeRouteKey = "_symphony_orchestration_route"
)

// graphToolNames 图谱工具名集合（:41-46）。
var graphToolNames = map[string]struct{}{
	"symphony_compose_graph": {},
	"symphony_refresh_graph": {},
}

// abilityManagerTimeoutPattern 外层超时消息（:47-49）。
var abilityManagerTimeoutPattern = regexp.MustCompile(
	`Tool '([^']+)' timed out after ([0-9]+(?:\.[0-9]+)?)s`)

// manualGraphBuildContent 双语手动构建文案（:51-61）。
var manualGraphBuildContent = map[string]string{
	"cn": ("技能较多时，技能图谱构建时间可能较长，本次会话内构建已超时。请前往「我的技能」>「技能图谱」，" +
		"点击「增量构建」并等待构建完成；完成后请重新发送任务。为避免再次超时，本轮不会重复调用图谱构建。"),
	"en": ("With many skills, building the Skill Graph can take a while and timed out in this session. " +
		"Go to My Skills > Skill Graph, click Incremental Build, and wait for it to finish; then resend your task. " +
		"To avoid another timeout, this round will not call the graph-building tools again."),
}

// graphPreparingContent 双语构建中文案（:63-71）。
var graphPreparingContent = map[string]string{
	"cn": "技能图谱正在构建，请等待页面构建完成后重新发送任务。本轮不会重复调用图谱工具。",
	"en": ("The Skill Graph is currently being built. Wait for the build to finish, " +
		"then resend your task. This round will not call the graph tools again."),
}

// ──────────────────────────── 全局变量 ────────────────────────────

// logComponent 日志组件
const logComponent = logger.ComponentAgentServer

// 编译期验证满足 AgentRail 接口。
var _ agentinterfaces.AgentRail = (*SymphonyOrchestrationRail)(nil)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSymphonyOrchestrationRail 构造 rail（Python __init__ :116-126）。
func NewSymphonyOrchestrationRail(configBase any, configBaseFn func() map[string]any) *SymphonyOrchestrationRail {
	r := &SymphonyOrchestrationRail{
		sectionName:       "symphony_orchestration",
		sectionPriority:   42,
		configBase:        configBase,
		configBaseFn:      configBaseFn,
		pausedStates:      map[pausedInvokeKey]*symphonyInvokeState{},
		activeStates:      map[invokeScope]*symphonyInvokeState{},
		activeRouteStates: map[string]*symphonyInvokeState{},
		outerStates:       map[*agentinterfaces.AgentCallbackContext]*symphonyInvokeState{},
		scopeGenerations:  map[invokeScope]int{},
		quarantinedScopes: map[invokeScope]map[*agentinterfaces.AgentCallbackContext]struct{}{},
		shortlists:        map[string][]string{},
		graphTimeoutFlags: map[string]bool{},
	}
	// Python priority = 98（:111）
	r.WithPriority(98)
	return r
}

// Init 缓存系统提示词构建器（Python init :128-129）。
func (r *SymphonyOrchestrationRail) Init(_ context.Context, agent agentinterfaces.BaseAgent) error {
	if agent == nil {
		r.systemPromptBuilder = nil
		return nil
	}
	r.systemPromptBuilder = agent.SystemPromptBuilder()
	return nil
}

// Uninit 移除提示词节并失效全部状态（Python uninit :131-152）。
// rail 可能活得比适配器重配置更久——绝不让后续适配器的应答
// 挂到旧的挂起调用上。
func (r *SymphonyOrchestrationRail) Uninit(_ agentinterfaces.BaseAgent) error {
	if r.systemPromptBuilder != nil {
		r.systemPromptBuilder.RemoveSection(r.sectionName)
	}
	r.pausedStatesLock.Lock()
	defer r.pausedStatesLock.Unlock()
	for _, state := range r.activeStates {
		state.valid = false
	}
	for _, state := range r.pausedStates {
		state.valid = false
	}
	for _, state := range r.outerStates {
		state.valid = false
	}
	r.pausedStates = map[pausedInvokeKey]*symphonyInvokeState{}
	r.activeStates = map[invokeScope]*symphonyInvokeState{}
	r.activeRouteStates = map[string]*symphonyInvokeState{}
	r.outerStates = map[*agentinterfaces.AgentCallbackContext]*symphonyInvokeState{}
	r.quarantinedScopes = map[invokeScope]map[*agentinterfaces.AgentCallbackContext]struct{}{}
	r.scopeGenerations = map[invokeScope]int{}
	r.shortlists = map[string][]string{}
	r.graphTimeoutFlags = map[string]bool{}
	r.systemPromptBuilder = nil
	return nil
}

// BeforeInvoke 认领一条显式 InteractiveInput 应答，或开新轮
// （Python before_invoke :154-194）。
func (r *SymphonyOrchestrationRail) BeforeInvoke(_ context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	scope := r.scopeForCBC(cbc)
	if scope == nil {
		return nil
	}
	inputs, _ := cbc.Inputs().(*agentinterfaces.InvokeInputs)
	var query any
	if inputs != nil {
		query = inputs.Query
	}
	routeToken := r.bindOuterRoute(cbc)
	if routeToken == "" {
		return nil
	}
	answersByCall := r.resumeAnswers(cbc, query)
	resumed := r.claimPausedState(*scope, answersByCall, cbc, routeToken)
	if resumed != nil {
		resumed.awaitingInput = false
		resumed.pendingRecompose = true
		r.rememberResumeAnswers(resumed, answersByCall)
		return nil
	}

	// 普通新轮、无效应答或歧义应答，都绝不继承本 scope 的旧 compose 计划。
	r.pausedStatesLock.Lock()
	defer r.pausedStatesLock.Unlock()
	if r.beginConflictQuarantineLocked(*scope, cbc) {
		originalQuery := ""
		if qs, ok := query.(agentinterfaces.InvokeQuery); ok {
			originalQuery = qs.PlainText()
		}
		state := &symphonyInvokeState{
			scope:         *scope,
			originalQuery: originalQuery,
			valid:         false,
			routeToken:    routeToken,
		}
		r.outerStates[cbc] = state
		return nil
	}
	generation := r.invalidateScopeLocked(*scope)
	originalQuery := ""
	if qs, ok := query.(agentinterfaces.InvokeQuery); ok {
		originalQuery = qs.PlainText()
	}
	state := &symphonyInvokeState{
		scope:            *scope,
		originalQuery:    originalQuery,
		awaitingInput:    false,
		pendingRecompose: false,
		generation:       generation,
		valid:            true,
		routeToken:       routeToken,
	}
	r.activeStates[*scope] = state
	r.activeRouteStates[routeToken] = state
	r.outerStates[cbc] = state
	return nil
}

// AfterInvoke 仅对有效的精确定向中断保留 needs_input 状态
// （Python after_invoke :196-221）。
func (r *SymphonyOrchestrationRail) AfterInvoke(_ context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	state := r.popOuterState(cbc)
	if state == nil {
		return nil
	}
	scope := state.scope
	// Python try/finally：无论提前返回路径如何，收尾段必执行。
	defer func() {
		r.pausedStatesLock.Lock()
		defer r.pausedStatesLock.Unlock()
		r.finishQuarantineLocked(scope, cbc)
		r.cleanupScopeGenerationLocked(scope)
	}()
	var result any
	if inputs, ok := cbc.Inputs().(*agentinterfaces.InvokeInputs); ok {
		result = any(inputs.Result)
	}
	if isCancelledOrErrorResult(result) {
		r.invalidateStateScope(state)
		return nil
	}
	if !state.awaitingInput {
		r.removeActiveState(state)
		return nil
	}
	componentIDs := interruptComponentIDs(result)
	if len(componentIDs) == 0 {
		r.invalidateStateScope(state)
		return nil
	}
	r.pauseState(state, componentIDs)
	return nil
}

// BeforeModelCall 摘除超时图谱工具 + 同步编排指引
// （Python before_model_call :223-225）。
func (r *SymphonyOrchestrationRail) BeforeModelCall(_ context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	r.removeGraphToolsAfterTimeout(cbc)
	r.syncOrchestrationGuidance(cbc)
	return nil
}

// BeforeToolCall 门控/重写续跑调用 + 绑定请求级模型 + 注入候选
// （Python before_tool_call :227-230）。
func (r *SymphonyOrchestrationRail) BeforeToolCall(_ context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	r.gateOrRewriteResumedToolCall(cbc)
	r.bindRequestModel(cbc)
	r.injectShortlistedCandidates(cbc)
	return nil
}

// AfterToolCall 记忆 needs_input/ready、终态收束、记 shortlist
// （Python after_tool_call :232-240）。
func (r *SymphonyOrchestrationRail) AfterToolCall(_ context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	r.rememberNeedsInputOrReadyPlan(cbc)
	r.terminateStructuredGraphPreparing(cbc)
	r.terminateStructuredGraphBuildTimeout(cbc)
	r.rememberSuccessfulSkillView(cbc)
	r.serializeToolCallArguments(cbc)
	r.resetRequestModel(cbc)
	return nil
}

// OnToolException 把外层 AbilityManager 超时归一为同一终态结果
// （Python on_tool_exception :242-250）。
func (r *SymphonyOrchestrationRail) OnToolException(_ context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	if !isGraphToolCall(cbc) || !isOuterGraphTimeout(cbc) {
		return nil
	}
	r.terminateGraphBuildTimeout(cbc, outerTimeoutPayload(cbc))
	r.serializeToolCallArguments(cbc)
	r.resetRequestModel(cbc)
	return nil
}

// GetCallbacks 注册六个生命周期钩子。
func (r *SymphonyOrchestrationRail) GetCallbacks() map[agentinterfaces.AgentCallbackEvent]cb.PerAgentCallbackFunc {
	callbacks := r.DeepAgentRail.GetCallbacks()
	callbacks[agentinterfaces.CallbackBeforeInvoke] = func(ctx context.Context, railCtx any) error {
		return r.BeforeInvoke(ctx, railCtx.(*agentinterfaces.AgentCallbackContext))
	}
	callbacks[agentinterfaces.CallbackAfterInvoke] = func(ctx context.Context, railCtx any) error {
		return r.AfterInvoke(ctx, railCtx.(*agentinterfaces.AgentCallbackContext))
	}
	callbacks[agentinterfaces.CallbackBeforeModelCall] = func(ctx context.Context, railCtx any) error {
		return r.BeforeModelCall(ctx, railCtx.(*agentinterfaces.AgentCallbackContext))
	}
	callbacks[agentinterfaces.CallbackBeforeToolCall] = func(ctx context.Context, railCtx any) error {
		return r.BeforeToolCall(ctx, railCtx.(*agentinterfaces.AgentCallbackContext))
	}
	callbacks[agentinterfaces.CallbackAfterToolCall] = func(ctx context.Context, railCtx any) error {
		return r.AfterToolCall(ctx, railCtx.(*agentinterfaces.AgentCallbackContext))
	}
	callbacks[agentinterfaces.CallbackOnToolException] = func(ctx context.Context, railCtx any) error {
		return r.OnToolException(ctx, railCtx.(*agentinterfaces.AgentCallbackContext))
	}
	return callbacks
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// popOuterState 弹出外层上下文状态（:201）
func (r *SymphonyOrchestrationRail) popOuterState(cbc *agentinterfaces.AgentCallbackContext) *symphonyInvokeState {
	r.pausedStatesLock.Lock()
	defer r.pausedStatesLock.Unlock()
	state, ok := r.outerStates[cbc]
	if ok {
		delete(r.outerStates, cbc)
	}
	return state
}

// gateOrRewriteResumedToolCall 不让续跑循环在过期组合上跑技能
// （Python :252-278）。
func (r *SymphonyOrchestrationRail) gateOrRewriteResumedToolCall(cbc *agentinterfaces.AgentCallbackContext) {
	inputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs)
	if !ok {
		return
	}
	state := r.activeStateForCBC(cbc)
	if state == nil {
		return
	}
	toolName := railToolName(inputs)
	if toolName != composeToolName {
		return
	}
	if state.awaitingInput {
		// 仍是原始循环：没有用户应答，不得在 needs_input 上空转。
		r.rejectComposeUntilInput(cbc)
		return
	}
	if !state.pendingRecompose {
		return
	}

	args := railToolArgs(inputs)
	// 计划刻意绑定提问前选定的精确候选——绝不让模型扩大或漂移短名单。
	args["query"] = resumeQuery(state)
	args["candidate_skill_ids"] = append([]string(nil), state.candidateSkillIDs...)
	inputs.ToolArgs = args
	if inputs.ToolCall != nil {
		inputs.ToolCall.Arguments = marshalNoEscapeJSON(args)
	}
}

// rememberNeedsInputOrReadyPlan 记忆 needs_input 或清 pending_recompose
// （Python :280-297）。
func (r *SymphonyOrchestrationRail) rememberNeedsInputOrReadyPlan(cbc *agentinterfaces.AgentCallbackContext) {
	if !isComposeToolCall(cbc) {
		return
	}
	inputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs)
	if !ok {
		return
	}
	state := r.activeStateForCBC(cbc)
	if state == nil {
		return
	}
	status, _ := plannedGraphStatus(inputs.ToolResult)
	if status == "needs_input" {
		state.candidateSkillIDs = candidateSkillIDsOf(inputs)
		state.awaitingInput = true
		state.pendingRecompose = false
		return
	}
	if state.pendingRecompose && status == "ready" {
		// 仅在显式 ready 计划后清 recompose；其余结果保留候选/查询约束。
		state.pendingRecompose = false
		state.awaitingInput = false
	}
}

// rejectComposeUntilInput 等用户应答前拒绝 compose（Python :299-306）。
func (r *SymphonyOrchestrationRail) rejectComposeUntilInput(cbc *agentinterfaces.AgentCallbackContext) {
	payload := map[string]any{
		"success":   false,
		"reason":    "symphony_input_required",
		"retryable": false,
		"detail":    "Wait for the user's response before composing again.",
	}
	skipTool(cbc, payload)
}

// skipTool 预设结果跳过工具执行（Python :308-327）。
func skipTool(cbc *agentinterfaces.AgentCallbackContext, payload map[string]any) {
	inputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs)
	if !ok {
		return
	}
	inputs.ToolResult = payload
	toolCall := inputs.ToolCall
	toolCallID := ""
	if toolCall != nil {
		toolCallID = toolCall.ID
	}
	if toolCallID == "" && toolCall != nil {
		// AbilityManager 按 ID 消费标记。provider 可能缺省，但留空会让
		// 这次安全拒绝变成空操作——绑定一次性 ID 而非并行共享的旧标记。
		toolCallID = fmt.Sprintf("symphony-skip-%s", uuidHex())
		toolCall.ID = toolCallID
	}
	inputs.ToolMsg = llmschema.NewToolMessage(toolCallID, marshalNoEscapeJSON(payload))
	if toolCallID != "" {
		extra, _ := cbc.GetExtra("_skip_tool_calls")
		extraMap, ok := extra.(map[string]bool)
		if !ok {
			extraMap = map[string]bool{}
		}
		extraMap[toolCallID] = true
		cbc.SetExtra("_skip_tool_calls", extraMap)
	}
}

// serializeToolCallArguments Core 执行 dict 参数后恢复模型消息契约
// （Python :329-337）。
func (r *SymphonyOrchestrationRail) serializeToolCallArguments(cbc *agentinterfaces.AgentCallbackContext) {
	inputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs)
	if !ok || inputs.ToolCall == nil {
		return
	}
	// Go 侧 arguments 恒为 JSON 字符串（ToolCall.Arguments string），
	// dict → 字符串的序列化已由改写点直接落字符串；此步保持步骤对齐空操作。
	_ = inputs
}

// scopeForCBC 取显式 session/owner scope，不做 query 猜测（Python :339-377）。
func (r *SymphonyOrchestrationRail) scopeForCBC(cbc *agentinterfaces.AgentCallbackContext) *invokeScope {
	var inputs *agentinterfaces.InvokeInputs
	if in, ok := cbc.Inputs().(*agentinterfaces.InvokeInputs); ok {
		inputs = in
	}
	sessionID := ""
	if sess := cbc.Session(); sess != nil {
		sessionID = strings.TrimSpace(sess.GetSessionID())
	}
	if sessionID == "" && inputs != nil {
		sessionID = strings.TrimSpace(inputs.ConversationID)
	}
	if sessionID == "" {
		return nil
	}

	runtimeExtra := runtimeExtra(cbc)
	agent := cbc.Agent()
	teamID := scopeValue(runtimeExtra, "team_id")
	memberID := scopeValue(runtimeExtra, "member_id")
	captureMode := strings.ToLower(scopeValue(runtimeExtra, "capture_mode"))
	if captureMode != "agent" && captureMode != "team" {
		// Python: capture_mode 或 agent.capture_mode/role 兜底；Go BaseAgent
		// 无 team_id/capture_mode 属性面——以 team_id 判定，偏差 D-16.6b-6。
		if teamID != "" {
			captureMode = "team"
		} else {
			captureMode = "agent"
		}
	}
	ownerID := teamID
	if captureMode != "team" {
		ownerID = memberID
	}
	if ownerID == "" {
		if agent != nil && agent.Card() != nil {
			ownerID = strings.TrimSpace(firstNonEmpty(
				agent.Card().ID, agent.Card().Name))
		}
		if ownerID == "" {
			ownerID = "default"
		}
	}
	return &invokeScope{sessionID: sessionID, captureMode: captureMode, ownerID: ownerID}
}

// runtimeExtra 运行时 extra（Python :379-390）。
func runtimeExtra(cbc *agentinterfaces.AgentCallbackContext) map[string]any {
	if inputs, ok := cbc.Inputs().(*agentinterfaces.InvokeInputs); ok && inputs.RunContext != nil {
		if inputs.RunContext.Extra != nil {
			return inputs.RunContext.Extra
		}
	}
	if raw, ok := cbc.GetExtra("run_context"); ok {
		if rc, isRC := raw.(*agentinterfaces.RunContext); isRC && rc.Extra != nil {
			return rc.Extra
		}
		// wire 形态（routeFromCBC 同款容错）
		if runMap, isMap := raw.(map[string]any); isMap {
			contextMap, _ := runMap["context"].(map[string]any)
			if extra, isExtra := contextMap["extra"].(map[string]any); isExtra {
				return extra
			}
			if extra, isExtra := runMap["extra"].(map[string]any); isExtra {
				return extra
			}
		}
	}
	return map[string]any{}
}

// scopeValue extra/直读键安全取字符串（Python :392-398）。
func scopeValue(runtimeExtra map[string]any, name string) string {
	value := runtimeExtra[name]
	return strings.TrimSpace(pythonStrOrEmpty(value))
}

// bindOuterRoute 拷贝调用上下文并绑定一次仅属于本次 invoke 的 token
// （Python :400-435）。
func (r *SymphonyOrchestrationRail) bindOuterRoute(cbc *agentinterfaces.AgentCallbackContext) string {
	inputs, ok := cbc.Inputs().(*agentinterfaces.InvokeInputs)
	if !ok || inputs.RunContext == nil {
		return ""
	}
	copied := *inputs.RunContext
	copiedExtra := map[string]any{}
	for key, value := range inputs.RunContext.Extra {
		copiedExtra[key] = value
	}
	token := uuidHex()
	copiedExtra[invokeRouteKey] = token
	copied.Extra = copiedExtra
	inputs.RunContext = &copied
	// Python react_agent.py:2970 在 ReAct 循环内二次镜像 run_context 进
	// ctx.extra（工具钩子经 ToolCallInputs 无 run_context 字段，仅能从
	// extra 读）；Go 无该二次镜像，由 rail 绑定点代为镜像（D-16.6b-5）。
	cbc.SetExtra("run_context", &copied)
	return token
}

// routeTokenForCBC 从运行时 extra 取路由 token（Python :437-440）。
func (r *SymphonyOrchestrationRail) routeTokenForCBC(cbc *agentinterfaces.AgentCallbackContext) string {
	token := runtimeExtra(cbc)[invokeRouteKey]
	return strings.TrimSpace(pythonStrOrEmpty(token))
}

// claimPausedState 认领挂起状态（Python :442-478）。
func (r *SymphonyOrchestrationRail) claimPausedState(
	scope invokeScope,
	answersByCall map[string]any,
	outerCBC *agentinterfaces.AgentCallbackContext,
	routeToken string,
) *symphonyInvokeState {
	if !isValidInteractiveAnswer(answersByCall) {
		return nil
	}
	componentIDs := interactiveComponentIDs(answersByCall)
	r.pausedStatesLock.Lock()
	defer r.pausedStatesLock.Unlock()
	var matches []*symphonyInvokeState
	for key, state := range r.pausedStates {
		if key.scope == scope && containsString(componentIDs, key.componentID) {
			matches = append(matches, state)
		}
	}
	if len(componentIDs) != 1 || len(matches) != 1 {
		r.invalidateScopeLocked(scope)
		return nil
	}
	state := matches[0]
	expectedGeneration := r.scopeGenerations[scope]
	if !state.valid || state.generation != expectedGeneration {
		r.invalidateScopeLocked(scope)
		return nil
	}
	r.removeStateLocked(state)
	// 续跑状态在同一把锁内转活跃；并发新 invoke 会失效本状态而非放行
	// 迟到的认领者。
	if _, exists := r.activeStates[scope]; exists {
		r.invalidateScopeLocked(scope)
		state.valid = false
		return nil
	}
	r.activeStates[scope] = state
	state.routeToken = routeToken
	r.activeRouteStates[routeToken] = state
	r.outerStates[outerCBC] = state
	return state
}

// beginConflictQuarantineLocked 同路由重叠外层 invoke 时 fail closed
// （Python :480-498）。
func (r *SymphonyOrchestrationRail) beginConflictQuarantineLocked(scope invokeScope, outerCBC *agentinterfaces.AgentCallbackContext) bool {
	quarantined := r.quarantinedScopes[scope]
	if quarantined != nil {
		quarantined[outerCBC] = struct{}{}
		return true
	}
	outstanding := map[*agentinterfaces.AgentCallbackContext]struct{}{}
	for contextID, state := range r.outerStates {
		if state.scope == scope {
			outstanding[contextID] = struct{}{}
		}
	}
	if len(outstanding) == 0 {
		return false
	}
	outstanding[outerCBC] = struct{}{}
	r.quarantinedScopes[scope] = outstanding
	r.invalidateScopeLocked(scope)
	return true
}

// finishQuarantineLocked 收尾隔离区（Python :500-508）。
func (r *SymphonyOrchestrationRail) finishQuarantineLocked(scope invokeScope, outerCBC *agentinterfaces.AgentCallbackContext) {
	quarantined := r.quarantinedScopes[scope]
	if quarantined == nil {
		return
	}
	delete(quarantined, outerCBC)
	if len(quarantined) == 0 {
		delete(r.quarantinedScopes, scope)
	}
}

// cleanupScopeGenerationLocked 丢弃完结 scope 的世代但不削弱存活暂停校验
// （Python :510-519）。
func (r *SymphonyOrchestrationRail) cleanupScopeGenerationLocked(scope invokeScope) {
	if _, active := r.activeStates[scope]; active {
		return
	}
	if _, quarantined := r.quarantinedScopes[scope]; quarantined {
		return
	}
	for key := range r.pausedStates {
		if key.scope == scope {
			return
		}
	}
	for _, state := range r.outerStates {
		if state.scope == scope {
			return
		}
	}
	delete(r.scopeGenerations, scope)
}

// pauseState 挂起状态（Python :521-548）。
func (r *SymphonyOrchestrationRail) pauseState(state *symphonyInvokeState, componentIDs []string) {
	r.pausedStatesLock.Lock()
	defer r.pausedStatesLock.Unlock()
	scope := state.scope
	current := r.activeStates[scope]
	if !state.valid || current != state || state.generation != r.scopeGenerations[scope] {
		return
	}
	for _, componentID := range componentIDs {
		key := pausedInvokeKey{scope: scope, componentID: componentID}
		if existing, ok := r.pausedStates[key]; ok && existing != state {
			r.invalidateScopeLocked(scope)
			return
		}
	}
	r.removeStateLocked(state)
	delete(r.activeStates, scope)
	delete(r.activeRouteStates, state.routeToken)
	for _, componentID := range componentIDs {
		r.pausedStates[pausedInvokeKey{scope: scope, componentID: componentID}] = state
	}
}

// invalidateStateScope 失效状态所属 scope（Python :549-560）。
func (r *SymphonyOrchestrationRail) invalidateStateScope(state *symphonyInvokeState) {
	scope := state.scope
	r.pausedStatesLock.Lock()
	defer r.pausedStatesLock.Unlock()
	isCurrent := r.activeStates[scope] == state
	if !isCurrent {
		for _, paused := range r.pausedStates {
			if paused == state {
				isCurrent = true
				break
			}
		}
	}
	if isCurrent {
		r.invalidateScopeLocked(scope)
	} else {
		// 更新的轮次拥有本路由；迟到回调只可失效自己的脱离状态。
		state.valid = false
	}
}

// invalidateScopeLocked 开新轮/拒轮前失效同路由全部状态（Python :562-579）。
func (r *SymphonyOrchestrationRail) invalidateScopeLocked(scope invokeScope) int {
	generation := r.scopeGenerations[scope] + 1
	r.scopeGenerations[scope] = generation
	if current, ok := r.activeStates[scope]; ok {
		delete(r.activeStates, scope)
		current.valid = false
		delete(r.activeRouteStates, current.routeToken)
	}
	for _, state := range r.outerStates {
		if state.scope == scope {
			state.valid = false
			delete(r.activeRouteStates, state.routeToken)
		}
	}
	for key := range r.pausedStates {
		if key.scope == scope {
			state := r.pausedStates[key]
			delete(r.pausedStates, key)
			state.valid = false
		}
	}
	return generation
}

// removeStateLocked 从挂起表移除状态（Python :581-584）。
func (r *SymphonyOrchestrationRail) removeStateLocked(state *symphonyInvokeState) {
	for key, value := range r.pausedStates {
		if value == state {
			delete(r.pausedStates, key)
		}
	}
}

// activeStateForCBC 当前活跃状态（Python :586-603）。
func (r *SymphonyOrchestrationRail) activeStateForCBC(cbc *agentinterfaces.AgentCallbackContext) *symphonyInvokeState {
	routeToken := r.routeTokenForCBC(cbc)
	if routeToken == "" {
		return nil
	}
	scope := r.scopeForCBC(cbc)
	if scope == nil {
		return nil
	}
	r.pausedStatesLock.Lock()
	defer r.pausedStatesLock.Unlock()
	state := r.activeRouteStates[routeToken]
	if state == nil || !state.valid {
		return nil
	}
	if r.activeStates[*scope] != state {
		return nil
	}
	if state.routeToken != routeToken {
		return nil
	}
	return state
}

// removeActiveState 移除活跃状态（Python :605-610）。
func (r *SymphonyOrchestrationRail) removeActiveState(state *symphonyInvokeState) {
	scope := state.scope
	r.pausedStatesLock.Lock()
	defer r.pausedStatesLock.Unlock()
	if r.activeStates[scope] == state {
		delete(r.activeStates, scope)
		delete(r.activeRouteStates, state.routeToken)
	}
}

// resumeAnswers 恢复输入给出的、按挂起调用归址的应答（Python :612-630）。
// 宿主按 tool_call_id（update）或中断 id（answer）应答挂起调用；
// 按中断 id 的应答优先；对不上待决中断的 id 保留自身键。
// query 非寻址 InteractiveInput 时返回 nil。
func (r *SymphonyOrchestrationRail) resumeAnswers(cbc *agentinterfaces.AgentCallbackContext, query any) map[string]any {
	interactive, ok := query.(*interaction.InteractiveInput)
	if !ok || interactive.RawInputs != nil {
		return nil
	}
	answersByCall := map[string]any{}
	for key, value := range interactive.UserInputs {
		answersByCall[key] = value
	}
	if len(interactive.InterruptAnswers) > 0 {
		var pending []interrupt.PendingInterrupt
		if sess := cbc.Session(); sess != nil {
			if stateAny, err := sess.GetState(sessionstate.StringKey(saschema.InterruptionKey)); err == nil {
				pending = interrupt.PendingInterrupts(asToolInterruptionState(stateAny))
			}
		}
		callIDs := map[string]string{}
		for _, p := range pending {
			callIDs[p.InterruptID] = p.ToolCallID
		}
		for interruptID, value := range interactive.InterruptAnswers {
			callID, exists := callIDs[interruptID]
			if !exists {
				callID = interruptID
			}
			answersByCall[callID] = value
		}
	}
	return answersByCall
}

// isValidInteractiveAnswer 应答形状校验（Python :632-647）。
func isValidInteractiveAnswer(answersByCall map[string]any) bool {
	if answersByCall == nil || len(answersByCall) != 1 {
		return false
	}
	var payload any
	for _, value := range answersByCall {
		payload = value
	}
	payloadMap, ok := payload.(map[string]any)
	if !ok {
		return false
	}
	answers, ok := payloadMap["answers"].(map[string]any)
	if !ok || len(answers) == 0 {
		return false
	}
	for question, answerVal := range answers {
		if _, isStr := answerVal.(string); !isStr || strings.TrimSpace(question) == "" {
			return false
		}
	}
	return true
}

// interactiveComponentIds 应答键 → 组件 id 元组（Python :649-656）。
func interactiveComponentIDs(answersByCall map[string]any) []string {
	componentIDs := make([]string, 0, len(answersByCall))
	for componentID := range answersByCall {
		trimmed := strings.TrimSpace(pythonStrOrEmpty(componentID))
		componentIDs = append(componentIDs, trimmed)
	}
	if len(componentIDs) == 0 {
		return nil
	}
	for _, componentID := range componentIDs {
		if componentID == "" {
			return nil
		}
	}
	seen := map[string]struct{}{}
	for _, componentID := range componentIDs {
		if _, dup := seen[componentID]; dup {
			return nil
		}
		seen[componentID] = struct{}{}
	}
	return componentIDs
}

// interruptComponentIds invoke 结果中的中断组件 id（Python :658-677）。
func interruptComponentIDs(result any) []string {
	resultMap, ok := result.(map[string]any)
	if !ok || strings.ToLower(pythonStrOrEmpty(resultMap["result_type"])) != "interrupt" {
		return nil
	}
	componentPresent, componentIDs := normalizedInterruptIDs(resultMap, "component_ids")
	interruptPresent, interruptIDs := normalizedInterruptIDs(resultMap, "interrupt_ids")
	if !componentPresent && !interruptPresent {
		return nil
	}
	if componentIDs == nil || interruptIDs == nil {
		return nil
	}
	if componentPresent && interruptPresent {
		if stringSliceEqual(componentIDs, interruptIDs) {
			return componentIDs
		}
		return nil
	}
	if componentPresent {
		return componentIDs
	}
	return interruptIDs
}

// normalizedInterruptIDs 归一化 id 列表字段（Python :679-691）。
// 缺省返回 (false, 空切片)；存在但非法返回 (true, nil)——None/空切片
// 两态不可合并（interruptComponentIDs 依赖该区分）。
func normalizedInterruptIDs(result map[string]any, fieldName string) (bool, []string) {
	raw, present := result[fieldName]
	if !present {
		return false, []string{}
	}
	values, isSlice := raw.([]any)
	if !isSlice {
		if list, ok := raw.([]string); ok {
			values = anySlice(list)
		} else {
			return true, nil
		}
	}
	ids := make([]string, 0, len(values))
	seen := map[string]struct{}{}
	for _, value := range values {
		id := strings.TrimSpace(pythonStrOrEmpty(value))
		if id == "" {
			return true, nil
		}
		if _, dup := seen[id]; dup {
			return true, nil
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return true, nil
	}
	return true, ids
}

// rememberResumeAnswers 记忆规范化应答（Python :693-705）。
func (r *SymphonyOrchestrationRail) rememberResumeAnswers(state *symphonyInvokeState, answersByCall map[string]any) {
	if len(answersByCall) != 1 {
		return
	}
	var payload any
	for _, value := range answersByCall {
		payload = value
	}
	payloadMap, ok := payload.(map[string]any)
	if !ok {
		return
	}
	answers, ok := payloadMap["answers"].(map[string]any)
	if !ok {
		return
	}
	for question, answerVal := range answers {
		answer, isStr := answerVal.(string)
		if !isStr {
			continue
		}
		if normalized := normalizedAnswer(question, answer); normalized != "" {
			state.answers = append(state.answers, normalized)
		}
	}
}

// normalizedAnswer 问答对 → "label: json" 行（Python :707-712）。
func normalizedAnswer(question, answer string) string {
	label := strings.TrimSpace(question)
	if label == "" {
		return ""
	}
	serialized := marshalNoEscapeJSONCompact(answer)
	return fmt.Sprintf("%s: %s", label, serialized)
}

// resumeQuery 锁参续跑查询（Python :714-720）。
func resumeQuery(state *symphonyInvokeState) string {
	if len(state.answers) == 0 {
		return state.originalQuery
	}
	lines := make([]string, 0, len(state.answers))
	for _, answer := range state.answers {
		lines = append(lines, fmt.Sprintf("- %s", answer))
	}
	return state.originalQuery + "\n\n补充信息：\n" + strings.Join(lines, "\n")
}

// candidateSkillIdsOf 工具参数候选提取（Python :722-731）。
func candidateSkillIDsOf(inputs *agentinterfaces.ToolCallInputs) []string {
	values := railToolArgs(inputs)["candidate_skill_ids"]
	list, ok := values.([]any)
	if !ok {
		return nil
	}
	ordered := []string{}
	for _, value := range list {
		candidate := strings.TrimSpace(pythonStrOrEmpty(value))
		if candidate != "" && !containsString(ordered, candidate) {
			ordered = append(ordered, candidate)
		}
	}
	return ordered
}

// plannedGraphStatus 结果 → (status, metadata)（Python :733-746）。
func plannedGraphStatus(result any) (string, map[string]any) {
	resultMap, ok := result.(map[string]any)
	if !ok {
		return "", nil
	}
	plannedGraph, ok := resultMap["planned_graph"].(map[string]any)
	if !ok {
		return "", nil
	}
	graph, ok := plannedGraph["graph"].(map[string]any)
	if !ok {
		return "", nil
	}
	metadata, ok := graph["metadata"].(map[string]any)
	if !ok {
		return "", nil
	}
	return strings.ToLower(strings.TrimSpace(pythonStrOrEmpty(metadata["status"]))), metadata
}

// isCancelledOrErrorResult 取消/错误结果判定（Python :748-758）。
func isCancelledOrErrorResult(result any) bool {
	resultMap, ok := result.(map[string]any)
	if !ok {
		return false
	}
	status := strings.ToLower(pythonStrOrEmpty(resultMap["status"]))
	resultType := strings.ToLower(pythonStrOrEmpty(resultMap["result_type"]))
	if v, isBool := resultMap["success"].(bool); isBool && !v {
		return true
	}
	for _, bad := range []string{"cancelled", "canceled", "error", "failed", "failure"} {
		if status == bad {
			return true
		}
	}
	for _, bad := range []string{"cancelled", "canceled", "error"} {
		if resultType == bad {
			return true
		}
	}
	return false
}

// bindRequestModel 绑定请求级模型（Python :760-769）。
// Go 等价载体：rail 把引用写入调用级 extra（ForkForToolCall 快照），
// 工具侧经 ToolCallOptions.CallbackContext 读回（D-16.6b-5）。
func (r *SymphonyOrchestrationRail) bindRequestModel(cbc *agentinterfaces.AgentCallbackContext) {
	if !isGraphToolCall(cbc) {
		return
	}
	reference := requestModelReference(cbc)
	if reference == "" {
		return
	}
	cbc.SetExtra(teamtools.SymphonyRequestLLMRefExtraKey, reference)
}

// resetRequestModel 复位请求级模型（Python :771-777）。
func (r *SymphonyOrchestrationRail) resetRequestModel(cbc *agentinterfaces.AgentCallbackContext) {
	if _, ok := cbc.GetExtra(teamtools.SymphonyRequestLLMRefExtraKey); ok {
		cbc.DeleteExtra(teamtools.SymphonyRequestLLMRefExtraKey)
	}
}

// requestModelReference 请求级模型引用（Python :779-788）。
func requestModelReference(cbc *agentinterfaces.AgentCallbackContext) string {
	extra := runtimeExtra(cbc)
	return strings.TrimSpace(pythonStrOrEmpty(extra[swarmsymphony.SYMPHONYLLMConfigRefKey]))
}

// asToolInterruptionState 中断状态安全转型（Python pending_interrupts 的
// isinstance(state, ToolInterruptionState) 等价）。
func asToolInterruptionState(stateAny any) *saschema.ToolInterruptionState {
	state, _ := stateAny.(*saschema.ToolInterruptionState)
	return state
}

// syncOrchestrationGuidance 同步提示词节（Python :790-809）。
func (r *SymphonyOrchestrationRail) syncOrchestrationGuidance(cbc *agentinterfaces.AgentCallbackContext) {
	builder := r.systemPromptBuilder
	if builder == nil {
		return
	}
	if !hasComposeTool(cbc) || !r.orchestrationEnabled() {
		builder.RemoveSection(r.sectionName)
		return
	}

	language := builder.Language()
	if language == "" {
		language = "cn"
	}
	builder.AddSection(prompts.PromptSection{
		Name: r.sectionName,
		Content: map[string]string{
			language: buildOrchestrationGuidance(r.resumeIsPending(cbc)),
		},
		Priority: r.sectionPriority,
	})
}

// injectShortlistedCandidates 注入短名单候选（Python :811-830）。
func (r *SymphonyOrchestrationRail) injectShortlistedCandidates(cbc *agentinterfaces.AgentCallbackContext) {
	inputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs)
	if !ok {
		return
	}
	if railToolName(inputs) != composeToolName {
		return
	}

	args := railToolArgs(inputs)
	if _, present := args["candidate_skill_ids"]; present {
		return
	}
	shortlisted := r.shortlistedSkillIDs(cbc)
	if len(shortlisted) == 0 {
		return
	}

	args["candidate_skill_ids"] = shortlisted
	inputs.ToolArgs = args
	if inputs.ToolCall != nil {
		inputs.ToolCall.Arguments = marshalNoEscapeJSON(args)
	}
}

// terminateStructuredGraphBuildTimeout 终态化图谱构建超时（Python :832-852）。
func (r *SymphonyOrchestrationRail) terminateStructuredGraphBuildTimeout(cbc *agentinterfaces.AgentCallbackContext) {
	if !isGraphToolCall(cbc) {
		return
	}
	inputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs)
	if !ok {
		return
	}
	result, ok := inputs.ToolResult.(map[string]any)
	if !ok || result["reason"] != "graph_build_timeout" {
		return
	}
	if v, isBool := result["direct_display"].(bool); isBool && v &&
		pythonStrOrEmpty(result["followup_action"]) == "manual_graph_build" {
		return
	}
	r.terminateGraphBuildTimeout(cbc, result)
}

// terminateStructuredGraphPreparing 终态化图谱构建中（Python :854-890）。
func (r *SymphonyOrchestrationRail) terminateStructuredGraphPreparing(cbc *agentinterfaces.AgentCallbackContext) {
	if !isGraphToolCall(cbc) {
		return
	}
	inputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs)
	if !ok {
		return
	}
	result, ok := inputs.ToolResult.(map[string]any)
	if !ok || result["reason"] != "graph_preparing" {
		return
	}
	if v, isBool := result["direct_display"].(bool); isBool && v &&
		pythonStrOrEmpty(result["followup_action"]) == "wait_graph_build" {
		return
	}

	payload := map[string]any{}
	for key, value := range result {
		payload[key] = value
	}
	payload["success"] = false
	payload["reason"] = "graph_preparing"
	payload["retryable"] = false
	payload["build_status"] = "running"
	payload["direct_display"] = true
	payload["continue_after_display"] = false
	payload["followup_action"] = "wait_graph_build"
	payload["content"] = r.graphPreparingContent()
	inputs.ToolResult = payload
	// 复用既有调用标记以移除两个图谱工具（Go rail 内部承载，D-16.6b-5b）。
	if token := r.routeTokenForCBC(cbc); token != "" {
		r.graphTimeoutFlags[token] = true
	}
	cbc.RequestForceFinish(map[string]any{
		"output": payload["content"], "result_type": "answer",
	})
}

// terminateGraphBuildTimeout 终态收束（Python :892-915）。
func (r *SymphonyOrchestrationRail) terminateGraphBuildTimeout(cbc *agentinterfaces.AgentCallbackContext, result map[string]any) {
	payload := map[string]any{}
	for key, value := range result {
		payload[key] = value
	}
	payload["success"] = false
	payload["reason"] = "graph_build_timeout"
	payload["timed_out"] = true
	payload["retryable"] = false
	payload["direct_display"] = true
	payload["continue_after_display"] = false
	payload["followup_action"] = "manual_graph_build"
	payload["content"] = r.manualGraphBuildContent()
	if inputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs); ok {
		inputs.ToolResult = payload
	}
	if token := r.routeTokenForCBC(cbc); token != "" {
		r.graphTimeoutFlags[token] = true
	}
	cbc.RequestForceFinish(map[string]any{
		"output": payload["content"], "result_type": "answer",
	})
}

// removeGraphToolsAfterTimeout 超时后摘除图谱工具（Python :917-929 读
// ctx.extra 标记；Go 改 rail.graphTimeoutFlags，D-16.6b-5b）。
func (r *SymphonyOrchestrationRail) removeGraphToolsAfterTimeout(cbc *agentinterfaces.AgentCallbackContext) {
	token := r.routeTokenForCBC(cbc)
	if token == "" || !r.graphTimeoutFlags[token] {
		return
	}
	inputs, ok := cbc.Inputs().(*agentinterfaces.ModelCallInputs)
	if !ok {
		return
	}
	kept := make([]cschema.ToolInfoInterface, 0, len(inputs.Tools))
	for _, tl := range inputs.Tools {
		if _, hit := graphToolNames[modelToolName(tl)]; hit {
			continue
		}
		kept = append(kept, tl)
	}
	inputs.Tools = kept
}

// manualGraphBuildContent 双语手动构建文案（Python :931-933）。
func (r *SymphonyOrchestrationRail) manualGraphBuildContent() string {
	language := "cn"
	if r.systemPromptBuilder != nil {
		language = r.systemPromptBuilder.Language()
	}
	if language == "" {
		language = "cn"
	}
	if language == "en" {
		return manualGraphBuildContent["en"]
	}
	return manualGraphBuildContent["cn"]
}

// graphPreparingContent 双语构建中文案（Python :935-937）。
func (r *SymphonyOrchestrationRail) graphPreparingContent() string {
	language := "cn"
	if r.systemPromptBuilder != nil {
		language = r.systemPromptBuilder.Language()
	}
	if language == "" {
		language = "cn"
	}
	if language == "en" {
		return graphPreparingContent["en"]
	}
	return graphPreparingContent["cn"]
}

// isGraphToolCall 图谱工具调用判定（Python :939-945）。
func isGraphToolCall(cbc *agentinterfaces.AgentCallbackContext) bool {
	inputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs)
	if !ok {
		return false
	}
	_, hit := graphToolNames[railToolName(inputs)]
	return hit
}

// isComposeToolCall compose 调用判定（Python :947-953）。
func isComposeToolCall(cbc *agentinterfaces.AgentCallbackContext) bool {
	inputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs)
	if !ok {
		return false
	}
	return railToolName(inputs) == composeToolName
}

// composeToolName compose 工具名（:114）。
const composeToolName = "symphony_compose_graph"

// isOuterGraphTimeout 外层超时判定（Python :955-965）。
func isOuterGraphTimeout(cbc *agentinterfaces.AgentCallbackContext) bool {
	exception := cbc.Exception()
	if exception == nil {
		return false
	}
	// Python: isinstance(exception, AbilityExecutionError) 且 __cause__ 为
	// TimeoutError；Go 以错误消息形态归一（正则 + 工具名匹配承载），D-16.6b-7。
	message := exceptionMessage(exception)
	match := abilityManagerTimeoutPattern.FindStringSubmatch(message)
	if match == nil {
		return false
	}
	inputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs)
	if !ok {
		return false
	}
	return match[1] == railToolName(inputs)
}

// exceptionMessage 异常消息（Python :967-971）。
func exceptionMessage(exception error) string {
	return strings.TrimSpace(exception.Error())
}

// outerTimeoutPayload 外层超时 payload（Python :973-990）。
func outerTimeoutPayload(cbc *agentinterfaces.AgentCallbackContext) map[string]any {
	inputs, _ := cbc.Inputs().(*agentinterfaces.ToolCallInputs)
	toolName := railToolName(inputs)
	operation := "refresh_graph"
	if toolName == composeToolName {
		operation = "plan"
	}
	message := exceptionMessage(cbc.Exception())
	payload := map[string]any{
		"success":   false,
		"reason":    "graph_build_timeout",
		"timed_out": true,
		"retryable": false,
		"operation": operation,
		"detail":    message,
	}
	if match := abilityManagerTimeoutPattern.FindStringSubmatch(message); match != nil {
		var seconds float64
		if _, err := fmt.Sscanf(match[2], "%g", &seconds); err == nil {
			payload["timeout_s"] = seconds
		}
	}
	return payload
}

// rememberSuccessfulSkillView 记忆成功的技能查看（Python :992-1012）。
func (r *SymphonyOrchestrationRail) rememberSuccessfulSkillView(cbc *agentinterfaces.AgentCallbackContext) {
	inputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs)
	if !ok {
		return
	}
	if !isSkillTool(railToolName(inputs)) {
		return
	}
	if cbc.Exception() != nil {
		return
	}
	if toolResultFailed(inputs.ToolResult) {
		return
	}

	args := railToolArgs(inputs)
	skillName := strings.TrimSpace(pythonStrOrEmpty(firstNonEmptyAny(args["skill_name"], args["skillName"])))
	if skillName == "" {
		return
	}
	shortlisted := r.shortlistedSkillIDs(cbc)
	if !containsString(shortlisted, skillName) {
		shortlisted = append(shortlisted, skillName)
	}
	if token := r.routeTokenForCBC(cbc); token != "" {
		r.shortlists[token] = shortlisted
	}
}

// orchestrationEnabled 编排开关（Python :1014-1026）。
func (r *SymphonyOrchestrationRail) orchestrationEnabled() bool {
	var configBase map[string]any
	if r.configBaseFn != nil {
		configBase = r.configBaseFn()
	} else if m, ok := r.configBase.(map[string]any); ok {
		configBase = m
	}
	cfg, err := swarmcommon.LoadSymphonyConfig(configBase)
	if err != nil {
		return false
	}
	return cfg.Enabled
}

// resumeIsPending 续跑待决判定（Python :1028-1030）。
func (r *SymphonyOrchestrationRail) resumeIsPending(cbc *agentinterfaces.AgentCallbackContext) bool {
	state := r.activeStateForCBC(cbc)
	return state != nil && state.pendingRecompose
}

// buildOrchestrationGuidance 编排契约提示段（Python :1032-1072；全文逐字）。
func buildOrchestrationGuidance(resumed bool) string {
	resumeGuidance := ""
	if resumed {
		resumeGuidance = "\nThis invocation resumes a Symphony clarification. Before executing any\n" +
			"`skill_tool`, call `symphony_compose_graph` exactly once. The rail keeps the\n" +
			"original task, normalized user answers, and the original selected candidate\n" +
			"shortlist. Do not replace that shortlist or retry `needs_input` in this loop.\n"
	}
	return "\n## Skill Orchestration Contract\n\n" +
		"Call `symphony_compose_graph` with the original user task before executing\n" +
		"Skills or answering when the user explicitly requests combining or\n" +
		"orchestrating multiple Skills, the task needs multiple selected Skills, or\n" +
		"those Skills form an ordered or dependent workflow. Two or more selected exact\n" +
		"Skill IDs are sufficient evidence.\n\n" +
		"Do not call `symphony_compose_graph` for single Skill use, inspection, or\n" +
		"question, a simple single-Skill command, pure search, listing, comparison, or\n" +
		"recommendation, or when the user merely mentions a Skill or 技能. Calling\n" +
		"`skill_index` alone is also not a compose trigger.\n\n" +
		"When composition is required, pass only the selected exact Skill IDs as\n" +
		"`candidate_skill_ids`; never pass all retrieval results. If no candidate is\n" +
		"known, omit `candidate_skill_ids`. Before composing, do not call `skill_tool`,\n" +
		"`read_file`, or read any SKILL.md.\n\n" +
		"Follow the returned `planned_graph` status, nodes, and edges; do not present it\n" +
		"for confirmation. When status is `ready`, execute one currently executable\n" +
		"Skill at a time and read its SKILL.md only immediately before use. Do not preload\n" +
		"Skill instructions. For `needs_input` or `no_plan`, do not read Skills merely\n" +
		"for orchestration.\n\n" +
		"If either graph tool returns `graph_build_timeout` or `manual_graph_build`, do\n" +
		"not call `symphony_compose_graph` or `symphony_refresh_graph` again in the\n" +
		"current round. Tell the user to build the graph manually instead.\n" +
		resumeGuidance
}

// railToolName 工具名（Python :1074-1078）。
func railToolName(inputs *agentinterfaces.ToolCallInputs) string {
	if inputs.ToolName != "" {
		return strings.TrimSpace(inputs.ToolName)
	}
	if inputs.ToolCall != nil {
		return strings.TrimSpace(inputs.ToolCall.Name)
	}
	return ""
}

// isSkillTool 技能工具判定（Python :1080-1082）。
func isSkillTool(name string) bool {
	return strings.ToLower(strings.TrimSpace(name)) == "skill_tool"
}

// railToolArgs 工具参数（Python :1084-1097）。
func railToolArgs(inputs *agentinterfaces.ToolCallInputs) map[string]any {
	if len(inputs.ToolArgs) > 0 {
		args := map[string]any{}
		for key, value := range inputs.ToolArgs {
			args[key] = value
		}
		return args
	}
	if inputs.ToolCall != nil && inputs.ToolCall.Arguments != "" {
		var parsed map[string]any
		if err := json.Unmarshal([]byte(inputs.ToolCall.Arguments), &parsed); err != nil {
			return map[string]any{}
		}
		return parsed
	}
	return map[string]any{}
}

// toolResultFailed 结果失败判定（Python :1099-1105）。
func toolResultFailed(result any) bool {
	resultMap, ok := result.(map[string]any)
	if !ok {
		return false
	}
	if v, isBool := resultMap["success"].(bool); isBool && !v {
		return true
	}
	return strings.ToLower(strings.TrimSpace(pythonStrOrEmpty(resultMap["status"]))) == "error"
}

// shortlistedSkillIDs 短名单（Python :1107-1112 读 ctx.extra；
// Go 改 rail.shortlists 按路由 token 承载，D-16.6b-5b）。
func (r *SymphonyOrchestrationRail) shortlistedSkillIDs(cbc *agentinterfaces.AgentCallbackContext) []string {
	token := r.routeTokenForCBC(cbc)
	if token == "" {
		return nil
	}
	list := r.shortlists[token]
	out := make([]string, 0, len(list))
	for _, value := range list {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// hasComposeTool 工具面含 compose 判定（Python :1114-1122）。
func hasComposeTool(cbc *agentinterfaces.AgentCallbackContext) bool {
	inputs, ok := cbc.Inputs().(*agentinterfaces.ModelCallInputs)
	if !ok || len(inputs.Tools) == 0 {
		return false
	}
	for _, tl := range inputs.Tools {
		if modelToolName(tl) == composeToolName {
			return true
		}
	}
	return false
}

// modelToolName 模型工具名提取（Python :1124-1141；Go ToolInfo 承载）。
func modelToolName(toolInfo cschema.ToolInfoInterface) string {
	return strings.TrimSpace(toolInfo.GetName())
}

// resolveConfigBase 配置基座解析（Python :1143-1146）。
func (r *SymphonyOrchestrationRail) resolveConfigBase() map[string]any {
	if r.configBaseFn != nil {
		return r.configBaseFn()
	}
	if m, ok := r.configBase.(map[string]any); ok {
		return m
	}
	return nil
}

// ──────────────────────────── 通用助手 ────────────────────────────

// uuidHex 一次性 id（Python uuid4().hex）。
func uuidHex() string {
	return strings.ReplaceAll(uuid.New().String(), "-", "")
}

// marshalNoEscapeJSON 非 HTML 转义序列化（json.dumps ensure_ascii=False）。
func marshalNoEscapeJSON(value any) string {
	var builder strings.Builder
	encoder := json.NewEncoder(&builder)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return "{}"
	}
	return strings.TrimSuffix(builder.String(), "\n")
}

// marshalNoEscapeJSONCompact 紧凑序列化（separators=(",", ":")）。
func marshalNoEscapeJSONCompact(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		return "\"\""
	}
	return string(raw)
}

// pythonStrOrEmpty str(value or "")。
func pythonStrOrEmpty(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	default:
		return fmt.Sprintf("%v", v)
	}
}

// containsString 包含判定。
func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

// stringSliceEqual 切片相等。
func stringSliceEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// anySlice []string → []any。
func anySlice(list []string) []any {
	out := make([]any, 0, len(list))
	for _, item := range list {
		out = append(out, item)
	}
	return out
}

// firstNonEmpty 首个非空串。
func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// firstNonEmptyAny 首个非空 any（Python or 链）。
func firstNonEmptyAny(values ...any) any {
	for _, value := range values {
		if s, ok := value.(string); !ok || s != "" {
			if value != nil && pythonStrOrEmpty(value) != "" {
				return value
			}
		}
	}
	return ""
}
