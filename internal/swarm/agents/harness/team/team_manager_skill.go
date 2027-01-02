package team

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"

	configutil "github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	agentteams "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams"
	atschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/schema"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/evolution"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/skills"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// EnsureTeamSharedSkillsInitialized 确保 team 共享技能已初始化。
// 对齐 Python: TeamManager.ensure_team_shared_skills_initialized(spec) (L1043-1047)
func (m *TeamManager) EnsureTeamSharedSkillsInitialized(spec *atschema.TeamAgentSpec) {
	if spec == nil {
		return
	}
	m.copyGlobalSkillsToTeamSharedDir(spec)
	m.syncTeamSharedSkillsToAgentGlobal(spec)
}

// SyncTeamSkills 同步指定 session 的技能（从 workspace 到 global）。
// 对齐 Python: TeamManager.sync_team_skills(session_id)
//
// Python 步骤：
//
//	Python: 1. sync_info = self._team_skill_sync_targets.get(session_id)
//	Python: 2. if sync_info is None: logger.debug("no sync target"); return
//	Python: 3. source, target = sync_info
//	Python: 4. _sync_skills_dir(source, target)
func (m *TeamManager) SyncTeamSkills(sessionID string) {
	syncTarget, ok := m.teamSkillSyncTargets[sessionID]
	if !ok {
		logger.Debug(logComponent).Str("session_id", sessionID).Msg("no skillsynctarget")
		return
	}
	syncSkillsDir(syncTarget.Source, syncTarget.Target)
}

// RegisterTeamSkillRail 注册 TeamSkillEvolutionRail 实例。
// 对齐 Python: TeamManager.register_team_skill_rail(session_id, rail)
func (m *TeamManager) RegisterTeamSkillRail(sessionID string, rail *evolution.TeamSkillEvolutionRail) {
	m.teamSkillRails[sessionID] = rail
}

// RegisterTeamMemberSkillEvolutionRail 注册成员 SkillEvolutionRail 实例。
// 对齐 Python: TeamManager.register_team_member_skill_evolution_rail(session_id, rail)
func (m *TeamManager) RegisterTeamMemberSkillEvolutionRail(sessionID string, rail *evolution.SkillEvolutionRail) {
	rails := m.teamMemberSkillEvoRails[sessionID]
	for _, r := range rails {
		if r == rail {
			return // 已注册
		}
	}
	m.teamMemberSkillEvoRails[sessionID] = append(rails, rail)
}

// RegisterTeamSkillCreateRail 注册 TeamSkillCreateRail 实例。
// 对齐 Python: TeamManager.register_team_skill_create_rail(session_id, rail)
func (m *TeamManager) RegisterTeamSkillCreateRail(sessionID string, rail *skills.TeamSkillCreateRail) {
	m.teamSkillCreateRails[sessionID] = rail
}

// RegisterTeamRailContext 注册 TeamRailMountContext（仅 leader）。
// 对齐 Python: TeamManager.register_team_rail_context(session_id, context)
//
// Python 步骤：
//
//	if getattr(context.member_info, "role", None) == "leader":
//	    self._team_rail_contexts[session_id] = context
func (m *TeamManager) RegisterTeamRailContext(sessionID string, ctx *TeamRailMountContext) {
	// 检查是否为 leader（member_info 中 role == "leader"）
	if isLeaderRole(ctx) {
		m.teamRailContexts[sessionID] = ctx
		return
	}
	// T-03: 非 leader context 静默丢弃时输出 debug 日志，便于排查
	// rail 未挂载问题（Python 同样静默丢弃，此处仅增加可观测性）
	logger.Debug(logComponent).
		Str("session_id", sessionID).
		Msg("RegisterTeamRailContext: non-leader context discarded")
}

// GetTeamRailContext 返回指定 session 的 leader rail mount context。
// 对齐 Python: TeamManager.get_team_rail_context(session_id)
func (m *TeamManager) GetTeamRailContext(sessionID string) *TeamRailMountContext {
	return m.teamRailContexts[sessionID]
}

