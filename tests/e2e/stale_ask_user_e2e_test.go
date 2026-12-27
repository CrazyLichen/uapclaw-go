//go:build e2e

// 25.6 收尾批真实服务 e2e：陈旧 ask_user 答案降级走普通聊天路径。
//
// 全链：真实 uapclaw app 进程 → WS session.create/chat.send → 真实 LLM
// 触发 ask_user 中断 → 重启服务（coordinator 清空，仅持久化 checkpoint
// 保留挂起交互）→ 重连 WS 发送 source=ask_user_interrupt 的陈旧答案 →
// DeferStaleAskUserToChat 降级到普通聊天流（Python service.py:3628-3653）
// → 冷启动恢复中断并产出最终回答。
//
// 运行方式（需真实 Key，不入库）：
//
//	LLM_API_KEY=... CGO_ENABLED=1 go test -tags "sqlite_fts5 test e2e" \
//	  ./tests/e2e/ -run TestStaleAskUserE2ESuite -v
package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/suite"
)

// ──────────────────────────── 结构体 ────────────────────────────

// StaleAskUserE2ESuite 25.6 陈旧 ask_user 答案真实服务 e2e 套件。
type StaleAskUserE2ESuite struct {
	suite.Suite
	// binPath 构建好的 uapclaw 二进制
	binPath string
	// dataDir 隔离数据目录（重启复用）
	dataDir string
	// logPath 服务 stderr 日志
	logPath string
	// wsPort Web WS 端口（重启复用）
	wsPort int
	// stop 当前进程停止函数
	stop func()
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestStaleAskUserE2ESuite 套件入口（LLM_API_KEY/ARK_E2E_API_KEY 缺失时 Skip）。
func TestStaleAskUserE2ESuite(t *testing.T) {
	if staleAskUserAPIKey() == "" {
		t.Skip("需要 LLM_API_KEY 或 ARK_E2E_API_KEY（真实 LLM 全链）")
	}
	suite.Run(t, new(StaleAskUserE2ESuite))
}

// ──────────────────────────── 套件生命周期 ────────────────────────────

// SetupSuite 构建二进制 + 隔离数据目录 + 启动第一个 app 进程。
func (s *StaleAskUserE2ESuite) SetupSuite() {
	s.binPath = filepath.Join(s.T().TempDir(), "uapclaw")
	if bin := os.Getenv("UAPCLAW_E2E_BIN"); bin != "" {
		s.binPath = bin
	} else {
		s.buildUapclaw()
	}
	s.dataDir = os.Getenv("STALE_ASK_USER_E2E_DATA_DIR")
	if s.dataDir == "" {
		s.dataDir = s.T().TempDir()
	}
	s.Require().NoError(os.MkdirAll(s.dataDir, 0o755))
	s.writeConfig()
	s.wsPort = s.freePort()
	s.startAppProcess()
}

// TearDownSuite 停进程。
func (s *StaleAskUserE2ESuite) TearDownSuite() {
	if s.stop != nil {
		s.stop()
	}
}

// ──────────────────────────── 用例 ────────────────────────────

// TestStaleAskUser_重启后陈旧答案恢复 真实服务 + 真实 LLM 全链。
func (s *StaleAskUserE2ESuite) TestStaleAskUser_重启后陈旧答案恢复() {
	conn := s.dialWS()
	sessionID := s.createSession(conn)
	s.T().Logf("创建会话成功: %s", sessionID)

	const answerToken = "青绿色"
	prompt := "请立即调用 ask_user 工具向用户提问，问题内容是：你最喜欢的颜色是什么？" +
		"必须真实调用 ask_user 工具，不要自己直接回答这个问题。"

	askReqID := ""
	askQuestion := ""
	var askEventSeen bool
	reqID := "req-stale-ask-1"
	s.sendChatSend(conn, reqID, sessionID, map[string]any{
		"query":   prompt,
		"content": prompt,
		"mode":    "agent",
	})
	frames := s.collectFrames(conn, 3*time.Minute, func(frame map[string]any) bool {
		evt := staleEventName(frame)
		if evt == "chat.ask_user_question" || evt == "chat.final" || evt == "chat.error" {
			s.T().Logf("第一阶段帧: evt=%s frame=%s", evt, staleTruncateJSON(frame, 1600))
		}
		if evt == "chat.ask_user_question" {
			if id := extractAskUserRequestID(frame); id != "" {
				askReqID = id
				askQuestion = extractAskUserQuestion(frame)
				askEventSeen = true
			}
		}
		if evt == "chat.error" || evt == "chat.final" {
			return true
		}
		// 中断后等待本轮收尾（checkpoint 落盘时机），避免过早 kill 丢挂起态。
		if askEventSeen && evt == "chat.processing_status" && payloadBool(frame, "is_complete") {
			return true
		}
		return false
	})
	s.Require().True(askEventSeen, "真实 LLM 应调用 ask_user 并触发 chat.ask_user_question；帧=%v", frames)
	s.Require().NotEmpty(askReqID, "ask_user 问题应带 request_id")
	if askQuestion == "" {
		askQuestion = "你最喜欢的颜色是什么？"
	}
	// 等待中断态落检查点（stream 收尾 commit 在终态帧之后异步完成）。
	time.Sleep(2 * time.Second)

	// 模拟服务重启：kill 旧进程后以同一 dataDir/config 重新拉起，
	// coordinator 无活跃执行，但持久化 checkpoint 保留挂起中断。
	s.stop()
	s.stop = nil
	s.startAppProcess()

	conn2 := s.dialWS()
	defer func() { _ = conn2.Close() }()
	answerReqID := "req-stale-answer-1"
	s.sendChatSend(conn2, answerReqID, sessionID, map[string]any{
		"mode":       "agent",
		"query":      "",
		"content":    "",
		"source":     "ask_user_interrupt",
		"request_id": askReqID,
		"answers": []any{map[string]any{
			"question":         askQuestion,
			"selected_options": []any{},
			"custom_input":     answerToken,
		}},
		"supports_user_interaction": true,
	})
	var finalText string
	var chatErr string
	var sawFinal bool
	frames2 := s.collectFrames(conn2, 3*time.Minute, func(frame map[string]any) bool {
		evt := staleEventName(frame)
		switch evt {
		case "chat.final":
			sawFinal = true
			finalText = extractFinalText(frame)
			s.T().Logf("第二阶段 chat.final: %s", staleTruncateJSON(frame, 1600))
			return true
		case "chat.error":
			chatErr = extractErrorText(frame)
			s.T().Logf("第二阶段 chat.error: %s", staleTruncateJSON(frame, 1600))
			return true
		case "chat.delta":
			if c := payloadString(frame, "content"); c != "" {
				finalText += c
			}
		case "chat.processing_status":
			if payloadBool(frame, "is_complete") {
				s.T().Logf("第二阶段 processing_status complete: chatErr=%q finalText=%q", chatErr, finalText)
				return true
			}
		}
		return false
	})
	_ = frames
	_ = frames2
	s.Require().Empty(chatErr, "陈旧 ask_user 答案不应产生 chat.error")
	s.Require().True(sawFinal || strings.TrimSpace(finalText) != "", "陈旧 ask_user 答案应降级普通流并产出最终回答")
	s.T().Logf("第二阶段最终答案: %s", finalText)
	s.Require().NotEmpty(strings.TrimSpace(finalText), "最终回答不应为空")
}

// ──────────────────────────── 进程/配置辅助 ────────────────────────────

// staleAskUserAPIKey 读取真实 LLM key（LLM_API_KEY 优先，回落 ARK_E2E_API_KEY）。
func staleAskUserAPIKey() string {
	if key := os.Getenv("LLM_API_KEY"); key != "" {
		return key
	}
	return os.Getenv("ARK_E2E_API_KEY")
}

// buildUapclaw 构建 uapclaw 二进制（裸构建失败补 mupdf 伴生库重试）。
func (s *StaleAskUserE2ESuite) buildUapclaw() {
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
			"构建 uapclaw 失败")
	}
}

