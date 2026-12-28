package worktree

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
)

// ──────────────────────────── 结构体 ────────────────────────────

// WorktreeLifecycleRail worktree 生命周期 hook 基类。
// Python: WorktreeLifecycleRail (rails.py)
//
// 完整实现在 rails.go 中，此处仅定义接口供 ManagerOption 引用。
// 子类覆盖关心的 hook 方法，WorktreeManager.fireRail 直接调用。
type WorktreeLifecycleRail interface {
	// BeforeWorktreeCreate 创建前 hook。返回修改后的 slug，nil 不干预。
	BeforeWorktreeCreate(ctx context.Context, cbc *interfaces.AgentCallbackContext, slug, repoRoot string) (*string, error)
	// AfterWorktreeCreate 创建后 hook。
	AfterWorktreeCreate(ctx context.Context, cbc *interfaces.AgentCallbackContext, session *WorktreeSession) error
	// BeforeWorktreeExit 退出前 hook。返回修改后的 action，nil 不干预。
	BeforeWorktreeExit(ctx context.Context, cbc *interfaces.AgentCallbackContext, session *WorktreeSession, action string) (*string, error)
	// AfterWorktreeExit 退出后 hook。
	AfterWorktreeExit(ctx context.Context, cbc *interfaces.AgentCallbackContext, session *WorktreeSession, action string) error
	// OnWorktreeFileWrite worktree 内文件写入后 hook。返回 true 允许写入，false 阻止。
	// Python: WorktreeLifecycleRail.on_worktree_file_write
	OnWorktreeFileWrite(ctx context.Context, cbc *interfaces.AgentCallbackContext, session *WorktreeSession, filePath string) bool
	// BeforeWorktreeCommit 提交前 hook。返回修改后的 commit message，nil 不干预。
	// Python: WorktreeLifecycleRail.before_worktree_commit
	BeforeWorktreeCommit(ctx context.Context, cbc *interfaces.AgentCallbackContext, session *WorktreeSession, message string, files []string) (*string, error)
	// AfterWorktreeCommit 提交后 hook。
	// Python: WorktreeLifecycleRail.after_worktree_commit
	AfterWorktreeCommit(ctx context.Context, cbc *interfaces.AgentCallbackContext, session *WorktreeSession, commitHash string) error
	// OnWorktreeSync 同步操作 hook。返回过滤后的文件列表。
	// Python: WorktreeLifecycleRail.on_worktree_sync
	OnWorktreeSync(ctx context.Context, cbc *interfaces.AgentCallbackContext, session *WorktreeSession, direction string, files []string) []string
}

// WorktreeBackend worktree 后端接口。
// Python: WorktreeBackend(Protocol)
type WorktreeBackend interface {
	// Create 创建或恢复 worktree。
	// Python: WorktreeBackend.create(slug, repo_root, target_path)
	Create(ctx context.Context, slug, repoRoot, targetPath string) (*WorktreeCreateResult, error)
	// Remove 删除 worktree。
	// Python: WorktreeBackend.remove(worktree_path, repo_root)
	// Remove 删除 worktree 及其分支；force=true 容忍未提交变更。
	Remove(ctx context.Context, worktreePath, repoRoot string, force bool) bool
	// Exists 检查 worktree 是否存在。
	// Python: WorktreeBackend.exists(worktree_path)
	Exists(ctx context.Context, worktreePath string) bool
}

// GitBackend 原生 git worktree 后端。
// Python: GitBackend
//
// 实现完整的创建流程：
// 1. 快速恢复检查（readWorktreeHeadSHA，不调 git 子进程）
// 2. 条件 fetch（跳过本地已存在的 origin ref）
// 3. git worktree add -B 创建工作树
// 4. 可选稀疏检出
type GitBackend struct {
	// config Worktree 配置
	config WorktreeConfig
	// RemoteBase 是否从远端默认分支解析基准（远端 worktree 节点场景）。
	// Python: GitBackend.remote_base (backend.py:119)，由
	// agent_teams/worktree_remote 的构造方置位；默认 false 走本地优先。
	RemoteBase bool
}

// managerOptions WorktreeManager 内部构造选项。
type managerOptions struct {
	eventHandler   WorktreeEventHandler
	lifecycleRails []WorktreeLifecycleRail
}

// ──────────────────────────── 枚举 ────────────────────────────
// ManagerOption WorktreeManager 构造选项。
type ManagerOption func(*managerOptions)

// ──────────────────────────── 全局变量 ────────────────────────────
// backendRegistry 后端注册表。
// Python: _BACKEND_REGISTRY
var backendRegistry = struct {
	sync.RWMutex
	m map[string]func(WorktreeConfig) WorktreeBackend
}{
	m: map[string]func(WorktreeConfig) WorktreeBackend{
		"git": func(cfg WorktreeConfig) WorktreeBackend {
			return &GitBackend{config: cfg}
		},
	},
}

