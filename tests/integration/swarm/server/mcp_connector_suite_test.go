//go:build integration

// 自定义 MCP 连接器全链集成测试（2026-12-12 批）：
// mcp.* RPC 面 → runtime/mcp 注册表/探活 → get_mcp_servers 合并段 →
// adapter 按名注册（真实 stdio 连接）。
//
// 真实 server：testhelpers/fake_stdio_mcp.py（协议边界替身；uapclawmcpserver
// 需 team join 环境不适合连接器链，DeepAgent 全链已由 swarm/mcpagent 套件覆盖）。
//
// 跨子系统（规则 7）：swarm/server（AgentServer mcp.* 分派 + live 联动钩子）+
// swarm/server/runtime/mcp（registry/state/credential 落盘）+
// swarm/common（get_mcp_servers 合并段，D-15.16-e7）+
// swarm/server/adapter（DeepAdapter.RegisterMcpByName）+
// openuapclaw/core/foundation/tool/mcp（探活/真实 stdio 连接）+
// openuapclaw/core/runner/resources_manager（真连接注册）。
package server_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	mcptypes "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool/mcp/types"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/resources_manager"
	mcpconfig "github.com/uapclaw/uapclaw-go/internal/swarm/common"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	adapterpkg "github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/mcp"
	"github.com/uapclaw/uapclaw-go/tests/integration/mockllm"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
	"github.com/uapclaw/uapclaw-go/tests/integration/testhelpers"
)

// ──────────────────────────── 结构体 ────────────────────────────

