package session

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestProjectGit_EnsureOnProjectCreate_空目录初始化 验证 code 模式空目录探测会
// git init -b main 并持久化 ready + initialized_by_jiuwenswarm。
func TestProjectGit_EnsureOnProjectCreate_空目录初始化(t *testing.T) {
	root := newProjectStoreTestEnv(t)
	dir := filepath.Join(root, "empty-code")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	proj, _, err := CreateProjectChecked("空目录代码", dir, WorkModeCode)
	if err != nil {
		t.Fatal(err)
	}
	result := GetProjectGitService().EnsureOnProjectCreate(&proj)
	if result.Status != "ready" {
		t.Fatalf("status = %q, want ready (error=%+v)", result.Status, result.Error)
	}
	if !result.InitializedByJiuwenswarm {
		t.Fatalf("initialized_by_jiuwenswarm = false, want true")
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		t.Fatalf(".git 目录未生成: %v", err)
	}
	// 持久化快照可经 cache_bust 读回。
	refreshed := GetProjectByID(proj.ProjectID, true)
	if refreshed == nil || refreshed.Git == nil {
		t.Fatalf("projects.json 缺少 git 快照: %+v", refreshed)
	}
	if got := refreshed.Git["status"]; got != "ready" {
		t.Fatalf("git.status = %v, want ready", got)
	}
	if got, _ := refreshed.Git["initialized_by_jiuwenswarm"].(bool); !got {
		t.Fatalf("git.initialized_by_jiuwenswarm = %v, want true", refreshed.Git["initialized_by_jiuwenswarm"])
	}
	if got := refreshed.Git["repo_root"]; got != dir {
		t.Fatalf("git.repo_root = %v, want %s", got, dir)
	}
	if got := refreshed.Git["branch"]; got != "main" {
		t.Fatalf("git.branch = %v, want main", got)
	}
	if got, _ := refreshed.Git["enabled"].(bool); !got {
		t.Fatalf("git.enabled = %v, want true", refreshed.Git["enabled"])
	}
}

