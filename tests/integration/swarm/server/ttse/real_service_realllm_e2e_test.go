//go:build integration && llm

package ttse_itest

import (
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/ttse"
	vector_fields "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/vector_fields"
	retrievalcommon "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	vectorstore "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/vector_store"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

type TTSERailRealServiceSuite struct {
	isuite.BaseIntegrationSuite
	binPath       string
	dataDir       string
	workspaceDir  string
	configPath    string
	diagLogPath   string
	wsPort        int
	stopApp       func()
	dreamOverride bool
	seedFact      string
	seedTip       string
	semanticFact  string
	staleFact     string
}

// firstNonBlank 返回第一个去空白后非空的字符串。
func firstNonBlank(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// embedBaseURL 返回真实 embedding 服务地址（独立配置优先，其次 LLM 地址）。
func embedBaseURL() string {
	return firstNonBlank(
		os.Getenv("LLM_EMBED_BASE"),
		os.Getenv("LLM_API_BASE"),
		"https://ark.cn-beijing.volces.com/api/coding/v3",
	)
}

// embedModelName 返回真实 embedding 模型名（独立配置优先，其次 LLM 模型）。
func embedModelName() string {
	return firstNonBlank(
		os.Getenv("LLM_EMBED_MODEL"),
		os.Getenv("LLM_MODEL_NAME"),
		"deepseek-v4.1-flash",
	)
}

func TestTTSERailRealService(t *testing.T) {
	if strings.TrimSpace(os.Getenv("LLM_API_KEY")) == "" {
		t.Skip("LLM_API_KEY 未设置：跳过真实 uapclaw 服务 + 真实 LLM TTSE 端到端用例")
	}
	suite.Run(t, new(TTSERailRealServiceSuite))
}

func (s *TTSERailRealServiceSuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()
	s.dataDir = s.T().TempDir()
	s.workspaceDir = filepath.Join(s.dataDir, "workspace")
	require.NoError(s.T(), os.MkdirAll(s.workspaceDir, 0o755))
	s.binPath = s.buildUapclaw()
	s.seedBank()
	s.writeConfig()
	s.startApp()
}

func (s *TTSERailRealServiceSuite) TearDownSuite() {
	s.stopAppProcess()
	s.BaseIntegrationSuite.TearDownSuite()
}

// stopAppProcess 终止真实服务子进程并清空回调（可重复调用）。
func (s *TTSERailRealServiceSuite) stopAppProcess() {
	if s.stopApp != nil {
		s.stopApp()
		s.stopApp = nil
	}
}

func (s *TTSERailRealServiceSuite) repoRoot() string {
	out, err := exec.Command("go", "env", "GOMOD").Output()
	require.NoError(s.T(), err, "定位仓库根失败")
	return filepath.Dir(strings.TrimSpace(string(out)))
}

func (s *TTSERailRealServiceSuite) buildUapclaw() string {
	if bin := strings.TrimSpace(os.Getenv("UAPCLAW_E2E_BIN")); bin != "" {
		return bin
	}
	binPath := filepath.Join(s.T().TempDir(), "uapclaw")
	build := func(ldflags string) error {
		cmd := exec.Command("go", "build", "-o", binPath, "./cmd/uapclaw/")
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
		require.NoError(s.T(), build("-lfreetype -lz -ljbig2dec -lopenjp2 -lgumbo -ljpeg -lharfbuzz -lmujs -lm"),
			"构建真实 uapclaw 二进制失败")
	}
	return binPath
}

func (s *TTSERailRealServiceSuite) seedBank() {
	ttse.ResetSharedStoresForTest()
	s.T().Cleanup(ttse.ResetSharedStoresForTest)
	s.seedFact = "TTSE_E2E_FACT alpha-widget-ok 预置事实"
	s.seedTip = "When alpha-widget-ok appears: use bash to inspect files"
	s.semanticFact = "TTSE_E2E_SEMANTIC After a rule is saved to the knowledge bank, its embedding vector is refreshed so semantic lookup stays accurate."
	s.staleFact = "TTSE_E2E_STALE_PRUNE Legacy fact written years ago that must be removed by dream TTL pruning."
	cfg := ttse.NewTTSEConfig()
	cfg.StorePath = filepath.Join(s.workspaceDir, ".ttse", "work", "bank.json")
	store := ttse.NewTTSERecordStore(cfg)
	require.True(s.T(), store.AddFact(s.seedFact), "预置 FACT 失败")
	require.True(s.T(), store.AddFact(s.semanticFact), "预置语义 FACT 失败")
	require.True(s.T(), store.AddFact("TTSE_E2E_NEAR_A Always normalize timestamps to UTC before persisting records in Python services."), "预置近似 FACT A 失败")
	require.True(s.T(), store.AddFact("TTSE_E2E_NEAR_B Always normalize timestamps to UTC before persisting records in Python backend services."), "预置近似 FACT B 失败")
	fillers := []string{
		"TTSE_E2E_FILLER_1 Python asyncio tasks must be awaited on the same event loop that created them.",
		"TTSE_E2E_FILLER_2 Prefer pathlib over string concatenation when joining filesystem paths in Python.",
		"TTSE_E2E_FILLER_3 Always close database cursors and connections inside a finally block.",
		"TTSE_E2E_FILLER_4 Use context managers for temporary file cleanup in shell scripts.",
		"TTSE_E2E_FILLER_5 Pin dependency versions in lockfiles to keep CI builds reproducible.",
		"TTSE_E2E_FILLER_6 When a Redis command times out, retry with exponential backoff and jitter.",
		"TTSE_E2E_FILLER_7 Never log API keys, passwords, or access tokens in plain text.",
		"TTSE_E2E_FILLER_8 Docker images should run as a non-root user in production deployments.",
	}
	for _, text := range fillers {
		require.True(s.T(), store.AddFact(text), "预置 FILLER FACT 失败: %s", text)
	}
	stale := store.AddRecordDirect("fact", s.staleFact, 1, nil, false)
	stale["created_at"] = "2020-01-01 00:00:00"
	stale["updated_at"] = "2020-01-01 00:00:00"
	stale["last_injected_at"] = "2020-01-01 00:00:00"
	require.True(s.T(), store.AddTip(s.seedTip), "预置 TIP 失败")
	require.True(s.T(), store.AddTip("TTSE_E2E_TIP_NEAR When alpha-widget-ok appears, inspect the working directory with bash before editing."), "预置近似 TIP 失败")
	store.Save()
	_, err := os.Stat(cfg.StorePath)
	require.NoError(s.T(), err, "隔离 bank.json 应生成")
}

func (s *TTSERailRealServiceSuite) writeConfig() {
	embedModel := embedModelName()
	embedBase := embedBaseURL()
	require.NotEmpty(s.T(), embedBase, "embedding base_url 不得为空")
	require.NotEmpty(s.T(), embedModel, "embedding model 不得为空")
	configYaml := fmt.Sprintf(`models:
  defaults:
    - model_id: "ttse_real_e2e"
      name: "ttse-real-model"
      model_client_config:
        client_id: "ttse-real-llm-model"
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
react:
  workspace_dir: %s
  ttse:
    enabled: true
    evolve_enabled: true
    inject_enabled: true
    dream_enabled: true
    consult_retrieve_mode: hybrid
    consult_top_k: 3
    embedding:
      api_key: "${LLM_API_KEY}"
      base_url: "%s"
      model: "%s"
trajectory_ui:
  enabled: true
  diagnosis_enabled: true
health_check:
  every: 3600
  target: web
`, filepath.ToSlash(s.workspaceDir), embedBase, embedModel)
	cfgDir := filepath.Join(s.dataDir, "config")
	require.NoError(s.T(), os.MkdirAll(cfgDir, 0o755))
	s.configPath = filepath.Join(cfgDir, "config.yaml")
	require.NoError(s.T(), os.WriteFile(s.configPath, []byte(configYaml), 0o600))
	s.diagLogPath = filepath.Join(s.dataDir, "app.log")
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().(*net.TCPAddr)
	_ = ln.Close()
	return addr.Port
}

func (s *TTSERailRealServiceSuite) startApp() {
	s.wsPort = freePort(s.T())
	cmd := exec.Command(s.binPath, "app",
		"--host", "127.0.0.1",
		"--port", strconv.Itoa(s.wsPort),
		"--no-browser")
	cmd.Dir = s.repoRoot()
	env := append(os.Environ(),
		"UAPCLAW_DATA_DIR="+s.dataDir,
		"UAPCLAW_CONFIG_YAML="+s.configPath,
		"UAPCLAW_NO_BROWSER=1",
	)
	if s.dreamOverride {
		env = append(env, "OPENUAPCLAW_TTSE_TEST_DREAM=1")
	}
	cmd.Env = env
	diag, err := os.Create(s.diagLogPath)
	require.NoError(s.T(), err)
	cmd.Stdout = diag
	cmd.Stderr = diag
	require.NoError(s.T(), cmd.Start(), "拉起真实 uapclaw app 失败")
	s.T().Logf("uapclaw app pid=%d port=%d log=%s", cmd.Process.Pid, s.wsPort, s.diagLogPath)
	s.stopApp = func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		_ = diag.Close()
	}
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		conn, dialErr := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", s.wsPort), time.Second)
		if dialErr == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	s.T().Fatalf("真实 uapclaw app 60s 内未监听端口 %d（日志 %s）", s.wsPort, s.diagLogPath)
}

type ttseRealWSClient struct {
	t      *testing.T
	conn   *websocket.Conn
	frames []map[string]any
	seq    int
}

func (s *TTSERailRealServiceSuite) dialWS() *ttseRealWSClient {
	wsURL := fmt.Sprintf("ws://127.0.0.1:%d/ws", s.wsPort)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	require.NoError(s.T(), err, "WS 连接失败")
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, data, readErr := conn.ReadMessage()
		if readErr != nil {
			break
		}
		if strings.Contains(string(data), "connection.ack") {
			return &ttseRealWSClient{t: s.T(), conn: conn}
		}
	}
	_ = conn.Close()
	s.T().Fatal("15s 内未收到 connection.ack")
	return nil
}

