package lite

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/workspace"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ──────────────────────────── 枚举 ────────────────────────────

// ──────────────────────────── 常量 ────────────────────────────

const (
	// deadlockGuardTimeout 同步操作超时上限（正常耗时 < 100ms，超时即判定自锁）
	deadlockGuardTimeout = 15 * time.Second
)

// ──────────────────────────── 全局变量 ────────────────────────────

// ──────────────────────────── 导出函数 ────────────────────────────

// TestManagerSync_索引文件不自锁 回归：indexFile 在事务内不得再向连接池取连接。
// 背景：SQLite 连接池上限为 1（对齐 Python 单连接语义），indexFile 曾用
// BeginTx 占住唯一连接后再通过 m.db.Exec / m.db.BeginTx 取第二条连接，
// 导致 Sync 永久阻塞。修复后事务贯穿（indexChunkWithTx / getEmbeddingWithTx）。
func TestManagerSync_索引文件不自锁(t *testing.T) {
	mgr, cmDir, cleanup := newDeadlockGuardManager(t)
	defer cleanup()

	memFile := filepath.Join(cmDir, "note.md")
	body := "---\nname: Note\ndescription: guard\ntype: user\n---\n\ncontent for indexing\n"
	if err := os.WriteFile(memFile, []byte(body), 0o644); err != nil {
		t.Fatalf("写入记忆文件失败: %v", err)
	}

	runWithTimeout(t, "Sync(force)", func() error {
		return mgr.Sync(context.Background(), "unit-guard", true)
	})

	status := mgr.Status()
	if status == nil || status.Files < 1 {
		t.Fatalf("索引后 files 应 ≥ 1，实际 %+v", status)
	}
	if status.Chunks < 1 {
		t.Fatalf("索引后 chunks 应 ≥ 1，实际 %+v", status)
	}
}

// TestManagerSync_删除文件不自锁 回归：清理失效索引时不得持有 rows 再开事务。
// 背景：syncMemoryFiles 曾在 rows 未关闭（占用唯一连接）时调用
// removeFileFromIndex（内部 BeginTx），导致 Sync 永久阻塞。修复后先
// collectStalePaths 读完并关闭 rows，再逐个删除。
func TestManagerSync_删除文件不自锁(t *testing.T) {
	mgr, cmDir, cleanup := newDeadlockGuardManager(t)
	defer cleanup()

	memFile := filepath.Join(cmDir, "note.md")
	body := "---\nname: Note\ndescription: guard\ntype: user\n---\n\ncontent for indexing\n"
	if err := os.WriteFile(memFile, []byte(body), 0o644); err != nil {
		t.Fatalf("写入记忆文件失败: %v", err)
	}
	runWithTimeout(t, "Sync(force) 首次索引", func() error {
		return mgr.Sync(context.Background(), "unit-guard-add", true)
	})

	if err := os.Remove(memFile); err != nil {
		t.Fatalf("删除记忆文件失败: %v", err)
	}
	runWithTimeout(t, "Sync(force) 清理失效索引", func() error {
		return mgr.Sync(context.Background(), "unit-guard-remove", true)
	})

	status := mgr.Status()
	if status != nil && status.Files != 0 {
		t.Fatalf("删除后 files 应清零，实际 %+v", status)
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// newDeadlockGuardManager 构造临时目录下的真实 manager（关闭 watcher 与定时同步，
// 保证 Sync 只由测试显式驱动）。
func newDeadlockGuardManager(t *testing.T) (MemoryIndexManager, string, func()) {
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
		AgentID:   "unit_deadlock_guard",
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

// runWithTimeout 在 goroutine 中执行同步操作，超时即判定自锁并失败。
func runWithTimeout(t *testing.T, name string, fn func() error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("%s 返回错误: %v", name, err)
		}
	case <-time.After(deadlockGuardTimeout):
		t.Fatalf("%s 超时 %v，疑似在事务内二次获取连接导致自锁", name, deadlockGuardTimeout)
	}
}

// TestStatus_报真实Provider而非配置值 回归：embed 缺 key 时 CreateEmbeddingProvider
// 会静默降级成 mock，而 status 曾取 settings 的 provider/model，于是 memory_search
// 依然返回 provider=openai_compatible/model=text-embedding-v3，排查时误以为
// 「检索已按配置生效」，实际跑的是随机向量。
// Python: status() 返回 self.provider.id / self.provider.model（实例值）。
func TestStatus_报真实Provider而非配置值(t *testing.T) {
	root := t.TempDir()
	ws := workspace.NewWorkspace(root, "cn")
	nodePath := ws.GetNodePath("memory")
	if nodePath == nil {
		t.Fatal("Workspace 应包含 memory 节点")
	}
	memDir := *nodePath
	if err := os.MkdirAll(memDir, 0o755); err != nil {
		t.Fatalf("创建 memory 目录失败: %v", err)
	}

	settings := CreateMemorySettings(memDir, nil)
	settings.Sync.Watch = false
	settings.Sync.IntervalMinutes = 0

	// EmbeddingConfig 为 nil 且 fallback 为空 → 不配 embedding，进入 FTS5-only 模式
	// （E-03：不再静默回落 mock，否则伪随机向量会污染检索结果）
	mgr, err := GetMemoryIndexManager(MemoryManagerParams{
		AgentID:         "unit_status_provider",
		Workspace:       ws,
		Settings:        settings,
		EmbeddingConfig: nil,
		NodeName:        "memory",
		Ctx:             context.Background(),
	})
	if err != nil {
		t.Fatalf("初始化 manager 失败: %v", err)
	}
	defer func() {
		_ = mgr.Close()
		ClearMemoryManagerCache()
	}()

	status := mgr.Status()
	if status == nil || !status.Available {
		t.Fatalf("Status 应可用，实际: %+v", status)
	}
	// 未配置 embedding 时 status 报空 provider/model，而不是 settings 里的配置值——
	// 否则排查者会以为"已配置 embedding"。
	if status.Provider != "" || status.Model != "" {
		t.Errorf("未配置 embedding 时 status 不应报 provider/model，实际: %q/%q（配置值是 %q/%q）",
			status.Provider, status.Model, settings.Provider, settings.Model)
	}
}
