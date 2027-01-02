package web

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/routing"
)

// ──────────────────────────── 测试辅助 ────────────────────────────

// startProjectWSServer 起装配完整 Web handlers 的 WS 服务并返回通道与客户端连接。
func startProjectWSServer(t *testing.T, ac *routing.AgentClient) (*WebChannel, *websocket.Conn) {
	t.Helper()
	wc := NewWebChannel(WebChannelConfig{Enabled: true}, nil, nil)
	RegisterWebHandlers(&WebHandlersBindParams{Channel: wc, AgentClient: ac})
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
	return wc, conn
}

// callProjectWS 发一条 req 并收集期间收到的 res 与 event 帧（顺序无关）。
func callProjectWS(t *testing.T, conn *websocket.Conn, reqID, method string, params map[string]any) (map[string]any, []map[string]any) {
	t.Helper()
	sendReq(t, conn, reqID, method, params)
	var res map[string]any
	var events []map[string]any
	deadline := time.Now().Add(3 * time.Second)
	for res == nil && time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		_, data, err := conn.ReadMessage()
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			t.Fatalf("读取 WS 帧失败: %v", err)
		}
		var frame map[string]any
		require.NoError(t, json.Unmarshal(data, &frame))
		switch frame["type"] {
		case "res":
			if frame["id"] == reqID {
				res = frame
			}
		case "event":
			events = append(events, frame)
		}
	}
	require.NotNil(t, res, "未收到 %s 的 res 帧", method)
	// on_done 广播在 handler 内先于 res 写回连接发出，res 到达时事件帧必已先读到。
	return res, filterProjectEvents(events)
}

// filterProjectEvents 只保留 project.* 事件帧。
func filterProjectEvents(frames []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(frames))
	for _, frame := range frames {
		name, _ := frame["event"].(string)
		if strings.HasPrefix(name, "project.") {
			out = append(out, frame)
		}
	}
	return out
}

// findProjectEvent 查找指定事件名的帧。
func findProjectEvent(events []map[string]any, name string) map[string]any {
	for _, ev := range events {
		if ev["event"] == name {
			return ev
		}
	}
	return nil
}

// ──────────────────────────── 注册与不可用分支 ────────────────────────────

// TestProjectHandlers_注册五方法 验证五个项目写方法均已注册到 WebChannel。
func TestProjectHandlers_注册五方法(t *testing.T) {
	d := RegisterWebHandlers(nil)
	for _, method := range []string{
		"project.create", "project.rename", "project.pin", "project.remove", "project.restore",
	} {
		_, ok := d.methodHandlers[method]
		assert.True(t, ok, "方法未注册: %s", method)
	}
}

// TestProjectForward_无客户端回SERVICE_UNAVAILABLE 缺 AgentServer 客户端时五方法回
// SERVICE_UNAVAILABLE「AgentServer is unavailable」（Python proxy_unary_request 语义）。
func TestProjectForward_无客户端回SERVICE_UNAVAILABLE(t *testing.T) {
	wcNil := RegisterWebHandlers(nil)
	cases := map[string]map[string]any{
		"project.create":  {"name": "p"},
		"project.rename":  {"project_id": "p1", "name": "n"},
		"project.pin":     {"project_id": "p1", "pinned": true},
		"project.remove":  {"project_id": "p1"},
		"project.restore": {"project_id": "p1"},
	}
	for method, params := range cases {
		_, err := dispatch(wcNil, method, params, "sid")
		require.Error(t, err, "%s 无客户端应失败", method)
		assert.Equal(t, WsErrServiceUnavailable, errorCode(err), method)
		assert.Equal(t, "AgentServer is unavailable", err.Error(), method)
	}
}

// TestProjectRemove_参数前置校验 project.remove 在网关侧先校验 project_id：
// 缺失回 BAD_REQUEST「project_id is required」，默认项目回 FORBIDDEN。
func TestProjectRemove_参数前置校验(t *testing.T) {
	_, ac := newLifecycleStubServer(t)
	wc := RegisterWebHandlers(&WebHandlersBindParams{AgentClient: ac})

	_, err := dispatch(wc, "project.remove", map[string]any{}, "sid")
	require.Error(t, err)
	assert.Equal(t, WsErrBadRequest, errorCode(err))
	assert.Equal(t, "project_id is required", err.Error())

	_, err = dispatch(wc, "project.remove", map[string]any{"project_id": "default"}, "sid")
	require.Error(t, err)
	assert.Equal(t, "FORBIDDEN", errorCode(err))
	assert.Equal(t, "default project cannot be removed", err.Error())

	_, err = dispatch(wc, "project.remove", map[string]any{"project_id": "default_code"}, "sid")
	require.Error(t, err)
	assert.Equal(t, "FORBIDDEN", errorCode(err))
	assert.Equal(t, "default project cannot be removed", err.Error())

}

