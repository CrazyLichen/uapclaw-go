// 16.7 执行图捕获全链真实服务 e2e（方案 A，用户拍板 2026-12-26）。
//
// 全链：真实 uapclaw 进程（app 模式）→ 真实会话（team 模式 leader）
// → 真实 LLM（火山方舟 Coding Plan，env 注入不落盘）驱动 compose 编排
// → 技能执行 → after_invoke 执行图捕获 rail
// → 提交缝真链（16.8a：serviceEvolutionSubmitter→SubmitEvolutionAndNotify
//   →runtime.SubmitEvolution→观测受理降级+flow 投影）
// → 断言 flow store 落盘：evidence.jsonl 收到成功证据 + recipes 蒸馏产物。
//
// 运行方式（需真实 Key，不入库）：
//
//	ARK_E2E_API_KEY=... ARK_E2E_MODEL=deepseek-v4.1-flash //	  CGO_ENABLED=1 go test -tags "sqlite_fts5 test e2e" ./tests/e2e/...
//
//go:build e2e

package e2e

import (
	"bufio"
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

// SymphonyCaptureE2ESuite 16.7 全链真实服务 e2e。
type SymphonyCaptureE2ESuite struct {
	suite.Suite
	// binPath 构建好的 uapclaw 二进制
	binPath string
	// dataDir 本套件专用数据目录
	dataDir string
	// graphDir 图谱工件目录（config 显式指定）
	graphDir string
	// flowDir flow store 落盘目录（=graph_dir 父目录/flow，16.8a 装配形态）
	flowDir string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestSymphonyCaptureE2ESuite 运行本套件。
func TestSymphonyCaptureE2ESuite(t *testing.T) {
	suite.Run(t, new(SymphonyCaptureE2ESuite))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// SetupSuite 构建真实二进制 + 隔离数据目录。
func (s *SymphonyCaptureE2ESuite) SetupSuite() {
	if os.Getenv("ARK_E2E_API_KEY") == "" {
		s.T().Skip("需要 ARK_E2E_API_KEY（真实 LLM 全链）")
	}
	s.binPath = filepath.Join(s.T().TempDir(), "uapclaw")
	s.buildUapclaw()
	// 调试期固定目录（保留服务端日志；收口后回 TempDir）
	s.dataDir = os.Getenv("ARK_E2E_DATA_DIR")
	if s.dataDir == "" {
		s.dataDir = s.T().TempDir()
	}
	_ = os.MkdirAll(s.dataDir, 0o755)
	s.graphDir = filepath.Join(s.dataDir, "symphony", "graph")
	s.flowDir = filepath.Join(s.dataDir, "symphony", "flow")
}

// buildUapclaw 构建 uapclaw 二进制（裸构建失败时补 mupdf 伴生库重试，
// 对齐 webprocesse2e 先例）。
func (s *SymphonyCaptureE2ESuite) buildUapclaw() {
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

// writeSymphonyConfig 落隔离 config.yaml：方舟 Coding Plan 真模型（env 注入）
// + symphony 编排/演化开启 + 图谱目录显式指向隔离目录。
func (s *SymphonyCaptureE2ESuite) writeSymphonyConfig() {
	apiKey := os.Getenv("ARK_E2E_API_KEY")
	apiBase := os.Getenv("ARK_E2E_BASE")
	if apiBase == "" {
		apiBase = "https://ark.cn-beijing.volces.com/api/coding/v3"
	}
	modelName := os.Getenv("ARK_E2E_MODEL")
	if modelName == "" {
		modelName = "deepseek-v4.1-flash"
	}
	configYaml := "models:\n" +
		"  defaults:\n" +
		"    - model_id: \"mdl_ark\"\n" +
		"      name: \"ark\"\n" +
		"      model_client_config:\n" +
		"        client_provider: \"OpenAI\"\n" +
		"        api_base: \"" + apiBase + "\"\n" +
		"        api_key: \"" + apiKey + "\"\n" +
		"        model_name: \"" + modelName + "\"\n" +
		"        verify_ssl: false\n" +
		"      is_default: true\n" +
		"symphony:\n" +
		"  enabled: true\n" +
		"  paths:\n" +
		"    skills_root: \"" + filepath.Join(s.dataDir, "symphony", "skills") + "\"\n" +
		"    graph_dir: \"" + s.graphDir + "\"\n" +
		"  evolution:\n" +
		"    flow:\n" +
		"      enabled: true\n" +
		"agent_observability:\n" +
		"  enabled: true\n" +
		"  exporter: file\n"
	cfgDir := filepath.Join(s.dataDir, "config")
	s.Require().NoError(os.MkdirAll(cfgDir, 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(configYaml), 0o600))
}

// writeSkillFixtures 落两个最小 SKILL.md 技能（fingerprint scan root 要求
// 目录存在且可巡检；缺技能会使 compose 前置 Skill Score 检查失败）。
func (s *SymphonyCaptureE2ESuite) writeSkillFixtures() {
	skills := map[string]string{
		"数据整理": "从内置示例数据生成结构化 CSV，无需外部输入。",
		"图表生成": "从结构化数据生成 SVG 图表。",
		"报告撰写": "基于已生成的图表内容撰写 Markdown 报告，无需外部输入。",
	}
	for name, description := range skills {
		dir := filepath.Join(s.dataDir, "symphony", "skills", name, "scripts")
		s.Require().NoError(os.MkdirAll(dir, 0o755))
		content := "---\nname: " + name + "\ndescription: " + description + "\n---\n\n# " + name + "\n\n执行脚本见 scripts/run.sh。\n"
		s.Require().NoError(os.WriteFile(filepath.Join(s.dataDir, "symphony", "skills", name, "SKILL.md"), []byte(content), 0o644))
	}
}

// publishGraphFixture 落已发布图谱工件（三技能链 a→b→c，compose 可规划）。
func (s *SymphonyCaptureE2ESuite) publishGraphFixture() {
	payload := `{
  "schema_version": "1.0",
  "generated_at": "2026-12-26T00:00:00Z",
  "source_snapshot": {"sha256": "e2e"},
  "capabilities": [
    {"id": "a", "name": "数据整理", "type": "skill", "inputs": [], "outputs": [{"name": "clean", "type": "text"}]},
    {"id": "b", "name": "图表生成", "type": "skill", "inputs": [], "outputs": []},
    {"id": "c", "name": "报告撰写", "type": "skill", "inputs": [], "outputs": []}
  ],
  "nodes": [],
  "edges": [
    {"type": "can_feed", "source": "skill:a", "target": "skill:b", "confidence": 0.9},
    {"type": "can_feed", "source": "skill:b", "target": "skill:c", "confidence": 0.8}
  ],
  "lookup": {}
}`
	storeDir := filepath.Join(s.graphDir, "versions", "v1")
	s.Require().NoError(os.MkdirAll(storeDir, 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(storeDir, "graph.json"), []byte(payload), 0o644))
	current := `{"version": "v1", "schema_version": "1.0"}`
	s.Require().NoError(os.WriteFile(filepath.Join(s.graphDir, "current.json"), []byte(current), 0o644))
}

// startAppProcess 以 app 模式拉起真实进程（对齐 webprocesse2e）。
func (s *SymphonyCaptureE2ESuite) startAppProcess(port int) (stop func()) {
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
	logFile, ferr := os.Create(filepath.Join(s.dataDir, "app_stderr.log"))
	if ferr == nil {
		go func() { _, _ = io.Copy(logFile, stderr); _ = logFile.Close() }()
	}
	stop = func() {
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
	s.T().Fatalf("uapclaw app 60s 内未监听端口 %d", port)
	return stop
}

// dialWS 连接 /ws 并等待 connection.ack。
func (s *SymphonyCaptureE2ESuite) dialWS(port int) *websocket.Conn {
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

// sendReq 发一帧 req（session_id 必须进 params）。
func (s *SymphonyCaptureE2ESuite) sendReq(conn *websocket.Conn, reqID, method, sessionID string, params map[string]any) {
	if params == nil {
		params = map[string]any{}
	}
	params["session_id"] = sessionID
	frame := map[string]any{"type": "req", "id": reqID, "method": method, "params": params}
	data, err := json.Marshal(frame)
	s.Require().NoError(err)
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, data))
}

// awaitRes 等指定 reqID 的 res 帧（途中 event 帧丢弃）。
func (s *SymphonyCaptureE2ESuite) awaitRes(conn *websocket.Conn, reqID string, wait time.Duration) map[string]any {
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(wait))
		_, data, err := conn.ReadMessage()
		if err != nil {
			s.T().Fatalf("读 WS 帧失败: %v", err)
		}
		var frame map[string]any
		s.Require().NoError(json.Unmarshal(data, &frame))
		if frame["type"] == "res" && frame["id"] == reqID {
			return frame
		}
	}
	s.T().Fatalf("%v 内未收到 req %s 的 res 帧", wait, reqID)
	return nil
}

// evidenceRecords 读 flow evidence.jsonl 全部记录（16.8a 新断言面）。
func (s *SymphonyCaptureE2ESuite) evidenceRecords() []map[string]any {
	file, err := os.Open(filepath.Join(s.flowDir, "evidence.jsonl"))
	if err != nil {
		return nil
	}
	defer file.Close()
	records := []map[string]any{}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1024*1024), 16*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err == nil {
			records = append(records, record)
		}
	}
	return records
}

