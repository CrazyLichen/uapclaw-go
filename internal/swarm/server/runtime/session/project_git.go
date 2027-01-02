package session

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// ──────────────────────────── 结构体 ────────────────────────────

// GitError Git 操作失败时的结构化错误对象。
// Python: project_git.py GitError（:70-95）。
type GitError struct {
	// Code 错误码
	Code string
	// Message 错误消息
	Message string
	// Command 失败命令（"git ..."）
	Command string
	// ExitCode 退出码（nil 表示无）
	ExitCode *int
	// Stdout 标准输出（截断 4000 字符）
	Stdout string
	// Stderr 标准错误（截断 4000 字符）
	Stderr string
	// Hint 用户提示
	Hint string
	// Retryable 是否可重试
	Retryable bool
	// Repo 仓库上下文（project_id/repo_root/branch/transient）
	Repo map[string]any
}

// GitRepoStatus 某一时刻项目目录的 Git 仓库完整状态。
// Python: project_git.py GitRepoStatus（:98-139）。
type GitRepoStatus struct {
	// IsGit 是否为 git 仓库
	IsGit bool
	// RepoRoot 仓库根目录
	RepoRoot *string
	// Branch 当前分支（detached 时为短 hash）
	Branch *string
	// Head 当前提交短 hash
	Head *string
	// Detached 是否分离头指针
	Detached bool
	// Transient 是否处于 merge/rebase 等中间状态
	Transient bool
	// Upstream 上游分支
	Upstream *string
	// IsDirty 是否有改动
	IsDirty bool
	// Staged 已暂存改动数
	Staged int
	// Unstaged 未暂存改动数
	Unstaged int
	// Untracked 未跟踪文件数
	Untracked int
	// Conflicted 冲突文件数
	Conflicted int
	// LocalBranches 本地分支列表
	LocalBranches []string
	// RemoteBranches 远端分支列表
	RemoteBranches []string
	// Error 状态探测错误
	Error *GitError
}

// GitProbeResult ensureOnProjectCreate 返回值。
// Python: project_git.py GitProbeResult（:142-159）。
type GitProbeResult struct {
	// Status 探测状态：ready | not_git | git_missing | transient | error | disabled
	Status string
	// RepoRoot 仓库根目录
	RepoRoot *string
	// Branch 当前分支
	Branch *string
	// InitializedByJiuwenswarm 是否由本服务初始化
	InitializedByJiuwenswarm bool
	// Error 探测错误
	Error *GitError
}

// GitOperationResult 写操作返回值。
// Python: project_git.py GitOperationResult（:162-183）。
type GitOperationResult struct {
	// Success 是否成功
	Success bool
	// RepoStatus 操作后的仓库状态
	RepoStatus GitRepoStatus
	// PreviousBranch 操作前分支
	PreviousBranch *string
	// Error 错误
	Error *GitError
	// CommitHash commit 专用：新提交短 hash
	CommitHash *string
	// PushedRemote push 专用：实际推送的远程名
	PushedRemote *string
}

// GitOperationError Git 操作失败，携带结构化 GitError。
// Python: project_git.py GitOperationError（:186-192）。
type GitOperationError struct {
	// GitError 结构化错误
	GitError *GitError
}

// ProjectGitService 项目 Git 服务。
// Python: project_git.py ProjectGitService（:844+）。
type ProjectGitService struct{}

// gitCmdResult git 命令执行结果（stdout/stderr/退出码）。
type gitCmdResult struct {
	// Stdout 标准输出
	Stdout string
	// Stderr 标准错误
	Stderr string
	// ReturnCode 退出码
	ReturnCode int
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// gitOutputTruncate GitError stdout/stderr 截断上限
	gitOutputTruncate = 4000
)

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// gitCommandTimeoutSec 写操作默认超时（秒），可通过环境变量覆盖
	gitCommandTimeoutSec = envFloat("JIUWEN_GIT_COMMAND_TIMEOUT_SEC", 10.0, 0.1)
	// gitDiffTimeoutSec diff/status 默认超时（秒）
	gitDiffTimeoutSec = envFloat("JIUWEN_GIT_DIFF_TIMEOUT_SEC", 10.0, 0.1)
	// gitPushTimeoutSec push 默认超时（秒）
	gitPushTimeoutSec = envFloat("JIUWEN_GIT_PUSH_TIMEOUT_SEC", 60.0, 0.1)

	// errGitExecutableNotFound git 可执行文件缺失
	errGitExecutableNotFound = errors.New("git executable not found")
	// errGitTimeout git 命令超时
	errGitTimeout = errors.New("git command timed out")
	// errGitCwdNotFound 工作目录缺失
	errGitCwdNotFound = errors.New("working directory not found")

	// projectGitServiceInstance ProjectGitService 单例
	projectGitServiceInstance = &ProjectGitService{}
)

// ──────────────────────────── 导出函数 ────────────────────────────

// Error GitOperationError 实现 error。
func (e *GitOperationError) Error() string {
	if e.GitError != nil {
		return e.GitError.Message
	}
	return "git operation failed"
}

