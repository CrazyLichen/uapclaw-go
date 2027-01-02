package agent

import (
	"context"
	experts "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/experts"
	"os"
	"path/filepath"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	agentteams "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams"
	harness "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/harness"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/memory"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/messager"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/models"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/prompts"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/rails"
	atschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/schema"
	atevents "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/schema/events"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/spawn"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/team_workspace"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/tools"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/tools/database"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/tracker"
	agentworktree "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/worktree"
	runnerspawn "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/spawn"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	manifest "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/manifest"
	hschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/tools/worktree"
	"regexp"
)

// ──────────────────────────── 结构体 ────────────────────────────

// AgentConfigurator Agent 配置器，负责配置、设置和初始化。
// Python: AgentConfigurator (openjiuwen/agent_teams/agent/agent_configurator.py)
//
// 职责：
//   - Spec 和上下文管理
//   - Workspace 和 Worktree 设置
//   - 工具注册
//   - 模型分配
//   - DeepAgent 构建
type AgentConfigurator struct {
	// card Agent 身份卡片
	card *agentschema.AgentCard
	// blueprint 静态装配蓝图（Configure 时赋值）
	blueprint *TeamAgentBlueprint
	// spawnPayloadBuilder 跨进程载荷构造器（Configure 时赋值）
	spawnPayloadBuilder *SpawnPayloadBuilder
	// infra 每进程基础设施
	infra *TeamInfra
	// resources 每实例运行时资源
	resources *PrivateAgentResources
	// leaderAllocation Leader 分配结果。⤴️ 9.64 回填完成
	leaderAllocation *models.Allocation
	// onTeammateCreated 队友创建回调
	onTeammateCreated func(ctx context.Context, memberName string) error
	// lastBuildCtx 最近一次装配用的 BuildContext（诊断与测试断言用）
	lastBuildCtx hschema.BuildContextInterface
	// memberRuntime 外部成员运行时（external CLI 成员，15.16b）。非 nil 时
	// SetupAgent 采用它作为成员大脑并跳过 DeepAgent / rail / memory 装配
	// （Python: setup_agent 的 member_runtime 分支，agent_configurator.py:555-570）。
	// workspace 演化缓存面未移植，_prepare_external_cli_workspace 降级跳过
	// （D-15.16-b9）。
	memberRuntime MemberRuntime
}

// setupInfraConfig SetupInfra 可选参数配置
type setupInfraConfig struct {
	// onTeammateCreated 队友创建回调
	onTeammateCreated func(ctx context.Context, memberName string) error
	// onTeamCleaned 团队清理回调
	onTeamCleaned func(ctx context.Context) error
	// onBeforeTeamCleaned 团队清理前回调（worktree 收编）
	onBeforeTeamCleaned func(ctx context.Context) error
	// onTeamBuilt 团队构建回调
	onTeamBuilt func(ctx context.Context) error
	// onMemberStarted 成员启动回调（spawn 落地）
	// Python: on_member_started 参数（tools/team.py:148）
	onMemberStarted func(ctx context.Context, memberName string) error
}

// setupTeamBackendConfig SetupTeamBackend 可选参数配置
type setupTeamBackendConfig struct {
	// db 数据库实例（可选，默认使用 getSharedDB）
	db database.TeamDatabase
	// modelConfigAllocator 模型分配回调
	modelConfigAllocator func(modelName string, opts ...models.AllocateOption) *models.Allocation
	// leaderAllocation Leader 模型分配结果
	leaderAllocation *models.Allocation
	// onTeamCleaned 团队清理回调
	onTeamCleaned func(ctx context.Context) error
	// onBeforeTeamCleaned 团队清理前回调
	onBeforeTeamCleaned func(ctx context.Context) error
	// onTeamBuilt 团队构建回调
	onTeamBuilt func(ctx context.Context) error
	// onMemberStarted 成员启动回调（spawn 落地）
	// Python: on_member_started 参数（tools/team.py:148）
	onMemberStarted func(ctx context.Context, memberName string) error
}

// worktreeLifecycleProvider AgentConfigurator → worktree.LifecycleProvider 适配器
// （D-25.7-i：TeamBackend() 返回 *tools.TeamBackend 结构性满足 TeamBackendAccess）。
type worktreeLifecycleProvider struct {
	c *AgentConfigurator
}

// TeamBackend 返回团队后端访问入口。
func (w worktreeLifecycleProvider) TeamBackend() agentworktree.TeamBackendAccess {
	return w.c.TeamBackend()
}

// TeamName 返回团队名称。
func (w worktreeLifecycleProvider) TeamName() string { return w.c.TeamName() }

// Spec 返回团队 Agent 规格。
func (w worktreeLifecycleProvider) Spec() *atschema.TeamAgentSpec { return w.c.Spec() }

// WorktreeManager 返回当前工作树管理器。
func (w worktreeLifecycleProvider) WorktreeManager() *worktree.WorktreeManager {
	return w.c.WorktreeManager()
}

// CreateWorktreeManager 按团队规格创建工作树管理器。
func (w worktreeLifecycleProvider) CreateWorktreeManager(spec *atschema.TeamAgentSpec) *worktree.WorktreeManager {
	return w.c.CreateWorktreeManager(*spec)
}

// SetWorktreeManager 设置工作树管理器。
func (w worktreeLifecycleProvider) SetWorktreeManager(manager *worktree.WorktreeManager) {
	w.c.SetWorktreeManager(manager)
}

// ──────────────────────────── 枚举 ────────────────────────────
// SetupInfraOption SetupInfra 的可选参数。
type SetupInfraOption func(*setupInfraConfig)

// SetupTeamBackendOption SetupTeamBackend 的可选参数。
type SetupTeamBackendOption func(*setupTeamBackendConfig)

// ──────────────────────────── 全局变量 ────────────────────────────
// teamWorktreeBashDenyPatterns 团队管理的 worktree shell 拒绝模式：
// 禁成员手工执行 git worktree 生命周期子命令（worktree 是 leader 托管受管资产，
// 手工 add 产生台账外"野生"worktree、绕过 repo_lock、remove/prune 可删别的成员
// 的 live checkout）。不禁 list/普通 git 操作。
// Python: agent_configurator.py _TEAM_WORKTREE_BASH_DENY_PATTERNS (:85-88)，正则逐字保留
var teamWorktreeBashDenyPatterns = []string{
	`\bgit(?:\s+(?:-[A-Za-z](?:\s+\S+)?|--[^\s;&|]+(?:=\S+)?))*\s+worktree\s+` +
		`(?:add|remove|prune|move|repair|lock|unlock)\b`,
}

var _ agentworktree.LifecycleProvider = worktreeLifecycleProvider{}

// ──────────────────────────── 导出函数 ────────────────────────────
// NewAgentConfigurator 创建新的 AgentConfigurator 实例。
// Python: AgentConfigurator.__init__(card)
func NewAgentConfigurator(card *agentschema.AgentCard) *AgentConfigurator {
	return &AgentConfigurator{
		card:      card,
		infra:     &TeamInfra{},
		resources: &PrivateAgentResources{},
	}
}

// ResolveAgentSpec 按角色和成员名解析 AgentSpec。
// Python: AgentConfigurator.resolve_agent_spec(spec, role, member_name)
//
// 优先级：memberName 精确匹配 → role 值匹配 → "teammate" → "leader"
func ResolveAgentSpec(spec atschema.TeamAgentSpec, role atschema.TeamRole, memberName string, agentTemplateSpec ...*hschema.AgentTemplateSpec) atschema.DeepAgentSpec {
	if memberName != "" {
		if agentSpec, ok := spec.Agents[memberName]; ok {
			return agentSpec
		}
	}
	var base atschema.DeepAgentSpec
	found := false
	if agentSpec, ok := spec.Agents[string(role)]; ok {
		base, found = agentSpec, true
	} else if agentSpec, ok := spec.Agents["teammate"]; ok {
		base, found = agentSpec, true
	} else {
		base, found = spec.Agents["leader"], true
	}
	// 专家孵化成员的快照挂载（Python :1102-1105）：快照只作用于共享 base
	// ——自身 agents[<member>] 条目（host 预装配）优先返回，不叠快照。
	if !found || len(agentTemplateSpec) == 0 || agentTemplateSpec[0] == nil {
		return base
	}
	return experts.ApplyTemplateSnapshot(base, agentTemplateSpec[0])
}

