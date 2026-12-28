package server

// 会话回显链路读取侧验证：用用户实测的 meta.json/history.json 形状构造会话目录，
// 验证 session.list（GetAllSessionsMetadata）与 history.get（handleHistoryGet /
// handleHistoryGetStream cursor 协议）返回正确。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// setupEchoSession 构造与用户实测一致的会话目录（title 有值、mode 诊断、user_id/channel_id 空）。
func setupEchoSession(t *testing.T) string {
	t.Helper()
	sid := "web_1a2586ad5d3_d533ce75ab1e"
	sessionsDir := session.GetSessionsDir()
	require.NoError(t, os.MkdirAll(filepath.Join(sessionsDir, sid), 0o755))

	meta := `{
  "channel_id": "",
  "created_at": 1796779726.295,
  "last_message_at": 1796779732.665,
  "message_count": 2,
  "mode": "agent.workflow.diagnosis",
  "model": "",
  "persist_session": true,
  "session_id": "` + sid + `",
  "title": "INC202612090001",
  "user_id": "",
  "work_mode": "work"
}`
	history := `[
  {"channel_id":"web","content":"需求使用人员有哪些","id":"req_1796779016876_36:user","mode":"agent.workflow.diagnosis","request_id":"req_1796779016876_36","role":"user","timestamp":1796779726.346},
  {"channel_id":"","content":"解决方案：## 3. 需求使用人员","event_type":"chat.final","id":":assistant","mode":"agent.workflow.diagnosis","request_id":"","role":"assistant","timestamp":1796779732.6650622}
]`
	require.NoError(t, os.WriteFile(filepath.Join(sessionsDir, sid, "metadata.json"), []byte(meta), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(sessionsDir, sid, "history.json"), []byte(history), 0o644))
	return sid
}

// TestDiagnosisSessionEcho_读取侧验证 title 与历史均应可读出。
func TestDiagnosisSessionEcho_读取侧验证(t *testing.T) {
	isolateTestDataDir(t)
	sid := setupEchoSession(t)

	// 1. session.list：应返回该会话且 title=INC202612090001
	sessions, total := session.GetAllSessionsMetadata(10000, 0)
	require.Equal(t, 1, total)
	require.Len(t, sessions, 1)
	gotTitle, _ := sessions[0]["title"].(string)
	require.Equal(t, "INC202612090001", gotTitle, "session.list 应返回 metadata.json 的 title")

	// 2. history.get（page_idx 协议）：2 条均 restorable，倒序返回
	s, _ := newTestServer(t)
	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodHistoryGet,
		json.RawMessage(`{"session_id":"`+sid+`","page_idx":1}`))
	resp, err := s.handleHistoryGet(t.Context(), req)
	require.NoError(t, err)
	msgs, _ := resp.Payload["messages"].([]map[string]any)
	require.Len(t, msgs, 2, "user+chat.final 均应可恢复")
	if len(msgs) == 2 {
		role, _ := msgs[0]["role"].(string)
		require.Equal(t, "assistant", role, "倒序：最新在前")
	}

	// 3. cursor 协议（新前端走 cursor）：2 message 帧 + 1 todo.updated 首屏快照 + 1 done 帧
	chunks, err := s.handleHistoryGetStream(t.Context(), schema.NewAgentRequest("req-2", "web",
		schema.ReqMethodHistoryGet,
		json.RawMessage(`{"session_id":"`+sid+`","cursor":null,"limit":50}`)))
	require.NoError(t, err)
	require.Len(t, chunks, 4, "2 message 帧 + todo.updated 快照 + done 帧")
}
