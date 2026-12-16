//go:build integration

package harness_test

import (
	"testing"
	"time"

	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	hconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/harness_config"
	"github.com/uapclaw/uapclaw-go/tests/integration/mockllm"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"

	"github.com/stretchr/testify/suite"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ReactLatencyMetricsITest 22.5 时延指标集成：真实 DeepAgent → ReAct 流式链，
// 断言 llm_usage 帧带 perf_metrics 子对象且 usage_metadata 回填三态正确。
// spec: docs/superpowers/specs/2026-12-16-22.5-latency-metrics-design.md §6
type ReactLatencyMetricsITest struct {
	isuite.AgentSuite
}

// ──────────────────────────── 导出函数 ────────────────────────────

func TestReactLatencyMetricsITest(t *testing.T) {
	suite.Run(t, new(ReactLatencyMetricsITest))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// TestStreamingTurnEmitsPerfMetrics 流式轮：mockllm 多 chunk 脚本（reasoning +
// content ×2，末 chunk 带 OutputTokens=3），GapBetween 拉开首末 token 时间戳，
// 消费流帧后断言：
//  1. 存在 llm_usage 帧，payload 含嵌套 perf_metrics（D-22.5-1）；
//  2. perf_metrics 三键均为正数；
//  3. usage_metadata 带 ttft_seconds / total_latency（>0）与 inter_token_latency_ms。
func (s *ReactLatencyMetricsITest) TestStreamingTurnEmitsPerfMetrics() {
	ctx := s.Ctx

	usage := &llmschema.UsageMetadata{ModelName: "mock-model", OutputTokens: 3}
	s.MockLLM.WithStreamScripts(mockllm.StreamChunkScript{
		Chunks: []*llmschema.AssistantMessageChunk{
			llmschema.NewAssistantMessageChunk("", llmschema.WithChunkReasoningContent("think")),
			llmschema.NewAssistantMessageChunk("ans"),
			llmschema.NewAssistantMessageChunk("!", llmschema.WithChunkUsageMetadata(usage)),
		},
		GapBetween: time.Millisecond,
	})

	agent, err := s.NewDeepAgentForTest(ctx, hconfig.CreateDeepAgentParams{
		MaxIterations: 3,
	})
	s.Require().NoError(err)

	ch, err := agent.Stream(ctx, map[string]any{"query": "你好"})
	s.Require().NoError(err)
	s.Require().NotNil(ch)

	var usagePayloads []map[string]any
	for chunk := range ch {
		if os, ok := chunk.(stream.OutputSchema); ok && os.Type == "llm_usage" {
			payload, ok := os.Payload.(map[string]any)
			s.Require().True(ok, "llm_usage payload 应为 map，实际 %T", os.Payload)
			usagePayloads = append(usagePayloads, payload)
		}
	}
	s.Require().NotEmpty(usagePayloads, "应收到至少一帧 llm_usage")

	payload := usagePayloads[0]
	pm, ok := payload["perf_metrics"].(map[string]any)
	s.Require().True(ok, "帧应含嵌套 perf_metrics 子对象（D-22.5-1），实际 %v", payload)
	for _, key := range []string{"ttft_ms", "tpot_ms", "total_latency_ms"} {
		v, ok := pm[key].(float64)
		s.Require().True(ok, "perf_metrics[%s] 应为数值，实际 %v", key, pm[key])
		s.Require().Greater(v, 0.0, "perf_metrics[%s] 应为正数", key)
	}

	um, ok := payload["usage_metadata"].(*llmschema.UsageMetadata)
	if !ok {
		// 跨 JSON 序列化面时是 map；两种承载都断言键
		umMap, ok2 := payload["usage_metadata"].(map[string]any)
		s.Require().True(ok2, "usage_metadata 承载类型异常: %T", payload["usage_metadata"])
		s.Require().Greater(umMap["ttft_seconds"].(float64), 0.0)
		s.Require().Greater(umMap["total_latency"].(float64), 0.0)
		s.Require().NotNil(umMap["inter_token_latency_ms"])
		return
	}
	s.Require().NotNil(um.TtftSeconds)
	s.Require().Greater(*um.TtftSeconds, 0.0)
	s.Require().Greater(um.TotalLatency, 0.0)
	s.Require().NotNil(um.InterTokenLatencyMs)
	s.Require().Nil(um.ReasoningDurationMs, "ReasoningDurationMs 零生产者，不应被赋值")
}
