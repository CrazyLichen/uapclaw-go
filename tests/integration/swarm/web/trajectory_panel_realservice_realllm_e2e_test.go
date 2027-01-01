//go:build integration && llm

package web_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/suite"
	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// TrajectoryPanelRealServiceRealE2ESuite 27.3 真实 uapclaw 服务进程 + 真实 LLM 验证套件。
// 拉起真实 uapclaw app 子进程，走真实 ark coding 端点，验证轨迹读面、
// 成本时间线、trace.updated 实时链与真实 /compact 压缩标记。
// 运行：LLM_API_KEY=... LLM_MODEL_NAME=... CGO_ENABLED=1 go test -tags="sqlite_fts5 test integration llm" ./tests/integration/swarm/web/ -run TestTrajectoryPanelRealServiceRealE2ESuite
type TrajectoryPanelRealServiceRealE2ESuite struct {
	isuite.BaseIntegrationSuite
	binPath  string
	dataDir  string
	wsPort   int
	stopApp  func() *exec.Cmd
	diagPath string
}

// TestTrajectoryPanelRealServiceRealE2ESuite 套件入口。
func TestTrajectoryPanelRealServiceRealE2ESuite(t *testing.T) {
	suite.Run(t, new(TrajectoryPanelRealServiceRealE2ESuite))
}

// SetupSuite 构建并拉起真实 uapclaw app 进程。
func (s *TrajectoryPanelRealServiceRealE2ESuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()
	if os.Getenv("LLM_API_KEY") == "" {
		s.T().Skip("需要 LLM_API_KEY 环境变量，跳过 27.3 真服务 + 真 LLM 套件")
	}

	s.dataDir = s.T().TempDir()
	s.buildUapclaw()
	s.writeConfig()
	s.startAppProcess()
}

// TearDownSuite 终止真实服务进程。
func (s *TrajectoryPanelRealServiceRealE2ESuite) TearDownSuite() {
	s.stopAndClose()
	s.BaseIntegrationSuite.TearDownSuite()
}

// stopAndClose 关闭子进程（幂等）。
func (s *TrajectoryPanelRealServiceRealE2ESuite) stopAndClose() {
	if s.stopApp != nil {
		if cmd := s.stopApp(); cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
		s.stopApp = nil
	}
}

// repoRoot 定位仓库根。
func (s *TrajectoryPanelRealServiceRealE2ESuite) repoRoot() string {
	out, err := exec.Command("go", "env", "GOMOD").Output()
	s.Require().NoError(err, "定位仓库根失败")
	return filepath.Dir(strings.TrimSpace(string(out)))
}

// buildUapclaw 构建真实服务二进制（支持 UAPCLAW_E2E_BIN 复用）。
func (s *TrajectoryPanelRealServiceRealE2ESuite) buildUapclaw() {
	if bin := os.Getenv("UAPCLAW_E2E_BIN"); bin != "" {
		s.binPath = bin
		return
	}
	s.binPath = filepath.Join(s.T().TempDir(), "uapclaw")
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

// writeConfig 写真实 LLM 配置（环境变量占位符交由进程展开）+ 轨迹面板开关。
func (s *TrajectoryPanelRealServiceRealE2ESuite) writeConfig() {
	configYaml := fmt.Sprintf(`workspace:
  path: %s
models:
  defaults:
    - model_id: "mdl_273_real"
      name: "real-model"
      model_client_config:
        client_provider: "OpenAI"
        model_name: "${LLM_MODEL_NAME:-deepseek-v4.1-flash}"
        api_key: "${LLM_API_KEY}"
        api_base: "${LLM_API_BASE:-https://ark.cn-beijing.volces.com/api/coding/v3}"
        timeout: 180
        max_retries: 2
        verify_ssl: false
      model_config_obj:
        context_window: 100000
      is_default: true
trajectory_ui:
  enabled: true
  diagnosis_enabled: true
react:
  context_engine_config:
    enabled: true
    context_window_tokens: 100000
    dialogue_compressor_config:
      trigger_context_ratio: 0.999
    current_round_compressor_config:
      trigger_context_ratio: 0.999
    round_level_compressor_config:
      trigger_context_ratio: 0.999
      min_target_context_ratio: 0.01
      keep_recent_messages: 0
`, filepath.ToSlash(s.dataDir))
	cfgDir := filepath.Join(s.dataDir, "config")
	s.Require().NoError(os.MkdirAll(cfgDir, 0o755))
	s.Require().NoError(os.MkdirAll(filepath.Join(s.dataDir, "agent", "workspace"), 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(configYaml), 0o600))
}

// startAppProcess 拉起真实服务并等端口就绪。
func (s *TrajectoryPanelRealServiceRealE2ESuite) startAppProcess() {
	s.wsPort = s.pickFreePort()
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
	s.diagPath = filepath.Join(s.T().TempDir(), "uapclaw-273-app.log")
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

// pickFreePort 选择空闲端口。
func (s *TrajectoryPanelRealServiceRealE2ESuite) pickFreePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

// baseURL 真实服务 HTTP 基址。
func (s *TrajectoryPanelRealServiceRealE2ESuite) baseURL() string {
	return fmt.Sprintf("http://127.0.0.1:%d", s.wsPort)
}

// dialWS 拨号并等待 connection.ack。
func (s *TrajectoryPanelRealServiceRealE2ESuite) dialWS() *websocket.Conn {
	conn, _, err := websocket.DefaultDialer.Dial(
		fmt.Sprintf("ws://127.0.0.1:%d/ws", s.wsPort), nil)
	s.Require().NoError(err, "WS 连接失败")
	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			s.FailNow("15s 内未收到 connection.ack", "读帧错误: %v", err)
		}
		if strings.Contains(string(data), "connection.ack") {
			_ = conn.SetReadDeadline(time.Time{})
			return conn
		}
	}
}

