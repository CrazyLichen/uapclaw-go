//go:build integration

// 会话模型选择真实进程 WS 端到端套件。
//
// 复现并拦截 2026-12-26 缺陷：界面切模型（session.selection.set）后聊天
// 仍用第一次配置的模型——写链落盘但每轮解析不消费 store（读路径断链）。
// 全链：真实 uapclaw 进程（app 模式：Gateway+AgentServer 同进程）
// ← gorilla WS（req/res/event 帧）→ session.selection.set → chat.send
// → 假 OpenAI SSE 端点记录请求体 model 字段（实际使用模型的直接证据）。
// 对齐 Python: interface_deep.py:8629-8646 个人版 get_session_model_selection 段。
package webprocesse2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/suite"

	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ModelSelectionWSSuite 真实进程 + WS 的会话模型选择端到端。
type ModelSelectionWSSuite struct {
	isuite.BaseIntegrationSuite
	// binPath 构建好的 uapclaw 二进制路径
	binPath string
	// dataDir 本套件专用的数据目录
	dataDir string
	// llmMu 保护 llmModels
	llmMu sync.Mutex
	// llmChats 假 LLM 端点收到的聊天请求 model 字段（按到达顺序）。
	// 仅记录携带用户 query 文本的请求：启动期模态 warmup 探针也会请求各模型，
	// 不滤会把「切换后用了 m2」打假绿。
	llmChats []string
	// llmServer 假 OpenAI SSE 端点
	llmServer *httptest.Server
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestModelSelectionWSSuite 运行本套件。
func TestModelSelectionWSSuite(t *testing.T) {
	suite.Run(t, new(ModelSelectionWSSuite))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// SetupSuite 构建真实二进制、起假 LLM 端点、准备隔离数据目录。
func (s *ModelSelectionWSSuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()
	s.binPath = filepath.Join(s.T().TempDir(), "uapclaw")
	s.buildUapclaw()
	s.startFakeLLM()
	s.dataDir = s.T().TempDir()
}

// TearDownSuite 收尾假端点。
func (s *ModelSelectionWSSuite) TearDownSuite() {
	if s.llmServer != nil {
		s.llmServer.Close()
	}
}

// buildUapclaw 构建 uapclaw 二进制。本机 libmupdf 链接缺 8 个伴生库
// （pkg-config 只吐 -lmupdf），裸构建失败时按 kb-frontend-batch-pitfalls
// 坑 2 补 CGO_LDFLAGS 重试；CI 环境裸构建即成功，不受影响。
func (s *ModelSelectionWSSuite) buildUapclaw() {
	// 外部指定二进制（UAPCLAW_E2E_BIN）：对着既有发布版（如 dist 0.6.1）复现缺陷，
	// 跳过本仓构建。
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
		// 机器环境兜底：mupdf 伴生库（勿加 -lcurl/-lssl，系统无 .so symlink）
		s.Require().NoError(build("-lfreetype -lz -ljbig2dec -lopenjp2 -lgumbo -ljpeg -lharfbuzz -lmujs -lm"),
			"构建 uapclaw 失败（裸构建与补库重试均失败）")
	}
}

// startFakeLLM 起 OpenAI 兼容假端点：记录每条请求的 model 字段，回 SSE 文本帧。
func (s *ModelSelectionWSSuite) startFakeLLM() {
	s.llmServer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &payload)
		s.llmMu.Lock()
		if bytes.Contains(body, []byte("你好")) {
			s.llmChats = append(s.llmChats, payload.Model)
		}
		s.llmMu.Unlock()
		// FAKE_LLM_DELAY_MS：制造稳定"轮内"窗口（排查轮内转发 RPC 静默用）
		if d, derr := time.ParseDuration(os.Getenv("FAKE_LLM_DELAY_MS") + "ms"); derr == nil && d > 0 {
			time.Sleep(d)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flusher", http.StatusInternalServerError)
			return
		}
		for _, frame := range []string{
			`data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"好的"},"finish_reason":null}]}`,
			`data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`,
			"data: [DONE]",
		} {
			_, _ = fmt.Fprintln(w, frame)
			flusher.Flush()
		}
	}))
}

