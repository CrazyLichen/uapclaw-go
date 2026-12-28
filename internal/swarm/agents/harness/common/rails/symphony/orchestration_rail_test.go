// orchestration_rail.go 状态机单测（16.6b Task 3）：真实会话管线，
// 禁窄替身（feedback-real-chain-testing）。
package symphony

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	cschema "github.com/uapclaw/uapclaw-go/internal/common/schema"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	coresession "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interaction"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	saschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
)

// newRailSession 真实 Session（scope 与中断状态真链）。
func newRailSession(t *testing.T) *coresession.Session {
	t.Helper()
	return coresession.NewSession(coresession.WithSessionID("rail-sess-1"))
}

// newInvokeCBC 构造带路由 RunContext 的 invoke 回调上下文。
func newInvokeCBC(sess *coresession.Session, query string) *agentinterfaces.AgentCallbackContext {
	return agentinterfaces.NewAgentCallbackContext(nil,
		&agentinterfaces.InvokeInputs{
			Query:          agentinterfaces.NewInvokeQueryString(query),
			ConversationID: "rail-sess-1",
			RunContext:     &agentinterfaces.RunContext{Extra: map[string]any{}},
		}, sess)
}

// needsInputResult compose needs_input 结果载荷。
func needsInputResult() map[string]any {
	return map[string]any{
		"planned_graph": map[string]any{
			"graph": map[string]any{"metadata": map[string]any{"status": "needs_input"}},
		},
	}
}

// pauseOnNeedsInput 走完 compose→needs_input→interrupt 挂起链。
func pauseOnNeedsInput(t *testing.T, ctx context.Context, rail *SymphonyOrchestrationRail, sess *coresession.Session) *agentinterfaces.AgentCallbackContext {
	t.Helper()
	invokeCbc := newInvokeCBC(sess, "提取PDF发飞书")
	if err := rail.BeforeInvoke(ctx, invokeCbc); err != nil {
		t.Fatalf("BeforeInvoke: %v", err)
	}
	toolCbc := invokeCbc.ForkForToolCall(&llmschema.ToolCall{
		ID: "call-1", Name: "symphony_compose_graph", Arguments: `{"query":"提取PDF发飞书"}`,
	})
	inputs := toolCbc.Inputs().(*agentinterfaces.ToolCallInputs)
	inputs.ToolResult = needsInputResult()
	if err := rail.AfterToolCall(ctx, toolCbc); err != nil {
		t.Fatalf("AfterToolCall: %v", err)
	}
	invokeCbc.Inputs().(*agentinterfaces.InvokeInputs).Result = map[string]any{
		"result_type":   "interrupt",
		"component_ids": []any{"comp-1"},
	}
	if err := rail.AfterInvoke(ctx, invokeCbc); err != nil {
		t.Fatalf("AfterInvoke: %v", err)
	}
	return invokeCbc
}

