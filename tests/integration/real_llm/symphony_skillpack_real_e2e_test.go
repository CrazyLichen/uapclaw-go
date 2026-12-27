//go:build integration && llm

// 16.11c 真实服务 + 真实 LLM 集成 e2e：
// 构建并拉起真实 uapclaw app 进程（隔离数据目录/配置/端口）→ WS 发起
// symphony_experience_* 审批应答安装（InstallCandidate 走真实 LLM 评审门）
// → SkillPack 安装/回执落盘 → 技能列表/详情/成员恢复/文件预览/版本切换/总谱 pack 节点
// → 重复应答与重启进程验证回执幂等恢复。
//
// 运行（凭据仅从 /root/.uapclaw/config/.env 注入 env，不落盘不回显）：
//   set -a; . /root/.uapclaw/config/.env; set +a
//   export LLM_API_KEY="$API_KEY" LLM_API_BASE="$API_BASE" LLM_MODEL_NAME="$MODEL_NAME" LLM_MODEL_PROVIDER="${MODEL_PROVIDER:-OpenAI}"
//   CGO_ENABLED=1 go test -tags "sqlite_fts5 test integration llm" ./tests/integration/real_llm/ -run TestSymphonySkillpackRealSuite -count=1 -v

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

const skillpackE2ESession = "sess-skillpack-e2e"

type SymphonySkillpackRealSuite struct {
	suite.Suite
	binPath string
}

func TestSymphonySkillpackRealSuite(t *testing.T) {
	suite.Run(t, new(SymphonySkillpackRealSuite))
}

func (s *SymphonySkillpackRealSuite) SetupSuite() {
	if os.Getenv("LLM_API_KEY") == "" && os.Getenv("OPENAI_API_KEY") == "" {
		s.T().Skip("需要 LLM_API_KEY（真实 LLM 16.11c e2e）")
	}
	s.binPath = filepath.Join(s.T().TempDir(), "uapclaw")
	s.buildUapclaw()
}