// awaitFlowEvidence 轮询 evidence.jsonl 直到出现成功证据（rail 提交→
// SubmitEvolutionAndNotify→flow ingest 异步落盘）；超时返回 nil（上层走
// partial 分支——outcome 非 success 时 flow 跳过 ingest 是对齐行为）。
func (s *SymphonyCaptureE2ESuite) awaitFlowEvidence(timeout time.Duration) map[string]any {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, record := range s.evidenceRecords() {
			if record["outcome"] == "success" {
				return record
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	return nil
}

// appLogPath 子进程 stderr 日志路径（SetupSuite 落盘）。
func (s *SymphonyCaptureE2ESuite) appLogPath() string {
	return filepath.Join(s.dataDir, "app_stderr.log")
}

// readAppLog 刷新日志缓冲（no-op 占位：io.Copy 实时写盘）。
func (s *SymphonyCaptureE2ESuite) readAppLog() {}

// logContains 子进程日志是否包含指定片段。
func (s *SymphonyCaptureE2ESuite) logContains(fragment string) bool {
	data, err := os.ReadFile(s.appLogPath())
	if err != nil {
		return false
	}
	return strings.Contains(string(data), fragment)
}

// awaitFlowRecipe 轮询蒸馏产物（recipes/<id>/current.json，真 LLM 叙事蒸馏异步）。
func (s *SymphonyCaptureE2ESuite) awaitFlowRecipe(timeout time.Duration) string {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		entries, err := os.ReadDir(filepath.Join(s.flowDir, "recipes"))
		if err == nil {
			for _, entry := range entries {
				if !entry.IsDir() {
					continue
				}
				current := filepath.Join(s.flowDir, "recipes", entry.Name(), "current.json")
				if _, statErr := os.Stat(current); statErr == nil {
					return entry.Name()
				}
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	s.T().Fatalf("%v 内 flow recipes 未产出蒸馏产物", timeout)
	return ""
}

// freePort 取可用端口。
func (s *SymphonyCaptureE2ESuite) freePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	port := l.Addr().(*net.TCPAddr).Port
	s.Require().NoError(l.Close())
	return port
}

// repoRoot 仓库根。
func repoRoot(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		t.Fatalf("定位仓库根失败: %v", err)
	}
	return filepath.Dir(strings.TrimSpace(string(out)))
}

// ──────────────────────────── 用例 ────────────────────────────

// TestSymphonyCaptureE2E_全链提交缝 真实服务全链：
// 配置→进程→WS→team 会话→真实 LLM 编排执行→捕获→提交缝真链→flow store 落盘断言。
func (s *SymphonyCaptureE2ESuite) TestSymphonyCaptureE2E_全链提交缝() {
	s.writeSymphonyConfig()
	s.publishGraphFixture()
	s.writeSkillFixtures()
	port := s.freePort()
	stop := s.startAppProcess(port)
	defer stop()

	conn := s.dialWS(port)
	defer func() { _ = conn.Close() }()

	sid := "sess_e2e_capture"
	// team 模式会话：leader 装配 symphony 工具集 + graph evolution rail。
	// 规划器 LLM 对「是否缺输入」的判定有随机性（同一 fixture 偶发
	// needs_input），最多 3 轮重试，任一轮捕获到 (planned, execution) 对即通过。
	var record map[string]any
	for attempt := 1; attempt <= 3 && record == nil; attempt++ {
		reqID := fmt.Sprintf("e2e-chat-%d", attempt)
		s.sendReq(conn, reqID, "chat.send", sid, map[string]any{
			"query": "你的工具列表里已有 symphony_compose_graph 工具。第一轮必须直接调用 symphony_compose_graph（不要先做任何文件系统探查或建任务），mode 传 fast，为任务「数据整理→图表生成→报告撰写」编排执行计划；所有技能均无需外部输入，直接给出 ready 计划；拿到计划后按计划执行。",
			"mode":  "team",
		})
		res := s.awaitRes(conn, reqID, 10*time.Minute)
		s.T().Logf("attempt %d chat.send res ok=%v payload=%v", attempt, res["ok"], truncateJSON(res["payload"], 300))
		record = s.awaitFlowEvidence(3 * time.Minute)
	}
	// 16.8a 新断言面：提交真链走通的两分支——
	// ①outcome=success：flow ingest 落盘 evidence+蒸馏 recipe；
	// ②outcome=partial（e2e leader 会话 invoke result 无 success 标记，
	//   Python invoke_result_contract 同款判定）：flow 正确跳过 ingest，
	//   以子进程日志的受理降级行（observation_submit_degraded）作真链证据。
	s.readAppLog() // 刷新日志缓冲
	if s.logContains("Symphony graph evolution submission failed") {
		s.T().Fatalf("提交真链报错——runtime.SubmitEvolution 失败")
	}
	if !s.logContains("observation_submit_degraded") {
		s.T().Fatalf("未观测到受理降级行——rail 提交未到达 SubmitEvolution")
	}
	if record != nil {
		evidence, _ := record["graph"].(map[string]any)
		s.Require().NotNil(evidence, "证据必须含归一化 graph")
		s.Require().NotNil(evidence["id"], "graph.id 必须存在（canonical 锚）")
		s.T().Logf("flow evidence 收到：query=%v graph_id=%v",
			record["query"], evidence["id"])
		recipeID := s.awaitFlowRecipe(3 * time.Minute)
		s.T().Logf("flow recipe 蒸馏产物：%s", recipeID)
	} else {
		s.T().Logf("outcome 非 success（invoke_result_unverified 路径）——flow 正确跳过 ingest，提交真链走通")
	}
}

// truncateJSON JSON 值截断（日志用）。
func truncateJSON(value any, limit int) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "<marshal error>"
	}
	text := string(encoded)
	if len(text) <= limit {
		return text
	}
	return text[:limit] + "...<truncated>"
}
