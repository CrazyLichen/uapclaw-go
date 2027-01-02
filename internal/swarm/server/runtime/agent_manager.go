package runtime

import (
	"context"
	"crypto/rand"
	// buildctx 心跳服务窄面（25.6 批二注入链）
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	buildctx "github.com/uapclaw/uapclaw-go/internal/swarm/agents/swarm/buildctx"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/team"
	e2aacp "github.com/uapclaw/uapclaw-go/internal/swarm/e2a/acp"
	swsession "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/session"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// AgentManager Agent 实例管理器（10.3.12）。
// 管理 UapClawSwarm 实例的创建、获取和配置重载。
// 使用两层嵌套 map：channel_key → cache_key → agentEntry。
// Python: jiuwenswarm/server/runtime/agent_manager.py
type AgentManager struct {
	// agents 存储: channel_key → cache_key → agentEntry
	// Python: self.agents: dict[str, dict[str, "JiuWenClaw"]]
	agents map[string]map[string]*agentEntry
	// heartbeatService 进程级心跳服务（25.6 批二，⤴️15.20 真值）
	heartbeatService buildctx.HeartbeatJobService

	// agentCreateParams 记录创建参数: channel_key → cache_key → agentCreateParamsEntry
	// Python: self._agent_create_params: dict[str, dict[str, dict[str, Any]]]
	agentCreateParams map[string]map[string]*agentCreateParamsEntry

	// clientCapabilitiesByChannel ACP 客户端能力: channel_key → capabilities
	// Python: self._client_capabilities_by_channel
	// ⤵️ ACP 章节：等 ACP 实现后 initialize() 写入数据
	clientCapabilitiesByChannel map[string]map[string]any

	// lastModelConnConfigs 上一次模型连接快照（diff 驱逐用）
	// Python: self._last_model_conn_configs
	lastModelConnConfigs map[connDiffKey]*llmschema.ModelClientConfig

	// lastReloadFingerprint 上次 reload 指纹（去重）
	// Python: self._last_reload_fingerprint
	lastReloadFingerprint string

	// latestEnvOverrides 最近一次 env 覆盖
	// Python: self._latest_env_overrides
	// 收窄为 map[string]string：Python 中 dict[str, Any]，但所有 value 均作为 os.environ 字符串使用。
	// 注意：Go 收窄为 map[string]string，空字符串 "" 表示删除环境变量（Python 中 None = 删除，"" = 设置空串）。
	// 当前约定：空串=删除，设置空串的需求极少，如有需要需改为 map[string]*string。
	latestEnvOverrides map[string]string

	// createAgentFactory 创建 Agent 的工厂函数（默认 NewUapClaw + CreateInstance，测试可注入 mock）。
	createAgentFactory AgentFactory

	// runtimeProvider 提供执行账本归属方（P4：门面不自建账本）。
	// Python: 门面不持有 coordinator，账本由 AgentRuntime 自建并唯一持有。
	// Go 侧 AgentManager 创建门面时经此取 Runtime 注入，使所有门面共享同一本账。
	//
	// 返回窄接口而非 *AgentRuntime：上游 agent_manager.py 对 AgentRuntime 零依赖，
	// Go 侧用本包自定义的 agentRuntimePort 代替具体类型，使 agent_manager.go
	// 不必 import swarm/runtime 即可完成注入（P-7 前置）。
	runtimeProvider func() AgentRuntimeHandle

	// mu 保护并发访问
	mu sync.RWMutex
}

// AgentRuntimeHandle AgentManager 需要的 Runtime 能力。
//
// 上游 agent_manager.py 对 AgentRuntime 零依赖（全文件 grep 0 命中）：
// 门面通过 runtime/context.py 的 get_current_runtime() 运行时取值，不需要注入。
// Go 侧没有等价的无副作用传递手段，故用窄接口注入——只声明 Manager 实际用到的
// 两个方法，既保留类型安全，又让本文件不 import swarm/runtime。
type AgentRuntimeHandle interface {
	// Coordinator 返回执行账本（门面与 Manager 共享同一本账）
	Coordinator() swsession.CoordinatorPort
	// ActiveExecutions 是否有活跃执行（清理前判定）
	ActiveExecutions() bool
	// SessionMessageService 读 mailbox 服务引用（nil=未装配；25.6 adapter 注入链）
	SessionMessageService() any
	// RunStream 流式执行接线（executor 包裹：execution 注册+作用域）
	// Python: _session_coordinator.run_stream。
	RunStream(ctx context.Context, sessionID, requestID string,
		kind swsession.SessionWorkKind, operation func(context.Context) (<-chan *schema.AgentResponseChunk, error),
		options swsession.StreamOptions, emit func(*schema.AgentResponseChunk) bool) error
	// RunTeamStream 团队流式执行接线（execution 注册+TeamExecutionContext 组装）
	// Python: _session_coordinator.run_team_stream。
	RunTeamStream(ctx context.Context, sessionID, requestID string,
		kind swsession.SessionWorkKind, operation func(context.Context, swsession.TeamExecutionContext) (<-chan *schema.AgentResponseChunk, error),
		options swsession.StreamOptions, emit func(*schema.AgentResponseChunk) bool) error
	// StreamSessionInput 补充输入分流（三守卫+parent 绑定+idle 分流）。
	// Python: _session_coordinator.stream_session_input。
	StreamSessionInput(ctx context.Context,
		opts swsession.StreamSessionInputOptions, emit func(*schema.AgentResponseChunk) bool) error
	// SessionWorkKindOf 会话执行种类判定（nil=非会话执行型，走原队列路径）
	SessionWorkKindOf(request *schema.AgentRequest) *swsession.SessionWorkKind
	// EffectiveSessionWorkKindOf 会话执行种类 + 陈旧 ask_user 答案降级
	// Python: service.py:1726/:2254（CONTROL_INPUT 且无活跃工作 → CHAT_*）
	EffectiveSessionWorkKindOf(request *schema.AgentRequest) *swsession.SessionWorkKind
	// TeamDetailsOf 团队 Details 四键构造（仅 team kind 调用）
	TeamDetailsOf(request *schema.AgentRequest, kind swsession.SessionWorkKind) *swsession.TeamExecutionDetails
	// InteractionIDsOfChunk 流元素交互标识提取（ask_user 挂起标记）
	InteractionIDsOfChunk(item any) map[string]struct{}
}

// agentEntry Agent 实例条目，记录元数据。
// Python: setattr(agent, "_jiuwenswarm_agent_cache_key/mode/sub_mode/project_dir", ...)
type agentEntry struct {
	// agent UapClawSwarm 实例
	agent *UapClawSwarm
	// cacheKey 缓存键
	cacheKey string
	// mode 运行模式
	mode string
	// subMode 子模式
	subMode string
	// projectDir 项目目录
	projectDir string
}

// agentCreateParamsEntry 创建参数记录，用于 recreate_agent 重建。
// Python: self._agent_create_params[channel][cache_key] = {mode, sub_mode, config, cache_key}
type agentCreateParamsEntry struct {
	// mode 运行模式
	mode string
	// subMode 子模式
	subMode string
	// config 创建时的配置
	config map[string]any
	// cacheKey 缓存键
	cacheKey string
	// agentDefinition 声明式 root-Agent 定义（可为 nil）
	// Python: agent_manager.py:765 create_params["agent_definition"]
	agentDefinition map[string]any
	// agentDefinitionFingerprint 定义指纹
	// Python: agent_manager.py:766-767 create_params["agent_definition_fingerprint"]
	agentDefinitionFingerprint string
}

// ReloadOptions 重载范围选项，对齐 Python reload_agents_config 的 4 个 keyword-only 参数。
// Python: jiuwenswarm/server/runtime/agent_manager.py:1750-1757。
type ReloadOptions struct {
	// TargetChannelID 窄化目标渠道（全局域 scopes 时忽略）。
	TargetChannelID string
	// TargetSessionID 窄化目标会话。
	TargetSessionID string
	// ReloadScopes 变更域；空集=全量。合法域 {model, multimodal, search, team,
	// permissions, agent_runtime}。Python: agent_ws_server.py:12889 agent_reload_scopes。
	ReloadScopes []string
	// PermissionNotification 权限通知模式（走 reload_permissions_config 分支）。
	PermissionNotification bool
}

// ReloadAgentsConfig 重载 Agent 配置。
// Python: AgentManager.reload_agents_config (agent_manager.py L1750-1881)。
// 使用 reload 锁串行化的语义由调用方保证（Python _reload_lock；
// Go 侧 ReloadAgentsConfig 经 mu 保护快照与 fan-out）。
func (am *AgentManager) ReloadAgentsConfig(ctx context.Context, configPayload map[string]any, envOverrides map[string]string, opts ReloadOptions) error {
	// Python: L1781 scope_set = set(reload_scopes)
	scopeSet := make(map[string]struct{}, len(opts.ReloadScopes))
	for _, scope := range opts.ReloadScopes {
		scopeSet[scope] = struct{}{}
	}
	// Python: L1783-1786 search_changed（BOCHA/PERPLEXITY/SERPER/JINA 四 env 前缀检测）
	searchChanged := false
	for _, provider := range []string{"BOCHA", "PERPLEXITY", "SERPER", "JINA"} {
		if _, ok := envOverrides[provider+"_API_KEY"]; ok {
			searchChanged = true
			break
		}
	}
	// Python: L1789-1791 model_scope / global_scope（全局域 fan-out 全部 channel）
	modelScope := containsScope(scopeSet, "model")
	globalScope := searchChanged || containsScope(scopeSet, "model") ||
		containsScope(scopeSet, "multimodal") || containsScope(scopeSet, "search")
	// Python: L310-316: 1. 保存最新 env overrides + 注入 os.environ
	// Python: L310: self._latest_env_overrides = dict(env) if isinstance(env, dict) else {}
	am.mu.Lock()
	if envOverrides != nil {
		am.latestEnvOverrides = copyStringMap(envOverrides)
	} else {
		am.latestEnvOverrides = make(map[string]string)
	}
	am.mu.Unlock()

	for key, val := range envOverrides {
		if val == "" {
			_ = os.Unsetenv(key)
		} else {
			_ = os.Setenv(key, val)
		}
	}

	// Python: L318-326: 2. 遍历所有 agent 调用 reload_agent_config
	// Python: L1815-1823 fingerprint 去重——config+env+target+scopes 未变直接跳过
	fingerprint := reloadFingerprint(configPayload, envOverrides,
		opts.TargetChannelID, opts.TargetSessionID, opts.ReloadScopes)
	am.mu.RLock()
	unchanged := fingerprint == am.lastReloadFingerprint
	am.mu.RUnlock()
	if unchanged {
		logger.Info(logComponent).
			Str("target_channel", opts.TargetChannelID).
			Msg("[AgentManager] reload agent config skipped: unchanged scope/config/env")
		return nil
	}

	am.mu.RLock()
	agentsSnapshot := make(map[string]map[string]*agentEntry)
	for chKey, chAgents := range am.agents {
		agentsSnapshot[chKey] = make(map[string]*agentEntry)
		for ck, entry := range chAgents {
			agentsSnapshot[chKey][ck] = entry
		}
	}
	am.mu.RUnlock()

	// Python: L1824-1828 fan-out：全局域或无 target 时遍历全部 channel，否则仅 target
	targetChannel := opts.TargetChannelID
	if globalScope {
		targetChannel = ""
	}
	for chKey, chAgents := range agentsSnapshot {
		if targetChannel != "" && chKey != targetChannel {
			continue
		}
		for _, entry := range chAgents {
			// Python: L327-330: await agent.reload_agent_config(config_base=config, env_overrides=env)
			// 将 map[string]string 转为 map[string]any 以匹配 adapter 接口签名
			envAny := stringMapToAny(envOverrides)
			if err := entry.agent.ReloadAgentConfig(configPayload, envAny, opts.TargetSessionID, opts.ReloadScopes); err != nil {
				// Python: agent_manager.py:327-330 直接 await，异常向外传播并中断后续 agent。
				logger.Warn(logComponent).
					Err(err).
					Str("channel_id", chKey).
					Str("cache_key", entry.cacheKey).
					Msg("[AgentManager] agent reload_agent_config failed")
				return fmt.Errorf("channel %s cache %s reload agent config failed: %w", chKey, entry.cacheKey, err)
			}
		}

		// ⤴️ 10.3.2 Team: 更新 team evolution config（对齐 Python agent_manager.py L331-339）
		// Python: team_config = config if isinstance(config, dict) else get_config()
		// Python: await get_team_manager(channel_id).update_evolution_config(team_config)
		// Python: except Exception → 仅 warning 不中断（吞错语义对齐）。
		teamConfig := configPayload
		if teamConfig == nil {
			// 对齐 Python get_config()：加载默认 config.yaml（失败时降级空配置继续）。
			// 含 _normalize_config 后处理（2026-10-28 审查接线）
			if c, cfgErr := config.New("", config.WithNormalize(config.NormalizeConfig)); cfgErr == nil {
				if loaded, loadErr := c.Load(); loadErr == nil {
					teamConfig = loaded
				} else {
					logger.Warn(logComponent).Err(loadErr).
						Str("channel_id", chKey).
						Msg("[AgentManager] team evolution config hot-update: get_config fallback failed")
				}
			}
		}
		team.GetTeamManager(chKey).UpdateEvolutionConfig(ctx, teamConfig)

		// Python: L340: logger.info(f"channel {channel_id} reload agent config success.")
		logger.Info(logComponent).
			Str("channel_id", chKey).
			Msg("[AgentManager] channel reloaded agent config successfully")
	}

	// Python: L1871-1875 fingerprint/快照登记
	am.mu.Lock()
	am.lastReloadFingerprint = fingerprint
	am.mu.Unlock()

	// Python: L1877-1881 模型配置变更时，关闭已被删除/改掉凭证的旧 LLM 连接（增量关闭）
	if modelScope {
		am.EvictStaleLLMClients(configPayload)
	}

	return nil
}

// ──────────────────────────── 枚举 ────────────────────────────
// AgentFactory 创建 Agent 实例的工厂函数，返回 (*UapClawSwarm, error)。
// 生产环境使用默认的 NewUapClaw + CreateInstance；测试环境可注入 mock 工厂跳过真实 LLM 初始化。
type AgentFactory func(config map[string]any, mode, subMode string, agentDefinition map[string]any) (*UapClawSwarm, error)

// ──────────────────────────── 导出函数 ────────────────────────────
// NewAgentManager 创建 AgentManager 实例。
// Python: AgentManager.__init__()
func NewAgentManager() *AgentManager {
	return &AgentManager{
		agents:                      make(map[string]map[string]*agentEntry),
		agentCreateParams:           make(map[string]map[string]*agentCreateParamsEntry),
		clientCapabilitiesByChannel: make(map[string]map[string]any),
		latestEnvOverrides:          make(map[string]string),
		lastModelConnConfigs:        make(map[connDiffKey]*llmschema.ModelClientConfig),
		createAgentFactory:          defaultAgentFactory,
	}
}

// CleanupSessionRuntime 释放某会话在既有渠道 agent 上的内存运行时。
// Python: agent_manager.py cleanup_session_runtime（:863）
//
// 遍历该渠道缓存的每个 agent，调它的 CleanupSessionRuntime；单个 agent 失败
// 不中断其余（上游聚合后统一报错，Go 侧只告警，因为删除事务的其余步骤不该
// 因为一次清理失败而整体回滚）。
//
// 返回是否至少有一个 agent 报告清理到了东西——该值决定 disposed 是否落盘。
func (am *AgentManager) CleanupSessionRuntime(
	ctx context.Context, channelID, sessionID string,
) (bool, error) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return false, nil
	}
	channelKey := normalizeChannelID(channelID)

	am.mu.RLock()
	channelAgents := make([]*UapClawSwarm, 0)
	if cached, ok := am.agents[channelKey]; ok {
		for _, entry := range cached {
			if entry != nil && entry.agent != nil {
				channelAgents = append(channelAgents, entry.agent)
			}
		}
	}
	am.mu.RUnlock()

	cleaned := false
	for _, agent := range channelAgents {
		if !agent.HasSessionRuntime(sid) {
			continue
		}
		if err := agent.CleanupSessionRuntime(ctx, sid); err != nil {
			logger.Warn(logComponent).Err(err).
				Str("channel_id", channelKey).Str("session_id", sid).
				Msg("[AgentManager] cleanup_session_runtime failed")
			continue
		}
		cleaned = true
	}
	return cleaned, nil
}