// TestProjectGit_EnsureOnProjectCreate_非空非仓库 验证非空非仓库目录不 init，
// 不触碰已有文件，快照标 not_git。
func TestProjectGit_EnsureOnProjectCreate_非空非仓库(t *testing.T) {
	root := newProjectStoreTestEnv(t)
	dir := filepath.Join(root, "non-empty")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(dir, "hello.txt")
	if err := os.WriteFile(keep, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	proj, _, err := CreateProjectChecked("非仓库代码", dir, WorkModeCode)
	if err != nil {
		t.Fatal(err)
	}
	result := GetProjectGitService().EnsureOnProjectCreate(&proj)
	if result.Status != "not_git" {
		t.Fatalf("status = %q, want not_git (error=%+v)", result.Status, result.Error)
	}
	if result.InitializedByJiuwenswarm {
		t.Fatalf("非空非仓库不应标记 initialized_by_jiuwenswarm")
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		t.Fatalf("非空非仓库不应创建 .git")
	}
	data, err := os.ReadFile(keep)
	if err != nil || string(data) != "keep" {
		t.Fatalf("已有文件被触碰: data=%q err=%v", string(data), err)
	}
	refreshed := GetProjectByID(proj.ProjectID, true)
	if refreshed == nil || refreshed.Git == nil {
		t.Fatalf("缺少 git 快照: %+v", refreshed)
	}
	if got := refreshed.Git["status"]; got != "not_git" {
		t.Fatalf("git.status = %v, want not_git", got)
	}
	if got, _ := refreshed.Git["enabled"].(bool); got {
		t.Fatalf("git.enabled = %v, want false", refreshed.Git["enabled"])
	}
}

// TestProjectGit_EnsureOnProjectCreate_work模式不探测 验证 work 模式返回 disabled
// 且不持久化 git 快照。
func TestProjectGit_EnsureOnProjectCreate_work模式不探测(t *testing.T) {
	root := newProjectStoreTestEnv(t)
	dir := filepath.Join(root, "work-dir")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	proj, _, err := CreateProjectChecked("工作模式", dir, WorkModeWeb)
	if err != nil {
		t.Fatal(err)
	}
	result := GetProjectGitService().EnsureOnProjectCreate(&proj)
	if result.Status != "disabled" {
		t.Fatalf("status = %q, want disabled", result.Status)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		t.Fatalf("work 模式不应初始化 .git")
	}
	refreshed := GetProjectByID(proj.ProjectID, true)
	if refreshed != nil && len(refreshed.Git) > 0 {
		t.Fatalf("work 模式不应落盘 git 快照: %+v", refreshed.Git)
	}
}

// TestProjectGit_EnsureOnProjectCreate_git缺失降级 验证 PATH 无 git 时返回
// git_missing 并持久化错误快照。
func TestProjectGit_EnsureOnProjectCreate_git缺失降级(t *testing.T) {
	root := newProjectStoreTestEnv(t)
	dir := filepath.Join(root, "no-git")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	proj, _, err := CreateProjectChecked("无Git环境", dir, WorkModeCode)
	if err != nil {
		t.Fatal(err)
	}
	emptyPath := t.TempDir()
	t.Setenv("PATH", emptyPath)
	result := GetProjectGitService().EnsureOnProjectCreate(&proj)
	if result.Status != "git_missing" {
		t.Fatalf("status = %q, want git_missing", result.Status)
	}
	if result.Error == nil || result.Error.Code != "GIT_NOT_FOUND" {
		t.Fatalf("error = %+v, want code GIT_NOT_FOUND", result.Error)
	}
	refreshed := GetProjectByID(proj.ProjectID, true)
	if refreshed == nil || refreshed.Git == nil {
		t.Fatalf("缺少 git 快照: %+v", refreshed)
	}
	if got := refreshed.Git["status"]; got != "git_missing" {
		t.Fatalf("git.status = %v, want git_missing", got)
	}
	if got := refreshed.Git["error_code"]; got != "GIT_NOT_FOUND" {
		t.Fatalf("git.error_code = %v, want GIT_NOT_FOUND", got)
	}
}

// TestProjectGit_EnsureOnProjectCreate_目录缺失 验证 code 模式目录不存在返回 error。
func TestProjectGit_EnsureOnProjectCreate_目录缺失(t *testing.T) {
	root := newProjectStoreTestEnv(t)
	proj, _, err := CreateProjectChecked("缺失目录", filepath.Join(root, "missing-dir"), WorkModeCode)
	if err != nil {
		t.Fatal(err)
	}
	result := GetProjectGitService().EnsureOnProjectCreate(&proj)
	if result.Status != "error" {
		t.Fatalf("status = %q, want error", result.Status)
	}
	if result.Error == nil || result.Error.Code != "PROJECT_DIR_MISSING" {
		t.Fatalf("error = %+v, want PROJECT_DIR_MISSING", result.Error)
	}
	refreshed := GetProjectByID(proj.ProjectID, true)
	if refreshed == nil || refreshed.Git == nil || refreshed.Git["status"] != "error" {
		t.Fatalf("git 快照不符: %+v", refreshed)
	}
	if code, _ := refreshed.Git["error_code"].(string); !strings.Contains(code, "PROJECT_DIR_MISSING") {
		t.Fatalf("git.error_code = %v, want PROJECT_DIR_MISSING", refreshed.Git["error_code"])
	}
}

// newGitTestRepo 创建带本地配置的临时 git 仓库，可选初始提交。
func newGitTestRepo(t *testing.T, withCommit bool) string {
	t.Helper()
	dir := t.TempDir()
	runGitTest(t, dir, "init", "-b", "main")
	runGitTest(t, dir, "config", "user.email", "tester@example.com")
	runGitTest(t, dir, "config", "user.name", "Tester")
	if withCommit {
		if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGitTest(t, dir, "add", "a.txt")
		runGitTest(t, dir, "commit", "-m", "init")
	}
	return dir
}

// runGitTest 在指定目录执行真实 git 命令，失败即终止测试。
func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = gitTestEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

// gitTestEnv 构造隔离的 git 测试进程环境（清除外部 GIT_* 污染）。
func gitTestEnv() []string {
	var env []string
	for _, item := range os.Environ() {
		name := item
		if idx := strings.IndexByte(item, '='); idx >= 0 {
			name = item[:idx]
		}
		switch strings.ToUpper(name) {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
			"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR":
			continue
		}
		env = append(env, item)
	}
	return append(env, "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
}

// writeGitTestFile 写测试文件（自动创建父目录）。
func writeGitTestFile(t *testing.T, path string, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeFakeGit 在临时目录写入名为 git 的脚本并返回目录路径（供 PATH 覆盖）。
func writeFakeGit(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "git")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// findRawProject 从 readProjectsRaw 结果中按 project_id 查找原始记录。
func findRawProject(items []map[string]any, projectID string) map[string]any {
	for _, item := range items {
		if id, _ := item["project_id"].(string); id == projectID {
			return item
		}
	}
	return nil
}

// TestProjectGit_RunGit_不经Shell与错误分类 验证 runGit 不经过 shell、cwd 缺失与
// git 可执行文件缺失的错误分类。
func TestProjectGit_RunGit_不经Shell与错误分类(t *testing.T) {
	repo := newGitTestRepo(t, false)
	cp, err := runGit([]string{"--version"}, repo, 5, "")
	if err != nil {
		t.Fatalf("runGit --version err = %v", err)
	}
	if cp.ReturnCode != 0 || !strings.Contains(cp.Stdout, "git version") {
		t.Fatalf("runGit --version = %+v", cp)
	}
	// 参数含 shell 元字符不得被解释执行。
	marker := filepath.Join(t.TempDir(), "pwned")
	cp, err = runGit([]string{"check-ref-format", "--branch", "b; touch " + marker}, repo, 5, "")
	if err != nil {
		t.Fatalf("runGit injection arg err = %v", err)
	}
	if cp.ReturnCode == 0 {
		t.Fatalf("非法分支名应返回非零退出码")
	}
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Fatalf("shell 元字符被解释执行，生成了 %s", marker)
	}
	// stdin_input 透传。
	cp, err = runGit([]string{"hash-object", "--stdin"}, repo, 5, "hello\n")
	if err != nil || cp.ReturnCode != 0 || strings.TrimSpace(cp.Stdout) == "" {
		t.Fatalf("runGit --stdin = %+v err=%v", cp, err)
	}
	// cwd 缺失。
	missing := filepath.Join(t.TempDir(), "not-exist")
	if _, err := runGit([]string{"status"}, missing, 5, ""); !errors.Is(err, errGitCwdNotFound) {
		t.Fatalf("cwd 缺失 err = %v, want errGitCwdNotFound", err)
	}
	// git 可执行文件缺失。
	t.Setenv("PATH", t.TempDir())
	if _, err := runGit([]string{"status"}, repo, 5, ""); !errors.Is(err, errGitExecutableNotFound) {
		t.Fatalf("git 缺失 err = %v, want errGitExecutableNotFound", err)
	}
	if got := findGitExecutable(); got != "" {
		t.Fatalf("findGitExecutable = %q, want empty", got)
	}
}

// TestProjectGit_RunGit_超时返回超时错误 验证超时杀进程并返回 errGitTimeout。
func TestProjectGit_RunGit_超时返回超时错误(t *testing.T) {
	repo := newGitTestRepo(t, false)
	fakeDir := writeFakeGit(t, "#!/bin/sh\nexec /bin/sleep 5\n")
	t.Setenv("PATH", fakeDir)
	start := time.Now()
	_, err := runGit([]string{"status"}, repo, 0.15, "")
	if !errors.Is(err, errGitTimeout) {
		t.Fatalf("err = %v, want errGitTimeout", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("超时未及时终止进程，耗时 %v", elapsed)
	}
}

// TestProjectGit_RunGit_环境变量硬化 验证 runGit 设置 GIT_TERMINAL_PROMPT=0、LC_ALL=C
// 并清理 GIT_DIR/GIT_WORK_TREE 等变量。
func TestProjectGit_RunGit_环境变量硬化(t *testing.T) {
	repo := newGitTestRepo(t, false)
	fakeDir := writeFakeGit(t, "#!/bin/sh\nprintf 'TERM=%s|LC=%s|DIR=%s|WT=%s' \"${GIT_TERMINAL_PROMPT-unset}\" \"${LC_ALL-unset}\" \"${GIT_DIR-unset}\" \"${GIT_WORK_TREE-unset}\"\n")
	t.Setenv("PATH", fakeDir)
	t.Setenv("GIT_TERMINAL_PROMPT", "1")
	t.Setenv("LC_ALL", "zh_CN.UTF-8")
	t.Setenv("GIT_DIR", "/should/not/leak")
	t.Setenv("GIT_WORK_TREE", "/should/not/leak-worktree")
	cp, err := runGit([]string{"status"}, repo, 5, "")
	if err != nil || cp.ReturnCode != 0 {
		t.Fatalf("runGit fake err=%v cp=%+v", err, cp)
	}
	want := "TERM=0|LC=C|DIR=unset|WT=unset"
	if strings.TrimSpace(cp.Stdout) != want {
		t.Fatalf("子进程环境 = %q, want %q", strings.TrimSpace(cp.Stdout), want)
	}
}

// TestProjectGit_错误构造与截断 验证 dubious ownership 识别、GitError 字段构造、
// 输出 4000 字符截断与 ToDict 键名。
func TestProjectGit_错误构造与截断(t *testing.T) {
	if isDubiousOwnershipError(gitCmdResult{ReturnCode: 0, Stderr: "dubious ownership"}) {
		t.Fatalf("退出码 0 不应判为 dubious ownership")
	}
	if !isDubiousOwnershipError(gitCmdResult{
		ReturnCode: 128,
		Stderr:     "fatal: detected dubious ownership in repository at '/x'",
	}) {
		t.Fatalf("应识别 dubious ownership")
	}
	if isDubiousOwnershipError(gitCmdResult{ReturnCode: 1, Stderr: "some unrelated error"}) {
		t.Fatalf("无关错误不应判为 dubious ownership")
	}
	proj := &Project{ProjectID: "proj_x", ProjectDir: "/tmp/repo", WorkMode: WorkModeCode}
	dubious := dubiousOwnershipErrorIfNeeded(proj, "/tmp/repo", gitCmdResult{
		ReturnCode: 128,
		Stderr:     "fatal: detected dubious ownership in repository at '/tmp/repo'",
	})
	if dubious == nil || dubious.Code != "GIT_DUBIOUS_OWNERSHIP" {
		t.Fatalf("dubious = %+v", dubious)
	}
	if !strings.Contains(dubious.Hint, "safe.directory") || dubious.Retryable {
		t.Fatalf("dubious hint/retryable 不符: %+v", dubious)
	}
	if dubious.ExitCode == nil || *dubious.ExitCode != 128 {
		t.Fatalf("dubious exit_code = %v, want 128", dubious.ExitCode)
	}
	if dubious.Repo["project_id"] != "proj_x" || dubious.Repo["repo_root"] != "/tmp/repo" {
		t.Fatalf("dubious repo 上下文不符: %+v", dubious.Repo)
	}
	if got := dubiousOwnershipErrorIfNeeded(proj, "/tmp/repo", gitCmdResult{ReturnCode: 1, Stderr: "boom"}); got != nil {
		t.Fatalf("非 dubious 错误应返回 nil, got %+v", got)
	}

	// fileNotFoundError 区分目录缺失与 git 缺失。
	missingDir := filepath.Join(t.TempDir(), "missing")
	fnf := fileNotFoundError(proj, missingDir, "main", "git status")
	if fnf.Code != "PROJECT_DIR_MISSING" || fnf.Retryable || fnf.Command != "git status" {
		t.Fatalf("fileNotFoundError(目录缺失) = %+v", fnf)
	}
	if fnf.Repo["branch"] != "main" || fnf.Repo["transient"] != false {
		t.Fatalf("fileNotFoundError repo 上下文不符: %+v", fnf.Repo)
	}
	fnf = fileNotFoundError(proj, t.TempDir(), "", "git init")
	if fnf.Code != "GIT_NOT_FOUND" || !fnf.Retryable || !strings.Contains(fnf.Hint, "project.git.probe") {
		t.Fatalf("fileNotFoundError(git 缺失) = %+v", fnf)
	}
	if fnf.Repo["branch"] != nil {
		t.Fatalf("branch 应为 nil, got %v", fnf.Repo["branch"])
	}

	// 截断 4000 字符与 to_dict 键名。
	long := strings.Repeat("甲", 4500)
	errObj := makeRepoError("GIT_COMMAND_FAILED", "boom", proj, makeErrorOpts{
		command:   "git status",
		exitCode:  intPtr(2),
		stdout:    long,
		stderr:    strings.Repeat("b", 4500),
		hint:      "h",
		retryable: true,
		branch:    "main",
		transient: true,
	})
	if len([]rune(errObj.Stdout)) != 4000 || len([]rune(errObj.Stderr)) != 4000 {
		t.Fatalf("截断长度 stdout=%d stderr=%d", len([]rune(errObj.Stdout)), len([]rune(errObj.Stderr)))
	}
	dict := errObj.ToDict()
	for _, key := range []string{"code", "message", "command", "exit_code", "stdout", "stderr", "hint", "retryable", "repo"} {
		if _, ok := dict[key]; !ok {
			t.Fatalf("GitError.ToDict 缺少键 %s", key)
		}
	}
	if len([]rune(dict["stdout"].(string))) != 4000 {
		t.Fatalf("ToDict stdout 未截断")
	}
	if dict["exit_code"] != 2 || dict["retryable"] != true {
		t.Fatalf("ToDict 字段值不符: %+v", dict)
	}
	repoMap := dict["repo"].(map[string]any)
	if repoMap["transient"] != true || repoMap["branch"] != "main" {
		t.Fatalf("ToDict repo = %+v", repoMap)
	}
	// makeError 不带 repo 上下文。
	err2 := makeError("BRANCH_INVALID", "invalid", makeErrorOpts{exitCode: nil})
	if err2.Repo != nil || err2.ToDict()["exit_code"] != nil {
		t.Fatalf("makeError repo/exit_code 应为 nil: %+v dict=%+v", err2, err2.ToDict())
	}
	opErr := &GitOperationError{GitError: errObj}
	if opErr.Error() != "boom" {
		t.Fatalf("GitOperationError.Error() = %q", opErr.Error())
	}
	// 各结果结构 to_dict 键名对照 Python。
	statusDict := (GitRepoStatus{IsGit: true}).ToDict()
	for _, key := range []string{
		"is_git", "repo_root", "branch", "head", "detached", "transient", "upstream",
		"is_dirty", "staged", "unstaged", "untracked", "conflicted",
		"local_branches", "remote_branches", "error",
	} {
		if _, ok := statusDict[key]; !ok {
			t.Fatalf("GitRepoStatus.ToDict 缺少键 %s", key)
		}
	}
	probeDict := (GitProbeResult{Status: "ready"}).ToDict()
	for _, key := range []string{"status", "repo_root", "branch", "initialized_by_jiuwenswarm", "error"} {
		if _, ok := probeDict[key]; !ok {
			t.Fatalf("GitProbeResult.ToDict 缺少键 %s", key)
		}
	}
	opDict := (GitOperationResult{Success: true}).ToDict()
	for _, key := range []string{"success", "repo_status", "previous_branch", "error", "commit_hash", "pushed_remote"} {
		if _, ok := opDict[key]; !ok {
			t.Fatalf("GitOperationResult.ToDict 缺少键 %s", key)
		}
	}
}

// TestProjectGit_ValidateBranchName_规则 验证分支名校验逐项对照 Python。
func TestProjectGit_ValidateBranchName_规则(t *testing.T) {
	proj := &Project{ProjectID: "proj_x", ProjectDir: newGitTestRepo(t, false), WorkMode: WorkModeCode}
	validCases := map[string]string{
		"main":            "main",
		"feature/x":       "feature/x",
		"refs/heads/main": "refs/heads/main",
	}
	for input, want := range validCases {
		got, err := validateBranchName(input, proj)
		if err != nil {
			t.Fatalf("validateBranchName(%q) 意外失败: %+v", input, err.GitError)
		}
		if got != want {
			t.Fatalf("validateBranchName(%q) = %q, want %q", input, got, want)
		}
	}
	invalidCases := []string{
		"", "   ", "bad..name", "-leading", "trailing/", "/leading",
		"has space", "a//b", "bad~1", "bad^", "bad:name", "bad?name",
		"bad*name", "bad[name", "bad\\name", ".hidden", "end.lock",
	}
	for _, input := range invalidCases {
		_, err := validateBranchName(input, proj)
		if err == nil || err.GitError == nil {
			t.Fatalf("validateBranchName(%q) 应失败", input)
		}
		if err.GitError.Code != "BRANCH_INVALID" {
			t.Fatalf("validateBranchName(%q) code = %q, want BRANCH_INVALID", input, err.GitError.Code)
		}
		if input != "" && strings.TrimSpace(input) != "" {
			if err.GitError.ExitCode == nil || err.GitError.Command != "git check-ref-format --branch" {
				t.Fatalf("validateBranchName(%q) 错误字段不符: %+v", input, err.GitError)
			}
		}
	}
	// 目录缺失优先于分支校验。
	missingProj := &Project{ProjectID: "proj_y", ProjectDir: filepath.Join(t.TempDir(), "nope"), WorkMode: WorkModeCode}
	if _, err := validateBranchName("main", missingProj); err == nil || err.GitError.Code != "PROJECT_DIR_MISSING" {
		t.Fatalf("目录缺失应返回 PROJECT_DIR_MISSING, got %+v", err)
	}
	// git 缺失。
	t.Setenv("PATH", t.TempDir())
	if _, err := validateBranchName("main", proj); err == nil || err.GitError.Code != "GIT_NOT_FOUND" {
		t.Fatalf("git 缺失应返回 GIT_NOT_FOUND, got %+v", err)
	}
}

// TestProjectGit_Worktree分支占用检测 验证 stderr 识别与 worktree 列表解析。
func TestProjectGit_Worktree分支占用检测(t *testing.T) {
	if !isBranchHeldByWorktree("fatal: 'feature' is already used by worktree at '/x'") {
		t.Fatalf("应识别 already used by worktree")
	}
	if !isBranchHeldByWorktree("fatal: a branch named 'x' is already checked out") {
		t.Fatalf("应识别 already checked out")
	}
	if isBranchHeldByWorktree("fatal: something else") {
		t.Fatalf("无关 stderr 不应误判")
	}
	repo := newGitTestRepo(t, true)
	runGitTest(t, repo, "branch", "feature")
	wtBase := t.TempDir()
	wtPath := filepath.Join(wtBase, "wt-feature")
	runGitTest(t, repo, "worktree", "add", wtPath, "feature")
	t.Cleanup(func() {
		_ = exec.Command("git", "-C", repo, "worktree", "remove", "--force", wtPath).Run()
	})
	holders := findWorktreesHoldingBranch(repo, "feature")
	if len(holders) != 1 {
		t.Fatalf("findWorktreesHoldingBranch(feature) = %v, want 1 个", holders)
	}
	realWT, _ := filepath.EvalSymlinks(wtPath)
	realGot, _ := filepath.EvalSymlinks(holders[0])
	if realWT != realGot {
		t.Fatalf("holder = %q, want %q", realGot, realWT)
	}
	if holders := findWorktreesHoldingBranch(repo, "main"); len(holders) != 0 {
		t.Fatalf("主仓库分支不应被视为持有者: %v", holders)
	}
	missingRepo := filepath.Join(t.TempDir(), "no-such-repo")
	if holders := findWorktreesHoldingBranch(missingRepo, "feature"); len(holders) != 0 {
		t.Fatalf("仓库缺失应返回空列表: %v", holders)
	}
}

// TestProjectGit_GitToRepoStatus_字段映射 覆盖正常仓库/脏状态/upstream/detached/
// transient/unborn/非仓库/目录缺失/git 缺失。
func TestProjectGit_GitToRepoStatus_字段映射(t *testing.T) {
	t.Run("正常仓库与脏状态计数", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		proj := &Project{ProjectID: "proj_1", ProjectDir: repo, WorkMode: WorkModeCode}
		st := gitToRepoStatus(proj, false)
		if !st.IsGit || st.Error != nil {
			t.Fatalf("status = %+v", st)
		}
		if st.Branch == nil || *st.Branch != "main" {
			t.Fatalf("branch = %v, want main", st.Branch)
		}
		if st.Head == nil || *st.Head == "" {
			t.Fatalf("head 应存在: %v", st.Head)
		}
		if st.Detached || st.Transient || st.IsDirty || st.Upstream != nil {
			t.Fatalf("初始仓库字段不符: %+v", st)
		}
		if st.RepoRoot == nil || *st.RepoRoot != repo {
			t.Fatalf("repo_root = %v, want %s", st.RepoRoot, repo)
		}
		if len(st.LocalBranches) != 1 || st.LocalBranches[0] != "main" {
			t.Fatalf("local_branches = %v, want [main]", st.LocalBranches)
		}
		if len(st.RemoteBranches) != 0 {
			t.Fatalf("remote_branches = %v, want []", st.RemoteBranches)
		}
		// 脏状态：1 staged + 1 unstaged + 1 untracked。
		writeGitTestFile(t, filepath.Join(repo, "a.txt"), "one\nchanged\n")
		writeGitTestFile(t, filepath.Join(repo, "new.txt"), "new\n")
		runGitTest(t, repo, "add", "new.txt")
		writeGitTestFile(t, filepath.Join(repo, "untracked.txt"), "u\n")
		st = gitToRepoStatus(proj, false)
		if !st.IsDirty || st.Staged != 1 || st.Unstaged != 1 || st.Untracked != 1 || st.Conflicted != 0 {
			t.Fatalf("脏计数不符: dirty=%v staged=%d unstaged=%d untracked=%d conflicted=%d",
				st.IsDirty, st.Staged, st.Unstaged, st.Untracked, st.Conflicted)
		}
	})
	t.Run("upstream与远端分支", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		remote := t.TempDir()
		runGitTest(t, remote, "init", "--bare", "-b", "main")
		runGitTest(t, repo, "remote", "add", "origin", remote)
		runGitTest(t, repo, "push", "-u", "origin", "main")
		proj := &Project{ProjectID: "proj_1", ProjectDir: repo, WorkMode: WorkModeCode}
		st := gitToRepoStatus(proj, false)
		if st.Upstream == nil || *st.Upstream != "origin/main" {
			t.Fatalf("upstream = %v, want origin/main", st.Upstream)
		}
		foundRemote := false
		for _, b := range st.RemoteBranches {
			if b == "origin/main" {
				foundRemote = true
			}
		}
		if !foundRemote {
			t.Fatalf("remote_branches = %v, want 含 origin/main", st.RemoteBranches)
		}
	})
	t.Run("detached", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		runGitTest(t, repo, "checkout", "--detach", "HEAD")
		proj := &Project{ProjectID: "proj_1", ProjectDir: repo, WorkMode: WorkModeCode}
		st := gitToRepoStatus(proj, false)
		if !st.Detached {
			t.Fatalf("detached 应为 true: %+v", st)
		}
		if st.Head == nil || st.Branch == nil || *st.Branch != *st.Head {
			t.Fatalf("detached 时 branch 应等于 head 短哈希: head=%v branch=%v", st.Head, st.Branch)
		}
		if st.Upstream != nil {
			t.Fatalf("detached 时 upstream 应为 nil: %v", st.Upstream)
		}
	})
	t.Run("transient状态", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		head := runGitTest(t, repo, "rev-parse", "HEAD")
		writeGitTestFile(t, filepath.Join(repo, ".git", "MERGE_HEAD"), head+"\n")
		transient, kind := isTransientState(repo)
		if !transient || kind != "merge" {
			t.Fatalf("isTransientState = (%v, %q), want (true, merge)", transient, kind)
		}
		proj := &Project{ProjectID: "proj_1", ProjectDir: repo, WorkMode: WorkModeCode}
		st := gitToRepoStatus(proj, false)
		if !st.Transient || st.Error != nil {
			t.Fatalf("transient status = %+v", st)
		}
	})
	t.Run("unborn仓库", func(t *testing.T) {
		repo := newGitTestRepo(t, false)
		proj := &Project{ProjectID: "proj_1", ProjectDir: repo, WorkMode: WorkModeCode}
		st := gitToRepoStatus(proj, false)
		if !st.IsGit || st.Error != nil {
			t.Fatalf("unborn status = %+v", st)
		}
		if st.Branch == nil || *st.Branch != "main" {
			t.Fatalf("unborn branch = %v, want main", st.Branch)
		}
		if st.Head != nil {
			t.Fatalf("unborn head 应为 nil: %v", *st.Head)
		}
		if len(st.LocalBranches) != 1 || st.LocalBranches[0] != "main" {
			t.Fatalf("unborn local_branches = %v, want [main]", st.LocalBranches)
		}
	})
	t.Run("非仓库目录", func(t *testing.T) {
		dir := t.TempDir()
		proj := &Project{ProjectID: "proj_1", ProjectDir: dir, WorkMode: WorkModeCode}
		st := gitToRepoStatus(proj, false)
		if st.IsGit || st.Error == nil {
			t.Fatalf("非仓库 status = %+v", st)
		}
		gerr := st.Error
		if gerr.Code != "NOT_GIT_REPOSITORY" || gerr.Command != "git rev-parse --show-toplevel" {
			t.Fatalf("error = %+v", gerr)
		}
		if gerr.ExitCode == nil || *gerr.ExitCode == 0 || gerr.Stderr == "" {
			t.Fatalf("error exit_code/stderr 不符: %+v", gerr)
		}
		if gerr.Hint != "调用 project.git.init 初始化仓库" || gerr.Retryable {
			t.Fatalf("error hint/retryable 不符: %+v", gerr)
		}
		if gerr.Repo["project_id"] != "proj_1" || gerr.Repo["repo_root"] != dir {
			t.Fatalf("error repo = %+v", gerr.Repo)
		}
	})
	t.Run("目录缺失与git缺失", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "nope")
		st := gitToRepoStatus(&Project{ProjectID: "p", ProjectDir: missing, WorkMode: WorkModeCode}, false)
		if st.IsGit || st.Error == nil || st.Error.Code != "PROJECT_DIR_MISSING" {
			t.Fatalf("目录缺失 status = %+v", st)
		}
		repo := newGitTestRepo(t, false)
		emptyPath := t.TempDir()
		t.Setenv("PATH", emptyPath)
		st = gitToRepoStatus(&Project{ProjectID: "p", ProjectDir: repo, WorkMode: WorkModeCode}, false)
		if st.IsGit || st.Error == nil || st.Error.Code != "GIT_NOT_FOUND" {
			t.Fatalf("git 缺失 status = %+v", st)
		}
	})
}

