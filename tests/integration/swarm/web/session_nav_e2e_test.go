//go:build integration

// 27.6 批一会话导航确定性集成套件。
//
// 跨子系统：gateway（WS 转发 / TUI 路由绑定）→ server（分发 / 控制面 / 生命周期）
// → server/runtime/session（元数据 / 项目存储 / 历史）→ harness/common/sessionops
// （fork 截断与 compact）→ SQLite 跨会话消息邮箱（session_message_store）。
// 对应 Python 代码：server/agent_ws_server.py（session.fork / rewind_compact /
// rebind_project / continue_queued 分派）+ server/runtime/session/project_store.py
// + server/runtime/session/session_metadata.py + server/runtime/session/session_history.py
// + agents/harness/common/session_ops_service.py
// + gateway/channel_manager/web/app_web_handlers.py（sessionProxyForward 注册）
// + gateway/channel_manager/tui/tui_connect.py（本地 handler 注册）。
package web_test

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	modelclients "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/channel_manager/tui"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/routing"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server"
	sessionpkg "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
	"github.com/uapclaw/uapclaw-go/internal/swarm/transport"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
	"github.com/uapclaw/uapclaw-go/tests/integration/testhelpers"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SessionNavE2ESuite 批一进程内 AgentServer 确定性套件（用例 1-4）。
type SessionNavE2ESuite struct {
	goalContractSuite
}

// SessionNavGatewaySuite 真实网关 + AgentServer WS 路由注册套件（用例 5）。
type SessionNavGatewaySuite struct {
	isuite.BaseIntegrationSuite
	// providerName 测试用 mock 模型 provider 名称
	providerName string
	// wsPort Web WS 监听端口（UAPCLAW_WEB_PORT）
	wsPort int
	// gatewayPort 网关多路由端口（UAPCLAW_GATEWAY_PORT）
	gatewayPort int
	// dataDir 套件隔离数据目录
	dataDir string
	// agentServer 受测 AgentServer
	agentServer *server.AgentServer
	// gwServer 受测 AppGatewayServer
	gwServer *gateway.AppGatewayServer
	// agentClient 网关到 AgentServer 的在进程客户端
	agentClient *routing.AgentClient
	// envBackup 环境变量备份（suite 结束还原）
	envBackup [][3]string
	// origWd 套件启动前工作目录
	origWd string
}

// navFakeRouteServer TUI Install 测试用 RouteServer 假实现（只记录注册）。
type navFakeRouteServer struct {
	// handlers method → 注册的 handler
	handlers map[string]routing.LocalHandlerFunc
	// paths 注册 path 列表
	paths []string
}

// ──────────────────────────── 常量 ────────────────────────────

// navForkSourceTitle 分叉源会话标题
const navForkSourceTitle = "源会话标题"

// ──────────────────────────── 导出函数 ────────────────────────────

// TestSessionNavE2ESuite 批一确定性套件入口。
func TestSessionNavE2ESuite(t *testing.T) {
	suite.Run(t, new(SessionNavE2ESuite))
}

// TestSessionNavGatewaySuite 真实网关 WS 路由注册套件入口。
func TestSessionNavGatewaySuite(t *testing.T) {
	suite.Run(t, new(SessionNavGatewaySuite))
}

// SendResFrame 实现 tui.ResponseSender（记录型假实现不做实际发送）。
func (f *navFakeRouteServer) SendResFrame(
	_ *websocket.Conn, _ string, _ bool, _ map[string]any, _, _ string,
) {
}

// RegisterLocalHandler 实现 tui.RouteServer。
func (f *navFakeRouteServer) RegisterLocalHandler(
	path, method string, handler routing.LocalHandlerFunc,
) {
	if f.handlers == nil {
		f.handlers = make(map[string]routing.LocalHandlerFunc)
	}
	f.handlers[method] = handler
	f.paths = append(f.paths, path)
}

// sendNav 发送一元请求并等待响应。
func sendNav(
	t *testing.T,
	env *testhelpers.ServerEnv,
	method string,
	params map[string]any,
	sid string,
) *schema.AgentResponse {
	t.Helper()
	if params == nil {
		params = map[string]any{}
	}
	rid := env.Send(method, params, sid, false)
	resp := env.AwaitUnary(rid)
	require.NotNil(t, resp, "应返回响应 method=%s", method)
	return resp
}

// navNum 接受 JSON/Go 双来源数值并返回 float64。
func navNum(t *testing.T, v any, field string) float64 {
	t.Helper()
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int32:
		return float64(n)
	case int64:
		return float64(n)
	default:
		t.Fatalf("字段 %s 不是数值: %T (%v)", field, v, v)
		return 0
	}
}

// newNavSession 通过真实 session.create 建会话并返回 session_id。
func newNavSession(
	t *testing.T,
	env *testhelpers.ServerEnv,
	token string,
	extra map[string]any,
) string {
	t.Helper()
	params := map[string]any{
		"create_token": token,
		"mode":         "agent",
		"work_mode":    "work",
	}
	for k, v := range extra {
		params[k] = v
	}
	resp := sendNav(t, env, string(schema.ReqMethodSessionCreate), params, "")
	require.True(t, resp.OK, "session.create 应成功: %v", resp.Payload)
	sid, _ := resp.Payload["session_id"].(string)
	require.NotEmpty(t, sid, "session.create 应返回 session_id")
	return sid
}

// writeNavHistory 直接写入会话 history.json（测试构造确定性历史）。
func writeNavHistory(t *testing.T, sid string, records []map[string]any) {
	t.Helper()
	sessionpkg.FlushHistoryQueue(5.0)
	dir := filepath.Join(sessionpkg.GetSessionsDir(), sid)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	data, err := json.Marshal(records)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "history.json"), data, 0o644))
}

