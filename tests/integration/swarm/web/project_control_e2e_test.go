//go:build integration

// 27.6 批二项目控制面确定性集成套件。
//
// 真实网关 WS + 真实 AgentServer + 临时数据目录，跨子系统：
// gateway（project.* 薄代理与事件广播 / session.create / session.pin）
// → server（project.create/rename/pin/remove/restore 执行平面、
// project.lifecycle 生命周期投影、project.* 只读控制面）
// → runtime/session（project_store 持久化、会话元数据与 pin）
// → runtime（运行中会话与后台停止）。
// 对应 Python 代码：gateway/channel_manager/web/app_web_handlers.py
// （_project_create/_project_rename/_project_pin/_project_remove/_project_restore）
// + jiuwenswarm/server/runtime/gateway_adapter/project_adapter.py
// + jiuwenswarm/server/runtime/session/project_store.py
// + jiuwenswarm/server/control/store/project_queries.py
// + jiuwenswarm/server/agent_ws_server.py（_handle_lifecycle_request）。
package web_test

import (
	"context"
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
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/routing"
	sessionpkg "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/session"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server"
	swarmsession "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
	"github.com/uapclaw/uapclaw-go/internal/swarm/transport"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ProjectControlE2ESuite 批二真实网关 + AgentServer 项目控制面套件。
type ProjectControlE2ESuite struct {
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
	// seq 请求 ID / 名称序号
	seq int
}

// projectEvent 事件帧形状（type=event）。
type projectEvent struct {
	// Type 帧类型
	Type string `json:"type"`
	// Event 事件名
	Event string `json:"event"`
	// Payload 事件载荷
	Payload map[string]any `json:"payload"`
}

// ──────────────────────────── 常量 ────────────────────────────

// eventProjectRemoved 项目移除广播事件
const eventProjectRemoved = "project.removed"

// eventProjectRestored 项目恢复广播事件
const eventProjectRestored = "project.restored"

// ──────────────────────────── 导出函数 ────────────────────────────

// TestProjectControlE2ESuite 批二项目控制面确定性套件入口。
func TestProjectControlE2ESuite(t *testing.T) {
	suite.Run(t, new(ProjectControlE2ESuite))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// nextReqID 生成唯一请求 ID。
func (s *ProjectControlE2ESuite) nextReqID() string {
	s.seq++
	return fmt.Sprintf("project-control-%d", s.seq)
}

// uniqueName 生成测试内唯一项目名称（目录名安全）。
func (s *ProjectControlE2ESuite) uniqueName(prefix string) string {
	s.seq++
	return fmt.Sprintf("%s-%d", prefix, s.seq)
}

// SetupSuite 装配进程内网关 + AgentServer + ChannelTransport。
func (s *ProjectControlE2ESuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()

	s.providerName = fmt.Sprintf("mock_project_itest_%d", time.Now().UnixNano())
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
    - model_id: mock_project_default_model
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
	// 等待 AgentClient 完成握手，避免 project 转发读到 ServerReady=false
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && !s.agentClient.ServerReady() {
		time.Sleep(20 * time.Millisecond)
	}
	s.Require().True(s.agentClient.ServerReady(), "网关应已连接 AgentServer")
}

// TearDownSuite 关闭服务并还原工作目录与环境变量。
func (s *ProjectControlE2ESuite) TearDownSuite() {
	if s.gwServer != nil {
		_ = s.gwServer.Stop()
	}
	if s.agentServer != nil {
		_ = s.agentServer.Stop()
	}
	swarmsession.FlushMetadataQueue(5.0)
	swarmsession.FlushHistoryQueue(5.0)
	swarmsession.ResetHistoryWorker()
	swarmsession.ClearAllSessionMetadataCache()
	swarmsession.InvalidateProjectCache()
	_ = os.Chdir(s.origWd)
	s.restoreEnv()
	pathutil.ResetCache()
	s.BaseIntegrationSuite.TearDownSuite()
}

// pickFreePort 取空闲端口。
func (s *ProjectControlE2ESuite) pickFreePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}

// saveAndSetenv 环境变量备份式设置（suite 结束还原）。
func (s *ProjectControlE2ESuite) saveAndSetenv(key, val string) {
	orig, had := os.LookupEnv(key)
	if had {
		s.envBackup = append(s.envBackup, [3]string{key, orig, "1"})
	} else {
		s.envBackup = append(s.envBackup, [3]string{key, "", "0"})
	}
	_ = os.Setenv(key, val)
}

// restoreEnv 还原环境变量。
func (s *ProjectControlE2ESuite) restoreEnv() {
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
func (s *ProjectControlE2ESuite) dial() *websocket.Conn {
	conn, _, err := websocket.DefaultDialer.Dial(
		fmt.Sprintf("ws://127.0.0.1:%d/ws", s.wsPort), nil)
	s.Require().NoError(err, "WS 拨号失败")
	return conn
}

// wsCall 发送一元请求帧，收集响应前收到的全部事件帧，返回同 id 响应帧。
func (s *ProjectControlE2ESuite) wsCall(
	conn *websocket.Conn, id, method string, params map[string]any,
) (*wsFrame, []projectEvent) {
	s.Require().NotEmpty(id)
	if params == nil {
		params = map[string]any{}
	}
	req := map[string]any{"type": "req", "id": id, "method": method, "params": params}
	payload, err := json.Marshal(req)
	s.Require().NoError(err)
	s.Require().NoError(conn.SetWriteDeadline(time.Now().Add(10 * time.Second)))
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, payload))

	_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	var events []projectEvent
	for {
		_, raw, readErr := conn.ReadMessage()
		s.Require().NoError(readErr, "WS 读连接失败")
		var envelope map[string]any
		if err := json.Unmarshal(raw, &envelope); err != nil {
			continue
		}
		frameType, _ := envelope["type"].(string)
		if frameType == "event" {
			ev := projectEvent{}
			if json.Unmarshal(raw, &ev) == nil {
				events = append(events, ev)
			}
			continue
		}
		if frameType != "res" && frameType != "response" && frameType != "" {
			continue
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
		return frame, events
	}
}

// hasProjectEvent 判定事件帧列表中存在指定事件且 project_id 匹配。
func hasProjectEvent(events []projectEvent, name, projectID string) bool {
	for _, ev := range events {
		if ev.Event != name {
			continue
		}
		if id, _ := ev.Payload["project_id"].(string); id == projectID {
			return true
		}
	}
	return false
}

// projectListItems 从 project.list 响应的 payload 中取出项目条目。
func projectListItems(t *testing.T, frame *wsFrame) []map[string]any {
	t.Helper()
	raw, ok := frame.Payload["projects"].([]any)
	require.True(t, ok, "project.list 应返回 projects 数组: %v", frame.Payload)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		m, _ := item.(map[string]any)
		if m != nil {
			out = append(out, m)
		}
	}
	return out
}