// ConsumeTeamEvolutionWatcherDeferred 取走（一次性）指定 session 的延迟演进
// watcher 补建标记；无标记返回 false。
// Python: TeamManager.consume_team_evolution_watcher_deferred(session_id)
// （team_manager.py；消费点 evolution_rails.py:262-271）。
// 偏差 G2（2026-11-26 裁决）：ensure_team_evolution_watcher 本体挂 15.24d，
// 本方法仅承载 consume 语义（true 时消费方在 15.24d 接 ensure 调用）。
func (m *TeamManager) ConsumeTeamEvolutionWatcherDeferred(sessionID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := "evolution_watcher_deferred_" + sessionID
	flag, ok := m.flags[key]
	if !ok {
		return false
	}
	delete(m.flags, key)
	return flag
}

// MarkTeamEvolutionWatcherDeferred 设置延迟演进 watcher 补建标记。
// Python: TeamManager.mark_team_evolution_watcher_deferred(session_id) 镜像。
// 生产写入点在 15.24d host 层推送链（evolution_slash/interface_deep 对齐件）。
func (m *TeamManager) MarkTeamEvolutionWatcherDeferred(sessionID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.flags == nil {
		m.flags = map[string]bool{}
	}
	m.flags["evolution_watcher_deferred_"+sessionID] = true
}

// RegisterTeamMemberRailContext 注册 teammate 的 rail-mount context。
// Python: TeamManager.register_team_member_rail_context(session_id, context)
// （team_manager.py；消费点 evolution_rails.py:420-445）。
func (m *TeamManager) RegisterTeamMemberRailContext(sessionID string, ctx *TeamRailMountContext) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.memberRailContexts[sessionID] = ctx
}

// GetTeamMemberRailContext 返回指定 session 的 teammate rail-mount context。
// Python: TeamManager.get_team_member_rail_context(session_id) 镜像。
func (m *TeamManager) GetTeamMemberRailContext(sessionID string) *TeamRailMountContext {
	return m.memberRailContexts[sessionID]
}

// RegisterTeamLiveRail 注册活跃 Rail 及其所有者。
// 对齐 Python: TeamManager.register_team_live_rail(session_id, agent, rail)
//
// Python 步骤：
//
//	rails = self._team_live_rails.setdefault(session_id, [])
//	entry = (agent, rail)
//	if entry not in rails: rails.append(entry)
func (m *TeamManager) RegisterTeamLiveRail(sessionID string, agent interfaces.DeepAgentInterface, rail agentinterfaces.AgentRail) {
	rails := m.teamLiveRails[sessionID]
	entry := LiveRailEntry{Agent: agent, Rail: rail}
	for _, r := range rails {
		if r.Agent == agent && r.Rail == rail {
			return // 已注册
		}
	}
	m.teamLiveRails[sessionID] = append(rails, entry)
}

// RegisterTeamSkillSyncTarget 注册技能同步目录对。
// 对齐 Python: TeamManager.register_team_skill_sync_target(session_id, source, target)
func (m *TeamManager) RegisterTeamSkillSyncTarget(sessionID string, source string, target string) {
	m.teamSkillSyncTargets[sessionID] = SkillSyncTarget{Source: source, Target: target}
}

// HasTeamSkillSyncTarget 检查指定 session 是否有技能同步目标。
// 对齐 Python: TeamManager.has_team_skill_sync_target(session_id)
func (m *TeamManager) HasTeamSkillSyncTarget(sessionID string) bool {
	_, ok := m.teamSkillSyncTargets[sessionID]
	return ok
}

// GetTeamSkillRail 获取指定 session 的 TeamSkillEvolutionRail。
// 对齐 Python: TeamManager.get_team_skill_rail(session_id)
func (m *TeamManager) GetTeamSkillRail(sessionID string) *evolution.TeamSkillEvolutionRail {
	return m.teamSkillRails[sessionID]
}

// GetTeamSkillCreateRail 获取指定 session 的 TeamSkillCreateRail。
// 对齐 Python: TeamManager.get_team_skill_create_rail(session_id)
func (m *TeamManager) GetTeamSkillCreateRail(sessionID string) *skills.TeamSkillCreateRail {
	return m.teamSkillCreateRails[sessionID]
}

// FindTeamSkillRailForRequest 查找拥有指定 requestID 的 TeamSkillEvolutionRail。
// 对齐 Python: TeamManager.find_team_skill_rail_for_request(request_id)
//
// Python 步骤：
//
//	Python: 1. for rail in self._team_skill_rails.values():
//	Python: 2. if request_id in getattr(rail, "_pending_approval_snapshots", {}): return rail
//	Python: 3. return None
func (m *TeamManager) FindTeamSkillRailForRequest(requestID string) *evolution.TeamSkillEvolutionRail {
	for _, rail := range m.teamSkillRails {
		if rail.HasPendingApprovalSnapshot(requestID) {
			return rail
		}
	}
	return nil
}