// TestProjectGit_ResolveGitProject 验证共享校验 helper 的错误码与消息。
func TestProjectGit_ResolveGitProject(t *testing.T) {
	root := newProjectStoreTestEnv(t)
	dir := t.TempDir()
	writeProjectsRaw(t, root, []map[string]any{
		{"project_id": "proj_code", "name": "c", "project_dir": dir, "work_mode": "code"},
		{"project_id": "proj_work", "name": "w", "project_dir": dir, "work_mode": "work"},
	})
	cases := []struct {
		id      string
		wantMsg string
		wantCod string
	}{
		{"", "project_id is required", "BAD_REQUEST"},
		{"default", "git operations not available for this project", "FORBIDDEN"},
		{"default_code", "git operations not available for this project", "FORBIDDEN"},
		{"proj_missing", "project not found", "NOT_FOUND"},
		{"proj_work", "git operations not available for this project", "FORBIDDEN"},
	}
	for _, tc := range cases {
		proj, msg, code := ResolveGitProject(tc.id, false)
		if proj != nil || msg != tc.wantMsg || code != tc.wantCod {
			t.Fatalf("ResolveGitProject(%q) = (%v, %q, %q), want (nil, %q, %q)",
				tc.id, proj, msg, code, tc.wantMsg, tc.wantCod)
		}
	}
	proj, msg, code := ResolveGitProject("proj_code", true)
	if proj == nil || proj.ProjectID != "proj_code" || msg != "" || code != "" {
		t.Fatalf("ResolveGitProject(proj_code) = (%+v, %q, %q)", proj, msg, code)
	}
}