// SetAgentFactory 设置 Agent 创建工厂函数（供测试注入 mock，生产环境不需要调用）。
func (am *AgentManager) SetAgentFactory(factory AgentFactory) {
	am.mu.Lock()
	defer am.mu.Unlock()
	am.createAgentFactory = factory
}

// PreSetAgent 预注册 Agent 实例到指定 channel 和 cacheKey。
// 用于测试或特殊初始化路径，跳过 createAgent 工厂调用。
// Python: 外部创建 agent 后 setattr 并放入 self.agents 的场景。
func (am *AgentManager) PreSetAgent(channelID, cacheKey string, agent *UapClawSwarm, mode, subMode, projectDir string) {
	channelKey := normalizeChannelID(channelID)
	entry := &agentEntry{
		agent:      agent,
		cacheKey:   cacheKey,
		mode:       mode,
		subMode:    subMode,
		projectDir: projectDir,
	}
	am.mu.Lock()
	defer am.mu.Unlock()
	if _, ok := am.agents[channelKey]; !ok {
		am.agents[channelKey] = make(map[string]*agentEntry)
	}
	am.agents[channelKey][cacheKey] = entry
}

// GetAgent 获取 Agent 实例，不存在则自动创建（无声明式定义）。
// Python: AgentManager.get_agent：异步，自动创建。
func (am *AgentManager) GetAgent(ctx context.Context, channelID, mode, projectDir, subMode string) (*UapClawSwarm, error) {
	return am.GetAgentWithDefinition(ctx, channelID, mode, projectDir, subMode, nil, "")
}