// ToDict GitError → map（对齐 Python to_dict）。
func (e *GitError) ToDict() map[string]any {
	var exitCode any
	if e.ExitCode != nil {
		exitCode = *e.ExitCode
	}
	var repo any
	if e.Repo != nil {
		repo = e.Repo
	}
	return map[string]any{
		"code":      e.Code,
		"message":   e.Message,
		"command":   e.Command,
		"exit_code": exitCode,
		"stdout":    truncateGitOutput(e.Stdout),
		"stderr":    truncateGitOutput(e.Stderr),
		"hint":      e.Hint,
		"retryable": e.Retryable,
		"repo":      repo,
	}
}

// ToDict GitRepoStatus → map（对齐 Python to_dict）。
func (s GitRepoStatus) ToDict() map[string]any {
	var errDict any
	if s.Error != nil {
		errDict = s.Error.ToDict()
	}
	return map[string]any{
		"is_git":          s.IsGit,
		"repo_root":       nullableStringValue(s.RepoRoot),
		"branch":          nullableStringValue(s.Branch),
		"head":            nullableStringValue(s.Head),
		"detached":        s.Detached,
		"transient":       s.Transient,
		"upstream":        nullableStringValue(s.Upstream),
		"is_dirty":        s.IsDirty,
		"staged":          s.Staged,
		"unstaged":        s.Unstaged,
		"untracked":       s.Untracked,
		"conflicted":      s.Conflicted,
		"local_branches":  append([]string{}, s.LocalBranches...),
		"remote_branches": append([]string{}, s.RemoteBranches...),
		"error":           errDict,
	}
}

// ToDict GitProbeResult → map（对齐 Python to_dict）。
func (r GitProbeResult) ToDict() map[string]any {
	var errDict any
	if r.Error != nil {
		errDict = r.Error.ToDict()
	}
	return map[string]any{
		"status":                     r.Status,
		"repo_root":                  nullableStringValue(r.RepoRoot),
		"branch":                     nullableStringValue(r.Branch),
		"initialized_by_jiuwenswarm": r.InitializedByJiuwenswarm,
		"error":                      errDict,
	}
}

// ToDict GitOperationResult → map（对齐 Python to_dict）。
func (r GitOperationResult) ToDict() map[string]any {
	var errDict any
	if r.Error != nil {
		errDict = r.Error.ToDict()
	}
	return map[string]any{
		"success":         r.Success,
		"repo_status":     r.RepoStatus.ToDict(),
		"previous_branch": nullableStringValue(r.PreviousBranch),
		"error":           errDict,
		"commit_hash":     nullableStringValue(r.CommitHash),
		"pushed_remote":   nullableStringValue(r.PushedRemote),
	}
}

// GetProjectGitService 返回 ProjectGitService 单例。
func GetProjectGitService() *ProjectGitService {
	return projectGitServiceInstance
}

// ResetProjectGitService 重置单例（仅供测试）。
func ResetProjectGitService() {
	projectGitServiceInstance = &ProjectGitService{}
}

// EnsureOnProjectCreate 新建项目时探测/初始化 Git（设计 §6）。
// Python: project_git.py ensure_on_project_create（:851-882）。
func (s *ProjectGitService) EnsureOnProjectCreate(project *Project) GitProbeResult {
	result := s.probeOnProjectCreate(project)
	if result.Status != "disabled" {
		persistProbeResult(project, result)
	}
	return result
}

// Probe 重新探测项目 Git 状态并刷新 Project.git 快照，不执行 git init。
// Python: project_git.py probe（:954-958）。
func (s *ProjectGitService) Probe(project *Project) GitRepoStatus {
	return gitToRepoStatus(project, true)
}

// Status 查询项目 Git 状态（不持久化）。
// Python: project_git.py status（:960-963）。
func (s *ProjectGitService) Status(project *Project) GitRepoStatus {
	return gitToRepoStatus(project, false)
}