// ──────────────────────────── 导出函数 ────────────────────────────
// RegisterWorktreeBackend 注册自定义 worktree 后端。
// Python: register_worktree_backend(name, factory)
func RegisterWorktreeBackend(name string, factory func(WorktreeConfig) WorktreeBackend) {
	backendRegistry.Lock()
	defer backendRegistry.Unlock()
	backendRegistry.m[name] = factory
}

// CreateBackend 按名称创建 worktree 后端。
// Python: create_backend(name, config)
func CreateBackend(name string, config WorktreeConfig) (WorktreeBackend, error) {
	backendRegistry.RLock()
	defer backendRegistry.RUnlock()
	factory, ok := backendRegistry.m[name]
	if !ok {
		return nil, fmt.Errorf("未知的 worktree 后端 '%s'，可用: %v", name, availableBackends())
	}
	return factory(config), nil
}

// WithEventHandler 设置事件处理器。
func WithEventHandler(handler WorktreeEventHandler) ManagerOption {
	return func(o *managerOptions) { o.eventHandler = handler }
}

// WithLifecycleRails 设置生命周期 rail。
func WithLifecycleRails(rails ...WorktreeLifecycleRail) ManagerOption {
	return func(o *managerOptions) { o.lifecycleRails = rails }
}

// Create 创建或恢复 worktree。
// Python: GitBackend.create(slug, repo_root, target_path)
//
// 四阶段创建流程：
// 1. 快速恢复：readWorktreeHeadSHA 读 HEAD，已有 worktree 直接返回
// 2. 基准解析：_resolveBase — 先尝试本地 origin/<default> 引用（省 6-8s），fetch 失败再回退 HEAD
// 3. 创建 worktree：worktreeAdd -B
// 4. 稀疏检出（可选）：sparseCheckoutSet，失败回滚
func (g *GitBackend) Create(ctx context.Context, slug, repoRoot, targetPath string) (*WorktreeCreateResult, error) {
	wtBranch := WorktreeBranchName(slug)

	// 阶段 1: 快速恢复 —— worktree 已存在
	existingHead, err := readWorktreeHeadSHA(targetPath)
	if err == nil && existingHead != "" {
		return &WorktreeCreateResult{
			WorktreePath:   targetPath,
			WorktreeBranch: wtBranch,
			HeadCommit:     existingHead,
			Existed:        true,
		}, nil
	}

	// 阶段 1b: 检出前开启 Windows 长路径支持（rc=128 主因）
	// Python: backend.py:154-155
	if g.config.LongpathsSupport {
		if err := setLongpaths(ctx, repoRoot, true); err != nil {
			return nil, err
		}
	}

	// 阶段 2: 解析基准分支
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		return nil, fmt.Errorf("创建 worktree 父目录失败: %w", err)
	}
	baseBranch, baseSHA := g.resolveBase(ctx, repoRoot)

	// 阶段 3: 创建 worktree —— 基准优先用 SHA，退回分支名
	// Python: backend.py:163-168 "base_sha or base_branch"
	base := baseSHA
	if base == "" {
		base = baseBranch
	}
	sparse := g.config.SparsePaths
	if err := worktreeAdd(ctx, repoRoot, targetPath, wtBranch, base, len(sparse) > 0); err != nil {
		return nil, err
	}

	// 阶段 4: 稀疏检出（可选，失败回滚）
	if len(sparse) > 0 {
		if err := sparseCheckoutSet(ctx, targetPath, sparse); err != nil {
			// 回滚：移除刚创建的 worktree
			_ = worktreeRemove(ctx, targetPath, repoRoot, true)
			return nil, fmt.Errorf("稀疏检出失败，worktree 已清理: %w", err)
		}
	}

	if baseSHA == "" {
		baseSHA, _ = revParse(ctx, "HEAD", targetPath)
	}

	return &WorktreeCreateResult{
		WorktreePath:   targetPath,
		WorktreeBranch: wtBranch,
		HeadCommit:     baseSHA,
		BaseBranch:     baseBranch,
		Existed:        false,
	}, nil
}

// Remove 删除 worktree 及其分支。
// Python: GitBackend.remove(worktree_path, repo_root)
func (g *GitBackend) Remove(ctx context.Context, worktreePath, repoRoot string, force bool) bool {
	branch, _ := getCurrentBranch(ctx, worktreePath)
	ok := worktreeRemove(ctx, worktreePath, repoRoot, force)
	if ok && branch != "" && strings.HasPrefix(branch, "worktree-") {
		_ = branchDelete(ctx, branch, repoRoot, force)
	}
	return ok
}

// Exists 通过快速 HEAD 读取检查 worktree 是否存在。
// Python: GitBackend.exists(worktree_path)
func (g *GitBackend) Exists(_ context.Context, worktreePath string) bool {
	sha, err := readWorktreeHeadSHA(worktreePath)
	return err == nil && sha != ""
}