// GetAgentWithDefinition 获取（必要时创建）Agent 实例，可携带声明式 root-Agent 定义。
// Python: AgentManager.get_agent_for_request（agent_manager.py:2056-2060）
//
// agentDefinition 只在「createAgent」时传给 adapter（Python :719-726 create_kwargs），
// 不进 cacheKey —— 上游 _make_agent_cache_key 用 (mode, sub_mode, project_dir)，
// 定义不参与缓存分桶。
func (am *AgentManager) GetAgentWithDefinition(
	ctx context.Context, channelID, mode, projectDir, subMode string,
	agentDefinition map[string]any, agentDefinitionFingerprint string,
) (*UapClawSwarm, error) {
	// Python: L238-242: normalize → cacheKey → 查找
	channelKey := normalizeChannelID(channelID)
	modeKey := normalizeMode(mode)
	subModeKey := normalizeSubMode(subMode)
	projectKey := normalizeProjectDir(projectDir)
	cacheKey := makeAgentCacheKey(modeKey, subModeKey, projectKey)

	// Python: L243-245: cache hit → return
	am.mu.RLock()
	channelAgents, ok := am.agents[channelKey]
	if ok {
		if entry, ok2 := channelAgents[cacheKey]; ok2 {
			am.mu.RUnlock()
			return entry.agent, nil
		}
	}
	am.mu.RUnlock()

	// Python: L247-261: cache miss → _create_agent
	config := make(map[string]any)
	if projectKey != "" {
		config["project_dir"] = projectKey
	}
	// ⤴️ 10.6.24d 回填点⑤a: channel_key=="acp" 时合并 _build_acp_agent_config
	// Python: L250-254: if channel_key == "acp": config = {**config, **_build_acp_agent_config()}
	if channelKey == "acp" {
		config = mergeAcpAgentConfig(config, nil)
	}

	return am.createAgent(ctx, channelKey, modeKey, config, subModeKey, cacheKey,
		agentDefinition, agentDefinitionFingerprint)
}

