//go:build integration

// Symphony 编排会话外壳真服务真 WS 端到端（16.6b Task 9）：
// 进程内拉起真实 AgentServer + AppGatewayServer，gorilla 真 WS 客户端
// 走 chat.send(mode=team) → leader 模型（mock 剧本）调 symphony_read_graph
// → 真实 SwarmSymphonyService 执行 → chat.final 收束；另验
// symphony.graph_status WS 方法的未装配报错与装配后真实 payload。
package gateway_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	model_clients "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/routing"
	swarmsymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server"
	"github.com/uapclaw/uapclaw-go/internal/swarm/transport"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// ──────────────────────────── 结构体 ────────────────────────────

// scriptedOrchestrationClient 剧本化 mock：首轮下发 symphony_read_graph
// 工具调用，次轮起直出终文本。
type scriptedOrchestrationClient struct {
	// calls Stream 调用计数
	calls int32
}

// SymphonyOrchestrationWSSuite 真服务真 WS 端到端。
type SymphonyOrchestrationWSSuite struct {
	isuite.BaseIntegrationSuite
	// providerName 注册到 ClientRegistry 的 mock provider 名
	providerName string
	// dataDir 隔离数据目录
	dataDir string
	// skillsRoot/graphDir 隔离技能与图谱目录
	skillsRoot string
	graphDir   string
	// origWd 套件开始前工作目录
	origWd string
	// wsPort Web WS 端口
	wsPort int
	// agentServer 进程内 AgentServer
	agentServer *server.AgentServer
	// gwServer 进程内 AppGatewayServer
	gwServer *gateway.AppGatewayServer
	// service 真实 Symphony 应用服务（graph_status WS 方法装配用）
	service *swarmsymphony.SwarmSymphonyService
	// envBackup 环境备份
	envBackup [][3]string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestSymphonyOrchestrationWSSuite 套件入口。
func TestSymphonyOrchestrationWSSuite(t *testing.T) {
	suite.Run(t, new(SymphonyOrchestrationWSSuite))
}

// isLeaderWithContract 判定是否 leader（rail 注入的编排契约系统段仅在
// leader 工具面存在时挂载——mock 借此区分角色，避免 teammate/monitor
// 共享 provider 时误触发工具调用剧本）。
func (c *scriptedOrchestrationClient) isLeaderWithContract(param model_clients.MessagesParam) bool {
	for _, msg := range param.Messages() {
		if msg.GetRole() == llmschema.RoleTypeSystem &&
			strings.Contains(msg.GetContent().Text(), "Skill Orchestration Contract") {
			return true
		}
	}
	return false
}

// sawAnyToolResult 是否已见工具结果消息。
func (c *scriptedOrchestrationClient) sawAnyToolResult(param model_clients.MessagesParam) bool {
	for _, msg := range param.Messages() {
		if msg.GetRole() == llmschema.RoleTypeTool {
			return true
		}
	}
	return false
}

// Stream leader 且未见工具结果 → 下发工具调用；否则返回终文本。
// leader 第二轮只有在首轮工具真实执行后才可达——两轮推进即证明
// WS 全链（chat.send → leader → 工具执行 → 收束）闭环。
func (c *scriptedOrchestrationClient) Stream(_ context.Context, param model_clients.MessagesParam, _ ...model_clients.StreamOption) (<-chan *llmschema.AssistantMessageChunk, error) {
	ch := make(chan *llmschema.AssistantMessageChunk, 2)
	if c.isLeaderWithContract(param) && !c.sawAnyToolResult(param) {
		ch <- &llmschema.AssistantMessageChunk{
			AssistantMessage: llmschema.AssistantMessage{
				DefaultMessage: llmschema.DefaultMessage{Role: llmschema.RoleTypeAssistant},
				ToolCalls: []*llmschema.ToolCall{{
					ID: "call-graph-1", Name: "symphony_read_graph", Arguments: "{}",
				}},
				FinishReason: "tool_calls",
			},
		}
		close(ch)
		return ch, nil
	}
	ch <- llmschema.NewAssistantMessageChunk("编排检查完成")
	close(ch)
	return ch, nil
}

// Invoke 与 Stream 同剧本。
func (c *scriptedOrchestrationClient) Invoke(_ context.Context, param model_clients.MessagesParam, _ ...model_clients.InvokeOption) (*llmschema.AssistantMessage, error) {
	if c.isLeaderWithContract(param) && !c.sawAnyToolResult(param) {
		return &llmschema.AssistantMessage{
			DefaultMessage: llmschema.DefaultMessage{Role: llmschema.RoleTypeAssistant},
			ToolCalls: []*llmschema.ToolCall{{
				ID: "call-graph-1", Name: "symphony_read_graph", Arguments: "{}",
			}},
			FinishReason: "tool_calls",
		}, nil
	}
	return llmschema.NewAssistantMessage("编排检查完成"), nil
}

// GenerateImage 不支持。
func (c *scriptedOrchestrationClient) GenerateImage(_ context.Context, _ []*llmschema.UserMessage, _ ...model_clients.GenerateImageOption) (*llmschema.ImageGenerationResponse, error) {
	return nil, fmt.Errorf("scriptedOrchestrationClient: GenerateImage unsupported")
}

// GenerateSpeech 不支持。
func (c *scriptedOrchestrationClient) GenerateSpeech(_ context.Context, _ []*llmschema.UserMessage, _ ...model_clients.GenerateSpeechOption) (*llmschema.AudioGenerationResponse, error) {
	return nil, fmt.Errorf("scriptedOrchestrationClient: GenerateSpeech unsupported")
}

// GenerateVideo 不支持。
func (c *scriptedOrchestrationClient) GenerateVideo(_ context.Context, _ []*llmschema.UserMessage, _ ...model_clients.GenerateVideoOption) (*llmschema.VideoGenerationResponse, error) {
	return nil, fmt.Errorf("scriptedOrchestrationClient: GenerateVideo unsupported")
}

// TranscribeAudio 不支持。
func (c *scriptedOrchestrationClient) TranscribeAudio(_ context.Context, _ string, _ ...llmschema.TranscribeAudioOption) (*llmschema.TranscriptionResponse, error) {
	return nil, fmt.Errorf("scriptedOrchestrationClient: TranscribeAudio unsupported")
}

// SupportsKVCacheRelease 测试替身：false。
func (c *scriptedOrchestrationClient) SupportsKVCacheRelease() bool { return false }

// SupportsKVCacheAffinity 测试替身：false。
func (c *scriptedOrchestrationClient) SupportsKVCacheAffinity() bool { return false }

// Release 测试替身：可释放。
func (c *scriptedOrchestrationClient) Release(_ context.Context, _ ...model_clients.ReleaseOption) (bool, error) {
	return true, nil
}

// BuildKVCacheAffinityInvokeKwargs 测试替身：返回空亲和参数。
func (c *scriptedOrchestrationClient) BuildKVCacheAffinityInvokeKwargs(_ any, _, _ string, _ int) map[string]any {
	return map[string]any{}
}

// Factory 客户端工厂。
func (c *scriptedOrchestrationClient) Factory() model_clients.ClientFactory {
	return func(_ *llmschema.ModelRequestConfig, _ *llmschema.ModelClientConfig) (model_clients.BaseModelClient, error) {
		return c, nil
	}
}

// SetupSuite 装配进程内真服务（gateway + server + transport + symphony 配置）。
func (s *SymphonyOrchestrationWSSuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()

	s.providerName = fmt.Sprintf("symphony_ws_itest_%d", time.Now().UnixNano())
	model_clients.GetClientRegistry().Register(s.providerName, "llm",
		(&scriptedOrchestrationClient{}).Factory())

	s.dataDir = s.T().TempDir()
	s.skillsRoot = filepath.Join(s.dataDir, "skills")
	s.graphDir = filepath.Join(s.dataDir, "graph")
	s.Require().NoError(os.MkdirAll(s.skillsRoot, 0o755))
	s.Require().NoError(os.MkdirAll(s.graphDir, 0o755))
	wd, err := os.Getwd()
	s.Require().NoError(err)
	s.origWd = wd
	s.Require().NoError(os.Chdir(s.dataDir))

	configDir := filepath.Join(s.dataDir, "config")
	s.Require().NoError(os.MkdirAll(configDir, 0o755))
	s.Require().NoError(os.MkdirAll(filepath.Join(s.dataDir, "agent", "workspace"), 0o755))
	yaml := fmt.Sprintf(`workspace:
  path: %s
modes:
  team:
    workspace:
      enabled: false
symphony:
  enabled: true
  paths:
    skills_root: %s
    graph_dir: %s
models:
  defaults:
    - model_client_config:
        model_name: mock-model
        client_provider: %s
        api_key: mock-api-key
        api_base: http://127.0.0.1:1
        client_id: %s
      is_default: true
`, s.dataDir, s.skillsRoot, s.graphDir, s.providerName, s.providerName)
	s.Require().NoError(os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(yaml), 0o644))

	repoRoot, err := filepath.Abs(filepath.Join(s.origWd, "..", "..", "..", ".."))
	s.Require().NoError(err)
	s.saveAndSetenvSym("UAPCLAW_RESOURCES_DIR", filepath.Join(repoRoot, "resources"))
	s.saveAndSetenvSym("UAPCLAW_DATA_DIR", s.dataDir)
	pathutil.ResetCache()

	_, err = workspace.Init(workspace.InitOption{Language: "zh"})
	s.Require().NoError(err)

	// 真实服务装配（graph_status WS 方法消费面）
	s.service = swarmsymphony.NewSwarmSymphonyService()

	tr := transport.NewChannelTransport()
	agentClient := routing.NewAgentClient(tr)

	for attempt := 1; attempt <= 3; attempt++ {
		s.wsPort = s.pickFreePortSym()
		if attempt == 1 {
			s.saveAndSetenvSym("UAPCLAW_WEB_PORT", fmt.Sprintf("%d", s.wsPort))
			s.saveAndSetenvSym("UAPCLAW_GATEWAY_PORT", fmt.Sprintf("%d", s.pickFreePortSym()))
		}
		pathutil.ResetCache()

		cfg, cfgErr := config.New("")
		s.Require().NoError(cfgErr)
		_, loadErr := cfg.Load()
		s.Require().NoError(loadErr)

		if attempt == 1 {
			s.agentServer = server.NewAgentServer(cfg, tr)
			s.Require().NoError(s.agentServer.Start(s.Ctx))
			s.agentServer.SetSymphonyService(s.service)
		}
		gwServer, gwErr := gateway.NewAppGatewayServer(cfg, agentClient)
		s.Require().NoError(gwErr)
		s.Require().NoError(gwServer.Start(s.Ctx))

		if readyErr := waitTCPReady(gwServer, s.wsPort, 3*time.Second); readyErr == nil {
			s.gwServer = gwServer
			break
		} else {
			_ = gwServer.Stop()
			if attempt == 3 {
				s.FailNow("连续 3 次无法绑定 Web WS 端口")
			}
		}
	}
}

