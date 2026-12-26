//go:build integration && llm

// 16.9 真实 uapclaw 服务集成验证：进程内拉起真实 AgentServer + AppGatewayServer
// + gorilla 真 WS（16.6b 真服务真 WS 形态），SetSymphonyService 注入真实
// SwarmSymphonyService；以真实模型 API key 驱动 RefreshGraph 完成真实图谱构建
// → 指纹构建（默认 EvaluationSuite 注入）→ 9 指标评估 → quality 落盘
// fingerprint.json，并通过真 WS 查询 symphony.graph_status / symphony.graph。
//
// 说明：16.11 接线前 cmd/uapclaw app 生产进程未装配 symphony 服务，黑盒二进制
// 无评估入口；本用例沿用 16.6b 进程内真服务 + 手工装配入口形态。
// 运行：LLM_API_KEY=... go test -tags "integration llm" ./tests/integration/symphony/evaluation/ -run TestRealServiceEvalSuite
package symphonyevaluation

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
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/routing"
	swarmsymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server"
	"github.com/uapclaw/uapclaw-go/internal/swarm/transport"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// ──────────────────────────── 结构体 ────────────────────────────

// RealServiceEvalSuite 16.9 真实服务集成验证套件。
type RealServiceEvalSuite struct {
	isuite.BaseIntegrationSuite
	// dataDir 隔离数据目录
	dataDir string
	// skillsRoot 技能目录
	skillsRoot string
	// graphDir 图谱目录
	graphDir string
	// wsPort Web WS 端口
	wsPort int
	// agentServer 进程内真实 AgentServer
	agentServer *server.AgentServer
	// gwServer 进程内真实 AppGatewayServer
	gwServer *gateway.AppGatewayServer
	// service 真实 Symphony 应用服务
	service *swarmsymphony.SwarmSymphonyService
	// llmConfig 真实模型配置（key 仅进程内存）
	llmConfig *swarmsymphony.LLMConfig
	// hasKey 是否提供真模型 key
	hasKey bool
	// origWd 原工作目录
	origWd string
	// envBackup 环境备份
	envBackup [][3]string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestRealServiceEvalSuite 套件入口。
func TestRealServiceEvalSuite(t *testing.T) {
	suite.Run(t, new(RealServiceEvalSuite))
}

// SetupSuite 装配进程内真实服务（真 model key + 真 WS）。
func (s *RealServiceEvalSuite) SetupSuite() {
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
		{"alpha", "Alpha 查询并预订机票技能"},
		{"beta", "Beta 汇总并生成报告技能"},
	} {
		dir := filepath.Join(s.skillsRoot, item.name)
		s.Require().NoError(os.MkdirAll(dir, 0o755))
		content := "---\nname: " + item.name + "\ndescription: " + item.description + "\n---\n# " + item.name + "\nbody\n"
		s.Require().NoError(os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644))
	}
	wd, err := os.Getwd()
	s.Require().NoError(err)
	s.origWd = wd
	s.Require().NoError(os.Chdir(s.dataDir))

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
        client_id: evaluation-real-service
      is_default: true
