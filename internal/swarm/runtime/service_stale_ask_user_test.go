package runtime

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	sessionpkg "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/session"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// staleAskUserRequest 构造陈旧 ask_user 答案请求（chat.send + answers）。
// Python: InteractionAnswerInput(ResumesInterruptedTurn) → chat.send。
func staleAskUserRequest(stream bool) *schema.AgentRequest {
	sid := "s1"
	raw, _ := json.Marshal(map[string]any{
		"mode":                      "agent.work.normal",
		"query":                     "",
		"source":                    "ask_user_interrupt",
		"request_id":                "old-ask-1",
		"answers":                   []any{map[string]any{"request_id": "old-ask-1", "answer": "是"}},
		"is_stream":                 stream,
		"supports_user_interaction": true,
	})
	return &schema.AgentRequest{
		RequestID: "req-stale-1",
		ChannelID: "web",
		SessionID: &sid,
		ReqMethod: schema.ReqMethodChatSend,
		Params:    raw,
		IsStream:  stream,
	}
}

// TestIsStaleAskUserAnswer 陈旧答案判定：source=ask_user_interrupt + 非空 answers。
// Python: service.py:3618-3626 _is_stale_ask_user_answer
func TestIsStaleAskUserAnswer(t *testing.T) {
	require.False(t, isStaleAskUserAnswer(nil))
	require.False(t, isStaleAskUserAnswer(map[string]any{"source": "ask_user_interrupt"}))
	require.False(t, isStaleAskUserAnswer(map[string]any{
		"source": "ask_user_interrupt", "answers": []any{},
	}))
	require.False(t, isStaleAskUserAnswer(map[string]any{
		"source": "permission_interrupt", "answers": []any{map[string]any{"answer": "ok"}},
	}))
	require.True(t, isStaleAskUserAnswer(map[string]any{
		"source": " ask_user_interrupt ", "answers": []any{map[string]any{"answer": "ok"}},
	}))
	require.True(t, isStaleAskUserAnswer(map[string]any{
		"source": "ask_user_interrupt", "answers": []string{"ok"},
	}))
}

// TestDeferStaleAskUserToChat 降级条件：无控制目标 + 无协调器记录/全部终态。
// Python: service.py:3628-3653 _defer_stale_ask_user_to_chat
func TestDeferStaleAskUserToChat(t *testing.T) {
	t.Run("无协调器记录→降级", func(t *testing.T) {
		rt := NewAgentRuntime(AgentRuntimeDeps{
			Coordinator: &fakeCoordinator{recorder: &cleanupRecorder{}},
		})
		require.True(t, rt.DeferStaleAskUserToChat(staleAskUserRequest(true)))
	})

	t.Run("控制目标命中→不降级", func(t *testing.T) {
		rt := NewAgentRuntime(AgentRuntimeDeps{
			Coordinator: &fakeCoordinator{recorder: &cleanupRecorder{}, controlTarget: true},
		})
		require.False(t, rt.DeferStaleAskUserToChat(staleAskUserRequest(true)))
	})

	t.Run("运行中执行→不降级", func(t *testing.T) {
		rt := NewAgentRuntime(AgentRuntimeDeps{
			Coordinator: &fakeCoordinator{
				recorder: &cleanupRecorder{},
				snapshot: &sessionpkg.RuntimeSessionSnapshot{Executions: []sessionpkg.SessionExecutionSnapshot{
					{State: sessionpkg.SessionExecutionStateRunning},
				}},
			},
		})
		require.False(t, rt.DeferStaleAskUserToChat(staleAskUserRequest(true)))
	})

	t.Run("等待控制执行→不降级", func(t *testing.T) {
		rt := NewAgentRuntime(AgentRuntimeDeps{
			Coordinator: &fakeCoordinator{
				recorder: &cleanupRecorder{},
				snapshot: &sessionpkg.RuntimeSessionSnapshot{Executions: []sessionpkg.SessionExecutionSnapshot{
					{State: sessionpkg.SessionExecutionStateWaitingForControl},
				}},
			},
		})
		require.False(t, rt.DeferStaleAskUserToChat(staleAskUserRequest(true)))
	})

	t.Run("全部终态→降级", func(t *testing.T) {
		rt := NewAgentRuntime(AgentRuntimeDeps{
			Coordinator: &fakeCoordinator{
				recorder: &cleanupRecorder{},
				snapshot: &sessionpkg.RuntimeSessionSnapshot{Executions: []sessionpkg.SessionExecutionSnapshot{
					{State: sessionpkg.SessionExecutionStateSucceeded},
					{State: sessionpkg.SessionExecutionStateCancelled},
				}},
			},
		})
		require.True(t, rt.DeferStaleAskUserToChat(staleAskUserRequest(true)))
	})

	t.Run("非陈旧答案→不降级", func(t *testing.T) {
		rt := NewAgentRuntime(AgentRuntimeDeps{
			Coordinator: &fakeCoordinator{recorder: &cleanupRecorder{}},
		})
		req := staleAskUserRequest(true)
		req.Params = []byte(`{"mode":"agent.work.normal","query":"hi"}`)
		require.False(t, rt.DeferStaleAskUserToChat(req))
	})
}

