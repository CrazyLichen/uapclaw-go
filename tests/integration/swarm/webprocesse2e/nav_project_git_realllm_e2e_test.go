//go:build integration && llm

// 27.6 真实 uapclaw 服务 + 真实 LLM 覆盖套件。
//
// 全链：构建真实 uapclaw 二进制并以 `uapclaw app` 拉起 Gateway+AgentServer
// 同进程服务，经 /ws（Web 路由）、/tui（GatewayServer TUI 路由）与 /ws/git
// （GitDiffWebSocketHandler）三条真实 WS 入口，验证批一（会话导航）、批二
// （项目控制面）、批三（Git turn diff / discard / redo / commit / watcher）
// 的跨进程组装链。
//
// 真实 LLM 仅用于最小聊天轮（验证模型链路与会话历史落盘），其余强断言依赖
// 确定性磁盘造数（file_ops / history / projects.json 注入），避免模型行为
// 随机导致假红；模型文本可调用的工具行为不确定时，按计划仅告警跳过强断言，
// 至少保证 chat 帧闭合与受理契约成立。
package webprocesse2e

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/swarm/server"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// ──────────────────────────── 结构体 ────────────────────────────

// NavProjectGitRealServiceRealLLMSuite 27.6 真实 uapclaw 进程 + 真实 LLM 覆盖套件。
// 全链：真实 uapclaw app（Gateway+AgentServer）← WS /ws + /tui + /ws/git →
// 项目/会话/Git/diff。
type NavProjectGitRealServiceRealLLMSuite struct {
	isuite.BaseIntegrationSuite
	// binPath 构建好的 uapclaw 二进制路径
	binPath string
	// dataDir 本套件隔离数据目录（UAPCLAW_DATA_DIR）
	dataDir string
	// port Web 服务监听端口（/ws、/ws/git）
	port int
	// gatewayPort 多路由 GatewayServer 监听端口（/tui）
	gatewayPort int
	// stopApp 停止真实进程的函数句柄
	stopApp func()
	// seq 请求/名称序号（单 goroutine 递增，保证唯一）
	seq int
}

// navWsEvent 捕获的事件帧（/ws、/tui、/ws/git 共用 event 帧形状）。
type navWsEvent struct {
	// Event 事件名
	Event string
	// Payload 事件载荷
	Payload map[string]any
}

// navWsRes 一元请求响应 + 途中收集的事件帧。
type navWsRes struct {
	// OK 是否成功
	OK bool
	// Payload 响应载荷
	Payload map[string]any
	// Error 错误文案
	Error string
	// Code 错误码
	Code string
	// Events 读至响应期间收到的事件帧
	Events []navWsEvent
}

// navChatOutcome chat.send 的受理 ack 与流式终态汇总。
type navChatOutcome struct {
	// Ack 受理响应帧
	Ack *navWsRes
	// TerminalEvent 终态事件名（chat.final / chat.error / execution.error）
	TerminalEvent string
	// TerminalPayload 终态事件载荷
	TerminalPayload map[string]any
	// Deltas 已收到的 chat.delta 正文片段
	Deltas []string
	// Events 读至终态期间收集的全部事件帧
	Events []navWsEvent
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// navLLMClientID 真实模型配置的 client_id（隔离多实例）
	navLLMClientID = "real_e2e_276"
	// navLLMDefaultModel 未指定 LLM_MODEL_NAME 时的默认模型
	navLLMDefaultModel = "deepseek-v4.1-flash"
	// navLLMDefaultBase 未指定 LLM_API_BASE 时的默认端点
	navLLMDefaultBase = "https://ark.cn-beijing.volces.com/api/coding/v3"
	// navRPCTimeout 常规一元 RPC 等待时长
	navRPCTimeout = 60 * time.Second
	// navChatTimeout 真实模型聊天轮等待终态时长
	navChatTimeout = 300 * time.Second
	// navHistoryTimeout 等待历史记录落盘时长
	navHistoryTimeout = 60 * time.Second
	// navWatchTimeout 等待 /ws/git watcher 事件推送时长
	navWatchTimeout = 30 * time.Second
)

// ──────────────────────────── 导出函数 ────────────────────────────

// TestNavProjectGitRealServiceRealLLM 运行真实服务 + 真实 LLM 覆盖套件。
// 无 LLM_API_KEY 时整套 Skip（真实 LLM 强依赖外部凭据）。
func TestNavProjectGitRealServiceRealLLM(t *testing.T) {
	if os.Getenv("LLM_API_KEY") == "" {
		t.Skip("LLM_API_KEY 未配置，跳过真实服务+真实 LLM 套件")
	}
	suite.Run(t, new(NavProjectGitRealServiceRealLLMSuite))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// SetupSuite 构建真实二进制、写隔离配置并拉起 uapclaw app 进程。
func (s *NavProjectGitRealServiceRealLLMSuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()
	s.dataDir = s.T().TempDir()
	s.binPath = filepath.Join(s.T().TempDir(), "uapclaw")
	s.buildUapclaw()
	s.writeConfig()
	s.port = freePort(s.T())
	s.gatewayPort = freePort(s.T())
	for s.gatewayPort == s.port {
		s.gatewayPort = freePort(s.T())
	}
	s.startAppProcess(s.port)
	s.T().Logf("真实 LLM 配置：model=%s api_base=%s（client_id=%s）",
		navEnvOr("LLM_MODEL_NAME", navLLMDefaultModel),
		navEnvOr("LLM_API_BASE", navLLMDefaultBase), navLLMClientID)
}

// TearDownSuite 停止真实进程。
func (s *NavProjectGitRealServiceRealLLMSuite) TearDownSuite() {
	if s.stopApp != nil {
		s.stopApp()
		s.stopApp = nil
	}
}

// buildUapclaw 构建 uapclaw 二进制（与 model_selection 套件同款逻辑：
// 支持 UAPCLAW_E2E_BIN 外部二进制；裸构建失败按本机 mupdf 伴生库补
// CGO_LDFLAGS 重试）。
func (s *NavProjectGitRealServiceRealLLMSuite) buildUapclaw() {
	if bin := os.Getenv("UAPCLAW_E2E_BIN"); bin != "" {
		data, err := exec.Command(bin, "--help").CombinedOutput()
		if err != nil {
			s.T().Logf("指定二进制 --help 探测失败（不阻塞）: %v\n%s", err, data)
		}
		s.binPath = bin
		return
	}
	build := func(ldflags string) error {
		cmd := exec.Command("go", "build", "-o", s.binPath, "./cmd/uapclaw/")
		cmd.Dir = repoRoot(s.T())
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

// writeConfig 写隔离 config.yaml：真实模型配置（环境变量占位符交由进程展开）。
func (s *NavProjectGitRealServiceRealLLMSuite) writeConfig() {
	configYaml := fmt.Sprintf(`workspace:
  path: %s
models:
  defaults:
    - model_id: "mdl_276_real"
      name: "real-model"
      model_client_config:
        client_provider: "OpenAI"
        model_name: "${LLM_MODEL_NAME:-deepseek-v4.1-flash}"
        api_key: "${LLM_API_KEY}"
        api_base: "${LLM_API_BASE:-https://ark.cn-beijing.volces.com/api/coding/v3}"
        client_id: "real_e2e_276"
        timeout: 180
        max_retries: 2
        verify_ssl: false
      model_config_obj:
        context_window: 100000
      is_default: true
`, filepath.ToSlash(s.dataDir))
	cfgDir := filepath.Join(s.dataDir, "config")
	s.Require().NoError(os.MkdirAll(cfgDir, 0o755))
	s.Require().NoError(os.MkdirAll(filepath.Join(s.dataDir, "agent", "workspace"), 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(configYaml), 0o600))
}

// startAppProcess 以 app 模式拉起真实进程（Gateway+AgentServer 同进程）。
func (s *NavProjectGitRealServiceRealLLMSuite) startAppProcess(port int) {
	cmd := exec.Command(s.binPath, "app",
		"--host", "127.0.0.1",
		"--port", fmt.Sprintf("%d", port),
		"--no-browser")
	cmd.Dir = repoRoot(s.T())
	cmd.Env = append(os.Environ(),
		"UAPCLAW_DATA_DIR="+s.dataDir,
		"UAPCLAW_CONFIG_YAML="+filepath.Join(s.dataDir, "config", "config.yaml"),
		"UAPCLAW_NO_BROWSER=1",
		"UAPCLAW_GATEWAY_HOST=127.0.0.1",
		fmt.Sprintf("UAPCLAW_GATEWAY_PORT=%d", s.gatewayPort),
	)
	logPath := filepath.Join(s.T().TempDir(), "uapclaw-app.log")
	if logFile, err := os.Create(logPath); err == nil {
		cmd.Stdout = logFile
		cmd.Stderr = logFile
	}
	s.Require().NoError(cmd.Start(), "拉起 uapclaw app 失败")
	s.T().Logf("uapclaw app pid=%d web_port=%d gateway_port=%d log=%s",
		cmd.Process.Pid, port, s.gatewayPort, logPath)
	s.stopApp = func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	}
	waitPort := func(p int, name string) {
		deadline := time.Now().Add(60 * time.Second)
		for time.Now().Before(deadline) {
			conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", p), time.Second)
			if err == nil {
				_ = conn.Close()
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
		s.stopApp()
		if raw, rerr := os.ReadFile(logPath); rerr == nil {
			s.T().Logf("uapclaw app 日志尾部:\n%s", navTail(string(raw), 4000))
		}
		s.T().Fatalf("uapclaw app 60s 内未监听 %s 端口 %d（日志 %s）", name, p, logPath)
	}
	waitPort(port, "web")
	waitPort(s.gatewayPort, "gateway")
}

// nextReqID 生成唯一请求 ID。
func (s *NavProjectGitRealServiceRealLLMSuite) nextReqID(prefix string) string {
	s.seq++
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UnixNano(), s.seq)
}

// uniqueName 生成唯一名称（项目名/目录名/令牌用）。
func (s *NavProjectGitRealServiceRealLLMSuite) uniqueName(prefix string) string {
	s.seq++
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UnixNano(), s.seq)
}

// dialWS 连接指定 WS 路径；waitAck 为真时等待 connection.ack 握手帧。
func (s *NavProjectGitRealServiceRealLLMSuite) dialWS(port int, path string, waitAck bool) *websocket.Conn {
	wsURL := fmt.Sprintf("ws://127.0.0.1:%d%s", port, path)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	s.Require().NoError(err, "WS 连接失败: %s", wsURL)
	if !waitAck {
		return conn
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, data, readErr := conn.ReadMessage()
		if readErr != nil {
			break
		}
		if strings.Contains(string(data), "connection.ack") {
			_ = conn.SetReadDeadline(time.Time{})
			return conn
		}
	}
	_ = conn.Close()
	s.T().Fatalf("%s 15s 内未收到 connection.ack", path)
	return nil
}

// wsCallWait 发送一元请求帧并等待同 id 响应帧，途中收集 event 帧。
// 适用于 /ws、/tui 与 /ws/git 三条同形 req/res/event 入口。
func (s *NavProjectGitRealServiceRealLLMSuite) wsCallWait(
	conn *websocket.Conn, method string, params map[string]any, wait time.Duration,
) *navWsRes {
	reqID := s.nextReqID("real276")
	if params == nil {
		params = map[string]any{}
	}
	data, err := json.Marshal(map[string]any{
		"type":   "req",
		"id":     reqID,
		"method": method,
		"params": params,
	})
	s.Require().NoError(err)
	s.Require().NoError(conn.SetWriteDeadline(time.Now().Add(10 * time.Second)))
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, data), "写 WS 请求失败: %s", method)

	res := &navWsRes{Payload: map[string]any{}}
	deadline := time.Now().Add(wait)
	for {
		_ = conn.SetReadDeadline(deadline)
		_, raw, readErr := conn.ReadMessage()
		s.Require().NoError(readErr, "等待 %s 响应(id=%s)失败", method, reqID)
		var envelope map[string]any
		if json.Unmarshal(raw, &envelope) != nil {
			continue
		}
		frameType, _ := envelope["type"].(string)
		if frameType == "event" {
			evName, _ := envelope["event"].(string)
			res.Events = append(res.Events, navWsEvent{
				Event:   evName,
				Payload: navMapValue(envelope["payload"]),
			})
			continue
		}
		if frameType != "res" && frameType != "response" && frameType != "" {
			continue
		}
		if id, _ := envelope["id"].(string); id != reqID {
			continue
		}
		res.OK, _ = envelope["ok"].(bool)
		if payload := navMapValue(envelope["payload"]); payload != nil {
			res.Payload = payload
		}
		res.Error, _ = envelope["error"].(string)
		res.Code, _ = envelope["code"].(string)
		return res
	}
}

