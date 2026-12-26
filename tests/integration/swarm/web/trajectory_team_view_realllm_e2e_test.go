//go:build integration && llm

package web_test

import (
	"bufio"
	"bytes"
	"context"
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

	"github.com/gorilla/websocket"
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

// TrajectoryTeamViewRealE2ESuite 22.9 真链 e2e（LLM_API_KEY 真模型，ark coding
// 端点）：补齐 mock harness 留观的三件——
// ① 诊断生命周期闭环：真链完结步落 SQLite → POST run 202 → 终态
//
//	ENGINE_UNAVAILABLE（引擎桩 22.10 前契约）→ list → delete 204；
//
// ② 用量归属真证据：真链轮次后 usage.get 行带 24.14b 归属键
//
//	（agent_id/agent_path 非缺省形态）——成本时间线/泳道消费面契约；
//
// ③ D-8 真链：真链会话 command.compact（22.9 批修复的转发面）→ ok=true；
//
//	result=compressed 时断言 post_compact usage 帧落链（manual_context_operation）。
//
// 装配拷贝自 TrajectoryEvolutionRealE2ESuite 改真链 + trajectory_ui 开关前置。
// 运行方式: go test -tags="sqlite_fts5 test integration llm" ./tests/integration/swarm/web/ -run TestTrajectoryTeamViewRealE2ESuite
type TrajectoryTeamViewRealE2ESuite struct {
	isuite.BaseIntegrationSuite
	wsPort      int
	dataDir     string
	agentServer *server.AgentServer
	gwServer    *gateway.AppGatewayServer
	envBackup   [][3]string
	origWd      string
	wsConn      *websocket.Conn
	tracesDir   string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestTrajectoryTeamViewRealE2ESuite 套件入口。
func TestTrajectoryTeamViewRealE2ESuite(t *testing.T) {
	suite.Run(t, new(TrajectoryTeamViewRealE2ESuite))
}

// SetupSuite 装配进程内真实网关 + AgentServer（真链 model 配置 +
// trajectory_ui/diagnosis 开关前置，store runtime 随服务启动拉起）。
func (s *TrajectoryTeamViewRealE2ESuite) SetupSuite() {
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
		s.T().Skip("需要 LLM_API_KEY 环境变量，跳过 22.9 真链套件")
	}
	modelName := s.envOr("LLM_MODEL_NAME", "deepseek-v4.1-flash")
	apiBase := s.envOr("LLM_API_BASE", "https://ark.cn-beijing.volces.com/api/coding/v3")
	yaml := fmt.Sprintf(`workspace:
  path: %s
models:
  defaults:
    - model_id: real_e2e_model
      model_client_config:
        model_name: %s
        client_provider: OpenAI
        api_key: %s
        api_base: %s
        client_id: real_e2e_229
        verify_ssl: false
      is_default: true
trajectory_ui:
  enabled: true
  diagnosis_enabled: true
`, s.dataDir, modelName, apiKey, apiBase)
	s.Require().NoError(os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(yaml), 0o644))

	// 观测 acquire（file exporter；22.8/22.9 mock 套件同款前置）。
	// ⚠️ 22.9 真链实证：demand 路径首发会零记录（缺 exporter 时 demand 初始化
	// 失败，处理器与 sink 双缺）；plain 抢先则 demand 增补挂载。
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

	for attempt := 1; attempt <= 3; attempt++ {
		s.wsPort = s.pickFreePort()
		if attempt == 1 {
			s.saveAndSetenv("UAPCLAW_WEB_PORT", fmt.Sprintf("%d", s.wsPort))
		} else {
			_ = os.Setenv("UAPCLAW_WEB_PORT", fmt.Sprintf("%d", s.wsPort))
		}
		path.ResetCache()

		cfg, cfgErr := configLoad()
		s.Require().NoError(cfgErr)
		s.agentServer = server.NewAgentServer(cfg, tr)
		// 22.10a 真链排障实证：BaseIntegrationSuite 的 s.Ctx 带 5 分钟 deadline，
		// AgentServer 消费循环挂在它上——真链 reward/归因长跑（20-30 分钟）中途
		// deadline 退出 → sendCh 无人消费 → gateway 转发全部阻塞 → 诊断永久
		// running。server 生命周期对齐 Python（随 loop 存活，不绑测试 deadline）：
		// 换无 deadline ctx，TearDownSuite 的 Stop 显式关停。
		s.Ctx, s.Cancel = context.WithCancel(context.Background())
		s.Require().NoError(s.agentServer.Start(s.Ctx))
		gwServer, gwErr := gateway.NewAppGatewayServer(cfg, agentClient)
		s.Require().NoError(gwErr)
		if startErr := gwServer.Start(s.Ctx); startErr != nil {
			_ = s.agentServer.Stop()
			continue
		}
		s.gwServer = gwServer
		break
	}
	s.waitGatewayReady()
}

