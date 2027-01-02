package routing

import (
	"encoding/json"
	"math"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/swarm/e2a"
	"github.com/uapclaw/uapclaw-go/internal/swarm/transport"
)

// ──────────────────────────── 测试辅助 ────────────────────────────

// proxyStub AgentServer 桩：应答 E2A 请求并记录请求信封。
type proxyStub struct {
	// mu 保护 requests / handler
	mu sync.Mutex
	// requests 收到的请求信封（解码后的 map）
	requests []map[string]any
	// handlers 按 method 返回 (payload, failure)；failure 非 nil → E2A 失败响应
	handlers map[string]func(env map[string]any) (map[string]any, map[string]any)
	// defaultHandler 未配置 method 时的处理器（nil → 回显 {"ok": true}）
	defaultHandler func(env map[string]any) (map[string]any, map[string]any)
	// ct 传输通道
	ct *transport.ChannelTransport
	// ac 被测客户端
	ac *AgentClient
}

// newProxyStub 启动应答循环并完成 connection.ack 握手。
func newProxyStub(t *testing.T) *proxyStub {
	t.Helper()
	ct := transport.NewChannelTransport()
	ac := NewAgentClient(ct)
	stub := &proxyStub{
		handlers: map[string]func(env map[string]any) (map[string]any, map[string]any){},
		ct:       ct,
		ac:       ac,
	}
	ackData, _ := json.Marshal(transport.BuildConnectionAckFrame())
	ct.TrySendToRecvCh(ackData)
	require.NoError(t, ac.Connect(t.Context()))
	t.Cleanup(ac.Disconnect)

	go func() {
		for data := range ct.SendCh() {
			var envelope map[string]any
			if err := json.Unmarshal(data, &envelope); err != nil {
				continue
			}
			stub.mu.Lock()
			stub.requests = append(stub.requests, envelope)
			method, _ := envelope["method"].(string)
			handler := stub.handlers[method]
			if handler == nil {
				handler = stub.defaultHandler
			}
			stub.mu.Unlock()
			rid, _ := envelope["request_id"].(string)
			var payload map[string]any
			var failure map[string]any
			if handler != nil {
				payload, failure = handler(envelope)
			} else {
				payload = map[string]any{"ok": true}
			}
			resp := e2a.NewE2AResponse()
			resp.RequestID = rid
			resp.EnsureTimestamp()
			if failure != nil {
				resp.ResponseKind = e2a.E2AResponseKindE2AError
				resp.Status = e2a.E2AResponseStatusFailed
				resp.Body = map[string]any{"details": failure}
			} else {
				resp.ResponseKind = e2a.E2AResponseKindE2AComplete
				resp.Status = e2a.E2AResponseStatusSucceeded
				resp.Body = map[string]any{"result": payload}
			}
			respData, _ := json.Marshal(resp.ToMap())
			ct.TrySendToRecvCh(respData)
		}
	}()
	t.Cleanup(func() { _ = ct.Close() })
	return stub
}

// setMethod 设置某方法的响应处理器。
func (s *proxyStub) setMethod(method string, handler func(env map[string]any) (map[string]any, map[string]any)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handlers[method] = handler
}

// lastRequest 返回最近一次请求信封。
func (s *proxyStub) lastRequest() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.requests) == 0 {
		return nil
	}
	return s.requests[len(s.requests)-1]
}

// requestCount 返回请求次数。
func (s *proxyStub) requestCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

// fakeProxyChannel 记录 ProxyUnaryRequest 回写的帧。
type fakeProxyChannel struct {
	// id 通道标识
	id string
	// mu 保护 calls
	mu sync.Mutex
	// calls 回写记录
	calls []proxyChannelCall
}

// proxyChannelCall 一次 SendResponse 调用。
type proxyChannelCall struct {
	reqID   string
	ok      bool
	payload map[string]any
	errMsg  string
	code    string
	ws      any
}

// ChannelID 返回通道标识。
func (c *fakeProxyChannel) ChannelID() string { return c.id }

// SendResponse 记录回写帧。
func (c *fakeProxyChannel) SendResponse(ws any, reqID string, ok bool, payload map[string]any, errMsg, code string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, proxyChannelCall{
		reqID: reqID, ok: ok, payload: payload, errMsg: errMsg, code: code, ws: ws,
	})
}

// lastCall 返回最近一次回写记录。
func (c *fakeProxyChannel) lastCall() proxyChannelCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.calls) == 0 {
		return proxyChannelCall{}
	}
	return c.calls[len(c.calls)-1]
}

