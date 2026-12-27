//go:build integration && llm

// 16.12 真 uapclaw app 进程 + 真 LLM 完整闭环 e2e：
// 构建→坏技能隔离→编排(planned_graph)→执行/演化→SkillPack 审批安装→图谱刷新→HITL。
//
// 凭据仅从 env 读取，不落盘不回显。交付验收必须带凭据实跑通过，不能以 Skip 交付。
// 运行：CGO_ENABLED=1 go test -tags "sqlite_fts5 test integration llm" ./tests/integration/real_llm/ -run TestSymphonySystemRealSuite -count=1

package real_llm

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

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/flow"
	swarmsymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
)

// SymphonySystemRealSuite 16.12 真进程真模型完整闭环套件。
type SymphonySystemRealSuite struct {
	suite.Suite
	binPath string
}

// TestSymphonySystemRealSuite 套件入口。
func TestSymphonySystemRealSuite(t *testing.T) {
	suite.Run(t, new(SymphonySystemRealSuite))
}

// SetupSuite 构建 uapclaw 二进制（无凭据时 Skip 防误跑；交付须带凭据运行）。
func (s *SymphonySystemRealSuite) SetupSuite() {
	if os.Getenv("LLM_API_KEY") == "" && os.Getenv("OPENAI_API_KEY") == "" && os.Getenv("ARK_E2E_API_KEY") == "" {
		s.T().Skip("需要真实 LLM 凭据（LLM_API_KEY/OPENAI_API_KEY/ARK_E2E_API_KEY）")
	}
	s.binPath = filepath.Join(s.T().TempDir(), "uapclaw")
	build := func(ldflags string) error {
		cmd := exec.Command("go", "build", "-o", s.binPath, "./cmd/uapclaw/")
		cmd.Dir = skillpackE2ERepoRoot(s.T())
		if ldflags != "" {
			cmd.Env = append(os.Environ(), "CGO_ENABLED=1", "CGO_LDFLAGS_ALLOW=.*", "CGO_LDFLAGS="+ldflags)
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			s.T().Logf("go build 失败（ldflags=%q）: %v\n%s", ldflags, err, out)
		}
		return err
	}
	if err := build(""); err != nil {
		s.Require().NoError(build("-lfreetype -lz -ljbig2dec -lopenjp2 -lgumbo -ljpeg -lharfbuzz -lmujs -lm"))
	}
}

func (s *SymphonySystemRealSuite) startApp(dataDir, configPath string, port int) func() {
	cmd := exec.Command(s.binPath, "app", "--host", "127.0.0.1", "--port", fmt.Sprintf("%d", port), "--no-browser")
	cmd.Dir = skillpackE2ERepoRoot(s.T())
	cmd.Env = append(os.Environ(),
		"UAPCLAW_DATA_DIR="+dataDir,
		"UAPCLAW_CONFIG_YAML="+configPath,
		"UAPCLAW_NO_BROWSER=1",
		"UAPCLAW_RESOURCES_DIR="+filepath.Join(skillpackE2ERepoRoot(s.T()), "resources"),
	)
	stderr, _ := cmd.StderrPipe()
	s.Require().NoError(cmd.Start(), "拉起 uapclaw app 失败")
	logFile, _ := os.Create(filepath.Join(dataDir, fmt.Sprintf("app_stderr_%d.log", port)))
	if logFile != nil && stderr != nil {
		go func() { _, _ = io.Copy(logFile, stderr); _ = logFile.Close() }()
	}
	stop := func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}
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
	logData, _ := os.ReadFile(filepath.Join(dataDir, fmt.Sprintf("app_stderr_%d.log", port)))
	s.T().Fatalf("uapclaw app 60s 内未监听端口 %d；日志：%s", port, string(logData))
	return func() {}
}