// WithOnTeammateCreated 设置队友创建回调。
func WithOnTeammateCreated(cb func(ctx context.Context, memberName string) error) SetupInfraOption {
	return func(cfg *setupInfraConfig) { cfg.onTeammateCreated = cb }
}

// WithOnTeamCleaned 设置团队清理回调。
func WithOnTeamCleaned(cb func(ctx context.Context) error) SetupInfraOption {
	return func(cfg *setupInfraConfig) { cfg.onTeamCleaned = cb }
}

// WithOnBeforeTeamCleaned 设置团队清理前回调（worktree 收编）。
func WithOnBeforeTeamCleaned(cb func(ctx context.Context) error) SetupInfraOption {
	return func(cfg *setupInfraConfig) { cfg.onBeforeTeamCleaned = cb }
}

// WithOnTeamBuilt 设置团队构建回调。
func WithOnTeamBuilt(cb func(ctx context.Context) error) SetupInfraOption {
	return func(cfg *setupInfraConfig) { cfg.onTeamBuilt = cb }
}

// WithBackendOnBeforeTeamCleaned 设置团队清理前回调。
func WithBackendOnBeforeTeamCleaned(cb func(ctx context.Context) error) SetupTeamBackendOption {
	return func(cfg *setupTeamBackendConfig) { cfg.onBeforeTeamCleaned = cb }
}

// WithBackendOnTeamCleaned 设置团队清理回调。
func WithBackendOnTeamCleaned(cb func(ctx context.Context) error) SetupTeamBackendOption {
	return func(cfg *setupTeamBackendConfig) { cfg.onTeamCleaned = cb }
}

// WithBackendOnTeamBuilt 设置团队构建回调。
func WithBackendOnTeamBuilt(cb func(ctx context.Context) error) SetupTeamBackendOption {
	return func(cfg *setupTeamBackendConfig) { cfg.onTeamBuilt = cb }
}

// WithBackendOnMemberStarted 设置成员启动回调。
// Python: setup_team_backend(on_member_started=...)（tools/team.py:148）
func WithBackendOnMemberStarted(cb func(ctx context.Context, memberName string) error) SetupTeamBackendOption {
	return func(cfg *setupTeamBackendConfig) { cfg.onMemberStarted = cb }
}

// WithBackendDB 设置团队后端使用的任务/成员存储。
// 不设置时由 setup_team_backend 自行创建默认存储。
func WithBackendDB(db database.TeamDatabase) SetupTeamBackendOption {
	return func(cfg *setupTeamBackendConfig) { cfg.db = db }
}

// WithBackendModelAllocator 设置模型分配回调。
func WithBackendModelAllocator(fn func(modelName string, opts ...models.AllocateOption) *models.Allocation) SetupTeamBackendOption {
	return func(cfg *setupTeamBackendConfig) { cfg.modelConfigAllocator = fn }
}

// WithBackendLeaderAllocation 设置 Leader 模型分配结果。
func WithBackendLeaderAllocation(a *models.Allocation) SetupTeamBackendOption {
	return func(cfg *setupTeamBackendConfig) { cfg.leaderAllocation = a }
}

// Configure 主入口：配置基础设施并构建 Harness。
// Python: AgentConfigurator.configure(spec, ctx)
func (c *AgentConfigurator) Configure(spec atschema.TeamAgentSpec, ctx atschema.TeamRuntimeContext) (*harness.TeamHarness, error) {
	if err := c.SetupInfra(spec, ctx); err != nil {
		return nil, err
	}
	return c.SetupAgent(spec, ctx)
}

// SetupInfra Phase 1：设置 spec/context，创建 messager、workspace manager、准备 team backend。
// Python: AgentConfigurator.setup_infra(spec, ctx, ...)
func (c *AgentConfigurator) SetupInfra(spec atschema.TeamAgentSpec, ctx atschema.TeamRuntimeContext, opts ...SetupInfraOption) error {
	// 应用可选参数
	cfg := &setupInfraConfig{}
	for _, opt := range opts {
		opt(cfg)
	}
	c.onTeammateCreated = cfg.onTeammateCreated

	// 1. 解析 AgentSpec
	agentSpec := ResolveAgentSpec(spec, ctx.Role, ctx.MemberName, ctx.AgentTemplateSpec)

	// 2. 解析语言偏好
	// ⤴️ 9.53 回填完成：解析语言
	resolvedLanguage := agentSpec.Language

	// 3. 构建 Blueprint
	// ⤴️ 9.69 回填完成：角色策略
	rolePolicyStr, err := prompts.RolePolicy(ctx.Role, resolvedLanguage)
	if err != nil {
		return err
	}
	c.blueprint = &TeamAgentBlueprint{
		Card:       c.card,
		Spec:       spec,
		Ctx:        ctx,
		RolePolicy: rolePolicyStr,
		Language:   resolvedLanguage,
	}

	// 4. 构建 SpawnPayloadBuilder
	c.spawnPayloadBuilder = NewSpawnPayloadBuilder(spec, ctx)

	// 5. MessagerConfig 调整 + CreateMessager
	// ⤴️ 9.65 回填完成：使用 messagerConfig 创建 Messager
	//
	// M-32: 对齐 Python agent_configurator.py L219-224——不分角色，只要
	// ctx.messager_config 存在就创建 Messager，并把 node_id 覆盖为当前成员名
	// （Python: messager_config.model_copy(update={"node_id": member_name})）。
	// 原实现只在 Leader 分支创建，导致 teammate 的 TeamMessageManager 没有
	// messager，publishMessageEvent 直接 return，成员→leader 的
	// team.message 事件永远发不出来。
	messagerConfig := ctx.MessagerConfig
	if messagerConfig != nil && ctx.MemberName != "" && messagerConfig.NodeID != ctx.MemberName {
		updated := *messagerConfig
		updated.NodeID = ctx.MemberName
		messagerConfig = &updated
	}
	if messagerConfig != nil {
		if msgr, err := messager.CreateMessager(*messagerConfig); err == nil {
			c.SetMessager(msgr)
		} else {
			logger.Warn(logComponent).Err(err).Msg("CreateMessager failed, continuing without Messager")
		}
	}

	// 6. 工作空间管理器
	// ⤴️ 9.66 回填完成：创建并设置工作空间管理器
	if spec.Workspace != nil && spec.Workspace.Enabled {
		ws := c.CreateWorkspaceManager(spec, ctx)
		c.SetWorkspaceManager(ws)
	}

	// 7. 模型分配器（仅 leader）
	// ⤴️ 9.64 回填完成：模型分配器
	if ctx.Role == atschema.TeamRoleLeader && ctx.TeamSpec != nil && len(ctx.TeamSpec.ModelPool) > 0 {
		allocator := models.BuildModelAllocatorForPool(ctx.TeamSpec.ModelPool, ctx.TeamSpec.ModelPoolStrategy, c.TeamName())
		if allocator != nil {
			c.SetModelAllocator(allocator)
		}
	}

	// 8. 团队后端
	// ⤴️ 9.58 回填完成：团队后端
	// 对齐 Python: self.setup_team_backend(spec, ctx, messager, ...)
	if c.Messager() != nil {
		// 三个生命周期回调都必须显式下传：上游 setup_team_backend 以关键字参数
		// 接收 on_team_cleaned / on_team_built / on_member_started，
		// 少传一个就会让对应能力在 backend 里恒为 nil（此前两者即漏传）。
		c.SetupTeamBackend(spec, ctx, c.Messager(),
			WithBackendOnBeforeTeamCleaned(cfg.onBeforeTeamCleaned),
			WithBackendOnTeamCleaned(cfg.onTeamCleaned),
			WithBackendOnTeamBuilt(cfg.onTeamBuilt),
			WithBackendOnMemberStarted(cfg.onTeammateCreated),
		)
		// Python: blueprint.py:922-949 attach_model_allocator——分配器与活跃池
		// 一起挂到 backend，供 is_model_group_pool / list_route_tags 探针读取
		if c.ModelAllocator() != nil {
			c.TeamBackend().UpdateModelAllocator(c.ModelAllocator())
		}
		if ctx.TeamSpec != nil && len(ctx.TeamSpec.ModelPool) > 0 {
			pool := ctx.TeamSpec.ModelPool
			c.TeamBackend().UpdateModelPoolProvider(func() []models.ModelPoolEntry { return pool })
		}
	}

	// 9. 工作树管理器（leader 且 worktree 启用）
	// ⤴️ 9.66a 回填完成：工作树管理器初始化 + 事件镜像回调
	// 必须在步骤 8（TeamBackend）之后，因为 eventHandler 依赖 c.TeamBackend()
	// 对齐 Python: if ctx.role == TeamRole.LEADER and spec.worktree and spec.worktree.enabled
	if ctx.Role == atschema.TeamRoleLeader && spec.Worktree != nil && spec.Worktree.Enabled {
		wtMgr := c.CreateWorktreeManager(spec)
		c.SetWorktreeManager(wtMgr)
	}
	return nil
}

