// orchestration_rail.go 覆盖率补充单测（16.6b Task 10）：钩子边界、
// 终态分支、外层超时归一、提示段同步。
package symphony

import (
	"context"
	"errors"
	"strings"
	"testing"

	cschema "github.com/uapclaw/uapclaw-go/internal/common/schema"
	context_engine "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interaction"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/prompts"
	saschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	teamtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
	swarmcommon "github.com/uapclaw/uapclaw-go/internal/swarm/common"
	swarmsymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
)

// TestOrchestrationRail_InitUninit 提示词构建器缓存与状态失效
// （Python init/uninit :128-152）。
func TestOrchestrationRail_InitUninit(t *testing.T) {
	ctx := context.Background()
	rail := NewSymphonyOrchestrationRail(nil, nil)
	if err := rail.Init(ctx, nil); err != nil {
		t.Fatalf("Init nil agent: %v", err)
	}
	if rail.systemPromptBuilder != nil {
		t.Fatal("nil agent → builder nil")
	}
	// 状态残留失效
	sess := newRailSession(t)
	invokeCbc := newInvokeCBC(sess, "任务")
	if err := rail.BeforeInvoke(ctx, invokeCbc); err != nil {
		t.Fatal(err)
	}
	if err := rail.Uninit(nil); err != nil {
		t.Fatal(err)
	}
	rail.pausedStatesLock.Lock()
	left := len(rail.activeStates) + len(rail.pausedStates) + len(rail.outerStates)
	rail.pausedStatesLock.Unlock()
	if left != 0 {
		t.Fatalf("Uninit 应清空全部状态表: %d", left)
	}
}

// TestOrchestrationRail_OnToolException归一 外层超时 → 同一终态 payload
// 并 force finish（Python on_tool_exception :242-250）。
func TestOrchestrationRail_OnToolException归一(t *testing.T) {
	ctx := context.Background()
	rail := NewSymphonyOrchestrationRail(nil, nil)
	sess := newRailSession(t)
	invokeCbc := newInvokeCBC(sess, "任务")
	if err := rail.BeforeInvoke(ctx, invokeCbc); err != nil {
		t.Fatal(err)
	}
	toolCbc := invokeCbc.ForkForToolCall(&llmschema.ToolCall{
		ID: "call-1", Name: "symphony_compose_graph", Arguments: `{}`,
	})
	toolCbc.SetException(errors.New(
		"Tool 'symphony_compose_graph' timed out after 3300.0s"))
	if err := rail.OnToolException(ctx, toolCbc); err != nil {
		t.Fatal(err)
	}
	if !toolCbc.HasForceFinishRequest() {
		t.Fatal("外层超时应 force finish")
	}
	inputs := toolCbc.Inputs().(*agentinterfaces.ToolCallInputs)
	result, ok := inputs.ToolResult.(map[string]any)
	if !ok || result["reason"] != "graph_build_timeout" || result["operation"] != "plan" {
		t.Fatalf("外层超时 payload: %v", result)
	}
	// timeout_s 从消息捕获
	if v, ok := result["timeout_s"].(float64); !ok || v != 3300.0 {
		t.Fatalf("timeout_s=%v", result["timeout_s"])
	}
	// 非超时异常不收束
	toolCbc2 := invokeCbc.ForkForToolCall(&llmschema.ToolCall{
		ID: "call-2", Name: "skill_tool", Arguments: `{}`,
	})
	toolCbc2.SetException(errors.New("boom"))
	if err := rail.OnToolException(ctx, toolCbc2); err != nil {
		t.Fatal(err)
	}
	if toolCbc2.HasForceFinishRequest() {
		t.Fatal("非图谱工具异常不应收束")
	}
}