// callCount 返回回写次数。
func (c *fakeProxyChannel) callCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.calls)
}

// ──────────────────────────── fetch request id ────────────────────────────

// TestNewFetchRequestID 验证 fetch 前缀、唯一性与随机后缀格式。
func TestNewFetchRequestID(t *testing.T) {
	first := NewFetchRequestID()
	second := NewFetchRequestID()
	assert.True(t, len(first) > len("fetch-"), "request_id 应带 fetch- 前缀")
	assert.Equal(t, "fetch-", first[:len("fetch-")])
	assert.NotEqual(t, first, second, "连续生成的 request_id 不得相同")
	// 形如 fetch-<数字>-<8位hex>
	assert.Regexp(t, `^fetch-\d+-[0-9a-f]{8}$`, first)
}

// ──────────────────────────── 超时策略 ────────────────────────────

// TestCoerceClientTimeoutMs 覆盖 bool/int/float/string 各分支。
func TestCoerceClientTimeoutMs(t *testing.T) {
	cases := []struct {
		name  string
		value any
		want  int
	}{
		{"bool true 不接受", true, 0},
		{"bool false 不接受", false, 0},
		{"int 正数", 1500, 1500},
		{"int 零", 0, 0},
		{"int 负数", -5, 0},
		{"int64 正数", int64(2500), 2500},
		{"float 整数值", 1500.0, 1500},
		{"float 非整数", 1500.5, 0},
		{"float NaN", math.NaN(), 0},
		{"string 数字带空格", " 2500 ", 2500},
		{"string 非数字", "abc", 0},
		{"string 负数", "-10", 0},
		{"string 零", "0", 0},
		{"nil", nil, 0},
		{"其他类型", struct{}{}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, CoerceClientTimeoutMs(tc.value))
		})
	}
}

// TestResolveAgentRequestTimeoutSeconds 覆盖 TUI 超时策略全分支。
func TestResolveAgentRequestTimeoutSeconds(t *testing.T) {
	// web 通道不走 TUI 上限
	assert.Equal(t, 0.0, ResolveAgentRequestTimeoutSeconds("web", "project.git.diff_status", false, 5000))
	// 流式请求不设上限
	assert.Equal(t, 0.0, ResolveAgentRequestTimeoutSeconds("tui", "chat.send", true, 5000))
	// 豁免方法
	assert.Equal(t, 0.0, ResolveAgentRequestTimeoutSeconds("tui", "chat.swarmflow_reply", false, 5000))
	assert.Equal(t, 0.0, ResolveAgentRequestTimeoutSeconds("tui", "schedule.run", false, 5000))
	assert.Equal(t, 0.0, ResolveAgentRequestTimeoutSeconds("tui", "schedule.check_config", false, 5000))
	assert.Equal(t, 0.0, ResolveAgentRequestTimeoutSeconds("tui", "harmonyos.dev_init", false, 5000))
	// 默认 25s
	assert.Equal(t, 25.0, ResolveAgentRequestTimeoutSeconds("tui", "session.list", false, nil))
	// 客户端 timeout_ms 减 grace（5s），下限 1s，上限 55s
	assert.Equal(t, 5.0, ResolveAgentRequestTimeoutSeconds("tui", "session.list", false, 10000))
	assert.Equal(t, 1.0, ResolveAgentRequestTimeoutSeconds("tui", "session.list", false, 1000))
	assert.Equal(t, 50.0, ResolveAgentRequestTimeoutSeconds("tui", "session.list", false, 55000))
	assert.Equal(t, 55.0, ResolveAgentRequestTimeoutSeconds("tui", "session.list", false, 100000))
	// command.workflows 使用 2s grace
	assert.Equal(t, 8.0, ResolveAgentRequestTimeoutSeconds("tui", "command.workflows", false, 10000))
	// 扩展前缀与扩展方法默认 55s
	assert.Equal(t, 55.0, ResolveAgentRequestTimeoutSeconds("tui", "permissions.tools.list", false, nil))
	assert.Equal(t, 55.0, ResolveAgentRequestTimeoutSeconds("tui", "permissions.rules.list", false, nil))
	assert.Equal(t, 55.0, ResolveAgentRequestTimeoutSeconds("tui", "command.workflows", false, nil))
}

