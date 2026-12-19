//go:build integration

package harness_test

import (
	"testing"

	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	harness "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	commrails "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/rails"

	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	hconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/harness_config"
	"github.com/uapclaw/uapclaw-go/tests/integration/mockllm"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"

	"github.com/stretchr/testify/suite"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ContextUsageEmitITest 24.14b context.usage 完整对齐集成：真实 DeepAgent →
// ReAct engine emit → StreamEventRail 三查守卫，断言：
//   - IT1：context.usage 帧过前端 v1 必填校验字段集 + kv_cache 段存在；
//   - IT2：单轮单帧（core 发过 → rail 不重复发）；
//   - IT3：连续两轮后会话聚合（session_kv_cache.calls_total 随 post_call 累计）；
//   - IT4：22.5 时延链路（llm_usage 帧）与 context.usage 共存不回退。
//
// spec: docs/superpowers/specs/2026-12-30-24.14b-context-usage-alignment-design.md §3.5
type ContextUsageEmitITest struct {
	isuite.AgentSuite
}

// ──────────────────────────── 导出函数 ────────────────────────────

func TestContextUsageEmitITest(t *testing.T) {
	suite.Run(t, new(ContextUsageEmitITest))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// newUsageAgent 创建带 StreamEventRail 的 DeepAgent（守卫生效需 rail 在链上；
// 单帧约束依赖 core 主发 + rail 三查守卫跳过的组合行为）。
func (s *ContextUsageEmitITest) newUsageAgent() (*harness.DeepAgent, error) {
	return s.NewDeepAgentForTest(s.Ctx, hconfig.CreateDeepAgentParams{
		MaxIterations: 3,
		Rails:         []agentinterfaces.AgentRail{commrails.NewJiuClawStreamEventRail()},
	})
}

// collectContextUsageFrames 消费流帧，收集 context.usage 帧与全部帧类型。
func (s *ContextUsageEmitITest) collectContextUsageFrames(ch <-chan stream.Schema) (payloads []map[string]any, types []string) {
	for chunk := range ch {
		os, ok := chunk.(stream.OutputSchema)
		if !ok {
			continue
		}
		types = append(types, os.Type)
		if os.Type == "context.usage" {
			payload, ok := os.Payload.(map[string]any)
			s.Require().True(ok, "context.usage payload 应为 map（ParseStreamChunk 只认 map），实际 %T", os.Payload)
			payloads = append(payloads, payload)
		}
	}
	return payloads, types
}

// TestEmit_IT1_CoreFrameV1Valid 真实一轮流式对话产出合法 v1 快照帧。
func (s *ContextUsageEmitITest) TestEmit_IT1_CoreFrameV1Valid() {
	ctx := s.Ctx
	usage := &llmschema.UsageMetadata{ModelName: "mock-model", InputTokens: 500, OutputTokens: 3}
	s.MockLLM.WithStreamScripts(mockllm.StreamChunkScript{
		Chunks: []*llmschema.AssistantMessageChunk{
			llmschema.NewAssistantMessageChunk("答案"),
			llmschema.NewAssistantMessageChunk("!", llmschema.WithChunkUsageMetadata(usage)),
		},
	})

	railsList := []any{}
	_ = railsList
	agent, err := s.newUsageAgent()
	s.Require().NoError(err)

	ch, err := agent.Stream(ctx, map[string]any{"query": "你好"})
	s.Require().NoError(err)
	payloads, _ := s.collectContextUsageFrames(ch)

	s.Require().NotEmpty(payloads, "engine emit 应产出至少一帧 context.usage")
	payload := payloads[0]
	// 前端 v1 必填字段集：缺任一项前端整条丢弃
	for _, key := range []string{
		"event_type", "schema_version", "phase", "request_id",
		"product_session_id", "context_window", "parts",
	} {
		value, ok := payload[key]
		s.Require().True(ok, "缺 v1 必填字段 %s", key)
		s.Require().NotNil(value, "字段 %s 不应为 nil", key)
	}
	// kv_cache 四段存在（request/session/measurement_cache/context_changes）
	kvCache, ok := payload["kv_cache"].(map[string]any)
	s.Require().True(ok, "kv_cache 应为对象段，实际 %T", payload["kv_cache"])
	for _, seg := range []string{"request", "session", "measurement_cache", "context_changes", "management", "diagnostics"} {
		s.Require().Contains(kvCache, seg, "kv_cache 缺 %s 段", seg)
	}
	// phase=post_call 且 request/sequence 状态机产物
	s.Require().Equal("post_call", payload["phase"])
	s.Require().NotEqual("", payload["request_id"], "request_id 应为状态机 uuid，而非伪值")
}

// TestEmit_IT2_SingleFrame core 发过 → rail 不重复发（单帧约束）。
func (s *ContextUsageEmitITest) TestEmit_IT2_SingleFrame() {
	ctx := s.Ctx
	usage := &llmschema.UsageMetadata{ModelName: "mock-model", InputTokens: 500, OutputTokens: 3}
	s.MockLLM.WithStreamScripts(mockllm.StreamChunkScript{
		Chunks: []*llmschema.AssistantMessageChunk{
			llmschema.NewAssistantMessageChunk("答案", llmschema.WithChunkUsageMetadata(usage)),
		},
	})

	agent, err := s.newUsageAgent()
	s.Require().NoError(err)

	ch, err := agent.Stream(ctx, map[string]any{"query": "你好"})
	s.Require().NoError(err)
	payloads, _ := s.collectContextUsageFrames(ch)

	s.Require().Len(payloads, 1, "单轮应恰好一帧 context.usage（core 主发 + rail 守卫跳过），实际 %d", len(payloads))
}

// TestEmit_IT3_SessionAggregate 连续两轮后 session_kv_cache.calls_total 累计。
func (s *ContextUsageEmitITest) TestEmit_IT3_SessionAggregate() {
	ctx := s.Ctx
	usage := &llmschema.UsageMetadata{ModelName: "mock-model", InputTokens: 500, OutputTokens: 3}
	s.MockLLM.WithStreamScripts(mockllm.StreamChunkScript{
		Chunks: []*llmschema.AssistantMessageChunk{
			llmschema.NewAssistantMessageChunk("一", llmschema.WithChunkUsageMetadata(usage)),
		},
	})

	agent, err := s.newUsageAgent()
	s.Require().NoError(err)

	// 第一轮
	ch1, err := agent.Stream(ctx, map[string]any{"query": "第一问"})
	s.Require().NoError(err)
	payloads1, _ := s.collectContextUsageFrames(ch1)
	s.Require().NotEmpty(payloads1)

	// 第二轮（同 agent 同会话）
	ch2, err := agent.Stream(ctx, map[string]any{"query": "第二问"})
	s.Require().NoError(err)
	payloads2, _ := s.collectContextUsageFrames(ch2)
	s.Require().NotEmpty(payloads2)

	// request/sequence 跨轮自增（状态机 session 级 sequence）
	seq1, _ := payloads1[0]["sequence"].(float64)
	seq2, _ := payloads2[0]["sequence"].(float64)
	s.Require().Greater(seq2, seq1, "第二轮 sequence 应大于第一轮")

	// session_kv_cache 聚合：第二轮快照应带 calls_total ≥ 1（第一轮已 record）
	kvCache, ok := payloads2[0]["kv_cache"].(map[string]any)
	s.Require().True(ok)
	sessionSeg, ok := kvCache["session"].(map[string]any)
	s.Require().True(ok, "session 段应为对象，实际 %T", kvCache["session"])
	callsTotal, _ := sessionSeg["calls_total"].(float64)
	s.Require().GreaterOrEqual(callsTotal, float64(1), "第二轮 session 聚合应累计第一轮调用")
}

// TestEmit_IT4_LatencyPreserved 22.5 时延链路与 context.usage 共存不回退。
func (s *ContextUsageEmitITest) TestEmit_IT4_LatencyPreserved() {
	ctx := s.Ctx
	usage := &llmschema.UsageMetadata{ModelName: "mock-model", OutputTokens: 3}
	s.MockLLM.WithStreamScripts(mockllm.StreamChunkScript{
		Chunks: []*llmschema.AssistantMessageChunk{
			llmschema.NewAssistantMessageChunk("", llmschema.WithChunkReasoningContent("think")),
			llmschema.NewAssistantMessageChunk("答案", llmschema.WithChunkUsageMetadata(usage)),
		},
	})

	agent, err := s.newUsageAgent()
	s.Require().NoError(err)

	ch, err := agent.Stream(ctx, map[string]any{"query": "你好"})
	s.Require().NoError(err)
	payloads, types := s.collectContextUsageFrames(ch)

	s.Require().NotEmpty(payloads, "context.usage 帧不回退")
	s.Require().Contains(types, "llm_usage", "22.5 的 llm_usage 帧共存不回退")
}