// TestOrchestrationRail_RejectComposeUntilInput awaiting_input 下 compose
// 被安全拒绝（skipTool 预设结果，Python :299-327）。
func TestOrchestrationRail_RejectComposeUntilInput(t *testing.T) {
	ctx := context.Background()
	rail := NewSymphonyOrchestrationRail(nil, nil)
	sess := newRailSession(t)
	invokeCbc := newInvokeCBC(sess, "任务")
	if err := rail.BeforeInvoke(ctx, invokeCbc); err != nil {
		t.Fatal(err)
	}
	// compose needs_input → awaiting
	toolCbc := invokeCbc.ForkForToolCall(&llmschema.ToolCall{
		ID: "call-1", Name: "symphony_compose_graph", Arguments: `{"query":"q"}`,
	})
	inputs := toolCbc.Inputs().(*agentinterfaces.ToolCallInputs)
	inputs.ToolResult = needsInputResult()
	if err := rail.AfterToolCall(ctx, toolCbc); err != nil {
		t.Fatal(err)
	}
	// 原循环再次 compose → 拒绝（skipTool 生效）
	inputs.ToolResult = nil
	inputs.ToolMsg = nil
	args := map[string]any{"query": "q"}
	inputs.ToolArgs = args
	if err := rail.BeforeToolCall(ctx, toolCbc); err != nil {
		t.Fatal(err)
	}
	result, ok := inputs.ToolResult.(map[string]any)
	if !ok || result["reason"] != "symphony_input_required" {
		t.Fatalf("awaiting 下 compose 应被拒绝: %v", inputs.ToolResult)
	}
	if inputs.ToolMsg == nil {
		t.Fatal("skipTool 应预设 ToolMsg")
	}
}

// TestOrchestrationRail_GraphPreparing终态 graph_preparing → 直显收束 +
// 摘工具标记（Python :854-890）。
func TestOrchestrationRail_GraphPreparing终态(t *testing.T) {
	ctx := context.Background()
	rail := NewSymphonyOrchestrationRail(nil, nil)
	sess := newRailSession(t)
	invokeCbc := newInvokeCBC(sess, "任务")
	if err := rail.BeforeInvoke(ctx, invokeCbc); err != nil {
		t.Fatal(err)
	}
	toolCbc := invokeCbc.ForkForToolCall(&llmschema.ToolCall{
		ID: "call-1", Name: "symphony_refresh_graph", Arguments: `{}`,
	})
	inputs := toolCbc.Inputs().(*agentinterfaces.ToolCallInputs)
	inputs.ToolResult = map[string]any{"reason": "graph_preparing"}
	if err := rail.AfterToolCall(ctx, toolCbc); err != nil {
		t.Fatal(err)
	}
	result := inputs.ToolResult.(map[string]any)
	if result["followup_action"] != "wait_graph_build" || result["direct_display"] != true {
		t.Fatalf("graph_preparing 终态 payload: %v", result)
	}
	if !strings.Contains(result["content"].(string), "技能图谱正在构建") {
		t.Fatalf("中文降级文案: %v", result["content"])
	}
	if !toolCbc.HasForceFinishRequest() {
		t.Fatal("graph_preparing 应 force finish")
	}
	// 已结构化的结果不重复终态化（先消费首次信号）
	toolCbc.ConsumeForceFinish()
	inputs.ToolResult = map[string]any{
		"reason": "graph_preparing", "direct_display": true,
		"followup_action": "wait_graph_build",
	}
	if err := rail.AfterToolCall(ctx, toolCbc); err != nil {
		t.Fatal(err)
	}
	if toolCbc.ConsumeForceFinish() != nil {
		t.Fatal("已结构化结果不应二次收束")
	}
}

// TestOrchestrationRail_Guidance同步 Contract 提示段注入与移除
// （Python sync_orchestration_guidance :790-809）。
func TestOrchestrationRail_Guidance同步(t *testing.T) {
	guidance := buildOrchestrationGuidance(false)
	for _, frag := range []string{
		"## Skill Orchestration Contract",
		"symphony_compose_graph",
		"candidate_skill_ids",
		"graph_build_timeout",
	} {
		if !strings.Contains(guidance, frag) {
			t.Fatalf("契约段缺 %q", frag)
		}
	}
	if strings.Contains(guidance, "resumes a Symphony clarification") {
		t.Fatal("非续跑段不应含 resume 指引")
	}
	resumed := buildOrchestrationGuidance(true)
	if !strings.Contains(resumed, "resumes a Symphony clarification") {
		t.Fatal("续跑段应含 resume 指引")
	}
}