func (s *SymphonySystemRealSuite) dialWS(port int) *websocket.Conn {
	conn, _, err := websocket.DefaultDialer.Dial(fmt.Sprintf("ws://127.0.0.1:%d/ws", port), nil)
	s.Require().NoError(err, "WS 连接失败")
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

func (s *SymphonySystemRealSuite) callWSReq(conn *websocket.Conn, reqID, method, sessionID string, params map[string]any, wait time.Duration) (map[string]any, []string) {
	if params == nil {
		params = map[string]any{}
	}
	params["session_id"] = sessionID
	data, err := json.Marshal(map[string]any{"type": "req", "id": reqID, "method": method, "params": params})
	s.Require().NoError(err)
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, data))
	deadline := time.Now().Add(wait)
	var seen []string
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(time.Until(deadline)))
		_, raw, err := conn.ReadMessage()
		s.Require().NoError(err, "等待 %s res 帧失败", reqID)
		text := string(raw)
		seen = append(seen, text)
		var frame map[string]any
		if json.Unmarshal(raw, &frame) != nil {
			continue
		}
		if frame["type"] == "res" && frame["id"] == reqID {
			return frame, seen
		}
	}
	s.T().Fatalf("%v 内未收到 %s res 帧", wait, reqID)
	return nil, seen
}

// callWSAnswer 等同 id 的 Agent 结果帧（跳过本地 ack）。
func (s *SymphonySystemRealSuite) callWSAnswer(conn *websocket.Conn, reqID, method, sessionID string, params map[string]any, wait time.Duration) map[string]any {
	if params == nil {
		params = map[string]any{}
	}
	params["session_id"] = sessionID
	data, err := json.Marshal(map[string]any{"type": "req", "id": reqID, "method": method, "params": params})
	s.Require().NoError(err)
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, data))
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(time.Until(deadline)))
		_, raw, err := conn.ReadMessage()
		s.Require().NoError(err, "等待 %s Agent 结果帧失败", method)
		var frame map[string]any
		if json.Unmarshal(raw, &frame) != nil {
			continue
		}
		if frame["type"] != "res" || frame["id"] != reqID {
			continue
		}
		if frame["ok"] == false {
			return frame
		}
		payload, _ := frame["payload"].(map[string]any)
		if payload != nil {
			for _, key := range []string{"resolved", "installed", "reason"} {
				if _, exists := payload[key]; exists {
					return frame
				}
			}
		}
	}
	s.T().Fatalf("%v 内未收到 %s Agent 结果帧", wait, method)
	return nil
}

// systemEventName 取帧事件名（兼容 event 与 payload.event_type）。
func systemEventName(frame map[string]any) string {
	if evt, _ := frame["event"].(string); evt != "" {
		return evt
	}
	if payload := mapStringMap(frame["payload"]); payload != nil {
		if evt, _ := payload["event_type"].(string); evt != "" {
			return evt
		}
	}
	return ""
}

// sendChat 发送 chat.send 请求（同时带 query/content 兼容网关归一）。
func (s *SymphonySystemRealSuite) sendChat(conn *websocket.Conn, reqID, sessionID, mode, query string) {
	frame := map[string]any{
		"type": "req", "id": reqID, "method": "chat.send",
		"params": map[string]any{"session_id": sessionID, "mode": mode, "query": query, "content": query},
	}
	data, err := json.Marshal(frame)
	s.Require().NoError(err)
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, data))
}

// collectChatFrames 读帧直到 stop 返回 true 或超时，返回所有原始帧与解析帧。
func (s *SymphonySystemRealSuite) collectChatFrames(conn *websocket.Conn, timeout time.Duration, stop func(map[string]any) bool) ([]string, []map[string]any) {
	var raws []string
	var parsed []map[string]any
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(time.Until(deadline)))
		_, data, err := conn.ReadMessage()
		if err != nil {
			break
		}
		raw := string(data)
		raws = append(raws, raw)
		var frame map[string]any
		if json.Unmarshal(data, &frame) != nil {
			continue
		}
		parsed = append(parsed, frame)
		if stop(frame) {
			break
		}
	}
	return raws, parsed
}