// patchNavSourceMetadata 合并式更新会话元数据并清缓存（供 fork 断言继承字段）。
func patchNavSourceMetadata(t *testing.T, sid string, fields map[string]any) {
	t.Helper()
	dir := sessionpkg.GetSessionsDir()
	meta := sessionpkg.ReadSessionMetadata(dir, sid)
	require.NotEmpty(t, meta, "源会话元数据应存在")
	mergeFields := make([]string, 0, len(fields))
	for k, v := range fields {
		meta[k] = v
		mergeFields = append(mergeFields, k)
	}
	require.NoError(t, sessionpkg.WriteSessionMetadata(dir, sid, meta, sessionpkg.MetadataWriteOptions{
		MergeFields:    mergeFields,
		OwnsMoaEnabled: true,
	}))
	sessionpkg.RemoveSessionMetadataCache(sid)
}

// navProjectName 从 ListProjects 结果查找指定项目名称。
func navProjectName(t *testing.T, projects []sessionpkg.Project, projectID string) string {
	t.Helper()
	for _, p := range projects {
		if p.ProjectID == projectID {
			return p.Name
		}
	}
	t.Fatalf("项目列表缺少 %s", projectID)
	return ""
}

// navProjectsFromPayload 从 project.list payload 中取出项目条目。
func navProjectsFromPayload(t *testing.T, payload map[string]any) []map[string]any {
	t.Helper()
	raw, ok := payload["projects"].([]any)
	require.True(t, ok, "project.list 应返回 projects 数组: %v", payload)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		m, _ := item.(map[string]any)
		if m != nil {
			out = append(out, m)
		}
	}
	return out
}

// navFindProjectItem 在 project.list 结果中按 project_id 查找条目。
func navFindProjectItem(items []map[string]any, projectID string) map[string]any {
	for _, m := range items {
		if id, _ := m["project_id"].(string); id == projectID {
			return m
		}
	}
	return nil
}

// editNavProjectsFile 外部手改 projects.json 中指定项目的名称（模拟磁盘外部变更）。
func editNavProjectsFile(t *testing.T, projectID, newName string) string {
	t.Helper()
	path := filepath.Join(workspace.AgentRootDir(), "projects.json")
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(raw, &doc))
	items, _ := doc["projects"].([]any)
	found := false
	for _, item := range items {
		m, _ := item.(map[string]any)
		if m == nil {
			continue
		}
		if id, _ := m["project_id"].(string); id == projectID {
			m["name"] = newName
			found = true
		}
	}
	require.True(t, found, "projects.json 应存在项目 %s", projectID)
	out, err := json.MarshalIndent(doc, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, out, 0o644))
	return path
}

// ──────────────────────────── SessionNavE2ESuite 生命周期 ────────────────────────────

// SetupTest 每用例隔离数据目录并启动进程内 AgentServer。
func (s *SessionNavE2ESuite) SetupTest() {
	isolateGoalDataDir(s.T())
	s.env = newGoalContractEnv(s.T())
}

// TearDownTest 刷盘并清理全局缓存。
func (s *SessionNavE2ESuite) TearDownTest() {
	sessionpkg.FlushMetadataQueue(5.0)
	sessionpkg.FlushHistoryQueue(5.0)
	sessionpkg.ResetHistoryWorker()
	sessionpkg.ClearAllSessionMetadataCache()
	sessionpkg.InvalidateProjectCache()
	pathutil.ResetCache()
}

// ──────────────────────────── SessionNavGatewaySuite 生命周期 ────────────────────────────

// SetupSuite 装配进程内网关 + AgentServer + ChannelTransport。
func (s *SessionNavGatewaySuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()

	s.providerName = fmt.Sprintf("mock_nav_itest_%d", time.Now().UnixNano())
	modelclients.GetClientRegistry().Register(s.providerName, "llm", s.MockLLM.Factory())

	s.dataDir = s.T().TempDir()
	wd, err := os.Getwd()
	s.Require().NoError(err)
	s.origWd = wd
	s.Require().NoError(os.Chdir(s.dataDir))
	configDir := filepath.Join(s.dataDir, "config")
	s.Require().NoError(os.MkdirAll(configDir, 0o755))
	s.Require().NoError(os.MkdirAll(filepath.Join(s.dataDir, "agent", "workspace"), 0o755))
	yaml := fmt.Sprintf(`workspace:
  path: %s
models:
  defaults:
    - model_id: mock_nav_default_model
      model_client_config:
        model_name: mock-model
        client_provider: %s
        api_key: mock-api-key
        api_base: http://127.0.0.1:1
        client_id: %s
      is_default: true
`, s.dataDir, s.providerName, s.providerName)
	s.Require().NoError(os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(yaml), 0o644))

	repoRoot, err := filepath.Abs(filepath.Join(s.origWd, "..", "..", "..", ".."))
	s.Require().NoError(err)
	s.saveAndSetenv("UAPCLAW_RESOURCES_DIR", filepath.Join(repoRoot, "resources"))
	s.saveAndSetenv("UAPCLAW_DATA_DIR", s.dataDir)
	pathutil.ResetCache()

	_, err = workspace.Init(workspace.InitOption{Language: "zh"})
	s.Require().NoError(err)

	// 三子系统构造（integration-audit 调用跨度来源，勿移到 helper 包）
	tr := transport.NewChannelTransport()
	s.agentClient = routing.NewAgentClient(tr)

	for attempt := 1; attempt <= 3; attempt++ {
		s.wsPort = s.pickFreePort()
		s.gatewayPort = s.pickFreePort()
		if attempt == 1 {
			s.saveAndSetenv("UAPCLAW_WEB_PORT", fmt.Sprintf("%d", s.wsPort))
			s.saveAndSetenv("UAPCLAW_GATEWAY_PORT", fmt.Sprintf("%d", s.gatewayPort))
		} else {
			_ = os.Setenv("UAPCLAW_WEB_PORT", fmt.Sprintf("%d", s.wsPort))
			_ = os.Setenv("UAPCLAW_GATEWAY_PORT", fmt.Sprintf("%d", s.gatewayPort))
		}
		pathutil.ResetCache()

		cfg, cfgErr := configLoad()
		s.Require().NoError(cfgErr)

		if attempt == 1 {
			s.agentServer = server.NewAgentServer(cfg, tr)
			s.Require().NoError(s.agentServer.Start(s.Ctx))
		}
		gwServer, gwErr := gateway.NewAppGatewayServer(cfg, s.agentClient)
		s.Require().NoError(gwErr)
		s.Require().NoError(gwServer.Start(s.Ctx))

		if readyErr := waitTCPReady(s.wsPort, 3*time.Second); readyErr == nil {
			s.gwServer = gwServer
			break
		} else if attempt == 3 {
			s.FailNow("连续 3 次无法绑定 Web 端口")
		} else {
			s.T().Logf("第 %d 次绑定端口 %d 失败（疑似并发抢占）：%v，换号重试", attempt, s.wsPort, readyErr)
			_ = gwServer.Stop()
		}
	}
	// 等待 AgentClient 完成握手，避免 sessionProxyForward 读到 ServerReady=false
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && !s.agentClient.ServerReady() {
		time.Sleep(20 * time.Millisecond)
	}
	s.Require().True(s.agentClient.ServerReady(), "网关应已连接 AgentServer")
}

