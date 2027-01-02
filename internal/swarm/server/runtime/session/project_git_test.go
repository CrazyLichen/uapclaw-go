package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