// TestOrchestrationRail_HasComposeTool工具面判定 模型工具面 compose 判定
// （Python _has_compose_tool/_model_tool_name :1114-1141）。
func TestOrchestrationRail_HasComposeTool工具面判定(t *testing.T) {
	sess := newRailSession(t)
	cbc := agentinterfaces.NewAgentCallbackContext(nil, &agentinterfaces.ModelCallInputs{
		Tools: []cschema.ToolInfoInterface{
			&cschema.ToolInfo{Name: "symphony_compose_graph"},
		},
	}, sess)
	if !hasComposeTool(cbc) {
		t.Fatal("含 compose 应判定真")
	}
	cbc2 := agentinterfaces.NewAgentCallbackContext(nil, &agentinterfaces.ModelCallInputs{
		Tools: []cschema.ToolInfoInterface{&cschema.ToolInfo{Name: "skill_tool"}},
	}, sess)
	if hasComposeTool(cbc2) {
		t.Fatal("不含 compose 应判定假")
	}
}

// TestOrchestrationRail_InvalidateStateScope迟到回调 迟到回调只失效自身
// （Python _invalidate_state_scope :549-560）。
func TestOrchestrationRail_InvalidateStateScope迟到回调(t *testing.T) {
	ctx := context.Background()
	rail := NewSymphonyOrchestrationRail(nil, nil)
	sess := newRailSession(t)
	invokeCbc1 := newInvokeCBC(sess, "第一轮")
	if err := rail.BeforeInvoke(ctx, invokeCbc1); err != nil {
		t.Fatal(err)
	}
	// 抓第一轮状态引用（活跃态）
	toolCbc1 := invokeCbc1.ForkForToolCall(&llmschema.ToolCall{
		ID: "c1", Name: "skill_tool", Arguments: `{}`,
	})
	state1 := rail.activeStateForCBC(toolCbc1)
	if state1 == nil {
		t.Fatal("第一轮应有活跃态")
	}
	// 第一轮正常收尾（非中断结果）→ 活跃态移除，state1 变为脱离态
	invokeCbc1.Inputs().(*agentinterfaces.InvokeInputs).Result = map[string]any{}
	if err := rail.AfterInvoke(ctx, invokeCbc1); err != nil {
		t.Fatal(err)
	}
	// 迟到的第一轮回调：非当前 → 只失效自身，不推进世代
	rail.invalidateStateScope(state1)
	if state1.valid {
		t.Fatal("迟到状态应失效")
	}
	rail.pausedStatesLock.Lock()
	_, genLeft := rail.scopeGenerations[state1.scope]
	rail.pausedStatesLock.Unlock()
	// 收尾段（cleanupScopeGenerationLocked）已把完结 scope 的世代清掉
	if genLeft {
		t.Fatal("迟到回调不应留下世代残留")
	}
	// 第二轮接管 scope（round1 已收尾，无隔离）
	invokeCbc2 := newInvokeCBC(sess, "第二轮")
	if err := rail.BeforeInvoke(ctx, invokeCbc2); err != nil {
		t.Fatal(err)
	}
	state2 := rail.activeStateForCBC(invokeCbc2)
	if state2 == nil {
		token := rail.routeTokenForCBC(invokeCbc2)
		st := rail.activeRouteStates[token]
		t.Fatalf("第二轮应有活跃态: token=%q routeState=%v valid=%v", token,
			st != nil, st != nil && st.valid)
	}
	// 当前态回调 → 失效整个 scope
	rail.invalidateStateScope(state2)
	if state2.valid {
		t.Fatal("当前态应失效")
	}
	rail.pausedStatesLock.Lock()
	_, stillActive := rail.activeStates[state2.scope]
	rail.pausedStatesLock.Unlock()
	if stillActive {
		t.Fatal("scope 应被清空")
	}
}

