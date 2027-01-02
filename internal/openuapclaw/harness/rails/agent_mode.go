package rails

import (
	"context"
	"fmt"
	hprompts "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/prompts"
	"os"
	"regexp"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	cschema "github.com/uapclaw/uapclaw-go/internal/common/schema"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner"
	cb "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	saprompt "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/prompts"
	hinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/prompts/sections"
	hschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/tools/agent_mode"
)

// ──────────────────────────── 结构体 ────────────────────────────

// AgentModeRail 三层防御式 plan 模式约束 Rail。
// 职责：
//  1. Init：注册 switch_mode / enter_plan_mode / exit_plan_mode 工具
//  2. BeforeModelCall：注入 MODE_INSTRUCTIONS 提示词节 + 过滤隐藏工具
//  3. BeforeToolCall：三段式拦截（enter/exit 验证、非 plan 放行、plan 白名单+路径校验）
//  4. AfterToolCall：enter_plan_mode 成功→注册 task_tool，exit_plan_mode 成功→注销 task_tool
//
// 优先级 85 确保 TaskPlanningRail(90)/SubagentRail(95) 先运行，
// 本 Rail 后运行可以移除它们注入的节。
// Python: AgentModeRail (openjiuwen/harness/rails/agent_mode_rail.py)
type AgentModeRail struct {
	DeepAgentRail
	// allowedTools plan 模式允许的工具名称集合
	allowedTools map[string]struct{}
	// ownsTaskTool 是否持有 task_tool
	ownsTaskTool bool
	// taskTools 持有的 task_tool 列表
	taskTools []tool.Tool
	// ownedTaskToolNames 已持有的 task_tool 名称集合
	ownedTaskToolNames map[string]struct{}
	// tools 注册的 3 个模式切换工具
	tools []tool.Tool
	// systemPromptBuilder 系统提示词构建器
	systemPromptBuilder saprompt.SystemPromptBuilderInterface
	// agent DeepAgent 实例引用
	agent hinterfaces.DeepAgentInterface
	// language 语言
	language string
	// agentID Agent 标识
	agentID string
	// attachmentManager 会话级动态提示词管理器（Init 时取一次）
	// Python: self.attachment_manager（agent_mode_rail.py:163/173）
	attachmentManager *hprompts.Manager
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// agentModeRailPriority AgentModeRail 优先级
	// Python: AgentModeRail.priority = 85
	agentModeRailPriority = 85

	// extraSkipToolKey extra 字典中跳过工具的键名
	extraSkipToolKey = "_skip_tool"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// _ 编译时验证 AgentModeRail 满足 AgentRail 接口
var _ agentinterfaces.AgentRail = (*AgentModeRail)(nil)

// todoToolNames todo 工具名称集合
// Python: L48: _TODO_TOOL_NAMES = {"todo_create", "todo_list", "todo_modify"}
// （只读的 todo_get 不隐藏：Python 集合里没有它，M-16）
var todoToolNames = map[string]struct{}{
	"todo_create": {}, "todo_list": {}, "todo_modify": {},
}

// sessionToolNames session 工具名称集合
// Python: L45: _SESSION_TOOL_NAMES
var sessionToolNames = map[string]struct{}{
	"sessions_list": {}, "sessions_cancel": {}, "sessions_spawn": {},
}

// hiddenInPlan plan 模式下隐藏的工具名称集合
// Python: L46: _HIDDEN_IN_PLAN = _TODO_TOOL_NAMES | _SESSION_TOOL_NAMES
var hiddenInPlan map[string]struct{}

// hiddenInNormal 普通模式下隐藏的工具名称集合
// Python: L47: _HIDDEN_IN_NORMAL
var hiddenInNormal = map[string]struct{}{
	"enter_plan_mode": {}, "exit_plan_mode": {},
}

// planFileWriteTools plan 文件写入工具名称集合
// Python: L49: _PLAN_FILE_WRITE_TOOLS
var planFileWriteTools = map[string]struct{}{
	"write_file": {}, "edit_file": {},
}

// gitWriteRE 匹配 git 写操作的编译正则表达式
// Python: L53-56: _GIT_WRITE_RE
//
//nolint:lll
var gitWriteRE = regexp.MustCompile(
	`\bgit\s+(add|commit|push|pull|reset\s+--hard|checkout\s+--\.|clean\s+-[a-zA-Z]*f|` +
		`stash\s+(drop|clear)|branch\s+-D|merge|tag|amend|rebase)\b`)

// defaultPlanModeAllowedTools plan 模式默认允许的工具名称集合
// Python: L58-71: DEFAULT_PLAN_MODE_ALLOWED_TOOLS
var defaultPlanModeAllowedTools = map[string]struct{}{
	"switch_mode": {}, "enter_plan_mode": {}, "exit_plan_mode": {},
	"ask_user": {}, "task_tool": {},
	"subagent_spawn": {}, "subagent_wait": {}, "subagent_list": {},
	"subagent_send_input": {}, "subagent_close": {}, "subagent_resume": {},
	"read_file": {}, "grep": {},
	"list_files": {}, "glob": {}, "bash": {}, "write_file": {}, "edit_file": {},
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewAgentModeRail 创建 AgentModeRail 实例。
// allowedTools 为 nil 时使用 defaultPlanModeAllowedTools。
// Python: AgentModeRail.__init__(allowed_tools)
func NewAgentModeRail(allowedTools []string) *AgentModeRail {
	r := &AgentModeRail{
		DeepAgentRail:      *NewDeepAgentRail(),
		allowedTools:       make(map[string]struct{}),
		ownedTaskToolNames: make(map[string]struct{}),
	}

	if allowedTools == nil {
		r.allowedTools = make(map[string]struct{}, len(defaultPlanModeAllowedTools))
		for k := range defaultPlanModeAllowedTools {
			r.allowedTools[k] = struct{}{}
		}
	} else {
		for _, name := range allowedTools {
			r.allowedTools[name] = struct{}{}
		}
	}

	r.WithPriority(agentModeRailPriority)
	// 由受信任构造函数创建，供权限审查层的 Code 控制路由校验。
	// 与 NewProgressiveToolRail 同一设计（已知偏差 V-4）。
	r.MarkTrusted()
	return r
}

// Init 注册 switch_mode / enter_plan_mode / exit_plan_mode 工具。
// Python: AgentModeRail.init() L105-124
func (r *AgentModeRail) Init(_ context.Context, agent agentinterfaces.BaseAgent) error {
	// Python: L111: self._agent = agent
	deepAgent, ok := agent.(hinterfaces.DeepAgentInterface)
	if !ok {
		logger.Warn(logComponent).
			Str("event_type", "agent_mode_rail_init_skip").
			Str("agent_type", fmt.Sprintf("%T", agent)).
			Msg("agent does not implement DeepAgentInterface, skipping initialization")
		return nil
	}
	r.agent = deepAgent

	// Python: L112-113: system_prompt_builder 和 language
	sb := agent.SystemPromptBuilder()
	r.systemPromptBuilder = sb
	if sb != nil {
		r.language = sb.Language()
	} else {
		r.language = "cn"
	}

	// Python: L102: agent_id
	if card := agent.Card(); card != nil {
		r.agentID = card.ID
	}

	// Python: L163/173: self.attachment_manager = getattr(agent, "prompt_attachment_manager", None)
	r.attachmentManager = hprompts.ManagerFor(agent)

	// Python: L115-119: 创建 3 个模式切换工具
	r.tools = []tool.Tool{
		agent_mode.NewSwitchModeTool(deepAgent, r.language, r.agentID),
		agent_mode.NewEnterPlanModeTool(deepAgent, r.language, r.agentID),
		agent_mode.NewExitPlanModeTool(deepAgent, r.language, r.agentID),
	}

	// 通知权限层登记这三个工具的具体类型（偏差 V-18 的装配期登记）
	notifyToolInstances(r.tools...)

	// Python: AgentModeRail.init 走 add_ability
	am := agent.AbilityManager()
	for _, t := range r.tools {
		if am != nil {
			am.AddAbility(t.Card(), t)
		} else if rm := runner.GetResourceMgr(); rm != nil {
			_ = rm.AddTool(t)
		}
	}

	logger.Info(logComponent).
		Str("event_type", "agent_mode_rail_init").
		Msg("AgentModeRail registered enter/exit plan mode tools")

	return nil
}

// Uninit 移除本 Rail 注册的所有工具。
// Python: AgentModeRail.uninit() L132-150
func (r *AgentModeRail) Uninit(agent agentinterfaces.BaseAgent) error {
	am := agent.AbilityManager()

	// Python: L138-145: 移除 3 个模式切换工具
	for _, t := range r.tools {
		func(t tool.Tool) {
			defer func() {
				if rec := recover(); rec != nil {
					logger.Warn(logComponent).
						Str("event_type", "agent_mode_rail_uninit").
						Str("tool_name", t.Card().Name).
						Msgf("failed to remove tool: %v", rec)
				}
			}()
			if am != nil {
				am.RemoveAbility(t.Card().Name)
			}
		}(t)
	}
	r.tools = nil

	// Python: L148-149: 如果持有 task_tool 则注销
	if r.ownsTaskTool && len(r.taskTools) > 0 {
		r.unregisterTaskTool(agent)
	}

	logger.Info(logComponent).
		Str("event_type", "agent_mode_rail_uninit").
		Msg("AgentModeRail unregistered")

	return nil
}

// BeforeModelCall 注入 MODE_INSTRUCTIONS 并在 plan 模式下过滤隐藏工具。
// Python: AgentModeRail.before_model_call() L151-196
func (r *AgentModeRail) BeforeModelCall(_ context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	agent := r.agent
	sess := cbc.Session()
	planState := agent.LoadState(sess).PlanMode

	if planState.Mode != hschema.AgentModePlan.String() {
		// 非 plan 模式
		// Python: L313/L368-370: 移除 system 节在 session 判空之前，顺序不可换
		if r.systemPromptBuilder != nil {
			r.systemPromptBuilder.RemoveSection(sections.SectionModeInstructions)
		}
		// Python: L314: 有管理器时清空附件（产生移除 delta），无管理器不回落
		if r.attachmentManager != nil {
			if _, err := r.attachmentManager.BindContext(cbc).ClearSection(sections.SectionModeInstructions); err != nil {
				logger.Warn(logComponent).
					Str("event_type", "agent_mode_attachment").
					Err(err).
					Msg("skip clearing mode_instructions attachment")
			}
		}

		// Python: L163: 同步 task_tool 可见性
		r.syncTaskToolForModelToolInputs(cbc)

		// Python: L164-168: 过滤 hiddenInNormal 工具
		r.filterHiddenTools(cbc, hiddenInNormal)

		return nil
	}

	// plan 模式
	// Python: L172-174: 获取 plan 文件路径和存在状态
	planFilePath := agent.GetPlanFilePath(sess)
	planExists := false
	if planFilePath != "" {
		if _, err := os.Stat(planFilePath); err == nil {
			planExists = true
		}
	}

	// Python: L176-182: 构建 plan 模式提示词节
	section := sections.BuildPlanModeSection(planFilePath, planExists, r.language)

	// Python: L405: 追加前先移除旧节，避免 system 与附件并存
	if r.systemPromptBuilder != nil {
		r.systemPromptBuilder.RemoveSection(sections.SectionModeInstructions)
	}
	// Python: L407-429: 有管理器投递为历史附件，无管理器或投递失败回落 section
	if r.attachmentManager == nil {
		if r.systemPromptBuilder != nil {
			r.systemPromptBuilder.AddSection(section)
		}
	} else if _, err := r.attachmentManager.BindContext(cbc).AddFromPromptSection(
		&section, hprompts.AttachmentRuntime, "agent_core.agent_mode_rail", r.language,
		hprompts.WithAttachmentContentKind("text/markdown"),
	); err != nil {
		logger.Warn(logComponent).
			Str("event_type", "agent_mode_attachment").
			Err(err).
			Msg("skip mode_instructions attachment, fallback to section")
		if r.systemPromptBuilder != nil {
			r.systemPromptBuilder.AddSection(section)
		}
	}

	// Python: L186-187: 移除 Todo 和 SessionTools 节
	if r.systemPromptBuilder != nil {
		r.systemPromptBuilder.RemoveSection(sections.SectionTodo)
		r.systemPromptBuilder.RemoveSection(sections.SectionSessionTools)
	}

	// Python: L190-194: 过滤 hiddenInPlan 工具
	r.filterHiddenTools(cbc, hiddenInPlan)

	// Python: L196: 同步 task_tool 可见性
	r.syncTaskToolForModelToolInputs(cbc)

	return nil
}

// BeforeToolCall 三段式工具调用拦截，执行 plan 模式约束。
// 三段：
//  1. enter/exit_plan_mode → 验证模式后放行
//  2. 非 plan 模式 → 无条件放行
//  3. plan 模式 → 白名单 + 路径校验 + 硬性隐藏
//
// Python: AgentModeRail.before_tool_call() L232-329
func (r *AgentModeRail) BeforeToolCall(_ context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	inputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs)
	if !ok || inputs == nil {
		return nil
	}
	toolName := inputs.ToolName

	// ─── 段 1: enter/exit_plan_mode — 模式校验 + 放行 ───
	// Python: L250-255
	if toolName == "enter_plan_mode" {
		r.handleEnter(cbc)
		return nil
	}
	if toolName == "exit_plan_mode" {
		r.handleExit(cbc)
		return nil
	}

	// ─── 段 2: 非 plan 模式 → 无条件放行 ───
	// Python: L260-262
	agent := r.agent
	sess := cbc.Session()
	planState := agent.LoadState(sess).PlanMode
	if planState.Mode != hschema.AgentModePlan.String() {
		return nil
	}

	// ─── 段 3: plan 模式 → 白名单 + 路径校验 + 硬性隐藏 ───

	// Python: L267-268: 已被跳过则放行
	if skipVal, exists := cbc.GetExtra(extraSkipToolKey); exists && skipVal == true {
		return nil
	}

	// 3a. 硬性屏蔽 todo/session 工具
	// Python: L270-279
	if _, hidden := hiddenInPlan[toolName]; hidden {
		var msg string
		if r.languageIsCN() {
			msg = fmt.Sprintf("[AgentModeRail] 工具「%s」在 plan 模式下已隐藏。", toolName)
		} else {
			msg = fmt.Sprintf("[AgentModeRail] Tool '%s' is hidden in plan mode.", toolName)
		}
		r.rejectTool(cbc, msg)
		return nil
	}

	// 3b. 不在白名单 → 拒绝
	// Python: L282-293
	if len(r.allowedTools) > 0 {
		if _, allowed := r.allowedTools[toolName]; !allowed {
			logger.Info(logComponent).
				Str("event_type", "reject_tool_not_in_allowed").
				Str("tool_name", toolName).
				Msg("tool call rejected: not in allowed tool list")
			var msg string
			if r.languageIsCN() {
				msg = fmt.Sprintf("[AgentModeRail] 工具「%s」不在 plan 模式允许列表中。", toolName)
			} else {
				msg = fmt.Sprintf("[AgentModeRail] Tool '%s' is not available in plan mode.", toolName)
			}
			r.rejectTool(cbc, msg)
			return nil
		}
	}

	// 3c. bash → 阻止 git 写操作
	// Python: L296-310
	if toolName == "bash" {
		command := r.extractBashCommand(cbc)
		if gitWriteRE.MatchString(command) {
			logger.Info(logComponent).
				Str("event_type", "reject_bash_git_write").
				Str("command", command).
				Msg("bash call rejected: git write operations forbidden in plan mode")
			var msg string
			if r.languageIsCN() {
				msg = fmt.Sprintf("[AgentModeRail] plan 模式下禁止执行 git 写操作（%q）。", command)
			} else {
				msg = fmt.Sprintf("[AgentModeRail] Git write operations are blocked in plan mode (%q).", command)
			}
			r.rejectTool(cbc, msg)
			return nil
		}
	}

	// 3d. write_file / edit_file → 仅允许目标为 plan 文件
	// Python: L313-329
	if _, isWriteTool := planFileWriteTools[toolName]; isWriteTool {
		filePath := r.extractFilePath(cbc)
		planPath := agent.GetPlanFilePath(sess)
		if !r.isPlanFile(filePath, planPath) {
			logger.Info(logComponent).
				Str("event_type", "reject_tool_not_plan_file").
				Str("tool_name", toolName).
				Str("file_path", filePath).
				Str("plan_path", planPath).
				Msg("tool call rejected: not in plan file")
			var msg string
			if r.languageIsCN() {
				msg = fmt.Sprintf("[AgentModeRail] 「%s」仅能用于计划文件（%s）。", toolName, planPath)
			} else {
				msg = fmt.Sprintf("[AgentModeRail] '%s' can only target the plan file (%s).", toolName, planPath)
			}
			r.rejectTool(cbc, msg)
			return nil
		}
	}

	return nil
}

// AfterToolCall enter_plan_mode 成功时注册 task_tool，exit_plan_mode 成功时注销。
// Python: AgentModeRail.after_tool_call() L331-344
func (r *AgentModeRail) AfterToolCall(_ context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	inputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs)
	if !ok || inputs == nil {
		return nil
	}
	toolName := inputs.ToolName

	// Python: L340-341
	if toolName == "enter_plan_mode" {
		if skipVal, exists := cbc.GetExtra(extraSkipToolKey); !exists || skipVal != true {
			r.registerTaskTool(cbc.Agent())
		}
	}

	// Python: L343-344
	if toolName == "exit_plan_mode" {
		if skipVal, exists := cbc.GetExtra(extraSkipToolKey); !exists || skipVal != true {
			r.unregisterTaskTool(cbc.Agent())
		}
	}

	return nil
}

