package security

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	cb "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	sessioninteraction "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interaction"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	saschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SecurityDecision 安全决策接口，所有决策类型实现此接口。
// Python: SecurityDecision (base_security_rail.py L47-49)
type SecurityDecision interface {
	isSecurityDecision()
}

// SecurityCheckContext 安全检查上下文。
// 传递给子类的 runSecurityCheck 方法。
// Python: SecurityCheckContext (base_security_rail.py L36-44)
type SecurityCheckContext struct {
	// CallbackCtx 回调上下文
	CallbackCtx *agentinterfaces.AgentCallbackContext
	// Event 触发的事件类型
	Event agentinterfaces.AgentCallbackEvent
	// UserInput 用户输入（中断恢复时存在）
	UserInput any
	// AutoConfirmConfig 自动确认配置
	AutoConfirmConfig map[string]any
	// SubjectID 主体标识（用于中断恢复匹配）
	SubjectID string
}

// SecurityAllow 允许执行。
// Python: SecurityAllow(SecurityDecision) (base_security_rail.py L51-55)
type SecurityAllow struct {
	// NewArgs 可选，替换后的参数（nil=不替换，对齐 Python new_args: dict | None）
	NewArgs *map[string]any
}

// SecurityReject 拒绝执行。
// Python: SecurityReject(SecurityDecision) (base_security_rail.py L58-64)
type SecurityReject struct {
	// Message 拒绝消息
	Message string
	// Result 预设结果（forceFinish 场景使用）
	Result any
	// ToolMessage 预设的工具返回消息
	ToolMessage *llmschema.ToolMessage
}

// SecurityInterrupt 中断等待用户输入。
// Python: SecurityInterrupt(SecurityDecision) (base_security_rail.py L67-72)
type SecurityInterrupt struct {
	// Request 中断请求
	Request saschema.InterruptRequester
	// SubjectID 主体标识
	SubjectID string
}

// SecurityAlert 允许执行但告警。
// Python: SecurityAlert(SecurityDecision) (base_security_rail.py L84-102)
type SecurityAlert struct {
	// Message 告警消息
	Message string
	// Level 告警级别（默认 Warning）
	Level SecurityAlertLevel
	// AlertType 告警类型（默认 "security"）
	AlertType string
	// DisplayMode 显示模式（默认 "popup"）
	DisplayMode string
}

// BaseSecurityRail 安全 Rail 抽象基类。
// 提供统一的安全检查→决策应用流程：
//   - runAndApply: 从 cbc 构造 SecurityCheckContext → 调用子类 runSecurityCheck → applySecurityDecision
//   - applySecurityDecision: 根据决策类型执行 Allow/Reject/Interrupt/Alert 分支
//   - handleInterruptResume: 中断恢复通用逻辑（auto_confirm 检查 → 解析用户输入 → store）
//
// 子类只需设置 securityCheckFn 函数指针或覆盖 runSecurityCheck 即可。
// Go 嵌入不支持 Python 继承的虚方法派发，因此子类必须通过 securityCheckFn
// 注入自己的 runSecurityCheck 实现，确保 runAndApply 调用到正确的方法。
// Python: BaseSecurityRail(AgentRail) (base_security_rail.py L105-748)
type BaseSecurityRail struct {
	rails.DeepAgentRail
	// supportedEvents 支持的事件集合
	supportedEvents map[agentinterfaces.AgentCallbackEvent]bool
	// toolNames 关联的工具名集合
	toolNames map[string]struct{}
	// securityCheckFn 安全检查函数指针（子类注入，实现虚方法派发）
	// 对齐 Python: 子类 override run_security_check → Go 通过函数指针模拟
	securityCheckFn SecurityCheckFunc
}

// ──────────────────────────── 枚举 ────────────────────────────
// SecurityCheckFunc 安全检查函数类型。
// 子类通过设置此函数指针实现虚方法派发，对齐 Python 继承的 run_security_check。
type SecurityCheckFunc func(ctx context.Context, securityCtx *SecurityCheckContext) (SecurityDecision, error)

// SecurityRailOption BaseSecurityRail 配置选项
type SecurityRailOption func(*BaseSecurityRail)

// SecurityAlertLevel 告警级别枚举。
// Python: SecurityAlertLevel(str, Enum) (base_security_rail.py L75-83)
type SecurityAlertLevel int

const (
	// SecurityAlertLevelInfo 信息
	SecurityAlertLevelInfo SecurityAlertLevel = iota
	// SecurityAlertLevelWarning 警告
	SecurityAlertLevelWarning
	// SecurityAlertLevelError 错误
	SecurityAlertLevelError
	// SecurityAlertLevelCritical 严重
	SecurityAlertLevelCritical
)