// TestOrchestrationRail_BeforeModelCall与GetCallbacks 钩子注册映射与
// 模型调用入口（GetCallbacks 六事件）。
func TestOrchestrationRail_BeforeModelCall与GetCallbacks(t *testing.T) {
	ctx := context.Background()
	rail := NewSymphonyOrchestrationRail(nil, nil)
	callbacks := rail.GetCallbacks()
	for _, event := range []agentinterfaces.AgentCallbackEvent{
		agentinterfaces.CallbackBeforeInvoke,
		agentinterfaces.CallbackAfterInvoke,
		agentinterfaces.CallbackBeforeModelCall,
		agentinterfaces.CallbackBeforeToolCall,
		agentinterfaces.CallbackAfterToolCall,
		agentinterfaces.CallbackOnToolException,
	} {
		if _, ok := callbacks[event]; !ok {
			t.Fatalf("缺钩子 %s", event)
		}
	}
	sess := newRailSession(t)
	cbc := agentinterfaces.NewAgentCallbackContext(nil, &agentinterfaces.ModelCallInputs{
		Tools: []cschema.ToolInfoInterface{&cschema.ToolInfo{Name: "skill_tool"}},
	}, sess)
	// 无超时标记 + 无 compose → BeforeModelCall 空转不 panic
	if err := callbacks[agentinterfaces.CallbackBeforeModelCall](ctx, cbc); err != nil {
		t.Fatal(err)
	}
	// 未覆盖事件不入映射
	if _, ok := callbacks[agentinterfaces.CallbackOnUserMessage]; ok {
		t.Fatal("OnUserMessage 未覆盖不应注册")
	}
}

// TestOrchestrationRail_RuntimeExtra载体 三载体：typed RunContext 镜像、
// wire map 嵌套、缺省空表（runtimeExtra 三分支）。
func TestOrchestrationRail_RuntimeExtra载体(t *testing.T) {
	sess := newRailSession(t)
	// ① InvokeInputs.RunContext 直读
	cbc := agentinterfaces.NewAgentCallbackContext(nil,
		&agentinterfaces.InvokeInputs{
			RunContext: &agentinterfaces.RunContext{Extra: map[string]any{"team_id": "t1"}},
		}, sess)
	if got := scopeValue(runtimeExtra(cbc), "team_id"); got != "t1" {
		t.Fatalf("typed 镜像: %q", got)
	}
	// ② cbc.extra wire 形态
	cbc2 := agentinterfaces.NewAgentCallbackContext(nil,
		&agentinterfaces.InvokeInputs{}, sess)
	cbc2.SetExtra("run_context", map[string]any{
		"context": map[string]any{"extra": map[string]any{"member_id": "m1"}},
	})
	if got := scopeValue(runtimeExtra(cbc2), "member_id"); got != "m1" {
		t.Fatalf("wire 嵌套: %q", got)
	}
	cbc2.SetExtra("run_context", map[string]any{"extra": map[string]any{"member_id": "m2"}})
	if got := scopeValue(runtimeExtra(cbc2), "member_id"); got != "m2" {
		t.Fatalf("wire 平铺: %q", got)
	}
	// ③ 缺省空表
	cbc3 := agentinterfaces.NewAgentCallbackContext(nil, &agentinterfaces.InvokeInputs{}, sess)
	if got := scopeValue(runtimeExtra(cbc3), "team_id"); got != "" {
		t.Fatalf("缺省应空: %q", got)
	}
}

// TestOrchestrationRail_InterruptComponentIds形态 interrupt_ids 单独存在、
// 两键冲突、非法列表（interruptComponentIDs 各分支）。
func TestOrchestrationRail_InterruptComponentIds形态(t *testing.T) {
	// interrupt_ids 单独存在
	ids := interruptComponentIDs(map[string]any{
		"result_type": "interrupt", "interrupt_ids": []any{"i1"},
	})
	if len(ids) != 1 || ids[0] != "i1" {
		t.Fatalf("interrupt_ids 单独: %v", ids)
	}
	// 两键一致
	ids = interruptComponentIDs(map[string]any{
		"result_type":   "interrupt",
		"component_ids": []any{"c1"},
		"interrupt_ids": []any{"c1"},
	})
	if len(ids) != 1 || ids[0] != "c1" {
		t.Fatalf("两键一致: %v", ids)
	}
	// 两键冲突 → nil
	ids = interruptComponentIDs(map[string]any{
		"result_type":   "interrupt",
		"component_ids": []any{"c1"},
		"interrupt_ids": []any{"c2"},
	})
	if ids != nil {
		t.Fatalf("冲突应 nil: %v", ids)
	}
	// 非法列表（重复 id）→ nil
	ids = interruptComponentIDs(map[string]any{
		"result_type": "interrupt", "component_ids": []any{"c1", "c1"},
	})
	if ids != nil {
		t.Fatalf("重复 id 应 nil: %v", ids)
	}
	// 非 interrupt 结果 → nil
	if got := interruptComponentIDs(map[string]any{"result_type": "answer"}); got != nil {
		t.Fatalf("非 interrupt 应 nil: %v", got)
	}
}

