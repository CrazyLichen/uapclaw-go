package subagent

import (
	"context"
	"fmt"
	"strings"
	"unicode"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner"
	cb "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	saprompt "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/prompts"
	hinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/interfaces"
	hsections "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/prompts/sections"
	hptoolegistry "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/prompts/tools"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails"
	hschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/schema"
	hsubagent "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/tools/subagent"
)

// ──────────────────────────── 结构体 ────────────────────────────

// TaskPromptExtension 同步 task_tool 提示段扩展回调。
// Python: TaskPromptExtension = Callable[[AgentCallbackContext, str], Optional[str]]
type TaskPromptExtension func(cbc *agentinterfaces.AgentCallbackContext, language string) string

// SubagentRail 子代理委派 Rail。
// 注册 TaskTool（同步）或 SessionTools（异步）到 Agent，
// 并在每轮模型调用前注入对应的 prompt section。
// Python: SubagentRail (openjiuwen/harness/rails/subagent/subagent_rail.py)
type SubagentRail struct {
	rails.DeepAgentRail
	// enableAsyncSubagent 是否启用异步子代理
	enableAsyncSubagent bool
	// enableSubagentRuntime 是否启用常驻子代理 runtime（优先级高于 async）
	enableSubagentRuntime bool
	// taskPromptExtension task_tool 提示段扩展回调
	taskPromptExtension TaskPromptExtension
	// synchronousSubagentTypes runtime 模式下保留在同步 task_tool 的子代理名集合
	synchronousSubagentTypes map[string]struct{}
	// tools 已注册的工具实例
	tools []tool.Tool
	// toolkit 异步模式的会话任务注册表（仅 async 分支使用）
	// Python: self._toolkit = None  # only used in async branch
	toolkit *hsubagent.SessionToolkit
	// promptBuilder 系统提示词构建器引用
	promptBuilder saprompt.SystemPromptBuilderInterface
}

// sessionToolkitSetter 设置会话工具包的本地等价接口。
// DeepAgentInterface 无法直接声明 SetSessionToolkit(*SessionToolkit)——
// interfaces ← hsubagent 存在依赖方向（session_tools.go 使用 interfaces.DeepAgentInterface），
// 反向导入会形成循环依赖，故在此处用结构化接口断言等价访问。
// *harness.DeepAgent 通过具体方法签名自动满足本接口。
type sessionToolkitSetter interface {
	SetSessionToolkit(toolkit *hsubagent.SessionToolkit)
}

// allowedSubagentTypesSetter 限制工具可派生子代理类型的本地等价接口。
// TaskTool / SubagentSpawnTool / SessionsSpawnTool 均实现该签名。
type allowedSubagentTypesSetter interface {
	SetAllowedSubagentTypes(allowedSubagentTypes []string)
}

// deepAgentToolLister DeepAgent 实例读取已注册工具的本地等价接口（M-06）。
// 与 sessionToolkitSetter 同因：rail 无法 import harness 主包
// （harness/factory.go → rails/subagent 已存在，反向导入成环），
// 用结构化接口断言等价访问。*harness.DeepAgent 通过具体方法签名自动满足。
// Python: getattr(spec, "ability_manager", None) 的等价物。
type deepAgentToolLister interface {
	AbilityManager() agentinterfaces.AbilityManagerInterface
}

// ──────────────────────────── 枚举 ────────────────────────────
// SubagentRailOption 配置选项函数
type SubagentRailOption func(*SubagentRail)

// ──────────────────────────── 常量 ────────────────────────────
const (
	// subagentRailPriority SubagentRail 优先级
	// Python: SubagentRail.priority = 95
	subagentRailPriority = 95
)

const logComponent = logger.ComponentAgentCore

// ──────────────────────────── 全局变量 ────────────────────────────
// knownAgentTools 已知代理工具映射
// Python: SubagentRail._KNOWN_AGENT_TOOLS
var knownAgentTools = map[string]string{
	"explore_agent": "bash, glob, grep, list_files, read_file",
	"plan_agent":    "bash, glob, grep, list_files, read_file",
	"browser_agent": "browser_probe_cards, browser_probe_interactives, browser_custom_action, " +
		"browser_list_custom_actions, browser_runtime_health",
	"cua_agent": "list_apps, list_windows, get_window_state, click, type_text, press_key, hotkey, scroll, launch_app",
}