// TestOrchestrationRail_NeedsInput挂起与寻址续跑 全链：compose needs_input
// → 挂起（scope 世代推进、锁参固化）→ 寻址应答续跑 → 锁参重写。
func TestOrchestrationRail_NeedsInput挂起与寻址续跑(t *testing.T) {
	ctx := context.Background()
	rail := NewSymphonyOrchestrationRail(nil, nil)
	sess := newRailSession(t)

	pauseOnNeedsInput(t, ctx, rail, sess)

	// 续跑轮：寻址 InteractiveInput 应答
	answers, err := interaction.NewInteractiveInput()
	if err != nil {
		t.Fatalf("NewInteractiveInput: %v", err)
	}
	answers.UserInputs = map[string]any{
		"comp-1": map[string]any{"answers": map[string]any{"发送到哪个群？": "XX 群"}},
	}
	invokeCbc2 := agentinterfaces.NewAgentCallbackContext(nil,
		&agentinterfaces.InvokeInputs{
			Query:          answers,
			ConversationID: "rail-sess-1",
			RunContext:     &agentinterfaces.RunContext{Extra: map[string]any{}},
		}, sess)
	if err := rail.BeforeInvoke(ctx, invokeCbc2); err != nil {
		t.Fatalf("BeforeInvoke 续跑: %v", err)
	}
	if !rail.resumeIsPending(invokeCbc2) {
		t.Fatal("续跑轮应 pending_recompose")
	}
	// 续跑 compose 调用被锁参重写
	toolCbc2 := invokeCbc2.ForkForToolCall(&llmschema.ToolCall{
		ID: "call-2", Name: "symphony_compose_graph",
		Arguments: `{"query":"被模型改写的查询","candidate_skill_ids":["other"]}`,
	})
	if err := rail.BeforeToolCall(ctx, toolCbc2); err != nil {
		t.Fatalf("BeforeToolCall 续跑: %v", err)
	}
	args := toolCbc2.Inputs().(*agentinterfaces.ToolCallInputs).ToolArgs
	wantQuery := "提取PDF发飞书\n\n补充信息：\n- 发送到哪个群？: \"XX 群\""
	if args["query"] != wantQuery {
		t.Fatalf("锁参 query 重写不符:\n got %q\nwant %q", args["query"], wantQuery)
	}
	ids, ok := args["candidate_skill_ids"].([]string)
	if !ok || len(ids) != 0 {
		// 首轮 compose 无候选（rail 未注入 shortlist），锁参后应为空列表
		t.Fatalf("锁参候选应为空列表: %v", args["candidate_skill_ids"])
	}
}

// TestOrchestrationRail_持久化Map态中断id寻址 checkpoint 往返把会话中断态
// 降级为 map 后，InterruptAnswers 仍按 interrupt_id → tool_call_id 映射并认领
// 挂起的 compose（对齐 Python pending_interrupts）。
func TestOrchestrationRail_持久化Map态中断id寻址(t *testing.T) {
	ctx := context.Background()
	rail := NewSymphonyOrchestrationRail(nil, nil)
	sess := newRailSession(t)

	// 首轮：compose needs_input → 真实中断结果以 interrupt_ids（inner tool_call_id）挂起
	invokeCbc1 := newInvokeCBC(sess, "提取PDF发飞书")
	if err := rail.BeforeInvoke(ctx, invokeCbc1); err != nil {
		t.Fatalf("BeforeInvoke 首轮: %v", err)
	}
	composeCbc := invokeCbc1.ForkForToolCall(&llmschema.ToolCall{
		ID: "call-compose", Name: "symphony_compose_graph", Arguments: `{"query":"提取PDF发飞书"}`,
	})
	composeCbc.Inputs().(*agentinterfaces.ToolCallInputs).ToolResult = needsInputResult()
	if err := rail.AfterToolCall(ctx, composeCbc); err != nil {
		t.Fatalf("AfterToolCall: %v", err)
	}
	invokeCbc1.Inputs().(*agentinterfaces.InvokeInputs).Result = map[string]any{
		"result_type":   "interrupt",
		"interrupt_ids": []any{"call-ask"},
	}
	if err := rail.AfterInvoke(ctx, invokeCbc1); err != nil {
		t.Fatalf("AfterInvoke: %v", err)
	}

	// 模拟真实中断链：会话中断态为 checkpoint map 往返后的形态
	toolResult := &saschema.ToolInterruptionState{
		InterruptedTools: map[string]*saschema.ToolInterruptEntry{
			"outer-ask": {
				InterruptRequests: map[string]saschema.InterruptRequester{
					"call-ask": &saschema.ToolCallInterruptRequest{
						Request: &saschema.InterruptRequest{
							Message:       "请提供 target_url",
							InterruptID:   "intr-ask-1",
							InterruptKind: "ask_user",
						},
						ToolName:   "ask_user",
						ToolCallID: "call-ask",
					},
				},
			},
		},
	}
	blob, err := json.Marshal(toolResult)
	if err != nil {
		t.Fatal(err)
	}
	var plain map[string]any
	if err := json.Unmarshal(blob, &plain); err != nil {
		t.Fatal(err)
	}
	sess.UpdateState(map[string]any{saschema.InterruptionKey: plain})

	answers, err := interaction.NewInteractiveInput()
	if err != nil {
		t.Fatal(err)
	}
	answers.InterruptAnswers = map[string]any{
		"intr-ask-1": map[string]any{"answers": map[string]any{"请提供 target_url": "https://example.invalid/qr"}},
	}
	invokeCbc := agentinterfaces.NewAgentCallbackContext(nil,
		&agentinterfaces.InvokeInputs{
			Query:          answers,
			ConversationID: "rail-sess-1",
			RunContext:     &agentinterfaces.RunContext{Extra: map[string]any{}},
		}, sess)
	if err := rail.BeforeInvoke(ctx, invokeCbc); err != nil {
		t.Fatalf("BeforeInvoke: %v", err)
	}
	if !rail.resumeIsPending(invokeCbc) {
		t.Fatal("持久化 map 态中断应可被 interrupt_id 认领")
	}
	toolCbc := invokeCbc.ForkForToolCall(&llmschema.ToolCall{
		ID: "call-2", Name: "symphony_compose_graph",
		Arguments: `{"query":"被模型改写的查询"}`,
	})
	if err := rail.BeforeToolCall(ctx, toolCbc); err != nil {
		t.Fatalf("BeforeToolCall: %v", err)
	}
	args := toolCbc.Inputs().(*agentinterfaces.ToolCallInputs).ToolArgs
	wantQuery := "提取PDF发飞书\n\n补充信息：\n- 请提供 target_url: \"https://example.invalid/qr\""
	if args["query"] != wantQuery {
		t.Fatalf("锁参 query 重写不符:\n got %q\nwant %q", args["query"], wantQuery)
	}
}