// lastBuildContext 返回最近一次装配用的 BuildContext（测试与诊断用）。
//
// 上游没有对应物：上游 rail 直接从 build_context 取句柄，测试用 mock。
// Go 侧需要它来断言"17 个团队句柄确实注入了本次装配的 ctx"。
func (c *AgentConfigurator) lastBuildContext() hschema.BuildContextInterface {
	return c.lastBuildCtx
}

// SetupAgent Phase 2：构建 prompt，通过 TeamHarness 创建 DeepAgent，设置协调。
// Python: AgentConfigurator.setup_agent(spec, ctx)
// 15.16b：可选 memberRuntime（外部 CLI 成员运行时）——非 nil 时采用为成员
// 大脑并跳过 DeepAgent / rail / memory 装配（Python setup_agent 的
// member_runtime 分支，agent_configurator.py:540-570）；协调层仍经同一
// MemberRuntime 表面驱动它。此时返回 (nil, nil)——调用方以 MemberRuntime()
// 访问大脑，不得使用返回值。
func (c *AgentConfigurator) SetupAgent(spec atschema.TeamAgentSpec, ctx atschema.TeamRuntimeContext, memberRuntime ...MemberRuntime) (*harness.TeamHarness, error) {
	// Python member_runtime 分支（agent_configurator.py:555-570）：
	//   self.harness = member_runtime; self.memory_manager = None;
	//   _prepare_external_cli_workspace(spec, ctx)
	//   resolved_language...; _attach_workspace_cache(spec, ctx, resolved_language)
	//   return member_runtime
	// Go 侧 workspace 演化缓存面未移植（D-15.16-b9），两步降级跳过。
	if len(memberRuntime) > 0 && memberRuntime[0] != nil {
		c.memberRuntime = memberRuntime[0]
		c.SetMemoryManager(nil)
		return nil, nil
	}
	// 1. 解析 AgentSpec
	agentSpec := ResolveAgentSpec(spec, ctx.Role, ctx.MemberName, ctx.AgentTemplateSpec)

	// 2. 解析语言
	// ⤴️ 9.53 回填完成：从 blueprint 获取
	resolvedLanguage := ""
	if c.blueprint != nil {
		resolvedLanguage = c.blueprint.Language
	}
	if resolvedLanguage == "" {
		resolvedLanguage = agentSpec.Language
	}

	// 3. workspace 路径解析 + symlink
	// ⤴️ 9.66 回填完成：工作空间初始化
	// M-13: stable_base 解析（对齐 Python: workspace.stable_base）
	resolvedRootPath := ""
	if spec.Workspace != nil {
		resolvedRootPath = spec.Workspace.RootPath
	}
	// StableBase 从 agentSpec.Workspace（WorkspaceSpec）中读取
	if agentSpec.Workspace != nil && agentSpec.Workspace.StableBase && resolvedRootPath == "" {
		// 对齐 Python: workspace.root_path = str(independent_member_workspace(member_name))
		resolvedRootPath = agentteams.IndependentMemberWorkspace(ctx.MemberName)
	} else if resolvedRootPath == "" && spec.Workspace != nil {
		// 对齐 Python: workspace.root_path = str(team_home(team_name) / "team-workspace")
		resolvedRootPath = filepath.Join(agentteams.TeamHome(c.TeamName()), "team-workspace")
	}
	if c.WorkspaceManager() != nil && !c.WorkspaceInitialized() {
		if err := c.WorkspaceManager().Initialize(context.Background()); err != nil {
			logger.Error(logComponent).Err(err).Msg("Workspace initialization failed")
		} else {
			c.SetWorkspaceInitialized(true)
		}
		// stable_base: 创建 symlink（对齐 Python: workspace_manager.link_team）
		if agentSpec.Workspace != nil && agentSpec.Workspace.StableBase {
			teamWsDir := filepath.Join(agentteams.TeamHome(c.TeamName()), "workspaces", ctx.MemberName+"_workspace")
			if err := os.MkdirAll(filepath.Dir(teamWsDir), 0o755); err == nil {
				_ = os.Symlink(resolvedRootPath, teamWsDir)
			}
		}
	}

	// 4. 团队后端注册清理路径
	// ⤴️ 9.58 回填完成：团队后端工作空间路径
	if c.TeamBackend() != nil && resolvedRootPath != "" {
		c.TeamBackend().RegisterCleanupPath(resolvedRootPath)
	}

	// 5. 工作空间管理器挂载路径
	// ⤴️ 9.66 回填完成：MountIntoWorkspace
	if c.WorkspaceManager() != nil && resolvedRootPath != "" {
		if err := c.WorkspaceManager().MountIntoWorkspace(resolvedRootPath); err != nil {
			logger.Error(logComponent).Err(err).Str("root_path", resolvedRootPath).Msg("Workspace mount failed")
		}
	}

	// 6. modelConfig = ctx.MemberModel 或 agentSpec.Model
	// 7. sysOperationSpec 构造（默认 LOCAL mode）

	// 8. buildSpec = agentSpec 深拷贝 + 覆盖字段
	// ⤴️ 9.56 回填完成：DeepAgentSpec 深拷贝方法

	// 9-14. 构造 Rails
	// ⤴️ 9.68 回填完成：Rails 挂载逻辑

	// 步骤 9（25.1b）：TeamToolRail 改由 spec.Rails 声明驱动，
	// 见下方 15a 的 TeamRailSpecs + InjectTeamHandles。原手工构造已删除。

	// 步骤 10（25.1b）：TeamPolicyRail 改由 spec.Rails 声明驱动，见 15a。
	//
	// 任务通知器仍在这里建：它由 TeamAgent 持有、被 policy rail 借用，
	// 因此必须在 rail 解析之前就位，且与 harness 收到的是同一实例。
	// 幂等：已存在就复用，不重建（重建会丢掉已推进的宣告基线）。
	// Python: agent_configurator.py:901-908
	taskEventTracker := c.TaskEventTracker()
	if ctx.Role != atschema.TeamRoleLeader && taskEventTracker == nil {
		taskEventTracker = tracker.BuildTaskEventTracker(
			resolveDispatchMode(spec), c.TeamBackend(), c.MemberName(),
		)
		c.SetTaskEventTracker(taskEventTracker)
	}

	// 步骤 11（25.1b）：FirstIterationGate 已按 §3.4.2 决策 C7 删除
	// （上游 kernel.py:709 明确 "old FirstIterationGate wait is gone"）。

	// 步骤 12-14（25.1b）：TeamWorkspaceRail / TeamToolApprovalRail /
	// TeamPlanModeRail 改由 spec.Rails 声明驱动，见 15a。原手工构造已删除。
	approvalTools := agentSpec.ApprovalRequiredTools
	isCoordinatedTeammate := ctx.Role == atschema.TeamRoleTeammate && ctx.TeamSpec != nil
	isTeamPlanLeader := ctx.Role == atschema.TeamRoleLeader && spec.EnableTeamPlan

	// ── 15a. spec 驱动装配接线（对齐上游 agent_configurator.py:706-940）──
	//
	// 四步，顺序与上游一致：
	//   ① ensure_harness_elements_registered()（:711）
	//   ② derive 每成员 build context + 重绑 extras（:835-852）
	//   ③ inject_team_handles(extras, 17 个句柄)（:910-928）
	//   ④ team_rail_specs 折进 build_spec.rails（:930-940）
	//
	// 不做这四步，8 个 team rail provider 与 TeamRailSpecs 全是死代码，
	// 而 spec.Rails 里的声明会走"未知 type"分支被静默跳过。
	rails.EnsureHarnessElementsRegistered()

	// D-16.7-5 修复（2026-12-26 e2e 实证）：此前恒传 nil platformCtx——
	// 平台侧 SwarmBuildContext（assembly 步骤 12 挂到 spec.BuildContext）被
	// 丢弃，所有依赖 SwarmContextOf 的 swarm rail provider（symphony 图演进/
	// member·team skill evolution 等）在派生上下文里静默返回 nil。
	// Python: member_build_context = build_context.derive(...)（:835-852）
	// ——从 spec.build_context 派生，非凭空构造。spec.BuildContext 未挂时
	// 保持旧行为（nil → 纯 BuildContext）。
	memberBuildCtx := deriveMemberBuildContext(spec.BuildContext, ctx, resolvedLanguage, cardIDOf(c.card))

	// 25.1g: 可靠性组件构建一次并注入 extras（agent_configurator.py:790-806）
	reliabilityComps, reliabilityIsLeader := buildReliability(spec, ctx, c)

	rails.InjectTeamHandles(memberBuildCtx, buildTeamHandles(c, ctx, agentSpec, reliabilityComps, &spec))
	c.lastBuildCtx = memberBuildCtx

	teamSpecs := rails.TeamRailSpecs(buildTeamRailSpecInput(
		spec, ctx, agentSpec, resolvedLanguage, isTeamPlanLeader,
		approvalTools, isCoordinatedTeammate, reliabilityComps, reliabilityIsLeader, c,
	))

	// 团队 worktree shell guard（Python agent_configurator.py:934-941）：
	// 协调角色成员的基础 rails 先合并 git worktree 生命周期命令拒绝模式，
	// 再折入 team rails（对齐上游 base_rails 先守卫后拼接的顺序）
	guardEnabled := ctx.Role == atschema.TeamRoleLeader ||
		ctx.Role == atschema.TeamRoleTeammate ||
		ctx.Role == atschema.TeamRoleExternalCLI
	agentSpec.Rails = applyTeamWorktreeShellGuard(agentSpec.Rails, guardEnabled)
	if guardEnabled && !hasTeamWorktreeShellGuard(agentSpec.Rails) {
		logger.Warn(logComponent).
			Str("member_name", ctx.MemberName).
			Msg("Team-managed worktree shell guard was not applied for member because core.sys_operation is absent")
	}

	// 上游："Fold the team rails into the spec rails (after the user rails)"
	// 用户声明的 rails 在前，团队 rails 在后，保持既有挂载顺序语义。
	agentSpec.Rails = append(agentSpec.Rails, teamSpecs...)

	// 15. 构建团队线束
	// ⤴️ 9.68 回填完成：Rail 实例传入
	// 上游 TeamHarness.build（team_harness.py:982-988）6 参数：
	// agent_spec / role / member_name / initial_plan_mode / build_context /
	// task_event_tracker。团队 rails 已在 15a 折进 agentSpec.Rails。
	harness := harness.TeamHarnessBuild(
		agentSpec,
		string(ctx.Role),
		ctx.MemberName,
		isTeamPlanLeader, // S-11: initial_plan_mode 对齐 Python（原 TODO 恒 false）
		memberBuildCtx,
		c.TaskEventTracker(),
	)
	c.SetHarness(harness)

	// 22.3 W3：注入团队名并应用成员观测身份（role/member_name 在 build 期已知）。
	harness.SetTeamName(c.TeamName())

	// 16. 记忆管理器
	// ⤴️ 9.64 回填完成：构建并设置记忆管理器
	memMgr := c.BuildMemoryManager(spec, ctx, agentSpec, resolvedLanguage, ctx.MemberName)
	if memMgr != nil {
		c.SetMemoryManager(memMgr)
	}

	// 17. 自定义配置器
	// ⤴️ 9.68 回填完成：运行自定义配置器
	// S-01: AgentCustomizer 已统一为具体类型，无需类型断言（原 any + 断言失败静默反模式已消除）
	// Python run_agent_customizer 为同步无 ctx 调用；Go 统一签名含 ctx，
	// 构建期无请求级 context，使用 context.Background()（customizer 内部如需取消语义由后续回填演进）
	if spec.AgentCustomizer != nil {
		harness.RunAgentCustomizer(context.Background(), spec.AgentCustomizer)
	}

	return harness, nil
}

