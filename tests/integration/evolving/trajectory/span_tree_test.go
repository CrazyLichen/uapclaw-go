//go:build integration

// 22.11 span 树断言：真跑 DeepAgent 整轮，断言 agent→chat/tool→reasoning
// 树形与 TTFT 语义。Python 对照：
//   - test_observability.py（span 树结构；TTFT 语义 :356-436）
//   - test_team_observability_mock_llm.py（mock 采数形态）
//   - system_tests/tracer_otel/test_otel_agent_e2e.py（树形 e2e）
//
// 采集面母版：tests/integration/agentcore/agentobservability/observability_test.go。
// 运行方式: go test -tags "sqlite_fts5 test integration" ./tests/integration/evolving/trajectory/ -run TestSpanTreeSuite
package trajectory

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	cschema "github.com/uapclaw/uapclaw-go/internal/common/schema"
	trajectory "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
	obsdemand "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability/demand"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	hconfig "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/harness_config"
	harnessobs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/observability"
	"github.com/uapclaw/uapclaw-go/tests/integration/mockllm"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// SpanTreeSuite 22.11 span 树断言套件（复用 AgentSuite mockllm 基建）。
type SpanTreeSuite struct {
	isuite.AgentSuite
}

// TestSpanTreeSuite 入口。
func TestSpanTreeSuite(t *testing.T) {
	suite.Run(t, new(SpanTreeSuite))
}

// treeStubTool 无阻塞桩工具（手工建卡，对齐 steer_fullchain_test 形态）。
type treeStubTool struct {
	card *tool.ToolCard
}

// Card 返回工具卡。
func (t *treeStubTool) Card() *tool.ToolCard { return t.card }

// Invoke 同步执行：返回 ok。
func (t *treeStubTool) Invoke(context.Context, map[string]any, ...tool.ToolOption) (map[string]any, error) {
	return map[string]any{"content": "ok"}, nil
}

// Stream 不支持流式。
func (t *treeStubTool) Stream(context.Context, map[string]any, ...tool.ToolOption) (<-chan tool.StreamChunk, error) {
	return nil, tool.ErrStreamNotSupported
}

// GetCallTimeout 恒 30s。
func (t *treeStubTool) GetCallTimeout(map[string]any, float64) float64 { return 30 }

// newTreeStubTool 构造桩工具。
func newTreeStubTool() tool.Tool {
	card := &tool.ToolCard{BaseCard: *cschema.NewBaseCard()}
	card.Name = "tree_probe_tool"
	return &treeStubTool{card: card}
}

// trajectoryProcessor 取进程级 trajectory processor 具体类型（订阅/Drain 用）。
func trajectoryProcessor() *trajectory.TrajectorySpanProcessor {
	if p, ok := obsdemand.GetTrajectorySpanProcessor().(*trajectory.TrajectorySpanProcessor); ok {
		return p
	}
	return nil
}

// treeObservabilityConfig 测试观测配置（全采样、console 导出）。
func treeObservabilityConfig() *obs.ObservabilityConfig {
	return &obs.ObservabilityConfig{
		Enabled:     true,
		ServiceName: "trajectory-spantree-itest",
		Exporter:    "console",
		SampleRate:  1,
	}
}

// drainTrajectory 轮询 Drain 直到产出 Trajectory（防御批处理延迟）。
func (s *SpanTreeSuite) drainTrajectory(
	proc *trajectory.TrajectorySpanProcessor, handle *trajectory.SubscriptionHandle,
) *trajectory.Trajectory {
	var traj *trajectory.Trajectory
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		traj, _ = proc.Drain(handle)
		if traj != nil {
			return traj
		}
		time.Sleep(50 * time.Millisecond)
	}
	s.Require().FailNow("Drain 5s 内未产出 Trajectory")
	return nil
}

// collectTreeSpans Drain 后取 OTLP span 列表（含 name/parentSpanId/attributes）。
func (s *SpanTreeSuite) collectTreeSpans(
	proc *trajectory.TrajectorySpanProcessor, handle *trajectory.SubscriptionHandle,
) []map[string]any {
	traj := s.drainTrajectory(proc, handle)
	return trajectory.IterSpans(traj.ToOTLP())
}