// TestProjectGit_ProbeAndStatus 验证 status 不持久化、probe 持久化完整的
// Project.git 快照（含错误状态、detected_at/initialized 保留）。
func TestProjectGit_ProbeAndStatus(t *testing.T) {
	root := newProjectStoreTestEnv(t)
	repo := newGitTestRepo(t, true)
	writeGitTestFile(t, filepath.Join(repo, "a.txt"), "one\nchanged\n")
	writeGitTestFile(t, filepath.Join(repo, "u.txt"), "u\n")
	writeProjectsRaw(t, root, []map[string]any{{
		"project_id": "proj_code", "name": "c", "project_dir": repo, "work_mode": "code",
		"git": map[string]any{"initialized_by_jiuwenswarm": true, "detected_at": 1234.5},
	}})
	proj := GetProjectByID("proj_code", true)
	if proj == nil {
		t.Fatalf("项目未加载")
	}
	status := GetProjectGitService().Status(proj)
	if !status.IsGit || status.Branch == nil || *status.Branch != "main" || !status.IsDirty {
		t.Fatalf("Status = %+v", status)
	}
	if status.Unstaged != 1 || status.Untracked != 1 || status.Staged != 0 {
		t.Fatalf("Status 计数不符: %+v", status)
	}
	// Status 不持久化：原始 JSON 不应出现 git 快照。
	raw := findRawProject(readProjectsRaw(t, root), "proj_code")
	if _, ok := raw["git"].(map[string]any)["is_dirty"]; ok {
		t.Fatalf("Status 不应持久化 is_dirty: %+v", raw["git"])
	}
	probe := GetProjectGitService().Probe(proj)
	if !probe.IsGit || probe.Error != nil {
		t.Fatalf("Probe = %+v", probe)
	}
	refreshed := GetProjectByID("proj_code", true)
	if refreshed == nil || refreshed.Git == nil {
		t.Fatalf("Probe 后缺少 git 快照")
	}
	if refreshed.Git["status"] != "ready" || refreshed.Git["enabled"] != true {
		t.Fatalf("Probe 快照 status/enabled 不符: %+v", refreshed.Git)
	}
	if refreshed.Git["branch"] != "main" || refreshed.Git["repo_root"] != repo {
		t.Fatalf("Probe 快照 branch/repo_root 不符: %+v", refreshed.Git)
	}
	if refreshed.Git["is_dirty"] != true {
		t.Fatalf("Probe 快照 is_dirty = %v, want true", refreshed.Git["is_dirty"])
	}
	if refreshed.Git["detected_at"] != 1234.5 {
		t.Fatalf("detected_at 未保留: %v", refreshed.Git["detected_at"])
	}
	if refreshed.Git["initialized_by_jiuwenswarm"] != true {
		t.Fatalf("initialized_by_jiuwenswarm 未保留: %+v", refreshed.Git)
	}
	if refreshed.Git["error"] != "" || refreshed.Git["error_code"] != "" || refreshed.Git["hint"] != "" {
		t.Fatalf("成功快照错误字段应为空串: %+v", refreshed.Git)
	}

	// 非仓库目录：probe 持久化 not_git 错误快照。
	nonGit := t.TempDir()
	writeProjectsRaw(t, root, []map[string]any{{
		"project_id": "proj_nongit", "name": "n", "project_dir": nonGit, "work_mode": "code",
	}})
	proj = GetProjectByID("proj_nongit", true)
	probe = GetProjectGitService().Probe(proj)
	if probe.IsGit || probe.Error == nil || probe.Error.Code != "NOT_GIT_REPOSITORY" {
		t.Fatalf("非仓库 Probe = %+v", probe)
	}
	refreshed = GetProjectByID("proj_nongit", true)
	if refreshed.Git["status"] != "not_git" || refreshed.Git["enabled"] != false {
		t.Fatalf("非仓库快照 status/enabled 不符: %+v", refreshed.Git)
	}
	if refreshed.Git["error_code"] != "NOT_GIT_REPOSITORY" || refreshed.Git["error"] != "not a git repository" {
		t.Fatalf("非仓库快照 error 字段不符: %+v", refreshed.Git)
	}
	// 目录缺失。
	missing := filepath.Join(t.TempDir(), "nope")
	writeProjectsRaw(t, root, []map[string]any{{
		"project_id": "proj_missing", "name": "m", "project_dir": missing, "work_mode": "code",
	}})
	proj = GetProjectByID("proj_missing", true)
	probe = GetProjectGitService().Probe(proj)
	if probe.IsGit || probe.Error == nil || probe.Error.Code != "PROJECT_DIR_MISSING" {
		t.Fatalf("目录缺失 Probe = %+v", probe)
	}
	refreshed = GetProjectByID("proj_missing", true)
	if refreshed.Git["status"] != "error" || refreshed.Git["enabled"] != false {
		t.Fatalf("目录缺失快照不符: %+v", refreshed.Git)
	}
}