// resolveBase 为新 worktree 解析基准 ref 和 SHA，本地状态优先。
// Python: GitBackend._resolve_base(repo_root) (backend.py:225-262)
//
// 顺序：当前检出的本地分支 → 本地默认分支（main/master/develop）→
// 已存在的 origin/<default> ref → 分离 HEAD → 未出生仓库建空初始提交。
// 不做 fetch：worktree 从用户本地状态分叉（含未推送提交）。
// 远端 worktree 节点走 resolveRemoteBase（backend.py:264）。
func (g *GitBackend) resolveBase(ctx context.Context, repoRoot string) (string, string) {
	if g.RemoteBase {
		return g.resolveRemoteBase(ctx, repoRoot)
	}

	current, _ := getCurrentBranch(ctx, repoRoot)
	// Python: local_names = dict.fromkeys(name for name in (current, *_DEFAULT_BRANCH_NAMES) if name)
	seen := map[string]bool{}
	localNames := []string{}
	for _, name := range append([]string{current}, defaultBranchNames()...) {
		if name != "" && !seen[name] {
			seen[name] = true
			localNames = append(localNames, name)
		}
	}
	// 本地分支优先：refs/heads/<name>
	for _, name := range localNames {
		if sha, err := revParse(ctx, "refs/heads/"+name+"^{commit}", repoRoot); err == nil && sha != "" {
			return name, sha
		}
	}
	// 已存在的 origin ref：refs/remotes/origin/<name>
	for _, name := range defaultBranchNames() {
		if sha, err := revParse(ctx, "refs/remotes/origin/"+name+"^{commit}", repoRoot); err == nil && sha != "" {
			return "origin/" + name, sha
		}
	}
	// 分离 HEAD
	if sha, err := revParse(ctx, "HEAD", repoRoot); err == nil && sha != "" {
		return "HEAD", sha
	}
	// 未出生仓库：建真实空基础提交，git worktree 才能从 HEAD 分叉
	// 且不吞已暂存/未跟踪的用户文件（backend.py:258-262）
	sha, err := createEmptyInitialCommit(ctx, repoRoot)
	if err != nil {
		return "HEAD", ""
	}
	return "HEAD", sha
}

// resolveRemoteBase 从远端默认分支解析基准（远端 worktree 节点）。
// Python: GitBackend._resolve_remote_base(repo_root) (backend.py:264-301)
//
// 优化：origin/<default> 本地已存在则跳过 fetch，大仓库节省 6-8s。
func (g *GitBackend) resolveRemoteBase(ctx context.Context, repoRoot string) (string, string) {
	defaultBranch := getDefaultBranch(ctx, repoRoot)
	originRef := "origin/" + defaultBranch

	// 先尝试本地解析
	if sha, err := revParse(ctx, originRef, repoRoot); err == nil && sha != "" {
		return originRef, sha
	}

	// 从远程 fetch
	if fetchRef(ctx, repoRoot, defaultBranch) {
		if sha, err := revParse(ctx, originRef, repoRoot); err == nil && sha != "" {
			return originRef, sha
		}
	}

	// 最后回退：当前 HEAD
	if sha, err := revParse(ctx, "HEAD", repoRoot); err == nil && sha != "" {
		return "HEAD", sha
	}

	// 未出生仓库：建真实空基础提交（backend.py:297-301）
	sha, err := createEmptyInitialCommit(ctx, repoRoot)
	if err != nil {
		return "HEAD", ""
	}
	return "HEAD", sha
}

// EnableRemoteBase 把后端切到远端基准模式（GitBackend 才有此概念）。
// Python: worktree_remote.py WorktreeRemoteHandler.__init__ 的
// "backend.remote_base = True"（:247-249）；非 GitBackend 后端为 no-op。
func EnableRemoteBase(backend WorktreeBackend) {
	if g, ok := backend.(*GitBackend); ok {
		g.RemoteBase = true
	}
}

// BackendIsRemoteBase 查询后端是否处于远端基准模式（测试与诊断用）。
// Python: getattr(backend, "remote_base", False)
func BackendIsRemoteBase(backend WorktreeBackend) bool {
	g, ok := backend.(*GitBackend)
	return ok && g.RemoteBase
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// defaultBranchNames 默认分支名集合。
// Python: backend.py:36 _DEFAULT_BRANCH_NAMES = ("main", "master", "develop")
func defaultBranchNames() []string {
	return []string{"main", "master", "develop"}
}

// availableBackends 返回所有已注册后端名称。
func availableBackends() []string {
	backendRegistry.RLock()
	defer backendRegistry.RUnlock()
	names := make([]string, 0, len(backendRegistry.m))
	for name := range backendRegistry.m {
		names = append(names, name)
	}
	return names
}
