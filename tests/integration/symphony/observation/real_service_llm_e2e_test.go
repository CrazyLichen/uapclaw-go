//go:build integration && llm

// 16.10 真实 uapclaw 服务栈 + 真实 LLM 端到端：
// 启动真实 AgentServer + AppGatewayServer + WS + SwarmSymphonyService（真实模型配置），
// 以真实模型完成图谱构建（加载评估轨迹 store → FingerprintService → quality 指标），
// 通过真实 Runtime 提交执行图观测并断言 SQLite 证据/不可变 revision/overlay，
// 调用真实模型 Plan 验证动态图规划链。API key 仅环境变量注入（LLM_API_KEY/OPENAI_API_KEY），
// 未提供时 Skip；不落盘、不写日志、不写入测试产物。
package symphonyobservation

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/observation"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/routing"
	swarmsymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server"
	"github.com/uapclaw/uapclaw-go/internal/swarm/transport"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

type RealServiceObservationSuite struct {
	isuite.BaseIntegrationSuite
	dataDir     string
	skillsRoot  string
	graphDir    string
	wsPort      int
	agentServer *server.AgentServer
	gwServer    *gateway.AppGatewayServer
	service     *swarmsymphony.SwarmSymphonyService
	llmConfig   *swarmsymphony.LLMConfig
	hasKey      bool
	origWd      string
	envBackup   [][3]string
	apiKeyValue string
}

func TestRealServiceObservationE2E(t *testing.T) {
	suite.Run(t, new(RealServiceObservationSuite))
}

func (s *RealServiceObservationSuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()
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
	s.apiKeyValue = apiKey
	s.hasKey = apiKey != ""
	if !s.hasKey {
		apiKey = "ark-placeholder"
	}
	s.llmConfig = &swarmsymphony.LLMConfig{
		Model: modelName,
		ModelClientConfig: map[string]any{
			"client_provider": "llm_OpenAI", "api_key": apiKey, "api_base": apiBase,
		},
		ModelConfigObj: map[string]any{"model_name": modelName},
	}
	s.dataDir = s.T().TempDir()
	s.skillsRoot = filepath.Join(s.dataDir, "skills")
	s.graphDir = filepath.Join(s.dataDir, "graph")
	s.Require().NoError(os.MkdirAll(s.skillsRoot, 0o755))
	s.Require().NoError(os.MkdirAll(s.graphDir, 0o755))
	for _, item := range []struct{ name, description string }{
		{"alpha", "Alpha 查询并整理数据技能"},
		{"beta", "Beta 汇总并生成报告技能"},
	} {
		dir := filepath.Join(s.skillsRoot, item.name)
		s.Require().NoError(os.MkdirAll(dir, 0o755))
		content := "---\nname: " + item.name + "\ndescription: " + item.description + "\n---\n# " + item.name + "\nbody\n"
		s.Require().NoError(os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644))
	}
	// 预置评估轨迹 case：真实图谱构建读取并产出 success_rate/latency 指标
	success := true
	e2e := 100.0
	latency, err := models.NewLatency(nil, &e2e)
	s.Require().NoError(err)
	eventTime := time.Now().UTC().Format(time.RFC3339Nano)
	traceCase, err := models.NewEvaluationCase("case-alpha-1", "alpha", "skill", "整理数据", nil, nil,
		[]map[string]any{{"role": "user", "content": "整理数据"}, {"role": "assistant", "content": "done"}},
		"done", &success, latency, &eventTime)
	s.Require().NoError(err)
	s.Require().NoError(observation.NewEvaluationCaseStore(s.graphDir).Append([]models.EvaluationCase{*traceCase}))

	configDir := filepath.Join(s.dataDir, "config")
	s.Require().NoError(os.MkdirAll(configDir, 0o755))
	s.Require().NoError(os.MkdirAll(filepath.Join(s.dataDir, "agent", "workspace"), 0o755))
	yaml := fmt.Sprintf(`workspace:
  path: %s
modes:
  team:
    workspace:
      enabled: false
symphony:
  enabled: true
  evolution:
    flow:
      enabled: true
  paths:
    skills_root: %s
    graph_dir: %s
models:
  defaults:
    - model_client_config:
        model_name: %s
        client_provider: llm_OpenAI
        api_key: %s
        api_base: %s
        client_id: observation-real-service
      is_default: true
`, s.dataDir, s.skillsRoot, s.graphDir, modelName, apiKey, apiBase)
	s.Require().NoError(os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(yaml), 0o644))
	wd, err := os.Getwd()
	s.Require().NoError(err)
	s.origWd = wd
	s.Require().NoError(os.Chdir(s.dataDir))
	repoRoot, err := filepath.Abs(filepath.Join(s.origWd, "..", "..", "..", ".."))
	s.Require().NoError(err)
	s.setenv("UAPCLAW_RESOURCES_DIR", filepath.Join(repoRoot, "resources"))
	s.setenv("UAPCLAW_DATA_DIR", s.dataDir)
	pathutil.ResetCache()
	_, err = workspace.Init(workspace.InitOption{Language: "zh"})
	s.Require().NoError(err)

	s.service = swarmsymphony.NewSwarmSymphonyService()
	symphonyRaw := map[string]any{
		"enabled":   true,
		"paths":     map[string]any{"skills_root": s.skillsRoot, "graph_dir": s.graphDir},
		"evolution": map[string]any{"flow": map[string]any{"enabled": true}},
		"models": map[string]any{"defaults": []any{map[string]any{
			"is_default":          true,
			"model_client_config": map[string]any{"client_provider": "llm_OpenAI", "api_key": apiKey, "api_base": apiBase},
			"model_config_obj":    map[string]any{"model_name": modelName},
		}}},
	}
	symphonyConfig := swarmcommon.SymphonyConfigFromDict(symphonyRaw)
	s.service.ConfigProvider = func() (*swarmcommon.SymphonyConfig, error) { return symphonyConfig, nil }
	// 默认模型读取缝（RuntimeFor(nil) 的 LLMConfigFromDefaultModel 经 ConfigProvider 读 models.defaults）
	swarmcommon.SetSymphonyConfigLoader(func() (map[string]any, error) {
		return map[string]any{"symphony": symphonyRaw, "models": symphonyRaw["models"]}, nil
	})

	tr := transport.NewChannelTransport()
	agentClient := routing.NewAgentClient(tr)
	for attempt := 1; attempt <= 3; attempt++ {
		s.wsPort = pickFreePort(s)
		if attempt == 1 {
			s.setenv("UAPCLAW_WEB_PORT", fmt.Sprintf("%d", s.wsPort))
			s.setenv("UAPCLAW_GATEWAY_PORT", fmt.Sprintf("%d", pickFreePort(s)))
		}
		pathutil.ResetCache()
		cfg, cfgErr := config.New("")
		s.Require().NoError(cfgErr)
		_, loadErr := cfg.Load()
		s.Require().NoError(loadErr)
		if attempt == 1 {
			s.agentServer = server.NewAgentServer(cfg, tr)
			s.Require().NoError(s.agentServer.Start(s.Ctx))
			s.agentServer.SetSymphonyService(s.service)
		}
		gwServer, gwErr := gateway.NewAppGatewayServer(cfg, agentClient)
		s.Require().NoError(gwErr)
		s.Require().NoError(gwServer.Start(s.Ctx))
		if readyErr := waitTCPReady(gwServer, s.wsPort, 3*time.Second); readyErr == nil {
			s.gwServer = gwServer
			break
		}
		_ = gwServer.Stop()
		if attempt == 3 {
			s.FailNow("连续 3 次无法绑定 Web WS 端口")
		}
	}
}

