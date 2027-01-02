package adapter

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	cfgPkg "github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/common/dotenv"
	hookscfg "github.com/uapclaw/uapclaw-go/internal/common/hooks"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/permission_mode"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	mcptypes "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool/mcp/types"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/embedding"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/resources_manager"
	sessioninterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	sainterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/harness_config"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/evolution"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/interrupt"
	memoryrail "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/memory"
	secrail "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/security"
	hschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/schema"
	harnesssecurity "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/security"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/subagents"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/tools/web_tools"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/tools/worktree"
	hworkspace "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/workspace"
	codeprompt "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/code/prompt"
	coderails "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/code/rails"
	commonrails "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/rails"
	permissionsrails "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/rails/permissions"
	projectmemory "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/rails/project_memory"
	swarmtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
	acpchat "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools/acp_chat"
	skilltools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/tools"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	serverhooks "github.com/uapclaw/uapclaw-go/internal/swarm/server/hooks"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/skill"
)

// ──────────────────────────── 结构体 ────────────────────────────

// CodeAdapter Code 模式适配器，组合委托 DeepAdapter。
// 继承 UapClawDeepAdapter 的全部接口方法，仅覆盖 CreateInstance。
// Go 中通过内嵌 *DeepAdapter 实现组合委托。
// Code 模式差异点（对齐 Python JiuwenClawCodeAdapter）：
//   - create_instance: 不传多模态/上下文引擎参数，使用 code system prompt
//   - rails: 加入 LspRail/CodeAgentRail/CodingMemoryRail/ProjectMemoryRail
//   - subagents: 固定 explore+plan 子代理
//   - _update_rails_for_mode: 保留 SubagentRail/ProjectMemoryRail/CodingMemoryRail
//   - 语言: 强制英文系统提示词
//
// Python: jiuwenswarm/server/runtime/agent_adapter/interface_code.py (JiuwenClawCodeAdapter)
type CodeAdapter struct {
	// deep 内嵌 DeepAdapter，组合委托全部接口方法
	deep *DeepAdapter

	// ─── Code 模式专有 Rails ───

	// lspRail LSP 护栏
	// ⤵️ 9.17: LspRail（依赖 openjiuwen/harness/lsp/ 子系统）
	lspRail sainterfaces.AgentRail
	// projectMemoryRail 项目记忆护栏
	// ⤴️ 10.6.7: ProjectMemoryRail 回填实现
	projectMemoryRail *commonrails.ProjectMemoryRail
	// codingMemoryRail 编码记忆护栏
	codingMemoryRail sainterfaces.AgentRail
	// worktreeRail 工作树护栏
	// ⤵️ 10.6.3-10: WorktreeRail
	worktreeRail sainterfaces.AgentRail
	// codeAgentRail Code 模式专有护栏
	codeAgentRail sainterfaces.AgentRail
	// codeTaskPlanningRail code 模式 todo 护栏（CC 对齐文案 + 10/10 提醒）
	// Python: _code_task_planning_rail = _build_code_task_planning_rail()
	codeTaskPlanningRail *coderails.CodeTaskPlanningRail

	// ─── Code 模式配置 ───

	// runtimeLanguageOverride 运行时语言覆盖
	runtimeLanguageOverride string
	// forceEnglishRuntimePrompt 强制英文运行时提示词
	forceEnglishRuntimePrompt bool

	// ─── 实例属性（对齐 Python setattr）──

	// uapswarmAdapterMode 适配器模式标识，对齐 Python: _jiuwenswarm_adapter_mode = "code"
	uapswarmAdapterMode string
	// uapswarmCodeProjectDir 代码项目目录，对齐 Python: _jiuwenswarm_code_project_dir
	uapswarmCodeProjectDir string
	// uapswarmProjectDir 项目目录，对齐 Python: _jiuwenswarm_project_dir
	uapswarmProjectDir string
}

// ──────────────────────────── 全局变量 ────────────────────────────

// codeFixedRailNames Code 模式固定 Rails 名字集合，用于动态 Rails 去重。
// Python: JiuwenClawCodeAdapter._FIXED_RAIL_NAMES
var codeFixedRailNames = map[string]bool{
	"RuntimePromptRail":       true,
	"ResponsePromptRail":      true,
	"JiuClawStreamEventRail":  true,
	"SecurityRail":            true,
	"LspRail":                 true,
	"ProjectMemoryRail":       true,
	"PermissionInterruptRail": true,
	"ContextProcessorRail":    true,
	"SysOperationRail":        true,
	"CodingMemoryRail":        true,
	"AgentModeRail":           true,
	"StructuredAskUserRail":   true,
	"ConfirmInterruptRail":    true,
	"FileSystemRail":          true, // 别名
}

