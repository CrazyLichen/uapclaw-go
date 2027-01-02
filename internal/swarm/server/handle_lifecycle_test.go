package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	sessionpkg "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/session"
	"github.com/uapclaw/uapclaw-go/internal/swarm/runtime/session/lifecycle"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	swarmsession "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// lifecycleReq 构造 project.lifecycle 测试请求。
func lifecycleReq(params map[string]any) *schema.AgentRequest {
	raw, _ := json.Marshal(params)
	return schema.NewAgentRequest("req-lc-1", "web", schema.ReqMethodProjectLifecycle, raw)
}

// writeLifecycleResource 写入 lifecycle/resources 资源文件。
func writeLifecycleResource(t *testing.T, agentRoot, fileName string, value map[string]any) {
	t.Helper()
	directory := filepath.Join(agentRoot, "lifecycle", "resources")
	require.NoError(t, os.MkdirAll(directory, 0o755))
	raw, err := json.Marshal(value)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(directory, fileName), raw, 0o644))
}

// lifecycleProjectsByID 把 inventory payload 的 projects 按 project_id 建索引。
func lifecycleProjectsByID(t *testing.T, payload map[string]any) map[string]map[string]any {
	t.Helper()
	projects, ok := payload["projects"].([]map[string]any)
	require.True(t, ok, "projects 类型异常: %T", payload["projects"])
	out := make(map[string]map[string]any, len(projects))
	for _, item := range projects {
		id, _ := item["project_id"].(string)
		_, dup := out[id]
		require.False(t, dup, "inventory 出现重复 project_id: %s", id)
		out[id] = item
	}
	return out
}

// startProjectRunningSession 注册并启动一个运行中会话，返回停止等待函数。
func startProjectRunningSession(t *testing.T, s *AgentServer, sessionsDir, sessionID, projectID string) func() {
	t.Helper()
	writeTestMetadata(t, sessionsDir, sessionID, map[string]any{
		"session_id": sessionID, "channel_id": "web", "project_id": projectID,
	})
	_, err := s.agentRuntime.RegisterSession(sessionID, "web", sessionpkg.SessionPersistencePolicyPersistent)
	require.NoError(t, err)
	started := make(chan struct{})
	stopped := make(chan struct{})
	runCtx, cancelRun := context.WithCancel(context.Background())
	go func() {
		_, _ = s.agentRuntime.RunUnary(runCtx, sessionID, "req-run-"+sessionID,
			sessionpkg.SessionWorkKindGoalStream,
			func(opCtx context.Context) (any, error) {
				close(started)
				<-opCtx.Done()
				close(stopped)
				return nil, opCtx.Err()
			}, sessionpkg.UnaryOptions{})
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("运行中会话未启动")
	}
	require.Eventually(t, func() bool {
		return s.agentRuntime.IsSessionRunning(sessionID, true)
	}, 2*time.Second, 5*time.Millisecond, "运行中会话应被 IsSessionRunning 识别")
	return func() {
		cancelRun()
		select {
		case <-stopped:
		case <-time.After(3 * time.Second):
			t.Error("运行中会话未停止")
		}
	}
}

