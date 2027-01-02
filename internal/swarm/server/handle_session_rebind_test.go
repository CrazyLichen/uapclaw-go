package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	swarmsession "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// setupRebindTestEnv 隔离 sessions 与 projects.json 根目录并清缓存。
func setupRebindTestEnv(t *testing.T) (sessionsDir string, s *AgentServer) {
	t.Helper()
	sessionsDir, s, cleanup := setupTestSessionsDir(t)
	agentRoot := filepath.Dir(sessionsDir)
	swarmsession.SetAgentRootOverride(agentRoot)
	swarmsession.InvalidateProjectCache()
	t.Cleanup(func() {
		swarmsession.SetAgentRootOverride("")
		swarmsession.InvalidateProjectCache()
		cleanup()
	})
	return sessionsDir, s
}

// rebindBaseMeta 构造一条基础会话 metadata。
func rebindBaseMeta(sessionID string) map[string]any {
	return map[string]any{
		"session_id":      sessionID,
		"channel_id":      "tui",
		"title":           "base",
		"pinned":          true,
		"pin_order":       3,
		"last_message_at": "2026-01-01T00:00:00Z",
		"project_id":      "proj_old",
		"project_dir":     "/old/dir",
		"work_mode":       "work",
	}
}

// TestHandleSessionRebindProject_参数校验 验证缺 session_id/project_dir 的错误码与顺序。
func TestHandleSessionRebindProject_参数校验(t *testing.T) {
	_, s := setupRebindTestEnv(t)

	t.Run("缺 session_id", func(t *testing.T) {
		req := schema.NewAgentRequest("r1", "tui", schema.ReqMethodSessionRebindProject,
			[]byte(`{"project_dir":"/tmp/some-dir"}`))
		req.Metadata = map[string]any{"trace": "t1"}
		resp, err := s.handleSessionRebindProject(context.Background(), req)
		require.NoError(t, err)
		require.False(t, resp.OK)
		require.Equal(t, "BAD_REQUEST", resp.Payload["code"])
		require.Equal(t, "session_id is required", resp.Payload["error"])
		require.Equal(t, "t1", resp.Metadata["trace"])
	})

	t.Run("缺 project_dir", func(t *testing.T) {
		sid := "sess-no-dir"
		req := schema.NewAgentRequest("r1", "tui", schema.ReqMethodSessionRebindProject, []byte(`{}`))
		req.SessionID = &sid
		resp, err := s.handleSessionRebindProject(context.Background(), req)
		require.NoError(t, err)
		require.False(t, resp.OK)
		require.Equal(t, "BAD_REQUEST", resp.Payload["code"])
		require.Equal(t, "project_dir is required", resp.Payload["error"])
	})

	t.Run("只读 request.session_id 不读 params.session_id", func(t *testing.T) {
		req := schema.NewAgentRequest("r1", "tui", schema.ReqMethodSessionRebindProject,
			[]byte(`{"session_id":"params-sid","project_dir":"/tmp/some-dir"}`))
		resp, err := s.handleSessionRebindProject(context.Background(), req)
		require.NoError(t, err)
		require.False(t, resp.OK)
		require.Equal(t, "session_id is required", resp.Payload["error"])
	})
}

// TestHandleSessionRebindProject_会话不存在 验证 metadata 缺失返回 NOT_FOUND。
func TestHandleSessionRebindProject_会话不存在(t *testing.T) {
	_, s := setupRebindTestEnv(t)
	sid := "sess-missing"
	req := schema.NewAgentRequest("r1", "tui", schema.ReqMethodSessionRebindProject,
		[]byte(`{"project_dir":"/tmp/not-exists-dir"}`))
	req.SessionID = &sid
	resp, err := s.handleSessionRebindProject(context.Background(), req)
	require.NoError(t, err)
	require.False(t, resp.OK)
	require.Equal(t, "NOT_FOUND", resp.Payload["code"])
	require.Equal(t, "session not found", resp.Payload["error"])
}

// TestHandleSessionRebindProject_非绝对路径 验证相对路径返回 BAD_REQUEST。
func TestHandleSessionRebindProject_非绝对路径(t *testing.T) {
	sessionsDir, s := setupRebindTestEnv(t)
	writeTestMetadata(t, sessionsDir, "sess-rel", rebindBaseMeta("sess-rel"))
	sid := "sess-rel"
	req := schema.NewAgentRequest("r1", "tui", schema.ReqMethodSessionRebindProject,
		[]byte(`{"project_dir":"relative/dir"}`))
	req.SessionID = &sid
	resp, err := s.handleSessionRebindProject(context.Background(), req)
	require.NoError(t, err)
	require.False(t, resp.OK)
	require.Equal(t, "BAD_REQUEST", resp.Payload["code"])
	require.Equal(t, "project_dir must be a non-empty absolute path", resp.Payload["error"])
}

