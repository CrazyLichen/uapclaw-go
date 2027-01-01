//go:build integration

package web_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
	modelclients "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	harnessobs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/observability"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/routing"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server"
	"github.com/uapclaw/uapclaw-go/internal/swarm/transport"
	"github.com/uapclaw/uapclaw-go/tests/integration/mockllm"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// TrajectoryPanelContractE2ESuite 27.3 面板四要素 + 实时推送确定性契约套件。
// 真实网关 + AgentServer + SQLite 轨迹库 + mockllm 边界（禁止 mock 被测子系统）。
// 与 22.6/22.7/22.9/22.11 既有套件互补：本套件按前端面板读法断言
// 成本时间线、成员泳道、错误原因、压缩标记，以及 trace.updated / 诊断 push 会话定向。
// 注意：本套件不嵌入 HTTPDispatchE2ESuite（嵌入会把其 TestHTTP* 方法提升进本
// 套件，在 27.3 专用 SetupSuite 状态下运行导致既有用例回归），仅嵌入
// BaseIntegrationSuite 并自持装配字段与少量 HTTP 辅助方法。
type TrajectoryPanelContractE2ESuite struct {
	isuite.BaseIntegrationSuite
	providerName string
	wsPort       int
	gatewayPort  int
	dataDir      string
	agentServer  *server.AgentServer
	gwServer     *gateway.AppGatewayServer
	envBackup    [][3]string
	origWd       string
	tracesDir    string
}

// TestTrajectoryPanelContractE2ESuite 套件入口。
func TestTrajectoryPanelContractE2ESuite(t *testing.T) {
	suite.Run(t, new(TrajectoryPanelContractE2ESuite))
}

// SetupSuite 注入 file exporter 观测配置，并在启动 server 前一次性写全量配置
// （trajectory_ui + diagnosis_enabled + modes.team + react.context_engine_config），
// 避免 DeepAdapter.configCache 在 Start 时快照到缺处理器段的最小配置。
func (s *TrajectoryPanelContractE2ESuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()
	s.tracesDir = s.T().TempDir()
	obsCfg := obs.DefaultObservabilityConfig()
	obsCfg.Exporter = "file"
	obsCfg.TracesDir = s.tracesDir
	existed, err := harnessobs.AcquireObservability(obsCfg)
	s.Require().NoError(err, "AcquireObservability(file) 不应失败")
	s.T().Logf("observability provider existed=%v traces_dir=%s", existed, s.tracesDir)

	s.providerName = fmt.Sprintf("mock_273_%d", time.Now().UnixNano())
	modelclients.GetClientRegistry().Register(s.providerName, "llm", s.MockLLM.Factory())

	s.dataDir = s.T().TempDir()
	wd, err := os.Getwd()
	s.Require().NoError(err)
	s.origWd = wd
	s.Require().NoError(os.Chdir(s.dataDir))
	configDir := filepath.Join(s.dataDir, "config")
	s.Require().NoError(os.MkdirAll(configDir, 0o755))
	s.Require().NoError(os.MkdirAll(filepath.Join(s.dataDir, "agent", "workspace"), 0o755))
	// 手工压缩白名单处理器需配置段才会注册（resources/config.yaml:791/820）；
	// 否则 command.compact 走 no_matching_processor → noop。
	yaml := fmt.Sprintf(`workspace:
  path: %s
models:
  defaults:
    - model_id: mock_default_model
      model_client_config:
        model_name: mock-model
        client_provider: %s
        api_key: mock-api-key
        api_base: http://127.0.0.1:1
        client_id: %s
      model_config_obj:
        context_window: 2000
      is_default: true
trajectory_ui:
  enabled: true
  diagnosis_enabled: true
modes:
  team:
    workspace:
      enabled: false
react:
  context_engine_config:
    enabled: true
    context_window_tokens: 2000
    round_level_compressor_config:
      trigger_context_ratio: 0.5
      min_target_context_ratio: 0.05
      keep_recent_messages: 0
`, s.dataDir, s.providerName, s.providerName)
	s.Require().NoError(os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(yaml), 0o644))

	repoRoot, err := filepath.Abs(filepath.Join(s.origWd, "..", "..", "..", ".."))
	s.Require().NoError(err)
	s.saveAndSetenv("UAPCLAW_RESOURCES_DIR", filepath.Join(repoRoot, "resources"))
	s.saveAndSetenv("UAPCLAW_DATA_DIR", s.dataDir)
	path.ResetCache()

	_, err = workspace.Init(workspace.InitOption{Language: "zh"})
	s.Require().NoError(err)

	tr := transport.NewChannelTransport()
	agentClient := routing.NewAgentClient(tr)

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
		path.ResetCache()

		cfg, cfgErr := configLoad()
		s.Require().NoError(cfgErr)

		if attempt == 1 {
			s.agentServer = server.NewAgentServer(cfg, tr)
			s.Require().NoError(s.agentServer.Start(s.Ctx))
		}
		gwServer, gwErr := gateway.NewAppGatewayServer(cfg, agentClient)
		s.Require().NoError(gwErr)
		s.Require().NoError(gwServer.Start(s.Ctx))

		if tcpErr := waitTCPReady(s.wsPort, 3*time.Second); tcpErr == nil {
			s.gwServer = gwServer
			break
		} else {
			s.T().Logf("第 %d 次绑定端口 %d 失败（疑似并发抢占），换号重试", attempt, s.wsPort)
			_ = gwServer.Stop()
			if attempt == 3 {
				s.FailNow("连续 3 次无法绑定 Web 端口")
			}
		}
	}
	s.waitGatewayReady()
}