func (c *ttseRealWSClient) close() {
	if c != nil && c.conn != nil {
		_ = c.conn.Close()
	}
}

func (c *ttseRealWSClient) call(method, sessionID string, params map[string]any, timeout time.Duration) map[string]any {
	c.t.Helper()
	if params == nil {
		params = map[string]any{}
	}
	params["session_id"] = sessionID
	c.seq++
	reqID := fmt.Sprintf("ttse-real-%d", c.seq)
	frame := map[string]any{"type": "req", "id": reqID, "method": method, "params": params}
	data, err := json.Marshal(frame)
	require.NoError(c.t, err)
	require.NoError(c.t, c.conn.WriteMessage(websocket.TextMessage, data))
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		_ = c.conn.SetReadDeadline(deadline)
		_, raw, readErr := c.conn.ReadMessage()
		require.NoError(c.t, readErr, "读 WS 帧失败 method=%s", method)
		var resp map[string]any
		require.NoError(c.t, json.Unmarshal(raw, &resp))
		c.frames = append(c.frames, resp)
		if resp["type"] == "res" && resp["id"] == reqID {
			require.Equal(c.t, true, resp["ok"], "%s 应成功: %v", method, resp)
			payload, _ := resp["payload"].(map[string]any)
			return payload
		}
	}
	c.t.Fatalf("等待 req %s 的 res 帧超时", reqID)
	return nil
}

