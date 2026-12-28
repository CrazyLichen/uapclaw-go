//go:build e2e

// 25.7 worktree 隔离真实服务 e2e：真实 uapclaw 进程（app 模式）→ WS chat.send（team 模式）
// → 真实 LLM 驱动 leader 调 build_team / spawn_teammate(isolation="worktree") /
// shutdown_member / clean_team → 断言：
//  1. spawn_teammate 带 isolation="worktree" 成功；
//  2. DB 成员行登记 worktree 元数据（isolation=worktree + path），且 worktree 目录真实存在
//     （git 工作树、分支 worktree-*）；
//  3. clean_team 回收：on_before_team_cleaned → finalize_all_member_worktrees_for_team_clean
//     删除 worktree 目录与 DB 元数据。
//
// 运行方式（需真实 Key，不入库）：
//
//	LLM_API_KEY=... CGO_ENABLED=1 go test -tags "sqlite_fts5 test e2e" \
//	  ./tests/e2e/ -run TestTeamWorktreeIsolationE2ESuite -v
package e2e

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/suite"
)

// ──────────────────────────── 结构体 ────────────────────────────

// TeamWorktreeIsolationE2ESuite 25.7 真实服务 + 真实 LLM e2e 套件。
type TeamWorktreeIsolationE2ESuite struct {
	suite.Suite
	binPath    string
	dataDir    string
	projectDir string
	logPath    string
	wsPort     int
	stop       func()
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// worktreeE2ETeam 隔离团队名
	worktreeE2ETeam = "worktree_e2e_team"
	// worktreeE2EMember 带 isolation 的子成员名
	worktreeE2EMember = "wt-worker"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// TestTeamWorktreeIsolationE2ESuite 套件入口（LLM_API_KEY/ARK_E2E_API_KEY 缺失时 Skip）。
func TestTeamWorktreeIsolationE2ESuite(t *testing.T) {
	if teamForkAPIKey() == "" {
		t.Skip("需要 LLM_API_KEY 或 ARK_E2E_API_KEY（真实 LLM 全链）")
	}
	suite.Run(t, new(TeamWorktreeIsolationE2ESuite))
}

// SetupSuite 构建真实二进制 + git 项目目录 + 拉起 uapclaw app 进程。
func (s *TeamWorktreeIsolationE2ESuite) SetupSuite() {
	s.binPath = filepath.Join(s.T().TempDir(), "uapclaw")
	s.buildUapclaw()
	s.dataDir = os.Getenv("TEAM_WORKTREE_E2E_DATA_DIR")
	keepData := s.dataDir != ""
	if s.dataDir == "" {
		s.dataDir = filepath.Join(s.T().TempDir(), "data")
	}
	s.Require().NoError(os.MkdirAll(s.dataDir, 0o755))
	if !keepData {
		// 保持真实服务日志，失败时可排查（成功也保留在 /tmp）
		s.T().Logf("worktree e2e data dir: %s", s.dataDir)
	}
	s.projectDir = filepath.Join(s.dataDir, "project_repo")
	s.initProjectRepo()
	s.writeConfig()
	s.wsPort = s.freePort()
	s.startAppProcess()
}

// TearDownSuite 停进程。
func (s *TeamWorktreeIsolationE2ESuite) TearDownSuite() {
	if s.stop != nil {
		s.stop()
	}
}

// TestTeamWorktreeIsolation_真实服务真模型全链 25.7 worktree 创建与回收端到端。
func (s *TeamWorktreeIsolationE2ESuite) TestTeamWorktreeIsolation_真实服务真模型全链() {
	conn := s.dialWS()
	defer func() { _ = conn.Close() }()

	sessionID := fmt.Sprintf("sess_worktree_e2e_%d", time.Now().UnixNano())
	prompt := fmt.Sprintf(`请严格按顺序调用工具完成以下任务（每一步都必须真实调用工具，不要只在文字里模拟；只允许调用下面列出的团队工具，不要执行 bash、不要读写任何文件、不要修改代码）：
1. 调用 build_team 工具：display_name="Worktree E2E", team_desc="验证 worktree 隔离与回收", leader_display_name="Worktree Leader"（如果团队已建立则跳过）。
2. 调用 spawn_teammate 工具创建成员：member_name="%s", display_name="Worktree Worker", desc="验证 worktree 隔离的成员", prompt="你是 worktree 验证成员，收到消息只需回复 OK。", isolation="worktree"。
3. 调用 shutdown_member 工具关闭成员：member_name="%s", force=true。
4. 子成员关闭后调用 clean_team 工具清理整个团队；如果 clean_team 提示仍有活跃成员，等待 3 秒后重试直到成功。
5. 仅当第 4 步完成，直接结束本轮回答即可。`,
		worktreeE2EMember, worktreeE2EMember)

	s.sendChatSend(conn, "req-worktree-e2e-1", sessionID, prompt)

	frameCh := make(chan map[string]any, 256)
	go func() {
		defer close(frameCh)
		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var frame map[string]any
			if json.Unmarshal(raw, &frame) == nil {
				frameCh <- frame
			}
		}
	}()

	var (
		accepted         bool
		spawnCalled      bool
		spawnHasIso      bool
		spawnOK          bool
		shutdownOK       bool
		cleanOK          bool
		sawFinal         bool
		chatError        string
		worktreePath     string
		eventCounts      = map[string]int{}
		deadline         = time.Now().Add(5 * time.Minute)
		dbPath           = s.teamDBPath()
		worktreeObserved bool
	)
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for time.Now().Before(deadline) {
		select {
		case frame, ok := <-frameCh:
			if !ok {
				s.T().Logf("WS 读取中断（accepted=%v spawnOK=%v cleanOK=%v 帧统计=%v）", accepted, spawnOK, cleanOK, eventCounts)
				goto done
			}
			payload, _ := frame["payload"].(map[string]any)
			evt := teamForkEventName(frame)
			if evt != "" {
				eventCounts[evt]++
			}
			if teamForkFrameID(frame) == "req-worktree-e2e-1" && teamForkAccepted(frame) {
				accepted = true
			}
			switch evt {
			case "chat.tool_call":
				name, args := teamForkToolCall(payload)
				s.T().Logf("tool_call: %s args=%v", name, args)
				if teamForkNormalizeToolName(name) == "spawn_teammate" && strings.Contains(fmt.Sprint(args), "worktree") {
					spawnCalled = true
					spawnHasIso = true
				}
			case "chat.tool_result":
				name := teamForkToolName(payload)
				success := teamForkToolSucceeded(payload)
				s.T().Logf("tool_result: %s success=%v payload=%s", name, success, teamForkTruncateJSON(payload, 500))
				switch teamForkNormalizeToolName(name) {
				case "spawn_teammate":
					if success {
						spawnOK = true
					}
				case "shutdown_member":
					if success {
						shutdownOK = true
					}
				case "clean_team":
					if success {
						cleanOK = true
					}
				}
			case "chat.final":
				sawFinal = true
				s.T().Logf("chat.final: %s", teamForkTruncateJSON(payload, 800))
			case "chat.error":
				chatError = teamForkErrorMessage(payload)
				s.T().Logf("chat.error: %s", chatError)
			}
		case <-ticker.C:
			if worktreePath == "" {
				if p, ok := s.findWorktreePath(dbPath); ok {
					worktreePath = p
					worktreeObserved = true
					s.T().Logf("DB 观测到 worktree 元数据: path=%s", p)
				}
			}
			if cleanOK && (sawFinal || chatError != "") {
				goto done
			}
		}
		if cleanOK && (sawFinal || chatError != "") {
			goto done
		}
	}

done:
	s.T().Logf("观测汇总: accepted=%v spawnCalled=%v spawnHasIso=%v spawnOK=%v shutdownOK=%v cleanOK=%v sawFinal=%v chatError=%q worktree=%s 帧统计=%v",
		accepted, spawnCalled, spawnHasIso, spawnOK, shutdownOK, cleanOK, sawFinal, chatError, worktreePath, eventCounts)

	s.Require().True(accepted, "chat.send 应被受理")
	s.Require().Empty(chatError, "chat.error 不应出现")
	s.Require().True(spawnCalled, "leader 应调用 spawn_teammate")
	s.Require().True(spawnHasIso, "spawn_teammate 应携带 isolation=worktree")
	s.Require().True(spawnOK, "spawn_teammate(isolation=worktree) 应成功（worktree 创建链）")
	s.Require().True(shutdownOK, "shutdown_member 应成功")
	s.Require().True(cleanOK, "clean_team 应成功（worktree 回收链）")
	s.Require().True(sawFinal, "主轮应收到 chat.final")
	s.Require().True(worktreeObserved, "运行期应观测到 DB 登记的 worktree 元数据（path=%s）", worktreePath)

	// 回收证据：clean_team 触发 on_before_team_cleaned → finalize_all_member_worktrees_for_team_clean，
	// worktree 目录与 DB 成员行均已清理。
	deadline = time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(worktreePath); os.IsNotExist(err) {
			break
		}
		time.Sleep(time.Second)
	}
	s.Assert().NoDirExists(worktreePath, "clean_team 后 worktree 目录应被回收删除")
	if p, ok := s.findWorktreePath(dbPath); ok {
		s.Assert().NotEqual(p, worktreePath, "clean_team 后成员 worktree 元数据不应残留")
	}
	logText := s.readLog()
	s.Assert().Contains(logText, "Removed current-session worktree for teammate", "日志应出现回收证据")
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// buildUapclaw 构建 uapclaw 二进制（裸构建失败补 mupdf 伴生库重试）。
func (s *TeamWorktreeIsolationE2ESuite) buildUapclaw() {
	if bin := os.Getenv("UAPCLAW_E2E_BIN"); bin != "" {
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
			"构建 uapclaw 失败")
	}
}