// GetAgentNoWait 获取已有 Agent 实例，不自动创建。
// Python: AgentManager.get_agent_nowait：同步，不创建。
// 找不到时返回 nil。
func (am *AgentManager) GetAgentNoWait(channelID, mode, projectDir, subMode string) *UapClawSwarm {
	// Python: L278-279: normalize channel
	channelKey := normalizeChannelID(channelID)

	am.mu.RLock()
	defer am.mu.RUnlock()

	channelAgents, ok := am.agents[channelKey]
	if !ok || len(channelAgents) == 0 {
		return nil
	}

	// Python: L283-287: 1. 按 cacheKey 精确查找
	if mode != "" || projectDir != "" || subMode != "" {
		cacheKey := makeAgentCacheKey(mode, subMode, projectDir)
		if entry, ok2 := channelAgents[cacheKey]; ok2 {
			return entry.agent
		}
	}

	// Python: L289-299: 2. 按字段过滤遍历
	requestedMode := normalizeMode(mode)
	requestedSubMode := normalizeSubMode(subMode)
	requestedProjectDir := normalizeProjectDir(projectDir)

	for _, entry := range channelAgents {
		if requestedMode != "" && entry.mode != requestedMode {
			continue
		}
		if requestedSubMode != "" && entry.subMode != requestedSubMode {
			continue
		}
		if requestedProjectDir != "" && entry.projectDir != requestedProjectDir {
			continue
		}
		return entry.agent
	}

	// Python: L301-305: 3. 三个参数都为空时，优先返回 mode="agent" 的第一个，否则返回任意第一个
	if mode == "" && projectDir == "" && subMode == "" {
		for _, entry := range channelAgents {
			if entry.mode == "agent" {
				return entry.agent
			}
		}
		for _, entry := range channelAgents {
			return entry.agent
		}
	}

	return nil
}

// Initialize 初始化 AgentManager。
// Python: AgentManager.initialize(channel_id, extra_config) -> dict|None。
// 非 ACP 通道返回 nil；ACP 通道记录能力、重置 agents、以 code 模式创建并返回 capabilities。
func (am *AgentManager) Initialize(ctx context.Context, channelID string, extraConfig map[string]any) (map[string]any, error) {
	// Python: L160-182: channel_key == "acp" → 特殊处理
	channelKey := normalizeChannelID(channelID)
	if channelKey != "acp" {
		return nil, nil
	}
	// ⤴️ 10.6.24d 回填点⑤b
	logger.Info(logComponent).Msg("[AgentManager] ACP initialize")
	// Python L163-166: 记录 client_capabilities
	if extraConfig != nil {
		if clientCapabilities, ok := extraConfig["client_capabilities"].(map[string]any); ok {
			am.mu.Lock()
			am.clientCapabilitiesByChannel["acp"] = copyMap(clientCapabilities)
			am.mu.Unlock()
		}
	}
	// Python L168-176: cleanup 已有 ACP agents（异常仅 Warn）
	am.mu.Lock()
	acpAgents := am.agents["acp"]
	delete(am.agents, "acp")
	delete(am.agentCreateParams, "acp")
	am.mu.Unlock()
	if len(acpAgents) > 0 {
		logger.Info(logComponent).Msg("[AgentManager] Resetting ACP agent")
		for _, entry := range acpAgents {
			if err := entry.agent.Cleanup(); err != nil {
				logger.Warn(logComponent).Err(err).
					Msg("[AgentManager] ACP agent cleanup failed")
			}
		}
	}
	// Python L178-179: config + _create_agent("acp", "code", config)
	config := mergeAcpAgentConfig(nil, extraConfig)
	// ACP 路径不带声明式定义
	if _, err := am.createAgent(ctx, "acp", "code", config, "", "", nil, ""); err != nil {
		return nil, err
	}
	// Python L181: return ACP_DEFAULT_CAPABILITIES.copy()
	return e2aacp.AcpDefaultCapabilities(), nil
}

// CreateSession 创建会话。
// Python: AgentManager.create_session(channel_id, session_id) -> str。
func (am *AgentManager) CreateSession(channelID, sessionID string) (string, error) {
	// Python: L207-210: 有显式 sessionID → 直接返回
	explicitID := strings.TrimSpace(sessionID)
	if explicitID != "" {
		logger.Info(logComponent).
			Str("channel_id", channelID).
			Str("session_id", explicitID).
			Msg("[AgentManager] session ensured")
		return explicitID, nil
	}
	// Python: L211-215: ACP 通道 → acp_{uuid[:8]}
	channelKey := normalizeChannelID(channelID)
	// ⤴️ 10.6.24d 回填点⑤c
	if channelKey == "acp" {
		sessionID = fmt.Sprintf("acp_%s", randomAcpHex8())
		logger.Info(logComponent).
			Str("session_id", sessionID).
			Msg("[AgentManager] ACP session created")
		return sessionID, nil
	}
	// Python: L216-218: 其他 → "{channel_key}_{ts:x}_{uuid12}" 唯一会话 ID
	sessionID = fmt.Sprintf("%s_%x_%s", channelKey, time.Now().UnixMilli(), randomHex12())
	logger.Info(logComponent).
		Str("channel_id", channelID).
		Str("session_id", sessionID).
		Msg("[AgentManager] session id allocated")
	return sessionID, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// randomHex12 12 位随机 hex（对齐 Python uuid.uuid4().hex[:12]）。
func randomHex12() string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%012x", time.Now().UnixNano()&0xffffffffffff)
	}
	return hex.EncodeToString(b)
}

// GetClientCapabilities 获取客户端能力。
// Python: AgentManager.get_client_capabilities(channel_id)。
// 当前数据为空，等 ACP 实现后 initialize() 写入 clientCapabilitiesByChannel。
func (am *AgentManager) GetClientCapabilities(channelID string) map[string]any {
	// Python: L193-196: strip → get → copy or empty
	channelKey := strings.TrimSpace(channelID)
	am.mu.RLock()
	defer am.mu.RUnlock()
	caps, ok := am.clientCapabilitiesByChannel[channelKey]
	if !ok || caps == nil {
		return map[string]any{}
	}
	return copyMap(caps)
}

// ProcessMessage 处理非流式请求。
// Python: AgentManager.process_message(request)
// 供 TenantAgentPool 使用，不含 SwitchMode（SwitchMode 在 _handle_unary/_handle_stream 中）。
func (am *AgentManager) ProcessMessage(ctx context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	// Python: L439-456: 从 request 解析 channel_id/mode/workspace_dir → get_agent → agent.process_message
	// Python: L445-449: sub_mode 不参与实例查找，行为差异由下游 adapter 处理
	channelID := request.ChannelID
	mode, _ := resolveRequestOwnerMode(request)
	projectDir := resolveWorkspaceDirFromRequest(request)

	agent, err := am.GetAgent(ctx, channelID, mode, projectDir, "")
	if err != nil {
		// Python: L454-456: logger.error + raise
		logger.Error(logComponent).
			Err(err).
			Str("channel_id", channelID).
			Str("mode", mode).
			Msg("[AgentManager] process_message error: no available Agent")
		return nil, fmt.Errorf("[AgentManager] 渠道 %s 无可用 Agent: %w", channelID, err)
	}

	return agent.ProcessMessage(ctx, request)
}