// writeConfig 落隔离 config.yaml（真实 LLM + 单 agent 默认模式）。
func (s *StaleAskUserE2ESuite) writeConfig() {
	apiKey := staleAskUserAPIKey()
	apiBase := os.Getenv("LLM_API_BASE")
	if apiBase == "" {
		apiBase = "https://ark.cn-beijing.volces.com/api/coding/v3"
	}
	modelName := os.Getenv("LLM_MODEL_NAME")
	if modelName == "" {
		modelName = "deepseek-v4.1-flash"
	}
	configYaml := "workspace:\n" +
		"  path: \"" + s.dataDir + "\"\n" +
		"preferred_language: zh\n" +
		"models:\n" +
		"  defaults:\n" +
		"    - model_id: \"mdl_ark_stale_e2e\"\n" +
		"      name: \"ark\"\n" +
		"      model_client_config:\n" +
		"        client_provider: \"OpenAI\"\n" +
		"        api_base: \"" + apiBase + "\"\n" +
		"        api_key: \"" + apiKey + "\"\n" +
		"        model_name: \"" + modelName + "\"\n" +
		"        verify_ssl: false\n" +
		"        timeout: 300\n" +
		"      model_config_obj:\n" +
		"        model_name: \"" + modelName + "\"\n" +
		"      is_default: true\n"
	cfgDir := filepath.Join(s.dataDir, "config")
	s.Require().NoError(os.MkdirAll(cfgDir, 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(configYaml), 0o600))
}