func (s *SymphonySkillpackRealSuite) buildUapclaw() {
	build := func(ldflags string) error {
		cmd := exec.Command("go", "build", "-o", s.binPath, "./cmd/uapclaw/")
		cmd.Dir = skillpackE2ERepoRoot(s.T())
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

func (s *SymphonySkillpackRealSuite) Test01_全链_真实服务真实LLM_SkillPack安装文件版本总谱() {
	apiKey := os.Getenv("LLM_API_KEY")
	if apiKey == "" {
		apiKey = os.Getenv("OPENAI_API_KEY")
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
	s.Require().NoError(os.MkdirAll(skillsRoot, 0o755))
	s.Require().NoError(os.MkdirAll(graphDir, 0o755))
	s.Require().NoError(os.MkdirAll(flowDir, 0o755))

	// 成员技能 + 版本历史 fixture
	writeSkillpackE2EFile(s.T(), filepath.Join(skillsRoot, "skill-a", "SKILL.md"), "---\nname: skill-a\ndescription: Alpha 技能\n---\n# skill-a new\n")
	writeSkillpackE2EFile(s.T(), filepath.Join(skillsRoot, "skill-b", "SKILL.md"), "---\nname: skill-b\ndescription: Beta 技能\n---\n# skill-b\n")
	writeSkillpackE2EFile(s.T(), filepath.Join(skillsRoot, "skill-a", ".archive", "versions", "content", "ver-old000000001", "SKILL.md"), "---\nname: skill-a\ndescription: Alpha 技能\n---\n# skill-a old body\n")
	versionIndex := `{"schema_version":2,"current_version":"1.0.0","installed_asset_id":"asset-a","versions":[{"version":"1.0.0","storage_id":"ver-old000000001","source":"skillhub","created_at":"2026-12-27T00:00:00Z","updated_at":"2026-12-27T00:00:00Z"}]}`
	writeSkillpackE2EFile(s.T(), filepath.Join(skillsRoot, "skill-a", ".archive", "versions", "index.json"), versionIndex)

	// 种子 active/verified recipe（安装仍走真实 ReviewAndPrepareInstall + 真实 LLM 评审门）
	recipeID := "recipe_000000000001"
	recipeVersion := 1
	packName := "symphony-e2e-pack"
	recipe := &flow.ExperienceRecipe{
		RecipeID: recipeID,
		Name:     packName,
		Version:  recipeVersion,
		Status:   flow.RecipeStatusActive,
		Grade:    flow.RecipeGradeVerified,
		Applicability: map[string]any{
			"task_description":   "依次使用 skill-a 与 skill-b 完成综合任务",
			"trigger_conditions": "需要 skill-a 后 skill-b 的任务",
		},
		CombinationStructure: map[string]any{
			"type": "skill_pack", "direction": "directed",
			"nodes": map[string]any{
				"skill-a": map[string]any{"label": "capability", "metadata": map[string]any{"version": "1.0", "capability_type": "skill", "skill_type": "skill", "description": "Alpha 技能", "inputs": []any{}, "outputs": []any{}}},
				"skill-b": map[string]any{"label": "capability", "metadata": map[string]any{"version": "1.0", "capability_type": "skill", "skill_type": "skill", "description": "Beta 技能", "inputs": []any{}, "outputs": []any{}}},
			},
			"edges":       []any{map[string]any{"source": "skill-a", "target": "skill-b", "relation": "can_feed"}},
			"loop_guards": []any{},
		},
		ExecutionNarrative: "先 skill-a 后 skill-b。",
		Quality:            map[string]any{"execution_count": 2, "success_count": 2, "pack_success_rate": 1.0, "qualified_edge_count": 1},
		Provenance:         map[string]any{"source": "trajectory_distillation", "sample_queries": []any{"e2e"}},
		SchemaVersion:      flow.RecipeSchemaVersion,
	}
	store := flow.NewFlowStore(flowDir)
	_, err := store.SaveRecipe(recipe)
	s.Require().NoError(err)

	// 已发布图谱工件 fixture（sk !== 空；WebGraphPayload 会扫描 SkillPack 产生 pack 段）
	graphArtifact := map[string]any{
		"schema_version": "1.0", "generated_at": "2026-12-27T00:00:00Z", "source_snapshot": map[string]any{"sha256": "e2e"},
		"capabilities": []any{
			map[string]any{"id": "skill-a", "name": "skill-a", "type": "skill", "inputs": []any{}, "outputs": []any{}},
			map[string]any{"id": "skill-b", "name": "skill-b", "type": "skill", "inputs": []any{}, "outputs": []any{}},
		},
		"nodes":  []any{},
		"edges":  []any{map[string]any{"type": "can_feed", "source": "skill:skill-a", "target": "skill:skill-b", "confidence": 0.9}},
		"lookup": map[string]any{},
	}
	artifactBytes, err := json.Marshal(graphArtifact)
	s.Require().NoError(err)
	writeSkillpackE2EFile(s.T(), filepath.Join(graphDir, "versions", "v1", "graph.json"), string(artifactBytes))
	writeSkillpackE2EFile(s.T(), filepath.Join(graphDir, "current.json"), `{"version":"v1","schema_version":"1.0"}`)

	configYAML := fmt.Sprintf(`models:
  defaults:
    - model_id: "mdl_skillpack_e2e"
      name: "skillpack_e2e"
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

	reqID := swarmsymphony.ExperienceRequestID(recipeID, recipeVersion)
	var payload map[string]any
	for attempt := 1; attempt <= 3; attempt++ {
		res := s.callWSAnswer(conn, "chat.user_answer", map[string]any{
			"request_id": reqID,
			"evolution_meta": map[string]any{
				"recipe_id":      recipeID,
				"recipe_version": recipeVersion,
			},
			"answers": []any{map[string]any{"selected_options": []any{"安装"}}},
		}, 5*time.Minute)
		payload = mapStringMap(res["payload"])
		s.Require().NotNil(payload)
		if installed, _ := payload["installed"].(bool); installed {
			break
		}
		s.T().Logf("chat.user_answer attempt %d 未安装: %v", attempt, payload)
	}
	s.Require().Equal(true, payload["accepted"], "payload=%v", payload)
	s.Require().Equal(true, payload["resolved"], "payload=%v", payload)
	s.Require().Equal(true, payload["installed"], "真实 LLM 评审后应安装成功: %v", payload)
	s.Require().Equal(true, payload["newly_installed"], "payload=%v", payload)
	s.Require().Equal(false, payload["replayed"], "payload=%v", payload)
	s.Require().NotEmpty(payload["package_id"])
	s.Require().NotEmpty(payload["integrity"])
	receiptPath := filepath.Join(flowDir, "install_receipts", reqID+".json")
	receiptBytes, err := os.ReadFile(receiptPath)
	s.Require().NoError(err, "安装回执应落盘: %s", receiptPath)
	var receipt map[string]any
	s.Require().NoError(json.Unmarshal(receiptBytes, &receipt))
	s.Require().Equal(true, receipt["installed"])
	s.Require().Equal(reqID, receipt["request_id"])

	// 技能列表/详情
	list := s.callWSOK(conn, "skills.list", map[string]any{}, 60*time.Second)
	listPayload := mapStringMap(list["payload"])
	s.Require().NotNil(listPayload)
	foundPack := false
	for _, raw := range asAnySlice(listPayload["skills"]) {
		item := mapStringMap(raw)
		if item == nil {
			continue
		}
		if item["name"] == packName {
			foundPack = true
			s.Equal("skillpack", item["skill_type"])
			s.Equal(float64(2), item["member_count"])
		}
		if item["name"] == "skill-a" {
			s.Equal("1.0.0", item["version"])
			s.Equal("skill", item["skill_type"])
		}
	}
	s.Require().True(foundPack, "技能列表应包含新装 SkillPack: %v", listPayload["skills"])

	detail := s.callWSOK(conn, "skills.get", map[string]any{"name": packName}, 60*time.Second)
	detailPayload := mapStringMap(detail["payload"])
	s.Require().NotNil(detailPayload)
	s.Equal("skillpack", detailPayload["skill_type"])
	packInfo, _ := detailPayload["skillpack"].(map[string]any)
	s.Require().NotNil(packInfo)
	s.Len(asAnySlice(packInfo["members"]), 2)

	versions := s.callWSOK(conn, "skills.versions.list", map[string]any{"name": "skill-a"}, 60*time.Second)
	versionsPayload := mapStringMap(versions["payload"])
	s.Require().NotNil(versionsPayload)
	s.Equal("1.0.0", versionsPayload["default_version"])
	s.Len(asAnySlice(versionsPayload["versions"]), 1)
	oldDetail := s.callWSOK(conn, "skills.get", map[string]any{"name": "skill-a", "version": "1.0.0"}, 60*time.Second)
	oldPayload := mapStringMap(oldDetail["payload"])
	s.Require().Contains(fmt.Sprint(oldPayload["content"]), "old body")

	// 文件预览：工作副本可见、.archive 拒绝、version 参数拒绝
	files := s.callWSOK(conn, "skills.files.list", map[string]any{"name": packName}, 60*time.Second)
	filesPayload := mapStringMap(files["payload"])
	s.Require().NotEmpty(asAnySlice(filesPayload["files"]))
	fileGot := s.callWSOK(conn, "skills.files.get", map[string]any{"name": packName, "path": "SKILL.md"}, 60*time.Second)
	filePayload := mapStringMap(fileGot["payload"])
	s.Require().Contains(fmt.Sprint(filePayload["content"]), "Execution Process")
	s.requireWSError(conn, "skills.files.list", map[string]any{"name": packName, "version": "1.0.0"})
	s.requireWSError(conn, "skills.files.get", map[string]any{"name": packName, "path": ".archive/versions/index.json"})

	// 成员切换/卸载阻塞/备份恢复
	dry := s.callWSOK(conn, "skills.toggle", map[string]any{"name": "skill-a", "enabled": false, "dry_run": true}, 60*time.Second)
	dryPayload := mapStringMap(dry["payload"])
	s.Require().Contains(asStringSlice(dryPayload["parent_skillpacks"]), packName)
	un := s.callWSOK(conn, "skills.uninstall", map[string]any{"name": "skill-a"}, 60*time.Second)
	unPayload := mapStringMap(un["payload"])
	s.Require().Equal(true, unPayload["success"])
	s.Require().Equal(true, unPayload["restorable"])
	blocked := s.callWSOK(conn, "skills.get", map[string]any{"name": packName}, 60*time.Second)
	blockedPayload := mapStringMap(blocked["payload"])
	s.Require().NotEmpty(asAnySlice(blockedPayload["blocked_members"]))
	blockedToggle := s.callWSOK(conn, "skills.toggle", map[string]any{"name": packName, "enabled": true}, 60*time.Second)
	blockedTogglePayload := mapStringMap(blockedToggle["payload"])
	s.Require().Equal(false, blockedTogglePayload["success"])
	restored := s.callWSOK(conn, "skills.pack_member.install", map[string]any{"pack": packName, "name": "skill-a"}, 60*time.Second)
	restoredPayload := mapStringMap(restored["payload"])
	s.Require().Equal(true, restoredPayload["success"])

	// 总谱 pack 段
	graphResp := s.callWSOK(conn, "symphony.graph", map[string]any{}, 60*time.Second)
	graphPayload := mapStringMap(graphResp["payload"])
	graph, _ := graphPayload["graph"].(map[string]any)
	s.Require().NotNil(graph, "symphony.graph payload=%v", graphPayload)
	packNodes := asAnySlice(graph["pack_nodes"])
	s.Require().NotEmpty(packNodes)
	packNode := mapStringMap(packNodes[0])
	s.Equal("pack:"+packName, packNode["id"])
	s.Equal("skill_pack", packNode["type"])
	packEdges := asAnySlice(graph["pack_edges"])
	s.Require().Len(packEdges, 2)
	s.Equal("contains", mapStringMap(packEdges[0])["type"])

	// 拒绝/defer 分支：不安装、不落回执
	deferReqID := swarmsymphony.ExperienceRequestID("recipe_e2e_defer", 1)
	deferRes := s.callWSAnswer(conn, "chat.user_answer", map[string]any{
		"request_id": deferReqID,
		"evolution_meta": map[string]any{
			"recipe_id":      "recipe_e2e_defer",
			"recipe_version": 1,
		},
		"answers": []any{map[string]any{"selected_options": []any{"暂不创建"}}},
	}, 60*time.Second)
	deferPayload := mapStringMap(deferRes["payload"])
	s.Require().Equal(true, deferPayload["accepted"], "defer payload=%v", deferPayload)
	s.Require().Equal(true, deferPayload["resolved"], "defer payload=%v", deferPayload)
	s.Require().Equal(true, deferPayload["deferred"], "defer payload=%v", deferPayload)
	s.Require().Equal(false, deferPayload["installed"], "defer payload=%v", deferPayload)
	_, deferReceiptErr := os.Stat(filepath.Join(flowDir, "install_receipts", deferReqID+".json"))
	s.Require().True(os.IsNotExist(deferReceiptErr), "defer 不应生成安装回执")

	// client_path_rejected 参数保护：客户端不得传 artifact 路径
	badPathReqID := swarmsymphony.ExperienceRequestID("recipe_e2e_bad_path", 1)
	badPathRes := s.callWSAnswer(conn, "chat.user_answer", map[string]any{
		"request_id": badPathReqID,
		"evolution_meta": map[string]any{
			"recipe_id":      "recipe_e2e_bad_path",
			"recipe_version": 1,
		},
		"answers":       []any{map[string]any{"selected_options": []any{"安装"}}},
		"artifact_path": "/tmp/evil",
	}, 60*time.Second)
	badPathPayload := mapStringMap(badPathRes["payload"])
	s.Require().Equal(false, badPathPayload["accepted"], "client path payload=%v", badPathPayload)
	s.Require().Equal("client_path_rejected", badPathPayload["reason"], "client path payload=%v", badPathPayload)

	// 重复应答幂等
	replay := s.callWSAnswer(conn, "chat.user_answer", map[string]any{
		"request_id": reqID,
		"evolution_meta": map[string]any{
			"recipe_id":      recipeID,
			"recipe_version": recipeVersion,
		},
		"answers": []any{map[string]any{"selected_options": []any{"安装"}}},
	}, 60*time.Second)
	replayPayload := mapStringMap(replay["payload"])
	s.Require().Equal(true, replayPayload["replayed"], "重复应答应幂等重放: %v", replayPayload)
	s.Require().Equal(false, replayPayload["newly_installed"])

	// 重启进程后持久化回执重放
	_ = conn.Close()
	stop()
	port2 := skillpackE2EFreePort(s.T())
	stop2 := s.startApp(dataDir, configPath, port2)
	s.T().Cleanup(stop2)
	conn2 := s.dialWS(port2)
	s.T().Cleanup(func() { _ = conn2.Close() })
	replayAfterRestart := s.callWSAnswer(conn2, "chat.user_answer", map[string]any{
		"request_id": reqID,
		"evolution_meta": map[string]any{
			"recipe_id":      recipeID,
			"recipe_version": recipeVersion,
		},
		"answers": []any{map[string]any{"selected_options": []any{"安装"}}},
	}, 60*time.Second)
	restartPayload := mapStringMap(replayAfterRestart["payload"])
	s.Require().Equal(true, restartPayload["replayed"], "重启后应读回磁盘回执重放: %v", restartPayload)
	s.Require().Equal(false, restartPayload["newly_installed"])
}

// ──────────────────────────── 测试 helper ────────────────────────────

func (s *SymphonySkillpackRealSuite) startApp(dataDir, configPath string, port int) func() {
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
		go func() {
			_, _ = io.Copy(logFile, stderr)
			_ = logFile.Close()
		}()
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

func (s *SymphonySkillpackRealSuite) dialWS(port int) *websocket.Conn {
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

func (s *SymphonySkillpackRealSuite) callWSAnswer(conn *websocket.Conn, method string, params map[string]any, wait time.Duration) map[string]any {
	// 网关对 chat.user_answer 先回本地 ack（accepted/session_id/request_id），
	// AgentServer 处理结果随后作为同 id 的 res 帧返回；等待后者（含 resolved/installed/reason 或 ok=false）。
	if params == nil {
		params = map[string]any{}
	}
	params["session_id"] = skillpackE2ESession
	reqID := fmt.Sprintf("sp-%s-%d", strings.ReplaceAll(method, ".", "_"), time.Now().UnixNano())
	frame := map[string]any{"type": "req", "id": reqID, "method": method, "params": params}
	data, err := json.Marshal(frame)
	s.Require().NoError(err)
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, data))
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		_ = conn.SetReadDeadline(time.Now().Add(remaining))
		_, raw, readErr := conn.ReadMessage()
		s.Require().NoError(readErr, "等待 %s 结果响应失败", method)
		var resp map[string]any
		if json.Unmarshal(raw, &resp) != nil {
			continue
		}
		if resp["type"] != "res" || resp["id"] != reqID {
			continue
		}
		if resp["ok"] == false {
			return resp
		}
		payload, _ := resp["payload"].(map[string]any)
		if payload != nil {
			if _, hasResolved := payload["resolved"]; hasResolved {
				return resp
			}
			if _, hasInstalled := payload["installed"]; hasInstalled {
				return resp
			}
			if _, hasReason := payload["reason"]; hasReason {
				return resp
			}
		}
		// 本地 ack（accepted/session_id/request_id）跳过，继续读 Agent 结果帧
	}
	s.T().Fatalf("%v 内未收到 %s Agent 结果帧", wait, method)
	return nil
}

func (s *SymphonySkillpackRealSuite) callWSOK(conn *websocket.Conn, method string, params map[string]any, wait time.Duration) map[string]any {
	frame := s.callWS(conn, method, params, wait)
	s.Require().Equal(true, frame["ok"], "%s 响应失败: %v", method, frame)
	return frame
}

func (s *SymphonySkillpackRealSuite) requireWSError(conn *websocket.Conn, method string, params map[string]any) {
	frame := s.callWS(conn, method, params, 30*time.Second)
	s.Require().NotEqual(true, frame["ok"], "%s 应返回错误帧: %v", method, frame)
}

func (s *SymphonySkillpackRealSuite) callWS(conn *websocket.Conn, method string, params map[string]any, wait time.Duration) map[string]any {
	if params == nil {
		params = map[string]any{}
	}
	params["session_id"] = skillpackE2ESession
	reqID := fmt.Sprintf("sp-%s-%d", strings.ReplaceAll(method, ".", "_"), time.Now().UnixNano())
	frame := map[string]any{"type": "req", "id": reqID, "method": method, "params": params}
	data, err := json.Marshal(frame)
	s.Require().NoError(err)
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, data))
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		_ = conn.SetReadDeadline(time.Now().Add(remaining))
		_, raw, readErr := conn.ReadMessage()
		s.Require().NoError(readErr, "等待 %s 响应失败", method)
		var resp map[string]any
		if json.Unmarshal(raw, &resp) != nil {
			continue
		}
		if resp["type"] == "res" && resp["id"] == reqID {
			return resp
		}
	}
	s.T().Fatalf("%v 内未收到 %s res 帧", wait, method)
	return nil
}

func skillpackE2EFreePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

func skillpackE2ERepoRoot(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		t.Fatalf("定位仓库根失败: %v", err)
	}
	return filepath.Dir(strings.TrimSpace(string(out)))
}

func writeSkillpackE2EFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mapStringMap(value any) map[string]any {
	m, _ := value.(map[string]any)
	return m
}

func asAnySlice(value any) []any {
	v, _ := value.([]any)
	return v
}

func asStringSlice(value any) []string {
	raw := asAnySlice(value)
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if text, ok := item.(string); ok {
			out = append(out, text)
		}
	}
	return out
}