// SetupTeamBackend 构造 TeamBackend 并注册 cleanup 路径。
// Python: AgentConfigurator.setup_team_backend(spec, ctx, messager, ...)
//
// Python 步骤：
//
//	Python: 1. team_name = (ctx.team_spec.team_name if ctx.team_spec else None) or "default"
//	Python: 2. db = get_shared_db(ctx.db_config)
//	Python: 3. is_leader = ctx.role == TeamRole.LEADER
//	Python: 4. current_member_name = ctx.member_name or ctx.team_spec.leader_member_name
//	Python: 5. agent_team = TeamBackend(team_name=..., member_name=..., is_leader=..., db=..., messager=...,
//	   Python: teammate_mode=..., predefined_members=..., model_config_allocator=..., leader_allocation=...,
//	   Python: enable_hitt=..., on_team_cleaned=..., on_team_built=..., leader_member_name=...)
//	Python: 6. self.team_backend = agent_team
//	Python: 7. self.task_manager = agent_team.task_manager
//	Python: 8. self.message_manager = agent_team.message_manager
//	Python: 9. if self.workspace_manager: agent_team.register_cleanup_path(ws.workspace_path)
//	Python: 10. agent_team.register_cleanup_path(str(team_home(team_name)))
func (c *AgentConfigurator) SetupTeamBackend(spec atschema.TeamAgentSpec, ctx atschema.TeamRuntimeContext, msg messager.Messager, opts ...SetupTeamBackendOption) *tools.TeamBackend {
	cfg := &setupTeamBackendConfig{}
	for _, opt := range opts {
		opt(cfg)
	}

	// Python 步骤 1: team_name = (ctx.team_spec.team_name if ctx.team_spec else None) or "default"
	teamName := ""
	if ctx.TeamSpec != nil {
		teamName = ctx.TeamSpec.TeamName
	}
	if teamName == "" {
		teamName = "default"
	}

	// Python 步骤 2: db = get_shared_db(ctx.db_config)
	db := cfg.db
	if db == nil {
		// 尝试从 spawn.GetSharedDB 获取，若为 nil 则降级为内存数据库
		if sharedDB := spawn.GetSharedDB(ctx.DBConfig); sharedDB != nil {
			db = sharedDB
		}
		if db == nil {
			logger.Info(logComponent).Str("team_name", teamName).
				Msg("SetupTeamBackend: using in-memory database (sharedDB unavailable)")
			db = database.NewInMemoryTeamDatabase()
		}
	}

	// Python 步骤 3-4: is_leader + current_member_name
	isLeader := ctx.Role == atschema.TeamRoleLeader
	currentMemberName := ctx.MemberName
	if currentMemberName == "" && ctx.TeamSpec != nil {
		currentMemberName = ctx.TeamSpec.LeaderMemberName
	}

	// Python 步骤 5: 构造 TeamBackend
	tbOpts := []tools.TeamBackendOption{
		tools.WithTeammateMode(string(spec.TeammateMode)),
	}
	if len(spec.PredefinedMembers) > 0 {
		tbOpts = append(tbOpts, tools.WithPredefinedMembers(spec.PredefinedMembers))
	}
	if cfg.modelConfigAllocator != nil {
		tbOpts = append(tbOpts, tools.WithModelConfigAllocator(cfg.modelConfigAllocator))
	}
	if cfg.leaderAllocation != nil && isLeader {
		tbOpts = append(tbOpts, tools.WithLeaderAllocation(cfg.leaderAllocation))
	}
	if spec.EnableHITT {
		tbOpts = append(tbOpts, tools.WithEnableHITT(spec.EnableHITT))
	}
	if spec.EnableFork {
		tbOpts = append(tbOpts, tools.WithForkEnabled(spec.EnableFork))
	}
	if cfg.onBeforeTeamCleaned != nil {
		tbOpts = append(tbOpts, tools.WithOnBeforeTeamCleaned(cfg.onBeforeTeamCleaned))
	}
	if cfg.onTeamCleaned != nil {
		tbOpts = append(tbOpts, tools.WithOnTeamCleaned(cfg.onTeamCleaned))
	}
	if cfg.onTeamBuilt != nil {
		tbOpts = append(tbOpts, tools.WithOnTeamBuilt(cfg.onTeamBuilt))
	}
	if cfg.onMemberStarted != nil {
		tbOpts = append(tbOpts, tools.WithOnMemberStarted(cfg.onMemberStarted))
	}
	if ctx.TeamSpec != nil && ctx.TeamSpec.LeaderMemberName != "" {
		tbOpts = append(tbOpts, tools.WithLeaderMemberName(ctx.TeamSpec.LeaderMemberName))
	}
	// 能力开关（25.0g）：调度模式、成员互发消息、成员拆子任务、任务验证天花板
	tbOpts = append(tbOpts,
		tools.WithDispatchMode(resolveDispatchMode(spec)),
		tools.WithMemberMessaging(spec.EnableMemberMessaging),
		tools.WithMaxSubtaskDepth(spec.MaxSubtaskDepth),
		tools.WithSpecEnableTaskVerification(spec.EnableTaskVerification),
	)

	// worktree 隔离校验器注入（Python agent_configurator.py:1189-1223
	// validate_worktree_isolation 闭包装配）
	tbOpts = append(tbOpts, tools.WithWorktreeValidator(func(ctx context.Context, memberName string) error {
		return c.validateMemberWorktreeIsolation(ctx, memberName)
	}))

	tb := tools.NewTeamBackend(teamName, currentMemberName, isLeader, db, msg, tbOpts...)

	// 25.5 fork 半区：checkpoint 工具的 count 来源——闭包惰性读 harness 的
	// DeepAgent 当前上下文长度（harness 在后续 SetupAgent 阶段装配，不能在此
	// 急切取值）。Python: agent_configurator.py:1230-1240 _snapshot_length 闭包
	// + agent_team.set_snapshot_length(_snapshot_length)。
	tb.SetSnapshotLengthFn(func() int {
		h := c.Harness()
		if h == nil || h.Native() == nil {
			return 0
		}
		native := h.Native().DeepAgent()
		if native == nil {
			return 0
		}
		// Python: get_current_context() 默认 context_id="default_context_id"
		//（deep_agent.py:1148-1155）；Go 显式传参，sessionID 留空走绑定会话。
		msgs, err := native.GetCurrentContext(context.Background(), "", "default_context_id")
		if err != nil {
			return 0
		}
		return len(msgs)
	})

	// Python 步骤 6-8: 设置到 infra
	c.SetTeamBackend(tb)
	c.SetTaskManager(tb.TaskManager())
	c.SetMessageManager(tb.MessageManager())

	// Python 步骤 9: workspace_manager cleanup path
	// ⤴️ 9.66 回填完成
	if ws := c.WorkspaceManager(); ws != nil {
		tb.RegisterCleanupPath(ws.WorkspacePath())
	}

	// Python 步骤 10: team_home cleanup path
	tb.RegisterCleanupPath(agentteams.TeamHome(teamName))

	logger.Info(logComponent).Str("team_name", teamName).Str("member_name", currentMemberName).
		Bool("is_leader", isLeader).Msg("SetupTeamBackend: team backend created")

	return tb
}