// TearDownSuite 关闭服务并还原工作目录与环境变量。
func (s *SessionNavGatewaySuite) TearDownSuite() {
	if s.gwServer != nil {
		_ = s.gwServer.Stop()
	}
	if s.agentServer != nil {
		_ = s.agentServer.Stop()
	}
	_ = os.Chdir(s.origWd)
	s.restoreEnv()
	sessionpkg.ClearAllSessionMetadataCache()
	pathutil.ResetCache()
	s.BaseIntegrationSuite.TearDownSuite()
}

// pickFreePort 取空闲端口。
func (s *SessionNavGatewaySuite) pickFreePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}

// saveAndSetenv 环境变量备份式设置（suite 结束还原）。
func (s *SessionNavGatewaySuite) saveAndSetenv(key, val string) {
	orig, had := os.LookupEnv(key)
	if had {
		s.envBackup = append(s.envBackup, [3]string{key, orig, "1"})
	} else {
		s.envBackup = append(s.envBackup, [3]string{key, "", "0"})
	}
	_ = os.Setenv(key, val)
}

// restoreEnv 还原环境变量。
func (s *SessionNavGatewaySuite) restoreEnv() {
	for i := len(s.envBackup) - 1; i >= 0; i-- {
		entry := s.envBackup[i]
		if entry[2] == "1" {
			_ = os.Setenv(entry[0], entry[1])
		} else {
			_ = os.Unsetenv(entry[0])
		}
	}
}

// dial 真实 WS 拨号 /ws。
func (s *SessionNavGatewaySuite) dial() *websocket.Conn {
	conn, _, err := websocket.DefaultDialer.Dial(
		fmt.Sprintf("ws://127.0.0.1:%d/ws", s.wsPort), nil)
	s.Require().NoError(err, "WS 拨号失败")
	return conn
}

// wsRequest 发一元请求帧并等待同 id 响应帧（复用 wsFrame 结构）。
func (s *SessionNavGatewaySuite) wsRequest(
	conn *websocket.Conn, id, method string, params map[string]any,
) *wsFrame {
	req := map[string]any{"type": "req", "id": id, "method": method, "params": params}
	payload, err := json.Marshal(req)
	s.Require().NoError(err)
	s.Require().NoError(conn.SetWriteDeadline(time.Now().Add(10 * time.Second)))
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, payload))

	_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	for {
		_, raw, readErr := conn.ReadMessage()
		s.Require().NoError(readErr, "WS 读连接失败")
		var envelope map[string]any
		if err := json.Unmarshal(raw, &envelope); err != nil {
			continue
		}
		if t, _ := envelope["type"].(string); t != "res" && t != "response" && t != "" {
			continue // 推送帧跳过
		}
		if envelope["id"] != id {
			continue
		}
		frame := &wsFrame{}
		_ = json.Unmarshal(raw, frame)
		if frame.Error == "" {
			if e, ok := envelope["error"].(string); ok {
				frame.Error = e
			}
		}
		return frame
	}
}

// ──────────────────────────── 用例 1：项目单真相源 ────────────────────────────

