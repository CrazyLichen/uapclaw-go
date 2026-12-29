//go:build integration && llm

package ttse_itest

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/ttse"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

type TTSERailRealServiceSuite struct {
	isuite.BaseIntegrationSuite
	binPath      string
	dataDir      string
	workspaceDir string
	configPath   string
	diagLogPath  string
	wsPort       int
	stopApp      func()
	seedFact     string
	seedTip      string
}

func TestTTSERailRealService(t *testing.T) {
	if strings.TrimSpace(os.Getenv("LLM_API_KEY")) == "" {
		t.Skip("LLM_API_KEY 未设置：跳过真实 uapclaw 服务 + 真实 LLM TTSE 端到端用例")
	}
	suite.Run(t, new(TTSERailRealServiceSuite))
}

func (s *TTSERailRealServiceSuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()
	s.dataDir = s.T().TempDir()
	s.workspaceDir = filepath.Join(s.dataDir, "workspace")
	require.NoError(s.T(), os.MkdirAll(s.workspaceDir, 0o755))
	s.binPath = s.buildUapclaw()
	s.seedBank()
	s.writeConfig()
	s.startApp()
}

func (s *TTSERailRealServiceSuite) TearDownSuite() {
	if s.stopApp != nil {
		s.stopApp()
		s.stopApp = nil
	}
	s.BaseIntegrationSuite.TearDownSuite()
}

func (s *TTSERailRealServiceSuite) repoRoot() string {
	out, err := exec.Command("go", "env", "GOMOD").Output()
	require.NoError(s.T(), err, "定位仓库根失败")
	return filepath.Dir(strings.TrimSpace(string(out)))
}

func (s *TTSERailRealServiceSuite) buildUapclaw() string {
	if bin := strings.TrimSpace(os.Getenv("UAPCLAW_E2E_BIN")); bin != "" {
		return bin
	}
	binPath := filepath.Join(s.T().TempDir(), "uapclaw")
	build := func(ldflags string) error {
		cmd := exec.Command("go", "build", "-o", binPath, "./cmd/uapclaw/")
		cmd.Dir = s.repoRoot()
		if ldflags != "" {
			cmd.Env = append(os.Environ(),
				"CGO_ENABLED=1",
				"CGO_LDFLAGS_ALLOW=.*",
				"CGO_LDFLAGS="+ldflags,
			)
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			s.T().Logf("go build 失败（ldflags=%q）: %v\n%s", ldflags, err, out)
		}
		return err
	}
	if err := build(""); err != nil {
		require.NoError(s.T(), build("-lfreetype -lz -ljbig2dec -lopenjp2 -lgumbo -ljpeg -lharfbuzz -lmujs -lm"),
			"构建真实 uapclaw 二进制失败")
	}
	return binPath
}

func (s *TTSERailRealServiceSuite) seedBank() {
	ttse.ResetSharedStoresForTest()
	s.T().Cleanup(ttse.ResetSharedStoresForTest)
	s.seedFact = "TTSE_E2E_FACT alpha-widget-ok 预置事实"
	s.seedTip = "When alpha-widget-ok appears: use bash to inspect files"
	cfg := ttse.NewTTSEConfig()
	cfg.StorePath = filepath.Join(s.workspaceDir, ".ttse", "work", "bank.json")
	store := ttse.NewTTSERecordStore(cfg)
	require.True(s.T(), store.AddFact(s.seedFact), "预置 FACT 失败")
	require.True(s.T(), store.AddTip(s.seedTip), "预置 TIP 失败")
	store.Save()
	_, err := os.Stat(cfg.StorePath)
	require.NoError(s.T(), err, "隔离 bank.json 应生成")
}

