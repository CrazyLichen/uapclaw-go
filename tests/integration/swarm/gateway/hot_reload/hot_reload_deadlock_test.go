//go:build integration

package hot_reload_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/suite"
	"github.com/uapclaw/uapclaw-go/internal/common/config"
	model_clients "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/channel_manager/web"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/routing"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime"
	"github.com/uapclaw/uapclaw-go/internal/swarm/transport"
	"github.com/uapclaw/uapclaw-go/tests/integration/mockllm"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
	"github.com/uapclaw/uapclaw-go/tests/integration/testhelpers"
)

// ──────────────────────────── 结构体 ────────────────────────────

// HotReloadDeadlockSuite 验证「配置热重载 → 会话适配器懒重载」全链路不挂死。
//
// 背景（2026-12-19 死锁修复回归防线）：hotReconfigure 持 configMu 写锁期间，
// 尾部 refreshSubagentToolDescriptions 同步回调 SubagentRail.RefreshAvailableAgents
// → DeepAgent.DeepConfig()；修复前该访问器取 configMu.RLock，构成同 goroutine
// 持写锁再取读锁的自死锁——生产表现为 chat.send 之后进程假死（见
// 2026-12-18 测试日志：09:57:31 hot-reload 后全程静默直至重启）。
//
// 复现要素（缺一不可，均对齐生产日志）：
//  1. config.yaml 启用 subagents.general_agent → 子代理规格非空
//     → SubagentRail 注册 task_tool（r.tools 非空才走到 DeepConfig()）
//  2. 先跑一轮建出会话 child（首次走 initialConfigure，不死锁）
//  3. config.save_all → ReloadAgentsConfig → child 标 stale
//  4. 同会话再发 chat.send → 懒重载 → hotReconfigure → 死锁点
//
// 观察手段与 HotReloadSuite 相同：模型客户端工厂按模型名打标记录调用，
// 挂死用「轮次超时」判据，跟随性用「实际使用的模型」判据。
type HotReloadDeadlockSuite struct {
	isuite.BaseIntegrationSuite
	// env 每测试隔离的集成环境（数据目录 / MockLLM provider / env 备份）
	env *testhelpers.AdapterTestEnv
	// log 模型调用记录（跨多个 client 实例共享）
	log *callLog
	// srv 服务面（AgentServer + AgentClient，27.4 转发架构装配）
	srv *server.AgentServer
	ac  *routing.AgentClient
	// wsURL web WS 入站地址（newServe 注册一次，保存用例每次新建连接）
	wsURL string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestHotReloadDeadlockSuite 启动热重载死锁回归套件。
func TestHotReloadDeadlockSuite(t *testing.T) {
	suite.Run(t, new(HotReloadDeadlockSuite))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// SetupTest 每个测试前构建隔离环境，并把 "OpenAI" provider 替换成录制工厂。
// 本包为独立测试包，覆盖注册项不影响其它测试包；用例结束注销。
func (s *HotReloadDeadlockSuite) SetupTest() {
	s.log = &callLog{}
	s.env = testhelpers.NewAdapterTestEnv(s.T(), s.MockLLM, "mock_hot_reload_deadlock")

	registry := model_clients.GetClientRegistry()
	_ = registry.Unregister("OpenAI", "llm")
	registry.Register("OpenAI", "llm", s.factory())
	s.T().Cleanup(func() { _ = registry.Unregister("OpenAI", "llm") })
}

// factory 返回按模型名打标的客户端工厂。
func (s *HotReloadDeadlockSuite) factory() model_clients.ClientFactory {
	return func(modelConfig *llmschema.ModelRequestConfig, _ *llmschema.ModelClientConfig) (model_clients.BaseModelClient, error) {
		modelName := ""
		if modelConfig != nil {
			modelName = modelConfig.ModelName
		}
		return &recordingClient{
			MockModelClient: mockllm.NewMockModelClient(),
			model:           modelName,
			log:             s.log,
		}, nil
	}
}

// TestLazyReload_热重载后新轮次不挂死且跟随新模型 完整复刻 2026-12-18 生产卡死
// 链路：建会话 → 界面保存 → 同会话再发消息触发懒重载。修复前该轮次在
// hotReconfigure 内永久挂死（进程假死，后续 interrupt/heartbeat 全部堆积）；
// 修复后必须完成且主循环跟随新默认模型。
func (s *HotReloadDeadlockSuite) TestLazyReload_热重载后新轮次不挂死且跟随新模型() {
	s.writeConfigWithSubagents("model-a", 800, 200, 800, 200)
	d := s.newServe()

	s.runTurnWithDeadline(d, "sess_dl_main", "req-dl-1", "你好", 30*time.Second)
	s.Require().Equal([]string{"model-a"}, s.log.modelsUsed("stream"),
		"首轮应使用默认模型 model-a，实际: %v", s.log.modelsUsed("stream"))

	// 界面保存：model-b 排首位 → 根 adapter 重载级联 → child 标 stale
	s.log.reset()
	s.uiSaveConfig([]map[string]any{
		modelEntry(1, "model-b", true, 800, 200),
		modelEntry(0, "model-a", false, 800, 200),
	})

	// 第二轮：懒重载触发点。修复前此处挂死（30s 超时判据）；修复后必须完成
	// 且跟随新模型（懒重载真正生效的功能性证明）。
	s.runTurnWithDeadline(d, "sess_dl_main", "req-dl-2", "再说一句", 30*time.Second)
	s.Require().Equal([]string{"model-b"}, s.log.modelsUsed("stream"),
		"懒重载后主循环应使用新默认模型 model-b，实际: %v", s.log.modelsUsed("stream"))

	// 二次保存+对话：验证连续两轮 config.save_all 不挂死（2026-12-19 排查中
	// 发现的第二处阻塞面，与死锁同属热重载链路回归防线）。
	s.log.reset()
	s.uiSaveConfig([]map[string]any{
		modelEntry(1, "model-a", true, 800, 200),
		modelEntry(0, "model-b", false, 800, 200),
	})
	// 二次保存后必须完整跟随：模型切回 model-a（2026-12-19 排查中曾发现
	// 第二次保存不跟随的缺陷，修复后此断言守住回归）。
	s.runTurnWithDeadline(d, "sess_dl_main", "req-dl-3", "第三句", 30*time.Second)
	s.Require().Equal([]string{"model-a"}, s.log.modelsUsed("stream"),
		"二次保存后主循环应切回 model-a，实际: %v", s.log.modelsUsed("stream"))
}

// TestLazyReload_连续多轮热重载稳定性 连续保存+对话三循环：热重载是高频路径，
// 每一轮都必须在期限内完成且模型跟随，防止回归以「偶发」面目复活。
func (s *HotReloadDeadlockSuite) TestLazyReload_连续多轮热重载稳定性() {
	s.writeConfigWithSubagents("model-a", 800, 200, 800, 200)
	d := s.newServe()

	// 预热：建出 child
	s.runTurnWithDeadline(d, "sess_dl_loop", "req-dl-warmup", "预热", 30*time.Second)

	expect := []string{"model-b", "model-a", "model-b"}
	for i, want := range expect {
		// 交替换默认模型，每轮保存后立即对话
		entries := []map[string]any{
			modelEntry(0, "model-a", want == "model-a", 800, 200),
			modelEntry(1, "model-b", want == "model-b", 800, 200),
		}
		if want == "model-b" {
			entries = []map[string]any{
				modelEntry(1, "model-b", true, 800, 200),
				modelEntry(0, "model-a", false, 800, 200),
			}
		}
		s.log.reset()
		s.uiSaveConfig(entries)
		s.runTurnWithDeadline(d, "sess_dl_loop", fmt.Sprintf("req-dl-loop-%d", i), "继续", 30*time.Second)
		s.Require().Equal([]string{want}, s.log.modelsUsed("stream"),
			"第 %d 轮保存后主循环应使用 %s，实际: %v", i+1, want, s.log.modelsUsed("stream"))
	}
}

// writeConfigWithSubagents 写入含两个模型条目 + 启用 general_agent 子代理的 config.yaml。
// subagents.general_agent.enabled=true 使 DeepAgentConfig.Subagents 非空，
// SubagentRail.Init 注册 task_tool——这是死锁链的必要成分（r.tools 为空时
// RefreshAvailableAgents 提前返回，触不到 DeepConfig()）。
func (s *HotReloadDeadlockSuite) writeConfigWithSubagents(defaultModel string, aInput, aOutput, bInput, bOutput int) {
	s.T().Helper()

	yaml := fmt.Sprintf(`logging:
  level: DEBUG
  console_level: DEBUG

models:
  defaults:
    - model_client_config:
        model_name: model-a
        client_provider: OpenAI
        api_key: mock-api-key
        api_base: http://127.0.0.1:1
        max_input_tokens: %d
        max_output_tokens: %d
      model_config_obj:
        context_window: %d
      is_default: %t
    - model_client_config:
        model_name: model-b
        client_provider: OpenAI
        api_key: mock-api-key
        api_base: http://127.0.0.1:1
        max_input_tokens: %d
        max_output_tokens: %d
      model_config_obj:
        context_window: %d
      is_default: %t

react:
  agent_name: main_agent
  context_engine_config:
    enabled: true
    compression_trigger_ratio: 0.85
    compression_target_ratio: 0.55
  subagents:
    general_agent:
      enabled: true

`, aInput, aOutput, aInput, defaultModel == "model-a", bInput, bOutput, bInput, defaultModel == "model-b")

	s.Require().NoError(os.WriteFile(
		filepath.Join(s.env.DataDir, "config", "config.yaml"), []byte(yaml), 0o644))
}

// newServe 装配真实服务面（与 HotReloadSuite.newServe 同构）：AgentServer
// （agentManager 持测试自建根 adapter）+ AgentClient；config.save_all 经
// web WS → Gateway 代理 → 服务侧 ApplyConfigSet + ReloadAgentsConfig
// → 根 adapter 级联会话 child 标 stale。
func (s *HotReloadDeadlockSuite) newServe() *adapter.DeepAdapter {
	s.T().Helper()

	d := adapter.NewDeepAdapter()
	s.Require().NoError(d.CreateInstance(s.Ctx, map[string]any{}, "agent.work.plan", "", nil))

	swarm := runtime.NewUapClaw()
	swarm.SetAdapterForTest(d)

	tr := transport.NewChannelTransport()
	cfg, err := config.New("")
	s.Require().NoError(err)
	s.srv = server.NewAgentServer(cfg, tr)
	factory := func(_ map[string]any, _, _ string, _ map[string]any) (*runtime.UapClawSwarm, error) {
		return swarm, nil
	}
	s.srv.SetAgentFactoryForTest(factory)
	s.srv.AgentManager().SetAgentFactory(factory)
	// 预注册：测试直接驱动根 adapter，reload fan-out 遍历 agents 表，
	// 须把 swarm 预注册进 web channel 才能被级联标 stale。
	s.srv.AgentManager().PreSetAgent("web", "main_agent", swarm, "agent.work.plan", "", "")
	s.Require().NoError(s.srv.Start(s.Ctx))

	s.ac = routing.NewAgentClient(tr)
	s.Require().NoError(s.ac.Connect(s.Ctx), "AgentClient 应收到 connection.ack")

	// web WS 面只注册一次：RegisterWebHandlers 重复绑定同一 AgentClient 会
	// 与首轮注册冲突，导致后续保存请求无回包（i/o timeout）。
	wc := web.RegisterWebHandlers(&web.WebHandlersBindParams{
		AgentClient: s.ac,
	})
	s.Require().NoError(wc.Start(s.Ctx))
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", wc.HandleWebSocket)
	httpSrv := httptest.NewServer(mux)
	s.wsURL = "ws" + strings.TrimPrefix(httpSrv.URL, "http") + "/ws"

	s.T().Cleanup(func() {
		httpSrv.Close()
		_ = wc.Stop(s.Ctx)
		s.ac.Disconnect()
		_ = s.srv.Stop()
		_ = d.Cleanup()
	})
	return d
}

// runTurn 跑一轮对话（流式入口）并等待结束；错误经返回值交给主测试 goroutine 断言，
// 避免 Require 在非测试 goroutine 内 FailNow。
func (s *HotReloadDeadlockSuite) runTurn(d *adapter.DeepAdapter, sessionID, requestID, query string) error {
	params, err := json.Marshal(map[string]any{"mode": "agent.work.plan"})
	if err != nil {
		return err
	}
	sid := sessionID
	req := &schema.AgentRequest{
		RequestID: requestID,
		ChannelID: "web",
		SessionID: &sid,
		Params:    params,
		IsStream:  true,
	}
	chunkCh, streamErr := d.ProcessMessageStreamImpl(s.Ctx, req, map[string]any{"query": query})
	if streamErr != nil {
		return streamErr
	}
	for range chunkCh {
		// 跑完整链路；事件内容不在本用例关注范围
	}
	return nil
}

// runTurnWithDeadline 带期限执行一轮：超时即判定热重载链路挂死。
// 修复前 TestLazyReload_热重载后新轮次不挂死且跟随新模型 会在此超时；
// 期限只作为挂死哨兵，正常链路秒级完成。
func (s *HotReloadDeadlockSuite) runTurnWithDeadline(d *adapter.DeepAdapter, sessionID, requestID, query string, timeout time.Duration) {
	s.T().Helper()

	type turnResult struct{ err error }
	done := make(chan turnResult, 1)
	go func() {
		done <- turnResult{err: s.runTurn(d, sessionID, requestID, query)}
	}()
	select {
	case result := <-done:
		s.Require().NoError(result.err, "轮次应正常完成")
	case <-time.After(timeout):
		// 挂死哨兵：转储全 goroutine 栈帮助定位阻塞点（保留在最终版本，
		// 未来若再次挂死可直接读栈定位）。
		_ = pprof.Lookup("goroutine").WriteTo(os.Stderr, 2)
		s.T().Fatalf("轮次超过 %s 未完成：配置热重载（懒重载）链路疑似挂死，"+
			"对应生产 2026-12-18 chat.send 后进程假死事故", timeout)
	}
}

// uiSaveConfig 走 web 的 config.save_all 保存模型条目（真实 WS 入站链路），
// 触发 AgentServer 侧 ApplyConfigSet + ReloadAgentsConfig。
func (s *HotReloadDeadlockSuite) uiSaveConfig(models []map[string]any) {
	s.T().Helper()

	conn, _, err := websocket.DefaultDialer.Dial(s.wsURL, nil)
	s.Require().NoError(err)
	defer func() { _ = conn.Close() }()

	req := map[string]any{
		"type":   "req",
		"id":     fmt.Sprintf("hot-reload-deadlock-save-%d", time.Now().UnixNano()),
		"method": "config.save_all",
		"params": map[string]any{
			"config": map[string]any{},
			"models": toAnyList(models),
		},
	}
	reqData, err := json.Marshal(req)
	s.Require().NoError(err)
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, reqData))

	s.Require().NoError(conn.SetReadDeadline(time.Now().Add(60 * time.Second)))
	// 循环读帧：先到的非 res 帧（事件推送）跳过，直到拿到本请求的 res 回包
	for {
		_, respData, err := conn.ReadMessage()
		if err != nil {
			// 保存无回包：转储全 goroutine 栈定位服务面阻塞点
			_ = pprof.Lookup("goroutine").WriteTo(os.Stderr, 2)
			s.Require().NoError(err)
		}
		var frame map[string]any
		s.Require().NoError(json.Unmarshal(respData, &frame))
		if frame["type"] != "res" {
			s.T().Logf("[DL-DBG] 保存前先到非 res 帧: id=%v", frame["id"])
			s.Require().NoError(conn.SetReadDeadline(time.Now().Add(10*time.Second)),
				"刷新读期限失败")
			continue
		}
		s.Require().Equal(true, frame["ok"], "config.save_all 应成功，实际回包: %+v", frame)
		break
	}
}