// TestProjectStoreSingleSource 验证 rebind 自动建项目后控制面立即读取，
// 以及外部修改 projects.json 后的 cache_bust / 缓存失效语义。
func (s *SessionNavE2ESuite) TestProjectStoreSingleSource() {
	t := s.T()
	sid := newNavSession(t, s.env, "tok-nav-proj", nil)

	dir := filepath.Join(t.TempDir(), "proj-single")
	s.Require().NoError(os.MkdirAll(dir, 0o755))
	rebind := sendNav(t, s.env, string(schema.ReqMethodSessionRebindProject),
		map[string]any{"project_dir": dir}, sid)
	s.Require().True(rebind.OK, "rebind 应成功: %v", rebind.Payload)
	projectID, _ := rebind.Payload["project_id"].(string)
	s.Require().NotEmpty(projectID, "rebind 应返回 project_id")
	s.Equal(dir, rebind.Payload["project_dir"])
	s.Equal("code", rebind.Payload["work_mode"])
	s.Equal("proj-single", rebind.Payload["project_name"])

	// 控制面 list/info 立即可见（LoadProjectList/LoadProjectInfo 内部 cacheBust=true）
	listResp := sendNav(t, s.env, string(schema.ReqMethodProjectList), map[string]any{}, "")
	s.Require().True(listResp.OK, "project.list 应成功: %v", listResp.Payload)
	item := navFindProjectItem(navProjectsFromPayload(t, listResp.Payload), projectID)
	s.Require().NotNil(item, "project.list 应包含新建项目")
	s.Equal("proj-single", item["name"])
	s.Equal(dir, item["project_dir"])

	infoResp := sendNav(t, s.env, string(schema.ReqMethodProjectInfo),
		map[string]any{"project_id": projectID}, "")
	s.Require().True(infoResp.OK, "project.info 应成功: %v", infoResp.Payload)
	s.Equal(projectID, infoResp.Payload["project_id"])
	s.Equal("proj-single", infoResp.Payload["name"])
	s.Equal(dir, infoResp.Payload["project_dir"])

	// 外部手改磁盘：缓存读（cacheBust=false）仍旧，cacheBust=true 可见新值
	editNavProjectsFile(t, projectID, "外部改名A")
	stale := sessionpkg.ListProjects(true, false)
	s.Equal("proj-single", navProjectName(t, stale, projectID), "cacheBust=false 应命中旧缓存")
	fresh := sessionpkg.ListProjects(true, true)
	s.Equal("外部改名A", navProjectName(t, fresh, projectID), "cacheBust=true 应读到磁盘新值")

	// 控制面 list/info 走 cacheBust=true → 立即看到外部新值
	listResp = sendNav(t, s.env, string(schema.ReqMethodProjectList), map[string]any{}, "")
	s.Require().True(listResp.OK)
	item = navFindProjectItem(navProjectsFromPayload(t, listResp.Payload), projectID)
	s.Require().NotNil(item)
	s.Equal("外部改名A", item["name"])
	infoResp = sendNav(t, s.env, string(schema.ReqMethodProjectInfo),
		map[string]any{"project_id": projectID}, "")
	s.Require().True(infoResp.OK)
	s.Equal("外部改名A", infoResp.Payload["name"])

	// 再次外部修改：cacheBust=false 命中上一轮缓存，InvalidateProjectCache 后刷新
	editNavProjectsFile(t, projectID, "外部改名B")
	s.Equal("外部改名A", navProjectName(t, sessionpkg.ListProjects(true, false), projectID))
	sessionpkg.InvalidateProjectCache()
	s.Equal("外部改名B", navProjectName(t, sessionpkg.ListProjects(true, false), projectID))
}

// ──────────────────────────── 用例 2：session.fork 真链 ────────────────────────────