// TestResolveAgentRequestTimeoutSeconds_环境变量 覆盖 TUI 默认值环境变量读取与非法降级。
func TestResolveAgentRequestTimeoutSeconds_环境变量(t *testing.T) {
	t.Setenv("GATEWAY_TUI_UNARY_TIMEOUT_SECONDS", "30")
	assert.Equal(t, 30.0, ResolveAgentRequestTimeoutSeconds("tui", "session.list", false, nil))
	t.Setenv("GATEWAY_TUI_UNARY_TIMEOUT_SECONDS", "999")
	assert.Equal(t, 25.0, ResolveAgentRequestTimeoutSeconds("tui", "session.list", false, nil))
	t.Setenv("GATEWAY_TUI_UNARY_TIMEOUT_SECONDS", "abc")
	assert.Equal(t, 25.0, ResolveAgentRequestTimeoutSeconds("tui", "session.list", false, nil))
}

// TestRequestTimeoutFromEnvelope 验证信封 channel_context / metadata 内 timeout_ms 读取。
func TestRequestTimeoutFromEnvelope(t *testing.T) {
	assert.Equal(t, 0.0, RequestTimeoutFromEnvelope(nil))

	env := e2a.NewE2AEnvelope()
	env.Channel = "tui"
	env.Method = "session.list"
	env.ChannelContext = map[string]any{"client_timeout_ms": 10000}
	assert.Equal(t, 5.0, RequestTimeoutFromEnvelope(env))

	env2 := e2a.NewE2AEnvelope()
	env2.Channel = "tui"
	env2.Method = "session.list"
	env2.ChannelContext = map[string]any{"metadata": map[string]any{"client_timeout_ms": 20000}}
	assert.Equal(t, 15.0, RequestTimeoutFromEnvelope(env2))

	env3 := e2a.NewE2AEnvelope()
	env3.Channel = "web"
	env3.Method = "session.list"
	assert.Equal(t, 0.0, RequestTimeoutFromEnvelope(env3))
}

// TestSendAgentRequestWithTimeout 验证成功直连与超时转换。
func TestSendAgentRequestWithTimeout(t *testing.T) {
	stub := newProxyStub(t)
	env := e2a.E2AFromAgentFields("req-ok", e2a.WithFieldChannelID("web"), e2a.WithFieldReqMethod("session.list"))
	resp, err := SendAgentRequestWithTimeout(stub.ac, env, "test", 2)
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.True(t, resp.OK)

	// 超时：无 responder 的 ready 客户端 + 极短超时
	ct := transport.NewChannelTransport()
	ac := NewAgentClient(ct)
	ackData, _ := json.Marshal(transport.BuildConnectionAckFrame())
	ct.TrySendToRecvCh(ackData)
	require.NoError(t, ac.Connect(t.Context()))
	t.Cleanup(ac.Disconnect)
	t.Cleanup(func() { _ = ct.Close() })

	timeoutEnv := e2a.E2AFromAgentFields("req-timeout", e2a.WithFieldChannelID("web"), e2a.WithFieldReqMethod("session.list"))
	_, err = SendAgentRequestWithTimeout(ac, timeoutEnv, "test", 0.05)
	require.Error(t, err)
	var timeoutErr *AgentRequestTimeoutError
	require.ErrorAs(t, err, &timeoutErr)
	assert.Equal(t, AgentServerTimeoutError, timeoutErr.Error())
}

// TestAgentRequestTimeoutError_Error 验证默认与自定义文案。
func TestAgentRequestTimeoutError_Error(t *testing.T) {
	assert.Equal(t, AgentServerTimeoutError, (&AgentRequestTimeoutError{}).Error())
	assert.Equal(t, "custom timeout", (&AgentRequestTimeoutError{Message: "custom timeout"}).Error())
	assert.Contains(t, (&DuplicateRequestIdError{RequestID: "r1"}).Error(), "r1")
}

// ──────────────────────────── ProxyUnaryRequest ────────────────────────────

// TestProxyUnaryRequest_不可达 验证 nil / 未就绪客户端返回 SERVICE_UNAVAILABLE。
func TestProxyUnaryRequest_不可达(t *testing.T) {
	ch := &fakeProxyChannel{id: "web"}
	assert.True(t, ProxyUnaryRequest(ProxyUnaryRequestOptions{
		Channel: ch, AgentClient: nil, ReqID: "r1", ReqMethod: "project.git.commit",
	}))
	last := ch.lastCall()
	assert.False(t, last.ok)
	assert.Equal(t, "AgentServer is unavailable", last.errMsg)
	assert.Equal(t, ServiceUnavailableCode, last.code)

	notReady := NewAgentClient(transport.NewChannelTransport())
	ProxyUnaryRequest(ProxyUnaryRequestOptions{
		Channel: ch, AgentClient: notReady, ReqID: "r2", ReqMethod: "project.git.commit",
	})
	last = ch.lastCall()
	assert.Equal(t, ServiceUnavailableCode, last.code)
}

