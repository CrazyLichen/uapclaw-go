package worktree

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// ──────────────────────────── 结构体 ────────────────────────────

// GitError Git 命令执行错误。
// Python: GitError(Exception)
type GitError struct {
	// Command 失败的命令
	Command string
	// ReturnCode 退出码
	ReturnCode int
	// Stderr 标准错误输出
	Stderr string
}

// GitResult Git 命令执行结果。
// Python: GitResult(frozen dataclass)
type GitResult struct {
	// ReturnCode 退出码
	ReturnCode int
	// Stdout 标准输出
	Stdout string
	// Stderr 标准错误
	Stderr string
}

// ──────────────────────────── 全局变量 ────────────────────────────

// OK 检查 GitResult 是否成功。
func (r GitResult) OK() bool { return r.ReturnCode == 0 }

// Error 返回 GitError 的错误描述。
func (e *GitError) Error() string {
	return fmt.Sprintf("git %s 失败 (rc=%d): %s", e.Command, e.ReturnCode, e.Stderr)
}

// ──────────────────────────── 导出函数 ────────────────────────────
// FindCanonicalGitRoot 返回规范 git 仓库根；无仓库返回空串。
// Python: git.py find_canonical_git_root(cwd) (:228)
func FindCanonicalGitRoot(ctx context.Context, cwd string) (string, error) {
	return findCanonicalGitRoot(ctx, cwd)
}

// RevParse 解析 ref/SHA 到提交 SHA；失败返回空串。
// Python: git.py rev_parse(ref, cwd) (:161)
func RevParse(ctx context.Context, ref, cwd string) (string, error) {
	return revParse(ctx, ref, cwd)
}

// IsRefAncestor 判断祖先关系；nil 表示无法验证。
// Python: git.py is_ref_ancestor(ancestor_ref, descendant_ref, cwd) (:445)
func IsRefAncestor(ctx context.Context, ancestorRef, descendantRef, cwd string) *bool {
	return isRefAncestor(ctx, ancestorRef, descendantRef, cwd)
}

// MergeBase 返回两 ref 的公共祖先 SHA；无法判定返回空串。
// Python: git.py merge_base(first_ref, second_ref, cwd) (:473)
func MergeBase(ctx context.Context, firstRef, secondRef, cwd string) string {
	return mergeBase(ctx, firstRef, secondRef, cwd)
}

// StatusPorcelain 返回 git status --porcelain 行列表。
// Python: git.py status_porcelain(cwd) (:404)
func StatusPorcelain(ctx context.Context, cwd string) ([]string, error) {
	return statusPorcelain(ctx, cwd)
}

// GetDefaultBranch 返回仓库默认分支名（main/master/develop 探测）。
// Python: git.py get_default_branch(cwd) (:127)
func GetDefaultBranch(ctx context.Context, cwd string) string {
	return getDefaultBranch(ctx, cwd)
}

// FetchRef 从 origin 拉取指定分支；成功返回 true。
// Python: git.py fetch_ref(repo_root, ref) (:339)
func FetchRef(ctx context.Context, repoRoot, ref string) bool {
	return fetchRef(ctx, repoRoot, ref)
}

