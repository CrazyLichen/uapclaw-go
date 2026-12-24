package adapter

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	llm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	mcptypes "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool/mcp/types"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/resources_manager"
	swarmtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
	mcpconfig "github.com/uapclaw/uapclaw-go/internal/swarm/common"
	mcpruntime "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/mcp"
)

// 预热常量（Python mcp_config.py:30-31 _PREWARM_MAX_CONCURRENCY/_PREWARM_STALL_TIMEOUT_S）。
const (
	mcpPrewarmMaxConcurrency = 6
	mcpPrewarmStallTimeout   = 120 * time.Second
)

// ──────────────────────────── 非导出函数 ────────────────────────────

// registerMcpServersFromConfig 从配置注册 MCP 服务。
// Python: _register_mcp_servers_from_config(config_base, tag) (line 1169-1213)
//
// 从 configBase["mcp_servers"] 提取 MCP 配置列表，对每个启用的条目调 registerMcpServer。
func (d *DeepAdapter) registerMcpServersFromConfig(ctx context.Context, configBase map[string]any, tag string) error {
	entries := d.extractEnabledMcpServerEntries(configBase)
	for _, entry := range entries {
		config := d.buildMcpServerConfig(entry)
		if config == nil {
			continue
		}
		if err := d.registerMcpServer(ctx, config, tag); err != nil {
			logger.Warn(logComponent).
				Err(err).
				Str("server_id", config.ServerID).
				Str("tag", tag).
				Msg("MCP service registration failed, skipping")
			continue
		}
	}

	logger.Info(logComponent).
		Int("count", len(entries)).
		Str("tag", tag).
		Msg("MCP service registration completed")
	return nil
}

// syncMcpServersForRuntime 热同步 MCP 服务配置。
// Python: _sync_mcp_servers_for_runtime(config_base, tag) (line 1214-1273)
//
// 对比当前已注册 vs 配置中的，执行 to_remove/to_add/to_check。
func (d *DeepAdapter) syncMcpServersForRuntime(ctx context.Context, configBase map[string]any, tag string) error {
	entries := d.extractEnabledMcpServerEntries(configBase)
	newIDs := make(map[string]bool)
	for _, entry := range entries {
		config := d.buildMcpServerConfig(entry)
		if config != nil {
			newIDs[config.ServerID] = true
		}
	}

	// to_remove: 已注册但新配置中不存在
	for id := range d.registeredMCPServerIDs {
		if !newIDs[id] {
			if err := d.unregisterMcpServer(ctx, id); err != nil {
				logger.Warn(logComponent).Err(err).Str("server_id", id).Msg("MCP service removal failed")
			}
		}
	}

	// to_add: 新配置中存在但未注册
	for _, entry := range entries {
		config := d.buildMcpServerConfig(entry)
		if config == nil {
			continue
		}
		if !d.registeredMCPServerIDs[config.ServerID] {
			if err := d.registerMcpServer(ctx, config, tag); err != nil {
				logger.Warn(logComponent).Err(err).Str("server_id", config.ServerID).Msg("MCP service registration failed")
				continue
			}
		}
	}

	// to_check: 已注册且新配置中也存在 → 刷新
	for id := range d.registeredMCPServerIDs {
		if newIDs[id] {
			if _, err := runner.GetResourceMgr().RefreshMcpServer(ctx, id); err != nil {
				logger.Warn(logComponent).Err(err).Str("server_id", id).Msg("MCP service refresh failed")
			}
		}
	}

	// MCP 可能携带技能包（skill_installer 写盘），服务增删后必须重载技能 rail
	// 并清会话基线，否则新装技能在本会话不可见、卸载技能仍可调用。
	// Python: agent_ws_server 在 MCP 卸载/断开/删除后调用 refresh_skill_rails
	if err := d.RefreshSkillRails(ctx); err != nil {
		logger.Warn(logComponent).Err(err).Msg("refresh skill rails after mcp sync failed")
	}

	logger.Info(logComponent).Str("tag", tag).Msg("MCP service hot-sync completed")
	return nil
}