// writeModelConfig 落隔离 config.yaml：双模型（m1 默认/mdl_m1、m2/mdl_m2）
// 同指假端点，defaults 条目带 model_id 供 ModelCatalog 按 ID 索引。
func (s *ModelSelectionWSSuite) writeModelConfig() {
	entry := func(modelID, name string, isDefault bool) string {
		cfg := "    - model_id: \"" + modelID + "\"\n" +
			"      name: \"" + name + "\"\n" +
			"      model_client_config:\n" +
			"        client_provider: \"OpenAI\"\n" +
			"        api_base: \"" + s.llmServer.URL + "\"\n" +
			"        api_key: \"test-key\"\n" +
			"        model_name: \"" + name + "\"\n" +
			"        verify_ssl: false\n"
		if isDefault {
			cfg += "      is_default: true\n"
		}
		return cfg
	}
	configYaml := "models:\n" +
		"  defaults:\n" +
		entry("mdl_m1", "m1", true) +
		entry("mdl_m2", "m2", false) +
		entry("mdl_m3", "m3", false)
	cfgDir := filepath.Join(s.dataDir, "config")
	s.Require().NoError(os.MkdirAll(cfgDir, 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(configYaml), 0o600))
}

// startAppProcess 以 app 模式拉起真实进程（Gateway+AgentServer 同进程，HTTP+WS）。
// 返回 stop 函数（调用方 defer）。
func (s *ModelSelectionWSSuite) startAppProcess(port int) (stop func()) {
	cmd := exec.Command(s.binPath, "app",
		"--host", "127.0.0.1",
		"--port", fmt.Sprintf("%d", port),
		"--no-browser")
	cmd.Dir = repoRoot(s.T())
	cmd.Env = append(os.Environ(),
		"UAPCLAW_DATA_DIR="+s.dataDir,
		"UAPCLAW_CONFIG_YAML="+filepath.Join(s.dataDir, "config", "config.yaml"),
		"UAPCLAW_NO_BROWSER=1",
	)
	stderr, _ := cmd.StderrPipe()
	s.Require().NoError(cmd.Start(), "拉起 uapclaw app 失败")
	if f, ferr := os.Create("/tmp/uapclaw_app_stderr.log"); ferr == nil {
		go func() { _, _ = io.Copy(f, stderr); _ = f.Close() }()
	} else {
		go func() { _, _ = io.ReadAll(stderr) }()
	}
	stop = func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}
	// 探活：端口可即连视为就绪（对齐 gateway-itest 端口冲突经验的探活+等待）
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
		if err == nil {
			_ = conn.Close()
			return stop
		}
		time.Sleep(200 * time.Millisecond)
	}
	stop()
	s.T().Fatalf("uapclaw app 60s 内未监听端口 %d", port)
	return stop
}

// dialWS 连接 /ws 并等待 connection.ack 握手帧。
func (s *ModelSelectionWSSuite) dialWS(port int) *websocket.Conn {
	wsURL := fmt.Sprintf("ws://127.0.0.1:%d/ws", port)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	s.Require().NoError(err, "WS 连接失败")
	// 读到 connection.ack 前，握手帧之外的帧一律吞掉
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, data, err := conn.ReadMessage()
		if err != nil {
			break
		}
		if strings.Contains(string(data), "connection.ack") {
			return conn
		}
	}
	s.T().Fatal("15s 内未收到 connection.ack")
	return nil
}

// sendReq 发一帧 req。session_id 必须进 params（web_connect.go 读
// params["session_id"]，顶层字段会被忽略并回落连接级默认会话）。
func (s *ModelSelectionWSSuite) sendReq(conn *websocket.Conn, reqID, method, sessionID string, params map[string]any) {
	if params == nil {
		params = map[string]any{}
	}
	params["session_id"] = sessionID
	frame := map[string]any{
		"type": "req", "id": reqID, "method": method, "params": params,
	}
	data, err := json.Marshal(frame)
	s.Require().NoError(err)
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, data))
}

// readFrame 读一帧。
func (s *ModelSelectionWSSuite) readFrame(conn *websocket.Conn, wait time.Duration) map[string]any {
	_ = conn.SetReadDeadline(time.Now().Add(wait))
	_, data, err := conn.ReadMessage()
	s.Require().NoError(err, "读 WS 帧失败")
	var frame map[string]any
	s.Require().NoError(json.Unmarshal(data, &frame))
	return frame
}