// TestOrchestrationRail_非寻址应答不认领 三分支：纯文本、组件对不上
// → 一律开新轮（旧 compose 计划被失效）。
func TestOrchestrationRail_非寻址应答不认领(t *testing.T) {
	ctx := context.Background()
	rail := NewSymphonyOrchestrationRail(nil, nil)
	sess := newRailSession(t)

	pauseOnNeedsInput(t, ctx, rail, sess)

	// 纯文本应答 → 开新轮，不认领
	invokeCbc2 := newInvokeCBC(sess, "换个说法的任务")
	if err := rail.BeforeInvoke(ctx, invokeCbc2); err != nil {
		t.Fatal(err)
	}
	if rail.resumeIsPending(invokeCbc2) {
		t.Fatal("纯文本应答不得触发 pending_recompose")
	}
	// 组件对不上挂起键的应答同样不认领
	answers, err := interaction.NewInteractiveInput()
	if err != nil {
		t.Fatal(err)
	}
	answers.UserInputs = map[string]any{
		"comp-999": map[string]any{"answers": map[string]any{"q": "a"}},
	}
	invokeCbc3 := agentinterfaces.NewAgentCallbackContext(nil,
		&agentinterfaces.InvokeInputs{
			Query:          answers,
			ConversationID: "rail-sess-1",
			RunContext:     &agentinterfaces.RunContext{Extra: map[string]any{}},
		}, sess)
	if err := rail.BeforeInvoke(ctx, invokeCbc3); err != nil {
		t.Fatal(err)
	}
	if rail.resumeIsPending(invokeCbc3) {
		t.Fatal("对不上挂起组件的应答不得认领")
	}
}