func (s *SymphonySystemRealSuite) createSession(conn *websocket.Conn, mode string) string {
	reqID := fmt.Sprintf("req-create-%d", time.Now().UnixNano())
	frame := map[string]any{
		"type": "req", "id": reqID, "method": "session.create",
		"params": map[string]any{
			"create_token": fmt.Sprintf("system-real-%d", time.Now().UnixNano()),
			"mode":         mode, "persist_session": true,
		},
	}
	data, err := json.Marshal(frame)
	s.Require().NoError(err)
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, data))
	var sessionID string
	_, frames := s.collectChatFrames(conn, 30*time.Second, func(f map[string]any) bool {
		if id, _ := f["id"].(string); id != reqID {
			return false
		}
		payload := mapStringMap(f["payload"])
		sessionID, _ = payload["session_id"].(string)
		if sessionID == "" {
			sessionID, _ = payload["sessionId"].(string)
		}
		return true
	})
	_ = frames
	s.Require().NotEmpty(sessionID, "session.create 未返回 session_id")
	return sessionID
}

// waitGraphTerminal 轮询 skills.graph.status 直到构建终态。
func (s *SymphonySystemRealSuite) waitGraphTerminal(conn *websocket.Conn, sessionID string, timeout time.Duration) map[string]any {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		reqID := fmt.Sprintf("req-status-%d", time.Now().UnixNano())
		frame, _ := s.callWSReq(conn, reqID, "skills.graph.status", sessionID, map[string]any{}, 30*time.Second)
		s.Require().Equal(true, frame["ok"], "graph status 失败: %v", frame)
		payload := mapStringMap(frame["payload"])
		progress := mapStringMap(payload["build_progress"])
		state, _ := progress["status"].(string)
		if state == "success" {
			return payload
		}
		if state == "error" || state == "cancelled" {
			s.T().Fatalf("图谱构建终态 %s: %v", state, payload)
		}
		time.Sleep(500 * time.Millisecond)
	}
	s.T().Fatal("图谱构建等待超时")
	return nil
}

func (s *SymphonySystemRealSuite) seedRecipe(flowDir, recipeID, packName string) {
	recipe := &flow.ExperienceRecipe{
		RecipeID: recipeID, Name: packName, Version: 1,
		Status: flow.RecipeStatusActive, Grade: flow.RecipeGradeVerified,
		Applicability: map[string]any{"task_description": "依次使用 docx 与 qr 完成任务"},
		CombinationStructure: map[string]any{
			"type": "skill_pack", "direction": "directed",
			"nodes": map[string]any{
				"docx": map[string]any{"label": "capability", "metadata": map[string]any{"version": "1.0", "capability_type": "skill", "skill_type": "skill", "description": "处理文档", "inputs": []any{}, "outputs": []any{}}},
				"qr":   map[string]any{"label": "capability", "metadata": map[string]any{"version": "1.0", "capability_type": "skill", "skill_type": "skill", "description": "生成二维码", "inputs": []any{}, "outputs": []any{}}},
			},
			"edges":       []any{map[string]any{"source": "docx", "target": "qr", "relation": "can_feed"}},
			"loop_guards": []any{},
		},
		ExecutionNarrative: "先 docx 后 qr。",
		Quality:            map[string]any{"execution_count": 2, "success_count": 2, "pack_success_rate": 1.0, "qualified_edge_count": 1},
		Provenance:         map[string]any{"source": "trajectory_distillation", "sample_queries": []any{"e2e"}},
		SchemaVersion:      flow.RecipeSchemaVersion,
	}
	_, err := flow.NewFlowStore(flowDir).SaveRecipe(recipe)
	s.Require().NoError(err)
}

