//go:build e2e

// 25.5 fork 与 checkpoint 真实服务 e2e：
// 真实 uapclaw 进程（app 模式）→ WS chat.send（team 模式）→ 真实 LLM（火山方舟
// Coding Plan，env 注入不落盘）驱动 leader 调 build_team/checkpoint/list_checkpoints/
// spawn_teammate(fork=...)/send_message → 断言：
//  1. checkpoint 工具成功且 message_count > 0（S-2 snapshot_length 真值）；
//  2. spawn_teammate 带 fork/fork_source/fork_mode 成功（S-1 leader 镜像不死锁）；
//  3. 服务日志出现 fork 上下文继承解析与消息注入；
//  4. 被 fork 出的成员从继承上下文中取回 leader 上下文里的唯一令牌并回发
//     team.db（证明继承内容真实生效，而非仅工具调用成功）。
//
// 运行方式（需真实 Key，不入库）：
//
//	LLM_API_KEY=... CGO_ENABLED=1 go test -tags "sqlite_fts5 test e2e" \
//	  ./tests/e2e/ -run TestTeamForkCheckpointE2ESuite -v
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
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/suite"
)

// ──────────────────────────── 结构体 ────────────────────────────

// TeamForkCheckpointE2ESuite 25.5 真实服务 + 真实 LLM e2e 套件。
type TeamForkCheckpointE2ESuite struct {
	suite.Suite
	// binPath 构建好的 uapclaw 二进制
	binPath string
	// dataDir 隔离数据目录
	dataDir string
	// logPath 子进程 stderr 日志
	logPath string
	// wsPort Web WS 端口
	wsPort int
	// stop 停止子进程
	stop func()
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// forkE2EToken 写入 leader 上下文、仅能经 fork 继承传给子成员的唯一令牌
	forkE2EToken = "FORK-TOKEN-7319"
	// forkE2ETeam 隔离团队名
	forkE2ETeam = "fork_e2e_team"
	// forkE2ECheckpoint 命名 checkpoint
	forkE2ECheckpoint = "fork-e2e"
	// forkE2ELeader 默认 leader 成员名
	forkE2ELeader = "team_leader"
	// forkE2EChild 由 fork 创建的子成员名
	forkE2EChild = "fork-child"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// TestTeamForkCheckpointE2ESuite 套件入口（LLM_API_KEY/ARK_E2E_API_KEY 缺失时 Skip）。
func TestTeamForkCheckpointE2ESuite(t *testing.T) {
	if teamForkAPIKey() == "" {
		t.Skip("需要 LLM_API_KEY 或 ARK_E2E_API_KEY（真实 LLM 全链）")
	}
	suite.Run(t, new(TeamForkCheckpointE2ESuite))
}

// SetupSuite 构建真实二进制 + 落隔离配置 + 拉起 uapclaw app 进程。
func (s *TeamForkCheckpointE2ESuite) SetupSuite() {
	s.binPath = filepath.Join(s.T().TempDir(), "uapclaw")
	s.buildUapclaw()
	s.dataDir = os.Getenv("TEAM_FORK_E2E_DATA_DIR")
	if s.dataDir == "" {
		s.dataDir = s.T().TempDir()
	}
	s.Require().NoError(os.MkdirAll(s.dataDir, 0o755))
	s.writeConfig()
	s.wsPort = s.freePort()
	s.startAppProcess()
}

// TearDownSuite 停进程。
func (s *TeamForkCheckpointE2ESuite) TearDownSuite() {
	if s.stop != nil {
		s.stop()
	}
}

// TestTeamForkCheckpoint_真实服务真模型全链 25.5 端到端链路。
func (s *TeamForkCheckpointE2ESuite) TestTeamForkCheckpoint_真实服务真模型全链() {
	conn := s.dialWS()
	defer func() { _ = conn.Close() }()

	sessionID := fmt.Sprintf("sess_fork_e2e_%d", time.Now().UnixNano())
	prompt := fmt.Sprintf(`请严格按顺序调用工具完成以下任务（每一步都必须真实调用工具，不要只在文字里模拟）：
1. 调用 build_team 工具：display_name="Fork E2E", team_desc="验证 fork 与 checkpoint", leader_display_name="Fork Leader"（如果团队已建立则跳过）。
2. 调用 checkpoint 工具：name="%s", description="fork e2e checkpoint"。
3. 调用 list_checkpoints 工具确认快照存在。
4. 调用 spawn_teammate 工具创建成员：member_name="%s", display_name="Fork Child", desc="验证 fork 继承的成员", prompt="你是 fork 验证成员。收到消息后，只回复你在继承的上下文中看到的唯一令牌。", fork="%s", fork_source="%s", fork_mode="before"。
5. 调用 send_message 工具给成员 %s 发消息："请从你继承的上下文中找出本轮对话里出现过的唯一令牌（FORK-TOKEN-xxxx 格式），只回复该令牌本身，不要解释。"注意：绝不要在发给 %s 的消息里写出令牌。
6. 仅当第 5 步完成，直接结束本轮回答即可。
本轮对话上下文中出现的唯一令牌是：%s。`,
		forkE2ECheckpoint, forkE2EChild, forkE2ECheckpoint, forkE2ELeader,
		forkE2EChild, forkE2EChild, forkE2EToken)

	s.sendChatSend(conn, "req-fork-e2e-1", sessionID, prompt)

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
		accepted            bool
		checkpointCalled    bool
		checkpointOK        bool
		checkpointCount     int
		spawnCalled         bool
		spawnHasFork        bool
		spawnOK             bool
		sendMessageCalled   bool
		sawFinal            bool
		chatError           string
		childTokenDelivered bool
		eventCounts         = map[string]int{}
		deadline            = time.Now().Add(10 * time.Minute)
		dbPath              = s.teamDBPath()
	)
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for time.Now().Before(deadline) {
		select {
		case frame, ok := <-frameCh:
			if !ok {
				s.T().Logf("WS 读取中断，提前结束观测（accepted=%v checkpointOK=%v spawnOK=%v childToken=%v 帧统计=%v）",
					accepted, checkpointOK, spawnOK, childTokenDelivered, eventCounts)
				goto done
			}
			payload, _ := frame["payload"].(map[string]any)
			evt := teamForkEventName(frame)
			if evt != "" {
				eventCounts[evt]++
			}
			if teamForkFrameID(frame) == "req-fork-e2e-1" && teamForkAccepted(frame) {
				accepted = true
			}
			switch evt {
			case "chat.tool_call":
				name, args := teamForkToolCall(payload)
				s.T().Logf("tool_call: %s args=%v", name, args)
				switch teamForkNormalizeToolName(name) {
				case "checkpoint":
					checkpointCalled = true
				case "spawn_teammate":
					spawnCalled = true
					if strings.Contains(fmt.Sprint(args), forkE2ECheckpoint) {
						spawnHasFork = true
					}
				case "send_message":
					sendMessageCalled = true
				}
			case "chat.tool_result":
				name := teamForkToolName(payload)
				success := teamForkToolSucceeded(payload)
				s.T().Logf("tool_result: %s success=%v payload=%s", name, success, teamForkTruncateJSON(payload, 500))
				switch teamForkNormalizeToolName(name) {
				case "checkpoint":
					if success {
						checkpointOK = true
						if n := teamForkExtractMessageCount(payload); n > 0 {
							checkpointCount = n
						}
					}
				case "spawn_teammate":
					if success {
						spawnOK = true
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
			if !childTokenDelivered {
				if msg, ok := s.findChildTokenMessage(dbPath); ok {
					childTokenDelivered = true
					s.T().Logf("team.db 收到 fork-child 令牌回复: from=%v to=%v content=%v",
						msg["from"], msg["to"], msg["content"])
				}
			}
			if childTokenDelivered && (sawFinal || chatError != "") {
				goto done
			}
			if sawFinal || chatError != "" {
				// 主轮已结束但子成员可能仍在异步回复：若尚未收到令牌，再留 60s 轮询。
				if msg, ok := s.findChildTokenMessage(dbPath); ok {
					childTokenDelivered = true
					s.T().Logf("team.db 收到 fork-child 令牌回复: from=%v to=%v content=%v",
						msg["from"], msg["to"], msg["content"])
					goto done
				}
			}
		}
		if sawFinal || chatError != "" {
			if msg, ok := s.findChildTokenMessage(dbPath); ok {
				childTokenDelivered = true
				s.T().Logf("team.db 收到 fork-child 令牌回复: from=%v to=%v content=%v",
					msg["from"], msg["to"], msg["content"])
				goto done
			}
		}
	}

done:
	s.T().Logf("观测汇总: accepted=%v checkpointCalled=%v checkpointOK=%v count=%d spawnCalled=%v spawnHasFork=%v spawnOK=%v sendMessageCalled=%v sawFinal=%v chatError=%q childToken=%v 帧统计=%v",
		accepted, checkpointCalled, checkpointOK, checkpointCount, spawnCalled, spawnHasFork, spawnOK,
		sendMessageCalled, sawFinal, chatError, childTokenDelivered, eventCounts)

	s.Require().True(accepted, "chat.send 应被受理")
	s.Require().Empty(chatError, "chat.error 不应出现")
	s.Require().True(checkpointCalled, "leader 应调用 checkpoint 工具")
	s.Require().True(checkpointOK, "checkpoint 工具应成功（S-1 死锁与 S-2 count 均在此链）")
	s.Require().Greater(checkpointCount, 0, "checkpoint message_count 应 > 0（S-2 snapshot_length 真实条数）")
	s.Require().True(spawnCalled, "leader 应调用 spawn_teammate 工具")
	s.Require().True(spawnHasFork, "spawn_teammate 应携带 fork=%s", forkE2ECheckpoint)
	s.Require().True(spawnOK, "spawn_teammate(fork=...) 应成功（fork 上下文继承链）")
	s.Require().True(sendMessageCalled, "leader 应调用 send_message 给 fork-child")
	s.Require().True(sawFinal, "主轮应收到 chat.final")

	// 日志侧证据：named checkpoint fork 命中（before 截断）且消息注入真实发生。
	logText := s.readLog()
	s.Require().Contains(logText, "[fork] context inheritance resolved", "日志应出现 fork 继承解析")
	s.Require().Contains(logText, `kind="checkpoint fork"`, "应命中命名 checkpoint 截断 fork（非 missing 回退）")
	s.Require().Contains(logText, "[fork] messages injected", "日志应出现 fork 消息注入")
	s.Require().NotContains(logText, "checkpoint not found", "命名 checkpoint 应成功解析")

	// 行为侧证据：子成员从继承上下文取回令牌并回发（令牌不在 leader 发给它的消息里）。
	finalMsg := s.waitChildTokenMessage(dbPath, 2*time.Minute)
	s.Require().NotNil(finalMsg, "fork-child 应从继承上下文取回令牌并回发（token=%s）", forkE2EToken)
	s.T().Logf("25.5 真链验证通过：fork-child 回复令牌 content=%v", finalMsg["content"])
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// teamForkAPIKey 读取真实 LLM key（LLM_API_KEY 优先，回落 ARK_E2E_API_KEY）。
func teamForkAPIKey() string {
	if key := os.Getenv("LLM_API_KEY"); key != "" {
		return key
	}
	return os.Getenv("ARK_E2E_API_KEY")
}

// buildUapclaw 构建 uapclaw 二进制（裸构建失败补 mupdf 伴生库重试）。
func (s *TeamForkCheckpointE2ESuite) buildUapclaw() {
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

// writeConfig 落隔离 config.yaml：方舟 Coding Plan 真模型 + enable_fork 团队。
func (s *TeamForkCheckpointE2ESuite) writeConfig() {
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
		"      team_name: \"" + forkE2ETeam + "\"\n" +
		"      lifecycle: persistent\n" +
		"      teammate_mode: build_mode\n" +
		"      spawn_mode: inprocess\n" +
		"      enable_fork: true\n" +
		"      workspace:\n" +
		"        enabled: false\n" +
		"models:\n" +
		"  defaults:\n" +
		"    - model_id: \"mdl_ark_fork_e2e\"\n" +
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
func (s *TeamForkCheckpointE2ESuite) startAppProcess() {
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
func (s *TeamForkCheckpointE2ESuite) dialWS() *websocket.Conn {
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

// sendChatSend 发送一条 chat.send（team 模式）。
func (s *TeamForkCheckpointE2ESuite) sendChatSend(conn *websocket.Conn, reqID, sessionID, content string) {
	frame := map[string]any{
		"type":   "req",
		"id":     reqID,
		"method": "chat.send",
		"params": map[string]any{
			"session_id": sessionID,
			"mode":       "team",
			"query":      content,
			"content":    content,
		},
	}
	payload, err := json.Marshal(frame)
	s.Require().NoError(err)
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, payload))
}

// freePort 取空闲端口。
func (s *TeamForkCheckpointE2ESuite) freePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// teamDBPath 团队 SQLite 路径（默认 AgentTeamsHomeDir/team.db）。
func (s *TeamForkCheckpointE2ESuite) teamDBPath() string {
	return filepath.Join(s.dataDir, ".agent_teams", "team.db")
}

// readLog 读取子进程日志。
func (s *TeamForkCheckpointE2ESuite) readLog() string {
	data, _ := os.ReadFile(s.logPath)
	return string(data)
}

// readLogTail 读取日志尾部。
func (s *TeamForkCheckpointE2ESuite) readLogTail() string {
	text := s.readLog()
	if len(text) > 3000 {
		return text[len(text)-3000:]
	}
	return text
}

// findChildTokenMessage 在 team.db 的 team_message_* 表中查 fork-child 发出的令牌回复。
func (s *TeamForkCheckpointE2ESuite) findChildTokenMessage(dbPath string) (map[string]string, bool) {
	if _, err := os.Stat(dbPath); err != nil {
		return nil, false
	}
	db, err := sql.Open("sqlite3", dbPath+"?_busy_timeout=5000")
	if err != nil {
		return nil, false
	}
	defer db.Close()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name LIKE 'team_message_%'`)
	if err != nil {
		return nil, false
	}
	var tables []string
	for rows.Next() {
		var name string
		if rows.Scan(&name) == nil {
			tables = append(tables, name)
		}
	}
	_ = rows.Close()
	for _, table := range tables {
		q := `SELECT from_member_name, COALESCE(to_member_name, ''), content FROM ` + quoteSQLiteIdent(table)
		mrows, err := db.Query(q)
		if err != nil {
			continue
		}
		for mrows.Next() {
			var from, to, content string
			if mrows.Scan(&from, &to, &content) == nil &&
				from == forkE2EChild && strings.Contains(content, forkE2EToken) {
				_ = mrows.Close()
				return map[string]string{"from": from, "to": to, "content": content}, true
			}
		}
		_ = mrows.Close()
	}
	return nil, false
}

// waitChildTokenMessage 轮询等待 fork-child 令牌回复。
func (s *TeamForkCheckpointE2ESuite) waitChildTokenMessage(dbPath string, timeout time.Duration) map[string]string {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if msg, ok := s.findChildTokenMessage(dbPath); ok {
			return msg
		}
		time.Sleep(time.Second)
	}
	return nil
}

// quoteSQLiteIdent 安全引用 SQLite 标识符。
func quoteSQLiteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// teamForkNormalizeToolName 去掉工具卡 ID 的 "team." 前缀，便于比较 Name 与 ID 两种写法。
func teamForkNormalizeToolName(name string) string {
	return strings.TrimPrefix(strings.TrimSpace(name), "team.")
}

// teamForkFrameID 取帧请求 id。
func teamForkFrameID(frame map[string]any) string {
	id, _ := frame["id"].(string)
	return id
}

// teamForkEventName 取事件名。
func teamForkEventName(frame map[string]any) string {
	name, _ := frame["event"].(string)
	return name
}

// teamForkAccepted 判断受理响应。
func teamForkAccepted(frame map[string]any) bool {
	payload, ok := frame["payload"].(map[string]any)
	if !ok {
		return false
	}
	accepted, ok := payload["accepted"].(bool)
	return ok && accepted
}

// teamForkToolCall 取 chat.tool_call 的工具名与参数。
func teamForkToolCall(payload map[string]any) (string, any) {
	tc, ok := payload["tool_call"].(map[string]any)
	if !ok {
		tc = payload
	}
	name, _ := tc["name"].(string)
	args := tc["arguments"]
	if args == nil {
		args = tc["args"]
	}
	return name, args
}

// teamForkToolName 取 chat.tool_result 工具名。
func teamForkToolName(payload map[string]any) string {
	name, _ := payload["tool_name"].(string)
	return name
}

// teamForkToolSucceeded 判断 tool_result 成功。
func teamForkToolSucceeded(payload map[string]any) bool {
	success, _ := payload["success"].(bool)
	return success
}

// teamForkErrorMessage 取错误文案。
func teamForkErrorMessage(payload map[string]any) string {
	if msg, _ := payload["error"].(string); msg != "" {
		return msg
	}
	msg, _ := payload["message"].(string)
	return msg
}

// teamForkExtractMessageCount 从 checkpoint 工具结果帧提取 message_count。
func teamForkExtractMessageCount(payload map[string]any) int {
	encoded := teamForkTruncateJSON(payload, 4000)
	// raw_output 形态：message_count 字段。
	if m := regexp.MustCompile(`"message_count"\s*:\s*(\d+)`).FindStringSubmatch(encoded); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil {
			return n
		}
	}
	// MapResult 文本形态："Checkpoint 'keyword' saved at message 12"
	if m := regexp.MustCompile(`saved at message (\d+)`).FindStringSubmatch(encoded); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil {
			return n
		}
	}
	return 0
}

// teamForkTruncateJSON 序列化截断日志。
func teamForkTruncateJSON(v any, limit int) string {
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