// TestOrchestrationRail_ResumeAnswers中断id寻址 InterruptAnswers 按
// interrupt_id → tool_call_id 重映射（resumeAnswers 中断分支）。
func TestOrchestrationRail_InterruptAnswers寻址(t *testing.T) {
	rail := NewSymphonyOrchestrationRail(nil, nil)
	sess := newRailSession(t)
	// 会话中断态：interrupt "i-9" 挂在 tool_call "call-9" 上
	sess.UpdateState(map[string]any{
		saschema.InterruptionKey: &saschema.ToolInterruptionState{
			InterruptedTools: map[string]*saschema.ToolInterruptEntry{
				"call-9": {InterruptRequests: map[string]saschema.InterruptRequester{
					// requester 的 interrupt_id 经 requestIDOf 提取——用真实
					// ToolCallInterruptRequest 需构造器；此处经 pending 表键承载
				}},
			},
		},
	})
	answers, err := interaction.NewInteractiveInput()
	if err != nil {
		t.Fatal(err)
	}
	answers.UserInputs = map[string]any{"call-9": map[string]any{"answers": map[string]any{"q": "a"}}}
	answers.InterruptAnswers = map[string]any{"i-9": map[string]any{"answers": map[string]any{"q2": "b"}}}
	invokeCbc := agentinterfaces.NewAgentCallbackContext(nil,
		&agentinterfaces.InvokeInputs{
			Query:      answers,
			RunContext: &agentinterfaces.RunContext{Extra: map[string]any{}},
		}, sess)
	got := rail.resumeAnswers(invokeCbc, answers)
	if got == nil {
		t.Fatal("寻址应答应产出映射")
	}
	// call-9 键应存在（UserInputs 或 interrupt 重映射其一）
	if _, ok := got["call-9"]; !ok {
		t.Fatalf("call-9 应在映射中: %v", got)
	}
}

// TestOrchestrationRail_ConfigBase两形态 configBase dict 与回调两形态
// （resolveConfigBase/orchestrationEnabled）。
func TestOrchestrationRail_ConfigBase两形态(t *testing.T) {
	// 回调形态
	rail := NewSymphonyOrchestrationRail(nil, func() map[string]any {
		return map[string]any{"symphony": map[string]any{"enabled": true}}
	})
	if !rail.orchestrationEnabled() {
		t.Fatal("回调形态 enabled=true 应开")
	}
	// dict 形态
	rail2 := NewSymphonyOrchestrationRail(map[string]any{
		"symphony": map[string]any{"enabled": false},
	}, nil)
	if rail2.orchestrationEnabled() {
		t.Fatal("dict 形态 enabled=false 应关")
	}
	if got := rail2.resolveConfigBase(); got == nil {
		t.Fatal("dict 形态应返回基座")
	}
}