// buildMcpServerConfig 从配置条目构建 McpServerConfig。
// Python: _build_mcp_server_config() (line 972-1020)
func (d *DeepAdapter) buildMcpServerConfig(entry map[string]any) *mcptypes.McpServerConfig {
	name, _ := entry["name"].(string)
	serverPath, _ := entry["server_path"].(string)
	clientType, _ := entry["client_type"].(string)
	if name == "" || serverPath == "" {
		return nil
	}

	opts := make([]mcptypes.McpServerConfigOption, 0)
	if id, ok := entry["server_id"].(string); ok && id != "" {
		opts = append(opts, mcptypes.WithServerID(id))
	}
	if params, ok := entry["params"].(map[string]any); ok {
		// args 归一成 []string 单一形态（JSON 解码产物是 []any）：
		// stdio 客户端 extractStringSliceParam 只认 []string，双形态并存
		// 会让其中一形被静默吞参（本批裁决：args 统一 []string）。
		if rawArgs, ok := params["args"].([]any); ok {
			args := make([]string, 0, len(rawArgs))
			for _, item := range rawArgs {
				if s, ok := item.(string); ok {
					args = append(args, s)
				}
			}
			params["args"] = args
		}
		opts = append(opts, mcptypes.WithParams(params))
	}
	if headers, ok := entry["auth_headers"].(map[string]any); ok {
		h := make(map[string]string)
		for k, v := range headers {
			if s, ok := v.(string); ok {
				h[k] = s
			}
		}
		opts = append(opts, mcptypes.WithAuthHeaders(h))
	}

	return mcptypes.NewMcpServerConfig(name, serverPath, clientType, opts...)
}

// extractEnabledMcpServerEntries 从配置提取启用的 MCP 条目。
// Python: _extract_enabled_mcp_server_entries() (line 1021-1060)
// 配置结构: configBase["mcp"]["servers"] — 嵌套两级，值为列表
func (d *DeepAdapter) extractEnabledMcpServerEntries(configBase map[string]any) []map[string]any {
	// Python: mcp_cfg = config_base.get("mcp", {})
	mcpCfg, _ := configBase["mcp"].(map[string]any)
	if mcpCfg == nil {
		return nil
	}

	// Python: servers = mcp_cfg.get("servers", [])
	serversRaw, ok := mcpCfg["servers"]
	if !ok || serversRaw == nil {
		return nil
	}

	// servers 是列表格式 []map[string]any（直接构建）或 []any（JSON 反序列化后）
	var result []map[string]any

	switch s := serversRaw.(type) {
	case []map[string]any:
		for _, entry := range s {
			if d.isMcpServerEntryEnabled(entry) {
				result = append(result, entry)
			}
		}
	case []any:
		for _, item := range s {
			entry, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if d.isMcpServerEntryEnabled(entry) {
				result = append(result, entry)
			}
		}
	}

	return result
}

// isMcpServerEntryEnabled 检查 MCP 服务器条目是否启用。
// Python: enabled 字段默认 true
func (d *DeepAdapter) isMcpServerEntryEnabled(entry map[string]any) bool {
	enabled := true
	if v, ok := entry["enabled"]; ok {
		if b, ok := v.(bool); ok {
			enabled = b
		}
	}
	return enabled
}

// registerMcpServer 注册 MCP 服务：ResourceMgr 全局注册 + 本 adapter 实例的
// ability_manager.add + 自身 registeredMCPServers 簿记。
// Python: _register_mcp_server()/_register_static_mcp_server
// （interface_deep.py:5983-6175）——ResourceMgr 是进程级全局注册面；模型可见的
// 工具面来自会话 agent 的 AbilityManager.ListToolInfo MCP 懒加载（am.mcpServers），
// 漏挂则 mcp_* 工具永不进 tools schema（Python :6093/:6162 ability_manager.add）。
// 簿记（:6095-6097/:6164-6165 _registered_mcp_server_ids/_registered_mcp_servers）
// 与 Python 同址在注册体内维护，调用方不再重复登记。
func (d *DeepAdapter) registerMcpServer(ctx context.Context, config *mcptypes.McpServerConfig, tag string) error {
	_, err := runner.GetResourceMgr().AddMcpServer(ctx, config, resources_manager.WithMcpTag(resources_manager.Tag(tag)))
	if err != nil {
		return fmt.Errorf("AddMcpServer 失败: %w", err)
	}
	// Python: self._instance.ability_manager.add(cfg)（:6093 kernel 段/:6162 直连段）
	if d.instance != nil {
		if am := d.instance.AbilityManager(); am != nil {
			if result := am.Add(config); !result.Added {
				logger.Warn(logComponent).
					Str("server_id", config.ServerID).
					Str("server_name", config.ServerName).
					Str("reason", result.Reason).
					Msg("MCP ability registration skipped")
			}
		}
	}
	d.registeredMCPServerIDs[config.ServerID] = true
	d.registeredMCPServers[config.ServerID] = config
	logger.Info(logComponent).
		Str("server_id", config.ServerID).
		Str("server_name", config.ServerName).
		Str("tag", tag).
		Msg("MCP service registered")
	return nil
}

