//go:build integration

package context_evolve_test

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// RealServiceContextEvolveSuite 24.4 Metis 真实服务 WS 端到端套件。
// 复用 personal_context 真服务用例的编译/启动/WS 驱动方式。
type RealServiceContextEvolveSuite struct {
	isuite.BaseIntegrationSuite
	binPath  string
	dataDir  string
	wsPort   int
	stopApp  func() *exec.Cmd
	diagPath string
	conn     *websocket.Conn
	frames   []map[string]any
	metisDir string
}

func TestRealServiceContextEvolveSuite(t *testing.T) {
	suite.Run(t, new(RealServiceContextEvolveSuite))
}

func (s *RealServiceContextEvolveSuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()
}

func (s *RealServiceContextEvolveSuite) TearDownSuite() {
	s.stopAndClose()
	s.BaseIntegrationSuite.TearDownSuite()
}

func (s *RealServiceContextEvolveSuite) stopAndClose() {
	if s.conn != nil {
		_ = s.conn.Close()
		s.conn = nil
	}
	if s.stopApp != nil {
		if cmd := s.stopApp(); cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
		s.stopApp = nil
	}
	s.frames = nil
}

func (s *RealServiceContextEvolveSuite) buildUapclaw() {
	if bin := os.Getenv("UAPCLAW_E2E_BIN"); bin != "" {
		s.binPath = bin
		return
	}
	build := func(ldflags string) error {
		cmd := exec.Command("go", "build", "-o", s.binPath, "./cmd/uapclaw/")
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
		s.Require().NoError(build("-lfreetype -lz -ljbig2dec -lopenjp2 -lgumbo -ljpeg -lharfbuzz -lmujs -lm"),
			"构建 uapclaw 失败（裸构建与补库重试均失败）")
	}
}

func (s *RealServiceContextEvolveSuite) repoRoot() string {
	out, err := exec.Command("go", "env", "GOMOD").Output()
	s.Require().NoError(err, "定位仓库根失败")
	return filepath.Dir(strings.TrimSpace(string(out)))
}

func (s *RealServiceContextEvolveSuite) writeConfigWithEnvPlaceholders() {
	persistDir := filepath.ToSlash(s.metisDir)
	configYaml := fmt.Sprintf(`models:
  defaults:
    - model_id: "mdl_real"
      name: "real-model"
      model_client_config:
        client_id: "metis-real-llm-model"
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
health_check:
  every: 3600
  target: web
react:
  evolution:
    metis:
      enabled: true
      persist_dir: %q
      threshold: 3
      inject_memories: true
      auto_evolve: true
      user_id: "metis_real_e2e"
      async_evolution: true
`, persistDir)
	cfgDir := filepath.Join(s.dataDir, "config")
	s.Require().NoError(os.MkdirAll(cfgDir, 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(configYaml), 0o600))
}

// seedMetisSnapshot 预置最小 v2 快照（一条 environment tip），供检索日志与演进状态校验。
func (s *RealServiceContextEvolveSuite) seedMetisSnapshot() {
	s.T().Helper()
	seed := map[string]any{
		"version": 2,
		"tips": []map[string]any{{
			"id":              "seed_tip",
			"category":        "environment",
			"content":         "Seed tip for Metis real-service E2E retrieval.",
			"source_task_ids": []string{"seed-task"},
			"is_invalidated":  false,
		}},
		"tools":          []any{},
		"recent_queries": []string{},
	}
	raw, err := json.Marshal(seed)
	s.Require().NoError(err)
	s.Require().NoError(os.WriteFile(filepath.Join(s.metisDir, "metis_real_e2e.json"), raw, 0o644))
}

func (s *RealServiceContextEvolveSuite) startAppProcess() {
	s.wsPort = freePort(s.T())
	cmd := exec.Command(s.binPath, "app",
		"--host", "127.0.0.1",
		"--port", fmt.Sprintf("%d", s.wsPort),
		"--no-browser")
	cmd.Dir = s.repoRoot()
	cmd.Env = append(os.Environ(),
		"UAPCLAW_DATA_DIR="+s.dataDir,
		"UAPCLAW_CONFIG_YAML="+filepath.Join(s.dataDir, "config", "config.yaml"),
		"UAPCLAW_NO_BROWSER=1",
	)
	s.diagPath = filepath.Join(s.T().TempDir(), "uapclaw-app-stderr.log")
	diag, _ := os.Create(s.diagPath)
	if diag != nil {
		cmd.Stdout = diag
		cmd.Stderr = diag
	}
	s.Require().NoError(cmd.Start(), "拉起 uapclaw app 失败")
	s.T().Logf("uapclaw app pid=%d port=%d diag=%s", cmd.Process.Pid, s.wsPort, s.diagPath)
	s.stopApp = func() *exec.Cmd { return cmd }
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", s.wsPort), time.Second)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	s.T().Fatalf("uapclaw app 60s 内未监听端口 %d（日志 %s）", s.wsPort, s.diagPath)
}

