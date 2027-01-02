package utils

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestResolveGitBranch_非目录或缺失返回HEAD 验证空路径与不存在目录返回哨兵。
func TestResolveGitBranch_非目录或缺失返回HEAD(t *testing.T) {
	if got := ResolveGitBranch(""); got != "HEAD" {
		t.Errorf("空路径 = %q, 期望 HEAD", got)
	}
	if got := ResolveGitBranch(filepath.Join(t.TempDir(), "missing")); got != "HEAD" {
		t.Errorf("不存在目录 = %q, 期望 HEAD", got)
	}
}

// TestResolveGitBranch_非git目录返回HEAD 验证普通目录（含非法 HEAD 文件）回退 HEAD。
func TestResolveGitBranch_非git目录返回HEAD(t *testing.T) {
	dir := t.TempDir()
	resetGitBranchCache()
	defer resetGitBranchCache()
	if got := ResolveGitBranch(dir); got != "HEAD" {
		t.Errorf("非 git 目录 = %q, 期望 HEAD", got)
	}
}

// TestResolveGitBranch_读取HEAD分支并缓存 在真实 git 仓库中验证分支解析与缓存。
func TestResolveGitBranch_读取HEAD分支并缓存(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git 不可用，跳过")
	}
	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command(gitBin, args...)
		cmd.Dir = dir
		if out, runErr := cmd.CombinedOutput(); runErr != nil {
			t.Fatalf("git %v 失败: %v: %s", args, runErr, out)
		}
	}
	runGit("init", "-q")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatalf("写入测试文件失败: %v", err)
	}
	runGit("add", ".")
	runGit("commit", "-q", "-m", "init")
	runGit("checkout", "-q", "-b", "feat-unit")

	resetGitBranchCache()
	defer resetGitBranchCache()
	if got := ResolveGitBranch(dir); got != "feat-unit" {
		t.Errorf("分支 = %q, 期望 feat-unit", got)
	}

	// 切换分支后仍命中 5s 缓存
	runGit("checkout", "-q", "-b", "other")
	if got := ResolveGitBranch(dir); got != "feat-unit" {
		t.Errorf("缓存命中后期望 feat-unit, 实际 %q", got)
	}

	// 清缓存后读到新分支
	resetGitBranchCache()
	if got := ResolveGitBranch(dir); got != "other" {
		t.Errorf("清缓存后期望 other, 实际 %q", got)
	}
}
