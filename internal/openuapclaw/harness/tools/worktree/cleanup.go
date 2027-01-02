package worktree

import (
	"context"
	"os"
	"regexp"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/sys_operation/cwd"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// ephemeralPatterns 临时 worktree slug 匹配模式。
// Python: EPHEMERAL_PATTERNS
var ephemeralPatterns = []*regexp.Regexp{
	// teammate-<成员名前8位hex字符>
	regexp.MustCompile(`^teammate-[0-9a-f]{8}$`),
	// agent-<7hex>（向后兼容）
	regexp.MustCompile(`^agent-[0-9a-f]{7}$`),
	// agent-<team>-<member>-<8hex>
	regexp.MustCompile(`^agent-[a-z0-9._-]{1,24}-[a-z0-9._-]{1,24}-[0-9a-f]{8}$`),
}

// ──────────────────────────── 导出函数 ────────────────────────────

// IsEphemeralSlug 检查 slug 是否匹配临时模式。
// Python: is_ephemeral_slug(slug)
func IsEphemeralSlug(slug string) bool {
	for _, p := range ephemeralPatterns {
		if p.MatchString(slug) {
			return true
		}
	}
	return false
}

// CleanupStaleWorktrees 清理过期的临时 worktree。
// Python: cleanup_stale_worktrees(config, backend, *, current_worktree_path)
//
// 安全策略（fail-closed）：
// 1. 只清理匹配 ephemeral pattern 的 slug
// 2. 跳过当前 session 的 worktree
// 3. 检查未提交变更（git status）
// 4. 检查未推送提交（git rev-list）
// 5. 任何检查失败 → 跳过
func CleanupStaleWorktrees(ctx context.Context, config WorktreeConfig, backend WorktreeBackend, currentWorktreePath string) (int, error) {
	currentCwd, cwdErr := cwd.GetCwd(ctx)
	if cwdErr != nil {
		return 0, cwdErr
	}
	repoRoot, err := findCanonicalGitRoot(ctx, currentCwd)
	if err != nil || repoRoot == "" {
		return 0, nil
	}

	workspace := cwd.GetWorkspace(ctx)
	if workspace == "" {
		return 0, nil
	}

	wtDir := WorktreesDir(workspace)
	entries, err := os.ReadDir(wtDir)
	if err != nil {
		return 0, nil
	}

	// Python: datetime.now(tz=timezone.utc) — 使用 UTC 时间对齐 Python
	cutoffTime := time.Now().UTC().Add(-time.Duration(config.CleanupAfterDays) * 24 * time.Hour)
	removed := 0

	for _, entry := range entries {
		slug := entry.Name()
		if !IsEphemeralSlug(slug) {
			continue
		}

		wtPath := wtDir + string(os.PathSeparator) + slug

		// 跳过当前 session 的 worktree
		if currentWorktreePath != "" && wtPath == currentWorktreePath {
			continue
		}

		// 检查修改时间
		info, err := os.Stat(wtPath)
		if err != nil {
			continue
		}
		if info.ModTime().After(cutoffTime) {
			continue
		}

		// Python: asyncio.gather — 并行执行安全检查。用 WaitGroup 而非 errgroup：
		// gather 默认不会因一个失败取消兄弟任务，故两项检查各自独立完成，
		// 错误在 wg.Wait() 后由下方调用方统一判定。
		var changes []string
		var changesErr error
		var unpushedResult *bool
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			changes, changesErr = statusPorcelain(ctx, wtPath)
		}()
		go func() {
			defer wg.Done()
			unpushedResult = hasUnpushedCommits(ctx, wtPath)
		}()
		wg.Wait()

		// 检查未提交变更
		if changesErr != nil || len(changes) > 0 {
			continue
		}

		// 检查未推送提交
		if unpushedResult == nil || *unpushedResult {
			continue
		}

		// Python cleanup.py:124 backend.remove(wt_path, repo_root) 默认 force=False
		if backend.Remove(ctx, wtPath, repoRoot, false) {
			removed++
		}
	}

	if removed > 0 {
		_ = worktreePrune(ctx, repoRoot)
	}

	return removed, nil
}