func (s *TTSERailRealServiceSuite) writeConfig() {
	configYaml := fmt.Sprintf(`models:
  defaults:
    - model_id: "ttse_real_e2e"
      name: "ttse-real-model"
      model_client_config:
        client_id: "ttse-real-llm-model"
        client_provider: "OpenAI"
        model_name: "${LLM_MODEL_NAME:-deepseek-v4.1-flash}"
        api_key: "${LLM_API_KEY}"
        api_base: "${LLM_API_BASE:-https://ark.cn-beijing.volces.com/api/coding/v3}"
        timeout: 180
        max_retries: 2
        verify_ssl: true
      model_config_obj:
        model: "${LLM_MODEL_NAME:-deepseek-v4.1-flash}"
      is_default: true
react:
  workspace_dir: %s
  ttse:
    enabled: true
    evolve_enabled: true
    inject_enabled: true
    dream_enabled: false
trajectory_ui:
  enabled: true
  diagnosis_enabled: true
health_check:
  every: 3600
  target: web
`, filepath.ToSlash(s.workspaceDir))
	cfgDir := filepath.Join(s.dataDir, "config")
	require.NoError(s.T(), os.MkdirAll(cfgDir, 0o755))
	s.configPath = filepath.Join(cfgDir, "config.yaml")
	require.NoError(s.T(), os.WriteFile(s.configPath, []byte(configYaml), 0o600))
	s.diagLogPath = filepath.Join(s.dataDir, "app.log")
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().(*net.TCPAddr)
	_ = ln.Close()
	return addr.Port
}

func (s *TTSERailRealServiceSuite) startApp() {
	s.wsPort = freePort(s.T())
	cmd := exec.Command(s.binPath, "app",
		"--host", "127.0.0.1",
		"--port", strconv.Itoa(s.wsPort),
		"--no-browser")
	cmd.Dir = s.repoRoot()
	cmd.Env = append(os.Environ(),
		"UAPCLAW_DATA_DIR="+s.dataDir,
		"UAPCLAW_CONFIG_YAML="+s.configPath,
		"UAPCLAW_NO_BROWSER=1",
	)
	diag, err := os.Create(s.diagLogPath)
	require.NoError(s.T(), err)
	cmd.Stdout = diag
	cmd.Stderr = diag
	require.NoError(s.T(), cmd.Start(), "拉起真实 uapclaw app 失败")
	s.T().Logf("uapclaw app pid=%d port=%d log=%s", cmd.Process.Pid, s.wsPort, s.diagLogPath)
	s.stopApp = func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		_ = diag.Close()
	}
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		conn, dialErr := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", s.wsPort), time.Second)
		if dialErr == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	s.T().Fatalf("真实 uapclaw app 60s 内未监听端口 %d（日志 %s）", s.wsPort, s.diagLogPath)
}

type ttseRealWSClient struct {
	t      *testing.T
	conn   *websocket.Conn
	frames []map[string]any
	seq    int
}

func (s *TTSERailRealServiceSuite) dialWS() *ttseRealWSClient {
	wsURL := fmt.Sprintf("ws://127.0.0.1:%d/ws", s.wsPort)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	require.NoError(s.T(), err, "WS 连接失败")
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, data, readErr := conn.ReadMessage()
		if readErr != nil {
			break
		}
		if strings.Contains(string(data), "connection.ack") {
			return &ttseRealWSClient{t: s.T(), conn: conn}
		}
	}
	_ = conn.Close()
	s.T().Fatal("15s 内未收到 connection.ack")
	return nil
}

func (c *ttseRealWSClient) close() {
	if c != nil && c.conn != nil {
		_ = c.conn.Close()
	}
}

func (c *ttseRealWSClient) call(method, sessionID string, params map[string]any, timeout time.Duration) map[string]any {
	c.t.Helper()
	if params == nil {
		params = map[string]any{}
	}
	params["session_id"] = sessionID
	c.seq++
	reqID := fmt.Sprintf("ttse-real-%d", c.seq)
	frame := map[string]any{"type": "req", "id": reqID, "method": method, "params": params}
	data, err := json.Marshal(frame)
	require.NoError(c.t, err)
	require.NoError(c.t, c.conn.WriteMessage(websocket.TextMessage, data))
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		_ = c.conn.SetReadDeadline(deadline)
		_, raw, readErr := c.conn.ReadMessage()
		require.NoError(c.t, readErr, "读 WS 帧失败 method=%s", method)
		var resp map[string]any
		require.NoError(c.t, json.Unmarshal(raw, &resp))
		c.frames = append(c.frames, resp)
		if resp["type"] == "res" && resp["id"] == reqID {
			require.Equal(c.t, true, resp["ok"], "%s 应成功: %v", method, resp)
			payload, _ := resp["payload"].(map[string]any)
			return payload
		}
	}
	c.t.Fatalf("等待 req %s 的 res 帧超时", reqID)
	return nil
}