// SetupTest 每个用例前等待共享 MockLLM 静默，避免前序后台诊断/续跑链吃掉本用例剧本。
func (s *TrajectoryPanelContractE2ESuite) SetupTest() {
	stableInvoke, stableStream := s.MockLLM.InvokeCallCount(), s.MockLLM.StreamCallCount()
	quietRounds := 0
	for i := 0; i < 60; i++ {
		time.Sleep(time.Second)
		ci, cs := s.MockLLM.InvokeCallCount(), s.MockLLM.StreamCallCount()
		if ci == stableInvoke && cs == stableStream {
			quietRounds++
			if quietRounds >= 3 {
				return
			}
		} else {
			stableInvoke, stableStream = ci, cs
			quietRounds = 0
		}
	}
}

// TearDownSuite 关停轨迹 runtime 并释放装配。
func (s *TrajectoryPanelContractE2ESuite) TearDownSuite() {
	if s.gwServer != nil {
		_ = s.gwServer.Stop()
	}
	if s.agentServer != nil {
		_ = s.agentServer.Stop()
	}
	off := config.LoadTrajectoryStoreSettings(nil)
	harnessobs.SyncTrajectoryRuntime(&off, nil, "agent")
	harnessobs.ReleaseObservability()
	_ = os.Chdir(s.origWd)
	s.restoreEnv()
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// baseURL Web HTTP 面基址（/api/v1 与 /ws 同端口，webChannel.Addr()）。
func (s *TrajectoryPanelContractE2ESuite) baseURL() string {
	return fmt.Sprintf("http://127.0.0.1:%d", s.wsPort)
}

// pickFreePort 取空闲端口。
func (s *TrajectoryPanelContractE2ESuite) pickFreePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}

// saveAndSetenv 环境变量备份式设置（套件结束还原）。
func (s *TrajectoryPanelContractE2ESuite) saveAndSetenv(key, val string) {
	orig, had := os.LookupEnv(key)
	if had {
		s.envBackup = append(s.envBackup, [3]string{key, orig, "1"})
	} else {
		s.envBackup = append(s.envBackup, [3]string{key, "", "0"})
	}
	_ = os.Setenv(key, val)
}

// restoreEnv 还原环境变量。
func (s *TrajectoryPanelContractE2ESuite) restoreEnv() {
	for i := len(s.envBackup) - 1; i >= 0; i-- {
		entry := s.envBackup[i]
		if entry[2] == "1" {
			_ = os.Setenv(entry[0], entry[1])
		} else {
			_ = os.Unsetenv(entry[0])
		}
	}
}

