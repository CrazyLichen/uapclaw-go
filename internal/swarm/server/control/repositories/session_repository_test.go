package repositories

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	swarmsession "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// setupSessionRepoEnv 隔离 sessions 目录并清缓存。
func setupSessionRepoEnv(t *testing.T) (sessionsDir string) {
	t.Helper()
	tmpDir := t.TempDir()
	sessionsDir = filepath.Join(tmpDir, "agent", "sessions")
	require.NoError(t, os.MkdirAll(sessionsDir, 0o755))
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	path.ResetCache()
	swarmsession.ClearAllSessionMetadataCache()
	t.Cleanup(func() {
		swarmsession.FlushMetadataQueue(5)
		swarmsession.ClearAllSessionMetadataCache()
		path.ResetCache()
	})
	return sessionsDir
}

// makeSessionReq 构造会话控制面请求（可带 request.session_id）。
func makeSessionReq(method schema.ReqMethod, params map[string]any, sessionID string) *schema.AgentRequest {
	raw, _ := json.Marshal(params)
	req := schema.NewAgentRequest("req-test", "web", method, raw)
	if sessionID != "" {
		req.SessionID = &sessionID
	}
	return req
}

// writeRepoHistory 写入测试历史 history.json。
func writeRepoHistory(t *testing.T, sessionsDir, sid string, records []map[string]any) {
	t.Helper()
	dir := filepath.Join(sessionsDir, sid)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	data, err := json.MarshalIndent(records, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "history.json"), data, 0o644))
}

// TestHandleSessionColorSet_查询设置与校验 覆盖缺参、默认、设置、非法色与不存在会话。
func TestHandleSessionColorSet_查询设置与校验(t *testing.T) {
	sessionsDir := setupSessionRepoEnv(t)
	sid := "sess-color"
	require.NoError(t, swarmsession.WriteSessionMetadata(sessionsDir, sid, map[string]any{
		"session_id": sid,
		"title":      "color-test",
	}))

	// 缺 session_id → BAD_REQUEST
	resp := HandleSessionRequest(makeSessionReq(schema.ReqMethodSessionColorSet, map[string]any{}, ""))
	require.False(t, resp.OK)
	require.Equal(t, "BAD_REQUEST", resp.Payload["code"])
	require.Equal(t, "session_id is required", resp.Payload["error"])

	// 未设置时查询返回 default
	resp = HandleSessionRequest(makeSessionReq(schema.ReqMethodSessionColorSet,
		map[string]any{"session_id": sid}, ""))
	require.True(t, resp.OK)
	require.Equal(t, sid, resp.Payload["session_id"])
	require.Equal(t, "default", resp.Payload["accent_color"])

	// 设置 purple
	resp = HandleSessionRequest(makeSessionReq(schema.ReqMethodSessionColorSet,
		map[string]any{"session_id": sid, "color": "purple"}, ""))
	require.True(t, resp.OK)
	require.Equal(t, "purple", resp.Payload["accent_color"])
	disk := swarmsession.ReadSessionMetadata(sessionsDir, sid)
	require.Equal(t, "purple", disk["accent_color"])
	require.Equal(t, "color-test", disk["title"])
	require.Equal(t, "purple", swarmsession.GetSessionMetadata(sid)["accent_color"])

	// color=null 视为查询
	resp = HandleSessionRequest(makeSessionReq(schema.ReqMethodSessionColorSet,
		map[string]any{"session_id": sid, "color": nil}, ""))
	require.True(t, resp.OK)
	require.Equal(t, "purple", resp.Payload["accent_color"])

	// request.session_id 兜底
	resp = HandleSessionRequest(makeSessionReq(schema.ReqMethodSessionColorSet,
		map[string]any{}, sid))
	require.True(t, resp.OK)
	require.Equal(t, "purple", resp.Payload["accent_color"])

	// 非法颜色
	resp = HandleSessionRequest(makeSessionReq(schema.ReqMethodSessionColorSet,
		map[string]any{"session_id": sid, "color": "neon"}, ""))
	require.False(t, resp.OK)
	require.Equal(t, "BAD_REQUEST", resp.Payload["code"])
	require.Equal(t, "invalid color: neon", resp.Payload["error"])

	// 会话不存在 → INTERNAL_ERROR（patch_session_metadata 抛 FileNotFound）
	resp = HandleSessionRequest(makeSessionReq(schema.ReqMethodSessionColorSet,
		map[string]any{"session_id": "sess-color-missing", "color": "yellow"}, ""))
	require.False(t, resp.OK)
	require.Equal(t, "INTERNAL_ERROR", resp.Payload["code"])
	require.Equal(t, "session not found: sess-color-missing", resp.Payload["error"])
}