// unregisterMcpServer 从 ResourceMgr 移除 MCP 服务，并从本 adapter 实例的
// ability_manager 摘除（Python :6136-6140 ability_manager.remove(server_name)）
// 与簿记（:6141-6143 discard/pop）。簿记与 Python 同址在注销体内维护。
// Python: _unregister_mcp_server() (line 1101-1130)
func (d *DeepAdapter) unregisterMcpServer(ctx context.Context, serverID string) error {
	_, err := runner.GetResourceMgr().RemoveMcpServer(ctx, serverID)
	if err != nil {
		return fmt.Errorf("RemoveMcpServer 失败: %w", err)
	}
	if cfg := d.registeredMCPServers[serverID]; cfg != nil && d.instance != nil {
		if am := d.instance.AbilityManager(); am != nil {
			// Python: remove 失败仅告警不阻断（:6139-6140 except → warning）。
			_ = am.Remove(cfg.ServerName)
		}
	}
	delete(d.registeredMCPServerIDs, serverID)
	delete(d.registeredMCPServers, serverID)
	logger.Info(logComponent).
		Str("server_id", serverID).
		Msg("MCP service removed")
	return nil
}

// ──────────────────────────── 按名装卸与会话 reconcile（R-6 回填） ────────────────────────────

// childSkillRetrievalSessionEnabled child 冻结的技能检索会话开关。
// Python: getattr(existing, "_skill_retrieval_session_enabled", False)（:4189-4194）。
func childSkillRetrievalSessionEnabled(child *DeepAdapter) bool {
	return child.skillRetrievalSessionEnabled != nil && *child.skillRetrievalSessionEnabled
}

// mcpChildProfile 首次 reconcile 替换判据消费的 child 能力面（窄接口：DeepAdapter
// 调用协作方能力；stub/fake 等价物不实现则跳过该判据，语义同 reconcileTarget）。
type mcpChildProfile interface {
	// ReconcileStarted 首次 MCP reconcile 是否已开始（Python :4171-4181）。
	ReconcileStarted() bool
	// MarkReconcileStarted 认领 immutable first-chat 快照（Python :4235-4240）。
	MarkReconcileStarted()
	// FrozenMcpScanNames 冻结的构造期 MCP 扫描名单（Python :4186-4194 frozen）。
	FrozenMcpScanNames() []string
	// SkillRetrievalEnabled child 冻结的技能检索会话开关。
	SkillRetrievalEnabled() bool
	// SkillRetrievalProfileMatches 请求模型画像是否与 child 冻结画像一致。
	SkillRetrievalProfileMatches(modelName string) bool
}

// SkillRetrievalEnabled 导出包装（mcpChildProfile 消费）。
func (d *DeepAdapter) SkillRetrievalEnabled() bool {
	return d.skillRetrievalSessionEnabled != nil && *d.skillRetrievalSessionEnabled
}

// ReconcileStarted 导出包装（mcpChildProfile 消费）。
func (d *DeepAdapter) ReconcileStarted() bool { return d.sessionMcpReconcileStarted }

// MarkReconcileStarted 导出包装（mcpChildProfile 消费；Python
// mark_session_mcp_reconcile_started :2654-2656，调用方持会话锁）。
func (d *DeepAdapter) MarkReconcileStarted() { d.sessionMcpReconcileStarted = true }

// FrozenMcpScanNames 导出包装（mcpChildProfile 消费）。
func (d *DeepAdapter) FrozenMcpScanNames() []string {
	return append([]string{}, d.initialSkillScanMCPNames...)
}