// Init 初始化 Git 仓库，写回 Project.git 快照。
// Python: project_git.py init（:965-1050）。
func (s *ProjectGitService) Init(project *Project, initialBranch string) GitRepoStatus {
	if initialBranch == "" {
		initialBranch = "main"
	}
	projectDir := project.ProjectDir
	if projectDir == "" || !pathExistsDir(projectDir) {
		err := makeRepoError("PROJECT_DIR_MISSING", "project directory does not exist", project,
			makeErrorOpts{retryable: false})
		return GitRepoStatus{IsGit: false, Error: err}
	}
	if findGitExecutable() == "" {
		err := makeRepoError("GIT_NOT_FOUND", "git executable not found", project,
			makeErrorOpts{hint: "请安装 Git 后重试", retryable: true})
		return GitRepoStatus{IsGit: false, Error: err}
	}
	normalizedBranch, branchErr := validateBranchName(initialBranch, project)
	if branchErr != nil {
		return GitRepoStatus{IsGit: false, Error: branchErr.GitError}
	}
	initialBranch = normalizedBranch
	cp, runErr := runGit([]string{"init", "-b", initialBranch, projectDir}, projectDir, gitCommandTimeoutSec, "")
	if runErr != nil {
		return GitRepoStatus{IsGit: false, Error: gitRunErrorToGitError(project, projectDir, runErr, "git init -b", "", false)}
	}
	if cp.ReturnCode != 0 {
		if dubious := dubiousOwnershipErrorIfNeeded(project, projectDir, cp); dubious != nil {
			return GitRepoStatus{IsGit: false, Error: dubious}
		}
		if strings.Contains(cp.Stderr, "unknown switch") || strings.Contains(cp.Stderr, "invalid option") {
			// git < 2.28 不支持 init -b，回退 init + symbolic-ref HEAD
			cp2, runErr2 := runGit([]string{"init"}, projectDir, gitCommandTimeoutSec, "")
			if runErr2 != nil {
				return GitRepoStatus{IsGit: false, Error: gitRunErrorToGitError(project, projectDir, runErr2, "git init", "", false)}
			}
			cp = cp2
			if cp2.ReturnCode == 0 && initialBranch != "" {
				cpSR, runErrSR := runGit([]string{"symbolic-ref", "HEAD", "refs/heads/" + initialBranch},
					projectDir, gitCommandTimeoutSec, "")
				if runErrSR != nil {
					return GitRepoStatus{IsGit: false, Error: gitRunErrorToGitError(project, projectDir, runErrSR,
						"git symbolic-ref HEAD refs/heads/"+initialBranch, "", false)}
				}
				if cpSR.ReturnCode != 0 {
					err := makeRepoError("GIT_COMMAND_FAILED", "git command failed", project, makeErrorOpts{
						command:   "git symbolic-ref HEAD refs/heads/" + initialBranch,
						exitCode:  intPtr(cpSR.ReturnCode),
						stdout:    cpSR.Stdout,
						stderr:    cpSR.Stderr,
						hint:      "Git 初始化成功但设置初始分支失败",
						retryable: true,
					})
					return GitRepoStatus{IsGit: false, Error: err}
				}
			}
		}
	}
	if cp.ReturnCode != 0 {
		if dubious := dubiousOwnershipErrorIfNeeded(project, projectDir, cp); dubious != nil {
			return GitRepoStatus{IsGit: false, Error: dubious}
		}
		err := makeRepoError("GIT_COMMAND_FAILED", "git command failed", project, makeErrorOpts{
			command:   "git init",
			exitCode:  intPtr(cp.ReturnCode),
			stderr:    cp.Stderr,
			hint:      "请检查目录权限或 Git 版本",
			retryable: true,
		})
		return GitRepoStatus{IsGit: false, Error: err}
	}
	if project.Git == nil {
		project.Git = map[string]any{}
	}
	project.Git["initialized_by_jiuwenswarm"] = true
	return gitToRepoStatus(project, true)
}

