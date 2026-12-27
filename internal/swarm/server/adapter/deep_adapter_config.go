package adapter

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"unsafe"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner"
	saconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/config"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	sysop "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/sys_operation"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/prompts"
	hschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/subagents"
	agentcron "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/tools/cron"
	hworkspace "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/workspace"
	commrails "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/rails"
	swarmtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
	cronbridge "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools/cron"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/types"

	"github.com/uapclaw/uapclaw-go/internal/swarm/server/sysop_builder"
)

// ──────────────────────────── 结构体 ────────────────────────────

// AgentConfigLister Agent 配置列表接口（避免 adapter↔runtime 循环依赖）。
// Python: AgentConfigService.list_agents()
type AgentConfigLister interface {
	// ListCustomAgents 列出自定义 agent（非 builtin）
	ListCustomAgents() []*types.AgentDefinition
}

// runtimeConfig 运行时配置。
// Python: _RuntimeConfig (interface_deep.py L3108-3119)
type runtimeConfig struct {
	// CWD 当前工作目录
	CWD string
	// Language 运行时语言
	Language string
	// Channel 请求频道
	Channel string
	// ProjectDir 项目目录
	ProjectDir string
	// WorkspaceDir 工作区目录
	WorkspaceDir string
	// SessionID 会话标识
	// Python: session_id
	SessionID string
	// Mode 运行模式，默认 "agent.work.plan"
	// Python: mode
	Mode string
	// RequestID 请求标识
	// Python: request_id
	RequestID string
	// ChannelID 渠道标识
	// Python: channel_id
	ChannelID string
	// RequestMetadata 请求元数据
	// Python: request_metadata，⤵️ 具体类型待 10.4 定义
	RequestMetadata map[string]any
	// TrustedDirs 可信目录列表
	// Python: trusted_dirs
	TrustedDirs []string
	// ForceEnglish 强制英文 section（code 模式）
	// Python: force_english_runtime_prompt（CodeAdapter 默认 True，DeepAdapter 默认 False）
	ForceEnglish bool
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// updateRuntimeConfig 更新运行时配置。
// Python: _update_runtime_config() (interface_deep.py L3121-3176)
//
// 包含 CWD 种子、language/channel 解析、runtime state YAML 写入、RuntimePromptRail setter、prompt 模式切换。
func (d *DeepAdapter) updateRuntimeConfig(ctx context.Context, config *runtimeConfig) {
	if config == nil {
		return
	}

	// 步骤 1: CWD 种子
	// Python: self._seed_runtime_cwd(runtime_config.cwd or ...)
	if config.CWD != "" {
		d.seedRuntimeCwd(ctx, config.CWD)
	}

	// 步骤 2: language 解析
	// Python: resolved_language = self._resolve_runtime_language()
	resolvedLanguage := d.resolveRuntimeLanguage()

	// 步骤 3: channel 解析
	// Python: resolved_channel = str(runtime_config.channel_id or self._resolve_prompt_channel(session_id) or "web").strip() or "web"
	resolvedChannel := commrails.FirstNonEmpty(
		config.ChannelID,
		resolvePromptChannel(config.SessionID),
		"web",
	)

	// 步骤 4: 写 runtime_state.yaml（替代旧的环境变量写入）
	// Python: self._write_runtime_state(mode=..., language=..., channel=..., project_dir=...)
	d.writeRuntimeStateYAML(
		ctx,
		"",
		config.Mode,
		resolvedLanguage,
		resolvedChannel,
		config.ProjectDir,
	)

	// 步骤 5: RuntimePromptRail 7 个 setter
	// Python: if self._runtime_prompt_rail: self._runtime_prompt_rail.set_language(resolved_language) ...
	if d.runtimePromptRail != nil {
		d.runtimePromptRail.SetLanguage(resolvedLanguage)
		d.runtimePromptRail.SetForceEnglish(config.ForceEnglish)
		d.runtimePromptRail.SetChannel(resolvedChannel)
		d.runtimePromptRail.SetTrustedDirs(config.TrustedDirs)
		d.runtimePromptRail.SetSessionID(config.SessionID)
		d.runtimePromptRail.SetRuntimePaths(config.CWD, config.ProjectDir, "", "", "", "")
		d.runtimePromptRail.SetModelName(d.resolveModelName())
		d.runtimePromptRail.SetMode(config.Mode)
	}

	// 步骤 6: updatePromptForMode
	// Python: self._update_prompt_for_mode(runtime_config.mode, resolved_language)
	d.updatePromptForMode(config.Mode)

	// 步骤 7: rail/tool 模式切换（仅 evolution 分支已实现）
	// Python: await self._update_rails_for_mode(runtime_config.mode)
	d.UpdateAgentRails(ctx, config.SessionID, config.Mode)

	// 步骤 7.4: 按模式更新 multi-session 工具（agent.fast）
	// Python: await self._update_tools_for_mode(mode, session_id, request_id) (L3162)
	d.updateToolsForMode(ctx, config)

	// 步骤 7.5: 会话工具刷新（cron 注册分支）
	// Python: await self._update_session_tools(session_id, request_id, channel_id) (L3165)
	d.updateSessionTools(ctx, config)

	// 步骤 7.6: ACP 运行时工具刷新（10.6.24d 回填点③）
	// Python: self._refresh_acp_runtime_tools(session_id, request_id, channel_id, request_metadata) (L3170)
	d.refreshAcpRuntimeTools(config)

	// 注意：这里**不**刷新技能 rail。本函数在 ProcessMessageImpl 步骤 16-17 每条消息都会执行，
	// 而 Python `_update_runtime_config`（interface_deep.py:14671）整段不碰技能 rail——
	// 技能刷新只发生在技能域 RPC（install/uninstall/visibility/evolution save）、
	// MCP 卸载/断开/删除与 install_candidate。禁用开关对存量会话的即时生效
	// 等 27 章 visibility 写 handler 落地后在其处清基线（见 IMPLEMENTATION_PLAN 9.19-23 ⤵️）。

	logger.Info(logComponent).
		Str("cwd", config.CWD).
		Str("language", resolvedLanguage).
		Str("channel", resolvedChannel).
		Str("mode", config.Mode).
		Msg("updateRuntimeConfig completed")
}

// buildConfiguredSubagents 构建子代理规格。
// Python: _build_configured_subagents() (line 878-970)
//
// 根据 config 中 subagents 段的启用状态，调用各 builder 构建配置。
// 返回 (subagentSpecs, shouldAddGeneralAgent)。
// Python: _build_configured_subagents() — Deep 模式下只直接构建
// research/browser/custom 子代理，explore/plan 通过 code_agent 间接注入
func (d *DeepAdapter) buildConfiguredSubagents(config map[string]any, configBase map[string]any) ([]hschema.SubagentSpec, bool) {
	model, _, _ := d.modelsSnapshot()
	var specs []hschema.SubagentSpec

	// Python: 按 subagents 配置段构建
	subagentsCfg, _ := config["subagents"].(map[string]any)

	// ── general_agent: 配置控制，需 enabled:true 才启用（默认禁用）──
	shouldAddGeneralAgent := d.isSubagentExplicitlyEnabled(subagentsCfg, "general_agent")

	// ── research_agent: 配置控制，需 enabled:true 才启用（默认禁用）──
	if d.isSubagentExplicitlyEnabled(subagentsCfg, "research_agent") {
		params := d.buildResearchSubagentParams(config, configBase)
		cfg := subagents.BuildResearchAgentConfig(model, params)
		if cfg != nil {
			specs = append(specs, cfg)
		}
	}

	// ── browser_agent: 由 browser_runtime_enabled 控制 ──
	// 对齐 Python _build_configured_subagents browser 分支：
	// browser_enabled → BROWSER_DRIVER 默认值注入 + chrome_path 解析 + 注册 subagent；
	// 未启用但配置了 browser_agent → 跳过并记录日志
	browserAgentCfg, _ := subagentsCfg["browser_agent"].(map[string]any)
	if d.browserRuntimeEnabled() {
		if cfg := d.buildBrowserSubagentSpec(model, config, configBase, browserAgentCfg); cfg != nil {
			specs = append(specs, cfg)
		}
	} else if subagentsCfg != nil && len(browserAgentCfg) > 0 {
		// Python: logger.info("browser_agent config detected but browser runtime is not enabled; skipping")
		logger.Info(logComponent).
			Msg("browser_agent config detected but browser runtime is not enabled; skipping browser subagent registration")
	}

	// ── 自定义 agent: 对齐 Python _load_custom_subagents ──
	// Python: custom_specs = _load_custom_subagents(workspace_dir, subagents_cfg, model, workspace, ...)
	customSpecs := d.loadCustomSubagents(subagentsCfg)
	specs = append(specs, customSpecs...)

	logger.Info(logComponent).
		Int("subagent_count", len(specs)).
		Bool("should_add_general_agent", shouldAddGeneralAgent).
		Msg("buildConfiguredSubagents completed")

	return specs, shouldAddGeneralAgent
}

// isSubagentExplicitlyEnabled 检查子代理是否通过配置显式启用。
// Python: _is_subagent_enabled() — 只有 enabled:true 才启用，默认禁用
func (d *DeepAdapter) isSubagentExplicitlyEnabled(subagentsCfg map[string]any, name string) bool {
	if subagentsCfg == nil {
		return false
	}
	v, ok := subagentsCfg[name]
	if !ok {
		return false
	}
	// 配置值为 bool 时直接返回
	if b, ok := v.(bool); ok {
		return b
	}
	// 配置值为 dict 时检查 enabled 字段，对齐 Python: subagent_cfg.get("enabled", False)
	if m, ok := v.(map[string]any); ok {
		if enabled, ok := m["enabled"]; ok {
			if b, ok := enabled.(bool); ok {
				return b
			}
		}
		return false
	}
	return false
}

// loadCustomSubagents 从 AgentConfigService 加载自定义 agent 并转换为 SubagentSpec 列表。
// Python: _load_custom_subagents(workspace_dir, subagents_cfg, model, workspace, ...)
//
// 仅加载 enabled:true 的自定义 agent（非 builtin）。
func (d *DeepAdapter) loadCustomSubagents(subagentsCfg map[string]any) []hschema.SubagentSpec {
	// Python: agent_service = AgentConfigService(workspace_dir)
	// 通过 d.configLister 获取自定义 agent 列表（依赖注入，避免循环依赖）
	if d.configLister == nil {
		return nil
	}
	customAgents := d.configLister.ListCustomAgents()
	model, modelCache, _ := d.modelsSnapshot()

	var result []hschema.SubagentSpec
	// Python: for agent_def in agent_service.list_agents():
	for _, agentDef := range customAgents {
		// Python: if agent_def.source == "builtin": continue
		// （ListCustomAgents 已过滤 builtin）

		// Python: subagent_cfg = subagents_cfg.get(agent_def.name)
		// 只有显式 enabled: true 才加载
		if !d.isSubagentExplicitlyEnabled(subagentsCfg, agentDef.Name) {
			continue
		}

		// Python: custom_spec = _agent_def_to_subagent_config(agent_def, model, workspace, model_cache)
		spec := agentDefToSubagentConfig(agentDef, model, modelCache, d.toolCards)
		if spec != nil {
			result = append(result, spec)
			logger.Info(logComponent).
				Str("agent_name", agentDef.Name).
				Str("source", agentDef.Source).
				Msg("custom agent loaded")
		}
	}
	return result
}

// agentDefToSubagentConfig 将 AgentDefinition 转换为 SubAgentConfig。
// Python: _agent_def_to_subagent_config(agent_def, model, workspace, model_cache)
func agentDefToSubagentConfig(agentDef *types.AgentDefinition, model *llm.Model, modelCache map[string]*llm.Model, allToolCards []*tool.ToolCard) *hschema.SubAgentConfig {
	// 步骤 1: 解析模型
	// Python: resolved_model = model; if agent_def.model and isinstance(model_cache, dict): resolved_model = model_cache.get(agent_def.model, model)
	resolvedModel := model
	if agentDef.Model != "" && modelCache != nil {
		if cached, ok := modelCache[agentDef.Model]; ok {
			resolvedModel = cached
		}
	}

	// 步骤 2: 构建工具列表
	// Python: tools = list(agent_def.tools) if agent_def.tools else ["*"]
	// Python: if agent_def.disallowed_tools and tools != ["*"]: tools = [t for t in tools if t not in agent_def.disallowed_tools]
	tools := agentDef.Tools
	if len(tools) == 0 {
		tools = []string{"*"}
	}
	if len(agentDef.DisallowedTools) > 0 && (len(tools) != 1 || tools[0] != "*") {
		disallowedSet := make(map[string]bool, len(agentDef.DisallowedTools))
		for _, t := range agentDef.DisallowedTools {
			disallowedSet[t] = true
		}
		filtered := make([]string, 0, len(tools))
		for _, t := range tools {
			if !disallowedSet[t] {
				filtered = append(filtered, t)
			}
		}
		tools = filtered
	}

	// Python: tools=tools — 将字符串列表转为 []*tool.ToolCard
	// Python 的 SubAgentConfig.tools 接受 List[Tool | ToolCard | str]
	// Go 强类型，需要通过 filterToolCards 转换
	var filteredToolCards []*tool.ToolCard
	if len(allToolCards) > 0 {
		filteredToolCards = filterToolCards(allToolCards, tools, agentDef.DisallowedTools)
	}

	// 步骤 3: 构建 AgentCard
	card := agentschema.NewAgentCard(
		agentschema.WithAgentName(agentDef.Name),
		agentschema.WithAgentID(agentDef.Name),
		agentschema.WithAgentDescription(agentDef.Description),
	)

	// 步骤 4: 构建 SubAgentConfig
	maxIter := 0
	if agentDef.MaxIterations != nil {
		maxIter = *agentDef.MaxIterations
	}

	return &hschema.SubAgentConfig{
		AgentCard:      card,
		SystemPrompt:   agentDef.Prompt,
		Tools:          filteredToolCards,
		Model:          resolvedModel,
		Skills:         agentDef.Skills,
		MaxIterations:  maxIter,
		EnableTaskLoop: true,
		FactoryName:    "custom_" + agentDef.Name,
		// Python: custom_spec.factory_kwargs = {"auto_create_workspace": False}
		FactoryKwargs: map[string]any{"auto_create_workspace": false},
	}
}

// writeRuntimeStateYAML 将运行时状态写入 config 目录下的 runtime_state.yaml。
// Python: _write_runtime_state() (interface_deep.py L756-821)
func (d *DeepAdapter) writeRuntimeStateYAML(ctx context.Context, sessionID, mode, language, channel, projectDir string) {
	commrails.WriteRuntimeStateYAML(
		ctx,
		sessionID,
		d.resolveModelName(),
		mode,
		language,
		channel,
		d.agentName,
		projectDir,
	)
}

// skillIncludeToolsForProfile 检查当前 profile 下 skill 是否包含工具。
// Python: _skill_include_tools_for_profile() (line 722-726)
// 逻辑：ACP tool profile 下不包含工具；否则取决于 filesystemRail 是否为 nil。
func (d *DeepAdapter) skillIncludeToolsForProfile(instanceOverrides map[string]any) bool {
	if d.isAcpToolProfile(instanceOverrides) {
		return false
	}
	return d.filesystemRail == nil
}

// resolvePromptChannel 从 sessionID 解析 prompt channel。
// Python: _resolve_prompt_channel(session_id) (line 728-748)
// 逻辑：从 sessionID 前缀解析 channel，支持 acp/cron/heartbeat/feishu/web/dingtalk/wecom。
func resolvePromptChannel(sessionID string) string {
	if sessionID == "" {
		return "web"
	}
	// 提取前缀（下划线前的部分）
	channel := sessionID
	if idx := strings.Index(sessionID, "_"); idx > 0 {
		channel = sessionID[:idx]
	}
	switch channel {
	case "acp", "cron", "heartbeat", "feishu", "web", "dingtalk", "wecom":
		return channel
	default:
		// "sess" 前缀或其他情况回退到 "web"
		return "web"
	}
}

// resolveModelName 从模型请求配置解析当前模型名称。
// Python: _resolve_model_name() (line 750-755)
// 逻辑：从 modelRequestConfig.modelName 获取，默认 "unknown"。
func (d *DeepAdapter) resolveModelName() string {
	if d.modelRequestConfig != nil && d.modelRequestConfig.ModelName != "" {
		return d.modelRequestConfig.ModelName
	}
	return "unknown"
}

// isAcpToolProfile 检查是否为 ACP Tool profile。
// Python: _is_acp_tool_profile(config) (L709-716)
// 优先检查 tool_profile，fallback 检查 channel_id，值为 "acp"
func (d *DeepAdapter) isAcpToolProfile(instanceOverrides map[string]any) bool {
	if instanceOverrides == nil {
		return false
	}
	// 优先检查 tool_profile
	if tp, ok := instanceOverrides["tool_profile"]; ok {
		s := strings.TrimSpace(strings.ToLower(fmt.Sprint(tp)))
		if s != "" {
			return s == "acp"
		}
	}
	// fallback 检查 channel_id
	if cid, ok := instanceOverrides["channel_id"]; ok {
		s := strings.TrimSpace(strings.ToLower(fmt.Sprint(cid)))
		return s == "acp"
	}
	return false
}

// filesystemRailEnabledForProfile 检查当前 profile 是否启用文件系统护栏。
// Python: _filesystem_rail_enabled_for_profile() — 读取 enable_filesystem_rail 配置，默认 true
func (d *DeepAdapter) filesystemRailEnabledForProfile(instanceOverrides map[string]any) bool {
	if instanceOverrides != nil {
		if v, ok := instanceOverrides["enable_filesystem_rail"]; ok {
			if b, ok := v.(bool); ok {
				return b
			}
		}
	}
	// 默认启用
	return true
}

// resolveRuntimeLanguage 解析运行时语言（标准化后）。
// Python: _resolve_runtime_language() — 调用 resolve_language() 标准化
func (d *DeepAdapter) resolveRuntimeLanguage() string {
	return prompts.ResolveLanguage(d.resolvePromptLanguage())
}

// updateToolsForMode 按 mode 注册/卸载 multi-session 工具。
// Python: _update_tools_for_mode (interface_deep.py L2935-2964)。
func (d *DeepAdapter) updateToolsForMode(ctx context.Context, config *runtimeConfig) {
	if config == nil || config.Mode != "agent.work.normal" {
		return // Python L2939: if mode != "agent.work.normal": return
	}
	if config.RequestID == "" || config.SessionID == "" || d.modelClientConfig == nil {
		return // Python L2941: if not (request_id and session_id and self._model_client_config is not None)
	}
	// Python L2944-2948: 移除旧 session_* 工具卡（startswith 元组）
	if d.instance == nil {
		return // Python ability_manager 访问异常 → except 降级
	}
	abilityMgr := d.instance.AbilityManager()
	for _, existing := range abilityMgr.List() {
		name := existing.AbilityName()
		if strings.HasPrefix(name, "session_new") ||
			strings.HasPrefix(name, "session_cancel") ||
			strings.HasPrefix(name, "session_list") {
			abilityMgr.Remove(name)
		}
	}
	// channel 对齐 Python _CRON_TOOL_CHANNEL_ID.get()（default "web"）
	channel := "web"
	if rcc := cronbridge.FromRuntimeCronContext(ctx); rcc != nil && rcc.ChannelID != "" {
		channel = rcc.ChannelID
	}
	subAgentConfig := &saconfig.ReActAgentConfig{
		ModelClientConfig:  d.modelClientConfig,
		ModelRequestConfig: d.modelRequestConfig,
	}
	toolkit := swarmtools.NewMultiSessionToolkit(config.SessionID, channel, config.RequestID, subAgentConfig)
	for _, msTool := range toolkit.GetTools() {
		// 25.6：session_list 已由产品会话消息工具族（SessionMessagingToolkit）接管
		// （上游新版 _update_tools_for_mode 只保留 legacy session_new/session_cancel）。
		if msTool.Card().Name == "session_list" {
			continue
		}
		// Python L2960 裸调 add_tool（重复静默失败）——err 忽略
		_ = runner.GetResourceMgr().AddTool(msTool)
		abilityMgr.Add(msTool.Card())
	}
	logger.Info(logComponent).Msg("[DeepAdapter] MultiSessionToolkit registered for agent mode")
}

// updateSessionTools 注册 cron 和 send_file 工具（与 mode 无关，每次请求刷新）。
// Python: _update_session_tools (interface_deep.py L2966-3021)。
// 两块平级：Python cron 块整体 try/except 仅降级自身，异常/空工具均不阻断
// send_file 块执行（2026-10-28 推送后复审 P1 修复：cron 块抽为独立方法，
// 内部 return 仅退出自身，精确复刻 Python 平级语义）。
func (d *DeepAdapter) updateSessionTools(ctx context.Context, config *runtimeConfig) {
	if config == nil {
		return
	}
	// ── session messaging 块（Python _update_session_tools 首块 :14311）──
	d.ensureSessionMessageToolsRegistered(ctx, config)
	// ── cron 块（守卫仅包此处，Python L2974）──
	d.registerSessionCronTools(ctx, config)
	// ── send_file 块（对齐 Python L2989-3021）──
	d.updateSendFileTools(ctx, config)
}

// registerSessionCronTools 会话级 cron 工具注册（updateSessionTools 的 cron 块）。
// Python: interface_deep.py L2974-2987 try 块。heartbeat/cron 前缀守卫；
// 降级路径（rcc 未绑定/构建空工具/instance 未初始化）return 仅退出本方法，
// 不阻断调用方的 send_file 块。
func (d *DeepAdapter) registerSessionCronTools(ctx context.Context, config *runtimeConfig) {
	// Python: if not (session_id.startswith("heartbeat") or session_id.startswith("cron"))
	if strings.HasPrefix(config.SessionID, "heartbeat") || strings.HasPrefix(config.SessionID, "cron") {
		return
	}
	// Python L2974: cron_tools = self._build_cron_tools()
	// context 实参是 _runtime_cron_tool_context（ContextVar 代理）；
	// Go 对应从 ctx values 读绑定值组装 CronToolContext。
	rcc := cronbridge.FromRuntimeCronContext(ctx)
	if rcc == nil {
		return
	}
	// Python L2516: agent_id = self._instance.card.id if self._instance else None
	agentID := ""
	if d.instance != nil && d.instance.Card() != nil {
		agentID = d.instance.Card().ID
	}
	cronCtx := &agentcron.CronToolContext{
		ChannelID: rcc.ChannelID,
		SessionID: rcc.SessionID,
		Metadata:  rcc.Metadata,
		Mode:      rcc.Mode,
	}
	// Python L539-541: tool_scope=f"runtime_{id(self):x}"（构造时一次性）。
	// Go 对齐：runtime_{指针十六进制}，adapter 实例生命周期内稳定。
	cronCtx.ToolScopeOverride = fmt.Sprintf("runtime_%x", uintptr(unsafe.Pointer(d)))
	tools := d.cronRuntime.BuildTools(cronCtx, agentID, d.resolveRuntimeLanguage())
	if len(tools) == 0 {
		return
	}
	logger.Info(logComponent).
		Int("count", len(tools)).
		Msg("[DeepAdapter] Registering cron tools")
	// Python: 注册块整体 try/except——instance 未初始化时 ability_manager 访问
	// 抛 AttributeError → error 日志降级。Go 用显式 nil 守卫对齐该降级语义。
	if d.instance == nil {
		logger.Error(logComponent).
			Msg("[DeepAdapter] instance not initialized, cron tools registration skipped")
		return
	}
	resourceMgr := runner.GetResourceMgr()
	for _, cronTool := range tools {
		// Python L2979: if not Runner.resource_mgr.get_tool(cron_tool.card.id)
		card := cronTool.Card()
		if existing, gerr := resourceMgr.GetTool([]string{card.ID}); gerr != nil || len(existing) == 0 {
			if aerr := resourceMgr.AddTool(cronTool); aerr != nil {
				logger.Error(logComponent).
					Err(aerr).
					Str("tool_id", card.ID).
					Msg("[DeepAdapter] cron tool registration failed")
				continue
			}
		}
		d.instance.AbilityManager().Add(card)
	}
	logger.Info(logComponent).Msg("[DeepAdapter] Cron tools registered successfully")
}

// updateSendFileTools send_file 工具注册/刷新（每次请求）。
// Python: interface_deep.py L2989-3021。
// channels.<channel>.send_file_allowed 控制（缺省 false——对齐 .get(..., False)）；
// channel_for_tool/metadata_for_tool 从 ctx 绑定的 RuntimeCronContext 取
// （Python 为 _CRON_TOOL_CHANNEL_ID/_CRON_TOOL_METADATA contextvar）。
func (d *DeepAdapter) updateSendFileTools(ctx context.Context, config *runtimeConfig) {
	// Python L2992-2994: channel = str(channel_id or resolve_prompt_channel(session_id) or "web").strip() or "web"
	channel := commrails.FirstNonEmpty(
		config.ChannelID,
		resolvePromptChannel(config.SessionID),
		"web",
	)
	channel = strings.TrimSpace(channel)
	if channel == "" {
		channel = "web"
	}

	// Python L2995-2997: send_file_enabled = channels[channel].send_file_allowed（缺省 False）
	sendFileEnabled := false
	if channelsRaw, ok := d.configBaseSnapshot()["channels"]; ok {
		if channelsMap, ok := channelsRaw.(map[string]any); ok {
			if chRaw, ok := channelsMap[channel]; ok {
				if chMap, ok := chRaw.(map[string]any); ok {
					if b, ok := chMap["send_file_allowed"].(bool); ok {
						sendFileEnabled = b
					}
				}
			}
		}
	}

	// Python L2998: if send_file_enabled and request_id and session_id
	if !sendFileEnabled || config.RequestID == "" || config.SessionID == "" {
		return
	}

	// Python L2999-3000: channel_for_tool/metadata_for_tool 从 contextvar 取
	// （_bind_runtime_cron_context 已归一化：channel 空→web、metadata 注入 request_id）
	channelForTool := "web"
	var metadataForTool map[string]any
	if rcc := cronbridge.FromRuntimeCronContext(ctx); rcc != nil {
		channelForTool = strings.TrimSpace(rcc.ChannelID)
		if channelForTool == "" {
			channelForTool = "web"
		}
		metadataForTool = rcc.Metadata
	}

	// Python L3001-3004: already_registered 前缀扫描
	// （instance 未初始化时 ability_manager 访问异常 → 该分支整体不执行）
	if d.instance == nil {
		return
	}
	abilityMgr := d.instance.AbilityManager()
	alreadyRegistered := false
	for _, existing := range abilityMgr.List() {
		if strings.HasPrefix(existing.AbilityName(), "send_file_to_user") {
			alreadyRegistered = true
			break
		}
	}

	// Python L14355: require_send_authorization = self._enable_auto_permission
	requireSendAuthorization := d.cachedSessionAutoPermissionEnabled()

	// Python L14363/14377: user_id=_CRON_TOOL_USER_ID.get()（⤴️ Go 绑定暂空串，缺口登记）
	cronUserID := ""
	if rcc := cronbridge.FromRuntimeCronContext(ctx); rcc != nil {
		cronUserID = rcc.UserID
	}

	if !alreadyRegistered {
		// Python L3006-3014: 新建 toolkit 并注册
		// Python L14357-14365: project_dir=self._project_dir、require_execution_authorization
		d.sendFileToolkit = swarmtools.NewSendFileToolkit(
			config.RequestID, config.SessionID, channelForTool, swarmtools.SendFileRuntimeContext{
				Metadata:                      metadataForTool,
				UserID:                        cronUserID,
				ProjectDir:                    d.projectDir,
				RequireExecutionAuthorization: &requireSendAuthorization,
			})
		resourceMgr := runner.GetResourceMgr()
		for _, sfTool := range d.sendFileToolkit.GetTools() {
			// Python 直调 add_tool 不查重（重复注册异常仅日志降级）
			if err := resourceMgr.AddTool(sfTool); err != nil {
				logger.Warn(logComponent).Err(err).
					Str("tool", sfTool.Card().Name).
					Msg("[DeepAdapter] send_file tool add failed")
			}
			abilityMgr.Add(sfTool.Card())
		}
		logger.Info(logComponent).Msg("[DeepAdapter] send_file tool registered")
	} else if d.sendFileToolkit != nil {
		// Python L3016-3021 + L14369-14382: 复用刷新（update_runtime_context 全量 kwargs）
		d.sendFileToolkit.UpdateRuntimeContext(config.RequestID, config.SessionID, channelForTool, swarmtools.SendFileRuntimeContext{
			Metadata:                      metadataForTool,
			UserID:                        cronUserID,
			ProjectDir:                    d.projectDir,
			RequireExecutionAuthorization: &requireSendAuthorization,
		})
	} else {
		// Go 补充分支：ability 有卡但本实例 toolkit 为 nil（跨实例残留）→ 重建绑定
		d.sendFileToolkit = swarmtools.NewSendFileToolkit(
			config.RequestID, config.SessionID, channelForTool, swarmtools.SendFileRuntimeContext{
				Metadata:                      metadataForTool,
				UserID:                        cronUserID,
				ProjectDir:                    d.projectDir,
				RequireExecutionAuthorization: &requireSendAuthorization,
			})
	}
}

// resolvePromptLanguage 解析提示词语言（原始配置值）。
// Python: _resolve_prompt_language() — 读取 preferred_language，默认 "zh"
func (d *DeepAdapter) resolvePromptLanguage() string {
	// Python: config_base.get("preferred_language", "zh")
	// 注意是 config.yaml 顶级键（模板第 10 行），不是 react 段；
	// 读 configCache 会永远取不到值并回落默认语言（对齐修正）。
	if v, ok := d.configBaseSnapshot()["preferred_language"]; ok {
		if s, ok := v.(string); ok && s != "" {
			return strings.TrimSpace(strings.ToLower(s))
		}
	}
	return "zh"
}

// getAgentWorkspaceDir 获取 Agent 数据存储路径，带回退。
// Python: getattr(self, "_agent_workspace_dir", None) or self._workspace_dir
func (d *DeepAdapter) getAgentWorkspaceDir() string {
	if d.agentWorkspaceDir != "" {
		return d.agentWorkspaceDir
	}
	return d.workspaceDir
}

// createSysOperation 创建系统操作实例。
// Python: _create_sys_operation() (line 2262-2320)
//
// 根据配置决定使用 local 或 sandbox 模式，
// 通过 sysop_builder 构建卡片和实例。
func (d *DeepAdapter) createSysOperation(configBase map[string]any) (result sysop.SysOperation) {
	defer func() {
		if rec := recover(); rec != nil {
			logger.Warn(logComponent).Any("recover", rec).Msg("[DeepAdapter] createSysOperation panic degraded")
			result = nil
		}
	}()

	mode := sysop_builder.ResolveOperationMode(configBase)
	// [25.6 遗留回填] steer 图片能力探测的 read_file 本地模式判定源
	d.sysopOperationMode = mode

	var card *sysop.SysOperationCard
	switch mode {
	case sysop.OperationModeSandbox:
		sandboxURL, sandboxType, runtime := d.getSandboxRuntime(configBase)
		filesRuntime, _ := runtime["files"].(map[string]any)

		// excluded_commands: 配置层已规范化为 []string
		var excludedCommands []string
		if v, ok := runtime["excluded_commands"]; ok {
			if s, ok := v.([]string); ok {
				excludedCommands = s
			} else {
				logger.Warn(logComponent).
					Str("key", "excluded_commands").
					Str("actual_type", fmt.Sprintf("%T", v)).
					Msg("sandbox runtime field type assertion failed, using default value")
			}
		}

		// idle_ttl_seconds / idle_check_interval: 配置层已规范化为 int
		var idleTTLSecs *int
		if v, ok := runtime["idle_ttl_seconds"]; ok {
			if n, ok := v.(int); ok {
				idleTTLSecs = &n
			} else {
				logger.Warn(logComponent).
					Str("key", "idle_ttl_seconds").
					Str("actual_type", fmt.Sprintf("%T", v)).
					Msg("sandbox runtime field type assertion failed, using default value")
			}
		}

		var idleCheckInterval *int
		if v, ok := runtime["idle_check_interval"]; ok {
			if n, ok := v.(int); ok {
				idleCheckInterval = &n
			} else {
				logger.Warn(logComponent).
					Str("key", "idle_check_interval").
					Str("actual_type", fmt.Sprintf("%T", v)).
					Msg("sandbox runtime field type assertion failed, using default value")
			}
		}

		card = sysop_builder.CreateSandboxSysOpCard(
			sandboxURL, sandboxType,
			filesRuntime, excludedCommands,
			idleTTLSecs,
			idleCheckInterval,
			d.resolveProjectDirForSandbox(),
			d.isCodeAgent,
		)
	default:
		card = sysop_builder.CreateLocalSysOpCard()
	}

	// 从卡片创建 SysOperation 实例（含隔离复用 + ResourceMgr 注册）
	instance := sysop_builder.CreateSysOperationFromCard(card)

	d.sysOperation = instance
	d.sysOperationCard = card

	logger.Info(logComponent).
		Str("mode", mode.String()).
		Msg("createSysOperation completed")

	return instance
}

// resolveProjectDirForSandbox 解析沙箱挂载用的项目目录。
// Python: _resolve_project_dir_for_sandbox()
// 回退链：self._project_dir → self._instance_overrides["project_dir"] → ""
func (d *DeepAdapter) resolveProjectDirForSandbox() string {
	if d.projectDir != "" {
		return d.projectDir
	}
	// 回退到 instance_overrides["project_dir"]
	if d.instanceOverrides != nil {
		if v, ok := d.instanceOverrides["project_dir"].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

// getSandboxRuntime 从配置获取沙箱运行时参数。
// Python: get_sandbox_runtime() + get_config()["sandbox"]
func (d *DeepAdapter) getSandboxRuntime(configBase map[string]any) (url, typ string, runtime map[string]any) {
	sandbox, _ := configBase["sandbox"].(map[string]any)
	if sandbox == nil {
		sandbox = make(map[string]any)
	}
	url, _ = sandbox["url"].(string)
	typ, _ = sandbox["type"].(string)
	runtime = sandbox
	return
}

// buildResearchSubagentParams 从配置映射构建 research 子代理的 SubagentCreateParams。
// Python: _build_configured_subagents 中对 build_research_agent_config 的调用
//
// adapter 层负责从 map[string]any 解析出类型安全的 SubagentCreateParams，
// 然后传入 subagents.BuildResearchAgentConfig(model, params)。
func (d *DeepAdapter) buildResearchSubagentParams(config map[string]any, configBase map[string]any) *hschema.SubagentCreateParams {
	// Python: resolved_language = self._resolve_runtime_language()
	resolvedLanguage := d.resolveRuntimeLanguage()

	// Python: parse_int(research_agent_cfg.get("max_iterations"),
	//   parse_int(react_cfg.get("max_iterations"), 100))
	// （interface_deep.py:5661-5663）——两级回退，终值 100。
	maxIterations := 0
	subagentsCfg, _ := config["subagents"].(map[string]any)
	if subagentsCfg != nil {
		if researchCfg, ok := subagentsCfg["research_agent"]; ok {
			if m, ok := researchCfg.(map[string]any); ok {
				if v, ok := m["max_iterations"]; ok {
					switch n := v.(type) {
					case int:
						maxIterations = n
					case float64:
						maxIterations = int(n)
					}
				}
			}
		}
	}
	if maxIterations == 0 {
		if v, ok := config["max_iterations"]; ok {
			switch n := v.(type) {
			case int:
				maxIterations = n
			case float64:
				maxIterations = int(n)
			}
		}
	}
	if maxIterations == 0 {
		maxIterations = 100
	}

	return &hschema.SubagentCreateParams{
		Language:      resolvedLanguage,
		MaxIterations: maxIterations,
		// Python: workspace=self._workspace_dir or "./"
		// DeepAdapter.workspaceDir 在初始化时已解析，默认为 workspace.AgentRootDir()
		Workspace: hworkspace.NewWorkspace(d.workspaceDir, resolvedLanguage),
	}
}

// browserRuntimeEnabled 判断 browser runtime 是否启用。
// 对齐 Python _browser_runtime_enabled()：PLAYWRIGHT_RUNTIME_MCP_ENABLED 优先，
// 回退 BROWSER_RUNTIME_MCP_ENABLED；值 strip+lower 后 ∈ {1,true,yes,on} 才启用。
// Python: interface_deep.py _browser_runtime_enabled
func (d *DeepAdapter) browserRuntimeEnabled() bool {
	value := strings.ToLower(strings.TrimSpace(
		firstNonEmptyStr(
			os.Getenv("PLAYWRIGHT_RUNTIME_MCP_ENABLED"),
			os.Getenv("BROWSER_RUNTIME_MCP_ENABLED"),
		),
	))
	switch value {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// resolveManagedBrowserBinaryFromConfig 从配置解析 managed browser 二进制路径。
// 对齐 Python _resolve_managed_browser_binary_from_config()：
//   - browser.chrome_path 为字符串 → strip 后直接返回
//   - 为 dict → 按 runtime.GOOS 映射平台键（darwin→macos 等），
//     依序尝试平台键与 "default"
//   - 其余情况返回空串
//
// Python: interface_deep.py _resolve_managed_browser_binary_from_config
func (d *DeepAdapter) resolveManagedBrowserBinaryFromConfig(configBase map[string]any) string {
	if configBase == nil {
		return ""
	}
	browserCfg, _ := configBase["browser"].(map[string]any)
	if browserCfg == nil {
		return ""
	}
	chromePath, ok := browserCfg["chrome_path"]
	if !ok {
		return ""
	}
	// 字符串形式：strip 后直取
	if s, ok := chromePath.(string); ok {
		return strings.TrimSpace(s)
	}
	// 平台 map 形式：win32/cygwin→windows、darwin→macos、linux/linux2→linux
	pathMap, ok := chromePath.(map[string]any)
	if !ok {
		return ""
	}
	osKey := "default"
	switch runtime.GOOS {
	case "windows":
		osKey = "windows"
	case "darwin":
		osKey = "macos"
	case "linux":
		osKey = "linux"
	}
	for _, key := range []string{osKey, "default"} {
		if v, ok := pathMap[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// buildBrowserSubagentParams 从配置构建 browser 子代理的 SubagentCreateParams。
// 对齐 Python _build_configured_subagents 中对 build_browser_agent_config 的调用：
// max_iterations=parse_int(browser_agent_cfg.get("max_iterations"),
// DEFAULT_BROWSER_AGENT_MAX_ITERATIONS)。
// Python: interface_deep.py _build_configured_subagents
func (d *DeepAdapter) buildBrowserSubagentParams(config map[string]any, browserAgentCfg map[string]any) *hschema.SubagentCreateParams {
	resolvedLanguage := d.resolveRuntimeLanguage()

	// Python: parse_int(browser_agent_cfg.get("max_iterations"), 100)
	// （interface_deep.py:5699-5702，DEFAULT_BROWSER_AGENT_MAX_ITERATIONS=100，
	// browser_defaults.py:3）——只有一级回退，不经过 react.max_iterations。
	maxIterations := 0
	if browserAgentCfg != nil {
		maxIterations = parseIntAny(browserAgentCfg["max_iterations"], 0)
	}
	if maxIterations == 0 {
		maxIterations = 100
	}

	return &hschema.SubagentCreateParams{
		Language:      resolvedLanguage,
		MaxIterations: maxIterations,
		// Python: workspace=self._workspace_dir or "./"
		Workspace: hworkspace.NewWorkspace(d.workspaceDir, resolvedLanguage),
	}
}

// buildBrowserSubagentSpec 构建 browser 子代理规格。
// Python: interface_deep.py:912-948 / interface_code.py:731-760
//
// 调用方需先确认 browser runtime 已启用。本函数负责：
//  1. BROWSER_DRIVER 缺省注入 managed；
//  2. BROWSER_MANAGED_BINARY 从 browser.chrome_path 解析；
//  3. max_iterations 一级回退（browser_agent.max_iterations → 100，
//     Python 无 react.max_iterations 中间层，interface_deep.py:5699-5702）；
//  4. 调用 BuildBrowserAgentConfig。
func (d *DeepAdapter) buildBrowserSubagentSpec(
	model *llm.Model,
	config map[string]any,
	configBase map[string]any,
	browserAgentCfg map[string]any,
) *hschema.SubAgentConfig {
	// Python: if not str(os.getenv("BROWSER_DRIVER") or "").strip():
	//   os.environ["BROWSER_DRIVER"] = "managed"
	if strings.TrimSpace(os.Getenv("BROWSER_DRIVER")) == "" {
		// Python os.environ 赋值无错误返回；Setenv 失败仅影响默认值兜底，不阻断
		_ = os.Setenv("BROWSER_DRIVER", "managed")
		logger.Info(logComponent).
			Msg("browser subagent enabled without BROWSER_DRIVER; defaulting to managed mode")
	}
	// Python: if not str(os.getenv("BROWSER_MANAGED_BINARY") or "").strip():
	//   chrome_path = self._resolve_managed_browser_binary_from_config()
	//   if chrome_path: os.environ["BROWSER_MANAGED_BINARY"] = chrome_path
	if strings.TrimSpace(os.Getenv("BROWSER_MANAGED_BINARY")) == "" {
		if chromePath := d.resolveManagedBrowserBinaryFromConfig(configBase); chromePath != "" {
			// Python os.environ 赋值无错误返回；Setenv 失败仅影响默认值兜底，不阻断
			_ = os.Setenv("BROWSER_MANAGED_BINARY", chromePath)
			logger.Info(logComponent).
				Str("binary", chromePath).
				Msg("using browser.chrome_path for managed browser")
		}
	}
	params := d.buildBrowserSubagentParams(config, browserAgentCfg)
	return subagents.BuildBrowserAgentConfig(model, params)
}

// firstNonEmptyStr 返回第一个非空字符串（对齐 Python 的 `a or b` 短路语义）。
func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// parseIntAny 安全解析整数（对齐 Python parse_int：None/空串/非法值返回 default）。
func parseIntAny(value any, def int) int {
	switch n := value.(type) {
	case nil:
		return def
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case string:
		if n == "" {
			return def
		}
		if i, err := strconv.Atoi(strings.TrimSpace(n)); err == nil {
			return i
		}
	}
	return def
}
