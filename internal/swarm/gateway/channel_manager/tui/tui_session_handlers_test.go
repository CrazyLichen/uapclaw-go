package tui

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/swarm/e2a"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/routing"
	"github.com/uapclaw/uapclaw-go/internal/swarm/transport"
)

// ──────────────────────────── 结构体 ────────────────────────────

// tuiStubResponse 可配置的 AgentServer 模拟响应
type tuiStubResponse struct {
	// ok 是否成功
	ok bool
	// payload 响应 payload（失败时为错误详情）
	payload map[string]any
}

// tuiStubServer 经 ChannelTransport 应答 TUI 转发的 E2A 请求
type tuiStubServer struct {
	// ct 传输通道
	ct *transport.ChannelTransport
	// mu 保护 responses 与 requests
	mu sync.Mutex
	// responses method → 响应配置（未配置默认成功）
	responses map[string]tuiStubResponse
	// requests 收到的请求信封（按序）
	requests []map[string]any
}

// setResponse 设置 method 的响应形态
func (s *tuiStubServer) setResponse(method string, ok bool, payload map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.responses[method] = tuiStubResponse{ok: ok, payload: payload}
}

// requestCount 返回收到的请求数
func (s *tuiStubServer) requestCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

// lastRequest 返回最后一条请求信封
func (s *tuiStubServer) lastRequest(t *testing.T) map[string]any {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	require.NotEmpty(t, s.requests, "应收到转发请求")
	return s.requests[len(s.requests)-1]
}

// newTuiStubServer 启动应答循环并完成 connection.ack 握手
func newTuiStubServer(t *testing.T) (*tuiStubServer, *routing.AgentClient) {
	t.Helper()
	ct := transport.NewChannelTransport()
	ac := routing.NewAgentClient(ct)
	stub := &tuiStubServer{ct: ct, responses: map[string]tuiStubResponse{}}

	ackData, _ := json.Marshal(transport.BuildConnectionAckFrame())
	ct.TrySendToRecvCh(ackData)
	require.NoError(t, ac.Connect(context.Background()))
	t.Cleanup(ac.Disconnect)

	go func() {
		for data := range ct.SendCh() {
			var envelope map[string]any
			if err := json.Unmarshal(data, &envelope); err != nil {
				continue
			}
			rid, _ := envelope["request_id"].(string)
			method, _ := envelope["method"].(string)
			stub.mu.Lock()
			stub.requests = append(stub.requests, envelope)
			cfg, configured := stub.responses[method]
			stub.mu.Unlock()
			if !configured {
				cfg = tuiStubResponse{ok: true, payload: map[string]any{"ok": true}}
			}
			resp := e2a.NewE2AResponse()
			resp.RequestID = rid
			resp.ResponseKind = e2a.E2AResponseKindE2AComplete
			if cfg.ok {
				resp.Status = e2a.E2AResponseStatusSucceeded
				resp.Body = map[string]any{"result": cfg.payload}
			} else {
				resp.Status = e2a.E2AResponseStatusFailed
				resp.Body = map[string]any{"details": cfg.payload}
			}
			resp.EnsureTimestamp()
			respData, _ := json.Marshal(resp.ToMap())
			ct.TrySendToRecvCh(respData)
		}
	}()
	t.Cleanup(func() { _ = ct.Close() })
	return stub, ac
}

// tuiHandlerFixture 安装 /tui binding 并返回 fakeChannel
func tuiHandlerFixture(ac *routing.AgentClient) *fakeChannel {
	server := &fakeChannel{}
	BuildRouteBinding(RouteParams{AgentClient: ac}).Install(server)
	return server
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestTuiSessionRebind_参数校验不转发 验证缺参/非对象在校验阶段直接 BAD_REQUEST。
func TestTuiSessionRebind_参数校验不转发(t *testing.T) {
	server := tuiHandlerFixture(nil)
	h := server.handlers["session.rebind_project"]
	require.NotNil(t, h)

	cases := []struct {
		name      string
		params    map[string]any
		sessionID string
		wantErr   string
	}{
		{"params 非对象", nil, "s1", "params must be object"},
		{"缺 session_id", map[string]any{"project_dir": "/p"}, "", "session_id is required"},
		{"缺 project_dir", map[string]any{}, "env-sid", "project_dir is required"},
		{"project_dir 空白", map[string]any{"project_dir": "   "}, "env-sid", "project_dir is required"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server.calls = nil
			require.NoError(t, h(nil, "req-1", tc.params, tc.sessionID))
			require.Len(t, server.calls, 1)
			call := server.calls[0]
			require.False(t, call.ok)
			require.Equal(t, "BAD_REQUEST", call.code)
			require.Equal(t, tc.wantErr, call.errMsg)
		})
	}
}