// nameSetOf []string → 归一化 name 集合（去空白、去空）。
func nameSetOf(names []string) map[string]bool {
	set := map[string]bool{}
	for _, n := range names {
		if trimmed := strings.TrimSpace(n); trimmed != "" {
			set[trimmed] = true
		}
	}
	return set
}

// nameSetsEqual 集合相等（键集一致）。
func nameSetsEqual(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

// skillRetrievalModelProfileMatches 请求模型是否与 child 冻结画像一致。
// Python: skill_retrieval_model_profile_matches（:2620-2626）→
// _skill_retrieval_model_profile_matches（:7068-7093）。requested 空 → true；
// 解析失败 → 仅当 child 无冻结上下文模型时一致；命中则比对实际 model_name
// 与 discovery settings 的 context window。
// 偏差 b-prof-1：`#index`/stable-id 路由半区随 23.4d 挂账（与
// resolveSessionSelectionModel 偏差 2 同源），本实现覆盖纯 model_name 命中
// 与默认模型回退两条主路径。
func (d *DeepAdapter) skillRetrievalModelProfileMatches(requestedModelName string) bool {
	requested := strings.TrimSpace(requestedModelName)
	if requested == "" {
		return true
	}
	selected := d.resolveModelForRequestedName(requested)
	if selected == nil {
		return d.skillRetrievalContextModelName == ""
	}
	actual := ""
	if selected.ModelConfig != nil {
		actual = strings.TrimSpace(selected.ModelConfig.ModelName)
	}
	settings := swarmtools.BuildModelDiscoverySettings(d.configBaseSnapshot(), requested, selected.ModelConfig, nil)
	return actual == d.skillRetrievalContextModelName &&
		settings.ContextWindowTokens == d.skillRetrievalContextWindowTokens
}

// resolveModelForRequestedName 按请求名解析模型对象（子集）。
// Python: _resolve_model_by_name（:8444-…）——纯 model_name 命中 child
// modelCache；未命中回落默认模型（Python :8470-8474 requested 空分支语义的
// 非空名等价：缓存缺失时解析 catalog/默认，Go 侧以默认模型快照兜底）。
func (d *DeepAdapter) resolveModelForRequestedName(name string) *llm.Model {
	_, cache, _ := d.modelsSnapshot()
	if m, ok := cache[name]; ok {
		return m
	}
	return d.modelSnapshot()
}

// ComputeChatSendMcpNeeded chat.send 装备参数合成会话 MCP needed 集合。// Python: compute_chat_send_mcp_needed（interface.py:182-232）——params.mcp
// ∪ 装备包 connectors，恒返回列表（None/[] 不丢本轮装备声明的 connectors）。
// 模板/插件 connectors 半区：Go 装备包尚无 MCP 绑定面（equipment gate 步骤 6
// D-eq-3 / plugin D-eq-4 恒空），随批偏差登记，回收条件：装备 manifest 携带
// mcps 引用时随批补 collect_connectors_for_packages 等价物。
func ComputeChatSendMcpNeeded(params map[string]any) []string {
	out := []string{}
	seen := map[string]bool{}
	raw, _ := params["mcp"].([]any)
	for _, item := range raw {
		name, ok := item.(string)
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// ChatModelName chat.send params 的 model_name 字段（供 R-6 画像判据）。
func ChatModelName(params map[string]any) string {
	name, _ := params["model_name"].(string)
	return name
}

// ──────────────────────────── 进程级 MCP 预热（R-6 配套） ────────────────────────────

// GetMCPServerConfig 按名取合并列表中的单个 MCP 条目。
// Python: get_mcp_server_config（common/config.py:3181）经 common.GetMCPServerConfig。
func (d *DeepAdapter) GetMCPServerConfig(name string) map[string]any {
	return mcpconfig.GetMCPServerConfig(name)
}

// mcpReconcileTarget reconcile 面向的子适配器能力面（窄接口：DeepAdapter
// 调用协作方能力；CodeAdapter 由 deep 委托满足）。
type mcpReconcileTarget interface {
	RegisterMcpByName(ctx context.Context, name string) error
	UnregisterMcpByName(ctx context.Context, name string) error
	RefreshSkillRails(ctx context.Context) error
	HasLiveMcpInstance() bool
	SelectedMcpSnapshot() map[string]bool
	SetSelectedMcpNames(names map[string]bool)
	RegisteredMcpHasName(name string) bool
	// RegisterMcpServerInstance 单实例注册：ResourceMgr 全局注册 + 本实例
	// ability_manager.add + 自身 registeredMCPServers 簿记。Python 逐 adapter
	// 调用 register_mcp_server（:6246），各自挂各自的 instance 能力面。
	RegisterMcpServerInstance(ctx context.Context, config *mcptypes.McpServerConfig, tag string) error
	// RegisteredMcpServersSnapshot 本 adapter 已注册 MCP 配置快照
	// （Python: adapter._registered_mcp_servers 只读消费，:6286-6290）。
	RegisteredMcpServersSnapshot() map[string]*mcptypes.McpServerConfig
	// UnregisterMcpServerByID 单实例注销（按 server_id）：ResourceMgr 移除 +
	// 本实例 ability_manager.remove + 自身簿记清理。Python 逐 adapter 消费
	// 各自的 _registered_mcp_servers 后调 _unregister_mcp_server（:6286-6300）。
	UnregisterMcpServerByID(ctx context.Context, serverID string) error
}

// RegisterMcpByName 按名注册一个 MCP（state.json/config.yaml 合并列表）。
// 传播到全部 live 会话子适配器——新连接的 MCP 对本 adapter 所有会话可见。
// 幂等：同 adapter 内已注册（按 server_name）跳过。无 live 实例可应用时报错
// 携带首失败原因（Python RuntimeError 语义）。skill-only/纯 CLI MCP 无
// server 条目（get_mcp_server_config 返回 nil）→ 无可注册，返回 nil。
// Python: register_mcp_by_name（interface_deep.py:6177-6277）；企业合并快照
// 兜底段（_config_base_cache mcp.servers）不迁（企业版动态 token 网关偏差，
// 登记 R-6-go-1，回收条件：企业版 MCP 下发链落地）。
func (d *DeepAdapter) RegisterMcpByName(ctx context.Context, name string) error {
	entry := d.GetMCPServerConfig(name)
	if entry == nil {
		logger.Info(logComponent).Str("name", name).
			Msg("[JiuWenSwarmDeepAdapter] register_mcp_by_name: no MCP entry (CLI/skill-only, no-op)")
		return nil
	}
	appliedAny := false
	firstError := ""
	for _, target := range d.mcpReconcileTargets() {
		if !target.HasLiveMcpInstance() {
			continue
		}
		if target.RegisteredMcpHasName(name) {
			appliedAny = true
			continue
		}
		// Python _build_mcp_server_config 消费 get_mcp_server_config 的 raw 条目
		// （mcp_config.py:129-226）——Go 侧对应 mcpconfig.BuildMCPServerConfig
		// （占位符经凭证 resolver 运行期解析）；d.buildMcpServerConfig 消费的是
		// instance config 的已构建形态，两者输入形状不同，勿混用。
		cfg := mcpconfig.BuildMCPServerConfig(entry, mcpconfig.MCPServerConfigOptions{
			ServerIDScope:      func() string { v, _ := entry["server_id_scope"].(string); return v }(),
			CredentialResolver: mcpconfig.BuildMcpCredentialResolver(name),
		})
		if cfg == nil {
			logger.Warn(logComponent).Str("name", name).
				Msg("[JiuWenSwarmDeepAdapter] register_mcp_by_name: invalid entry")
			continue
		}
		// Python: adapter.register_mcp_server(cfg, tag=tag)——逐 target 各自注册
		// 并挂各自 instance 的 ability_manager（:6246），不是只在 parent 注册一次。
		if err := target.RegisterMcpServerInstance(ctx, cfg, "agent.mcp"); err != nil {
			logger.Warn(logComponent).Err(err).Str("name", name).
				Msg("[JiuWenSwarmDeepAdapter] register_mcp_by_name failed")
			if firstError == "" {
				firstError = maskSensitiveText(err.Error())
			}
			continue
		}
		appliedAny = true
	}
	if !appliedAny {
		if firstError == "" {
			firstError = fmt.Sprintf("MCP '%s' register failed", name)
		}
		return fmt.Errorf("%s", firstError)
	}
	return nil
}

// UnregisterMcpByName 按名注销一个 MCP（无全量 reload）。
// 传播到全部 live 会话子适配器——每个 target 消费各自的 registeredMCPServers
// （Python :6286-6300 逐 adapter 取 _registered_mcp_servers），注销后子 adapter
// 的 agent 运行不再能调用那些工具。Python: unregister_mcp_by_name（:6279-6316）。
func (d *DeepAdapter) UnregisterMcpByName(ctx context.Context, name string) error {
	removedAny := false
	for _, target := range d.mcpReconcileTargets() {
		if !target.HasLiveMcpInstance() {
			continue
		}
		for serverID, cfg := range target.RegisteredMcpServersSnapshot() {
			if cfg.ServerName != name {
				continue
			}
			if err := target.UnregisterMcpServerByID(ctx, serverID); err != nil {
				logger.Warn(logComponent).Err(err).Str("name", name).
					Msg("[JiuWenSwarmDeepAdapter] unregister_mcp_by_name failed")
				continue
			}
			removedAny = true
			break
		}
	}
	if !removedAny {
		logger.Debug(logComponent).Str("name", name).
			Msg("[JiuWenSwarmDeepAdapter] unregister_mcp_by_name: not registered")
	}
	return nil
}

// ReconcileSessionMcp 把会话的 MCP 集合对齐到 needed（幂等 diff）。
// needed 是 chat.send 的 mcp 字段。对会话子适配器自载集合
// （sessionSelectedMcp）diff，只增删差集。None/[] 都清空该集合；
// init 注册的 config.yaml MCP 不在其中，不受影响。cli/skill-only 经
// _skill_scan_dirs 呈现（skill rail 随变更刷新）。
// modelName 为请求模型名（Python reconcile_kwargs["model_name"]，供
// getOrCreateSessionAdapter 的 R-6 画像判据消费）。
// Python: reconcile_session_mcp（interface_deep.py:6318-6450）。
// external_harness binding 早退段随 R-2（Go 侧 binding 判据在
// getOrCreateSessionAdapter 内）由调用方保证。
func (d *DeepAdapter) ReconcileSessionMcp(ctx context.Context, sessionID string, needed []string, modelName string) error {
	neededSet := map[string]bool{}
	for _, n := range needed {
		if trimmed := strings.TrimSpace(n); trimmed != "" {
			neededSet[trimmed] = true
		}
	}
	// Python: :6350-6354 pending_mcp_scan_names=needed_set 恒传入（compute
	// 恒返回列表，None 缺省形态仅存在于未接线路径）。
	childAny, err := d.getOrCreateSessionAdapter(ctx, sessionID, sessionAdapterOptions{
		PendingMcpScanNames:    neededSet,
		HasPendingMcpScanNames: true,
		ModelName:              modelName,
	})
	if err != nil {
		return err
	}
	child, ok := childAny.(mcpReconcileTarget)
	if !ok {
		// adapter 不支持会话级 MCP（stub/mock 等价）——会话级启用对其 no-op。
		return nil
	}
	selected := child.SelectedMcpSnapshot()
	changed := false
	failedNames := []string{}
	// Add: needed 有而未自载。
	for name := range neededSet {
		if selected[name] {
			continue
		}
		if err := child.RegisterMcpByName(ctx, name); err != nil {
			failedNames = append(failedNames, name)
			logger.Warn(logComponent).Err(err).Str("name", name).
				Msg("[JiuWenSwarmDeepAdapter] reconcile add failed")
			continue
		}
		selected[name] = true
		changed = true
	}
	// Remove: 自载而 needed 无（None/[] 也落到这里 → 清空全部自载）。
	// init 的 config.yaml MCP 不在 selected，存活。
	for name := range selected {
		if neededSet[name] {
			continue
		}
		if name == "" {
			delete(selected, name)
			continue
		}
		if err := child.UnregisterMcpByName(ctx, name); err != nil {
			logger.Warn(logComponent).Err(err).Str("name", name).
				Msg("[JiuWenSwarmDeepAdapter] reconcile remove failed")
		}
		delete(selected, name)
		changed = true
	}
	child.SetSelectedMcpNames(selected)
	// cli/skill MCP 的捆绑技能经 _skill_scan_dirs（按 _session_selected_mcp
	// 过滤）呈现，不经 register_mcp_by_name（无 server 条目）——变更后刷新。
	if changed {
		if err := child.RefreshSkillRails(ctx); err != nil {
			logger.Warn(logComponent).Err(err).
				Msg("[JiuWenSwarmDeepAdapter] refresh_skill_rails after reconcile failed")
		}
	}
	if len(failedNames) > 0 {
		sortStrings(failedNames)
		return fmt.Errorf("Requested MCP capability unavailable: %s", strings.Join(failedNames, ", "))
	}
	return nil
}

// mcpReconcileTargets reconcile 目标集：本 adapter + 全部 live 会话子适配器。
// Python: _iter_mcp_target_adapters（:6256-6274）——会话级子适配器只拥有自己，
// 不得递归到 parent 的会话池（_is_session_scoped_adapter → [self]）。
func (d *DeepAdapter) mcpReconcileTargets() []mcpReconcileTarget {
	targets := []mcpReconcileTarget{}
	if d.isSessionScoped {
		if t, ok := d.selfAsMcpReconcileTarget(); ok {
			targets = append(targets, t)
		}
		return targets
	}
	if t, ok := d.selfAsMcpReconcileTarget(); ok {
		targets = append(targets, t)
	}
	for _, childAny := range d.sessionAdapters.snapshotEntries() {
		if t, ok := childAny.(mcpReconcileTarget); ok {
			targets = append(targets, t)
		}
	}
	return targets
}

// RegisteredMcpHasName 已按 server_name 注册过（幂等判据）。
func (d *DeepAdapter) RegisteredMcpHasName(name string) bool {
	for _, cfg := range d.registeredMCPServers {
		if strings.TrimSpace(cfg.ServerName) == name {
			return true
		}
	}
	return false
}

// selfAsMcpReconcileTarget 自身满足能力面。
func (d *DeepAdapter) selfAsMcpReconcileTarget() (mcpReconcileTarget, bool) {
	return d, true
}

// RegisterMcpServerInstance 单实例注册（mcpReconcileTarget 能力面导出包装）。
// Python: adapter._register_mcp_server（:5983-6175，逐 adapter 调用）。
func (d *DeepAdapter) RegisterMcpServerInstance(ctx context.Context, config *mcptypes.McpServerConfig, tag string) error {
	return d.registerMcpServer(ctx, config, tag)
}

// UnregisterMcpServerByID 单实例注销（mcpReconcileTarget 能力面导出包装）。
// Python: adapter._unregister_mcp_server（:6117-6155，逐 adapter 调用）。
func (d *DeepAdapter) UnregisterMcpServerByID(ctx context.Context, serverID string) error {
	return d.unregisterMcpServer(ctx, serverID)
}

// RegisteredMcpServersSnapshot 本 adapter 已注册 MCP 配置快照
// （Python: adapter._registered_mcp_servers 只读消费）。
func (d *DeepAdapter) RegisteredMcpServersSnapshot() map[string]*mcptypes.McpServerConfig {
	out := make(map[string]*mcptypes.McpServerConfig, len(d.registeredMCPServers))
	for id, cfg := range d.registeredMCPServers {
		out[id] = cfg
	}
	return out
}

// HasLiveMcpInstance live 实例判据（Python: adapter._instance is None 检查）。
func (d *DeepAdapter) HasLiveMcpInstance() bool {
	return d.instance != nil
}

// SelectedMcpSnapshot 自载 MCP 集合快照。
func (d *DeepAdapter) SelectedMcpSnapshot() map[string]bool {
	out := make(map[string]bool, len(d.sessionSelectedMcp))
	for k, v := range d.sessionSelectedMcp {
		out[k] = v
	}
	return out
}

// SetSelectedMcpNames 写回自载 MCP 集合。
func (d *DeepAdapter) SetSelectedMcpNames(names map[string]bool) {
	d.sessionSelectedMcp = names
}

// maskSensitiveText 错误文案脱敏（Python mask_sensitive 等价：含 token 值的
// 异常串不得原样进前端/日志——此处剥凭证值形态串）。Python: mask_sensitive。
func maskSensitiveText(s string) string {
	for _, marker := range []string{"Bearer ", "api-key ", "secret-"} {
		if idx := strings.Index(s, marker); idx >= 0 {
			return s[:idx+len(marker)] + "***"
		}
	}
	return s
}

// sortStrings 原地排序。
func sortStrings(s []string) { sort.Strings(s) }

// SetSessionChildForTest 注入一个 live 会话子适配器（集成缝；mcp 连接器
// 套件用替身承载 ResourceMgr 真连接）。
func (d *DeepAdapter) SetSessionChildForTest(child AgentAdapter) {
	d.sessionAdapters.remember("itest-session", child)
}

// StartMcpPrewarm web 渠道 root adapter 后台预热 connected MCP 的进程级连接
// 缓存。Python: _start_mcp_prewarm（interface_deep.py:6436-6470）+
// 调用点 :13110-13121（skip_own_instance_build 分支）。
// 只建 Runner.resource_mgr 缓存，不挂任何会话（不碰 sessionSelectedMcp /
// registeredMCPServers），保持 default-False 契约。首轮对话 reconcile 命中
// existing-entry 不重 spawn。失败隔离：单个 MCP 预热失败不阻断其余、不降级
// state。共享预热注册表段（Python worker/preparation current_preparation_registry
// "mcp" 槽）Go 无对应对 ⤴️ b-prewarm-1，直接 fire-and-forget。
func (d *DeepAdapter) StartMcpPrewarm() {
	if d.channelID != "web" || d.isSessionScoped {
		return
	}
	d.mcpPrewarmMu.Lock()
	if d.mcpPrewarmRunning {
		d.mcpPrewarmMu.Unlock()
		return
	}
	d.mcpPrewarmRunning = true
	d.mcpPrewarmMu.Unlock()
	go func() {
		defer func() {
			d.mcpPrewarmMu.Lock()
			d.mcpPrewarmRunning = false
			d.mcpPrewarmMu.Unlock()
		}()
		d.prewarmConnectedMcps()
	}()
}

// prewarmConnectedMcps 委托预热（Python _do_mcp_prewarm →
// prewarm_connected_mcps，mcp_config.py:656-712）。并发上限 6、单 MCP 卡死
// 上限 120s（_PREWARM_MAX_CONCURRENCY/_PREWARM_STALL_TIMEOUT_S），逐 MCP
// 失败隔离、绝不降级 state。
func (d *DeepAdapter) prewarmConnectedMcps() {
	names := []string{}
	for _, r := range mcpruntime.ListTrulyConnectedMcps() {
		if n, _ := r["name"].(string); strings.TrimSpace(n) != "" {
			names = append(names, strings.TrimSpace(n))
		}
	}
	if len(names) == 0 {
		return
	}
	logger.Info(logComponent).Strs("names", names).
		Msg("[mcp-prewarm] prewarming connected MCPs")
	// 预热与 reconcile 同源 server_id（entry server_id_scope，缺省 mcp:<name>），
	// AddMcpServer 的 existing-entry 去重保证 chat.send 时不重 spawn。
	sem := make(chan struct{}, mcpPrewarmMaxConcurrency)
	var wg sync.WaitGroup
	for _, name := range names {
		sem <- struct{}{}
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			defer func() { <-sem }()
			// 仅真卡死（远超探活正常最坏耗时）才受超时约束。
			ctx, cancel := context.WithTimeout(context.Background(), mcpPrewarmStallTimeout)
			defer cancel()
			entry := d.GetMCPServerConfig(name)
			if entry == nil {
				return // skill-only / 纯 CLI：无 server 可预热
			}
			scope, _ := entry["server_id_scope"].(string)
			if scope == "" {
				scope = "mcp:" + name
			}
			cfg := mcpconfig.BuildMCPServerConfig(entry, mcpconfig.MCPServerConfigOptions{
				ServerIDScope:      scope,
				CredentialResolver: mcpconfig.BuildMcpCredentialResolver(name),
			})
			if cfg == nil {
				logger.Warn(logComponent).Str("name", name).
					Msg("[mcp-prewarm] invalid entry, skipped")
				return
			}
			if _, err := runner.GetResourceMgr().AddMcpServer(ctx, cfg,
				resources_manager.WithMcpTag(resources_manager.Tag("mcp.probe"))); err != nil {
				logger.Warn(logComponent).Err(err).Str("name", name).
					Msg("[mcp-prewarm] prewarm failed")
				return
			}
			logger.Info(logComponent).Str("name", name).
				Msg("[mcp-prewarm] prewarmed")
		}(name)
	}
	wg.Wait()
}