func (s *RealServiceContextEvolveSuite) dialWS() {
	wsURL := fmt.Sprintf("ws://127.0.0.1:%d/ws", s.wsPort)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	s.Require().NoError(err, "WS 连接失败")
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, data, readErr := conn.ReadMessage()
		if readErr != nil {
			break
		}
		if strings.Contains(string(data), "connection.ack") {
			s.conn = conn
			return
		}
	}
	s.T().Fatal("15s 内未收到 connection.ack")
}

func (s *RealServiceContextEvolveSuite) sendReq(reqID, method, sessionID string, params map[string]any) {
	if params == nil {
		params = map[string]any{}
	}
	params["session_id"] = sessionID
	frame := map[string]any{"type": "req", "id": reqID, "method": method, "params": params}
	data, err := json.Marshal(frame)
	s.Require().NoError(err)
	s.Require().NoError(s.conn.WriteMessage(websocket.TextMessage, data))
}

func (s *RealServiceContextEvolveSuite) readFrame(wait time.Duration) map[string]any {
	_ = s.conn.SetReadDeadline(time.Now().Add(wait))
	_, data, err := s.conn.ReadMessage()
	s.Require().NoError(err, "读 WS 帧失败")
	var frame map[string]any
	s.Require().NoError(json.Unmarshal(data, &frame))
	s.frames = append(s.frames, frame)
	return frame
}

func (s *RealServiceContextEvolveSuite) awaitRes(reqID string, wait time.Duration) map[string]any {
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		frame := s.readFrame(remaining)
		if frame["type"] == "res" && frame["id"] == reqID {
			return frame
		}
	}
	s.T().Fatalf("等待 req %s 的 res 帧超时（已收 %d 帧）", reqID, len(s.frames))
	return nil
}

func (s *RealServiceContextEvolveSuite) call(method, sessionID string, params map[string]any) map[string]any {
	s.T().Helper()
	reqID := fmt.Sprintf("req-%s-%d", strings.ReplaceAll(method, ".", "_"), len(s.frames))
	s.sendReq(reqID, method, sessionID, params)
	res := s.awaitRes(reqID, 60*time.Second)
	s.Require().Equal(true, res["ok"], "%s 应成功: %v", method, res)
	payload, _ := res["payload"].(map[string]any)
	return payload
}

// createSession 通过 session.create 建会话（获取持久化元数据，供 chat.send 与 waitIdle 使用）。
func (s *RealServiceContextEvolveSuite) createSession(title string) string {
	s.T().Helper()
	reqID := fmt.Sprintf("create-%d", len(s.frames))
	s.sendReq(reqID, "session.create", "", map[string]any{
		"title": title, "create_token": fmt.Sprintf("metis-e2e-%d", time.Now().UnixNano()),
	})
	res := s.awaitRes(reqID, 60*time.Second)
	s.Require().Equal(true, res["ok"], "session.create 应成功: %v", res)
	payload, _ := res["payload"].(map[string]any)
	sessionID, _ := payload["session_id"].(string)
	s.Require().NotEmpty(sessionID, "session.create 应返回 session_id: %v", payload)
	return sessionID
}

func (s *RealServiceContextEvolveSuite) waitIdle(sessionID string, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	idleStreak := 0
	for time.Now().Before(deadline) && idleStreak < 2 {
		meta := s.call("session.get_metadata", sessionID, nil)
		if proc, _ := meta["is_processing"].(bool); !proc {
			idleStreak++
		} else {
			idleStreak = 0
		}
		time.Sleep(300 * time.Millisecond)
	}
}