// TestProjectGit_Init 验证 init 的默认/自定义分支、重复 init 幂等、非法分支、
// 目录缺失与 git 缺失错误，以及持久化快照。
func TestProjectGit_Init(t *testing.T) {
	root := newProjectStoreTestEnv(t)
	dir := t.TempDir()
	writeProjectsRaw(t, root, []map[string]any{{
		"project_id": "proj_init", "name": "i", "project_dir": dir, "work_mode": "code",
	}})
	proj := GetProjectByID("proj_init", true)
	st := GetProjectGitService().Init(proj, "main")
	if !st.IsGit || st.Error != nil {
		t.Fatalf("Init = %+v", st)
	}
	if st.Branch == nil || *st.Branch != "main" {
		t.Fatalf("Init branch = %v, want main", st.Branch)
	}
	if st.Head != nil {
		t.Fatalf("空仓库 Init head 应为 nil: %v", *st.Head)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		t.Fatalf(".git 未创建: %v", err)
	}
	refreshed := GetProjectByID("proj_init", true)
	if refreshed.Git["status"] != "ready" || refreshed.Git["branch"] != "main" {
		t.Fatalf("Init 快照不符: %+v", refreshed.Git)
	}
	if refreshed.Git["initialized_by_jiuwenswarm"] != true || refreshed.Git["enabled"] != true {
		t.Fatalf("Init 快照标志不符: %+v", refreshed.Git)
	}

	// 自定义分支名。
	dir2 := t.TempDir()
	proj2 := &Project{ProjectID: "proj_init2", ProjectDir: dir2, WorkMode: WorkModeCode}
	st = GetProjectGitService().Init(proj2, "trunk")
	if st.Error != nil || st.Branch == nil || *st.Branch != "trunk" {
		t.Fatalf("Init(trunk) = %+v", st)
	}

	// 已有提交的仓库重复 init 幂等，保留 HEAD。
	repo := newGitTestRepo(t, true)
	head := runGitTest(t, repo, "rev-parse", "--short", "HEAD")
	proj3 := &Project{ProjectID: "proj_init3", ProjectDir: repo, WorkMode: WorkModeCode}
	st = GetProjectGitService().Init(proj3, "main")
	if st.Error != nil || !st.IsGit || st.Branch == nil || *st.Branch != "main" {
		t.Fatalf("重复 Init = %+v", st)
	}
	if st.Head == nil || *st.Head != head {
		t.Fatalf("重复 Init 应保留 HEAD: got %v want %s", st.Head, head)
	}

	// 非法分支名不创建 .git。
	dir4 := t.TempDir()
	st = GetProjectGitService().Init(&Project{ProjectID: "proj_init4", ProjectDir: dir4, WorkMode: WorkModeCode}, "bad..name")
	if st.Error == nil || st.Error.Code != "BRANCH_INVALID" {
		t.Fatalf("非法分支 Init = %+v", st)
	}
	if _, err := os.Stat(filepath.Join(dir4, ".git")); err == nil {
		t.Fatalf("非法分支不应创建 .git")
	}

	// 目录缺失。
	missingProj := &Project{ProjectID: "p", ProjectDir: filepath.Join(t.TempDir(), "none"), WorkMode: WorkModeCode}
	st = GetProjectGitService().Init(missingProj, "main")
	if st.Error == nil || st.Error.Code != "PROJECT_DIR_MISSING" {
		t.Fatalf("目录缺失 Init = %+v", st)
	}
	// git 缺失。
	emptyPath := t.TempDir()
	t.Setenv("PATH", emptyPath)
	st = GetProjectGitService().Init(&Project{ProjectID: "p", ProjectDir: t.TempDir(), WorkMode: WorkModeCode}, "main")
	if st.Error == nil || st.Error.Code != "GIT_NOT_FOUND" || st.Error.Hint != "请安装 Git 后重试" {
		t.Fatalf("git 缺失 Init = %+v", st)
	}
}

// newGitTestProject 在隔离 store 中登记一个 code 项目并返回实体。
func newGitTestProject(t *testing.T, projectID string, dir string) *Project {
	t.Helper()
	proj := &Project{
		ProjectID:  projectID,
		Name:       "git-test",
		ProjectDir: dir,
		WorkMode:   WorkModeCode,
		Git:        map[string]any{},
	}
	if _, err := SaveProject(*proj); err != nil {
		t.Fatalf("SaveProject: %v", err)
	}
	loaded := GetProjectByID(projectID, true)
	if loaded == nil {
		t.Fatalf("项目未加载: %s", projectID)
	}
	return loaded
}