// GetCallbacks 覆盖基类回调映射，增加 BeforeModelCall + BeforeToolCall + AfterToolCall。
// Python: AgentModeRail 隐式覆盖 before_model_call/before_tool_call/after_tool_call
func (r *AgentModeRail) GetCallbacks() map[agentinterfaces.AgentCallbackEvent]cb.PerAgentCallbackFunc {
	callbacks := r.DeepAgentRail.GetCallbacks()

	callbacks[agentinterfaces.CallbackBeforeModelCall] = func(ctx context.Context, railCtx any) error {
		return r.BeforeModelCall(ctx, railCtx.(*agentinterfaces.AgentCallbackContext))
	}
	callbacks[agentinterfaces.CallbackBeforeToolCall] = func(ctx context.Context, railCtx any) error {
		return r.BeforeToolCall(ctx, railCtx.(*agentinterfaces.AgentCallbackContext))
	}
	callbacks[agentinterfaces.CallbackAfterToolCall] = func(ctx context.Context, railCtx any) error {
		return r.AfterToolCall(ctx, railCtx.(*agentinterfaces.AgentCallbackContext))
	}

	return callbacks
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// init 装配：构建 hiddenInPlan = todoToolNames ∪ sessionToolNames。
func init() {
	// 构建 hiddenInPlan = todoToolNames ∪ sessionToolNames。
	// Python: _HIDDEN_IN_PLAN。todo 节同步被 plan 分支移除——规划阶段不引导
	// 建待办（任务栏数据来源为 todo.json 既有任务），2026-11-03 与产品确认。
	hiddenInPlan = make(map[string]struct{}, len(todoToolNames)+len(sessionToolNames))
	for k := range todoToolNames {
		hiddenInPlan[k] = struct{}{}
	}
	for k := range sessionToolNames {
		hiddenInPlan[k] = struct{}{}
	}
}

// rejectTool 轻量级工具拒绝——设置 _skip_tool 并注入错误结果。
// Python: AgentModeRail._reject_tool() L476-488
func (r *AgentModeRail) rejectTool(cbc *agentinterfaces.AgentCallbackContext, errorMsg string) {
	inputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs)
	if !ok || inputs == nil {
		// Python: Python 不检查 inputs 类型，直接设置所有字段
		// Go 类型系统中 inputs 可能不是 ToolCallInputs，设置 skip 标记并记录警告
		cbc.SetExtra(extraSkipToolKey, true)
		logger.Warn(logComponent).
			Str("event_type", "agent_mode_reject_tool_type_mismatch").
			Str("error_msg", errorMsg).
			Msg("inputs type mismatch, cannot fully reject tool (only setting skip flag)")
		return
	}

	toolCallID := ""
	if inputs.ToolCall != nil {
		toolCallID = inputs.ToolCall.ID
	}

	msg := llmschema.NewToolMessage(toolCallID, errorMsg)
	cbc.SetExtra(extraSkipToolKey, true)
	inputs.ToolResult = map[string]any{"error": errorMsg}
	inputs.ToolMsg = msg
}