// ──────────────────────────── project.create 与广播 ────────────────────────────

// TestProjectCreate_restoredTrue广播与字段透传 create 成功且 restored=true 时广播
// project.restored，响应保留全部字段。
func TestProjectCreate_restoredTrue广播与字段透传(t *testing.T) {
	stub, ac := newLifecycleStubServer(t)
	stub.setPayload("project.create", map[string]any{
		"project_id":  "p1",
		"name":        "Demo",
		"project_dir": "/tmp/demo",
		"restored":    true,
		"work_mode":   "code",
		"git":         map[string]any{"state": "ready"},
	})
	_, conn := startProjectWSServer(t, ac)

	res, events := callProjectWS(t, conn, "r-create-1", "project.create", map[string]any{
		"name": "Demo", "project_dir": "/tmp/demo",
	})
	require.Equal(t, true, res["ok"])
	payload, _ := res["payload"].(map[string]any)
	assert.Equal(t, "p1", payload["project_id"])
	assert.Equal(t, true, payload["restored"])
	assert.Equal(t, "code", payload["work_mode"])

	ev := findProjectEvent(events, "project.restored")
	require.NotNil(t, ev, "restored=true 必须广播 project.restored")
	evPayload, _ := ev["payload"].(map[string]any)
	assert.Equal(t, "p1", evPayload["project_id"])
}

// TestProjectCreate_restoredFalse不广播 新建项目（restored=false）不广播。
func TestProjectCreate_restoredFalse不广播(t *testing.T) {
	stub, ac := newLifecycleStubServer(t)
	stub.setPayload("project.create", map[string]any{
		"project_id": "p2", "name": "New", "restored": false, "work_mode": "web",
	})
	_, conn := startProjectWSServer(t, ac)

	res, events := callProjectWS(t, conn, "r-create-2", "project.create", map[string]any{"name": "New"})
	require.Equal(t, true, res["ok"])
	assert.Nil(t, findProjectEvent(events, "project.restored"), "restored=false 不得广播")
	assert.Empty(t, events)
}

// TestProjectCreate_保留结构化错误payload AgentServer 失败回包保留 payload 明细。
func TestProjectCreate_保留结构化错误payload(t *testing.T) {
	stub, ac := newLifecycleStubServer(t)
	stub.setFailure("project.create", map[string]any{
		"error":       "project_dir already exists",
		"code":        "CONFLICT",
		"project_dir": "/tmp/exists",
	})
	_, conn := startProjectWSServer(t, ac)

	res, events := callProjectWS(t, conn, "r-create-3", "project.create", map[string]any{
		"name": "X", "project_dir": "/tmp/exists",
	})
	require.Equal(t, false, res["ok"])
	assert.Equal(t, "project_dir already exists", res["error"])
	assert.Equal(t, "CONFLICT", res["code"])
	payload, _ := res["payload"].(map[string]any)
	assert.Equal(t, "/tmp/exists", payload["project_dir"])
	assert.Equal(t, "CONFLICT", payload["code"])
	assert.Empty(t, filterProjectEvents(events))
}

// ──────────────────────────── remove / restore / rename / pin ────────────────────────────

// TestProjectRemove_广播projectRemoved并保留stoppedSessions remove 成功广播
// project.removed，响应保留 stopped_sessions 列表。
func TestProjectRemove_广播projectRemoved并保留stoppedSessions(t *testing.T) {
	stub, ac := newLifecycleStubServer(t)
	stub.setPayload("project.remove", map[string]any{
		"project_id":        "p1",
		"hidden":            true,
		"affected_sessions": 2,
		"stopped_sessions":  []string{"s1", "s2"},
	})
	_, conn := startProjectWSServer(t, ac)

	res, events := callProjectWS(t, conn, "r-remove-1", "project.remove", map[string]any{"project_id": "p1"})
	require.Equal(t, true, res["ok"])
	payload, _ := res["payload"].(map[string]any)
	assert.Equal(t, "p1", payload["project_id"])
	assert.Equal(t, true, payload["hidden"])
	assert.Equal(t, []any{"s1", "s2"}, payload["stopped_sessions"])

	ev := findProjectEvent(events, "project.removed")
	require.NotNil(t, ev, "remove 成功必须广播 project.removed")
	evPayload, _ := ev["payload"].(map[string]any)
	assert.Equal(t, "p1", evPayload["project_id"])
}