// ──────────────────────────── 常量 ────────────────────────────
// logComponent 日志组件标识
const logComponent = logger.ComponentAgentCore

const (
	// baseSecurityRailPriority BaseSecurityRail 默认优先级
	// Python: BaseSecurityRail.priority = 90
	baseSecurityRailPriority = 90
)

// ──────────────────────────── 全局变量 ────────────────────────────
// _ 编译时验证 BaseSecurityRail 满足 AgentRail 接口
var _ agentinterfaces.AgentRail = (*BaseSecurityRail)(nil)

// modelEvents 模型调用事件集合
// Python: _MODEL_EVENTS (base_security_rail.py L30-33)
var modelEvents = map[agentinterfaces.AgentCallbackEvent]bool{
	agentinterfaces.CallbackBeforeModelCall: true,
	agentinterfaces.CallbackAfterModelCall:  true,
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TypeName 返回 Rail 类型名称，用于日志和 metadata 标识。
// 子类应 override 返回自己的类型名。
// Python: self.__class__.__name__
func (r *BaseSecurityRail) TypeName() string {
	return "BaseSecurityRail"
}

// ──────────────────────────── 导出函数 ────────────────────────────
// NewBaseSecurityRail 创建安全 Rail 基类实例。
// Python: BaseSecurityRail.__init__(tool_names)
func NewBaseSecurityRail(opts ...SecurityRailOption) *BaseSecurityRail {
	r := &BaseSecurityRail{
		DeepAgentRail:   *rails.NewDeepAgentRail(),
		supportedEvents: make(map[agentinterfaces.AgentCallbackEvent]bool),
		toolNames:       make(map[string]struct{}),
	}
	// 默认设置基类的 runSecurityCheck（返回 NotImplementedError，对齐 Python raise NotImplementedError）
	r.securityCheckFn = r.runSecurityCheck
	r.WithPriority(baseSecurityRailPriority)
	for _, opt := range opts {
		opt(r)
	}
	return r
}

// WithSupportedEvents 设置支持的事件集合
func WithSupportedEvents(events ...agentinterfaces.AgentCallbackEvent) SecurityRailOption {
	return func(r *BaseSecurityRail) {
		for _, e := range events {
			r.supportedEvents[e] = true
		}
	}
}

// WithSecurityToolNames 设置关联的工具名
func WithSecurityToolNames(names ...string) SecurityRailOption {
	return func(r *BaseSecurityRail) {
		for _, n := range names {
			r.toolNames[n] = struct{}{}
		}
	}
}

// WithSecurityCheckFn 设置安全检查函数指针。
// 子类通过此选项注入自己的 runSecurityCheck 实现，实现虚方法派发。
// 对齐 Python: 子类 override run_security_check
func WithSecurityCheckFn(fn SecurityCheckFunc) SecurityRailOption {
	return func(r *BaseSecurityRail) {
		r.securityCheckFn = fn
	}
}

// Allow 返回允许决策。
// Python: BaseSecurityRail.allow(new_args=None)
func (r *BaseSecurityRail) Allow(newArgs *map[string]any) *SecurityAllow {
	return &SecurityAllow{NewArgs: newArgs}
}

// Approve 返回允许决策（Allow 别名，兼容从 InterruptRail 迁移的子类）。
// Python: BaseSecurityRail.approve(new_args=None)
func (r *BaseSecurityRail) Approve(newArgs *map[string]any) *SecurityAllow {
	return r.Allow(newArgs)
}

// Reject 返回拒绝决策。
// toolResult: 兼容 Python reject(tool_result=...) 的参数，result 为 nil 时自动赋值。
// message 为空且 result 非 nil 时，自动从 result 推导 message。
// Python: BaseSecurityRail.reject(message, result, tool_result, tool_message)
func (r *BaseSecurityRail) Reject(message string, result any, toolResult any, toolMessage *llmschema.ToolMessage) *SecurityReject {
	// Python: if result is None and tool_result is not None: result = tool_result
	if result == nil && toolResult != nil {
		result = toolResult
	}
	// Python: if not message and result is not None: message = str(result)
	if message == "" && result != nil {
		message = fmt.Sprintf("%v", result)
	}
	return &SecurityReject{
		Message:     message,
		Result:      result,
		ToolMessage: toolMessage,
	}
}

// Interrupt 返回中断决策。
// Python: BaseSecurityRail.interrupt(request, subject_id)
func (r *BaseSecurityRail) Interrupt(request saschema.InterruptRequester, subjectID string) *SecurityInterrupt {
	return &SecurityInterrupt{
		Request:   request,
		SubjectID: subjectID,
	}
}

// Alert 返回告警决策。
// Python: BaseSecurityRail.alert(message, level, alert_type, display_mode)
func (r *BaseSecurityRail) Alert(message string, level SecurityAlertLevel, alertType string, displayMode string) *SecurityAlert {
	return &SecurityAlert{
		Message:     message,
		Level:       level,
		AlertType:   alertType,
		DisplayMode: displayMode,
	}
}

// AddTool 添加关联的工具名。
// Python: BaseSecurityRail.add_tool(tool_name)
func (r *BaseSecurityRail) AddTool(toolName string) {
	r.toolNames[toolName] = struct{}{}
}

// AddTools 批量添加关联的工具名。
// Python: BaseSecurityRail.add_tools(tool_names)
func (r *BaseSecurityRail) AddTools(toolNames []string) {
	for _, n := range toolNames {
		r.toolNames[n] = struct{}{}
	}
}

// GetTools 返回所有关联的工具名集合。
// Python: BaseSecurityRail.get_tools()
func (r *BaseSecurityRail) GetTools() map[string]struct{} {
	return r.toolNames
}

// GetCallbacks 覆盖基类回调映射，根据 supportedEvents 自动注册钩子。
// Python: BaseSecurityRail.get_callbacks() (base_security_rail.py L189-198)
func (r *BaseSecurityRail) GetCallbacks() map[agentinterfaces.AgentCallbackEvent]cb.PerAgentCallbackFunc {
	callbacks := r.DeepAgentRail.GetCallbacks()

	// Python: EVENT_METHOD_MAP 映射
	eventMethodMap := map[agentinterfaces.AgentCallbackEvent]func(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error{
		agentinterfaces.CallbackBeforeInvoke:    r.BeforeInvoke,
		agentinterfaces.CallbackAfterInvoke:     r.AfterInvoke,
		agentinterfaces.CallbackBeforeToolCall:  r.BeforeToolCall,
		agentinterfaces.CallbackAfterToolCall:   r.AfterToolCall,
		agentinterfaces.CallbackBeforeModelCall: r.BeforeModelCall,
		agentinterfaces.CallbackAfterModelCall:  r.AfterModelCall,
	}

	for event, method := range eventMethodMap {
		if r.supportedEvents[event] {
			callbacks[event] = func(ctx context.Context, railCtx any) error {
				return method(ctx, railCtx.(*agentinterfaces.AgentCallbackContext))
			}
		}
	}

	return callbacks
}

// BeforeInvoke 调用前钩子（路由到 runAndApply）。
// Python: BaseSecurityRail.before_invoke(ctx) (base_security_rail.py L200-201)
func (r *BaseSecurityRail) BeforeInvoke(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	if r.supportedEvents[agentinterfaces.CallbackBeforeInvoke] {
		return r.runAndApply(ctx, cbc, agentinterfaces.CallbackBeforeInvoke)
	}
	return nil
}

// AfterInvoke 调用后钩子（路由到 runAndApply）。
// Python: BaseSecurityRail.after_invoke(ctx) (base_security_rail.py L203-204)
func (r *BaseSecurityRail) AfterInvoke(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	if r.supportedEvents[agentinterfaces.CallbackAfterInvoke] {
		return r.runAndApply(ctx, cbc, agentinterfaces.CallbackAfterInvoke)
	}
	return nil
}

// BeforeToolCall 工具调用前钩子（路由到 runAndApply）。
// Python: BaseSecurityRail.before_tool_call(ctx) (base_security_rail.py L206-207)
func (r *BaseSecurityRail) BeforeToolCall(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	if r.supportedEvents[agentinterfaces.CallbackBeforeToolCall] {
		return r.runAndApply(ctx, cbc, agentinterfaces.CallbackBeforeToolCall)
	}
	return nil
}

// AfterToolCall 工具调用后钩子（路由到 runAndApply）。
// Python: BaseSecurityRail.after_tool_call(ctx) (base_security_rail.py L209-210)
func (r *BaseSecurityRail) AfterToolCall(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	if r.supportedEvents[agentinterfaces.CallbackAfterToolCall] {
		return r.runAndApply(ctx, cbc, agentinterfaces.CallbackAfterToolCall)
	}
	return nil
}

// BeforeModelCall 模型调用前钩子（路由到 runAndApply）。
// Python: BaseSecurityRail.before_model_call(ctx) (base_security_rail.py L212-213)
func (r *BaseSecurityRail) BeforeModelCall(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	if r.supportedEvents[agentinterfaces.CallbackBeforeModelCall] {
		return r.runAndApply(ctx, cbc, agentinterfaces.CallbackBeforeModelCall)
	}
	return nil
}

// AfterModelCall 模型调用后钩子（路由到 runAndApply）。
// Python: BaseSecurityRail.after_model_call(ctx) (base_security_rail.py L215-216)
func (r *BaseSecurityRail) AfterModelCall(ctx context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	if r.supportedEvents[agentinterfaces.CallbackAfterModelCall] {
		return r.runAndApply(ctx, cbc, agentinterfaces.CallbackAfterModelCall)
	}
	return nil
}

// String 返回告警级别的字符串表示
func (l SecurityAlertLevel) String() string {
	switch l {
	case SecurityAlertLevelInfo:
		return "info"
	case SecurityAlertLevelWarning:
		return "warning"
	case SecurityAlertLevelError:
		return "error"
	case SecurityAlertLevelCritical:
		return "critical"
	default:
		return fmt.Sprintf("unknown(%d)", l)
	}
}

// PopLastUserMessage 从当前 turn 移除最后一条用户消息并返回。
// Python: BaseSecurityRail._pop_last_user_message(ctx) (base_security_rail.py L545-562)
func (r *BaseSecurityRail) PopLastUserMessage(cbc *agentinterfaces.AgentCallbackContext) []llmschema.BaseMessage {
	mc := cbc.ModelContext()
	if mc == nil {
		return nil
	}
	messages, err := mc.GetMessages(0, false)
	if err != nil {
		return nil
	}
	// 反序查找最后一条 user 消息
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].GetRole() == llmschema.RoleTypeUser {
			popped := mc.PopMessages(1, false)
			return popped
		}
	}
	return nil
}