// handleEnter 验证 enter_plan_mode 的模式前提。
// Python: AgentModeRail._handle_enter() L434-457
func (r *AgentModeRail) handleEnter(cbc *agentinterfaces.AgentCallbackContext) {
	agent := r.agent
	sess := cbc.Session()
	planState := agent.LoadState(sess).PlanMode

	// Python: L445-446: 不在 plan 模式则拒绝
	if planState.Mode != hschema.AgentModePlan.String() {
		logger.Info(logComponent).
			Str("event_type", "reject_enter_not_plan_mode").
			Msg("tool entry rejected: not in plan mode")
		var msg string
		if r.languageIsCN() {
			msg = "[AgentModeRail] enter_plan_mode 只能在 plan 模式下被调用。请调用 switch_mode 工具切换到 plan 模式。"
		} else {
			msg = "[AgentModeRail] enter_plan_mode can only be called in plan mode. Use the switch_mode tool to switch to plan mode."
		}
		r.rejectTool(cbc, msg)
	}
}

// handleExit 验证 exit_plan_mode 的模式前提。
// Python: AgentModeRail._handle_exit() L459-474
func (r *AgentModeRail) handleExit(cbc *agentinterfaces.AgentCallbackContext) {
	agent := r.agent
	sess := cbc.Session()
	planState := agent.LoadState(sess).PlanMode

	// Python: L469-470: 不在 plan 模式则拒绝
	if planState.Mode != hschema.AgentModePlan.String() {
		var msg string
		if r.languageIsCN() {
			msg = "[AgentModeRail] exit_plan_mode 只能在 plan 模式下被调用。"
		} else {
			msg = "[AgentModeRail] exit_plan_mode can only be called in plan mode."
		}
		r.rejectTool(cbc, msg)
	}
}