// TestSpanTree_真跑整轮树形 真跑带工具调用的整轮，断言：
// ① root（agent.<mode>.<session>）无父；② chat span 存在且父链达 root；
// ③ execute_tool span 存在且父链达 root。Python: test_observability.py 树断言。
func (s *SpanTreeSuite) TestSpanTree_真跑整轮树形() {
	ctx := s.Ctx

	_, err := harnessobs.AcquireObservability(treeObservabilityConfig())
	s.Require().NoError(err, "AcquireObservability 失败")
	defer harnessobs.ReleaseObservability()

	proc := trajectoryProcessor()
	s.Require().NotNil(proc, "trajectory processor 单例应为具体类型")

	// 宿主开运行根（单 agent 的根来自 OpenAgentRunSpan）
	rootCtx, root := harnessobs.OpenAgentRunSpan(context.Background(), "tree-sess-1", "agent.fast", "", "", "", 0, nil)
	s.Require().NotNil(root, "tracing 已开时运行根必须创建")

	handle, err := proc.Subscribe([]string{"llm", "tool", "agent"}, "")
	s.Require().NoError(err, "订阅失败")
	defer proc.Unsubscribe(handle)

	// ①工具调用 ②最终文本：覆盖 agent→chat→execute_tool 两层子 span
	s.MockLLM.SetResponses(
		mockllm.CreateToolCallResponse("tree_probe_tool", `{}`),
		mockllm.CreateTextResponse("树断言采数完成。"),
	)

	agent, err := s.NewDeepAgentForTest(ctx, hconfig.CreateDeepAgentParams{
		MaxIterations: 4,
		ToolInstances: []tool.Tool{newTreeStubTool()},
	})
	s.Require().NoError(err, "创建 DeepAgent 失败")

	sess := s.NewTestSession("tree-sess-1")
	s.Require().NoError(sess.PreRun(ctx), "Session PreRun 失败")
	result, err := agent.Invoke(rootCtx, map[string]any{"query": "调用工具后只回一句话"}, agentinterfaces.WithSession(sess))
	sess.PostRun(ctx)
	s.Require().NoError(err, "Invoke 失败")
	s.Require().NotNil(result, "结果不应为 nil")

	// 根 span 必须先 End 才落 processor——采集前置 End 消除竞态
	root.End()

	spans := s.collectTreeSpans(proc, handle)
	s.Require().NotEmpty(spans, "采数不应为空")

	// 断言①：运行根存在且无父（树根）
	rootSpan := findRootSpan(spans, "tree-sess-1")
	s.Require().NotNil(rootSpan, "必须有 agent.<mode>.<session> 运行根 span")
	rootSpanID, _ := rootSpan["spanId"].(string)
	s.Require().NotEmpty(rootSpanID)
	// ToOTLP 对根 span 落全零 parentSpanId 键，判"无父"即全零/空
	rootParent, _ := rootSpan["parentSpanId"].(string)
	s.Require().False(rootParent != "" && rootParent != "0000000000000000",
		"运行根不应有真实 parentSpanId，实际 %q", rootParent)

	// 断言②：chat span 存在且祖先链达 root（22.3 层级中间有轮 span，不必直挂；
	// 留观①核心判据：llm span 落链）
	chatSpan := findSpanByPrefix(spans, "chat ")
	s.Require().NotNil(chatSpan, "chat span 必须落链（留观①）")
	chatSpanID, _ := chatSpan["spanId"].(string)
	s.Require().True(ancestorChainReaches(spans, chatSpanID, rootSpanID),
		"chat span 祖先链必须达运行根")

	// 断言③：execute_tool span 存在且祖先链达 root
	toolSpan := findSpanByPrefix(spans, "execute_tool tree_probe_tool")
	s.Require().NotNil(toolSpan, "execute_tool span 必须落链（留观①）")
	toolSpanID, _ := toolSpan["spanId"].(string)
	s.Require().True(ancestorChainReaches(spans, toolSpanID, rootSpanID),
		"execute_tool span 祖先链必须达运行根")
}