func (s *RealServiceObservationSuite) TearDownSuite() {
	if s.gwServer != nil {
		_ = s.gwServer.Stop()
	}
	if s.agentServer != nil {
		_ = s.agentServer.Stop()
	}
	if s.service != nil {
		_ = s.service.Close()
	}
	s.restoreEnv()
	pathutil.ResetCache()
	if s.origWd != "" {
		_ = os.Chdir(s.origWd)
	}
	s.BaseIntegrationSuite.TearDownSuite()
}

func (s *RealServiceObservationSuite) TestRealServiceObservationAndEvaluationTraces() {
	if !s.hasKey {
		s.T().Skip("LLM_API_KEY/OPENAI_API_KEY 未配置，跳过真实服务+真实 LLM 集成验证")
	}
	ctx := s.Ctx
	// 1. 真实模型构建图谱：读取预置 evaluation_cases 并评估（trace 指标生效）
	buildPayload := s.service.RefreshGraph(ctx, true, nil, s.llmConfig)
	s.Require().Equal(true, buildPayload["success"], "真实服务图谱构建失败: %v", buildPayload["detail"])
	raw, err := os.ReadFile(filepath.Join(s.graphDir, "fingerprint.json"))
	s.Require().NoError(err)
	var artifact map[string]any
	s.Require().NoError(json.Unmarshal(raw, &artifact))
	fingerprints, ok := artifact["fingerprints"].([]any)
	s.Require().True(ok)
	s.Require().NotEmpty(fingerprints)
	foundTraceMetric := false
	for _, rawItem := range fingerprints {
		item := rawItem.(map[string]any)
		if item["capability_id"] != "alpha" {
			continue
		}
		quality, _ := item["quality"].(map[string]any)
		metrics, _ := quality["metrics"].([]any)
		byID := map[string]map[string]any{}
		for _, rawMetric := range metrics {
			metric := rawMetric.(map[string]any)
			byID[fmt.Sprint(metric["metric_id"])] = metric
		}
		if byID["success_rate"] != nil && byID["success_rate"]["status"] == "pass" {
			foundTraceMetric = true
		}
		if byID["latency"] != nil && byID["latency"]["status"] == "observed" {
			foundTraceMetric = true
		}
	}
	s.Require().True(foundTraceMetric, "评估轨迹应被构谱读取并产出 trace 指标（success_rate/latency）")

	// 2. 真实 Runtime 提交执行图观测 → SQLite 证据 + 不可变 revision + overlay
	runtime, err := s.service.RuntimeFor(ctx)
	s.Require().NoError(err)
	snapshotRef, err := runtime.CaptureGraphSnapshot()
	s.Require().NoError(err)
	s.Require().NotEmpty(snapshotRef["static_revision"])
	query := "整理数据并生成报告"
	execution := map[string]any{
		"outcome":  "success",
		"query":    query,
		"trace_id": "real-trace-1",
		"graph": map[string]any{
			"id": "real-exec-1", "type": "execution_graph", "directed": true,
			"nodes": map[string]any{
				"alpha": map[string]any{"label": "skill", "metadata": map[string]any{"capability_type": "skill", "version": "1.0.0"}},
				"beta":  map[string]any{"label": "skill", "metadata": map[string]any{"capability_type": "skill", "version": "1.0.0"}},
			},
			"edges": []any{map[string]any{"source": "alpha", "target": "beta", "relation": "can_feed", "metadata": map[string]any{"success": true}}},
		},
		"graph_snapshot": snapshotRef,
	}
	result, err := runtime.SubmitEvolution(nil, execution, "real-session-1", "agent")
	s.Require().NoError(err)
	s.Require().NotNil(result.GraphReceipt)
	s.Require().NotEqual("duplicate", result.GraphReceipt.Status)
	s.Require().NoError(runtime.GraphEngine.FlushObservations(30))
	obsSnapshot, err := runtime.GraphEngine.GetSnapshot(runtime.GraphScopeID, "")
	s.Require().NoError(err)
	s.Require().Greater(obsSnapshot.HighWaterSequence, 0)
	s.Require().NotEmpty(obsSnapshot.ObservationRevision)
	s.Require().NotEmpty(obsSnapshot.MergedRevision)
	s.Require().FileExists(filepath.Join(s.graphDir, "evolution", "evidence.sqlite3"))
	s.Require().DirExists(filepath.Join(s.graphDir, "evolution", "scopes"))

	// 3. 真实模型动态图 Plan（开启 evolution flow → dynamic_graph_enabled）
	planPayload := s.service.Plan(ctx, "整理数据并生成报告", "fast", nil, nil, s.llmConfig)
	s.Require().Equal(true, planPayload["success"], "真实模型动态图 Plan 失败: %v", planPayload["detail"])

	// 4. 真实 WS 通路存活
	conn, _, dialErr := websocket.DefaultDialer.Dial(fmt.Sprintf("ws://127.0.0.1:%d/ws", s.wsPort), nil)
	s.Require().NoError(dialErr)
	defer func() { _ = conn.Close() }()
	frame := s.wsCall(conn, "req-obs-1", "skills.list", map[string]any{})
	s.Equal("res", frame["type"])
	s.Require().Equal(true, frame["ok"])

	// 5. API key 不经由观测/评估产物落盘
	if s.apiKeyValue != "" {
		s.assertNoKeyLeak(filepath.Join(s.graphDir, "evolution"))
	}
}

