package archive

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/swarm/runtime/session/lifecycle"
)

// lifecycle 批量方法（project_session_inventory/project_sessions/cron_sessions/
// delete_cron_sessions/project_batch，对齐 session_archive.py:1521-1744）单测。

// TestProjectSessionInventory_按项目筛选 验证双根扫描与项目匹配。
func TestProjectSessionInventory_按项目筛选(t *testing.T) {
	setupRoot(t)
	makeSession(t, "inv_a", map[string]any{"session_id": "inv_a", "project_id": "proj1"})
	makeSession(t, "inv_b", map[string]any{"session_id": "inv_b", "project_id": "proj2"})
	// cron 会话也算成员（inventory 不筛 cron，筛在 project_batch）
	makeSession(t, "cron_job1", map[string]any{"session_id": "cron_job1", "project_id": "proj1", "cron_id": "job1"})

	service := NewService(&stubRuntime{}, "owner-inv")
	defer service.Close()

	items := service.ProjectSessionInventory("proj1")
	if len(items) != 2 {
		t.Fatalf("proj1 应匹配 2 个会话，实际 %d: %+v", len(items), items)
	}
	for _, item := range items {
		if !item.Active {
			t.Errorf("%s 应位于活跃区", item.SessionID)
		}
	}
}

// TestProjectBatch_归档筛选 cron/心跳会话不参与批量归档。
func TestProjectBatch_归档筛选(t *testing.T) {
	setupRoot(t)
	makeSession(t, "batch_a", map[string]any{"session_id": "batch_a", "project_id": "projB"})
	makeSession(t, "cron_j9", map[string]any{"session_id": "cron_j9", "project_id": "projB", "cron_id": "j9"})
	makeSession(t, "heartbeat_x", map[string]any{"session_id": "heartbeat_x", "project_id": "projB"})

	service := NewService(&stubRuntime{}, "owner-batch")
	service.SetFlushers(stubFlusher{result: true}, stubFlusher{result: true})
	defer service.Close()

	result, err := service.ProjectBatch(context.Background(), "projB", "archive", "ch-1")
	if err != nil {
		t.Fatalf("ProjectBatch 不应报错: %v", err)
	}
	if got, _ := result["succeeded_count"].(int); got != 1 {
		t.Fatalf("只应归档 batch_a（cron/心跳排除），succeeded=%v", result["succeeded_count"])
	}
	waitFor(t, func() bool {
		operation, _ := lifecycle.State("session", "batch_a")["operation"].(map[string]any)
		return operationStatus(operation) == lifecycle.OperationStatusCompleted
	})
	if _, statErr := os.Stat(filepath.Join(lifecycle.GetAgentSessionsDir(), "batch_a")); !os.IsNotExist(statErr) {
		t.Fatal("batch_a 目录应已被 finalizer 搬走")
	}
}

// TestProjectBatch_未知动作报BAD_REQUEST。
func TestProjectBatch_未知动作(t *testing.T) {
	setupRoot(t)
	service := NewService(&stubRuntime{}, "owner-bad")
	defer service.Close()

	_, err := service.ProjectBatch(context.Background(), "default", "purge", "ch-1")
	if lcErr, ok := err.(*lifecycle.LifecycleError); !ok || lcErr.Code != "BAD_REQUEST" {
		t.Errorf("应为 BAD_REQUEST，实际 %v", err)
	}
}

// TestDeleteCronSessions_分组与保序 cron 会话删除按扫描序返回。
func TestDeleteCronSessions_分组与保序(t *testing.T) {
	setupRoot(t)
	makeSession(t, "cron_k1", map[string]any{"session_id": "cron_k1", "cron_id": "k1", "project_id": "pd1"})
	makeSession(t, "cron_t1_k1", map[string]any{"session_id": "cron_t1_k1", "project_id": "pd1"})
	makeSession(t, "other", map[string]any{"session_id": "other", "project_id": "pd1"})

	service := NewService(&stubRuntime{}, "owner-cron")
	service.SetFlushers(stubFlusher{result: true}, stubFlusher{result: true})
	defer service.Close()

	result, err := service.DeleteCronSessions(context.Background(), "k1", "ch-1")
	if err != nil {
		t.Fatalf("DeleteCronSessions 不应报错: %v", err)
	}
	if got, _ := result["succeeded_count"].(int); got != 2 {
		t.Errorf("应恰好删除 2 个 cron 会话，实际 %v", result["succeeded_count"])
	}
	results, _ := result["results"].([]map[string]any)
	if len(results) != 2 {
		t.Fatalf("results 应为 2 条，实际 %d", len(results))
	}
	// 保序：cron_k1 在目录序先于 cron_t1_k1（ReadDir 字典序 cron_k1 < cron_t1_k1）
	if results[0]["session_id"] != "cron_k1" {
		t.Errorf("首条应为 cron_k1（保序），实际 %v", results[0]["session_id"])
	}
	// 非 cron 会话不受影响
	if _, statErr := os.Stat(filepath.Join(lifecycle.GetAgentSessionsDir(), "other")); statErr != nil {
		t.Fatal("other 会话不应被删除")
	}
}

// TestCronSessions_目录名约定 目录名匹配不依赖元数据。
func TestCronSessions_目录名约定(t *testing.T) {
	setupRoot(t)
	makeSession(t, "cron_m1", nil) // 无 cron_id 元数据
	makeSession(t, "plain", nil)

	service := NewService(&stubRuntime{}, "owner-cronname")
	defer service.Close()

	ids := service.CronSessions("m1")
	if len(ids) != 1 || ids[0] != "cron_m1" {
		t.Errorf("应仅匹配 cron_m1，实际 %v", ids)
	}
}

// TestDeleteCronSessions_等待finalizer收敛 目录删除异步完成。
func TestDeleteCronSessions_等待finalizer收敛(t *testing.T) {
	setupRoot(t)
	makeSession(t, "cron_w1", map[string]any{"session_id": "cron_w1", "cron_id": "w1", "project_id": "pw"})
	// Python: runtime.delete_session 物理删目录；stub 同步该语义。
	runtime := &stubRuntime{}
	service := NewService(runtimeStubWithDirRemoval{runtime}, "owner-wait")
	service.SetFlushers(stubFlusher{result: true}, stubFlusher{result: true})
	defer service.Close()

	if _, err := service.DeleteCronSessions(context.Background(), "w1", "ch-1"); err != nil {
		t.Fatalf("不应报错: %v", err)
	}
	waitFor(t, func() bool {
		operation, _ := lifecycle.State("session", "cron_w1")["operation"].(map[string]any)
		return operationStatus(operation) == lifecycle.OperationStatusCompleted
	})
	if _, statErr := os.Stat(filepath.Join(lifecycle.GetAgentSessionsDir(), "cron_w1")); !os.IsNotExist(statErr) {
		t.Fatal("cron_w1 目录应已被 finalizer 删除")
	}
}

// runtimeStubWithDirRemoval 在 stubRuntime 上补物理删除语义
// （Python runtime.delete_session 含目录删除）。
type runtimeStubWithDirRemoval struct {
	inner *stubRuntime
}

// DeleteSession 记录调用并删除会话目录。
func (r runtimeStubWithDirRemoval) DeleteSession(ctx context.Context, channelID, sessionID string) error {
	if err := r.inner.DeleteSession(ctx, channelID, sessionID); err != nil {
		return err
	}
	return os.RemoveAll(filepath.Join(lifecycle.GetAgentSessionsDir(), sessionID))
}
