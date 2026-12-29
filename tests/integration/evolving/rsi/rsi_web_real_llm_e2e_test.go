//go:build integration && llm

// 真实进程 + 真实 LLM 的 RSI 完整流程 e2e：构建并拉起 `uapclaw app`
// （Gateway + AgentServer 同进程，真实 HTTP/WS 服务），经 WebSocket 调 RSI
// 接口完成 数据集校验 → 创建 HARNESS 实验（新工作区自动走内置 native Agent
// 基线）→ 启动训练（真 singleharness 引擎 + 真 TeamEvaluator/判分 + 真实
// LLM）→ 轮询终态 COMPLETED → 树/报告/用量/产物预览查询。
//
// 运行方式（先注入真实模型凭据）：
//
//	LLM_API_KEY=*** LLM_MODEL_NAME=deepseek-v4.1-flash \
//	LLM_API_BASE=https://ark.cn-beijing.volces.com/api/coding/v3 \
//	go test -tags "sqlite_fts5 test integration llm" \
//	  ./tests/integration/evolving/rsi/ -run TestRsiWebRealLLMSuite -count=1 -v
package rsi

import (
	"context"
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
)

// ──────────────────────────── 结构体 ────────────────────────────

// RsiWebRealLLMSuite 真实 uapclaw 进程 + 真实 LLM 的 RSI 端到端套件。
type RsiWebRealLLMSuite struct {
	suite.Suite
	binPath string
	dataDir string
	homeDir string
	port    int
	stop    func()
	conn    *websocket.Conn
	sid     string
	events  []map[string]any
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestRsiWebRealLLMSuite 套件入口。
func TestRsiWebRealLLMSuite(t *testing.T) {
	suite.Run(t, new(RsiWebRealLLMSuite))
}

// SetupSuite 构建/定位 uapclaw 二进制并准备隔离目录。
func (s *RsiWebRealLLMSuite) SetupSuite() {
	if os.Getenv("LLM_API_KEY") == "" {
		s.T().Skip("需要 LLM_API_KEY 环境变量，跳过真实 LLM RSI e2e")
	}
	s.binPath = os.Getenv("UAPCLAW_E2E_BIN")
	if s.binPath == "" {
		s.binPath = filepath.Join(s.T().TempDir(), "uapclaw")
		cmd := exec.Command("go", "build", "-o", s.binPath, "./cmd/uapclaw/")
		cmd.Dir = rsiE2ERepoRoot(s.T())
		if out, err := cmd.CombinedOutput(); err != nil {
			s.T().Fatalf("构建 uapclaw 失败: %v\n%s", err, out)
		}
	}
	s.dataDir = s.T().TempDir()
	s.homeDir = s.T().TempDir()
}

// TearDownSuite 关闭进程。
func (s *RsiWebRealLLMSuite) TearDownSuite() {
	if s.stop != nil {
		s.stop()
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// TestRsiWebRealLLM_完整流程 创建→训练→完成→查询。
func (s *RsiWebRealLLMSuite) TestRsiWebRealLLM_完整流程() {
	t := s.T()
	modelName := envOrE2E("LLM_MODEL_NAME", "deepseek-v4.1-flash")
	apiBase := envOrE2E("LLM_API_BASE", "https://ark.cn-beijing.volces.com/api/coding/v3")
	apiKey := os.Getenv("LLM_API_KEY")
	provider := envOrE2E("LLM_MODEL_PROVIDER", "OpenAI")
	s.sid = "rsi-e2e-session"

	s.writeConfig(modelName, apiBase, apiKey, provider)
	dataset := filepath.Join(s.dataDir, "dataset.json")
	s.Require().NoError(os.WriteFile(dataset, []byte(`{
  "cases": [
    {
      "case_id": "c1",
      "input": "请回答：1+1等于几？只回答一个阿拉伯数字。",
      "reference": {
        "answer": "2"
      }
    }
  ]
}`), 0o644))

	s.port = rsiE2EFreePort(t)
	s.startApp()
	s.conn = s.dialWS()
	t.Cleanup(func() {
		if s.conn != nil {
			_ = s.conn.Close()
		}
	})

	// ① 数据集校验。
	validate := s.callRPC("validate", "rsi.dataset.validate", map[string]any{
		"input_file": dataset, "scenario": "HARNESS",
	})
	if ok, _ := validate["ok"].(bool); !ok {
		t.Fatalf("dataset.validate 失败: %v", validate)
	}
	vpayload, _ := validate["payload"].(map[string]any)
	if valid, _ := vpayload["valid"].(bool); !valid {
		t.Fatalf("dataset 应有效: %v", vpayload)
	}

	// ② 创建 HARNESS 实验（隔离 HOME 无任何已装/激活 Harness → 走内置基线）。
	created := s.callRPC("create", "rsi.task.create", map[string]any{
		"scenario": "HARNESS", "name": "rsi-real-llm-e2e", "input_file": dataset,
		"model_refs":        map[string]any{"optimizer": modelName, "tester": modelName},
		"max_iterations":    1,
		"evaluation_method": "llm_as_judge",
	})
	if ok, _ := created["ok"].(bool); !ok {
		t.Fatalf("task.create 失败: %v", created)
	}
	cpayload, _ := created["payload"].(map[string]any)
	taskID, _ := cpayload["task_id"].(string)
	if taskID == "" {
		t.Fatalf("task.create 未返回 task_id: %v", cpayload)
	}
	t.Logf("创建任务成功: %s（模型 %s）", taskID, modelName)

	// ③ 启动训练。
	started := s.callRPC("start", "rsi.training.start", map[string]any{"task_id": taskID})
	if ok, _ := started["ok"].(bool); !ok {
		t.Fatalf("training.start 失败: %v", started)
	}

	// ④ 轮询到终态 COMPLETED（真实 LLM 推理 + 判分可能较慢，给 15 分钟）。
	finalStatus := ""
	finalTask := map[string]any{}
	deadline := time.Now().Add(15 * time.Minute)
	pollCount := 0
	for time.Now().Before(deadline) {
		pollCount++
		got := s.callRPC(fmt.Sprintf("poll-%d", pollCount), "rsi.task.get", map[string]any{"task_id": taskID})
		payload, _ := got["payload"].(map[string]any)
		status, _ := payload["status"].(string)
		finalStatus = status
		finalTask = payload
		if status == "COMPLETED" {
			break
		}
		if status == "FAILED" || status == "TERMINATED" {
			t.Fatalf("任务终态异常: status=%s task=%v", status, payload)
		}
		time.Sleep(3 * time.Second)
	}
	if finalStatus != "COMPLETED" {
		s.dumpTask(taskID)
		t.Fatalf("15 分钟内未完成，最后状态=%s task=%v", finalStatus, finalTask)
	}
	t.Logf("任务完成: %s（轮询 %d 次）", taskID, pollCount)

	// ⑤ 树/报告/用量/产物查询全链。
	tree := s.callRPC("tree", "rsi.tree.get", map[string]any{"task_id": taskID})
	if ok, _ := tree["ok"].(bool); !ok {
		t.Fatalf("tree.get 失败: %v", tree)
	}
	treePayload, _ := tree["payload"].(map[string]any)
	rsiE2EAssertNonEmptySlice(t, treePayload["nodes"], "tree.nodes")
	if _, ok := treePayload["depth"]; !ok {
		t.Fatalf("tree.get 缺少 depth: %v", treePayload)
	}

	report := s.callRPC("report", "rsi.report.get", map[string]any{"task_id": taskID})
	if ok, _ := report["ok"].(bool); !ok {
		t.Fatalf("report.get 失败: %v", report)
	}
	reportPayload, _ := report["payload"].(map[string]any)
	if len(reportPayload) == 0 {
		t.Fatal("report.get 返回空载荷")
	}
	if status, _ := reportPayload["status"].(string); status != "" && status != "COMPLETED" {
		t.Logf("report status=%s（任务已 COMPLETED）", status)
	}

	usage := s.callRPC("usage", "rsi.usage.get", map[string]any{"task_id": taskID})
	if ok, _ := usage["ok"].(bool); !ok {
		t.Fatalf("usage.get 失败: %v", usage)
	}
	usagePayload, _ := usage["payload"].(map[string]any)
	usageSummary, _ := usagePayload["usage"].(map[string]any)
	tokens, _ := usageSummary["tokens"].(map[string]any)
	tokenTotal := rsiE2ENumber(tokens["input"]) + rsiE2ENumber(tokens["output"])
	if tokenTotal <= 0 {
		t.Fatalf("真实 LLM 用量应为正数，got usage=%v", usagePayload)
	}
	t.Logf("真实 LLM 用量: input=%.0f output=%.0f calls=%.0f",
		rsiE2ENumber(tokens["input"]), rsiE2ENumber(tokens["output"]),
		rsiE2ENumber(usageSummary["call_count"]))

	download := s.callRPC("download", "rsi.artifact.download", map[string]any{"task_id": taskID})
	if ok, _ := download["ok"].(bool); !ok {
		code, _ := download["code"].(string)
		if code == "ARTIFACT_NOT_FOUND" {
			// 基线首评已满足判分阈值时引擎提前结束、不产出候选产物，属正常终态。
			t.Logf("基线已达标无候选产物（%s），跳过产物下载/预览断言", code)
		} else {
			t.Fatalf("artifact.download 失败: %v", download)
		}
	} else {
		dlPayload, _ := download["payload"].(map[string]any)
		artifactPath, _ := dlPayload["path"].(string)
		if artifactPath == "" {
			t.Fatalf("artifact.download 缺少 path: %v", dlPayload)
		}
		isDir, _ := dlPayload["is_directory"].(bool)
		if !isDir {
			url, _ := dlPayload["download_url"].(string)
			token, _ := dlPayload["download_token"].(string)
			if !strings.Contains(url, "/file-api/download?token=") || token == "" {
				t.Fatalf("产物下载字段为空/形态错误: %v", dlPayload)
			}
			s.assertHTTPDownload(url)
		} else {
			files := s.callRPC("files", "rsi.artifact.files.list", map[string]any{
				"task_id": taskID, "path": artifactPath,
			})
			if ok, _ := files["ok"].(bool); !ok {
				t.Fatalf("artifact.files.list 失败: %v", files)
			}
			fpayload, _ := files["payload"].(map[string]any)
			entries, _ := fpayload["files"].([]any)
			if len(entries) == 0 {
				t.Fatalf("产物目录为空: %v", fpayload)
			}
		}
	}

	// ⑥ 推送事件应到达同一 WS 连接。
	if !s.sawRsiEvent() {
		t.Logf("提示：未在轮询窗口内记录到 rsi.training.* 事件帧（推送仍可能早于轮询到达）")
	}
}

// writeConfig 写隔离数据目录 config.yaml（真实模型 + RSI 开关）。
func (s *RsiWebRealLLMSuite) writeConfig(modelName, apiBase, apiKey, provider string) {
	cfgDir := filepath.Join(s.dataDir, "config")
	s.Require().NoError(os.MkdirAll(cfgDir, 0o755))
	cfg := fmt.Sprintf(`rsi:
  enabled: true
setup_guide:
  enabled: false
models:
  defaults:
    - model_id: "mdl_live"
      name: %q
      model_client_config:
        client_provider: %q
        api_base: %q
        api_key: %q
        model_name: %q
        verify_ssl: false
        timeout: 300
      model_config_obj:
        model: %q
        temperature: 0.0
      is_default: true
`, modelName, provider, apiBase, apiKey, modelName, modelName)
	s.Require().NoError(os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(cfg), 0o600))
}

// startApp 拉起真实 `uapclaw app` 进程。
func (s *RsiWebRealLLMSuite) startApp() {
	t := s.T()
	cmd := exec.Command(s.binPath, "app",
		"--host", "127.0.0.1",
		"--port", fmt.Sprintf("%d", s.port),
		"--no-browser")
	cmd.Dir = rsiE2ERepoRoot(t)
	cmd.Env = append(os.Environ(),
		"UAPCLAW_DATA_DIR="+s.dataDir,
		"HOME="+s.homeDir,
		"UAPCLAW_NO_BROWSER=1",
		"UAPCLAW_RESOURCES_DIR="+filepath.Join(rsiE2ERepoRoot(t), "resources"),
	)
	logPath := filepath.Join(t.TempDir(), "uapclaw-app.log")
	logFile, err := os.Create(logPath)
	s.Require().NoError(err)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	s.Require().NoError(cmd.Start(), "拉起 uapclaw app 失败")
	s.stop = func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		_ = logFile.Close()
	}
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		conn, dialErr := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", s.port), time.Second)
		if dialErr == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	if raw, readErr := os.ReadFile(logPath); readErr == nil {
		t.Logf("uapclaw app 日志:\n%s", string(raw))
	}
	s.stop()
	s.stop = nil
	t.Fatalf("uapclaw app 60s 内未监听端口 %d", s.port)
}

// dialWS 连接 /ws 并等待 connection.ack。
func (s *RsiWebRealLLMSuite) dialWS() *websocket.Conn {
	t := s.T()
	wsURL := fmt.Sprintf("ws://127.0.0.1:%d/ws", s.port)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	s.Require().NoError(err, "WS 连接失败")
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, data, readErr := conn.ReadMessage()
		if readErr != nil {
			break
		}
		if strings.Contains(string(data), "connection.ack") {
			return conn
		}
	}
	t.Fatal("20s 内未收到 connection.ack")
	return nil
}