// RunGit 执行 git 命令并返回结构化结果。
// Python: git.py _run_git(args, cwd=..., check=...) 的非 check 面（check 语义由
// 调用方判定 GitResult.OK()，Python worktree_remote.py:222-226 同款）。
func RunGit(ctx context.Context, args []string, cwd string) GitResult {
	return runGit(ctx, args, cwd)
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// findGitRoot 查找 git 仓库根目录。
// Python: find_git_root(cwd)
func findGitRoot(ctx context.Context, cwd string) (string, error) {
	r := runGit(ctx, []string{"rev-parse", "--show-toplevel"}, cwd)
	if !r.OK() {
		return "", fmt.Errorf("不在 git 仓库中: %s", r.Stderr)
	}
	return r.Stdout, nil
}

// findCanonicalGitRoot 从 worktree 中查找主仓库根目录。
// Python: find_canonical_git_root(cwd)
//
// 如果 cwd 在 worktree 内，返回父仓库根目录。
func findCanonicalGitRoot(ctx context.Context, cwd string) (string, error) {
	// 先尝试通过 resolveGitDir 获取 .git 目录
	gitDir, err := resolveGitDir(ctx, cwd)
	if err != nil || gitDir == "" {
		// 降级为 findGitRoot
		return findGitRoot(ctx, cwd)
	}

	// 检查是否为 worktree（有 commondir 文件）
	commondirPath := filepath.Join(gitDir, "commondir")
	if info, err := os.Stat(commondirPath); err == nil && !info.IsDir() {
		data, err := os.ReadFile(commondirPath)
		if err != nil {
			return findGitRoot(ctx, cwd)
		}
		common := strings.TrimSpace(string(data))
		commonAbs := filepath.Clean(filepath.Join(gitDir, common))
		// commondir 指向共享 .git 目录
		if filepath.Base(commonAbs) == ".git" {
			return filepath.Dir(commonAbs), nil
		}
		return commonAbs, nil
	}

	// 普通仓库：gitDir 是 <root>/.git
	return findGitRoot(ctx, cwd)
}

// getCurrentBranch 获取当前分支名。
// Python: get_current_branch(cwd)
func getCurrentBranch(ctx context.Context, cwd string) (string, error) {
	r := runGit(ctx, []string{"rev-parse", "--abbrev-ref", "HEAD"}, cwd)
	if !r.OK() || r.Stdout == "HEAD" {
		return "", fmt.Errorf("HEAD 处于分离状态或不在仓库中")
	}
	return r.Stdout, nil
}

// getDefaultBranch 检测默认分支（main/master）。
// Python: get_default_branch(cwd)
//
// 尝试 symbolic-ref（需 rev_parse 验证），然后回退探测常见名称，最终回退 "main"。
func getDefaultBranch(ctx context.Context, cwd string) string {
	r := runGit(ctx, []string{"symbolic-ref", "refs/remotes/origin/HEAD", "--short"}, cwd)
	if r.OK() && revParseOK(ctx, r.Stdout+"^{commit}", cwd) {
		// "origin/main" → "main"，去掉远程前缀（Python: split("/", 1)[-1]）
		parts := strings.SplitN(r.Stdout, "/", 2)
		return parts[len(parts)-1]
	}
	// 回退：尝试常见名称（Python: ("main", "master", "develop", current)）
	candidates := []string{"main", "master", "develop"}
	if current, err := getCurrentBranch(ctx, cwd); err == nil && current != "" {
		candidates = append(candidates, current)
	}
	seen := map[string]bool{}
	for _, name := range candidates {
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		check := runGit(ctx, []string{"rev-parse", "--verify", "refs/remotes/origin/" + name + "^{commit}"}, cwd)
		if check.OK() {
			return name
		}
	}
	return "main"
}

// revParseOK 解析 ref 是否成功（Python rev_parse 返回非空）。
func revParseOK(ctx context.Context, ref, cwd string) bool {
	_, err := revParse(ctx, ref, cwd)
	return err == nil
}

// revParse 解析 ref 到 SHA。
// Python: rev_parse(ref, cwd)
func revParse(ctx context.Context, ref, cwd string) (string, error) {
	r := runGit(ctx, []string{"rev-parse", ref}, cwd)
	if !r.OK() {
		return "", fmt.Errorf("rev-parse %s 失败: %s", ref, r.Stderr)
	}
	return r.Stdout, nil
}

// worktreeAdd 创建新 git worktree。
// Python: worktree_add(repo_root, worktree_path, branch_name, base_ref, *, no_checkout=False)
func worktreeAdd(ctx context.Context, repoRoot, wtPath, branch, baseRef string, noCheckout bool) error {
	args := []string{"worktree", "add"}
	if noCheckout {
		args = append(args, "--no-checkout")
	}
	args = append(args, "-B", branch, wtPath, baseRef)
	r := runGit(ctx, args, repoRoot)
	if !r.OK() {
		return &GitError{Command: "worktree add", ReturnCode: r.ReturnCode, Stderr: r.Stderr}
	}
	return nil
}

// worktreeRemove 删除 git worktree。
// Python: worktree_remove(worktree_path, *, repo_root, force=False)
func worktreeRemove(ctx context.Context, wtPath, repoRoot string, force bool) bool {
	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, wtPath)
	r := runGit(ctx, args, repoRoot)
	return r.OK()
}

// worktreePrune 清理过期的 worktree 引用。
// Python: worktree_prune(repo_root)
func worktreePrune(ctx context.Context, repoRoot string) error {
	runGit(ctx, []string{"worktree", "prune"}, repoRoot)
	return nil
}