// TestProxyUnaryRequest_成功转发 验证参数裁剪/补充、信封字段、on_done 与成功响应。
func TestProxyUnaryRequest_成功转发(t *testing.T) {
	stub := newProxyStub(t)
	stub.setMethod("project.git.commit", func(env map[string]any) (map[string]any, map[string]any) {
		return map[string]any{"committed": true}, nil
	})
	ch := &fakeProxyChannel{id: "web"}
	var doneOK bool
	var donePayload map[string]any
	doneCalled := false
	ws := struct{ name string }{name: "ws"}
	handled := ProxyUnaryRequest(ProxyUnaryRequestOptions{
		Channel:     ch,
		AgentClient: stub.ac,
		WS:          ws,
		ReqID:       "req-commit-1",
		Params: map[string]any{
			"project_id": "p1",
			"user_id":    "legacy-should-drop",
			"drop_me":    "x",
		},
		SessionID:   "s1",
		UserID:      "u1",
		ReqMethod:   "project.git.commit",
		Label:       "git-commit",
		ExtraParams: map[string]any{"extra": "ok"},
		DropParams:  []string{"drop_me"},
		OnDone: func(ok bool, payload map[string]any) {
			doneCalled = true
			doneOK = ok
			donePayload = payload
		},
	})
	assert.True(t, handled)
	last := ch.lastCall()
	assert.True(t, last.ok)
	assert.Equal(t, "req-commit-1", last.reqID)
	assert.Equal(t, map[string]any{"committed": true}, last.payload)
	assert.Equal(t, ws, last.ws)

	require.True(t, doneCalled)
	assert.True(t, doneOK)
	assert.Equal(t, map[string]any{"committed": true}, donePayload)

	env := stub.lastRequest()
	require.NotNil(t, env)
	assert.Equal(t, "req-commit-1", env["request_id"])
	assert.Equal(t, "web", env["channel"])
	assert.Equal(t, "s1", env["session_id"])
	assert.Equal(t, "u1", env["user_id"])
	assert.Equal(t, "project.git.commit", env["method"])
	params, _ := env["params"].(map[string]any)
	assert.Equal(t, "p1", params["project_id"])
	assert.Equal(t, "ok", params["extra"])
	assert.NotContains(t, params, "drop_me")
	assert.NotContains(t, params, "user_id")
}

// TestProxyUnaryRequest_失败与preserve开关 验证失败帧的 payload/error/code 组装。
func TestProxyUnaryRequest_失败与preserve开关(t *testing.T) {
	stub := newProxyStub(t)
	stub.setMethod("project.git.commit", func(env map[string]any) (map[string]any, map[string]any) {
		return nil, map[string]any{"error": "merge in progress", "code": "CONFLICT", "status": 409}
	})
	ch := &fakeProxyChannel{id: "web"}

	// 不保留错误 payload：payload 为空 map，错误码从 payload 提取
	ProxyUnaryRequest(ProxyUnaryRequestOptions{
		Channel: ch, AgentClient: stub.ac, ReqID: "r1",
		Params: map[string]any{"project_id": "p1"}, ReqMethod: "project.git.commit",
	})
	last := ch.lastCall()
	assert.False(t, last.ok)
	assert.Equal(t, "merge in progress", last.errMsg)
	assert.Equal(t, "CONFLICT", last.code)
	assert.Empty(t, last.payload)

	// 保留错误 payload（Git 结构化错误用）
	var onDoneCalled bool
	var onDoneOK bool
	ProxyUnaryRequest(ProxyUnaryRequestOptions{
		Channel: ch, AgentClient: stub.ac, ReqID: "r2",
		Params: map[string]any{"project_id": "p1"}, ReqMethod: "project.git.commit",
		PreserveErrorPayload: true,
		OnDone: func(ok bool, payload map[string]any) {
			onDoneCalled = true
			onDoneOK = ok
			assert.Equal(t, "CONFLICT", payload["code"])
		},
	})
	last = ch.lastCall()
	assert.False(t, last.ok)
	assert.True(t, onDoneCalled)
	assert.False(t, onDoneOK)
	assert.Equal(t, map[string]any{"error": "merge in progress", "code": "CONFLICT", "status": float64(409)}, last.payload)
}