// CreateWorkspaceManager 创建团队工作空间管理器。
// Python: AgentConfigurator.create_workspace_manager(spec, ctx)
//
// ⤴️ 9.66 回填完成
func (c *AgentConfigurator) CreateWorkspaceManager(spec atschema.TeamAgentSpec, ctx atschema.TeamRuntimeContext) *team_workspace.TeamWorkspaceManager {
	wsConfig := spec.Workspace
	if wsConfig == nil {
		return nil
	}
	teamName := ""
	if ctx.TeamSpec != nil {
		teamName = ctx.TeamSpec.TeamName
	}
	if teamName == "" {
		teamName = spec.TeamName
	}
	if teamName == "" {
		teamName = "default"
	}

	// Python: ws_path = ws_config.root_path or str(team_home(team_name) / "team-workspace")
	wsPath := wsConfig.RootPath
	if wsPath == "" {
		wsPath = filepath.Join(agentteams.TeamHome(teamName), "team-workspace")
	}

	// Python: os.makedirs(ws_path, exist_ok=True)
	if err := os.MkdirAll(wsPath, 0o755); err != nil {
		logger.Error(logComponent).Err(err).Str("ws_path", wsPath).Msg("Failed to create workspace directory")
		return nil
	}
	logger.Info(logComponent).Str("ws_path", wsPath).Msg("Workspace directory confirmed")

	// Python: TeamWorkspaceManager(config=ws_config, workspace_path=ws_path, team_name=team_name)
	return team_workspace.NewTeamWorkspaceManager(
		*wsConfig,
		wsPath,
		teamName,
		team_workspace.WorkspaceModeLocal,
	)
}