// isPlanFile 检查给定文件路径是否解析到 plan 文件。
// Python: AgentModeRail._is_plan_file() L490-506
func (r *AgentModeRail) isPlanFile(filePath, planPath string) bool {
	if planPath == "" || filePath == "" {
		return false
	}
	// Python: L503-505: Path(file_path).resolve() == Path(plan_path).resolve()
	// resolve 语义统一走公共助手（Abs + 软链解析，允许目标不存在）
	return pathutil.ResolveSymlinksLenient(filePath) == pathutil.ResolveSymlinksLenient(planPath)
}

// extractFilePath 从 ToolCallInputs.ToolArgs 中提取 file_path 参数。
// Python: AgentModeRail._extract_file_path() L508-523
func (r *AgentModeRail) extractFilePath(cbc *agentinterfaces.AgentCallbackContext) string {
	inputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs)
	if !ok || inputs == nil {
		return ""
	}
	args := inputs.ToolArgs
	if args == nil {
		return ""
	}
	fp, _ := args["file_path"].(string)
	return fp
}

// extractBashCommand 从 ToolCallInputs.ToolArgs 中提取 command 参数。
// Python: AgentModeRail._extract_bash_command() L525-548
func (r *AgentModeRail) extractBashCommand(cbc *agentinterfaces.AgentCallbackContext) string {
	inputs, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs)
	if !ok || inputs == nil {
		return ""
	}
	args := inputs.ToolArgs
	if args == nil {
		return ""
	}
	cmd, _ := args["command"].(string)
	return cmd
}