// ProcessMessageStream 处理流式请求。
// Python: AgentManager.process_message_stream(request)
// 供 TenantAgentPool 使用，不含 SwitchMode（SwitchMode 在 _handle_unary/_handle_stream 中）。
func (am *AgentManager) ProcessMessageStream(ctx context.Context, request *schema.AgentRequest) (<-chan *schema.AgentResponseChunk, error) {
	// Python: L468-487: 同 process_message 但流式
	// Python: L445-449: sub_mode 不参与实例查找，行为差异由下游 adapter 处理
	channelID := request.ChannelID
	mode, _ := resolveRequestOwnerMode(request)
	projectDir := resolveWorkspaceDirFromRequest(request)

	agent, err := am.GetAgent(ctx, channelID, mode, projectDir, "")
	if err != nil {
		logger.Error(logComponent).
			Err(err).
			Str("channel_id", channelID).
			Str("mode", mode).
			Msg("[AgentManager] process_message_stream error: no available Agent")
		return nil, fmt.Errorf("[AgentManager] 渠道 %s 无可用 Agent: %w", channelID, err)
	}

	return agent.ProcessMessageStream(ctx, request)
}

// containsScope 判断 scope 集是否含指定域。
func containsScope(set map[string]struct{}, scope string) bool {
	_, ok := set[scope]
	return ok
}

// reloadFingerprint 计算 reload 指纹（config+env+target+scopes）。
// Python: agent_manager.py _reload_fingerprint 的 Go 近似（JSON 稳定序列化 + 哈希）。
func reloadFingerprint(configPayload map[string]any, envOverrides map[string]string,
	targetChannelID, targetSessionID string, scopes []string) string {
	h := sha256.New()
	configJSON, _ := json.Marshal(configPayload)
	h.Write(configJSON)
	envJSON, _ := json.Marshal(envOverrides)
	h.Write(envJSON)
	h.Write([]byte(targetChannelID))
	h.Write([]byte(targetSessionID))
	scopesJSON, _ := json.Marshal(scopes)
	h.Write(scopesJSON)
	return hex.EncodeToString(h.Sum(nil))
}

// RecreateAgent 重建 Agent 实例。
// Python: AgentManager.recreate_agent。
func (am *AgentManager) RecreateAgent(ctx context.Context, channelID string, immediate bool) ([]string, error) {
	// Python: L360-361: channel_key
	channelKey := normalizeChannelID(channelID)

	am.mu.Lock()
	channelAgents, ok := am.agents[channelKey]
	if !ok || len(channelAgents) == 0 {
		am.mu.Unlock()
		// Python: L362-367: no active agent → return []
		logger.Info(logComponent).
			Str("channel_key", channelKey).
			Msg("[AgentManager] recreate_agent: no active Agent in channel")
		return nil, nil
	}

	// Python: L369-378: 1. 备份创建参数
	existingModes := make([]string, 0, len(channelAgents))
	backupParams := make(map[string]*agentCreateParamsEntry)
	channelParams := am.agentCreateParams[channelKey]
	for cacheKey := range channelAgents {
		existingModes = append(existingModes, cacheKey)
		if params, ok2 := channelParams[cacheKey]; ok2 {
			backupParams[cacheKey] = params
		} else {
			// Python: L376-377: 未记录创建参数兜底
			backupParams[cacheKey] = &agentCreateParamsEntry{
				mode:     cacheKey,
				subMode:  "",
				config:   nil,
				cacheKey: cacheKey,
			}
		}
	}

	// Python: L380-397: 2. cleanup + 删除（失败时 warn 日志，对齐 Python try/except）
	for _, entry := range channelAgents {
		if err := entry.agent.Cleanup(); err != nil {
			logger.Warn(logComponent).Err(err).
				Str("cache_key", entry.cacheKey).
				Msg("[AgentManager] recreate cleanup failed")
		}
	}
	delete(am.agents, channelKey)
	delete(am.agentCreateParams, channelKey)
	am.mu.Unlock()

	// Python: L393-397
	logger.Info(logComponent).
		Str("channel_key", channelKey).
		Strs("modes", existingModes).
		Msg("[AgentManager] recreate_agent: Agent discarded")

	// Python: L399-404: immediate=False → 不重建
	if !immediate {
		logger.Info(logComponent).
			Str("channel_key", channelKey).
			Msg("[AgentManager] recreate_agent: will rebuild on next get_agent()")
		return existingModes, nil
	}

	// Python: L406-426: 3. 立即按原参数重建
	for cacheKey, params := range backupParams {
		_, err := am.createAgent(ctx, channelKey, params.mode, copyMap(params.config), params.subMode, cacheKey,
			params.agentDefinition, params.agentDefinitionFingerprint)
		if err != nil {
			// Python: L416-421: rebuild failed → error log but continue
			logger.Error(logComponent).
				Err(err).
				Str("cache_key", cacheKey).
				Msg("[AgentManager] recreate_agent: rebuild failed")
		}
	}

	// Python: L422-426
	logger.Info(logComponent).
		Str("channel_key", channelKey).
		Strs("modes", existingModes).
		Msg("[AgentManager] recreate_agent: rebuilt")

	return existingModes, nil
}

// CancelAllInflightWork 取消所有在途任务。
// Python: AgentManager.cancel_all_inflight_work(reason)。
func (am *AgentManager) CancelAllInflightWork(ctx context.Context, reason string) error {
	// Python: L186-191: 遍历所有 agents 调用 cancel_inflight_work(reason)
	am.mu.RLock()
	var agentsCopy []*UapClawSwarm
	for _, chAgents := range am.agents {
		for _, entry := range chAgents {
			agentsCopy = append(agentsCopy, entry.agent)
		}
	}
	am.mu.RUnlock()

	// Python: try/except + logger.exception
	for _, agent := range agentsCopy {
		if err := agent.CancelInflightWork(reason); err != nil {
			logger.Warn(logComponent).Err(err).
				Msg("[AgentManager] cancel_inflight_work failed")
		}
	}
	return nil
}