// TestProjectGit_SwitchBranch 验证 switch_branch 成功/不存在/非法/脏工作区/
// transient/worktree 占用/detached 场景。
func TestProjectGit_SwitchBranch(t *testing.T) {
	newProjectStoreTestEnv(t)
	t.Run("切换已有分支并持久化", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		runGitTest(t, repo, "branch", "feature")
		proj := newGitTestProject(t, "proj_sw1", repo)
		res := GetProjectGitService().SwitchBranch(proj, "feature", false)
		if !res.Success || res.Error != nil {
			t.Fatalf("SwitchBranch = %+v", res)
		}
		if res.PreviousBranch == nil || *res.PreviousBranch != "main" {
			t.Fatalf("PreviousBranch = %v, want main", res.PreviousBranch)
		}
		if res.RepoStatus.Branch == nil || *res.RepoStatus.Branch != "feature" {
			t.Fatalf("Branch = %v, want feature", res.RepoStatus.Branch)
		}
		refreshed := GetProjectByID("proj_sw1", true)
		if refreshed.Git["branch"] != "feature" || refreshed.Git["status"] != "ready" {
			t.Fatalf("持久化快照不符: %+v", refreshed.Git)
		}
	})
	t.Run("分支不存在", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		proj := newGitTestProject(t, "proj_sw2", repo)
		res := GetProjectGitService().SwitchBranch(proj, "nope", false)
		if res.Success || res.Error == nil || res.Error.Code != "BRANCH_NOT_FOUND" {
			t.Fatalf("SwitchBranch(nope) = %+v", res)
		}
		if res.Error.Command != "git show-ref --verify refs/heads/nope" || res.Error.ExitCode == nil {
			t.Fatalf("错误字段不符: %+v", res.Error)
		}
		if !strings.Contains(res.Error.Hint, "nope") || !strings.Contains(res.Error.Hint, "不存在") {
			t.Fatalf("hint = %q", res.Error.Hint)
		}
		if res.RepoStatus.Error != nil || res.RepoStatus.Branch == nil || *res.RepoStatus.Branch != "main" {
			t.Fatalf("RepoStatus 应为 pre_status: %+v", res.RepoStatus)
		}
	})
	t.Run("非法分支名", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		proj := newGitTestProject(t, "proj_sw3", repo)
		res := GetProjectGitService().SwitchBranch(proj, "bad..name", false)
		if res.Success || res.Error == nil || res.Error.Code != "BRANCH_INVALID" {
			t.Fatalf("SwitchBranch(bad..name) = %+v", res)
		}
		if res.RepoStatus.Error == nil || res.RepoStatus.Error.Code != "BRANCH_INVALID" {
			t.Fatalf("RepoStatus 应携带 BRANCH_INVALID: %+v", res.RepoStatus)
		}
	})
	t.Run("要求干净工作区", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		runGitTest(t, repo, "branch", "feature")
		writeGitTestFile(t, filepath.Join(repo, "a.txt"), "one\nchanged\n")
		proj := newGitTestProject(t, "proj_sw4", repo)
		res := GetProjectGitService().SwitchBranch(proj, "feature", true)
		if res.Success || res.Error == nil || res.Error.Code != "WORKTREE_DIRTY" {
			t.Fatalf("脏工作区 SwitchBranch = %+v", res)
		}
		if res.Error.Hint != "请先提交或 stash 改动" || res.Error.Retryable {
			t.Fatalf("错误字段不符: %+v", res.Error)
		}
		// 仅未跟踪文件不阻止切换。
		repo2 := newGitTestRepo(t, true)
		runGitTest(t, repo2, "branch", "feature")
		writeGitTestFile(t, filepath.Join(repo2, "u.txt"), "u\n")
		proj2 := newGitTestProject(t, "proj_sw5", repo2)
		res = GetProjectGitService().SwitchBranch(proj2, "feature", true)
		if !res.Success || res.Error != nil {
			t.Fatalf("仅未跟踪文件应允许切换: %+v", res)
		}
	})
	t.Run("transient状态拒绝", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		runGitTest(t, repo, "branch", "feature")
		head := runGitTest(t, repo, "rev-parse", "HEAD")
		writeGitTestFile(t, filepath.Join(repo, ".git", "MERGE_HEAD"), head+"\n")
		proj := newGitTestProject(t, "proj_sw6", repo)
		res := GetProjectGitService().SwitchBranch(proj, "feature", false)
		if res.Success || res.Error == nil || res.Error.Code != "GIT_TRANSIENT_STATE" {
			t.Fatalf("transient SwitchBranch = %+v", res)
		}
		if res.Error.Repo["transient"] != true || !strings.Contains(res.Error.Hint, "cherry-pick") {
			t.Fatalf("transient 错误字段不符: %+v", res.Error)
		}
	})
	t.Run("live worktree占用分支", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		runGitTest(t, repo, "branch", "feature")
		wtBase := t.TempDir()
		wtPath := filepath.Join(wtBase, "wt-feature")
		runGitTest(t, repo, "worktree", "add", wtPath, "feature")
		t.Cleanup(func() {
			_ = exec.Command("git", "-C", repo, "worktree", "remove", "--force", wtPath).Run()
		})
		proj := newGitTestProject(t, "proj_sw7", repo)
		res := GetProjectGitService().SwitchBranch(proj, "feature", false)
		if res.Success || res.Error == nil || res.Error.Code != "GIT_COMMAND_FAILED" {
			t.Fatalf("worktree 占用 SwitchBranch = %+v", res)
		}
		if res.Error.Message != "分支被其他 worktree 占用" {
			t.Fatalf("message = %q", res.Error.Message)
		}
		if !strings.Contains(res.Error.Hint, "wt-feature") || !strings.Contains(res.Error.Hint, "git checkout --detach") {
			t.Fatalf("hint = %q", res.Error.Hint)
		}
		if res.PreviousBranch == nil || *res.PreviousBranch != "main" {
			t.Fatalf("PreviousBranch = %v, want main", res.PreviousBranch)
		}
	})
	t.Run("detached切换到分支", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		runGitTest(t, repo, "checkout", "--detach", "HEAD")
		head := runGitTest(t, repo, "rev-parse", "--short", "HEAD")
		proj := newGitTestProject(t, "proj_sw8", repo)
		res := GetProjectGitService().SwitchBranch(proj, "main", false)
		if !res.Success || res.Error != nil {
			t.Fatalf("detached SwitchBranch = %+v", res)
		}
		if res.PreviousBranch == nil || *res.PreviousBranch != head {
			t.Fatalf("PreviousBranch = %v, want %s", res.PreviousBranch, head)
		}
		if res.RepoStatus.Detached || res.RepoStatus.Branch == nil || *res.RepoStatus.Branch != "main" {
			t.Fatalf("RepoStatus = %+v", res.RepoStatus)
		}
	})
}

// TestProjectGit_CreateBranch 验证 create_branch 创建并切换/不切换/起点/重复/非法名。
func TestProjectGit_CreateBranch(t *testing.T) {
	newProjectStoreTestEnv(t)
	t.Run("创建并切换", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		proj := newGitTestProject(t, "proj_cb1", repo)
		res := GetProjectGitService().CreateBranch(proj, "feature/x", true, nil)
		if !res.Success || res.Error != nil {
			t.Fatalf("CreateBranch = %+v", res)
		}
		if res.PreviousBranch == nil || *res.PreviousBranch != "main" {
			t.Fatalf("PreviousBranch = %v, want main", res.PreviousBranch)
		}
		if res.RepoStatus.Branch == nil || *res.RepoStatus.Branch != "feature/x" {
			t.Fatalf("Branch = %v, want feature/x", res.RepoStatus.Branch)
		}
		hasMain, hasFeature := false, false
		for _, b := range res.RepoStatus.LocalBranches {
			if b == "main" {
				hasMain = true
			}
			if b == "feature/x" {
				hasFeature = true
			}
		}
		if !hasMain || !hasFeature {
			t.Fatalf("LocalBranches = %v", res.RepoStatus.LocalBranches)
		}
		refreshed := GetProjectByID("proj_cb1", true)
		if refreshed.Git["branch"] != "feature/x" {
			t.Fatalf("持久化 branch = %v, want feature/x", refreshed.Git["branch"])
		}
	})
	t.Run("创建不切换", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		proj := newGitTestProject(t, "proj_cb2", repo)
		res := GetProjectGitService().CreateBranch(proj, "no-checkout", false, nil)
		if !res.Success || res.Error != nil {
			t.Fatalf("CreateBranch(checkout=false) = %+v", res)
		}
		if res.RepoStatus.Branch == nil || *res.RepoStatus.Branch != "main" {
			t.Fatalf("Branch = %v, want main", res.RepoStatus.Branch)
		}
		found := false
		for _, b := range res.RepoStatus.LocalBranches {
			if b == "no-checkout" {
				found = true
			}
		}
		if !found {
			t.Fatalf("LocalBranches 未包含 no-checkout: %v", res.RepoStatus.LocalBranches)
		}
	})
	t.Run("指定start_point", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		mainHead := runGitTest(t, repo, "rev-parse", "HEAD")
		runGitTest(t, repo, "checkout", "-b", "other")
		writeGitTestFile(t, filepath.Join(repo, "other.txt"), "o\n")
		runGitTest(t, repo, "add", "other.txt")
		runGitTest(t, repo, "commit", "-m", "other")
		proj := newGitTestProject(t, "proj_cb3", repo)
		start := "main"
		res := GetProjectGitService().CreateBranch(proj, "from-main", true, &start)
		if !res.Success || res.Error != nil {
			t.Fatalf("CreateBranch(start_point=main) = %+v", res)
		}
		if res.RepoStatus.Branch == nil || *res.RepoStatus.Branch != "from-main" {
			t.Fatalf("Branch = %v", res.RepoStatus.Branch)
		}
		gotHead := runGitTest(t, repo, "rev-parse", "HEAD")
		if gotHead != mainHead {
			t.Fatalf("from-main HEAD = %s, want main HEAD %s", gotHead, mainHead)
		}
	})
	t.Run("start_point选项注入拒绝", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		proj := newGitTestProject(t, "proj_cb4", repo)
		bad := "--orphan"
		res := GetProjectGitService().CreateBranch(proj, "evil", true, &bad)
		if res.Success || res.Error == nil || res.Error.Code != "BRANCH_INVALID" {
			t.Fatalf("CreateBranch(bad start_point) = %+v", res)
		}
		if res.Error.Message != "invalid start_point: --orphan" || res.Error.Hint != "start_point 不能以 '-' 开头" {
			t.Fatalf("错误文案不符: %+v", res.Error)
		}
	})
	t.Run("分支已存在", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		proj := newGitTestProject(t, "proj_cb5", repo)
		res := GetProjectGitService().CreateBranch(proj, "main", true, nil)
		if res.Success || res.Error == nil || res.Error.Code != "BRANCH_ALREADY_EXISTS" {
			t.Fatalf("CreateBranch(main) = %+v", res)
		}
		if res.Error.Hint != "分支 main 已存在" || res.Error.Retryable {
			t.Fatalf("错误字段不符: %+v", res.Error)
		}
	})
	t.Run("非法分支名与transient", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		proj := newGitTestProject(t, "proj_cb6", repo)
		res := GetProjectGitService().CreateBranch(proj, "bad..name", true, nil)
		if res.Success || res.Error == nil || res.Error.Code != "BRANCH_INVALID" {
			t.Fatalf("CreateBranch(bad..name) = %+v", res)
		}
		head := runGitTest(t, repo, "rev-parse", "HEAD")
		writeGitTestFile(t, filepath.Join(repo, ".git", "MERGE_HEAD"), head+"\n")
		res = GetProjectGitService().CreateBranch(proj, "feature", true, nil)
		if res.Success || res.Error == nil || res.Error.Code != "GIT_TRANSIENT_STATE" {
			t.Fatalf("transient CreateBranch = %+v", res)
		}
		if res.Error.Hint != "请先解决中间状态后重试" {
			t.Fatalf("transient hint = %q", res.Error.Hint)
		}
	})
}