// subagentRuntimeEnabled 判断 agent 是否启用常驻子代理 runtime。
// Python: AgentModeRail._subagent_runtime_enabled(agent) L641-643
func (r *AgentModeRail) subagentRuntimeEnabled(agent agentinterfaces.BaseAgent) bool {
	deepAgent, ok := agent.(hinterfaces.DeepAgentInterface)
	if !ok {
		return false
	}
	deepConfig := deepAgent.DeepConfig()
	if deepConfig == nil {
		return false
	}
	return deepConfig.EnableSubagentRuntime
}

// registerTaskTool 在 enter_plan_mode 成功后注册 task_tool。
// Python: AgentModeRail._register_task_tool() L645-671
func (r *AgentModeRail) registerTaskTool(agent agentinterfaces.BaseAgent) {
	// Python: L651-655: 常驻 runtime 启用时不动态注册 task_tool
	if r.subagentRuntimeEnabled(agent) {
		logger.Info(logComponent).
			Str("event_type", "agent_mode_skip_task_tool_runtime").
			Msg("[AgentModeRail] subagent runtime enabled, skip dynamic task_tool register")
		return
	}
	if r.ownsTaskTool {
		return
	}

	existing := r.isTaskToolRegistered()
	if existing {
		logger.Info(logComponent).
			Str("event_type", "agent_mode_task_tool_exists").
			Msg("task tool already registered, skipping")
		return
	}

	// Python: L370-371: 无 subagents 则跳过
	deepAgent, ok := agent.(hinterfaces.DeepAgentInterface)
	if !ok || deepAgent.DeepConfig() == nil || len(deepAgent.DeepConfig().Subagents) == 0 {
		return
	}

	// Python: L373-378: 构建 available_agents 并创建 task_tool
	availableAgents := r.buildAvailableAgents(deepAgent.DeepConfig().Subagents)

	// Python: create_task_tool(parent_agent, available_agents, language)
	taskTools := agent_mode.CreateTaskTool(deepAgent, availableAgents, r.language, nil)
	if len(taskTools) == 0 {
		return
	}

	r.taskTools = taskTools
	r.ownedTaskToolNames = make(map[string]struct{}, len(taskTools))
	for _, t := range taskTools {
		r.ownedTaskToolNames[t.Card().Name] = struct{}{}
	}

	// Python: L383-385: 统一走 add_ability
	am := agent.AbilityManager()
	for _, t := range taskTools {
		if am != nil {
			am.AddAbility(t.Card(), t)
		} else if rm := runner.GetResourceMgr(); rm != nil {
			_ = rm.AddTool(t)
		}
	}

	r.ownsTaskTool = true

	logger.Info(logComponent).
		Str("event_type", "agent_mode_register_task_tool").
		Msg("AgentModeRail registered task_tool for plan mode")
}

