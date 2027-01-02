package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/swarm/e2a"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/routing"
	"github.com/uapclaw/uapclaw-go/internal/swarm/transport"
)

// ──────────────────────────── 测试辅助 ────────────────────────────

// lifecycleStubServer 模拟 AgentServer：经 ChannelTransport 应答 E2A 请求。
// lifecycle 相关 method 返回可配置 payload；project.lifecycle 返回可配置事件表。
type lifecycleStubServer struct {
	// t 传输通道
	t *transport.ChannelTransport
	// mu 保护以下可变配置
	mu sync.Mutex
	// payloads method → 响应 payload（session.delete 等）
	payloads map[string]map[string]any
	// failures method → 失败响应 details（模拟 AgentServer 返回 ok=false）
	failures map[string]map[string]any
	// events project.lifecycle events=true 返回的事件条目表
	events []map[string]any
	// polls project.lifecycle 请求计数
	polls int
	// lastParams method → 最近一次转发请求的 params
	lastParams map[string]map[string]any
	// lastSessionIDs method → 最近一次转发请求的信封 session_id
	lastSessionIDs map[string]string
}

// pollCount 返回 project.lifecycle 轮询次数。
func (s *lifecycleStubServer) pollCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.polls
}

// newLifecycleStubServer 启动应答循环并完成 connection.ack 握手。
func newLifecycleStubServer(t *testing.T) (*lifecycleStubServer, *routing.AgentClient) {
	t.Helper()
	ct := transport.NewChannelTransport()
	ac := routing.NewAgentClient(ct)
	stub := &lifecycleStubServer{
		t:              ct,
		payloads:       map[string]map[string]any{},
		failures:       map[string]map[string]any{},
		lastParams:     map[string]map[string]any{},
		lastSessionIDs: map[string]string{},
	}

	// connection.ack 握手（AgentClient.Connect 等待该帧）
	ackData, _ := json.Marshal(transport.BuildConnectionAckFrame())
	ct.TrySendToRecvCh(ackData)

	// receiverLoop 的生命周期跟随 Connect 传入的 ctx（WithCancel 派生），
	// 必须用 Background：短超时 ctx 会把响应泵一起带走
	require.NoError(t, ac.Connect(context.Background()))
	t.Cleanup(ac.Disconnect)

	// 应答循环：读 sendCh，按 method 构造 E2AResponse 写回 recvCh
	go func() {
		for data := range ct.SendCh() {
			var envelope map[string]any
			if err := json.Unmarshal(data, &envelope); err != nil {
				continue
			}
			rid, _ := envelope["request_id"].(string)
			method, _ := envelope["method"].(string)
			reqParams, _ := envelope["params"].(map[string]any)
			reqSessionID, _ := envelope["session_id"].(string)
			stub.mu.Lock()
			stub.lastParams[method] = reqParams
			stub.lastSessionIDs[method] = reqSessionID
			var payload map[string]any
			failure := stub.failures[method]
			if method == "project.lifecycle" {
				stub.polls++
				// 深拷贝事件表：payload 在锁外经 json.Marshal 读，测试 goroutine
				// 会并发改 events[0]["payload"]，直接引用会触发 race。
				payload = map[string]any{"events": deepCopyEvents(stub.events)}
			} else {
				payload = stub.payloads[method]
			}
			stub.mu.Unlock()
			resp := e2a.NewE2AResponse()
			resp.RequestID = rid
			resp.EnsureTimestamp()
			if failure != nil {
				resp.ResponseKind = e2a.E2AResponseKindE2AError
				resp.Status = e2a.E2AResponseStatusFailed
				resp.Body = map[string]any{"details": failure}
			} else {
				if payload == nil {
					payload = map[string]any{"ok": true}
				}
				resp.ResponseKind = e2a.E2AResponseKindE2AComplete
				resp.Status = e2a.E2AResponseStatusSucceeded
				resp.Body = map[string]any{"result": payload}
			}
			respData, _ := json.Marshal(resp.ToMap())
			ct.TrySendToRecvCh(respData)
		}
	}()
	t.Cleanup(func() { _ = ct.Close() })
	return stub, ac
}

// setEvents 覆盖 project.lifecycle 事件表。
func (s *lifecycleStubServer) setEvents(events []map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = events
}

// deepCopyEvents 深拷贝事件表（payload map 一并复制），供锁外序列化。
func deepCopyEvents(events []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(events))
	for _, ev := range events {
		cp := make(map[string]any, len(ev))
		for k, v := range ev {
			if pm, ok := v.(map[string]any); ok {
				pcp := make(map[string]any, len(pm))
				for pk, pv := range pm {
					pcp[pk] = pv
				}
				cp[k] = pcp
			} else {
				cp[k] = v
			}
		}
		out = append(out, cp)
	}
	return out
}

// lastRequestParams 返回 method 最近一次收到的请求 params。
func (s *lifecycleStubServer) lastRequestParams(method string) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastParams[method]
}

// lastRequestSessionID 返回 method 最近一次收到的请求信封 session_id。
func (s *lifecycleStubServer) lastRequestSessionID(method string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastSessionIDs[method]
}

// setPayload 设置 method 响应 payload。
func (s *lifecycleStubServer) setPayload(method string, payload map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.payloads[method] = payload
}