// TestProjectRestore_广播projectRestored restore 成功广播 project.restored。
func TestProjectRestore_广播projectRestored(t *testing.T) {
	stub, ac := newLifecycleStubServer(t)
	stub.setPayload("project.restore", map[string]any{
		"project_id": "p1", "restored": true, "work_mode": "web", "affected_sessions": 1,
	})
	_, conn := startProjectWSServer(t, ac)

	res, events := callProjectWS(t, conn, "r-restore-1", "project.restore", map[string]any{"project_id": "p1"})
	require.Equal(t, true, res["ok"])
	ev := findProjectEvent(events, "project.restored")
	require.NotNil(t, ev, "restore 成功必须广播 project.restored")
	evPayload, _ := ev["payload"].(map[string]any)
	assert.Equal(t, "p1", evPayload["project_id"])
}

// TestProjectRestore_失败不广播 restore 失败时不广播事件。
func TestProjectRestore_失败不广播(t *testing.T) {
	stub, ac := newLifecycleStubServer(t)
	stub.setFailure("project.restore", map[string]any{
		"error": "project is not hidden", "code": "CONFLICT",
	})
	_, conn := startProjectWSServer(t, ac)

	res, events := callProjectWS(t, conn, "r-restore-2", "project.restore", map[string]any{"project_id": "p1"})
	require.Equal(t, false, res["ok"])
	assert.Equal(t, "CONFLICT", res["code"])
	assert.Empty(t, filterProjectEvents(events))
}

// TestProjectRenamePin_不广播 rename/pin 成功不产生广播事件（对齐 Python）。
func TestProjectRenamePin_不广播(t *testing.T) {
	stub, ac := newLifecycleStubServer(t)
	stub.setPayload("project.rename", map[string]any{
		"project_id": "p1", "name": "Renamed", "work_mode": "web",
	})
	stub.setPayload("project.pin", map[string]any{"pinned": true, "pin_order": 1})
	_, conn := startProjectWSServer(t, ac)

	res, events := callProjectWS(t, conn, "r-rename-1", "project.rename", map[string]any{
		"project_id": "p1", "name": "Renamed",
	})
	require.Equal(t, true, res["ok"])
	assert.Empty(t, events, "rename 不得广播")

	res, events = callProjectWS(t, conn, "r-pin-1", "project.pin", map[string]any{
		"project_id": "p1", "pinned": true,
	})
	require.Equal(t, true, res["ok"])
	assert.Empty(t, events, "pin 不得广播")
}

// ──────────────────────────── HTTP 映射路径 ────────────────────────────

// TestProjectHTTP_DELETE路由调用remove DELETE /api/v1/projects/{id} 复用已注册 WS
// handler：响应透传 payload 且广播 project.removed。
func TestProjectHTTP_DELETE路由调用remove(t *testing.T) {
	stub, ac := newLifecycleStubServer(t)
	stub.setPayload("project.remove", map[string]any{
		"project_id": "p1", "hidden": true, "affected_sessions": 1,
		"stopped_sessions": []string{"s1"},
	})
	wc := NewWebChannel(WebChannelConfig{Host: "127.0.0.1", Port: 19001, Path: "/ws"}, nil, nil)
	RegisterWebHandlers(&WebHandlersBindParams{Channel: wc, AgentClient: ac})

	router := chi.NewRouter()
	RegisterWebHTTPAPIRoutes(router, wc)

	req := httptest.NewRequest("DELETE", "/api/v1/projects/p1", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	require.Equal(t, 200, rec.Code)

	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, true, body["ok"])
	data, _ := body["data"].(map[string]any)
	assert.Equal(t, "p1", data["project_id"])
	assert.Equal(t, true, data["hidden"])
	assert.Equal(t, []any{"s1"}, data["stopped_sessions"])
}

// TestProjectHTTP_错误码映射 项目结构化错误经 HTTP 映射为对应状态码。
func TestProjectHTTP_错误码映射(t *testing.T) {
	stub, ac := newLifecycleStubServer(t)
	stub.setFailure("project.restore", map[string]any{
		"error": "project is not hidden", "code": "CONFLICT",
	})
	wc := NewWebChannel(WebChannelConfig{Host: "127.0.0.1", Port: 19001, Path: "/ws"}, nil, nil)
	RegisterWebHandlers(&WebHandlersBindParams{Channel: wc, AgentClient: ac})

	router := chi.NewRouter()
	RegisterWebHTTPAPIRoutes(router, wc)

	req := httptest.NewRequest("POST", "/api/v1/projects/actions/restore",
		strings.NewReader(`{"project_id":"p1"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	require.Equal(t, 409, rec.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	errObj, _ := body["error"].(map[string]any)
	assert.Equal(t, "CONFLICT", errObj["code"])
}