// PopMatchingMessages 移除匹配正则的消息并返回。
// Python: BaseSecurityRail._pop_matching_messages(ctx, patterns, with_history) (base_security_rail.py L567-602)
func (r *BaseSecurityRail) PopMatchingMessages(cbc *agentinterfaces.AgentCallbackContext, patterns []string, withHistory bool) []llmschema.BaseMessage {
	mc := cbc.ModelContext()
	if mc == nil {
		return nil
	}
	messages, err := mc.GetMessages(0, withHistory)
	if err != nil {
		return nil
	}

	var kept []llmschema.BaseMessage
	var popped []llmschema.BaseMessage
	for _, msg := range messages {
		content := r.ExtractMessageContent(msg)
		if content != "" && r.ContainsAnyPattern(content, patterns) {
			popped = append(popped, msg)
		} else {
			kept = append(kept, msg)
		}
	}

	if len(popped) > 0 {
		mc.SetMessages(kept, withHistory)
	}

	return popped
}

// ExtractMessageContent 从消息对象提取文本内容。
// Python: BaseSecurityRail._extract_message_content(msg) (base_security_rail.py L587-601)
func (r *BaseSecurityRail) ExtractMessageContent(msg any) string {
	if msg == nil {
		return ""
	}
	// 优先处理 BaseMessage 接口
	if bm, ok := msg.(llmschema.BaseMessage); ok {
		return bm.GetContent().Text()
	}
	switch v := msg.(type) {
	case string:
		return v
	case map[string]any:
		if content, ok := v["content"]; ok {
			return fmt.Sprintf("%v", content)
		}
		return fmt.Sprintf("%v", v)
	default:
		return fmt.Sprintf("%v", v)
	}
}

