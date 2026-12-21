//go:build integration

// Symphony 编排会话外壳组件级集成套件（16.6b Task 8）：
// 真实 rail + toolkits + Service 三链（harness rails × tools × runtime/symphony）。
package rails

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	cschema "github.com/uapclaw/uapclaw-go/internal/common/schema"
	context_engine "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine"
	iface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	coresession "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interaction"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	railsymphony "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/rails/symphony"
	teamtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
	swarmsymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// symphonyOrchestrationSuite 真实链组件级集成。
type symphonyOrchestrationSuite struct {
	isuite.BaseIntegrationSuite
	// graphDir 隔离图谱目录
	graphDir string
	// skillsRoot 隔离技能根
	skillsRoot string
	// service 真实 Symphony 应用服务
	service *swarmsymphony.SwarmSymphonyService
	// toolkit 真实工具集
	toolkit *teamtools.SymphonyToolkit
	// rail 真实编排 rail
	rail *railsymphony.SymphonyOrchestrationRail
	// sess 真实会话
	sess *coresession.Session
}

// TestSymphonyOrchestrationSuite 套件入口。
func TestSymphonyOrchestrationSuite(t *testing.T) {
	suite.Run(t, new(symphonyOrchestrationSuite))
}

// SetupSuite 基座 + 隔离目录 + 真实服务/工具/rail 装配。
func (s *symphonyOrchestrationSuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()
	s.graphDir = filepath.Join(s.T().TempDir(), "graph")
	s.skillsRoot = filepath.Join(s.T().TempDir(), "skills")
	s.Require().NoError(os.MkdirAll(s.skillsRoot, 0o755))
	s.Require().NoError(os.MkdirAll(s.graphDir, 0o755))
	s.service = swarmsymphony.NewSwarmSymphonyService()
	// 注入路径隔离的配置供给（真实 LoadServiceConfig 注入缝）
	s.service.ConfigProvider = func() (*swarmcommon.SymphonyConfig, error) {
		cfg := swarmcommon.DefaultSymphonyConfig()
		cfg.Enabled = true
		cfg.Paths.SkillsRoot = s.skillsRoot
		cfg.Paths.GraphDir = s.graphDir
		return cfg, nil
	}
	teamtools.SetSwarmSymphonyService(s.service)
	// is_enabled 走 swarmcommon 全局 get_config 注入缝：供给隔离 config
	swarmcommon.SetSymphonyConfigLoader(func() (map[string]any, error) {
		return map[string]any{
			"symphony": map[string]any{
				"enabled": true,
				"paths":   map[string]any{"skills_root": s.skillsRoot, "graph_dir": s.graphDir},
			},
		}, nil
	})
	s.toolkit = teamtools.NewSymphonyToolkit(s.service, nil)
	s.rail = railsymphony.NewSymphonyOrchestrationRail(nil, nil)
	s.sess = coresession.NewSession(coresession.WithSessionID("symphony-itest-1"))
}

// newInvokeCbc 带路由 RunContext 的 invoke 回调上下文。
func (s *symphonyOrchestrationSuite) newInvokeCbc(query string) *agentinterfaces.AgentCallbackContext {
	return agentinterfaces.NewAgentCallbackContext(nil,
		&agentinterfaces.InvokeInputs{
			Query:          agentinterfaces.NewInvokeQueryString(query),
			ConversationID: "symphony-itest-1",
			RunContext:     &agentinterfaces.RunContext{Extra: map[string]any{}},
		}, s.sess)
}

// enabledTools 启用态工具面（真实卡面）。
func (s *symphonyOrchestrationSuite) enabledTools() []tool.Tool {
	return s.toolkit.GetTools(s.Ctx, map[string]any{"symphony": map[string]any{"enabled": true}})
}

// invokeToolByName 按名调工具，注入调用级回调上下文（rail 绑定缝真链）。
func invokeToolByName(
	tools []tool.Tool, name string, cbc *agentinterfaces.AgentCallbackContext, inputs map[string]any,
) (map[string]any, error) {
	for _, tl := range tools {
		if tl.Card().GetName() != name {
			continue
		}
		return tl.Invoke(context.Background(), inputs, tool.WithToolCallbackContext(cbc))
	}
	return nil, nil
}