// wsRequest 在专属连接发一元 WS 请求并等同 id 响应（跳过 event/stream 帧）。
func (s *TrajectoryPanelRealServiceRealE2ESuite) wsRequest(id, method string, params map[string]any) map[string]any {
	s.T().Helper()
	if params == nil {
		params = map[string]any{}
	}
	conn := s.dialWS()
	defer conn.Close()
	payload, err := json.Marshal(map[string]any{
		"type": "req", "id": id, "method": method, "params": params,
	})
	s.Require().NoError(err)
	s.Require().NoError(conn.SetWriteDeadline(time.Now().Add(10 * time.Second)))
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, payload))
	_ = conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	for {
		_, raw, err := conn.ReadMessage()
		s.Require().NoError(err, "%s WS 读帧失败", method)
		var envelope map[string]any
		_ = json.Unmarshal(raw, &envelope)
		if t, _ := envelope["type"].(string); t != "res" && t != "response" && t != "" {
			continue
		}
		if envelope["id"] != id {
			continue
		}
		return envelope
	}
}

// callRPC 调轨迹/命令 RPC 并断言成功，返回 result 载荷。
func (s *TrajectoryPanelRealServiceRealE2ESuite) callRPC(method string, params map[string]any) map[string]any {
	s.T().Helper()
	resp := s.wsRequest(fmt.Sprintf("r-%d", time.Now().UnixNano()), method, params)
	ok, _ := resp["ok"].(bool)
	// wsFrame 形态兼容 payload.ok 与顶层 ok。
	if !ok {
		if payload, isMap := resp["payload"].(map[string]any); isMap {
			ok, _ = payload["ok"].(bool)
		}
	}
	s.Require().True(ok, "%s 应成功: %+v", method, resp)
	result, _ := resp["result"].(map[string]any)
	if result == nil {
		if payload, isMap := resp["payload"].(map[string]any); isMap {
			result, _ = payload["result"].(map[string]any)
		}
	}
	s.Require().NotNil(result, "%s 应返回 result 载荷: %+v", method, resp)
	return result
}

// postJSON POST JSON 并解析响应。
func (s *TrajectoryPanelRealServiceRealE2ESuite) postJSON(url string, body []byte) (int, map[string]any) {
	req, err := http.NewRequestWithContext(s.Ctx, "POST", url, bytes.NewReader(body))
	s.Require().NoError(err)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	s.Require().NoError(err)
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

// postSSE POST SSE 并收集事件帧（真链超时 180s）。
func (s *TrajectoryPanelRealServiceRealE2ESuite) postSSE(url string, body []byte) (int, []string) {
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
	scanner.Buffer(make([]byte, 0, 1024*1024), 8*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "event:") || strings.HasPrefix(line, "data:") {
			frames = append(frames, line)
		}
	}
	return resp.StatusCode, frames
}