// TestHandleSessionRebindProject_成功 验证自动创建 code 项目并更新 metadata 全字段。
func TestHandleSessionRebindProject_成功(t *testing.T) {
	sessionsDir, s := setupRebindTestEnv(t)
	baseMeta := rebindBaseMeta("sess-ok")
	baseMeta["channel_metadata"] = map[string]any{"other": "keep"}
	writeTestMetadata(t, sessionsDir, "sess-ok", baseMeta)

	newDir := filepath.Join(t.TempDir(), "myproj")
	require.NoError(t, os.MkdirAll(newDir, 0o755))
	sid := "sess-ok"
	req := schema.NewAgentRequest("r1", "tui", schema.ReqMethodSessionRebindProject,
		[]byte(`{"project_dir":"  `+newDir+`  "}`))
	req.SessionID = &sid
	resp, err := s.handleSessionRebindProject(context.Background(), req)
	require.NoError(t, err)
	require.True(t, resp.OK)
	require.Equal(t, "sess-ok", resp.Payload["session_id"])
	require.Equal(t, newDir, resp.Payload["project_dir"])
	require.Equal(t, "myproj", resp.Payload["project_name"])
	require.Equal(t, "code", resp.Payload["work_mode"])
	projectID, _ := resp.Payload["project_id"].(string)
	require.True(t, strings.HasPrefix(projectID, "proj_"))

	// 磁盘 metadata 更新
	disk := swarmsession.ReadSessionMetadata(sessionsDir, "sess-ok")
	require.Equal(t, projectID, disk["project_id"])
	require.Equal(t, newDir, disk["project_dir"])
	require.Equal(t, "code", disk["work_mode"])
	require.Equal(t, true, disk["pinned"])
	require.EqualValues(t, 3, disk["pin_order"])
	require.Equal(t, "2026-01-01T00:00:00Z", disk["last_message_at"])
	chMeta, ok := disk["channel_metadata"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, newDir, chMeta["project_dir"])
	require.Equal(t, newDir, chMeta["cwd"])
	require.Equal(t, "HEAD", chMeta["git_branch"])
	require.Equal(t, "keep", chMeta["other"])

	// 缓存同步可见
	cached := swarmsession.GetSessionMetadata("sess-ok")
	require.Equal(t, projectID, cached["project_id"])
	require.Equal(t, newDir, cached["project_dir"])
}

// TestHandleSessionRebindProject_cwd兜底与复用项目 验证 cwd 参数与已存在 code 项目复用。
func TestHandleSessionRebindProject_cwd兜底与复用项目(t *testing.T) {
	sessionsDir, s := setupRebindTestEnv(t)
	writeTestMetadata(t, sessionsDir, "sess-cwd", rebindBaseMeta("sess-cwd"))
	newDir := filepath.Join(t.TempDir(), "reuseproj")
	require.NoError(t, os.MkdirAll(newDir, 0o755))
	existing, err := swarmsession.FindOrCreateCodeProjectForTuiParams(map[string]any{"project_dir": newDir})
	require.NoError(t, err)
	require.NotNil(t, existing)

	sid := "sess-cwd"
	req := schema.NewAgentRequest("r1", "tui", schema.ReqMethodSessionRebindProject,
		[]byte(`{"cwd":"`+newDir+`"}`))
	req.SessionID = &sid
	resp, err := s.handleSessionRebindProject(context.Background(), req)
	require.NoError(t, err)
	require.True(t, resp.OK)
	require.Equal(t, existing.ProjectID, resp.Payload["project_id"])
	require.Equal(t, newDir, resp.Payload["project_dir"])
}

// TestHandleSessionRebindProject_解析项目失败 验证 project store 写入失败映射 PROJECT_RESOLVE_FAILED。
func TestHandleSessionRebindProject_解析项目失败(t *testing.T) {
	sessionsDir, s := setupRebindTestEnv(t)
	writeTestMetadata(t, sessionsDir, "sess-fail", rebindBaseMeta("sess-fail"))
	agentRoot := filepath.Dir(sessionsDir)
	// 将 projects.json 占位为目录，使项目写入失败
	require.NoError(t, os.MkdirAll(filepath.Join(agentRoot, "projects.json"), 0o755))
	swarmsession.InvalidateProjectCache()

	newDir := filepath.Join(t.TempDir(), "failproj")
	require.NoError(t, os.MkdirAll(newDir, 0o755))
	sid := "sess-fail"
	req := schema.NewAgentRequest("r1", "tui", schema.ReqMethodSessionRebindProject,
		[]byte(`{"project_dir":"`+newDir+`"}`))
	req.SessionID = &sid
	resp, err := s.handleSessionRebindProject(context.Background(), req)
	require.NoError(t, err)
	require.False(t, resp.OK)
	require.Equal(t, "PROJECT_RESOLVE_FAILED", resp.Payload["code"])
	require.NotEmpty(t, resp.Payload["error"])
}