// TestProjectLifecycle_inventory 验证 inventory 先列全部项目（含隐藏），再补
// 未知且未 completed 的资源操作，且不重复已知项目。
func TestProjectLifecycle_inventory(t *testing.T) {
	sessionsDir, s := setupRebindTestEnv(t)
	agentRoot := filepath.Dir(sessionsDir)

	visible, _, err := swarmsession.CreateProjectChecked("可见项目", "/tmp/lc-inventory-visible", swarmsession.WorkModeCode)
	require.NoError(t, err)
	hidden, _, err := swarmsession.CreateProjectChecked("隐藏项目", "/tmp/lc-inventory-hidden", swarmsession.WorkModeWeb)
	require.NoError(t, err)
	_, err = swarmsession.HideProject(hidden.ProjectID)
	require.NoError(t, err)

	writeLifecycleResource(t, agentRoot, "project_"+visible.ProjectID+".json", map[string]any{
		"operation": map[string]any{
			"resource_id":   visible.ProjectID,
			"kind":          "delete",
			"status":        "running",
			"operation_id":  "op-visible",
			"resource_type": "project",
		},
	})
	writeLifecycleResource(t, agentRoot, "project_proj_orphan.json", map[string]any{
		"operation": map[string]any{
			"resource_id":  "proj_orphan",
			"kind":         "delete",
			"status":       "running",
			"operation_id": "op-orphan",
		},
	})
	writeLifecycleResource(t, agentRoot, "project_proj_done.json", map[string]any{
		"operation": map[string]any{
			"resource_id":  "proj_done",
			"kind":         "delete",
			"status":       lifecycle.OperationStatusCompleted,
			"operation_id": "op-done",
		},
	})

	resp, consumed := s.HandleLifecycleRequest(lifecycleReq(map[string]any{"inventory": true}))
	require.True(t, consumed)
	require.True(t, resp.OK, "payload=%v", resp.Payload)

	byID := lifecycleProjectsByID(t, resp.Payload)
	require.Len(t, byID, 3)
	require.Contains(t, byID, visible.ProjectID)
	require.Contains(t, byID, hidden.ProjectID)
	require.Contains(t, byID, "proj_orphan")
	require.NotContains(t, byID, "proj_done")

	visibleOp, _ := byID[visible.ProjectID]["operation"].(map[string]any)
	require.NotNil(t, visibleOp)
	require.Equal(t, "running", visibleOp["status"])
	require.Equal(t, "op-visible", visibleOp["operation_id"])
	// 隐藏项目无状态文件：operation 为 null。
	require.Nil(t, byID[hidden.ProjectID]["operation"])
	orphanOp, _ := byID["proj_orphan"]["operation"].(map[string]any)
	require.NotNil(t, orphanOp)
	require.Equal(t, "op-orphan", orphanOp["operation_id"])
}

// TestProjectLifecycle_snapshot 验证 snapshot 的 exists/hidden/operation 与
// 非法 project_id 错误分支。
func TestProjectLifecycle_snapshot(t *testing.T) {
	sessionsDir, s := setupRebindTestEnv(t)
	agentRoot := filepath.Dir(sessionsDir)

	visible, _, err := swarmsession.CreateProjectChecked("快照可见", "/tmp/lc-snap-visible", swarmsession.WorkModeWeb)
	require.NoError(t, err)
	hidden, _, err := swarmsession.CreateProjectChecked("快照隐藏", "/tmp/lc-snap-hidden", swarmsession.WorkModeWeb)
	require.NoError(t, err)
	_, err = swarmsession.HideProject(hidden.ProjectID)
	require.NoError(t, err)

	writeLifecycleResource(t, agentRoot, "project_"+visible.ProjectID+".json", map[string]any{
		"operation": map[string]any{
			"resource_id":  visible.ProjectID,
			"kind":         "delete",
			"status":       "running",
			"operation_id": "op-snap",
		},
	})

	t.Run("存在项目", func(t *testing.T) {
		resp, consumed := s.HandleLifecycleRequest(lifecycleReq(map[string]any{"project_id": visible.ProjectID}))
		require.True(t, consumed)
		require.True(t, resp.OK, "payload=%v", resp.Payload)
		require.Equal(t, true, resp.Payload["exists"])
		require.Equal(t, false, resp.Payload["hidden"])
		operation, _ := resp.Payload["operation"].(map[string]any)
		require.NotNil(t, operation)
		require.Equal(t, "op-snap", operation["operation_id"])
		require.NotContains(t, resp.Payload, "has_running_sessions")
	})

	t.Run("隐藏项目", func(t *testing.T) {
		resp, consumed := s.HandleLifecycleRequest(lifecycleReq(map[string]any{"project_id": hidden.ProjectID}))
		require.True(t, consumed)
		require.True(t, resp.OK, "payload=%v", resp.Payload)
		require.Equal(t, true, resp.Payload["exists"])
		require.Equal(t, true, resp.Payload["hidden"])
		require.Nil(t, resp.Payload["operation"])
	})

	t.Run("不存在项目", func(t *testing.T) {
		resp, consumed := s.HandleLifecycleRequest(lifecycleReq(map[string]any{"project_id": "proj_missing"}))
		require.True(t, consumed)
		require.True(t, resp.OK, "payload=%v", resp.Payload)
		require.Equal(t, false, resp.Payload["exists"])
		require.Equal(t, false, resp.Payload["hidden"])
		require.Nil(t, resp.Payload["operation"])
	})

	t.Run("非法 project_id", func(t *testing.T) {
		resp, consumed := s.HandleLifecycleRequest(lifecycleReq(map[string]any{"project_id": "bad/id"}))
		require.True(t, consumed)
		require.False(t, resp.OK)
		require.Equal(t, "BAD_REQUEST", resp.Payload["code"])
	})
}