// branchDelete 删除本地 git 分支。force=false 用 -d（安全删除），true 用 -D。
// Python: branch_delete(branch, repo_root, *, force=False)
func branchDelete(ctx context.Context, branch, repoRoot string, force ...bool) bool {
	flag := "-d"
	if len(force) > 0 && force[0] {
		flag = "-D"
	}
	r := runGit(ctx, []string{"branch", flag, branch}, repoRoot)
	return r.OK()
}

// fetchRef 从远程获取指定 ref。
// Python: fetch_ref(repo_root, ref, *, remote="origin")
func fetchRef(ctx context.Context, repoRoot, ref string, remote ...string) bool {
	remoteName := "origin"
	if len(remote) > 0 && remote[0] != "" {
		remoteName = remote[0]
	}
	r := runGit(ctx, []string{"fetch", remoteName, ref}, repoRoot)
	return r.OK()
}

// sparseCheckoutSet 配置稀疏检出（cone 模式）。
// Python: sparse_checkout_set(worktree_path, paths)
func sparseCheckoutSet(ctx context.Context, wtPath string, paths []string) error {
	args := []string{"sparse-checkout", "set", "--cone", "--"}
	args = append(args, paths...)
	r := runGit(ctx, args, wtPath)
	if !r.OK() {
		return &GitError{Command: "sparse-checkout set", ReturnCode: r.ReturnCode, Stderr: r.Stderr}
	}
	// 执行 checkout HEAD
	checkout := runGit(ctx, []string{"checkout", "HEAD"}, wtPath)
	if !checkout.OK() {
		return &GitError{Command: "checkout HEAD", ReturnCode: checkout.ReturnCode, Stderr: checkout.Stderr}
	}
	return nil
}

// statusPorcelain 获取未提交变更文件列表。
// Python: status_porcelain(cwd)
//
// 失败返回空列表（不报错）；成功时逐行保留 git porcelain 原始行（只过滤空行），
// 不能 TrimSpace 整行，否则会吃掉状态码的前导空格。
func statusPorcelain(ctx context.Context, cwd string) ([]string, error) {
	r := runGit(ctx, []string{"status", "--porcelain"}, cwd)
	if !r.OK() {
		return nil, nil
	}
	var result []string
	for _, line := range strings.Split(r.Stdout, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		result = append(result, line)
	}
	return result, nil
}

// countCommitsSince 计算 base_commit 以来的提交数。
// Python: count_commits_since(base_commit, cwd)
//
// 返回 nil 表示无法确定（fail-closed）。
func countCommitsSince(ctx context.Context, baseCommit, cwd string) *int {
	r := runGit(ctx, []string{"rev-list", "--count", baseCommit + "..HEAD"}, cwd)
	if !r.OK() {
		return nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(r.Stdout))
	if err != nil {
		return nil
	}
	return &n
}

// hasUnpushedCommits 检查是否有未推送的提交。
// Python: has_unpushed_commits(cwd)
//
// 返回 nil 表示检查失败（fail-closed：调用方应视为有变更）。
func hasUnpushedCommits(ctx context.Context, cwd string) *bool {
	r := runGit(ctx, []string{"rev-list", "--max-count=1", "HEAD", "--not", "--remotes"}, cwd)
	if !r.OK() {
		return nil
	}
	result := len(strings.TrimSpace(r.Stdout)) > 0
	return &result
}

