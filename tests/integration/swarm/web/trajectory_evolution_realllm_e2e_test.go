//go:build integration && llm

package web_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"

	"github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
	harnessobs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/observability"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/routing"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server"
	"github.com/uapclaw/uapclaw-go/internal/swarm/transport"
)

// TrajectoryEvolutionRealE2ESuite 22.8 整服务真链 e2e：真实网关会话轮的
// 观测 span 落盘（file exporter）→ 22.8 消费原料齐备断言。
// 装配拷贝自 HTTPDispatchE2ESuite 改真链：config.yaml 的 model 直指真链端点，
// **不注册 mockllm 工厂**（独立套件——不嵌入父类型，避免其 mock 语义测试方法
// 被 testify 当子测试带入；私有 helper 按套件惯例拷贝）。
// 运行方式: go test -tags="sqlite_fts5 test integration llm" ./tests/integration/swarm/web/ -run TestTrajectoryEvolutionRealE2ESuite
type TrajectoryEvolutionRealE2ESuite struct {
	isuite.BaseIntegrationSuite
	wsPort      int
	dataDir     string
	agentServer *server.AgentServer
	gwServer    *gateway.AppGatewayServer
	envBackup   [][3]string
	origWd      string
	tracesDir   string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestTrajectoryEvolutionRealE2ESuite 套件入口。
func TestTrajectoryEvolutionRealE2ESuite(t *testing.T) {
	suite.Run(t, new(TrajectoryEvolutionRealE2ESuite))
}

// SetupSuite 装配进程内真实网关 + AgentServer（真链 model 配置）。
func (s *TrajectoryEvolutionRealE2ESuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()

	s.dataDir = s.T().TempDir()
	wd, err := os.Getwd()
	s.Require().NoError(err)
	s.origWd = wd
	s.Require().NoError(os.Chdir(s.dataDir))
	configDir := filepath.Join(s.dataDir, "config")
	s.Require().NoError(os.MkdirAll(configDir, 0o755))
	s.Require().NoError(os.MkdirAll(filepath.Join(s.dataDir, "agent", "workspace"), 0o755))

	// 真链配置（ark coding 端点；LLM_API_KEY/LLM_MODEL_NAME 环境契约对齐
	// real_llm/doc.go）——不注册 mockllm 工厂。
	apiKey := os.Getenv("LLM_API_KEY")
	if apiKey == "" {
		s.T().Skip("需要 LLM_API_KEY 环境变量，跳过整服务真链套件")
	}
	modelName := s.envOr("LLM_MODEL_NAME", "deepseek-v4.1-flash")
	apiBase := s.envOr("LLM_API_BASE", "https://ark.cn-beijing.volces.com/api/coding/v3")
	yaml := fmt.Sprintf(`workspace:
  path: %s
models:
  defaults:
    - model_client_config:
        model_name: %s
        client_provider: OpenAI
        api_key: %s
        api_base: %s
        client_id: real_e2e_228
        verify_ssl: false
      is_default: true
`, s.dataDir, modelName, apiKey, apiBase)
	s.Require().NoError(os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(yaml), 0o644))

	// 观测 acquire（file exporter；DefaultObservabilityConfig 的 SampleRate
	// 缺省 1.0——22.8 核对面登记的手工构造零值坑此处不适用）
	s.tracesDir = s.T().TempDir()
	obsCfg := obs.DefaultObservabilityConfig()
	obsCfg.Exporter = "file"
	obsCfg.TracesDir = s.tracesDir
	_, acqErr := harnessobs.AcquireObservability(obsCfg)
	s.Require().NoError(acqErr, "AcquireObservability(file) 不应失败")

	repoRoot, err := filepath.Abs(filepath.Join(s.origWd, "..", "..", "..", ".."))
	s.Require().NoError(err)
	s.saveAndSetenv("UAPCLAW_RESOURCES_DIR", filepath.Join(repoRoot, "resources"))
	s.saveAndSetenv("UAPCLAW_DATA_DIR", s.dataDir)
	path.ResetCache()

	_, err = workspace.Init(workspace.InitOption{Language: "zh"})
	s.Require().NoError(err)

	tr := transport.NewChannelTransport()
	agentClient := routing.NewAgentClient(tr)

	s.wsPort = s.pickFreePort()
	s.saveAndSetenv("UAPCLAW_WEB_PORT", fmt.Sprintf("%d", s.wsPort))
	path.ResetCache()

	cfg, cfgErr := configLoad()
	s.Require().NoError(cfgErr)
	s.agentServer = server.NewAgentServer(cfg, tr)
	s.Require().NoError(s.agentServer.Start(s.Ctx))
	gwServer, gwErr := gateway.NewAppGatewayServer(cfg, agentClient)
	s.Require().NoError(gwErr)
	s.Require().NoError(gwServer.Start(s.Ctx))
	s.gwServer = gwServer

	s.waitGatewayReady()
}