// TestOrchestrationChain_ReadGraph真实状态 read_graph 走真实 GraphStatus
// （空图谱 → success 且 exists=false）。
func (s *symphonyOrchestrationSuite) TestOrchestrationChain_ReadGraph真实状态() {
	payload := s.toolkit.GraphStatus(s.Ctx)
	s.True(payload["success"] == true, "空图谱状态也应成功: %v", payload)
	s.Equal(false, payload["exists"])
}

// TestOrchestrationChain_NeedsInput挂起续跑 compose→needs_input→挂起→
// 寻址应答→锁参续跑（真实 cbc 链）。
func (s *symphonyOrchestrationSuite) TestOrchestrationChain_NeedsInput挂起续跑() {
	ctx := s.Ctx
	invokeCbc := s.newInvokeCbc("提取PDF发飞书")
	s.Require().NoError(s.rail.BeforeInvoke(ctx, invokeCbc))
	toolCbc := invokeCbc.ForkForToolCall(&llmschema.ToolCall{
		ID: "call-1", Name: "symphony_compose_graph", Arguments: `{"query":"提取PDF发飞书"}`,
	})
	inputs := toolCbc.Inputs().(*agentinterfaces.ToolCallInputs)
	inputs.ToolResult = map[string]any{
		"planned_graph": map[string]any{
			"graph": map[string]any{"metadata": map[string]any{"status": "needs_input"}},
		},
	}
	s.Require().NoError(s.rail.AfterToolCall(ctx, toolCbc))
	invokeCbc.Inputs().(*agentinterfaces.InvokeInputs).Result = map[string]any{
		"result_type":   "interrupt",
		"component_ids": []any{"comp-1"},
	}
	s.Require().NoError(s.rail.AfterInvoke(ctx, invokeCbc))

	answers, err := interaction.NewInteractiveInput()
	s.Require().NoError(err)
	answers.UserInputs = map[string]any{
		"comp-1": map[string]any{"answers": map[string]any{"发送到哪个群？": "XX 群"}},
	}
	invokeCbc2 := agentinterfaces.NewAgentCallbackContext(nil,
		&agentinterfaces.InvokeInputs{
			Query:          answers,
			ConversationID: "symphony-itest-1",
			RunContext:     &agentinterfaces.RunContext{Extra: map[string]any{}},
		}, s.sess)
	s.Require().NoError(s.rail.BeforeInvoke(ctx, invokeCbc2))
	toolCbc2 := invokeCbc2.ForkForToolCall(&llmschema.ToolCall{
		ID: "call-2", Name: "symphony_compose_graph",
		Arguments: `{"query":"漂移查询","candidate_skill_ids":["x"]}`,
	})
	s.Require().NoError(s.rail.BeforeToolCall(ctx, toolCbc2))
	args := toolCbc2.Inputs().(*agentinterfaces.ToolCallInputs).ToolArgs
	s.Equal("提取PDF发飞书\n\n补充信息：\n- 发送到哪个群？: \"XX 群\"", args["query"])
}

// TestOrchestrationChain_TimeoutTerminalTimeout摘工具 refresh 超时终态 →
// 下轮摘除图谱工具（真实工具面构造）。
func (s *symphonyOrchestrationSuite) TestOrchestrationChain_TimeoutTerminalTimeout摘工具() {
	ctx := s.Ctx
	invokeCbc := s.newInvokeCbc("任务")
	s.Require().NoError(s.rail.BeforeInvoke(ctx, invokeCbc))
	toolCbc := invokeCbc.ForkForToolCall(&llmschema.ToolCall{
		ID: "call-t", Name: "symphony_refresh_graph", Arguments: `{}`,
	})
	inputs := toolCbc.Inputs().(*agentinterfaces.ToolCallInputs)
	inputs.ToolResult = map[string]any{"success": false, "reason": "graph_build_timeout", "timed_out": true}
	s.Require().NoError(s.rail.AfterToolCall(ctx, toolCbc))
	s.True(toolCbc.HasForceFinishRequest(), "超时应 force finish")
	invokeCbc.SetInputs(&agentinterfaces.ModelCallInputs{
		Tools: []cschema.ToolInfoInterface{
			&cschema.ToolInfo{Name: "symphony_compose_graph"},
			&cschema.ToolInfo{Name: "symphony_refresh_graph"},
			&cschema.ToolInfo{Name: "skill_tool"},
		},
	})
	s.Require().NoError(s.rail.BeforeModelCall(ctx, invokeCbc))
	remaining := invokeCbc.Inputs().(*agentinterfaces.ModelCallInputs).Tools
	s.Len(remaining, 1)
	s.Equal("skill_tool", remaining[0].GetName())
}