// TestEffectiveSessionWorkKindOf 陈旧答案 CONTROL_INPUT → CHAT_STREAM/CHAT_UNARY。
// Python: service.py:1726 / :2254
func TestEffectiveSessionWorkKindOf(t *testing.T) {
	rt := NewAgentRuntime(AgentRuntimeDeps{
		Coordinator: &fakeCoordinator{recorder: &cleanupRecorder{}},
	})
	streamReq := staleAskUserRequest(true)
	got := rt.EffectiveSessionWorkKindOf(streamReq)
	require.NotNil(t, got)
	require.Equal(t, sessionpkg.SessionWorkKindChatStream, *got)

	unaryReq := staleAskUserRequest(false)
	got = rt.EffectiveSessionWorkKindOf(unaryReq)
	require.NotNil(t, got)
	require.Equal(t, sessionpkg.SessionWorkKindChatUnary, *got)

	// 有控制目标 → 保留 CONTROL_INPUT
	rtActive := NewAgentRuntime(AgentRuntimeDeps{
		Coordinator: &fakeCoordinator{recorder: &cleanupRecorder{}, controlTarget: true},
	})
	got = rtActive.EffectiveSessionWorkKindOf(streamReq)
	require.NotNil(t, got)
	require.Equal(t, sessionpkg.SessionWorkKindControlInput, *got)
}

// TestStreamInteractionAnswer_陈旧答案走普通流 旧答案不进控制车道（避免被拒丢答案）。
// Python: service.py:2068 and not self._defer_stale_ask_user_to_chat
func TestStreamInteractionAnswer_陈旧答案走普通流(t *testing.T) {
	agent := &recordingChatAgent{}
	rt := NewAgentRuntime(AgentRuntimeDeps{
		Prepare: func(context.Context, *schema.AgentRequest, string, map[string]any, string) (string, string, ChatAgentPort, error) {
			return "agent", "", agent, nil
		},
		Coordinator: &fakeCoordinator{recorder: &cleanupRecorder{}},
	})
	req := staleAskUserRequest(true)
	err := rt.StreamInteractionAnswer(context.Background(), req, func(*RuntimeEvent) bool { return true })
	require.NoError(t, err)
	require.Equal(t, 1, agent.executeCalls, "陈旧答案应降级走普通流")
	require.Equal(t, 0, agent.processCalls)
}

// TestStreamInteractionAnswer_有控制目标走控制车道 活跃目标仍进控制流。
func TestStreamInteractionAnswer_有控制目标走控制车道(t *testing.T) {
	agent := &recordingChatAgent{}
	rt := NewAgentRuntime(AgentRuntimeDeps{
		Prepare: func(context.Context, *schema.AgentRequest, string, map[string]any, string) (string, string, ChatAgentPort, error) {
			return "agent", "", agent, nil
		},
		Coordinator: &fakeCoordinator{recorder: &cleanupRecorder{}, controlTarget: true},
	})
	req := staleAskUserRequest(true)
	err := rt.StreamInteractionAnswer(context.Background(), req, func(*RuntimeEvent) bool { return true })
	require.Error(t, err, "fake DeliverControlStream 应被调用并返回错误")
	require.Equal(t, 0, agent.executeCalls, "有控制目标不应降级普通流")
}
