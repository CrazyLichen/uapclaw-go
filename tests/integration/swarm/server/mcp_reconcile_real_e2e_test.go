//go:build integration && llm

// MCP 会话 reconcile 真链 e2e（chat.send mcp 字段 → reconcile_session_mcp →
// 会话子适配器注册 + ability_manager.add → 模型可见面 → 真实聊天工具调用）。
// 与 real_llm/mcp_agent_real_e2e（harness Mcps 配置通道）互补：本套件走
// 生产 web 渠道的会话级加载链。
//
// 外部依赖（缺一 Skip）：LLM_API_KEY（ark coding）+
// npm 全局 @modelcontextprotocol/server-everything（bin: mcp-server-everything）。
//
//	运行方式: LLM_API_KEY=... go test -tags "sqlite_fts5 test integration llm" \
//	  ./tests/integration/swarm/server/ -run TestMcpReconcileRealSuite
package server_test

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
	"github.com/uapclaw/uapclaw-go/tests/integration/testhelpers"
)

// McpReconcileRealSuite MCP 会话 reconcile 真链套件。
type McpReconcileRealSuite struct {
	isuite.BaseIntegrationSuite
	env *testhelpers.ServerEnv
}

// TestMcpReconcileRealSuite 套件入口（审计硬要求：suite.Run 字面调用）。
func TestMcpReconcileRealSuite(t *testing.T) {
	suite.Run(t, new(McpReconcileRealSuite))
}

// mcpReconcileRealSkip 无 ark key 时跳过（真模型链路不可运行）。
func (s *McpReconcileRealSuite) mcpReconcileRealSkip() {
	if os.Getenv("LLM_API_KEY") == "" {
		s.T().Skip("需要设置 LLM_API_KEY 环境变量，跳过 MCP reconcile 真链测试")
	}
}

// dispatch E2A 信封投递，返回 payload（断言 ok）。
func (s *McpReconcileRealSuite) dispatch(method string, params map[string]any, sessionID string) (bool, map[string]any) {
	reqID := s.env.Send(method, params, sessionID, false)
	resp := s.env.AwaitUnary(reqID)
	s.Require().NotNil(resp, "%s 应有响应", method)
	return resp.OK, resp.Payload
}

// SetupTest 隔离数据目录 + 进程内 AgentServer（connector 套件同款）。
// 真模型环境变量在测试体内设置（Skip 判据在先）。
func (s *McpReconcileRealSuite) SetupTest() {
	s.mcpReconcileRealSkip()
	s.T().Setenv(pathutil.EnvDataDir, s.T().TempDir())
	pathutil.ResetCache()
	cfg, err := config.New("")
	s.Require().NoError(err)
	s.env = testhelpers.NewServerEnv(s.T(), cfg, nil)
}

// TearDownTest 还原路径缓存。
func (s *McpReconcileRealSuite) TearDownTest() {
	pathutil.ResetCache()
}

// TestReconcileChatSendMcp_真链工具调用 注册→连接→chat.send（mcp 字段）→
// reconcile 会话级注册→真实模型调用 echo 工具→回答回显。
func (s *McpReconcileRealSuite) TestReconcileChatSendMcp_真链工具调用() {
	name := "everything"

	// ark coding 环境变量（config env fallback → 默认模型条目）。
	s.T().Setenv("API_BASE", "https://ark.cn-beijing.volces.com/api/coding/v3")
	s.T().Setenv("API_KEY", os.Getenv("LLM_API_KEY"))
	s.T().Setenv("MODEL_NAME", "deepseek-v4.1-flash")
	s.T().Setenv("MODEL_PROVIDER", "OpenAI")

	// 1. 注册自定义连接器（真实 npm MCP server）。
	ok, payload := s.dispatch("mcp.register_custom", map[string]any{
		"name":      name,
		"transport": "stdio",
		"command":   "mcp-server-everything",
	}, "")
	s.Require().True(ok, "注册应成功: %v", payload)

	// 2. 连接（探活起真实 stdio 子进程）。
	ok, payload = s.dispatch("mcp.connect", map[string]any{"name": name}, "")
	s.Require().True(ok, "连接应成功: %v", payload)

	// 3. chat.send 带 mcp 字段：web 渠道会话级加载链全真跑
	//    （reconcile_session_mcp → 子适配器 CreateInstance → RegisterMcpByName
	//    → ability_manager.add → ListToolInfo 懒物化 → 真模型 function calling）。
	ok, payload = s.dispatch("chat.send", map[string]any{
		"query": "请调用名为 mcp_everything_echo 的工具，参数 message 传 \"hello from uapclaw reconcile e2e\"，然后把工具返回的 echo 内容原样告诉我。",
		"mcp":   []any{name},
	}, "mcp-reconcile-real-sess")
	s.Require().True(ok, "chat.send 应成功: %v", payload)

	// chat.send 非流式响应形状：{"content": {"content": "<回答>"}}。
	contentMap, _ := payload["content"].(map[string]any)
	output, _ := contentMap["content"].(string)
	s.T().Logf("模型回答: %s", output)
	s.Require().True(strings.Contains(output, "hello from uapclaw reconcile e2e"),
		"模型回答应回显 echo 工具返回，实际: %s", output)
}