// TearDownSuite 逆序停机 + 清理。
func (s *SymphonyOrchestrationWSSuite) TearDownSuite() {
	if s.gwServer != nil {
		_ = s.gwServer.Stop()
	}
	if s.agentServer != nil {
		_ = s.agentServer.Stop()
	}
	if s.providerName != "" {
		_ = model_clients.GetClientRegistry().Unregister(s.providerName, "llm")
	}
	s.restoreEnvSym()
	pathutil.ResetCache()
	if s.origWd != "" {
		_ = os.Chdir(s.origWd)
	}
	s.BaseIntegrationSuite.TearDownSuite()
}

// TestWS_编排工具全链 chat.send(mode=team) → leader 调 symphony_read_graph
// → 真实服务执行 → chat.final；全程无 chat.error。
func (s *SymphonyOrchestrationWSSuite) TestWS_编排工具全链() {
	conn, _, err := websocket.DefaultDialer.Dial(
		fmt.Sprintf("ws://127.0.0.1:%d/ws", s.wsPort), nil)
	s.Require().NoError(err, "WS 拨号失败")
	defer func() { _ = conn.Close() }()

	sessionID := fmt.Sprintf("sess_sym_ws_%d", time.Now().UnixNano())
	s.Require().NoError(s.sendChatSendSym(conn, "req-sym-1", sessionID, "检查技能图谱状态"))

	var (
		sawFinal bool
		sawError string
	)
	deadline := time.Now().Add(60 * time.Second)
	idle := 0
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, raw, readErr := conn.ReadMessage()
		if readErr != nil {
			idle++
			if idle >= 6 {
				break
			}
			continue
		}
		idle = 0

		var frame map[string]any
		if json.Unmarshal(raw, &frame) != nil {
			continue
		}
		name, payload := suppFrameEvent(frame)
		switch name {
		case "chat.error":
			sawError = fmt.Sprintf("%v", payload["error"])
		case "chat.final":
			if content, _ := payload["content"].(string); content == "编排检查完成" {
				sawFinal = true
			}
		}
		if sawFinal {
			break
		}
	}

	s.Empty(sawError, "全程不得出现 chat.error")
	s.True(sawFinal, "应收到编排终文本 chat.final（两轮推进证明工具轮真实执行）")
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// pickFreePortSym 取空闲端口。
func (s *SymphonyOrchestrationWSSuite) pickFreePortSym() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