func (c *ttseRealWSClient) createSession(title string) string {
	c.t.Helper()
	payload := c.call("session.create", "", map[string]any{
		"title":        title,
		"create_token": fmt.Sprintf("%s-%d", title, time.Now().UnixNano()),
	}, 60*time.Second)
	sessionID, _ := payload["session_id"].(string)
	require.NotEmpty(c.t, sessionID, "session.create 应返回 session_id: %v", payload)
	return sessionID
}

func (c *ttseRealWSClient) sendChat(sessionID, query string) {
	c.t.Helper()
	from := len(c.frames)
	c.call("chat.send", sessionID, map[string]any{"query": query}, 240*time.Second)
	c.waitProcessingDone(sessionID, from, 300*time.Second)
}

// waitProcessingDone 等待本会话的 chat.processing_status is_processing=false 事件。
// chat.send 的 res 是即时 ack（web_connect handlerBeforeCallbackMethods），
// 真正的轮次事件在其后推进；与 context_evolve 真实服务套件同款等待方式。
func (c *ttseRealWSClient) waitProcessingDone(sessionID string, fromFrame int, timeout time.Duration) {
	c.t.Helper()
	checkFrame := func(frame map[string]any) bool {
		if frame["type"] != "event" || frame["event"] != "chat.processing_status" {
			return false
		}
		payload, _ := frame["payload"].(map[string]any)
		if payload == nil {
			return false
		}
		if sid, _ := payload["session_id"].(string); sid != "" && sid != sessionID {
			return false
		}
		isProc, _ := payload["is_processing"].(bool)
		if isProc {
			return false
		}
		complete, hasComplete := payload["is_complete"].(bool)
		return !hasComplete || complete
	}
	for i := fromFrame; i < len(c.frames); i++ {
		if checkFrame(c.frames[i]) {
			return
		}
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		_ = c.conn.SetReadDeadline(deadline)
		_, raw, err := c.conn.ReadMessage()
		require.NoError(c.t, err, "等待 chat.processing_status 读帧失败 session=%s", sessionID)
		var frame map[string]any
		require.NoError(c.t, json.Unmarshal(raw, &frame))
		c.frames = append(c.frames, frame)
		if checkFrame(frame) {
			return
		}
	}
	c.t.Fatalf("%s 内未收到 chat.processing_status is_processing=false（%s）；frames=%d", timeout, sessionID, len(c.frames))
}

func collectToolEvents(frames []map[string]any, calls *[]map[string]any, results *[]map[string]any) {
	for _, frame := range frames {
		eventName, _ := frame["event"].(string)
		payload, _ := frame["payload"].(map[string]any)
		if eventName == "" && payload != nil {
			eventName, _ = payload["event_type"].(string)
		}
		if eventName == "" {
			eventName, _ = frame["event_type"].(string)
		}
		if payload == nil {
			payload = frame
		}
		switch eventName {
		case "chat.tool_call":
			if tc, ok := payload["tool_call"].(map[string]any); ok && tc != nil {
				*calls = append(*calls, tc)
			} else {
				*calls = append(*calls, payload)
			}
		case "chat.tool_result":
			if tr, ok := payload["tool_result"].(map[string]any); ok && tr != nil {
				*results = append(*results, tr)
			} else {
				*results = append(*results, payload)
			}
		}
	}
}

func (s *TTSERailRealServiceSuite) readAppLog() string {
	raw, err := os.ReadFile(s.diagLogPath)
	if err != nil {
		return ""
	}
	return string(raw)
}

// readAppLogFrom 读取 app 日志从 offset 开始的新增片段。
func (s *TTSERailRealServiceSuite) readAppLogFrom(offset int) string {
	raw, err := os.ReadFile(s.diagLogPath)
	if err != nil {
		return ""
	}
	if offset < 0 {
		offset = 0
	}
	if offset > len(raw) {
		return string(raw)
	}
	return string(raw[offset:])
}

type ttseBankFile struct {
	Facts []map[string]any `json:"facts"`
	Tips  []map[string]any `json:"tips"`
}

func readTTSEBank(path string) (ttseBankFile, error) {
	var bank ttseBankFile
	raw, err := os.ReadFile(path)
	if err != nil {
		return bank, err
	}
	if err := json.Unmarshal(raw, &bank); err != nil {
		return bank, err
	}
	return bank, nil
}

func ttseRecordText(record map[string]any) string {
	text, _ := record["text"].(string)
	return text
}

func ttseRecordCount(record map[string]any) int {
	switch v := record["count"].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return 0
}