// ResolveGitProject 校验并加载可用于 Git 操作的 code 项目（共享 helper）。
// Python: project_git.py resolve_git_project（:195-225）。
// 返回 (project, errorMessage, errorCode)。
func ResolveGitProject(projectID string, cacheBust bool) (*Project, string, string) {
	if projectID == "" {
		return nil, "project_id is required", "BAD_REQUEST"
	}
	if IsDefaultProjectID(projectID) {
		return nil, "git operations not available for this project", "FORBIDDEN"
	}
	proj := GetProjectByID(projectID, cacheBust)
	if proj == nil {
		return nil, "project not found", "NOT_FOUND"
	}
	if proj.WorkMode != WorkModeCode {
		return nil, "git operations not available for this project", "FORBIDDEN"
	}
	return proj, "", ""
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// makeErrorOpts makeRepoError 可选参数。
type makeErrorOpts struct {
	// command 失败命令
	command string
	// exitCode 退出码
	exitCode *int
	// stdout 标准输出
	stdout string
	// stderr 标准错误
	stderr string
	// hint 用户提示
	hint string
	// retryable 是否可重试
	retryable bool
	// branch 分支上下文
	branch string
	// transient 是否中间状态
	transient bool
}

// envFloat 读取浮点环境变量（非法/不足下限回退默认，下限 0.1）。
// Python: project_git.py _env_float（:31-55）。
func envFloat(name string, defaultValue, minValue float64) float64 {
	raw, ok := os.LookupEnv(name)
	if !ok || strings.TrimSpace(raw) == "" {
		return defaultValue
	}
	value, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil {
		logger.Warn(logComponent).Str("env", name).Str("raw", raw).
			Float64("default", defaultValue).Msg("ProjectGit invalid env float, fallback to default")
		return defaultValue
	}
	if value < minValue {
		logger.Warn(logComponent).Str("env", name).Float64("value", value).
			Float64("min", minValue).Msg("ProjectGit env float below minimum, clamped")
		return minValue
	}
	return value
}

// findGitExecutable 查找 git 可执行文件，找不到返回空串。
// Python: project_git.py _find_git_executable（:250-254）。
func findGitExecutable() string {
	path, err := exec.LookPath("git")
	if err != nil {
		return ""
	}
	return path
}

// isTransientState 检测 merge/rebase/cherry-pick 中间状态。
// Python: project_git.py _is_transient_state（:257-291）。
func isTransientState(projectDir string) (bool, string) {
	dotGit := filepath.Join(projectDir, ".git")
	if _, err := os.Stat(dotGit); err != nil {
		return false, ""
	}
	var gitDir string
	if info, err := os.Stat(dotGit); err == nil && info.IsDir() {
		gitDir = dotGit
	} else {
		content, err := os.ReadFile(dotGit)
		if err != nil {
			return false, ""
		}
		trimmed := strings.TrimSpace(string(content))
		if !strings.HasPrefix(trimmed, "gitdir:") {
			return false, ""
		}
		rel := strings.TrimSpace(strings.TrimPrefix(trimmed, "gitdir:"))
		candidate := rel
		if !filepath.IsAbs(candidate) {
			candidate = filepath.Join(projectDir, candidate)
		}
		if abs, err := filepath.Abs(candidate); err == nil {
			candidate = abs
		}
		gitDir = candidate
	}
	if gitDir == "" {
		return false, ""
	}
	if _, err := os.Stat(gitDir); err != nil {
		return false, ""
	}
	markers := []struct {
		kind   string
		marker string
	}{
		{"merge", "MERGE_HEAD"},
		{"rebase", "rebase-merge"},
		{"rebase", "rebase-apply"},
		{"cherry-pick", "CHERRY_PICK_HEAD"},
		{"revert", "REVERT_HEAD"},
	}
	for _, item := range markers {
		if _, err := os.Stat(filepath.Join(gitDir, item.marker)); err == nil {
			return true, item.kind
		}
	}
	return false, ""
}

// gitCommandEnv 构造 git 子进程环境：清除可能污染仓库定位的 GIT_* 变量，
// 并设置 GIT_TERMINAL_PROMPT=0 与 LC_ALL=C（plan Task 21 基线硬化）。
func gitCommandEnv() []string {
	env := make([]string, 0, len(os.Environ())+2)
	for _, item := range os.Environ() {
		name := item
		if idx := strings.IndexByte(item, '='); idx >= 0 {
			name = item[:idx]
		}
		switch strings.ToUpper(name) {
		case "GIT_TERMINAL_PROMPT", "LC_ALL", "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE",
			"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR":
			continue
		}
		env = append(env, item)
	}
	return append(env, "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
}

// runGit 执行 git 命令（不经 shell）。
// Python: project_git.py _run_git（:294-336）。
func runGit(args []string, cwd string, timeout float64, stdinInput string) (gitCmdResult, error) {
	gitExe := findGitExecutable()
	if gitExe == "" {
		return gitCmdResult{}, errGitExecutableNotFound
	}
	commandStr := "git " + strings.Join(args, " ")
	logger.Debug(logComponent).Str("command", commandStr).Str("cwd", cwd).Msg("ProjectGit run")
	if _, statErr := os.Stat(cwd); statErr != nil {
		return gitCmdResult{}, errGitCwdNotFound
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout*float64(time.Second)))
	defer cancel()
	cmd := exec.CommandContext(ctx, gitExe, args...)
	cmd.Dir = cwd
	cmd.Env = gitCommandEnv()
	if stdinInput != "" {
		cmd.Stdin = strings.NewReader(stdinInput)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return gitCmdResult{Stdout: stdout.String(), Stderr: stderr.String(), ReturnCode: -1}, errGitTimeout
	}
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			return gitCmdResult{Stdout: stdout.String(), Stderr: stderr.String(), ReturnCode: exitErr.ExitCode()}, nil
		}
		if os.IsNotExist(runErr) {
			return gitCmdResult{}, errGitCwdNotFound
		}
		return gitCmdResult{}, runErr
	}
	return gitCmdResult{Stdout: stdout.String(), Stderr: stderr.String(), ReturnCode: 0}, nil
}

// isDubiousOwnershipError 判断 git 命令是否因 safe.directory 检查失败。
// Python: common/git_safe_directory.py is_dubious_ownership_error。
func isDubiousOwnershipError(result gitCmdResult) bool {
	if result.ReturnCode == 0 {
		return false
	}
	output := strings.ToLower(result.Stdout + "\n" + result.Stderr)
	return strings.Contains(output, "detected dubious ownership in repository") ||
		strings.Contains(output, "dubious ownership")
}

// safeDirectoryHint 生成 safe.directory 修复建议。
// Python: common/git_safe_directory.py safe_directory_hint。
func safeDirectoryHint(path string) string {
	safeDir := path
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		safeDir = resolved
	}
	if abs, err := filepath.Abs(safeDir); err == nil {
		safeDir = abs
	}
	return "请在终端执行: git config --global --add safe.directory " + filepath.ToSlash(safeDir)
}

// dubiousOwnershipErrorIfNeeded 若为 dubious ownership 错误则构造结构化错误。
// Python: project_git.py _dubious_ownership_error_if_needed（:339-359）。
func dubiousOwnershipErrorIfNeeded(project *Project, projectDir string, result gitCmdResult) *GitError {
	if !isDubiousOwnershipError(result) {
		return nil
	}
	return makeRepoError("GIT_DUBIOUS_OWNERSHIP", "git repository ownership check failed", project,
		makeErrorOpts{
			command:   "git rev-parse --show-toplevel",
			exitCode:  intPtr(result.ReturnCode),
			stdout:    result.Stdout,
			stderr:    result.Stderr,
			hint:      safeDirectoryHint(projectDir),
			retryable: false,
		})
}

// truncateGitOutput 截断输出到 4000 字符。
// Python: project_git.py _truncate（:362-363）。
func truncateGitOutput(s string) string {
	runes := []rune(s)
	if len(runes) <= gitOutputTruncate {
		return s
	}
	return string(runes[:gitOutputTruncate])
}

