//go:build integration

package symphonysystem

import (
	"context"
	"testing"

	"github.com/stretchr/testify/suite"

	cschema "github.com/uapclaw/uapclaw-go/internal/common/schema"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	coresession "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interaction"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	railsymphony "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/rails/symphony"
)

// HITLRoundtripSuite 场景 5：HITL 多轮往返。
type HITLRoundtripSuite struct {
	suite.Suite
}

// TestHITLRoundtripSuite 套件入口。
func TestHITLRoundtripSuite(t *testing.T) {
	suite.Run(t, new(HITLRoundtripSuite))
}

func (s *HITLRoundtripSuite) newSession() *coresession.Session {
	return coresession.NewSession(coresession.WithSessionID("system-hitl-session"))
}

func (s *HITLRoundtripSuite) invokeCBC(sess *coresession.Session, query agentinterfaces.InvokeQuery, extra map[string]any) *agentinterfaces.AgentCallbackContext {
	return agentinterfaces.NewAgentCallbackContext(nil,
		&agentinterfaces.InvokeInputs{
			Query: query, ConversationID: "system-hitl-session",
			RunContext: &agentinterfaces.RunContext{Extra: extra},
		}, sess)
}

func (s *HITLRoundtripSuite) pauseNeedsInput(ctx context.Context, rail *railsymphony.SymphonyOrchestrationRail, sess *coresession.Session, componentID string) *agentinterfaces.AgentCallbackContext {
	invokeCbc := s.invokeCBC(sess, agentinterfaces.NewInvokeQueryString("提取PDF发飞书"), map[string]any{})
	s.Require().NoError(rail.BeforeInvoke(ctx, invokeCbc))
	toolCbc := invokeCbc.ForkForToolCall(&llmschema.ToolCall{
		ID: "call-1", Name: "symphony_compose_graph", Arguments: `{"query":"提取PDF发飞书"}`,
	})
	inputs := toolCbc.Inputs().(*agentinterfaces.ToolCallInputs)
	inputs.ToolResult = map[string]any{"planned_graph": map[string]any{
		"graph": map[string]any{"metadata": map[string]any{"status": "needs_input"}},
	}}
	s.Require().NoError(rail.AfterToolCall(ctx, toolCbc))
	invokeCbc.Inputs().(*agentinterfaces.InvokeInputs).Result = map[string]any{
		"result_type": "interrupt", "component_ids": []any{componentID},
	}
	s.Require().NoError(rail.AfterInvoke(ctx, invokeCbc))
	return invokeCbc
}

// TestHITLRoundtrip_MultiRoundAnswersAndReplan 多轮应答保序 + 锁参重规划。
func (s *HITLRoundtripSuite) TestHITLRoundtrip_MultiRoundAnswersAndReplan() {
	ctx := context.Background()
	rail := railsymphony.NewSymphonyOrchestrationRail(nil, nil)
	sess := s.newSession()
	s.pauseNeedsInput(ctx, rail, sess, "comp-1")

	answers, err := interaction.NewInteractiveInput()
	s.Require().NoError(err)
	answers.UserInputs = map[string]any{
		"comp-1": map[string]any{"answers": map[string]any{"发送到哪个群？": "XX 群", "api_key": "secret"}},
	}
	resumed := s.invokeCBC(sess, answers, map[string]any{})
	s.Require().NoError(rail.BeforeInvoke(ctx, resumed))
	toolCbc := resumed.ForkForToolCall(&llmschema.ToolCall{
		ID: "call-2", Name: "symphony_compose_graph",
		Arguments: `{"query":"漂移查询","candidate_skill_ids":["other"]}`,
	})
	s.Require().NoError(rail.BeforeToolCall(ctx, toolCbc))
	args := toolCbc.Inputs().(*agentinterfaces.ToolCallInputs).ToolArgs
	query, _ := args["query"].(string)
	s.Contains(query, "提取PDF发飞书")
	s.Contains(query, `发送到哪个群？: "XX 群"`)
	s.Contains(query, `api_key: "secret"`)
	// 第二轮挂起/恢复（答案追加而不是覆盖）
	toolInputs := toolCbc.Inputs().(*agentinterfaces.ToolCallInputs)
	toolInputs.ToolResult = map[string]any{"planned_graph": map[string]any{
		"graph": map[string]any{"metadata": map[string]any{"status": "needs_input"}},
	}}
	s.Require().NoError(rail.AfterToolCall(ctx, toolCbc))
	resumed.Inputs().(*agentinterfaces.InvokeInputs).Result = map[string]any{
		"result_type": "interrupt", "component_ids": []any{"comp-2"},
	}
	s.Require().NoError(rail.AfterInvoke(ctx, resumed))

	answers2, err := interaction.NewInteractiveInput()
	s.Require().NoError(err)
	answers2.UserInputs = map[string]any{
		"comp-2": map[string]any{"answers": map[string]any{"范围": "全公司"}},
	}
	resumed2 := s.invokeCBC(sess, answers2, map[string]any{})
	s.Require().NoError(rail.BeforeInvoke(ctx, resumed2))
	toolCbc2 := resumed2.ForkForToolCall(&llmschema.ToolCall{
		ID: "call-3", Name: "symphony_compose_graph", Arguments: `{"query":"再次漂移"}`,
	})
	s.Require().NoError(rail.BeforeToolCall(ctx, toolCbc2))
	query2, _ := toolCbc2.Inputs().(*agentinterfaces.ToolCallInputs).ToolArgs["query"].(string)
	s.Contains(query2, `范围: "全公司"`)
	s.Contains(query2, `发送到哪个群？: "XX 群"`)
}