// doJSON 通用 JSON 请求。
func (s *TrajectoryPanelContractE2ESuite) doJSON(method, url string, body []byte) (int, map[string]any) {
	req, err := http.NewRequestWithContext(s.Ctx, method, url, bytes.NewReader(body))
	s.Require().NoError(err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Request-Id", fmt.Sprintf("itest-%d", time.Now().UnixNano()))
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	s.Require().NoError(err)
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

// postJSON POST JSON 请求。
func (s *TrajectoryPanelContractE2ESuite) postJSON(url string, body []byte) (int, map[string]any) {
	return s.doJSON("POST", url, body)
}

// postSSE SSE 请求，返回 status 与帧文本列表。
func (s *TrajectoryPanelContractE2ESuite) postSSE(url string, body []byte) (int, []string) {
	req, err := http.NewRequestWithContext(s.Ctx, "POST", url, bytes.NewReader(body))
	s.Require().NoError(err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	s.Require().NoError(err)
	defer func() { _ = resp.Body.Close() }()
	var frames []string
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "event:") || strings.HasPrefix(line, "data:") {
			frames = append(frames, line)
		}
	}
	return resp.StatusCode, frames
}

// waitGatewayReady 探活 /api/v1/health。
func (s *TrajectoryPanelContractE2ESuite) waitGatewayReady() {
	for i := 0; i < 50; i++ {
		client := &http.Client{Timeout: 2 * time.Second}
		resp, err := client.Get(s.baseURL() + "/api/v1/health")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == 200 {
				return
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	s.T().Fatalf("网关 /api/v1/health 10s 内未就绪")
}

// traceFile 返回当日 file exporter JSONL 路径。
func (s *TrajectoryPanelContractE2ESuite) traceFile() string {
	return filepath.Join(s.tracesDir, "traces-"+time.Now().Format("2006-01-02")+".jsonl")
}

// dialPanelWS 拨号真实 WS 连接。
func (s *TrajectoryPanelContractE2ESuite) dialPanelWS() *websocket.Conn {
	conn, _, err := websocket.DefaultDialer.Dial(
		fmt.Sprintf("ws://127.0.0.1:%d/ws", s.wsPort), nil)
	s.Require().NoError(err, "WS 拨号失败")
	return conn
}

// panelWSRequest 发一元 WS 请求并等同 id 响应（跳过 stream/event 帧）。
func (s *TrajectoryPanelContractE2ESuite) panelWSRequest(conn *websocket.Conn, id, method string, params map[string]any) *wsFrame {
	if params == nil {
		params = map[string]any{}
	}
	req := map[string]any{"type": "req", "id": id, "method": method, "params": params}
	payload, err := json.Marshal(req)
	s.Require().NoError(err)
	s.Require().NoError(conn.SetWriteDeadline(time.Now().Add(10 * time.Second)))
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, payload))
	_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	for {
		_, raw, err := conn.ReadMessage()
		s.Require().NoError(err, "WS 读帧失败: %v", err)
		var envelope map[string]any
		_ = json.Unmarshal(raw, &envelope)
		if t, _ := envelope["type"].(string); t != "res" && t != "response" && t != "" {
			continue
		}
		if envelope["id"] != id {
			continue
		}
		frame := &wsFrame{}
		_ = json.Unmarshal(raw, frame)
		return frame
	}
}

// callPanelTrajectory 拨号一次并调用轨迹/命令 RPC（长连接复用并自动清理）。
func (s *TrajectoryPanelContractE2ESuite) callPanelTrajectory(method string, params map[string]any) *wsFrame {
	s.T().Helper()
	conn := s.dialPanelWS()
	defer conn.Close()
	return s.panelWSRequest(conn, fmt.Sprintf("p-%d", time.Now().UnixNano()), method, params)
}

// callPanelResult 调轨迹 RPC 并取 result 载荷（断言 OK）。
func (s *TrajectoryPanelContractE2ESuite) callPanelResult(method string, params map[string]any) map[string]any {
	s.T().Helper()
	frame := s.callPanelTrajectory(method, params)
	s.Require().True(frame.OK, "%s 应成功: err=%q code=%q payload=%+v",
		method, frame.Error, frame.Code, frame.Payload)
	result, _ := frame.Payload["result"].(map[string]any)
	s.Require().NotNil(result, "%s 应返回 result 载荷", method)
	return result
}

// createAndChat 建会话并跑一轮 SSE 聊天（真实网关→AgentServer→mockllm 全链）。
func (s *TrajectoryPanelContractE2ESuite) createAndChat(query string) string {
	base := s.baseURL()
	status, body := s.postJSON(base+"/api/v1/sessions", []byte("{}"))
	s.Require().Equal(201, status)
	sid, _ := body["data"].(map[string]any)["session_id"].(string)
	s.Require().NotEmpty(sid)
	s.chatInSession(sid, query)
	return sid
}

// chatInSession 在既有会话跑一轮 SSE 聊天。
func (s *TrajectoryPanelContractE2ESuite) chatInSession(sid, query string) {
	sseStatus, frames := s.postSSE(s.baseURL()+"/api/v1/chat/completions", []byte(
		fmt.Sprintf(`{"session_id":%q,"query":%q,"mode":"agent","enable_streaming":true}`, sid, query)))
	s.Require().Equal(200, sseStatus)
	s.Require().NotEmpty(frames)
}

// waitSubjectsReady 轮询 subjects.list 收敛非空。
func (s *TrajectoryPanelContractE2ESuite) waitSubjectsReady(sid string) []any {
	var items []any
	s.Require().Eventually(func() bool {
		result, _ := s.callPanelTrajectory("trajectory.subjects.list",
			map[string]any{"session_id": sid, "after_revision": 0}).Payload["result"].(map[string]any)
		if result == nil {
			return false
		}
		items, _ = result["items"].([]any)
		return len(items) > 0
	}, 40*time.Second, 1*time.Second, "subjects.list 应收敛非空")
	return items
}

// readPanelEvents 在指定时间窗内从一条 WS 连接收集目标事件帧（单读者，不与 panelWSRequest 并发）。
// gorilla/websocket 在任意读错误（含超时）后连接即失效，必须一次 deadline + 首次错误即退出，
// 否则再次 ReadMessage 会 panic: repeated read on failed websocket connection。
func (s *TrajectoryPanelContractE2ESuite) readPanelEvents(conn *websocket.Conn, events map[string]bool, window time.Duration) []map[string]any {
	var got []map[string]any
	start := time.Now()
	_ = conn.SetReadDeadline(start.Add(window))
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			s.T().Logf("readPanelEvents 读帧结束: elapsed=%v err=%v events=%d", time.Since(start), err, len(got))
			return got
		}
		var frame map[string]any
		if json.Unmarshal(raw, &frame) != nil {
			continue
		}
		if frame["type"] == "event" && events[asString(frame["event"])] {
			got = append(got, frame)
		}
	}
}