// DrainTeamSkillEvents 排空指定 session 的 TeamSkillEvolutionRail 审批事件。
// 对齐 Python: TeamManager.drain_team_skill_events(session_id)
//
// Python 步骤：
//
//	Python: 1. rail = self._team_skill_rails.get(session_id)
//	Python: 2. if rail is None: return []
//	Python: 3. return await rail.drain_pending_approval_events()
func (m *TeamManager) DrainTeamSkillEvents(sessionID string) []map[string]any {
	rail, ok := m.teamSkillRails[sessionID]
	if !ok || rail == nil {
		return []map[string]any{}
	}
	// 对齐 Python: await rail.drain_pending_approval_events()
	// DrainPendingApprovalEvents 返回 []*stream.OutputSchema，转为 []map[string]any
	events := rail.DrainPendingApprovalEvents(true, nil)
	if len(events) == 0 {
		return []map[string]any{}
	}
	result := make([]map[string]any, 0, len(events))
	for _, e := range events {
		if e == nil {
			continue
		}
		if payload, ok := e.Payload.(map[string]any); ok {
			result = append(result, payload)
		}
	}
	return result
}

// UpdateEvolutionConfig 热更新 team evolution rails。
// 对齐 Python: TeamManager.update_evolution_config (team_manager.py L2846-2935)
func (m *TeamManager) UpdateEvolutionConfig(ctx context.Context, config map[string]any) {
	enabled := configutil.SkillEvolutionEnabled(config)
	autoSave := configutil.EvolutionAutoSaveEnabled(config)

	// 步骤 1: 汇总 known sessions 并逐 session 写入 _team_evolution_enabled
	knownSessions := m.knownEvolutionSessions()
	for sessionID := range knownSessions {
		m.mu.Lock()
		m.teamEvolutionEnabled[sessionID] = enabled
		m.mu.Unlock()
	}

	// 步骤 2: 未启用 = 全量能力拆除。先取消 watcher（保证开关落盘后不再
	// 发出 pending approval），再反注册完整 live rail 快照（审批中断随父 rail
	// 一并移除），最后遗忘已挂载 rail、保留重建 context。
	if !enabled {
		for sessionID := range knownSessions {
			m.cancelTeamEvolutionWatcher(sessionID)
			m.unregisterLiveRails(ctx, sessionID)
			m.clearTeamEvolutionRails(sessionID)
		}
		return
	}

	// 步骤 3: 既有 rail 套用固定角色触发策略与规范 auto_save（均不可配置）。
	// Python: rail.signal_trigger=False / review_trigger=True / auto_save=auto_save
	for _, rail := range m.teamSkillRails {
		rail.SetSignalTrigger(false)
		rail.SetReviewTrigger(true)
		rail.SetAutoSave(autoSave)
	}
	// Python: rail.signal_trigger=True / review_trigger=False / auto_save=True
	for _, rails := range m.teamMemberSkillEvoRails {
		for _, rail := range rails {
			rail.SetSignalTrigger(true)
			rail.SetReviewTrigger(false)
			rail.SetAutoSave(true)
		}
	}

	// 步骤 4: 从保留的 context 重建缺失的角色 rail。
	// Python: 团队 context 缺 team rail 或 create rail 时重建（mount 开关取反）。
	for sessionID, context := range m.teamRailContexts {
		_, hasTeamRail := m.teamSkillRails[sessionID]
		_, hasCreateRail := m.teamSkillCreateRails[sessionID]
		if hasTeamRail && hasCreateRail {
			continue
		}
		m.buildAndMountMemberRailsForContext(ctx, sessionID, context,
			!hasTeamRail /* mountTeamSkillRail */, !hasCreateRail /* mountTeamSkillCreateRail */, true /* mountSkillEvolutionRail */)
	}
	// Python: 成员 context 尚无 SkillEvolutionRail 时重建（mount_skill_evolution_rail=True）。
	for sessionID, context := range m.memberRailContexts {
		if m.hasLiveRail(sessionID, context.Agent, &evolution.SkillEvolutionRail{}) {
			continue
		}
		m.buildAndMountMemberRailsForContext(ctx, sessionID, context,
			false /* mountTeamSkillRail */, false /* mountTeamSkillCreateRail */, true /* mountSkillEvolutionRail */)
	}

	logger.Info(logComponent).
		Bool("skill_evolution_enabled", enabled).
		Bool("auto_save", autoSave).
		Msg("evolution config update completed")
}