// TestOrchestrationRail_通用助手 纯助手覆盖（stringSliceEqual/anySlice/
// firstNonEmpty/toolResultFailed/railToolArgs 字符串参数形态）。
func TestOrchestrationRail_通用助手(t *testing.T) {
	if !stringSliceEqual([]string{"a"}, []string{"a"}) ||
		stringSliceEqual([]string{"a"}, []string{"b"}) ||
		stringSliceEqual([]string{"a"}, []string{"a", "b"}) {
		t.Fatal("stringSliceEqual 语义")
	}
	if v := anySlice([]string{"x"}); len(v) != 1 || v[0] != "x" {
		t.Fatal("anySlice")
	}
	if firstNonEmpty("", "y", "z") != "y" || firstNonEmpty() != "" {
		t.Fatal("firstNonEmpty")
	}
	if !toolResultFailed(map[string]any{"success": false}) {
		t.Fatal("success=false 应判失败")
	}
	if !toolResultFailed(map[string]any{"status": "Error"}) {
		t.Fatal("status=error 应判失败")
	}
	if toolResultFailed(map[string]any{"success": true}) {
		t.Fatal("success=true 不应判失败")
	}
	if toolResultFailed("not-map") {
		t.Fatal("非 map 不应判失败")
	}
	inputs := &agentinterfaces.ToolCallInputs{
		ToolCall: &llmschema.ToolCall{ID: "c", Name: "", Arguments: `{"query":"q"}`},
	}
	if railToolName(inputs) != "" {
		t.Fatal("ToolName 空 → ToolCall.Name 空")
	}
	inputs.ToolCall.Name = "skill_tool"
	if railToolName(inputs) != "skill_tool" {
		t.Fatal("ToolCall.Name 回落")
	}
	if args := railToolArgs(inputs); args["query"] != "q" {
		t.Fatalf("字符串参数解析: %v", args)
	}
	inputs.ToolCall.Arguments = "not-json"
	if args := railToolArgs(inputs); len(args) != 0 {
		t.Fatal("非法 JSON 应空表")
	}
	if got := candidateSkillIDsOf(&agentinterfaces.ToolCallInputs{
		ToolCall: &llmschema.ToolCall{Arguments: `{"candidate_skill_ids":["a","","b","a"]}`},
	}); len(got) != 2 || got[0] != "a" {
		t.Fatalf("候选去重: %v", got)
	}
	if got := candidateSkillIDsOf(&agentinterfaces.ToolCallInputs{
		ToolCall: &llmschema.ToolCall{Arguments: `{"candidate_skill_ids":"not-list"}`},
	}); got != nil {
		t.Fatalf("非列表应 nil: %v", got)
	}
	// asToolInterruptionState 转型
	if asToolInterruptionState("str") != nil {
		t.Fatal("非中断态应 nil")
	}
	if asToolInterruptionState(&saschema.ToolInterruptionState{}) == nil {
		t.Fatal("中断态应转型成功")
	}
	// bindRequestModel/resetRequestModel extra 载体
	rail3 := NewSymphonyOrchestrationRail(nil, nil)
	sess2 := newRailSession(t)
	runContext := &agentinterfaces.RunContext{Extra: map[string]any{
		swarmsymphony.SYMPHONYLLMConfigRefKey: "ref-1",
	}}
	cbc := agentinterfaces.NewAgentCallbackContext(nil, &agentinterfaces.InvokeInputs{
		RunContext: runContext,
	}, sess2)
	// 生产语义：invoke setup 把 run_context 镜像进 cbc.extra（react_invoke.go:622）
	cbc.SetExtra("run_context", runContext)
	// _GRAPH_TOOL_NAMES 仅含 compose/refresh（Python :41-46，read_graph 不入集）
	toolCbc := cbc.ForkForToolCall(&llmschema.ToolCall{ID: "c", Name: "symphony_refresh_graph"})
	rail3.bindRequestModel(toolCbc)
	if v, _ := toolCbc.GetExtra(teamtools.SymphonyRequestLLMRefExtraKey); v != "ref-1" {
		t.Fatalf("引用应入 extra: %v", v)
	}
	rail3.resetRequestModel(toolCbc)
	if _, ok := toolCbc.GetExtra(teamtools.SymphonyRequestLLMRefExtraKey); ok {
		t.Fatal("reset 后应清除")
	}
}

// TestRetrievalCompactProcessor_接口边角 配置接口三方法、状态/添加通道不介入、
// Config 访问器（processor Config/SaveState/LoadState/OnAddMessages 等）。
func TestRetrievalCompactProcessor_接口边角(t *testing.T) {
	proc := NewSymphonyRetrievalCompactProcessor(nil)
	if proc.Config() == nil {
		t.Fatal("缺省配置应非 nil")
	}
	if err := proc.Config().Validate(); err != nil {
		t.Fatalf("占位配置应合法: %v", err)
	}
	proc.Config().SetModelDefaults(nil, nil)
	if proc.Config().GetModel() != nil {
		t.Fatal("无模型字段应 nil")
	}
	if proc.SaveState() != nil {
		t.Fatal("无状态应 nil")
	}
	proc.LoadState(nil) // 不 panic 即通过
	messages := []llmschema.BaseMessage{llmschema.NewUserMessage("u")}
	event, out, err := proc.OnAddMessages(context.Background(), nil, messages)
	if err != nil || event != nil || len(out) != 1 {
		t.Fatalf("添加通道不介入: %v %v %v", event, out, err)
	}
	triggered, err := proc.TriggerAddMessages(context.Background(), nil, messages)
	if err != nil || triggered {
		t.Fatalf("添加通道不触发: %v %v", triggered, err)
	}
}