// ContainsAnyPattern 检查文本是否匹配任一正则。
// Python: BaseSecurityRail._contains_any_pattern(text, patterns) (base_security_rail.py L603-613)
func (r *BaseSecurityRail) ContainsAnyPattern(text string, patterns []string) bool {
	for _, p := range patterns {
		if matched, err := regexp.MatchString(p, text); err == nil && matched {
			return true
		}
	}
	return false
}

// SanitizeMatchingMessages 脱敏替换匹配正则的消息内容。
// Python: BaseSecurityRail._sanitize_matching_messages(ctx, patterns, replacement, with_history) (base_security_rail.py L648-689)
func (r *BaseSecurityRail) SanitizeMatchingMessages(cbc *agentinterfaces.AgentCallbackContext, patterns []string, replacement string, withHistory bool) []llmschema.BaseMessage {
	mc := cbc.ModelContext()
	if mc == nil {
		return nil
	}
	messages, err := mc.GetMessages(0, withHistory)
	if err != nil {
		return nil
	}

	var sanitized []llmschema.BaseMessage
	for _, msg := range messages {
		content := r.ExtractMessageContent(msg)
		if content != "" && r.ContainsAnyPattern(content, patterns) {
			newContent := content
			for _, p := range patterns {
				if re, err := regexp.Compile(p); err == nil {
					newContent = re.ReplaceAllString(newContent, replacement)
				}
			}
			msg.SetContent(llmschema.NewTextContent(newContent))
			sanitized = append(sanitized, msg)
		}
	}

	if len(sanitized) > 0 {
		mc.SetMessages(messages, withHistory)
	}

	return sanitized
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// isSecurityDecision 实现 SecurityDecision 接口标记
func (a *SecurityAllow) isSecurityDecision() {}

// isSecurityDecision 标记 SecurityReject 属于安全决策类型。
func (r *SecurityReject) isSecurityDecision() {}

// isSecurityDecision 标记 SecurityInterrupt 属于安全决策类型。
func (i *SecurityInterrupt) isSecurityDecision() {}

// isSecurityDecision 标记 SecurityAlert 属于安全决策类型。
func (a *SecurityAlert) isSecurityDecision() {}

// runAndApply 执行安全检查并应用决策。
// Python: BaseSecurityRail._run_and_apply(ctx, event) (base_security_rail.py L225-252)
// 1. 从 cbc 构造 SecurityCheckContext
// 2. 调用子类 runSecurityCheck → SecurityDecision
// 3. Interrupt + MODEL事件 → 自动转为 Reject（Python 在此步骤处理，而非 applySecurityDecision 中）
// 4. 调用 applySecurityDecision
func (r *BaseSecurityRail) runAndApply(
	ctx context.Context,
	cbc *agentinterfaces.AgentCallbackContext,
	event agentinterfaces.AgentCallbackEvent,
) error {
	subjectID := r.resolveSubjectID(cbc, event)
	userInput := r.getUserInput(cbc, subjectID)

	securityCtx := &SecurityCheckContext{
		CallbackCtx:       cbc,
		Event:             event,
		UserInput:         userInput,
		AutoConfirmConfig: r.getAutoConfirmConfig(cbc),
		SubjectID:         subjectID,
	}

	decision, err := r.securityCheckFn(ctx, securityCtx)
	if err != nil {
		logger.Error(logComponent).
			Str("event", string(event)).
			Err(err).
			Msg("security check execution failed")
		return err
	}

	// Python: Interrupt + MODEL事件 → 自动转为 Reject
	// (base_security_rail.py L241-249)
	if _, ok := decision.(*SecurityInterrupt); ok && modelEvents[event] {
		logger.Warn(logComponent).
			Str("event", string(event)).
			Msg("SecurityInterrupt does not support MODEL event, auto converting to Reject")
		interrupt := decision.(*SecurityInterrupt)
		msg := interrupt.Request.GetMessage()
		if msg == "" {
			msg = "安全护栏不允许中断模型事件"
		}
		decision = r.Reject(msg, nil, nil, nil)
	}

	// Python: ctx.extra["_interrupt_decision"] = decision
	cbc.SetExtra("_interrupt_decision", decision)

	return r.applySecurityDecision(ctx, securityCtx, decision)
}

// runSecurityCheck 执行安全检查（抽象，子类实现）。
// Python: BaseSecurityRail.run_security_check(security_ctx) (base_security_rail.py L218-223)
// 默认实现返回 Allow。
func (r *BaseSecurityRail) runSecurityCheck(_ context.Context, _ *SecurityCheckContext) (SecurityDecision, error) {
	// Python: raise NotImplementedError — 强制子类必须实现
	return nil, fmt.Errorf("BaseSecurityRail.runSecurityCheck 必须由子类实现")
}

// applySecurityDecision 应用安全决策。
// Python: BaseSecurityRail.apply_security_decision(security_ctx, decision) (base_security_rail.py L302-340)
// - Allow: 返回（继续执行）
// - Alert: 记录日志 + 流推送，然后继续
// - Reject: MODEL→forceFinish，BEFORE_TOOL_CALL→skipTool，AFTER_TOOL_CALL→forceFinish+toolResult
// - Interrupt: MODEL→已由 runAndApply 转为 Reject; TOOL→raiseInterrupt
func (r *BaseSecurityRail) applySecurityDecision(
	_ context.Context,
	securityCtx *SecurityCheckContext,
	decision SecurityDecision,
) error {
	switch d := decision.(type) {
	case *SecurityAllow:
		// 允许：不做任何操作
		if d.NewArgs != nil {
			if toolInputs, ok := securityCtx.CallbackCtx.Inputs().(*agentinterfaces.ToolCallInputs); ok {
				toolInputs.ToolArgs = *d.NewArgs
			}
		}
		return nil
	case *SecurityAlert:
		r.applyAlert(securityCtx, d)
		return nil
	case *SecurityReject:
		r.applyReject(securityCtx, d)
		return nil
	case *SecurityInterrupt:
		r.applyInterrupt(securityCtx, d)
		return nil
	default:
		return fmt.Errorf("未知的安全决策类型: %T", decision)
	}
}

// applyReject 拒绝分支处理。
// Python: BaseSecurityRail._apply_reject(security_ctx, decision) (base_security_rail.py L342-390)
// MODEL事件 → forceFinish; BEFORE_TOOL_CALL → skipTool; AFTER_TOOL_CALL → forceFinish + toolResult
func (r *BaseSecurityRail) applyReject(securityCtx *SecurityCheckContext, decision *SecurityReject) {
	cbc := securityCtx.CallbackCtx
	event := securityCtx.Event

	// Python: 确定 error_msg
	var errorMsg string
	if event == agentinterfaces.CallbackBeforeToolCall {
		errorMsg = decision.Message
		if errorMsg == "" {
			errorMsg = "工具执行已跳过"
		}
	} else {
		errorMsg = decision.Message
		if errorMsg == "" {
			errorMsg = "被安全护栏阻止"
		}
	}

	// MODEL 事件: forceFinish
	if modelEvents[event] {
		result := r.buildForceFinishResult(decision)
		cbc.RequestForceFinish(result)
		return
	}

	// 获取 toolCallID
	var toolCallID string
	if toolInputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs); ok {
		if toolInputs.ToolCall != nil {
			toolCallID = toolInputs.ToolCall.ID
		}
	}

	// 工具调用前：skipTool
	if event == agentinterfaces.CallbackBeforeToolCall {
		var toolMsg *llmschema.ToolMessage
		if decision.ToolMessage != nil {
			toolMsg = decision.ToolMessage
		} else {
			toolMsg = llmschema.NewToolMessage(toolCallID, errorMsg)
		}
		r.skipTool(cbc, errorMsg, toolMsg)
		return
	}

	// AFTER_TOOL_CALL: forceFinish + 设置 toolResult/toolMsg
	if event == agentinterfaces.CallbackAfterToolCall {
		if toolInputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs); ok {
			toolInputs.ToolResult = errorMsg
			toolInputs.ToolMsg = llmschema.NewToolMessage(toolCallID, errorMsg)
		}
		result := r.buildForceFinishResult(decision)
		cbc.RequestForceFinish(result)
		return
	}
}

