//go:build integration

package mockllm

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	model_clients "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

// MockClientUsageSuite usage/cost 字段写入的集成测试套件。
type MockClientUsageSuite struct {
	suite.Suite
}

// TestMockClientUsageSuite 运行 usage/cost 字段写入的集成测试套件。
func TestMockClientUsageSuite(t *testing.T) {
	suite.Run(t, new(MockClientUsageSuite))
}

// TestBuildAssistantMessage_UsageCost 验证 MockResponse usage/cost 字段写入 UsageMetadata。
func (s *MockClientUsageSuite) TestBuildAssistantMessage_UsageCost() {
	m := &MockModelClient{}
	msg := m.buildAssistantMessage(MockResponse{
		Text: "ok", InputTokens: 10, OutputTokens: 5, TotalTokens: 15,
		CacheReadTokens: 3, CacheWriteTokens: 2, ReasoningTokens: 1,
		InputCost: 0.01, OutputCost: 0.02, TotalCost: 0.03,
	})
	u := msg.UsageMetadata
	require.NotNil(s.T(), u)
	require.Equal(s.T(), 10, u.InputTokens)
	require.Equal(s.T(), 5, u.OutputTokens)
	require.Equal(s.T(), 15, u.TotalTokens)
	require.NotNil(s.T(), u.CacheReadTokens)
	require.Equal(s.T(), 3, *u.CacheReadTokens)
	require.NotNil(s.T(), u.CacheWriteTokens)
	require.Equal(s.T(), 2, *u.CacheWriteTokens)
	require.NotNil(s.T(), u.ReasoningTokens)
	require.Equal(s.T(), 1, *u.ReasoningTokens)
	require.Equal(s.T(), 0.01, u.InputCost)
	require.Equal(s.T(), 0.02, u.OutputCost)
	require.Equal(s.T(), 0.03, u.TotalCost)
}

// TestStream_UsageCost 验证 Stream 路径也携带 usage/cost。
func (s *MockClientUsageSuite) TestStream_UsageCost() {
	m := NewMockModelClient(MockResponse{
		Text: "ok", InputTokens: 12, OutputTokens: 8, TotalTokens: 20,
		InputCost: 0.02, OutputCost: 0.04, TotalCost: 0.06,
	})
	ch, err := m.Stream(context.Background(), model_clients.MessagesParam{})
	require.NoError(s.T(), err)
	var gotUsage *llmschema.UsageMetadata
	for chunk := range ch {
		if chunk.UsageMetadata != nil {
			gotUsage = chunk.UsageMetadata
		}
	}
	require.NotNil(s.T(), gotUsage)
	require.Equal(s.T(), 12, gotUsage.InputTokens)
	require.Equal(s.T(), 8, gotUsage.OutputTokens)
	require.Equal(s.T(), 0.06, gotUsage.TotalCost)
}