// unregisterTaskTool 注销本 Rail 持有的 task_tool。
// Python: AgentModeRail._unregister_task_tool() L389-408
func (r *AgentModeRail) unregisterTaskTool(agent agentinterfaces.BaseAgent) {
	if !r.ownsTaskTool || len(r.taskTools) == 0 {
		logger.Info(logComponent).
			Str("event_type", "agent_mode_no_task_tool_to_unregister").
			Msg("no registered task tool, skipping unregistration")
		return
	}

	am := agent.AbilityManager()

	for _, t := range r.taskTools {
		func(t tool.Tool) {
			defer func() {
				if rec := recover(); rec != nil {
					logger.Warn(logComponent).
						Str("event_type", "agent_mode_unregister_task_tool_failed").
						Str("tool_name", t.Card().Name).
						Msgf("failed to unregister task_tool: %v", rec)
				}
			}()
			if am != nil {
				am.RemoveAbility(t.Card().Name)
			}
			logger.Info(logComponent).
				Str("event_type", "agent_mode_unregistered_task_tool").
				Str("tool_name", t.Card().Name).
				Msg("AgentModeRail unregistered plan-mode task_tool")
		}(t)
	}

	r.taskTools = nil
	r.ownsTaskTool = false
}

// isTaskToolRegistered 检查 task_tool 是否已在 AbilityManager 中注册。
// Python: AgentModeRail._is_task_tool_registered() L346-356
func (r *AgentModeRail) isTaskToolRegistered() bool {
	// Python: L348-356: Runner.resource_mgr.get_tool() → 查找 "task_tool"
	if r.ownsTaskTool {
		return true
	}
	// Python: Runner.resource_mgr.get_tool()
	// 通过 ResourceMgr 查找，与 Python 的查找路径一致
	rm := runner.GetResourceMgr()
	if rm == nil {
		return false
	}
	tools, err := rm.GetTool([]string{"task_tool"})
	if err != nil {
		return false
	}
	return len(tools) > 0
}