// TestProjectGit_Commit 验证 commit 参数校验/空提交/暂存规则/amend/no_verify/多行消息。
func TestProjectGit_Commit(t *testing.T) {
	newProjectStoreTestEnv(t)
	t.Run("参数校验", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		proj := newGitTestProject(t, "proj_cm1", repo)
		res := GetProjectGitService().Commit(proj, "   ", false, nil, false, false)
		if res.Success || res.Error == nil || res.Error.Code != "BAD_REQUEST" || res.Error.Message != "commit message is required" {
			t.Fatalf("空 message = %+v", res)
		}
		if res.RepoStatus.Error == nil {
			t.Fatalf("空 message RepoStatus 应携带 error")
		}
		res = GetProjectGitService().Commit(proj, "msg", true, []string{"a.txt"}, false, false)
		if res.Success || res.Error == nil || res.Error.Code != "BAD_REQUEST" ||
			res.Error.Message != "stage_all and paths are mutually exclusive" {
			t.Fatalf("stage_all+paths = %+v", res)
		}
		res = GetProjectGitService().Commit(proj, "msg", false, []string{}, false, false)
		if res.Success || res.Error == nil || res.Error.Code != "BAD_REQUEST" ||
			!strings.Contains(res.Error.Message, "paths is empty") {
			t.Fatalf("空 paths = %+v", res)
		}
		res = GetProjectGitService().Commit(proj, "msg", false, []string{"-evil"}, false, false)
		if res.Success || res.Error == nil || res.Error.Code != "BAD_REQUEST" || res.Error.Message != "invalid path: -evil" {
			t.Fatalf("选项路径 = %+v", res)
		}
		res = GetProjectGitService().Commit(proj, "msg", false, []string{"  ", "\t"}, false, false)
		if res.Success || res.Error == nil || res.Error.Code != "BAD_REQUEST" ||
			res.Error.Message != "paths is empty after filtering" {
			t.Fatalf("过滤后空 paths = %+v", res)
		}
	})
	t.Run("无可提交内容", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		proj := newGitTestProject(t, "proj_cm2", repo)
		res := GetProjectGitService().Commit(proj, "empty", false, nil, false, false)
		if res.Success || res.Error == nil || res.Error.Code != "NOTHING_TO_COMMIT" {
			t.Fatalf("空提交 = %+v", res)
		}
		if res.Error.Message != "nothing to commit, staged area is empty" {
			t.Fatalf("message = %q", res.Error.Message)
		}
		if res.Error.ExitCode == nil || *res.Error.ExitCode != 0 {
			t.Fatalf("exit_code = %v, want 0", res.Error.ExitCode)
		}
		if !strings.Contains(res.Error.Hint, "stage_all=true") {
			t.Fatalf("hint = %q", res.Error.Hint)
		}
	})
	t.Run("stage_all提交全部改动", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		proj := newGitTestProject(t, "proj_cm3", repo)
		writeGitTestFile(t, filepath.Join(repo, "a.txt"), "one\nchanged\n")
		writeGitTestFile(t, filepath.Join(repo, "u.txt"), "u\n")
		res := GetProjectGitService().Commit(proj, "feat: add u\n\nbody line", true, nil, false, false)
		if !res.Success || res.Error != nil {
			t.Fatalf("Commit = %+v", res)
		}
		if res.CommitHash == nil || *res.CommitHash == "" {
			t.Fatalf("CommitHash 为空")
		}
		wantHash := runGitTest(t, repo, "rev-parse", "--short", "HEAD")
		if *res.CommitHash != wantHash {
			t.Fatalf("CommitHash = %q, want %q", *res.CommitHash, wantHash)
		}
		if res.RepoStatus.IsDirty || res.RepoStatus.Staged != 0 || res.RepoStatus.Unstaged != 0 || res.RepoStatus.Untracked != 0 {
			t.Fatalf("提交后状态不干净: %+v", res.RepoStatus)
		}
		if res.PreviousBranch != nil {
			t.Fatalf("PreviousBranch 应为 nil: %v", *res.PreviousBranch)
		}
		if msg := runGitTest(t, repo, "log", "-1", "--format=%B"); !strings.Contains(msg, "body line") {
			t.Fatalf("多行 commit message 未保留: %q", msg)
		}
		files := runGitTest(t, repo, "show", "--name-only", "--format=", "HEAD")
		if !strings.Contains(files, "a.txt") || !strings.Contains(files, "u.txt") {
			t.Fatalf("提交文件清单不符: %q", files)
		}
		refreshed := GetProjectByID("proj_cm3", true)
		if refreshed.Git["is_dirty"] != false || refreshed.Git["status"] != "ready" {
			t.Fatalf("持久化快照不符: %+v", refreshed.Git)
		}
	})
	t.Run("paths指定暂存", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		proj := newGitTestProject(t, "proj_cm4", repo)
		writeGitTestFile(t, filepath.Join(repo, "x.txt"), "x\n")
		writeGitTestFile(t, filepath.Join(repo, "y.txt"), "y\n")
		res := GetProjectGitService().Commit(proj, "only x", false, []string{" x.txt "}, false, false)
		if !res.Success || res.Error != nil {
			t.Fatalf("Commit(paths) = %+v", res)
		}
		files := runGitTest(t, repo, "show", "--name-only", "--format=", "HEAD")
		if !strings.Contains(files, "x.txt") || strings.Contains(files, "y.txt") {
			t.Fatalf("提交文件清单不符: %q", files)
		}
		if res.RepoStatus.Untracked != 1 || !res.RepoStatus.IsDirty {
			t.Fatalf("未包含的 y.txt 应保持 untracked: %+v", res.RepoStatus)
		}
	})
	t.Run("使用预先暂存内容", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		proj := newGitTestProject(t, "proj_cm5", repo)
		writeGitTestFile(t, filepath.Join(repo, "a.txt"), "one\nchanged\n")
		runGitTest(t, repo, "add", "a.txt")
		res := GetProjectGitService().Commit(proj, "staged only", false, nil, false, false)
		if !res.Success || res.Error != nil {
			t.Fatalf("Commit(staged) = %+v", res)
		}
		if res.RepoStatus.IsDirty {
			t.Fatalf("提交后应干净: %+v", res.RepoStatus)
		}
	})
	t.Run("amend覆盖与仅改message", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		proj := newGitTestProject(t, "proj_cm6", repo)
		writeGitTestFile(t, filepath.Join(repo, "a.txt"), "one\nv2\n")
		res := GetProjectGitService().Commit(proj, "first", true, nil, false, false)
		if !res.Success {
			t.Fatalf("首次提交失败: %+v", res)
		}
		if count := runGitTest(t, repo, "rev-list", "--count", "HEAD"); count != "2" {
			t.Fatalf("提交数 = %s, want 2", count)
		}
		res = GetProjectGitService().Commit(proj, "amended message", false, nil, true, false)
		if !res.Success || res.Error != nil {
			t.Fatalf("amend 仅改 message = %+v", res)
		}
		if count := runGitTest(t, repo, "rev-list", "--count", "HEAD"); count != "2" {
			t.Fatalf("amend 后提交数 = %s, want 2", count)
		}
		if msg := runGitTest(t, repo, "log", "-1", "--format=%s"); msg != "amended message" {
			t.Fatalf("amend 后 message = %q", msg)
		}
	})
	t.Run("no_verify跳过hook", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		proj := newGitTestProject(t, "proj_cm7", repo)
		hook := filepath.Join(repo, ".git", "hooks", "pre-commit")
		writeGitTestFile(t, hook, "#!/bin/sh\nexit 1\n")
		if err := os.Chmod(hook, 0o755); err != nil {
			t.Fatal(err)
		}
		writeGitTestFile(t, filepath.Join(repo, "a.txt"), "one\nchanged\n")
		res := GetProjectGitService().Commit(proj, "hooked", true, nil, false, false)
		if res.Success || res.Error == nil || res.Error.Code != "GIT_COMMAND_FAILED" {
			t.Fatalf("hook 拒绝提交 = %+v", res)
		}
		if res.Error.Message != "git commit failed" || !strings.Contains(res.Error.Hint, "hooks") {
			t.Fatalf("错误字段不符: %+v", res.Error)
		}
		res = GetProjectGitService().Commit(proj, "bypass", true, nil, false, true)
		if !res.Success || res.Error != nil {
			t.Fatalf("no_verify 提交 = %+v", res)
		}
	})
	t.Run("transient拒绝", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		proj := newGitTestProject(t, "proj_cm8", repo)
		head := runGitTest(t, repo, "rev-parse", "HEAD")
		writeGitTestFile(t, filepath.Join(repo, ".git", "MERGE_HEAD"), head+"\n")
		res := GetProjectGitService().Commit(proj, "x", true, nil, false, false)
		if res.Success || res.Error == nil || res.Error.Code != "GIT_TRANSIENT_STATE" {
			t.Fatalf("transient commit = %+v", res)
		}
	})
}

