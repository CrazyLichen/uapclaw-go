//go:build integration

package mockllm

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	model_clients "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
)

// TestBuildAssistantMessage_UsageCost 验证 MockResponse usage/cost 字段写入 UsageMetadata。
func TestBuildAssistantMessage_UsageCost(t *testing.T) {
	m := &MockModelClient{}
	msg := m.buildAssistantMessage(MockResponse{
		Text: "ok", InputTokens: 10, OutputTokens: 5, TotalTokens: 15,
		CacheReadTokens: 3, CacheWriteTokens: 2, ReasoningTokens: 1,
		InputCost: 0.01, OutputCost: 0.02, TotalCost: 0.03,
	})
	u := msg.UsageMetadata
	require.NotNil(t, u)
	require.Equal(t, 10, u.InputTokens)
	require.Equal(t, 5, u.OutputTokens)
	require.Equal(t, 15, u.TotalTokens)
	require.NotNil(t, u.CacheReadTokens)
	require.Equal(t, 3, *u.CacheReadTokens)
	require.NotNil(t, u.CacheWriteTokens)
	require.Equal(t, 2, *u.CacheWriteTokens)
	require.NotNil(t, u.ReasoningTokens)
	require.Equal(t, 1, *u.ReasoningTokens)
	require.Equal(t, 0.01, u.InputCost)
	require.Equal(t, 0.02, u.OutputCost)
	require.Equal(t, 0.03, u.TotalCost)
}

// TestStream_UsageCost 验证 Stream 路径也携带 usage/cost。
func TestStream_UsageCost(t *testing.T) {
	m := NewMockModelClient(MockResponse{
		Text: "ok", InputTokens: 12, OutputTokens: 8, TotalTokens: 20,
		InputCost: 0.02, OutputCost: 0.04, TotalCost: 0.06,
	})
	ch, err := m.Stream(context.Background(), model_clients.MessagesParam{})
	require.NoError(t, err)
	var gotUsage *llmschema.UsageMetadata
	for chunk := range ch {
		if chunk.UsageMetadata != nil {
			gotUsage = chunk.UsageMetadata
		}
	}
	require.NotNil(t, gotUsage)
	require.Equal(t, 12, gotUsage.InputTokens)
	require.Equal(t, 8, gotUsage.OutputTokens)
	require.Equal(t, 0.06, gotUsage.TotalCost)
}