// attributeKeys 返回 OTLP span 的全部属性键集合（含 intValue/doubleValue，不限 stringValue）。
func attributeKeys(sp map[string]any) map[string]bool {
	keys := map[string]bool{}
	attrs, _ := sp["attributes"].([]any)
	for _, rawKV := range attrs {
		kv, _ := rawKV.(map[string]any)
		if key, ok := kv["key"].(string); ok {
			keys[key] = true
		}
	}
	return keys
}

// asString 从 WS 帧提取字符串值。
func asString(v any) string {
	s, _ := v.(string)
	return s
}

// panelTeamPostSSE 团队轮 SSE 读取（180s；teamPostSSE 同构放宽超时）。
func (s *TrajectoryPanelContractE2ESuite) panelTeamPostSSE(url string, body []byte) (int, []string) {
	req, err := http.NewRequestWithContext(s.Ctx, "POST", url, bytes.NewReader(body))
	s.Require().NoError(err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	client := &http.Client{Timeout: 180 * time.Second}
	resp, err := client.Do(req)
	s.Require().NoError(err)
	defer func() { _ = resp.Body.Close() }()
	var frames []string
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "event:") || strings.HasPrefix(line, "data:") {
			frames = append(frames, line)
		}
	}
	return resp.StatusCode, frames
}

// ──────────────────────────── 面板四要素契约 ────────────────────────────

// TestCostTimeline 验证 token 成本时间线：LLM span 携带 usage/cost，
// /usage 行 usage 与 cumulative_usage 按请求序累计且与记录一致。
func (s *TrajectoryPanelContractE2ESuite) TestCostTimeline() {
	s.MockLLM.SetResponses(
		mockllm.MockResponse{
			Text: "第一轮答复", InputTokens: 100, OutputTokens: 40, TotalTokens: 140,
			CacheReadTokens: 10, ReasoningTokens: 5,
			InputCost: 0.001, OutputCost: 0.002, TotalCost: 0.003,
		},
		mockllm.MockResponse{
			Text: "第二轮答复", InputTokens: 200, OutputTokens: 60, TotalTokens: 260,
			CacheReadTokens: 20, ReasoningTokens: 8,
			InputCost: 0.002, OutputCost: 0.004, TotalCost: 0.006,
		},
	)
	sid := s.createAndChat("第一轮成本问题")
	s.chatInSession(sid, "第二轮成本问题")
	s.waitSubjectsReady(sid)

	// usage.get 行（前端 deriveTokenTimeline 的数据源）：
	// usage.{input,output,total,cacheRead,reasoning} 与 cumulative_usage 按请求序累计。
	var rows []map[string]any
	s.Require().Eventually(func() bool {
		result := s.callPanelResult("trajectory.usage.get", map[string]any{"session_id": sid})
		rawRows, _ := result["items"].([]any)
		rows = nil
		for _, r := range rawRows {
			if m, ok := r.(map[string]any); ok {
				rows = append(rows, m)
			}
		}
		return len(rows) >= 2
	}, 40*time.Second, 1*time.Second, "usage.get 应产出至少 2 行")

	firstUsage, _ := rows[0]["usage"].(map[string]any)
	lastCum, _ := rows[len(rows)-1]["cumulative_usage"].(map[string]any)
	s.Require().NotNil(firstUsage, "usage 行应含 usage 字段")
	s.Require().NotNil(lastCum, "usage 行应含 cumulative_usage 字段")
	s.Require().GreaterOrEqual(firstUsage["input"], float64(100), "首轮 input 应来自 mockllm UsageMetadata")
	s.Require().GreaterOrEqual(firstUsage["output"], float64(40))
	s.Require().GreaterOrEqual(lastCum["total"], float64(400), "累计 total 应覆盖多轮（140+260）")

	// file exporter span 携带 gen_ai.usage.* 与 uapclaw.gen_ai.usage.*_cost 属性。
	var sawToken, sawCost bool
	s.Require().Eventually(func() bool {
		for _, sp := range readOTLPTraceSpans(s.T(), s.traceFile()) {
			attrs := attributeKeys(sp)
			if attrs["gen_ai.usage.input_tokens"] {
				sawToken = true
			}
			if attrs[obs.UCGenAIUsageTotalCost] {
				sawCost = true
			}
		}
		return sawToken && sawCost
	}, 40*time.Second, 1*time.Second, "span 应携带 token 与 cost 属性")
}

