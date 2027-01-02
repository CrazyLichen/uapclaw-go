package web

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSessionProxy_注册齐全 session.rename / session.plan_status / session.fork 薄代理已注册。
func TestSessionProxy_注册齐全(t *testing.T) {
	d := RegisterWebHandlers(nil)

	for _, method := range []string{
		"session.rename", "session.plan_status", "session.fork",
		"session.message.continue_queued", "session.create",
	} {
		_, ok := d.methodHandlers[method]
		assert.True(t, ok, "方法未注册: %s", method)
	}
}

// TestSessionProxy_无客户端回SERVICE_UNAVAILABLE 缺 AgentServer 客户端时回上游同款文案。
func TestSessionProxy_无客户端回SERVICE_UNAVAILABLE(t *testing.T) {
	wc := newTestChannel()

	for _, method := range []string{"session.rename", "session.plan_status"} {
		_, err := callHandler(sessionProxyForward(wc, nil, method), map[string]any{"title": "x"}, "sid")
		require.Error(t, err, "%s 无客户端应失败", method)
		assert.Equal(t, WsErrServiceUnavailable, errorCode(err))
		assert.Equal(t, "AgentServer is unavailable", err.Error())
	}
}

// TestSessionForkProxy_转发与不可用错误 session.fork 经 Web 网关转发 AgentServer：
// 成功透传 payload；AgentServer 不可达回 SERVICE_UNAVAILABLE（proxy_unary_request 语义）。
func TestSessionForkProxy_转发与不可用错误(t *testing.T) {
	// 不可达：注册时 agentClient=nil
	wcNil := RegisterWebHandlers(nil)
	_, err := dispatch(wcNil, "session.fork", map[string]any{"source_session_id": "src"}, "sess-1")
	require.Error(t, err)
	assert.Equal(t, WsErrServiceUnavailable, errorCode(err))
	assert.Equal(t, "AgentServer is unavailable", err.Error())

	// 可达：stub AgentServer 回传响应 payload
	stub, ac := newLifecycleStubServer(t)
	stub.setPayload("session.fork", map[string]any{
		"session_id":        "forked-1",
		"source_session_id": "src-1",
		"title":             "分支",
		"moa_enabled":       true,
	})
	wc := RegisterWebHandlers(&WebHandlersBindParams{AgentClient: ac})
	payload, err := dispatch(wc, "session.fork", map[string]any{
		"source_session_id": "src-1",
		"target_session_id": "forked-1",
	}, "sess-1")
	require.NoError(t, err)
	assert.Equal(t, "forked-1", payload["session_id"])
	assert.Equal(t, "src-1", payload["source_session_id"])
	assert.Equal(t, true, payload["moa_enabled"])
}

// TestSessionMessageContinueQueuedProxy_转发与不可用错误 网关注册 session.message.continue_queued：
// 不可达回 SERVICE_UNAVAILABLE；可达转发并透传 payload。
func TestSessionMessageContinueQueuedProxy_转发与不可用错误(t *testing.T) {
	wcNil := RegisterWebHandlers(nil)
	_, err := dispatch(wcNil, "session.message.continue_queued", map[string]any{"session_id": "sess-1"}, "sess-1")
	require.Error(t, err)
	assert.Equal(t, WsErrServiceUnavailable, errorCode(err))

	stub, ac := newLifecycleStubServer(t)
	stub.setPayload("session.message.continue_queued", map[string]any{
		"target_session_id": "sess-1", "released_unknown_count": 2, "accepted": true,
	})
	wc := RegisterWebHandlers(&WebHandlersBindParams{AgentClient: ac})
	payload, err := dispatch(wc, "session.message.continue_queued",
		map[string]any{"session_id": "sess-1"}, "sess-1")
	require.NoError(t, err)
	assert.Equal(t, "sess-1", payload["target_session_id"])
	assert.Equal(t, float64(2), payload["released_unknown_count"])
	assert.Equal(t, true, payload["accepted"])
}