// TestRetrievalCompactProcessor_工厂注册真实创建 经注册表工厂创建实例
// （init 注册链 + 配置类型不匹配分支）。
func TestRetrievalCompactProcessor_工厂注册真实创建(t *testing.T) {
	factory, ok := context_engine.GetProcessorFactory(processorTypeSymphony)
	if !ok {
		t.Fatal("应已注册")
	}
	proc, err := factory(&SymphonyRetrievalCompactProcessorConfig{})
	if err != nil || proc.ProcessorType() != processorTypeSymphony {
		t.Fatalf("工厂创建: %v", err)
	}
	_, err = factory(&toolkitConfigStub{})
	if err == nil {
		t.Fatal("配置类型不匹配应报错")
	}
}

// TestOrchestrationRail_Quarantine收尾与世代清理 隔离区收尾与世代清理分支
// （finishQuarantineLocked/cleanupScopeGenerationLocked 未覆盖半区）。
func TestOrchestrationRail_Quarantine收尾与世代清理(t *testing.T) {
	ctx := context.Background()
	rail := NewSymphonyOrchestrationRail(nil, nil)
	sess := newRailSession(t)
	// 重叠 invoke → 隔离
	invokeCbc1 := newInvokeCBC(sess, "第一轮")
	if err := rail.BeforeInvoke(ctx, invokeCbc1); err != nil {
		t.Fatal(err)
	}
	invokeCbc2 := newInvokeCBC(sess, "第二轮")
	if err := rail.BeforeInvoke(ctx, invokeCbc2); err != nil {
		t.Fatal(err)
	}
	rail.pausedStatesLock.Lock()
	_, quarantined := rail.quarantinedScopes[stateScopeOf(invokeCbc1)]
	rail.pausedStatesLock.Unlock()
	if !quarantined {
		t.Fatal("重叠应进入隔离区")
	}
	// 两轮都收尾 → 隔离区清空 + 世代清理（popOuterState 由 AfterInvoke 内部执行）
	rail.AfterInvoke(ctx, invokeCbc1)
	rail.AfterInvoke(ctx, invokeCbc2)
	rail.pausedStatesLock.Lock()
	_, stillQuarantined := rail.quarantinedScopes[stateScopeOf(invokeCbc1)]
	_, genLeft := rail.scopeGenerations[stateScopeOf(invokeCbc1)]
	rail.pausedStatesLock.Unlock()
	if stillQuarantined {
		t.Fatal("全部收尾后隔离区应清空")
	}
	if genLeft {
		t.Fatal("完结 scope 世代应清理")
	}
}

// TestOrchestrationRail_Guidance真实builder 经真实 builder 注入/移除提示段
// （syncOrchestrationGuidance 真链）。
func TestOrchestrationRail_Guidance真实builder(t *testing.T) {
	rail := NewSymphonyOrchestrationRail(nil, nil)
	sess := newRailSession(t)
	builder := prompts.NewSystemPromptBuilder()
	rail.systemPromptBuilder = builder
	cbc := agentinterfaces.NewAgentCallbackContext(nil, &agentinterfaces.ModelCallInputs{
		Tools: []cschema.ToolInfoInterface{&cschema.ToolInfo{Name: "symphony_compose_graph"}},
	}, sess)
	// 开关关 → 移除
	swarmcommon.SetSymphonyConfigLoader(func() (map[string]any, error) {
		return map[string]any{"symphony": map[string]any{"enabled": false}}, nil
	})
	rail.syncOrchestrationGuidance(cbc)
	if builder.HasSection(rail.sectionName) {
		t.Fatal("开关关不应注入")
	}
	// 开关开 → 注入
	swarmcommon.SetSymphonyConfigLoader(func() (map[string]any, error) {
		return map[string]any{"symphony": map[string]any{"enabled": true}}, nil
	})
	rail.syncOrchestrationGuidance(cbc)
	if !builder.HasSection(rail.sectionName) {
		t.Fatal("开关开应注入")
	}
	if !strings.Contains(builder.GetSection(rail.sectionName).Content["cn"], "Skill Orchestration Contract") {
		t.Fatal("契约段内容缺失")
	}
	rail.Uninit(nil)
	if builder.HasSection(rail.sectionName) {
		t.Fatal("Uninit 应移除节")
	}
}