func (c *ttseRealWSClient) createSession(title string) string {
	c.t.Helper()
	payload := c.call("session.create", "", map[string]any{
		"title":        title,
		"create_token": fmt.Sprintf("%s-%d", title, time.Now().UnixNano()),
	}, 60*time.Second)
	sessionID, _ := payload["session_id"].(string)
	require.NotEmpty(c.t, sessionID, "session.create 应返回 session_id: %v", payload)
	return sessionID
}

func (c *ttseRealWSClient) sendChat(sessionID, query string) {
	c.t.Helper()
	from := len(c.frames)
	c.call("chat.send", sessionID, map[string]any{"query": query}, 240*time.Second)
	c.waitProcessingDone(sessionID, from, 300*time.Second)
}

// waitProcessingDone 等待本会话的 chat.processing_status is_processing=false 事件。
// chat.send 的 res 是即时 ack（web_connect handlerBeforeCallbackMethods），
// 真正的轮次事件在其后推进；与 context_evolve 真实服务套件同款等待方式。
func (c *ttseRealWSClient) waitProcessingDone(sessionID string, fromFrame int, timeout time.Duration) {
	c.t.Helper()
	checkFrame := func(frame map[string]any) bool {
		if frame["type"] != "event" || frame["event"] != "chat.processing_status" {
			return false
		}
		payload, _ := frame["payload"].(map[string]any)
		if payload == nil {
			return false
		}
		if sid, _ := payload["session_id"].(string); sid != "" && sid != sessionID {
			return false
		}
		isProc, _ := payload["is_processing"].(bool)
		if isProc {
			return false
		}
		complete, hasComplete := payload["is_complete"].(bool)
		return !hasComplete || complete
	}
	for i := fromFrame; i < len(c.frames); i++ {
		if checkFrame(c.frames[i]) {
			return
		}
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		_ = c.conn.SetReadDeadline(deadline)
		_, raw, err := c.conn.ReadMessage()
		require.NoError(c.t, err, "等待 chat.processing_status 读帧失败 session=%s", sessionID)
		var frame map[string]any
		require.NoError(c.t, json.Unmarshal(raw, &frame))
		c.frames = append(c.frames, frame)
		if checkFrame(frame) {
			return
		}
	}
	c.t.Fatalf("%s 内未收到 chat.processing_status is_processing=false（%s）；frames=%d", timeout, sessionID, len(c.frames))
}

func collectToolEvents(frames []map[string]any, calls *[]map[string]any, results *[]map[string]any) {
	for _, frame := range frames {
		eventName, _ := frame["event"].(string)
		payload, _ := frame["payload"].(map[string]any)
		if eventName == "" && payload != nil {
			eventName, _ = payload["event_type"].(string)
		}
		if eventName == "" {
			eventName, _ = frame["event_type"].(string)
		}
		if payload == nil {
			payload = frame
		}
		switch eventName {
		case "chat.tool_call":
			if tc, ok := payload["tool_call"].(map[string]any); ok && tc != nil {
				*calls = append(*calls, tc)
			} else {
				*calls = append(*calls, payload)
			}
		case "chat.tool_result":
			if tr, ok := payload["tool_result"].(map[string]any); ok && tr != nil {
				*results = append(*results, tr)
			} else {
				*results = append(*results, payload)
			}
		}
	}
}

func (s *TTSERailRealServiceSuite) readAppLog() string {
	raw, err := os.ReadFile(s.diagLogPath)
	if err != nil {
		return ""
	}
	return string(raw)
}