// startAppProcess 以 app 模式拉起真实进程并等端口监听。
func (s *StaleAskUserE2ESuite) startAppProcess() {
	cmd := exec.Command(s.binPath, "app",
		"--host", "127.0.0.1",
		"--port", fmt.Sprintf("%d", s.wsPort),
		"--no-browser")
	cmd.Dir = repoRoot(s.T())
	cmd.Env = append(os.Environ(),
		"UAPCLAW_DATA_DIR="+s.dataDir,
		"UAPCLAW_CONFIG_YAML="+filepath.Join(s.dataDir, "config", "config.yaml"),
		"UAPCLAW_RESOURCES_DIR="+filepath.Join(repoRoot(s.T()), "resources"),
		"UAPCLAW_NO_BROWSER=1",
	)
	stderr, err := cmd.StderrPipe()
	s.Require().NoError(err)
	s.Require().NoError(cmd.Start(), "拉起 uapclaw app 失败")
	s.logPath = filepath.Join(s.dataDir, "app_stderr.log")
	logFile, ferr := os.OpenFile(s.logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if ferr == nil {
		_, _ = logFile.WriteString("\n===== app process start =====\n")
		go func() { _, _ = io.Copy(logFile, stderr); _ = logFile.Close() }()
	}
	s.stop = func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	}
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", s.wsPort), time.Second)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	s.T().Fatalf("uapclaw app 60s 内未监听端口 %d；日志：%s", s.wsPort, s.readLogTail())
}

// dialWS 连接 /ws 并等待 connection.ack。
func (s *StaleAskUserE2ESuite) dialWS() *websocket.Conn {
	conn, _, err := websocket.DefaultDialer.Dial(fmt.Sprintf("ws://127.0.0.1:%d/ws", s.wsPort), nil)
	s.Require().NoError(err, "WS 连接失败")
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, data, err := conn.ReadMessage()
		if err != nil {
			break
		}
		if strings.Contains(string(data), "connection.ack") {
			_ = conn.SetReadDeadline(time.Time{})
			return conn
		}
	}
	s.T().Fatal("20s 内未收到 connection.ack")
	return nil
}

// freePort 取空闲端口。
func (s *StaleAskUserE2ESuite) freePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// ──────────────────────────── WS 协议辅助 ────────────────────────────

// createSession 经 WS session.create 创建持久化会话并返回 session_id。
func (s *StaleAskUserE2ESuite) createSession(conn *websocket.Conn) string {
	reqID := "req-create-1"
	frame := map[string]any{
		"type":   "req",
		"id":     reqID,
		"method": "session.create",
		"params": map[string]any{
			"create_token":    fmt.Sprintf("e2e-create-%d", time.Now().UnixNano()),
			"mode":            "agent",
			"persist_session": true,
		},
	}
	raw, err := json.Marshal(frame)
	s.Require().NoError(err)
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, raw))
	var sessionID string
	s.collectFrames(conn, 30*time.Second, func(frame map[string]any) bool {
		s.T().Logf("session.create 帧: %s", staleTruncateJSON(frame, 800))
		if staleFid(frame) == reqID {
			if payload, ok := frame["payload"].(map[string]any); ok {
				sessionID, _ = payload["session_id"].(string)
				if sessionID == "" {
					sessionID, _ = payload["sessionId"].(string)
				}
			}
			return true
		}
		return false
	})
	s.Require().NotEmpty(sessionID, "session.create 未返回 session_id")
	return sessionID
}

