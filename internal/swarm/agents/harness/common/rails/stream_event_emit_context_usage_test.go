package rails

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	ceiface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/token"
	usage_snapshot "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/usage"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	saconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/config"
	sainterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
)

// ──────────────────────────── 结构体 ────────────────────────────

// usageStubAgent BaseAgent 桩：只实现 Config()，其余方法经嵌入接口转发（不会被调用）。
type usageStubAgent struct {
	sainterfaces.BaseAgent
	cfg sainterfaces.AgentConfig
}

// Config 返回被注入的 AgentConfig。
func (a *usageStubAgent) Config() sainterfaces.AgentConfig { return a.cfg }

// usageStubModelContext ModelContext 桩：emitContextUsage 需要 Statistic 做分类拆分。
type usageStubModelContext struct {
	ceiface.ModelContext
	// stats 返回的上下文统计
	stats ceiface.ContextStats
}

// Statistic 返回注入的统计快照。
func (m *usageStubModelContext) Statistic() *ceiface.ContextStats { return &m.stats }

// TokenCounter 返回 nil：分类计数走字符估算，避免测试依赖 tiktoken 资源。
func (m *usageStubModelContext) TokenCounter() token.TokenCounter { return nil }

// ──────────────────────────── 导出函数 ────────────────────────────

// TestEmitContextUsage_分母取ceConfig分子取总量 验证 context.usage 的口径：
// 分母来自 ContextEngineConfig.ModelContextWindowTokens，分子取 UsageMetadata.TotalTokens。
func TestEmitContextUsage_分母取ceConfig分子取总量(t *testing.T) {
	reactCfg := saconfig.NewReActAgentConfig()
	reactCfg.ModelNameVal = "mock-model"
	reactCfg.ContextEngineConfig.ModelContextWindowTokens = map[string]int{"mock-model": 32000}

	response := llmschema.NewAssistantMessage("ok")
	response.UsageMetadata = &llmschema.UsageMetadata{InputTokens: 8000, OutputTokens: 200, TotalTokens: 8200}
	inputs := &sainterfaces.ModelCallInputs{
		Response: response,
		Messages: []llmschema.BaseMessage{
			llmschema.NewSystemMessage("你是助手"),
			llmschema.NewUserMessage("问题"),
			llmschema.NewAssistantMessage("答复"),
		},
	}

	sess := &fakeSession{}
	cbCtx := sainterfaces.NewAgentCallbackContext(&usageStubAgent{cfg: reactCfg}, inputs, sess)
	cbCtx.SetModelContext(&usageStubModelContext{})

	emitContextUsage(context.Background(), cbCtx)

	require.Len(t, sess.written, 1, "应写入一条 context.usage 事件")
	out, ok := sess.written[0].(*stream.OutputSchema)
	require.True(t, ok, "写入类型应为 *stream.OutputSchema，实际 %T", sess.written[0])
	assert.Equal(t, "context.usage", out.Type)
	// 载荷是 map 形态：结构体会被 ParseStreamChunk 的 map 断言兜成空载荷
	payload, ok := out.Payload.(map[string]any)
	require.True(t, ok, "载荷应为 map 形态的 v1 快照，实际 %T", out.Payload)
	snapshot, err := contextUsageSnapshotFromPayload(payload)
	require.NoError(t, err, "载荷应能还原成快照")
	assert.Equal(t, usage_snapshot.EventTypeContextUsage, snapshot.EventType)
	assert.Equal(t, usage_snapshot.SchemaVersion, snapshot.SchemaVersion)
	assert.Equal(t, usage_snapshot.PhasePostCall, snapshot.Phase)
	require.NotEmpty(t, snapshot.RequestID, "request_id 必填（前端空值会丢弃整条快照）")
	require.NotEmpty(t, snapshot.ProductSessionID, "product_session_id 必填")
	require.NotNil(t, snapshot.ContextWindow.LimitTokens)
	assert.Equal(t, 32000, *snapshot.ContextWindow.LimitTokens, "窗口应取模型映射")
	require.NotNil(t, snapshot.ContextWindow.InputTokens)
	assert.Equal(t, 8000, *snapshot.ContextWindow.InputTokens, "输入量应取 provider 上报的 input_tokens")
	require.NotNil(t, snapshot.ContextWindow.OccupancyRate)
	assert.InDelta(t, 0.25, *snapshot.ContextWindow.OccupancyRate, 1e-6)
	assert.Len(t, snapshot.Parts, 4, "四类用量都应出现")
	// 兜底路径拿不到分节清单（Python legacy rail 同款）：系统消息在 inputs.Messages
	// 里随整体消息一起计入 messages 分类，system_prompt 分类恒为 0；
	// 精确分类由 core 层 engine emit（Task 6）承担。
	assert.Equal(t, 0, snapshot.Parts["system_prompt"].Tokens, "兜底路径 system_prompt 无独立来源")
	assert.Positive(t, snapshot.Parts["messages"].Tokens, "消息分类应有非零值（含系统消息）")
}

// contextUsageSnapshotFromPayload 把 map 载荷还原成快照，便于逐字段断言。
func contextUsageSnapshotFromPayload(payload map[string]any) (usage_snapshot.ContextUsageSnapshot, error) {
	var snapshot usage_snapshot.ContextUsageSnapshot
	raw, err := json.Marshal(payload)
	if err != nil {
		return snapshot, err
	}
	return snapshot, json.Unmarshal(raw, &snapshot)
}