// TestMemberSwimlanes 验证成员泳道：团队会话 → subjects.list 出现
// team_leader/team_member 主体与泳道消费键（subject_id/display_name/kind）。
func (s *TrajectoryPanelContractE2ESuite) TestMemberSwimlanes() {
	// 对齐 Python ability_manager.ListToolInfo：暴露给 LLM 的工具名是 card.name
	// （build_team/spawn_teammate/create_task/send_message），不带 team. 前缀。
	s.MockLLM.SetResponses(
		mockllm.CreateToolCallResponse("build_team",
			`{"display_name":"泳道契约团队","leader_display_name":"队长","leader_desc":"负责协调","team_desc":"27.3 泳道契约测试"}`),
		mockllm.CreateToolCallResponse("spawn_teammate", `{"member_name":"teammate-lane","display_name":"泳道成员","desc":"27.3 契约成员"}`),
		mockllm.CreateToolCallResponse("create_task", `{"tasks":[{"title":"汇报工具清单","content":"请汇报你的工具清单","assignee":"teammate-lane"}]}`),
		mockllm.CreateToolCallResponse("send_message", `{"to":"teammate-lane","content":"请汇报你的工具清单"}`),
		mockllm.CreateTextResponse("leader 收尾"),
		mockllm.CreateToolCallResponse("send_message", `{"to":"team_leader","content":"我的工具清单是：spawn_member, send_message"}`),
		mockllm.CreateTextResponse("成员回复完成"),
	)
	base := s.baseURL()
	status, body := s.postJSON(base+"/api/v1/sessions", []byte("{}"))
	s.Require().Equal(201, status)
	sid, _ := body["data"].(map[string]any)["session_id"].(string)
	s.Require().NotEmpty(sid)
	sseStatus, frames := s.panelTeamPostSSE(base+"/api/v1/chat/completions", []byte(
		fmt.Sprintf(`{"session_id":%q,"query":"组建团队并让成员汇报","mode":"team","enable_streaming":true}`, sid)))
	s.T().Logf("团队轮 SSE: status=%d frames=%d mock_calls=%d", sseStatus, len(frames), s.MockLLM.InvokeCallCount())

	var memberSubject map[string]any
	s.Require().Eventually(func() bool {
		result := s.callPanelResult("trajectory.subjects.list",
			map[string]any{"session_id": sid, "after_revision": 0})
		items, _ := result["items"].([]any)
		s.T().Logf("subjects.list 轮询: items=%d", len(items))
		for _, item := range items {
			m, _ := item.(map[string]any)
			if m == nil {
				continue
			}
			kind, _ := m["kind"].(string)
			subjectID, _ := m["subject_id"].(string)
			if (kind == "team_leader" || kind == "team_member") && strings.HasPrefix(subjectID, "team-member:") {
				memberSubject = m
				return true
			}
		}
		return false
	}, 120*time.Second, 2*time.Second, "团队会话应产出 team_leader/team_member 主体")
	for _, key := range []string{"subject_id", "display_name", "kind"} {
		s.Require().Contains(memberSubject, key, "泳道消费字段 %s 应在主体结构中", key)
	}
	// 成员主体详情页可读出带归属键的记录。
	subjectID := asString(memberSubject["subject_id"])
	detail := s.callPanelResult("trajectory.subject.get", map[string]any{
		"session_id": sid, "subject_id": subjectID, "since_revision": 0, "limit": 100,
	})
	s.Require().Contains(detail, "records", "subject.get 应返回 records")
	// 对齐 Python semconv：归属键落在 OTLP span 属性 uapclaw.execution.subject.*
	rawDetail, _ := json.Marshal(detail)
	for _, key := range []string{
		"uapclaw.execution.subject.id",
		"uapclaw.execution.subject.display_name",
		"uapclaw.execution.subject.kind",
	} {
		s.Require().Contains(string(rawDetail), key, "成员记录应带归属属性 %s", key)
	}
	s.Require().Contains(string(rawDetail), `"stringValue":"team_member"`, "成员记录归属 kind 应为 team_member")
}

