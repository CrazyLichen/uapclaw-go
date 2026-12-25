package web

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// TestDispatchWebRequest_一元读面handler直答 D-22.11-2 修复回归：
// HTTP 一元读面（trajectory.*/diagnosis.*）必须本地 handler 直答
// （对齐 Python trajectory_http.py:537 fetch → e2a_proxy.fetch_agent_unary，
// 「HTTP 按路由直接调用 handlers」），不得先进 onMessageCb 会话消息管线——
// 此前非 chat.send 一元先回调短路，读面请求被错送会话执行，真链活跃会话
// 60s 超时 chat.error（22.9 留观② GET /diagnoses 500 同根）。
func TestDispatchWebRequest_一元读面handler直答(t *testing.T) {
	wc := NewWebChannel(WebChannelConfig{Enabled: true}, nil, nil)
	handlerCalled := false
	wc.registerMethod("trajectory.subject.get", func(ws wsSender, reqID string, _ map[string]any, _ string) {
		handlerCalled = true
		wc.sendResponse(ws, reqID, true, map[string]any{"result": map[string]any{"records": []any{map[string]any{}}}}, "", "")
	}, false)
	callbackCalled := false
	wc.OnMessage(func(*schema.Message) bool {
		callbackCalled = true
		return false
	})

	req := httptest.NewRequest(http.MethodGet, "/api/trajectory/sessions/s1/subjects/main/records", nil)
	result := runUnaryInternal(req, wc, "trajectory.subject.get",
		map[string]any{"session_id": "s1", "subject_id": "main"}, false, false)

	require.Equal(t, http.StatusOK, result.status, "本地 handler 直答应 200")
	assert.True(t, handlerCalled, "必须走本地 handler 直答")
	assert.False(t, callbackCalled, "一元读面不得进会话消息管线（D-22.11-2 根因）")
	assert.NotEmpty(t, result.body)
}

// TestDispatchWebRequest_无handler回落会话管线 未注册方法保留回调语义
// （对齐 Python WS 查表未命中的原判断路径）。
func TestDispatchWebRequest_无handler回落会话管线(t *testing.T) {
	wc := NewWebChannel(WebChannelConfig{Enabled: true}, nil, nil)
	callbackCalled := false
	wc.OnMessage(func(*schema.Message) bool {
		callbackCalled = true
		return false // 不短路：无 res 回落 METHOD_NOT_FOUND，快速返回
	})

	req := httptest.NewRequest(http.MethodGet, "/api/trajectory/sessions/s1/subjects/main/records", nil)
	_ = runUnaryInternal(req, wc, "test.unregistered.method",
		map[string]any{"session_id": "s1"}, false, false)
	assert.True(t, callbackCalled, "无本地 handler 的方法必须回落会话消息管线")
}

// TestDispatchWebRequest_chatSend保留handler先行 chat.send 原序不动：
// handler 先行（注册 res 路由）+ 回调补投递（进会话管线）。
func TestDispatchWebRequest_chatSend保留handler先行(t *testing.T) {
	wc := NewWebChannel(WebChannelConfig{Enabled: true}, nil, nil)
	order := []string{}
	wc.registerMethod("chat.send", func(ws wsSender, reqID string, _ map[string]any, _ string) {
		order = append(order, "handler")
		wc.sendResponse(ws, reqID, true, map[string]any{"accepted": true}, "", "")
	}, false)
	wc.OnMessage(func(*schema.Message) bool {
		order = append(order, "callback")
		return false
	})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/chat/completions", nil)
	_ = runUnaryInternal(req, wc, "chat.send",
		map[string]any{"session_id": "s1", "query": "hi"}, false, false)
	assert.Equal(t, []string{"handler", "callback"}, order, "chat.send 必须先 handler 后回调（原序）")
}