// TestProxyUnaryRequest_失败缺省错误信息与错误码 验证 payload 缺省回退与 falsy 判定。
func TestProxyUnaryRequest_失败缺省错误信息与错误码(t *testing.T) {
	stub := newProxyStub(t)
	stub.setMethod("project.git.commit", func(env map[string]any) (map[string]any, map[string]any) {
		return nil, map[string]any{"error": "", "code": false, "status": map[string]any{"k": 1}}
	})
	ch := &fakeProxyChannel{id: "web"}
	ProxyUnaryRequest(ProxyUnaryRequestOptions{
		Channel: ch, AgentClient: stub.ac, ReqID: "r1",
		ReqMethod:        "project.git.commit",
		DefaultErrorCode: "CUSTOM_CODE",
	})
	last := ch.lastCall()
	assert.False(t, last.ok)
	assert.Equal(t, "project.git.commit failed", last.errMsg)
	assert.Equal(t, "CUSTOM_CODE", last.code)

	// 默认 BAD_REQUEST
	ProxyUnaryRequest(ProxyUnaryRequestOptions{
		Channel: ch, AgentClient: stub.ac, ReqID: "r2",
		ReqMethod: "project.git.commit",
	})
	assert.Equal(t, "BAD_REQUEST", ch.lastCall().code)
}

// TestProxyUnaryRequest_onDonePanic 验证 on_done 回调 panic 不影响已完成的请求回写。
func TestProxyUnaryRequest_onDonePanic(t *testing.T) {
	stub := newProxyStub(t)
	stub.setMethod("project.git.commit", func(env map[string]any) (map[string]any, map[string]any) {
		return map[string]any{"ok": true}, nil
	})
	ch := &fakeProxyChannel{id: "web"}
	ProxyUnaryRequest(ProxyUnaryRequestOptions{
		Channel: ch, AgentClient: stub.ac, ReqID: "r1",
		ReqMethod: "project.git.commit",
		OnDone:    func(bool, map[string]any) { panic("boom") },
	})
	last := ch.lastCall()
	assert.True(t, last.ok)
	assert.Equal(t, map[string]any{"ok": true}, last.payload)
}

// TestProxyUnaryRequest_超时 验证超时映射 AGENT_SERVER_TIMEOUT。
func TestProxyUnaryRequest_超时(t *testing.T) {
	ct := transport.NewChannelTransport()
	ac := NewAgentClient(ct)
	ackData, _ := json.Marshal(transport.BuildConnectionAckFrame())
	ct.TrySendToRecvCh(ackData)
	require.NoError(t, ac.Connect(t.Context()))
	t.Cleanup(ac.Disconnect)
	t.Cleanup(func() { _ = ct.Close() })

	ch := &fakeProxyChannel{id: "web"}
	ProxyUnaryRequest(ProxyUnaryRequestOptions{
		Channel: ch, AgentClient: ac, ReqID: "r-timeout",
		ReqMethod: "project.git.commit", TimeoutSeconds: 0.05,
	})
	last := ch.lastCall()
	assert.False(t, last.ok)
	assert.Equal(t, AgentServerTimeoutError, last.errMsg)
	assert.Equal(t, AgentServerTimeoutCode, last.code)
}

// ──────────────────────────── FetchAgentUnary / FetchGitDiffStatus ────────────────────────────