// wsCall 使用默认超时调用一元 RPC。
func (s *NavProjectGitRealServiceRealLLMSuite) wsCall(
	conn *websocket.Conn, method string, params map[string]any,
) *navWsRes {
	return s.wsCallWait(conn, method, params, navRPCTimeout)
}

// callGitRetryBusy 调用 /ws/git 写方法；若返回 SESSION_BUSY 则重试直到超时。
// chat.final 终态帧先于 processing_status(false) 到达客户端，WebChannel 的
// busy 标记经事件流异步清除，真实前端在 processing 结束后再发起 discard/redo。
func (s *NavProjectGitRealServiceRealLLMSuite) callGitRetryBusy(
	conn *websocket.Conn, method string, params map[string]any, timeout time.Duration,
) *navWsRes {
	deadline := time.Now().Add(timeout)
	for {
		res := s.wsCall(conn, method, params)
		if res.OK || res.Code != "SESSION_BUSY" || time.Now().After(deadline) {
			return res
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// mustCallOK 调用一元 RPC 并断言成功，返回响应。
func (s *NavProjectGitRealServiceRealLLMSuite) mustCallOK(
	conn *websocket.Conn, method string, params map[string]any,
) *navWsRes {
	res := s.wsCall(conn, method, params)
	s.Require().True(res.OK, "%s 应成功: ok=%v code=%s error=%s payload=%v",
		method, res.OK, res.Code, res.Error, res.Payload)
	return res
}

// sendChat 发送 chat.send，循环读取帧直至受理 ack 与终态事件均出现。
func (s *NavProjectGitRealServiceRealLLMSuite) sendChat(
	conn *websocket.Conn, params map[string]any, sessionID string, wait time.Duration,
) *navChatOutcome {
	reqID := s.nextReqID("chat276")
	frameParams := make(map[string]any, len(params)+1)
	for k, v := range params {
		frameParams[k] = v
	}
	if _, exists := frameParams["session_id"]; !exists {
		frameParams["session_id"] = sessionID
	}
	data, err := json.Marshal(map[string]any{
		"type":   "req",
		"id":     reqID,
		"method": "chat.send",
		"params": frameParams,
	})
	s.Require().NoError(err)
	s.Require().NoError(conn.SetWriteDeadline(time.Now().Add(10 * time.Second)))
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, data), "写 chat.send 失败")

	out := &navChatOutcome{}
	deadline := time.Now().Add(wait)
	for {
		_ = conn.SetReadDeadline(deadline)
		_, raw, readErr := conn.ReadMessage()
		if readErr != nil {
			s.T().Fatalf("chat 等待终态失败（wait=%s）: %v；ack=%+v terminal=%s events=%d",
				wait, readErr, out.Ack, out.TerminalEvent, len(out.Events))
		}
		var envelope map[string]any
		if json.Unmarshal(raw, &envelope) != nil {
			continue
		}
		frameType, _ := envelope["type"].(string)
		switch frameType {
		case "res":
			if id, _ := envelope["id"].(string); id != reqID {
				continue
			}
			ok, _ := envelope["ok"].(bool)
			payload := navMapValue(envelope["payload"])
			if payload == nil {
				payload = map[string]any{}
			}
			errText, _ := envelope["error"].(string)
			code, _ := envelope["code"].(string)
			out.Ack = &navWsRes{OK: ok, Payload: payload, Error: errText, Code: code}
			if !ok {
				return out
			}
		case "event":
			evName, _ := envelope["event"].(string)
			payload := navMapValue(envelope["payload"])
			ev := navWsEvent{Event: evName, Payload: payload}
			out.Events = append(out.Events, ev)
			sid := ""
			content := ""
			if payload != nil {
				sid, _ = payload["session_id"].(string)
				content, _ = payload["content"].(string)
			}
			if sid != "" && sid != sessionID {
				continue
			}
			switch evName {
			case "chat.delta":
				if content != "" {
					out.Deltas = append(out.Deltas, content)
				}
			case "chat.final", "chat.error", "execution.error":
				if (sid == sessionID || sid == "") && out.TerminalEvent == "" {
					out.TerminalEvent = evName
					out.TerminalPayload = payload
				}
			}
		}
		if out.Ack != nil && out.TerminalEvent != "" {
			return out
		}
	}
}

// ──────────────────────────── 会话/历史辅助 ────────────────────────────

// sessionDir 会话落盘目录：<dataDir>/agent/sessions/<sessionID>。
func (s *NavProjectGitRealServiceRealLLMSuite) sessionDir(sessionID string) string {
	return filepath.Join(s.dataDir, "agent", "sessions", sessionID)
}

// readHistoryRecords 直读会话历史文件（history.jsonl 优先，兼容 legacy
// history.json）——跨进程场景不能依赖测试进程内的缓存/队列。
func (s *NavProjectGitRealServiceRealLLMSuite) readHistoryRecords(sessionID string) []map[string]any {
	dir := s.sessionDir(sessionID)
	jsonlPath := filepath.Join(dir, "history.jsonl")
	if raw, err := os.ReadFile(jsonlPath); err == nil {
		records := make([]map[string]any, 0)
		for _, line := range strings.Split(string(raw), "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				continue
			}
			var item map[string]any
			if json.Unmarshal([]byte(trimmed), &item) == nil && item != nil {
				records = append(records, item)
			}
		}
		return records
	}
	legacyPath := filepath.Join(dir, "history.json")
	if raw, err := os.ReadFile(legacyPath); err == nil {
		var records []map[string]any
		if json.Unmarshal(raw, &records) == nil {
			return records
		}
	}
	return nil
}