// TearDownSuite 关停服务并还原环境。
func (s *TrajectoryTeamViewRealE2ESuite) TearDownSuite() {
	if s.gwServer != nil {
		_ = s.gwServer.Stop()
	}
	if s.agentServer != nil {
		_ = s.agentServer.Stop()
	}
	s.restoreEnv()
	path.ResetCache()
	if s.origWd != "" {
		_ = os.Chdir(s.origWd)
	}
	s.BaseIntegrationSuite.TearDownSuite()
}

// TestA诊断生命周期真链 真链完结步 → run 202 → 终态（22.10 正式引擎）→
// list → delete 204（HTTP 代理面全走，22.9 修复后的解包语义）。
func (s *TrajectoryTeamViewRealE2ESuite) TestA诊断生命周期真链() {
	base := s.baseURL()
	sid := s.realChatSession("回复两个字：收到")

	// run：真链轮完结步落库后 full scope 非空 → 202；落库窗口内 Eventually 重试。
	var recordID string
	var lastRunStatus int
	var lastRunBody string
	s.Require().Eventually(func() bool {
		resp, err := http.Post(base+"/api/trajectory/sessions/"+sid+"/diagnoses",
			"application/json", strings.NewReader(`{"scope":{"kind":"full"},"locale":"zh"}`))
		if err != nil {
			return false
		}
		rawBody, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		lastRunStatus = resp.StatusCode
		lastRunBody = string(rawBody)
		if resp.StatusCode != 202 {
			s.T().Logf("run 尝试: status=%d body=%.300s", lastRunStatus, lastRunBody)
			return false
		}
		var payload map[string]any
		if jsonErr := json.NewDecoder(bytes.NewReader(rawBody)).Decode(&payload); jsonErr != nil {
			return false
		}
		id, _ := payload["diagnosis_id"].(string)
		if id == "" {
			id, _ = payload["id"].(string)
		}
		recordID = id
		return recordID != ""
	}, 60*time.Second, 2*time.Second, "真链完结步落库后 run 应 202 返回记录 id")
	s.T().Logf("run 最终态: status=%d body=%s", lastRunStatus, lastRunBody)

	// 终态：引擎桩 ENGINE_UNAVAILABLE → 记录 failed 终态（轮询 GET 代理面）。
	s.Require().Eventually(func() bool {
		resp, err := http.Get(base + "/api/trajectory/sessions/" + sid + "/diagnoses/" + recordID)
		if err != nil {
			return false
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != 200 {
			return false
		}
		var payload map[string]any
		if jsonErr := json.NewDecoder(resp.Body).Decode(&payload); jsonErr != nil {
			return false
		}
		status, _ := payload["status"].(string)
		if status == "" {
			if inner, ok := payload["record"].(map[string]any); ok {
				status, _ = inner["status"].(string)
			}
		}
		return status == "failed" || status == "completed"
	}, 180*time.Second, 2*time.Second, "诊断记录应达终态（22.10 正式引擎：rule 模式完结或引擎错误闭集失败）")

	// 终态错误闭集：22.10 正式引擎后桩码消失；failed 时错误码须在闭集内
	// （EMPTY_SCOPE=span 未收敛瞬态 / MODEL_*=模型侧 / TASK_INCOMPLETE 等）。
	resp, err := http.Get(base + "/api/trajectory/sessions/" + sid + "/diagnoses/" + recordID)
	s.Require().NoError(err)
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	s.Require().Equal(200, resp.StatusCode)
	var finalPayload map[string]any
	s.Require().NoError(json.Unmarshal(raw, &finalPayload))
	finalStatus, _ := finalPayload["status"].(string)
	if finalStatus == "failed" {
		errObj, _ := finalPayload["error"].(map[string]any)
		s.Require().NotNil(errObj, "failed 记录应带 error: %s", string(raw))
		code, _ := errObj["code"].(string)
		allowed := map[string]bool{
			"EMPTY_SCOPE": true, "MODEL_UNAVAILABLE": true, "MODEL_OUTPUT_INVALID": true,
			"MODEL_CALL_FAILED": true, "TASK_INCOMPLETE": true, "MULTIPLE_UNRELATED_TASKS": true,
		}
		s.Require().True(allowed[code], "failed 错误码应属闭集，实际=%s 原始=%s", code, string(raw))
	}

	// list：恰一条（新→旧）。
	listResp, listErr := http.Get(base + "/api/trajectory/sessions/" + sid + "/diagnoses")
	s.Require().NoError(listErr)
	listRaw, _ := io.ReadAll(listResp.Body)
	_ = listResp.Body.Close()
	s.Require().Equal(200, listResp.StatusCode, "list 代理应 200（解包修复实证）: %s", string(listRaw))
	s.Require().True(strings.Contains(string(listRaw), recordID), "list 应含刚建的记录")

	// delete → 204 → list 空。
	delReq, delErr := http.NewRequest(http.MethodDelete,
		base+"/api/trajectory/sessions/"+sid+"/diagnoses/"+recordID, nil)
	s.Require().NoError(delErr)
	delResp, delRespErr := (&http.Client{Timeout: 30 * time.Second}).Do(delReq)
	s.Require().NoError(delRespErr)
	_, _ = io.Copy(io.Discard, delResp.Body)
	_ = delResp.Body.Close()
	s.Require().Equal(204, delResp.StatusCode, "delete 应 204")

	listResp2, _ := http.Get(base + "/api/trajectory/sessions/" + sid + "/diagnoses")
	listRaw2, _ := io.ReadAll(listResp2.Body)
	_ = listResp2.Body.Close()
	s.Require().NotContains(string(listRaw2), recordID, "delete 后 list 应不含该记录")
}

// TestB_真链用量归属与D8 真链轮次 → usage.get 归属键形态（24.14b 字段面）
// → command.compact（转发面修复实证）→ compressed 时 post_compact 帧落链。
func (s *TrajectoryTeamViewRealE2ESuite) TestB_真链用量归属与D8() {
	sid := s.realChatSession("用一句话介绍你自己")

	// usage.get：成本时间线消费面。行契约对齐 Python _cumulative_request_usage
	// （reader.go cumulativeRequestUsage）：trace_id/inference_id/subject_id/
	// start_time_unix_nano/usage/cumulative_usage。token 值取自 llm span 的
	// gen_ai.usage.* 属性——Model.stream 自然耗尽触发 LLM_STREAM_COMPLETED
	// （D-22.9-10 修复：缺失发射点已补，finalize 正常执行）后 token 应非空。
	var usageRow map[string]any
	s.Require().Eventually(func() bool {
		frame := s.callTrajectory("trajectory.usage.get", map[string]any{"session_id": sid})
		if !frame.OK {
			return false
		}
		result, _ := frame.Payload["result"].(map[string]any)
		if result == nil {
			return false
		}
		items, _ := result["items"].([]any)
		for _, row := range items {
			m, _ := row.(map[string]any)
			if m == nil {
				continue
			}
			inferenceID, _ := m["inference_id"].(string)
			if inferenceID == "" {
				continue
			}
			usageMap, _ := m["usage"].(map[string]any)
			if len(usageMap) == 0 {
				continue
			}
			usageRow = m
			return true
		}
		return false
	}, 90*time.Second, 2*time.Second, "usage.get 应含带 token 计数的请求用量行（LLM_STREAM_COMPLETED 收尾）")
	if usageRow != nil {
		raw, _ := json.Marshal(usageRow)
		s.T().Logf("usage 行: %s", string(raw))
		for _, key := range []string{"trace_id", "inference_id", "subject_id", "usage", "cumulative_usage"} {
			s.Require().Contains(usageRow, key, "usage 行应含成本时间线消费键 %s", key)
		}
	}

	// command.compact：22.9 修复的 WS 转发面（ForwardReqMethods 补齐实证）。
	frame := s.callTrajectory("command.compact", map[string]any{"session_id": sid})
	s.Require().True(frame.OK, "command.compact 应成功: err=%q code=%q payload=%+v",
		frame.Error, frame.Code, frame.Payload)
	result, _ := frame.Payload["result"].(string)
	s.T().Logf("compact result=%s", result)
	if result != "compressed" {
		s.T().Skipf("compact 未产生压缩（result=%s）：harness 配置无匹配压缩处理器，"+
			"post_compact 帧断言以 unit 层为准（react_usage_post_compact_test.go 归属齐套已盖）", result)
	}

	// compressed → post_compact context.usage 帧落链（D-8 实证：
	// manual_context_operation + 归属）。
	s.Require().Eventually(func() bool {
		frame := s.callTrajectory("trajectory.stream_frames.get",
			map[string]any{"session_id": sid, "after_seq": 0})
		if !frame.OK {
			return false
		}
		result, _ := frame.Payload["result"].(map[string]any)
		if result == nil {
			return false
		}
		raw, _ := json.Marshal(result)
		rawStr := string(raw)
		return strings.Contains(rawStr, "manual_context_operation") &&
			strings.Contains(rawStr, "context_usage")
	}, 60*time.Second, 2*time.Second, "压缩后应出现 post_compact usage 帧")
}

// ──────────────────────────── 非导出函数（真链套件 helper 拷贝惯例） ────────────────────────────

// baseURL 网关 HTTP 基址。
func (s *TrajectoryTeamViewRealE2ESuite) baseURL() string {
	return fmt.Sprintf("http://127.0.0.1:%d", s.wsPort)
}

// envOr 环境变量缺省读取。
func (s *TrajectoryTeamViewRealE2ESuite) envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// pickFreePort 取空闲端口。
func (s *TrajectoryTeamViewRealE2ESuite) pickFreePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}