func (b ttseBankFile) ruleCounts() map[string]int {
	out := map[string]int{}
	for _, r := range b.Facts {
		if text := ttseRecordText(r); text != "" {
			out["fact:"+text] = ttseRecordCount(r)
		}
	}
	for _, r := range b.Tips {
		if text := ttseRecordText(r); text != "" {
			out["tip:"+text] = ttseRecordCount(r)
		}
	}
	return out
}

// bankHasNewOrMergedRule 判断 after 相对 before 是否新增或计数增长（合并）。
func bankHasNewOrMergedRule(before, after ttseBankFile) bool {
	beforeCounts := before.ruleCounts()
	afterCounts := after.ruleCounts()
	for key, count := range afterCounts {
		if prev, ok := beforeCounts[key]; !ok || count > prev {
			return true
		}
	}
	return false
}

func (b ttseBankFile) hasText(text string) bool {
	for _, r := range b.Facts {
		if strings.TrimSpace(ttseRecordText(r)) == strings.TrimSpace(text) {
			return true
		}
	}
	for _, r := range b.Tips {
		if strings.TrimSpace(ttseRecordText(r)) == strings.TrimSpace(text) {
			return true
		}
	}
	return false
}

type ttseDreamStats struct {
	PrunedFacts int
	PrunedTips  int
	Merged      int
	Kept        int
	PurgedTips  int
}

func logIntField(line, key string) (int, bool) {
	pattern := regexp.MustCompile(`(?:^|\s)` + regexp.QuoteMeta(key) + `=(\d+)`)
	match := pattern.FindStringSubmatch(line)
	if len(match) != 2 {
		return 0, false
	}
	n, err := strconv.Atoi(match[1])
	if err != nil {
		return 0, false
	}
	return n, true
}

// parseLastDreamDone 从日志中提取最后一条 dream done 及字段统计。
func parseLastDreamDone(logText string) (ttseDreamStats, string, bool) {
	lines := strings.Split(logText, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := lines[i]
		if !strings.Contains(line, "[TTSERail] dream done") {
			continue
		}
		var stats ttseDreamStats
		var ok bool
		if stats.PrunedFacts, ok = logIntField(line, "pruned_facts"); !ok {
			return stats, line, false
		}
		if stats.PrunedTips, ok = logIntField(line, "pruned_tips"); !ok {
			return stats, line, false
		}
		if stats.Merged, ok = logIntField(line, "merged"); !ok {
			return stats, line, false
		}
		if stats.Kept, ok = logIntField(line, "kept"); !ok {
			return stats, line, false
		}
		if stats.PurgedTips, ok = logIntField(line, "purged_tips"); !ok {
			return stats, line, false
		}
		return stats, line, true
	}
	return ttseDreamStats{}, "", false
}

// dreamStateLastAtPositive 判断 dream-state.json 的 last_dream_at 是否为有效正时间。
func dreamStateLastAtPositive(value any) bool {
	switch v := value.(type) {
	case float64:
		return v > 0
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" || trimmed == "0" {
			return false
		}
		if f, err := strconv.ParseFloat(trimmed, 64); err == nil {
			return f > 0
		}
		parsed, err := time.ParseInLocation("2006-01-02 15:04:05", trimmed, time.Local)
		return err == nil && parsed.Unix() > 0
	}
	return false
}

// verifyChromaMatchesBank 直接读取本地 Chroma，核对向量库 ID 与 bank 活跃规则完全一致。
func verifyChromaMatchesBank(workspaceDir string) error {
	workDir := filepath.Join(workspaceDir, ".ttse", "work")
	bank, err := readTTSEBank(filepath.Join(workDir, "bank.json"))
	if err != nil {
		return fmt.Errorf("读取 bank.json 失败: %w", err)
	}
	chroma, err := vectorstore.NewChromaVectorStore(
		retrievalcommon.VectorStoreConfig{
			StoreProvider:  retrievalcommon.StoreTypeChroma,
			CollectionName: "ttse_rules",
			DistanceMetric: retrievalcommon.DistanceMetricCosine,
		},
		filepath.Join(workDir, "chroma"),
		"content",
		vector_fields.NewChromaVectorFieldFromName("embedding"),
		"sparse_vector",
		"metadata",
		"document_id",
	)
	if err != nil {
		return fmt.Errorf("打开本地 Chroma 失败: %w", err)
	}
	defer func() { _ = chroma.Close() }()
	ids, err := chroma.IDsByMetadataKey(context.Background(), "track")
	if err != nil {
		return fmt.Errorf("读取 Chroma ID 失败: %w", err)
	}
	expected := map[string]bool{}
	for _, record := range bank.Facts {
		if text := ttseRecordText(record); text != "" {
			id := ttse.MakeID("fact", text)
			if existing, ok := record["id"].(string); ok && strings.TrimSpace(existing) != "" {
				id = strings.TrimSpace(existing)
			}
			expected[id] = true
		}
	}
	for _, record := range bank.Tips {
		if text := ttseRecordText(record); text != "" {
			id := ttse.MakeID("tip", text)
			if existing, ok := record["id"].(string); ok && strings.TrimSpace(existing) != "" {
				id = strings.TrimSpace(existing)
			}
			expected[id] = true
		}
	}
	actual := map[string]bool{}
	for _, id := range ids {
		actual[id] = true
	}
	if len(expected) != len(actual) {
		return fmt.Errorf("Chroma 记录数 %d 与 bank 活跃规则数 %d 不一致; chroma=%d bank=%d", len(actual), len(expected), len(actual), len(expected))
	}
	for id := range expected {
		if !actual[id] {
			return fmt.Errorf("bank 规则 id=%s 未出现在 Chroma", id)
		}
	}
	for id := range actual {
		if !expected[id] {
			return fmt.Errorf("Chroma 存在多余 id=%s（bank 已无对应规则）", id)
		}
	}
	return nil
}