// McpConnectorSuite 自定义 MCP 连接器端到端套件。
type McpConnectorSuite struct {
	isuite.BaseIntegrationSuite
	env       *testhelpers.ServerEnv
	serverBin string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TestMcpConnectorSuite 套件入口（审计硬要求：suite.Run 字面调用）。
func TestMcpConnectorSuite(t *testing.T) {
	suite.Run(t, new(McpConnectorSuite))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// SetupSuite 准备假 stdio MCP server（协议边界替身；uapclawmcpserver 需
// team join 环境不适合连接器链，见 testhelpers/fake_stdio_mcp.py）。
func (s *McpConnectorSuite) SetupSuite() {
	dir := s.T().TempDir()
	script := filepath.Join(dir, "fake_stdio_mcp.py")
	raw, err := os.ReadFile(filepath.Join("..", "..", "testhelpers", "fake_stdio_mcp.py"))
	s.Require().NoError(err)
	s.Require().NoError(os.WriteFile(script, raw, 0o755))
	s.serverBin = "python3 " + script
}

// SetupTest 隔离数据目录 + 启动进程内 AgentServer（GoalDispatchSuite 同款）。
func (s *McpConnectorSuite) SetupTest() {
	s.T().Setenv(pathutil.EnvDataDir, s.T().TempDir())
	pathutil.ResetCache()
	cfg, err := config.New("")
	s.Require().NoError(err)
	s.env = testhelpers.NewServerEnv(s.T(), cfg, nil)
}

// TearDownTest 还原路径缓存，避免污染后续用例。
func (s *McpConnectorSuite) TearDownTest() {
	pathutil.ResetCache()
}

// dispatch 走 ServerEnv E2A 信封投递 mcp.* 请求，返回 payload（断言 ok）。
func (s *McpConnectorSuite) dispatch(method string, params map[string]any) (bool, map[string]any) {
	reqID := s.env.Send(method, params, "", false)
	resp := s.env.AwaitUnary(reqID)
	s.Require().NotNil(resp, "%s 应有响应", method)
	return resp.OK, resp.Payload
}

// TestRegisterConnectListRegisterAdapterDisconnectDelete 全链：
// 注册→连接→列表→合并段→按名注册→断联→删除。
func (s *McpConnectorSuite) TestRegisterConnectListRegisterAdapterDisconnectDelete() {
	name := "itest-mcp"

	// 1. 注册（stdio 命令指向真二进制）
	ok, payload := s.dispatch("mcp.register_custom", map[string]any{
		"name": name, "transport": "stdio", "command": s.serverBin,
	})
	s.Require().True(ok, "注册应成功: %v", payload)
	s.Require().Equal("registered", payload["type"])

	// 2. 连接（探活起真实 stdio 客户端连 uapclawmcpserver）
	ok, payload = s.dispatch("mcp.connect", map[string]any{"name": name})
	s.Require().True(ok, "连接应成功: %v", payload)
	s.Require().Equal("connected", payload["type"])
	s.Require().Equal("connected", mcp.GetMcpRecord(name)["state"])

	// 3. 列表（local 可见、connected 徽标；builtin 恒空 b-inst-1）
	ok, payload = s.dispatch("mcp.list", map[string]any{"filter": "local"})
	s.Require().True(ok)
	items, _ := payload["items"].([]any)
	found := false
	for _, rawItem := range items {
		item, _ := rawItem.(map[string]any)
		if item["name"] == name {
			found = true
			s.Require().Equal("connected", item["connection_state"])
			s.Require().Equal("customize", item["source"])
		}
	}
	s.Require().True(found, "local 列表应含 %s: %v", name, items)
	_, payload = s.dispatch("mcp.list", map[string]any{"filter": "builtin"})
	s.Require().Empty(payload["items"], "b-inst-1：无预置包目录，builtin 恒空")

	// 4. 合并段（D-15.16-e7）：state.json connected 记录进 get_mcp_servers
	all := mcpconfig.GetMCPServers()
	s.T().Logf("merged servers: %v", all)
	entry := mcpconfig.GetMCPServerConfig(name)
	s.Require().NotNil(entry, "合并列表应含已连接自定义 MCP")
	s.Require().Equal("stdio", entry["transport"])

	// 5. adapter 按名注册（传播到 live 会话子适配器；子适配器替身内走
	//    ResourceMgr.AddMcpServer 真实 stdio 连接——mcpagent 套件已覆盖
	//    DeepAgent 侧全链，这里验证 reconcile 传播 + 真连接两层）
	adapter := adapterpkg.NewDeepAdapter()
	live := newLiveFakeChild(s.T(), name)
	adapter.SetSessionChildForTest(live)
	s.Require().NoError(adapter.RegisterMcpByName(s.T().Context(), name),
		"按名注册应成功（真实 stdio 连接）")
	// Python 语义：簿记落在实际注册的 adapter（register_mcp_by_name 只在
	// _instance 非 None 的 target 上调 register_mcp_server）——本测试 parent
	// 无 live 实例，注册与簿记都落在 live 子适配器。
	s.Require().GreaterOrEqual(live.registered[name], 1, "live 子适配器应完成按名注册")
	// ResourceMgr 侧真连接落位：server 配置可查（工具物化是懒加载，由
	// AbilityManager 驱动——全链由 swarm/mcpagent 套件覆盖）
	serverID := ""
	for id, cfg := range live.RegisteredMcpServersSnapshot() {
		if cfg.ServerName == name {
			serverID = id
		}
	}
	s.Require().NotEmpty(serverID, "已注册 server_id 应可查")
	registeredCfg, cfgErr := runner.GetResourceMgr().GetMcpServerConfig(serverID)
	s.Require().NoError(cfgErr)
	s.Require().Equal(name, registeredCfg.ServerName)

	// 6. 断联（state 回 registered + 凭证清理）
	ok, payload = s.dispatch("mcp.disconnect", map[string]any{"name": name})
	s.Require().True(ok)
	s.Require().Equal("registered", mcp.GetMcpRecord(name)["state"])

	// 7. 彻底删除
	ok, payload = s.dispatch("mcp.delete_custom", map[string]any{"name": name})
	s.Require().True(ok)
	s.Require().Nil(mcp.GetMcpRecord(name))
}

// liveFakeChild 带 live 实例语义的子适配器替身：RegisterMcpServerInstance 内
// 执行 ResourceMgr.AddMcpServer 真实 stdio 连接（register_mcp_by_name 的
// adapter 级注册步骤经该缝落位）。
type liveFakeChild struct {
	testhelpers.FakeAgentAdapter
	registered    map[string]int
	registeredCfg map[string]*mcptypes.McpServerConfig
}

func newLiveFakeChild(t *testing.T, _ string) *liveFakeChild {
	return &liveFakeChild{registered: map[string]int{}, registeredCfg: map[string]*mcptypes.McpServerConfig{}}
}

// RegisterMcpServerInstance adapter 级单实例注册：真实 stdio 连接。
func (f *liveFakeChild) RegisterMcpServerInstance(ctx context.Context, cfg *mcptypes.McpServerConfig, _ string) error {
	if cfg == nil {
		return fmt.Errorf("mcp invalid entry")
	}
	if _, err := runner.GetResourceMgr().AddMcpServer(ctx, cfg,
		resources_manager.WithMcpTag(resources_manager.Tag("agent.mcp"))); err != nil {
		return err
	}
	f.registered[cfg.ServerName]++
	f.registeredCfg[cfg.ServerID] = cfg
	return nil
}

func (f *liveFakeChild) RegisteredMcpServersSnapshot() map[string]*mcptypes.McpServerConfig {
	return f.registeredCfg
}

func (f *liveFakeChild) UnregisterMcpServerByID(ctx context.Context, serverID string) error {
	_, err := runner.GetResourceMgr().RemoveMcpServer(ctx, serverID)
	return err
}

func (f *liveFakeChild) RegisterMcpByName(ctx context.Context, name string) error {
	entry := mcpconfig.GetMCPServerConfig(name)
	if entry == nil {
		return fmt.Errorf("mcp '%s' has no merged entry", name)
	}
	cfg := mcpconfig.BuildMCPServerConfig(entry, mcpconfig.MCPServerConfigOptions{
		ServerIDScope:      "mcp:" + name,
		CredentialResolver: mcpconfig.BuildMcpCredentialResolver(name),
	})
	if cfg == nil {
		return fmt.Errorf("mcp '%s' invalid entry", name)
	}
	return f.RegisterMcpServerInstance(ctx, cfg, "agent.mcp")
}

func (f *liveFakeChild) UnregisterMcpByName(_ context.Context, _ string) error { return nil }
func (f *liveFakeChild) RefreshSkillRails(_ context.Context) error             { return nil }
func (f *liveFakeChild) HasLiveMcpInstance() bool                              { return true }
func (f *liveFakeChild) SelectedMcpSnapshot() map[string]bool                  { return map[string]bool{} }
func (f *liveFakeChild) SetSelectedMcpNames(_ map[string]bool)                 {}
func (f *liveFakeChild) RegisteredMcpHasName(_ string) bool                    { return false }

// TestConnectUnreachableRollback 探活失败 → connect_failed + 回滚 registered。
func (s *McpConnectorSuite) TestConnectUnreachableRollback() {
	name := "itest-bad"
	s.dispatch("mcp.register_custom", map[string]any{
		"name": name, "transport": "stdio", "command": "/nonexistent-binary-xyz",
	})
	ok, payload := s.dispatch("mcp.connect", map[string]any{"name": name})
	s.Require().False(ok)
	s.Require().Equal("connect_failed", payload["type"])
	s.Require().Equal("MCP_UNREACHABLE", payload["code"])
	s.Require().Equal("registered", mcp.GetMcpRecord(name)["state"], "探活失败应回滚 registered")
}

// TestSaveCredentialsRoundTrip 凭证保存落盘为密文信封（非明文）。
func (s *McpConnectorSuite) TestSaveCredentialsRoundTrip() {
	name := "itest-cred"
	s.dispatch("mcp.register_custom", map[string]any{
		"name": name, "transport": "sse", "url": "https://api.example.com/${TOKEN}",
	})
	ok, payload := s.dispatch("mcp.save_credentials", map[string]any{
		"name": name, "tokens": map[string]any{"TOKEN": "s3cret-value"},
	})
	s.Require().True(ok)
	keys, _ := payload["saved_keys"].([]any)
	s.Require().Len(keys, 1)
	s.Require().Equal("TOKEN", keys[0])
	// 落盘是加密信封，非明文（工作区根 = EnvDataDir，SetupTest 隔离）
	raw, err := os.ReadFile(filepath.Join(os.Getenv(pathutil.EnvDataDir), "mcp", "credentials", name+".json"))
	s.Require().NoError(err)
	s.Require().Contains(string(raw), `"ct"`)
	s.Require().NotContains(string(raw), "s3cret-value")
}

// TestChatSendWithMcpToolUsable 聊天真链：chat.send 带 mcp 字段 → reconcile
// 注入（R-6 接线）→ MockLLM 脚本化调用 mcp_itest-mcp_echo → 真实 stdio
// fake server 执行 tools/call 回显 → 第二轮模型收到工具结果收尾。
// Python: interface.py:3647 reconcile_session_mcp(compute_chat_send_mcp_needed)
// （chat.send 处理路径）+ ability_manager.go:576 mcp_<server>_<tool> 命名。
func (s *McpConnectorSuite) TestChatSendWithMcpToolUsable() {
	// 模型边界：OpenAI provider 换脚本化 MockLLM（hot_reload 同款替换）。
	mock := mockllm.NewMockModelClient()
	registry := model_clients.GetClientRegistry()
	_ = registry.Unregister("OpenAI", "llm")
	registry.Register("OpenAI", "llm", func(*llmschema.ModelRequestConfig, *llmschema.ModelClientConfig) (model_clients.BaseModelClient, error) {
		return mock, nil
	})
	s.T().Cleanup(func() { _ = registry.Unregister("OpenAI", "llm") })

	// 数据目录预置 config.yaml（team_pause_chain 同款：client_provider=OpenAI）。
	dataDir := s.T().TempDir()
	cfgDir := filepath.Join(dataDir, "config")
	s.Require().NoError(os.MkdirAll(cfgDir, 0o755))
	modelCfg := "models:\n  defaults:\n    - model_id: mdl_mcp_itest\n      is_default: true\n      model_client_config:\n        api_base: http://127.0.0.1:1\n        api_key: integration-test-only\n        model_name: mock-model\n        client_provider: OpenAI\n        timeout: 5\n        stream_first_chunk_timeout: 5\n        stream_idle_timeout: 5\n"
	s.Require().NoError(os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(modelCfg), 0o600))
	prev, had := os.LookupEnv(pathutil.EnvDataDir)
	s.Require().NoError(os.Setenv(pathutil.EnvDataDir, dataDir))
	pathutil.ResetCache()
	s.T().Cleanup(func() {
		if had {
			_ = os.Setenv(pathutil.EnvDataDir, prev)
		} else {
			_ = os.Unsetenv(pathutil.EnvDataDir)
		}
		pathutil.ResetCache()
	})
	cfg, err := config.New("")
	s.Require().NoError(err)
	env := testhelpers.NewServerEnv(s.T(), cfg, nil)

	// 注册 + 连接（复用本套件 WS 面向）。
	name := "itest-chat-mcp"
	regID := env.Send("mcp.register_custom", map[string]any{
		"name": name, "transport": "stdio", "command": s.serverBin,
	}, "", false)
	s.Require().NotNil(env.AwaitUnary(regID))
	connID := env.Send("mcp.connect", map[string]any{"name": name}, "", false)
	connResp := env.AwaitUnary(connID)
	s.Require().NotNil(connResp)
	s.Require().True(connResp.OK, "连接应成功: %v", connResp.Payload)

	// 建会话 + chat.send 带 mcp 字段（单 agent 非流式，team_pause 同款）。
	createID := env.Send(string(schema.ReqMethodSessionCreate),
		map[string]any{"create_token": "mcp-chat-itest"}, "", false)
	created := env.AwaitUnary(createID)
	s.Require().NotNil(created)
	s.Require().True(created.OK, "session.create 应成功: %+v", created.Payload)
	sessionID, _ := created.Payload["session_id"].(string)
	s.Require().NotEmpty(sessionID)

	// MockLLM：①调 MCP 工具（mcp_<server>_<tool> 命名，ability_manager.go:576）
	// ②收最终文本——若 reconcile 接线断裂，工具不可见，模型只走一轮文本。
	baseline := mock.StreamCallCount() + mock.InvokeCallCount()
	mock.SetResponses(
		mockllm.CreateToolCallResponse("mcp_itest-chat-mcp_echo", `{"text":"ping-from-itest"}`),
		mockllm.CreateTextResponse("已通过 MCP 工具完成回显"),
	)

	chatID := env.Send(string(schema.ReqMethodChatSend), map[string]any{
		"session_id": sessionID, "mode": "agent", "query": "调用 echo 工具",
		"mcp": []any{name},
	}, sessionID, false)
	chatResp := env.AwaitUnary(chatID)
	s.Require().NotNil(chatResp, "chat.send 应有响应")
	roundCalls := mock.StreamCallCount() + mock.InvokeCallCount()
	s.Require().Greater(roundCalls, baseline,
		"chat.send 应触发模型轮次（reconcile 注入链生效）")
	s.Require().GreaterOrEqual(roundCalls-baseline, 2,
		"应有工具调用轮+收尾轮——MCP 工具经 chat.send mcp 字段真实可用")
}