// Cleanup 清理资源。
// Python: AgentManager.cleanup。
func (am *AgentManager) Cleanup() error {
	// Python: L491-501: 遍历 cleanup → 清空 maps
	am.mu.Lock()
	defer am.mu.Unlock()

	for chKey, chAgents := range am.agents {
		for _, entry := range chAgents {
			// Python: L493-497: cleanup 失败时 warn 日志
			if err := entry.agent.Cleanup(); err != nil {
				logger.Warn(logComponent).Err(err).
					Msg("[AgentManager] agent cleanup failed")
			}
		}
		delete(am.agents, chKey)
	}

	am.agentCreateParams = make(map[string]map[string]*agentCreateParamsEntry)
	am.clientCapabilitiesByChannel = make(map[string]map[string]any)

	logger.Info(logComponent).Msg("[AgentManager] all agents cleaned up")
	return nil
}

// defaultAgentFactory 默认 Agent 工厂：NewUapClaw + CreateInstance。
func defaultAgentFactory(config map[string]any, mode, subMode string, agentDefinition map[string]any) (*UapClawSwarm, error) {
	agent := NewUapClaw()
	if err := agent.CreateInstance(
		WithCreateInstanceConfig(config),
		WithCreateInstanceMode(mode),
		WithCreateInstanceSubMode(subMode),
		WithCreateInstanceAgentDefinition(agentDefinition),
	); err != nil {
		return nil, fmt.Errorf("[AgentManager] 创建 Agent 实例失败: %w", err)
	}
	return agent, nil
}

// createAgent 创建 Agent 实例。
// Python: AgentManager._create_agent
func (am *AgentManager) createAgent(ctx context.Context, channelKey, mode string, config map[string]any, subMode, cacheKey string,
	agentDefinition map[string]any, agentDefinitionFingerprint string) (*UapClawSwarm, error) {
	// Python: L108-113: 1. 注入最新 env overrides
	am.mu.RLock()
	envOverrides := am.latestEnvOverrides
	am.mu.RUnlock()

	for key, val := range envOverrides {
		if val == "" {
			_ = os.Unsetenv(key)
		} else {
			_ = os.Setenv(key, val)
		}
	}

	// Python: L114-120: 2. normalize + 更新 config 中的 project_dir
	modeKey := normalizeMode(mode)
	subModeKey := normalizeSubMode(subMode)
	projectDir := normalizeProjectDir("")
	if config != nil {
		if pd, ok := config["project_dir"].(string); ok {
			projectDir = normalizeProjectDir(pd)
			if projectDir != "" {
				config["project_dir"] = projectDir
			}
		}
	}
	// Python: L121: agent_cache_key = cache_key or _make_agent_cache_key(...)
	if cacheKey == "" {
		cacheKey = makeAgentCacheKey(modeKey, subModeKey, projectDir)
	}

	// Python: L122-128
	logger.Info(logComponent).
		Str("channel_key", channelKey).
		Str("mode", modeKey).
		Str("sub_mode", subModeKey).
		Str("project_dir", projectDir).
		Msg("[AgentManager] creating Agent")

	// Python: L129-130: 3. 创建 UapClawSwarm + CreateInstance（通过工厂函数）
	am.mu.RLock()
	factory := am.createAgentFactory
	runtimeProvider := am.runtimeProvider
	am.mu.RUnlock()
	agent, err := factory(config, modeKey, subModeKey, agentDefinition)
	if err != nil {
		return nil, err
	}
	// P4：把执行账本归属方注入门面，使全部门面共享 Runtime 那一本账。
	// Python 门面不持有 coordinator（interface.py 里 0 命中），账本只在 Runtime。
	if runtimeProvider != nil {
		if runtime := runtimeProvider(); runtime != nil {
			agent.SetAgentRuntime(runtime)
		}
	}

	// Python: L131-134: 4. setattr → agentEntry
	entry := &agentEntry{
		agent:      agent,
		cacheKey:   cacheKey,
		mode:       modeKey,
		subMode:    subModeKey,
		projectDir: projectDir,
	}

	// Python: L135: 5. 写入 agents map
	am.mu.Lock()
	if _, ok := am.agents[channelKey]; !ok {
		am.agents[channelKey] = make(map[string]*agentEntry)
	}
	am.agents[channelKey][cacheKey] = entry

	// Python: L137-142: 6. 写入 agentCreateParams
	if _, ok := am.agentCreateParams[channelKey]; !ok {
		am.agentCreateParams[channelKey] = make(map[string]*agentCreateParamsEntry)
	}
	am.agentCreateParams[channelKey][cacheKey] = &agentCreateParamsEntry{
		mode:                       modeKey,
		subMode:                    subModeKey,
		config:                     copyMap(config),
		cacheKey:                   cacheKey,
		agentDefinition:            copyMap(agentDefinition),
		agentDefinitionFingerprint: agentDefinitionFingerprint,
	}
	am.mu.Unlock()

	// Python: L143
	logger.Info(logComponent).
		Str("channel_key", channelKey).
		Str("cache_key", cacheKey).
		Msg("[AgentManager] Agent created")

	return agent, nil
}

// normalizeChannelID 规范化通道 ID。
// Python: _normalize_channel_id — None→"default"，strip
func normalizeChannelID(channelID string) string {
	s := strings.TrimSpace(channelID)
	if s == "" {
		return "default"
	}
	return s
}

// normalizeMode 规范化模式。
// Python: _normalize_mode — None→"agent"，strip
func normalizeMode(mode string) string {
	s := strings.TrimSpace(mode)
	if s == "" {
		return "agent"
	}
	return s
}

// normalizeSubMode 规范化子模式。
// Python: _normalize_sub_mode — None→""，strip
func normalizeSubMode(subMode string) string {
	return strings.TrimSpace(subMode)
}

// normalizeProjectDir 规范化项目目录。
// Python: _normalize_project_dir — None→""，strip+abspath+expanduser
func normalizeProjectDir(projectDir string) string {
	raw := strings.TrimSpace(projectDir)
	if raw == "" {
		return ""
	}
	// Python: os.path.expanduser
	if strings.HasPrefix(raw, "~") {
		home, err := os.UserHomeDir()
		if err == nil {
			raw = strings.Replace(raw, "~", home, 1)
		}
	}
	// Python: os.path.abspath
	abs, err := filepath.Abs(raw)
	if err != nil {
		return raw
	}
	// Python: os.path.normcase（Linux 下 filepath.Clean 等价）
	return filepath.Clean(abs)
}

// makeAgentCacheKey 生成 Agent 缓存键。
// 格式：{mode}:{subMode}:{projectDir}
// Python: _make_agent_cache_key
func makeAgentCacheKey(mode, subMode, projectDir string) string {
	return fmt.Sprintf("%s:%s:%s", normalizeMode(mode), normalizeSubMode(subMode), normalizeProjectDir(projectDir))
}

// copyMap 深拷贝 map[string]any（仅一层）。
func copyMap(m map[string]any) map[string]any {
	return maps.Clone(m)
}

// copyStringMap 深拷贝 map[string]string。
func copyStringMap(m map[string]string) map[string]string {
	return maps.Clone(m)
}