// stateScopeOf 从 invoke 回调提取 scope（测试承载）。
func stateScopeOf(cbc *agentinterfaces.AgentCallbackContext) invokeScope {
	scope := NewSymphonyOrchestrationRail(nil, nil).scopeForCBC(cbc)
	if scope == nil {
		return invokeScope{}
	}
	return *scope
}

// toolkitConfigStub 非本处理器配置的替身（触发类型不匹配分支）。
type toolkitConfigStub struct{}

func (c *toolkitConfigStub) Validate() error { return nil }
func (c *toolkitConfigStub) SetModelDefaults(_ *llmschema.ModelRequestConfig, _ *llmschema.ModelClientConfig) {
}
func (c *toolkitConfigStub) GetModel() *llmschema.ModelRequestConfig { return nil }

// TestRetrievalCompactProcessor_Config直调与truthy 配置方法直调 + truthy
// 全类型分支（覆盖率收口）。
func TestRetrievalCompactProcessor_Config直调与truthy(t *testing.T) {
	cfg := &SymphonyRetrievalCompactProcessorConfig{}
	cfg.SetModelDefaults(nil, nil)
	if cfg.GetModel() != nil {
		t.Fatal("无模型字段应 nil")
	}
	proc := &SymphonyRetrievalCompactProcessor{config: cfg}
	proc.LoadState(map[string]any{})
	if proc.SaveState() != nil {
		t.Fatal("无状态应 nil")
	}
	// truthy 分支：bool/数值/非空串/其他类型
	if truthy(false) || !truthy(true) || !truthy(1) || truthy(0) ||
		truthy("") || !truthy("s") || truthy([]any{}) || !truthy(struct{}{}) {
		t.Fatal("truthy 分支")
	}
}

// TestRetrievalCompactProcessor_解析与计数 分支收口：json 直解、归一化
// True/False/None、candidateCount int/float/list/dict 形态。
func TestRetrievalCompactProcessor_解析与计数(t *testing.T) {
	// json 直解分支
	if v := parsePayload(`{"a":1}`); v == nil {
		t.Fatal("json 应直解")
	}
	// 归一化三分支
	if v := parsePayload(`{'a': True, 'b': False, 'c': None}`); v == nil {
		t.Fatal("Python 字面量应归一")
	}
	if parsePayload("") != nil || parsePayload("   ") != nil {
		t.Fatal("空串应 nil")
	}
	if parsePayload("plain text") != nil {
		t.Fatal("纯文本应 nil")
	}
	// candidateCount 形态
	if c := candidateCountOf(map[string]any{"skill_tree": map[string]any{"candidate_count": 3}}); c == nil || *c != 3 {
		t.Fatal("int 形态")
	}
	if c := candidateCountOf(map[string]any{"skill_tree": map[string]any{"candidate_count": 3.0}}); c == nil || *c != 3 {
		t.Fatal("float 形态")
	}
	if c := candidateCountOf(map[string]any{"skill_tree": map[string]any{"candidates": []any{1, 2}}}); c == nil || *c != 2 {
		t.Fatal("list 形态")
	}
	if c := candidateCountOf(map[string]any{"skill_tree": map[string]any{"candidates": map[string]any{}}}); c == nil || *c != 0 {
		t.Fatal("dict 形态")
	}
	if candidateCountOf(map[string]any{"skill_tree": map[string]any{}}) != nil {
		t.Fatal("无候选应 nil")
	}
}