// CreateWorktreeManager 创建工作树管理器。
// Python: AgentConfigurator.create_worktree_manager(spec)
//
// ⤴️ 9.66a 回填完成：构造 NewWorktreeManager + 事件镜像回调
func (c *AgentConfigurator) CreateWorktreeManager(spec atschema.TeamAgentSpec) *worktree.WorktreeManager {
	// 对齐 Python: WorktreeManager(config=spec.worktree, ...) —— 原样透传配置，
	// 不强行把 Enabled 改 true（调用方条件已保证启用）。
	cfg := worktree.NewWorktreeConfig()
	if spec.Worktree != nil {
		cfg = *spec.Worktree
	}

	// 事件镜像回调：harness 层 WorktreeEvent → agent_teams 层 schema.TypedEvent
	var eventHandler worktree.WorktreeEventHandler
	if c.WorkspaceManager() != nil && c.TeamBackend() != nil {
		wsMgr := c.WorkspaceManager()
		tb := c.TeamBackend()
		eventHandler = func(ctx context.Context, event worktree.WorktreeEvent) error {
			switch e := event.(type) {
			case *worktree.WorktreeCreatedEvent:
				// 挂载 worktree symlink
				_ = wsMgr.MountWorktree(e.WorktreeName, e.WorktreePath)
				// 发布 schema 层事件
				tb.PublishEvent(ctx, atevents.WorktreeCreatedEvent{
					BaseEventMessage: atevents.BaseEventMessage{TeamName: c.TeamName()},
					WorktreeName:     e.WorktreeName,
					WorktreePath:     e.WorktreePath,
					Existed:          e.Existed,
					OwnerID:          e.OwnerID,
					Tag:              e.Tag,
				})
			case *worktree.WorktreeRemovedEvent:
				// 卸载 worktree symlink
				_ = wsMgr.UnmountWorktree(e.WorktreeName)
				// 发布 schema 层事件
				tb.PublishEvent(ctx, atevents.WorktreeRemovedEvent{
					BaseEventMessage: atevents.BaseEventMessage{TeamName: c.TeamName()},
					WorktreeName:     e.WorktreeName,
					WorktreePath:     e.WorktreePath,
					OwnerID:          e.OwnerID,
					Tag:              e.Tag,
				})
			}
			return nil
		}
	}

	return worktree.NewWorktreeManager(cfg, nil, worktree.WithEventHandler(eventHandler))
}

// BuildMemoryManager 构建团队共享记忆管理器。
// Python: AgentConfigurator._build_memory_manager(spec, ctx, ...)
// ⤴️ 9.64 回填完成
func (c *AgentConfigurator) BuildMemoryManager(spec atschema.TeamAgentSpec, ctx atschema.TeamRuntimeContext, agentSpec atschema.DeepAgentSpec, language string, memberName string) *memory.TeamMemoryManager {
	// 记忆配置从 spec 读取。原先用硬编码 NewTeamMemoryConfig()，导致用户在
	// spec.memory 里写的 scenario / auto_extract / embedding_config 全部被忽略，
	// 且 enabled=false 时也会构造管理器。
	// 对齐 Python _build_memory_manager 的 `if not (spec.memory and spec.memory.enabled): return None`
	// （agent_configurator.py:1038-1039）。
	if spec.Memory == nil || !spec.Memory.Enabled {
		return nil
	}
	memCfg := *spec.Memory

	// Python: team_memory_dir = spec.memory.team_memory_dir or default_team_memory_dir(team_name)
	// 仅在 shared_memory 且 persistent 时才启用团队记忆目录（agent_configurator.py:1055-1057）
	var teamMemoryDir string
	if memCfg.SharedMemory && c.Lifecycle() == string(memory.TeamLifecyclePersistent) {
		if memCfg.TeamMemoryDir != "" {
			teamMemoryDir = memCfg.TeamMemoryDir
		} else {
			teamMemoryDir = agentteams.DefaultTeamMemoryDir(c.TeamName())
		}
	}

	// Python: read_only_source = ctx.get("read_only_source_workspace")
	var readOnlySource *string

	// Python: enable_auto_extract = (spec.memory.auto_extract and spec.lifecycle == "persistent")
	autoExtract := memCfg.AutoExtract && c.Lifecycle() == string(memory.TeamLifecyclePersistent)

	// Python: db = self.team_backend.db if self.team_backend else None
	var db database.TeamDatabase
	if c.TeamBackend() != nil {
		db = c.TeamBackend().DB()
	}

	// 目录未启用时必须是 nil 而不是空串指针：提取前置条件是 teamMemoryDir != nil，
	// 传空串指针会让"不该提取"的场景仍进入提取流程。
	var teamMemoryDirPtr *string
	if teamMemoryDir != "" {
		teamMemoryDirPtr = &teamMemoryDir
	}

	params := memory.TeamMemoryManagerParams{
		MemberName:              memberName,
		TeamName:                c.TeamName(),
		Role:                    memory.TeamRole(c.Role()),
		Lifecycle:               memory.TeamLifecycle(c.Lifecycle()),
		Scenario:                memory.TeamScenario(memCfg.Scenario),
		EmbeddingConfig:         memory.ResolveEmbeddingConfig(&memCfg),
		Language:                memory.TeamLanguage(language),
		PromptMode:              memory.PromptMode(memCfg.MemberMemoryPromptMode),
		EnableAutoExtract:       autoExtract,
		SharedMemory:            memCfg.SharedMemory,
		TimezoneOffsetHours:     memCfg.TimezoneOffsetHours,
		TeamMemoryDir:           teamMemoryDirPtr,
		ReadOnlySourceWorkspace: readOnlySource,
		DB:                      db,
		TaskManager:             c.TaskManager(),
	}
	// Python: agent_workspace = self.harness.workspace if self.harness else None
	//         sys_operation = self.harness.sys_operation if self.harness else None
	if harness := c.Harness(); harness != nil {
		params.Workspace = harness.Workspace()
		params.SysOperation = harness.SysOperation()
		params.ExtractionModel = harness.Model()
	}
	return memory.NewTeamMemoryManager(params)
}

// UpdateModelPool 更新模型池。
// Python: AgentConfigurator.update_model_pool(new_pool)
// ⤴️ 9.64 回填完成
func (c *AgentConfigurator) UpdateModelPool(newPool []models.ModelPoolEntry) {
	if c.resources == nil {
		return
	}
	// 继承池 ID：从当前池继承到新池
	teamName := c.TeamName()
	strategy := "" // 从 TeamSpec 中获取 strategy
	if c.blueprint != nil && c.blueprint.Ctx.TeamSpec != nil && c.blueprint.Ctx.TeamSpec.ModelPoolStrategy != "" {
		strategy = c.blueprint.Ctx.TeamSpec.ModelPoolStrategy
	}
	allocator := models.BuildModelAllocatorForPool(newPool, strategy, teamName)
	if allocator != nil {
		c.SetModelAllocator(allocator)
	}
}

// AttachModelAllocator 附加模型分配器。
// Python: AgentConfigurator.attach_model_allocator(allocator, leader_allocation)
func (c *AgentConfigurator) AttachModelAllocator(allocator models.ModelAllocator, leaderAllocation *models.Allocation) {
	c.SetModelAllocator(allocator)
	c.leaderAllocation = leaderAllocation
}

// RestoreAllocatorState 恢复分配器状态。
// Python: AgentConfigurator.restore_allocator_state(state)
// ⤴️ 9.64 回填完成
func (c *AgentConfigurator) RestoreAllocatorState(state map[string]any) {
	if c.resources == nil || c.resources.ModelAllocator == nil {
		return
	}
	c.resources.ModelAllocator.LoadStateDict(state)
}

// BuildSpawnPayload 构建生成载荷（代理到 SpawnPayloadBuilder）。
// Python: AgentConfigurator.build_spawn_payload(ctx, initial_message)
func (c *AgentConfigurator) BuildSpawnPayload(ctx atschema.TeamRuntimeContext, initialMessage string) map[string]any {
	if c.spawnPayloadBuilder == nil {
		return nil
	}
	return c.spawnPayloadBuilder.BuildSpawnPayload(ctx, initialMessage)
}

// BuildMemberContext 构建成员上下文（代理到 SpawnPayloadBuilder）。
// Python: AgentConfigurator.build_member_context(member_spec)
func (c *AgentConfigurator) BuildMemberContext(memberSpec atschema.TeamMemberSpec) atschema.TeamRuntimeContext {
	if c.spawnPayloadBuilder == nil {
		return atschema.TeamRuntimeContext{}
	}
	return c.spawnPayloadBuilder.BuildMemberContext(memberSpec)
}

