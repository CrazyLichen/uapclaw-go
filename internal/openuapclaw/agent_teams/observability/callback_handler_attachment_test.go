package observability

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"

	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	cb "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
	hprompts "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/prompts"
)

// TestAttachmentMarkOf_消息对象与map两种形态 验证 v2 附件历史判据
// （metadata 键 `_openjiuwen_prompt_attachment_history`，callback_handler.py:1716-1729）。
func TestAttachmentMarkOf_消息对象与map两种形态(t *testing.T) {
	base := llmschema.NewSystemMessage("<system-reminder>x</system-reminder>", llmschema.WithMetadata(map[string]any{
		hprompts.MetadataKeyAttachmentHistory: true,
		hprompts.MetadataKeyMode:              hprompts.ModeSnapshot,
	}))
	assert.True(t, isPromptAttachmentHistory(mustMap(base)))
	// 真 system prompt 不标注
	assert.False(t, isPromptAttachmentHistory(map[string]any{"role": "system", "content": "稳定系统提示"}))
	// map 形态
	assert.True(t, isPromptAttachmentHistory(map[string]any{
		"role":    "user",
		"content": "<system-reminder>x</system-reminder>",
		"metadata": map[string]any{
			hprompts.MetadataKeyAttachmentHistory: true,
		},
	}))
	// 非消息类型 / 缺 metadata
	assert.False(t, isPromptAttachmentHistory(map[string]any{"role": "user"}))
}

// mustMap 把 BaseMessage 归一为 map（测试助手）。
func mustMap(msg llmschema.BaseMessage) map[string]any { return llmschema.BaseMessageToMap(msg) }

// TestOnLLMInvokeInput_附件条目带kind标注 验证 v2 结构化输入消息载体：
// 附件历史消息进 gen_ai.input.messages（非 system_instructions），并带
// kind=prompt_attachment_history 标注（callback_handler.py:1747/:1926）。
func TestOnLLMInvokeInput_附件条目带kind标注(t *testing.T) {
	handler, tp, recorder := newTestHandler()
	defer func() { _ = tp.Shutdown(context.Background()) }()

	spanState := InitSpanState()
	ctx := WithSpanState(context.Background(), spanState)

	// 附件历史 system 消息进 input.messages（v2 载体），带 uapclaw.kind 标注
	//（callback_handler.py:1921-1930，Go 键前缀 uapclaw）
	attachSystem := llmschema.NewSystemMessage("<system-reminder>snap</system-reminder>", llmschema.WithMetadata(map[string]any{
		hprompts.MetadataKeyAttachmentHistory: true,
		hprompts.MetadataKeyMode:              hprompts.ModeSnapshot,
	}))
	data := &cb.LLMCallEventData{
		Event:     cb.LLMInvokeInput,
		ModelName: "qwen-max",
		Messages: []any{
			map[string]any{"role": "system", "content": "稳定系统提示"},
			attachSystem,
		},
	}
	handler.OnLLMInvokeInput(ctx, data)

	state := spanState.PopLlmSpanState(true)
	require.NotNil(t, state)
	state.Span.End()

	spans := recorder.Ended()
	require.Len(t, spans, 1)
	attrs := map[string]attribute.Value{}
	for _, kv := range spans[0].Attributes() {
		attrs[string(kv.Key)] = kv.Value
	}
	// 稳定 system prompt 进 system_instructions
	sysRaw := attrs[GenAISystemInstructions].AsString()
	require.NotEmpty(t, sysRaw)
	assert.Contains(t, sysRaw, "稳定系统提示")
	// 附件历史 system 消息保留在 input.messages，带 kind/mode 标注
	inRaw := attrs[GenAIInputMessages].AsString()
	require.NotEmpty(t, inRaw)
	assert.Contains(t, inRaw, "system-reminder")
	assert.Contains(t, inRaw, PromptAttachmentHistoryKind)
	assert.Contains(t, inRaw, "snapshot")
}