// syncTaskToolForModelToolInputs 同步 task_tool 在 model 可见工具列表中的可见性。
// 在 react-agent 流程中 ctx.inputs.tools 可能跨 turn 复用，
// 此方法保持 task_tool 与当前注册状态一致：
//   - 持有+已注册 → 确保存在
//   - 未持有 → 确保不存在
//
// Python: AgentModeRail._sync_task_tool_for_model_tool_inputs() L198-230
func (r *AgentModeRail) syncTaskToolForModelToolInputs(cbc *agentinterfaces.AgentCallbackContext) {
	inputs, ok := cbc.Inputs().(*agentinterfaces.ModelCallInputs)
	if !ok || inputs == nil {
		return
	}
	if inputs.Tools == nil {
		return
	}

	// Python: L211-219: 持有 task_tool → 确保在 tools 列表中
	if r.ownsTaskTool && len(r.taskTools) > 0 {
		existingNames := make(map[string]struct{}, len(inputs.Tools))
		for _, t := range inputs.Tools {
			name := t.GetName()
			if name != "" {
				existingNames[name] = struct{}{}
			}
		}
		for _, t := range r.taskTools {
			if _, exists := existingNames[t.Card().Name]; !exists {
				inputs.Tools = append(inputs.Tools, t.Card().ToolInfo())
			}
		}
		return
	}

	// Python: L223-228: 未持有 → 从 tools 列表中移除已知的 task_tool 名称
	if !r.ownsTaskTool && len(r.ownedTaskToolNames) > 0 {
		var filtered []cschema.ToolInfoInterface
		for _, t := range inputs.Tools {
			if _, shouldRemove := r.ownedTaskToolNames[t.GetName()]; !shouldRemove {
				filtered = append(filtered, t)
			}
		}
		inputs.Tools = filtered
		// 清空已记录的名称，避免重复过滤
		r.ownedTaskToolNames = make(map[string]struct{})
	}
}