func (s *RealServiceContextEvolveSuite) sendChat(sessionID, query string) {
	s.T().Helper()
	reqID := fmt.Sprintf("chat-%d", len(s.frames))
	s.sendReq(reqID, "chat.send", sessionID, map[string]any{"query": query})
	res := s.awaitRes(reqID, 180*time.Second)
	s.Require().Equal(true, res["ok"], "chat.send 应受理: %v", res)
	s.waitIdle(sessionID, 180*time.Second)
}

func (s *RealServiceContextEvolveSuite) readDiagLog() string {
	raw, err := os.ReadFile(s.diagPath)
	if err != nil {
		return ""
	}
	return string(raw)
}

// TestRealLLM_ConcurrentSessions 多会话并发真实服务 + 真实 LLM 全流程验证。
// 同一进程级共享 Metis rail 下并发多 WS 会话：首轮写快照、次轮并发检索注入、
// 后台演进串行提交，核对所有 query 均恰好落入快照且无串位/失败日志。
func (s *RealServiceContextEvolveSuite) TestRealLLM_ConcurrentSessions() {
	if os.Getenv("OPENUAPCLAW_TEST_REAL_SERVICE") != "1" {
		s.T().Skip("OPENUAPCLAW_TEST_REAL_SERVICE 未设置，跳过真 LLM 真实服务 E2E")
	}
	if strings.TrimSpace(os.Getenv("LLM_API_KEY")) == "" {
		s.T().Skip("LLM_API_KEY 未设置，跳过真 LLM 真实服务 E2E")
	}
	const sessions = 3
	suiteT := s.T()
	s.stopAndClose()
	s.dataDir = suiteT.TempDir()
	s.metisDir = suiteT.TempDir()
	s.binPath = filepath.Join(suiteT.TempDir(), "uapclaw")
	s.buildUapclaw()
	s.writeConfigWithEnvPlaceholders()
	s.seedMetisSnapshot()
	s.startAppProcess()

	clients := make([]*realWSClient, sessions)
	sessionIDs := make([]string, sessions)
	for i := 0; i < sessions; i++ {
		clients[i] = dialRealWS(suiteT, s.wsPort)
		defer clients[i].close()
	}

	runConcurrent := func(queries []string) {
		var wg sync.WaitGroup
		for i := 0; i < sessions; i++ {
			wg.Add(1)
			go func(idx int, query string) {
				defer wg.Done()
				if sessionIDs[idx] == "" {
					sessionIDs[idx] = clients[idx].createSession(fmt.Sprintf("metis_concurrent_%d", idx))
				}
				clients[idx].sendChat(sessionIDs[idx], query)
			}(i, queries[i])
		}
		wg.Wait()
	}

	alphaQueries := make([]string, sessions)
	betaQueries := make([]string, sessions)
	for i := 0; i < sessions; i++ {
		alphaQueries[i] = fmt.Sprintf("Reply with the single word alpha%d.", i)
		betaQueries[i] = fmt.Sprintf("Reply with the single word beta%d.", i)
	}
	// 首轮并发（建会话 + 对话），第二轮并发命中检索+并发后台演进。
	runConcurrent(alphaQueries)
	runConcurrent(betaQueries)

	allQueries := append(append([]string{}, alphaQueries...), betaQueries...)
	snapshotPath := filepath.Join(s.metisDir, "metis_real_e2e.json")
	var snapshot map[string]any
	deadline := time.Now().Add(240 * time.Second)
	for time.Now().Before(deadline) && snapshot == nil {
		raw, err := os.ReadFile(snapshotPath)
		var candidate map[string]any
		if err == nil && json.Unmarshal(raw, &candidate) == nil {
			recent, _ := candidate["recent_queries"].([]any)
			joined := make([]string, 0, len(recent))
			for _, q := range recent {
				if text, ok := q.(string); ok {
					joined = append(joined, text)
				}
			}
			text := strings.Join(joined, "\n")
			allPresent := true
			for _, query := range allQueries {
				if !strings.Contains(text, query) {
					allPresent = false
					break
				}
			}
			if allPresent {
				snapshot = candidate
			}
		}
		if snapshot == nil {
			time.Sleep(500 * time.Millisecond)
		}
	}
	if snapshot == nil {
		rawSnap, _ := os.ReadFile(snapshotPath)
		diag := s.readDiagLog()
		if len(diag) > 6000 {
			diag = diag[len(diag)-6000:]
		}
		suiteT.Logf("并发快照未完整落盘 path=%s raw=%s", snapshotPath, string(rawSnap))
		suiteT.Logf("uapclaw diag tail:\n%s", diag)
	}
	require.NotNil(suiteT, snapshot, "并发会话快照 240s 内应落盘并包含全部 query: %s", snapshotPath)
	s.Equal(float64(2), snapshot["version"])
	s.IsType([]any{}, snapshot["tips"])
	s.IsType([]any{}, snapshot["tools"])
	recent, _ := snapshot["recent_queries"].([]any)
	recentStrings := make([]string, 0, len(recent))
	for _, q := range recent {
		if text, ok := q.(string); ok {
			recentStrings = append(recentStrings, text)
		}
	}
	for _, query := range allQueries {
		matched := 0
		for _, text := range recentStrings {
			if strings.Contains(text, query) {
				matched++
			}
		}
		require.Equal(suiteT, 1, matched, "query %q 应恰好提交一次，实际 %d 次（recent=%v）", query, matched, recentStrings)
	}

	// 检索日志按次出现（每轮每次对话至少一次检索）且 scope 正确。
	waitLogCount := func(needle string, min int, timeout time.Duration) string {
		logDeadline := time.Now().Add(timeout)
		logText := s.readDiagLog()
		for time.Now().Before(logDeadline) && strings.Count(logText, needle) < min {
			time.Sleep(300 * time.Millisecond)
			logText = s.readDiagLog()
		}
		return logText
	}
	logText := waitLogCount("[MetisQueryService]", 2*sessions, 30*time.Second)
	require.GreaterOrEqual(suiteT, strings.Count(logText, "[MetisQueryService]"), 2*sessions)
	require.GreaterOrEqual(suiteT, strings.Count(logText, "scope=metis_real_e2e"), 2*sessions)
	logText = waitLogCount("context evolve evolution done", 2*sessions, 30*time.Second)
	require.GreaterOrEqual(suiteT, strings.Count(logText, "context evolve evolution done"), 2*sessions)
	for _, bad := range []string{
		"Background evolution execution failed",
		"duplicate context-evolve writer",
		"scope window drain failed",
		"context evolve retrieval failed",
		"multiple active trajectory captures match scope",
	} {
		var hits []string
		for _, line := range strings.Split(logText, "\n") {
			if strings.Contains(line, bad) {
				hits = append(hits, line)
			}
		}
		if len(hits) > 0 {
			allLines := strings.Split(logText, "\n")
			for i, line := range allLines {
				if strings.Contains(line, bad) {
					start := i - 6
					if start < 0 {
						start = 0
					}
					end := i + 4
					if end > len(allLines) {
						end = len(allLines)
					}
					suiteT.Logf("首次命中 %q 的上下文:\n%s", bad, strings.Join(allLines[start:end], "\n"))
					break
				}
			}
		}
		require.Empty(suiteT, hits, "并发演进日志不应包含失败标记 %q", bad)
	}
}