// TestErrorReason 验证失败轮在记录层落 ERROR 状态与可读错误原因，
// 且失败轮后服务与读面继续可用。
func (s *TrajectoryPanelContractE2ESuite) TestErrorReason() {
	s.MockLLM.SetResponses(
		mockllm.MockResponse{Text: "normal"},
		mockllm.MockResponse{Err: errors.New("mockllm deterministic failure for error reason contract")},
	)
	sid := s.createAndChat("正常一轮")
	// 失败轮通过 SSE 直接驱动（chat 可能返回错误帧，不强制 200）。
	status, _ := s.postSSE(s.baseURL()+"/api/v1/chat/completions", []byte(
		fmt.Sprintf(`{"session_id":%q,"query":"触发失败","mode":"agent","enable_streaming":true}`, sid)))
	s.T().Logf("失败轮 SSE status=%d", status)
	items := s.waitSubjectsReady(sid)

	// 读面可读出错误原因：subject.get 的 records[].otlp 含 status.code=2 / status.message。
	var foundErr bool
	s.Require().Eventually(func() bool {
		for _, item := range items {
			m, _ := item.(map[string]any)
			if m == nil {
				continue
			}
			subjectID := asString(m["subject_id"])
			if subjectID == "" {
				continue
			}
			result := s.callPanelTrajectory("trajectory.subject.get", map[string]any{
				"session_id": sid, "subject_id": subjectID, "since_revision": 0, "limit": 100,
			})
			if !result.OK {
				continue
			}
			payload, _ := result.Payload["result"].(map[string]any)
			raw, _ := json.Marshal(payload)
			text := string(raw)
			if strings.Contains(text, "mockllm deterministic failure") ||
				strings.Contains(text, `"error.type"`) || strings.Contains(text, `"code":2`) {
				foundErr = true
				return true
			}
		}
		return false
	}, 40*time.Second, 1*time.Second, "失败轮应在轨迹记录中留下可读错误原因")
	s.Require().True(foundErr)

	// 失败轮后读面继续可用。
	result := s.callPanelResult("trajectory.subjects.list",
		map[string]any{"session_id": sid, "after_revision": 0})
	s.Require().NotNil(result["items"])
}

// TestCompactionMarker 验证压缩标记：真实 WS command.compact →
// 轨迹记录层出现 compaction.completed（含 before/after/saved/phase/modified_messages）；
// context.window.commit 与 post_compact manual_context_operation 快照由真实模型
// 客户端回调链产出，在真链 LLM 套件断言（mockllm 是模型客户端边界 mock，
// 不触发 LLMInput 回调，偏差 D-27.3-4）。
func (s *TrajectoryPanelContractE2ESuite) TestCompactionMarker() {
	s.MockLLM.SetResponses(
		mockllm.MockResponse{Text: "压缩前第一轮", InputTokens: 1700, OutputTokens: 100, TotalTokens: 1800},
		mockllm.MockResponse{Text: "压缩前第二轮", InputTokens: 1700, OutputTokens: 100, TotalTokens: 1800},
		mockllm.MockResponse{Text: "压缩摘要生成", InputTokens: 50, OutputTokens: 20},
		mockllm.MockResponse{Text: "压缩摘要生成二", InputTokens: 50, OutputTokens: 20},
		mockllm.MockResponse{Text: "压缩摘要生成三", InputTokens: 50, OutputTokens: 20},
		mockllm.MockResponse{Text: "压缩后答复", InputTokens: 60, OutputTokens: 15},
	)
	// 窗口 2000 tokens + trigger_context_ratio=0.1（见 SetupSuite）→ 阈值 200 tokens；
	// 用足量长文本累积上下文，确保进入 command.compact 时命中 active_compress，
	// 同时避免极小窗口让其他用例的普通对话意外触发压缩、吃掉 MockLLM 剧本。
	sid := s.createAndChat("压缩前第一轮问题")
	s.chatInSession(sid, strings.Repeat("上下文压缩契约测试的长对话背景内容，用于积累足够的可压缩 token。", 45))
	s.waitSubjectsReady(sid)

	frame := s.callPanelTrajectory("command.compact", map[string]any{"session_id": sid})
	s.Require().True(frame.OK, "command.compact 应成功: err=%q code=%q payload=%+v",
		frame.Error, frame.Code, frame.Payload)
	result, _ := frame.Payload["result"].(string)
	s.Require().Equal("compressed", result, "固定白名单处理器应触发真实压缩（非 noop）")

	// 轨迹记录层 compaction.completed 载荷齐套（面板压缩标记消费源）。
	var compactionPayload map[string]any
	s.Require().Eventually(func() bool {
		subjects := s.callPanelResult("trajectory.subjects.list", map[string]any{
			"session_id": sid, "after_revision": 0,
		})
		for _, item := range subjects["items"].([]any) {
			m, _ := item.(map[string]any)
			subjectID := asString(m["subject_id"])
			if subjectID == "" {
				continue
			}
			detail := s.callPanelTrajectory("trajectory.subject.get", map[string]any{
				"session_id": sid, "subject_id": subjectID, "since_revision": 0, "limit": 200,
			})
			payload, _ := detail.Payload["result"].(map[string]any)
			for _, rec := range payload["records"].([]any) {
				raw, _ := json.Marshal(rec)
				if !strings.Contains(string(raw), "compaction.completed") {
					continue
				}
				if attrs := findCompactionEventAttrs(rec); attrs != nil {
					compactionPayload = attrs
					return true
				}
			}
		}
		return false
	}, 30*time.Second, 1*time.Second, "轨迹记录应含 compaction.completed 事件")
	for _, key := range []string{"before", "after", "saved", "phase", "status", "modified_messages"} {
		s.Require().Contains(compactionPayload, key, "compaction.completed 载荷应含 %s", key)
	}
	s.Require().Equal("completed", compactionPayload["status"])

	// 压缩后 usage.get 仍可读到用量行。
	usage := s.callPanelResult("trajectory.usage.get", map[string]any{"session_id": sid})
	s.Require().NotNil(usage["items"])
}

