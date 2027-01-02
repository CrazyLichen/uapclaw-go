package server

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// TestHandleSessionMessageContinueQueued_参数与错误码 对齐 Python
// _handle_session_message_continue_queued：缺 session_id 走 INVALID_ARGUMENT，
// 服务不可用走 HOST_CAPABILITY_UNAVAILABLE，成功透传 payload。
func TestHandleSessionMessageContinueQueued_参数与错误码(t *testing.T) {
	t.Run("缺 session_id", func(t *testing.T) {
		s := &AgentServer{}
		req := schema.NewAgentRequest("r1", "web", schema.ReqMethodSessionMessageContinueQueued, []byte(`{}`))
		resp, err := s.handleSessionMessageContinueQueued(context.Background(), req)
		require.NoError(t, err)
		require.False(t, resp.OK)
		require.Equal(t, "INVALID_ARGUMENT", resp.Payload["code"])
		require.Equal(t, "session_id is required", resp.Payload["error"])
	})

	t.Run("服务不可用", func(t *testing.T) {
		s := &AgentServer{}
		req := schema.NewAgentRequest("r1", "web", schema.ReqMethodSessionMessageContinueQueued,
			[]byte(`{"session_id":"sess-B"}`))
		resp, err := s.handleSessionMessageContinueQueued(context.Background(), req)
		require.NoError(t, err)
		require.False(t, resp.OK)
		require.Equal(t, "HOST_CAPABILITY_UNAVAILABLE", resp.Payload["code"])
		require.Equal(t, "Session messaging is unavailable", resp.Payload["error"])
	})

	t.Run("request.session_id 兜底", func(t *testing.T) {
		s := &AgentServer{}
		req := schema.NewAgentRequest("r1", "web", schema.ReqMethodSessionMessageContinueQueued, []byte(`{}`))
		sid := "sess-from-envelope"
		req.SessionID = &sid
		resp, err := s.handleSessionMessageContinueQueued(context.Background(), req)
		require.NoError(t, err)
		require.Equal(t, "HOST_CAPABILITY_UNAVAILABLE", resp.Payload["code"])
	})

	t.Run("成功透传 payload", func(t *testing.T) {
		store := NewSessionMessageStore(filepath.Join(t.TempDir(), "session_messages.sqlite3"), "WAL")
		meta := &fakeMeta{sessions: map[string]map[string]any{
			"sess-B": {
				"session_id": "sess-B", "mode": "agent", "channel_id": "web", "user_id": "user-1",
			},
		}}
		svc := NewSessionMessageService(SessionMessageServiceParams{
			Store:            store,
			Admission:        &fakeAdmission{},
			Execute:          (&fakeExec{}).exec,
			ModeClassifier:   fakeModes{},
			MetadataProvider: meta,
			Available:        true,
		})
		defer svc.Stop(context.Background())
		s := &AgentServer{sessionMessageService: svc}
		req := schema.NewAgentRequest("r1", "web", schema.ReqMethodSessionMessageContinueQueued,
			[]byte(`{"session_id":"sess-B","user_id":"user-1"}`))
		resp, err := s.handleSessionMessageContinueQueued(context.Background(), req)
		require.NoError(t, err)
		require.True(t, resp.OK)
		require.Equal(t, "sess-B", resp.Payload["target_session_id"])
		require.Equal(t, true, resp.Payload["accepted"])
		require.Equal(t, 0, resp.Payload["released_unknown_count"])
	})

	t.Run("会话不存在或无权返回错误码", func(t *testing.T) {
		store := NewSessionMessageStore(filepath.Join(t.TempDir(), "session_messages.sqlite3"), "WAL")
		svc := NewSessionMessageService(SessionMessageServiceParams{
			Store:            store,
			Admission:        &fakeAdmission{},
			Execute:          (&fakeExec{}).exec,
			ModeClassifier:   fakeModes{},
			MetadataProvider: &fakeMeta{sessions: map[string]map[string]any{}},
			Available:        true,
		})
		defer svc.Stop(context.Background())
		s := &AgentServer{sessionMessageService: svc}
		req := schema.NewAgentRequest("r1", "web", schema.ReqMethodSessionMessageContinueQueued,
			[]byte(`{"session_id":"missing"}`))
		resp, err := s.handleSessionMessageContinueQueued(context.Background(), req)
		require.NoError(t, err)
		require.False(t, resp.OK)
		require.Equal(t, "NOT_FOUND_OR_FORBIDDEN", resp.Payload["code"])
	})
}