// BuildMemberMessagerConfig 构建成员消息配置（代理到 SpawnPayloadBuilder）。
// Python: AgentConfigurator.build_member_messager_config(member_name)
func (c *AgentConfigurator) BuildMemberMessagerConfig(memberName string) *atschema.MessagerTransportConfig {
	if c.spawnPayloadBuilder == nil {
		return nil
	}
	return c.spawnPayloadBuilder.BuildMemberMessagerConfig(memberName)
}

// BuildSpawnConfig 构建生成配置（代理到 SpawnPayloadBuilder）。
// Python: AgentConfigurator.build_spawn_config(ctx)
func (c *AgentConfigurator) BuildSpawnConfig(ctx atschema.TeamRuntimeContext) runnerspawn.SpawnAgentConfig {
	if c.spawnPayloadBuilder == nil {
		return runnerspawn.SpawnAgentConfig{}
	}
	return c.spawnPayloadBuilder.BuildSpawnConfig(ctx)
}

// Infra 返回每进程团队基础设施容器。
// Python: AgentConfigurator.infra property
func (c *AgentConfigurator) Infra() *TeamInfra { return c.infra }

// Resources 返回每实例运行时资源容器。
// Python: AgentConfigurator.resources property
func (c *AgentConfigurator) Resources() *PrivateAgentResources { return c.resources }

// Blueprint 返回静态装配蓝图，configure() 前为 nil。
// Python: AgentConfigurator.blueprint property
func (c *AgentConfigurator) Blueprint() *TeamAgentBlueprint { return c.blueprint }

// Messager 返回消息总线。
// Python: AgentConfigurator.messager property
func (c *AgentConfigurator) Messager() messager.Messager { return c.infra.Messager() }

// SetMessager 设置消息总线。
func (c *AgentConfigurator) SetMessager(v messager.Messager) { c.infra.SetMessager(v) }

// TeamBackend 返回团队后端。
// Python: AgentConfigurator.team_backend property
func (c *AgentConfigurator) TeamBackend() *tools.TeamBackend { return c.infra.TeamBackend() }

// SetTeamBackend 设置团队后端。
func (c *AgentConfigurator) SetTeamBackend(v *tools.TeamBackend) { c.infra.SetTeamBackend(v) }

// WorkspaceManager 返回工作空间管理器。
// Python: AgentConfigurator.workspace_manager property
// ⤴️ 9.66 回填完成
func (c *AgentConfigurator) WorkspaceManager() *team_workspace.TeamWorkspaceManager {
	return c.infra.WorkspaceManager()
}

// SetWorkspaceManager 设置工作空间管理器。
// ⤴️ 9.66 回填完成
func (c *AgentConfigurator) SetWorkspaceManager(v *team_workspace.TeamWorkspaceManager) {
	c.infra.SetWorkspaceManager(v)
}

// WorkspaceInitialized 返回工作空间是否已初始化。
func (c *AgentConfigurator) WorkspaceInitialized() bool { return c.infra.WorkspaceInitialized() }

// SetWorkspaceInitialized 设置工作空间初始化状态。
func (c *AgentConfigurator) SetWorkspaceInitialized(v bool) { c.infra.SetWorkspaceInitialized(v) }

// TaskManager 返回任务管理器。
// Python: AgentConfigurator.task_manager property
func (c *AgentConfigurator) TaskManager() *tools.TeamTaskManager { return c.infra.TaskManager() }

// SetTaskManager 设置任务管理器。
func (c *AgentConfigurator) SetTaskManager(v *tools.TeamTaskManager) { c.infra.SetTaskManager(v) }

// MessageManager 返回消息管理器。
// Python: AgentConfigurator.message_manager property
func (c *AgentConfigurator) MessageManager() *tools.TeamMessageManager {
	return c.infra.MessageManager()
}

// SetMessageManager 设置消息管理器。
func (c *AgentConfigurator) SetMessageManager(v *tools.TeamMessageManager) {
	c.infra.SetMessageManager(v)
}

// Harness 返回 TeamHarness。
// Python: AgentConfigurator.harness property
func (c *AgentConfigurator) Harness() *harness.TeamHarness {
	return c.resources.Harness
}

// SetHarness 设置 TeamHarness。
func (c *AgentConfigurator) SetHarness(v *harness.TeamHarness) { c.resources.Harness = v }

// MemberRuntime 返回外部成员运行时（external CLI 成员）；nil 表示 DeepAgent 路。
// Python: configurator.harness 承载 MemberRuntimeLike 联合（team_agent.py:332）。
func (c *AgentConfigurator) MemberRuntime() MemberRuntime { return c.memberRuntime }

// WorktreeManager 返回工作树管理器。
// Python: AgentConfigurator.worktree_manager property
// ⤴️ 9.66a 回填完成
func (c *AgentConfigurator) WorktreeManager() *worktree.WorktreeManager {
	if c.resources == nil {
		return nil
	}
	return c.resources.WorktreeManager
}

// SetWorktreeManager 设置工作树管理器。
// ⤴️ 9.66a 回填完成
func (c *AgentConfigurator) SetWorktreeManager(v *worktree.WorktreeManager) {
	if c.resources != nil {
		c.resources.WorktreeManager = v
	}
}

// MemoryManager 返回团队记忆管理器。⤴️ 9.64 回填完成
// Python: AgentConfigurator.memory_manager property
func (c *AgentConfigurator) MemoryManager() *memory.TeamMemoryManager {
	return c.resources.MemoryManager
}

// SetMemoryManager 设置团队记忆管理器。
func (c *AgentConfigurator) SetMemoryManager(v *memory.TeamMemoryManager) {
	c.resources.MemoryManager = v
}

