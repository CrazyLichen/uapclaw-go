package server

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/uapclaw/uapclaw-go/internal/swarm/transport"
)

// TestSendPushDelivered_NoTransport 无传输通道时返回 false（对齐 Python send_push 无 ws）。
func TestSendPushDelivered_NoTransport(t *testing.T) {
	s := &AgentServer{}
	require.False(t, s.sendPushDelivered(context.Background(), map[string]any{
		"event_type": "trace.updated",
	}))
}

// TestSendPushDelivered_Success 有传输通道时投递成功并从 Gateway 侧读到 server_push wire。
func TestSendPushDelivered_Success(t *testing.T) {
	ct := transport.NewChannelTransport()
	defer ct.Close()
	s := &AgentServer{transport: ct}

	delivered := s.sendPushDelivered(context.Background(), map[string]any{
		"request_id": "trajectory:sess-A:trace-1:1:0",
		"channel_id": "web",
		"session_id": "sess-A",
		"payload": map[string]any{
			"event_type": "trace.updated",
			"session_id": "sess-A",
			"trace_id":   "trace-1",
			"revision":   1,
		},
		"is_complete": false,
	})
	require.True(t, delivered)

	recvCh, err := ct.Recv()
	require.NoError(t, err)
	select {
	case data := <-recvCh:
		var wire map[string]any
		require.NoError(t, json.Unmarshal(data, &wire))
		body, ok := wire["body"].(map[string]any)
		require.True(t, ok, "wire 应含 body")
		require.Equal(t, "trace.updated", body["event_type"])
		delta, ok := body["delta"].(map[string]any)
		require.True(t, ok, "body 应含 delta")
		require.Equal(t, "trace-1", delta["trace_id"])
	case <-time.After(2 * time.Second):
		t.Fatal("超时未收到 server_push wire")
	}
}

// TestSendPushDelivered_TransportClosed 通道关闭后返回 false（供提示桥重排队）。
func TestSendPushDelivered_TransportClosed(t *testing.T) {
	ct := transport.NewChannelTransport()
	ct.Close()
	s := &AgentServer{transport: ct}
	require.False(t, s.sendPushDelivered(context.Background(), map[string]any{
		"event_type": "trace.updated",
	}))
}

// TestSendPush_SignatureUnchanged SendPush 对外仍恒返回 nil（对齐 Python 仅 warn 不上抛）。
func TestSendPush_SignatureUnchanged(t *testing.T) {
	s := &AgentServer{}
	require.NoError(t, s.SendPush(context.Background(), map[string]any{"event_type": "trace.updated"}))
}