// TestHITLRoundtrip_CrossSessionRejected 跨 session 不可认领。
func (s *HITLRoundtripSuite) TestHITLRoundtrip_CrossSessionRejected() {
	ctx := context.Background()
	rail := railsymphony.NewSymphonyOrchestrationRail(nil, nil)
	sessA := coresession.NewSession(coresession.WithSessionID("hitl-session-a"))
	s.pauseNeedsInput(ctx, rail, sessA, "comp-a")

	sessB := coresession.NewSession(coresession.WithSessionID("hitl-session-b"))
	answers, err := interaction.NewInteractiveInput()
	s.Require().NoError(err)
	answers.UserInputs = map[string]any{
		"comp-a": map[string]any{"answers": map[string]any{"x": "y"}},
	}
	resumed := agentinterfaces.NewAgentCallbackContext(nil,
		&agentinterfaces.InvokeInputs{
			Query: answers, ConversationID: "hitl-session-b",
			RunContext: &agentinterfaces.RunContext{Extra: map[string]any{}},
		}, sessB)
	s.Require().NoError(rail.BeforeInvoke(ctx, resumed))
	// 仍应处于未认领状态：对原 session 的认领仍可成功
	answers2, _ := interaction.NewInteractiveInput()
	answers2.UserInputs = map[string]any{
		"comp-a": map[string]any{"answers": map[string]any{"x": "z"}},
	}
	resumedA := s.invokeCBC(sessA, answers2, map[string]any{})
	s.Require().NoError(rail.BeforeInvoke(ctx, resumedA))
	toolCbc := resumedA.ForkForToolCall(&llmschema.ToolCall{
		ID: "call-a", Name: "symphony_compose_graph", Arguments: `{"query":"原任务"}`,
	})
	s.Require().NoError(rail.BeforeToolCall(ctx, toolCbc))
	q, _ := toolCbc.Inputs().(*agentinterfaces.ToolCallInputs).ToolArgs["query"].(string)
	s.Contains(q, `x: "z"`)
}

