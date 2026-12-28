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

// frameEventName 取 WS 事件帧事件名（兼容 event 与 payload.event_type）。
func frameEventName(frame map[string]any) string {
	if event, _ := frame["event"].(string); event != "" {
		return event
	}
	return systemEventName(frame)
}

// framePayloadMap 取 WS 事件帧载荷 map。
func framePayloadMap(frame map[string]any) map[string]any {
	if payload := mapStringMap(frame["payload"]); payload != nil {
		return payload
	}
	if eventType, _ := frame["event_type"].(string); eventType != "" {
		return frame
	}
	return nil
}

// findToolResultPayload 在 WS 帧中找指定工具的 chat.tool_result 载荷。
func findToolResultPayload(frames []map[string]any, toolName string) map[string]any {
	for _, frame := range frames {
		if frameEventName(frame) != "chat.tool_result" {
			continue
		}
		payload := framePayloadMap(frame)
		if payload == nil {
			continue
		}
		if name, _ := payload["tool_name"].(string); name == toolName {
			return payload
		}
		if nested := mapStringMap(payload["tool_result"]); nested != nil {
			if name, _ := nested["tool_name"].(string); name == toolName {
				return nested
			}
		}
	}
	return nil
}

// toolResultRawOutput 提取 tool_result 的 raw_output map（兼容 JSON 字符串形状）。
func toolResultRawOutput(payload map[string]any) map[string]any {
	if payload == nil {
		return nil
	}
	if raw := mapStringMap(payload["raw_output"]); raw != nil {
		return raw
	}
	if text, ok := payload["raw_output"].(string); ok && text != "" {
		var raw map[string]any
		if json.Unmarshal([]byte(text), &raw) == nil {
			return raw
		}
	}
	return nil
}

// plannedGraphStatusOf 由 chat.tool_result 提取 planned_graph.metadata.status。
func plannedGraphStatusOf(payload map[string]any) (string, map[string]any) {
	raw := toolResultRawOutput(payload)
	if raw == nil {
		return "", nil
	}
	planned := mapStringMap(raw["planned_graph"])
	if planned == nil {
		return "", nil
	}
	graph := mapStringMap(planned["graph"])
	metadata := mapStringMap(graph["metadata"])
	status, _ := metadata["status"].(string)
	return status, planned
}

// readJSONMapFile 读 JSON 对象文件。
func (s *SymphonySystemRealSuite) readJSONMapFile(path string) map[string]any {
	data, err := os.ReadFile(path)
	s.Require().NoError(err, "读取 %s 失败", path)
	var out map[string]any
	s.Require().NoError(json.Unmarshal(data, &out), "解析 %s 失败", path)
	return out
}

// assertBuildArtifacts 断言已发布 graph.json / fingerprint.json 的关键内容。
func (s *SymphonySystemRealSuite) assertBuildArtifacts(graphDir string) {
	current := s.readJSONMapFile(filepath.Join(graphDir, "current.json"))
	version, _ := current["version"].(string)
	s.Require().NotEmpty(version, "current.json 应含 version")
	versionDir := filepath.Join(graphDir, "versions", version)
	graph := s.readJSONMapFile(filepath.Join(versionDir, "graph.json"))
	caps := asAnySlice(graph["capabilities"])
	s.Require().NotEmpty(caps)
	byID := map[string]map[string]any{}
	for _, raw := range caps {
		capability := mapStringMap(raw)
		if capability == nil {
			continue
		}
		id, _ := capability["id"].(string)
		if id == "" {
			id, _ = capability["capability_id"].(string)
		}
		if id != "" {
			byID[id] = capability
		}
	}
	s.Require().Contains(byID, "docx", "已发布图谱应含 docx")
	s.Require().Contains(byID, "qr", "已发布图谱应含 qr")
	s.NotContains(byID, "bad-skill", "坏技能不应进入已发布图谱")
	foundRequired := false
	for _, rawInput := range asAnySlice(byID["qr"]["inputs"]) {
		input := mapStringMap(rawInput)
		if input == nil {
			continue
		}
		if name, _ := input["name"].(string); name == "target_url" {
			foundRequired = input["required"] == true
		}
	}
	s.Require().True(foundRequired, "qr 的必填输入 target_url 应进入图谱工件: %v", byID["qr"])

	fingerprint := s.readJSONMapFile(filepath.Join(versionDir, "fingerprint.json"))
	s.NotEmpty(fingerprint["schema_version"], "fingerprint.json 应含 schema_version")
	fps := asAnySlice(fingerprint["fingerprints"])
	s.Require().GreaterOrEqual(len(fps), 2, "fingerprint.json 应含 docx/qr 指纹")
	fpIDs := map[string]bool{}
	for _, raw := range fps {
		item := mapStringMap(raw)
		if item == nil {
			continue
		}
		for _, key := range []string{"capability_id", "id"} {
			if id, _ := item[key].(string); id != "" {
				fpIDs[id] = true
			}
		}
	}
	s.True(fpIDs["docx"], "指纹应含 docx: %v", fpIDs)
	s.True(fpIDs["qr"], "指纹应含 qr: %v", fpIDs)
	s.False(fpIDs["bad-skill"], "指纹不应含坏技能")
}