func (s *RealServiceObservationSuite) assertNoKeyLeak(root string) {
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() || info.Size() > 4*1024*1024 {
			return nil
		}
		data, readErr := os.ReadFile(path)
		if readErr == nil {
			s.NotContains(string(data), s.apiKeyValue, "产物不得包含 API key: %s", path)
		}
		return nil
	})
}

func (s *RealServiceObservationSuite) wsCall(conn *websocket.Conn, reqID, method string, params map[string]any) map[string]any {
	s.T().Helper()
	data, err := json.Marshal(map[string]any{"type": "req", "id": reqID, "method": method, "params": params})
	s.Require().NoError(err)
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, data))
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		s.Require().NoError(conn.SetReadDeadline(time.Now().Add(10 * time.Second)))
		_, raw, readErr := conn.ReadMessage()
		s.Require().NoError(readErr)
		var frame map[string]any
		if json.Unmarshal(raw, &frame) == nil && frame["type"] == "res" && frame["id"] == reqID {
			return frame
		}
	}
	s.FailNow("等待 " + method + " 响应帧超时")
	return nil
}

func (s *RealServiceObservationSuite) setenv(key, value string) {
	orig, had := os.LookupEnv(key)
	flag := "0"
	if had {
		flag = "1"
	}
	s.envBackup = append(s.envBackup, [3]string{key, orig, flag})
	_ = os.Setenv(key, value)
}

func (s *RealServiceObservationSuite) restoreEnv() {
	for _, entry := range s.envBackup {
		if entry[2] == "1" {
			_ = os.Setenv(entry[0], entry[1])
		} else {
			_ = os.Unsetenv(entry[0])
		}
	}
	s.envBackup = nil
}

func pickFreePort(s *RealServiceObservationSuite) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

func waitTCPReady(gw *gateway.AppGatewayServer, port int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		select {
		case listenErr := <-gw.ListenErr():
			if listenErr != nil {
				return listenErr
			}
		default:
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("端口 %d 在 %s 内未就绪", port, timeout)
}

var _ = context.Background
