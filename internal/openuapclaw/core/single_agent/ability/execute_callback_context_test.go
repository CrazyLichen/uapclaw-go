package ability

import (
	"context"
	"testing"

	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
)

// callbackSpyTool 记录是否被注入回调上下文。
type callbackSpyTool struct {
	// card 工具卡片
	card *tool.ToolCard
	// accepts 是否声明需要回调上下文
	accepts bool
	// accepted 实际是否收到回调上下文
	accepted bool
	// gotExtra 收到的 extra 内容
	gotExtra map[string]any
}

// Card 返回工具卡片。
func (c *callbackSpyTool) Card() *tool.ToolCard { return c.card }

// GetCallTimeout 让测试替身满足 Tool 接口，沿用卡片级策略。
func (c *callbackSpyTool) GetCallTimeout(inputs map[string]any, defaultTimeout float64) float64 {
	return tool.BaseCallTimeout(inputs, defaultTimeout)
}

// AcceptsToolCallbackContext 声明是否需要回调上下文。
func (c *callbackSpyTool) AcceptsToolCallbackContext() bool { return c.accepts }

// Invoke 记录注入结果。
func (c *callbackSpyTool) Invoke(_ context.Context, _ map[string]any, opts ...tool.ToolOption) (map[string]any, error) {
	options := &tool.ToolCallOptions{}
	for _, opt := range opts {
		opt(options)
	}
	if options.CallbackContext != nil {
		c.accepted = true
		c.gotExtra = options.CallbackContext.Extra()
	}
	return map[string]any{"ok": true}, nil
}

// Stream 不支持流式。
func (c *callbackSpyTool) Stream(_ context.Context, _ map[string]any, _ ...tool.ToolOption) (<-chan tool.StreamChunk, error) {
	return nil, tool.ErrStreamNotSupported
}

// TestExecuteTool_注入回调上下文 验证声明 acceptor 的工具收到回调上下文。
func TestExecuteTool_注入回调上下文(t *testing.T) {
	card := tool.NewToolCard("spy_tool", "回调上下文工具", nil, nil)
	spy := &callbackSpyTool{card: card, accepts: true}
	am := NewAbilityManager(newTestResourceMgr(map[string]tool.Tool{card.ID: spy}, nil, nil))
	am.Add(card)

	cbc := interfaces.NewAgentCallbackContext(nil, &interfaces.InvokeInputs{}, nil)
	cbc.SetExtra("mark", "1")

	_, err := am.executeSingleToolCall(context.Background(), cbc,
		llmschema.NewToolCall("c1", "spy_tool", `{}`), nil, "")
	if err != nil {
		t.Fatalf("不应报错: %v", err)
	}
	if !spy.accepted {
		t.Fatal("实现 CallbackContextAcceptor 的工具应收到回调上下文")
	}
	if spy.gotExtra["mark"] != "1" {
		t.Fatalf("extra 应透传，got %v", spy.gotExtra)
	}
}

// TestExecuteTool_普通工具不注入 验证未声明的工具拿不到回调上下文。
func TestExecuteTool_普通工具不注入(t *testing.T) {
	card := tool.NewToolCard("plain_tool", "普通工具", nil, nil)
	spy := &callbackSpyTool{card: card, accepts: false}
	am := NewAbilityManager(newTestResourceMgr(map[string]tool.Tool{card.ID: spy}, nil, nil))
	am.Add(card)

	cbc := interfaces.NewAgentCallbackContext(nil, &interfaces.InvokeInputs{}, nil)
	_, err := am.executeSingleToolCall(context.Background(), cbc,
		llmschema.NewToolCall("c2", "plain_tool", `{}`), nil, "")
	if err != nil {
		t.Fatalf("不应报错: %v", err)
	}
	if spy.accepted {
		t.Fatal("未声明 acceptor 的工具不应收到回调上下文")
	}
}

// TestRailedExecute_按ID跳过标记生效 回归钉（skill 交付审查修复）：
// before hook 写 _skip_tool_calls 按 ID map（Python ability_manager.py:1358-1366
// 主分支）时，执行器按 tool_call_id pop 命中 → 返回预设 tool_result/tool_msg，
// 真工具不执行；修复前执行器只查 _skip_tool 标量，门控永不命中。
func TestRailedExecute_按ID跳过标记生效(t *testing.T) {
	card := tool.NewToolCard("spy_tool", "回调上下文工具", nil, nil)
	spy := &callbackSpyTool{card: card, accepts: true}
	am := NewAbilityManager(newTestResourceMgr(map[string]tool.Tool{card.ID: spy}, nil, nil))
	am.Add(card)

	parent := interfaces.NewAgentCallbackContext(nil, &interfaces.InvokeInputs{}, nil)
	parent.SetExtra("_skip_tool_calls", map[string]bool{"c1": true})
	toolCall := llmschema.NewToolCall("c1", "spy_tool", `{}`)
	toolCtx := parent.ForkForToolCall(toolCall)
	inputs := toolCtx.Inputs().(*interfaces.ToolCallInputs)
	presetMsg := llmschema.NewToolMessage("c1", `{"success":false,"reason":"symphony_input_required"}`)
	inputs.ToolResult = map[string]any{"success": false, "reason": "symphony_input_required"}
	inputs.ToolMsg = presetMsg

	res := am.railedExecuteSingleToolCall(context.Background(), toolCtx, toolCall, nil, "")
	if spy.accepted {
		t.Fatal("按 ID 命中跳过标记时工具不应被执行")
	}
	if res.Result == nil || res.ToolMsg != presetMsg {
		t.Fatalf("应返回 before hook 预设的结果，got result=%v", res.Result)
	}
	// pop 空后整键清除（Python :1363-1365）
	if _, exists := toolCtx.GetExtra("_skip_tool_calls"); exists {
		t.Fatal("per-ID map pop 空后应整键清除")
	}
}

// TestRailedExecute_非本工具ID不跳过 其他 ID 的跳过标记不影响本调用。
func TestRailedExecute_非本工具ID不跳过(t *testing.T) {
	card := tool.NewToolCard("spy_tool", "回调上下文工具", nil, nil)
	spy := &callbackSpyTool{card: card, accepts: true}
	am := NewAbilityManager(newTestResourceMgr(map[string]tool.Tool{card.ID: spy}, nil, nil))
	am.Add(card)

	parent := interfaces.NewAgentCallbackContext(nil, &interfaces.InvokeInputs{}, nil)
	parent.SetExtra("_skip_tool_calls", map[string]bool{"other": true})
	toolCall := llmschema.NewToolCall("c2", "spy_tool", `{}`)
	toolCtx := parent.ForkForToolCall(toolCall)

	am.railedExecuteSingleToolCall(context.Background(), toolCtx, toolCall, nil, "")
	if !spy.accepted {
		t.Fatal("非本工具 ID 不应触发跳过，工具应正常执行")
	}
}