// applyInterrupt 中断分支处理。
// Python: BaseSecurityRail._apply_interrupt(security_ctx, decision) (base_security_rail.py L392-417)
// MODEL 事件: 不应到达此处（已在 runAndApply 中转为 Reject）
// TOOL 事件: 仅在 user_input 为 nil 时 raiseInterrupt
func (r *BaseSecurityRail) applyInterrupt(securityCtx *SecurityCheckContext, decision *SecurityInterrupt) {
	cbc := securityCtx.CallbackCtx
	event := securityCtx.Event

	if modelEvents[event] {
		// Python: MODEL 事件不应到达此处
		logger.Warn(logComponent).
			Str("event", string(event)).
			Msg("SecurityInterrupt should not reach here for MODEL event")
		return
	}

	// Python: 仅在 user_input 为 nil 时 raise
	if securityCtx.UserInput == nil {
		var toolName string
		var toolCall *llmschema.ToolCall
		if toolInputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs); ok {
			toolName = toolInputs.ToolName
			toolCall = toolInputs.ToolCall
		}
		r.raiseToolInterrupt(toolName, toolCall, decision.Request)
	}
}

// applyAlert 告警分支处理。
// Python: BaseSecurityRail._apply_alert(security_ctx, decision) (base_security_rail.py L419-466)
// 记录日志 + WriteStream OutputSchema with is_security_alert=true → 继续执行
func (r *BaseSecurityRail) applyAlert(securityCtx *SecurityCheckContext, decision *SecurityAlert) {
	// Python: log_method = getattr(logger, decision.level.value, logger.warning)
	// Python: log_method("[SecurityAlert] rail=%s message=%s ...", self.__class__.__name__, ...)
	logMsg := fmt.Sprintf("[SecurityAlert] rail=%s message=%s alert_type=%s level=%s display_mode=%s",
		r.TypeName(), decision.Message, decision.AlertType, decision.Level.String(), decision.DisplayMode)

	switch decision.Level {
	case SecurityAlertLevelInfo:
		logger.Info(logComponent).Msg(logMsg)
	case SecurityAlertLevelWarning:
		logger.Warn(logComponent).Msg(logMsg)
	case SecurityAlertLevelError:
		logger.Error(logComponent).Msg(logMsg)
	case SecurityAlertLevelCritical:
		logger.Error(logComponent).Msg(logMsg)
	default:
		logger.Warn(logComponent).Msg(logMsg)
	}

	// Python: stream OutputSchema to frontend
	cbc := securityCtx.CallbackCtx
	if sess := cbc.Session(); sess != nil {
		_ = sess.WriteStream(context.Background(), map[string]any{
			"type":  "message",
			"index": 0,
			"payload": map[string]any{
				"role":    "system",
				"content": fmt.Sprintf("[%s] %s", decision.Level.String(), decision.Message),
				"metadata": map[string]any{
					"is_security_alert": true,
					"level":             decision.Level.String(),
					"alert_type":        decision.AlertType,
					"display_mode":      decision.DisplayMode,
					"rail":              r.TypeName(),
				},
			},
		})
	}
}