// findProjectItem 在项目列表中按 project_id 查找条目。
func findProjectItem(items []map[string]any, projectID string) map[string]any {
	for _, item := range items {
		if id, _ := item["project_id"].(string); id == projectID {
			return item
		}
	}
	return nil
}

// projectIndex 返回项目在列表中的下标（不存在为 -1）。
func projectIndex(items []map[string]any, projectID string) int {
	for i, item := range items {
		if id, _ := item["project_id"].(string); id == projectID {
			return i
		}
	}
	return -1
}

// createProjectViaWS 创建项目并返回响应帧与事件帧。
func (s *ProjectControlE2ESuite) createProjectViaWS(
	conn *websocket.Conn, name, dir, workMode string,
) (*wsFrame, []projectEvent) {
	s.Require().NoError(os.MkdirAll(dir, 0o755))
	return s.wsCall(conn, s.nextReqID(), "project.create", map[string]any{
		"name":        name,
		"project_dir": dir,
		"work_mode":   workMode,
	})
}

// createSessionViaWS 通过真实 session.create 建会话并绑定项目。
func (s *ProjectControlE2ESuite) createSessionViaWS(
	conn *websocket.Conn, projectID, projectDir, title string,
) string {
	s.seq++
	frame, _ := s.wsCall(conn, s.nextReqID(), "session.create", map[string]any{
		"create_token": fmt.Sprintf("project-itest-token-%d", s.seq),
		"mode":         "agent",
		"work_mode":    "work",
		"project_id":   projectID,
		"project_dir":  projectDir,
		"title":        title,
	})
	s.Require().True(frame.OK, "session.create 应成功: %+v", frame)
	sid, _ := frame.Payload["session_id"].(string)
	s.Require().NotEmpty(sid, "session.create 应返回 session_id")
	s.Equal(projectID, frame.Payload["project_id"])
	return sid
}