// TestSessionForkRealChain 验证 session.create → session.fork 真实链路：
// cutoff 截断、历史重绑、设备覆盖归一化、元数据继承与错误分支。
func (s *SessionNavE2ESuite) TestSessionForkRealChain() {
	t := s.T()
	sid := newNavSession(t, s.env, "tok-nav-fork", map[string]any{"title": "原始会话"})

	sourceFields := map[string]any{
		"title":             navForkSourceTitle,
		"user_id":           "user-nav",
		"moa_enabled":       true,
		"model_selection":   map[string]any{"provider": "mock", "model": "mock-model", "reasoning": false},
		"model":             "mock-model",
		"project_id":        "proj_src0001",
		"project_dir":       "/tmp/nav-src-project",
		"session_equipment": map[string]any{"agent_template_name": "源模板", "plugin_names": []any{"x", "y"}, "mcp": []any{"ms"}, "extra": "保留"},
		"channel_metadata":  map[string]any{"project_dir": "/tmp/nav-src-project", "cwd": "/tmp/nav-src-project", "git_branch": "main"},
	}
	patchNavSourceMetadata(t, sid, sourceFields)
	sourceMode := sessionpkg.GetSessionMetadata(sid)["mode"]
	s.Require().NotEmpty(sourceMode, "源会话 mode 应非空")

	writeNavHistory(t, sid, []map[string]any{
		{
			"id": "m1", "role": "user", "content": "第一问", "timestamp": 10.0,
			"session_id":    sid,
			"session_usage": map[string]any{"tokens": 5},
			"nested":        map[string]any{"parentSessionId": sid, "keep": "v"},
		},
		{"id": "m2", "role": "assistant", "content": "第一答", "timestamp": 20.0, "event_type": "chat.final"},
		{"id": "m3", "role": "user", "content": "第二问", "timestamp": 30.0},
		{"id": "m4", "role": "assistant", "content": "第二答", "timestamp": 40.0, "event_type": "chat.final"},
	})

	forkResp := sendNav(t, s.env, string(schema.ReqMethodSessionFork), map[string]any{
		"source_session_id": sid,
		"title":             "会话分叉",
		"fork_point": map[string]any{
			"message_id": "m2",
			"role":       "assistant",
			"content":    "第一答",
			"timestamp":  20.0,
		},
		"session_equipment_override": map[string]any{
			"agent_template_name": "  tmpl  ",
			"plugin_names":        []any{"b", "a", "b"},
			"mcp":                 []any{"m2", "m1"},
			"ignored":             "x",
		},
	}, "")
	s.Require().True(forkResp.OK, "session.fork 应成功: %v", forkResp.Payload)
	target, _ := forkResp.Payload["session_id"].(string)
	s.Require().NotEmpty(target, "fork 响应应返回新 session_id")
	s.NotEqual(sid, target)
	s.Equal(sid, forkResp.Payload["source_session_id"])
	s.Equal("会话分叉 (Branch)", forkResp.Payload["title"])
	s.Equal(true, forkResp.Payload["moa_enabled"])

	meta := sessionpkg.ReadSessionMetadata(sessionpkg.GetSessionsDir(), target)
	s.Require().NotEmpty(meta, "fork 目标元数据应落盘")
	s.Equal(target, meta["session_id"])
	s.Equal(sid, meta["forked_from"])
	s.Equal("会话分叉 (Branch)", meta["title"])
	s.Equal("web", meta["channel_id"])
	s.Equal("user-nav", meta["user_id"])
	s.Equal(sourceMode, meta["mode"])
	s.Equal("proj_src0001", meta["project_id"])
	s.Equal("/tmp/nav-src-project", meta["project_dir"])
	s.Equal(true, meta["moa_enabled"])
	s.Equal("mock-model", meta["model"])
	s.Equal(float64(2), navNum(t, meta["message_count"], "message_count"))
	s.Equal(20.0, navNum(t, meta["last_message_at"], "last_message_at"))
	s.Equal(map[string]any{"provider": "mock", "model": "mock-model", "reasoning": false}, meta["model_selection"])
	s.Equal(map[string]any{
		"agent_template_name": "tmpl",
		"plugin_names":        []any{"b", "a"},
		"mcp":                 []any{"m2", "m1"},
		"extra":               "保留",
	}, meta["session_equipment"])
	forkedAt, _ := meta["forked_at"].(map[string]any)
	s.Require().NotNil(forkedAt, "应写入 forked_at")
	s.Equal("m2", forkedAt["message_id"])
	s.Equal(float64(2), navNum(t, forkedAt["record_count"], "forked_at.record_count"))
	s.Equal(map[string]any{
		"project_dir": "/tmp/nav-src-project",
		"cwd":         "/tmp/nav-src-project",
		"git_branch":  "main",
	}, meta["channel_metadata"])

	forkedHistory, err := sessionpkg.ReadHistoryRecordsFor(target, "")
	s.Require().NoError(err)
	s.Require().Len(forkedHistory, 2, " cutoff 应截断到 m2 含本身")
	s.Equal(target, forkedHistory[0]["session_id"], "历史 session_id 应重绑为目标")
	nested, _ := forkedHistory[0]["nested"].(map[string]any)
	s.Require().NotNil(nested)
	s.Equal(target, nested["parentSessionId"])
	s.Equal("v", nested["keep"])
	_, hasUsage := forkedHistory[0]["session_usage"]
	s.False(hasUsage, "session_usage 应被跳过")
	ff0, _ := forkedHistory[0]["forked_from"].(map[string]any)
	s.Equal(sid, ff0["session_id"])
	s.Equal("m1", ff0["original_id"])
	ff1, _ := forkedHistory[1]["forked_from"].(map[string]any)
	s.Equal("m2", ff1["original_id"])

	// 错误分支：side_conversation 拒绝
	sideResp := sendNav(t, s.env, string(schema.ReqMethodSessionFork), map[string]any{
		"source_session_id": sid,
		"side_conversation": true,
	}, "")
	s.False(sideResp.OK)
	s.Equal("BAD_REQUEST", sideResp.Payload["code"])
	s.Contains(fmt.Sprint(sideResp.Payload["error"]), "side_conversation is no longer supported")

	// 错误分支：源会话不存在 → NOT_FOUND
	missingResp := sendNav(t, s.env, string(schema.ReqMethodSessionFork), map[string]any{
		"source_session_id": "sess_nav_missing",
	}, "")
	s.False(missingResp.OK)
	s.Equal("NOT_FOUND", missingResp.Payload["code"])
	s.Contains(fmt.Sprint(missingResp.Payload["error"]), "source session not found")
}

// ──────────────────────────── 用例 3：continue_queued 真链 ────────────────────────────