// pauseNeedsInputInterruptIDs 以 interrupt_ids 字段（Python 别名形态）挂起。
func (s *HITLRoundtripSuite) pauseNeedsInputInterruptIDs(ctx context.Context, rail *railsymphony.SymphonyOrchestrationRail, sess *coresession.Session, interruptID string) *agentinterfaces.AgentCallbackContext {
	invokeCbc := s.invokeCBC(sess, agentinterfaces.NewInvokeQueryString("提取PDF发飞书"), map[string]any{})
	s.Require().NoError(rail.BeforeInvoke(ctx, invokeCbc))
	toolCbc := invokeCbc.ForkForToolCall(&llmschema.ToolCall{
		ID: "call-intr", Name: "symphony_compose_graph", Arguments: `{"query":"提取PDF发飞书"}`,
	})
	inputs := toolCbc.Inputs().(*agentinterfaces.ToolCallInputs)
	inputs.ToolResult = map[string]any{"planned_graph": map[string]any{
		"graph": map[string]any{"metadata": map[string]any{"status": "needs_input"}},
	}}
	s.Require().NoError(rail.AfterToolCall(ctx, toolCbc))
	invokeCbc.Inputs().(*agentinterfaces.InvokeInputs).Result = map[string]any{
		"result_type":   "interrupt",
		"interrupt_ids": []any{interruptID},
	}
	s.Require().NoError(rail.AfterInvoke(ctx, invokeCbc))
	return invokeCbc
}

// TestHITLRoundtrip_InterruptIDsAlias interrupt_ids 别名寻址可认领并锁参重规划。
func (s *HITLRoundtripSuite) TestHITLRoundtrip_InterruptIDsAlias() {
	ctx := context.Background()
	rail := railsymphony.NewSymphonyOrchestrationRail(nil, nil)
	sess := s.newSession()
	s.pauseNeedsInputInterruptIDs(ctx, rail, sess, "intr-alias")
	answers, err := interaction.NewInteractiveInput()
	s.Require().NoError(err)
	answers.UserInputs = map[string]any{
		"intr-alias": map[string]any{"answers": map[string]any{"发送到哪个群？": "alias 群"}},
	}
	resumed := s.invokeCBC(sess, answers, map[string]any{})
	s.Require().NoError(rail.BeforeInvoke(ctx, resumed))
	toolCbc := resumed.ForkForToolCall(&llmschema.ToolCall{
		ID: "call-alias", Name: "symphony_compose_graph", Arguments: `{"query":"漂移查询"}`,
	})
	s.Require().NoError(rail.BeforeToolCall(ctx, toolCbc))
	query, _ := toolCbc.Inputs().(*agentinterfaces.ToolCallInputs).ToolArgs["query"].(string)
	s.Contains(query, "提取PDF发飞书")
	s.Contains(query, `发送到哪个群？: "alias 群"`)
}

// TestHITLRoundtrip_InvalidAnswerDoesNotClaim 空/非法 ask_user 应答不认领挂起态。
func (s *HITLRoundtripSuite) TestHITLRoundtrip_InvalidAnswerDoesNotClaim() {
	ctx := context.Background()
	rail := railsymphony.NewSymphonyOrchestrationRail(nil, nil)
	sess := s.newSession()
	s.pauseNeedsInput(ctx, rail, sess, "comp-invalid")
	answers, err := interaction.NewInteractiveInput()
	s.Require().NoError(err)
	answers.UserInputs = map[string]any{
		"comp-invalid": map[string]any{"answers": map[string]any{}},
	}
	resumed := s.invokeCBC(sess, answers, map[string]any{})
	s.Require().NoError(rail.BeforeInvoke(ctx, resumed))
	toolCbc := resumed.ForkForToolCall(&llmschema.ToolCall{
		ID: "call-invalid", Name: "symphony_compose_graph", Arguments: `{"query":"漂移查询"}`,
	})
	s.Require().NoError(rail.BeforeToolCall(ctx, toolCbc))
	query, _ := toolCbc.Inputs().(*agentinterfaces.ToolCallInputs).ToolArgs["query"].(string)
	s.Equal("漂移查询", query, "非法应答不得认领挂起态并重写 query")
}