// waitLogContains 在单一 deadline 内等待日志新增片段出现 needle。
func (s *TTSERailRealServiceSuite) waitLogContains(offset int, needle string, timeout time.Duration) (string, bool) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		fresh := s.readAppLogFrom(offset)
		if strings.Contains(fresh, needle) {
			return fresh, true
		}
		time.Sleep(300 * time.Millisecond)
	}
	return s.readAppLogFrom(offset), false
}

func toolResultContains(toolResults []map[string]any, substr string) bool {
	for _, res := range toolResults {
		name, _ := res["tool_name"].(string)
		if !strings.EqualFold(strings.TrimSpace(name), ttse.TTSEConsultToolName) {
			continue
		}
		result, _ := res["result"].(string)
		if strings.Contains(result, substr) {
			return true
		}
	}
	return false
}

// runConsultAndAssert 执行真实 LLM 咨询并断言返回目标种子、检索未降级到 bm25/dump。
func (s *TTSERailRealServiceSuite) runConsultAndAssert(client *ttseRealWSClient, title, queryText, targetText, marker string) string {
	logOffset := len(s.readAppLog())
	sid := client.createSession(title)
	query := fmt.Sprintf(`请先调用工具 ttse_consult，参数 category 设为 "all"，query 设为 "%s"，然后把查询结果里包含 "%s" 的那一行原文回复给我。`,
		queryText, marker)
	var sawCall bool
	var toolResults []map[string]any
	for attempt := 1; attempt <= 2; attempt++ {
		client.sendChat(sid, query)
		var calls []map[string]any
		toolResults = nil
		collectToolEvents(client.frames, &calls, &toolResults)
		for _, call := range calls {
			name, _ := call["name"].(string)
			if strings.EqualFold(strings.TrimSpace(name), ttse.TTSEConsultToolName) {
				sawCall = true
			}
		}
		if sawCall && toolResultContains(toolResults, targetText) {
			break
		}
		s.T().Logf("第 %d 轮未取得含目标种子 %q 的 ttse_consult 结果，重试", attempt, marker)
	}
	require.True(s.T(), sawCall, "真实 LLM 应调用 ttse_consult 工具；日志=%s", s.readAppLogFrom(logOffset))
	require.NotEmpty(s.T(), toolResults, "应产生 ttse_consult tool_result 帧")
	found := false
	for _, res := range toolResults {
		name, _ := res["tool_name"].(string)
		if !strings.EqualFold(strings.TrimSpace(name), ttse.TTSEConsultToolName) {
			continue
		}
		require.Equal(s.T(), true, res["success"], "ttse_consult 纯文本结果 success 必须为 true: %v", res)
		result, _ := res["result"].(string)
		if strings.Contains(result, targetText) {
			found = true
		}
	}
	require.True(s.T(), found, "ttse_consult 结果应包含目标种子原文 %q: results=%v", targetText, toolResults)

	freshLog := s.readAppLogFrom(logOffset)
	require.Contains(s.T(), freshLog, "[TTSERail] consult retrieve category=all",
		"应出现真实服务语义检索日志；日志=%s", freshLog)
	modeOK := false
	degraded := false
	for _, line := range strings.Split(freshLog, "\n") {
		if !strings.Contains(line, "[TTSERail] consult") {
			continue
		}
		if strings.Contains(line, "consult retrieve category=all") {
			if strings.Contains(line, "fact_mode=hybrid") || strings.Contains(line, "fact_mode=embed") {
				modeOK = true
			}
			if strings.Contains(line, "fact_mode=bm25") || strings.Contains(line, "fact_mode=dump") {
				degraded = true
			}
		}
		if strings.Contains(line, "consult rank") && strings.Contains(line, "track=fact") {
			if strings.Contains(line, "reason=embed_empty") || strings.Contains(line, "reason=no_scores") {
				degraded = true
			}
			if strings.Contains(line, "mode=hybrid") || strings.Contains(line, "mode=embed") {
				modeOK = true
			}
		}
	}
	require.True(s.T(), modeOK, "语义检索应以 hybrid 或 embed 模式执行；日志=%s", freshLog)
	require.False(s.T(), degraded, "语义检索不得降级为 bm25/dump；日志=%s", freshLog)
	require.NotContains(s.T(), freshLog, "chroma open failed", "Chroma 不得打开失败；日志=%s", freshLog)
	require.NotContains(s.T(), freshLog, "chroma search failed", "Chroma 检索不得失败；日志=%s", freshLog)
	return sid
}