// 编译时接口检查
// _ 编译时验证 SubagentRail 满足 AgentRail 接口
var _ agentinterfaces.AgentRail = (*SubagentRail)(nil)

// refreshableAgentToolNames 描述可刷新的已注册工具名集合。
// Python: SubagentRail._REFRESHABLE_TOOL_NAMES = {"task_tool", "sessions_spawn", "subagent_spawn"}
var refreshableAgentToolNames = map[string]struct{}{
	"task_tool":      {},
	"sessions_spawn": {},
	"subagent_spawn": {},
}

// RefreshAvailableAgents 刷新已注册子代理工具卡片中的 available-agents 文案。
// Python: SubagentRail.refresh_available_agents (subagent_rail.py:177-216)
func (r *SubagentRail) RefreshAvailableAgents(agent agentinterfaces.BaseAgent) {
	if len(r.tools) == 0 {
		return
	}
	// Python: self.system_prompt_builder = getattr(agent, "system_prompt_builder", self.system_prompt_builder)
	if sb := agent.SystemPromptBuilder(); sb != nil {
		r.promptBuilder = sb
	}
	// Python: language = getattr(self.system_prompt_builder, "language", "cn")
	language := "cn"
	if r.promptBuilder != nil {
		language = r.promptBuilder.Language()
	}
	// Python: configured_subagents = list(agent.deep_config.subagents or [])
	var configuredSubagents []hschema.SubagentSpec
	if deepAgent, ok := agent.(hinterfaces.DeepAgentInterface); ok {
		if deepCfg := deepAgent.DeepConfig(); deepCfg != nil {
			configuredSubagents = deepCfg.Subagents
		}
	}
	// Python: runtime_subagents, sync_subagents = self._partition_runtime_subagents(configured_subagents)
	runtimeSubagents, syncSubagents := r.partitionRuntimeSubagents(configuredSubagents)
	// Python: runtime_agents / sync_agents / all_agents
	runtimeAgents := r.buildAvailableAgentsDescription(runtimeSubagents)
	syncAgents := r.buildAvailableAgentsDescription(syncSubagents)
	allAgents := r.buildAvailableAgentsDescription(configuredSubagents)
	var refreshed []string
	for _, t := range r.tools {
		card := t.Card()
		if card == nil {
			continue
		}
		if _, refreshable := refreshableAgentToolNames[card.Name]; !refreshable {
			continue
		}
		var availableAgents string
		var allowedTypes []string
		if card.Name == "subagent_spawn" {
			// Python: if name == "subagent_spawn":
			availableAgents = runtimeAgents
			allowedTypes = r.subagentNames(runtimeSubagents)
		} else if r.runtimeMode() {
			// Python: elif self._runtime_mode():
			availableAgents = syncAgents
			allowedTypes = r.subagentNames(syncSubagents)
		} else {
			// Python: else:
			availableAgents = allAgents
			allowedTypes = r.subagentNames(configuredSubagents)
		}
		// Python: card.description = get_tool_description(name, language).format(available_agents=...)
		provider, ok := hptoolegistry.GetToolProvider(card.Name)
		if !ok {
			continue
		}
		description := provider.GetDescription(language)
		description = strings.ReplaceAll(description, "{available_agents}", availableAgents)
		card.Description = description
		// Python: set_allowed_types = getattr(tool, "set_allowed_subagent_types", None)
		if setter, ok := t.(allowedSubagentTypesSetter); ok {
			setter.SetAllowedSubagentTypes(allowedTypes)
		}
		refreshed = append(refreshed, card.Name)
	}
	if len(refreshed) > 0 {
		logger.Info(logComponent).
			Str("tools", strings.Join(refreshed, ", ")).
			Msg("[SubagentRail] Refreshed available_agents")
	}
}