// TestHITLRoundtrip_TimeoutTerminal timeout 终态 force finish 且下轮摘除图谱工具。
func (s *HITLRoundtripSuite) TestHITLRoundtrip_TimeoutTerminal() {
	ctx := context.Background()
	rail := railsymphony.NewSymphonyOrchestrationRail(nil, nil)
	sess := s.newSession()
	invokeCbc := s.invokeCBC(sess, agentinterfaces.NewInvokeQueryString("任务"), map[string]any{})
	s.Require().NoError(rail.BeforeInvoke(ctx, invokeCbc))
	toolCbc := invokeCbc.ForkForToolCall(&llmschema.ToolCall{
		ID: "call-timeout", Name: "symphony_refresh_graph", Arguments: `{}`,
	})
	inputs := toolCbc.Inputs().(*agentinterfaces.ToolCallInputs)
	inputs.ToolResult = map[string]any{"success": false, "reason": "graph_build_timeout", "timed_out": true}
	s.Require().NoError(rail.AfterToolCall(ctx, toolCbc))
	s.True(toolCbc.HasForceFinishRequest(), "超时终态应 force finish")
	invokeCbc.SetInputs(&agentinterfaces.ModelCallInputs{
		Tools: []cschema.ToolInfoInterface{
			&cschema.ToolInfo{Name: "symphony_compose_graph"},
			&cschema.ToolInfo{Name: "symphony_refresh_graph"},
			&cschema.ToolInfo{Name: "skill_tool"},
		},
	})
	s.Require().NoError(rail.BeforeModelCall(ctx, invokeCbc))
	remaining := invokeCbc.Inputs().(*agentinterfaces.ModelCallInputs).Tools
	s.Len(remaining, 1)
	s.Equal("skill_tool", remaining[0].GetName())
}

// TestHITLRoundtrip_LateOldGenerationIgnored 旧代际拦截回调不得复活挂起态。
func (s *HITLRoundtripSuite) TestHITLRoundtrip_LateOldGenerationIgnored() {
	ctx := context.Background()
	rail := railsymphony.NewSymphonyOrchestrationRail(nil, nil)
	sess := s.newSession()
	oldCbc := s.invokeCBC(sess, agentinterfaces.NewInvokeQueryString("旧任务"), map[string]any{})
	s.Require().NoError(rail.BeforeInvoke(ctx, oldCbc))
	oldTool := oldCbc.ForkForToolCall(&llmschema.ToolCall{
		ID: "call-old", Name: "symphony_compose_graph", Arguments: `{"query":"旧任务"}`,
	})
	oldInputs := oldTool.Inputs().(*agentinterfaces.ToolCallInputs)
	oldInputs.ToolResult = map[string]any{"planned_graph": map[string]any{
		"graph": map[string]any{"metadata": map[string]any{"status": "needs_input"}},
	}}
	s.Require().NoError(rail.AfterToolCall(ctx, oldTool))
	// 新 invoke 进入，旧状态失效
	newCbc := s.invokeCBC(sess, agentinterfaces.NewInvokeQueryString("新任务"), map[string]any{})
	s.Require().NoError(rail.BeforeInvoke(ctx, newCbc))
	// 迟到的旧 interrupt 回调不得创建挂起态
	oldCbc.Inputs().(*agentinterfaces.InvokeInputs).Result = map[string]any{
		"result_type": "interrupt", "component_ids": []any{"comp-old"},
	}
	s.Require().NoError(rail.AfterInvoke(ctx, oldCbc))
	newCbc.Inputs().(*agentinterfaces.InvokeInputs).Result = map[string]any{"result_type": "answer"}
	s.Require().NoError(rail.AfterInvoke(ctx, newCbc))
	// 用旧组件 id 应答后续 invoke 不应认领/重写
	answers, err := interaction.NewInteractiveInput()
	s.Require().NoError(err)
	answers.UserInputs = map[string]any{
		"comp-old": map[string]any{"answers": map[string]any{"q": "a"}},
	}
	third := s.invokeCBC(sess, answers, map[string]any{})
	s.Require().NoError(rail.BeforeInvoke(ctx, third))
	thirdTool := third.ForkForToolCall(&llmschema.ToolCall{
		ID: "call-third", Name: "symphony_compose_graph", Arguments: `{"query":"第三任务"}`,
	})
	s.Require().NoError(rail.BeforeToolCall(ctx, thirdTool))
	query, _ := thirdTool.Inputs().(*agentinterfaces.ToolCallInputs).ToolArgs["query"].(string)
	s.Equal("第三任务", query, "迟到旧代际不得复活挂起态")
}