// startRunningSession 在真实 runtime 上为已创建会话启动阻塞执行。
// 返回取消函数与执行结束通知通道（项目移除后台停止应关闭该通道）。
func (s *ProjectControlE2ESuite) startRunningSession(sessionID string) (context.CancelFunc, <-chan struct{}) {
	rt := s.agentServer.AgentRuntime()
	started := make(chan struct{})
	stopped := make(chan struct{})
	_, err := rt.RegisterSession(sessionID, "web", sessionpkg.SessionPersistencePolicyPersistent)
	s.Require().NoError(err, "会话应能登记到 runtime 协调器")
	runCtx, cancel := context.WithCancel(context.Background())
	go func() {
		_, _ = rt.RunUnary(runCtx, sessionID, "itest-run-"+sessionID,
			sessionpkg.SessionWorkKindGoalStream,
			func(opCtx context.Context) (any, error) {
				close(started)
				<-opCtx.Done()
				close(stopped)
				return nil, opCtx.Err()
			}, sessionpkg.UnaryOptions{})
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		s.T().Fatal("运行中会话未启动")
	}
	s.Require().Eventually(func() bool {
		return rt.IsSessionRunning(sessionID, false)
	}, 3*time.Second, 10*time.Millisecond, "运行中会话应被 IsSessionRunning 识别")
	return cancel, stopped
}

// lifecycleSnapshot 通过 AgentServer 真实 lifecycle 分发读取项目快照。
// 网关 WS 未注册 project.lifecycle（仅 watch 内部调用），故直接调执行平面导出入口。
func (s *ProjectControlE2ESuite) lifecycleSnapshot(params map[string]any) *schema.AgentResponse {
	raw, err := json.Marshal(params)
	s.Require().NoError(err)
	req := schema.NewAgentRequest("project-itest-lifecycle", "web",
		schema.ReqMethodProjectLifecycle, raw)
	resp, consumed := s.agentServer.HandleLifecycleRequest(req)
	s.Require().True(consumed, "project.lifecycle 应被 lifecycle 分发消费")
	s.Require().NotNil(resp)
	return resp
}

// editProjectOnDisk 直接改写 projects.json 中指定项目字段（模拟磁盘外部变更）。
func (s *ProjectControlE2ESuite) editProjectOnDisk(projectID string, fields map[string]any) {
	path := filepath.Join(s.dataDir, "agent", "projects.json")
	raw, err := os.ReadFile(path)
	s.Require().NoError(err)
	var doc map[string]any
	s.Require().NoError(json.Unmarshal(raw, &doc))
	items, _ := doc["projects"].([]any)
	found := false
	for _, item := range items {
		m, _ := item.(map[string]any)
		if m == nil {
			continue
		}
		if id, _ := m["project_id"].(string); id == projectID {
			for k, v := range fields {
				m[k] = v
			}
			found = true
		}
	}
	s.Require().True(found, "projects.json 应存在项目 %s", projectID)
	out, err := json.MarshalIndent(doc, "", "  ")
	s.Require().NoError(err)
	s.Require().NoError(os.WriteFile(path, out, 0o644))
}

// ──────────────────────────── 用例 1：create/rename/pin ────────────────────────────