// knownEvolutionSessions 汇总演进相关的全部 session（快照拷贝，供遍历）。
// 对齐 Python: update_evolution_config 顶部的 known_sessions 集合构造。
func (m *TeamManager) knownEvolutionSessions() map[string]struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	known := make(map[string]struct{})
	for sessionID := range m.teamRailContexts {
		known[sessionID] = struct{}{}
	}
	for sessionID := range m.memberRailContexts {
		known[sessionID] = struct{}{}
	}
	for sessionID := range m.teamSkillRails {
		known[sessionID] = struct{}{}
	}
	for sessionID := range m.teamSkillCreateRails {
		known[sessionID] = struct{}{}
	}
	for sessionID := range m.teamMemberSkillEvoRails {
		known[sessionID] = struct{}{}
	}
	return known
}

// cancelTeamEvolutionWatcher 取消指定 session 的演进监控 watcher。
// 对齐 Python: TeamManager._cancel_team_evolution_watcher (team_manager.py L2744-2757)：
// pop 后未终止则取消；Python await 回收，Go cancel 即通知退出。
func (m *TeamManager) cancelTeamEvolutionWatcher(sessionID string) {
	if cancel := m.PopTeamEvolutionWatcher(sessionID); cancel != nil {
		cancel()
	}
}

// unregisterLiveRails 按注册顺序反注册 session 的全部 evolution live rails。
// 对齐 Python: TeamManager._unregister_live_rails (team_manager.py L2784-2787)：
// 遍历快照逐个调 _unregister_live_rail，保留顺序。
func (m *TeamManager) unregisterLiveRails(ctx context.Context, sessionID string) {
	m.mu.Lock()
	entries := make([]LiveRailEntry, len(m.teamLiveRails[sessionID]))
	copy(entries, m.teamLiveRails[sessionID])
	m.mu.Unlock()
	for _, entry := range entries {
		m.unregisterLiveRail(ctx, sessionID, entry.Rail)
	}
}

// clearTeamEvolutionRails 遗忘已挂载的演进 rail，保留重建 context。
// 对齐 Python: TeamManager._clear_team_evolution_rails (team_manager.py L2789-2793)。
func (m *TeamManager) clearTeamEvolutionRails(sessionID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.teamSkillRails, sessionID)
	delete(m.teamSkillCreateRails, sessionID)
	delete(m.teamMemberSkillEvoRails, sessionID)
}

// hasLiveRail 判断 agent 是否已持有指定类型的 live rail。
// 对齐 Python: TeamManager._has_live_rail (team_manager.py L2795-2800)：
// owner 相同且 rail 类型匹配。
func (m *TeamManager) hasLiveRail(sessionID string, agent interfaces.DeepAgentInterface, target agentinterfaces.AgentRail) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, entry := range m.teamLiveRails[sessionID] {
		if entry.Agent == agent && reflect.TypeOf(entry.Rail) == reflect.TypeOf(target) {
			return true
		}
	}
	return false
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// isLeaderRole 检查 TeamRailMountContext 中的 member_info 是否为 leader 角色。
// 对齐 Python: getattr(context.member_info, "role", None) == "leader"
func isLeaderRole(ctx *TeamRailMountContext) bool {
	if ctx == nil || ctx.MemberInfo == nil {
		return false
	}
	if ctx.MemberInfo.Role != nil {
		return *ctx.MemberInfo.Role == "leader"
	}
	// S-26: 对齐 Python，Role 为 nil 时返回 false（Python: getattr(ctx.member_info, "role", None) == "leader" → False）
	return false
}

