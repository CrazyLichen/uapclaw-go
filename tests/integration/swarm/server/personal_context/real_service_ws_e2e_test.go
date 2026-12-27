//go:build integration

// PersonalContext 真实服务 WS 端到端（24.3c Task 10，无 key）。
// 拉起真实 uapclaw app 进程 + 假 OpenAI 端点，走 WS 全流程：
// set_master_enabled → patch_config(agent) → create_service(local_files)
// → run_one → get_run_status(succeeded) → stream_graph/search_pages
// → 磁盘 context/source-meta 断言 → chat.send(pcs_search) 消费断言。

package personalcontext_test

import (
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

	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// ──────────────────────────── 结构体 ────────────────────────────

type fakeServiceLLM struct {
	server *httptest.Server
	mu     sync.Mutex
	// agentStep 当前 agent 档会话工具调用步数
	agentStep int
	// chatStep 当前聊天会话 pcs_search 步数
	chatStep int
	// agentCalls / chatCalls 请求计数
	agentCalls int
	chatCalls  int
	// chatToolResult 第二次聊天请求里上一轮 pcs_search 的 tool 结果内容
	chatToolResult string
	// chatToolNames 聊天请求 tools 名称快照
	chatToolNames []string
	// lastError 最近一次脚本异常说明
	lastError string
}

type RealServicePersonalContextSuite struct {
	isuite.BaseIntegrationSuite
	binPath    string
	dataDir    string
	fixtureDir string
	llm        *fakeServiceLLM
	wsPort     int
	stopApp    func() *exec.Cmd
	conn       *websocket.Conn
	frames     []map[string]any
}

// ──────────────────────────── 导出函数 ────────────────────────────

func TestRealServicePersonalContextSuite(t *testing.T) {
	suite.Run(t, new(RealServicePersonalContextSuite))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

func (s *RealServicePersonalContextSuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()
	s.binPath = filepath.Join(s.T().TempDir(), "uapclaw")
	s.buildUapclaw()
	s.llm = newFakeServiceLLM(s.T())
	s.dataDir = s.T().TempDir()
	s.fixtureDir = s.T().TempDir()
	s.seedFixture()
	s.writeIsolatedConfig()
	s.seedContextWorkspace()
}

func (s *RealServicePersonalContextSuite) TearDownSuite() {
	if s.conn != nil {
		_ = s.conn.Close()
	}
	if s.stopApp != nil {
		if cmd := s.stopApp(); cmd != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	}
	if s.llm != nil && s.llm.server != nil {
		s.llm.server.Close()
	}
}

func (s *RealServicePersonalContextSuite) buildUapclaw() {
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

func (s *RealServicePersonalContextSuite) repoRoot() string {
	out, err := exec.Command("go", "env", "GOMOD").Output()
	s.Require().NoError(err, "定位仓库根失败")
	return filepath.Dir(strings.TrimSpace(string(out)))
}

func (s *RealServicePersonalContextSuite) seedFixture() {
	s.Require().NoError(os.WriteFile(filepath.Join(s.fixtureDir, "zero_trust.md"),
		[]byte("# 零信任网关部署\n\n零信任网关部署与证书轮换说明。\n"), 0o644))
	s.Require().NoError(os.WriteFile(filepath.Join(s.fixtureDir, "cert_rotation.md"),
		[]byte("# 证书轮换\n\n证书轮换流程与周期记录。\n"), 0o644))
}

func (s *RealServicePersonalContextSuite) writeIsolatedConfig() {
	configYaml := fmt.Sprintf(`models:
  defaults:
    - model_id: "mdl_fake"
      name: "fake-model"
      model_client_config:
        client_id: "pc-real-service-model"
        client_provider: "OpenAI"
        model_name: "fake-model"
        api_key: "test-key"
        api_base: %q
        timeout: 60
        max_retries: 1
        verify_ssl: false
      model_config_obj:
        model: "fake-model"
      is_default: true
`, s.llm.server.URL)
	cfgDir := filepath.Join(s.dataDir, "config")
	s.Require().NoError(os.MkdirAll(cfgDir, 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(configYaml), 0o600))
}

// seedContextWorkspace 预置 20 页满目录（安全/）与根 description，供 recluster 使用。
func (s *RealServicePersonalContextSuite) seedContextWorkspace() {
	ctxRoot := filepath.Join(s.dataDir, ".personal_context", "workspace", "context")
	securityDir := filepath.Join(ctxRoot, "安全")
	s.Require().NoError(os.MkdirAll(securityDir, 0o755))
	var rootLinks, securityLinks strings.Builder
	rootLinks.WriteString("# PersonalContext\n\n- [安全](安全/description.md)\n")
	securityLinks.WriteString("# 安全\n")
	for i := 1; i <= 20; i++ {
		name := fmt.Sprintf("p%02d.md", i)
		title := "零信任网关"
		body := "零信任网关 零信任网关 部署配置。"
		if i > 10 {
			title = "证书轮换"
			body = "证书轮换 证书轮换 周期更新。"
		}
		securityLinks.WriteString(fmt.Sprintf("\n- [%s %02d](%s)", title, i, name))
		content := fmt.Sprintf("# %s %02d\n\n%s p%02d。[[ref:0]]\n", title, i, body, i)
		s.Require().NoError(os.WriteFile(filepath.Join(securityDir, name), []byte(content), 0o644))
	}
	securityLinks.WriteString("\n")
	s.Require().NoError(os.WriteFile(filepath.Join(ctxRoot, "description.md"), []byte(rootLinks.String()), 0o644))
	s.Require().NoError(os.WriteFile(filepath.Join(securityDir, "description.md"), []byte(securityLinks.String()), 0o644))
}

func (s *RealServicePersonalContextSuite) startAppProcess() {
	s.wsPort = freeServicePort(s.T())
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
	diagPath := filepath.Join(s.T().TempDir(), "uapclaw-app-stderr.log")
	diag, _ := os.Create(diagPath)
	if diag != nil {
		cmd.Stdout = diag
		cmd.Stderr = diag
	}
	s.Require().NoError(cmd.Start(), "拉起 uapclaw app 失败")
	s.T().Logf("uapclaw app pid=%d port=%d diag=%s", cmd.Process.Pid, s.wsPort, diagPath)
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
	s.T().Fatalf("uapclaw app 60s 内未监听端口 %d（日志 %s）", s.wsPort, diagPath)
}

func (s *RealServicePersonalContextSuite) dialWS() {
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

func (s *RealServicePersonalContextSuite) sendReq(reqID, method, sessionID string, params map[string]any) {
	s.sendReqWithStream(reqID, method, sessionID, params, false)
}

func (s *RealServicePersonalContextSuite) sendReqWithStream(reqID, method, sessionID string, params map[string]any, isStream bool) {
	if params == nil {
		params = map[string]any{}
	}
	params["session_id"] = sessionID
	frame := map[string]any{"type": "req", "id": reqID, "method": method, "params": params}
	if isStream {
		frame["is_stream"] = true
	}
	data, err := json.Marshal(frame)
	s.Require().NoError(err)
	s.Require().NoError(s.conn.WriteMessage(websocket.TextMessage, data))
}

func (s *RealServicePersonalContextSuite) readFrame(wait time.Duration) map[string]any {
	_ = s.conn.SetReadDeadline(time.Now().Add(wait))
	_, data, err := s.conn.ReadMessage()
	s.Require().NoError(err, "读 WS 帧失败")
	var frame map[string]any
	s.Require().NoError(json.Unmarshal(data, &frame))
	s.frames = append(s.frames, frame)
	return frame
}

func (s *RealServicePersonalContextSuite) awaitRes(reqID string, wait time.Duration) map[string]any {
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

func (s *RealServicePersonalContextSuite) call(method, sessionID string, params map[string]any) map[string]any {
	s.T().Helper()
	reqID := fmt.Sprintf("req-%s-%d", strings.ReplaceAll(method, ".", "_"), len(s.frames))
	s.sendReq(reqID, method, sessionID, params)
	res := s.awaitRes(reqID, 30*time.Second)
	s.Require().Equal(true, res["ok"], "%s 应成功: %v", method, res)
	payload, _ := res["payload"].(map[string]any)
	return payload
}

func (s *RealServicePersonalContextSuite) waitRunTerminal(serviceID string, timeout time.Duration) map[string]any {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		payload := s.call(string(schema.ReqMethodPersonalContextFetchGetRunStatus), "sess_pc_real", map[string]any{})
		groups, _ := payload["services"].([]any)
		for _, groupAny := range groups {
			group, _ := groupAny.(map[string]any)
			if group == nil || group["service_id"] != serviceID {
				continue
			}
			runs, _ := group["runs"].([]any)
			if len(runs) == 0 {
				continue
			}
			latest, _ := runs[0].(map[string]any)
			if latest == nil {
				continue
			}
			switch latest["run_state"] {
			case "succeeded", "partial_succeeded", "failed", "cancelled":
				return latest
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	s.T().Fatalf("run %s 未在 %s 内到达终态", serviceID, timeout)
	return nil
}

func (s *RealServicePersonalContextSuite) collectStreamGraph(reqID string) []map[string]any {
	s.sendReqWithStream(reqID, string(schema.ReqMethodPersonalContextContextStreamGraph), "sess_pc_real", map[string]any{"depth": 3}, true)
	var payloads []map[string]any
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		frame := s.readFrame(remaining)
		payload, _ := frame["payload"].(map[string]any)
		eventName, _ := frame["event"].(string)
		if payload != nil && strings.HasPrefix(eventName, "personal_context.context.") {
			if _, ok := payload["event_type"]; !ok {
				payload["event_type"] = eventName
			}
			payloads = append(payloads, payload)
			if eventName == "personal_context.context.end" {
				return payloads
			}
		}
		if frame["type"] == "res" && frame["id"] == reqID {
			return payloads
		}
	}
	s.T().Fatalf("等待 stream_graph 结束超时（payloads=%d frames=%d）", len(payloads), len(s.frames))
	return payloads
}

func (s *RealServicePersonalContextSuite) Test01_全流程_Agent档发布与消费() {
	s.llm.reset()
	s.startAppProcess()
	s.dialWS()
	sessionID := "sess_pc_real"

	master := s.call(string(schema.ReqMethodPersonalContextRuntimeSetMasterEnabled), sessionID,
		map[string]any{"enabled": true})
	s.Require().NotNil(master)

	patch := s.call(string(schema.ReqMethodPersonalContextRuntimePatchConfig), sessionID,
		map[string]any{"patch": map[string]any{"strategy_profile": "agent"}})
	s.Require().Equal("agent", patch["strategy_profile"], "配置了可用模型不应回落 rules: %v", patch)

	create := s.call(string(schema.ReqMethodPersonalContextFetchCreateService), sessionID,
		map[string]any{"service": map[string]any{
			"service_id": "pc-real-1", "provider": "local_files", "enabled": true,
			"time_range": map[string]any{"mode": "all"},
			"source":     map[string]any{"root_dir": s.fixtureDir},
		}})
	_ = create

	runResp := s.call(string(schema.ReqMethodPersonalContextFetchRunOne), sessionID,
		map[string]any{"service_id": "pc-real-1"})
	_ = runResp
	record := s.waitRunTerminal("pc-real-1", 180*time.Second)
	s.Require().Equal("succeeded", record["run_state"], "run 应成功: %v", record)
	s.Require().Equal("agent", record["actual_profile"], "agent 档应真实执行: %v", record)

	search := s.call(string(schema.ReqMethodPersonalContextContextSearchPages), sessionID,
		map[string]any{"query": "零信任网关"})
	results, _ := search["results"].([]any)
	s.Require().NotEmpty(results, "search_pages 应命中发布页: %v", search)

	payloads := s.collectStreamGraph("graph-real-1")
	s.Require().NotEmpty(payloads, "stream_graph 应有帧")
	types := make([]string, 0, len(payloads))
	nodesFound := false
	for _, payload := range payloads {
		et, _ := payload["event_type"].(string)
		types = append(types, et)
		if nodes, ok := payload["nodes"].([]any); ok {
			for _, nodeRaw := range nodes {
				node, _ := nodeRaw.(map[string]any)
				if node == nil {
					continue
				}
				id, _ := node["id"].(string)
				title, _ := node["title"].(string)
				if strings.Contains(id, "零信任") || strings.Contains(title, "零信任") {
					nodesFound = true
				}
			}
		}
	}
	s.Require().Contains(types, "personal_context.context.start")
	s.Require().Contains(types, "personal_context.context.nodes")
	s.Require().Contains(types, "personal_context.context.edges")
	s.Require().Contains(types, "personal_context.context.end")
	s.Require().True(nodesFound, "stream_graph 应含新页节点: %v", payloads)

	contextRoot := filepath.Join(s.dataDir, ".personal_context", "workspace", "context")
	pageRaw, err := os.ReadFile(filepath.Join(contextRoot, "零信任", "零信任网关.md"))
	s.Require().NoError(err)
	s.Require().Contains(string(pageRaw), "零信任网关")
	_, err = os.Stat(filepath.Join(contextRoot, "安全", "零信任网关", "p01.md"))
	s.Require().NoError(err, "recluster plan/apply 应把 p01 移入 零信任网关 组")
	_, err = os.Stat(filepath.Join(contextRoot, "安全", "p01.md"))
	s.Require().True(os.IsNotExist(err), "旧位置 p01 应已移走")
	_, err = os.Stat(filepath.Join(contextRoot, "安全", "证书轮换", "p11.md"))
	s.Require().NoError(err, "recluster 应把 p11 移入 证书轮换 组")
	rootDesc, err := os.ReadFile(filepath.Join(contextRoot, "description.md"))
	s.Require().NoError(err)
	s.Require().Contains(string(rootDesc), "零信任")
	sourceMetaRoot := filepath.Join(s.dataDir, ".personal_context", "workspace", "source-meta")
	sourceEntries, err := os.ReadDir(sourceMetaRoot)
	s.Require().NoError(err, "发布后应有 source-meta")
	s.Require().NotEmpty(sourceEntries, "发布后 source-meta 应含来源文件")
	s.assertNoServiceResidue()

	// 消费链：开启 agent_use 后 chat.send，假模型应看到并调用 pcs_search。
	chatID := "chat-pc-real-1"
	s.sendReq(chatID, "chat.send", sessionID, map[string]any{
		"query": "请帮我找个人知识库里关于零信任网关的资料",
	})
	chatRes := s.awaitRes(chatID, 60*time.Second)
	s.Require().Equal(true, chatRes["ok"], "chat.send 应受理: %v", chatRes)
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		s.llm.mu.Lock()
		done := s.llm.chatStep >= 2
		s.llm.mu.Unlock()
		if done {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	// 等会话轮次完全结束
	idleDeadline := time.Now().Add(60 * time.Second)
	idleStreak := 0
	for time.Now().Before(idleDeadline) && idleStreak < 2 {
		meta := s.call("session.get_metadata", sessionID, nil)
		if proc, _ := meta["is_processing"].(bool); !proc {
			idleStreak++
		} else {
			idleStreak = 0
		}
		time.Sleep(200 * time.Millisecond)
	}
	s.llm.mu.Lock()
	chatCalls := s.llm.chatCalls
	chatStep := s.llm.chatStep
	chatToolNames := append([]string(nil), s.llm.chatToolNames...)
	chatToolResult := s.llm.chatToolResult
	llmErr := s.llm.lastError
	s.llm.mu.Unlock()
	s.T().Logf("chat calls=%d step=%d tools=%d toolResultLen=%d err=%s", chatCalls, chatStep, len(chatToolNames), len(chatToolResult), llmErr)
	s.Require().NotEmpty(chatToolNames, "chat 请求应暴露工具")
	s.Require().Contains(chatToolNames, "pcs_search", "chat 请求应挂载 pcs_search")
	s.Require().GreaterOrEqual(chatStep, 2, "假模型应完成 pcs_search 调用与回答")
	s.Require().Contains(chatToolResult, "零信任", "pcs_search 工具结果应命中个人知识库")
	// 检查流式/事件帧中出现命中回答
	foundAnswer := false
	for _, frame := range s.frames {
		data, _ := json.Marshal(frame)
		if strings.Contains(string(data), "命中") {
			foundAnswer = true
			break
		}
	}
	s.Require().True(foundAnswer, "会话流帧应包含命中回答")
	s.T().Logf("frames=%d", len(s.frames))
}

func (s *RealServicePersonalContextSuite) assertNoServiceResidue() {
	s.T().Helper()
	sandboxesRoot := filepath.Join(s.dataDir, ".personal_context", "workspace", "sandboxes")
	if _, err := os.Stat(sandboxesRoot); os.IsNotExist(err) {
		return
	}
	err := filepath.WalkDir(sandboxesRoot, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() && strings.HasPrefix(d.Name(), "agent-baseline-") {
			s.T().Errorf("残留 agent baseline 目录: %s", p)
		}
		return nil
	})
	s.Require().NoError(err)
}

func freeServicePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("取空闲端口失败: %v", err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}

func newFakeServiceLLM(t *testing.T) *fakeServiceLLM {
	f := &fakeServiceLLM{}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyRaw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(bodyRaw, &body)
		stream, _ := body["stream"].(bool)
		response, isSSE := f.nextResponse(body)
		if isSSE {
			writeSSEResponse(w, response)
			return
		}
		_ = stream
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(response)
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeServiceLLM) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.agentStep = 0
	f.chatStep = 0
	f.agentCalls = 0
	f.chatCalls = 0
	f.chatToolResult = ""
	f.chatToolNames = nil
	f.lastError = ""
}

// nextResponse 按请求特征路由假 LLM 响应。
func (f *fakeServiceLLM) nextResponse(body map[string]any) (map[string]any, bool) {
	messages, _ := body["messages"].([]any)
	tools := extractToolNames(body)
	isAgent := containsToolName(tools, "recluster_context") || messagesContainText(messages, "Use the sandbox filesystem")
	isChat := containsToolName(tools, "pcs_search")
	f.mu.Lock()
	defer f.mu.Unlock()
	if isAgent {
		f.agentCalls++
		f.agentStep++
		switch f.agentStep {
		case 1:
			return fakeToolCallResponse("rc-plan", "recluster_context", map[string]any{
				"scope_paths": []any{"安全"},
				"group_names": []any{"零信任网关", "证书轮换"},
			}), false
		case 2:
			mapping := parseLastToolMapping(messages)
			if len(mapping) == 0 {
				f.lastError = "recluster plan 工具结果未解析到 mapping"
			}
			return fakeToolCallResponse("rc-apply", "recluster_context", map[string]any{
				"mapping": mapping,
			}), false
		case 3:
			return fakeToolCallResponse("agent-write-desc", "write_file", map[string]any{
				"file_path": "context/零信任/description.md",
				"content":   "# 零信任\n\n- [零信任网关](零信任网关.md)\n",
			}), false
		case 4:
			return fakeToolCallResponse("agent-write-page", "write_file", map[string]any{
				"file_path": "context/零信任/零信任网关.md",
				"content":   "# 零信任网关\n\n零信任网关部署与证书轮换说明。[[ref:0]]\n",
			}), false
		case 5:
			return fakeToolCallResponse("agent-read-root", "read_file", map[string]any{
				"file_path": "context/description.md",
			}), false
		case 6:
			return fakeToolCallResponse("agent-edit-root", "edit_file", map[string]any{
				"file_path":  "context/description.md",
				"old_string": "# PersonalContext",
				"new_string": "# PersonalContext\n\n- [零信任](零信任/description.md)",
			}), false
		default:
			return fakeTextResponse("已完成整理"), false
		}
	}
	if isChat {
		f.chatCalls++
		f.chatStep++
		if f.chatToolNames == nil {
			f.chatToolNames = append([]string(nil), tools...)
		}
		if f.chatStep == 1 {
			return fakeToolCallResponse("chat-search", "pcs_search", map[string]any{"query": "零信任网关"}), true
		}
		f.chatToolResult = lastToolMessageContent(messages)
		return fakeTextResponse("命中：零信任网关，证书轮换资料可在个人知识库查看。"), true
	}
	return fakeTextResponse("ok"), false
}

func containsToolName(names []string, target string) bool {
	for _, name := range names {
		if name == target {
			return true
		}
	}
	return false
}

func messagesContainText(messages []any, needle string) bool {
	for _, raw := range messages {
		msg, _ := raw.(map[string]any)
		if msg == nil {
			continue
		}
		content, _ := msg["content"].(string)
		if strings.Contains(content, needle) {
			return true
		}
	}
	return false
}

func lastToolMessageContent(messages []any) string {
	for i := len(messages) - 1; i >= 0; i-- {
		msg, _ := messages[i].(map[string]any)
		if msg == nil || msg["role"] != "tool" {
			continue
		}
		content, _ := msg["content"].(string)
		return content
	}
	return ""
}

func parseLastToolMapping(messages []any) map[string]any {
	content := lastToolMessageContent(messages)
	if content == "" {
		return nil
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(content), &parsed); err != nil {
		// 工具结果可能附带 [directory_snapshot] 等后缀，取首个 JSON 大括号对象尝试
		end := strings.Index(content, "\n\n")
		if end > 0 {
			_ = json.Unmarshal([]byte(content[:end]), &parsed)
		}
	}
	if parsed == nil {
		return nil
	}
	data, _ := parsed["data"].(map[string]any)
	if data == nil {
		data = parsed
	}
	rawMapping, _ := data["mapping"].(map[string]any)
	if rawMapping == nil {
		return nil
	}
	return rawMapping
}

func writeSSEResponse(w http.ResponseWriter, response map[string]any) {
	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)
	choices, _ := response["choices"].([]any)
	var msg map[string]any
	if len(choices) > 0 {
		choice, _ := choices[0].(map[string]any)
		msg, _ = choice["message"].(map[string]any)
	}
	frames := make([]map[string]any, 0, 4)
	if msg != nil {
		if tcs, ok := msg["tool_calls"].([]any); ok && len(tcs) > 0 {
			tc, _ := tcs[0].(map[string]any)
			frames = append(frames, map[string]any{
				"choices": []any{map[string]any{
					"index": 0, "delta": map[string]any{"role": "assistant", "content": ""}, "finish_reason": nil,
				}},
			})
			frames = append(frames, map[string]any{
				"choices": []any{map[string]any{
					"index": 0,
					"delta": map[string]any{"tool_calls": []any{map[string]any{
						"index": 0, "id": tc["id"], "type": "function", "function": tc["function"],
					}}},
					"finish_reason": nil,
				}},
			})
			frames = append(frames, map[string]any{
				"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}},
				"usage":   map[string]any{"prompt_tokens": 10, "completion_tokens": 2, "total_tokens": 12},
			})
		} else {
			content, _ := msg["content"].(string)
			frames = append(frames, map[string]any{
				"choices": []any{map[string]any{
					"index": 0, "delta": map[string]any{"role": "assistant", "content": content}, "finish_reason": nil,
				}},
			})
			frames = append(frames, map[string]any{
				"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
				"usage":   map[string]any{"prompt_tokens": 10, "completion_tokens": 2, "total_tokens": 12},
			})
		}
	}
	for _, frame := range frames {
		data, _ := json.Marshal(frame)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
		if flusher != nil {
			flusher.Flush()
		}
	}
	_, _ = fmt.Fprintln(w, "data: [DONE]")
	if flusher != nil {
		flusher.Flush()
	}
}

// resetRunningApp 关闭上一用例遗留的 WS/进程，为本用例重新装配隔离环境。
func (s *RealServicePersonalContextSuite) resetRunningApp() {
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

func (s *RealServicePersonalContextSuite) seedRealLLMFixture() {
	s.Require().NoError(os.WriteFile(filepath.Join(s.fixtureDir, "零信任网关.md"),
		[]byte("# 零信任网关\n\n零信任网关部署在总部数据中心，默认监听 443 端口，证书每 90 天轮换一次。\n"), 0o644))
	s.Require().NoError(os.WriteFile(filepath.Join(s.fixtureDir, "证书轮换.md"),
		[]byte("# 证书轮换\n\n证书轮换由运维平台自动执行，轮换窗口为每周三凌晨 2 点。\n"), 0o644))
	s.Require().NoError(os.WriteFile(filepath.Join(s.fixtureDir, "应急联系.md"),
		[]byte("# 应急联系\n\n零信任网关故障时联系网络运维组，值班电话分机 8021。\n"), 0o644))
}

// writeRealConfigWithEnvPlaceholders 写占位配置（${VAR:-default} 由仓库 config 解析）。
func (s *RealServicePersonalContextSuite) writeRealConfigWithEnvPlaceholders() {
	configYaml := `models:
  defaults:
    - model_id: "mdl_real"
      name: "real-model"
      model_client_config:
        client_id: "pc-real-llm-model"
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
`
	if os.Getenv("EMBED_MODEL_NAME") != "" && os.Getenv("EMBED_API_KEY") != "" {
		baseURL := os.Getenv("EMBED_BASE_URL")
		if baseURL == "" {
			baseURL = os.Getenv("EMBED_API_BASE")
		}
		configYaml += fmt.Sprintf(`embed:
  embed_model: "${EMBED_MODEL_NAME}"
  embed_base_url: "${EMBED_BASE_URL:-%s}"
  embed_api_key: "${EMBED_API_KEY}"
`, baseURL)
	}
	cfgDir := filepath.Join(s.dataDir, "config")
	s.Require().NoError(os.MkdirAll(cfgDir, 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(configYaml), 0o600))
}

func (s *RealServicePersonalContextSuite) TestRealLLM_全流程() {
	if os.Getenv("OPENUAPCLAW_TEST_REAL_SERVICE") != "1" {
		s.T().Skip("OPENUAPCLAW_TEST_REAL_SERVICE 未设置，跳过真 LLM 真实服务 E2E")
	}
	if strings.TrimSpace(os.Getenv("LLM_API_KEY")) == "" {
		s.T().Skip("LLM_API_KEY 未设置，跳过真 LLM 真实服务 E2E")
	}
	startedAt := time.Now()
	s.resetRunningApp()
	s.dataDir = s.T().TempDir()
	s.fixtureDir = s.T().TempDir()
	s.seedRealLLMFixture()
	s.writeRealConfigWithEnvPlaceholders()
	s.requireWorkspaceClean()

	s.startAppProcess()
	s.dialWS()
	sessionID := "sess_pc_real_llm"

	s.call(string(schema.ReqMethodPersonalContextRuntimeSetMasterEnabled), sessionID,
		map[string]any{"enabled": true})
	patch := s.call(string(schema.ReqMethodPersonalContextRuntimePatchConfig), sessionID,
		map[string]any{"patch": map[string]any{"strategy_profile": "agent"}})
	s.Require().Equal("agent", patch["strategy_profile"], "真模型配置下 patch_config 不应回落 rules: %v", patch)

	s.call(string(schema.ReqMethodPersonalContextFetchCreateService), sessionID,
		map[string]any{"service": map[string]any{
			"service_id": "pc-real-llm-1", "provider": "local_files", "enabled": true,
			"time_range": map[string]any{"mode": "all"},
			"source":     map[string]any{"root_dir": s.fixtureDir},
		}})
	s.call(string(schema.ReqMethodPersonalContextFetchRunAll), sessionID, map[string]any{})
	record := s.waitRunTerminal("pc-real-llm-1", 360*time.Second)
	if record["run_state"] != "succeeded" {
		raw, _ := json.Marshal(record)
		s.T().Fatalf("真 LLM run 未成功（耗时 %s）: %s", time.Since(startedAt), raw)
	}
	s.Require().Equal("agent", record["actual_profile"], "真 LLM 应以 agent 档发布: %v", record)

	contextRoot := filepath.Join(s.dataDir, ".personal_context", "workspace", "context")
	pages := collectOrdinaryContextPages(contextRoot)
	s.Require().NotEmpty(pages, "真 LLM 发布后应生成知识页")
	factFound := false
	for _, pagePath := range pages {
		raw, err := os.ReadFile(pagePath)
		if err != nil {
			continue
		}
		text := string(raw)
		if strings.Contains(text, "零信任") && (strings.Contains(text, "90") || strings.Contains(text, "九十")) {
			factFound = true
			break
		}
	}
	s.Require().True(factFound, "生成页面应含 fixture 事实（零信任网关 90 天轮换），pages=%v", pages)
	_, err := os.Stat(filepath.Join(contextRoot, "description.md"))
	s.Require().NoError(err, "根 description.md 应存在")
	sourceEntries, err := os.ReadDir(filepath.Join(s.dataDir, ".personal_context", "workspace", "source-meta"))
	s.Require().NoError(err, "真链发布后应有 source-meta")
	s.Require().NotEmpty(sourceEntries, "source-meta 不应为空")

	search := s.call(string(schema.ReqMethodPersonalContextContextSearchPages), sessionID,
		map[string]any{"query": "零信任网关"})
	results, _ := search["results"].([]any)
	s.Require().NotEmpty(results, "search_pages 应命中真链发布页: %v", search)
	payloads := s.collectStreamGraph("graph-real-llm-1")
	s.Require().NotEmpty(payloads, "stream_graph 应有帧")
	s.assertNoServiceResidue()

	// 聊天消费真链：开启 agent_use 后提问需检索个人知识库的问题。
	s.Require().NotEmpty(results, "pcs_search 应有可检索内容")
	s.frames = nil
	chatID := "chat-pc-real-llm"
	s.sendReq(chatID, "chat.send", sessionID, map[string]any{
		"query": "请检索我的个人知识库：零信任网关的证书多少天轮换一次？",
	})
	chatRes := s.awaitRes(chatID, 120*time.Second)
	s.Require().Equal(true, chatRes["ok"], "chat.send 应受理: %v", chatRes)
	waitSessionIdle(s, sessionID, "real-llm-idle", 180*time.Second)

	answerFound := false
	pcsSearchSeen := false
	for _, frame := range s.frames {
		data, _ := json.Marshal(frame)
		text := string(data)
		if strings.Contains(text, "90") || strings.Contains(text, "九十") {
			answerFound = true
		}
		if strings.Contains(text, "pcs_search") {
			pcsSearchSeen = true
		}
	}
	if !answerFound {
		for i, frame := range s.frames {
			data, _ := json.Marshal(frame)
			text := string(data)
			if len(text) > 600 {
				text = text[:600] + "..."
			}
			s.T().Logf("frame[%d]=%s", i, text)
		}
	}
	s.Require().True(answerFound, "真 LLM 聊天回答应命中 fixture 事实（90 天轮换）")
	s.T().Logf("real LLM e2e succeeded elapsed=%s pages=%d pcsSearchSeen=%v frames=%d model=%s",
		time.Since(startedAt), len(pages), pcsSearchSeen, len(s.frames), os.Getenv("LLM_MODEL_NAME"))
}

func (s *RealServicePersonalContextSuite) requireWorkspaceClean() {
	ctxRoot := filepath.Join(s.dataDir, ".personal_context", "workspace", "context")
	if _, err := os.Stat(ctxRoot); err == nil {
		entries, readErr := os.ReadDir(ctxRoot)
		s.Require().NoError(readErr)
		s.Require().Empty(entries, "新隔离数据目录不应预置 context 内容")
	}
}

func collectOrdinaryContextPages(root string) []string {
	var pages []string
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".personal_context" || strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(strings.ToLower(p), ".md") && !strings.EqualFold(d.Name(), "description.md") {
			pages = append(pages, p)
		}
		return nil
	})
	return pages
}

func waitSessionIdle(s *RealServicePersonalContextSuite, sessionID, reqPrefix string, timeout time.Duration) {
	s.T().Helper()
	_ = reqPrefix
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		frame := s.readFrame(time.Until(deadline))
		if frame["type"] != "event" {
			continue
		}
		ev, _ := frame["event"].(string)
		if ev != "chat.processing_status" {
			continue
		}
		payload, _ := frame["payload"].(map[string]any)
		if sid, _ := payload["session_id"].(string); sid != "" && sid != sessionID {
			continue
		}
		if isProc, _ := payload["is_processing"].(bool); !isProc {
			return
		}
	}
	s.T().Fatalf("%s 内未收到 chat.processing_status is_processing=false（%s）", timeout, sessionID)
}