// createSession 建会话。
func (s *TrajectoryPanelRealServiceRealE2ESuite) createSession() string {
	status, body := s.postJSON(s.baseURL()+"/api/v1/sessions", []byte("{}"))
	s.Require().Equal(201, status)
	sid, _ := body["data"].(map[string]any)["session_id"].(string)
	s.Require().NotEmpty(sid)
	return sid
}

// chatInSession 在既有会话跑一轮真实 SSE 聊天。
func (s *TrajectoryPanelRealServiceRealE2ESuite) chatInSession(sid, query string) {
	sseStatus, frames := s.postSSE(s.baseURL()+"/api/v1/chat/completions", []byte(
		fmt.Sprintf(`{"session_id":%q,"query":%q,"mode":"agent","enable_streaming":true}`, sid, query)))
	s.Require().Equal(200, sseStatus)
	s.Require().NotEmpty(frames)
}

// waitSubjectsReady 轮询 subjects.list 收敛非空。
func (s *TrajectoryPanelRealServiceRealE2ESuite) waitSubjectsReady(sid string) []any {
	var items []any
	s.Require().Eventually(func() bool {
		conn := s.dialWS()
		defer conn.Close()
		reqID := fmt.Sprintf("subj-%d", time.Now().UnixNano())
		payload, _ := json.Marshal(map[string]any{
			"type": "req", "id": reqID, "method": "trajectory.subjects.list",
			"params": map[string]any{"session_id": sid, "after_revision": 0},
		})
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if conn.WriteMessage(websocket.TextMessage, payload) != nil {
			return false
		}
		_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				return false
			}
			var env map[string]any
			_ = json.Unmarshal(raw, &env)
			if env["id"] != reqID {
				continue
			}
			result, _ := env["result"].(map[string]any)
			if result == nil {
				if p, ok := env["payload"].(map[string]any); ok {
					result, _ = p["result"].(map[string]any)
				}
			}
			if result == nil {
				return false
			}
			items, _ = result["items"].([]any)
			return len(items) > 0
		}
	}, 90*time.Second, 2*time.Second, "subjects.list 应收敛非空")
	return items
}

// ──────────────────────────── 真链验证 ────────────────────────────

// TestRealTrajectoryReadAndCostTimeline 真实 LLM 三轮会话 →
// 读面六类轨迹 RPC 200、usage 行 token 时间线与累计一致（偏差 D-27.3-5）。
func (s *TrajectoryPanelRealServiceRealE2ESuite) TestRealTrajectoryReadAndCostTimeline() {
	sid := s.createSession()
	history := strings.Repeat("项目背景：这是一个轨迹面板验证会话，需要记录成本、成员、错误与压缩标记。决策：保持只读观测，不改变 Agent 行为。待办：完成真实模型验证并核对水位。", 30)
	for i, q := range []string{"不要调用工具，用一句话介绍你自己。" + history, "不要调用工具，1+1 等于几？" + history, "不要调用工具，再说一个简短的冷知识。" + history} {
		s.T().Logf("真链聊天轮次 %d: %s", i+1, q)
		s.chatInSession(sid, q)
	}
	items := s.waitSubjectsReady(sid)
	s.Require().NotEmpty(items)

	// 轨迹读面：subjects.list 主体结构契约。
	first, _ := items[0].(map[string]any)
	for _, key := range []string{"subject_id", "display_name", "kind"} {
		s.Require().Contains(first, key, "泳道消费字段 %s 应在主体结构中", key)
	}
	// subject.get 详情页。
	subjectID, _ := first["subject_id"].(string)
	detail := s.callRPC("trajectory.subject.get", map[string]any{
		"session_id": sid, "subject_id": subjectID, "since_revision": 0, "limit": 100,
	})
	s.Require().Contains(detail, "records")
	// checkpoints.get / stream_frames.get。
	s.callRPC("trajectory.checkpoints.get", map[string]any{"session_id": sid})
	s.callRPC("trajectory.stream_frames.get", map[string]any{
		"session_id": sid, "since_frame_seq": 0, "limit": 500,
	})

	// usage.get 行（成本时间线消费面）：usage/cumulative_usage 与请求序一致。
	var usageRows []map[string]any
	s.Require().Eventually(func() bool {
		res := s.callRPC("trajectory.usage.get", map[string]any{"session_id": sid})
		usageRows = nil
		for _, r := range res["items"].([]any) {
			if m, ok := r.(map[string]any); ok {
				usageRows = append(usageRows, m)
			}
		}
		for _, row := range usageRows {
			u, _ := row["usage"].(map[string]any)
			if len(u) > 0 {
				return true
			}
		}
		return false
	}, 90*time.Second, 2*time.Second, "usage.get 应产出带 token 计数的行")
	lastCum, _ := usageRows[len(usageRows)-1]["cumulative_usage"].(map[string]any)
	s.Require().NotEmpty(lastCum, "cumulative_usage 应非空")
	s.T().Logf("真实 LLM usage 行数=%d cumulative=%v", len(usageRows), lastCum)
}