// TestA_真实服务咨询工具链 拉起真实服务 + 真实 LLM 调用 ttse_consult 并断言成功返回种子经验。
func (s *TTSERailRealServiceSuite) TestA_真实服务咨询工具链() {
	client := s.dialWS()
	defer client.close()
	sid := client.createSession("ttse_real_consult")
	query := `请先调用工具 ttse_consult，参数 category 设为 "all"，query 设为 "alpha-widget-ok"，` +
		`然后把查询结果里出现的 FACT 原文包含 "TTSE_E2E_FACT" 的那一行直接回复给我。`
	var toolResults []map[string]any
	sawCall := false
	for attempt := 1; attempt <= 2; attempt++ {
		client.sendChat(sid, query)
		var calls []map[string]any
		toolResults = nil
		collectToolEvents(client.frames, &calls, &toolResults)
		for _, call := range calls {
			name, _ := call["name"].(string)
			if strings.EqualFold(strings.TrimSpace(name), ttse.TTSEConsultToolName) {
				sawCall = true
			}
		}
		if sawCall {
			break
		}
		s.T().Logf("第 %d 轮真实模型未调用 ttse_consult，重试", attempt)
	}
	require.True(s.T(), sawCall, "真实 LLM 应调用 ttse_consult 工具；日志=%s", s.readAppLog())
	require.NotEmpty(s.T(), toolResults, "应产生 ttse_consult tool_result 帧")
	found := false
	for _, res := range toolResults {
		name, _ := res["tool_name"].(string)
		if !strings.EqualFold(strings.TrimSpace(name), ttse.TTSEConsultToolName) {
			continue
		}
		require.Equal(s.T(), true, res["success"], "ttse_consult 纯文本结果 success 必须为 true: %v", res)
		result, _ := res["result"].(string)
		if strings.Contains(result, s.seedFact) {
			found = true
		}
	}
	require.True(s.T(), found, "ttse_consult 结果应包含预置 FACT: results=%v", toolResults)
	fmt.Printf("[ttse-e2e] consult 工具链 PASS sid=%s\n", sid)
}