// TestProjectLifecycle_runningSessions 验证 running_sessions 兼容分支：
// 存在且未隐藏且有运行中会话 → true；隐藏/不存在/无运行会话 → false。
func TestProjectLifecycle_runningSessions(t *testing.T) {
	sessionsDir, s := setupRebindTestEnv(t)

	visible, _, err := swarmsession.CreateProjectChecked("运行可见", "/tmp/lc-run-visible", swarmsession.WorkModeWeb)
	require.NoError(t, err)
	hidden, _, err := swarmsession.CreateProjectChecked("运行隐藏", "/tmp/lc-run-hidden", swarmsession.WorkModeWeb)
	require.NoError(t, err)
	_, err = swarmsession.HideProject(hidden.ProjectID)
	require.NoError(t, err)

	t.Run("可见且无运行会话", func(t *testing.T) {
		resp, consumed := s.HandleLifecycleRequest(lifecycleReq(map[string]any{
			"project_id": visible.ProjectID, "running_sessions": true,
		}))
		require.True(t, consumed)
		require.True(t, resp.OK, "payload=%v", resp.Payload)
		require.Equal(t, false, resp.Payload["has_running_sessions"])
	})

	stopVisible := startProjectRunningSession(t, s, sessionsDir, "sess-run-visible", visible.ProjectID)
	stopHidden := startProjectRunningSession(t, s, sessionsDir, "sess-run-hidden", hidden.ProjectID)
	defer stopVisible()
	defer stopHidden()

	t.Run("可见且有运行会话", func(t *testing.T) {
		resp, consumed := s.HandleLifecycleRequest(lifecycleReq(map[string]any{
			"project_id": visible.ProjectID, "running_sessions": true,
		}))
		require.True(t, consumed)
		require.True(t, resp.OK, "payload=%v", resp.Payload)
		require.Equal(t, true, resp.Payload["has_running_sessions"])
	})

	t.Run("隐藏项目恒为 false", func(t *testing.T) {
		resp, consumed := s.HandleLifecycleRequest(lifecycleReq(map[string]any{
			"project_id": hidden.ProjectID, "running_sessions": true,
		}))
		require.True(t, consumed)
		require.True(t, resp.OK, "payload=%v", resp.Payload)
		require.Equal(t, false, resp.Payload["has_running_sessions"])
	})

	t.Run("不存在项目恒为 false", func(t *testing.T) {
		resp, consumed := s.HandleLifecycleRequest(lifecycleReq(map[string]any{
			"project_id": "proj_missing", "running_sessions": true,
		}))
		require.True(t, consumed)
		require.True(t, resp.OK, "payload=%v", resp.Payload)
		require.Equal(t, false, resp.Payload["has_running_sessions"])
	})
}