// TestSessionCreateProxy_转发与不可用错误 session.create 经 Web 网关薄代理 AgentServer：
// 剔除 params.session_id、缺省注入 create_token、成功透传 payload；不可达回 SERVICE_UNAVAILABLE。
func TestSessionCreateProxy_转发与不可用错误(t *testing.T) {
	wcNil := RegisterWebHandlers(nil)
	_, err := dispatch(wcNil, "session.create", map[string]any{"title": "x"}, "sid")
	require.Error(t, err)
	assert.Equal(t, WsErrServiceUnavailable, errorCode(err))
	assert.Equal(t, "AgentServer is unavailable", err.Error())

	stub, ac := newLifecycleStubServer(t)
	stub.setPayload("session.create", map[string]any{
		"session_id": "sess-1", "project_id": "proj_1", "project_dir": "/tmp/p",
		"work_mode": "work", "created": true, "prewarm_hit": false, "moa_enabled": false,
	})
	wc := RegisterWebHandlers(&WebHandlersBindParams{AgentClient: ac})
	payload, err := dispatch(wc, "session.create", map[string]any{
		"session_id": "client-ignored", "title": "新会话", "project_id": "proj_1", "work_mode": "work",
	}, "sid-env")
	require.NoError(t, err)
	assert.Equal(t, "sess-1", payload["session_id"])
	assert.Equal(t, "proj_1", payload["project_id"])
	assert.Equal(t, "/tmp/p", payload["project_dir"])
	assert.Equal(t, "work", payload["work_mode"])

	forwarded := stub.lastRequestParams("session.create")
	require.NotNil(t, forwarded)
	assert.NotContains(t, forwarded, "session_id")
	assert.Equal(t, "新会话", forwarded["title"])
	assert.Equal(t, "proj_1", forwarded["project_id"])
	token, _ := forwarded["create_token"].(string)
	assert.Len(t, token, 32, "缺省 create_token 应为 32 位 hex")

	// 显式 create_token 原样透传，不覆盖（新 stub：同一 request_id 重放会被 cancelled 表丢弃）
	stub2, ac2 := newLifecycleStubServer(t)
	stub2.setPayload("session.create", map[string]any{"session_id": "sess-2"})
	wc2 := RegisterWebHandlers(&WebHandlersBindParams{AgentClient: ac2})
	_, err = dispatch(wc2, "session.create", map[string]any{
		"title": "另一会话", "create_token": "fixed-token",
	}, "sid-env")
	require.NoError(t, err)
	forwarded = stub2.lastRequestParams("session.create")
	require.NotNil(t, forwarded)
	assert.Equal(t, "fixed-token", forwarded["create_token"])
}

// TestSessionCreateProxy_失败码与默认文案 AgentServer 失败时透传 error/code；
// 无 code 时缺省 SESSION_CREATE_FAILED（Python proxy_unary_request default_error_code）。
func TestSessionCreateProxy_失败码与默认文案(t *testing.T) {
	stub, ac := newLifecycleStubServer(t)
	wc := RegisterWebHandlers(&WebHandlersBindParams{AgentClient: ac})
	stub.setFailure("session.create", map[string]any{
		"error": "invalid work_mode: 'bogus'", "code": "BAD_REQUEST",
	})
	_, err := dispatch(wc, "session.create", map[string]any{"work_mode": "bogus"}, "sid")
	require.Error(t, err)
	assert.Equal(t, "BAD_REQUEST", errorCode(err))
	assert.Equal(t, "invalid work_mode: 'bogus'", err.Error())

	stub2, ac2 := newLifecycleStubServer(t)
	wc2 := RegisterWebHandlers(&WebHandlersBindParams{AgentClient: ac2})
	stub2.setFailure("session.create", map[string]any{"error": "create failed"})
	_, err = dispatch(wc2, "session.create", map[string]any{}, "sid")
	require.Error(t, err)
	assert.Equal(t, "SESSION_CREATE_FAILED", errorCode(err))
	assert.Equal(t, "create failed", err.Error())
}