// mergeAcpAgentConfig 构造 ACP 专用 Agent 配置（base 合并 extra 后强制双键）。
// Python: _build_acp_agent_config (agent_manager.py L55-71)
func mergeAcpAgentConfig(base map[string]any, extraConfig map[string]any) map[string]any {
	config := map[string]any{
		"agent_name":             "acp_agent",
		"channel_id":             "acp",
		"tool_profile":           "acp",
		"enable_filesystem_rail": true,
	}
	for k, v := range base {
		config[k] = v
	}
	for k, v := range extraConfig {
		config[k] = v
	}
	// Python L69-70: update 后强制覆盖
	config["channel_id"] = "acp"
	config["tool_profile"] = "acp"
	return config
}

// randomAcpHex8 生成 8 位随机十六进制串（uuid.uuid4().hex[:8] 等价）。
func randomAcpHex8() string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand 失败极罕见（Python uuid 同样不处理）；回退时间戳低位
		return fmt.Sprintf("%08x", time.Now().UnixNano()&0xffffffff)
	}
	return hex.EncodeToString(b)
}

// stringMapToAny 将 map[string]string 转为 map[string]any，
// 用于适配 adapter 接口中 map[string]any 的参数签名。
func stringMapToAny(m map[string]string) map[string]any {
	if m == nil {
		return nil
	}
	result := make(map[string]any, len(m))
	for k, v := range m {
		result[k] = v
	}
	return result
}

// resolveWorkspaceDirFromRequest 从请求中解析 workspace_dir。
// Python: params.get("workspace_dir")
func resolveWorkspaceDirFromRequest(request *schema.AgentRequest) string {
	if request.Params == nil {
		return ""
	}
	var params map[string]any
	if err := json.Unmarshal(request.Params, &params); err != nil {
		return ""
	}
	if wd, ok := params["workspace_dir"].(string); ok {
		return wd
	}
	return ""
}

// resolveRequestOwnerMode 解析请求的 manager owner 模式（不依赖 runtime 层）。
// Python: agent_manager.py:101-127 _resolve_request_owner_mode
//
// 上游 AgentManager 对 jiuwenswarm.runtime.* 零依赖——本函数就是那份自包含解析：
// 只经 gateway.common.mode_matrix 的纯函数（Go 侧在 schema 包）算 (managerMode, subMode)，
// 不走 runtime.ResolveAgentRequestModeFromRequest 那套完整 ResolvedMode 组装。
//
// 与 runtime 版的差别只在返回面：本函数只取「找 agent 实例需要的两个值」，
// 不产出 canonical / isPlan / normalMode 等运行期字段。
func resolveRequestOwnerMode(request *schema.AgentRequest) (mode, subMode string) {
	params := parseRequestParams(request)
	modeText := schema.CanonicalizeModeText(stringParamOrEmpty(params, "mode", "agent"))

	// ① 新三段 canonical 直接命中
	if managerMode, managerSubMode, _, ok := schema.ResolveNewCanonicalModeText(modeText); ok {
		return managerMode, managerSubMode
	}
	// ② Web 组合：base mode + work_mode
	if workMode := schema.NormalizeWorkMode(params["work_mode"]); workMode != "" {
		if managerMode, managerSubMode, _, ok := schema.ComposeWebMode(modeText, workMode); ok {
			return managerMode, managerSubMode
		}
	}
	// ③ 旧 canonical 经 deprecate 后再试
	if managerMode, managerSubMode, _, ok := schema.ResolveNewCanonicalModeText(
		schema.DeprecateMode(modeText)); ok {
		return managerMode, managerSubMode
	}
	// ④ 按点切分并推导 subMode。
	// Python: request.py:305-330 —— 裸 mode 的 subMode 由 default_sub_modes 给出，
	// 其中 code 默认 "normal"（:318）；team 的 subMode 恒为空（:311-314）；
	// code 的 subMode 不在 {plan,normal,team} 时回落 "normal"（:320-321）。
	parts := strings.Split(modeText, ".")
	baseMode := parts[0]
	if baseMode == "" {
		baseMode = "agent"
	}
	if baseMode == "agent" {
		if schema.NormalizeWorkMode(params["work_mode"]) == "code" {
			return "code", "normal"
		}
		return "agent", ""
	}
	if baseMode == "team" {
		return "team", ""
	}
	derivedSub := ""
	if len(parts) > 1 && parts[1] != "" {
		derivedSub = parts[1]
	} else if baseMode == "code" {
		derivedSub = "normal"
	}
	if baseMode == "code" && derivedSub != "plan" && derivedSub != "normal" && derivedSub != "team" {
		derivedSub = "normal"
	}
	// ⑤ 末尾按 work_mode 重折算 agent/code 的等价形态
	// Python: request.py:322-327
	canonical := baseMode
	if derivedSub != "" {
		canonical = baseMode + "." + derivedSub
	}
	if canonical == "agent" || canonical == "code" || canonical == "code.normal" {
		switch schema.NormalizeWorkMode(params["work_mode"]) {
		case "code":
			return "code", "normal"
		case "work":
			return "agent", ""
		}
	}
	return baseMode, derivedSub
}

// stringParamOrEmpty 取字符串参数，缺失或非字符串时用兜底值。
func stringParamOrEmpty(params map[string]any, key, fallback string) string {
	if v, ok := params[key].(string); ok && strings.TrimSpace(v) != "" {
		return v
	}
	return fallback
}

// GetChatAgent 按 mode/subMode/projectDir 取聊天 agent（runtime.AgentManagerPort 实现）。
// Python: runtime/request.py prepare_chat_turn 中的 get_agent_for_request（简化版，无原子准入）。
// agentDefinition / fingerprint 非空时用于创建声明式 root agent。
func (am *AgentManager) GetChatAgent(ctx context.Context, channelID, mode, subMode, projectDir string,
	agentDefinition map[string]any, agentDefinitionFingerprint string) (schema.ChatAgentPort, error) {
	agent, err := am.GetAgentWithDefinition(ctx, channelID, mode, projectDir, subMode,
		agentDefinition, agentDefinitionFingerprint)
	if err != nil {
		return nil, err
	}
	return agent, nil
}

// GetChatAgentNoWait 非阻塞返回符合条件的既有 agent（不存在时返回 nil）。
// Python: AgentManager.get_agent_nowait
func (am *AgentManager) GetChatAgentNoWait(channelID, mode, projectDir, subMode string) schema.ChatAgentPort {
	agent := am.GetAgentNoWait(channelID, mode, projectDir, subMode)
	if agent == nil {
		return nil
	}
	return agent
}