// TestRealTraceUpdatedLive 真实服务进程内
// Bind → SendPush → Gateway 拦截 → WebChannel 会话定向 → WS 全链。
func (s *TrajectoryPanelRealServiceRealE2ESuite) TestRealTraceUpdatedLive() {
	sid := s.createSession()
	conn := s.dialWS()
	defer conn.Close()

	bindPayload, err := json.Marshal(map[string]any{
		"type": "req", "id": "bind-live", "method": "trajectory.subjects.list",
		"params": map[string]any{"session_id": sid, "after_revision": 0},
	})
	s.Require().NoError(err)
	s.Require().NoError(conn.SetWriteDeadline(time.Now().Add(10 * time.Second)))
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, bindPayload))

	// 读完 bind 响应后收集 trace.updated 事件帧。
	_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	for {
		_, raw, err := conn.ReadMessage()
		s.Require().NoError(err)
		var env map[string]any
		_ = json.Unmarshal(raw, &env)
		if env["id"] == "bind-live" {
			break
		}
	}

	got := make(chan []map[string]any, 1)
	go func() {
		var events []map[string]any
		// 单次长 deadline：读失败后 gorilla 禁止重读，直接退出并交回已收事件。
		_ = conn.SetReadDeadline(time.Now().Add(45 * time.Second))
		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				break
			}
			var frame map[string]any
			if json.Unmarshal(raw, &frame) != nil {
				continue
			}
			if frame["type"] == "event" && frame["event"] == "trace.updated" {
				events = append(events, frame)
			}
		}
		got <- events
	}()
	s.chatInSession(sid, "不要调用任何工具，直接回复：trace updated")
	events := <-got
	s.Require().NotEmpty(events, "真实服务会话期间应收到 trace.updated")
	var prevRev, prevFrame float64
	for _, ev := range events {
		payload, _ := ev["payload"].(map[string]any)
		for _, key := range []string{"session_id", "trace_id", "revision", "frame_seq", "store_epoch", "lifecycle"} {
			s.Require().Contains(payload, key, "trace.updated payload 应含 %s", key)
		}
		s.Require().Equal(sid, payload["session_id"])
		rev, _ := payload["revision"].(float64)
		frameSeq, _ := payload["frame_seq"].(float64)
		s.Require().GreaterOrEqual(rev, prevRev, "revision 应单调不回退")
		s.Require().GreaterOrEqual(frameSeq, prevFrame, "frame_seq 应单调不回退")
		prevRev, prevFrame = rev, frameSeq
	}
}