// callRPC 发送 req 帧并等待同 id 的 res 帧；途中事件帧记入 s.events。
func (s *RsiWebRealLLMSuite) callRPC(id, method string, params map[string]any) map[string]any {
	t := s.T()
	if params == nil {
		params = map[string]any{}
	}
	params["session_id"] = s.sid
	frame := map[string]any{"type": "req", "id": id, "method": method, "params": params}
	data, err := json.Marshal(frame)
	s.Require().NoError(err)
	s.Require().NoError(s.conn.WriteMessage(websocket.TextMessage, data))
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		_ = s.conn.SetReadDeadline(deadline)
		_, raw, readErr := s.conn.ReadMessage()
		if readErr != nil {
			t.Fatalf("等待 %s 响应时读帧失败: %v", id, readErr)
		}
		var parsed map[string]any
		if jsonErr := json.Unmarshal(raw, &parsed); jsonErr != nil {
			continue
		}
		if parsed["type"] == "event" {
			if evt, _ := parsed["event"].(string); strings.HasPrefix(evt, "rsi.") {
				s.events = append(s.events, parsed)
			}
			continue
		}
		if parsed["type"] == "res" && parsed["id"] == id {
			return parsed
		}
	}
	t.Fatalf("2 分钟内未收到 %s 的响应", id)
	return nil
}

