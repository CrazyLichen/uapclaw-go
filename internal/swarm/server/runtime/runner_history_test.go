package runtime

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interaction"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
)

// TestEmit_历史白名单过滤 emit 下行后仅 chat.final / chat.ask_user_question
// 落历史（delta/error/interaction 等不落——history 重放面即工单可见面）。
func TestEmit_历史白名单过滤(t *testing.T) {
	sink := &recordingSink{}
	r := &DiagnosisRunner{sink: sink, sessions: map[string]interfaces.SessionFacade{}}

	r.emit("req", "ch", "s1", emittedEvent{EventType: "chat.final",
		Payload: map[string]any{"event_type": "chat.final", "content": "方案A"}})
	r.emit("req", "ch", "s1", emittedEvent{EventType: "chat.error",
		Payload: map[string]any{"event_type": "chat.error", "message": "x"}})
	r.emit("req", "ch", "s1", emittedEvent{EventType: "chat.ask_user_question",
		Payload: map[string]any{"event_type": "chat.ask_user_question", "request_id": "r-1", "questions": []any{"q"}}})

	require.Len(t, sink.events, 3, "三类均下行")
	require.Len(t, sink.history, 2, "仅白名单两类落历史")
	assert.Equal(t, "chat.final", sink.history[0]["event_type"])
	assert.Equal(t, "chat.ask_user_question", sink.history[1]["event_type"])
	assert.Equal(t, "s1", sink.history[1]["session_id"], "历史记录携带会话寻址")
}

// TestConsumeStream_断线重弹语义 挂起后历史里最新未配对 ask_user 记录可重放：
// runner 侧保证 emit 的 ask_user payload 含 request_id/questions（前端重弹依据）。
func TestConsumeStream_断线重弹语义(t *testing.T) {
	sink := &recordingSink{}
	r := &DiagnosisRunner{sink: sink, sessions: map[string]interfaces.SessionFacade{}}

	io := interactionFrameForTest("intent_node", "r-9")
	events := consumeWorkflowChunkStream([]any{io})
	require.Len(t, events, 1)
	for _, ev := range events {
		r.emit("req", "ch", "s1", ev)
	}
	require.Len(t, sink.history, 1)
	rec := sink.history[0]
	assert.Equal(t, "chat.ask_user_question", rec["event_type"])
	assert.Equal(t, "intent_node", rec["request_id"], "转换链 request_id=交互 ID（组件寻址锚点）")
	require.NotNil(t, rec["questions"], "重弹依据 questions 必须落历史")
}

// interactionFrameForTest 构造 __interaction__ 输出帧（intent 卡形态）。
func interactionFrameForTest(compID, reqID string) stream.OutputSchema {
	return stream.OutputSchema{
		Type: interaction.InteractionType,
		Payload: interaction.InteractionOutput{
			ID:    compID,
			Value: map[string]any{"request_id": reqID, "questions": []map[string]any{{"question": "q", "header": "h"}}},
		},
	}
}