// findCompactionEventAttrs 从一条主体详情记录的 OTLP resourceSpans 中抽取
// compaction.completed 事件的 payload（面板压缩标记消费源）。
func findCompactionEventAttrs(rec any) map[string]any {
	m, _ := rec.(map[string]any)
	otlp, _ := m["otlp"].(map[string]any)
	resourceSpans, _ := otlp["resourceSpans"].([]any)
	for _, rawRes := range resourceSpans {
		res, _ := rawRes.(map[string]any)
		scopeSpans, _ := res["scopeSpans"].([]any)
		for _, rawScope := range scopeSpans {
			scope, _ := rawScope.(map[string]any)
			spans, _ := scope["spans"].([]any)
			for _, rawSpan := range spans {
				span, _ := rawSpan.(map[string]any)
				attrs, _ := span["attributes"].([]any)
				kindMatch, payloadText := false, ""
				for _, rawKV := range attrs {
					kv, _ := rawKV.(map[string]any)
					key, _ := kv["key"].(string)
					value, _ := kv["value"].(map[string]any)
					switch key {
					case obs.UCTrajectoryEventKind:
						kindMatch = asString(value["stringValue"]) == "compaction.completed"
					case obs.UCTrajectoryPayload:
						payloadText = asString(value["stringValue"])
					}
				}
				if !kindMatch || payloadText == "" {
					continue
				}
				var payload map[string]any
				if json.Unmarshal([]byte(payloadText), &payload) == nil {
					return payload
				}
			}
		}
	}
	return nil
}

// ──────────────────────────── 实时链路契约 ────────────────────────────

// TestTraceUpdatedSessionIsolation 验证会话 A 跑流式会话时仅 A 收到 trace.updated
// （六字段齐套），会话 B 不收到；水位单调不回退。
func (s *TrajectoryPanelContractE2ESuite) TestTraceUpdatedSessionIsolation() {
	connA := s.dialPanelWS()
	defer connA.Close()
	connB := s.dialPanelWS()
	defer connB.Close()

	sidA := fmt.Sprintf("trace-upd-a-%d", time.Now().UnixNano())
	sidB := fmt.Sprintf("trace-upd-b-%d", time.Now().UnixNano())
	// 各自绑定会话到连接（trackConnSession 在 dispatchConnMessage 入库）。
	s.Require().True(s.panelWSRequest(connA, "bind-a", "trajectory.subjects.list",
		map[string]any{"session_id": sidA, "after_revision": 0}).OK)
	s.Require().True(s.panelWSRequest(connB, "bind-b", "trajectory.subjects.list",
		map[string]any{"session_id": sidB, "after_revision": 0}).OK)

	// 后台并发读取连接 A/B 的 event 帧，同时驱动 A 的流式会话。
	gotA := make(chan []map[string]any, 1)
	gotB := make(chan []map[string]any, 1)
	target := map[string]bool{"trace.updated": true}
	go func() { gotA <- s.readPanelEvents(connA, target, 5*time.Second) }()
	go func() { gotB <- s.readPanelEvents(connB, target, 5*time.Second) }()

	s.MockLLM.SetResponses(mockllm.MockResponse{Text: "实时推送会话答复", InputTokens: 30, OutputTokens: 10})
	s.chatInSession(sidA, "触发实时轨迹刷新")
	eventsA := <-gotA
	eventsB := <-gotB

	s.Require().NotEmpty(eventsA, "会话 A 应收到 trace.updated")
	s.Require().Empty(eventsB, "会话 B 不得收到 A 的 trace.updated")
	// 合并按 (session_id, trace_id) 分别维护水位：同一 trace 内 revision/frame_seq
	// 单调不回退，跨 trace 各自独立（对齐 Python schedule_trajectory_updates）。
	type watermark struct{ rev, frame float64 }
	perTrace := make(map[string]watermark)
	for _, ev := range eventsA {
		payload, _ := ev["payload"].(map[string]any)
		for _, key := range []string{"session_id", "trace_id", "revision", "frame_seq", "store_epoch", "lifecycle"} {
			s.Require().Contains(payload, key, "trace.updated payload 应含 %s", key)
		}
		s.Require().Equal(sidA, payload["session_id"])
		traceID := asString(payload["trace_id"])
		rev, _ := payload["revision"].(float64)
		frameSeq, _ := payload["frame_seq"].(float64)
		prev := perTrace[traceID]
		s.Require().GreaterOrEqual(rev, prev.rev, "同 trace 内 revision 应单调不回退")
		s.Require().GreaterOrEqual(frameSeq, prev.frame, "同 trace 内 frame_seq 应单调不回退")
		perTrace[traceID] = watermark{rev: rev, frame: frameSeq}
	}
}