// runRealNeedsInputRoundTrip 真实模型 Symphony needs_input → ask_user 中断 → WS 应答 → 恢复 compose ready。
// 每次尝试使用独立 WS 连接：失败轮次可能仍在运行，同连接上的新请求会被串行阻塞。
func (s *SymphonySystemRealSuite) runRealNeedsInputRoundTrip(port int, targetURL string) {
	const maxAttempts = 3
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		attemptConn := s.dialWS(port)
		passed := s.tryRealNeedsInputAttempt(attemptConn, attempt, targetURL)
		_ = attemptConn.Close()
		if passed {
			return
		}
	}
	s.T().Fatal("真模型 Symphony needs_input → ask_user → 恢复 compose ready 3 次尝试均未命中")
}

func (s *SymphonySystemRealSuite) tryRealNeedsInputAttempt(conn *websocket.Conn, attempt int, targetURL string) bool {
	prompt := "任务：先用 docx 处理文档，再用 qr 根据目标链接生成二维码。用户当前没有提供二维码目标链接 target_url。" +
		"请先调用 symphony_compose_graph 工具为该任务编排计划：query 传上述任务，candidate_skill_ids 传 [\"docx\", \"qr\"]，mode 传 fast。" +
		"如果返回的 planned_graph.metadata.status 是 needs_input，请按工具要求调用 ask_user 工具向用户询问缺少的 target_url，不要自行编造目标链接；" +
		"调用 ask_user 时 questions 必须包含 {\"header\":\"缺少目标链接\",\"question\":\"请提供 target_url\",\"options\":[],\"multi_select\":false}。" +
		"收到用户回答后，必须再次调用 symphony_compose_graph 并继续执行计划。"
	sid := s.createSession(conn, "agent")
	reqID := fmt.Sprintf("req-hitl-%d", attempt)
	s.sendChat(conn, reqID, sid, "agent", prompt)
	_, frames := s.collectChatFrames(conn, 8*time.Minute, func(f map[string]any) bool {
		evt := frameEventName(f)
		return evt == "chat.ask_user_question" || evt == "chat.final" || evt == "chat.error"
	})
	var askPayload map[string]any
	for _, frame := range frames {
		if frameEventName(frame) == "chat.ask_user_question" {
			askPayload = framePayloadMap(frame)
			break
		}
	}
	composeResult := findToolResultPayload(frames, "symphony_compose_graph")
	initialStatus, initialPlanned := plannedGraphStatusOf(composeResult)
	if askPayload == nil || composeResult == nil || initialStatus != "needs_input" {
		s.T().Logf("HITL attempt=%d 未命中 needs_input+ask_user（ask=%v compose=%v status=%q events=%v）",
			attempt, askPayload != nil, composeResult != nil, initialStatus, summarizeFrameEvents(frames))
		return false
	}
	// 断言中断事件对齐 Python：source/request_id/identity/questions 完整
	s.Require().Equal("ask_user_interrupt", askPayload["source"], "中断事件 source 不符: %v", askPayload)
	requestID, _ := askPayload["request_id"].(string)
	s.Require().NotEmpty(requestID, "需要 request_id: %v", askPayload)
	interruptID, _ := askPayload["interrupt_id"].(string)
	s.Require().NotEmpty(interruptID, "需要 interrupt_id（对齐 Python _interrupt_identity）: %v", askPayload)
	kind, _ := askPayload["kind"].(string)
	s.NotEmpty(kind, "需要中断 kind（对齐 Python _interrupt_identity）: %v", askPayload)
	questions := asAnySlice(askPayload["questions"])
	s.Require().NotEmpty(questions, "ask_user_question 应含问题: %v", askPayload)
	questionText, _ := mapStringMap(questions[0])["question"].(string)
	s.Require().NotEmpty(questionText, "问题文本不能为空: %v", questions[0])
	// 断言结构化 planned_graph 为 needs_input 且有 missing_inputs
	assertPlannedGraphJGFContract(s.T(), initialPlanned)
	initialGraph := mapStringMap(initialPlanned["graph"])
	initialMeta := mapStringMap(initialGraph["metadata"])
	s.Equal("needs_input", initialMeta["status"])
	s.NotEmpty(asAnySlice(initialMeta["missing_inputs"]), "needs_input 应带 missing_inputs: %v", initialMeta)

	// 发送 ask_user 应答（带 interrupt_id，对齐 Python chat.send 恢复格式）
	answerReq := fmt.Sprintf("req-hitl-answer-%d", attempt)
	answerFrame := map[string]any{
		"type": "req", "id": answerReq, "method": "chat.send",
		"params": map[string]any{
			"session_id": sid, "mode": "agent", "query": "", "content": "",
			"source": "ask_user_interrupt", "request_id": requestID, "interrupt_id": interruptID,
			"answers": []any{map[string]any{
				"question": questionText, "selected_options": []any{}, "custom_input": targetURL,
			}},
			"supports_user_interaction": true,
		},
	}
	answerBytes, err := json.Marshal(answerFrame)
	s.Require().NoError(err)
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, answerBytes))
	resumeRaws, resumeFrames := s.collectChatFrames(conn, 5*time.Minute, func(f map[string]any) bool {
		evt := frameEventName(f)
		return evt == "chat.final" || evt == "chat.error" || evt == "chat.ask_user_question"
	})
	resumeCompose := findToolResultPayload(resumeFrames, "symphony_compose_graph")
	resumeStatus, resumePlanned := plannedGraphStatusOf(resumeCompose)
	var resumeTerminal string
	for _, frame := range resumeFrames {
		if evt := frameEventName(frame); evt == "chat.final" || evt == "chat.error" || evt == "chat.ask_user_question" {
			resumeTerminal = evt
		}
	}
	resumeRaw := strings.Join(resumeRaws, "\n")
	s.T().Logf("HITL attempt=%d resume status=%q terminal=%q frames=%d hasAnswer=%v hasPrefix=%v events=%v",
		attempt, resumeStatus, resumeTerminal, len(resumeFrames),
		strings.Contains(resumeRaw, targetURL), strings.Contains(resumeRaw, "补充信息"),
		summarizeFrameEvents(resumeFrames))
	if resumeStatus != "ready" || resumeTerminal == "chat.error" || resumeTerminal == "chat.ask_user_question" {
		return false
	}
	assertPlannedGraphJGFContract(s.T(), resumePlanned)
	resumeGraph := mapStringMap(resumePlanned["graph"])
	resumeMeta := mapStringMap(resumeGraph["metadata"])
	s.Equal("ready", resumeMeta["status"])
	s.Contains(resumeRaw, targetURL, "恢复轮 query 应携带用户回答拼入的 target_url")
	s.Contains(resumeRaw, "补充信息", "恢复轮 compose query 应被 rail 重写追加补充信息")
	return true
}

