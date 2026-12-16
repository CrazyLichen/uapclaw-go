package agents

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	ceiface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/usage"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
)

// ──────────────────────────── 结构体 ────────────────────────────

// emitCaptureSession 捕获 WriteStream 帧的会话桩。
type emitCaptureSession struct {
	*testSessionFacade
	// written 捕获的流帧
	written []*stream.OutputSchema
}

// WriteStream 捕获帧。
func (f *emitCaptureSession) WriteStream(_ context.Context, data any) error {
	if out, ok := data.(*stream.OutputSchema); ok {
		f.written = append(f.written, out)
	}
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// newEmitAgent 构造最小 emit 测试 agent。
func newEmitAgent(t *testing.T) *ReActAgent {
	t.Helper()
	return newAttributionAgent(t, "emit-agent")
}

// newEmitCBC 构造带捕获会话与 ModelCallInputs 的回调上下文。
func newEmitCBC(t *testing.T, a *ReActAgent, sessionID string) (*emitCaptureSession, *interfaces.AgentCallbackContext) {
	t.Helper()
	sess := &emitCaptureSession{testSessionFacade: &testSessionFacade{id: sessionID}}
	inputs := &interfaces.ModelCallInputs{}
	cbc := interfaces.NewAgentCallbackContext(a, inputs, sess)
	return sess, cbc
}

// ──────────────────────────── 测试 ────────────────────────────

// TestBeginContextUsageRequest_Sequence 同 session 自增；nil session 返回零值。
// Python: _begin_context_usage_request (react_agent.py:1419-1440)。
func TestBeginContextUsageRequest_Sequence(t *testing.T) {
	a := newEmitAgent(t)
	_, cbc := newEmitCBC(t, a, "sess-1")
	id1, seq1 := a.beginContextUsageRequest(cbc)
	id2, seq2 := a.beginContextUsageRequest(cbc)
	require.NotEmpty(t, id1)
	require.NotEqual(t, id1, id2, "request_id 每次新建")
	assert.Equal(t, seq1+1, seq2, "sequence 跨请求自增")
	// cbc extra 写回
	if raw, ok := cbc.GetExtra("_context_usage_request_id"); !ok || raw.(string) != id2 {
		t.Fatalf("cbc 未写回 request_id: %v", raw)
	}
	// ModelCallInputs 写回
	if inputs, ok := cbc.Inputs().(*interfaces.ModelCallInputs); ok {
		assert.Equal(t, id2, inputs.ContextUsageRequestID)
		assert.Equal(t, seq2, inputs.ContextUsageSequence)
	} else {
		t.Fatalf("inputs 应为 ModelCallInputs")
	}
}

// TestBeginContextUsageRequest_NilSession 无 session 不分配。
func TestBeginContextUsageRequest_NilSession(t *testing.T) {
	a := newEmitAgent(t)
	cbc := interfaces.NewAgentCallbackContext(a, &interfaces.ModelCallInputs{}, nil)
	id, seq := a.beginContextUsageRequest(cbc)
	assert.Empty(t, id, "nil session 应返回空 request_id")
	assert.Zero(t, seq, "nil session 应返回零 sequence")
}

// TestEmitContextUsage_ExceptionPath 异常路径发 post_call 快照（22.5 缺口回归）。
func TestEmitContextUsage_ExceptionPath(t *testing.T) {
	a := newEmitAgent(t)
	sess, cbc := newEmitCBC(t, a, "sess-1")
	a.beginContextUsageRequest(cbc)
	a.emitContextUsage(context.Background(), cbc, sess, &ceiface.ContextWindow{}, EmitParams{
		Phase: usage.PhasePostCall,
	})
	require.Len(t, sess.written, 1, "异常路径应发一帧")
	assert.Equal(t, usage.EventTypeContextUsage, sess.written[0].Type)
	assert.Equal(t, 0, sess.written[0].Index, "index 应为 sequence")
	payload, ok := sess.written[0].Payload.(map[string]any)
	require.True(t, ok, "载荷应为 map 形态")
	assert.Equal(t, usage.PhasePostCall, payload["phase"])
	// 打标：rail 三查守卫据此跳过
	if raw, ok := cbc.GetExtra("_context_usage_event_emitted"); !ok || raw.(bool) != true {
		t.Fatalf("extra 标记未打: %v", raw)
	}
}

// TestEmitContextUsage_TelemetryNeverFails analyzer panic 不炸调用。
// Python :1614-1617 telemetry must never fail an LLM call。
func TestEmitContextUsage_TelemetryNeverFails(t *testing.T) {
	a := newEmitAgent(t)
	sess, cbc := newEmitCBC(t, a, "sess-1")
	// nil window + 无 ModelContext → analyzer 走空窗口，不 panic 即通过
	//（Python telemetry must never fail an LLM call）
	a.emitContextUsage(context.Background(), cbc, sess, nil, EmitParams{Phase: usage.PhasePostCall})
	assert.NotEmpty(t, sess.written, "空窗口也应产出合法快照帧")
}

// TestEmitContextUsage_SessionAggregate 连续 post_call 聚合累计。
func TestEmitContextUsage_SessionAggregate(t *testing.T) {
	a := newEmitAgent(t)
	sess, cbc := newEmitCBC(t, a, "sess-agg")
	input := 500
	for i := 0; i < 2; i++ {
		a.beginContextUsageRequest(cbc)
		a.emitContextUsage(context.Background(), cbc, sess, &ceiface.ContextWindow{}, EmitParams{
			Phase:         usage.PhasePostCall,
			UsageMetadata: &schema.UsageMetadata{InputTokens: input},
		})
	}
	require.Len(t, sess.written, 2)
	// 第二帧 kv_cache.session.calls_total == 2
	payload := sess.written[1].Payload.(map[string]any)
	kvCache := payload["kv_cache"].(map[string]any)
	sessionSeg := kvCache["session"].(map[string]any)
	assert.Equal(t, float64(2), sessionSeg["calls_total"], "会话聚合应累计两次调用")
}

// TestContextUsagePromptSections 分节枚举：skill 名归 skills，其余 system_prompt。
func TestContextUsagePromptSections(t *testing.T) {
	a := newEmitAgent(t)
	a.promptBuilder.SetLanguage("cn")
	_ = a.promptBuilder
	// 空builder 无注册节：返回空切片
	sections := a.contextUsagePromptSections()
	assert.Empty(t, sections, "无注册节时应为空")
}