// buildForceFinishResult 构建 forceFinish 结果。
// Python: BaseSecurityRail._build_force_finish_result(decision) (base_security_rail.py L468-475)
func (r *BaseSecurityRail) buildForceFinishResult(decision *SecurityReject) map[string]any {
	// Python: if isinstance(decision.result, dict): return decision.result
	if decision.Result != nil {
		if m, ok := decision.Result.(map[string]any); ok {
			return m
		}
	}
	// Python: return {"output": message, "result_type": "error"}
	msg := decision.Message
	if msg == "" && decision.Result != nil {
		msg = fmt.Sprintf("%v", decision.Result)
	}
	if msg == "" {
		msg = "被安全护栏拒绝。"
	}
	return map[string]any{
		"output":      msg,
		"result_type": "error",
	}
}

// raiseToolInterrupt 抛出工具中断异常。
// Python: BaseSecurityRail._raise_tool_interrupt(tool_name, tool_call, request) (base_security_rail.py L477-486)
func (r *BaseSecurityRail) raiseToolInterrupt(
	toolName string,
	toolCall *llmschema.ToolCall,
	request saschema.InterruptRequester,
) {
	exc := &saschema.ToolInterruptException{
		Request:  request,
		ToolCall: toolCall,
	}
	panic(cb.NewAbortError(
		fmt.Sprintf("工具执行已中断: %s", toolName),
		exc,
	))
}