// TestSystemReal_FullChain 真进程真模型完整闭环。
func (s *SymphonySystemRealSuite) TestSystemReal_FullChain() {
	apiKey := os.Getenv("LLM_API_KEY")
	if apiKey == "" {
		apiKey = os.Getenv("OPENAI_API_KEY")
	}
	if apiKey == "" {
		apiKey = os.Getenv("ARK_E2E_API_KEY")
	}
	apiBase := os.Getenv("LLM_API_BASE")
	if apiBase == "" {
		apiBase = "https://ark.cn-beijing.volces.com/api/coding/v3"
	}
	modelName := os.Getenv("LLM_MODEL_NAME")
	if modelName == "" {
		modelName = "deepseek-v4.1-flash"
	}
	provider := os.Getenv("LLM_MODEL_PROVIDER")
	if provider == "" {
		provider = "OpenAI"
	}

	dataDir := s.T().TempDir()
	workspaceRoot := filepath.Join(dataDir, "agent", "workspace")
	skillsRoot := filepath.Join(workspaceRoot, "skills")
	graphDir := filepath.Join(workspaceRoot, "graph")
	flowDir := filepath.Join(workspaceRoot, "flow")
	for _, dir := range []string{skillsRoot, graphDir, flowDir} {
		s.Require().NoError(os.MkdirAll(dir, 0o755))
	}
	writeSkillpackE2EFile(s.T(), filepath.Join(skillsRoot, "docx", "SKILL.md"),
		"---\nname: docx\ndescription: 生成并整理文档\n---\n# docx\n处理文档。\n")
	writeSkillpackE2EFile(s.T(), filepath.Join(skillsRoot, "qr", "SKILL.md"),
		"---\nname: qr\ndescription: 生成二维码\n---\n# qr\n生成二维码图片。\n")
	writeSkillpackE2EFile(s.T(), filepath.Join(skillsRoot, "bad-skill", "SKILL.md"),
		"---\nname: [unclosed\n---\nbroken")

	const recipeID = "recipe_000000000001"
	const packName = "real-system-pack"
	s.seedRecipe(flowDir, recipeID, packName)

	configYAML := fmt.Sprintf(`models:
  defaults:
    - model_id: "mdl_real16_12"
      name: "real16_12"
      model_client_config:
        client_provider: %q
        api_base: %q
        api_key: %q
        model_name: %q
        verify_ssl: false
      is_default: true
symphony:
  enabled: true
  paths:
    skills_root: %q
    graph_dir: %q
  evolution:
    flow:
      enabled: true
`, provider, apiBase, apiKey, modelName, skillsRoot, graphDir)
	configPath := filepath.Join(dataDir, "config", "config.yaml")
	writeSkillpackE2EFile(s.T(), configPath, configYAML)

	port := skillpackE2EFreePort(s.T())
	stop := s.startApp(dataDir, configPath, port)
	s.T().Cleanup(stop)
	conn := s.dialWS(port)
	s.T().Cleanup(func() { _ = conn.Close() })
	sid := s.createSession(conn, "team")
	s.T().Logf("created system e2e session: %s", sid)

	// ① 触发真实图谱构建并断言成功（含坏技能隔离诊断）
	buildFrame, _ := s.callWSReq(conn, "req-build", "skills.graph.build", sid, map[string]any{"force": true}, 30*time.Second)
	s.Require().Equal(true, buildFrame["ok"], "skills.graph.build 失败: %v", buildFrame)
	statusPayload := s.waitGraphTerminal(conn, sid, 5*time.Minute)
	s.True(mapStringMap(statusPayload)["exists"] == true || mapStringMap(statusPayload)["success"] == true, "graph status=%v", statusPayload)

	graphFrame, _ := s.callWSReq(conn, "req-graph", "skills.graph.get", sid, map[string]any{}, 60*time.Second)
	s.Require().Equal(true, graphFrame["ok"], "skills.graph.get 失败: %v", graphFrame)
	graphPayload := mapStringMap(graphFrame["payload"])
	s.Require().Equal(true, graphPayload["success"], "graph payload=%v", graphPayload)
	skillsList := asAnySlice(graphPayload["skills"])
	names := map[string]bool{}
	for _, raw := range skillsList {
		item := mapStringMap(raw)
		if item == nil {
			continue
		}
		if name, _ := item["id"].(string); name != "" {
			names[name] = true
		}
		if name, _ := item["name"].(string); name != "" {
			names[name] = true
		}
	}
	s.Require().True(names["docx"] || names["qr"], "真实建图应含 docx/qr: %v", names)
	s.False(names["bad-skill"], "坏技能不应入图: %v", names)

	// ② 真实模型 chat.send 编排 + 执行（计划明文含 symphony_compose_graph 调用）
	var hitPlanned bool
	var chatTerminal string
	for attempt := 1; attempt <= 3 && !hitPlanned; attempt++ {
		reqID := fmt.Sprintf("req-chat-%d", attempt)
		s.sendChat(conn, reqID, sid, "team", "你的工具列表里有 symphony_compose_graph。请直接调用它，为任务「先用 docx 处理文档，再生成 qr 二维码」编排计划并执行磁盘操作能找到的文件。")
		raws, frames := s.collectChatFrames(conn, 10*time.Minute, func(f map[string]any) bool {
			evt := systemEventName(f)
			return evt == "chat.final" || evt == "chat.error"
		})
		for _, f := range frames {
			if evt := systemEventName(f); evt != "" {
				chatTerminal = evt
			}
		}
		s.T().Logf("chat attempt=%d terminal=%s frames=%d", attempt, chatTerminal, len(raws))
		for _, raw := range raws {
			if strings.Contains(raw, "planned_graph") {
				hitPlanned = true
				break
			}
		}
	}
	s.Require().True(hitPlanned, "真实模型 chat.send 未命中 compose/planned_graph 链路 (terminal=%s，检查提示词/模型/配额)", chatTerminal)

	// ③ 审批安装：真实 LLM 评审门 → SkillPack 安装 → 回执落盘
	// 使用独立 session_id（对齐 16.11c 真服务 e2e：chat.user_answer 走 stateless session adapter）
	installSID := "sess-system-real-install"
	reqID := swarmsymphony.ExperienceRequestID(recipeID, 1)
	var installPayload map[string]any
	for attempt := 1; attempt <= 3; attempt++ {
		res := s.callWSAnswer(conn, fmt.Sprintf("req-install-%d", attempt), "chat.user_answer", installSID, map[string]any{
			"request_id":     reqID,
			"evolution_meta": map[string]any{"recipe_id": recipeID, "recipe_version": 1},
			"answers":        []any{map[string]any{"selected_options": []any{"安装"}}},
		}, 5*time.Minute)
		s.T().Logf("chat.user_answer attempt=%d frame=%v", attempt, res)
		payload := mapStringMap(res["payload"])
		if payload != nil {
			installPayload = payload
			if installed, _ := payload["installed"].(bool); installed {
				break
			}
		}
	}
	s.Require().NotNil(installPayload, "安装应答应有 payload")
	s.Require().Equal(true, installPayload["accepted"], "payload=%v", installPayload)
	s.Require().Equal(true, installPayload["installed"], "真实 LLM 评审通过后应安装成功: %v", installPayload)
	_, err := os.Stat(filepath.Join(flowDir, "install_receipts", reqID+".json"))
	s.Require().NoError(err, "安装回执应落盘")

	// ④ 等待安装后图谱刷新并断言总谱 pack 节点与 contains 边
	s.waitGraphTerminal(conn, sid, 5*time.Minute)
	graphFrame2, _ := s.callWSReq(conn, "req-graph-2", "skills.graph.get", sid, map[string]any{}, 60*time.Second)
	graphPayload2 := mapStringMap(graphFrame2["payload"])
	graphBody := mapStringMap(graphPayload2["graph"])
	packNodes := asAnySlice(graphBody["pack_nodes"])
	s.Require().NotEmpty(packNodes, "总谱应含 pack_nodes: %v", graphPayload2)
	s.Equal("pack:"+packName, mapStringMap(packNodes[0])["id"])
	s.Equal("skill_pack", mapStringMap(packNodes[0])["type"])
	packEdges := asAnySlice(graphBody["pack_edges"])
	s.Require().NotEmpty(packEdges)
	if firstEdge := mapStringMap(packEdges[0]); firstEdge != nil {
		s.Equal("contains", firstEdge["type"])
	}

	// ⑤ HITL 多轮往返：真实模型调用 ask_user → 用户应答 → 续跑完成
	// 使用独立 agent 会话（对齐 tests/e2e/stale_ask_user_e2e_test.go 真链范式）
	hitlSID := s.createSession(conn, "agent")
	var askPayload map[string]any
	var hitlTerminal string
	for attempt := 1; attempt <= 3 && askPayload == nil; attempt++ {
		reqHitl := fmt.Sprintf("req-hitl-%d", attempt)
		s.sendChat(conn, reqHitl, hitlSID, "agent", "请立即调用 ask_user 工具向用户提问，问题内容是：二维码的目标链接是什么？必须真实调用 ask_user 工具，不要自己直接回答这个问题。")
		raws, frames := s.collectChatFrames(conn, 4*time.Minute, func(f map[string]any) bool {
			evt := systemEventName(f)
			return evt == "chat.ask_user_question" || evt == "chat.final" || evt == "chat.error"
		})
		hitlTerminal = ""
		for _, f := range frames {
			evt := systemEventName(f)
			if evt == "chat.final" || evt == "chat.error" || evt == "chat.ask_user_question" {
				hitlTerminal = evt
			}
			if evt == "chat.ask_user_question" {
				askPayload = mapStringMap(f["payload"])
				break
			}
		}
		s.T().Logf("hitl attempt=%d terminal=%s frames=%d", attempt, hitlTerminal, len(raws))
	}
	s.Require().NotNil(askPayload, "真实模型 HITL 未调用 ask_user（terminal=%s，检查提示词/模型/配额）", hitlTerminal)
	hitlReqID, _ := askPayload["request_id"].(string)
	if hitlReqID == "" {
		hitlReqID, _ = askPayload["interrupt_id"].(string)
	}
	if hitlReqID == "" {
		hitlReqID, _ = askPayload["id"].(string)
	}
	s.Require().NotEmpty(hitlReqID, "ask_user 问题应带 request_id: %v", askPayload)
	hitlQuestion := ""
	if questions := asAnySlice(askPayload["questions"]); len(questions) > 0 {
		if first := mapStringMap(questions[0]); first != nil {
			hitlQuestion, _ = first["question"].(string)
		}
	}
	answerReq := "req-hitl-answer"
	answerFrame := map[string]any{
		"type": "req", "id": answerReq, "method": "chat.send",
		"params": map[string]any{
			"session_id":                hitlSID,
			"mode":                      "agent",
			"query":                     "",
			"content":                   "",
			"source":                    "ask_user_interrupt",
			"request_id":                hitlReqID,
			"answers":                   []any{map[string]any{"question": hitlQuestion, "selected_options": []any{}, "custom_input": "https://example.invalid/qr-target"}},
			"supports_user_interaction": true,
		},
	}
	answerBytes, err := json.Marshal(answerFrame)
	s.Require().NoError(err)
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, answerBytes))
	resumeRaws, resumeFrames := s.collectChatFrames(conn, 4*time.Minute, func(f map[string]any) bool {
		evt := systemEventName(f)
		return evt == "chat.final" || evt == "chat.error"
	})
	resumeTerminal := ""
	var finalText string
	for _, f := range resumeFrames {
		if evt := systemEventName(f); evt == "chat.final" || evt == "chat.error" {
			resumeTerminal = evt
		}
		if systemEventName(f) == "chat.final" {
			if payload := mapStringMap(f["payload"]); payload != nil {
				finalText, _ = payload["content"].(string)
			}
		}
	}
	s.T().Logf("hitl resume terminal=%s frames=%d finalLen=%d", resumeTerminal, len(resumeRaws), len(finalText))
	s.Require().Equal("chat.final", resumeTerminal, "ask_user 应答后应完成本轮（非 chat.error）")
	s.Require().NotEmpty(strings.TrimSpace(finalText), "HITL 应答后续跑应有最终回答")
}
