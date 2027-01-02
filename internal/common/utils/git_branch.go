package utils

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// ──────────────────────────── 结构体 ────────────────────────────

// gitBranchCacheEntry 分支解析缓存条目
type gitBranchCacheEntry struct {
	// ts 缓存写入时间
	ts time.Time
	// branch 解析得到的分支名（失败为哨兵 "HEAD"）
	branch string
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// gitBranchCacheTTL 分支解析缓存有效期（对齐 Python _GIT_BRANCH_TTL_SECONDS=5.0）
	gitBranchCacheTTL = 5 * time.Second
	// gitBranchCommandTimeout git 命令超时（对齐 Python timeout=5）
	gitBranchCommandTimeout = 5 * time.Second
	// gitBranchSentinel 无法解析分支时的哨兵值（对齐 Python "HEAD"）
	gitBranchSentinel = "HEAD"
)

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// gitBranchCacheMu 保护 gitBranchCache 的互斥锁
	gitBranchCacheMu sync.Mutex
	// gitBranchCache project_dir → 缓存条目（对齐 Python _GIT_BRANCH_CACHE）
	gitBranchCache = make(map[string]gitBranchCacheEntry)
)

// ──────────────────────────── 导出函数 ────────────────────────────

// ResolveGitBranch 返回 project_dir 当前 git 分支，取不到时返回哨兵 "HEAD"。
// 结果按 project_dir 缓存数秒，避免频繁 spawn git 进程。
// Python: jiuwenswarm/common/utils.py:2406-2442 resolve_git_branch。
func ResolveGitBranch(projectDir string) string {
	if projectDir == "" {
		return gitBranchSentinel
	}
	if info, err := os.Stat(projectDir); err != nil || !info.IsDir() {
		return gitBranchSentinel
	}
	now := time.Now()
	gitBranchCacheMu.Lock()
	if cached, ok := gitBranchCache[projectDir]; ok && now.Sub(cached.ts) < gitBranchCacheTTL {
		gitBranchCacheMu.Unlock()
		return cached.branch
	}
	gitBranchCacheMu.Unlock()

	branch := gitBranchSentinel
	if gitBin, err := exec.LookPath("git"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), gitBranchCommandTimeout)
		cmd := exec.CommandContext(ctx, gitBin, "rev-parse", "--abbrev-ref", "HEAD")
		cmd.Dir = projectDir
		out, runErr := cmd.Output()
		cancel()
		if runErr == nil {
			if stripped := strings.TrimSpace(string(out)); stripped != "" {
				branch = stripped
			}
		}
	}

	gitBranchCacheMu.Lock()
	gitBranchCache[projectDir] = gitBranchCacheEntry{ts: now, branch: branch}
	gitBranchCacheMu.Unlock()
	return branch
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// resetGitBranchCache 清空分支缓存（供测试使用）。
func resetGitBranchCache() {
	gitBranchCacheMu.Lock()
	gitBranchCache = make(map[string]gitBranchCacheEntry)
	gitBranchCacheMu.Unlock()
}
