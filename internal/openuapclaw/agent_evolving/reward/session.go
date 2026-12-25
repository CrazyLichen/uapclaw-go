package reward

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// SessionsRoot JiuwenSwarm 会话目录（session.py:8-11 sessions_root）。
func SessionsRoot() string {
	home := os.Getenv("JIUWENSWARM_HOME")
	if home == "" {
		userHome, _ := os.UserHomeDir()
		home = filepath.Join(userHome, ".jiuwenswarm")
	}
	return filepath.Join(home, "agent", "sessions")
}

// LatestSessionHistory 最近写入的会话 history.jsonl：正在评估的那次会话
// （session.py:14-19 latest_session_history）。
func LatestSessionHistory() (string, error) {
	root := SessionsRoot()
	matches, _ := filepath.Glob(filepath.Join(root, "*", "history.jsonl"))
	if len(matches) == 0 {
		return "", fmt.Errorf("no JiuwenSwarm session history under %s", root)
	}
	type entry struct {
		path  string
		mtime int64
	}
	entries := make([]entry, 0, len(matches))
	for _, path := range matches {
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		entries = append(entries, entry{path, info.ModTime().UnixNano()})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].mtime > entries[j].mtime })
	if len(entries) == 0 {
		return "", fmt.Errorf("no JiuwenSwarm session history under %s", root)
	}
	return entries[0].path, nil
}