// TestB_真实服务写路径与目录产物 真实 LLM 完成 >=5 次工具调用后触发 rail 写路径并落 catalog。
func (s *TTSERailRealServiceSuite) TestB_真实服务写路径与目录产物() {
	bankPath := filepath.Join(s.workspaceDir, ".ttse", "work", "bank.json")
	beforeBank, err := readTTSEBank(bankPath)
	require.NoError(s.T(), err, "读取写前 bank.json 失败")
	logOffset := len(s.readAppLog())

	client := s.dialWS()
	defer func() { client.close() }()
	sid := client.createSession("ttse_real_write")
	query := `请依次调用 bash 工具 6 次，每次只执行一条命令：` +
		`echo ttse-step-1、echo ttse-step-2、echo ttse-step-3、echo ttse-step-4、echo ttse-step-5、echo ttse-step-6，` +
		`一次工具调用只执行一条，不要合并；然后基于输出用一句话总结，并在最终回复中给出一条可复用的经验教训（适合写入经验库）。`

	catalogPath := filepath.Join(s.workspaceDir, ".ttse", "work", "CATALOG.md")
	indexPath := filepath.Join(s.workspaceDir, ".ttse", "work", "index.json")
	var induceDoneLog string
	induceDone := false
	bankChanged := false
	for attempt := 1; attempt <= 3 && !bankChanged; attempt++ {
		if attempt > 1 {
			client.close()
			client = s.dialWS()
			sid = client.createSession(fmt.Sprintf("ttse_real_write_%d", attempt))
		}
		attemptOffset := len(s.readAppLog())
		client.sendChat(sid, query)
		require.NotEmpty(s.T(), client.frames, "应收到真实流式响应帧")
		line, ok := s.waitLogContains(attemptOffset, "[TTSERail] induce() done", 180*time.Second)
		if !ok {
			s.T().Logf("第 %d 轮写路径未等待到 induce() done，重试", attempt)
			continue
		}
		induceDoneLog, induceDone = line, true
		bankDeadline := time.Now().Add(60 * time.Second)
		for time.Now().Before(bankDeadline) {
			candidate, readErr := readTTSEBank(bankPath)
			if readErr == nil && bankHasNewOrMergedRule(beforeBank, candidate) {
				bankChanged = true
				break
			}
			time.Sleep(300 * time.Millisecond)
		}
		if !bankChanged {
			s.T().Logf("第 %d 轮真实写路径未产生新增/合并规则，重试", attempt)
		}
	}
	require.True(s.T(), induceDone, "真实写路径应执行到 induce() done；日志=%s", induceDoneLog)
	deadline := time.Now().Add(150 * time.Second)
	for time.Now().Before(deadline) {
		_, catalogErr := os.Stat(catalogPath)
		_, indexErr := os.Stat(indexPath)
		if catalogErr == nil && indexErr == nil {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	_, err = os.Stat(catalogPath)
	require.NoError(s.T(), err, "真实服务写路径应生成 CATALOG.md；app log=%s", s.readAppLog())
	_, err = os.Stat(indexPath)
	require.NoError(s.T(), err, "真实服务写路径应生成 index.json；app log=%s", s.readAppLog())
	rawIndex, err := os.ReadFile(indexPath)
	require.NoError(s.T(), err)
	var index map[string]any
	require.NoError(s.T(), json.Unmarshal(rawIndex, &index), "index.json 应为合法 JSON")
	logText := s.readAppLog()
	freshLog := s.readAppLogFrom(logOffset)
	for _, line := range strings.Split(logText, "\n") {
		if strings.Contains(line, "detect tool_calls gate") ||
			strings.Contains(line, "induce() done") || strings.Contains(line, "induced new rule") ||
			strings.Contains(line, "run_evolution started") {
			s.T().Logf("TTSE-TRACE %s", line)
		}
	}
	require.Contains(s.T(), logText, "[TTSERail]", "app log 应包含 TTSERail 装配/执行日志")
	require.Contains(s.T(), logText, "has_embedding=true", "配置 embedding 后启动日志应标记 has_embedding=true")
	require.Contains(s.T(), logText, "[TTSERail] induce() done", "真实写路径应执行到 induce() done")
	require.NotContains(s.T(), logText, "panic:", "app log 不应出现 panic")

	// 写路径落 bank 含新增或合并规则（等待 induce done 之后的异步写盘收口）。
	afterBank, err := readTTSEBank(bankPath)
	require.NoError(s.T(), err, "读取写后 bank.json 失败")
	require.True(s.T(), bankChanged, "bank 应存在新增或合并规则；日志=%s", s.readAppLogFrom(logOffset))
	freshLog = s.readAppLogFrom(logOffset)
	beforeTexts := beforeBank.ruleCounts()
	hasNewText := false
	for key := range afterBank.ruleCounts() {
		if _, ok := beforeTexts[key]; !ok {
			hasNewText = true
			break
		}
	}
	if hasNewText {
		require.Contains(s.T(), freshLog, "[TTSERail] chroma upsert", "新增规则应写入 Chroma；日志=%s", freshLog)
	}
	_, fpErr := os.Stat(filepath.Join(s.workspaceDir, ".ttse", "work", "chroma", "fingerprint.json"))
	require.NoError(s.T(), fpErr, "写路径后应存在 Chroma 指纹文件")
	fmt.Printf("[ttse-e2e] 写路径/目录投影 PASS sid=%s catalog=%s\n", sid, catalogPath)
}

// TestC_真实服务语义检索与Chroma产物 验证 hybrid/embed 语义检索、Chroma 指纹与重启后复用。
func (s *TTSERailRealServiceSuite) TestC_真实服务语义检索与Chroma产物() {
	queryText := "How should persisted lessons keep their meaning searchable after being written?"
	marker := "TTSE_E2E_SEMANTIC"
	chromaFingerprintPath := filepath.Join(s.workspaceDir, ".ttse", "work", "chroma", "fingerprint.json")

	client := s.dialWS()
	sid := s.runConsultAndAssert(client, "ttse_real_semantic_1", queryText, s.semanticFact, marker)
	client.close()

	raw, err := os.ReadFile(chromaFingerprintPath)
	require.NoError(s.T(), err, "真实服务语义检索后应生成 Chroma 指纹文件；日志=%s", s.readAppLog())
	require.Contains(s.T(), string(raw), "openai_compatible:", "Chroma 指纹应包含 provider id: %s", raw)
	require.Contains(s.T(), string(raw), embedModelName(), "Chroma 指纹应包含 embedding model: %s", raw)

	// 重启真实服务，验证 Chroma 持久化复建/复用后仍可语义检索。
	s.stopAppProcess()
	s.startApp()
	client2 := s.dialWS()
	sid2 := s.runConsultAndAssert(client2, "ttse_real_semantic_2", queryText, s.semanticFact, marker)
	client2.close()

	rawAfter, err := os.ReadFile(chromaFingerprintPath)
	require.NoError(s.T(), err, "重启后 Chroma 指纹文件应持续存在")
	require.Equal(s.T(), string(raw), string(rawAfter), "重启前后 Chroma 指纹应保持一致")
	fmt.Printf("[ttse-e2e] 语义检索/Chroma PASS sid1=%s sid2=%s fingerprint=%s\n", sid, sid2, string(rawAfter))
}

// TestD_真实服务AutoDream 触发真实服务 Auto-dream 并验证状态、bank 统计与 Chroma 一致性。
func (s *TTSERailRealServiceSuite) TestD_真实服务AutoDream() {
	// 重启真实服务并仅在本次启用测试 dream 口径（interval=1、min_hours=0），
	// 确保 TestA/B/C 期间不提前消费种子里的过期与近重复规则。
	s.stopAppProcess()
	s.dreamOverride = true
	s.startApp()
	bankPath := filepath.Join(s.workspaceDir, ".ttse", "work", "bank.json")
	statePath := filepath.Join(s.workspaceDir, ".ttse", "work", "dream-state.json")
	beforeBank, err := readTTSEBank(bankPath)
	require.NoError(s.T(), err, "读取 dream 前 bank.json 失败")
	beforeHasStale := beforeBank.hasText(s.staleFact)
	logOffset := len(s.readAppLog())

	client := s.dialWS()
	sid := client.createSession("ttse_real_dream")
	query := `请依次调用 bash 工具 5 次，每次只执行一条命令：` +
		`echo ttse-dream-1、echo ttse-dream-2、echo ttse-dream-3、echo ttse-dream-4、echo ttse-dream-5，` +
		`一次工具调用只执行一条，不要合并；然后基于输出用一句话总结。`
	client.sendChat(sid, query)
	client.close()

	deadline := time.Now().Add(300 * time.Second)
	var freshLog string
	var rawState []byte
	var state map[string]any
	var stats ttseDreamStats
	var doneLine string
	synced := false
	dreamFailed := false
	for time.Now().Before(deadline) {
		freshLog = s.readAppLogFrom(logOffset)
		if strings.Contains(freshLog, "[TTSERail] dream task failed") {
			dreamFailed = true
			break
		}
		st, line, ok := parseLastDreamDone(freshLog)
		if ok && strings.Contains(freshLog, "[TTSERail] dream pass start") {
			raw, readErr := os.ReadFile(statePath)
			if readErr == nil {
				var parsed map[string]any
				if json.Unmarshal(raw, &parsed) == nil && dreamStateLastAtPositive(parsed["last_dream_at"]) {
					count, _ := parsed["non_followup_count"].(float64)
					pruned, _ := parsed["last_pruned"].(float64)
					merged, _ := parsed["last_merged_clusters"].(float64)
					purged, _ := parsed["last_purged_tips"].(float64)
					if count == 0 &&
						int(pruned) == st.PrunedFacts+st.PrunedTips &&
						int(merged) == st.Merged &&
						int(purged) == st.PurgedTips {
						stats, doneLine, rawState, state = st, line, raw, parsed
						synced = true
						break
					}
				}
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	require.False(s.T(), dreamFailed, "Auto-dream 不应失败；日志=%s", freshLog)
	require.True(s.T(), synced, "300s 内应完成 Auto-dream 且 dream-state.json 与 dream done 统计同步；日志=%s；state=%s",
		freshLog, mustReadFileString(statePath))
	require.Contains(s.T(), freshLog, "[TTSERail] dream pass start", "应出现 dream pass start；日志=%s", freshLog)
	require.Contains(s.T(), freshLog, "[TTSERail] dream done", "应记录真实 LLM 参与后的 dream 完成日志")
	require.Contains(s.T(), freshLog, "[TTSERail] dream merge category bucket", "dream merge 阶段应执行并按类目聚类")
	mergeClusterFound := false
	for _, line := range strings.Split(freshLog, "\n") {
		if !strings.Contains(line, "[TTSERail] dream merge category bucket") || !strings.Contains(line, "track=fact") {
			continue
		}
		if n, ok := logIntField(line, "clusters"); ok && n > 0 {
			mergeClusterFound = true
		}
	}
	require.True(s.T(), mergeClusterFound, "近重复 FACT 应形成 embedding 软聚类并进入 merge LLM 判定；日志=%s", freshLog)
	require.NotContains(s.T(), freshLog, "[TTSERail] dream merge LLM failed", "dream merge LLM 调用不应失败；日志=%s", freshLog)
	require.True(s.T(), dreamStateLastAtPositive(state["last_dream_at"]), "last_dream_at 应为有效正时间: %s", string(rawState))
	require.Equal(s.T(), float64(0), state["non_followup_count"], "dream 完成后 non_followup_count 应归零: %s", string(rawState))
	require.Equal(s.T(), float64(stats.PrunedFacts+stats.PrunedTips), state["last_pruned"], "state last_pruned 应与日志统计一致: %s", string(rawState))
	require.Equal(s.T(), float64(stats.Merged), state["last_merged_clusters"], "state last_merged_clusters 应与日志统计一致: %s", string(rawState))
	require.Equal(s.T(), float64(stats.PurgedTips), state["last_purged_tips"], "state last_purged_tips 应与日志统计一致: %s", string(rawState))

	afterBank, err := readTTSEBank(bankPath)
	require.NoError(s.T(), err, "读取 dream 后 bank.json 失败")
	require.False(s.T(), afterBank.hasText(s.staleFact), "过期种子 FACT 应被 dream prune 删除；done=%s；state=%s；facts=%v；日志=%s", doneLine, string(rawState), afterBank.Facts, freshLog)
	if beforeHasStale {
		require.GreaterOrEqual(s.T(), stats.PrunedFacts, 1, "dream 应实际 prune 过期 FACT；日志=%s", doneLine)
	} else {
		require.Equal(s.T(), 0, stats.PrunedFacts, "无过期规则时 pruned_facts 应为 0；日志=%s", doneLine)
	}
	require.Equal(s.T(), 0, stats.PrunedTips, "种子 TIP 均未过 TTL，pruned_tips 应为 0；日志=%s", doneLine)
	require.GreaterOrEqual(s.T(), len(afterBank.Facts)+len(afterBank.Tips), 1, "dream 后 bank 不应被清空")
	require.Contains(s.T(), freshLog, "[TTSERail] dream done", "应记录真实 LLM 参与后的 dream 完成日志")

	// 停止服务后直接读取本地 Chroma，核对向量库与 bank 活跃规则完全一致。
	s.stopAppProcess()
	require.NoError(s.T(), verifyChromaMatchesBank(s.workspaceDir),
		"Chroma 应与 dream 后 bank 保持一致；日志=%s", freshLog)

	// 既有产物仍存在：dream 未清空会话经验与目录投影。
	for _, path := range []string{
		filepath.Join(s.workspaceDir, ".ttse", "work", "CATALOG.md"),
		filepath.Join(s.workspaceDir, ".ttse", "work", "index.json"),
		bankPath,
		filepath.Join(s.workspaceDir, ".ttse", "work", "chroma", "fingerprint.json"),
	} {
		info, statErr := os.Stat(path)
		require.NoError(s.T(), statErr, "dream 后既有产物应保留: %s", path)
		require.Greater(s.T(), info.Size(), int64(0), "dream 后产物不应为空: %s", path)
	}
	fmt.Printf("[ttse-e2e] Auto-dream PASS sid=%s stats=%+v state=%s\n", sid, stats, strings.TrimSpace(string(rawState)))
}

func mustReadFileString(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Sprintf("<read error: %v>", err)
	}
	return string(raw)
}