// isBranchHeldByWorktree 检测 git stderr 是否表示目标分支被 worktree 占用。
// Python: project_git.py _is_branch_held_by_worktree（:366-371）。
func isBranchHeldByWorktree(stderr string) bool {
	s := strings.ToLower(stderr)
	return strings.Contains(s, "already used by worktree") || strings.Contains(s, "already checked out")
}

// findWorktreesHoldingBranch 返回占用目标分支的 worktree 工作目录路径（不含主仓库）。
// Python: project_git.py _find_worktrees_holding_branch（:374-410）。
func findWorktreesHoldingBranch(repoRoot string, branch string) []string {
	cp, err := runGit([]string{"worktree", "list", "--porcelain"}, repoRoot, gitCommandTimeoutSec, "")
	if err != nil {
		return nil
	}
	if cp.ReturnCode != 0 {
		return nil
	}
	targetRef := "refs/heads/" + branch
	realRoot, resolveErr := filepath.EvalSymlinks(repoRoot)
	if resolveErr != nil {
		realRoot = repoRoot
	}
	if abs, absErr := filepath.Abs(realRoot); absErr == nil {
		realRoot = abs
	}
	var worktrees []string
	wtPath := ""
	hasWT := false
	for _, line := range splitLinesAny(cp.Stdout) {
		if strings.HasPrefix(line, "worktree ") {
			wtPath = strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
			hasWT = true
		} else if strings.HasPrefix(line, "branch ") && hasWT {
			ref := strings.TrimSpace(strings.TrimPrefix(line, "branch "))
			if ref == targetRef {
				realWT, err := filepath.EvalSymlinks(wtPath)
				if err != nil {
					realWT = wtPath
				}
				if abs, err := filepath.Abs(realWT); err == nil {
					realWT = abs
				}
				if realWT != realRoot {
					worktrees = append(worktrees, wtPath)
				}
			}
			wtPath = ""
			hasWT = false
		}
	}
	return worktrees
}

// makeError 构造不带 repo 上下文的 GitError。
// Python: project_git.py _make_error（:413-439）。
func makeError(code, message string, opts makeErrorOpts) *GitError {
	return &GitError{
		Code:      code,
		Message:   message,
		Command:   opts.command,
		ExitCode:  opts.exitCode,
		Stdout:    truncateGitOutput(opts.stdout),
		Stderr:    truncateGitOutput(opts.stderr),
		Hint:      opts.hint,
		Retryable: opts.retryable,
		Repo:      nil,
	}
}

// makeRepoError 构造带完整 repo 上下文的 GitError。
// Python: project_git.py _make_repo_error（:442-474）。
func makeRepoError(code, message string, project *Project, opts makeErrorOpts) *GitError {
	var repoCtx map[string]any
	if project != nil {
		var branch any
		if opts.branch != "" {
			branch = opts.branch
		}
		repoCtx = map[string]any{
			"project_id": project.ProjectID,
			"repo_root":  project.ProjectDir,
			"branch":     branch,
			"transient":  opts.transient,
		}
	}
	return &GitError{
		Code:      code,
		Message:   message,
		Command:   opts.command,
		ExitCode:  opts.exitCode,
		Stdout:    truncateGitOutput(opts.stdout),
		Stderr:    truncateGitOutput(opts.stderr),
		Hint:      opts.hint,
		Retryable: opts.retryable,
		Repo:      repoCtx,
	}
}

// fileNotFoundError 区分 cwd 缺失与 git 可执行文件缺失。
// Python: project_git.py _file_not_found_error（:477-499）。
func fileNotFoundError(project *Project, projectDir string, branch, command string) *GitError {
	if projectDir == "" || !pathExistsDir(projectDir) {
		return makeRepoError("PROJECT_DIR_MISSING", "project directory does not exist", project,
			makeErrorOpts{
				command:   command,
				branch:    branch,
				hint:      "请检查项目目录是否存在或路径是否正确",
				retryable: false,
			})
	}
	return makeRepoError("GIT_NOT_FOUND", "git executable not found", project,
		makeErrorOpts{
			command:   command,
			branch:    branch,
			hint:      "请安装 Git 后调用 project.git.probe 重新探测",
			retryable: true,
		})
}

// gitRunErrorToGitError runGit 错误 → 结构化 GitError。
func gitRunErrorToGitError(project *Project, projectDir string, runErr error, command, branch string, transient bool) *GitError {
	if errors.Is(runErr, errGitTimeout) {
		return makeRepoError("GIT_COMMAND_TIMEOUT", "git command timed out", project,
			makeErrorOpts{command: command, branch: branch, transient: transient, retryable: true})
	}
	if errors.Is(runErr, errGitExecutableNotFound) || errors.Is(runErr, errGitCwdNotFound) {
		return fileNotFoundError(project, projectDir, branch, command)
	}
	return makeRepoError("GIT_COMMAND_FAILED", "git command failed", project,
		makeErrorOpts{command: command, branch: branch, transient: transient, retryable: true})
}