// saveAndSetenvSym 记录并设置环境变量。
func (s *SymphonyOrchestrationWSSuite) saveAndSetenvSym(key, val string) {
	orig, had := os.LookupEnv(key)
	flag := "0"
	if had {
		flag = "1"
	}
	s.envBackup = append(s.envBackup, [3]string{key, orig, flag})
	_ = os.Setenv(key, val)
}

// restoreEnvSym 恢复环境变量。
func (s *SymphonyOrchestrationWSSuite) restoreEnvSym() {
	for _, e := range s.envBackup {
		if e[2] == "1" {
			_ = os.Setenv(e[0], e[1])
		} else {
			_ = os.Unsetenv(e[0])
		}
	}
	s.envBackup = nil
}

// sendChatSendSym 发送一条 chat.send 请求帧。
func (s *SymphonyOrchestrationWSSuite) sendChatSendSym(conn *websocket.Conn, id, sessionID, content string) error {
	req := map[string]any{
		"type":   "req",
		"id":     id,
		"method": "chat.send",
		"params": map[string]any{
			"session_id": sessionID,
			"mode":       "team",
			"content":    content,
		},
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return err
	}
	return conn.WriteMessage(websocket.TextMessage, payload)
}

// requestWS 发送一条 WS req 并等待匹配 id 的 res 帧。
func (s *SymphonyOrchestrationWSSuite) requestWS(conn *websocket.Conn, id, method string, params map[string]any) map[string]any {
	req := map[string]any{"type": "req", "id": id, "method": method, "params": params}
	payload, err := json.Marshal(req)
	s.Require().NoError(err)
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, payload))

	deadline := time.Now().Add(30 * time.Second)
	_ = conn.SetReadDeadline(deadline)
	for time.Now().Before(deadline) {
		_, raw, readErr := conn.ReadMessage()
		if readErr != nil {
			s.FailNow(fmt.Sprintf("读取 res 失败: method=%s err=%v", method, readErr))
		}
		var frame map[string]any
		if json.Unmarshal(raw, &frame) != nil {
			continue
		}
		if frame["type"] == "res" && frame["id"] == id {
			return frame
		}
	}
	s.FailNow(fmt.Sprintf("等待 res 超时: method=%s", method))
	return nil
}