// Uninit 注销 Rail：runtime 模式异步释放控制表，移除已注册工具，异步模式清空 session toolkit。
// Python: SubagentRail.uninit(agent)
func (r *SubagentRail) Uninit(agent agentinterfaces.BaseAgent) error {
	// Python: if self._runtime_mode(): loop.create_task(release_all_subagent_controls(agent, reason="rail_uninit"))
	if r.runtimeMode() {
		if deepAgent, ok := agent.(hinterfaces.DeepAgentInterface); ok {
			go func() {
				defer func() {
					if rec := recover(); rec != nil {
						logger.Warn(logComponent).
							Str("event_type", "subagent_rail_uninit").
							Msgf("release all subagent controls panicked: %v", rec)
					}
				}()
				hsubagent.ReleaseAllSubagentControls(deepAgent, "rail_uninit")
			}()
		}
	}

	// Python: if self.tools and hasattr(agent, "ability_manager"):
	am := agent.AbilityManager()
	for _, t := range r.tools {
		func(t tool.Tool) {
			defer func() {
				if rec := recover(); rec != nil {
					logger.Warn(logComponent).
						Str("event_type", "subagent_rail_uninit").
						Str("tool_name", func() string {
							if t != nil && t.Card() != nil {
								return t.Card().Name
							}
							return ""
						}()).
						Msgf("failed to unregister tool: %v", rec)
				}
			}()
			if t == nil || t.Card() == nil {
				return
			}
			// Python: name = getattr(tool.card, "name", None) → ability_manager.remove_ability(name)
			if am != nil {
				am.RemoveAbility(t.Card().Name)
			}
		}(t)
	}
	r.tools = nil

	// Python: if self._async_mode(): agent.set_session_toolkit(None)
	if r.asyncMode() {
		if setter, ok := agent.(sessionToolkitSetter); ok {
			setter.SetSessionToolkit(nil)
		}
		r.toolkit = nil
	}

	mode := "sync task"
	if r.runtimeMode() {
		mode = "runtime"
	} else if r.asyncMode() {
		mode = "async session"
	}
	logger.Info(logComponent).
		Str("mode", mode).
		Msg("[SubagentRail] Unregistered tools")

	return nil
}