// sawRsiEvent 是否收到过 RSI 推送事件。
func (s *RsiWebRealLLMSuite) sawRsiEvent() bool {
	return len(s.events) > 0
}

// assertHTTPDownload 验下载 URL 可真实取回内容。
func (s *RsiWebRealLLMSuite) assertHTTPDownload(url string) {
	t := s.T()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet,
		fmt.Sprintf("http://127.0.0.1:%d%s", s.port, url), nil)
	s.Require().NoError(err)
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	s.Require().NoError(err)
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || len(body) == 0 {
		t.Fatalf("产物下载 URL 不可用: status=%d body=%q", resp.StatusCode, string(body))
	}
}

// dumpTask 失败时输出任务目录关键文件便于定位。
func (s *RsiWebRealLLMSuite) dumpTask(taskID string) {
	dir := filepath.Join(s.homeDir, ".uapclawswarm", "rsi", "tasks", taskID)
	for _, name := range []string{"task.json", "run/single_harness_state.yaml", "run/single_harness_report.yaml"} {
		if raw, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name))); err == nil {
			s.T().Logf("--- %s ---\n%s", name, string(raw))
		}
	}
}

func rsiE2EAssertNonEmptySlice(t *testing.T, value any, name string) {
	t.Helper()
	items, ok := value.([]any)
	if !ok || len(items) == 0 {
		t.Fatalf("%s 应为非空数组，got %v", name, value)
	}
}

func rsiE2ENumber(value any) float64 {
	if n, ok := value.(float64); ok {
		return n
	}
	return 0
}

func envOrE2E(key, def string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return def
}

// rsiE2ERepoRoot 定位仓库根（tests/integration/evolving/rsi 向上四级）。
func rsiE2ERepoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("获取工作目录失败: %v", err)
	}
	root, err := filepath.Abs(filepath.Join(wd, "..", "..", "..", ".."))
	if err != nil {
		t.Fatalf("定位仓库根失败: %v", err)
	}
	return root
}

// rsiE2EFreePort 取一个本地空闲端口。
func rsiE2EFreePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("取空闲端口失败: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatalf("释放端口失败: %v", err)
	}
	return port
}