// TestOrchestrationRail_并发scope隔离 重叠 invoke 触发隔离区 fail closed：
// 第二轮 BeforeInvoke 后，第一轮的 compose 调用不再命中活跃状态。
func TestOrchestrationRail_并发scope隔离(t *testing.T) {
	ctx := context.Background()
	rail := NewSymphonyOrchestrationRail(nil, nil)
	sess := newRailSession(t)

	invokeCbc1 := newInvokeCBC(sess, "第一轮")
	if err := rail.BeforeInvoke(ctx, invokeCbc1); err != nil {
		t.Fatal(err)
	}
	// 第一轮尚未结束，同 scope 第二轮进入 → 第一轮被隔离
	invokeCbc2 := newInvokeCBC(sess, "第二轮")
	if err := rail.BeforeInvoke(ctx, invokeCbc2); err != nil {
		t.Fatal(err)
	}
	// 第一轮的 compose 调用不得命中活跃状态
	toolCbc1 := invokeCbc1.ForkForToolCall(&llmschema.ToolCall{
		ID: "call-1", Name: "symphony_compose_graph", Arguments: `{"query":"第一轮"}`,
	})
	if err := rail.BeforeToolCall(ctx, toolCbc1); err != nil {
		t.Fatal(err)
	}
	if state := rail.activeStateForCBC(toolCbc1); state != nil {
		t.Fatal("被隔离的第一轮不得命中活跃状态")
	}
}

// TestOrchestrationRail_Shortlist注入与超时摘工具 skill_tool 成功 → 短名单
// 记忆 → compose 缺参注入；超时终态 → 下轮摘除图谱工具。
func TestOrchestrationRail_Shortlist注入与超时摘工具(t *testing.T) {
	ctx := context.Background()
	rail := NewSymphonyOrchestrationRail(nil, nil)
	sess := newRailSession(t)

	invokeCbc := newInvokeCBC(sess, "任务")
	if err := rail.BeforeInvoke(ctx, invokeCbc); err != nil {
		t.Fatal(err)
	}
	// skill_tool 成功查看 → shortlist 记忆
	skillCbc := invokeCbc.ForkForToolCall(&llmschema.ToolCall{
		ID: "s1", Name: "skill_tool", Arguments: `{"skill_name":"pdf_skill"}`,
	})
	if err := rail.AfterToolCall(ctx, skillCbc); err != nil {
		t.Fatal(err)
	}
	// compose 缺 candidate_skill_ids → 注入 shortlist
	toolCbc := invokeCbc.ForkForToolCall(&llmschema.ToolCall{
		ID: "c1", Name: "symphony_compose_graph", Arguments: `{"query":"任务"}`,
	})
	if err := rail.BeforeToolCall(ctx, toolCbc); err != nil {
		t.Fatal(err)
	}
	args := toolCbc.Inputs().(*agentinterfaces.ToolCallInputs).ToolArgs
	ids, _ := args["candidate_skill_ids"].([]string)
	if len(ids) != 1 || ids[0] != "pdf_skill" {
		t.Fatalf("shortlist 应注入: %v", args["candidate_skill_ids"])
	}

	// 工具内超时终态 → force finish + 下轮摘除图谱工具
	inputs := toolCbc.Inputs().(*agentinterfaces.ToolCallInputs)
	inputs.ToolResult = map[string]any{"success": false, "reason": "graph_build_timeout", "timed_out": true}
	if err := rail.AfterToolCall(ctx, toolCbc); err != nil {
		t.Fatal(err)
	}
	// fork 子上下文承载 force finish 信号，由 ability manager 收敛回父
	// （ability_manager.go execute ① 收敛段）。
	if !toolCbc.HasForceFinishRequest() {
		t.Fatal("graph_build_timeout 应在 fork 上触发 force finish")
	}
	// 生产中 model call 与 invoke 共用同一 cbc（FireLifecycle 换 inputs 形）。
	invokeCbc.SetInputs(&agentinterfaces.ModelCallInputs{
		Tools: []cschema.ToolInfoInterface{
			&cschema.ToolInfo{Name: "symphony_compose_graph"},
			&cschema.ToolInfo{Name: "symphony_refresh_graph"},
			&cschema.ToolInfo{Name: "skill_tool"},
		},
	})
	rail.removeGraphToolsAfterTimeout(invokeCbc)
	remaining := invokeCbc.Inputs().(*agentinterfaces.ModelCallInputs).Tools
	if len(remaining) != 1 {
		t.Fatalf("图谱工具应被摘除: %d", len(remaining))
	}
	if !strings.Contains(remaining[0].GetName(), "skill_tool") {
		t.Fatalf("残留工具应为 skill_tool: %s", remaining[0].GetName())
	}
}