// readWorktreeHeadSHA 快速路径：不调 git 子进程，直接读 HEAD SHA。
// Python: read_worktree_head_sha(worktree_path)
//
// 读取 .git 文件 → gitdir → HEAD → resolve ref。~0.5ms vs ~15ms for git rev-parse HEAD。
func readWorktreeHeadSHA(wtPath string) (string, error) {
	gitFile := filepath.Join(wtPath, ".git")
	data, err := os.ReadFile(gitFile)
	if err != nil {
		return "", err
	}
	content := strings.TrimSpace(string(data))
	if !strings.HasPrefix(content, "gitdir:") {
		return "", fmt.Errorf("无效的 .git 文件格式: %s", wtPath)
	}

	gitDir, err := resolveGitDirFile(wtPath, strings.TrimSpace(strings.TrimPrefix(content, "gitdir:")))
	if err != nil {
		return "", err
	}
	headFile := filepath.Join(gitDir, "HEAD")
	headData, err := os.ReadFile(headFile)
	if err != nil {
		return "", err
	}
	head := strings.TrimSpace(string(headData))

	// Detached HEAD：直接是 SHA
	if !strings.HasPrefix(head, "ref:") {
		if len(head) == 40 {
			return head, nil
		}
		return "", fmt.Errorf("无效的 HEAD SHA 长度: %s", headFile)
	}

	// 分支引用：解析到 SHA
	refPath := strings.TrimSpace(strings.TrimPrefix(head, "ref:"))

	// 先尝试 worktree 本地 refs
	fullRef := filepath.Join(gitDir, refPath)
	if sha, err := os.ReadFile(fullRef); err == nil {
		return strings.TrimSpace(string(sha)), nil
	}

	// 从 commondir 解析
	commondirFile := filepath.Join(gitDir, "commondir")
	commonData, err := os.ReadFile(commondirFile)
	if err != nil {
		return "", err
	}
	common := strings.TrimSpace(string(commonData))
	commonAbs, err := resolveCommonDir(gitDir, common)
	if err != nil {
		return "", err
	}
	fullRef = filepath.Join(commonAbs, refPath)
	sha, err := os.ReadFile(fullRef)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(sha)), nil
}

// runGit 核心 Git 命令执行器。
// Python: _run_git(args, *, cwd, check)
//
// 使用 os/exec.CommandContext（超时/取消由调用方 ctx 控制），设置 GIT_TERMINAL_PROMPT=0。
func runGit(ctx context.Context, args []string, cwd string) GitResult {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = cwd
	cmd.Env = gitEnv()
	cmd.Stdin = nil

	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	returnCode := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			returnCode = exitErr.ExitCode()
		} else {
			returnCode = -1
		}
	}

	return GitResult{
		ReturnCode: returnCode,
		Stdout:     strings.TrimSpace(stdout.String()),
		Stderr:     strings.TrimSpace(stderr.String()),
	}
}

// GitEnv 构建抑制交互式提示的环境变量（供跨包 git 子进程复用）。
func GitEnv() []string {
	return gitEnv()
}

// gitEnv 构建抑制交互式提示的环境变量。
// Python: _git_env() — dict 会覆盖同名 key，Go 用 append 会追加重复 key，
// 因此先移除已有的 GIT_ASKPASS 条目再追加，确保宿主环境的值被覆盖
func gitEnv() []string {
	env := os.Environ()
	// 先移除已有的 GIT_ASKPASS，避免 append 后出现重复 key
	filtered := make([]string, 0, len(env)+2)
	for _, e := range env {
		if !strings.HasPrefix(e, "GIT_ASKPASS=") {
			filtered = append(filtered, e)
		}
	}
	filtered = append(filtered, "GIT_TERMINAL_PROMPT=0")
	filtered = append(filtered, "GIT_ASKPASS=")
	return filtered
}

// resolveGitDir 获取 .git 目录路径（worktree 也适用）。
// Python: resolve_git_dir(cwd)
func resolveGitDir(ctx context.Context, cwd string) (string, error) {
	r := runGit(ctx, []string{"rev-parse", "--git-dir"}, cwd)
	if !r.OK() {
		return "", fmt.Errorf("不在 git 仓库中")
	}
	gitDir := r.Stdout
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(cwd, gitDir)
	}
	return filepath.Clean(gitDir), nil
}

// resolveGitDirFile 解析 .git 文件里的 gitdir 内容，并校验它确实是 git 工作树目录。
//
// gitdir 可以是相对路径（旧版 git 或手工创建）也可以是绝对路径——实测
// git 2.x 的 `git worktree add` 写入的是绝对路径。因此不能限定"必须落在
// worktree 目录内"：那会让所有真实 worktree 读取失败。
//
// 判据改为工作树的必然特征：目标必须是目录，且同时存在 HEAD 与 commondir。
// 被篡改成 /etc 之类路径时这两个文件不会同时出现，读不到伪 SHA。
//
// Python: read_worktree_head_sha 直接 open(path) 拼接，无此防御
func resolveGitDirFile(wtPath, raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("无效的 .git 文件格式: gitdir 为空 (%s)", wtPath)
	}
	gitDir := raw
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(wtPath, gitDir)
	}
	gitDir = filepath.Clean(gitDir)

	info, err := os.Stat(gitDir)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("无效的 gitdir: %s", gitDir)
	}
	for _, name := range []string{"HEAD", "commondir"} {
		if _, statErr := os.Stat(filepath.Join(gitDir, name)); statErr != nil {
			return "", fmt.Errorf("无效的 gitdir %s: 缺少 %s", gitDir, name)
		}
	}
	return gitDir, nil
}