// gitToRepoStatus 读取项目目录的 Git 状态。
// Python: project_git.py _git_to_repo_status（:502-668）。
func gitToRepoStatus(project *Project, persist bool) GitRepoStatus {
	errStatus := func(err *GitError) GitRepoStatus {
		status := GitRepoStatus{IsGit: false, Error: err}
		if persist {
			persistGitSnapshot(project, status)
		}
		return status
	}
	projectDir := project.ProjectDir
	if projectDir == "" || !pathExistsDir(projectDir) {
		return errStatus(makeRepoError("PROJECT_DIR_MISSING", "project directory does not exist", project,
			makeErrorOpts{hint: "请检查项目目录是否存在或路径是否正确", retryable: false}))
	}
	if findGitExecutable() == "" {
		return errStatus(makeRepoError("GIT_NOT_FOUND", "git executable not found", project,
			makeErrorOpts{hint: "请安装 Git 后调用 project.git.probe 重新探测", retryable: true}))
	}
	cp, runErr := runGit([]string{"rev-parse", "--show-toplevel"}, projectDir, gitCommandTimeoutSec, "")
	if runErr != nil {
		if errors.Is(runErr, errGitTimeout) {
			return errStatus(makeRepoError("GIT_COMMAND_TIMEOUT", "git command timed out", project,
				makeErrorOpts{
					command:   "git rev-parse --show-toplevel",
					hint:      "Git 响应过慢,请稍后重试或检查仓库大小",
					retryable: true,
				}))
		}
		return errStatus(gitRunErrorToGitError(project, projectDir, runErr, "git rev-parse --show-toplevel", "", false))
	}
	if cp.ReturnCode != 0 {
		if dubious := dubiousOwnershipErrorIfNeeded(project, projectDir, cp); dubious != nil {
			return errStatus(dubious)
		}
		return errStatus(makeRepoError("NOT_GIT_REPOSITORY", "not a git repository", project,
			makeErrorOpts{
				command:   "git rev-parse --show-toplevel",
				exitCode:  intPtr(cp.ReturnCode),
				stderr:    cp.Stderr,
				hint:      "调用 project.git.init 初始化仓库",
				retryable: false,
			}))
	}
	repoRoot := strings.TrimSpace(cp.Stdout)
	isTransient, _ := isTransientState(projectDir)
	var branch, head, upstream *string
	detached := false
	if cpB, errB := runGit([]string{"symbolic-ref", "--short", "HEAD"}, projectDir, gitCommandTimeoutSec, ""); errB == nil {
		if cpB.ReturnCode == 0 {
			value := strings.TrimSpace(cpB.Stdout)
			branch = &value
		} else {
			detached = true
			if cpD, errD := runGit([]string{"rev-parse", "--short", "HEAD"}, projectDir, gitCommandTimeoutSec, ""); errD == nil && cpD.ReturnCode == 0 {
				value := strings.TrimSpace(cpD.Stdout)
				head = &value
				branchValue := value
				branch = &branchValue
			}
		}
	}
	if branch != nil && *branch != "" && !detached {
		if cpU, errU := runGit([]string{"rev-parse", "--abbrev-ref", *branch + "@{upstream}"}, projectDir, gitCommandTimeoutSec, ""); errU == nil && cpU.ReturnCode == 0 {
			value := strings.TrimSpace(cpU.Stdout)
			upstream = &value
		}
	}
	if head == nil {
		if cpH, errH := runGit([]string{"rev-parse", "--short", "HEAD"}, projectDir, gitCommandTimeoutSec, ""); errH == nil && cpH.ReturnCode == 0 {
			value := strings.TrimSpace(cpH.Stdout)
			head = &value
		}
	}
	staged, unstaged, untracked, conflicted := 0, 0, 0, 0
	isDirty := false
	if cpS, errS := runGit([]string{"status", "--porcelain", "--no-renames"}, projectDir, gitDiffTimeoutSec, ""); errS == nil && cpS.ReturnCode == 0 {
		for _, line := range splitLinesAny(cpS.Stdout) {
			if line == "" {
				continue
			}
			if len(line) < 2 {
				continue
			}
			xy := line[:2]
			switch xy {
			case "DD", "AU", "UD", "UA", "DU", "AA", "UU":
				conflicted++
			default:
				if xy[0] == '?' {
					untracked++
				} else {
					if strings.ContainsRune("AMDRCT", rune(xy[0])) {
						staged++
					}
					if strings.ContainsRune("MDT", rune(xy[1])) {
						unstaged++
					}
				}
			}
		}
		isDirty = staged > 0 || unstaged > 0 || untracked > 0 || conflicted > 0
	}
	var localBranches, remoteBranches []string
	if cpLB, errLB := runGit([]string{"for-each-ref", "--format=%(refname:short)", "refs/heads/"}, projectDir, gitCommandTimeoutSec, ""); errLB == nil && cpLB.ReturnCode == 0 {
		for _, b := range splitLinesAny(cpLB.Stdout) {
			if b != "" {
				localBranches = append(localBranches, b)
			}
		}
	}
	if branch != nil && *branch != "" && !detached && len(localBranches) == 0 {
		localBranches = []string{*branch}
	}
	if cpRB, errRB := runGit([]string{"for-each-ref", "--format=%(refname:short)", "refs/remotes/"}, projectDir, gitCommandTimeoutSec, ""); errRB == nil && cpRB.ReturnCode == 0 {
		for _, b := range splitLinesAny(cpRB.Stdout) {
			if b != "" && !strings.HasSuffix(b, "/HEAD") {
				remoteBranches = append(remoteBranches, b)
			}
		}
	}
	var repoRootPtr *string
	if repoRoot != "" {
		repoRootPtr = &repoRoot
	}
	status := GitRepoStatus{
		IsGit:          true,
		RepoRoot:       repoRootPtr,
		Branch:         branch,
		Head:           head,
		Detached:       detached,
		Transient:      isTransient,
		Upstream:       upstream,
		IsDirty:        isDirty,
		Staged:         staged,
		Unstaged:       unstaged,
		Untracked:      untracked,
		Conflicted:     conflicted,
		LocalBranches:  localBranches,
		RemoteBranches: remoteBranches,
		Error:          nil,
	}
	if persist {
		persistGitSnapshot(project, status)
	}
	return status
}

