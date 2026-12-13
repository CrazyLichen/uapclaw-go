package adapter

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	mcptypes "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool/mcp/types"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/resources_manager"
	mcpconfig "github.com/uapclaw/uapclaw-go/internal/swarm/common"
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
		d.registeredMCPServerIDs[config.ServerID] = true
		d.registeredMCPServers[config.ServerID] = config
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
			delete(d.registeredMCPServerIDs, id)
			delete(d.registeredMCPServers, id)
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
			d.registeredMCPServerIDs[config.ServerID] = true
			d.registeredMCPServers[config.ServerID] = config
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

// registerMcpServer 注册 MCP 服务到 ResourceMgr。
// Python: _register_mcp_server() (line 1061-1100)
func (d *DeepAdapter) registerMcpServer(ctx context.Context, config *mcptypes.McpServerConfig, tag string) error {
	_, err := runner.GetResourceMgr().AddMcpServer(ctx, config, resources_manager.WithMcpTag(resources_manager.Tag(tag)))
	if err != nil {
		return fmt.Errorf("AddMcpServer 失败: %w", err)
	}
	logger.Info(logComponent).
		Str("server_id", config.ServerID).
		Str("server_name", config.ServerName).
		Str("tag", tag).
		Msg("MCP service registered")
	return nil
}

// unregisterMcpServer 从 ResourceMgr 移除 MCP 服务。
// Python: _unregister_mcp_server() (line 1101-1130)
func (d *DeepAdapter) unregisterMcpServer(ctx context.Context, serverID string) error {
	_, err := runner.GetResourceMgr().RemoveMcpServer(ctx, serverID)
	if err != nil {
		return fmt.Errorf("RemoveMcpServer 失败: %w", err)
	}
	logger.Info(logComponent).
		Str("server_id", serverID).
		Msg("MCP service removed")
	return nil
}

// ──────────────────────────── 按名装卸与会话 reconcile（R-6 回填） ────────────────────────────

// ComputeChatSendMcpNeeded chat.send 装备参数合成会话 MCP needed 集合。
// Python: compute_chat_send_mcp_needed（interface.py:182-232）——params.mcp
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
		if err := d.registerMcpServer(ctx, cfg, "agent.mcp"); err != nil {
			logger.Warn(logComponent).Err(err).Str("name", name).
				Msg("[JiuWenSwarmDeepAdapter] register_mcp_by_name failed")
			if firstError == "" {
				firstError = maskSensitiveText(err.Error())
			}
			continue
		}
		// Python: adapter.register_mcp_server 内部更新 _registered_mcp_servers；
		// Go 的 map 维护在调用方（registerMcpServersFromConfig 同款），此处补记。
		d.registeredMCPServerIDs[cfg.ServerID] = true
		d.registeredMCPServers[cfg.ServerID] = cfg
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
// 传播到全部 live 会话子适配器——否则子 adapter 的 MCP 仍注册、断联后
// agent 运行仍能调用那些工具。Python: unregister_mcp_by_name（:6279-6316）。
func (d *DeepAdapter) UnregisterMcpByName(ctx context.Context, name string) error {
	removedAny := false
	for _, target := range d.mcpReconcileTargets() {
		if !target.HasLiveMcpInstance() {
			continue
		}
		for serverID, cfg := range d.registeredMCPServers {
			if cfg.ServerName != name {
				continue
			}
			if err := d.unregisterMcpServer(ctx, serverID); err != nil {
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
// Python: reconcile_session_mcp（interface_deep.py:6318-6450）。
// external_harness binding 早退段随 R-2（Go 侧 binding 判据在
// getOrCreateSessionAdapter 内）由调用方保证。
func (d *DeepAdapter) ReconcileSessionMcp(ctx context.Context, sessionID string, needed []string) error {
	neededSet := map[string]bool{}
	for _, n := range needed {
		if trimmed := strings.TrimSpace(n); trimmed != "" {
			neededSet[trimmed] = true
		}
	}
	childAny, err := d.getOrCreateSessionAdapter(ctx, sessionID, sessionAdapterOptions{})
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
// Python: _iter_mcp_target_adapters（self 优先、children 后）。
func (d *DeepAdapter) mcpReconcileTargets() []mcpReconcileTarget {
	targets := []mcpReconcileTarget{}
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

// RegisteredMcpServerIDForTest 按 server_name 查已注册 server_id（集成缝）。
func (d *DeepAdapter) RegisteredMcpServerIDForTest(name string) string {
	for id, cfg := range d.registeredMCPServers {
		if strings.TrimSpace(cfg.ServerName) == name {
			return id
		}
	}
	return ""
}
