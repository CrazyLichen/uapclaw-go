package lite

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/workspace"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// TestIndexFile_FTS按rowid删旧行 T-09 A1 回归：contentless FTS 表不存列值，
// 按 path 过滤删不掉行；须先 SELECT rowid 再按 rowid 删，否则文件更新后 FTS
// 死行无界增长。
//
// 构造：首次索引切出多个 chunk（rowid 1..N）；内容改小后只剩 1 个 chunk，
// 新 chunk 复用 rowid 1 并覆盖 FTS 旧行。若旧 T-09 代码（按 path 删 FTS）仍在，
// FTS 会残留 rowid 2..N 共 N-1 行死行；修复后 FTS 行数应等于 chunks 行数。
func TestIndexFile_FTS按rowid删旧行(t *testing.T) {
	mgr, cmDir, cleanup := newFtsRowIDManager(t)
	defer cleanup()

	m := mgr.(*memoryIndexManager)
	if !m.ftsAvailable {
		t.Skip("当前环境 FTS5 不可用，跳过")
	}

	memFile := filepath.Join(cmDir, "note.md")
	// 首次索引：内容足够长，切成多个 chunk
	big := ""
	for i := 0; i < 400; i++ {
		big += fmt.Sprintf("alpha line %d with some more words to fill tokens\n", i)
	}
	if err := os.WriteFile(memFile, []byte(big), 0o644); err != nil {
		t.Fatalf("写入记忆文件失败: %v", err)
	}
	if err := mgr.Sync(context.Background(), "unit-fts", true); err != nil {
		t.Fatalf("首次 Sync 失败: %v", err)
	}
	countAfterFirst := ftsRowCount(t, m)
	if countAfterFirst < 2 {
		t.Fatalf("首次索引后 FTS 应 >= 2 行（多 chunk），实际 %d", countAfterFirst)
	}

	// 内容改小后重新索引（触发 indexFile 的旧索引清理路径）
	if err := os.WriteFile(memFile, []byte("beta one\n"), 0o644); err != nil {
		t.Fatalf("改写记忆文件失败: %v", err)
	}
	if err := mgr.Sync(context.Background(), "unit-fts", true); err != nil {
		t.Fatalf("二次 Sync 失败: %v", err)
	}
	countAfterSecond := ftsRowCount(t, m)
	chunkCount := chunkRowCount(t, m)

	// FTS 行数应等于 chunks 行数（旧行已删干净，无死行残留）
	if countAfterSecond != chunkCount {
		t.Fatalf("FTS 行数 %d 应等于 chunks 行数 %d（旧 FTS 行未删净）", countAfterSecond, chunkCount)
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// newFtsRowIDManager 构造真实管理的 manager（关 watcher/定时同步，显式驱动）。
func newFtsRowIDManager(t *testing.T) (MemoryIndexManager, string, func()) {
	t.Helper()
	root := t.TempDir()
	ws := workspace.NewWorkspace(root, "cn")
	nodePath := ws.GetNodePath("coding_memory")
	if nodePath == nil {
		t.Fatal("Workspace 应包含 coding_memory 节点")
	}
	cmDir := *nodePath
	if err := os.MkdirAll(cmDir, 0o755); err != nil {
		t.Fatalf("创建 coding_memory 目录失败: %v", err)
	}

	settings := CreateMemorySettings(cmDir, nil)
	settings.Sync.Watch = false
	settings.Sync.IntervalMinutes = 0

	mgr, err := GetMemoryIndexManager(MemoryManagerParams{
		AgentID:   "unit_fts_rowid",
		Workspace: ws,
		Settings:  settings,
		NodeName:  "coding_memory",
		Ctx:       context.Background(),
	})
	if err != nil {
		t.Fatalf("初始化 manager 失败: %v", err)
	}
	return mgr, cmDir, func() {
		_ = mgr.Close()
		ClearMemoryManagerCache()
	}
}

// ftsRowCount 返回 chunks_fts 当前行数。
func ftsRowCount(t *testing.T, m *memoryIndexManager) int {
	t.Helper()
	var n int
	if err := m.db.QueryRow("SELECT COUNT(*) FROM " + ftsTable).Scan(&n); err != nil {
		t.Fatalf("统计 FTS 行数失败: %v", err)
	}
	return n
}

// chunkRowCount 返回 chunks 当前行数。
func chunkRowCount(t *testing.T, m *memoryIndexManager) int {
	t.Helper()
	var n int
	if err := m.db.QueryRow("SELECT COUNT(*) FROM chunks").Scan(&n); err != nil {
		t.Fatalf("统计 chunks 行数失败: %v", err)
	}
	return n
}