// ──────────────────────────── 三查守卫（24.14b Task 7） ────────────────────────────

// newGuardCBC 构造带响应/归属/请求标识的回调上下文。
func newGuardCBC(sess *fakeSession, response *llmschema.AssistantMessage, attribution map[string]any) *sainterfaces.AgentCallbackContext {
	inputs := &sainterfaces.ModelCallInputs{
		Response:                response,
		ContextUsageAttribution: attribution,
		ContextUsageRequestID:   "req-1",
	}
	return sainterfaces.NewAgentCallbackContext(&usageStubAgent{cfg: saconfig.NewReActAgentConfig()}, inputs, sess)
}

// TestAfterModelCall_Guard_CoreEmitted core 已发完整帧 → rail 不再发
func TestAfterModelCall_Guard_CoreEmitted(t *testing.T) {
	rail := NewJiuClawStreamEventRail()
	sess := &fakeSession{}
	cbc := newGuardCBC(sess, llmschema.NewAssistantMessage("ok"), map[string]any{"product_session_id": "p1"})
	cbc.SetExtra("_context_usage_event_emitted", true)

	require.NoError(t, rail.AfterModelCall(context.Background(), cbc))
	for _, out := range sess.written {
		if schema, ok := out.(*stream.OutputSchema); ok {
			assert.NotEqual(t, usage_snapshot.EventTypeContextUsage, schema.Type, "core 已发帧后 rail 不得再发")
		}
	}
}

// TestAfterModelCall_Guard_ReportOnCBC cbc.report 存在 → 跳过兜底
func TestAfterModelCall_Guard_ReportOnCBC(t *testing.T) {
	rail := NewJiuClawStreamEventRail()
	sess := &fakeSession{}
	cbc := newGuardCBC(sess, llmschema.NewAssistantMessage("ok"), map[string]any{"product_session_id": "p1"})
	cbc.SetExtra("_context_usage_report", &usage_snapshot.ContextWindowTokenReport{})

	require.NoError(t, rail.AfterModelCall(context.Background(), cbc))
	for _, out := range sess.written {
		if schema, ok := out.(*stream.OutputSchema); ok {
			assert.NotEqual(t, usage_snapshot.EventTypeContextUsage, schema.Type)
		}
	}
}

// TestAfterModelCall_Guard_ReportOnInputs inputs.report 存在 → 跳过兜底
func TestAfterModelCall_Guard_ReportOnInputs(t *testing.T) {
	rail := NewJiuClawStreamEventRail()
	sess := &fakeSession{}
	cbc := newGuardCBC(sess, llmschema.NewAssistantMessage("ok"), map[string]any{"product_session_id": "p1"})
	cbc.Inputs().(*sainterfaces.ModelCallInputs).ContextUsageReport = &usage_snapshot.ContextWindowTokenReport{}

	require.NoError(t, rail.AfterModelCall(context.Background(), cbc))
	for _, out := range sess.written {
		if schema, ok := out.(*stream.OutputSchema); ok {
			assert.NotEqual(t, usage_snapshot.EventTypeContextUsage, schema.Type)
		}
	}
}

// TestAfterModelCall_Fallback_Fires 三查全无 → 兜底简化快照 + llm_call_end 信号
func TestAfterModelCall_Fallback_Fires(t *testing.T) {
	rail := NewJiuClawStreamEventRail()
	sess := &fakeSession{}
	cbc := newGuardCBC(sess, llmschema.NewAssistantMessage("回答文本"), map[string]any{"product_session_id": "p1"})
	// 兜底 emitContextUsage 需要 ModelContext（缺则静默早退）
	cbc.SetModelContext(&usageStubModelContext{})

	require.NoError(t, rail.AfterModelCall(context.Background(), cbc))
	types := []string{}
	for _, out := range sess.written {
		if schema, ok := out.(*stream.OutputSchema); ok {
			types = append(types, schema.Type)
		}
	}
	assert.Contains(t, types, "llm_call_end", "应发 llm_call_end 信号")
	assert.Contains(t, types, usage_snapshot.EventTypeContextUsage, "守卫通过应发兜底快照")
}

// TestEmitLLMCallSignal_PromptPreview llm_call_start 携带全量 prompt 预览（图片占位）
func TestEmitLLMCallSignal_PromptPreview(t *testing.T) {
	rail := NewJiuClawStreamEventRail()
	sess := &fakeSession{}
	inputs := &sainterfaces.ModelCallInputs{Messages: []llmschema.BaseMessage{
		llmschema.NewSystemMessage("sys"),
		llmschema.NewUserMessage("data:image/png;base64,xxx"),
	}}
	cbc := sainterfaces.NewAgentCallbackContext(&usageStubAgent{cfg: saconfig.NewReActAgentConfig()}, inputs, sess)

	require.NoError(t, rail.BeforeModelCall(context.Background(), cbc))
	var found bool
	for _, out := range sess.written {
		if schema, ok := out.(*stream.OutputSchema); ok && schema.Type == "llm_call_start" {
			found = true
			payload := schema.Payload.(map[string]any)
			prompt, _ := payload["prompt"].(string)
			assert.Contains(t, prompt, "<system>")
			assert.Contains(t, prompt, "[image]")
		}
	}
	assert.True(t, found, "应发 llm_call_start 信号")
}
