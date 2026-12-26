//go:build integration && llm

// MCP 连接器真实 LLM e2e：外部真实 MCP 服务 → 模型可见面 → 真实聊天工具调用。
// 链路：harness CreateDeepAgent(Mcps) → 首次 Invoke 懒初始化 registerPendingMCPs
// → ResourceMgr 注册 + abilityManager 挂载 → ListToolInfo 懒物化
// mcp_everything_* → 真模型 function calling → MCPTool.invoke →
// server-everything echo。
// 外部依赖（缺一 Skip）：LLM_API_KEY（ark coding 等）+ npm 全局
// @modelcontextprotocol/server-everything（bin: mcp-server-everything）。
//
//	运行方式: LLM_API_KEY=... LLM_MODEL_NAME=deepseek-v4.1-flash \
//	  go test -tags "sqlite_fts5 test integration llm" ./tests/integration/real_llm/ -run TestMcpRealE2ESuite
package real_llm

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool/mcp/types"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	hconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/harness_config"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

type McpRealE2ESuite struct {
	isuite.RealLLMSuite
}

func TestMcpRealE2ESuite(t *testing.T) {
	suite.Run(t, new(McpRealE2ESuite))
}

func (s *McpRealE2ESuite) TestMCP_真实聊天工具调用() {
	s.SkipIfNoRealLLM()

	ctx, cancel := context.WithTimeout(s.Ctx, 3*time.Minute)
	defer cancel()

	model, err := s.NewRealModel()
	s.Require().NoError(err, "创建真实 Model 失败")

	// 真实外部 MCP 服务：npm 全局安装的 @modelcontextprotocol/server-everything。
	mcpCfg := types.NewMcpServerConfig("everything", "stdio://everything", "stdio",
		types.WithParams(map[string]any{"command": "mcp-server-everything", "args": []string{}}),
	)

	card := agentschema.NewAgentCard(
		agentschema.WithAgentID("mcp_real_e2e"),
		agentschema.WithAgentName("McpRealE2EAgent"),
	)
	agent, err := harness.CreateDeepAgent(ctx, hconfig.CreateDeepAgentParams{
		Card:          card,
		Model:         model,
		MaxIterations: 6,
		Mcps:          []*types.McpServerConfig{mcpCfg},
	})
	s.Require().NoError(err, "创建 DeepAgent（含 Mcps）失败")

	// ── 步骤 1：真实聊天让模型调用 echo 工具（首次 Invoke 触发懒初始化注册） ──
	sess := session.NewSession(
		session.WithSessionID("mcp_real_e2e_session"),
		session.WithEnvs(map[string]any{}),
	)
	s.Require().NoError(sess.PreRun(ctx), "Session PreRun 失败")

	result, err := agent.Invoke(ctx, map[string]any{
		"query": "请调用名为 mcp_everything_echo 的工具，参数 message 传 \"hello from uapclaw mcp e2e\"，然后把工具返回的 echo 内容原样告诉我。",
	}, agentinterfaces.WithSession(sess))
	s.Require().NoError(err, "真实聊天 Invoke 失败")
	s.Require().NotNil(result, "Invoke 结果不应为 nil")

	output, _ := result["output"].(string)
	s.T().Logf("模型回答: %s", output)

	// ── 断言 1：模型可见面应含 mcp_everything_* 工具（懒物化） ──
	rm := runner.GetResourceMgr()
	gotCfg, cfgErr := rm.GetMcpServerConfig(mcpCfg.ServerID)
	s.Require().NoError(cfgErr, "ResourceMgr 应已登记 MCP server 配置")
	s.Require().NotNil(gotCfg, "ResourceMgr server 配置不应为 nil")
	toolIDs := rm.GetMcpToolIDs(mcpCfg.ServerID)
	s.T().Logf("ResourceMgr 已登记 server_id=%s tool_ids=%d 个", mcpCfg.ServerID, len(toolIDs))

	infos, listErr := agent.AbilityManager().ListToolInfo(ctx, nil)
	s.Require().NoError(listErr, "ListToolInfo 失败")
	mcpNames := []string{}
	for _, info := range infos {
		if strings.HasPrefix(info.GetName(), "mcp_everything_") {
			mcpNames = append(mcpNames, info.GetName())
		}
	}
	s.Require().NotEmpty(mcpNames, "模型可见面应含 mcp_everything_* 工具（ListToolInfo 懒物化断链验证）")
	s.T().Logf("模型可见 MCP 工具 %d 个: %v", len(mcpNames), mcpNames)

	// ── 断言 2：模型回答应回显 echo 工具的返回 ──
	s.Require().True(strings.Contains(output, "hello from uapclaw mcp e2e"),
		"模型回答应回显 echo 工具的返回内容，实际: %s", output)
}