// codeRailBuildNames 动态 Rail 名字 → builder 方法名映射。
// Python: _RAIL_BUILD_NAMES
var codeRailBuildNames = map[string]string{
	"SysOperationRail":     "buildFilesystemRail",
	"FileSystemRail":       "buildFilesystemRail",
	"SkillUseRail":         "buildSkillRail",
	"HeartbeatRail":        "buildHeartbeatRail",
	"AvatarPromptRail":     "buildAvatarRail",
	"TaskPlanningRail":     "buildTaskPlanningRail",
	"SubagentRail":         "buildSubagentRail",
	"ContextAssembleRail":  "buildContextAssembleRail",
	"ContextProcessorRail": "buildContextProcessorRail",
	"SkillEvolutionRail":   "buildSkillEvolutionRail",
	"WorktreeRail":         "buildWorktreeRail",
	"CodeAgentRail":        "buildCodeAgentRail",
	"LspRail":              "buildLspRail",
	"ProjectMemoryRail":    "buildProjectMemoryRail",
	"CodingMemoryRail":     "buildCodingMemoryRail",
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewCodeAdapter 创建 CodeAdapter 实例。
// Python: JiuwenClawCodeAdapter.__init__() (line 177-192)
// ResolveTTSERail Code profile 不提供内置 TTSE rail（仅插件上下文工厂可构造）。
// Python: interface_code.py:2218-2220 _build_ttse_rail（固定返回 None）。
func (c *CodeAdapter) ResolveTTSERail(context.Context, string) *evolution.TTSERail {
	return nil
}

// ttseBankRoot Code profile 经验库根走 agent 数据区而非 project_dir。
// Python: interface_code.py:2222-2224 _ttse_bank_root
func (c *CodeAdapter) ttseBankRoot() string {
	if c == nil || c.deep == nil {
		return codeTTSEBankRoot("", "")
	}
	return codeTTSEBankRoot(c.deep.projectDir, c.deep.agentWorkspaceDir)
}

// NewCodeAdapter 构造 CodeAdapter：在 DeepAdapter 基础上置 code-agent 标记并接管运行时配置更新。
func NewCodeAdapter() *CodeAdapter {
	deep := NewDeepAdapter()
	deep.isCodeAgent = true // 单点 source-of-truth：code-agent → project_dir
	c := &CodeAdapter{
		deep:                      deep,
		forceEnglishRuntimePrompt: true,
	}
	// 修复 S-17: 覆写 runtimeConfigUpdater 指向 CodeAdapter 的版本
	// 对齐 Python 继承中 self._update_runtime_config() 的动态分派
	deep.runtimeConfigUpdater = c.updateRuntimeConfig
	// 会话子适配器必须是完整的 CodeAdapter（对齐 Python type(self)()）。
	// 不能从 c.deep 提取：那样会丢掉 code 专属的 20+ 方法覆写，
	// UpdateAgentRails 会跑 deep 版本、静默降级成 deep 模式且不报错。
	deep.sessionChildFactory = func() (AgentAdapter, error) { return CreateAdapter("harness", "code") }
	deep.childMode = "code"
	return c
}

// CreateInstance 初始化底层 SDK Agent（code 模式）。
// Python: JiuwenClawCodeAdapter.create_instance() (line 221-342)
//
// Python 执行步骤：
//
//	Python: 1. set_checkpoint
//	Python: 2. instance_overrides = dict(config or {})
//	Python: 3. config_base = get_config()
//	Python: 4. _refresh_multimodal_configs(config_base)
//	Python: 5. config = config_base.get("react", {}).copy()
//	Python: 6. self._config_cache = config.copy()
//	Python: 7. self._agent_name = overrides.get("agent_name", config.get("agent_name", "main_agent"))
//	Python: 8. self._project_dir = overrides.get("project_dir", config.get("project_dir"))
//	Python: 9. self._workspace_dir = self._project_dir or config.get("workspace_dir") or get_agent_workspace_dir()
//	Python: 10. self._agent_workspace_dir = str(get_agent_workspace_dir())
//	Python: 11. self._dreaming_mode = "code"
//	Python: 12. model = self._create_model(config_base)
//	13. ⤵️ A2X / 10.6.22: _try_init_a2x_client（回填点，code 模式不初始化）
//	Python: 14. agent_card = AgentCard(name=self._agent_name, id='jiuwenswarm')
//	Python: 15. tool_cards = await self._get_tool_cards(agent_card.id)
//	Python: 16. rails_list = self._build_agent_rails(config, config_base, mode="code")
//	Python: 17. sys_operation = self._create_sys_operation()
//	Python: 18. configured_subagents = self._build_configured_subagents(model, config, config_base)
//	Python: 19. self._instance = create_deep_agent(model, card, system_prompt=build_code_system_prompt(), ...)
//	Python: 20. await self._instance.ensure_initialized()
//	Python: 21. self._seed_runtime_cwd(self._project_dir or self._workspace_dir)
//	   Python: 21.1 setattr(self._instance, "_jiuwenswarm_adapter_mode", "code")
//	   Python: 21.2 coding_memory workspace set_directory
//	   21.3 agent_history 写入路径修正
//	Python: 22. self._registered_mcp_server_ids.clear()
//	Python: 23. await self._register_mcp_servers_from_config(config_base, tag="code")
//	Python: 24. await self.load_user_rails()
func (c *CodeAdapter) CreateInstance(ctx context.Context, config map[string]any, mode string, subMode string,
	agentDefinition map[string]any) error {
	// 步骤 11: dreaming_mode = "code"（Python 中在步骤 11，此处提前设置，其余步骤仍按 Python 编号）
	c.deep.dreamingMode = "code"

	// 步骤 1: set_checkpoint
	if err := c.deep.setCheckpoint(ctx); err != nil {
		return fmt.Errorf("set_checkpoint 失败: %w", err)
	}
	// 步骤 2: instanceOverrides 初始化
	if config != nil {
		c.deep.instanceOverrides = make(map[string]any, len(config))
		for k, v := range config {
			c.deep.instanceOverrides[k] = v
		}
	} else {
		c.deep.instanceOverrides = make(map[string]any)
	}

	// 步骤 3: get_config → configBase
	cfg, err := cfgPkg.New("")
	if err != nil {
		return fmt.Errorf("创建配置管理器失败: %w", err)
	}
	configBase, err := cfg.Load()
	if err != nil {
		return fmt.Errorf("加载配置失败: %w", err)
	}

	// 步骤 3.1: configBase 缓存到 deep 字段
	// Python: config_base = get_config() 全量配置，后续 _get_tool_cards 等按参数传递；
	// Go 的 getToolCards 从 c.deep.configBase 字段读取（acp_agents）。
	// DeepAdapter.CreateInstance 步骤 6 有此赋值（deep_adapter.go:412），
	// CodeAdapter 重写后曾遗漏，导致 getToolCards 读取 acp_agents 时恒为 nil

	// 步骤 3.5: load_dotenv（对齐 Python: load_dotenv(dotenv_path=get_env_file(), override=True)）
	if err := dotenv.Load(workspace.EnvFile()); err != nil {
		logger.Warn(logComponent).Err(err).Msg("load_dotenv failed, continuing with current env vars")
	}

	// 步骤 4: 多模态工具 _refresh_multimodal_configs(configBase)
	// Python: self._refresh_multimodal_configs(config_base)
	c.deep.refreshMultimodalConfigs(configBase)

	// 步骤 5-6: 读取 react 配置段，缓存到 configCache
	// 构建局部副本后一次性发布（发布后不可变，读侧可并发访问）。
	reactCache := make(map[string]any)
	if reactRaw, ok := configBase["react"]; ok {
		if reactMap, ok := reactRaw.(map[string]any); ok {
			reactCache = make(map[string]any, len(reactMap))
			for k, v := range reactMap {
				reactCache[k] = v
			}
		}
	}
	c.deep.setConfigSnapshots(reactCache, configBase)

	// 步骤 7: agentName（完整版：优先 overrides，其次 configCache）
	if v, ok := c.deep.instanceOverrides["agent_name"]; ok {
		if s, ok := v.(string); ok {
			c.deep.agentName = s
		}
	} else if v, ok := reactCache["agent_name"]; ok {
		if s, ok := v.(string); ok {
			c.deep.agentName = s
		}
	}

	// 步骤 8: projectDir（完整版：优先 overrides，其次 configCache）
	if v, ok := c.deep.instanceOverrides["project_dir"]; ok {
		if s, ok := v.(string); ok {
			c.deep.projectDir = s
		}
	} else if v, ok := reactCache["project_dir"]; ok {
		if s, ok := v.(string); ok {
			c.deep.projectDir = s
		}
	}

	// 步骤 9: workspaceDir 优先使用 projectDir
	if c.deep.projectDir != "" {
		c.deep.workspaceDir = c.deep.projectDir
	} else if v, ok := reactCache["workspace_dir"]; ok {
		if s, ok := v.(string); ok && s != "" {
			c.deep.workspaceDir = s
		}
	}
	if c.deep.workspaceDir == "" {
		c.deep.workspaceDir = workspace.AgentRootDir()
	}

	// 步骤 10: agentWorkspaceDir 始终指向系统 workspace
	// Python: self._agent_workspace_dir = str(get_agent_workspace_dir())
	// get_agent_workspace_dir() = agent_root/workspace（utils.py:1294），曾误用 AgentRootDir() 少一层 /workspace
	c.deep.agentWorkspaceDir = workspace.AgentWorkspaceDir()

	// 步骤 12: model = d.createModel(configBase) — 不传多模态配置
	// createModel 内部构建完再发布（stateMu 保护），此处不要再直接赋值 d.model。
	c.deep.createModel(configBase)

	// 步骤 13: ⤵️ A2X / 10.6.22: code 模式不初始化 A2X 客户端

	// 步骤 14: agentCard = AgentCard(name=agent_name, id='jiuwenswarm')
	// Python: agent_card = AgentCard(name=self._agent_name, id='jiuwenswarm')
	agentCard := agentschema.NewAgentCard(
		agentschema.WithAgentName(c.deep.agentName),
		agentschema.WithAgentID("uapclaw"),
	)

	// 步骤 15: tool_cards = c.getToolCards(agent_card.id)
	// Python: tool_cards = await self._get_tool_cards(agent_card.id)
	toolCards := c.getToolCards(agentCard.ID)
	c.deep.toolCards = toolCards
	// 16.11b: 对齐 interface_code.py:1182——Code 工具配置在 modes.code.tools 之外
	// 仍同步 Symphony 工具，并合并进 ToolCards 传给 CreateDeepAgent。
	c.deep.syncSymphonyToolsForRuntime(configBase)
	toolCards = c.deep.toolCards

	// 步骤 16: rails_list = _build_agent_rails(config, configBase, mode="code")
	// CodeAdapter 完全重写 buildAgentRails，对齐 Python 固定 rails + 动态 rails
	railsList := c.buildCodeAgentRails(reactCache, configBase)

	// 步骤 17: sys_operation = _create_sys_operation()
	// Python: sys_operation = self._create_sys_operation()
	sysOpInstance := c.deep.createSysOperation(configBase)
	if sysOpInstance == nil {
		return fmt.Errorf("sys_operation 不可用，可能任务未在运行")
	}
	c.deep.sysOperation = sysOpInstance

	// 步骤 18: configured_subagents = _build_configured_subagents(model, config, config_base)
	// Python: configured_subagents, _should_add_general = self._build_configured_subagents(model, config, config_base)
	subagentSpecs, _ := c.buildConfiguredSubagents(reactCache, configBase)

	// 步骤 19: create_deep_agent(...)
	// Python: self._instance = create_deep_agent(model, card, system_prompt=build_code_system_prompt(), ...)
	// code 模式不传: vision_model_config, audio_model_config, context_engine_config, completion_timeout
	systemPrompt := codeprompt.BuildCodeSystemPrompt()
	resolvedLanguage := c.resolveRuntimeLanguage()

	params := harness_config.CreateDeepAgentParams{
		Model:                 c.deep.modelSnapshot(),
		Card:                  agentCard,
		SystemPrompt:          systemPrompt,
		ToolCards:             toolCards,
		Subagents:             subagentSpecs,
		Rails:                 railsList,
		EnableTaskLoop:        c.deep.resolveEnableTaskLoop(reactCache, configBase),
		EnableSubagentRuntime: c.deep.resolveEnableSubagentRuntime(configBase),
		// Python: convert_code_config_to_deep_agent_spec → _optional_max_iterations(
		// react_snapshot.get("max_iterations"))（agents/harness/code/spec.py:283）——
		// 未配置（0）= 无上限，不设默认值。
		MaxIterations:       paramsInt(reactCache, "max_iterations", 0),
		Workspace:           hworkspace.NewWorkspace(c.deep.workspaceDir, resolvedLanguage),
		Language:            resolvedLanguage,
		EnableTaskPlanning:  true, // Python: 硬编码 true
		AutoCreateWorkspace: false,
		SysOperation:        sysOpInstance,
	}

	agent, createErr := harness.CreateDeepAgent(ctx, params)
	if createErr != nil {
		return fmt.Errorf("CreateDeepAgent 失败: %w", createErr)
	}
	c.deep.instance = agent

	// 步骤 20: d.instance.EnsureInitialized(ctx)
	// Python: await self._instance.ensure_initialized()
	if _, initErr := c.deep.instance.EnsureInitialized(ctx); initErr != nil {
		return fmt.Errorf("DeepAgent EnsureInitialized 失败: %w", initErr)
	}

	// 步骤 21: _seed_runtime_cwd(c.projectDir or c.workspaceDir)
	// Python: self._seed_runtime_cwd(self._project_dir or self._workspace_dir) (interface_code.py:300)
	initCwd := c.deep.projectDir
	if initCwd == "" {
		initCwd = c.deep.workspaceDir
	}
	c.deep.seedRuntimeCwd(ctx, initCwd)

	// 步骤 21.1: 实例属性设置
	// Python: setattr(self._instance, "_jiuwenswarm_adapter_mode", "code")
	// Python: setattr(self._instance, "_jiuwenswarm_code_project_dir", self._project_dir or self._workspace_dir)
	// Python: setattr(self._instance, "_jiuwenswarm_project_dir", self._project_dir or self._workspace_dir)
	c.uapswarmAdapterMode = "code"
	projectDir := c.deep.projectDir
	if projectDir == "" {
		projectDir = c.deep.workspaceDir
	}
	c.uapswarmCodeProjectDir = projectDir
	c.uapswarmProjectDir = projectDir
	// 修复 S-20: 同时设置到 DeepAgent instance 上，对齐 Python setattr(self._instance, ...)
	if c.deep.instance != nil {
		c.deep.instance.SetUapswarmAdapterMode("code")
		if projectDir != "" {
			c.deep.instance.SetUapswarmCodeProjectDir(projectDir)
			c.deep.instance.SetUapswarmProjectDir(projectDir)
		}
	}

	// 步骤 21.2: coding_memory workspace set_directory
	// ✅ 已回填：Workspace.SetDirectory（对齐 Python: self._instance.deep_config.workspace.set_directory(...)）
	projectName := "default"
	if c.deep.projectDir != "" {
		projectName = filepath.Base(c.deep.projectDir)
	}
	codingMemoryPath := filepath.Join("coding_memory", projectName)
	if ws := c.deep.instance.DeepConfig().Workspace; ws != nil {
		_ = ws.SetDirectory(map[string]any{
			"name":        "coding_memory",
			"description": "Coding Agent 记忆模块",
			"path":        codingMemoryPath,
			"children": []any{
				map[string]any{
					"name":            "MEMORY.md",
					"description":     "Coding 记忆索引",
					"path":            "MEMORY.md",
					"children":        []any{},
					"is_file":         true,
					"default_content": "",
				},
			},
		})
	}

	// 步骤 21.3: agent_history 写入路径修正
	// Python: 修正 .agent_history 写入路径到 agent 系统 workspace
	// Python: for rail in registered_rails: for tool in rail.tools: setattr(tool, '_workspace_path', agent_workspace_dir)
	// ⤵️ 10.6.3-10: Go 中工具没有 _workspace_path 属性，需要等 DeepAgent 实例属性扩展后回填

	// 步骤 22: c.deep.registeredMCPServerIDs = make(map[string]bool)
	c.deep.registeredMCPServerIDs = make(map[string]bool)
	c.deep.registeredMCPServers = make(map[string]*mcptypes.McpServerConfig)

	// 步骤 23: _register_mcp_servers_from_config(configBase, tag="code")
	// Python: await self._register_mcp_servers_from_config(config_base, tag="code")
	if regErr := c.deep.registerMcpServersFromConfig(ctx, configBase, "code"); regErr != nil {
		logger.Warn(logComponent).Err(regErr).Msg("MCP service registration (code mode) failed, continuing")
	}

	// 步骤 24: load_user_rails()
	// Python: await self.load_user_rails()
	c.deep.loadUserRails()

	// 存储 mode/subMode
	c.deep.mode = mode
	c.deep.subMode = subMode

	logger.Info(logComponent).
		Str("agent_name", c.deep.agentName).
		Str("mode", mode).
		Str("sub_mode", subMode).
		Bool("is_code_agent", c.deep.isCodeAgent).
		Msg("CodeAdapter CreateInstance completed")
	return nil
}

// ReloadAgentConfig 热重载配置，不重启进程。
// Python: JiuwenClawCodeAdapter._get_current_agent_rails() 覆写 (interface_code.py L836-848)
//
// Python 通过覆写 _get_current_agent_rails() 将 CodeAgentRail 纳入热重载范围。
// Go 使用组合模式，无法覆写 getter，因此在 ReloadAgentConfig 中额外调用 CodeAgentRail.Reload。
func (c *CodeAdapter) ReloadAgentConfig(ctx context.Context, configBase map[string]any, envOverrides map[string]any,
	targetSessionID string, reloadScopes []string) error {
	if err := c.deep.ReloadAgentConfig(ctx, configBase, envOverrides, targetSessionID, reloadScopes); err != nil {
		return err
	}

	// 16.11b: 对齐 interface_code.py:1789（幂等，guard 已注册/已移除）
	c.deep.syncSymphonyToolsForRuntime(configBase)

	// Python: _get_current_agent_rails() 覆写中追加 CodeAgentRail
	if c.codeAgentRail != nil {
		if car, ok := c.codeAgentRail.(*CodeAgentRail); ok && c.deep.instance != nil {
			if err := car.Reload(ctx, c.deep.instance); err != nil {
				logger.Warn(logComponent).
					Err(err).
					Msg("CodeAgentRail Reload failed, continuing")
			}
		}
	}

	return nil
}

// syncPaidSearchToolForRuntime 委托内嵌 DeepAdapter（Python 基类方法，Code 子类继承）。
// fanOutReloadToSessionAdapters 的 search 域小工具面刷新经此命中 code 会话 child。
func (c *CodeAdapter) syncPaidSearchToolForRuntime() {
	c.deep.syncPaidSearchToolForRuntime()
}

// ProcessMessageImpl 委托 DeepAdapter。
func (c *CodeAdapter) ProcessMessageImpl(ctx context.Context, req *schema.AgentRequest, inputs map[string]any) (*schema.AgentResponse, error) {
	return c.deep.ProcessMessageImpl(ctx, req, inputs)
}

// ProcessMessageStreamImpl 委托 DeepAdapter。
// DeliverSessionInput Code 模式不支持补充输入语义，统一拒绝。
// [Go 归属] Python deliver_session_input 只挂 DeepAdapter 侧；接口面收口后
// Code 侧给出明确错误（与 deliverSessionInputImpl 能力守卫文案一致）。
func (c *CodeAdapter) DeliverSessionInput(
	_ context.Context, _ *schema.AgentRequest, _ map[string]any,
) (<-chan *schema.AgentResponseChunk, error) {
	return nil, fmt.Errorf("active agent does not support supplemental input")
}

// ProcessMessageStreamImpl 委托 DeepAdapter 处理后端流式消息。
func (c *CodeAdapter) ProcessMessageStreamImpl(ctx context.Context, req *schema.AgentRequest, inputs map[string]any) (<-chan *schema.AgentResponseChunk, error) {
	return c.deep.ProcessMessageStreamImpl(ctx, req, inputs)
}

// ProcessInterrupt 委托 DeepAdapter。
func (c *CodeAdapter) ProcessInterrupt(ctx context.Context, req *schema.AgentRequest) (*schema.AgentResponse, error) {
	return c.deep.ProcessInterrupt(ctx, req)
}

// HandleUserAnswer 委托 DeepAdapter。
func (c *CodeAdapter) HandleUserAnswer(ctx context.Context, req *schema.AgentRequest) (*schema.AgentResponse, error) {
	return c.deep.HandleUserAnswer(ctx, req)
}

// HandleHeartbeat 委托 DeepAdapter。
func (c *CodeAdapter) HandleHeartbeat(ctx context.Context, req *schema.AgentRequest) (*schema.AgentResponse, error) {
	return c.deep.HandleHeartbeat(ctx, req)
}

// Cleanup 委托 DeepAdapter 清理适配器资源。
func (c *CodeAdapter) Cleanup() error {
	return c.deep.Cleanup()
}

// HasSessionRuntime 委托 DeepAdapter（Code 模式与会话运行时语义一致）。
// Python: JiuwenSwarmCodeAdapter 继承 JiuWenSwarmDeepAdapter，同理委托。
func (c *CodeAdapter) HasSessionRuntime(sessionID string) bool {
	if c.deep == nil {
		return false
	}
	return c.deep.HasSessionRuntime(sessionID)
}

// CleanupSessionAdapter 委托 DeepAdapter 清理该会话缓存。
func (c *CodeAdapter) CleanupSessionAdapter(sessionID string) bool {
	if c.deep == nil {
		return false
	}
	return c.deep.CleanupSessionAdapter(sessionID)
}

// ReleaseSubagentRuntimeForSession 委托 DeepAdapter 释放该会话常驻子代理。
// Python: JiuwenSwarmCodeAdapter 继承 JiuWenSwarmDeepAdapter，同理委托。
func (c *CodeAdapter) ReleaseSubagentRuntimeForSession(sessionID, reason string) error {
	if c.deep == nil {
		return nil
	}
	return c.deep.ReleaseSubagentRuntimeForSession(sessionID, reason)
}

// Instance 返回适配器持有的 DeepAgent 实例。
func (c *CodeAdapter) Instance() *harness.DeepAgent {
	if c.deep == nil {
		return nil
	}
	return c.deep.Instance()
}

// IsSessionScoped 委托 DeepAdapter。
// Python: JiuwenSwarmCodeAdapter 继承 JiuWenSwarmDeepAdapter，同理委托。
func (c *CodeAdapter) IsSessionScoped() bool {
	if c.deep == nil {
		return false
	}
	return c.deep.IsSessionScoped()
}

// MarkAsSessionScoped 委托 DeepAdapter。
func (c *CodeAdapter) MarkAsSessionScoped(sessionID string) {
	if c.deep != nil {
		c.deep.MarkAsSessionScoped(sessionID)
	}
}

// ConfigureProcessCliRun 委托给内嵌 DeepAdapter。
// Python: interface_deep.py:12421-12470 configure_process_cli_run
func (c *CodeAdapter) ConfigureProcessCliRun(ctx context.Context, maxTurns *int, hostTools []any) error {
	if c.deep == nil {
		return errors.New("code adapter is not initialized")
	}
	return c.deep.ConfigureProcessCliRun(ctx, maxTurns, hostTools)
}

// TakeProcessCliRunOptions 委托给内嵌 DeepAdapter。
// Python: interface_deep.py:18989-18992 取用即清空
func (c *CodeAdapter) TakeProcessCliRunOptions() *ProcessCliRunOptions {
	if c.deep == nil {
		return nil
	}
	return c.deep.TakeProcessCliRunOptions()
}

// GetLiveSessionInstance 委托 DeepAdapter。
func (c *CodeAdapter) GetLiveSessionInstance(sessionID string) *harness.DeepAgent {
	if c.deep == nil {
		return nil
	}
	return c.deep.GetLiveSessionInstance(sessionID)
}

// StartInteraction 委托 DeepAdapter。
func (c *CodeAdapter) StartInteraction(ctx context.Context, sessionID string) error {
	if c.deep == nil {
		return nil
	}
	return c.deep.StartInteraction(ctx, sessionID)
}

// HasActiveGoal 委托 DeepAdapter。
func (c *CodeAdapter) HasActiveGoal(sessionID string) bool {
	if c.deep == nil {
		return false
	}
	return c.deep.HasActiveGoal(sessionID)
}

// DispatchGoalControl 委托 DeepAdapter。
func (c *CodeAdapter) DispatchGoalControl(
	ctx context.Context, sessionID, action, objective string,
	overwriteConfirmed bool, tokenBudget, maxAttempts int,
) (map[string]any, error) {
	if c.deep == nil {
		return nil, nil
	}
	return c.deep.DispatchGoalControl(ctx, sessionID, action, objective,
		overwriteConfirmed, tokenBudget, maxAttempts)
}

// HandleSwarmflowReply 委托 DeepAdapter。
func (c *CodeAdapter) HandleSwarmflowReply(
	ctx context.Context, req *schema.AgentRequest,
) (*schema.AgentResponse, error) {
	if c.deep == nil {
		return nil, errors.New("code adapter deep is nil")
	}
	return c.deep.HandleSwarmflowReply(ctx, req)
}

// PendingInteractions 委托 DeepAdapter。
// EnsureInstance 委托给内层 DeepAdapter。
// Python: CodeAdapter 继承 JiuWenSwarmDeepAdapter，无需单独实现；
// Go 侧是具名组合，必须显式委托（规则 10）。
func (c *CodeAdapter) EnsureInstance(ctx context.Context) (*harness.DeepAgent, error) {
	if c.deep == nil {
		return nil, nil
	}
	return c.deep.EnsureInstance(ctx)
}

// EnsureLiveSessionInstance 委托给内层 DeepAdapter。
func (c *CodeAdapter) EnsureLiveSessionInstance(ctx context.Context, sessionID string) (*harness.DeepAgent, error) {
	if c.deep == nil {
		return nil, nil
	}
	return c.deep.EnsureLiveSessionInstance(ctx, sessionID)
}

// PlanStateAccessor 委托给内层 DeepAdapter。
// 缺了它 code 模式的 plan 状态读写会整体失效。
func (c *CodeAdapter) PlanStateAccessor() schema.PlanStateAccessor {
	if c.deep == nil {
		return nil
	}
	return c.deep.PlanStateAccessor()
}

// PendingInteractions 委托给内层 DeepAdapter，返回会话里待处理的交互项。
// 内层缺失（未装配）时返回空结果，不报错。
func (c *CodeAdapter) PendingInteractions(sessionID string) ([]map[string]any, error) {
	if c.deep == nil {
		return nil, nil
	}
	return c.deep.PendingInteractions(sessionID)
}

// CompressContext 委托 DeepAdapter 的 ContextCompressor 接口。
func (c *CodeAdapter) CompressContext(ctx context.Context, sessionID string, session sessioninterfaces.SessionFacade, returnState bool, processorTypes []string) (map[string]any, error) {
	return c.deep.CompressContext(ctx, sessionID, session, returnState, processorTypes)
}

// GetContextUsage 委托 DeepAdapter 的 ContextCompressor 接口。
func (c *CodeAdapter) GetContextUsage(ctx context.Context, sessionID string) (map[string]any, error) {
	return c.deep.GetContextUsage(ctx, sessionID)
}

// GenerateRecap 委托 DeepAdapter 的 ContextCompressor 接口。
func (c *CodeAdapter) GenerateRecap(ctx context.Context, sessionID string) (map[string]any, error) {
	return c.deep.GenerateRecap(ctx, sessionID)
}

// TryStartDreaming 委托 DeepAdapter 的 DreamingController 接口。
func (c *CodeAdapter) TryStartDreaming(ctx context.Context, busyChecker func() bool) error {
	return c.deep.TryStartDreaming(ctx, busyChecker)
}

// TryStopDreaming 委托 DeepAdapter 的 DreamingController 接口。
func (c *CodeAdapter) TryStopDreaming(ctx context.Context) error {
	return c.deep.TryStopDreaming(ctx)
}

// SwitchMode 委托 DeepAdapter 的模式切换（含 session 生命周期）。
func (c *CodeAdapter) SwitchMode(ctx context.Context, sessionID, subMode string) error {
	return c.deep.SwitchMode(ctx, sessionID, subMode)
}

// AbortOnGatewayDisconnect 委托 DeepAdapter 的 GatewayDisconnectHandler 接口。
func (c *CodeAdapter) AbortOnGatewayDisconnect(ctx context.Context) {
	c.deep.AbortOnGatewayDisconnect(ctx)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// updateRailsForMode 覆写 DeepAdapter：Code 语义下管理 Rail 生命周期。
// Python: JiuwenClawCodeAdapter._update_rails_for_mode() — 完全覆写（不调 super）
// **不判 mode**：CodeAdapter 实例只由 factory 在 mode=="code" 时创建（team 成员同属
// code 族），Python 侧同样不对 mode 设门控。历史缺陷：此处曾有 `if mode != "code"`
// 门控，而真实入参是 canonical 串 "code.normal"/"code.plan"/"code.team"
// （handle_message 的 writeCanonicalMode 回写），门控恒真 → 每条消息都回落到
// DeepAdapter.updateAgentModeRails，卸载 SubagentRail 且永不重建。
// Code 模式：卸载 TaskPlanningRail/SkillEvolutionRail；对 SubagentRail/
// ProjectMemoryRail/CodingMemoryRail 做「缺失则重建注册」（Python 同款三段）。
func (c *CodeAdapter) updateRailsForMode(ctx context.Context, mode string) {
	// 1. 卸载非 code 专属 rails（Python rail_specs 只含这两项）
	// 防御：Code profile 绝不挂载内置 TTSE rail（interface_code.py:2218）。
	if c.deep != nil && c.deep.ttseRailSnapshot() != nil {
		c.deep.unconfigureTTSERail(ctx)
	}
	if c.deep.taskPlanningRail != nil && c.deep.instance != nil {
		if err := c.deep.instance.UnregisterRail(ctx, c.deep.taskPlanningRail); err != nil {
			logger.Error(logComponent).Err(err).Str("rail", "TaskPlanningRail").Msg("Failed to unregister Rail")
		} else {
			logger.Info(logComponent).Str("mode", mode).Str("rail", "TaskPlanningRail").Msg("Rail unregistered (Code mode)")
		}
		c.deep.taskPlanningRail = nil
	}
	if rail := c.deep.skillEvolutionRailSnapshot(); rail != nil && c.deep.instance != nil {
		if err := c.deep.instance.UnregisterRail(ctx, rail); err != nil {
			logger.Error(logComponent).Err(err).Str("rail", "SkillEvolutionRail").Msg("Failed to unregister Rail")
		} else {
			logger.Info(logComponent).Str("mode", mode).Str("rail", "SkillEvolutionRail").Msg("Rail unregistered (Code mode)")
		}
		c.deep.setSkillEvolutionRail(nil)
	}

	// 2. SubagentRail — code 模式保留（task_tool 派发 explore/plan 子代理）；缺失则重建
	if c.deep.subagentRail == nil && c.deep.instance != nil {
		rail := c.deep.buildSubagentRail()
		if err := c.deep.instance.RegisterRail(ctx, rail); err != nil {
			logger.Error(logComponent).Err(err).Str("rail", "SubagentRail").Msg("Failed to register Rail")
		} else {
			c.deep.subagentRail = rail
			logger.Info(logComponent).Str("mode", mode).Str("rail", "SubagentRail").Msg("SubagentRail (re)registered (Code mode)")
		}
	}

	// 3. ProjectMemoryRail — code 模式始终挂载；缺失则重建
	if c.projectMemoryRail == nil && c.deep.instance != nil {
		rail := c.buildProjectMemoryRail()
		if err := c.deep.instance.RegisterRail(ctx, rail); err != nil {
			logger.Error(logComponent).Err(err).Str("rail", "ProjectMemoryRail").Msg("Failed to register Rail")
		} else {
			c.projectMemoryRail = rail
			logger.Info(logComponent).Str("mode", mode).Str("rail", "ProjectMemoryRail").Msg("ProjectMemoryRail (re)registered (Code mode)")
		}
	}

	// 4. CodingMemoryRail — code 模式始终挂载；缺失则重建
	if c.codingMemoryRail == nil && c.deep.instance != nil {
		rail := c.buildCodingMemoryRail()
		if rail != nil {
			if err := c.deep.instance.RegisterRail(ctx, rail); err != nil {
				logger.Error(logComponent).Err(err).Str("rail", "CodingMemoryRail").Msg("Failed to register Rail")
			} else {
				c.codingMemoryRail = rail
				logger.Info(logComponent).Str("mode", mode).Str("rail", "CodingMemoryRail").Msg("CodingMemoryRail (re)registered (Code mode)")
			}
		}
	}
}

// resolvePromptLanguage 覆写 DeepAdapter，code 模式强制英文。
// Python: JiuwenClawCodeAdapter._resolve_prompt_language() → "en"
func (c *CodeAdapter) resolvePromptLanguage() string {
	return "en"
}

// resolveRuntimeLanguage 覆写 DeepAdapter，code 模式运行时语言。
// Python: JiuwenClawCodeAdapter._resolve_runtime_language() → self._runtime_language_override or "en"
func (c *CodeAdapter) resolveRuntimeLanguage() string {
	if c.runtimeLanguageOverride != "" {
		return c.runtimeLanguageOverride
	}
	return "en"
}

// resolveOutputLanguage 解析用户偏好输出语言，用于 RuntimeState 显示。
// 与 resolveRuntimeLanguage 不同：code 模式运行时语言固定 "en"，但输出语言遵循用户偏好。
// Python: JiuwenClawCodeAdapter._resolve_output_language() → ResolveLanguage(preferred_language)
func (c *CodeAdapter) resolveOutputLanguage() string {
	return c.deep.resolveRuntimeLanguage()
}

// updatePromptForMode 覆写 DeepAdapter，按 code 模式的运行时语言刷新提示词语言。
// Python: JiuwenClawCodeAdapter 经 _update_prompt_for_mode(mode, resolved_language) 传入
// self._resolve_runtime_language()（code 族固定 en 或 runtime_language_override）。
// Go 无虚方法派发：DeepAdapter.updatePromptForMode 内部调 d.resolveRuntimeLanguage()，
// 取到的是 Deep 的偏好语言（默认 cn），会把 code 模式提示词整体降级为中文。
// 因此必须在 CodeAdapter 侧覆写并由 CodeAdapter 自己调用。
func (c *CodeAdapter) updatePromptForMode(mode string) {
	// Python: resolved_language = self._resolve_runtime_language()
	resolvedLanguage := c.resolveRuntimeLanguage()

	// Python: if self._instance.system_prompt_builder is not None:
	//             builder.language = resolved_language
	if c.deep.instance != nil {
		if spb := c.deep.instance.SystemPromptBuilder(); spb != nil {
			spb.SetLanguage(resolvedLanguage)
		}
		// Python: if self._instance.deep_config is not None:
		//             deep_config.language = resolved_language
		if deepCfg := c.deep.instance.DeepConfig(); deepCfg != nil {
			deepCfg.Language = resolvedLanguage
		}
	}

	logger.Info(logComponent).
		Str("mode", mode).
		Str("language", resolvedLanguage).
		Msg("CodeAdapter updatePromptForMode completed")
}

// updateRuntimeConfig 覆写 DeepAdapter，Code 模式 runtime config。
// Python: JiuwenClawCodeAdapter._update_runtime_config() — 完全覆写（不调 super）
// 与 DeepAdapter.updateRuntimeConfig 的关键差异：
//  1. SetForceEnglish(c.forceEnglishRuntimePrompt) — Code 模式强制英文 section
//  2. writeRuntimeStateYAML 用 resolveOutputLanguage() 而非 resolvedLanguage
//  3. ⤴️ 已回填：ProjectMemoryRail 语言/trusted_dirs 同步（:690）、
//     updateToolsForMode（:699）、updateSessionTools（:701）、refreshAcpRuntimeTools（:704）
func (c *CodeAdapter) updateRuntimeConfig(ctx context.Context, config *runtimeConfig) {
	if config == nil {
		return
	}

	// 步骤 1: CWD 种子
	// Python: self._seed_runtime_cwd(runtime_config.cwd or ...)
	if config.CWD != "" {
		c.deep.seedRuntimeCwd(ctx, config.CWD)
	}

	// 步骤 2: language — CodeAdapter 自己的 resolveRuntimeLanguage
	// Python: resolved_language = self._resolve_runtime_language()
	resolvedLanguage := c.resolveRuntimeLanguage()

	// 步骤 3: channel 解析
	// Python: resolved_channel = str(runtime_config.channel_id or self._resolve_prompt_channel(session_id) or "web").strip() or "web"
	resolvedChannel := commonrails.FirstNonEmpty(
		config.ChannelID,
		resolvePromptChannel(config.SessionID),
		"web",
	)

	// 步骤 4: 写 runtime_state.yaml
	// Python CodeAdapter 差异: self._write_runtime_state(language=self._resolve_output_language(), ...)
	outputLanguage := c.resolveOutputLanguage()
	c.deep.writeRuntimeStateYAML(
		ctx,
		config.SessionID,
		config.Mode,
		outputLanguage,
		resolvedChannel,
		config.ProjectDir,
	)

	// 步骤 5: RuntimePromptRail 7 个 setter
	// Python: if self._runtime_prompt_rail: self._runtime_prompt_rail.set_language(resolved_language) ...
	if c.deep.runtimePromptRail != nil {
		c.deep.runtimePromptRail.SetLanguage(resolvedLanguage)
		c.deep.runtimePromptRail.SetForceEnglish(c.forceEnglishRuntimePrompt)
		c.deep.runtimePromptRail.SetChannel(resolvedChannel)
		c.deep.runtimePromptRail.SetTrustedDirs(config.TrustedDirs)
		c.deep.runtimePromptRail.SetSessionID(config.SessionID)
		c.deep.runtimePromptRail.SetRuntimePaths(config.CWD, config.ProjectDir, "", "", "", "")
		c.deep.runtimePromptRail.SetModelName(c.deep.resolveModelName())
		c.deep.runtimePromptRail.SetMode(config.Mode)
	}

	// 步骤 6: updatePromptForMode
	// Python: self._update_prompt_for_mode(runtime_config.mode, resolved_language)
	// 注意：必须走 CodeAdapter 自己的方法（Go 无虚方法派发，DeepAdapter 内部取的是
	// Deep 的偏好语言，会把 code 模式提示词降级为中文）
	c.updatePromptForMode(config.Mode)

	// 步骤 7: rail 模式切换
	// Python: await self._update_rails_for_mode(runtime_config.mode)
	c.updateRailsForMode(ctx, config.Mode)

	// ⤴️ 10.6.7: ProjectMemoryRail 语言同步 + trusted_dirs 注入
	// Python: if self._project_memory_rail is not None:
	//   self._project_memory_rail.set_language(resolved_language)
	//   if runtime_config.trusted_dirs:
	//     self._project_memory_rail.set_additional_directories(runtime_config.trusted_dirs)
	if c.projectMemoryRail != nil {
		c.projectMemoryRail.SetLanguage(resolvedLanguage)
		if len(config.TrustedDirs) > 0 {
			c.projectMemoryRail.SetAdditionalDirectories(config.TrustedDirs)
		}
	}

	// 步骤 7.4-7.5: tools/session 更新（Python interface_code.py L898-904 覆写版调用序）
	// Python: await self._update_tools_for_mode(runtime_config.mode, runtime_config.session_id, runtime_config.request_id)
	c.deep.updateToolsForMode(ctx, config)
	// Python: await self._update_session_tools(runtime_config.session_id, runtime_config.request_id, channel_id=runtime_config.channel_id)
	c.deep.updateSessionTools(ctx, config)
	// ⤴️ _refresh_acp_runtime_tools（10.6.24d 回填点③，code 侧）
	// Python: self._refresh_acp_runtime_tools(runtime_config.session_id, ...) (interface_code.py L905)
	c.deep.refreshAcpRuntimeTools(config)

	// user_todos channel per-request sync（Python L913-927）
	// workspace 设置 + 注册（channel 经 ctx 读取，偏差#5；Python ImportError 静默 →
	// Go 无导入失败概念，agentWorkspaceDir 为空时跳过）
	if c.deep.agentWorkspaceDir != "" && c.deep.instance != nil {
		swarmtools.SetGlobalWorkspaceDir(c.deep.agentWorkspaceDir)
		for _, ut := range swarmtools.GetDecoratedTools() {
			// Python: _register_shared_tool（mark_stateless + register_tool 共享语义）+ ability_manager.add
			ut.Card().Stateless = true
			c.deep.instance.AbilityManager().AddAbility(ut.Card(), ut)
		}
	}

	logger.Info(logComponent).
		Str("cwd", config.CWD).
		Str("language", resolvedLanguage).
		Str("output_language", outputLanguage).
		Str("channel", resolvedChannel).
		Str("mode", config.Mode).
		Bool("force_english", c.forceEnglishRuntimePrompt).
		Msg("CodeAdapter.updateRuntimeConfig completed")
}

// buildConfiguredSubagents 覆写 DeepAdapter，code 模式固定挂载 explore/plan/code 子代理。
// Python: JiuwenClawCodeAdapter._build_configured_subagents()
func (c *CodeAdapter) buildConfiguredSubagents(config map[string]any, configBase map[string]any) ([]hschema.SubagentSpec, bool) {
	var specs []hschema.SubagentSpec
	resolvedLanguage := c.resolveRuntimeLanguage()
	workspaceDir := c.deep.workspaceDir
	if workspaceDir == "" {
		workspaceDir = "./"
	}
	subagentsCfg, _ := config["subagents"].(map[string]any)

	// 迭代上限两段回退（对齐 Python parse_int 语义）：
	// Python: parse_int(cfg.get("max_iterations"), parse_int(react_cfg.get("max_iterations"), 100))
	// （interface_code.py:2541-2543/2559-2561/2586-2588）——explore/plan/code
	// 三个子代理均以 react.max_iterations 为基准，终值 100。
	defaultMaxIterations := parseIntAny(config["max_iterations"], 100)
	exploreAgentCfg, _ := subagentsCfg["explore_agent"].(map[string]any)
	planAgentCfg, _ := subagentsCfg["plan_agent"].(map[string]any)
	codeAgentCfg, _ := subagentsCfg["code_agent"].(map[string]any)
	exploreMaxIterations := parseIntAny(exploreAgentCfg["max_iterations"], defaultMaxIterations)
	planMaxIterations := parseIntAny(planAgentCfg["max_iterations"], defaultMaxIterations)

	// ── 固定挂载：explore_agent ──
	// Python: explore_agent 始终启用
	exploreParams := &hschema.SubagentCreateParams{
		Model:         c.deep.modelSnapshot(),
		Language:      resolvedLanguage,
		Workspace:     hworkspace.NewWorkspace(workspaceDir, resolvedLanguage),
		MaxIterations: exploreMaxIterations,
	}
	exploreCfg := subagents.BuildExploreAgentConfig(c.deep.modelSnapshot(), exploreParams)
	if exploreCfg != nil {
		// Python: factory_kwargs = {"auto_create_workspace": False}
		// 注：Go 的 SubAgentConfig 没有 AutoCreateWorkspace 字段，
		// 通过 FactoryKwargs 传递
		if exploreCfg.FactoryKwargs == nil {
			exploreCfg.FactoryKwargs = make(map[string]any)
		}
		exploreCfg.FactoryKwargs["auto_create_workspace"] = false
		specs = append(specs, exploreCfg)
	}

	// ── 固定挂载：plan_agent ──
	// Python: plan_agent 始终启用
	planParams := &hschema.SubagentCreateParams{
		Model:         c.deep.modelSnapshot(),
		Language:      resolvedLanguage,
		Workspace:     hworkspace.NewWorkspace(workspaceDir, resolvedLanguage),
		MaxIterations: planMaxIterations,
	}
	planCfg := subagents.BuildPlanAgentConfig(c.deep.modelSnapshot(), planParams)
	if planCfg != nil {
		// Python: factory_kwargs = {"auto_create_workspace": False}
		if planCfg.FactoryKwargs == nil {
			planCfg.FactoryKwargs = make(map[string]any)
		}
		planCfg.FactoryKwargs["auto_create_workspace"] = false
		specs = append(specs, planCfg)
	}

	// ── 按配置启用：code_agent ──
	// Python: code_agent 按配置启用
	if c.isSubagentExplicitlyEnabled(subagentsCfg, "code_agent") {
		codeParams := &hschema.SubagentCreateParams{
			Model:     c.deep.modelSnapshot(),
			Language:  resolvedLanguage,
			Workspace: hworkspace.NewWorkspace(workspaceDir, resolvedLanguage),
			// Python: interface_code.py:718-722
			// parse_int(code_agent_cfg.get("max_iterations"), react_cfg.get("max_iterations", 15))
			MaxIterations: parseIntAny(codeAgentCfg["max_iterations"], defaultMaxIterations),
		}
		codeCfg := subagents.BuildCodeAgentConfig(c.deep.modelSnapshot(), codeParams)
		if codeCfg != nil {
			// Python: factory_kwargs = {"auto_create_workspace": False}
			if codeCfg.FactoryKwargs == nil {
				codeCfg.FactoryKwargs = make(map[string]any)
			}
			codeCfg.FactoryKwargs["auto_create_workspace"] = false
			// ⤴️ 7.8: CodingMemoryRail 条件注入
			// Python: if coding_memory_rail is not None: code_agent_rails = [SysOperationRail(), coding_memory_rail]
			if c.codingMemoryRail != nil {
				// Python: code_agent_rails = [SysOperationRail(), coding_memory_rail]
				codeAgentRails := []sainterfaces.AgentRail{
					c.deep.buildFilesystemRail(false),
					c.codingMemoryRail,
				}
				codeCfg.Rails = codeAgentRails
			}
			specs = append(specs, codeCfg)
		}
	}

	// ── 按配置启用：browser_agent ──
	// Python: interface_code.py:731-760
	browserAgentCfg, _ := subagentsCfg["browser_agent"].(map[string]any)
	if c.deep.browserRuntimeEnabled() {
		if cfg := c.deep.buildBrowserSubagentSpec(c.deep.modelSnapshot(), config, configBase, browserAgentCfg); cfg != nil {
			specs = append(specs, cfg)
		}
	} else if subagentsCfg != nil && len(browserAgentCfg) > 0 {
		logger.Info(logComponent).
			Msg("browser_agent config detected but browser runtime is not enabled; skipping browser subagent registration")
	}

	// ── 按配置启用：research_agent ──
	// 有意的 Go 额外能力：Python code 模式（interface_code.py:659-757）不注册 research_agent。
	// 测试 TestCodeAdapterBuildConfiguredSubagents_ResearchAgent保留 锁定该行为。
	if c.isSubagentExplicitlyEnabled(subagentsCfg, "research_agent") {
		params := c.deep.buildResearchSubagentParams(config, configBase)
		cfg := subagents.BuildResearchAgentConfig(c.deep.modelSnapshot(), params)
		if cfg != nil {
			specs = append(specs, cfg)
		}
	}

	logger.Info(logComponent).
		Int("subagent_count", len(specs)).
		Msg("CodeAdapter buildConfiguredSubagents completed")

	// Python: return subagents, False (should_add_general = False)
	return specs, false
}

// isSubagentExplicitlyEnabled 检查子代理是否通过配置显式启用。委托 DeepAdapter。
func (c *CodeAdapter) isSubagentExplicitlyEnabled(subagentsCfg map[string]any, name string) bool {
	return c.deep.isSubagentExplicitlyEnabled(subagentsCfg, name)
}

// getToolCards 覆写 DeepAdapter，code 模式从 config.yaml::modes.code.tools 读取工具列表。
// Python: JiuwenClawCodeAdapter._get_tool_cards() → build_code_tool_cards()
func (c *CodeAdapter) getToolCards(agentID string) []*tool.ToolCard {
	var toolCards []*tool.ToolCard
	resolvedLanguage := c.resolveRuntimeLanguage()

	// 从 configBase 中读取 modes.code.tools 配置
	configuredTools := c.getCodeModeTools()

	// Python: _TOOL_BUILD_NAMES 映射
	for _, toolName := range configuredTools {
		switch toolName {
		case "web_free_search":
			freeSearchTool := web_tools.NewWebFreeSearchTool(resolvedLanguage, agentID)
			if err := runner.GetResourceMgr().AddTool(freeSearchTool); err != nil {
				logger.Warn(logComponent).Err(err).Str("tool", toolName).Msg("Failed to register tool to ResourceMgr")
			}
			toolCards = append(toolCards, freeSearchTool.Card())
		case "web_fetch_webpage":
			fetchTool := web_tools.NewWebFetchWebpageTool(resolvedLanguage, agentID)
			if err := runner.GetResourceMgr().AddTool(fetchTool); err != nil {
				logger.Warn(logComponent).Err(err).Str("tool", toolName).Msg("Failed to register tool to ResourceMgr")
			}
			toolCards = append(toolCards, fetchTool.Card())
		case "web_paid_search":
			if web_tools.IsPaidSearchEnabled() {
				paidSearchTool := web_tools.NewWebPaidSearchTool(resolvedLanguage, agentID)
				if err := runner.GetResourceMgr().AddTool(paidSearchTool); err != nil {
					logger.Warn(logComponent).Err(err).Str("tool", toolName).Msg("Failed to register tool to ResourceMgr")
				}
				toolCards = append(toolCards, paidSearchTool.Card())
			}
		case "user_todos":
			// Python: _build_user_todos_tool（L1008-1022）——workspace 设置 + 返回工具
			// Python L948-956: build_code_tool_cards 统一判存注册后 append 卡片
			if c.deep.agentWorkspaceDir != "" {
				swarmtools.SetGlobalWorkspaceDir(c.deep.agentWorkspaceDir)
			}
			for _, ut := range swarmtools.GetDecoratedTools() {
				// Python: _register_shared_tool（mark_stateless + register_tool 共享语义）
				ut.Card().Stateless = true
				if rm := runner.GetResourceMgr(); rm != nil {
					if aerr := rm.AddTool(ut, resources_manager.WithSkipIfExists()); aerr != nil {
						logger.Warn(logComponent).Err(aerr).Str("tool", "user_todos").Msg("Failed to register tool to ResourceMgr")
						continue
					}
				}
				toolCards = append(toolCards, ut.Card())
			}
		case "skill_toolkit":
			// Python: JiuwenClawCodeAdapter._build_skill_toolkit(agent_id)
			// 构建 SkillToolkit 并注册到 ResourceMgr，与 Deep 模式步骤 9 逻辑一致
			if c.deep.skillManager != nil {
				skillToolkit := skilltools.NewSkillToolkit(c.deep.skillManager)
				// 安装/卸载技能后重载技能 rail 并清会话基线
				skillToolkit.SetSkillsChangedHook(c.deep.RefreshSkillRails)
				for _, t := range skillToolkit.GetTools() {
					existing, _ := runner.GetResourceMgr().GetTool([]string{t.Card().ID})
					if len(existing) == 0 {
						if err := runner.GetResourceMgr().AddTool(t); err != nil {
							logger.Warn(logComponent).Err(err).Str("tool", "skill_toolkit").Msg("Failed to register tool to ResourceMgr")
						}
					}
					toolCards = append(toolCards, t.Card())
				}
				logger.Info(logComponent).Msg("CodeAdapter: SkillToolkit registered")
			}
		case "acp_chat":
			// Python: _build_acp_chat_tool（L1037-1043）——getToolCards 步骤 10 同构
			// ⤴️ 10.6.24d 回填点②：acp_agents 非空时注册（空时 Python 返回 None → 跳过）
			if acpCfg, ok := c.deep.configBaseSnapshot()["acp_agents"].(map[string]any); ok && len(acpCfg) > 0 {
				acpChat := acpchat.NewAcpChatTool(c.deep.configBaseSnapshot())
				for _, at := range acpChat.GetTools() {
					if existing, gerr := runner.GetResourceMgr().GetTool([]string{at.Card().ID}); gerr != nil || len(existing) == 0 {
						if aerr := runner.GetResourceMgr().AddTool(at); aerr != nil {
							logger.Warn(logComponent).Err(aerr).Str("tool", "acp_chat").
								Msg("Failed to register tool to ResourceMgr")
							continue
						}
					}
					toolCards = append(toolCards, at.Card())
				}
			}
		default:
			logger.Warn(logComponent).Str("tool", toolName).Msg("Unknown code mode tool name, skipping")
		}
	}

	// 如果配置为空，使用默认工具集（对齐 DeepAdapter 的 web search 工具）
	if len(configuredTools) == 0 {
		toolCards = c.deep.getToolCards(agentID)
	}

	logger.Info(logComponent).
		Int("tool_count", len(toolCards)).
		Msg("CodeAdapter getToolCards completed")
	return toolCards
}

// getCodeModeTools 从 configBase 中读取 modes.code.tools 配置
func (c *CodeAdapter) getCodeModeTools() []string {
	if c.deep.configCacheSnapshot() == nil {
		return nil
	}
	modes, ok := c.deep.configCacheSnapshot()["modes"].(map[string]any)
	if !ok {
		return nil
	}
	codeMode, ok := modes["code"].(map[string]any)
	if !ok {
		return nil
	}
	toolsRaw, ok := codeMode["tools"].([]any)
	if !ok {
		return nil
	}
	var tools []string
	for _, t := range toolsRaw {
		if s, ok := t.(string); ok {
			tools = append(tools, s)
		}
	}
	return tools
}

// resolveEmbeddingConfig 从 configBase 顶层 embed 段解析嵌入配置。
// Python: create_coding_memory_rail() (interface_code.py:114-134)
//
// 从 config 顶层 embed 段解析 embed_api_key/embed_base_url/embed_model，
// 配置不完整时返回 EmbeddingConfig（api_key 为空），让 Rail 降级到 fallback provider。
// 注意：读 configBase 顶层（对齐 Python config.get("embed")），不是 react 段的 configCache
// ——默认 config.yaml 顶层即有 embed 段（resources/config.yaml L350）。
func (c *CodeAdapter) resolveEmbeddingConfig() *embedding.EmbeddingConfig {
	embedRaw, ok := c.deep.configBaseSnapshot()["embed"]
	if !ok {
		return nil
	}
	embedConfig, ok := embedRaw.(map[string]any)
	if !ok {
		return nil
	}

	apiKey, _ := embedConfig["embed_api_key"].(string)
	baseURL, _ := embedConfig["embed_base_url"].(string)
	if baseURL == "" {
		baseURL, _ = embedConfig["embed_api_base"].(string)
	}
	modelName, _ := embedConfig["embed_model"].(string)
	if modelName == "" {
		modelName = "text-embedding-v3"
	}

	// Python: 即使配置不完整也返回 EmbeddingConfig（api_key 为空时降级）
	return &embedding.EmbeddingConfig{
		ModelName: modelName,
		BaseURL:   baseURL,
		APIKey:    apiKey,
	}
}

// buildCodeAgentRails 构建 Code 模式 Agent Rails 列表。
// Python: JiuwenClawCodeAdapter._build_agent_rails(config, config_base, mode="code")
//
// Code 模式固定 Rails 列表（对齐 Python _RailBuildInfo）+ 动态 Rails from config。
// 未实现的 Rail builder 返回 nil，通过 nil 检查自动跳过。
func (c *CodeAdapter) buildCodeAgentRails(config map[string]any, configBase map[string]any) []sainterfaces.AgentRail {
	var railsList []sainterfaces.AgentRail

	// ─── 固定 Rails — code 模式特有 ───
	// Python: rail_infos = [...] 中的固定列表

	// 1: RuntimePromptRail（运行时提示词护栏）
	if rp := c.deep.buildRuntimePromptRail(); rp != nil {
		c.deep.runtimePromptRail = rp
		railsList = append(railsList, rp)
	}

	// 2: ResponsePromptRail（响应提示词护栏）
	if resp := c.deep.buildResponsePromptRail(); resp != nil {
		c.deep.responsePromptRail = resp
		railsList = append(railsList, resp)
	}

	// 2.5: SymphonyOrchestrationRail（Python: interface_code.py:1879-1880）
	if sr := c.deep.buildSymphonyOrchestrationRail(configBase); sr != nil {
		c.deep.symphonyOrchestrationRail = sr
		railsList = append(railsList, sr)
	}

	// 3: 权限 rail 组 —— 队列 + 三个 root rail（9.90c 五文件的装配点）
	// Python: permission_rail_group.build_permission_group(...) → PermissionRailGroup
	//
	// 三个 root rail 共享**同一个** RootPermissionQueue 实例：号码牌由
	// RootPermissionQueueRail 发出、卡由它写入，RootContextRail 与
	// RootPermissionCompletionRail 读同一队列。各自 new 会互相看不见。
	permissionQueue := permissionsrails.NewRootPermissionQueue(nil)
	rootContextRail, err := permissionsrails.NewRootContextRail(
		permissionQueue, nil, nil, nil)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("RootContextRail creation failed")
		rootContextRail = nil
	} else {
		railsList = append(railsList, rootContextRail)
	}
	railsList = append(railsList,
		permissionsrails.NewRootPermissionQueueRail(permissionQueue, nil))
	railsList = append(railsList,
		permissionsrails.NewRootPermissionCompletionRail(permissionQueue))
	logger.Info(logComponent).
		Bool("root_context_rail", rootContextRail != nil).
		Msg("permission rail group assembled")

	// 4: StreamEventRail（流事件护栏）
	// 注入同一个队列，供中断快照投影与清理范围校验使用
	if se := c.deep.buildStreamEventRail(); se != nil {
		se.SetRootPermissionQueue(permissionQueue)
		// 中断投影实现由 permissions 包提供：rails ↔ permissions 有环
		// （permissions 已 import rails），故用回调桥接，此处负责接线。
		se.SetInterruptionProjectionDeps(commonrails.InterruptionProjectionDeps{
			ProjectCompleteInterruption: permissionsrails.ProjectCompleteInterruption,
		})
		c.deep.streamEventRail = se
		railsList = append(railsList, se)
	}

	// 4: SecurityRail（安全护栏）
	if sec := c.deep.buildSecurityRail(configBase); sec != nil {
		c.deep.securityRail = sec
		railsList = append(railsList, sec)
	}

	// 5: LspRail（LSP 护栏）
	// ⤵️ 9.17: LspRail 尚未实现（依赖 openjiuwen/harness/lsp/ 子系统）
	if lsp := c.buildLspRail(); lsp != nil {
		c.lspRail = lsp
		railsList = append(railsList, lsp)
	}

	// 6: ProjectMemoryRail（项目记忆护栏）
	// ⤴️ 10.6.7: ProjectMemoryRail 实现
	if pm := c.buildProjectMemoryRail(); pm != nil {
		c.projectMemoryRail = pm
		railsList = append(railsList, pm)
	}

	// 7: PermissionInterruptRail（权限中断护栏）
	// ✅ 已回填：PermissionInterruptRail
	if perm := c.buildPermissionRail(configBase, nil, ""); perm != nil {
		c.deep.permissionRail = perm
		railsList = append(railsList, perm)
	}

	// 8: FileSystemRail / SysOperationRail（文件系统护栏）
	fs := c.deep.buildFilesystemRail(false)
	if fs != nil {
		c.deep.filesystemRail = fs
		railsList = append(railsList, fs)
	}

	// 9: CodingMemoryRail（编程记忆护栏）
	// buildCodingMemoryRail 永远返回非 nil（构造器无条件返回），无需 nil 检查
	c.codingMemoryRail = c.buildCodingMemoryRail()
	railsList = append(railsList, c.codingMemoryRail)

	// 10: AgentModeRail（Agent 模式护栏）
	am := c.deep.buildAgentModeRail(codePlanAllowedTools)
	if am != nil {
		railsList = append(railsList, am)
	}

	// 11: StructuredAskUserRail（结构化询问护栏）
	// ✅ 10.6.3: StructuredAskUserRail 已实现
	if sau := c.buildStructuredAskUserRail(configBase); sau != nil {
		railsList = append(railsList, sau)
	}

	// 12: ConfirmInterruptRail（确认中断护栏）
	// buildConfirmInterruptRail 永远返回非 nil，无需 nil 检查
	ci := c.buildConfirmInterruptRail()
	railsList = append(railsList, ci)

	// 13: ContextProcessorRail（上下文处理器护栏）
	cp := c.deep.buildContextProcessorRail(c.deep.configCacheSnapshot())
	c.deep.contextProcessorRail = cp
	railsList = append(railsList, cp)

	// 14: CodeAgentRail（Code Agent 护栏）
	if car := c.buildCodeAgentRail(); car != nil {
		c.codeAgentRail = car
		railsList = append(railsList, car)
	}

	// 15: CodeTaskPlanningRail（code 模式 todo 护栏：CC 文案 + 10/10 提醒）
	// Python: _RailBuildInfo("_code_task_planning_rail", self._build_code_task_planning_rail)
	if ctp := c.buildCodeTaskPlanningRail(); ctp != nil {
		c.codeTaskPlanningRail = ctp
		railsList = append(railsList, ctp)
	}

	// ─── 动态 Rails — 从 config.yaml::modes.code.rails 读取 ───
	// Python: for rail_name in configured_rails
	c.appendDynamicRails(configBase, &railsList)

	// ─── UserHookRail — 用户配置的 hooks ───
	// Python: try/except 包裹注册流程，失败时 warning 并继续
	func() {
		defer func() {
			if r := recover(); r != nil {
				logger.Warn(logComponent).Any("panic", r).
					Msg("UserHookRail load failed, skipping")
			}
		}()
		hooksCfg := hookscfg.LoadHooksConfig(configBase)
		if len(hooksCfg.Events) > 0 {
			userHookRail := serverhooks.NewUserHookRail(*hooksCfg)
			railsList = append(railsList, userHookRail)
			logger.Info(logComponent).Int("event_types", len(hooksCfg.Events)).Msg("UserHookRail loaded")
		}
	}()

	logger.Info(logComponent).
		Str("mode", "code").
		Int("rails_count", len(railsList)).
		Msg("buildCodeAgentRails completed")

	return railsList
}

// appendDynamicRails 从 config.yaml::modes.code.rails 读取动态 Rails 并追加。
// Python: for rail_name in configured_rails
func (c *CodeAdapter) appendDynamicRails(configBase map[string]any, railsList *[]sainterfaces.AgentRail) {
	modesCfg, _ := configBase["modes"].(map[string]any)
	codeCfg, _ := modesCfg["code"].(map[string]any)
	configuredRails, _ := codeCfg["rails"].([]any)

	for _, railNameRaw := range configuredRails {
		railName, ok := railNameRaw.(string)
		if !ok {
			continue
		}

		// 跳过已在固定列表中的 rail
		if codeFixedRailNames[railName] {
			logger.Info(logComponent).Str("rail_name", railName).
				Msg("dynamic Rail already in fixed set, skipping")
			continue
		}

		// MemoryRail 不支持 code 模式
		if railName == "MemoryRail" {
			logger.Warn(logComponent).Str("rail_name", railName).
				Msg("MemoryRail not supported in code mode, use CodingMemoryRail instead, skipping")
			continue
		}

		// 查找 builder 方法名
		methodName, ok := codeRailBuildNames[railName]
		if !ok {
			logger.Warn(logComponent).Str("rail_name", railName).
				Msg("unknown dynamic Rail name, skipping")
			continue
		}

		// Python: getattr(self, method_name, None) — CodeAdapter 优先查找自己的 builder
		// CodeAdapter 专有的 builder（buildWorktreeRail、buildCodeAgentRail 等）
		// 在 DeepAdapter.buildDynamicRail 中返回 nil，需要在此处拦截。
		var rail sainterfaces.AgentRail
		switch methodName {
		case "buildWorktreeRail":
			rail = c.buildWorktreeRail()
		case "buildCodeAgentRail":
			if car := c.buildCodeAgentRail(); car != nil {
				rail = car
			}
		case "buildLspRail":
			rail = c.buildLspRail()
		case "buildProjectMemoryRail":
			rail = c.buildProjectMemoryRail()
		case "buildCodingMemoryRail":
			// buildCodingMemoryRail 永远返回非 nil，无需 nil 检查（与固定列表装配处一致）
			rail = c.buildCodingMemoryRail()
		default:
			// 回退到 DeepAdapter 的 builder
			rail = c.deep.buildDynamicRail(methodName, configBase)
		}
		if rail != nil {
			*railsList = append(*railsList, rail)
			logger.Info(logComponent).Str("rail_name", railName).
				Msg("dynamic Rail loaded from config")
		} else {
			logger.Warn(logComponent).Str("rail_name", railName).Str("method", methodName).
				Msg("dynamic Rail builder returned nil")
		}
	}
}

// buildCodeAgentRail 构建 CodeAgentRail。
// Python: JiuwenClawCodeAdapter._build_code_agent_rail() (interface_code.py L826-834)
//
// 仅当 configLister 可用时创建 CodeAgentRail，否则返回 nil。
func (c *CodeAdapter) buildCodeAgentRail() *CodeAgentRail {
	if c.deep.configLister == nil {
		return nil
	}
	return NewCodeAgentRail(c.deep.workspaceDir, c.deep.configLister)
}

// buildCodeTaskPlanningRail 构建 code 模式 todo 护栏。
// Python: JiuwenClawCodeAdapter._build_code_task_planning_rail()（interface_code.py:2160）
// 注册 todo 工具但不注入 openjiuwen 静态 todo 系统提示词，并按 10/10 节奏追加提醒附件。
func (c *CodeAdapter) buildCodeTaskPlanningRail() *coderails.CodeTaskPlanningRail {
	return coderails.NewCodeTaskPlanningRail(c.resolveRuntimeLanguage())
}

// buildLspRail 构建 LSP 护栏。
// Python: JiuwenClawCodeAdapter._build_lsp_rail_via_config() (interface_code.py)
// ⤵️ 9.17: LspRail 尚未实现（依赖 openjiuwen/harness/lsp/ 子系统，21 文件约 2500 行）
func (c *CodeAdapter) buildLspRail() sainterfaces.AgentRail {
	// ⤵️ 9.17: 实现 LspRail
	return nil
}

// buildProjectMemoryRail 构建项目记忆护栏。
// Python: JiuwenClawCodeAdapter._build_project_memory_rail() (interface_code.py)
// ⤴️ 10.6.7: ProjectMemoryRail 实现
// 返回具体类型：Caller 需存入 *ProjectMemoryRail 字段，接口返回会迫使类型断言。
func (c *CodeAdapter) buildProjectMemoryRail() *commonrails.ProjectMemoryRail {
	// Python: workspace = self._project_dir or self._workspace_dir or "./"
	ws := c.deep.projectDir
	if ws == "" {
		ws = c.deep.workspaceDir
	}
	if ws == "" {
		ws = "./"
	}

	// Python: language = self._resolve_runtime_language()
	language := c.resolveRuntimeLanguage()

	// Python: project_memory_dir 三级回退（对齐 Python: _build_project_memory_rail）
	// Python: project_memory_dir = (
	//   getattr(self, "_jiuwenswarm_project_memory_dir", None)
	//   or self._config_cache.get("project_memory_dir")
	//   or os.environ.get("JIUWENSWARM_PROJECT_MEMORY_DIR")
	// )
	projectMemoryDir := ""
	if c.deep.uapswarmProjectMemoryDir != "" {
		projectMemoryDir = c.deep.uapswarmProjectMemoryDir
	} else if v, ok := c.deep.configCacheSnapshot()["project_memory_dir"]; ok {
		if s, ok := v.(string); ok && s != "" {
			projectMemoryDir = s
		}
	}
	if projectMemoryDir == "" {
		projectMemoryDir = os.Getenv(projectmemory.ProjectMemoryDirEnv)
	}

	// Python 三级回退：
	//   raw = instance_overrides.get("project_memory_additional_directories",
	//                               config_cache.get("project_memory", {}).get("additional_directories"))
	//   if raw is None: raw = os.getenv("JIUWENSWARM_ADDITIONAL_DIRECTORIES", "")
	additionalDirs := c.projectMemoryAdditionalDirectories()

	rail := commonrails.NewProjectMemoryRail(ws, language, 0, additionalDirs)

	// 存储 project_memory_dir 供后续使用（对齐 Python: setattr(self, "_jiuwenswarm_project_memory_dir", ...)）
	if projectMemoryDir != "" {
		c.deep.uapswarmProjectMemoryDir = projectMemoryDir
	}

	logger.Info(logComponent).
		Str("event_type", "ProjectMemoryRail_create").
		Str("workspace", ws).
		Str("language", language).
		Str("project_memory_dir", projectMemoryDir).
		Int("additional_dirs", len(additionalDirs)).
		Msg("ProjectMemoryRail created")

	return rail
}

// flattenStringDirs 展平额外目录配置值（对齐 Python _build_project_memory_rail 的解析分支）。
//   - string：按 os.PathListSeparator 切分后逐项 trim（Python: str.split(os.pathsep)）
//   - []any / []string：逐项转字符串后 trim（Python: list/tuple/set 分支）
//   - nil 与其他类型：返回空切片（非 nil，使「已配置但为空」与「未配置」可区分）
func flattenStringDirs(value any) []string {
	result := make([]string, 0)
	appendTrimmed := func(s string) {
		if s = strings.TrimSpace(s); s != "" {
			result = append(result, s)
		}
	}
	switch v := value.(type) {
	case string:
		for _, item := range filepath.SplitList(v) {
			appendTrimmed(item)
		}
	case []string:
		for _, item := range v {
			appendTrimmed(item)
		}
	case []any:
		for _, item := range v {
			appendTrimmed(fmt.Sprintf("%v", item))
		}
	}
	return result
}

// projectMemoryAdditionalDirectories 解析项目记忆附加目录（Python 三级回退）。
// Python: raw = self._instance_overrides.get(
//
//	"project_memory_additional_directories",
//	self._config_cache.get("project_memory", {}).get("additional_directories"))
//
//	if raw is None: raw = os.getenv("JIUWENSWARM_ADDITIONAL_DIRECTORIES", "")
//
// 关键语义：env 仅在前两级都缺（raw is None）时才参与，不做无条件追加。
func (c *CodeAdapter) projectMemoryAdditionalDirectories() []string {
	if raw, ok := c.deep.instanceOverrides["project_memory_additional_directories"]; ok {
		return flattenStringDirs(raw)
	}
	if pmCfg, ok := c.deep.configCacheSnapshot()["project_memory"].(map[string]any); ok {
		if raw, ok := pmCfg["additional_directories"]; ok {
			return flattenStringDirs(raw)
		}
	}
	return flattenStringDirs(os.Getenv("UAPCLAWSWARM_ADDITIONAL_DIRECTORIES"))
}

// buildCodingMemoryRail 构建编码记忆护栏。
// Python: JiuwenClawCodeAdapter._build_coding_memory_rail() → create_coding_memory_rail() (interface_code.py)
//
// 始终创建 CodingMemoryRail（即使 embedding 不完整也创建，降级到 fallback provider）。
// Python: codingMemoryDir = agentWorkspaceDir/coding_memory/projectName
func (c *CodeAdapter) buildCodingMemoryRail() sainterfaces.AgentRail {
	// Python: create_coding_memory_rail: 获取 embedding 配置
	embCfg := c.resolveEmbeddingConfig()

	// Python: coding_memory_dir = agent_workspace_dir/coding_memory/project_name
	agentWorkspaceDir := c.deep.agentWorkspaceDir
	projectName := "default"
	if c.deep.projectDir != "" {
		projectName = filepath.Base(c.deep.projectDir)
	}
	codingMemoryDir := filepath.Join(agentWorkspaceDir, "coding_memory", projectName)

	// Python: os.makedirs(coding_memory_dir, exist_ok=True)
	if err := os.MkdirAll(codingMemoryDir, 0o755); err != nil {
		logger.Warn(logComponent).
			Str("event_type", "build_coding_memory_rail").
			Str("dir", codingMemoryDir).
			Err(err).
			Msg("failed to create coding_memory directory")
	}

	// Python: 始终创建 Rail（embedding 不完整时降级到 fallback provider）
	if embCfg == nil {
		embCfg = &embedding.EmbeddingConfig{}
	}
	return memoryrail.NewCodingMemoryRail(codingMemoryDir, embCfg, "en")
}

// buildStructuredAskUserRail 构建结构化询问护栏。
// Python: JiuwenClawCodeAdapter._build_structured_ask_user_rail() (interface_code.py)
// ✅ 10.6.3: StructuredAskUserRail 已实现
func (c *CodeAdapter) buildStructuredAskUserRail(config map[string]any) sainterfaces.AgentRail {
	defer func() {
		if r := recover(); r != nil {
			logger.Warn(logComponent).Any("panic", r).
				Msg("StructuredAskUserRail creation failed")
		}
	}()
	rail := commonrails.NewStructuredAskUserRail(c.deep.resolveRuntimeLanguage())
	// Python: StructuredAskUserRail(language=..., strict_continuation_contract=smart)
	// smart 即启用自动权限（AutoPermissionRail 在场）时为 true
	rail.SetStrictContinuationContract(
		permission_mode.IsAutoPermissionEnabled(permissionsrails.DeepCopyPermissionConfig(config)))
	logger.Info(logComponent).
		Bool("strict_continuation_contract", rail.StrictContinuationContract()).
		Msg("StructuredAskUserRail created")
	return rail
}

// buildConfirmInterruptRail 构建确认中断护栏。
// ✅ 已回填：ConfirmInterruptRail（对齐 Python: _build_confirm_interrupt_rail() — ConfirmInterruptRail(tool_names=["switch_mode"])）
func (c *CodeAdapter) buildConfirmInterruptRail() sainterfaces.AgentRail {
	rail := interrupt.NewConfirmInterruptRail(interrupt.WithConfirmToolNames("switch_mode"))
	logger.Info(logComponent).Msg("ConfirmInterruptRail created")
	return rail
}

// buildPermissionRail 构建权限护栏。
// ✅ 已回填：PermissionInterruptRail（对齐 Python: build_permission_rail(config, llm, model_name) — interface_code.py）
// CodeAdapter 与 DeepAdapter 逻辑基本相同，但额外接收 llm 和 modelName 参数
// （Code 模式在 create_instance 中传递显式 llm/modelName）。
func (c *CodeAdapter) buildPermissionRail(configBase map[string]any, llmModel *llm.Model, modelName string) sainterfaces.AgentRail {
	permissionConfig, _ := configBase["permissions"].(map[string]any)
	if permissionConfig == nil {
		return nil
	}
	enabled, _ := permissionConfig["enabled"].(bool)
	if !enabled {
		return nil
	}

	toolNames := collectOptionalToolTags(permissionConfig)
	// 如果调用方未传 llm/modelName，使用 DeepAdapter 的默认值
	if llmModel == nil {
		llmModel = c.deep.modelSnapshot()
	}
	if modelName == "" {
		modelName = extractModelName(configBase)
	}

	host := &harnesssecurity.ToolPermissionHost{
		GetPermissionsSnapshot:        c.deep.getPermissionsSnapshot,
		PersistAllowRule:              c.deep.persistAllowRule,
		ResolveWorkspaceDir:           c.deep.resolveWorkspaceDir,
		PermissionYAMLPath:            c.deep.getPermissionYAMLPath(),
		ToolPermissionChecksActive:    func() bool { return true },
		RequestPermissionConfirmation: c.deep.requestPermissionConfirmation,
		PermissionSceneHook:           c.deep.permissionSceneHook,
	}

	workspaceRoot := workspace.WorkspaceDir()

	rail := harnesssecurity.BuildPermissionInterruptRail(
		permissionConfig, nil, host, workspaceRoot, llmModel, modelName,
		func(config map[string]any, engine *harnesssecurity.PermissionEngine, names []string, l *llm.Model, mn string, h *harnesssecurity.ToolPermissionHost) sainterfaces.AgentRail {
			return secrail.NewPermissionInterruptRail(config, engine, names, l, mn, h)
		},
	)
	if rail != nil {
		logger.Info(logComponent).
			Strs("tool_names", toolNames).
			Msg("PermissionInterruptRail (CodeAdapter) created")
	}
	return rail
}

// MergeMemberMcpConfigs 将启用的 code 模式 MCP 配置合并到团队成员 Agent。
// Python: JiuwenClawCodeAdapter.merge_member_mcp_configs() (interface_code.py L1045-1072)
func (c *CodeAdapter) MergeMemberMcpConfigs(agent *harness.DeepAgent, configBase map[string]any) int {
	deepConfig := agent.DeepConfig()
	if deepConfig == nil {
		return 0
	}

	configuredMcps := deepConfig.Mcps
	if configuredMcps == nil {
		configuredMcps = make([]*mcptypes.McpServerConfig, 0)
	}
	// 构建已配置 ID 集合用于去重
	configuredIDs := make(map[string]struct{}, len(configuredMcps))
	for _, cfg := range configuredMcps {
		id := cfg.ServerID
		if id == "" {
			id = cfg.ServerName
		}
		if id != "" {
			configuredIDs[id] = struct{}{}
		}
	}

	added := 0
	for _, entry := range c.deep.extractEnabledMcpServerEntries(configBase) {
		cfg := c.deep.buildMcpServerConfig(entry)
		if cfg == nil {
			logger.Warn(logComponent).
				Str("name", toStringAny(entry["name"])).
				Msg("skipping invalid member MCP server entry")
			continue
		}
		serverID := cfg.ServerID
		if serverID == "" {
			serverID = cfg.ServerName
		}
		if serverID == "" {
			continue
		}
		if _, exists := configuredIDs[serverID]; exists {
			continue
		}
		configuredMcps = append(configuredMcps, cfg)
		configuredIDs[serverID] = struct{}{}
		added++
	}
	deepConfig.Mcps = configuredMcps
	return added
}

// ConfigureTeamMemberAgent 将 code 运行时配置应用到团队成员 DeepAgent。
// Python: JiuwenClawCodeAdapter.configure_team_member_agent() (interface_code.py L1074-1171)
func (c *CodeAdapter) ConfigureTeamMemberAgent(
	ctx context.Context,
	agent *harness.DeepAgent,
	parentAgent *harness.DeepAgent,
	skillMgr *skill.SkillManager,
	memberName string,
	role string,
	sessionID string,
	channelID string,
	projectDir string,
	runtimeLanguage string,
	forceEnglishRuntimePrompt bool,
) {
	// Python: if skill_manager is not None and hasattr(self, "set_skill_manager"):
	//   self.set_skill_manager(skill_manager)
	if skillMgr != nil {
		c.deep.SetSkillManager(skillMgr)
	}

	// Python: normalized_runtime_language → resolve_language
	normalizedLang := strings.TrimSpace(strings.ToLower(runtimeLanguage))
	if normalizedLang == "zh" {
		normalizedLang = "cn"
	}
	if normalizedLang != "" {
		c.runtimeLanguageOverride = normalizedLang
	}
	c.forceEnglishRuntimePrompt = forceEnglishRuntimePrompt

	// Python: config_base = get_config()
	cfg, cfgErr := cfgPkg.New("")
	if cfgErr != nil {
		logger.Error(logComponent).Err(cfgErr).Msg("ConfigureTeamMemberAgent: failed to get config")
		return
	}
	configBase, cfgErr := cfg.Load()
	if cfgErr != nil {
		logger.Error(logComponent).Err(cfgErr).Msg("ConfigureTeamMemberAgent: failed to load config")
		return
	}

	// Python: self._refresh_multimodal_configs(config_base)
	c.deep.refreshMultimodalConfigs(configBase)

	// Python: react_config = (config_base.get("react") or {}).copy()
	// Python: self._config_cache = react_config.copy()
	reactConfig, _ := configBase["react"].(map[string]any)
	if reactConfig == nil {
		reactConfig = make(map[string]any)
	}
	newCache := make(map[string]any, len(reactConfig))
	for k, v := range reactConfig {
		newCache[k] = v
	}
	c.deep.setConfigSnapshots(newCache, configBase)

	// Python: self._instance = agent
	c.deep.instance = agent

	// Python: agent_id = str(getattr(card, "id", "") or member_name or "team_member")
	card := agent.Card()
	agentID := memberName
	if card != nil && card.ID != "" {
		agentID = card.ID
	}
	if agentID == "" {
		agentID = "team_member"
	}

	// Python: self._agent_name = str(getattr(card, "name", "") or member_name or role or "team_member")
	agentName := memberName
	if card != nil && card.Name != "" {
		agentName = card.Name
	}
	if agentName == "" && role != "" {
		agentName = role
	}
	if agentName == "" {
		agentName = "team_member"
	}
	c.deep.agentName = agentName

	// Python: parent_project_dir = project_dir or parent._jiuwenswarm_code_project_dir or _resolve_member_workspace_root(parent)
	parentProjectDir := projectDir
	if parentProjectDir == "" {
		parentProjectDir = c.uapswarmCodeProjectDir
	}
	memberWorkspaceRoot := ""
	if agent != nil {
		memberWorkspaceRoot = workspace.AgentWorkspaceDir()
	}
	// Python: self._project_dir = parent_project_dir or member_workspace_root or react_config.get("project_dir")
	c.deep.projectDir = parentProjectDir
	if c.deep.projectDir == "" {
		c.deep.projectDir = memberWorkspaceRoot
	}
	if c.deep.projectDir == "" {
		if pd, ok := reactConfig["project_dir"].(string); ok {
			c.deep.projectDir = pd
		}
	}

	// Python: self._workspace_dir = self._project_dir or member_workspace_root or react_config.get("workspace_dir") or get_agent_workspace_dir()
	c.deep.workspaceDir = c.deep.projectDir
	if c.deep.workspaceDir == "" {
		c.deep.workspaceDir = memberWorkspaceRoot
	}
	if c.deep.workspaceDir == "" {
		if wd, ok := reactConfig["workspace_dir"].(string); ok {
			c.deep.workspaceDir = wd
		}
	}
	if c.deep.workspaceDir == "" {
		c.deep.workspaceDir = workspace.AgentWorkspaceDir()
	}

	// Python: self._agent_workspace_dir = member_workspace_root or get_agent_workspace_dir()
	c.deep.agentWorkspaceDir = memberWorkspaceRoot
	if c.deep.agentWorkspaceDir == "" {
		c.deep.agentWorkspaceDir = workspace.AgentWorkspaceDir()
	}

	// Python: self._instance_overrides = {"agent_name": ..., "project_dir": ..., "channel_id": ...}
	c.deep.instanceOverrides = map[string]any{
		"agent_name":  c.deep.agentName,
		"project_dir": c.deep.projectDir,
		"channel_id":  channelID,
	}

	// Python: self._seed_runtime_cwd(self._project_dir or self._workspace_dir)
	cwdSeed := c.deep.projectDir
	if cwdSeed == "" {
		cwdSeed = c.deep.workspaceDir
	}
	c.deep.seedRuntimeCwd(ctx, cwdSeed)

	// Python: model = self._create_model(config_base)
	model := c.deep.createModel(configBase)

	// Python: deep_config = getattr(agent, "deep_config", None)
	//   if deep_config is not None and getattr(deep_config, "model", None) is None: deep_config.model = model
	//   if deep_config is not None and getattr(deep_config, "sys_operation", None) is None: deep_config.sys_operation = self._create_sys_operation()
	deepConfig := agent.DeepConfig()
	if deepConfig != nil {
		if deepConfig.Model == nil {
			deepConfig.Model = model
		}
		if deepConfig.SysOperation == nil {
			deepConfig.SysOperation = c.deep.createSysOperation(configBase)
		}
	}

	// Python: tool_cards = self.build_code_tool_cards(agent_id)
	// Python: added_tools = _merge_tool_cards(agent, tool_cards)
	toolCards := c.getToolCards(agentID)
	addedTools := mergeToolCards(agent, toolCards)

	// Python: rails = self._build_agent_rails(react_config, config_base, mode="code")
	// Python: added_rails = sum(1 for rail in rails if _queue_rail_if_missing(agent, rail))
	rails := c.buildCodeAgentRails(reactConfig, configBase)
	addedRails := queueRailsIfMissing(agent, rails)

	// Python: subagents, _should_add_general = self._build_configured_subagents(model, react_config, config_base)
	// Python: added_subagents = _merge_subagents(agent, subagents)
	subagents, _ := c.buildConfiguredSubagents(reactConfig, configBase)
	addedSubagents := mergeSubagents(agent, subagents)

	// Python: added_mcps = self.merge_member_mcp_configs(agent, config_base)
	addedMcps := c.MergeMemberMcpConfigs(agent, configBase)

	// Python: if getattr(deep_config, "subagents", None): subagent_rail = self._build_subagent_rail()
	if deepConfig != nil && len(deepConfig.Subagents) > 0 {
		subagentRail := c.deep.buildSubagentRail()
		if queueRailIfMissing(agent, subagentRail) {
			addedRails++
		}
	}

	// Python: _set_coding_memory_directory(agent, self._project_dir)
	setCodingMemoryDirectory(agent, c.deep.projectDir)

	// Python: setattr(agent, "_jiuwenswarm_adapter_mode", "code")
	c.uapswarmAdapterMode = "code"
	// Python: setattr(agent, "_jiuwenswarm_code_project_dir", self._project_dir or self._workspace_dir)
	c.uapswarmCodeProjectDir = c.deep.projectDir
	if c.uapswarmCodeProjectDir == "" {
		c.uapswarmCodeProjectDir = c.deep.workspaceDir
	}
	// Python: setattr(agent, "_jiuwenswarm_project_dir", self._project_dir or self._workspace_dir)
	c.uapswarmProjectDir = c.deep.projectDir
	if c.uapswarmProjectDir == "" {
		c.uapswarmProjectDir = c.deep.workspaceDir
	}

	// Python: setattr(agent, "_jiuwenswarm_code_team_member", True)
	// 对齐 Python: interface_code.py:1157
	if agent != nil {
		agent.SetUapswarmCodeTeamMember(true)
	}

	logger.Info(logComponent).
		Str("member_name", memberName).
		Str("role", role).
		Str("session_id", sessionID).
		Str("channel_id", channelID).
		Int("tools", addedTools).
		Int("rails", addedRails).
		Int("subagents", addedSubagents).
		Int("mcps", addedMcps).
		Str("project_dir", c.deep.projectDir).
		Msg("configured team member with code config")
}

// Python: JiuwenClawCodeAdapter._build_worktree_rail_via_config() (interface_code.py)
// ⤴️ 9.66a 回填完成：构造 WorktreeRail
func (c *CodeAdapter) buildWorktreeRail() sainterfaces.AgentRail {
	cfg := worktree.NewWorktreeConfig()
	cfg.Enabled = true
	rail := worktree.NewWorktreeRail(worktree.WithWorktreeRailConfig(cfg))
	return rail
}

// mergeToolCards 将 tool_cards 合并到 agent 的 AbilityManager（去重）。
// Python: _merge_tool_cards() (interface_code.py)
func mergeToolCards(agent *harness.DeepAgent, toolCards []*tool.ToolCard) int {
	if agent == nil || len(toolCards) == 0 {
		return 0
	}
	am := agent.AbilityManager()
	existingKeys := make(map[[2]string]struct{})
	for _, a := range am.List() {
		existingKeys[[2]string{a.AbilityID(), a.AbilityName()}] = struct{}{}
	}
	added := 0
	for _, card := range toolCards {
		key := [2]string{card.AbilityID(), card.AbilityName()}
		if _, exists := existingKeys[key]; exists {
			continue
		}
		am.Add(card)
		existingKeys[key] = struct{}{}
		added++
	}
	return added
}

// agentHasRailType 检查 agent 是否已有同类型的 rail。
// Python: _agent_has_rail_type() (interface_code.py)
func agentHasRailType(agent *harness.DeepAgent, rail sainterfaces.AgentRail) bool {
	if agent == nil || rail == nil {
		return false
	}
	found := agent.FindRailsByType(reflect.TypeOf(rail))
	return len(found) > 0
}

// queueRailIfMissing 如果 agent 没有同类型 rail，则加入。
// Python: _queue_rail_if_missing() (interface_code.py)
func queueRailIfMissing(agent *harness.DeepAgent, rail sainterfaces.AgentRail) bool {
	if rail == nil || agentHasRailType(agent, rail) {
		return false
	}
	agent.AddRail(rail)
	return true
}

// queueRailsIfMissing 批量加入缺失的 rails，返回成功加入数量。
// Python: sum(1 for rail in rails if _queue_rail_if_missing(agent, rail))
func queueRailsIfMissing(agent *harness.DeepAgent, rails []sainterfaces.AgentRail) int {
	added := 0
	for _, rail := range rails {
		if queueRailIfMissing(agent, rail) {
			added++
		}
	}
	return added
}

// mergeSubagents 将子代理规格合并到 deepConfig（去重）。
// Python: _merge_subagents() (interface_code.py)
func mergeSubagents(agent *harness.DeepAgent, subagents []hschema.SubagentSpec) int {
	if agent == nil || len(subagents) == 0 {
		return 0
	}
	deepConfig := agent.DeepConfig()
	if deepConfig == nil {
		return 0
	}
	configured := deepConfig.Subagents
	if configured == nil {
		configured = make([]hschema.SubagentSpec, 0)
	}
	configuredNames := make(map[string]struct{}, len(configured))
	for _, spec := range configured {
		name := subagentSpecName(spec)
		if name != "" {
			configuredNames[name] = struct{}{}
		}
	}
	added := 0
	for _, spec := range subagents {
		name := subagentSpecName(spec)
		if name == "" {
			continue
		}
		if _, exists := configuredNames[name]; exists {
			continue
		}
		configured = append(configured, spec)
		configuredNames[name] = struct{}{}
		added++
	}
	deepConfig.Subagents = configured
	return added
}

// subagentSpecName 提取子代理规格名称。
// Python: _subagent_name() (interface_code.py)
func subagentSpecName(spec hschema.SubagentSpec) string {
	return spec.SpecName()
}

// toStringAny 安全地将 any 转为字符串（用于日志）。
func toStringAny(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}

// setCodingMemoryDirectory 在 agent 的 workspace 中注册 coding_memory 目录节点。
// 对齐 Python: _set_coding_memory_directory(agent, project_dir)
// 定义为包级函数（Python 中是模块级函数），仅被 ConfigureTeamMemberAgent 调用。
func setCodingMemoryDirectory(agent *harness.DeepAgent, projectDir string) {
	deepConfig := agent.DeepConfig()
	if deepConfig == nil {
		return
	}
	ws := deepConfig.Workspace
	if ws == nil {
		return
	}
	projectName := "default"
	if projectDir != "" {
		projectName = filepath.Base(projectDir)
	}
	codingMemoryPath := filepath.Join("coding_memory", projectName)
	_ = ws.SetDirectory(map[string]any{
		"name":        "coding_memory",
		"description": "Coding Agent 记忆模块",
		"path":        codingMemoryPath,
		"children": []any{
			map[string]any{
				"name":            "MEMORY.md",
				"description":     "Coding 记忆索引",
				"path":            "MEMORY.md",
				"children":        []any{},
				"is_file":         true,
				"default_content": "",
			},
		},
	})
}

// stopInteraction 委托 DeepAdapter。
func (c *CodeAdapter) stopInteraction() {
	if c.deep == nil {
		return
	}
	c.deep.stopInteraction()
}