// persistGitSnapshot 将 GitRepoStatus 写回 Project.git 子对象并持久化。
// Python: project_git.py _persist_git_snapshot（:671-713）。
func persistGitSnapshot(project *Project, status GitRepoStatus) {
	initialized := false
	if project.Git != nil {
		if v, ok := project.Git["initialized_by_jiuwenswarm"].(bool); ok {
			initialized = v
		}
	}
	detectedAt := gitDetectedAtOrNow(project)
	var snapshot map[string]any
	if status.Error != nil {
		snapshot = map[string]any{
			"enabled":                    false,
			"repo_root":                  gitStringOrEmpty(status.RepoRoot),
			"initialized_by_jiuwenswarm": initialized,
			"detected_at":                detectedAt,
			"branch":                     gitStringOrEmpty(status.Branch),
			"status":                     mapStatusString(status),
			"error":                      status.Error.Message,
			"error_code":                 status.Error.Code,
			"hint":                       status.Error.Hint,
			"is_dirty":                   status.IsDirty,
		}
	} else {
		statusText := "ready"
		if status.Transient {
			statusText = "transient"
		}
		snapshot = map[string]any{
			"enabled":                    true,
			"repo_root":                  gitStringOrEmpty(status.RepoRoot),
			"initialized_by_jiuwenswarm": initialized,
			"detected_at":                detectedAt,
			"branch":                     gitStringOrEmpty(status.Branch),
			"status":                     statusText,
			"error":                      "",
			"error_code":                 "",
			"hint":                       "",
			"is_dirty":                   status.IsDirty,
		}
	}
	project.Git = snapshot
	if _, err := SaveProject(*project); err != nil {
		logger.Warn(logComponent).Str("project_id", project.ProjectID).Err(err).
			Msg("ProjectGit failed to persist git snapshot")
	}
}

// persistProbeResult 将 GitProbeResult 写回 Project.git 子对象并持久化。
// Python: project_git.py _persist_probe_result（:716-744）。
func persistProbeResult(project *Project, result GitProbeResult) {
	detectedAt := gitDetectedAtOrNow(project)
	isDirty := false
	if project.Git != nil {
		if v, ok := project.Git["is_dirty"].(bool); ok {
			isDirty = v
		}
	}
	errorMessage := ""
	errorCode := ""
	hint := ""
	if result.Error != nil {
		errorMessage = result.Error.Message
		errorCode = result.Error.Code
		hint = result.Error.Hint
	}
	snapshot := map[string]any{
		"enabled":                    result.Status == "ready" || result.Status == "transient",
		"repo_root":                  gitStringOrEmpty(result.RepoRoot),
		"initialized_by_jiuwenswarm": result.InitializedByJiuwenswarm,
		"detected_at":                detectedAt,
		"branch":                     gitStringOrEmpty(result.Branch),
		"status":                     result.Status,
		"error":                      errorMessage,
		"error_code":                 errorCode,
		"hint":                       hint,
		"is_dirty":                   isDirty,
	}
	project.Git = snapshot
	if _, err := SaveProject(*project); err != nil {
		logger.Warn(logComponent).Str("project_id", project.ProjectID).Err(err).
			Msg("ProjectGit failed to persist probe result")
	}
}

// mapStatusString 从 GitRepoStatus 推断 Project.git.status 字符串。
// Python: project_git.py _map_status_string（:747-777）。
func mapStatusString(status GitRepoStatus) string {
	if status.Error == nil {
		if status.Transient {
			return "transient"
		}
		return "ready"
	}
	switch status.Error.Code {
	case "NOT_GIT_REPOSITORY":
		return "not_git"
	case "GIT_NOT_FOUND":
		return "git_missing"
	case "GIT_DUBIOUS_OWNERSHIP":
		return "dubious_ownership"
	default:
		return "error"
	}
}