// GetCallbacks 覆盖基类回调映射，增加 BeforeModelCall。
// Python: SubagentRail 隐式覆盖 before_model_call
func (r *SubagentRail) GetCallbacks() map[agentinterfaces.AgentCallbackEvent]cb.PerAgentCallbackFunc {
	callbacks := r.DeepAgentRail.GetCallbacks()

	callbacks[agentinterfaces.CallbackBeforeModelCall] = func(ctx context.Context, railCtx any) error {
		return r.BeforeModelCall(ctx, railCtx.(*agentinterfaces.AgentCallbackContext))
	}
	callbacks[agentinterfaces.CallbackBeforeInvoke] = func(ctx context.Context, railCtx any) error {
		return r.BeforeInvoke(ctx, railCtx.(*agentinterfaces.AgentCallbackContext))
	}

	return callbacks
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// buildAvailableAgentsDescription 构建可用子代理描述字符串。
// Python: SubagentRail._build_available_agents_description(subagents)
func (r *SubagentRail) buildAvailableAgentsDescription(subagents []hschema.SubagentSpec) string {
	if len(subagents) == 0 {
		return ""
	}

	var lines []string
	for _, spec := range subagents {
		name, desc := r.extractAgentMeta(spec)
		toolsStr := r.extractAgentTools(spec, name)
		lines = append(lines, fmt.Sprintf("- %s: %s (Tools: %s)", name, desc, toolsStr))
	}
	return strings.Join(lines, "\n")
}

// extractAgentMeta 提取代理名称和描述。
// Python: SubagentRail._extract_agent_meta(spec)
func (r *SubagentRail) extractAgentMeta(spec hschema.SubagentSpec) (string, string) {
	if cfg, ok := spec.(*hschema.SubAgentConfig); ok && cfg.AgentCard != nil {
		return cfg.AgentCard.GetName(), cfg.AgentCard.GetDescription()
	}
	// Python: DeepAgent 实例回退
	// Python: card = getattr(spec, "card", None)
	// Python: name = getattr(card, "name", None) or "general-purpose"
	// Python: description = getattr(card, "description", None) or "DeepAgent instance"
	return "general-purpose", "DeepAgent instance"
}

// extractAgentTools 提取代理工具列表。
// 4 级解析：显式 tools → 已注册 tools → 已知默认 → "All tools"
//
// Python: SubagentRail._extract_agent_tools(spec, agent_name)
func (r *SubagentRail) extractAgentTools(spec hschema.SubagentSpec, agentName string) string {
	// 1. SubAgentConfig 有显式 tools
	// Python: if isinstance(spec, SubAgentConfig) and spec.tools:
	if cfg, ok := spec.(*hschema.SubAgentConfig); ok && len(cfg.Tools) > 0 {
		var names []string
		for _, t := range cfg.Tools {
			if t != nil && t.GetName() != "" {
				names = append(names, t.GetName())
			}
		}
		if len(names) > 0 {
			return strings.Join(names, ", ")
		}
	}

	// 2. DeepAgent 实例的已注册工具（M-06 补齐）
	// Python: if not isinstance(spec, SubAgentConfig): ability_mgr = getattr(spec, "ability_manager", None)
	// Python: tool_names = [c.name for c in ability_mgr.cards if isinstance(c.name, str)]
	// Python: if tool_names: return ", ".join(tool_names)（异常仅 debug 日志后继续）
	if _, isCfg := spec.(*hschema.SubAgentConfig); !isCfg {
		if lister, ok := spec.(deepAgentToolLister); ok {
			if am := lister.AbilityManager(); am != nil {
				var toolNames []string
				for _, ability := range am.List() {
					if ability != nil {
						if n := ability.AbilityName(); n != "" {
							toolNames = append(toolNames, n)
						}
					}
				}
				if len(toolNames) > 0 {
					return strings.Join(toolNames, ", ")
				}
			}
		}
	}

	// 3. 已知默认
	// Python: if agent_name in self._KNOWN_AGENT_TOOLS
	if tools, ok := knownAgentTools[agentName]; ok {
		return tools
	}

	// 4. 回退
	// Python: return "All tools"
	return "All tools"
}

// ──────────────────────────── 导出函数 ────────────────────────────
// NewSubagentRail 创建 SubagentRail 实例。
// Python: SubagentRail(enable_async_subagent=False, enable_subagent_runtime=False, ...)
func NewSubagentRail(opts ...SubagentRailOption) *SubagentRail {
	r := &SubagentRail{
		DeepAgentRail:            *rails.NewDeepAgentRail(),
		enableAsyncSubagent:      false,
		enableSubagentRuntime:    false,
		synchronousSubagentTypes: make(map[string]struct{}),
	}
	r.WithPriority(subagentRailPriority)
	for _, opt := range opts {
		opt(r)
	}
	return r
}

// WithEnableAsyncSubagent 设置是否启用异步子代理。
func WithEnableAsyncSubagent(enabled bool) SubagentRailOption {
	return func(r *SubagentRail) { r.enableAsyncSubagent = enabled }
}

// WithEnableSubagentRuntime 设置是否启用常驻子代理 runtime（优先级高于 async）。
// Python: SubagentRail.__init__(enable_subagent_runtime=...)
func WithEnableSubagentRuntime(enabled bool) SubagentRailOption {
	return func(r *SubagentRail) { r.enableSubagentRuntime = enabled }
}

// WithTaskPromptExtension 设置 task_tool 提示段扩展回调。
// Python: SubagentRail.__init__(task_prompt_extension=...)
func WithTaskPromptExtension(extension TaskPromptExtension) SubagentRailOption {
	return func(r *SubagentRail) { r.taskPromptExtension = extension }
}

// WithSynchronousSubagentTypes 设置 runtime 模式下保留同步 task_tool 的子代理类型。
// Python: SubagentRail.__init__(synchronous_subagent_types=...)
func WithSynchronousSubagentTypes(types []string) SubagentRailOption {
	return func(r *SubagentRail) {
		normalized := make(map[string]struct{}, len(types))
		for _, name := range types {
			trimmed := strings.TrimSpace(name)
			if trimmed != "" {
				normalized[trimmed] = struct{}{}
			}
		}
		r.synchronousSubagentTypes = normalized
	}
}

// Init 初始化钩子：捕获 system_prompt_builder，按模式注册工具。
// Python: SubagentRail.init(agent)
func (r *SubagentRail) Init(_ context.Context, agent agentinterfaces.BaseAgent) error {
	// 捕获 system_prompt_builder
	// Python: self.system_prompt_builder = getattr(agent, "system_prompt_builder", None)
	r.promptBuilder = agent.SystemPromptBuilder()

	// 获取 DeepAgentInterface 以读取 subagents
	// Python: if not agent.deep_config.subagents: skip
	deepAgent, ok := agent.(hinterfaces.DeepAgentInterface)
	if !ok {
		return nil
	}

	deepCfg := deepAgent.DeepConfig()
	if deepCfg == nil || len(deepCfg.Subagents) == 0 {
		logger.Info(logComponent).Msg("[SubagentRail] No subagents configured, skipping")
		return nil
	}

	configuredSubagents := deepCfg.Subagents
	// Python: available_agents = self._build_available_agents_description(configured_subagents)
	availableAgents := r.buildAvailableAgentsDescription(configuredSubagents)

	// Python: language=self.system_prompt_builder.language
	language := "cn"
	if r.promptBuilder != nil {
		language = r.promptBuilder.Language()
	}

	// Python: agent_id = getattr(getattr(agent, "card", None), "id", None)
	agentID := ""
	if card := agent.Card(); card != nil {
		agentID = card.GetID()
	}

	var mode string
	if r.runtimeMode() {
		// Python: if self._runtime_mode():
		runtimeSubagents, syncSubagents := r.partitionRuntimeSubagents(configuredSubagents)
		r.tools = []tool.Tool{}
		if len(runtimeSubagents) > 0 {
			runtimeNames := r.subagentNames(runtimeSubagents)
			r.tools = append(r.tools, hsubagent.BuildSubagentTools(
				deepAgent,
				language,
				r.buildAvailableAgentsDescription(runtimeSubagents),
				agentID,
				runtimeNames,
			)...)
		}
		if len(syncSubagents) > 0 {
			syncNames := r.subagentNames(syncSubagents)
			r.tools = append(r.tools, hsubagent.NewTaskTool(
				deepAgent,
				r.buildAvailableAgentsDescription(syncSubagents),
				language,
				agentID,
				syncNames,
			))
		}
		mode = "runtime"
		if len(syncSubagents) > 0 {
			mode = "runtime with sync overrides"
		}
	} else if r.asyncMode() {
		// Python: elif self._async_mode():
		r.toolkit = hsubagent.NewSessionToolkit()
		// 接口断言而非直接调用：DeepAgentInterface 不能导入 SessionToolkit
		// （hsubagent → interfaces 已存在，反向导入会形成循环依赖），
		// 此处用本地接口等价访问，与项目"循环依赖用本地等价接口"惯例一致。
		if setter, ok := deepAgent.(sessionToolkitSetter); ok {
			setter.SetSessionToolkit(r.toolkit)
		}
		r.tools = hsubagent.BuildSessionTools(deepAgent, r.toolkit, language, availableAgents, agentID)
		mode = "async session"
	} else {
		// Python: self.tools = create_task_tool(..., allowed_subagent_types=self._subagent_names(...))
		r.tools = []tool.Tool{
			hsubagent.NewTaskTool(deepAgent, availableAgents, language, agentID, r.subagentNames(configuredSubagents)),
		}
		mode = "sync task"
	}

	// Python: SubagentRail.init 对每个工具统一走 add_ability
	am := agent.AbilityManager()
	resourceMgr := runner.GetResourceMgr()
	for _, t := range r.tools {
		if am != nil {
			am.AddAbility(t.Card(), t)
		} else if resourceMgr != nil {
			_ = resourceMgr.AddTool(t)
		}
	}

	logger.Info(logComponent).
		Str("mode", mode).
		Int("tool_count", len(r.tools)).
		Int("subagent_count", len(configuredSubagents)).
		Msg("[SubagentRail] Registered tools")

	return nil
}

// BeforeInvoke invoke 开始前把宿主期限与查询写入会话状态。
// Python: SubagentRail.before_invoke(ctx) (subagent_rail.py:73-90)
func (r *SubagentRail) BeforeInvoke(_ context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	if cbc == nil {
		return nil
	}
	session := cbc.Session()
	if session == nil {
		return nil
	}
	// Python: context = getattr(ctx.inputs, "run_context", None)
	var runContext *agentinterfaces.RunContext
	var queryValue any
	switch inputs := cbc.Inputs().(type) {
	case *agentinterfaces.InvokeInputs:
		runContext = inputs.RunContext
		if query, ok := inputs.Query.(agentinterfaces.InvokeQueryString); ok {
			queryValue = string(query)
		}
	case *agentinterfaces.TaskIterationInputs:
		runContext = inputs.RunContext
		queryValue = inputs.Query
	}
	// Python: extra = getattr(context, "extra", {})；isinstance(context, dict) 分支
	// 在 Go 仅 RunContext 结构携带 Extra；MapInputs 的 Python dict 无 run_context 属性。
	var extra map[string]any
	if runContext != nil {
		extra = runContext.Extra
	}
	var deadline any
	if extra != nil {
		deadline = extra["execution_deadline_at"]
	}
	var deadlineValue any
	if positive, ok := positiveDeadlineValue(deadline); ok {
		deadlineValue = positive
	}
	// Python: ctx.session.update_state({...})
	session.UpdateState(map[string]any{
		hsubagent.ExecutionDeadlineStateKey:  deadlineValue,
		hsubagent.BrowserParentQueryStateKey: queryValue,
	})
	return nil
}

// BeforeModelCall 模型调用前注入 prompt section。
// Python: SubagentRail.before_model_call(ctx) (subagent_rail.py:243-302)
func (r *SubagentRail) BeforeModelCall(_ context.Context, cbc *agentinterfaces.AgentCallbackContext) error {
	if len(r.tools) == 0 || r.promptBuilder == nil {
		return nil
	}

	if r.runtimeMode() {
		toolNames := make(map[string]struct{}, len(r.tools))
		for _, t := range r.tools {
			if t == nil {
				continue
			}
			if card := t.Card(); card != nil {
				toolNames[card.Name] = struct{}{}
			}
		}
		language := r.promptBuilder.Language()
		_, hasTaskTool := toolNames["task_tool"]
		_, hasSpawnTool := toolNames["subagent_spawn"]
		var extensionContent string
		if !hasTaskTool && r.taskPromptExtension != nil {
			extensionContent = r.taskPromptExtension(cbc, language)
		}
		if hasSpawnTool {
			if hasTaskTool {
				// Re-add the runtime section after the task section so the runtime guidance
				// is rendered below the common subagent usage rules.
				r.promptBuilder.RemoveSection(hsections.SectionSubagentTools)
				r.injectTaskToolSection(cbc)
			} else {
				// Runtime tools replace task_tool, but still reuse its system guidance
				// as the parent heading.
				r.promptBuilder.RemoveSection(hsections.SectionTaskTool)
			}
			section := hsections.BuildSubagentToolsSection(language, extensionContent)
			if !hasTaskTool {
				section.Content[language] = strings.TrimRightFunc(
					hsections.BuildTaskSystemPrompt(language), unicode.IsSpace,
				) + "\n\n" + strings.TrimLeftFunc(section.Content[language], unicode.IsSpace)
			}
			r.promptBuilder.AddSection(section)
		} else {
			r.promptBuilder.RemoveSection(hsections.SectionSubagentTools)
			if hasTaskTool {
				r.injectTaskToolSection(cbc)
			} else {
				r.promptBuilder.RemoveSection(hsections.SectionTaskTool)
			}
		}
		return nil
	}

	if !r.enableAsyncSubagent {
		r.injectTaskToolSection(cbc)
		return nil
	}

	// Python: section = build_session_tools_section(language=self.system_prompt_builder.language)
	section := hsections.BuildSessionToolsSection(r.promptBuilder.Language())
	r.promptBuilder.AddSection(section)
	return nil
}

// HasTools 返回是否已注册任务/会话工具。
// Python: getattr(rail, "tools", None) 的可访问性等价（extension_binder.py:333）。
// EnableSubagentRuntime 返回是否启用常驻子代理 runtime。
// Python: SubagentRail.enable_subagent_runtime（构造参数写入的公开属性）
func (r *SubagentRail) EnableSubagentRuntime() bool { return r.enableSubagentRuntime }

func (r *SubagentRail) HasTools() bool { return len(r.tools) > 0 }

// ──────────────────────────── 非导出函数 ────────────────────────────

// runtimeMode 是否处于常驻子代理 runtime 模式。
// Python: SubagentRail._runtime_mode()
func (r *SubagentRail) runtimeMode() bool { return r.enableSubagentRuntime }

// asyncMode 是否处于异步会话模式（runtime 优先）。
// Python: SubagentRail._async_mode()
func (r *SubagentRail) asyncMode() bool {
	return !r.enableSubagentRuntime && r.enableAsyncSubagent
}

// injectTaskToolSection 注入带扩展的 task_tool 提示段。
// Python: SubagentRail._inject_task_tool_section(ctx) (subagent_rail.py:304-320)
func (r *SubagentRail) injectTaskToolSection(cbc *agentinterfaces.AgentCallbackContext) {
	language := r.promptBuilder.Language()
	var extensionContent string
	if r.taskPromptExtension != nil {
		extensionContent = r.taskPromptExtension(cbc, language)
	}
	section := hsections.BuildTaskSection(language, extensionContent)
	r.promptBuilder.AddSection(section)
}

// partitionRuntimeSubagents 按 synchronous_subagent_types 划分 runtime/sync 子代理。
// Python: SubagentRail._partition_runtime_subagents (subagent_rail.py:322-338)
func (r *SubagentRail) partitionRuntimeSubagents(
	subagents []hschema.SubagentSpec,
) ([]hschema.SubagentSpec, []hschema.SubagentSpec) {
	if !r.runtimeMode() || len(r.synchronousSubagentTypes) == 0 {
		runtimeSubagents := make([]hschema.SubagentSpec, len(subagents))
		copy(runtimeSubagents, subagents)
		return runtimeSubagents, []hschema.SubagentSpec{}
	}
	runtimeSubagents := make([]hschema.SubagentSpec, 0, len(subagents))
	syncSubagents := make([]hschema.SubagentSpec, 0)
	for _, spec := range subagents {
		name, _ := r.extractAgentMeta(spec)
		if _, ok := r.synchronousSubagentTypes[name]; ok {
			syncSubagents = append(syncSubagents, spec)
		} else {
			runtimeSubagents = append(runtimeSubagents, spec)
		}
	}
	return runtimeSubagents, syncSubagents
}

// subagentNames 提取子代理名集合（去重，保持出现顺序，恒非 nil 对齐 frozenset）。
// Python: SubagentRail._subagent_names (subagent_rail.py:340-345)
func (r *SubagentRail) subagentNames(subagents []hschema.SubagentSpec) []string {
	names := make([]string, 0, len(subagents))
	seen := make(map[string]struct{}, len(subagents))
	for _, spec := range subagents {
		name, _ := r.extractAgentMeta(spec)
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	return names
}

// positiveDeadlineValue 校验 deadline 为数值且 >0（对齐 Python isinstance(int,float) and >0）。
func positiveDeadlineValue(value any) (any, bool) {
	switch typed := value.(type) {
	case int:
		if typed > 0 {
			return typed, true
		}
	case int32:
		if typed > 0 {
			return typed, true
		}
	case int64:
		if typed > 0 {
			return typed, true
		}
	case float32:
		if typed > 0 {
			return typed, true
		}
	case float64:
		if typed > 0 {
			return typed, true
		}
	}
	return nil, false
}