// TestTuiSessionHandlers_AgentServer不可达 验证三方法在 client 缺失/未就绪时回 SERVICE_UNAVAILABLE。
func TestTuiSessionHandlers_AgentServer不可达(t *testing.T) {
	for _, method := range []string{"session.rebind_project", "session.color_set", "session.preview"} {
		t.Run(method+" nil client", func(t *testing.T) {
			server := tuiHandlerFixture(nil)
			h := server.handlers[method]
			require.NotNil(t, h)
			params := map[string]any{"session_id": "s1", "project_dir": "/p"}
			require.NoError(t, h(nil, "req-1", params, "s1"))
			require.Len(t, server.calls, 1)
			call := server.calls[0]
			require.False(t, call.ok)
			require.Equal(t, "SERVICE_UNAVAILABLE", call.code)
			require.Equal(t, "AgentServer is unavailable", call.errMsg)
		})
		t.Run(method+" 未就绪 client", func(t *testing.T) {
			ct := transport.NewChannelTransport()
			ac := routing.NewAgentClient(ct) // 未 Connect，ServerReady=false
			t.Cleanup(func() { _ = ct.Close() })
			server := tuiHandlerFixture(ac)
			h := server.handlers[method]
			params := map[string]any{"session_id": "s1", "project_dir": "/p"}
			require.NoError(t, h(nil, "req-1", params, "s1"))
			require.Len(t, server.calls, 1)
			call := server.calls[0]
			require.False(t, call.ok)
			require.Equal(t, "SERVICE_UNAVAILABLE", call.code)
			require.Equal(t, "AgentServer is unavailable", call.errMsg)
		})
	}
}

// TestTuiSessionRebind_转发成功与参数 验证 session.rebind_project 转发字段与成功载荷透传。
func TestTuiSessionRebind_转发成功与参数(t *testing.T) {
	stub, ac := newTuiStubServer(t)
	server := tuiHandlerFixture(ac)
	h := server.handlers["session.rebind_project"]

	params := map[string]any{
		"session_id":  "s-param",
		"project_dir": "  /new/dir  ",
		"extra":       "keep-me",
	}
	require.NoError(t, h(nil, "req-rebind", params, "s-envelope"))

	req := stub.lastRequest(t)
	require.Equal(t, "session.rebind_project", req["method"])
	require.Equal(t, "tui", req["channel"])
	require.Equal(t, "s-param", req["session_id"])
	reqParams, ok := req["params"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "s-param", reqParams["session_id"])
	require.Equal(t, "/new/dir", reqParams["project_dir"])
	require.Equal(t, "keep-me", reqParams["extra"])

	require.Len(t, server.calls, 1)
	call := server.calls[0]
	require.True(t, call.ok)
	require.Equal(t, map[string]any{"ok": true}, call.payload)
	require.Empty(t, call.errMsg)
	require.Empty(t, call.code)

	// 缺 params.session_id 时回退 sessionID
	require.NoError(t, h(nil, "req-fallback", map[string]any{"project_dir": "/d"}, "env-sid"))
	req = stub.lastRequest(t)
	require.Equal(t, "env-sid", req["session_id"])
	reqParams, _ = req["params"].(map[string]any)
	require.Equal(t, "env-sid", reqParams["session_id"])
}

// TestTuiSessionRebind_错误载荷透传 验证失败响应的 error/code 提取与默认值。
func TestTuiSessionRebind_错误载荷透传(t *testing.T) {
	stub, ac := newTuiStubServer(t)
	server := tuiHandlerFixture(ac)
	h := server.handlers["session.rebind_project"]

	stub.setResponse("session.rebind_project", false,
		map[string]any{"error": "project_dir must be a non-empty absolute path", "code": "BAD_REQUEST"})
	require.NoError(t, h(nil, "req-1", map[string]any{"project_dir": "/p"}, "s1"))
	call := server.calls[len(server.calls)-1]
	require.False(t, call.ok)
	require.Equal(t, "project_dir must be a non-empty absolute path", call.errMsg)
	require.Equal(t, "BAD_REQUEST", call.code)

	// code 空白字符串按 None 处理（帧不携带 code）
	stub.setResponse("session.rebind_project", false, map[string]any{"code": "   "})
	require.NoError(t, h(nil, "req-2", map[string]any{"project_dir": "/p"}, "s1"))
	call = server.calls[len(server.calls)-1]
	require.False(t, call.ok)
	require.Equal(t, "session.rebind_project failed", call.errMsg)
	require.Empty(t, call.code)
}

// TestTuiSessionProxy_成功与错误映射 验证 color_set/preview 薄代理语义。
func TestTuiSessionProxy_成功与错误映射(t *testing.T) {
	stub, ac := newTuiStubServer(t)
	server := tuiHandlerFixture(ac)

	stub.setResponse("session.color_set", true, map[string]any{"accent_color": "purple"})
	require.NoError(t, server.handlers["session.color_set"](nil, "req-color",
		map[string]any{"session_id": "s1", "color": "purple"}, "s1"))
	call := server.calls[len(server.calls)-1]
	require.True(t, call.ok)
	require.Equal(t, "purple", call.payload["accent_color"])
	req := stub.lastRequest(t)
	require.Equal(t, "session.color_set", req["method"])
	require.Equal(t, "tui", req["channel"])
	require.Equal(t, "s1", req["session_id"])

	// 错误：自定义 error/code
	stub.setResponse("session.preview", false, map[string]any{"error": "session not found", "code": "NOT_FOUND"})
	require.NoError(t, server.handlers["session.preview"](nil, "req-prev",
		map[string]any{"session_id": "s2"}, "s2"))
	call = server.calls[len(server.calls)-1]
	require.False(t, call.ok)
	require.Equal(t, "session not found", call.errMsg)
	require.Equal(t, "NOT_FOUND", call.code)
	require.Nil(t, call.payload)

	// 错误：缺 error/code → 默认 "<method> failed" / BAD_REQUEST
	stub.setResponse("session.preview", false, map[string]any{})
	require.NoError(t, server.handlers["session.preview"](nil, "req-prev2",
		nil, "s2"))
	call = server.calls[len(server.calls)-1]
	require.False(t, call.ok)
	require.Equal(t, "session.preview failed", call.errMsg)
	require.Equal(t, "BAD_REQUEST", call.code)
}