// skipTool 跳过工具执行。
// Python: BaseSecurityRail._skip_tool(ctx, tool_call, tool_result, tool_message) (base_security_rail.py L488-502)
func (r *BaseSecurityRail) skipTool(
	cbc *agentinterfaces.AgentCallbackContext,
	toolResult any,
	toolMessage *llmschema.ToolMessage,
) {
	cbc.SetExtra("_skip_tool", true)
	if toolInputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs); ok {
		toolInputs.ToolResult = toolResult
		toolInputs.ToolMsg = toolMessage
	}
}

// handleInterruptResume 中断恢复通用逻辑。
// Python: BaseSecurityRail._handle_interrupt_resume(security_ctx, auto_confirm_key) (base_security_rail.py L691-735)
// 返回 nil 表示首次调用（走 Interrupt），非 nil 表示恢复决策。
func (r *BaseSecurityRail) handleInterruptResume(
	securityCtx *SecurityCheckContext,
	autoConfirmKey string,
) SecurityDecision {
	// 1. 检查 auto_confirm
	if r.isAutoConfirmed(securityCtx.AutoConfirmConfig, autoConfirmKey) {
		return r.Allow(nil)
	}

	// 2. 获取 userInput
	userInput := securityCtx.UserInput
	if userInput == nil {
		return nil // 首次调用，走 Interrupt
	}

	// 3. 解析 userInput
	// Python: isinstance(user_input, dict) → .get("approved"), .get("auto_confirm")
	var approved, autoConfirm bool
	switch input := userInput.(type) {
	case map[string]any:
		approved, _ = input["approved"].(bool)
		autoConfirm, _ = input["auto_confirm"].(bool)
	default:
		// Python: hasattr(user_input, "approved")
		// 尝试通过反射访问 approved 字段（ConfirmPayload 等）
		if hasApproved, ok := tryGetApproved(userInput); ok {
			approved = hasApproved
			autoConfirm, _ = tryGetAutoConfirm(userInput)
		}
	}

	// 4. 已批准 → 允许；已批准 + 自动确认 → 存储
	if approved {
		if autoConfirm && securityCtx.CallbackCtx != nil {
			r.storeAutoConfirm(securityCtx.CallbackCtx, autoConfirmKey)
		}
		return r.Allow(nil)
	}

	// 5. 已拒绝 → 拒绝
	return r.Reject("", nil, nil, nil)
}

// isAutoConfirmed 检查 auto_confirm 配置。
// Python: BaseSecurityRail._is_auto_confirmed(auto_confirm_config, auto_confirm_key) (base_security_rail.py L504-520)
func (r *BaseSecurityRail) isAutoConfirmed(config map[string]any, key string) bool {
	if config == nil || key == "" {
		return false
	}
	val, ok := config[key]
	if !ok {
		return false
	}
	// Python: bool(auto_confirm_config.get(auto_confirm_key, False))
	return isSecurityTruthy(val)
}