// TestSessionContinueQueuedRealChain 验证真实 SessionMessageService + SQLite 邮箱：
// 一条 unknown（queue_released_at 空）+ 两条 queued → continue_queued 释放未知态、
// 保留 unknown 状态并解锁后续队列。
func (s *SessionNavE2ESuite) TestSessionContinueQueuedRealChain() {
	t := s.T()
	sid := fmt.Sprintf("sess_nav_queue_%d", time.Now().UnixNano())
	sessionpkg.InitSessionMetadata(sid, "web", "", "排队目标", "agent", "")
	sessionpkg.RemoveSessionMetadataCache(sid)

	storePath := filepath.Join(workspace.WorkspaceDir(), "session_messages.sqlite3")
	store := server.NewSessionMessageStore(storePath, "WAL")
	enqueue := func(key, content string) *server.SessionMessageRecord {
		rec, _, err := store.Enqueue(server.SessionMessageEnqueueParams{
			OwnerScopeID:        "local",
			SourceSessionID:     "sess_nav_queue_source",
			SourceTitleSnapshot: "来源会话",
			SourceRequestID:     "req-nav-src",
			SourceToolCallID:    "tc-nav-src",
			IdempotencyKey:      key,
			TargetSessionID:     sid,
			Content:             content,
			HopCount:            1,
			MaxPendingPerTarget: 100,
			MaxMessagesPerChain: 16,
		})
		require.NoError(t, err, "enqueue %s", key)
		require.NotNil(t, rec)
		return rec
	}

	unknown := enqueue("k-nav-unknown-"+sid, "结果未知的消息")
	claimed, err := store.Claim(unknown.MessageID, "exec-nav-unknown", "run-nav-unknown", nil)
	require.NoError(t, err)
	require.NotNil(t, claimed, "unknown 候选应可 claim")
	_, err = store.TransitionStatus(unknown.MessageID, server.StatusUnknown,
		[]string{server.StatusRunning}, "", "")
	require.NoError(t, err)
	q1 := enqueue("k-nav-q1-"+sid, "队列消息一")
	q2 := enqueue("k-nav-q2-"+sid, "队列消息二")

	// 释放前：未裁决 unknown 应阻塞该投递道
	before, err := store.NextQueued(sid, "", false)
	require.NoError(t, err)
	require.Nil(t, before, "未裁决 unknown 应阻塞 queued 消息")

	// 缺 session_id 的错误分支
	missingResp := sendNav(t, s.env, string(schema.ReqMethodSessionMessageContinueQueued),
		map[string]any{}, "")
	s.False(missingResp.OK)
	s.Equal("INVALID_ARGUMENT", missingResp.Payload["code"])

	// 真实链路：AgentServer → SessionMessageService → store
	resp := sendNav(t, s.env, string(schema.ReqMethodSessionMessageContinueQueued),
		map[string]any{"session_id": sid}, "")
	s.Require().True(resp.OK, "continue_queued 应成功: %v", resp.Payload)
	s.Equal(sid, resp.Payload["target_session_id"])
	s.Equal(true, resp.Payload["accepted"])
	s.Equal(float64(1), navNum(t, resp.Payload["released_unknown_count"], "released_unknown_count"))

	// unknown 行状态保持 unknown，仅写入 queue_released_at
	recU, err := store.Get(unknown.MessageID)
	require.NoError(t, err)
	require.NotNil(t, recU)
	s.Equal(server.StatusUnknown, recU.Status)
	s.Require().NotNil(recU.QueueReleasedAt, "unknown 应写入 queue_released_at")

	// 后续队列解锁：NextQueued 可取到 queued 记录，或 worker 已将其取走（状态离开 queued）
	unlocked := false
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		next, nextErr := store.NextQueued(sid, "", false)
		require.NoError(t, nextErr)
		if next != nil {
			unlocked = true
			break
		}
		r1, _ := store.Get(q1.MessageID)
		r2, _ := store.Get(q2.MessageID)
		if (r1 != nil && r1.Status != server.StatusQueued) ||
			(r2 != nil && r2.Status != server.StatusQueued) {
			unlocked = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.True(unlocked, "continue_queued 后后续队列应解锁")
}

// ──────────────────────────── 用例 4：rebind/preview/color_set/rewind_compact ────────────────────────────

// TestSessionRebindAndPreviewRealChain 验证会话重绑错误与成功分支、
// 历史预览白名单、主题色读写与 rewind_compact 两种方向。
func (s *SessionNavE2ESuite) TestSessionRebindAndPreviewRealChain() {
	t := s.T()
	sid := newNavSession(t, s.env, "tok-nav-rebind", map[string]any{"title": "导航会话"})

	// ── rebind_project 错误分支 ──
	missingSID := sendNav(t, s.env, string(schema.ReqMethodSessionRebindProject),
		map[string]any{"project_dir": "/tmp/nav-x"}, "")
	s.False(missingSID.OK)
	s.Equal("BAD_REQUEST", missingSID.Payload["code"])
	s.Contains(fmt.Sprint(missingSID.Payload["error"]), "session_id is required")

	missingDir := sendNav(t, s.env, string(schema.ReqMethodSessionRebindProject),
		map[string]any{}, sid)
	s.False(missingDir.OK)
	s.Equal("BAD_REQUEST", missingDir.Payload["code"])
	s.Contains(fmt.Sprint(missingDir.Payload["error"]), "project_dir is required")

	relativeDir := sendNav(t, s.env, string(schema.ReqMethodSessionRebindProject),
		map[string]any{"project_dir": "relative/nav"}, sid)
	s.False(relativeDir.OK)
	s.Equal("BAD_REQUEST", relativeDir.Payload["code"])
	s.Contains(fmt.Sprint(relativeDir.Payload["error"]), "project_dir must be a non-empty absolute path")

	noSession := sendNav(t, s.env, string(schema.ReqMethodSessionRebindProject),
		map[string]any{"project_dir": filepath.Join(t.TempDir(), "no-session")}, "sess_nav_missing")
	s.False(noSession.OK)
	s.Equal("NOT_FOUND", noSession.Payload["code"])
	s.Contains(fmt.Sprint(noSession.Payload["error"]), "session not found")

	// ── rebind_project 成功分支 ──
	projectA := filepath.Join(t.TempDir(), "nav-proj-a")
	s.Require().NoError(os.MkdirAll(projectA, 0o755))
	rebound := sendNav(t, s.env, string(schema.ReqMethodSessionRebindProject),
		map[string]any{"project_dir": projectA}, sid)
	s.Require().True(rebound.OK, "rebind 应成功: %v", rebound.Payload)
	projectID, _ := rebound.Payload["project_id"].(string)
	s.Require().NotEmpty(projectID)
	s.Equal(projectA, rebound.Payload["project_dir"])
	s.Equal("nav-proj-a", rebound.Payload["project_name"])
	s.Equal("code", rebound.Payload["work_mode"])

	meta := sessionpkg.GetSessionMetadata(sid)
	s.Equal(projectID, meta["project_id"])
	s.Equal(projectA, meta["project_dir"])
	s.Equal("code", meta["work_mode"])
	chMeta, _ := meta["channel_metadata"].(map[string]any)
	s.Require().NotNil(chMeta)
	s.Equal(projectA, chMeta["project_dir"])
	s.Equal(projectA, chMeta["cwd"])

	// ── session.preview 白名单与条数 ──
	writeNavHistory(t, sid, []map[string]any{
		{"id": "p1", "role": "user", "content": "用户提问一"},
		{"id": "p2", "role": "assistant", "content": "正式回答一", "event_type": "chat.final"},
		{"id": "p3", "role": "assistant", "content": "团队消息一", "event_type": "team.message"},
		{"id": "p4", "role": "assistant", "content": "流式增量", "event_type": "chat.delta"},
		{"id": "p5", "role": "assistant", "content": "   ", "event_type": "chat.final"},
		{"id": "p6", "role": "user", "content": "用户提问二", "event_type": "chat.final"},
	})
	previewResp := sendNav(t, s.env, string(schema.ReqMethodSessionPreview),
		map[string]any{"session_id": sid, "count": 2}, "")
	s.Require().True(previewResp.OK, "session.preview 应成功: %v", previewResp.Payload)
	s.Equal(sid, previewResp.Payload["session_id"])
	rawPreview, ok := previewResp.Payload["preview_messages"].([]any)
	s.Require().True(ok, "preview_messages 应为数组: %v", previewResp.Payload)
	s.Require().Len(rawPreview, 2)
	first, _ := rawPreview[0].(map[string]any)
	second, _ := rawPreview[1].(map[string]any)
	s.Equal("assistant", first["role"])
	s.Equal("团队消息一", first["content"])
	s.Equal("team.message", first["event_type"])
	s.Equal("user", second["role"])
	s.Equal("用户提问二", second["content"])
	s.Equal("chat.final", second["event_type"])

	previewMissing := sendNav(t, s.env, string(schema.ReqMethodSessionPreview),
		map[string]any{}, "")
	s.False(previewMissing.OK)
	s.Equal("BAD_REQUEST", previewMissing.Payload["code"])
	s.Contains(fmt.Sprint(previewMissing.Payload["error"]), "session_id is required")

	// ── session.color_set 查询/设置/非法值 ──
	colorQuery := sendNav(t, s.env, string(schema.ReqMethodSessionColorSet),
		map[string]any{"session_id": sid}, "")
	s.Require().True(colorQuery.OK)
	s.Equal(sid, colorQuery.Payload["session_id"])
	s.Equal("default", colorQuery.Payload["accent_color"])

	badColor := sendNav(t, s.env, string(schema.ReqMethodSessionColorSet),
		map[string]any{"session_id": sid, "color": "notacolor"}, "")
	s.False(badColor.OK)
	s.Equal("BAD_REQUEST", badColor.Payload["code"])
	s.Contains(fmt.Sprint(badColor.Payload["error"]), "invalid color: notacolor")

	setColor := sendNav(t, s.env, string(schema.ReqMethodSessionColorSet),
		map[string]any{"session_id": sid, "color": "blue"}, "")
	s.Require().True(setColor.OK, "设置主题色应成功: %v", setColor.Payload)
	s.Equal("blue", setColor.Payload["accent_color"])
	colorQuery = sendNav(t, s.env, string(schema.ReqMethodSessionColorSet),
		map[string]any{"session_id": sid}, "")
	s.Require().True(colorQuery.OK)
	s.Equal("blue", colorQuery.Payload["accent_color"])

	// ── session.rewind_compact direction=from ──
	rewindRecords := []map[string]any{
		{"id": "r1", "role": "user", "content": "第一问"},
		{"id": "r2", "role": "assistant", "content": "第一答"},
		{"id": "r3", "role": "user", "content": "第二问"},
		{"id": "r4", "role": "assistant", "content": "第二答"},
		{"id": "r5", "role": "user", "content": "第三问"},
		{"id": "r6", "role": "assistant", "content": "第三答"},
	}
	writeNavHistory(t, sid, rewindRecords)

	badMissing := sendNav(t, s.env, string(schema.ReqMethodSessionRewindCompact),
		map[string]any{"session_id": sid}, "")
	s.False(badMissing.OK)
	s.Equal("BAD_REQUEST", badMissing.Payload["code"])
	s.Contains(fmt.Sprint(badMissing.Payload["error"]), "session_id and turn_index required")

	badTurn := sendNav(t, s.env, string(schema.ReqMethodSessionRewindCompact),
		map[string]any{"session_id": sid, "turn_index": "abc"}, "")
	s.False(badTurn.OK)
	s.Equal("BAD_REQUEST", badTurn.Payload["code"])
	s.Contains(fmt.Sprint(badTurn.Payload["error"]), "turn_index must be integer")

	fromResp := sendNav(t, s.env, string(schema.ReqMethodSessionRewindCompact),
		map[string]any{
			"session_id":       sid,
			"turn_index":       2,
			"direction":        "from",
			"compact_summary":  "摘要-从",
			"summarized_count": 4,
		}, "")
	s.Require().True(fromResp.OK, "rewind_compact(from) 应成功: %v", fromResp.Payload)
	s.Equal(sid, fromResp.Payload["session_id"])
	s.Equal(float64(2), navNum(t, fromResp.Payload["turn_index"], "turn_index"))
	s.Equal("第二问", fromResp.Payload["content"])
	s.Equal("第二问", fromResp.Payload["content_preview"])
	s.Equal(float64(2), navNum(t, fromResp.Payload["remaining_records"], "remaining_records"))
	s.Equal(float64(4), navNum(t, fromResp.Payload["removed_records"], "removed_records"))
	s.Equal(float64(4), navNum(t, fromResp.Payload["summarized_messages"], "summarized_messages"))
	s.Equal(false, fromResp.Payload["rewind_context"])

	sessionpkg.FlushHistoryQueue(5.0)
	sessionpkg.FlushMetadataQueue(5.0)
	afterFrom, err := sessionpkg.ReadHistoryRecordsFor(sid, "")
	s.Require().NoError(err)
	s.Require().Len(afterFrom, 5, "from 保留 2 条 + boundary + rewind_summary + compact_summary")
	s.Equal("r1", afterFrom[0]["id"])
	s.Equal("r2", afterFrom[1]["id"])
	s.Equal("context.compact_boundary", afterFrom[2]["event_type"])
	s.Equal("context.rewind_summary", afterFrom[3]["event_type"])
	s.Equal("context.compact_summary", afterFrom[4]["event_type"])
	s.Equal("摘要-从", afterFrom[4]["content"])
	meta = sessionpkg.ReadSessionMetadata(sessionpkg.GetSessionsDir(), sid)
	// truncate 置 2，随后 3 次 append_history_record 联动各 +1 → 5（对齐 Python 落史联动）
	s.Equal(float64(5), navNum(t, meta["message_count"], "message_count"))

	// ── session.rewind_compact direction=up_to ──
	writeNavHistory(t, sid, rewindRecords)
	upResp := sendNav(t, s.env, string(schema.ReqMethodSessionRewindCompact),
		map[string]any{
			"session_id":       sid,
			"turn_index":       2,
			"direction":        "up_to",
			"compact_summary":  "摘要-到前",
			"summarized_count": 3,
		}, "")
	s.Require().True(upResp.OK, "rewind_compact(up_to) 应成功: %v", upResp.Payload)
	s.Equal(sid, upResp.Payload["session_id"])
	s.Equal(float64(2), navNum(t, upResp.Payload["turn_index"], "turn_index"))
	s.Equal("第二问", upResp.Payload["content"])
	s.Equal(float64(6), navNum(t, upResp.Payload["remaining_records"], "remaining_records"))
	s.Equal(float64(2), navNum(t, upResp.Payload["removed_records"], "removed_records"))
	s.Equal(float64(2), navNum(t, upResp.Payload["summarized_messages"], "summarized_messages"))
	s.Equal("up_to", upResp.Payload["direction"])

	sessionpkg.FlushHistoryQueue(5.0)
	sessionpkg.FlushMetadataQueue(5.0)
	afterUp, err := sessionpkg.ReadHistoryRecordsFor(sid, "")
	s.Require().NoError(err)
	s.Require().Len(afterUp, 7, "up_to 保留尾部 4 条 + boundary + rewind_summary + compact_summary")
	s.Equal("r3", afterUp[0]["id"])
	s.Equal("r6", afterUp[3]["id"])
	s.Equal("context.compact_boundary", afterUp[4]["event_type"])
	s.Equal("context.rewind_summary", afterUp[5]["event_type"])
	s.Equal("context.compact_summary", afterUp[6]["event_type"])
	s.Equal("摘要-到前", afterUp[6]["content"])
	meta = sessionpkg.ReadSessionMetadata(sessionpkg.GetSessionsDir(), sid)
	s.Equal(float64(4), navNum(t, meta["message_count"], "message_count"))
}

// ──────────────────────────── 用例 5：网关与 TUI 路由注册 ────────────────────────────

// TestSessionGatewayRegistration 验证真实网关 WS 将 session.fork /
// session.message.continue_queued 转发到 AgentServer（非 METHOD_NOT_FOUND），
// 以及 TUI 路由三本地方法注册与 session.fork 转发集合。
func (s *SessionNavGatewaySuite) TestSessionGatewayRegistration() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	forkFrame := s.wsRequest(conn, "nav-fork-missing", "session.fork", map[string]any{})
	s.Require().NotNil(forkFrame)
	s.False(forkFrame.OK, "缺少 source_session_id 应失败: %+v", forkFrame)
	s.Equal("BAD_REQUEST", forkFrame.Code)
	s.Contains(forkFrame.Error, "source_session_id is required")
	s.NotContains(forkFrame.Code, "METHOD_NOT_FOUND")
	s.NotContains(forkFrame.Error, "unsupported method")

	contFrame := s.wsRequest(conn, "nav-continue-missing",
		"session.message.continue_queued", map[string]any{})
	s.Require().NotNil(contFrame)
	s.False(contFrame.OK, "缺少 session_id 应失败: %+v", contFrame)
	// 网关可能为帧注入默认 session_id：空参走 INVALID_ARGUMENT，注入后走
	// RequireSession 的 NOT_FOUND_OR_FORBIDDEN——两者都证明已转发到 AgentServer handler。
	s.Contains([]string{"INVALID_ARGUMENT", "NOT_FOUND_OR_FORBIDDEN"}, contFrame.Code)
	s.NotEmpty(contFrame.Error)
	s.NotContains(contFrame.Code, "METHOD_NOT_FOUND")
	s.NotContains(contFrame.Error, "unsupported method")

	// TUI 路由注册：三本地方法 + session.fork 转发集合
	rb := tui.BuildRouteBinding(tui.RouteParams{})
	fake := &navFakeRouteServer{}
	rb.Install(fake)
	for _, method := range []string{"session.rebind_project", "session.color_set", "session.preview"} {
		_, registered := fake.handlers[method]
		s.True(registered, "TUI 应注册本地 handler %s", method)
		s.False(rb.ForwardNoLocalHandlerMethods[method],
			"本地方法 %s 不应落入仅转发集合", method)
	}
	for _, path := range fake.paths {
		s.Equal("/tui", path)
	}
	s.True(tui.ForwardReqMethods["session.fork"], "TUI 应转发 session.fork")
	s.True(tui.ForwardNoLocalHandlerMethods["session.fork"],
		"session.fork 应只在 TUI 无本地 handler 转发集合")
}