// sendChatSend 发送 chat.send 请求。
func (s *StaleAskUserE2ESuite) sendChatSend(conn *websocket.Conn, reqID, sessionID string, params map[string]any) {
	params["session_id"] = sessionID
	frame := map[string]any{
		"type":   "req",
		"id":     reqID,
		"method": "chat.send",
		"params": params,
	}
	raw, err := json.Marshal(frame)
	s.Require().NoError(err)
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, raw))
}

// collectFrames 读取 WS 帧直到 stop 返回 true 或超时，返回收集内容日志摘要。
func (s *StaleAskUserE2ESuite) collectFrames(
	conn *websocket.Conn, timeout time.Duration, stop func(map[string]any) bool,
) []string {
	var out []string
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(deadline)
		_, data, err := conn.ReadMessage()
		if err != nil {
			break
		}
		text := string(data)
		out = append(out, text)
		var frame map[string]any
		if json.Unmarshal(data, &frame) != nil {
			continue
		}
		if stop(frame) {
			break
		}
	}
	return out
}

// fid 取帧 id。
func staleFid(frame map[string]any) string {
	id, _ := frame["id"].(string)
	return id
}

// eventName 取事件名（event 或 payload.event_type）。
func staleEventName(frame map[string]any) string {
	if evt, _ := frame["event"].(string); evt != "" {
		return evt
	}
	if payload, ok := frame["payload"].(map[string]any); ok {
		if evt, _ := payload["event_type"].(string); evt != "" {
			return evt
		}
	}
	return ""
}

// extractAskUserRequestID 从 chat.ask_user_question 帧取交互 request_id。
func extractAskUserRequestID(frame map[string]any) string {
	payload, _ := frame["payload"].(map[string]any)
	if payload == nil {
		return ""
	}
	for _, key := range []string{"request_id", "interrupt_id"} {
		if v, _ := payload[key].(string); v != "" {
			return v
		}
	}
	if v, _ := payload["id"].(string); v != "" {
		return v
	}
	return ""
}

// extractAskUserQuestion 从 chat.ask_user_question 帧提取首个问题文本。
func extractAskUserQuestion(frame map[string]any) string {
	payload, _ := frame["payload"].(map[string]any)
	if payload == nil {
		return ""
	}
	questions, _ := payload["questions"].([]any)
	if len(questions) == 0 {
		return ""
	}
	first, _ := questions[0].(map[string]any)
	if first == nil {
		return ""
	}
	q, _ := first["question"].(string)
	return q
}

// extractFinalText 从 chat.final 帧提取正文。
func extractFinalText(frame map[string]any) string {
	payload, _ := frame["payload"].(map[string]any)
	if payload == nil {
		return ""
	}
	if content, _ := payload["content"].(string); content != "" {
		return content
	}
	if text, _ := payload["text"].(string); text != "" {
		return text
	}
	return ""
}

// extractErrorText 从 chat.error 帧提取错误文案。
func extractErrorText(frame map[string]any) string {
	payload, _ := frame["payload"].(map[string]any)
	if payload == nil {
		return ""
	}
	if msg, _ := payload["error"].(string); msg != "" {
		return msg
	}
	msg, _ := payload["message"].(string)
	return msg
}

// readLogTail 读取子进程日志尾部。
func (s *StaleAskUserE2ESuite) readLogTail() string {
	if s.logPath == "" {
		return ""
	}
	data, _ := os.ReadFile(s.logPath)
	text := string(data)
	if len(text) > 4000 {
		return text[len(text)-4000:]
	}
	return text
}

// truncateJSON 序列化截断日志。
func staleTruncateJSON(v any, limit int) string {
	encoded, err := json.Marshal(v)
	if err != nil {
		return "<marshal error>"
	}
	text := string(encoded)
	if len(text) <= limit {
		return text
	}
	return text[:limit] + "...<truncated>"
}

// payloadString 取 payload 字符串字段。
func payloadString(frame map[string]any, key string) string {
	payload, _ := frame["payload"].(map[string]any)
	if payload == nil {
		return ""
	}
	v, _ := payload[key].(string)
	return v
}

// payloadBool 取 payload 布尔字段。
func payloadBool(frame map[string]any, key string) bool {
	payload, _ := frame["payload"].(map[string]any)
	if payload == nil {
		return false
	}
	v, _ := payload[key].(bool)
	return v
}