// TestRealCompactionMarker 真实 LLM 多轮后 command.compact →
// 压缩双事件与 post_compact 用量快照落链（偏差 D-27.3-6）。
func (s *TrajectoryPanelRealServiceRealE2ESuite) TestRealCompactionMarker() {
	sid := s.createSession()
	history := strings.Repeat("项目背景：这是一个轨迹面板验证会话，需要记录成本、成员、错误与压缩标记。决策：保持只读观测，不改变 Agent 行为。待办：完成真实模型验证并核对水位。", 30)
	s.chatInSession(sid, "第一段：不要调用工具，请简短回答 1+1 等于几。"+history)
	s.chatInSession(sid, "第二段：不要调用工具，请简短回答 2+2 等于几。"+history)
	s.chatInSession(sid, "第三段：不要调用工具，请简短回答 3+3 等于几。"+history)
	s.waitSubjectsReady(sid)

	// 轮数不足则增加轮次，不 Skip。
	var compactResult string
	for attempt := 0; attempt < 3; attempt++ {
		resp := s.wsRequest(fmt.Sprintf("cm-%d-%d", attempt, time.Now().UnixNano()),
			"command.compact", map[string]any{"session_id": sid})
		payload, _ := resp["payload"].(map[string]any)
		compactResult, _ = payload["result"].(string)
		s.T().Logf("command.compact attempt=%d result=%q payload=%+v", attempt+1, compactResult, payload)
		if compactResult == "compressed" {
			break
		}
		s.chatInSession(sid, fmt.Sprintf("补充轮次 %d：不要调用工具，请简短回答一个问题。%s", attempt+1, history))
		time.Sleep(2 * time.Second)
	}
	s.Require().Equal("compressed", compactResult, "真实会话应触发压缩（非 noop）")

	// 面板压缩标记来自 v2 事件（compaction.completed + context.window.commit），
	// 落位在主体详情记录的 OTLP resourceSpans 中；真实模型客户端 LLMInput 回调
	// 触发 context.window.commit（mockllm 边界 mock 不触发，见确定性套件）。
	var kinds map[string]bool
	var compactionPayload map[string]any
	s.Require().Eventually(func() bool {
		kinds, compactionPayload = s.collectV2EventKinds(sid)
		return kinds["compaction.completed"] && kinds["context.window.commit"] && compactionPayload != nil
	}, 90*time.Second, 2*time.Second, "压缩后应出现 compaction.completed 与 context.window.commit 双事件")
	for _, key := range []string{"before", "after", "saved", "phase", "status", "modified_messages"} {
		s.Require().Contains(compactionPayload, key, "compaction.completed 载荷应含 %s", key)
	}
	s.Require().Equal("completed", compactionPayload["status"])

	// 流帧通道与用量读面在压缩后仍可用。
	frames := s.callRPC("trajectory.stream_frames.get", map[string]any{
		"session_id": sid, "since_frame_seq": 0, "limit": 500,
	})
	s.Require().NotNil(frames["frames"])
	usage := s.callRPC("trajectory.usage.get", map[string]any{"session_id": sid})
	s.Require().NotEmpty(usage["items"], "压缩点后 usage.get 仍可读到用量行")
}

// collectV2EventKinds 扫描会话全部主体的详情记录，收集 v2 事件类别与压缩完成载荷。
func (s *TrajectoryPanelRealServiceRealE2ESuite) collectV2EventKinds(sid string) (map[string]bool, map[string]any) {
	s.T().Helper()
	kinds := map[string]bool{}
	var compactionPayload map[string]any
	subjects := s.callRPC("trajectory.subjects.list", map[string]any{"session_id": sid, "after_revision": 0})
	for _, rawItem := range subjects["items"].([]any) {
		item, _ := rawItem.(map[string]any)
		subjectID, _ := item["subject_id"].(string)
		if subjectID == "" {
			continue
		}
		detail := s.callRPC("trajectory.subject.get", map[string]any{
			"session_id": sid, "subject_id": subjectID, "since_revision": 0, "limit": 200,
		})
		for _, rawRec := range detail["records"].([]any) {
			rec, _ := rawRec.(map[string]any)
			otlp, _ := rec["otlp"].(map[string]any)
			for _, rawRes := range otlp["resourceSpans"].([]any) {
				res, _ := rawRes.(map[string]any)
				for _, rawScope := range res["scopeSpans"].([]any) {
					scope, _ := rawScope.(map[string]any)
					for _, rawSpan := range scope["spans"].([]any) {
						span, _ := rawSpan.(map[string]any)
						attrs, _ := span["attributes"].([]any)
						kind, payloadText := "", ""
						for _, rawKV := range attrs {
							kv, _ := rawKV.(map[string]any)
							key, _ := kv["key"].(string)
							value, _ := kv["value"].(map[string]any)
							switch key {
							case obs.UCTrajectoryEventKind:
								kind, _ = value["stringValue"].(string)
							case obs.UCTrajectoryPayload:
								payloadText, _ = value["stringValue"].(string)
							}
						}
						if kind == "" {
							continue
						}
						kinds[kind] = true
						if kind == "compaction.completed" && compactionPayload == nil && payloadText != "" {
							var payload map[string]any
							if json.Unmarshal([]byte(payloadText), &payload) == nil {
								compactionPayload = payload
							}
						}
					}
				}
			}
		}
	}
	return kinds, compactionPayload
}
