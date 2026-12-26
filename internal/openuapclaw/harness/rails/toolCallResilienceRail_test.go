package rails

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	cschema "github.com/uapclaw/uapclaw-go/internal/common/schema"
	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
)

// ──────────────────────────── 结构体 ────────────────────────────

// resilienceFakeAbilityManager 测试用能力管理器桩，仅 Get 有真实行为。
type resilienceFakeAbilityManager struct {
	agentinterfaces.AbilityManagerInterface
	// abilities 工具名 → 卡片
	abilities map[string]*tool.ToolCard
}

// Get 返回预置卡片。
func (m *resilienceFakeAbilityManager) Get(name string) cschema.Ability {
	if card, ok := m.abilities[name]; ok {
		return card
	}
	return nil
}

// resilienceFakeAgent 测试用 Agent 桩，携带自定义能力管理器。
type resilienceFakeAgent struct {
	fakeBaseAgent
	mgr agentinterfaces.AbilityManagerInterface
}

// AbilityManager 返回预置能力管理器。
func (f *resilienceFakeAgent) AbilityManager() agentinterfaces.AbilityManagerInterface { return f.mgr }

// ──────────────────────────── 导出函数 ────────────────────────────

// newResilienceRail 创建默认预算（3 次）的 rail。
func newResilienceRail(t *testing.T) *ToolCallResilienceRail {
	t.Helper()
	rail, err := NewToolCallResilienceRail(DefaultMaxAttempts)
	require.NoError(t, err)
	return rail
}

// newResilienceCtx 构造带 ToolCallInputs 的回调上下文。
func newResilienceCtx(t *testing.T, agent agentinterfaces.BaseAgent, toolName string, toolResult any) *agentinterfaces.AgentCallbackContext {
	t.Helper()
	inputs := &agentinterfaces.ToolCallInputs{
		ToolCall:   &llmschema.ToolCall{Name: toolName, ID: "call-1"},
		ToolName:   toolName,
		ToolResult: toolResult,
	}
	return agentinterfaces.NewAgentCallbackContext(agent, inputs, nil)
}

// makeCard 构造指定幂等性的工具卡片。
func makeCard(name string, idempotent bool) *tool.ToolCard {
	return &tool.ToolCard{
		BaseCard:   cschema.BaseCard{ID: "card-" + name, Name: name},
		Idempotent: idempotent,
	}
}

// ──────────────────────────── 测试 ────────────────────────────

// TestToolCallResilienceRail_构造校验 max_attempts<1 报错
func TestToolCallResilienceRail_构造校验(t *testing.T) {
	t.Parallel()
	_, err := NewToolCallResilienceRail(0)
	require.Error(t, err)
	_, err = NewToolCallResilienceRail(1)
	require.NoError(t, err)
}

// TestToolCallResilienceRail_非幂等跳过 注册卡片 idempotent=false 的工具不重试
func TestToolCallResilienceRail_非幂等跳过(t *testing.T) {
	t.Parallel()
	rail := newResilienceRail(t)
	agent := &resilienceFakeAgent{
		fakeBaseAgent: *newFakeBaseAgent(),
		mgr: &resilienceFakeAbilityManager{
			abilities: map[string]*tool.ToolCard{"write_file": makeCard("write_file", false)},
		},
	}
	cbc := newResilienceCtx(t, agent, "write_file", nil)

	require.NoError(t, rail.OnToolException(context.Background(), cbc))
	// 未请求重试；tool_result 已补齐错误形态
	assert.Nil(t, cbc.ConsumeRetryRequest())
	result, ok := cbc.Inputs().(*agentinterfaces.ToolCallInputs)
	require.True(t, ok)
	m, ok := result.ToolResult.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, false, m["success"])
	assert.NotEmpty(t, m["error"])
}

// TestToolCallResilienceRail_无注册卡片视为可重试 未注册卡片按标记匹配后请求重试
func TestToolCallResilienceRail_无注册卡片视为可重试(t *testing.T) {
	t.Parallel()
	rail := newResilienceRail(t)
	agent := &resilienceFakeAgent{
		fakeBaseAgent: *newFakeBaseAgent(),
		mgr:           &resilienceFakeAbilityManager{abilities: map[string]*tool.ToolCard{}},
	}
	cbc := newResilienceCtx(t, agent, "grep", nil)
	cbc.SetException(fmt.Errorf("call timed out after 30s"))

	require.NoError(t, rail.OnToolException(context.Background(), cbc))
	assert.NotNil(t, cbc.ConsumeRetryRequest())
}

// TestToolCallResilienceRail_幂等工具重试成功路径 幂等卡片 + 超时错误 → 请求重试
func TestToolCallResilienceRail_幂等工具重试成功路径(t *testing.T) {
	t.Parallel()
	rail := newResilienceRail(t)
	agent := &resilienceFakeAgent{
		fakeBaseAgent: *newFakeBaseAgent(),
		mgr: &resilienceFakeAbilityManager{
			abilities: map[string]*tool.ToolCard{"read_file": makeCard("read_file", true)},
		},
	}
	cbc := newResilienceCtx(t, agent, "read_file", nil)
	cbc.SetException(errors.New("connection reset by peer"))
	cbc.SetRetryAttempt(0)

	require.NoError(t, rail.OnToolException(context.Background(), cbc))
	assert.NotNil(t, cbc.ConsumeRetryRequest())
}