// TestHandleSessionPreview_白名单与count 覆盖白名单过滤、截断、count 夹取与缺省。
func TestHandleSessionPreview_白名单与count(t *testing.T) {
	sessionsDir := setupSessionRepoEnv(t)
	sid := "sess-prev"
	require.NoError(t, swarmsession.WriteSessionMetadata(sessionsDir, sid, map[string]any{
		"session_id": sid,
	}))
	writeRepoHistory(t, sessionsDir, sid, []map[string]any{
		{"role": "user", "content": "u0"},
		{"role": "user", "content": "   "},
		{"role": "user", "content": "u-design", "event_type": "design.plan"},
		{"role": "assistant", "content": "a1", "event_type": "chat.final"},
		{"role": "assistant", "content": "t1", "event_type": "team.message"},
		{"role": "assistant", "content": "d1", "event_type": "chat.delta"},
		{"role": "assistant", "content": "a2", "event_type": "chat.final"},
		{"role": "user", "content": 123},
		{"role": "assistant", "content": "no-event"},
		{"role": "user", "content": " u2 "},
	})

	// 缺 session_id → BAD_REQUEST
	resp := HandleSessionRequest(makeSessionReq(schema.ReqMethodSessionPreview, map[string]any{}, ""))
	require.False(t, resp.OK)
	require.Equal(t, "BAD_REQUEST", resp.Payload["code"])
	require.Equal(t, "session_id is required", resp.Payload["error"])

	// 默认 count=30：按序保留 5 条白名单消息
	resp = HandleSessionRequest(makeSessionReq(schema.ReqMethodSessionPreview,
		map[string]any{"session_id": sid}, ""))
	require.True(t, resp.OK)
	msgs, ok := resp.Payload["preview_messages"].([]map[string]any)
	require.True(t, ok)
	require.Len(t, msgs, 6)
	require.Equal(t, "u0", msgs[0]["content"])
	require.Equal(t, "", msgs[0]["event_type"])
	require.Equal(t, "u-design", msgs[1]["content"])
	require.Equal(t, "design.plan", msgs[1]["event_type"])
	require.Equal(t, "a1", msgs[2]["content"])
	require.Equal(t, "t1", msgs[3]["content"])
	require.Equal(t, "a2", msgs[4]["content"])
	require.Equal(t, " u2 ", msgs[5]["content"])
	require.Equal(t, "user", msgs[5]["role"])

	// count=2：取末尾两条
	resp = HandleSessionRequest(makeSessionReq(schema.ReqMethodSessionPreview,
		map[string]any{"session_id": sid, "count": 2}, ""))
	require.True(t, resp.OK)
	msgs, _ = resp.Payload["preview_messages"].([]map[string]any)
	require.Len(t, msgs, 2)
	require.Equal(t, "a2", msgs[0]["content"])
	require.Equal(t, " u2 ", msgs[1]["content"])

	// 字符串数字 count
	resp = HandleSessionRequest(makeSessionReq(schema.ReqMethodSessionPreview,
		map[string]any{"session_id": sid, "count": "2"}, ""))
	msgs, _ = resp.Payload["preview_messages"].([]map[string]any)
	require.Len(t, msgs, 2)

	// count=0 夹到 1
	resp = HandleSessionRequest(makeSessionReq(schema.ReqMethodSessionPreview,
		map[string]any{"session_id": sid, "count": 0}, ""))
	msgs, _ = resp.Payload["preview_messages"].([]map[string]any)
	require.Len(t, msgs, 1)
	require.Equal(t, " u2 ", msgs[0]["content"])

	// 非法 count 回退默认 30
	resp = HandleSessionRequest(makeSessionReq(schema.ReqMethodSessionPreview,
		map[string]any{"session_id": sid, "count": "abc"}, ""))
	msgs, _ = resp.Payload["preview_messages"].([]map[string]any)
	require.Len(t, msgs, 6)

	// 无历史文件 → 空数组
	resp = HandleSessionRequest(makeSessionReq(schema.ReqMethodSessionPreview,
		map[string]any{"session_id": "sess-prev-empty"}, ""))
	require.True(t, resp.OK)
	msgs, ok = resp.Payload["preview_messages"].([]map[string]any)
	require.True(t, ok)
	require.Empty(t, msgs)
}