// resolveTeamMode 解析团队模式。
// Python: _resolve_team_mode(spec)
//
// 如果 spec.TeamMode 已设置则直接返回；
// 否则检查非人类预定义成员，存在时返回 "hybrid"，否则 "default"。
// ResolveTeamModeExported 解析团队模式（spawn 注入缝用）。
// Python: _resolve_team_mode(spec)（模块级函数，external_cli_spawn 经
// lazy import 引用）；Go 侧 spawn 经 deps 缝引用本导出包装。
func ResolveTeamModeExported(spec atschema.TeamAgentSpec) string {
	return resolveTeamMode(spec)
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// resolveDispatchMode 解析本团队的调度模式。
//
// 空串与未知值一律回落 "autonomous"（上游默认值）。
//
// Python: dispatch_mode: Literal["autonomous","scheduled"] = "autonomous"
// (schema/blueprint.py L350)
func resolveDispatchMode(spec atschema.TeamAgentSpec) string {
	if spec.DispatchMode == "scheduled" {
		return "scheduled"
	}
	return "autonomous"
}

// resolveBootstrapMode 解析本团队的建队模式。
//
// 空串与未知值一律回落 "leader"（上游默认值）。
//
// Python: bootstrap_mode: Literal["leader","framework"] = "leader"
// (schema/blueprint.py L395)
func resolveBootstrapMode(spec atschema.TeamAgentSpec) string {
	if spec.BootstrapMode == "framework" {
		return "framework"
	}
	return "leader"
}

// backendMemberMessaging 读团队成员的 messaging 能力（nil 安全）。
func backendMemberMessaging(tb *tools.TeamBackend) bool {
	if tb == nil {
		return false
	}
	return tb.MemberMessagingEnabled()
}

// backendMemberSubtasks 读团队的 subtasks 能力（nil 安全）。
func backendMemberSubtasks(tb *tools.TeamBackend) bool {
	if tb == nil {
		return false
	}
	return tb.MemberSubtasksEnabled()
}

// backendHittEnabled 读团队的 HITT 能力开关（nil 安全）。
func backendHittEnabled(tb *tools.TeamBackend) bool {
	if tb == nil {
		return false
	}
	return tb.HITTEnabled()
}

// SetTaskEventTracker 记录本成员的任务通知器（非 leader 才有）。
func (c *AgentConfigurator) SetTaskEventTracker(t tracker.TaskEventTracker) {
	if c.resources != nil {
		c.resources.TaskEventTracker = t
	}
}

// TaskEventTracker 返回本成员的任务通知器。
func (c *AgentConfigurator) TaskEventTracker() tracker.TaskEventTracker {
	if c.resources == nil {
		return nil
	}
	return c.resources.TaskEventTracker
}

// ModelAllocator 返回模型分配器。⤴️ 9.64 回填完成
// Python: AgentConfigurator.model_allocator property
func (c *AgentConfigurator) ModelAllocator() models.ModelAllocator { return c.resources.ModelAllocator }

// SetModelAllocator 设置模型分配器。
func (c *AgentConfigurator) SetModelAllocator(v models.ModelAllocator) {
	c.resources.ModelAllocator = v
}

// Spec 返回 TeamAgentSpec。
// Python: AgentConfigurator.spec property
func (c *AgentConfigurator) Spec() *atschema.TeamAgentSpec {
	if c.blueprint == nil {
		return nil
	}
	return &c.blueprint.Spec
}

// RuntimeContext 返回 TeamRuntimeContext。
// Python: AgentConfigurator.ctx property
func (c *AgentConfigurator) RuntimeContext() *atschema.TeamRuntimeContext {
	if c.blueprint == nil {
		return nil
	}
	return &c.blueprint.Ctx
}

// RolePolicy 返回角色策略。
// Python: AgentConfigurator.role_policy property
func (c *AgentConfigurator) RolePolicy() string {
	if c.blueprint == nil {
		return ""
	}
	return c.blueprint.RolePolicy
}

// TeamSpec 返回 TeamSpec。
// Python: AgentConfigurator.team_spec property
func (c *AgentConfigurator) TeamSpec() *atschema.TeamSpec {
	if c.blueprint == nil {
		return nil
	}
	return c.blueprint.Ctx.TeamSpec
}

// Role 返回团队角色。
// Python: AgentConfigurator.role property
func (c *AgentConfigurator) Role() atschema.TeamRole {
	if c.blueprint == nil {
		return atschema.TeamRoleLeader
	}
	return c.blueprint.Ctx.Role
}

// Lifecycle 返回生命周期模式。
// Python: AgentConfigurator.lifecycle property
func (c *AgentConfigurator) Lifecycle() string {
	if c.blueprint == nil {
		return "temporary"
	}
	return string(c.blueprint.Spec.Lifecycle)
}

// MemberName 返回成员名。
// Python: AgentConfigurator.member_name property
func (c *AgentConfigurator) MemberName() string {
	if c.blueprint == nil {
		return ""
	}
	return c.blueprint.Ctx.MemberName
}

// TeamName 返回团队名。
// Python: AgentConfigurator.team_name property
func (c *AgentConfigurator) TeamName() string {
	if c.blueprint == nil || c.blueprint.Ctx.TeamSpec == nil {
		return ""
	}
	return c.blueprint.Ctx.TeamSpec.TeamName
}

// resolveTeamMode 解析团队模式：显式配置优先，含非人类成员时回落 hybrid，否则 default。
func resolveTeamMode(spec atschema.TeamAgentSpec) string {
	if spec.TeamMode != "" {
		return spec.TeamMode
	}
	for _, m := range spec.PredefinedMembers {
		if m.RoleType != atschema.TeamRoleHumanAgent {
			return "hybrid"
		}
	}
	return "default"
}

// applyTeamWorktreeShellGuard 把团队管理的 worktree shell guard 合并进 rails。
// Python: agent_configurator.py _apply_team_worktree_shell_guard(rails, *, enabled) (:107-135)
//
// 找到 core.sys_operation 类型的 RailSpec，合并 params["bash_deny_patterns"]；
// 无 sys_operation rail 时追加一条 RailSpec（对齐 Python :125-135）。
func applyTeamWorktreeShellGuard(railSpecs []hschema.RailSpec, enabled bool) []hschema.RailSpec {
	if !enabled {
		return railSpecs
	}
	const sysOp = manifest.SysOperation // core.sys_operation
	guarded := make([]hschema.RailSpec, 0, len(railSpecs)+1)
	found := false
	for _, rail := range railSpecs {
		if rail.Type != sysOp {
			guarded = append(guarded, rail)
			continue
		}
		found = true
		params := rail.Params
		if params == nil {
			params = map[string]any{}
		}
		// 合并既有 deny patterns，逐 pattern 去重
		//（Python :118-122 "if pattern not in deny_patterns: append"）
		existing := []string{}
		if cur, ok := params["bash_deny_patterns"].([]string); ok {
			existing = append(existing, cur...)
		} else if raw, ok := params["bash_deny_patterns"].([]any); ok {
			for _, item := range raw {
				if str, ok := item.(string); ok {
					existing = append(existing, str)
				}
			}
		}
		for _, pattern := range teamWorktreeBashDenyPatterns {
			found := false
			for _, cur := range existing {
				if cur == pattern {
					found = true
					break
				}
			}
			if !found {
				existing = append(existing, pattern)
			}
		}
		params["bash_deny_patterns"] = existing
		rail.Params = params
		guarded = append(guarded, rail)
	}
	if !found {
		guarded = append(guarded, hschema.RailSpec{
			Type:   sysOp,
			Params: map[string]any{"bash_deny_patterns": append([]string{}, teamWorktreeBashDenyPatterns...)},
		})
	}
	return guarded
}

// hasTeamWorktreeShellGuard 幂等判定：rails 是否已含完整 guard 模式集。
// Python: agent_configurator.py _has_team_worktree_shell_guard (:137-146)
func hasTeamWorktreeShellGuard(railSpecs []hschema.RailSpec) bool {
	const sysOp = manifest.SysOperation
	for _, rail := range railSpecs {
		if rail.Type != sysOp {
			continue
		}
		raw, ok := rail.Params["bash_deny_patterns"].([]string)
		if !ok {
			if rawAny, ok2 := rail.Params["bash_deny_patterns"].([]any); ok2 {
				raw = make([]string, 0, len(rawAny))
				for _, item := range rawAny {
					if str, ok3 := item.(string); ok3 {
						raw = append(raw, str)
					}
				}
			} else {
				continue
			}
		}
		have := map[string]bool{}
		for _, p := range raw {
			have[p] = true
		}
		all := true
		for _, p := range teamWorktreeBashDenyPatterns {
			if !have[p] {
				all = false
				break
			}
		}
		if all {
			return true
		}
	}
	return false
}

// compileTeamWorktreeDenyPatterns 编译期正则验证（RE2 兼容性哨兵）。
func compileTeamWorktreeDenyPatterns() {
	for _, p := range teamWorktreeBashDenyPatterns {
		if _, err := regexp.Compile(p); err != nil {
			panic("team worktree bash deny pattern 不兼容 RE2: " + err.Error())
		}
	}
}

// validateMemberWorktreeIsolation 校验成员 worktree scope 与 git 仓库。
// Python: agent_configurator.py validate_worktree_isolation 闭包 (:1189-1191) +
// _validate_member_worktree_isolation (:68-84)。
func (c *AgentConfigurator) validateMemberWorktreeIsolation(ctx context.Context, memberName string) error {
	return agentworktree.ValidateMemberWorktreeIsolation(ctx, c.Spec(), c.TeamName(), memberName)
}