// saveAndSetenv 环境变量备份式设置（suite 结束还原）。
func (s *TrajectoryTeamViewRealE2ESuite) saveAndSetenv(key, val string) {
	orig, had := os.LookupEnv(key)
	if had {
		s.envBackup = append(s.envBackup, [3]string{key, orig, "1"})
	} else {
		s.envBackup = append(s.envBackup, [3]string{key, "", "0"})
	}
	_ = os.Setenv(key, val)
}

// restoreEnv 还原环境变量。
func (s *TrajectoryTeamViewRealE2ESuite) restoreEnv() {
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
func (s *TrajectoryTeamViewRealE2ESuite) waitGatewayReady() {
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

// realChatSession 建会话并真链 SSE 一轮。
func (s *TrajectoryTeamViewRealE2ESuite) realChatSession(query string) string {
	base := s.baseURL()
	status, body := s.postJSON(base+"/api/v1/sessions", []byte("{}"))
	s.Require().Equal(201, status)
	sid, _ := body["data"].(map[string]any)["session_id"].(string)
	s.Require().NotEmpty(sid)
	sseStatus, frames := s.realPostSSE(base+"/api/v1/chat/completions", []byte(
		fmt.Sprintf(`{"session_id":%q,"query":%q,"mode":"agent","enable_streaming":true}`, sid, query)))
	s.Require().Equal(200, sseStatus)
	s.Require().NotEmpty(frames)
	return sid
}

// postJSON POST 包装。
func (s *TrajectoryTeamViewRealE2ESuite) postJSON(url string, body []byte) (int, map[string]any) {
	req, err := http.NewRequestWithContext(s.Ctx, "POST", url, bytes.NewReader(body))
	s.Require().NoError(err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Request-Id", fmt.Sprintf("itest-229-%d", time.Now().UnixNano()))
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	s.Require().NoError(err)
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

// realPostSSE SSE POST（真链超时放宽 180s）。
func (s *TrajectoryTeamViewRealE2ESuite) realPostSSE(url string, body []byte) (int, []string) {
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

// callTrajectory WS 一元 RPC（trajectory.*/diagnosis.*/command.* 转发面共用）。
func (s *TrajectoryTeamViewRealE2ESuite) callTrajectory(method string, params map[string]any) *wsFrame {
	s.T().Helper()
	if s.wsConn == nil {
		conn, _, err := websocket.DefaultDialer.Dial(
			fmt.Sprintf("ws://127.0.0.1:%d/ws", s.wsPort), nil)
		s.Require().NoError(err, "WS 拨号失败")
		s.wsConn = conn
	}
	req := map[string]any{"type": "req", "id": fmt.Sprintf("tv-real-%d", time.Now().UnixNano()),
		"method": method, "params": params}
	payload, err := json.Marshal(req)
	s.Require().NoError(err)
	s.Require().NoError(s.wsConn.SetWriteDeadline(time.Now().Add(10 * time.Second)))
	s.Require().NoError(s.wsConn.WriteMessage(websocket.TextMessage, payload))
	_ = s.wsConn.SetReadDeadline(time.Now().Add(60 * time.Second))
	for {
		_, raw, err := s.wsConn.ReadMessage()
		if err != nil {
			s.FailNow("WS 读帧失败: %v", err)
		}
		var envelope map[string]any
		_ = json.Unmarshal(raw, &envelope)
		if t, _ := envelope["type"].(string); t != "res" && t != "response" && t != "" {
			continue
		}
		if envelope["id"] != req["id"] {
			continue
		}
		frame := &wsFrame{}
		_ = json.Unmarshal(raw, frame)
		return frame
	}
}

// ──────────────────────────── 22.10 真链引擎套件（T17） ────────────────────────────

// DiagnosisAttributionRealE2ESuite 22.10 真链 e2e（T17，用户裁决）：真实拉起
// uapclaw 整进程（真实网关+AgentServer+ark 真模型），诊断 run 以 rule 降级
// 模式跑完整三阶段——task_parse 真解析、keyword rule 信号、attribution agent
// 真调字段窗口工具并提交摘要。JEV 真链依赖本地 kev 部署（D-22.10-3），
// 未部署时本套件即 rule 模式主路径；Reward 引擎桩失败走降级（D-22.10-10）。
type DiagnosisAttributionRealE2ESuite struct {
	TrajectoryTeamViewRealE2ESuite
}

// TestDiagnosisAttributionRealE2ESuite 套件入口。
func TestDiagnosisAttributionRealE2ESuite(t *testing.T) {
	suite.Run(t, new(DiagnosisAttributionRealE2ESuite))
}

// TestA真链引擎全链_rule模式 真模型聊天 → subjects 收敛（含 llm span 落链，
// 22.9 真链已实证）→ diagnosis run → 记录 completed + 摘要非占位 +
// run_meta.keyword.mode=rule。
func (s *DiagnosisAttributionRealE2ESuite) TestA真链引擎全链_rule模式() {
	if os.Getenv("LLM_API_KEY") == "" {
		s.T().Skip("需要 LLM_API_KEY 环境变量，跳过 22.10 真链套件")
	}
	base := s.baseURL()
	sid := s.realChatSession("用一句话介绍一下你自己，不要调用任何工具。")

	// subjects 收敛（真链 llm/tool span 落链批窗口）。
	s.Require().Eventually(func() bool {
		frame := s.callTrajectory("trajectory.subjects.list",
			map[string]any{"session_id": sid, "after_revision": 0})
		if !frame.OK {
			return false
		}
		result, _ := frame.Payload["result"].(map[string]any)
		if result == nil {
			return false
		}
		items, _ := result["items"].([]any)
		return len(items) > 0
	}, 60*time.Second, 1*time.Second, "subjects.list 应收敛非空")

	// run：full scope 启动；202 但 excluded_running 非空时等 span 收敛重试。
	var diagnosisID string
	for attempt := 0; attempt < 30 && diagnosisID == ""; attempt++ {
		runResp, err := http.Post(base+"/api/trajectory/sessions/"+sid+"/diagnoses",
			"application/json", strings.NewReader(`{"scope":{"kind":"full"},"locale":"zh"}`))
		s.Require().NoError(err)
		raw, _ := io.ReadAll(runResp.Body)
		_ = runResp.Body.Close()
		var payload map[string]any
		s.Require().NoError(json.Unmarshal(raw, &payload))
		if runResp.StatusCode == 202 {
			if input, _ := payload["input"].(map[string]any); input != nil {
				if excluded, _ := input["excluded_running"].([]any); len(excluded) > 0 {
					cancelResp, cancelErr := http.Post(
						base+"/api/trajectory/sessions/"+sid+"/diagnoses/"+payload["diagnosis_id"].(string)+"/cancel",
						"application/json", nil)
					s.Require().NoError(cancelErr)
					_ = cancelResp.Body.Close()
					time.Sleep(2 * time.Second)
					continue
				}
			}
			diagnosisID, _ = payload["diagnosis_id"].(string)
			break
		}
		code, _ := payload["code"].(string)
		s.Require().True(code == "EMPTY_SCOPE" || code == "DIAGNOSIS_ALREADY_RUNNING",
			"run 非预期失败（attempt %d）", attempt)
		time.Sleep(2 * time.Second)
	}
	s.Require().NotEmpty(diagnosisID, "run 应最终 202 启动")

	// 终态收敛（真模型 task_parse+attribution 可达分钟级）。
	var record map[string]any
	for attempt := 0; attempt < 150; attempt++ {
		frame := s.callTrajectory("diagnosis.get", map[string]any{
			"session_id": sid, "diagnosis_id": diagnosisID})
		if frame.OK {
			result, _ := frame.Payload["result"].(map[string]any)
			if result == nil {
				result = frame.Payload
			}
			state, _ := result["status"].(string)
			if state == "completed" || state == "failed" {
				record = result
				break
			}
			if attempt%15 == 0 {
				s.T().Logf("诊断运行中（attempt %d）status=%s", attempt, state)
			}
		}
		time.Sleep(2 * time.Second)
	}
	s.Require().NotNil(record, "诊断记录应到终态")
	s.Require().Equal("completed", record["status"], "真链 rule 模式应正常完结，记录=%v", record)

	// 摘要：attribution/摘要 agent 真实产出（非占位兜底文案）。
	summary, _ := record["trajectory_summary"].(string)
	s.Require().NotEmpty(summary, "轨迹摘要应非空")
	s.Require().NotContains(summary, "未能生成轨迹摘要", "摘要应为引擎产出而非兜底")

	// run_meta：keyword 腿 rule 模式（无 JEV）。
	if runMeta, ok := record["run_meta"].(map[string]any); ok {
		if keyword, ok := runMeta["keyword"].(map[string]any); ok {
			mode, _ := keyword["mode"].(string)
			s.Require().Equal("rule", mode, "无 JEV 时 keyword 腿应为 rule 模式")
		}
	}

	// list 可见。
	list := s.callTrajectory("diagnosis.list", map[string]any{"session_id": sid})
	s.Require().True(list.OK, "diagnosis.list 应成功")
}