// TestProjectControlCreateRenamePin 验证 code 模式创建响应与 .git 初始化、
// list/info 一致性、重命名与置顶/取消置顶的侧边栏顺序变化。
func (s *ProjectControlE2ESuite) TestProjectControlCreateRenamePin() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	dirA := filepath.Join(s.dataDir, "projects", "code-a")
	nameA := s.uniqueName("代码项目A")
	createA, eventsA := s.createProjectViaWS(conn, nameA, dirA, "code")
	s.Require().True(createA.OK, "project.create 应成功: %+v", createA)
	s.Require().False(hasProjectEvent(eventsA, eventProjectRestored, ""), "普通创建不应广播 project.restored")

	payload := createA.Payload
	s.Equal(false, payload["restored"])
	s.Equal("code", payload["work_mode"])
	s.Equal(dirA, payload["project_dir"])
	pidA, _ := payload["project_id"].(string)
	s.Require().NotEmpty(pidA)
	gitInfo, ok := payload["git"].(map[string]any)
	s.Require().True(ok, "create 响应缺 git 字段: %v", payload)
	s.Equal("ready", gitInfo["status"])
	s.Equal(true, gitInfo["initialized_by_jiuwenswarm"])
	projectPayload, ok := payload["project"].(map[string]any)
	s.Require().True(ok, "create 响应缺 project 字段: %v", payload)
	s.Equal(pidA, projectPayload["project_id"])
	s.Equal(nameA, projectPayload["name"])
	s.Equal(dirA, projectPayload["project_dir"])
	s.Equal("code", projectPayload["work_mode"])
	s.Equal(gitInfo, projectPayload["git"])
	gitDirInfo, err := os.Stat(filepath.Join(dirA, ".git"))
	s.Require().NoError(err, "code 模式创建应初始化 .git")
	s.True(gitDirInfo.IsDir())

	// project.list / project.info 与创建响应一致
	listA, _ := s.wsCall(conn, s.nextReqID(), "project.list", map[string]any{})
	s.Require().True(listA.OK, "project.list 应成功: %+v", listA)
	itemA := findProjectItem(projectListItems(s.T(), listA), pidA)
	s.Require().NotNil(itemA, "project.list 应包含新建项目")
	s.Equal(nameA, itemA["name"])
	s.Equal(dirA, itemA["project_dir"])
	s.Equal("code", itemA["work_mode"])
	s.Equal(false, itemA["hidden"])
	s.Equal(float64(0), itemA["session_count"])
	itemGit, _ := itemA["git"].(map[string]any)
	s.Require().NotNil(itemGit, "project.list 条目应含 git 快照")
	s.Equal("ready", itemGit["status"])
	s.Equal(true, itemGit["initialized_by_jiuwenswarm"])

	infoA, _ := s.wsCall(conn, s.nextReqID(), "project.info", map[string]any{"project_id": pidA})
	s.Require().True(infoA.OK, "project.info 应成功: %+v", infoA)
	s.Equal(pidA, infoA.Payload["project_id"])
	s.Equal(nameA, infoA.Payload["name"])
	s.Equal(dirA, infoA.Payload["project_dir"])
	s.Equal("code", infoA.Payload["work_mode"])
	infoGit, _ := infoA.Payload["git"].(map[string]any)
	s.Require().NotNil(infoGit)
	s.Equal("ready", infoGit["status"])

	// 创建第二个项目（work 模式）用于置顶顺序验证
	dirB := filepath.Join(s.dataDir, "projects", "work-b")
	nameB := s.uniqueName("工作项目B")
	createB, _ := s.createProjectViaWS(conn, nameB, dirB, "work")
	s.Require().True(createB.OK, "project.create(B) 应成功: %+v", createB)
	pidB, _ := createB.Payload["project_id"].(string)
	s.Require().NotEmpty(pidB)
	_, err = os.Stat(filepath.Join(dirB, ".git"))
	s.True(os.IsNotExist(err), "work 模式创建不应初始化 .git")

	// rename：响应字段与 list/info 一致
	renamedA := s.uniqueName("代码项目A改名")
	renameFrame, renameEvents := s.wsCall(conn, s.nextReqID(), "project.rename", map[string]any{
		"project_id": pidA, "name": renamedA,
	})
	s.Require().True(renameFrame.OK, "project.rename 应成功: %+v", renameFrame)
	s.Equal(pidA, renameFrame.Payload["project_id"])
	s.Equal(renamedA, renameFrame.Payload["name"])
	s.Equal("code", renameFrame.Payload["work_mode"])
	s.False(hasProjectEvent(renameEvents, eventProjectRestored, pidA), "rename 不应广播事件")
	listAfterRename, _ := s.wsCall(conn, s.nextReqID(), "project.list", map[string]any{})
	itemA = findProjectItem(projectListItems(s.T(), listAfterRename), pidA)
	s.Require().NotNil(itemA)
	s.Equal(renamedA, itemA["name"])

	// pin：先 B 后 A → 新置顶在前，列表 pinned 区相对顺序 A 在 B 前
	pinB, _ := s.wsCall(conn, s.nextReqID(), "project.pin", map[string]any{
		"project_id": pidB, "pinned": true,
	})
	s.Require().True(pinB.OK, "pin B 应成功: %+v", pinB)
	s.Equal(true, pinB.Payload["pinned"])
	pinA, _ := s.wsCall(conn, s.nextReqID(), "project.pin", map[string]any{
		"project_id": pidA, "pinned": true,
	})
	s.Require().True(pinA.OK, "pin A 应成功: %+v", pinA)
	s.Equal(true, pinA.Payload["pinned"])
	orderA := pinA.Payload["pin_order"]
	s.NotZero(orderA)

	pinnedList, _ := s.wsCall(conn, s.nextReqID(), "project.list", map[string]any{"filter": "pinned"})
	s.Require().True(pinnedList.OK, "project.list(filter=pinned) 应成功: %+v", pinnedList)
	pinnedItems := projectListItems(s.T(), pinnedList)
	idxA := projectIndex(pinnedItems, pidA)
	idxB := projectIndex(pinnedItems, pidB)
	s.Require().GreaterOrEqual(idxA, 0, "pinned 列表应包含 A")
	s.Require().GreaterOrEqual(idxB, 0, "pinned 列表应包含 B")
	s.Less(idxA, idxB, "后置顶的 A 应排在 B 之前")

	// unpin A：B 保持置顶，完整列表 pinned 区 B 在 A 前且 A 变为未置顶
	unpinA, _ := s.wsCall(conn, s.nextReqID(), "project.pin", map[string]any{
		"project_id": pidA, "pinned": false,
	})
	s.Require().True(unpinA.OK, "unpin A 应成功: %+v", unpinA)
	s.Equal(false, unpinA.Payload["pinned"])
	s.Equal(float64(0), unpinA.Payload["pin_order"])

	allList, _ := s.wsCall(conn, s.nextReqID(), "project.list", map[string]any{})
	s.Require().True(allList.OK)
	allItems := projectListItems(s.T(), allList)
	idxB = projectIndex(allItems, pidB)
	idxA = projectIndex(allItems, pidA)
	s.Require().GreaterOrEqual(idxB, 0)
	s.Require().GreaterOrEqual(idxA, 0)
	s.Less(idxB, idxA, "置顶的 B 应排在未置顶的 A 之前")
	itemB := findProjectItem(allItems, pidB)
	s.Require().NotNil(itemB)
	s.Equal(true, itemB["pinned"])
	itemA = findProjectItem(allItems, pidA)
	s.Require().NotNil(itemA)
	s.Equal(false, itemA["pinned"])
}