// HasActiveGoal 检查某会话是否持有活跃 goal，不借出也不创建 agent。
// Python: agent_manager.py:1423-1431
//
// 逐个询问已缓存的 channel agent：探针路径必须只读，否则一次准入判定就会
// 凭空造出一个 agent（并触发模型初始化）。
func (am *AgentManager) HasActiveGoal(channelID, sessionID string) bool {
	am.mu.RLock()
	channelAgents := am.agents[normalizeChannelID(channelID)]
	candidates := make([]*UapClawSwarm, 0, len(channelAgents))
	for _, entry := range channelAgents {
		if entry != nil && entry.agent != nil {
			candidates = append(candidates, entry.agent)
		}
	}
	am.mu.RUnlock()

	for _, agent := range candidates {
		if checker := agent.adapterSnapshot(); checker != nil && checker.HasActiveGoal(sessionID) {
			return true
		}
	}
	return false
}

// GetAgentForSessionNowait 返回缓存中持有该会话运行时的 channel agent。
// 不新建 agent、不借出；找不到返回 nil。
// Python: agent_manager.py:1432-1467 get_agent_for_session_nowait
func (am *AgentManager) GetAgentForSessionNowait(channelID, sessionID string) *UapClawSwarm {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return nil
	}
	channelKey := normalizeChannelID(channelID)
	am.mu.RLock()
	cached := am.agents[channelKey]
	keys := make([]string, 0, len(cached))
	entries := make([]*agentEntry, 0, len(cached))
	for key, entry := range cached {
		if entry == nil || entry.agent == nil {
			continue
		}
		keys = append(keys, key)
		entries = append(entries, entry)
	}
	am.mu.RUnlock()
	order := make([]int, len(keys))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool { return keys[order[i]] < keys[order[j]] })
	for _, idx := range order {
		if entries[idx].agent.HasSessionRuntime(sid) {
			return entries[idx].agent
		}
	}
	return nil
}

// ReleaseSubagentRuntimeForSession 释放该会话所属 Agent 的常驻子代理运行时。
// Python: agent_manager.py:1027-1051 release_subagent_runtime_for_session
//
// 先按会话运行时定位 owner agent，未命中回退通用 get_agent_nowait；从
// adapter 调 release_subagent_runtime_for_session（缺失返回 false）。
// adapter 返回错误仍返回 true 并告警（对齐上游 try/except 吞错语义）。
func (am *AgentManager) ReleaseSubagentRuntimeForSession(channelID, sessionID, reason string) bool {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return false
	}
	agent := am.GetAgentForSessionNowait(channelID, sid)
	if agent == nil {
		agent = am.GetAgentNoWait(channelID, "", "", "")
	}
	if agent == nil {
		return false
	}
	adapterValue := agent.adapterSnapshot()
	if adapterValue == nil {
		return false
	}
	releaser, ok := adapterValue.(interface {
		ReleaseSubagentRuntimeForSession(sessionID, reason string) error
	})
	if !ok {
		return false
	}
	if err := releaser.ReleaseSubagentRuntimeForSession(sid, reason); err != nil {
		logger.Warn(logComponent).Err(err).
			Str("channel_id", channelID).
			Str("session_id", sid).
			Str("reason", reason).
			Msg("release subagent runtime for session failed")
	}
	return true
}

// SetRuntimeProvider 注入执行账本归属方提供者。
// Python: 门面不持有 coordinator，账本由 AgentRuntime 唯一持有。
//
// 装配顺序：AgentServer 先建 Runtime（Runtime 自建账本），再调本方法注册；
// 此后每次 createAgent 都会把同一本账注入新建门面。
func (am *AgentManager) SetRuntimeProvider(provider func() AgentRuntimeHandle) {
	am.mu.Lock()
	defer am.mu.Unlock()
	am.runtimeProvider = provider
}

// SetHeartbeatService 注入进程级心跳服务（single 与 Team agent 两路发布）。
// Python: agent_manager.py:250-261 set_heartbeat_service
// （设字段 + set_heartbeat_job_service(context) 进程级 + 遍历已建 agents 转发）；
// 25.6 批二：进程级发布经 buildctx.SetHeartbeatJobService，遍历转发经门面
// SetHeartbeatService；服务体（HeartbeatRailRuntime）⤴️15.20，装配暂传 nil。
func (am *AgentManager) SetHeartbeatService(service buildctx.HeartbeatJobService) {
	am.mu.Lock()
	am.heartbeatService = service
	am.mu.Unlock()
	// Python: set_heartbeat_job_service(service)（进程级 ContextVar → Go 静态发布）
	buildctx.SetHeartbeatJobService(service)
	// Python: for agents in self.agents.values(): for agent: agent.set_heartbeat_service(service)
	am.mu.RLock()
	snapshot := make([]*UapClawSwarm, 0)
	for _, byMode := range am.agents {
		for _, entry := range byMode {
			snapshot = append(snapshot, entry.agent)
		}
	}
	am.mu.RUnlock()
	for _, agent := range snapshot {
		agent.SetHeartbeatService(service)
	}
}

// RootAdapterSnapshot 首个 live Agent 实例的 adapter 快照（Python
// agent_manager._adapter 的等价访问器，mcp 连接器 live 联动钩子消费）。
// 偏差 R-6-go-2：Go 无进程级根 adapter（agents 按 channel 分桶）；
// os.environ 是进程全局的，任一 live 实例的凭证同步/按名装卸覆盖全进程
// （Python interface.py:5940 注释同义）。回收条件：Go 装配进程级根 adapter 时切换。
func (am *AgentManager) RootAdapterSnapshot() adapter.AgentAdapter {
	am.mu.RLock()
	defer am.mu.RUnlock()
	for _, byKey := range am.agents {
		for _, entry := range byKey {
			if entry == nil || entry.agent == nil {
				continue
			}
			if a := entry.agent.adapterSnapshot(); a != nil {
				return a
			}
		}
	}
	return nil
}

// IsSessionBusy 判断任一缓存 agent 是否正为该会话执行工作。
// Python: server/diagnosis/host.py is_session_busy（22.9 装配缝；鸭子类型逐 agent
// 检查在 Go 需类型化访问私有缓存，落位 Manager 方法等价 D-22.9-7）。
// 检查面：HasSessionRuntime（队列/任务状态）+ sessionManager.GetCurrentTask；
// adapter 侧 is_session_active 面当前不存在，等价 Python 检查器缺省 None 跳过分支。
func (am *AgentManager) IsSessionBusy(sessionID string) bool {
	am.mu.RLock()
	snapshot := make([]*UapClawSwarm, 0, 8)
	for _, cached := range am.agents {
		for _, entry := range cached {
			if entry != nil && entry.agent != nil {
				snapshot = append(snapshot, entry.agent)
			}
		}
	}
	am.mu.RUnlock()
	for _, agent := range snapshot {
		if !agent.HasSessionRuntime(sessionID) {
			continue
		}
		if agent.sessionManager != nil && agent.sessionManager.GetCurrentTask(sessionID) {
			return true
		}
	}
	return false
}