// buildAndMountMemberRailsForContext 用已存储的挂载上下文重建 team rails。
// 对齐 Python: TeamManager._build_and_mount_member_rails_for_context (team_manager.py L1285-1327)
//
// Python 步骤：
//
//	Python: 1. latest_config = get_config(); context.team_workspace.config = latest_config
//	Python: 2. member_rails = build_member_rails(member_info, runtime, team_workspace)
//	3. 遍历 rails，按 mount 开关挂载：
//	   - TeamSkillEvolutionRail + mount_team_skill_rail → agent.add_rail + register_team_live_rail
//	   - SkillEvolutionRail + mount_skill_evolution_rail → agent.add_rail + register_team_member_skill_evolution_rail
//	   - TeamSkillCreateRail + mount_team_skill_create_rail → agent.add_rail + register_team_live_rail
//	4. team_skill_rail 非 nil → register_team_skill_rail；
//	   skills_dir 非空 → register_team_skill_sync_target(skills_dir, get_agent_skills_dir())
//	5. team_skill_create_rail 非 nil → register_team_skill_create_rail
func (m *TeamManager) buildAndMountMemberRailsForContext(
	ctx context.Context,
	sessionID string,
	mountCtx *TeamRailMountContext,
	mountTeamSkillRail bool,
	mountTeamSkillCreateRail bool,
	mountSkillEvolutionRail bool,
) (*evolution.TeamSkillEvolutionRail, *skills.TeamSkillCreateRail) {
	// Python: get_config() 加载失败时抛异常中断；Go 侧对齐语义：
	// 加载失败记日志后返回 nil（不中断调用方热更新循环）。
	latestConfig, err := teamLoadConfig()
	if err != nil {
		logger.Warn(logComponent).Err(err).
			Str("session_id", sessionID).
			Msg("[TeamManager] load config failed for rail rebuild")
		return nil, nil
	}
	if mountCtx.TeamWorkspace != nil {
		mountCtx.TeamWorkspace.Config = latestConfig
	}

	memberRails := BuildMemberRails(mountCtx.MemberInfo, mountCtx.Runtime, mountCtx.TeamWorkspace)

	var teamSkillRail *evolution.TeamSkillEvolutionRail
	var teamSkillCreateRail *skills.TeamSkillCreateRail
	for _, rail := range memberRails {
		if tsr, ok := rail.(*evolution.TeamSkillEvolutionRail); ok && mountTeamSkillRail {
			mountCtx.Agent.AddRail(tsr)
			m.RegisterTeamLiveRail(sessionID, mountCtx.Agent, tsr)
			teamSkillRail = tsr
		} else if ser, ok := rail.(*evolution.SkillEvolutionRail); ok && mountSkillEvolutionRail {
			mountCtx.Agent.AddRail(ser)
			// Python: register_team_live_rail + register_team_member_skill_evolution_rail
			// （team_manager.py L2837-2840）——live rails 必须登记，否则关闭演进时
			// 成员 rail 拆不掉。
			m.RegisterTeamLiveRail(sessionID, mountCtx.Agent, ser)
			m.RegisterTeamMemberSkillEvolutionRail(sessionID, ser)
		} else if scr, ok := rail.(*skills.TeamSkillCreateRail); ok && mountTeamSkillCreateRail {
			mountCtx.Agent.AddRail(scr)
			m.RegisterTeamLiveRail(sessionID, mountCtx.Agent, scr)
			teamSkillCreateRail = scr
		}
	}

	if teamSkillRail != nil {
		m.RegisterTeamSkillRail(sessionID, teamSkillRail)
		if mountCtx.TeamWorkspace != nil && mountCtx.TeamWorkspace.SkillsDir != nil && *mountCtx.TeamWorkspace.SkillsDir != "" {
			m.RegisterTeamSkillSyncTarget(sessionID, *mountCtx.TeamWorkspace.SkillsDir, workspace.AgentSkillsDir())
		}
	}
	if teamSkillCreateRail != nil {
		m.RegisterTeamSkillCreateRail(sessionID, teamSkillCreateRail)
	}
	return teamSkillRail, teamSkillCreateRail
}

// unregisterLiveRail 从 live rails 中移除并反注册指定 rail。
// 对齐 Python: TeamManager._unregister_live_rail(session_id, rail)
// M-26: ctx 化——UnregisterRail 使用调用方 context（替代原 context.Background()）。
func (m *TeamManager) unregisterLiveRail(ctx context.Context, sessionID string, rail agentinterfaces.AgentRail) {
	liveRails, ok := m.teamLiveRails[sessionID]
	if !ok {
		return
	}
	var remaining []LiveRailEntry
	for _, entry := range liveRails {
		if entry.Rail == rail {
			// 对齐 Python: agent.unregister_rail(live_rail)
			if entry.Agent != nil {
				_ = entry.Agent.UnregisterRail(ctx, rail)
			}
			continue
		}
		remaining = append(remaining, entry)
	}
	if len(remaining) > 0 {
		m.teamLiveRails[sessionID] = remaining
	} else {
		delete(m.teamLiveRails, sessionID)
	}
}