// buildAvailableAgents 构建格式化的子 Agent 描述。
// Python: AgentModeRail._build_available_agents() L410-432
func (r *AgentModeRail) buildAvailableAgents(subagents []hschema.SubagentSpec) string {
	var lines []string
	for _, spec := range subagents {
		// Python: L424: isinstance(spec, SubAgentConfig)
		if saConfig, ok := spec.(*hschema.SubAgentConfig); ok && saConfig != nil {
			// Python: L425-426: spec.agent_card.name / spec.agent_card.description
			// Python 不防御 nil agent_card，Go 需防御
			name := "general-purpose"
			desc := "DeepAgent instance"
			if saConfig.AgentCard != nil {
				name = saConfig.AgentCard.Name
				desc = saConfig.AgentCard.Description
			}
			lines = append(lines, fmt.Sprintf("%q: %s", name, desc))
		} else {
			// Python: L427-430: getattr(spec, "card", None) → getattr(card, "name", None) or "general-purpose"
			name := "general-purpose"
			desc := "DeepAgent instance"
			if baseAgent, ok := spec.(agentinterfaces.BaseAgent); ok {
				if card := baseAgent.Card(); card != nil {
					if card.Name != "" {
						name = card.Name
					}
					if card.Description != "" {
						desc = card.Description
					}
				}
			}
			if name == "general-purpose" {
				// 尝试 SpecName 作为 fallback
				if specName := spec.SpecName(); specName != "" {
					name = specName
				}
			}
			lines = append(lines, fmt.Sprintf("%q: %s", name, desc))
		}
	}
	if len(lines) == 0 {
		return ""
	}
	result := ""
	for i, line := range lines {
		if i > 0 {
			result += "\n"
		}
		result += line
	}
	return result
}

// languageIsCN 检查当前语言是否为中文。
// Python: AgentModeRail._language_is_cn() L126-130
func (r *AgentModeRail) languageIsCN() bool {
	if r.systemPromptBuilder == nil {
		return true
	}
	return r.systemPromptBuilder.Language() == "cn"
}

// filterHiddenTools 从 ModelCallInputs.Tools 中过滤掉指定名称集合的工具。
func (r *AgentModeRail) filterHiddenTools(cbc *agentinterfaces.AgentCallbackContext, hiddenNames map[string]struct{}) {
	inputs, ok := cbc.Inputs().(*agentinterfaces.ModelCallInputs)
	if !ok || inputs == nil || inputs.Tools == nil {
		return
	}
	var filtered []cschema.ToolInfoInterface
	for _, t := range inputs.Tools {
		if _, hidden := hiddenNames[t.GetName()]; !hidden {
			filtered = append(filtered, t)
		}
	}
	inputs.Tools = filtered
}