// TestFetchAgentUnary_成功与失败 验证返回载荷与失败字段转发。
func TestFetchAgentUnary_成功与失败(t *testing.T) {
	// 不可达
	ok, payload := FetchAgentUnary(FetchAgentUnaryOptions{
		AgentClient: nil, ReqMethod: "project.git.diff_status", ChannelID: "web",
	})
	assert.False(t, ok)
	assert.Equal(t, "AgentServer is unavailable", payload["error"])
	assert.Equal(t, ServiceUnavailableCode, payload["code"])

	stub := newProxyStub(t)
	stub.setMethod("project.git.diff_status", func(env map[string]any) (map[string]any, map[string]any) {
		return map[string]any{"project_id": "p1"}, nil
	})
	ok, payload = FetchAgentUnary(FetchAgentUnaryOptions{
		AgentClient: stub.ac,
		ReqMethod:   "project.git.diff_status",
		Params:      map[string]any{"project_id": "p1"},
		SessionID:   "s1",
		UserID:      "u1",
		ChannelID:   "web",
		Label:       "git-watch",
	})
	require.True(t, ok)
	assert.Equal(t, "p1", payload["project_id"])
	env := stub.lastRequest()
	assert.Equal(t, "s1", env["session_id"])
	assert.Equal(t, "u1", env["user_id"])
	assert.Equal(t, "web", env["channel"])

	// 失败带 status（整数转发）
	stub.setMethod("project.git.diff_status", func(env map[string]any) (map[string]any, map[string]any) {
		return nil, map[string]any{"error": "not a repo", "code": "NOT_GIT_REPOSITORY", "status": 400}
	})
	ok, payload = FetchAgentUnary(FetchAgentUnaryOptions{
		AgentClient: stub.ac, ReqMethod: "project.git.diff_status", ChannelID: "web",
	})
	assert.False(t, ok)
	assert.Equal(t, "not a repo", payload["error"])
	assert.Equal(t, "NOT_GIT_REPOSITORY", payload["code"])
	assert.Equal(t, 400, payload["status"])

	// 失败缺省 error/code，且 bool/non-int status 不转发
	stub.setMethod("project.git.diff_status", func(env map[string]any) (map[string]any, map[string]any) {
		return nil, map[string]any{"status": true}
	})
	ok, payload = FetchAgentUnary(FetchAgentUnaryOptions{
		AgentClient: stub.ac, ReqMethod: "project.git.diff_status", ChannelID: "web",
	})
	assert.False(t, ok)
	assert.Equal(t, "project.git.diff_status failed", payload["error"])
	assert.Equal(t, "BAD_REQUEST", payload["code"])
	assert.NotContains(t, payload, "status")

	stub.setMethod("project.git.diff_status", func(env map[string]any) (map[string]any, map[string]any) {
		return nil, map[string]any{"error": "bad", "code": "E", "status": 4.5}
	})
	ok, payload = FetchAgentUnary(FetchAgentUnaryOptions{
		AgentClient: stub.ac, ReqMethod: "project.git.diff_status", ChannelID: "web",
	})
	assert.False(t, ok)
	assert.NotContains(t, payload, "status")
}

// TestFetchAgentUnary_超时 验证超时映射为统一错误。
func TestFetchAgentUnary_超时(t *testing.T) {
	ct := transport.NewChannelTransport()
	ac := NewAgentClient(ct)
	ackData, _ := json.Marshal(transport.BuildConnectionAckFrame())
	ct.TrySendToRecvCh(ackData)
	require.NoError(t, ac.Connect(t.Context()))
	t.Cleanup(ac.Disconnect)
	t.Cleanup(func() { _ = ct.Close() })

	ok, payload := FetchAgentUnary(FetchAgentUnaryOptions{
		AgentClient: ac, ReqMethod: "project.git.diff_status", ChannelID: "web",
		TimeoutSeconds: 0.05,
	})
	assert.False(t, ok)
	assert.Equal(t, AgentServerTimeoutError, payload["error"])
	assert.Equal(t, AgentServerTimeoutCode, payload["code"])
}

// TestFetchGitDiffStatus_请求构造 验证 params/session/hunk_paths/user_id 构造。
func TestFetchGitDiffStatus_请求构造(t *testing.T) {
	stub := newProxyStub(t)
	stub.setMethod("project.git.diff_status", func(env map[string]any) (map[string]any, map[string]any) {
		return map[string]any{"project_id": "p1"}, nil
	})

	ok, payload := FetchGitDiffStatus(stub.ac, "p1", "", false, false, nil, "", "web")
	require.True(t, ok)
	assert.Equal(t, "p1", payload["project_id"])
	env := stub.lastRequest()
	assert.Equal(t, "project.git.diff_status", env["method"])
	params, _ := env["params"].(map[string]any)
	assert.Equal(t, "p1", params["project_id"])
	assert.Equal(t, false, params["include_files"])
	assert.Equal(t, false, params["include_hunks"])
	assert.NotContains(t, params, "session_id")
	assert.NotContains(t, params, "hunk_paths")

	ok, _ = FetchGitDiffStatus(stub.ac, "p1", "sess-1", true, true, []string{"/repo/a.txt"}, "u1", "web")
	require.True(t, ok)
	env = stub.lastRequest()
	assert.Equal(t, "sess-1", env["session_id"])
	assert.Equal(t, "u1", env["user_id"])
	params, _ = env["params"].(map[string]any)
	assert.Equal(t, "sess-1", params["session_id"])
	assert.Equal(t, true, params["include_files"])
	assert.Equal(t, true, params["include_hunks"])
	assert.Equal(t, []any{"/repo/a.txt"}, params["hunk_paths"])
}