// TestA_真实服务咨询工具链 拉起真实服务 + 真实 LLM 调用 ttse_consult 并断言成功返回种子经验。
func (s *TTSERailRealServiceSuite) TestA_真实服务咨询工具链() {
	client := s.dialWS()
	defer client.close()
	sid := client.createSession("ttse_real_consult")
	query := `请先调用工具 ttse_consult，参数 category 设为 "all"，query 设为 "alpha-widget-ok"，` +
		`然后把查询结果里出现的 FACT 原文包含 "TTSE_E2E_FACT" 的那一行直接回复给我。`
	var toolResults []map[string]any
	sawCall := false
	for attempt := 1; attempt <= 2; attempt++ {
		client.sendChat(sid, query)
		var calls []map[string]any
		toolResults = nil
		collectToolEvents(client.frames, &calls, &toolResults)
		for _, call := range calls {
			name, _ := call["name"].(string)
			if strings.EqualFold(strings.TrimSpace(name), ttse.TTSEConsultToolName) {
				sawCall = true
			}
		}
		if sawCall {
			break
		}
		s.T().Logf("第 %d 轮真实模型未调用 ttse_consult，重试", attempt)
	}
	require.True(s.T(), sawCall, "真实 LLM 应调用 ttse_consult 工具；日志=%s", s.readAppLog())
	require.NotEmpty(s.T(), toolResults, "应产生 ttse_consult tool_result 帧")
	found := false
	for _, res := range toolResults {
		name, _ := res["tool_name"].(string)
		if !strings.EqualFold(strings.TrimSpace(name), ttse.TTSEConsultToolName) {
			continue
		}
		require.Equal(s.T(), true, res["success"], "ttse_consult 纯文本结果 success 必须为 true: %v", res)
		result, _ := res["result"].(string)
		if strings.Contains(result, s.seedFact) {
			found = true
		}
	}
	require.True(s.T(), found, "ttse_consult 结果应包含预置 FACT: results=%v", toolResults)
	fmt.Printf("[ttse-e2e] consult 工具链 PASS sid=%s\n", sid)
}

// TestB_真实服务写路径与目录产物 真实 LLM 完成 >=5 次工具调用后触发 rail 写路径并落 catalog。
func (s *TTSERailRealServiceSuite) TestB_真实服务写路径与目录产物() {
	client := s.dialWS()
	defer client.close()
	sid := client.createSession("ttse_real_write")
	query := `请依次调用 bash 工具 6 次，每次只执行一条命令：` +
		`echo ttse-step-1、echo ttse-step-2、echo ttse-step-3、echo ttse-step-4、echo ttse-step-5、echo ttse-step-6，` +
		`一次工具调用只执行一条，不要合并；然后基于输出用一句话总结。`
	client.sendChat(sid, query)
	require.NotEmpty(s.T(), client.frames, "应收到真实流式响应帧")

	catalogPath := filepath.Join(s.workspaceDir, ".ttse", "work", "CATALOG.md")
	indexPath := filepath.Join(s.workspaceDir, ".ttse", "work", "index.json")
	deadline := time.Now().Add(150 * time.Second)
	var lastLog string
	for time.Now().Before(deadline) {
		if _, err := os.Stat(catalogPath); err == nil {
			break
		}
		lastLog = s.readAppLog()
		if strings.Contains(lastLog, "[TTSERail] induce() done") || strings.Contains(lastLog, "induce() done") {
			// 再等目录投影落盘。
			time.Sleep(500 * time.Millisecond)
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	_, err := os.Stat(catalogPath)
	require.NoError(s.T(), err, "真实服务写路径应生成 CATALOG.md；app log=%s", s.readAppLog())
	rawIndex, err := os.ReadFile(indexPath)
	require.NoError(s.T(), err, "真实服务写路径应生成 index.json")
	var index map[string]any
	require.NoError(s.T(), json.Unmarshal(rawIndex, &index), "index.json 应为合法 JSON")
	logText := s.readAppLog()
	for _, line := range strings.Split(logText, "\n") {
		if strings.Contains(line, "detect tool_calls gate") ||
			strings.Contains(line, "induce() done") || strings.Contains(line, "induced new rule") ||
			strings.Contains(line, "run_evolution started") {
			s.T().Logf("TTSE-TRACE %s", line)
		}
	}
	require.Contains(s.T(), logText, "[TTSERail]", "app log 应包含 TTSERail 装配/执行日志")
	require.Contains(s.T(), logText, "[TTSERail] induce() done", "真实写路径应执行到 induce() done")
	require.NotContains(s.T(), logText, "panic:", "app log 不应出现 panic")
	fmt.Printf("[ttse-e2e] 写路径/目录投影 PASS sid=%s catalog=%s\n", sid, catalogPath)
}