// copyGlobalSkillsToTeamSharedDir 复制全局技能到团队共享目录（team build 后执行一次）。
// 对齐 Python: TeamManager._copy_global_skills_to_team_shared_dir(spec) (L998-1026)
//
// marker 文件 .team_skills_copied 幂等：存在即跳过。
func (m *TeamManager) copyGlobalSkillsToTeamSharedDir(spec *atschema.TeamAgentSpec) {
	globalSkillsDir := workspace.AgentSkillsDir()
	if info, err := os.Stat(globalSkillsDir); err != nil || !info.IsDir() {
		logger.Warn(logComponent).Str("global_skills_dir", globalSkillsDir).
			Msg("[TeamManager] global_skills_dir does not exist")
		return
	}

	teamSharedSkillsDir := resolveTeamSharedSkillsDir(spec)

	// marker 幂等检查
	copiedMarker := filepath.Join(teamSharedSkillsDir, ".team_skills_copied")
	if _, err := os.Stat(copiedMarker); err == nil {
		logger.Info(logComponent).Msg("[TeamManager] Team shared skills already copied, skipping")
		return
	}

	// 复制整个技能目录（含 skills_state.json），目标存在则合并覆盖（dirs_exist_ok=True 等效）
	if err := copyTreeMerge(globalSkillsDir, teamSharedSkillsDir); err != nil {
		logger.Warn(logComponent).Err(err).
			Str("global_skills_dir", globalSkillsDir).
			Str("team_shared_skills_dir", teamSharedSkillsDir).
			Msg("[TeamManager] copy global skills to team shared failed")
		return
	}

	// 写 marker 文件
	if err := os.WriteFile(copiedMarker, []byte(""), 0o644); err != nil {
		logger.Warn(logComponent).Err(err).Msg("[TeamManager] write team_skills_copied marker failed")
		return
	}
	logger.Info(logComponent).Str("team_shared_skills_dir", teamSharedSkillsDir).
		Msg("[TeamManager] Copied global skills dir to team shared")
}

// resolveTeamSharedSkillsDir 解析团队共享技能目录。
// 对齐 Python: TeamManager._resolve_team_shared_skills_dir(spec) (L1028-1034)
//
// spec.Workspace.RootPath 优先，回退 TeamHome(teamName)/team-workspace。
func resolveTeamSharedSkillsDir(spec *atschema.TeamAgentSpec) string {
	wsPath := ""
	if spec.Workspace != nil && spec.Workspace.RootPath != "" {
		wsPath = spec.Workspace.RootPath
	}
	if wsPath == "" {
		wsPath = filepath.Join(agentteams.TeamHome(spec.TeamName), "team-workspace")
	}
	return filepath.Join(wsPath, "skills")
}

// syncTeamSharedSkillsToAgentGlobal 将团队共享技能镜像到本地 agent skills 目录（供 SkillUseRail）。
// 对齐 Python: TeamManager._sync_team_shared_skills_to_agent_global(spec) (L1036-1041)
func (m *TeamManager) syncTeamSharedSkillsToAgentGlobal(spec *atschema.TeamAgentSpec) {
	teamSharedSkillsDir := resolveTeamSharedSkillsDir(spec)
	globalSkillsDir := workspace.AgentSkillsDir()
	syncSkillsDir(teamSharedSkillsDir, globalSkillsDir)
}

// syncSkillsDir 将 source 中每个有效技能目录复制到 target（最新版本胜出）。
// 对齐 Python: _sync_skills_dir(source, target) (L87-107)
//
// 有效技能 = 含 SKILL.md 的子目录；target 已有同名目录先删除再复制（rmtree+copytree）。
// source 非目录直接返回。synced>0 时输出 info 日志。
func syncSkillsDir(source string, target string) {
	info, err := os.Stat(source)
	if err != nil || !info.IsDir() {
		return
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		logger.Warn(logComponent).Err(err).Str("target", target).
			Msg("[TeamManager] syncSkillsDir mkdir failed")
		return
	}
	entries, err := os.ReadDir(source)
	if err != nil {
		logger.Warn(logComponent).Err(err).Str("source", source).
			Msg("[TeamManager] syncSkillsDir readdir failed")
		return
	}
	synced := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		skillMD := filepath.Join(source, entry.Name(), "SKILL.md")
		if _, err := os.Stat(skillMD); err != nil {
			continue
		}
		dest := filepath.Join(target, entry.Name())
		if _, err := os.Stat(dest); err == nil {
			if err := os.RemoveAll(dest); err != nil {
				logger.Warn(logComponent).Err(err).Str("dest", dest).
					Msg("[TeamManager] syncSkillsDir rmtree failed")
				continue
			}
		}
		if err := copyTreeMerge(filepath.Join(source, entry.Name()), dest); err != nil {
			logger.Warn(logComponent).Err(err).Str("dest", dest).
				Msg("[TeamManager] syncSkillsDir copytree failed")
			continue
		}
		synced++
	}
	if synced > 0 {
		logger.Info(logComponent).
			Int("count", synced).
			Str("source", source).
			Str("target", target).
			Msg("[TeamManager] synced skills")
	}
}

