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
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/resources_manager"
	mcpconfig "github.com/uapclaw/uapclaw-go/internal/swarm/common"
	adapterpkg "github.com/uapclaw/uapclaw-go/internal/swarm/server/adapter"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/mcp"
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
	s.Require().True(adapter.RegisteredMcpHasName(name))
	// ResourceMgr 侧真连接落位：server 配置可查（工具物化是懒加载，由
	// AbilityManager 驱动——全链由 swarm/mcpagent 套件覆盖）
	serverID := adapter.RegisteredMcpServerIDForTest(name)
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

// liveFakeChild 带 live 实例语义的子适配器替身：RegisterMcpByName 内执行
// ResourceMgr.AddMcpServer 真实 stdio 连接。
type liveFakeChild struct {
	testhelpers.FakeAgentAdapter
	registered map[string]int
}

func newLiveFakeChild(t *testing.T, _ string) *liveFakeChild {
	return &liveFakeChild{registered: map[string]int{}}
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
	if _, err := runner.GetResourceMgr().AddMcpServer(ctx, cfg,
		resources_manager.WithMcpTag(resources_manager.Tag("agent.mcp"))); err != nil {
		return err
	}
	f.registered[name]++
	return nil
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