// TestSpanTree_流式TTFT语义 流式整轮：恰好一个 chat span，
// gen_ai.response.time_to_first_chunk 必在且 ≥ 0；带 reasoning 块时
// 存在 llm.reasoning 子 span 直挂 chat 下。
// Python: test_observability.py:356-436（tracer 内存导出面同款）。
// 注意：reasoning 子 span 不入轨迹（processor 对齐 Python"复述不占窗口
// 名额"，categoryForSpan 对 recordKind=reasoning 返回空类别），故断言面
// 用 tracetest 内存导出器而非 trajectory processor。
func (s *SpanTreeSuite) TestSpanTree_流式TTFT语义() {
	ctx := s.Ctx

	recorder := tracetest.NewSpanRecorder()
	trajProc := trajectoryProcessor()
	err := obs.InitObservability(treeObservabilityConfig(),
		obs.WithSpanExporterOverride(&recorderExporter{recorder: recorder}),
		obs.WithAdditionalSpanProcessors(trajProc))
	s.Require().NoError(err, "InitObservability 失败")
	defer obs.ShutdownObservability()

	handle, err := trajProc.Subscribe([]string{"llm", "tool", "agent"}, "")
	s.Require().NoError(err, "订阅失败")
	defer trajProc.Unsubscribe(handle)

	// 流式剧本：reasoning 块（触发 llm.reasoning 子 span）+ 两个输出块
	s.MockLLM.WithStreamScripts(mockllm.StreamChunkScript{
		Chunks: []*llmschema.AssistantMessageChunk{
			llmschema.NewAssistantMessageChunk("", llmschema.WithChunkReasoningContent("先想一步")),
			llmschema.NewAssistantMessageChunk("树断言"),
			llmschema.NewAssistantMessageChunk("流式完成。"),
		},
	})

	agent, err := s.NewDeepAgentForTest(ctx, hconfig.CreateDeepAgentParams{MaxIterations: 4})
	s.Require().NoError(err, "创建 DeepAgent 失败")

	sess := s.NewTestSession("tree-sess-2")
	s.Require().NoError(sess.PreRun(ctx), "Session PreRun 失败")
	// 流式 TTFT 语义必须走 Stream 面（Invoke 非流式不发 chunk，TTFT 不产生）
	ch, err := agent.Stream(ctx, map[string]any{"query": "只回一句话"}, agentinterfaces.WithSession(sess))
	s.Require().NoError(err, "Stream 失败")
	s.Require().NotNil(ch)
	for range ch {
	}
	sess.PostRun(ctx)

	ended := recorder.Ended()
	s.Require().NotEmpty(ended, "导出器必须收到 span")

	// 断言①：恰好一个 chat span
	var chatSpans []sdktrace.ReadOnlySpan
	for _, span := range ended {
		if name := span.Name(); name == "chat" || (len(name) > 5 && name[:5] == "chat ") {
			chatSpans = append(chatSpans, span)
		}
	}
	s.Require().Len(chatSpans, 1, "流式轮只应产生一个 chat span（Python 单 llm.call 语义）")
	chatSpan := chatSpans[0]

	// 断言②：TTFT 必在且 ≥ 0（SetAttributes Float64 → 值为 FLOAT64 形态）
	var ttft attribute.Value
	found := false
	for _, kv := range chatSpan.Attributes() {
		if kv.Key == attribute.Key("gen_ai.response.time_to_first_chunk") {
			ttft = kv.Value
			found = true
		}
	}
	s.Require().True(found, "TTFT 必须记录在 chat span 上（gen_ai.response.time_to_first_chunk）")
	s.Require().Equal(attribute.FLOAT64, ttft.Type(), "TTFT 应为 double 形态")
	s.Require().GreaterOrEqual(ttft.AsFloat64(), 0.0, "TTFT 必须非负")

	// 断言③：reasoning 子 span 存在且直挂 chat span 下
	var reasoningSpans []sdktrace.ReadOnlySpan
	for _, span := range ended {
		if span.Name() == "llm.reasoning" {
			reasoningSpans = append(reasoningSpans, span)
		}
	}
	s.Require().Len(reasoningSpans, 1, "reasoning 块必须产生一个 llm.reasoning 子 span")
	s.Require().Equal(chatSpan.SpanContext().SpanID().String(),
		reasoningSpans[0].Parent().SpanID().String(),
		"llm.reasoning 必须直挂 chat span 下")
}

// recorderExporter tracetest.SpanRecorder 的 SpanExporter 适配（Recorder 是
// processor 非 exporter；观测装配面吃 exporter）。
type recorderExporter struct {
	recorder *tracetest.SpanRecorder
}

// ExportSpans 逐 span 转投 recorder。
func (e *recorderExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	for _, span := range spans {
		e.recorder.OnEnd(span)
	}
	return nil
}

// Shutdown 无资源可释放。
func (e *recorderExporter) Shutdown(context.Context) error { return nil }

// findRootSpan 按 uapclaw.trace.root 属性取运行根（IterSpans 顺序不保证根在前）。
func findRootSpan(spans []map[string]any, sessionID string) map[string]any {
	for _, span := range spans {
		attrs := trajectory.SpanAttributes(span)
		if v, ok := attrs["uapclaw.trace.root"].(bool); ok && v {
			return span
		}
	}
	// 兜底：名字含 session 的 agent.<mode>.<session> 形态
	return findSpanByPrefix(spans, "agent.agent.fast."+sessionID)
}

// ancestorChainReaches 沿 parentSpanId 上溯，判定 spanID 的祖先链是否达 rootSpanID
// （22.3 层级：agent 根 → 轮 span → chat/tool，子 span 不必直挂根）。
func ancestorChainReaches(spans []map[string]any, spanID, rootSpanID string) bool {
	byID := map[string]map[string]any{}
	for _, span := range spans {
		if id, _ := span["spanId"].(string); id != "" {
			byID[id] = span
		}
	}
	current := spanID
	for hops := 0; hops < 16; hops++ {
		span, ok := byID[current]
		if !ok {
			return false
		}
		parent, _ := span["parentSpanId"].(string)
		if parent == "" || parent == "0000000000000000" {
			return false
		}
		if parent == rootSpanID {
			return true
		}
		current = parent
	}
	return false
}

// findSpanByPrefix 取第一个 name 前缀匹配的 span。
func findSpanByPrefix(spans []map[string]any, prefix string) map[string]any {
	for _, span := range spans {
		if name, _ := span["name"].(string); len(name) >= len(prefix) && name[:len(prefix)] == prefix {
			return span
		}
	}
	return nil
}

// findSpansByPrefix 取所有 name 前缀匹配的 span。
func findSpansByPrefix(spans []map[string]any, prefix string) []map[string]any {
	var matched []map[string]any
	for _, span := range spans {
		if name, _ := span["name"].(string); len(name) >= len(prefix) && name[:len(prefix)] == prefix {
			matched = append(matched, span)
		}
	}
	return matched
}