// setFailure 设置 method 的失败响应 details（ok=false 的结构化错误载荷）。
func (s *lifecycleStubServer) setFailure(method string, payload map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures[method] = payload
}

// startLifecycleWSServer 起装配 lifecycle handler 的 WS 服务并返回客户端连接。
func startLifecycleWSServer(t *testing.T, wc *WebChannel, ac *routing.AgentClient) *websocket.Conn {
	t.Helper()
	RegisterLifecycleHandlers(wc, func() *routing.AgentClient { return ac }, nil)
	require.NoError(t, wc.Start(t.Context()))
	t.Cleanup(func() { _ = wc.Stop(t.Context()) })

	mux := http.NewServeMux()
	mux.HandleFunc("/ws", wc.HandleWebSocket)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// readNextEventFrame 依次读帧，跳过 res，返回第一个 event 帧与事件名；超时返回 nil。
func readNextEventFrame(t *testing.T, conn *websocket.Conn, timeout time.Duration) (map[string]any, string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		frame := readFrame(t, conn, time.Until(deadline))
		if frame["type"] == "event" {
			name, _ := frame["event"].(string)
			return frame, name
		}
	}
	return nil, ""
}

// ──────────────────────────── 回归用例 ────────────────────────────

// TestLifecycleDelete_受理即回sessionDeleted事件 0.5.1 删除不刷新回归（handler 侧）：
// 首次删除为异步受理（accepted=true/finalizing=true），Python :222-234 对
// session.* 逐条无条件 send_event——前端靠该帧移除列表条目。若实现按
// operation_id/受理态拦截（历史 Go 偏差），事件缺失、会话赖在列表里。
func TestLifecycleDelete_受理即回sessionDeleted事件(t *testing.T) {
	stub, ac := newLifecycleStubServer(t)
	wc := NewWebChannel(WebChannelConfig{Enabled: true}, nil, nil)
	conn := startLifecycleWSServer(t, wc, ac)

	stub.setPayload("session.delete", map[string]any{
		"session_id": "sess-1", "project_id": "p1",
		"accepted": true, "finalizing": true, "stop_pending": true,
	})
	sendReq(t, conn, "r-del", "session.delete", map[string]any{"session_id": "sess-1"})

	frame, name := readNextEventFrame(t, conn, 3*time.Second)
	require.NotNil(t, frame, "受理响应后必须紧跟 session.deleted 事件帧")
	assert.Equal(t, "session.deleted", name)
	payload, _ := frame["payload"].(map[string]any)
	assert.Equal(t, "sess-1", payload["session_id"])
}

// TestLifecycleWatch_补发事件名对齐Python 0.5.1 删除不刷新回归（watch 侧）：
// Python :83 派生事件名取 event 首段（session.lifecycle.updated → session.deleted）；
// 历史偏差用末段截尾产出 session.lifecycle.deleted，前端不识别、列表永不刷新。
func TestLifecycleWatch_补发事件名对齐Python(t *testing.T) {
	stub, ac := newLifecycleStubServer(t)
	wc := NewWebChannel(WebChannelConfig{Enabled: true}, nil, nil)
	conn := startLifecycleWSServer(t, wc, ac)

	// 初始 revision 1：watch 首轮轮询只登记 revision、不补发（Python :67-68 first 跳过）
	stub.setEvents([]map[string]any{{
		"event": "session.lifecycle.updated",
		"payload": map[string]any{
			"resource_id": "sess-1", "revision": 1, "project_id": "p1",
			"session_id": "sess-1",
		},
		"completed": true,
		"kind":      "delete",
		"result":    map[string]any{"session_id": "sess-1", "ok": true, "project_id": "p1"},
	}})

	// 触发 ensureWatch（handler 首行同位语义）
	stub.setPayload("session.archive", map[string]any{
		"session_id": "other", "ok": true, "project_id": "p1",
	})
	sendReq(t, conn, "r-watch", "session.archive", map[string]any{"session_id": "other"})
	readNextEventFrame(t, conn, 3*time.Second) // 消费即时事件，确保请求已处理

	// 等 watch 首轮轮询完成（间隔 2s，首轮只登记 revision 不补发），再升级 revision
	time.Sleep(3 * time.Second)
	stub.mu.Lock()
	stub.events[0]["payload"] = map[string]any{
		"resource_id": "sess-1", "revision": 2, "project_id": "p1",
		"session_id": "sess-1",
	}
	stub.mu.Unlock()

	frame, name := readNextEventFrame(t, conn, 8*time.Second)
	require.NotNil(t, frame, "watch 必须在轮询间隔内补发派生事件")
	// 首帧为本体事件 session.lifecycle.updated；继续等派生事件
	if name == "session.lifecycle.updated" {
		frame, name = readNextEventFrame(t, conn, 8*time.Second)
		require.NotNil(t, frame, "本体事件后必须紧跟派生事件")
	}
	assert.Equal(t, "session.deleted", name,
		"派生事件名必须取 event 首段（Python lifecycle_handlers.py :83）")
	payload, _ := frame["payload"].(map[string]any)
	assert.Equal(t, "sess-1", payload["session_id"])
	assert.Equal(t, "p1", payload["project_id"], "派生事件必须携带 payload.project_id")
}
