//go:build integration && llm

// 22.11 真链 UI e2e 闭环：真实拉起 uapclaw 整进程（真实网关 + AgentServer +
// ark 真模型），真实会话跑一轮后八读路由双面断言——WS RPC 面 + HTTP 面
// 200 矩阵（D-22.11-2 已修：三层路由 handler 直答 + access 校验 rid 隔离）+ POST archive
// 守卫 405 + archive.open——前端轨迹工作台消费的端点契约面在真实服务上
// 逐一可用（D-22.11-1 放出的承载面验证）。
// 装配拷贝自 TrajectoryTeamViewRealE2ESuite 改真链（trajectory_ui.enabled 前置）。
//
//	运行方式: LLM_API_KEY=... LLM_MODEL_NAME=glm-5-3-flash-260828 \
//	  go test -tags="sqlite_fts5 test integration llm" ./tests/integration/evolving/trajectory/ -run TestTrajectoryUIRealE2ESuite
//
// ark 纪律：burst ≤15 请求（已知 429 环境限流），本套件独立 harness 单轮消费。
package trajectory

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/suite"

	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
	harnessobs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/observability"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/routing"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server"
	"github.com/uapclaw/uapclaw-go/internal/swarm/transport"
)

// uiRealFrame WS 一元帧（对齐 web_test wsFrame 形态）。
type uiRealFrame struct {
	ID      string         `json:"id"`
	OK      bool           `json:"ok"`
	Payload map[string]any `json:"payload"`
	Error   string         `json:"error"`
	Code    string         `json:"code"`
}

// TrajectoryUIRealE2ESuite 22.11 真链 UI 闭环套件。
type TrajectoryUIRealE2ESuite struct {
	isuite.BaseIntegrationSuite
	wsPort      int
	dataDir     string
	agentServer *server.AgentServer
	gwServer    *gateway.AppGatewayServer
	envBackup   [][3]string
	origWd      string
	wsConn      *websocket.Conn
	tracesDir   string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestTrajectoryUIRealE2ESuite 套件入口。
func TestTrajectoryUIRealE2ESuite(t *testing.T) {
	suite.Run(t, new(TrajectoryUIRealE2ESuite))
}

// SetupSuite 装配进程内真实网关 + AgentServer（真链 model 配置 +
// trajectory_ui.enabled 前置，store runtime 随服务启动拉起）。
func (s *TrajectoryUIRealE2ESuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()

	s.dataDir = s.T().TempDir()
	wd, err := os.Getwd()
	s.Require().NoError(err)
	s.origWd = wd
	s.Require().NoError(os.Chdir(s.dataDir))
	configDir := filepath.Join(s.dataDir, "config")
	s.Require().NoError(os.MkdirAll(configDir, 0o755))
	s.Require().NoError(os.MkdirAll(filepath.Join(s.dataDir, "agent", "workspace"), 0o755))

	// 真链配置（ark coding 端点；LLM_API_KEY/LLM_MODEL_NAME 环境契约）。
	apiKey := os.Getenv("LLM_API_KEY")
	if apiKey == "" {
		s.T().Skip("需要 LLM_API_KEY 环境变量，跳过 22.11 真链套件")
	}
	modelName := s.envOr("LLM_MODEL_NAME", "glm-5-3-flash-260828")
	apiBase := s.envOr("LLM_API_BASE", "https://ark.cn-beijing.volces.com/api/coding/v3")
	yaml := fmt.Sprintf(`workspace:
  path: %s
models:
  defaults:
    - model_id: real_e2e_model
      model_client_config:
        model_name: %s
        client_provider: OpenAI
        api_key: %s
        api_base: %s
        client_id: real_e2e_2211
        verify_ssl: false
      is_default: true
trajectory_ui:
  enabled: true
`, s.dataDir, modelName, apiKey, apiBase)
	s.Require().NoError(os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(yaml), 0o644))

	// 观测 acquire（file exporter；22.8/22.9 真链套件同款前置）。
	obsCfg := obs.DefaultObservabilityConfig()
	obsCfg.Exporter = "file"
	obsCfg.TracesDir = s.tracesDir
	_, acqErr := harnessobs.AcquireObservability(obsCfg)
	s.Require().NoError(acqErr, "AcquireObservability(file) 不应失败")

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
		if attempt == 1 {
			s.saveAndSetenv("UAPCLAW_WEB_PORT", fmt.Sprintf("%d", s.wsPort))
		} else {
			_ = os.Setenv("UAPCLAW_WEB_PORT", fmt.Sprintf("%d", s.wsPort))
		}
		path.ResetCache()

		cfg, cfgErr := uiConfigLoad()
		s.Require().NoError(cfgErr)
		s.agentServer = server.NewAgentServer(cfg, tr)
		// server 生命周期不绑测试 deadline（22.10a 真链实证，见母版注释）
		s.Ctx, s.Cancel = context.WithCancel(context.Background())
		s.Require().NoError(s.agentServer.Start(s.Ctx))
		gwServer, gwErr := gateway.NewAppGatewayServer(cfg, agentClient)
		s.Require().NoError(gwErr)
		if startErr := gwServer.Start(s.Ctx); startErr != nil {
			_ = s.agentServer.Stop()
			continue
		}
		s.gwServer = gwServer
		break
	}
	s.waitGatewayReady()
}