// TestToolCallResilienceRail_不可重试错误不重试 校验类错误（等价 Python 参数/逻辑异常）不重试
func TestToolCallResilienceRail_不可重试错误不重试(t *testing.T) {
	t.Parallel()
	rail := newResilienceRail(t)
	agent := &resilienceFakeAgent{
		fakeBaseAgent: *newFakeBaseAgent(),
		mgr: &resilienceFakeAbilityManager{
			abilities: map[string]*tool.ToolCard{"read_file": makeCard("read_file", true)},
		},
	}
	cbc := newResilienceCtx(t, agent, "read_file", nil)
	cbc.SetException(exception.BuildError(exception.StatusToolCardInvalid, exception.WithMsg("bad path")))

	require.NoError(t, rail.OnToolException(context.Background(), cbc))
	assert.Nil(t, cbc.ConsumeRetryRequest())
}

// TestToolCallResilienceRail_预算耗尽摘要 RetryHistory 注入后构造 Retry Summary 并改写 ToolMsg
func TestToolCallResilienceRail_预算耗尽摘要(t *testing.T) {
	t.Parallel()
	rail := newResilienceRail(t)
	agent := &resilienceFakeAgent{
		fakeBaseAgent: *newFakeBaseAgent(),
		mgr: &resilienceFakeAbilityManager{
			abilities: map[string]*tool.ToolCard{"read_file": makeCard("read_file", true)},
		},
	}
	cbc := newResilienceCtx(t, agent, "read_file", nil)
	cbc.SetException(errors.New("call timed out"))
	cbc.SetRetryAttempt(2) // 第 3 次失败 → 预算耗尽
	cbc.SetInvokeStartTime(100.0)
	cbc.AppendRetryRecord(agentinterfaces.RetryRecord{AttemptIndex: 0, ExceptionType: "TimeoutError", ExceptionMessage: "attempt 1 timed out", Timestamp: 101.0})
	cbc.AppendRetryRecord(agentinterfaces.RetryRecord{AttemptIndex: 1, ExceptionType: "TimeoutError", ExceptionMessage: "attempt 2 timed out", Timestamp: 103.5})

	require.NoError(t, rail.OnToolException(context.Background(), cbc))
	assert.Nil(t, cbc.ConsumeRetryRequest())

	inputs, _ := cbc.Inputs().(*agentinterfaces.ToolCallInputs)
	require.NotNil(t, inputs.ToolMsg)
	assert.Equal(t, "call-1", inputs.ToolMsg.ToolCallID)
	assert.Contains(t, inputs.ToolMsg.Content.Text(), "[Retry Summary] 2 attempt(s) failed")
	assert.Contains(t, inputs.ToolMsg.Content.Text(), "total elapsed: 3.5s")
	assert.Contains(t, inputs.ToolMsg.Content.Text(), "Attempt 1: TimeoutError - attempt 1 timed out")

	m, ok := inputs.ToolResult.(map[string]any)
	require.True(t, ok)
	assert.Contains(t, m["error"], "[Retry Summary]")
}

// TestToolCallResilienceRail_无历史预算耗尽无摘要 RetryHistory 为空时仅放弃不构造摘要
func TestToolCallResilienceRail_无历史预算耗尽无摘要(t *testing.T) {
	t.Parallel()
	rail := newResilienceRail(t)
	agent := &resilienceFakeAgent{
		fakeBaseAgent: *newFakeBaseAgent(),
		mgr: &resilienceFakeAbilityManager{
			abilities: map[string]*tool.ToolCard{"read_file": makeCard("read_file", true)},
		},
	}
	cbc := newResilienceCtx(t, agent, "read_file", nil)
	cbc.SetException(errors.New("call timed out"))
	cbc.SetRetryAttempt(2)

	require.NoError(t, rail.OnToolException(context.Background(), cbc))
	inputs, _ := cbc.Inputs().(*agentinterfaces.ToolCallInputs)
	assert.Nil(t, inputs.ToolMsg)
	assert.Nil(t, cbc.ConsumeRetryRequest())
}

// TestToolCallResilienceRail_BeforeToolCall重置计数 重置 per-invoke 计数
func TestToolCallResilienceRail_BeforeToolCall重置计数(t *testing.T) {
	t.Parallel()
	rail := newResilienceRail(t)
	rail.invokeRetryCount = 2
	require.NoError(t, rail.BeforeToolCall(context.Background(), nil))
	assert.Equal(t, 0, rail.invokeRetryCount)
}

// TestToolCallResilienceRail_空工具名与空Agent 空工具名/无 agent 不判非幂等直接走分类
func TestToolCallResilienceRail_空工具名与空Agent(t *testing.T) {
	t.Parallel()
	rail := newResilienceRail(t)
	// 空工具名：未注册卡片 → 按 exception 分类
	cbc := newResilienceCtx(t, nil, "", nil)
	cbc.SetException(errors.New("call timed out"))
	require.NoError(t, rail.OnToolException(context.Background(), cbc))
	assert.NotNil(t, cbc.ConsumeRetryRequest())
}

// TestToolCallResilienceRail_AbilityExecutionError文本提取 错误文本取自 ToolMessage
func TestToolCallResilienceRail_AbilityExecutionError文本提取(t *testing.T) {
	t.Parallel()
	rail := newResilienceRail(t)
	agent := &resilienceFakeAgent{
		fakeBaseAgent: *newFakeBaseAgent(),
		mgr: &resilienceFakeAbilityManager{
			abilities: map[string]*tool.ToolCard{"grep": makeCard("grep", true)},
		},
	}
	cbc := newResilienceCtx(t, agent, "grep", nil)
	cbc.SetException(fmt.Errorf("tool transport failed: session terminated"))

	require.NoError(t, rail.OnToolException(context.Background(), cbc))
	inputs, _ := cbc.Inputs().(*agentinterfaces.ToolCallInputs)
	m, ok := inputs.ToolResult.(map[string]any)
	require.True(t, ok)
	assert.Contains(t, m["error"], "session terminated")
	assert.NotNil(t, cbc.ConsumeRetryRequest())
}