`, s.dataDir, s.skillsRoot, s.graphDir, modelName, apiKey, apiBase)
	s.Require().NoError(os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(yaml), 0o644))

	repoRoot, err := filepath.Abs(filepath.Join(s.origWd, "..", "..", "..", ".."))
	s.Require().NoError(err)
	s.e2eSetenv("UAPCLAW_RESOURCES_DIR", filepath.Join(repoRoot, "resources"))
	s.e2eSetenv("UAPCLAW_DATA_DIR", s.dataDir)
	pathutil.ResetCache()
	_, err = workspace.Init(workspace.InitOption{Language: "zh"})
	s.Require().NoError(err)

	// 真实 Symphony 服务（ConfigProvider 显式注入路径与默认模型，等价 16.11 装配）
	s.service = swarmsymphony.NewSwarmSymphonyService()
	symphonyRaw := map[string]any{
		"paths": map[string]any{"skills_root": s.skillsRoot, "graph_dir": s.graphDir},
		"models": map[string]any{"defaults": []any{map[string]any{
			"is_default":          true,
			"model_client_config": map[string]any{"client_provider": "llm_OpenAI", "api_key": apiKey, "api_base": apiBase},
			"model_config_obj":    map[string]any{"model_name": modelName},
		}}},
	}
	symphonyConfig := swarmcommon.SymphonyConfigFromDict(symphonyRaw)
	s.service.ConfigProvider = func() (*swarmcommon.SymphonyConfig, error) { return symphonyConfig, nil }

	tr := transport.NewChannelTransport()
	agentClient := routing.NewAgentClient(tr)
	for attempt := 1; attempt <= 3; attempt++ {
		s.wsPort = e2ePickFreePort(s)
		if attempt == 1 {
			s.e2eSetenv("UAPCLAW_WEB_PORT", fmt.Sprintf("%d", s.wsPort))
			s.e2eSetenv("UAPCLAW_GATEWAY_PORT", fmt.Sprintf("%d", e2ePickFreePort(s)))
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
		if readyErr := e2eWaitTCPReady(gwServer, s.wsPort, 3*time.Second); readyErr == nil {
			s.gwServer = gwServer
			break
		}
		_ = gwServer.Stop()
		if attempt == 3 {
			s.FailNow("连续 3 次无法绑定 Web WS 端口")
		}
	}
}

// TearDownSuite 逆序停机与清理。
func (s *RealServiceEvalSuite) TearDownSuite() {
	if s.gwServer != nil {
		_ = s.gwServer.Stop()
	}
	if s.agentServer != nil {
		_ = s.agentServer.Stop()
	}
	if s.service != nil {
		_ = s.service.Close()
	}
	s.e2eRestoreEnv()
	pathutil.ResetCache()
	if s.origWd != "" {
		_ = os.Chdir(s.origWd)
	}
	s.BaseIntegrationSuite.TearDownSuite()
}

// TestRealService_GraphBuildEvaluation 真实服务→真模型→图谱构建→默认评估套件→quality 落盘→真 WS 查询。
func (s *RealServiceEvalSuite) TestRealService_GraphBuildEvaluation() {
	if !s.hasKey {
		s.T().Skip("LLM_API_KEY/OPENAI_API_KEY 未配置，跳过真实服务集成验证")
	}
	ctx := s.Ctx
	// 1. 真实服务 RefreshGraph（模型探测 → 抽取 → 指纹构建 → 默认 EvaluationSuite 评估 9 指标）
	buildPayload := s.service.RefreshGraph(ctx, true, nil, s.llmConfig)
	s.Require().Equal(true, buildPayload["success"], "真实服务图谱构建应成功: %v", buildPayload["detail"])

	// 2. 指纹产物落盘：quality 9 指标、结构合规 pass、无 error 降级
	fingerprintPath := filepath.Join(s.graphDir, "fingerprint.json")
	rawData, err := os.ReadFile(fingerprintPath)
	s.Require().NoError(err)
	var artifact map[string]any
	s.Require().NoError(json.Unmarshal(rawData, &artifact))
	fingerprints, ok := artifact["fingerprints"].([]any)
	s.Require().True(ok, "fingerprint.json 应含 fingerprints")
	s.Require().Len(fingerprints, 2)
	for _, rawFingerprint := range fingerprints {
		fingerprint, isMap := rawFingerprint.(map[string]any)
		s.Require().True(isMap)
		quality, hasQuality := fingerprint["quality"].(map[string]any)
		s.Require().True(hasQuality, "指纹应挂 quality（默认套件注入）：%v", fingerprint["quality"])
		metrics, isList := quality["metrics"].([]any)
		s.Require().True(isList)
		s.Require().Len(metrics, 9, "默认套件应产出 9 指标")
		metricByID := map[string]map[string]any{}
		for _, rawMetric := range metrics {
			metric, isMetricMap := rawMetric.(map[string]any)
			s.Require().True(isMetricMap)
			metricID, _ := metric["metric_id"].(string)
			metricByID[metricID] = metric
			s.NotEqual("error", metric["status"], "metric=%s 不应 error 降级", metricID)
		}
		s.Equal("pass", metricByID["structure_conformance"]["status"])
		// adapter enable_llm_evaluation=false：LLM 判分指标应 not_applicable(llm 未启用)，不调真模型
		descriptionQuality := metricByID["description_quality"]
		if descriptionQuality["status"] == "not_applicable" {
			details, _ := descriptionQuality["details"].(map[string]any)
			s.Equal("evaluation_llm_unavailable", details["not_applicable_code"])
		}
	}

	// 3. 真实服务状态读取：GraphStatus/Graph（symphony.graph_status/graph 服务面）
	// 说明：app 网关 ForwardReqMethods 尚未登记 symphony.* 转发（16.11 接线，
	// 16.6a 偏差 新-d），WS 侧仅验证真实网关/AgentServer 通路存活，图谱查询
	// 走服务方法断言。
	statusPayload, statusErr := s.service.GraphStatus(ctx)
	s.Require().NoError(statusErr)
	s.NotEqual(false, statusPayload["success"], "GraphStatus 载荷: %v", statusPayload)
	s.Equal(true, statusPayload["exists"], "构建后图谱应存在: %v", statusPayload)

	graphPayload := s.service.Graph(ctx)
	s.Equal(true, graphPayload["success"], "graph 载荷应成功: %v", graphPayload)
	switch skills := graphPayload["skills"].(type) {
	case []map[string]any:
		s.Len(skills, 2, "图谱应含两个技能")
	case []any:
		s.Len(skills, 2, "图谱应含两个技能")
	default:
		s.FailNow("graph 载荷 skills 形态异常", "%T", graphPayload["skills"])
	}

	// 4. 真 WS 基础链路存活（真网关 → transport → AgentServer）
	conn, _, dialErr := websocket.DefaultDialer.Dial(fmt.Sprintf("ws://127.0.0.1:%d/ws", s.wsPort), nil)
	s.Require().NoError(dialErr, "WS 拨号失败")
	defer func() { _ = conn.Close() }()
	listFrame := s.e2eWSCall(conn, "req-skills-1", "skills.list", map[string]any{})
	s.Equal("res", listFrame["type"])
	s.Require().Equal(true, listFrame["ok"], "skills.list 应成功: %v", listFrame["error"])
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// e2eWSCall 发送 req 帧并等待匹配 id 的 res 帧（跳过 event 帧）。
func (s *RealServiceEvalSuite) e2eWSCall(conn *websocket.Conn, reqID, method string,
	params map[string]any) map[string]any {
	s.T().Helper()
	request := map[string]any{"type": "req", "id": reqID, "method": method, "params": params}
	data, err := json.Marshal(request)
	s.Require().NoError(err)
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, data))
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		s.Require().NoError(conn.SetReadDeadline(time.Now().Add(10 * time.Second)))
		_, raw, readErr := conn.ReadMessage()
		s.Require().NoError(readErr, "等待 %s 响应帧失败", method)
		var frame map[string]any
		if json.Unmarshal(raw, &frame) != nil {
			continue
		}
		if frame["type"] == "res" && frame["id"] == reqID {
			return frame
		}
	}
	s.FailNow("等待 " + method + " 响应帧超时")
	return nil
}

// e2ePickFreePort 取空闲端口。
func e2ePickFreePort(s *RealServiceEvalSuite) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

// e2eWaitTCPReady 等待网关端口可连接。
func e2eWaitTCPReady(gw *gateway.AppGatewayServer, port int, timeout time.Duration) error {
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

// e2eSetenv 记录并设置环境变量。
func (s *RealServiceEvalSuite) e2eSetenv(key, val string) {
	orig, had := os.LookupEnv(key)
	flag := "0"
	if had {
		flag = "1"
	}
	s.envBackup = append(s.envBackup, [3]string{key, orig, flag})
	_ = os.Setenv(key, val)
}

// e2eRestoreEnv 恢复环境变量。
func (s *RealServiceEvalSuite) e2eRestoreEnv() {
	for _, e := range s.envBackup {
		if e[2] == "1" {
			_ = os.Setenv(e[0], e[1])
		} else {
			_ = os.Unsetenv(e[0])
		}
	}
	s.envBackup = nil
}

// 抑制 context import 未用（RefreshGraph 消费 s.Ctx）
var _ = context.Background