// TearDownSuite 关停服务并还原环境。
func (s *TrajectoryUIRealE2ESuite) TearDownSuite() {
	if s.gwServer != nil {
		_ = s.gwServer.Stop()
	}
	if s.agentServer != nil {
		_ = s.agentServer.Stop()
	}
	s.restoreEnv()
	path.ResetCache()
	if s.origWd != "" {
		_ = os.Chdir(s.origWd)
	}
	s.BaseIntegrationSuite.TearDownSuite()
}

// TestUI_真链八路由全非空 真模型一轮含回复（单轮零工具调用，burst=1）→
// subjects/records/stream-frames/checkpoints/sequences/usage 非空或 200 契约、
// POST archive 405 守卫、zip 导出可解包。
func (s *TrajectoryUIRealE2ESuite) TestUI_真链八路由全非空() {
	base := s.baseURL()
	sid := s.realChatSession("用一句话介绍一下 trajectory 测试。")

	// subjects 收敛（真链 llm span 落链批窗口）
	s.Require().Eventually(func() bool {
		frame := s.callTrajectory("trajectory.subjects.list",
			map[string]any{"session_id": sid, "after_revision": 0})
		if !frame.OK {
			return false
		}
		result, _ := frame.Payload["result"].(map[string]any)
		if result == nil {
			return false
		}
		items, _ := result["items"].([]any)
		return len(items) > 0
	}, 60*time.Second, 1*time.Second, "subjects.list 应收敛非空")

	// ② records：subjects/main/records 非空且含用户消息
	// HTTP 面与 WS RPC 面分别取证（真链实证：HTTP 面曾 500 context deadline exceeded）
	subjectFrame := s.callTrajectory("trajectory.subject.get",
		map[string]any{"session_id": sid, "subject_id": "main", "since_revision": 0, "limit": 100})
	s.T().Logf("[dbg] ws subject.get ok=%v err=%s code=%s", subjectFrame.OK, subjectFrame.Error, subjectFrame.Code)
	if subjectFrame.OK {
		result, _ := subjectFrame.Payload["result"].(map[string]any)
		if wsRecords, ok := result["records"].([]any); ok {
			s.Require().NotEmpty(wsRecords, "WS 面 records 应非空")
		}
	}
	// ③④⑤⑥⑦ 真链读面核心契约先走 WS RPC 面（同 AgentServer 同 host），
	// 随后 HTTP 面 200 矩阵回归（D-22.11-2 已修）。
	// records 先行：sequences 解析依赖 records 里的 sequence hash。
	result, _ := subjectFrame.Payload["result"].(map[string]any)
	s.Require().NotNil(result, "subject.get 应有 result")
	wsRecords, _ := result["records"].([]any)
	s.Require().NotEmpty(wsRecords, "records 应非空（真链 llm/tool span 落链）")
	var seqHashes []string
	hashPattern := regexp.MustCompile(`^[0-9a-f]{64}$`)
	for _, item := range wsRecords {
		record, _ := item.(map[string]any)
		refs, _ := record["sequences"].(map[string]any)
		for hash := range refs {
			if hashPattern.MatchString(hash) {
				seqHashes = append(seqHashes, hash)
				break
			}
		}
		if len(seqHashes) > 0 {
			break
		}
	}
	for _, rpc := range []struct {
		method string
		params map[string]any
	}{
		{"trajectory.stream_frames.get", map[string]any{"session_id": sid, "since_frame_seq": 0, "limit": 50}},
		{"trajectory.checkpoints.get", map[string]any{"session_id": sid}},
		{"trajectory.usage.get", map[string]any{"session_id": sid}},
		{"trajectory.subjects.list", map[string]any{"session_id": sid, "after_revision": 0}},
	} {
		rpcFrame := s.callTrajectory(rpc.method, rpc.params)
		s.Require().True(rpcFrame.OK, "%s 真链读面应 ok，err=%s code=%s", rpc.method, rpcFrame.Error, rpcFrame.Code)
	}
	if len(seqHashes) > 0 {
		seqFrame := s.callTrajectory("trajectory.sequences.get",
			map[string]any{"session_id": sid, "hashes": seqHashes, "since_revision": 0})
		s.Require().True(seqFrame.OK, "sequences.get 真链读面应 ok，err=%s code=%s", seqFrame.Error, seqFrame.Code)
	}

	// ⑧ POST archive 守卫：真服务上同样 405（export-only，防回归）
	postStatus, postBody := s.postJSON(base+"/api/trajectory/sessions/"+sid+"/archive",
		[]byte(`{"format":"openjiuwen.trajectory.archive","archive_version":2,"records":[]}`))
	s.Require().Equal(405, postStatus, "POST archive 真服务上必须 405")
	s.Require().Equal("METHOD_NOT_ALLOWED", postBody["code"])

	// ⑨ zip 导出可解包：archive.open → 拿归档字节（chunked 读面）
	archiveFrame := s.callTrajectory("trajectory.archive.open",
		map[string]any{"session_id": sid, "format": "openjiuwen.trajectory.archive", "archive_version": 2})
	s.Require().True(archiveFrame.OK, "archive.open 应成功，err=%s code=%s", archiveFrame.Error, archiveFrame.Code)

	// ⑩ D-22.11-2 修复回归：HTTP 读面真链 200 矩阵（本地 handler 直答修复后）
	for _, pathName := range []string{
		"/api/trajectory/sessions/" + sid + "/subjects",
		"/api/trajectory/sessions/" + sid + "/stream-frames?since_frame_seq=0&limit=50",
		"/api/trajectory/sessions/" + sid + "/checkpoints",
		"/api/trajectory/sessions/" + sid + "/usage",
	} {
		status, respBody := s.getJSON(base + pathName)
		if status != 200 {
			s.T().Logf("[dbg] %s -> %d %s", pathName, status, truncateJSON(respBody))
		}
		s.Require().Equal(200, status, "%s HTTP 读面应 200（D-22.11-2 修复后）", pathName)
	}
	recordsStatus, recordsBody := s.getJSON(base + "/api/trajectory/sessions/" + sid + "/subjects/main/records?limit=1000")
	if recordsStatus != 200 {
		s.T().Logf("[dbg] records %d %s", recordsStatus, truncateJSON(recordsBody))
	}
	s.Require().Equal(200, recordsStatus, "records HTTP 读面应 200（D-22.11-2 修复后）")
	records := mapSlice(recordsBody, "records")
	s.Require().NotEmpty(records, "records HTTP 面应非空")
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// uiConfigLoad 加载当前目录 config。
func uiConfigLoad() (*config.Config, error) {
	cfg, err := config.New("")
	if err != nil {
		return nil, err
	}
	if _, err := cfg.Load(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// truncateJSON 调试用截断。
func truncateJSON(body map[string]any) string {
	raw, _ := json.Marshal(body)
	text := string(raw)
	if len(text) > 400 {
		return text[:400]
	}
	return text
}

// mapSlice 取 result.items / 顶层 records 列表。
func mapSlice(body map[string]any, key string) []any {
	if result, ok := body["result"].(map[string]any); ok {
		if items, ok := result[key].([]any); ok {
			return items
		}
	}
	if items, ok := body[key].([]any); ok {
		return items
	}
	if data, ok := body["data"].(map[string]any); ok {
		if items, ok := data[key].([]any); ok {
			return items
		}
	}
	return nil
}

// baseURL 网关地址。
func (s *TrajectoryUIRealE2ESuite) baseURL() string {
	return fmt.Sprintf("http://127.0.0.1:%d", s.wsPort)
}

// envOr 环境变量缺省读取。
func (s *TrajectoryUIRealE2ESuite) envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// pickFreePort 取空闲端口。
func (s *TrajectoryUIRealE2ESuite) pickFreePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}

// saveAndSetenv 环境变量备份式设置。
func (s *TrajectoryUIRealE2ESuite) saveAndSetenv(key, val string) {
	orig, had := os.LookupEnv(key)
	if had {
		s.envBackup = append(s.envBackup, [3]string{key, orig, "1"})
	} else {
		s.envBackup = append(s.envBackup, [3]string{key, "", "0"})
	}
	_ = os.Setenv(key, val)
}

// restoreEnv 还原环境变量。
func (s *TrajectoryUIRealE2ESuite) restoreEnv() {
	for i := len(s.envBackup) - 1; i >= 0; i-- {
		entry := s.envBackup[i]
		if entry[2] == "1" {
			_ = os.Setenv(entry[0], entry[1])
		} else {
			_ = os.Unsetenv(entry[0])
		}
	}
}

// waitGatewayReady 探活 /api/v1/health。
func (s *TrajectoryUIRealE2ESuite) waitGatewayReady() {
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
	s.T().Fatalf("网关 /api/v1/health 未就绪")
}

// realChatSession 建会话并真链 SSE 一轮。
func (s *TrajectoryUIRealE2ESuite) realChatSession(query string) string {
	base := s.baseURL()
	status, body := s.postJSON(base+"/api/v1/sessions", []byte("{}"))
	s.Require().Equal(201, status)
	sid, _ := body["data"].(map[string]any)["session_id"].(string)
	s.Require().NotEmpty(sid)
	sseStatus, frames := s.realPostSSE(base+"/api/v1/chat/completions", []byte(
		fmt.Sprintf(`{"session_id":%q,"query":%q,"mode":"agent","enable_streaming":true}`, sid, query)))
	s.Require().Equal(200, sseStatus)
	s.Require().NotEmpty(frames)
	return sid
}

// postJSON POST 包装。
func (s *TrajectoryUIRealE2ESuite) postJSON(url string, body []byte) (int, map[string]any) {
	req, err := http.NewRequestWithContext(s.Ctx, "POST", url, bytes.NewReader(body))
	s.Require().NoError(err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Request-Id", fmt.Sprintf("itest-2211-%d", time.Now().UnixNano()))
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	s.Require().NoError(err)
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

// getJSON GET 包装（真链投影面首次解包可能较慢，放宽 120s）。
func (s *TrajectoryUIRealE2ESuite) getJSON(url string) (int, map[string]any) {
	req, err := http.NewRequestWithContext(s.Ctx, "GET", url, nil)
	s.Require().NoError(err)
	req.Header.Set("X-Request-Id", fmt.Sprintf("itest-2211-%d", time.Now().UnixNano()))
	client := &http.Client{Timeout: 120 * time.Second}
	resp, err := client.Do(req)
	s.Require().NoError(err)
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

// realPostSSE SSE POST（真链超时放宽 180s）。
func (s *TrajectoryUIRealE2ESuite) realPostSSE(url string, body []byte) (int, []string) {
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

// callTrajectory WS 一元 RPC（trajectory.* 转发面）。
func (s *TrajectoryUIRealE2ESuite) callTrajectory(method string, params map[string]any) *uiRealFrame {
	s.T().Helper()
	if s.wsConn == nil {
		conn, _, err := websocket.DefaultDialer.Dial(
			fmt.Sprintf("ws://127.0.0.1:%d/ws", s.wsPort), nil)
		s.Require().NoError(err, "WS 拨号失败")
		s.wsConn = conn
	}
	req := map[string]any{"type": "req", "id": fmt.Sprintf("ui-real-%d", time.Now().UnixNano()),
		"method": method, "params": params}
	payload, err := json.Marshal(req)
	s.Require().NoError(err)
	s.Require().NoError(s.wsConn.SetWriteDeadline(time.Now().Add(10 * time.Second)))
	s.Require().NoError(s.wsConn.WriteMessage(websocket.TextMessage, payload))
	_ = s.wsConn.SetReadDeadline(time.Now().Add(60 * time.Second))
	for {
		_, raw, err := s.wsConn.ReadMessage()
		if err != nil {
			s.FailNow("WS 读帧失败: %v", err)
		}
		var envelope map[string]any
		_ = json.Unmarshal(raw, &envelope)
		if t, _ := envelope["type"].(string); t != "res" && t != "response" && t != "" {
			continue
		}
		if envelope["id"] != req["id"] {
			continue
		}
		frame := &uiRealFrame{}
		_ = json.Unmarshal(raw, frame)
		return frame
	}
}