// ──────────────────────────── 用例 2：会话绑定、移除与恢复 ────────────────────────────

// TestProjectControlSessionsRemoveRestore 验证会话绑定与置顶统计、项目移除广播/
// 会话停止/隐藏可见性/lifecycle hidden，以及恢复广播与会话回归。
func (s *ProjectControlE2ESuite) TestProjectControlSessionsRemoveRestore() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	name := s.uniqueName("会话项目")
	dir := filepath.Join(s.dataDir, "projects", "sessions")
	createFrame, _ := s.createProjectViaWS(conn, name, dir, "work")
	s.Require().True(createFrame.OK, "project.create 应成功: %+v", createFrame)
	pid, _ := createFrame.Payload["project_id"].(string)
	s.Require().NotEmpty(pid)

	// 真实 session.create 建 3 个绑定会话，其中 1 个置顶
	sid1 := s.createSessionViaWS(conn, pid, dir, "绑定会话一")
	sid2 := s.createSessionViaWS(conn, pid, dir, "绑定会话二")
	sid3 := s.createSessionViaWS(conn, pid, dir, "绑定置顶会话")
	pinFrame, _ := s.wsCall(conn, s.nextReqID(), "session.pin", map[string]any{
		"session_id": sid3, "pinned": true,
	})
	s.Require().True(pinFrame.OK, "session.pin 应成功: %+v", pinFrame)
	s.Equal(true, pinFrame.Payload["pinned"])

	// get_sessions：排除置顶会话 → 仅 2 条
	sessionsFrame, _ := s.wsCall(conn, s.nextReqID(), "project.get_sessions", map[string]any{
		"project_id": pid,
	})
	s.Require().True(sessionsFrame.OK, "project.get_sessions 应成功: %+v", sessionsFrame)
	s.Equal(float64(2), sessionsFrame.Payload["total"])
	sessionItems, _ := sessionsFrame.Payload["sessions"].([]any)
	s.Require().Len(sessionItems, 2)
	gotSIDs := make(map[string]bool)
	for _, raw := range sessionItems {
		item, _ := raw.(map[string]any)
		s.Require().NotNil(item)
		sid, _ := item["session_id"].(string)
		gotSIDs[sid] = true
		s.Equal(pid, item["project_id"])
		s.Equal(dir, item["project_dir"])
		s.Equal(false, item["pinned"])
	}
	s.True(gotSIDs[sid1], "get_sessions 应包含会话一")
	s.True(gotSIDs[sid2], "get_sessions 应包含会话二")
	s.False(gotSIDs[sid3], "get_sessions 不应包含置顶会话")

	// pinned_sessions：包含置顶会话三，且 project_dir 指向原项目
	pinnedFrame, _ := s.wsCall(conn, s.nextReqID(), "project.pinned_sessions", map[string]any{})
	s.Require().True(pinnedFrame.OK, "project.pinned_sessions 应成功: %+v", pinnedFrame)
	pinnedRaw, _ := pinnedFrame.Payload["sessions"].([]any)
	pinnedItem := map[string]any(nil)
	for _, raw := range pinnedRaw {
		item, _ := raw.(map[string]any)
		if id, _ := item["session_id"].(string); id == sid3 {
			pinnedItem = item
		}
	}
	s.Require().NotNil(pinnedItem, "pinned_sessions 应包含置顶会话")
	s.Equal(pid, pinnedItem["project_id"])
	s.Equal(dir, pinnedItem["project_dir"])

	// info/list 统计不计置顶会话 → session_count=2
	infoFrame, _ := s.wsCall(conn, s.nextReqID(), "project.info", map[string]any{"project_id": pid})
	s.Require().True(infoFrame.OK, "project.info 应成功: %+v", infoFrame)
	s.Equal(float64(2), infoFrame.Payload["session_count"])
	listFrame, _ := s.wsCall(conn, s.nextReqID(), "project.list", map[string]any{"filter": "all"})
	s.Require().True(listFrame.OK)
	item := findProjectItem(projectListItems(s.T(), listFrame), pid)
	s.Require().NotNil(item)
	s.Equal(float64(2), item["session_count"])

	// 启一个阻塞执行会话，移除应后台调用停止并返回 stopped_sessions
	cancelRun, stopped := s.startRunningSession(sid1)
	defer cancelRun()

	removeFrame, removeEvents := s.wsCall(conn, s.nextReqID(), "project.remove", map[string]any{
		"project_id": pid,
	})
	s.Require().True(removeFrame.OK, "project.remove 应成功: %+v", removeFrame)
	s.Equal(pid, removeFrame.Payload["project_id"])
	s.Equal(true, removeFrame.Payload["hidden"])
	// affected_sessions 统计全部 Web 非 cron 会话（含置顶）= 3
	s.Equal(float64(3), removeFrame.Payload["affected_sessions"])
	stoppedRaw, ok := removeFrame.Payload["stopped_sessions"].([]any)
	s.Require().True(ok, "remove 响应应含 stopped_sessions 数组: %v", removeFrame.Payload)
	stoppedSIDs := make([]string, 0, len(stoppedRaw))
	for _, raw := range stoppedRaw {
		if sid, ok := raw.(string); ok {
			stoppedSIDs = append(stoppedSIDs, sid)
		}
	}
	s.Contains(stoppedSIDs, sid1, "运行中会话应进入后台停止集合")
	s.True(hasProjectEvent(removeEvents, eventProjectRemoved, pid),
		"remove 应广播 project.removed: %+v", removeEvents)

	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		s.FailNow("后台停止未取消运行中会话")
	}
	s.Require().Eventually(func() bool {
		return !s.agentServer.AgentRuntime().IsSessionRunning(sid1, false)
	}, 3*time.Second, 20*time.Millisecond, "运行中会话应被停止")

	// 移除后：默认 project.list 不可见，include_hidden 可见；info/get_sessions NOT_FOUND
	hiddenList, _ := s.wsCall(conn, s.nextReqID(), "project.list", map[string]any{"filter": "all"})
	s.Require().True(hiddenList.OK)
	s.Nil(findProjectItem(projectListItems(s.T(), hiddenList), pid), "默认列表不应包含已移除项目")
	withHidden, _ := s.wsCall(conn, s.nextReqID(), "project.list", map[string]any{
		"filter": "all", "include_hidden": true,
	})
	s.Require().True(withHidden.OK)
	hiddenItem := findProjectItem(projectListItems(s.T(), withHidden), pid)
	s.Require().NotNil(hiddenItem, "include_hidden 列表应包含已移除项目")
	s.Equal(true, hiddenItem["hidden"])

	hiddenInfo, _ := s.wsCall(conn, s.nextReqID(), "project.info", map[string]any{"project_id": pid})
	s.Require().False(hiddenInfo.OK, "隐藏项目 info 应失败: %+v", hiddenInfo)
	s.Equal("NOT_FOUND", hiddenInfo.Code)
	hiddenSessions, _ := s.wsCall(conn, s.nextReqID(), "project.get_sessions", map[string]any{
		"project_id": pid,
	})
	s.Require().False(hiddenSessions.OK)
	s.Equal("NOT_FOUND", hiddenSessions.Code)

	// lifecycle 投影：exists=true hidden=true；running_sessions 兼容分支隐藏恒 false
	lc := s.lifecycleSnapshot(map[string]any{"project_id": pid, "running_sessions": true})
	s.Require().True(lc.OK, "project.lifecycle 应成功: %v", lc.Payload)
	s.Equal(true, lc.Payload["exists"])
	s.Equal(true, lc.Payload["hidden"])
	s.Equal(false, lc.Payload["has_running_sessions"])

	// 恢复：广播 project.restored、会话与统计回归
	restoreFrame, restoreEvents := s.wsCall(conn, s.nextReqID(), "project.restore", map[string]any{
		"project_id": pid,
	})
	s.Require().True(restoreFrame.OK, "project.restore 应成功: %+v", restoreFrame)
	s.Equal(pid, restoreFrame.Payload["project_id"])
	s.Equal(true, restoreFrame.Payload["restored"])
	s.Equal("work", restoreFrame.Payload["work_mode"])
	s.Equal(float64(3), restoreFrame.Payload["affected_sessions"])
	s.True(hasProjectEvent(restoreEvents, eventProjectRestored, pid),
		"restore 应广播 project.restored: %+v", restoreEvents)

	restoredList, _ := s.wsCall(conn, s.nextReqID(), "project.list", map[string]any{"filter": "all"})
	s.Require().True(restoredList.OK)
	restoredItem := findProjectItem(projectListItems(s.T(), restoredList), pid)
	s.Require().NotNil(restoredItem, "恢复后列表应重新包含项目")
	s.Equal(false, restoredItem["hidden"])
	s.Equal(float64(2), restoredItem["session_count"])

	afterRestoreSessions, _ := s.wsCall(conn, s.nextReqID(), "project.get_sessions", map[string]any{
		"project_id": pid,
	})
	s.Require().True(afterRestoreSessions.OK)
	s.Equal(float64(2), afterRestoreSessions.Payload["total"])
	afterRestorePinned, _ := s.wsCall(conn, s.nextReqID(), "project.pinned_sessions", map[string]any{})
	s.Require().True(afterRestorePinned.OK)
	restoredPinned, _ := afterRestorePinned.Payload["sessions"].([]any)
	foundSticky := false
	for _, raw := range restoredPinned {
		item, _ := raw.(map[string]any)
		if sid, _ := item["session_id"].(string); sid == sid3 {
			foundSticky = true
		}
	}
	s.True(foundSticky, "恢复后置顶会话应回归")
}