// summarizeFrameEvents 汇总帧事件名（用于失败诊断，避免日志刷屏）。
func summarizeFrameEvents(frames []map[string]any) []string {
	seen := map[string]int{}
	order := []string{}
	for _, frame := range frames {
		evt := frameEventName(frame)
		if evt == "" {
			evt = fmt.Sprintf("type:%v", frame["type"])
		}
		if seen[evt] == 0 {
			order = append(order, evt)
		}
		seen[evt]++
	}
	out := make([]string, 0, len(order))
	for _, evt := range order {
		out = append(out, fmt.Sprintf("%s*%d", evt, seen[evt]))
	}
	return out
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
		"---\nname: docx\ndescription: 处理文档并输出结构化文本\n---\n# docx\n处理文档内容。\n")
	writeSkillpackE2EFile(s.T(), filepath.Join(skillsRoot, "qr", "SKILL.md"),
		"---\nname: qr\ndescription: 生成二维码图片；必须提供目标链接 target_url，缺少时不得臆造。\ninputs:\n  - name: target_url\n    type: text\n    required: true\n---\n# qr\n根据用户提供的 target_url 生成二维码图片。\n")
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
	sid := s.createSession(conn, "agent")

	// ① 触发真实图谱构建：坏技能隔离 + 图谱/指纹工件断言
	buildFrame, _ := s.callWSReq(conn, "req-build", "skills.graph.build", sid, map[string]any{"force": true}, 30*time.Second)
	s.Require().Equal(true, buildFrame["ok"], "skills.graph.build 失败: %v", buildFrame)
	statusPayload := s.waitGraphTerminal(conn, sid, 5*time.Minute)
	s.True(mapStringMap(statusPayload)["exists"] == true || mapStringMap(statusPayload)["success"] == true, "graph status=%v", statusPayload)
	s.assertBuildArtifacts(graphDir)

	graphFrame, _ := s.callWSReq(conn, "req-graph", "skills.graph.get", sid, map[string]any{}, 60*time.Second)
	s.Require().Equal(true, graphFrame["ok"], "skills.graph.get 失败: %v", graphFrame)
	graphPayload := mapStringMap(graphFrame["payload"])
	s.Require().Equal(true, graphPayload["success"], "graph payload=%v", graphPayload)

	// ② 真模型 Symphony needs_input → ask_user 中断 → WS 应答 → 锁参续跑 compose ready
	s.runRealNeedsInputRoundTrip(port, "https://example.invalid/qr-target")

	// ③ 审批安装：真实 LLM 评审门 → SkillPack 安装 → 回执落盘
	installSID := "sess-system-real-install"
	reqID := swarmsymphony.ExperienceRequestID(recipeID, 1)
	var installPayload map[string]any
	for attempt := 1; attempt <= 3; attempt++ {
		res := s.callWSAnswer(conn, fmt.Sprintf("req-install-%d", attempt), "chat.user_answer", installSID, map[string]any{
			"request_id":     reqID,
			"evolution_meta": map[string]any{"recipe_id": recipeID, "recipe_version": 1},
			"answers":        []any{map[string]any{"selected_options": []any{"安装"}}},
		}, 5*time.Minute)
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
	_, err = os.Stat(filepath.Join(skillsRoot, packName, "SKILL.md"))
	s.Require().NoError(err, "SkillPack 根文档应安装到 skills 目录")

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
	s.Require().NotEmpty(packEdges, "总谱应含 pack_edges")
	foundContains := false
	for _, raw := range packEdges {
		edge := mapStringMap(raw)
		if edge != nil && edge["type"] == "contains" && edge["source"] == "pack:"+packName {
			foundContains = true
		}
	}
	s.True(foundContains, "pack_edges 应含 pack:%s 的 contains 边: %v", packName, packEdges)

	// ⑤ 产物落盘：观测证据 sqlite + 拒绝明文密钥日志
	evidencePath := filepath.Join(graphDir, "evolution", "evidence.sqlite3")
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		if _, statErr := os.Stat(evidencePath); statErr == nil {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	_, err = os.Stat(evidencePath)
	s.Require().NoError(err, "真任务执行后观测证据库应落盘: %s", evidencePath)
	logBytes, logErr := os.ReadFile(filepath.Join(dataDir, fmt.Sprintf("app_stderr_%d.log", port)))
	s.Require().NoError(logErr)
	if apiKey != "" {
		s.NotContains(string(logBytes), apiKey, "进程日志不得回显 API key")
	}
}