// TestOrchestrationChain_DisabledGating禁用门控 enabled=false → 工具面空、
// 调用返回 disabled payload。
func (s *symphonyOrchestrationSuite) TestOrchestrationChain_DisabledGating禁用门控() {
	toolkit := teamtools.NewSymphonyToolkit(s.service, nil)
	s.Empty(toolkit.GetTools(s.Ctx, map[string]any{}))
	// is_enabled(nil) 读全局 loader；临时切到禁用配置验证 disabled payload
	// （Python is_enabled(config=None) 全局语义）。
	swarmcommon.SetSymphonyConfigLoader(func() (map[string]any, error) {
		return map[string]any{"symphony": map[string]any{"enabled": false}}, nil
	})
	payload := toolkit.GraphStatus(s.Ctx)
	s.Equal(true, payload["disabled"])
	s.Equal("symphony_read_graph", payload["method"])
	// 恢复启用配置（其他用例共用全局 loader）
	swarmcommon.SetSymphonyConfigLoader(func() (map[string]any, error) {
		return map[string]any{
			"symphony": map[string]any{
				"enabled": true,
				"paths":   map[string]any{"skills_root": s.skillsRoot, "graph_dir": s.graphDir},
			},
		}, nil
	})
}

// TestOrchestrationChain_ProcessorRealRegistry 压缩处理器经真实注册表创建
// （GetProcessorFactory 链）并触发投影压缩。
func (s *symphonyOrchestrationSuite) TestOrchestrationChain_ProcessorRealRegistry() {
	factory, ok := context_engine.GetProcessorFactory("SymphonyRetrievalCompactProcessor")
	s.Require().True(ok, "处理器应已注册")
	proc, err := factory(&railsymphony.SymphonyRetrievalCompactProcessorConfig{})
	s.Require().NoError(err)
	s.Equal("SymphonyRetrievalCompactProcessor", proc.ProcessorType())
	// ready 结果落地 → 检索结果被压缩（真实窗口投影）
	assistant := llmschema.NewAssistantMessage("")
	assistant.ToolCalls = []*llmschema.ToolCall{
		{ID: "r1", Name: "skill_branch_explore"},
		{ID: "c1", Name: "symphony_compose_graph"},
	}
	cw := ifaceWindow([]llmschema.BaseMessage{
		llmschema.NewUserMessage("任务"),
		assistant,
		newToolMessageOf("r1", `{"candidates":["a"],"skill_tree":{"candidate_count":1},"detail":"`+stringsRepeat("展开。", 300)+`"}`),
		newToolMessageOf("c1", `{"success":true,"planned_graph":{"graph":{"type":"planned_graph","metadata":{"status":"ready"},"nodes":{"a":{"metadata":{"type":"skill"}}},"edges":[]}}}`),
	})
	triggered, err := proc.TriggerGetContextWindow(s.Ctx, nil, cw)
	s.Require().NoError(err)
	s.True(triggered, "ready 后应触发压缩")
	_, replaced, err := proc.OnGetContextWindow(s.Ctx, nil, cw)
	s.Require().NoError(err)
	r1 := replaced.ContextMessages[2].GetContent().Text()
	s.Contains(r1, "compacted")
	s.Less(len(r1), 1024)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// ifaceWindow 组装测试窗口。
func ifaceWindow(messages []llmschema.BaseMessage) iface.ContextWindow {
	return iface.ContextWindow{ContextMessages: messages}
}

// newToolMessageOf 带名工具消息。
func newToolMessageOf(id, content string) *llmschema.ToolMessage {
	msg := llmschema.NewToolMessage(id, content)
	return msg
}

// stringsRepeat 重复串。
func stringsRepeat(s string, n int) string {
	return strings.Repeat(s, n)
}
