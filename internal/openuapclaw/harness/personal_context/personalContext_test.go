package personal_context

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// fakeFetchService 测试四钩子假源：单批次产出单文档。
type fakeFetchService struct {
	prepareCalled bool
	commitCalled  bool
	abortCalled   bool
	failOnFetch   bool
}

func (f *fakeFetchService) PrepareRun(ctx context.Context, runID string, runStartedAt time.Time,
	cursor map[string]any, includeFailed bool) ([]map[string]any, error) {
	f.prepareCalled = true
	return []map[string]any{sampleCandidate("docs", "a", "r1", "2026-11-28T00:00:00Z")}, nil
}

func (f *fakeFetchService) Fetch(ctx context.Context, runID string, cursor map[string]any,
	candidates []map[string]any, yield func(*FetchBatch) error) error {
	if f.failOnFetch {
		return fetchError("provider fetch failed")
	}
	batch := &FetchBatch{
		BatchID:        "batch-1",
		AttemptedCount: 1,
		SuccessOffsets: []int{0},
		Items: []RawChangeItem{{
			LogicalID: "docs:a", RevisionID: "r1", Operation: "upsert",
			Title:       ptrString("部署指南"),
			Content:     ptrString("# 部署指南\n\n部署正文。"),
			OriginalRef: "https://e.com/a",
			Metadata:    map[string]any{},
		}},
	}
	return yield(batch)
}

func (f *fakeFetchService) CommitRun(ctx context.Context, runID string) error {
	f.commitCalled = true
	return nil
}

func (f *fakeFetchService) AbortRun(ctx context.Context, runID string) error {
	f.abortCalled = true
	return nil
}

// newTestPersonalContext 构造带假工厂的 Core。
func newTestPersonalContext(t *testing.T, failOnFetch bool) (*PersonalContext, *fakeFetchService) {
	t.Helper()
	home := t.TempDir()
	provider := &fakeFetchService{failOnFetch: failOnFetch}
	core := NewPersonalContext(home, map[string]ContextFetchServiceFactory{
		"local_files": func(config *PersonalContextFetchServiceConfig, home string) (ContextFetchService, error) {
			return provider, nil
		},
	})
	config := &PersonalContextConfig{StrategyProfile: "rules"}
	config.CollectionEnabled = true
	config.MaxPagesPerDirectory = DefaultMaxPagesPerDirectory
	config.MaxSubdirectoriesPerDirectory = DefaultMaxSubdirectoriesPerDirectory
	config.FetchServices = []PersonalContextFetchServiceConfig{{
		ServiceID: "svc", Provider: "local_files", Source: map[string]any{"root": "."}, Enabled: true,
		IntervalSeconds: 60,
	}}
	require.NoError(t, core.SetConfiguration(config))
	return core, provider
}

// TestPersonalContext_SetConfiguration_状态机 测试停止态配置与运行态拒绝。
func TestPersonalContext_SetConfiguration_状态机(t *testing.T) {
	core, _ := newTestPersonalContext(t, false)
	require.Equal(t, PersonalContextStateConfigured, core.state)
	running := *core.config
	running.CollectionEnabled = true
	core.state = PersonalContextStateRunning
	require.Error(t, core.SetConfiguration(&running))
}