// waitAssistantHistory 轮询磁盘历史直到出现带正文的 assistant chat.final 记录。
func (s *NavProjectGitRealServiceRealLLMSuite) waitAssistantHistory(
	sessionID string, timeout time.Duration,
) map[string]any {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		records := s.readHistoryRecords(sessionID)
		var last map[string]any
		for _, rec := range records {
			role, _ := rec["role"].(string)
			if role != "assistant" {
				continue
			}
			eventType, _ := rec["event_type"].(string)
			if eventType != "" && eventType != "chat.final" {
				continue
			}
			last = rec
		}
		if last != nil {
			if content, _ := last["content"].(string); strings.TrimSpace(content) != "" {
				return last
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	s.T().Fatalf("等待会话 %s 的 assistant 历史记录落盘超时（%s）", sessionID, timeout)
	return nil
}

// ──────────────────────────── 项目/会话 RPC 辅助 ────────────────────────────

// createProject 通过 /ws 创建项目（自动建目录）。
func (s *NavProjectGitRealServiceRealLLMSuite) createProject(
	conn *websocket.Conn, name, dir, workMode string,
) *navWsRes {
	s.Require().NoError(os.MkdirAll(dir, 0o755))
	return s.wsCall(conn, "project.create", map[string]any{
		"name":        name,
		"project_dir": dir,
		"work_mode":   workMode,
	})
}

// createSession 通过真实 session.create 绑定项目创建会话。
func (s *NavProjectGitRealServiceRealLLMSuite) createSession(
	conn *websocket.Conn, projectID, projectDir, workMode, title string,
) *navWsRes {
	return s.wsCall(conn, "session.create", map[string]any{
		"create_token": s.uniqueName("create-token"),
		"mode":         "agent",
		"work_mode":    workMode,
		"project_id":   projectID,
		"project_dir":  projectDir,
		"title":        title,
	})
}

// sessionMetadata 经 session.get_metadata 读取会话元数据。
func (s *NavProjectGitRealServiceRealLLMSuite) sessionMetadata(
	conn *websocket.Conn, sessionID string,
) map[string]any {
	res := s.mustCallOK(conn, "session.get_metadata", map[string]any{
		"session_id": sessionID,
	})
	return res.Payload
}

// editProjectOnDisk 直接改写 projects.json 中指定项目字段。
//
// 用于构造「隐藏项目与可见项目重名」的恢复冲突：上游 Python
// create_project_checked（project_store.py:952-961）与 Go CreateProjectChecked
// 的名称唯一性检查均包含隐藏项目，公开 API 无法先隐藏 A 再新建同名 B；
// 故按 project_control_e2e_test.go 的磁盘注入方式构造 restore 冲突分支。
func (s *NavProjectGitRealServiceRealLLMSuite) editProjectOnDisk(projectID string, fields map[string]any) {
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

// waitTurnDiffWithFile 轮询 project.git.turn_diff_list 直到出现包含目标文件
// 后缀的 turn；超时返回 nil（调用方按需告警跳过强断言）。
func (s *NavProjectGitRealServiceRealLLMSuite) waitTurnDiffWithFile(
	conn *websocket.Conn, projectID, sessionID, fileSuffix string, timeout time.Duration,
) map[string]any {
	deadline := time.Now().Add(timeout)
	var lastTurns []any
	for time.Now().Before(deadline) {
		res := s.wsCall(conn, "project.git.turn_diff_list", map[string]any{
			"project_id": projectID,
			"session_id": sessionID,
		})
		if res.OK {
			turns, _ := res.Payload["turns"].([]any)
			lastTurns = turns
			for _, rawTurn := range turns {
				turn, _ := rawTurn.(map[string]any)
				if turn == nil {
					continue
				}
				files, _ := turn["files"].(map[string]any)
				if _, entry := navFindFileEntry(files, fileSuffix); entry != nil {
					return turn
				}
			}
		} else {
			s.T().Logf("turn_diff_list 暂未成功: code=%s error=%s", res.Code, res.Error)
		}
		time.Sleep(500 * time.Millisecond)
	}
	s.T().Logf("未在 %s 内等到包含 %s 的 turn diff；最后 turns=%v", timeout, fileSuffix, lastTurns)
	return nil
}

// ──────────────────────────── /ws/git 事件收集辅助 ────────────────────────────

// collectGitEvents 在 /ws/git 连接上读取事件帧，直到收齐指定事件名（均需
// 匹配 watchID）或超时。
func (s *NavProjectGitRealServiceRealLLMSuite) collectGitEvents(
	conn *websocket.Conn, watchID string, want []string, timeout time.Duration,
) map[string]navWsEvent {
	needed := make(map[string]bool, len(want))
	for _, name := range want {
		needed[name] = true
	}
	got := make(map[string]navWsEvent, len(want))
	seen := make([]string, 0)
	deadline := time.Now().Add(timeout)
	for len(got) < len(needed) {
		_ = conn.SetReadDeadline(deadline)
		_, raw, readErr := conn.ReadMessage()
		if readErr != nil {
			s.T().Fatalf("/ws/git 收集事件失败（want=%v got=%d/%d seen=%v）: %v",
				want, len(got), len(needed), seen, readErr)
		}
		var envelope map[string]any
		if json.Unmarshal(raw, &envelope) != nil {
			continue
		}
		if frameType, _ := envelope["type"].(string); frameType != "event" {
			continue
		}
		evName, _ := envelope["event"].(string)
		payload := navMapValue(envelope["payload"])
		seen = append(seen, evName)
		if !needed[evName] {
			continue
		}
		if watchID != "" {
			if wid, _ := payload["watch_id"].(string); wid != watchID {
				continue
			}
		}
		if _, exists := got[evName]; exists {
			continue
		}
		got[evName] = navWsEvent{Event: evName, Payload: payload}
	}
	return got
}

// ──────────────────────────── 包级辅助函数 ────────────────────────────

// navMapValue 将 any 转 map[string]any（非对象返回 nil）。
func navMapValue(value any) map[string]any {
	m, _ := value.(map[string]any)
	return m
}

// navListValue 将 any 转 []any（非数组返回 nil）。
func navListValue(value any) []any {
	items, _ := value.([]any)
	return items
}

// navStrValue 将 any 转 string（非字符串返回空串）。
func navStrValue(value any) string {
	s, _ := value.(string)
	return s
}

// navInt 将 JSON 数值转为 int，非整数/非数值终止测试。
func navInt(t *testing.T, value any, field string) int {
	t.Helper()
	switch n := value.(type) {
	case float64:
		if n != float64(int(n)) {
			t.Fatalf("字段 %s 应为整数: %v", field, value)
		}
		return int(n)
	case float32:
		return int(n)
	case int:
		return n
	case int32:
		return int(n)
	case int64:
		return int(n)
	default:
		t.Fatalf("字段 %s 不是数值: %T (%v)", field, value, value)
		return 0
	}
}

// navFindProjectItem 在 project.list 响应载荷中按 project_id 查找条目。
func navFindProjectItem(payload map[string]any, projectID string) map[string]any {
	for _, raw := range navListValue(payload["projects"]) {
		item, _ := raw.(map[string]any)
		if item == nil {
			continue
		}
		if id, _ := item["project_id"].(string); id == projectID {
			return item
		}
	}
	return nil
}

// navProjectIndex 返回项目在列表中的下标（不存在为 -1）。
func navProjectIndex(payload map[string]any, projectID string) int {
	for i, raw := range navListValue(payload["projects"]) {
		item, _ := raw.(map[string]any)
		if item == nil {
			continue
		}
		if id, _ := item["project_id"].(string); id == projectID {
			return i
		}
	}
	return -1
}

// navHasProjectEvent 判断收集的事件中是否有指定事件且 project_id 匹配。
func navHasProjectEvent(events []navWsEvent, name, projectID string) bool {
	for _, ev := range events {
		if ev.Event != name {
			continue
		}
		if ev.Payload != nil {
			if id, _ := ev.Payload["project_id"].(string); id == projectID {
				return true
			}
		}
	}
	return false
}

// navEventNames 提取事件名列表（日志用）。
func navEventNames(events []navWsEvent) []string {
	names := make([]string, 0, len(events))
	for _, ev := range events {
		names = append(names, ev.Event)
	}
	return names
}

// navFindFileEntry 在 files 映射中按路径后缀查找条目，返回键与条目。
func navFindFileEntry(files map[string]any, suffix string) (string, map[string]any) {
	for key, raw := range files {
		entry, _ := raw.(map[string]any)
		filePath := ""
		if entry != nil {
			filePath, _ = entry["file_path"].(string)
		}
		if strings.HasSuffix(key, suffix) || strings.HasSuffix(filePath, suffix) {
			return key, entry
		}
	}
	return "", nil
}

// navFileListContains 判断字符串数组字段中是否存在以 suffix 结尾的路径。
func navFileListContains(raw any, suffix string) bool {
	for _, item := range navListValue(raw) {
		if text, _ := item.(string); strings.HasSuffix(text, suffix) {
			return true
		}
	}
	return false
}

// navHunksContainLine 判断 hunks 列表中是否包含指定 diff 行文本。
func navHunksContainLine(hunks []any, wantLine string) bool {
	for _, rawHunk := range hunks {
		hunk, _ := rawHunk.(map[string]any)
		if hunk == nil {
			continue
		}
		for _, rawLine := range navListValue(hunk["lines"]) {
			if line, _ := rawLine.(string); line == wantLine {
				return true
			}
		}
	}
	return false
}

// navGitEnv 清理可能污染仓库定位的 GIT_* 环境变量并追加固定环境。
func navGitEnv() []string {
	var env []string
	for _, item := range os.Environ() {
		name := item
		if idx := strings.IndexByte(item, '='); idx >= 0 {
			name = item[:idx]
		}
		switch strings.ToUpper(name) {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
			"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR":
			continue
		}
		env = append(env, item)
	}
	return append(env, "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
}

// navGitRun 在 dir 执行真实 git 命令，失败终止测试。
func navGitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = navGitEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

// navWriteFile 写测试文件（自动建父目录）。
func navWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("建目录 %s 失败: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("写文件 %s 失败: %v", path, err)
	}
}

// navReadFile 读测试文件内容。
func navReadFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读文件 %s 失败: %v", path, err)
	}
	return string(raw)
}

// navFileExists 判断文件是否存在（存在返回 true）。
func navFileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// navEnvOr 读取环境变量，空值回落默认值。
func navEnvOr(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

// navTail 截取字符串尾部（失败日志用，避免刷屏）。
func navTail(text string, maxRunes int) string {
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text
	}
	return string(runes[len(runes)-maxRunes:])
}

// navISO 将 Unix 秒时间戳格式化为 UTC RFC3339Nano 字符串。
func navISO(timestamp float64) string {
	sec := int64(timestamp)
	nsec := int64((timestamp - float64(sec)) * 1e9)
	return time.Unix(sec, nsec).UTC().Format(time.RFC3339Nano)
}

// ──────────────────────────── 用例测试方法 ────────────────────────────

// TestRealProjectControlPlane 用例 1：项目控制面 + 真实 git 仓库。
// 全链：/ws 真实转发 → AgentServer 项目控制面 → 真实 projects.json 与 git 初始化；
// 覆盖 create(自动 init)/list/info/get_sessions/rename/pin/remove/restore/重名冲突。
func (s *NavProjectGitRealServiceRealLLMSuite) TestRealProjectControlPlane() {
	t := s.T()
	conn := s.dialWS(s.port, "/ws", true)
	defer func() { _ = conn.Close() }()

	// ── project.create(code)：空目录自动初始化 .git ──
	dirA := filepath.Join(s.dataDir, "projects", s.uniqueName("code-a"))
	nameA := s.uniqueName("代码项目A")
	createA := s.createProject(conn, nameA, dirA, "code")
	s.Require().True(createA.OK, "project.create(code) 应成功: ok=%v code=%s error=%s payload=%v",
		createA.OK, createA.Code, createA.Error, createA.Payload)
	s.False(navHasProjectEvent(createA.Events, "project.restored", ""), "普通创建不应广播 project.restored")
	s.Equal(false, createA.Payload["restored"])
	s.Equal("code", createA.Payload["work_mode"])
	s.Equal(dirA, createA.Payload["project_dir"])
	pidA := navStrValue(createA.Payload["project_id"])
	s.Require().NotEmpty(pidA, "create 响应缺 project_id: %v", createA.Payload)
	gitInfoA := navMapValue(createA.Payload["git"])
	s.Require().NotNil(gitInfoA, "create 响应缺 git 字段: %v", createA.Payload)
	s.Equal("ready", gitInfoA["status"])
	s.Equal(true, gitInfoA["initialized_by_jiuwenswarm"])
	projA := navMapValue(createA.Payload["project"])
	s.Require().NotNil(projA, "create 响应缺 project 字段: %v", createA.Payload)
	s.Equal(pidA, projA["project_id"])
	s.Equal(nameA, projA["name"])
	s.Equal(dirA, projA["project_dir"])
	s.Equal("code", projA["work_mode"])
	s.Equal(gitInfoA["status"], navMapValue(projA["git"])["status"])
	gitDirInfo, statErr := os.Stat(filepath.Join(dirA, ".git"))
	s.Require().NoError(statErr, "code 模式创建应初始化 .git")
	s.True(gitDirInfo.IsDir())
	s.Equal("true", navGitRun(t, dirA, "rev-parse", "--is-inside-work-tree"),
		"真实 git 应识别项目目录为工作树")

	// ── profile.list / info / get_sessions 与创建响应一致 ──
	list1 := s.mustCallOK(conn, "project.list", map[string]any{})
	itemA := navFindProjectItem(list1.Payload, pidA)
	s.Require().NotNil(itemA, "project.list 应包含新建项目: %v", list1.Payload)
	s.Equal(nameA, itemA["name"])
	s.Equal(dirA, itemA["project_dir"])
	s.Equal("code", itemA["work_mode"])
	s.Equal(false, itemA["hidden"])
	s.Equal(0, navInt(t, itemA["session_count"], "itemA.session_count"))
	itemAGit := navMapValue(itemA["git"])
	s.Require().NotNil(itemAGit, "project.list 条目应含 git 快照")
	s.Equal("ready", itemAGit["status"])
	s.Equal(true, itemAGit["initialized_by_jiuwenswarm"])

	infoA := s.mustCallOK(conn, "project.info", map[string]any{"project_id": pidA})
	s.Equal(pidA, infoA.Payload["project_id"])
	s.Equal(nameA, infoA.Payload["name"])
	s.Equal(dirA, infoA.Payload["project_dir"])
	s.Equal("code", infoA.Payload["work_mode"])
	s.Equal("ready", navMapValue(infoA.Payload["git"])["status"])

	sess0 := s.mustCallOK(conn, "project.get_sessions", map[string]any{"project_id": pidA})
	s.Equal(0, navInt(t, sess0.Payload["total"], "sessions0.total"))
	s.Len(navListValue(sess0.Payload["sessions"]), 0)

	// ── 第二项目（work 模式，不初始化 .git）用于置顶顺序 ──
	dirB := filepath.Join(s.dataDir, "projects", s.uniqueName("work-b"))
	nameB := s.uniqueName("工作项目B")
	createB := s.createProject(conn, nameB, dirB, "work")
	s.Require().True(createB.OK, "project.create(work) 应成功: code=%s error=%s payload=%v",
		createB.Code, createB.Error, createB.Payload)
	s.Equal(false, createB.Payload["restored"])
	pidB := navStrValue(createB.Payload["project_id"])
	s.Require().NotEmpty(pidB)
	s.False(navFileExists(filepath.Join(dirB, ".git")), "work 模式创建不应初始化 .git")

	// ── rename ──
	renamedA := s.uniqueName("代码项目A改名")
	renameResp := s.mustCallOK(conn, "project.rename", map[string]any{
		"project_id": pidA, "name": renamedA,
	})
	s.Equal(pidA, renameResp.Payload["project_id"])
	s.Equal(renamedA, renameResp.Payload["name"])
	s.Equal("code", renameResp.Payload["work_mode"])
	s.False(navHasProjectEvent(renameResp.Events, "project.restored", pidA), "rename 不应广播事件")
	listAfterRename := s.mustCallOK(conn, "project.list", map[string]any{})
	itemA = navFindProjectItem(listAfterRename.Payload, pidA)
	s.Require().NotNil(itemA)
	s.Equal(renamedA, itemA["name"])

	// ── pin：先 B 后 A → pinned 区 A 在 B 前；unpin A → 全量区 B 在 A 前 ──
	pinB := s.mustCallOK(conn, "project.pin", map[string]any{"project_id": pidB, "pinned": true})
	s.Equal(true, pinB.Payload["pinned"])
	pinA := s.mustCallOK(conn, "project.pin", map[string]any{"project_id": pidA, "pinned": true})
	s.Equal(true, pinA.Payload["pinned"])
	s.Greater(navInt(t, pinA.Payload["pin_order"], "pinA.pin_order"), 0)

	pinnedList := s.mustCallOK(conn, "project.list", map[string]any{"filter": "pinned"})
	idxA := navProjectIndex(pinnedList.Payload, pidA)
	idxB := navProjectIndex(pinnedList.Payload, pidB)
	s.Require().GreaterOrEqual(idxA, 0, "pinned 列表应包含 A")
	s.Require().GreaterOrEqual(idxB, 0, "pinned 列表应包含 B")
	s.Less(idxA, idxB, "后置顶的 A 应排在 B 之前")

	unpinA := s.mustCallOK(conn, "project.pin", map[string]any{"project_id": pidA, "pinned": false})
	s.Equal(false, unpinA.Payload["pinned"])
	s.Equal(float64(0), unpinA.Payload["pin_order"])

	allList := s.mustCallOK(conn, "project.list", map[string]any{})
	idxB = navProjectIndex(allList.Payload, pidB)
	idxA = navProjectIndex(allList.Payload, pidA)
	s.Require().GreaterOrEqual(idxB, 0)
	s.Require().GreaterOrEqual(idxA, 0)
	s.Less(idxB, idxA, "置顶的 B 应排在未置顶的 A 之前")
	itemB := navFindProjectItem(allList.Payload, pidB)
	s.Require().NotNil(itemB)
	s.Equal(true, itemB["pinned"])
	itemA = navFindProjectItem(allList.Payload, pidA)
	s.Require().NotNil(itemA)
	s.Equal(false, itemA["pinned"])

	// ── 建会话绑定项目 ──
	sessRes := s.createSession(conn, pidA, dirA, "code", "真实项目会话")
	s.Require().True(sessRes.OK, "session.create 应成功: code=%s error=%s payload=%v",
		sessRes.Code, sessRes.Error, sessRes.Payload)
	sid := navStrValue(sessRes.Payload["session_id"])
	s.Require().NotEmpty(sid)
	s.Equal(pidA, sessRes.Payload["project_id"])
	s.Equal(dirA, sessRes.Payload["project_dir"])
	s.Equal("code", sessRes.Payload["work_mode"])

	sessionsResp := s.mustCallOK(conn, "project.get_sessions", map[string]any{"project_id": pidA})
	s.Equal(1, navInt(t, sessionsResp.Payload["total"], "sessions.total"))
	sessItems := navListValue(sessionsResp.Payload["sessions"])
	s.Require().Len(sessItems, 1)
	sessItem := navMapValue(sessItems[0])
	s.Require().NotNil(sessItem)
	s.Equal(sid, sessItem["session_id"])
	s.Equal(pidA, sessItem["project_id"])
	s.Equal(dirA, sessItem["project_dir"])
	s.Equal(false, sessItem["pinned"])
	infoA = s.mustCallOK(conn, "project.info", map[string]any{"project_id": pidA})
	s.Equal(1, navInt(t, infoA.Payload["session_count"], "infoA.session_count"))

	// ── project.remove：隐藏项目、广播 project.removed、读方法 NOT_FOUND ──
	removeResp := s.wsCall(conn, "project.remove", map[string]any{"project_id": pidA})
	s.Require().True(removeResp.OK, "project.remove 应成功: code=%s error=%s payload=%v",
		removeResp.Code, removeResp.Error, removeResp.Payload)
	s.Equal(pidA, removeResp.Payload["project_id"])
	s.Equal(true, removeResp.Payload["hidden"])
	s.GreaterOrEqual(navInt(t, removeResp.Payload["affected_sessions"], "remove.affected_sessions"), 1)
	_, hasStopped := removeResp.Payload["stopped_sessions"].([]any)
	s.True(hasStopped, "remove 响应应含 stopped_sessions 数组: %v", removeResp.Payload)
	s.True(navHasProjectEvent(removeResp.Events, "project.removed", pidA),
		"remove 应广播 project.removed: %v", navEventNames(removeResp.Events))

	listAfterRemove := s.mustCallOK(conn, "project.list", map[string]any{"filter": "all"})
	s.Nil(navFindProjectItem(listAfterRemove.Payload, pidA), "默认列表不应包含已移除项目")
	withHidden := s.mustCallOK(conn, "project.list", map[string]any{"filter": "all", "include_hidden": true})
	hiddenItem := navFindProjectItem(withHidden.Payload, pidA)
	s.Require().NotNil(hiddenItem, "include_hidden 列表应包含已移除项目")
	s.Equal(true, hiddenItem["hidden"])

	infoHidden := s.wsCall(conn, "project.info", map[string]any{"project_id": pidA})
	s.Require().False(infoHidden.OK, "隐藏项目 info 应失败: %+v", infoHidden)
	s.Equal("NOT_FOUND", infoHidden.Code)
	sessHidden := s.wsCall(conn, "project.get_sessions", map[string]any{"project_id": pidA})
	s.Require().False(sessHidden.OK, "隐藏项目 get_sessions 应失败: %+v", sessHidden)
	s.Equal("NOT_FOUND", sessHidden.Code)

	// ── project.restore：广播 project.restored、项目与会话回归 ──
	restoreResp := s.wsCall(conn, "project.restore", map[string]any{"project_id": pidA})
	s.Require().True(restoreResp.OK, "project.restore 应成功: code=%s error=%s payload=%v",
		restoreResp.Code, restoreResp.Error, restoreResp.Payload)
	s.Equal(pidA, restoreResp.Payload["project_id"])
	s.Equal(true, restoreResp.Payload["restored"])
	s.Equal("code", restoreResp.Payload["work_mode"])
	s.GreaterOrEqual(navInt(t, restoreResp.Payload["affected_sessions"], "restore.affected_sessions"), 1)
	s.True(navHasProjectEvent(restoreResp.Events, "project.restored", pidA),
		"restore 应广播 project.restored: %v", navEventNames(restoreResp.Events))

	listRestored := s.mustCallOK(conn, "project.list", map[string]any{"filter": "all"})
	restoredItem := navFindProjectItem(listRestored.Payload, pidA)
	s.Require().NotNil(restoredItem, "恢复后列表应重新包含项目")
	s.Equal(false, restoredItem["hidden"])
	s.Equal(renamedA, restoredItem["name"])
	sessRestored := s.mustCallOK(conn, "project.get_sessions", map[string]any{"project_id": pidA})
	s.Equal(1, navInt(t, sessRestored.Payload["total"], "restored.total"))

	// ── 名称唯一性含隐藏项目：隐藏 C 后新建同名被拒（CONFLICT）──
	dirC := filepath.Join(s.dataDir, "projects", s.uniqueName("work-c"))
	nameC := s.uniqueName("冲突项目C")
	createC := s.createProject(conn, nameC, dirC, "work")
	s.Require().True(createC.OK, "project.create(C) 应成功: code=%s error=%s",
		createC.Code, createC.Error)
	pidC := navStrValue(createC.Payload["project_id"])
	s.Require().NotEmpty(pidC)
	removeC := s.wsCall(conn, "project.remove", map[string]any{"project_id": pidC})
	s.Require().True(removeC.OK, "project.remove(C) 应成功: code=%s error=%s",
		removeC.Code, removeC.Error)

	dupC := s.createProject(conn, nameC, filepath.Join(s.dataDir, "projects", s.uniqueName("work-c-dup")), "work")
	s.Require().False(dupC.OK, "隐藏项目同名新建应被唯一性检查拒绝: %+v", dupC)
	s.Equal("CONFLICT", dupC.Code)
	s.Contains(dupC.Error, "project name already exists")

	// ── 恢复重名冲突：磁盘注入让隐藏 C 与可见 B 同名 → PROJECT_NAME_CONFLICT ──
	s.editProjectOnDisk(pidC, map[string]any{"name": nameB})
	conflict := s.wsCall(conn, "project.restore", map[string]any{"project_id": pidC})
	s.Require().False(conflict.OK, "重名冲突下恢复应失败: %+v", conflict)
	s.Equal("PROJECT_NAME_CONFLICT", conflict.Code)
	s.Contains(conflict.Error, "a project with this name exists; rename it before restoring")
	s.False(navHasProjectEvent(conflict.Events, "project.restored", pidC),
		"恢复失败不应广播 project.restored")

	withHiddenC := s.mustCallOK(conn, "project.list", map[string]any{"filter": "all", "include_hidden": true})
	hiddenItemC := navFindProjectItem(withHiddenC.Payload, pidC)
	s.Require().NotNil(hiddenItemC, "冲突未恢复的 C 应仍在隐藏列表")
	s.Equal(true, hiddenItemC["hidden"])
}

// TestRealLLMChatTurnDiffAndCommit 用例 2：真实 LLM 驱动 code 会话 → turn diff →
// discard → redo → commit → status。
func (s *NavProjectGitRealServiceRealLLMSuite) TestRealLLMChatTurnDiffAndCommit() {
	t := s.T()
	conn := s.dialWS(s.port, "/ws", true)
	defer func() { _ = conn.Close() }()

	// ── 建带初始提交基线的真实 git 项目 ──
	dir := filepath.Join(s.dataDir, "projects", s.uniqueName("real-llm-code"))
	s.Require().NoError(os.MkdirAll(dir, 0o755))
	navWriteFile(t, filepath.Join(dir, "README.md"), "# 真实模型基线\n")
	navGitRun(t, dir, "init", "-b", "main")
	navGitRun(t, dir, "config", "user.email", "itest@example.com")
	navGitRun(t, dir, "config", "user.name", "ITest")
	navGitRun(t, dir, "add", "README.md")
	navGitRun(t, dir, "commit", "-m", "init baseline")

	name := s.uniqueName("真实LLM代码项目")
	createResp := s.createProject(conn, name, dir, "code")
	s.Require().True(createResp.OK, "project.create 应成功: code=%s error=%s payload=%v",
		createResp.Code, createResp.Error, createResp.Payload)
	pid := navStrValue(createResp.Payload["project_id"])
	s.Require().NotEmpty(pid)

	sessResp := s.createSession(conn, pid, dir, "code", "真实LLM会话")
	s.Require().True(sessResp.OK, "session.create 应成功: code=%s error=%s payload=%v",
		sessResp.Code, sessResp.Error, sessResp.Payload)
	sid := navStrValue(sessResp.Payload["session_id"])
	s.Require().NotEmpty(sid)

	// ── 真实 LLM 聊天：要求写 hello.txt ──
	out := s.sendChat(conn, map[string]any{
		"content":     "请调用文件写入工具（write_file）在当前项目目录下创建文件 hello.txt，文件内容只有一行 hello。必须实际调用工具创建文件，不要只做文字回复。创建完成后回复已完成，不要执行任何 git 命令，不要修改其他文件。",
		"mode":        "agent.code.normal",
		"project_id":  pid,
		"project_dir": dir,
	}, sid, navChatTimeout)
	s.Require().NotNil(out.Ack, "chat.send 应有受理 ack")
	s.Require().True(out.Ack.OK, "chat.send 受理应成功: ok=%v code=%s error=%s payload=%v",
		out.Ack.OK, out.Ack.Code, out.Ack.Error, out.Ack.Payload)
	s.Equal(true, out.Ack.Payload["accepted"])
	s.Equal(sid, out.Ack.Payload["session_id"])
	s.Require().Equal("chat.final", out.TerminalEvent,
		"chat 应以 chat.final 闭合: terminal=%s payload=%v events=%v deltas=%v",
		out.TerminalEvent, out.TerminalPayload, navEventNames(out.Events), out.Deltas)
	s.T().Logf("真实 LLM chat.final: content=%q deltas=%d", navStrValue(out.TerminalPayload["content"]), len(out.Deltas))

	// 历史落盘（真实会话链路产物）
	assistantRec := s.waitAssistantHistory(sid, navHistoryTimeout)
	s.NotEmpty(navStrValue(assistantRec["id"]), "assistant 历史记录应有 id: %v", assistantRec)

	// ── 模型行为分支：未生成 hello.txt 则告警跳过强断言（避免不可控模型假红）──
	helloPath := filepath.Join(dir, "hello.txt")
	if !navFileExists(helloPath) {
		s.T().Logf("真实模型未生成 hello.txt（模型未选择写文件工具），跳过 turn diff/discard/redo/commit 强断言；"+
			"chat.final content=%q", navStrValue(out.TerminalPayload["content"]))
		return
	}
	s.T().Logf("真实模型已生成 hello.txt: %q", navReadFile(t, helloPath))

	// ── turn_diff_list 应出现该轮条目与 hello.txt ──
	turn := s.waitTurnDiffWithFile(conn, pid, sid, "hello.txt", 30*time.Second)
	if turn == nil {
		s.T().Logf("hello.txt 已生成但 turn_diff_list 未包含该文件（可能未经 file_ops 记录），跳过强断言")
		return
	}
	turnIndex := navInt(t, turn["turn_index"], "turn.turn_index")
	s.GreaterOrEqual(turnIndex, 1)
	changeSetID := navStrValue(turn["change_set_id"])
	s.Require().NotEmpty(changeSetID, "turn 应含 change_set_id: %v", turn)
	s.True(strings.HasPrefix(changeSetID, fmt.Sprintf("cs_%s_%d_", sid, turnIndex)),
		"change_set_id 前缀不符: %q", changeSetID)
	_, helloEntry := navFindFileEntry(navMapValue(turn["files"]), "hello.txt")
	s.Require().NotNil(helloEntry, "turn files 应含 hello.txt: %v", turn["files"])

	// ── /ws/git discard：回退本轮改动 ──
	gitConn := s.dialWS(s.port, "/ws/git", false)
	defer func() { _ = gitConn.Close() }()

	discard := s.callGitRetryBusy(gitConn, "project.git.discard_turn_changes", map[string]any{
		"project_id":    pid,
		"session_id":    sid,
		"change_set_id": changeSetID,
	}, 15*time.Second)
	s.Require().True(discard.OK, "discard_turn_changes 应成功: code=%s error=%s payload=%v",
		discard.Code, discard.Error, discard.Payload)
	s.Equal(sid, discard.Payload["session_id"])
	s.Equal(turnIndex, navInt(t, discard.Payload["turn_index"], "discard.turn_index"))
	s.Equal(changeSetID, discard.Payload["change_set_id"])
	s.True(navFileListContains(discard.Payload["restored_files"], "hello.txt") ||
		navFileListContains(discard.Payload["deleted_files"], "hello.txt"),
		"discard 应回退 hello.txt: restored=%v deleted=%v",
		discard.Payload["restored_files"], discard.Payload["deleted_files"])
	s.Len(navListValue(discard.Payload["errors"]), 0)
	s.Equal(false, discard.Payload["partial"])
	s.Equal(true, discard.Payload["file_ops_truncated"])
	if navFileExists(helloPath) {
		s.Empty(strings.TrimSpace(navReadFile(t, helloPath)),
			"discard 后新建的 hello.txt 应被删除或回到空内容")
	}
	turnAfterDiscard := s.mustCallOK(conn, "project.git.turn_diff", map[string]any{
		"project_id": pid, "session_id": sid, "turn_index": turnIndex,
	})
	s.Equal("discarded", turnAfterDiscard.Payload["status"])

	// ── /ws/git redo：重新应用本轮改动 ──
	redo := s.callGitRetryBusy(gitConn, "project.git.redo_turn_changes", map[string]any{
		"project_id": pid,
		"session_id": sid,
	}, 15*time.Second)
	s.Require().True(redo.OK, "redo_turn_changes 应成功: code=%s error=%s payload=%v",
		redo.Code, redo.Error, redo.Payload)
	s.Equal(sid, redo.Payload["session_id"])
	s.Equal(turnIndex, navInt(t, redo.Payload["turn_index"], "redo.turn_index"))
	s.Equal(changeSetID, redo.Payload["change_set_id"])
	s.True(navFileListContains(redo.Payload["redone_files"], "hello.txt"),
		"redo 应重新应用 hello.txt: redone=%v deleted=%v",
		redo.Payload["redone_files"], redo.Payload["deleted_files"])
	s.Len(navListValue(redo.Payload["errors"]), 0)
	s.Equal(false, redo.Payload["partial"])
	s.Require().True(navFileExists(helloPath), "redo 后 hello.txt 应重新出现")
	s.Contains(strings.ToLower(navReadFile(t, helloPath)), "hello")
	turnAfterRedo := s.mustCallOK(conn, "project.git.turn_diff", map[string]any{
		"project_id": pid, "session_id": sid, "turn_index": turnIndex,
	})
	s.Equal("completed", turnAfterRedo.Payload["status"])

	// ── commit：真实 git 提交可验证 ──
	commitMsg := "真实LLM会话提交 hello.txt"
	commitResp := s.mustCallOK(conn, "project.git.commit", map[string]any{
		"project_id": pid,
		"message":    commitMsg,
		"stage_all":  true,
	})
	s.Equal(true, commitResp.Payload["committed"])
	s.Equal(false, commitResp.Payload["amended"])
	commitHash := navStrValue(commitResp.Payload["commit_hash"])
	s.Require().NotEmpty(commitHash)
	s.Equal(navGitRun(t, dir, "rev-parse", "--short", "HEAD"), commitHash)
	s.Equal(commitMsg, navGitRun(t, dir, "log", "-1", "--format=%s"))
	logFiles := navGitRun(t, dir, "log", "-1", "--name-only", "--format=%h")
	s.Contains(logFiles, commitHash)
	s.Contains(logFiles, "hello.txt")
	s.Equal("main", navGitRun(t, dir, "rev-parse", "--abbrev-ref", "HEAD"))

	// ── status：工作区 clean、main 分支、head 为提交哈希 ──
	statusResp := s.mustCallOK(conn, "project.git.status", map[string]any{"project_id": pid})
	statusRepo := navMapValue(statusResp.Payload["repo"])
	s.Require().NotNil(statusRepo)
	s.Equal(true, statusRepo["is_git"])
	s.Equal("main", statusRepo["branch"])
	s.Equal(commitHash, statusRepo["head"])
	statusWT := navMapValue(statusResp.Payload["working_tree"])
	s.Require().NotNil(statusWT)
	s.Equal(false, statusWT["is_dirty"])
}

// TestRealSessionNavAndGitWatcher 用例 3：会话导航 + /ws/git watcher（真实服务）。
// 结合真实 LLM 的最小会话轮（确认模型链路与会话历史）与确定性磁盘造数
// （file_ops/history，覆盖 turn diff/watcher/discard/redo）。
func (s *NavProjectGitRealServiceRealLLMSuite) TestRealSessionNavAndGitWatcher() {
	t := s.T()
	conn := s.dialWS(s.port, "/ws", true)
	defer func() { _ = conn.Close() }()

	// ── 建 code 项目 + 会话 ──
	dir := filepath.Join(s.dataDir, "projects", s.uniqueName("nav-real-case"))
	pidCreate := s.createProject(conn, s.uniqueName("导航真实项目"), dir, "code")
	s.Require().True(pidCreate.OK, "project.create 应成功: code=%s error=%s",
		pidCreate.Code, pidCreate.Error)
	pid := navStrValue(pidCreate.Payload["project_id"])
	s.Require().NotEmpty(pid)

	sessCreate := s.createSession(conn, pid, dir, "code", "导航真实会话")
	s.Require().True(sessCreate.OK, "session.create 应成功: code=%s error=%s payload=%v",
		sessCreate.Code, sessCreate.Error, sessCreate.Payload)
	sid := navStrValue(sessCreate.Payload["session_id"])
	s.Require().NotEmpty(sid)

	// ── 真实 LLM 最小会话轮 ──
	chatContent := "请只回复两个字：你好。不要调用任何工具。"
	out := s.sendChat(conn, map[string]any{
		"content":     chatContent,
		"mode":        "agent.code.normal",
		"project_id":  pid,
		"project_dir": dir,
	}, sid, navChatTimeout)
	s.Require().NotNil(out.Ack, "chat.send 应有受理 ack")
	s.Require().True(out.Ack.OK, "chat.send 受理应成功: ok=%v code=%s error=%s",
		out.Ack.OK, out.Ack.Code, out.Ack.Error)
	s.Equal(true, out.Ack.Payload["accepted"])
	s.Equal(sid, out.Ack.Payload["session_id"])
	s.Require().Equal("chat.final", out.TerminalEvent,
		"chat 应以 chat.final 闭合: terminal=%s payload=%v events=%v",
		out.TerminalEvent, out.TerminalPayload, navEventNames(out.Events))

	assistantRec := s.waitAssistantHistory(sid, navHistoryTimeout)
	assistantID := navStrValue(assistantRec["id"])
	s.Require().NotEmpty(assistantID, "assistant 历史记录应有 id: %v", assistantRec)
	assistantContent := navStrValue(assistantRec["content"])
	s.NotEmpty(strings.TrimSpace(assistantContent), "assistant 历史正文应非空")

	// ── session.fork：以 assistant 消息为截断点分叉 ──
	forkTitle := s.uniqueName("真实分叉")
	forkResp := s.wsCall(conn, "session.fork", map[string]any{
		"source_session_id": sid,
		"title":             forkTitle,
		"fork_point": map[string]any{
			"message_id": assistantID,
			"role":       "assistant",
			"content":    assistantContent,
		},
	})
	s.Require().True(forkResp.OK, "session.fork 应成功: code=%s error=%s payload=%v",
		forkResp.Code, forkResp.Error, forkResp.Payload)
	forkSID := navStrValue(forkResp.Payload["session_id"])
	s.Require().NotEmpty(forkSID, "fork 响应应返回新 session_id")
	s.NotEqual(sid, forkSID)
	s.Equal(sid, forkResp.Payload["source_session_id"])
	s.Equal(forkTitle+" (Branch)", forkResp.Payload["title"])
	_, hasMoa := forkResp.Payload["moa_enabled"]
	s.True(hasMoa, "fork 响应应含 moa_enabled 字段: %v", forkResp.Payload)

	forkMeta := s.sessionMetadata(conn, forkSID)
	s.Equal(forkSID, forkMeta["session_id"])
	s.Equal(sid, forkMeta["forked_from"])
	s.Equal(pid, forkMeta["project_id"])
	s.Equal(dir, forkMeta["project_dir"])

	// side_conversation 拒绝
	sideResp := s.wsCall(conn, "session.fork", map[string]any{
		"source_session_id": sid,
		"side_conversation": true,
	})
	s.Require().False(sideResp.OK, "side_conversation 应被拒绝: %+v", sideResp)
	s.Equal("BAD_REQUEST", sideResp.Code)
	s.Contains(sideResp.Error, "side_conversation is no longer supported")

	// ── /tui 路由：session.color_set / session.preview / session.rebind_project ──
	// 三方法只注册在 TUI 路由（/tui），/ws 不注册；经真实 GatewayServer 多路由端口连接。
	tuiConn := s.dialWS(s.gatewayPort, "/tui", true)
	defer func() { _ = tuiConn.Close() }()

	colorQuery := s.mustCallOK(tuiConn, "session.color_set", map[string]any{"session_id": sid})
	s.Equal(sid, colorQuery.Payload["session_id"])
	s.Equal("default", colorQuery.Payload["accent_color"])

	badColor := s.wsCall(tuiConn, "session.color_set", map[string]any{
		"session_id": sid, "color": "notacolor",
	})
	s.Require().False(badColor.OK, "非法主题色应失败: %+v", badColor)
	s.Equal("BAD_REQUEST", badColor.Code)
	s.Contains(badColor.Error, "invalid color: notacolor")

	setColor := s.mustCallOK(tuiConn, "session.color_set", map[string]any{
		"session_id": sid, "color": "blue",
	})
	s.Equal("blue", setColor.Payload["accent_color"])
	colorQuery = s.mustCallOK(tuiConn, "session.color_set", map[string]any{"session_id": sid})
	s.Equal("blue", colorQuery.Payload["accent_color"])

	// session.preview：真实对话历史白名单（user + assistant chat.final）
	previewResp := s.mustCallOK(tuiConn, "session.preview", map[string]any{
		"session_id": sid, "count": 50,
	})
	s.Equal(sid, previewResp.Payload["session_id"])
	previewRaw := navListValue(previewResp.Payload["preview_messages"])
	s.Require().NotEmpty(previewRaw, "preview 应返回真实对话消息")
	foundUserPreview := false
	foundAssistantPreview := false
	for _, rawMsg := range previewRaw {
		msg := navMapValue(rawMsg)
		s.Require().NotNil(msg)
		s.Len(msg, 3, "preview 条目仅含 role/content/event_type 三键: %v", msg)
		role := navStrValue(msg["role"])
		content := navStrValue(msg["content"])
		if role == "user" && strings.Contains(content, chatContent) {
			foundUserPreview = true
		}
		if role == "assistant" && navStrValue(msg["event_type"]) == "chat.final" &&
			content == assistantContent {
			foundAssistantPreview = true
		}
	}
	s.True(foundUserPreview, "preview 应含真实 user 提问: %v", previewRaw)
	s.True(foundAssistantPreview, "preview 应含真实 assistant 最终回答: %v", previewRaw)

	// session.rebind_project：缺 project_dir 拒绝 + 成功切换项目
	missingDir := s.wsCall(tuiConn, "session.rebind_project", map[string]any{"session_id": sid})
	s.Require().False(missingDir.OK, "缺 project_dir 应失败: %+v", missingDir)
	s.Equal("BAD_REQUEST", missingDir.Code)
	s.Contains(missingDir.Error, "project_dir is required")

	rebindDir := filepath.Join(t.TempDir(), s.uniqueName("nav-rebind"))
	s.Require().NoError(os.MkdirAll(rebindDir, 0o755))
	rebindResp := s.wsCall(tuiConn, "session.rebind_project", map[string]any{
		"session_id":  sid,
		"project_dir": rebindDir,
	})
	s.Require().True(rebindResp.OK, "session.rebind_project 应成功: code=%s error=%s payload=%v",
		rebindResp.Code, rebindResp.Error, rebindResp.Payload)
	reboundPID := navStrValue(rebindResp.Payload["project_id"])
	s.Require().NotEmpty(reboundPID)
	s.Equal(sid, rebindResp.Payload["session_id"])
	s.Equal(rebindDir, rebindResp.Payload["project_dir"])
	s.Equal(filepath.Base(rebindDir), rebindResp.Payload["project_name"])
	s.Equal("code", rebindResp.Payload["work_mode"])

	reboundMeta := s.sessionMetadata(conn, sid)
	s.Equal(reboundPID, reboundMeta["project_id"])
	s.Equal(rebindDir, reboundMeta["project_dir"])
	s.Equal("code", reboundMeta["work_mode"])

	// ── session.message.continue_queued：SQLite 邮箱造数（unknown + queued）──
	forkMeta = s.sessionMetadata(conn, forkSID)
	userID := strings.TrimSpace(navStrValue(forkMeta["user_id"]))
	ownerScope := "local"
	if userID != "" {
		ownerScope = userID
	}
	store := server.NewSessionMessageStore(filepath.Join(s.dataDir, "session_messages.sqlite3"), "WAL")
	enqueueMsg := func(content string) *server.SessionMessageRecord {
		rec, _, err := store.Enqueue(server.SessionMessageEnqueueParams{
			OwnerScopeID:        ownerScope,
			SourceSessionID:     "sess_nav_real_source",
			SourceTitleSnapshot: "来源会话",
			SourceRequestID:     "req-nav-real-src",
			SourceToolCallID:    "tc-nav-real-src",
			IdempotencyKey:      s.uniqueName("k-nav-queue"),
			TargetSessionID:     forkSID,
			Content:             content,
			HopCount:            1,
			MaxPendingPerTarget: 100,
			MaxMessagesPerChain: 16,
		})
		s.Require().NoError(err, "enqueue 消息失败")
		s.Require().NotNil(rec)
		return rec
	}
	unknownRec := enqueueMsg("结果未知的消息")
	claimed, claimErr := store.Claim(unknownRec.MessageID, "exec-nav-real-unknown", "run-nav-real-unknown", nil)
	s.Require().NoError(claimErr)
	s.Require().NotNil(claimed, "unknown 候选应可 claim")
	_, transErr := store.TransitionStatus(unknownRec.MessageID, server.StatusUnknown,
		[]string{server.StatusRunning}, "", "")
	s.Require().NoError(transErr)
	queuedRec := enqueueMsg("队列消息一")

	continueParams := map[string]any{"session_id": forkSID}
	if userID != "" {
		continueParams["user_id"] = userID
	}
	continueResp := s.wsCall(conn, "session.message.continue_queued", continueParams)
	s.Require().True(continueResp.OK, "session.message.continue_queued 应成功: code=%s error=%s payload=%v",
		continueResp.Code, continueResp.Error, continueResp.Payload)
	s.Equal(forkSID, continueResp.Payload["target_session_id"])
	s.Equal(true, continueResp.Payload["accepted"])
	s.GreaterOrEqual(navInt(t, continueResp.Payload["released_unknown_count"], "released_unknown_count"), 1)

	gotUnknown, getErr := store.Get(unknownRec.MessageID)
	s.Require().NoError(getErr)
	s.Require().NotNil(gotUnknown)
	s.Equal(server.StatusUnknown, gotUnknown.Status)
	s.Require().NotNil(gotUnknown.QueueReleasedAt, "unknown 应写入 queue_released_at")

	unlocked := false
	unlockDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(unlockDeadline) {
		next, nextErr := store.NextQueued(forkSID, "", false)
		s.Require().NoError(nextErr)
		if next != nil {
			unlocked = true
			break
		}
		gotQueued, _ := store.Get(queuedRec.MessageID)
		if gotQueued != nil && gotQueued.Status != server.StatusQueued {
			unlocked = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.True(unlocked, "continue_queued 后后续队列应解锁")

	// ── /ws/git watcher + discard/redo（独立项目+造数会话，确定性 file_ops/history）──
	wgDir := filepath.Join(s.dataDir, "projects", s.uniqueName("nav-watch-repo"))
	s.Require().NoError(os.MkdirAll(wgDir, 0o755))
	navGitRun(t, wgDir, "init", "-b", "main")
	navGitRun(t, wgDir, "config", "user.email", "itest@example.com")
	navGitRun(t, wgDir, "config", "user.name", "ITest")
	aPath := filepath.Join(wgDir, "a.txt")
	navWriteFile(t, aPath, "one\n")
	navGitRun(t, wgDir, "add", "a.txt")
	navGitRun(t, wgDir, "commit", "-m", "init")
	// 工作区改动（turn 1 结果，与 file_ops 造数一致）
	navWriteFile(t, aPath, "one\nhello\n")

	wgCreate := s.createProject(conn, s.uniqueName("diff造数项目"), wgDir, "code")
	s.Require().True(wgCreate.OK, "watcher 项目 create 应成功: code=%s error=%s payload=%v",
		wgCreate.Code, wgCreate.Error, wgCreate.Payload)
	wgPid := navStrValue(wgCreate.Payload["project_id"])
	s.Require().NotEmpty(wgPid)
	wgGit := navMapValue(wgCreate.Payload["git"])
	s.Require().NotNil(wgGit)
	s.Equal("ready", wgGit["status"])

	wgSess := s.createSession(conn, wgPid, wgDir, "code", "diff造数会话")
	s.Require().True(wgSess.OK, "watcher 会话 create 应成功: code=%s error=%s payload=%v",
		wgSess.Code, wgSess.Error, wgSess.Payload)
	wSid := navStrValue(wgSess.Payload["session_id"])
	s.Require().NotEmpty(wSid)

	// 直接写 history.json + 项目 .agent_history file_ops（确定性时间轴）
	base := 1736941800.0
	wSessDir := s.sessionDir(wSid)
	s.Require().NoError(os.MkdirAll(wSessDir, 0o755))
	_ = os.Remove(filepath.Join(wSessDir, "history.jsonl"))
	history := []map[string]any{
		{
			"id": "req-nav-wg-1:user", "role": "user", "content": "写 hello",
			"timestamp": base, "request_id": "req-nav-wg-1",
		},
		{
			"id": "req-nav-wg-1:assistant", "role": "assistant", "content": "done",
			"timestamp": base + 10, "request_id": "req-nav-wg-1", "event_type": "chat.final",
		},
	}
	histBytes, histErr := json.MarshalIndent(history, "", "  ")
	s.Require().NoError(histErr)
	s.Require().NoError(os.WriteFile(filepath.Join(wSessDir, "history.json"), histBytes, 0o644))

	fileOpsPath := filepath.Join(wgDir, ".agent_history", "file_ops_jiuwenswarm_"+wSid+".json")
	fileOps := map[string]any{
		aPath: []any{
			map[string]any{
				"action":      "edit",
				"timestamp":   navISO(base + 1),
				"old_content": "one\n",
				"new_content": "one\nhello\n",
			},
		},
	}
	opsBytes, opsErr := json.MarshalIndent(fileOps, "", "  ")
	s.Require().NoError(opsErr)
	s.Require().NoError(os.MkdirAll(filepath.Dir(fileOpsPath), 0o755))
	s.Require().NoError(os.WriteFile(fileOpsPath, opsBytes, 0o644))

	// 先经 /ws 的 project.git.turn_diff 取得造数轮次详情（change_set_id 等）
	seedTurn := s.mustCallOK(conn, "project.git.turn_diff", map[string]any{
		"project_id": wgPid,
		"session_id": wSid,
		"turn_index": 1,
	})
	s.Equal("completed", seedTurn.Payload["status"])
	s.Equal(1, navInt(t, seedTurn.Payload["turn_index"], "seed.turn_diff.turn_index"))
	changeSetID := navStrValue(seedTurn.Payload["change_set_id"])
	s.Require().True(strings.HasPrefix(changeSetID, fmt.Sprintf("cs_%s_1_", wSid)),
		"turn_diff.change_set_id 前缀不符: %q", changeSetID)

	// /ws/git 三条 watch：summary + files(current) + detail(current, a.txt)
	// include_last_turn 按真实前端 useCodeGitDiffWatch 固定 false（前端只需要 current 汇总；
	// Python/Gateway 轮询对 include_last_turn=true 的 session 分组走 session_status，
	// 而 session_status 的 current.files 受 include_files=last_turn_need_files 控制，
	// source=current 时为空，无法触发 current 的 files/detail 事件——与 Python 行为一致）。
	gitConn := s.dialWS(s.port, "/ws/git", false)
	defer func() { _ = gitConn.Close() }()

	watchResp := s.wsCall(gitConn, "project.git.diff_watch", map[string]any{
		"project_id":        wgPid,
		"session_id":        wSid,
		"scope":             "summary",
		"include_last_turn": false,
	})
	s.Require().True(watchResp.OK, "diff_watch 应成功: code=%s error=%s payload=%v",
		watchResp.Code, watchResp.Error, watchResp.Payload)
	watchID := navStrValue(watchResp.Payload["watch_id"])
	s.Require().NotEmpty(watchID)
	s.Equal("summary", watchResp.Payload["scope"])
	snap := navMapValue(watchResp.Payload["snapshot"])
	s.Require().NotNil(snap, "diff_watch 响应缺 snapshot")
	s.Equal(wgPid, snap["project_id"])
	s.Nil(snap["session_id"], "include_last_turn=false 时状态请求不带 session_id")
	s.NotEmpty(navStrValue(snap["revision"]))
	snapRepo := navMapValue(snap["repo"])
	s.Require().NotNil(snapRepo)
	s.Equal(true, snapRepo["is_git"])
	s.Equal("main", snapRepo["branch"])
	snapCurrent := navMapValue(snap["current"])
	s.Require().NotNil(snapCurrent)
	s.Equal("working_tree", snapCurrent["kind"])
	s.Equal(true, snapCurrent["is_dirty"])
	snapStats := navMapValue(snapCurrent["stats"])
	s.Require().NotNil(snapStats)
	s.GreaterOrEqual(navInt(t, snapStats["files_changed"], "snapshot.files_changed"), 1)
	s.Nil(snap["last_turn"], "include_last_turn=false 时 snapshot.last_turn 应为 nil")

	filesResp := s.wsCall(gitConn, "project.git.diff_files_watch", map[string]any{
		"project_id": wgPid,
		"watch_id":   watchID,
		"source":     "current",
	})
	s.Require().True(filesResp.OK, "diff_files_watch 应成功: code=%s error=%s payload=%v",
		filesResp.Code, filesResp.Error, filesResp.Payload)
	s.Equal(watchID, filesResp.Payload["watch_id"])
	s.Equal("current", navMapValue(filesResp.Payload["files_scope"])["source"])
	_, snapEntry := navFindFileEntry(navMapValue(filesResp.Payload["files"]), "a.txt")
	s.Require().NotNil(snapEntry, "diff_files_watch 应含 a.txt: %v", filesResp.Payload["files"])
	s.Equal(1, navInt(t, snapEntry["lines_added"], "files.a.txt.lines_added"))
	s.Len(navListValue(snapEntry["hunks"]), 0, "files watch 不含 hunk")

	detailResp := s.wsCall(gitConn, "project.git.diff_detail_watch", map[string]any{
		"project_id": wgPid,
		"watch_id":   watchID,
		"source":     "current",
		"files":      []any{"a.txt"},
	})
	s.Require().True(detailResp.OK, "diff_detail_watch 应成功: code=%s error=%s payload=%v",
		detailResp.Code, detailResp.Error, detailResp.Payload)
	s.Equal(watchID, detailResp.Payload["watch_id"])
	detailScope := navMapValue(detailResp.Payload["detail_scope"])
	s.Require().NotNil(detailScope)
	s.Equal("current", detailScope["source"])
	s.Len(navListValue(detailScope["files"]), 1)
	_, detailEntry := navFindFileEntry(navMapValue(detailResp.Payload["files"]), "a.txt")
	s.Require().NotNil(detailEntry, "diff_detail_watch 应含 a.txt: %v", detailResp.Payload["files"])
	detailHunks := navListValue(detailEntry["hunks"])
	s.Require().NotEmpty(detailHunks, "detail 应含 hunk")
	s.True(navHunksContainLine(detailHunks, "+hello"), "detail hunk 应含 +hello 行")

	// 外部改动文件 → 等待三类 watcher 事件
	navWriteFile(t, aPath, "one\nhello\nworld\n")
	evs := s.collectGitEvents(gitConn, watchID, []string{
		"project.git.diff_changed",
		"project.git.diff_files_changed",
		"project.git.diff_detail_changed",
	}, navWatchTimeout)

	diffChanged := evs["project.git.diff_changed"].Payload
	s.Require().NotNil(diffChanged)
	s.Equal(wgPid, diffChanged["project_id"])
	s.Equal(wSid, diffChanged["session_id"])
	s.Equal("summary", diffChanged["scope"])
	s.Equal("summary", diffChanged["change_type"])
	s.NotEmpty(navStrValue(diffChanged["revision"]))
	evCurrent := navMapValue(diffChanged["current"])
	s.Require().NotNil(evCurrent)
	s.Equal(true, evCurrent["is_dirty"])
	evStats := navMapValue(evCurrent["stats"])
	s.Require().NotNil(evStats)
	s.GreaterOrEqual(navInt(t, evStats["files_changed"], "event.files_changed"), 1)
	s.GreaterOrEqual(navInt(t, evStats["lines_added"], "event.lines_added"), 2)
	s.Nil(diffChanged["last_turn"], "include_last_turn=false 时 diff_changed.last_turn 应为 nil")

	diffFiles := evs["project.git.diff_files_changed"].Payload
	s.Require().NotNil(diffFiles)
	s.Equal(wgPid, diffFiles["project_id"])
	s.Equal(wSid, diffFiles["session_id"])
	s.Equal("current", diffFiles["source"])
	s.Equal("files", diffFiles["change_type"])
	_, evFileEntry := navFindFileEntry(navMapValue(diffFiles["files"]), "a.txt")
	s.Require().NotNil(evFileEntry, "diff_files_changed 应含 a.txt")
	s.GreaterOrEqual(navInt(t, evFileEntry["lines_added"], "event.files.a.txt.lines_added"), 2)
	s.Len(navListValue(evFileEntry["hunks"]), 0)

	diffDetail := evs["project.git.diff_detail_changed"].Payload
	s.Require().NotNil(diffDetail)
	s.Equal(wgPid, diffDetail["project_id"])
	s.Equal(wSid, diffDetail["session_id"])
	s.Equal("current", diffDetail["source"])
	s.Equal("detail", diffDetail["change_type"])
	_, evDetailEntry := navFindFileEntry(navMapValue(diffDetail["files"]), "a.txt")
	s.Require().NotNil(evDetailEntry, "diff_detail_changed 应含 a.txt")
	evDetailHunks := navListValue(evDetailEntry["hunks"])
	s.Require().NotEmpty(evDetailHunks)
	s.True(navHunksContainLine(evDetailHunks, "+world"), "detail 事件 hunk 应含 +world 行")

	// ── /ws/git discard/redo（wSid 从未 chat.send，busy=false）──
	discard := s.wsCall(gitConn, "project.git.discard_turn_changes", map[string]any{
		"project_id":    wgPid,
		"session_id":    wSid,
		"change_set_id": changeSetID,
	})
	s.Require().True(discard.OK, "discard_turn_changes 应成功: code=%s error=%s payload=%v",
		discard.Code, discard.Error, discard.Payload)
	s.Equal(wSid, discard.Payload["session_id"])
	s.Equal(1, navInt(t, discard.Payload["turn_index"], "discard.turn_index"))
	s.Equal(changeSetID, discard.Payload["change_set_id"])
	s.True(navFileListContains(discard.Payload["restored_files"], aPath),
		"discard.restored_files 应含 a.txt: %v", discard.Payload["restored_files"])
	s.Len(navListValue(discard.Payload["deleted_files"]), 0)
	s.Len(navListValue(discard.Payload["errors"]), 0)
	s.Equal(true, discard.Payload["file_ops_truncated"])
	s.Equal(false, discard.Payload["partial"])
	s.Equal("one\n", navReadFile(t, aPath), "discard 后应恢复 turn 1 开始前内容")

	turnAfterDiscard := s.mustCallOK(conn, "project.git.turn_diff", map[string]any{
		"project_id": wgPid, "session_id": wSid, "turn_index": 1,
	})
	s.Equal("discarded", turnAfterDiscard.Payload["status"])

	redo := s.wsCall(gitConn, "project.git.redo_turn_changes", map[string]any{
		"project_id": wgPid,
		"session_id": wSid,
	})
	s.Require().True(redo.OK, "redo_turn_changes 应成功: code=%s error=%s payload=%v",
		redo.Code, redo.Error, redo.Payload)
	s.Equal(wSid, redo.Payload["session_id"])
	s.Equal(1, navInt(t, redo.Payload["turn_index"], "redo.turn_index"))
	s.Equal(changeSetID, redo.Payload["change_set_id"])
	s.True(navFileListContains(redo.Payload["redone_files"], aPath),
		"redo.redone_files 应含 a.txt: %v", redo.Payload["redone_files"])
	s.Len(navListValue(redo.Payload["deleted_files"]), 0)
	s.Len(navListValue(redo.Payload["errors"]), 0)
	s.Equal(false, redo.Payload["partial"])
	s.Equal("one\nhello\n", navReadFile(t, aPath), "redo 后应重新应用 turn 1 改动")

	turnAfterRedo := s.mustCallOK(conn, "project.git.turn_diff", map[string]any{
		"project_id": wgPid, "session_id": wSid, "turn_index": 1,
	})
	s.Equal("completed", turnAfterRedo.Payload["status"])

	// ── diff_unwatch：取消后旧 watch 再订阅 NOT_FOUND ──
	unwatch := s.wsCall(gitConn, "project.git.diff_unwatch", map[string]any{
		"watch_id": watchID,
		"scope":    "all",
	})
	s.Require().True(unwatch.OK, "diff_unwatch 应成功: code=%s error=%s payload=%v",
		unwatch.Code, unwatch.Error, unwatch.Payload)
	s.Equal(watchID, unwatch.Payload["watch_id"])
	s.Equal(true, unwatch.Payload["cancelled"])
	s.Equal("all", unwatch.Payload["scope"])

	gone := s.wsCall(gitConn, "project.git.diff_files_watch", map[string]any{
		"project_id": wgPid,
		"watch_id":   watchID,
		"source":     "current",
	})
	s.Require().False(gone.OK, "unwatch 后旧 watch 再订阅应失败: %+v", gone)
	s.Equal("NOT_FOUND", gone.Code)
	s.Contains(gone.Error, "watch not found")
}