// copyTreeMerge 递归复制目录树，目标存在则逐项合并覆盖（shutil.copytree(dirs_exist_ok=True) 等效）。
func copyTreeMerge(source string, target string) error {
	if err := os.MkdirAll(target, 0o755); err != nil {
		return fmt.Errorf("mkdir target: %w", err)
	}
	entries, err := os.ReadDir(source)
	if err != nil {
		return fmt.Errorf("readdir source: %w", err)
	}
	for _, entry := range entries {
		srcPath := filepath.Join(source, entry.Name())
		dstPath := filepath.Join(target, entry.Name())
		if entry.IsDir() {
			if err := copyTreeMerge(srcPath, dstPath); err != nil {
				return err
			}
			continue
		}
		data, err := os.ReadFile(srcPath)
		if err != nil {
			return fmt.Errorf("read %s: %w", srcPath, err)
		}
		if err := os.WriteFile(dstPath, data, 0o644); err != nil {
			return fmt.Errorf("write %s: %w", dstPath, err)
		}
	}
	return nil
}

// ReloadTeamSkillViews 重载当前 manager 上活跃 Team Live Agent 的技能视图。
// 对齐 Python: TeamManager.reload_team_skill_views (team_manager.py:2676-2716)
func (m *TeamManager) ReloadTeamSkillViews(ctx context.Context, sessionID string) (int, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
	}
	m.mu.Lock()
	sessions := make([]string, 0)
	if sessionID == "" {
		for s := range m.teamLiveRails {
			sessions = append(sessions, s)
		}
	} else {
		sessions = append(sessions, sessionID)
	}
	snapshots := make([][]LiveRailEntry, 0, len(sessions))
	for _, s := range sessions {
		entries := append([]LiveRailEntry(nil), m.teamLiveRails[s]...)
		snapshots = append(snapshots, entries)
	}
	m.mu.Unlock()
	skillUseRailType := reflect.TypeOf(&skills.SkillUseRail{})
	visited := map[interfaces.DeepAgentInterface]bool{}
	reloaded := 0
	for _, entries := range snapshots {
		for _, entry := range entries {
			if ctx != nil {
				if err := ctx.Err(); err != nil {
					return reloaded, err
				}
			}
			if entry.Agent == nil || visited[entry.Agent] {
				continue
			}
			visited[entry.Agent] = true
			for _, rail := range entry.Agent.FindRailsByType(skillUseRailType) {
				reloader, ok := rail.(interface {
					ReloadSkills(ctx context.Context) error
				})
				if !ok {
					continue
				}
				if err := reloader.ReloadSkills(ctx); err != nil {
					logger.Warn(logComponent).Err(err).Msg("[TeamManager] team skill rail reload failed")
					continue
				}
				reloaded++
			}
		}
	}
	logger.Info(logComponent).
		Str("session_id", sessionID).
		Int("reload_count", reloaded).
		Msg("[TeamManager] reloaded team skill views")
	return reloaded, nil
}

// ReloadTeamSkillViewsAcrossManagers 跨所有 channel TeamManager 重载活跃技能视图。
// 对齐 Python: reload_team_skill_views_across_managers (team_manager.py:4179-4188)
func ReloadTeamSkillViewsAcrossManagers(ctx context.Context, sessionID string) (int, error) {
	reloaded := 0
	for _, mgr := range GetAllTeamManagers() {
		count, err := mgr.ReloadTeamSkillViews(ctx, sessionID)
		reloaded += count
		if err != nil {
			return reloaded, err
		}
	}
	return reloaded, nil
}
