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
		entry("mdl_m2", "m2", false)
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
	go func() {
		data, _ := io.ReadAll(stderr)
		if len(data) > 0 {
			s.T().Logf("uapclaw stderr: %s", string(data))
		}
	}()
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
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		frame := s.readFrame(conn, 30*time.Second)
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