// TearDownSuite 释放观测并还原环境。
func (s *TrajectoryEvolutionRealE2ESuite) TearDownSuite() {
	if s.gwServer != nil {
		_ = s.gwServer.Stop()
	}
	if s.agentServer != nil {
		_ = s.agentServer.Stop()
	}
	harnessobs.ReleaseObservability()
	s.restoreEnv()
	path.ResetCache()
	if s.origWd != "" {
		_ = os.Chdir(s.origWd)
	}
	s.BaseIntegrationSuite.TearDownSuite()
}

// Test整服务真链_会话轮观测落盘 真实网关 SSE 会话轮 → file exporter 落盘
// llm span → 22.8 消费原料齐备（投影/演化消费端由 real_llm agent 级套件深验）。
func (s *TrajectoryEvolutionRealE2ESuite) Test整服务真链_会话轮观测落盘() {
	base := s.baseURL()

	// ① 建会话
	status, body := s.postJSON(base+"/api/v1/sessions", []byte("{}"))
	s.Require().Equal(201, status)
	data := body["data"].(map[string]any)
	sid, _ := data["session_id"].(string)
	s.Require().NotEmpty(sid)

	// ② SSE 真链聊天（真模型一轮短对话）
	sseStatus, sseFrames := s.realPostSSE(base+"/api/v1/chat/completions", []byte(
		fmt.Sprintf(`{"session_id":%q,"query":"回复两个字：收到","mode":"agent","enable_streaming":true}`, sid)))
	s.Require().Equal(200, sseStatus)
	s.Require().NotEmpty(sseFrames)

	// ③ 观测落盘：file exporter JSONL 含 llm span（batch 惰性落盘 → 轮询收敛）
	s.Require().Eventually(func() bool {
		entries, _ := os.ReadDir(s.tracesDir)
		for _, e := range entries {
			if !strings.HasSuffix(e.Name(), ".jsonl") {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(s.tracesDir, e.Name()))
			if err != nil {
				continue
			}
			if strings.Contains(string(raw), "gen_ai.operation.name") {
				return true
			}
		}
		return false
	}, 60*time.Second, 500*time.Millisecond, "观测落盘应含 llm span")
}

// ──────────────────────────── 非导出函数（HTTPDispatchE2ESuite 同款 helper 拷贝） ────────────────────────────

// baseURL 网关 HTTP 基址。
func (s *TrajectoryEvolutionRealE2ESuite) baseURL() string {
	return fmt.Sprintf("http://127.0.0.1:%d", s.wsPort)
}

// envOr 环境变量缺省读取。
func (s *TrajectoryEvolutionRealE2ESuite) envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// doJSON 一元 JSON 请求（HTTPDispatchE2ESuite 同款）。
func (s *TrajectoryEvolutionRealE2ESuite) doJSON(method, url string, body []byte) (int, map[string]any) {
	req, err := http.NewRequestWithContext(s.Ctx, method, url, bytes.NewReader(body))
	s.Require().NoError(err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Request-Id", fmt.Sprintf("itest-%d", time.Now().UnixNano()))
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	s.Require().NoError(err)
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

// postJSON POST 包装。
func (s *TrajectoryEvolutionRealE2ESuite) postJSON(url string, body []byte) (int, map[string]any) {
	return s.doJSON("POST", url, body)
}

// realPostSSE SSE POST（对齐 HTTPDispatchE2ESuite.postSSE，超时放宽真链 180s）。
func (s *TrajectoryEvolutionRealE2ESuite) realPostSSE(url string, body []byte) (int, []string) {
	req, err := http.NewRequestWithContext(s.Ctx, "POST", url, bytes.NewReader(body))
	s.Require().NoError(err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	client := &http.Client{Timeout: 180 * time.Second}
	resp, err := client.Do(req)
	s.Require().NoError(err)
	defer func() { _ = resp.Body.Close() }()
	var frames []string
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "event:") || strings.HasPrefix(line, "data:") {
			frames = append(frames, line)
		}
	}
	return resp.StatusCode, frames
}

// pickFreePort 取空闲端口。
func (s *TrajectoryEvolutionRealE2ESuite) pickFreePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}

// saveAndSetenv 环境变量备份式设置（suite 结束还原）。
func (s *TrajectoryEvolutionRealE2ESuite) saveAndSetenv(key, val string) {
	orig, had := os.LookupEnv(key)
	if had {
		s.envBackup = append(s.envBackup, [3]string{key, orig, "1"})
	} else {
		s.envBackup = append(s.envBackup, [3]string{key, "", "0"})
	}
	_ = os.Setenv(key, val)
}

// restoreEnv 还原环境变量。
func (s *TrajectoryEvolutionRealE2ESuite) restoreEnv() {
	for i := len(s.envBackup) - 1; i >= 0; i-- {
		entry := s.envBackup[i]
		if entry[2] == "1" {
			_ = os.Setenv(entry[0], entry[1])
		} else {
			_ = os.Unsetenv(entry[0])
		}
	}
}

// waitGatewayReady 探活 /api/v1/health。
func (s *TrajectoryEvolutionRealE2ESuite) waitGatewayReady() {
	for i := 0; i < 50; i++ {
		client := &http.Client{Timeout: 2 * time.Second}
		resp, err := client.Get(s.baseURL() + "/api/v1/health")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == 200 {
				return
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	s.T().Fatalf("网关 /api/v1/health 未就绪")
}