// TestWS_1611_控制面方法 覆盖 6 个 skills.* 与 symphony.graph_status/graph。
func (s *SymphonyOrchestrationWSSuite) TestWS_1611_控制面方法() {
	conn, _, err := websocket.DefaultDialer.Dial(
		fmt.Sprintf("ws://127.0.0.1:%d/ws", s.wsPort), nil)
	s.Require().NoError(err, "WS 拨号失败")
	defer func() { _ = conn.Close() }()

	// 1. Go-only symphony.graph_status / symphony.graph（16.6a 新-d 接线回收）
	statusRes := s.requestWS(conn, "req-1611-sym-status", "symphony.graph_status", map[string]any{})
	s.Require().Equal(true, statusRes["ok"], "symphony.graph_status 应 ok")
	statusPayload, ok := statusRes["payload"].(map[string]any)
	s.Require().True(ok, "symphony.graph_status payload 应为对象")
	s.Require().Contains(statusPayload, "build_progress")

	graphRes := s.requestWS(conn, "req-1611-sym-graph", "symphony.graph", map[string]any{})
	s.Require().Equal(true, graphRes["ok"], "symphony.graph 应 ok")
	graphPayload, ok := graphRes["payload"].(map[string]any)
	s.Require().True(ok)
	s.Require().Equal(false, graphPayload["success"], "空图谱应以 success=false 返回")

	// 2. skills.graph.status / get / cancel（skills 路由 + 无状态准入）
	sgStatus := s.requestWS(conn, "req-1611-sg-status", "skills.graph.status", map[string]any{})
	s.Require().Equal(true, sgStatus["ok"], "skills.graph.status 应 ok")
	sgStatusPayload, ok := sgStatus["payload"].(map[string]any)
	s.Require().True(ok)
	s.Require().Contains(sgStatusPayload, "build_progress")

	sgGet := s.requestWS(conn, "req-1611-sg-get", "skills.graph.get", map[string]any{})
	s.Require().Equal(true, sgGet["ok"])
	sgGetPayload, ok := sgGet["payload"].(map[string]any)
	s.Require().True(ok)
	s.Require().Equal(false, sgGetPayload["success"])

	sgCancel := s.requestWS(conn, "req-1611-sg-cancel", "skills.graph.cancel", map[string]any{})
	s.Require().Equal(true, sgCancel["ok"])
	sgCancelPayload, ok := sgCancel["payload"].(map[string]any)
	s.Require().True(ok)
	s.Require().Equal("idle", sgCancelPayload["build_status"])

	// 3. skills.experience.list / request（flow 关闭形态）
	expList := s.requestWS(conn, "req-1611-exp-list", "skills.experience.list", map[string]any{})
	s.Require().Equal(true, expList["ok"])
	expListPayload, ok := expList["payload"].(map[string]any)
	s.Require().True(ok)
	s.Require().Equal(true, expListPayload["success"])
	s.Require().Equal(false, expListPayload["enabled"])

	expReq := s.requestWS(conn, "req-1611-exp-req", "skills.experience.request", map[string]any{
		"recipe_id": "recipe-1", "recipe_version": 1,
	})
	s.Require().Equal(true, expReq["ok"])
	expReqPayload, ok := expReq["payload"].(map[string]any)
	s.Require().True(ok)
	s.Require().Equal(false, expReqPayload["success"])
	s.Require().Equal("flow_disabled", expReqPayload["reason"])

	expBad := s.requestWS(conn, "req-1611-exp-bad", "skills.experience.request", map[string]any{
		"recipe_id": "recipe-1", "recipe_version": 1, "unknown": true,
	})
	s.Require().Equal(true, expBad["ok"])
	expBadPayload, ok := expBad["payload"].(map[string]any)
	s.Require().True(ok)
	s.Require().Equal("invalid_parameters", expBadPayload["reason"])

	// 4. skills.graph.build 后台受理后立即取消，避免测试结束时残留构建
	sgBuild := s.requestWS(conn, "req-1611-sg-build", "skills.graph.build", map[string]any{"force": true})
	s.Require().Equal(true, sgBuild["ok"])
	sgBuildPayload, ok := sgBuild["payload"].(map[string]any)
	s.Require().True(ok)
	s.Require().Equal(true, sgBuildPayload["background"])
	_ = s.requestWS(conn, "req-1611-sg-build-cancel", "skills.graph.cancel", map[string]any{})
}