// awaitRes 等指定 reqID 的 res 帧（途中的 event 帧丢弃）。
func (s *ModelSelectionWSSuite) awaitRes(conn *websocket.Conn, reqID string) map[string]any {
	return s.awaitResWait(conn, reqID, 30*time.Second)
}

// awaitResWait 同 awaitRes，等待时长可调：轮内发起的 RPC 在 server 侧
// 单消费循环被流式收尾占住时，res 可能滞后到流尾之后才回，30s 不够。
func (s *ModelSelectionWSSuite) awaitResWait(conn *websocket.Conn, reqID string, wait time.Duration) map[string]any {
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		frame := s.readFrame(conn, wait)
		if frame["type"] == "res" && frame["id"] == reqID {
			return frame
		}
	}
	s.T().Fatalf("30s 内未收到 req %s 的 res 帧", reqID)
	return nil
}

// llmModelsSeen 返回假端点收到的 model 序列快照。
func (s *ModelSelectionWSSuite) llmModelsSeen() []string {
	s.llmMu.Lock()
	defer s.llmMu.Unlock()
	out := make([]string, len(s.llmChats))
	copy(out, s.llmChats)
	return out
}

// awaitLLMModel 等假端点出现指定 model 的请求（chat 轮异步完成）。
func (s *ModelSelectionWSSuite) awaitLLMModel(model string) {
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		for _, seen := range s.llmModelsSeen() {
			if seen == model {
				return
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	s.T().Fatalf("90s 内假 LLM 端点未收到 model=%s 的请求；实际收到 %v", model, s.llmModelsSeen())
}

// freePort 取一个可用端口。
func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("取空闲端口失败: %v", err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	if err := l.Close(); err != nil {
		t.Fatalf("释放探活端口失败: %v", err)
	}
	return port
}

// repoRoot 仓库根（对齐 processcli 的定位方式）。
func repoRoot(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		t.Fatalf("定位仓库根失败: %v", err)
	}
	return filepath.Dir(strings.TrimSpace(string(out)))
}

// ──────────────────────────── 用例 ────────────────────────────

// sessionSelection 读取元数据里的 model_selection.id（缺省空串）。
func sessionSelection(meta map[string]any) string {
	sel, _ := meta["model_selection"].(map[string]any)
	if sel == nil {
		return ""
	}
	id, _ := sel["id"].(string)
	return id
}

// awaitMetadata 读回 session.get_metadata（cache_bust 语义：直读盘），
// 等待 model_selection.id 变为 want（写链经异步队列/并发合并需要短暂等待）。
func (s *ModelSelectionWSSuite) awaitMetadata(conn *websocket.Conn, reqID, sessionID, want string) map[string]any {
	deadline := time.Now().Add(30 * time.Second)
	var last map[string]any
	for time.Now().Before(deadline) {
		s.sendReq(conn, reqID, "session.get_metadata", sessionID, nil)
		res := s.awaitRes(conn, reqID)
		s.Require().Equal(true, res["ok"], "session.get_metadata 应成功: %v", res)
		payload, _ := res["payload"].(map[string]any)
		if payload != nil && sessionSelection(payload) == want {
			return payload
		}
		last = payload
		time.Sleep(300 * time.Millisecond)
	}
	s.T().Fatalf("30s 内 get_metadata 未读到 model_selection=%s；实际 %v", want, last)
	return nil
}

// awaitSessionList 读回 session.list，返回指定会话的投影行。
func (s *ModelSelectionWSSuite) awaitSessionList(conn *websocket.Conn, reqID, sessionID string) map[string]any {
	s.sendReq(conn, reqID, "session.list", "", nil)
	res := s.awaitRes(conn, reqID)
	s.Require().Equal(true, res["ok"], "session.list 应成功: %v", res)
	payload, _ := res["payload"].(map[string]any)
	sessions, _ := payload["sessions"].([]any)
	for _, raw := range sessions {
		row, _ := raw.(map[string]any)
		if row != nil && row["session_id"] == sessionID {
			return row
		}
	}
	s.T().Fatalf("session.list 未找到会话 %s；payload=%v", sessionID, payload)
	return nil
}

// TestWS_反复切换读回一致 复现 2026-12-28 缺陷形态：切一次后显示/读回仍是旧值，
// 反复切换与后台数据不一致。全链真实进程：
// ①切 m2 → get_metadata 读回 mdl_m2；②聊天轮后读回仍 mdl_m2（轮次快照不回滚）；
// ③切回 m1 读回 mdl_m1；④再切 m2 读回 mdl_m2 且新轮用 m2；
// ⑤session.list 投影行 model_selection 与磁盘一致（前端展示的读端）。
func (s *ModelSelectionWSSuite) TestWS_反复切换读回一致() {
	s.writeModelConfig()
	port := freePort(s.T())
	stop := s.startAppProcess(port)
	defer stop()
	conn := s.dialWS(port)
	defer func() { _ = conn.Close() }()

	sid := "sess_ws_toggle"

	// ①默认轮：m1
	s.sendReq(conn, "t-chat0", "chat.send", sid, map[string]any{"query": "你好"})
	s.awaitRes(conn, "t-chat0")
	s.awaitLLMModel("m1")

	// ②切 m2 → 读回 mdl_m2
	s.sendReq(conn, "t-sel1", "session.selection.set", sid, map[string]any{
		"model_selection": map[string]any{"type": "model", "id": "mdl_m2"},
	})
	s.Require().Equal(true, s.awaitRes(conn, "t-sel1")["ok"])
	s.awaitMetadata(conn, "t-meta1", sid, "mdl_m2")

	// ③聊天轮后读回仍 mdl_m2（修复前：轮次快照回滚到入队时刻旧值）
	s.sendReq(conn, "t-chat1", "chat.send", sid, map[string]any{"query": "你好"})
	s.awaitRes(conn, "t-chat1")
	s.awaitLLMModel("m2")
	s.awaitMetadata(conn, "t-meta2", sid, "mdl_m2")

	// ④切回 m1 → 读回 mdl_m1 → 新轮用 m1
	s.sendReq(conn, "t-sel2", "session.selection.set", sid, map[string]any{
		"model_selection": map[string]any{"type": "model", "id": "mdl_m1"},
	})
	s.Require().Equal(true, s.awaitRes(conn, "t-sel2")["ok"])
	s.awaitMetadata(conn, "t-meta3", sid, "mdl_m1")
	s.sendReq(conn, "t-chat2", "chat.send", sid, map[string]any{"query": "你好"})
	s.awaitRes(conn, "t-chat2")
	s.awaitLLMModel("m1")

	// ⑤再切 m2 → 读回 mdl_m2 → 新轮用 m2
	s.sendReq(conn, "t-sel3", "session.selection.set", sid, map[string]any{
		"model_selection": map[string]any{"type": "model", "id": "mdl_m2"},
	})
	s.Require().Equal(true, s.awaitRes(conn, "t-sel3")["ok"])
	s.awaitMetadata(conn, "t-meta4", sid, "mdl_m2")
	s.sendReq(conn, "t-chat3", "chat.send", sid, map[string]any{"query": "你好"})
	s.awaitRes(conn, "t-chat3")
	s.awaitLLMModel("m2")

	// ⑥session.list 投影（前端 setCurrentSession 的数据源）一致
	row := s.awaitSessionList(conn, "t-list", sid)
	s.Require().Equal("mdl_m2", sessionSelection(row),
		"session.list 投影 model_selection 应与磁盘一致: %v", row)
}

// TestWS_新建会话带选择的请求级解析 复现 2026-12-28 用户症状的另一半：
// 新建会话（先切模型再发首条消息）时前端不发 session.selection.set，选择走
// session.create/chat.send 的 params["model_selection"]（Python :8612-8627
// 请求级分支）——Go 该分支挂账未实现，后端将回落默认模型 m1，与界面显示 m2 不一致。
// ①session.create 携带 model_selection=mdl_m2 → 首轮聊天应使用 m2；
// ②已有会话 chat.send 携带 params.model_selection=mdl_m2 → 应使用 m2。
func (s *ModelSelectionWSSuite) TestWS_新建会话带选择的请求级解析() {
	s.writeModelConfig()
	port := freePort(s.T())
	stop := s.startAppProcess(port)
	defer stop()
	conn := s.dialWS(port)
	defer func() { _ = conn.Close() }()

	// ①新建会话携带选择
	s.sendReq(conn, "n-create", "session.create", "", map[string]any{
		"model_selection": map[string]any{"type": "model", "id": "mdl_m2"},
		"title":           "带选择的新会话",
		"create_token":    "itest-create-token",
	})
	res := s.awaitRes(conn, "n-create")
	s.Require().Equal(true, res["ok"], "session.create 应成功: %v", res)
	payload, _ := res["payload"].(map[string]any)
	sessionID := ""
	if payload != nil {
		if v, ok := payload["session_id"].(string); ok {
			sessionID = v
		} else if sess, ok := payload["session"].(map[string]any); ok {
			sessionID, _ = sess["session_id"].(string)
		}
	}
	s.Require().NotEqual("", sessionID, "session.create 应返回会话 id: %v", payload)

	// 首轮聊天：UI 契约=用会话创建时携带的 m2
	s.sendReq(conn, "n-chat1", "chat.send", sessionID, map[string]any{"query": "你好"})
	s.awaitRes(conn, "n-chat1")
	s.awaitLLMModel("m2")

	// ②已有会话 chat.send 请求级选择（无会话级 store 落盘）
	s.sendReq(conn, "n-chat2", "chat.send", sessionID, map[string]any{
		"query":           "你好",
		"model_selection": map[string]any{"type": "model", "id": "mdl_m1"},
	})
	s.awaitRes(conn, "n-chat2")
	s.awaitLLMModel("m1")
}

// TestWS_切模型后新轮使用选择模型 全链端到端：
// ①默认会话聊天 → 假端点收到 m1；
// ②session.selection.set 切到 mdl_m2 → 同会话再聊 → 假端点收到 m2
// （缺陷复现形态：修复前恒为 m1）；
// ③无选择的新会话聊天 → 仍 m1（store 不串会话）。
func (s *ModelSelectionWSSuite) TestWS_切模型后新轮使用选择模型() {
	s.writeModelConfig()
	port := freePort(s.T())
	stop := s.startAppProcess(port)
	defer stop()
	conn := s.dialWS(port)
	defer func() { _ = conn.Close() }()

	// ①默认会话：m1
	s.sendReq(conn, "r-chat-def", "chat.send", "sess_ws_default", map[string]any{"query": "你好"})
	s.awaitRes(conn, "r-chat-def")
	s.awaitLLMModel("m1")

	// ②切换模型（session.selection.set）后同会话聊天：m2
	s.sendReq(conn, "r-sel-set", "session.selection.set", "sess_ws_sel", map[string]any{
		"session_id":      "sess_ws_sel",
		"model_selection": map[string]any{"type": "model", "id": "mdl_m2"},
	})
	res := s.awaitRes(conn, "r-sel-set")
	s.Require().Equal(true, res["ok"], "session.selection.set 应成功")
	s.sendReq(conn, "r-chat-sel", "chat.send", "sess_ws_sel", map[string]any{"query": "你好"})
	s.awaitRes(conn, "r-chat-sel")
	s.awaitLLMModel("m2")

	// ③无选择的新会话：仍 m1（选择只作用于写入的会话）
	s.sendReq(conn, "r-chat-new", "chat.send", "sess_ws_fresh", map[string]any{"query": "你好"})
	s.awaitRes(conn, "r-chat-new")
	s.awaitLLMModel("m1")
}

// TestWS_轮内切换响应结束后读回不回滚 覆盖轮内切换与响应结束后的读回链：
// 前端响应结束 effect（App.tsx prevProcessing→loadSessionMetadata→
// restoreSessionModelSelection）经 session.get_metadata / session.list 还原
// 显示，任何一条回滚旧值都会让界面显示回到切换前模型。
func (s *ModelSelectionWSSuite) TestWS_轮内切换响应结束后读回不回滚() {
	s.writeModelConfig()
	port := freePort(s.T())
	stop := s.startAppProcess(port)
	defer stop()
	conn := s.dialWS(port)
	defer func() { _ = conn.Close() }()

	sid := "sess_midturn"

	// ①首轮 m1（会话开始模型）
	s.sendReq(conn, "m-chat0", "chat.send", sid, map[string]any{"query": "你好"})
	s.awaitRes(conn, "m-chat0")
	s.awaitLLMModel("m1")

	// ②切 m2（会话开始时的选择）→ 第二条消息发送
	s.sendReq(conn, "m-sel1", "session.selection.set", sid, map[string]any{
		"model_selection": map[string]any{"type": "model", "id": "mdl_m2"},
	})
	s.Require().Equal(true, s.awaitRes(conn, "m-sel1")["ok"])
	// ③先发消息，以 LLM 已收到 m2 请求为"轮在进行"锚点，轮内切 m1
	//（chat.send 的 res 在流结束时才回，切模型必须发生在 awaitRes 之前）
	s.sendReq(conn, "m-chat1", "chat.send", sid, map[string]any{"query": "你好"})
	s.awaitLLMModel("m2")
	// 轮内切 m1（chat.send 的 res 是即时 ack，后续帧消费由 sel2 的 awaitRes
	// 顺带完成——不再单独 awaitRes(m-chat1)，否则 ack 被消费后等待假超时）
	s.sendReq(conn, "m-sel2", "session.selection.set", sid, map[string]any{
		"model_selection": map[string]any{"type": "model", "id": "mdl_m1"},
	})
	s.Require().Equal(true, s.awaitRes(conn, "m-sel2")["ok"],
		"轮内 session.selection.set 应成功")

	// ④等响应结束（连续两次 is_processing=false，落史/元数据联动完成）后读回——
	// 前端响应结束 effect 就是此时 loadSessionMetadata → restoreSessionModelSelection
	pollN := 0
	idleStreak := 0
	deadline := time.Now().Add(60 * time.Second)
	var finalMeta map[string]any
	for time.Now().Before(deadline) {
		pollN++
		id := fmt.Sprintf("m-meta-%d", pollN)
		s.sendReq(conn, id, "session.get_metadata", sid, nil)
		res := s.awaitRes(conn, id)
		payload, _ := res["payload"].(map[string]any)
		if payload != nil {
			if proc, _ := payload["is_processing"].(bool); !proc {
				idleStreak++
				if idleStreak >= 2 {
					finalMeta = payload
					break
				}
			} else {
				idleStreak = 0
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	s.Require().NotNil(finalMeta, "60s 内未等到轮次结束")
	s.Require().Equal("mdl_m1", sessionSelection(finalMeta),
		"响应结束后 session.get_metadata 读回应保持轮内切换值 mdl_m1: %v", finalMeta)

	// ⑤session.list 投影（前端工作区列表数据源）同样不回滚
	row := s.awaitSessionList(conn, "m-list", sid)
	s.Require().Equal("mdl_m1", sessionSelection(row),
		"响应结束后 session.list 投影不回滚: %v", row)
}

// TestWS_消息间隙切换第二条响应后读回 复现 2026-12-28 用户实测序列：
// 新建会话 → 切 m2 → 发第一条消息（正常）→ 切 m3 → 发第二条消息 →
// 第二条响应结束后，界面回显退回第一条消息时的模型 m2。
// 前端在响应结束 effect 里 loadSessionMetadata → restoreSessionModelSelection，
// 读回链是 session.get_metadata / session.list；这里按同序列真实进程复现，
// 若任一读回链退回 m2 即复现用户所报缺陷。
func (s *ModelSelectionWSSuite) TestWS_消息间隙切换第二条响应后读回() {
	s.writeModelConfig()
	port := freePort(s.T())
	stop := s.startAppProcess(port)
	defer stop()
	conn := s.dialWS(port)
	defer func() { _ = conn.Close() }()

	sid := "sess_gap_switch"

	// ① 切 m2（新建会话首次切换）
	s.sendReq(conn, "g-sel1", "session.selection.set", sid, map[string]any{
		"model_selection": map[string]any{"type": "model", "id": "mdl_m2"},
	})
	s.Require().Equal(true, s.awaitRes(conn, "g-sel1")["ok"])

	// ② 发第一条消息：应走 m2
	s.sendReq(conn, "g-chat1", "chat.send", sid, map[string]any{"query": "你好"})
	s.Require().Equal(true, s.awaitRes(conn, "g-chat1")["ok"])
	s.awaitLLMModel("m2")

	// ③ 等第一条响应完全结束（is_processing=false 稳定）
	s.awaitIdle(conn, sid, "g-idle1")

	// ④ 切 m3（第二条消息前切换）
	s.sendReq(conn, "g-sel2", "session.selection.set", sid, map[string]any{
		"model_selection": map[string]any{"type": "model", "id": "mdl_m3"},
	})
	s.Require().Equal(true, s.awaitRes(conn, "g-sel2")["ok"])
	s.Require().Equal("mdl_m3", s.readSelection(conn, sid, "g-meta1"), "切换后立即读回应为 mdl_m3")

	// ⑤ 发第二条消息：应走 m3
	s.sendReq(conn, "g-chat2", "chat.send", sid, map[string]any{"query": "你好"})
	s.Require().Equal(true, s.awaitRes(conn, "g-chat2")["ok"])
	s.awaitLLMModel("m3")

	// ⑥ 等第二条响应完全结束，立即读回——前端此刻还原显示
	s.awaitIdle(conn, sid, "g-idle2")
	s.Require().Equal("mdl_m3", s.readSelection(conn, sid, "g-meta2"),
		"第二条响应结束后 get_metadata 读回应保持 mdl_m3（不退回 m2）")

	// ⑦ session.list 投影（工作区列表数据源）同样不退回
	row := s.awaitSessionList(conn, "g-list", sid)
	s.Require().Equal("mdl_m3", sessionSelection(row),
		"第二条响应结束后 session.list 投影保持 mdl_m3: %v", row)
}

// awaitIdle 轮询直到会话 is_processing 稳定为 false（先观察到 processing 再等结束）。
func (s *ModelSelectionWSSuite) awaitIdle(conn *websocket.Conn, sessionID, reqPrefix string) {
	// chat.send 的 res 在流结束时才回，因此轮询开始时轮次多半已结束；
	// 连续两次 is_processing=false 即认为落史/元数据联动已完成。
	pollN := 0
	idleStreak := 0
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		pollN++
		id := fmt.Sprintf("%s-%d", reqPrefix, pollN)
		s.sendReq(conn, id, "session.get_metadata", sessionID, nil)
		res := s.awaitRes(conn, id)
		payload, _ := res["payload"].(map[string]any)
		if payload != nil {
			if proc, _ := payload["is_processing"].(bool); !proc {
				idleStreak++
				if idleStreak >= 2 {
					return
				}
			} else {
				idleStreak = 0
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	s.Require().FailNow("60s 内未等到轮次结束")
}

// readSelection 读取当前会话元数据的 model_selection.id。
func (s *ModelSelectionWSSuite) readSelection(conn *websocket.Conn, sessionID, reqID string) string {
	s.sendReq(conn, reqID+"-once", "session.get_metadata", sessionID, nil)
	res := s.awaitRes(conn, reqID+"-once")
	payload, _ := res["payload"].(map[string]any)
	return sessionSelection(payload)
}

// TestWS_请求级params选择真实前端形态 复现 2026-12-15 用户实测根因：
// web 前端切模型不发 session.selection.set，只把 model_selection 随下一条
// chat.send params 带上。Python _requested_model_name 个人版分支步骤①
// （interface_deep.py:8614-8627）消费 params.model_selection，优先于会话
// store 与 legacy model_name；此前 Go 缺此步导致切换后第一条消息永远用
// 旧模型（切换总是慢一拍生效）。
func (s *ModelSelectionWSSuite) TestWS_请求级params选择真实前端形态() {
	s.writeModelConfig()
	port := freePort(s.T())
	stop := s.startAppProcess(port)
	defer stop()
	conn := s.dialWS(port)
	defer func() { _ = conn.Close() }()

	sid := "sess_params_sel"

	// ①不带选择的默认轮：m1
	s.sendReq(conn, "ps-chat0", "chat.send", sid, map[string]any{"query": "你好"})
	s.Require().Equal(true, s.awaitRes(conn, "ps-chat0")["ok"])
	s.awaitLLMModel("m1")

	// ②params 带 model_selection=mdl_m2：主轮走 m2
	s.sendReq(conn, "ps-chat1", "chat.send", sid, map[string]any{
		"query":            "你好",
		"model_selection": map[string]any{"type": "model", "id": "mdl_m2"},
	})
	s.Require().Equal(true, s.awaitRes(conn, "ps-chat1")["ok"])
	s.awaitLLMModel("m2")

	// ③再切回：params 带 mdl_m3 → 立即生效（此前慢一拍用 m2）
	s.sendReq(conn, "ps-chat2", "chat.send", sid, map[string]any{
		"query":            "你好",
		"model_selection": map[string]any{"type": "model", "id": "mdl_m3"},
	})
	s.Require().Equal(true, s.awaitRes(conn, "ps-chat2")["ok"])
	s.awaitLLMModel("m3")
}