// validateBranchName 校验并规范化分支名；失败返回 GitOperationError(BRANCH_INVALID)。
// Python: project_git.py _validate_branch_name（:779-842）。
func validateBranchName(branch string, project *Project) (string, *GitOperationError) {
	if branch == "" || strings.TrimSpace(branch) == "" {
		return "", &GitOperationError{GitError: makeRepoError("BRANCH_INVALID", "invalid branch name", project,
			makeErrorOpts{hint: "分支名不能为空", retryable: false})}
	}
	projectDir := project.ProjectDir
	if projectDir == "" || !pathExistsDir(projectDir) {
		return "", &GitOperationError{GitError: makeRepoError("PROJECT_DIR_MISSING", "project directory does not exist", project,
			makeErrorOpts{hint: "请检查项目目录是否存在或路径是否正确", retryable: false})}
	}
	cp, runErr := runGit([]string{"check-ref-format", "--branch", branch}, projectDir, gitCommandTimeoutSec, "")
	if runErr != nil {
		return "", &GitOperationError{GitError: gitRunErrorToGitError(project, projectDir, runErr,
			"git check-ref-format --branch", "", false)}
	}
	if cp.ReturnCode != 0 {
		return "", &GitOperationError{GitError: makeRepoError("BRANCH_INVALID", "invalid branch name", project,
			makeErrorOpts{
				command:   "git check-ref-format --branch",
				exitCode:  intPtr(cp.ReturnCode),
				stderr:    cp.Stderr,
				hint:      "请使用合法的 Git 分支名",
				retryable: false,
			})}
	}
	normalized := strings.TrimSpace(cp.Stdout)
	if normalized == "" {
		return branch, nil
	}
	return normalized, nil
}

// probeOnProjectCreate ensureOnProjectCreate 的纯探测逻辑（不持久化）。
// Python: project_git.py _probe_on_project_create（:884-952）。
func (s *ProjectGitService) probeOnProjectCreate(project *Project) GitProbeResult {
	if project.WorkMode != WorkModeCode {
		return GitProbeResult{Status: "disabled"}
	}
	projectDir := project.ProjectDir
	if projectDir == "" || !pathExistsDir(projectDir) {
		err := makeRepoError("PROJECT_DIR_MISSING", "project directory does not exist", project,
			makeErrorOpts{hint: "请检查项目目录", retryable: false})
		return GitProbeResult{Status: "error", Error: err}
	}
	if findGitExecutable() == "" {
		err := makeRepoError("GIT_NOT_FOUND", "git executable not found", project,
			makeErrorOpts{hint: "请安装 Git", retryable: true})
		return GitProbeResult{Status: "git_missing", Error: err}
	}
	cp, runErr := runGit([]string{"rev-parse", "--show-toplevel"}, projectDir, gitCommandTimeoutSec, "")
	if runErr != nil {
		gitErr := gitRunErrorToGitError(project, projectDir, runErr, "git rev-parse --show-toplevel", "", false)
		if gitErr.Code == "GIT_NOT_FOUND" {
			return GitProbeResult{Status: "git_missing", Error: gitErr}
		}
		return GitProbeResult{Status: "error", Error: gitErr}
	}
	if cp.ReturnCode == 0 {
		isTransient, _ := isTransientState(projectDir)
		root := strings.TrimSpace(cp.Stdout)
		rootPtr := &root
		if isTransient {
			return GitProbeResult{Status: "transient", RepoRoot: rootPtr}
		}
		branch := s.readBranch(projectDir)
		return GitProbeResult{Status: "ready", RepoRoot: rootPtr, Branch: branch}
	}
	if dubious := dubiousOwnershipErrorIfNeeded(project, projectDir, cp); dubious != nil {
		return GitProbeResult{Status: "error", Error: dubious}
	}
	entries, readErr := os.ReadDir(projectDir)
	if readErr != nil {
		entries = nil
	}
	hasNonGit := false
	for _, entry := range entries {
		if entry.Name() != ".git" {
			hasNonGit = true
			break
		}
	}
	if !hasNonGit {
		initResult := s.Init(project, "main")
		if initResult.Error == nil {
			return GitProbeResult{
				Status:                   "ready",
				RepoRoot:                 initResult.RepoRoot,
				Branch:                   initResult.Branch,
				InitializedByJiuwenswarm: true,
			}
		}
		return GitProbeResult{Status: "error", RepoRoot: initResult.RepoRoot, Error: initResult.Error}
	}
	return GitProbeResult{Status: "not_git"}
}

// readBranch 读取当前分支名。
// Python: project_git.py _read_branch（:1548-1557）。
func (s *ProjectGitService) readBranch(projectDir string) *string {
	cp, err := runGit([]string{"symbolic-ref", "--short", "HEAD"}, projectDir, gitCommandTimeoutSec, "")
	if err != nil || cp.ReturnCode != 0 {
		return nil
	}
	value := strings.TrimSpace(cp.Stdout)
	if value == "" {
		return nil
	}
	return &value
}

// gitStringOrEmpty 指针字符串 → string（nil 视为空串，对齐 Python `or ""`）。
func gitStringOrEmpty(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

// gitDetectedAtOrNow 读取已有 detected_at，假值（nil/0/""）回退当前时间。
// Python: `project.git.get("detected_at") or time.time()`。
func gitDetectedAtOrNow(project *Project) any {
	if project.Git != nil {
		if v, ok := project.Git["detected_at"]; ok && pyTruthyAny(v) {
			return v
		}
	}
	return projectNow()
}

// pyTruthyAny Python 真值判定（仅用于 detected_at 等标量）。
func pyTruthyAny(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case float64:
		return t != 0
	case int:
		return t != 0
	case int64:
		return t != 0
	default:
		return true
	}
}

// nullableStringValue 指针字符串 → any（nil 保持 nil）。
func nullableStringValue(v *string) any {
	if v == nil {
		return nil
	}
	return *v
}

// intPtr int → *int。
func intPtr(v int) *int {
	return &v
}

// pathExistsDir 判断目录是否存在。
func pathExistsDir(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