// TestProjectGit_Push 验证 push 成功/upstream/显式分支/删除远端分支/参数校验/
// remote 不存在/detached/非法分支/非快进拒绝与 force-with-lease。
func TestProjectGit_Push(t *testing.T) {
	newProjectStoreTestEnv(t)
	t.Run("首个push设置upstream", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		remote := t.TempDir()
		runGitTest(t, remote, "init", "--bare", "-b", "main")
		runGitTest(t, repo, "remote", "add", "origin", remote)
		proj := newGitTestProject(t, "proj_ps1", repo)
		res := GetProjectGitService().Push(proj, "origin", nil, true, false, false)
		if !res.Success || res.Error != nil {
			t.Fatalf("Push = %+v", res)
		}
		if res.PushedRemote == nil || *res.PushedRemote != "origin" {
			t.Fatalf("PushedRemote = %v, want origin", res.PushedRemote)
		}
		if res.RepoStatus.Upstream == nil || *res.RepoStatus.Upstream != "origin/main" {
			t.Fatalf("Upstream = %v, want origin/main", res.RepoStatus.Upstream)
		}
		head := runGitTest(t, repo, "rev-parse", "HEAD")
		if got := runGitTest(t, remote, "rev-parse", "refs/heads/main"); got != head {
			t.Fatalf("远端 main = %s, want %s", got, head)
		}
		refreshed := GetProjectByID("proj_ps1", true)
		if refreshed.Git["status"] != "ready" || refreshed.Git["branch"] != "main" {
			t.Fatalf("持久化快照不符: %+v", refreshed.Git)
		}
	})
	t.Run("显式分支与删除远端分支", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		remote := t.TempDir()
		runGitTest(t, remote, "init", "--bare", "-b", "main")
		runGitTest(t, repo, "remote", "add", "origin", remote)
		runGitTest(t, repo, "branch", "feature")
		proj := newGitTestProject(t, "proj_ps2", repo)
		feature := "feature"
		res := GetProjectGitService().Push(proj, "origin", &feature, false, false, false)
		if !res.Success || res.Error != nil {
			t.Fatalf("Push(feature) = %+v", res)
		}
		if got := runGitTest(t, remote, "rev-parse", "refs/heads/feature"); got == "" {
			t.Fatalf("远端 feature 未创建")
		}
		res = GetProjectGitService().Push(proj, "origin", &feature, false, false, true)
		if !res.Success || res.Error != nil {
			t.Fatalf("Push(delete feature) = %+v", res)
		}
		cmd := exec.Command("git", "rev-parse", "--verify", "refs/heads/feature")
		cmd.Dir = remote
		cmd.Env = gitTestEnv()
		if err := cmd.Run(); err == nil {
			t.Fatalf("远端 feature 应已删除")
		}
	})
	t.Run("参数与分支校验", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		proj := newGitTestProject(t, "proj_ps3", repo)
		res := GetProjectGitService().Push(proj, "origin", nil, true, false, true)
		if res.Success || res.Error == nil || res.Error.Code != "BAD_REQUEST" || !strings.Contains(res.Error.Message, "delete is mutually exclusive") {
			t.Fatalf("delete+set_upstream = %+v", res)
		}
		res = GetProjectGitService().Push(proj, "origin", nil, false, true, true)
		if res.Success || res.Error == nil || res.Error.Code != "BAD_REQUEST" {
			t.Fatalf("delete+force = %+v", res)
		}
		res = GetProjectGitService().Push(proj, "", nil, false, false, false)
		if res.Success || res.Error == nil || res.Error.Code != "BAD_REQUEST" || res.Error.Message != "invalid remote: " {
			t.Fatalf("空 remote = %+v", res)
		}
		res = GetProjectGitService().Push(proj, "-oops", nil, false, false, false)
		if res.Success || res.Error == nil || res.Error.Code != "BAD_REQUEST" || res.Error.Message != "invalid remote: -oops" {
			t.Fatalf("负数 remote = %+v", res)
		}
		bad := "bad..name"
		res = GetProjectGitService().Push(proj, "origin", &bad, false, false, false)
		if res.Success || res.Error == nil || res.Error.Code != "BRANCH_INVALID" {
			t.Fatalf("非法分支 push = %+v", res)
		}
		if res.RepoStatus.Error != nil || res.RepoStatus.Branch == nil || *res.RepoStatus.Branch != "main" {
			t.Fatalf("非法分支 push RepoStatus 应为 pre_status: %+v", res.RepoStatus)
		}
	})
	t.Run("remote不存在", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		proj := newGitTestProject(t, "proj_ps4", repo)
		res := GetProjectGitService().Push(proj, "missing", nil, false, false, false)
		if res.Success || res.Error == nil || res.Error.Code != "REMOTE_NOT_FOUND" {
			t.Fatalf("Push(missing) = %+v", res)
		}
		if res.Error.Message != "remote not found: missing" {
			t.Fatalf("message = %q", res.Error.Message)
		}
		if res.Error.Hint != "请先添加远程: git remote add missing <url>" || res.Error.Retryable {
			t.Fatalf("错误字段不符: %+v", res.Error)
		}
		if res.Error.Command != "git remote get-url missing" {
			t.Fatalf("command = %q", res.Error.Command)
		}
	})
	t.Run("detached HEAD拒绝", func(t *testing.T) {
		repo := newGitTestRepo(t, true)
		runGitTest(t, repo, "checkout", "--detach", "HEAD")
		proj := newGitTestProject(t, "proj_ps5", repo)
		res := GetProjectGitService().Push(proj, "origin", nil, false, false, false)
		if res.Success || res.Error == nil || res.Error.Code != "DETACHED_HEAD" {
			t.Fatalf("detached push = %+v", res)
		}
		if res.Error.Hint != "请先切换到分支或显式传 branch 参数" {
			t.Fatalf("hint = %q", res.Error.Hint)
		}
	})
	t.Run("非快进拒绝与force-with-lease", func(t *testing.T) {
		bare := t.TempDir()
		runGitTest(t, bare, "init", "--bare", "-b", "main")
		repoA := newGitTestRepo(t, true)
		runGitTest(t, repoA, "remote", "add", "origin", bare)
		runGitTest(t, repoA, "push", "-u", "origin", "main")
		cloneParent := t.TempDir()
		runGitTest(t, cloneParent, "clone", bare, filepath.Join(cloneParent, "repoB"))
		repoB := filepath.Join(cloneParent, "repoB")
		runGitTest(t, repoB, "config", "user.email", "tester@example.com")
		runGitTest(t, repoB, "config", "user.name", "Tester")
		writeGitTestFile(t, filepath.Join(repoB, "b.txt"), "from b\n")
		runGitTest(t, repoB, "add", "b.txt")
		runGitTest(t, repoB, "commit", "-m", "from b")
		runGitTest(t, repoB, "push", "origin", "main")
		// A 同步远端跟踪引用后制造分叉提交。
		runGitTest(t, repoA, "fetch", "origin")
		writeGitTestFile(t, filepath.Join(repoA, "a2.txt"), "from a\n")
		projA := newGitTestProject(t, "proj_ps6", repoA)
		res := GetProjectGitService().Commit(projA, "from a", true, nil, false, false)
		if !res.Success {
			t.Fatalf("A 提交失败: %+v", res)
		}
		res = GetProjectGitService().Push(projA, "origin", nil, false, false, false)
		if res.Success || res.Error == nil || res.Error.Code != "PUSH_REJECTED" {
			t.Fatalf("非快进 push = %+v", res)
		}
		if res.Error.Command != "git push origin main" || res.Error.Retryable {
			t.Fatalf("错误字段不符: %+v", res.Error)
		}
		if !strings.Contains(res.Error.Hint, "non-fast-forward") {
			t.Fatalf("hint = %q", res.Error.Hint)
		}
		res = GetProjectGitService().Push(projA, "origin", nil, false, true, false)
		if !res.Success || res.Error != nil {
			t.Fatalf("force-with-lease push = %+v", res)
		}
		headA := runGitTest(t, repoA, "rev-parse", "HEAD")
		if got := runGitTest(t, bare, "rev-parse", "refs/heads/main"); got != headA {
			t.Fatalf("强推后远端 main = %s, want %s", got, headA)
		}
	})
	t.Run("空仓库push拒绝", func(t *testing.T) {
		repo := newGitTestRepo(t, false)
		remote := t.TempDir()
		runGitTest(t, remote, "init", "--bare", "-b", "main")
		runGitTest(t, repo, "remote", "add", "origin", remote)
		proj := newGitTestProject(t, "proj_ps7", repo)
		res := GetProjectGitService().Push(proj, "origin", nil, false, false, false)
		if res.Success || res.Error == nil || res.Error.Code != "PUSH_REJECTED" {
			t.Fatalf("空仓库 push = %+v", res)
		}
	})
}