// resolveCommonDir 解析 commondir 内容。
//
// commondir 相对 gitDir 解析，真实值形如 "../.."（指向主仓库 .git），
// 向上跳是合法且必要的；只要求解析结果是一个目录。
func resolveCommonDir(gitDir, raw string) (string, error) {
	if raw == "" {
		return gitDir, nil
	}
	common := raw
	if !filepath.IsAbs(common) {
		common = filepath.Join(gitDir, common)
	}
	common = filepath.Clean(common)

	info, err := os.Stat(common)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("无效的 commondir: %s", common)
	}
	return common, nil
}

// createEmptyInitialCommit 创建空初始提交且不触碰索引。
// Python: git.py create_empty_initial_commit(cwd) (:175-203)
//
// `git commit --allow-empty` 会把未出生仓库里已暂存的用户文件一并提交；
// 改用 plumbing 命令，worktree 初始化不吞用户的待提交改动。
//
// 返回创建的提交 SHA；git 失败返回 GitError。
func createEmptyInitialCommit(ctx context.Context, cwd string) (string, error) {
	tree := runGit(ctx, []string{"mktree"}, cwd)
	if !tree.OK() {
		return "", &GitError{Command: "mktree", ReturnCode: tree.ReturnCode, Stderr: tree.Stderr}
	}
	commit := runGit(ctx, []string{
		"-c", "user.name=OpenJiuwen",
		"-c", "user.email=openjiuwen@example.invalid",
		"commit-tree", tree.Stdout,
		"-m", "chore: initialize repository for worktrees",
	}, cwd)
	if !commit.OK() {
		return "", &GitError{Command: "commit-tree", ReturnCode: commit.ReturnCode, Stderr: commit.Stderr}
	}
	update := runGit(ctx, []string{"update-ref", "HEAD", commit.Stdout}, cwd)
	if !update.OK() {
		return "", &GitError{Command: "update-ref", ReturnCode: update.ReturnCode, Stderr: update.Stderr}
	}
	return commit.Stdout, nil
}

// setLongpaths 在 repo_root 上设置 core.longpaths 以绕过 Windows MAX_PATH。
// Python: git.py set_longpaths(repo_root, *, enabled) (:380-398)
//
// git worktree add 会把源仓库内容检出到新 worktree；Windows 上超过 260 字符
// 的路径检出失败 rc=128——深层嵌套仓库的主要失败形态。core.longpaths=true
// 使 git 使用扩展长度 Windows 路径前缀绕过 Win32 限制，不改变源仓库目录结构。
//
// config 写失败（如 bare 仓库、只读 .git）返回 GitError。
func setLongpaths(ctx context.Context, repoRoot string, enabled bool) error {
	value := "true"
	if !enabled {
		value = "false"
	}
	r := runGit(ctx, []string{"config", "core.longpaths", value}, repoRoot)
	if !r.OK() {
		return &GitError{Command: "git config core.longpaths", ReturnCode: r.ReturnCode, Stderr: r.Stderr}
	}
	return nil
}

// isRefAncestor 返回一个 ref 是否可达自另一个 ref。
// Python: git.py is_ref_ancestor(ancestor_ref, descendant_ref, cwd) (:445-471)
//
// 返回值三态：true=祖先关系成立；false=两 ref 有效但无该关系；
// nil=git 无法验证（如 ref 不存在）。
func isRefAncestor(ctx context.Context, ancestorRef, descendantRef, cwd string) *bool {
	r := runGit(ctx, []string{"merge-base", "--is-ancestor", ancestorRef, descendantRef}, cwd)
	if r.ReturnCode == 0 {
		t := true
		return &t
	}
	if r.ReturnCode == 1 {
		f := false
		return &f
	}
	return nil
}

// mergeBase 返回两个 ref 的最佳公共祖先 SHA；git 无法判定时返回空串。
// Python: git.py merge_base(first_ref, second_ref, cwd) (:473-493)
func mergeBase(ctx context.Context, firstRef, secondRef, cwd string) string {
	r := runGit(ctx, []string{"merge-base", firstRef, secondRef}, cwd)
	if r.OK() && r.Stdout != "" {
		return r.Stdout
	}
	return ""
}