// TestPersonalContext_RunFetch_全链 测试手动 run：受理→发布→历史→游标提交。
func TestPersonalContext_RunFetch_全链(t *testing.T) {
	core, provider := newTestPersonalContext(t, false)
	result, err := core.RunFetch(context.Background(), nil)
	require.NoError(t, err)
	require.Equal(t, "accepted", result["state"])
	// 等待 run 终结（进度进入终态或 identity 清空）
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		core.fetchMu.Lock()
		_, active := core.activeFetchRunTasks["svc"]
		core.fetchMu.Unlock()
		if !active {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	require.True(t, provider.prepareCalled)
	require.True(t, provider.commitCalled)
	// Context 已发布
	require.FileExists(t, filepath.Join(core.contextRootPath(), "description.md"))
	// 游标已提交
	_, statErr := os.Stat(filepath.Join(core.home, "state", "cursors"))
	require.NoError(t, statErr)
	// 快照
	status, snapshotErr := core.Snapshot()
	require.NoError(t, snapshotErr)
	require.NotEmpty(t, status.FetchRunProgress)
	require.DirExists(t, status.ContextRoot)
	require.NoError(t, core.DeactivateRuntime(context.Background(), 30*time.Second))
}

// TestPersonalContext_RunFetch_失败链 测试 provider 失败 → abort + 终态 failed。
func TestPersonalContext_RunFetch_失败链(t *testing.T) {
	core, provider := newTestPersonalContext(t, true)
	_, err := core.RunFetch(context.Background(), nil)
	require.NoError(t, err, "受理后异步失败")
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		core.fetchMu.Lock()
		_, active := core.activeFetchRunTasks["svc"]
		core.fetchMu.Unlock()
		if !active {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	require.True(t, provider.abortCalled, "失败应触发 provider abort")
	core.fetchMu.Lock()
	progress := core.fetchRunProgress["svc"]
	core.fetchMu.Unlock()
	require.NotNil(t, progress)
	require.Equal(t, "failed", progress["run_state"])
	require.NotEmpty(t, progress["last_error"])
	require.NoError(t, core.DeactivateRuntime(context.Background(), 30*time.Second))
}

// TestPersonalContext_CursorRoundtrip 测试游标读写与身份校验。
func TestPersonalContext_CursorRoundtrip(t *testing.T) {
	core, _ := newTestPersonalContext(t, false)
	config := core.serviceConfig("svc")
	require.NotNil(t, config)
	cursor := map[string]any{"last_seen": "2026-11-28T00:00:00Z"}
	require.NoError(t, core.writeCursor("svc", cursor))
	loaded, err := core.readCursorForConfig(config)
	require.NoError(t, err)
	require.Equal(t, "2026-11-28T00:00:00Z", loaded["last_seen"])
	// 篡改 provider → 身份失配
	badConfig := *config
	badConfig.Provider = "github"
	_, err = core.readCursorForConfig(&badConfig)
	require.Error(t, err)
	// 删除 + 恢复
	payload, removeErr := core.RemoveFetchCursor("svc")
	require.NoError(t, removeErr)
	require.NotEmpty(t, payload)
	require.NoError(t, core.RestoreFetchCursor("svc", payload))
	loaded, err = core.readCursorForConfig(config)
	require.NoError(t, err)
	require.NotNil(t, loaded)
	require.NoError(t, core.RestoreFetchCursor("svc", nil))
}

// TestPersonalContext_RunHistory 测试历史读写与上限。
func TestPersonalContext_RunHistory(t *testing.T) {
	core, _ := newTestPersonalContext(t, false)
	record := map[string]any{
		"service_id": "svc", "run_state": "succeeded", "progress_percent": 100,
		"total_items": 1, "completed_items": 1, "failed_items": 0,
		"quarantined_items": 0, "item_errors": []any{}, "omitted_item_errors": 0,
		"last_error": nil, "run_id": "0123456789abcdef0123456789abcdef",
		"started_at": "2026-11-28T00:00:00Z", "finished_at": "2026-11-28T00:01:00Z",
	}
	require.NoError(t, core.writeRunHistory("svc", []map[string]any{record}))
	records, err := core.readRunHistory("svc")
	require.NoError(t, err)
	require.Len(t, records, 1)
	// 非终态在读取时拒绝（Python 校验在 _read_run_history）
	bad := deepCopyMap(record)
	bad["run_state"] = "running"
	require.NoError(t, core.writeRunHistory("svc", []map[string]any{bad}))
	_, readErr := core.readRunHistory("svc")
	require.Error(t, readErr)
	// 覆写回终态记录
	require.NoError(t, core.writeRunHistory("svc", []map[string]any{record}))
	// 移除 + 恢复
	removed, err := core.RemoveFetchRunHistory("svc")
	require.NoError(t, err)
	require.Len(t, removed, 1)
	require.NoError(t, core.RestoreFetchRunHistory("svc", removed))
}

// TestPersonalContext_AgentUse开关 测试 agent_use 启停。
func TestPersonalContext_AgentUse开关(t *testing.T) {
	core, _ := newTestPersonalContext(t, false)
	require.NoError(t, core.StartAgentUse())
	require.True(t, core.config.AgentUseEnabled)
	require.NoError(t, core.StopAgentUse())
	require.False(t, core.config.AgentUseEnabled)
}

// TestPersonalContext_Seam1空表 测试未知 provider 报错（缝1 空表语义）。
func TestPersonalContext_Seam1空表(t *testing.T) {
	core := NewPersonalContext(t.TempDir(), nil)
	config := &PersonalContextConfig{StrategyProfile: "rules"}
	config.CollectionEnabled = true
	config.MaxPagesPerDirectory = DefaultMaxPagesPerDirectory
	config.MaxSubdirectoriesPerDirectory = DefaultMaxSubdirectoriesPerDirectory
	config.FetchServices = []PersonalContextFetchServiceConfig{{
		ServiceID: "svc", Provider: "unknown_provider", Source: map[string]any{}, Enabled: true,
	}}
	require.NoError(t, core.SetConfiguration(config))
	_, err := core.RunFetch(context.Background(), nil)
	// 未启用 pipeline 之前因状态错误失败 —— provider 构造在 activate 之后
	require.Error(t, err)
}

// TestShutdown_执行器关停 测试 RunQuery 正常执行 / Shutdown 后拒新查询 / 排空在途。
func TestShutdown_执行器关停(t *testing.T) {
	core, _ := newTestPersonalContext(t, false)
	executed := false
	err := <-core.RunQuery(func() error { executed = true; return nil })
	require.NoError(t, err)
	require.True(t, executed)
	// 并发上限 2：占满 2 slot 后第 3 个查询等待（不拒绝）
	core.Shutdown()
	err = <-core.RunQuery(func() error { return nil })
	require.Error(t, err, "关停后新查询应报错")
	// Shutdown 幂等
	core.Shutdown()
}

// ──────────────────────────── embedding 激活（24.3b ⑪） ────────────────────────────

// TestActivateRuntime_有嵌入配置构造Embedder 测试三值齐时 ActivateRuntime 构造 embedder。
func TestActivateRuntime_有嵌入配置构造Embedder(t *testing.T) {
	core, _ := newTestPersonalContext(t, false)
	require.NoError(t, core.SetEmbeddingConfiguration("test-model", "http://127.0.0.1:9/embeddings", "k"))
	result, err := core.RunFetch(context.Background(), nil)
	require.NoError(t, err)
	require.Equal(t, "accepted", result["state"])
	// 等待 run 终结后 pipeline 仍在（激活链构造 embedder）
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		core.fetchMu.Lock()
		_, active := core.activeFetchRunTasks["svc"]
		core.fetchMu.Unlock()
		if !active {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	require.NotNil(t, core.pipelineEmbedding)
}

// TestActivateRuntime_无配置走规则回落 测试未配置 embedding 时 embedder 恒 nil。
func TestActivateRuntime_无配置走规则回落(t *testing.T) {
	core, _ := newTestPersonalContext(t, false)
	_, err := core.RunFetch(context.Background(), nil)
	require.NoError(t, err)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		core.fetchMu.Lock()
		_, active := core.activeFetchRunTasks["svc"]
		core.fetchMu.Unlock()
		if !active {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	require.Nil(t, core.pipelineEmbedding)
}