// ──────────────────────────── 用例 3：create 恢复隐藏项目 ────────────────────────────

// TestProjectControlCreateRestoresHidden 验证同名同目录 project.create 命中隐藏项目
// 时返回 restored=true、复用原 project_id 并广播 project.restored。
func (s *ProjectControlE2ESuite) TestProjectControlCreateRestoresHidden() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	name := s.uniqueName("可恢复代码项目")
	dir := filepath.Join(s.dataDir, "projects", "restore-hidden")
	first, _ := s.createProjectViaWS(conn, name, dir, "code")
	s.Require().True(first.OK, "首次创建应成功: %+v", first)
	s.Equal(false, first.Payload["restored"])
	pid, _ := first.Payload["project_id"].(string)
	s.Require().NotEmpty(pid)

	removeFrame, removeEvents := s.wsCall(conn, s.nextReqID(), "project.remove", map[string]any{
		"project_id": pid,
	})
	s.Require().True(removeFrame.OK, "移除应成功: %+v", removeFrame)
	s.True(hasProjectEvent(removeEvents, eventProjectRemoved, pid), "移除应广播 project.removed")
	lc := s.lifecycleSnapshot(map[string]any{"project_id": pid})
	s.Require().True(lc.OK)
	s.Equal(true, lc.Payload["hidden"])

	second, createEvents := s.createProjectViaWS(conn, name, dir, "code")
	s.Require().True(second.OK, "再次创建应恢复成功: %+v", second)
	s.Equal(true, second.Payload["restored"])
	s.Equal(pid, second.Payload["project_id"])
	s.Equal("code", second.Payload["work_mode"])
	restoredPayload, _ := second.Payload["project"].(map[string]any)
	s.Require().NotNil(restoredPayload)
	s.Equal(false, restoredPayload["hidden"])
	s.True(hasProjectEvent(createEvents, eventProjectRestored, pid),
		"恢复隐藏项目创建应广播 project.restored: %+v", createEvents)

	listFrame, _ := s.wsCall(conn, s.nextReqID(), "project.list", map[string]any{"filter": "all"})
	s.Require().True(listFrame.OK)
	item := findProjectItem(projectListItems(s.T(), listFrame), pid)
	s.Require().NotNil(item, "恢复后项目应重新可见")
	s.Equal(false, item["hidden"])
	s.Equal(name, item["name"])
}