// realWSClient 独立 WS 客户端（并发多会话用例每会话一连接，独立收帧）。
type realWSClient struct {
	t      *testing.T
	conn   *websocket.Conn
	frames []map[string]any
	id     int64
	seq    int
}

var realWSClientSeq atomic.Int64

func dialRealWS(t *testing.T, port int) *realWSClient {
	t.Helper()
	wsURL := fmt.Sprintf("ws://127.0.0.1:%d/ws", port)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	require.NoError(t, err, "WS 连接失败")
	c := &realWSClient{t: t, conn: conn, id: realWSClientSeq.Add(1)}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, data, readErr := conn.ReadMessage()
		if readErr != nil {
			break
		}
		if strings.Contains(string(data), "connection.ack") {
			return c
		}
	}
	t.Fatal("15s 内未收到 connection.ack")
	return nil
}

func (c *realWSClient) close() {
	if c.conn != nil {
		_ = c.conn.Close()
		c.conn = nil
	}
}

func (c *realWSClient) call(method, sessionID string, params map[string]any) map[string]any {
	c.t.Helper()
	if params == nil {
		params = map[string]any{}
	}
	params["session_id"] = sessionID
	c.seq++
	reqID := fmt.Sprintf("conc-%d-%s-%d", c.id, strings.ReplaceAll(method, ".", "_"), c.seq)
	frame := map[string]any{"type": "req", "id": reqID, "method": method, "params": params}
	data, err := json.Marshal(frame)
	require.NoError(c.t, err)
	require.NoError(c.t, c.conn.WriteMessage(websocket.TextMessage, data))
	deadline := time.Now().Add(180 * time.Second)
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

func (c *realWSClient) createSession(title string) string {
	c.t.Helper()
	payload := c.call("session.create", "", map[string]any{
		"title": title, "create_token": fmt.Sprintf("%s-%d", title, time.Now().UnixNano()),
	})
	sessionID, _ := payload["session_id"].(string)
	require.NotEmpty(c.t, sessionID, "session.create 应返回 session_id: %v", payload)
	return sessionID
}

// waitProcessingDone 等待本会话的 chat.processing_status is_processing=false 事件。
// 轮询 session.get_metadata 可能在任务尚未启动时先看到 false 提前返回，事件流更可靠。
func (c *realWSClient) waitProcessingDone(sessionID string, fromFrame int, timeout time.Duration) {
	c.t.Helper()
	checkFrame := func(frame map[string]any) bool {
		if frame["type"] != "event" || frame["event"] != "chat.processing_status" {
			return false
		}
		payload, _ := frame["payload"].(map[string]any)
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
	c.t.Fatalf("%s 内未收到 chat.processing_status is_processing=false（%s）", timeout, sessionID)
}

func (c *realWSClient) sendChat(sessionID, query string) {
	c.t.Helper()
	from := len(c.frames)
	c.call("chat.send", sessionID, map[string]any{"query": query})
	c.waitProcessingDone(sessionID, from, 180*time.Second)
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("取空闲端口失败: %v", err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}

func (s *RealServiceContextEvolveSuite) TestRealLLM_RunMetisRail() {
	if os.Getenv("OPENUAPCLAW_TEST_REAL_SERVICE") != "1" {
		s.T().Skip("OPENUAPCLAW_TEST_REAL_SERVICE 未设置，跳过真 LLM 真实服务 E2E")
	}
	if strings.TrimSpace(os.Getenv("LLM_API_KEY")) == "" {
		s.T().Skip("LLM_API_KEY 未设置，跳过真 LLM 真实服务 E2E")
	}
	s.stopAndClose()
	s.dataDir = s.T().TempDir()
	s.metisDir = s.T().TempDir()
	s.binPath = filepath.Join(s.T().TempDir(), "uapclaw")
	s.buildUapclaw()
	s.writeConfigWithEnvPlaceholders()
	// 预置一条 seed tip 到快照：保证第二轮检索存在候选，ManagerSelect 走真实路径并产生检索日志
	s.seedMetisSnapshot()
	s.startAppProcess()
	s.dialWS()
	sessionID := s.createSession("metis_real_llm")

	query1 := "Reply with the single word alpha."
	s.sendChat(sessionID, query1)

	snapshotPath := filepath.Join(s.metisDir, "metis_real_e2e.json")
	deadline := time.Now().Add(90 * time.Second)
	var snapshot map[string]any
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(snapshotPath)
		var candidate map[string]any
		if err == nil && json.Unmarshal(raw, &candidate) == nil {
			if recent, ok := candidate["recent_queries"].([]any); ok {
				for _, q := range recent {
					if text, ok := q.(string); ok && strings.Contains(text, query1) {
						snapshot = candidate
						break
					}
				}
			}
		}
		if snapshot != nil {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	s.Require().NotNil(snapshot, "Metis 快照 90s 内应落盘并记录首轮 query: %s", snapshotPath)
	s.Equal(float64(2), snapshot["version"])
	recent, _ := snapshot["recent_queries"].([]any)
	s.NotEmpty(recent, "recent_queries 应包含首轮 query")
	s.IsType([]any{}, snapshot["tips"])
	s.IsType([]any{}, snapshot["tools"])

	query2 := "Reply with the single word beta."
	s.sendChat(sessionID, query2)

	logText := s.readDiagLog()
	logDeadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(logDeadline) && !strings.Contains(logText, "[MetisQueryService]") {
		time.Sleep(300 * time.Millisecond)
		logText = s.readDiagLog()
	}
	s.Contains(logText, "[MetisQueryService]", "第二轮应走出 Metis 检索路径")
	s.Contains(logText, "scope=metis_real_e2e")
}