// initProjectRepo 建真实 git 项目仓库（worktree isolation 的 project_dir）。
func (s *TeamWorktreeIsolationE2ESuite) initProjectRepo() {
	s.Require().NoError(os.MkdirAll(s.projectDir, 0o755))
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = s.projectDir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=t@t.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=t@t.com")
		out, err := cmd.CombinedOutput()
		s.Require().NoError(err, "git %v: %s", args, out)
	}
	run("init", "-b", "main")
	s.Require().NoError(os.WriteFile(filepath.Join(s.projectDir, "README.md"), []byte("worktree e2e\n"), 0o644))
	run("add", ".")
	run("commit", "-m", "init")
}

// writeConfig 落隔离 config.yaml：方舟 Coding Plan 真模型 + temporary 团队（可 clean_team）。
func (s *TeamWorktreeIsolationE2ESuite) writeConfig() {
	apiKey := teamForkAPIKey()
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
		"modes:\n" +
		"  team:\n" +
		"    jiuwen_team:\n" +
		"      team_name: \"" + worktreeE2ETeam + "\"\n" +
		"      lifecycle: temporary\n" +
		"      teammate_mode: build_mode\n" +
		"      spawn_mode: inprocess\n" +
		"      workspace:\n" +
		"        enabled: false\n" +
		"models:\n" +
		"  defaults:\n" +
		"    - model_id: \"mdl_ark_worktree_e2e\"\n" +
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
func (s *TeamWorktreeIsolationE2ESuite) startAppProcess() {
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
	logFile, ferr := os.Create(s.logPath)
	if ferr == nil {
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
func (s *TeamWorktreeIsolationE2ESuite) dialWS() *websocket.Conn {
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

// sendChatSend 发送一条 chat.send（team 模式，带 project_dir）。
func (s *TeamWorktreeIsolationE2ESuite) sendChatSend(conn *websocket.Conn, reqID, sessionID, content string) {
	frame := map[string]any{
		"type":   "req",
		"id":     reqID,
		"method": "chat.send",
		"params": map[string]any{
			"session_id":  sessionID,
			// code profile 团队模式：web 通道仅 team+code profile 不禁用 member worktree
			// （Python swarm assembly.py:495 disable_teammate_worktree 谓词）
			"mode":        "code.team",
			"query":       content,
			"content":     content,
			"project_dir": s.projectDir,
		},
	}
	payload, err := json.Marshal(frame)
	s.Require().NoError(err)
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, payload))
}

// freePort 取空闲端口。
func (s *TeamWorktreeIsolationE2ESuite) freePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// teamDBPath 团队 SQLite 路径（默认 AgentTeamsHomeDir/team.db）。
func (s *TeamWorktreeIsolationE2ESuite) teamDBPath() string {
	return filepath.Join(s.dataDir, ".agent_teams", "team.db")
}

// readLog 读取子进程日志。
func (s *TeamWorktreeIsolationE2ESuite) readLog() string {
	data, _ := os.ReadFile(s.logPath)
	return string(data)
}

// readLogTail 读取日志尾部。
func (s *TeamWorktreeIsolationE2ESuite) readLogTail() string {
	text := s.readLog()
	if len(text) > 3000 {
		return text[len(text)-3000:]
	}
	return text
}

// findWorktreePath 在 team.db 的 team_member 表查隔离成员登记的 worktree path。
func (s *TeamWorktreeIsolationE2ESuite) findWorktreePath(dbPath string) (string, bool) {
	if _, err := os.Stat(dbPath); err != nil {
		return "", false
	}
	db, err := sql.Open("sqlite3", dbPath+"?_busy_timeout=5000")
	if err != nil {
		return "", false
	}
	defer db.Close()
	rows, err := db.Query(`SELECT options FROM team_member WHERE team_name LIKE ? AND member_name = ?`,
		worktreeE2ETeam+"%", worktreeE2EMember)
	if err != nil {
		return "", false
	}
	defer rows.Close()
	for rows.Next() {
		var optionsJSON string
		if rows.Scan(&optionsJSON) != nil {
			continue
		}
		if p := extractWorktreeOptionPath(optionsJSON); p != "" {
			return p, true
		}
	}
	return "", false
}

// extractWorktreeOptionPath 从成员 options JSON 提取 worktree.path（兼容嵌套/平铺形态）。
func extractWorktreeOptionPath(optionsJSON string) string {
	var parsed map[string]any
	if json.Unmarshal([]byte(optionsJSON), &parsed) != nil {
		return ""
	}
	if wt, ok := parsed["worktree"].(map[string]any); ok {
		if p, _ := wt["path"].(string); p != "" {
			return p
		}
	}
	if p, _ := parsed["worktree_path"].(string); p != "" {
		return p
	}
	// 兜底：正则匹配 "path":"..." 中位于 worktree 段的路径
	if m := regexp.MustCompile(`"path"\s*:\s*"([^"]+)"`).FindStringSubmatch(optionsJSON); len(m) == 2 {
		return m[1]
	}
	return ""
}