// storeAutoConfirm 写入 auto_confirm 到 session 状态。
// Python: BaseSecurityRail._store_auto_confirm(ctx, auto_confirm_key) (base_security_rail.py L522-543)
func (r *BaseSecurityRail) storeAutoConfirm(cbc *agentinterfaces.AgentCallbackContext, autoConfirmKey string) {
	sess := cbc.Session()
	if sess == nil || autoConfirmKey == "" {
		return
	}

	// Python: config = ctx.session.get_state(INTERRUPT_AUTO_CONFIRM_KEY) or {}
	var config map[string]any
	if val, err := sess.GetState(state.StringKey(saschema.InterruptAutoConfirmKey)); err == nil && val != nil {
		if m, ok := val.(map[string]any); ok {
			config = m
		}
	}
	if config == nil {
		config = make(map[string]any)
	}

	config[autoConfirmKey] = true
	sess.UpdateState(map[string]any{
		saschema.InterruptAutoConfirmKey: config,
	})

	logger.Info(logComponent).
		Str("auto_confirm_key", autoConfirmKey).
		Msg("auto confirm stored")
}

// resolveSubjectID 解析 subject_id（用于中断恢复匹配）。
// Python: BaseSecurityRail._resolve_subject_id(ctx, event) (base_security_rail.py L260-269)
func (r *BaseSecurityRail) resolveSubjectID(cbc *agentinterfaces.AgentCallbackContext, event agentinterfaces.AgentCallbackEvent) string {
	if event == agentinterfaces.CallbackBeforeToolCall || event == agentinterfaces.CallbackAfterToolCall {
		if toolInputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs); ok && toolInputs.ToolCall != nil {
			return toolInputs.ToolCall.ID
		}
	}
	// Python: f"{self.__class__.__name__}:{event.value}"
	return r.TypeName() + ":" + string(event)
}

// getUserInput 从 session 获取用户输入。
// Python: BaseSecurityRail._get_user_input(ctx, subject_id) (base_security_rail.py L276-300)
func (r *BaseSecurityRail) getUserInput(cbc *agentinterfaces.AgentCallbackContext, subjectID string) any {
	rawInput, exists := cbc.GetExtra(saschema.ResumeUserInputKey)
	if !exists || rawInput == nil {
		return nil
	}

	// Python: logger.info
	logger.Info(logComponent).
		Str("subject_id", subjectID).
		Str("raw_input_type", fmt.Sprintf("%T", rawInput)).
		Msg("getting user input")

	// Python: isinstance(raw_input, InteractiveInput)
	if interactive, ok := rawInput.(*sessioninteraction.InteractiveInput); ok {
		if val, found := interactive.UserInputs[subjectID]; found {
			return val
		}
		return nil
	}

	// Python: isinstance(raw_input, dict)
	if m, ok := rawInput.(map[string]any); ok {
		if val, found := m[subjectID]; found {
			return val
		}
		return m
	}

	// Python: return raw_input
	return rawInput
}

// getAutoConfirmConfig 从 session 获取 auto_confirm 配置。
// Python: BaseSecurityRail._get_auto_confirm_config(ctx) (base_security_rail.py L254-258)
func (r *BaseSecurityRail) getAutoConfirmConfig(cbc *agentinterfaces.AgentCallbackContext) map[string]any {
	sess := cbc.Session()
	if sess == nil {
		return nil
	}
	val, err := sess.GetState(state.StringKey(saschema.InterruptAutoConfirmKey))
	if err != nil || val == nil {
		return nil
	}
	if m, ok := val.(map[string]any); ok {
		return m
	}
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// isSecurityTruthy 宽松真值判断（对齐 Python bool(val)）。
// bool → 直接判断；int/int64/float64 → 非0为true；
// string → 空字符串→false，"false"/"0"/"no"→false，其他非空字符串→true；
// 其余 → false
func isSecurityTruthy(val any) bool {
	if val == nil {
		return false
	}
	switch v := val.(type) {
	case bool:
		return v
	case int:
		return v != 0
	case int64:
		return v != 0
	case float64:
		return v != 0
	case string:
		s := strings.TrimSpace(strings.ToLower(v))
		return s != "" && s != "false" && s != "no" && s != "0"
	default:
		return false
	}
}

// tryGetApproved 尝试从任意类型获取 approved 字段（通过反射或接口断言）
func tryGetApproved(val any) (bool, bool) {
	type approver interface {
		GetApproved() bool
	}
	if a, ok := val.(approver); ok {
		return a.GetApproved(), true
	}
	return false, false
}

// tryGetAutoConfirm 尝试从任意类型获取 auto_confirm 字段
func tryGetAutoConfirm(val any) (bool, bool) {
	type autoConfirmer interface {
		GetAutoConfirm() bool
	}
	if a, ok := val.(autoConfirmer); ok {
		return a.GetAutoConfirm(), true
	}
	return false, false
}