// TestDiagnosisProgressStatusPush 验证诊断 run 期间目标会话收到
// trajectory.diagnosis.progress/status（payload 去 event_type），另一会话不收到。
func (s *TrajectoryPanelContractE2ESuite) TestDiagnosisProgressStatusPush() {
	s.MockLLM.SetResponses(mockllm.MockResponse{Text: "诊断目标会话答复", InputTokens: 40, OutputTokens: 12})
	sid := s.createAndChat("诊断推送目标会话")
	s.waitSubjectsReady(sid)

	connTarget := s.dialPanelWS()
	defer connTarget.Close()
	connOther := s.dialPanelWS()
	defer connOther.Close()
	s.Require().True(s.panelWSRequest(connTarget, "bind-dt", "trajectory.subjects.list",
		map[string]any{"session_id": sid, "after_revision": 0}).OK)
	s.Require().True(s.panelWSRequest(connOther, "bind-do", "trajectory.subjects.list",
		map[string]any{"session_id": "other-diag-session", "after_revision": 0}).OK)

	gotTarget := make(chan []map[string]any, 1)
	gotOther := make(chan []map[string]any, 1)
	diagEvents := map[string]bool{
		"trajectory.diagnosis.progress": true,
		"trajectory.diagnosis.status":   true,
	}
	go func() { gotTarget <- s.readPanelEvents(connTarget, diagEvents, 20*time.Second) }()
	go func() { gotOther <- s.readPanelEvents(connOther, diagEvents, 20*time.Second) }()

	// 真实启动诊断 run（full scope 202），对齐 engine_diag_e2e_test.go 剧本。
	s.MockLLM.SetResponses(
		mockllm.CreateMultiToolCallResponse([]mockllm.ToolCallSpec{{
			Name:     "report_task_description",
			ArgsJSON: `{"task": "诊断推送契约验证"}`,
		}}),
		mockllm.CreateMultiToolCallResponse([]mockllm.ToolCallSpec{{
			Name:     "submit_trajectory_summary",
			ArgsJSON: `{"summary": "诊断推送契约验证摘要。"}`,
		}}),
	)
	var diagnosisID string
	for attempt := 0; attempt < 40 && diagnosisID == ""; attempt++ {
		runResp, err := http.Post(s.baseURL()+"/api/trajectory/sessions/"+sid+"/diagnoses",
			"application/json", strings.NewReader(`{"scope":{"kind":"full"},"locale":"zh"}`))
		s.Require().NoError(err)
		var payload map[string]any
		_ = json.NewDecoder(runResp.Body).Decode(&payload)
		_ = runResp.Body.Close()
		if runResp.StatusCode == 202 {
			diagnosisID, _ = payload["diagnosis_id"].(string)
			break
		}
		if code, _ := payload["code"].(string); code == "EMPTY_SCOPE" {
			time.Sleep(time.Second)
			continue
		}
		s.Require().FailNow("run 非预期失败", "status=%d payload=%v", runResp.StatusCode, payload)
	}
	s.Require().NotEmpty(diagnosisID, "run 应最终 202 启动")

	eventsTarget := <-gotTarget
	eventsOther := <-gotOther
	s.Require().Empty(eventsOther, "非目标会话不得收到诊断事件")
	s.Require().NotEmpty(eventsTarget, "诊断 run 期间目标会话应收到 progress/status 推送")
	for _, ev := range eventsTarget {
		payload, _ := ev["payload"].(map[string]any)
		_, hasEventType := payload["event_type"]
		s.Require().False(hasEventType, "诊断事件 payload 应剥离 event_type")
	}
	// 等诊断 run 收敛到终态，避免后台链继续消费共享 MockLLM 串扰后续用例。
	s.Require().Eventually(func() bool {
		frame := s.callPanelTrajectory("diagnosis.get", map[string]any{
			"session_id": sid, "diagnosis_id": diagnosisID})
		result, _ := frame.Payload["result"].(map[string]any)
		if result == nil {
			result = frame.Payload
		}
		state, _ := result["status"].(string)
		return state == "completed" || state == "failed"
	}, 60*time.Second, time.Second, "诊断 run 应收敛到终态后再结束用例")
}