// ──────────────────────────── 用例 4：恢复重名冲突 ────────────────────────────

// TestProjectControlRestoreNameConflict 验证隐藏项目恢复时与同模式可见项目重名，
// 返回 PROJECT_NAME_CONFLICT 且不广播 project.restored。
func (s *ProjectControlE2ESuite) TestProjectControlRestoreNameConflict() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	originalName := s.uniqueName("原项目名")
	conflictName := s.uniqueName("冲突项目名")
	dir1 := filepath.Join(s.dataDir, "projects", "restore-conflict-1")
	dir2 := filepath.Join(s.dataDir, "projects", "restore-conflict-2")

	p1Frame, _ := s.createProjectViaWS(conn, originalName, dir1, "work")
	s.Require().True(p1Frame.OK, "创建 P1 应成功: %+v", p1Frame)
	pid1, _ := p1Frame.Payload["project_id"].(string)
	s.Require().NotEmpty(pid1)
	removeFrame, _ := s.wsCall(conn, s.nextReqID(), "project.remove", map[string]any{
		"project_id": pid1,
	})
	s.Require().True(removeFrame.OK, "移除 P1 应成功: %+v", removeFrame)

	p2Frame, _ := s.createProjectViaWS(conn, conflictName, dir2, "work")
	s.Require().True(p2Frame.OK, "创建 P2 应成功: %+v", p2Frame)
	s.Equal(false, p2Frame.Payload["restored"])

	// 外部改写 projects.json 让隐藏 P1 名字与可见 P2 重名（同 work_mode）
	s.editProjectOnDisk(pid1, map[string]any{"name": conflictName})

	restoreFrame, restoreEvents := s.wsCall(conn, s.nextReqID(), "project.restore", map[string]any{
		"project_id": pid1,
	})
	s.Require().False(restoreFrame.OK, "重名冲突下恢复应失败: %+v", restoreFrame)
	s.Equal("PROJECT_NAME_CONFLICT", restoreFrame.Code)
	s.Contains(restoreFrame.Error, "a project with this name exists; rename it before restoring")
	s.False(hasProjectEvent(restoreEvents, eventProjectRestored, pid1),
		"恢复失败不应广播 project.restored")

	// P1 保持隐藏
	withHidden, _ := s.wsCall(conn, s.nextReqID(), "project.list", map[string]any{
		"filter": "all", "include_hidden": true,
	})
	s.Require().True(withHidden.OK)
	hiddenItem := findProjectItem(projectListItems(s.T(), withHidden), pid1)
	s.Require().NotNil(hiddenItem)
	s.Equal(true, hiddenItem["hidden"])
}
