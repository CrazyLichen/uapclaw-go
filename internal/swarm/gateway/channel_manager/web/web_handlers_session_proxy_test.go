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
		"session.message.continue_queued",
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
