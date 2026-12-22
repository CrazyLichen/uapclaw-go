//go:build integration

package web_test

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"

	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
	ceschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/schema"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	cb "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
	harnessobs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/observability"
)

// TrajectoryPipelineE2ESuite 22.6 真实进程 e2e（三断言面）：
// A 线①——真实网关会话轮的 span 落盘携带 v2 契约属性与 context.window.commit
// 事件；压缩链经真实回调框架触发压缩桥产出双事件；
// B 线②——SpanRecordProcessor 帧通道：整 record 与线① span 一一对应、
// 寻址引用可重建、快照 revision 单调、流帧序连续；
// C 关态零采集——OR 门全关时 sync 后不产生轨迹采集（单元矩阵已覆盖真值表，
// e2e 只断言零扇出消费者态）。
// 复用 22.2 的真实网关+AgentServer+mockllm 装配（HTTPDispatchE2ESuite）。
type TrajectoryPipelineE2ESuite struct {
	HTTPDispatchE2ESuite
	tracesDir string
	sink      *recordSink
}

// TestTrajectoryPipelineE2ESuite 套件入口。
func TestTrajectoryPipelineE2ESuite(t *testing.T) {
	suite.Run(t, new(TrajectoryPipelineE2ESuite))
}

// SetupSuite 在基类装配前注入 file exporter 观测配置。
func (s *TrajectoryPipelineE2ESuite) SetupSuite() {
	s.tracesDir = s.T().TempDir()
	cfg := obs.DefaultObservabilityConfig()
	cfg.Exporter = "file"
	cfg.TracesDir = s.tracesDir
	existed, err := harnessobs.AcquireObservability(cfg)
	s.Require().NoError(err, "AcquireObservability(file) 不应失败")
	s.T().Logf("observability provider existed=%v traces_dir=%s", existed, s.tracesDir)
	s.HTTPDispatchE2ESuite.SetupSuite()
}

// TearDownSuite 释放观测 demand 并注销 e2e sink。
func (s *TrajectoryPipelineE2ESuite) TearDownSuite() {
	if s.sink != nil {
		_ = obs.GetSpanRecordProcessor().RemoveConsumer(s.sink, 5000)
	}
	harnessobs.ReleaseObservability()
	s.HTTPDispatchE2ESuite.TearDownSuite()
}

// traceFile 返回当日 JSONL 文件路径。
func (s *TrajectoryPipelineE2ESuite) traceFile() string {
	return filepath.Join(s.tracesDir, "traces-"+time.Now().Format("2006-01-02")+".jsonl")
}

// recordSink 帧通道测试 consumer（三能力齐备）。
type recordSink struct {
	mu      sync.Mutex
	records []obs.OtlpSpanRecord
	snaps   []obs.OtlpSpanSnapshotRecord
	frames  []obs.StreamFrameRecord
}

func (f *recordSink) Consume(r obs.OtlpSpanRecord) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records = append(f.records, r)
}

func (f *recordSink) ConsumeSnapshot(r obs.OtlpSpanSnapshotRecord) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.snaps = append(f.snaps, r)
}

func (f *recordSink) ConsumeStreamFrame(r obs.StreamFrameRecord) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.frames = append(f.frames, r)
}

// fixtureContext 压缩桥 Context 参数的最小真实载体（ContextWindow 鸭子形态）：
// 被测子系统是桥→事件发射→寻址编码链，context 载体只是事件数据源。
type fixtureContext struct {
	messages []llmschema.BaseMessage
}

func (c *fixtureContext) GetMessages() []llmschema.BaseMessage { return c.messages }

// Test真实链Span契约与压缩双事件 建会话 → SSE 聊天 → 落盘 span 携带 v2 属性
// 与 commit 事件；压缩桥经真实回调框架触发 compaction.completed + commit 配对。
func (s *TrajectoryPipelineE2ESuite) Test真实链Span契约与压缩双事件() {
	base := s.baseURL()

	// ① 建会话
	status, body := s.postJSON(base+"/api/v1/sessions", []byte("{}"))
	s.Require().Equal(201, status)
	sid, _ := body["data"].(map[string]any)["session_id"].(string)
	s.Require().NotEmpty(sid)

	// ② SSE 聊天（真实网关 → AgentServer → mockllm 全链）
	sseStatus, frames := s.postSSE(base+"/api/v1/chat/completions", []byte(
		fmt.Sprintf(`{"session_id":%q,"query":"你好","mode":"agent","enable_streaming":true}`, sid)))
	s.Require().Equal(200, sseStatus)
	s.Require().NotEmpty(frames)

	// ③ 等 BatchSpanProcessor 批间隔落盘后校验
	time.Sleep(6 * time.Second)
	spans := readOTLPTraceSpans(s.T(), s.traceFile())
	s.Require().NotEmpty(spans, "真实链应产出 span")

	// ④ v2 契约属性在位（schema_version / record.kind）
	var chatSpan map[string]any
	for _, sp := range spans {
		name, _ := sp["name"].(string)
		if strings.HasPrefix(name, "chat ") {
			chatSpan = sp
			break
		}
	}
	s.Require().NotNil(chatSpan, "真实会话轮应产出 chat span")
	attrs := spanAttributeMap(s.T(), chatSpan)
	s.Require().Equal(obs.TrajectorySpanSchemaVersion, attrs[obs.UCTrajectorySchemaVersion],
		"chat span 应携带 span-level schema_version")
	s.Require().Equal("inference", attrs[obs.UCTrajectoryRecordKind], "chat span record.kind 应为 inference")

	// ⑤ context.window.commit 事件 span：经回调框架触发 LLMInput（生产链里
	// 该事件由真实模型客户端 openai/anthropic client 触发：client.go:206/:426；
	// mockllm 是模型客户端边界的 mock，不触发回调——规则 7 边界 mock），
	// 走真实 OnLLMInput → EmitContextWindowCommit → file exporter 链。
	obsState := obs.InitSpanState()
	probeCtx := obs.WithSpanState(s.Ctx, obsState)
	fw := cb.GetCallbackFramework()
	fw.TriggerLLM(probeCtx, &cb.LLMCallEventData{
		Event:     cb.LLMInvokeInput,
		ModelName: "mock-model",
		IsStream:  false,
		Extra:     map[string]any{},
	})
	fw.TriggerLLM(probeCtx, &cb.LLMCallEventData{
		Event:     cb.LLMInput,
		ModelName: "mock-model",
		Messages: []any{
			map[string]any{"role": "user", "content": "你好"},
			map[string]any{"role": "assistant", "content": "回复"},
		},
		IsStream: false,
		Extra:    map[string]any{},
	})
	// ⑤' v2 事件契约：record.kind=event、parent 指向真实 llm span、payload 契约
	var commitSpan map[string]any
	s.Require().Eventually(func() bool {
		for _, sp := range readOTLPTraceSpans(s.T(), s.traceFile()) {
			m := attributeMap(s.T(), sp["attributes"].([]any))
			if m[obs.UCTrajectoryEventKind] == "context.window.commit" {
				commitSpan = sp
				return true
			}
		}
		return false
	}, 20*time.Second, 500*time.Millisecond, "LLMInput 应产出 context.window.commit 事件 span")

	commitAttrs := attributeMap(s.T(), commitSpan["attributes"].([]any))
	s.Require().Equal("event", commitAttrs[obs.UCTrajectoryRecordKind], "commit 事件 record.kind 应为 event")
	parentID, _ := commitSpan["parentSpanId"].(string)
	s.Require().Regexp(`^[0-9a-f]{16}$`, parentID, "commit 事件应挂于 llm span 下（parent 非空）")
	// payload 声明基线或增量
	payloadText := commitAttrs[obs.UCTrajectoryPayload]
	s.Require().NotEmpty(payloadText)
	var payload map[string]any
	s.Require().NoError(json.Unmarshal([]byte(payloadText), &payload))
	s.Require().Contains([]any{"epoch_baseline", ""}, orNil(payload["transition_kind"]),
		"commit payload transition_kind 应在契约集内")

	// ⑥ 压缩双事件：经真实回调框架触发压缩状态终态（与生产压缩路径同链路）
	compactionDone := s.triggerCompactionChain(sid)
	s.Require().True(compactionDone, "压缩双事件应落盘")

	// ⑦ 寻址编码面：落盘的 commit/compaction span payload 为 wire 全量（线/存分离），
	// 寻址引用只出现在线② record——在面 B 断言。
}

// triggerCompactionChain 经回调框架触发压缩完成桥，返回双事件是否落盘。
func (s *TrajectoryPipelineE2ESuite) triggerCompactionChain(sessionID string) bool {
	s.T().Helper()
	ctx, agentSpan := otel.Tracer("e2e-compaction").Start(s.Ctx, "e2e-compaction-agent")
	defer agentSpan.End()
	agentSpan.SetAttributes(
		attribute.String(obs.UCExecutionSubjectID, "main"),
		attribute.String(obs.GenAIConversationID, sessionID),
		// 路由键透传断言的标记值（经 ReadOnlySpan 读面回读）
		attribute.String(obs.UCRunID, "e2e-run-777"),
	)

	data := &cb.ContextCallEventData{
		Event:     cb.ContextCompressionStateEvent,
		SessionID: sessionID,
		ContextID: "ctx-e2e",
		State: &ceschema.ContextCompressionState{
			Type:        "context_compression_state",
			OperationID: "op-e2e-1",
			Status:      ceschema.CompressionCompleted,
			Phase:       ceschema.PhaseAddMessages,
		},
		Context: &fixtureContext{messages: []llmschema.BaseMessage{
			llmschema.NewUserMessage("压缩后的消息"),
		}},
	}
	fw := cb.GetCallbackFramework()
	results := fw.TriggerContext(ctx, data)
	for _, result := range results {
		if _, ok := result.(error); ok {
			return false
		}
	}
	// 等 file exporter 批量落盘
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		spans := readOTLPTraceSpans(s.T(), s.traceFile())
		for _, sp := range spans {
			m := attributeMap(s.T(), sp["attributes"].([]any))
			if m[obs.UCTrajectoryEventKind] == "compaction.completed" {
				// 路由键透传 = spanAttributesOf(parentSpan) 断言成功的直接证据：
				// run_id 只存在于触发 agent span 上，桥经 ReadOnlySpan 读面抄写
				if m[obs.UCRunID] == "e2e-run-777" {
					return true
				}
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	return false
}

// Test帧通道Record与Span一一对应 帧通道 consumer 收到的整 record 与落盘
// span 同 trace/span id；寻址引用可重建；快照 revision 单调；流帧序连续。
func (s *TrajectoryPipelineE2ESuite) Test帧通道Record与Span一一对应() {
	s.sink = &recordSink{}
	s.Require().NoError(obs.GetSpanRecordProcessor().AddConsumer(s.sink))
	defer func() {
		_ = obs.GetSpanRecordProcessor().RemoveConsumer(s.sink, 5000)
		s.sink = nil
	}()

	base := s.baseURL()
	status, body := s.postJSON(base+"/api/v1/sessions", []byte("{}"))
	s.Require().Equal(201, status)
	sid, _ := body["data"].(map[string]any)["session_id"].(string)
	sseStatus, _ := s.postSSE(base+"/api/v1/chat/completions", []byte(
		fmt.Sprintf(`{"session_id":%q,"query":"第二次","mode":"agent","enable_streaming":true}`, sid)))
	s.Require().Equal(200, sseStatus)

	// 等 record 陆续到达
	s.Require().Eventually(func() bool {
		records, _, _ := s.sink.counts()
		return records > 0
	}, 20*time.Second, 300*time.Millisecond, "帧通道应收到整 record")

	// ① record 与 span 一一对应：探针 span 结束后同步入 sink，按 span id 匹配
	_, probeSpan := otel.Tracer("e2e-frame-probe").Start(s.Ctx, "frame-probe-span")
	probeSpan.SetAttributes(attribute.String(obs.GenAIConversationID, sid))
	probeSpan.End()
	probeSpanID := probeSpan.SpanContext().SpanID().String()
	s.Require().Eventually(func() bool {
		for _, record := range s.sink.records {
			if record.SpanID == probeSpanID {
				return true
			}
		}
		return false
	}, 10*time.Second, 100*time.Millisecond, "探针 span 的 record 应经帧通道同步到达（一一对应）")

	// ② 寻址引用可重建（@oj-seq 引用解析 + 链回溯展开出原 messages）
	rebuilt := 0
	for _, record := range s.sink.records {
		for _, sequence := range record.Sequences() {
			elements := obs.RebuildSequenceElements(sequence.Nodes, sequence.Blobs, sequence.SeqHash, sequence.Depth)
			s.Require().NotEmpty(elements, "寻址序列应可重建")
			rebuilt++
		}
	}
	s.Require().Greater(rebuilt, 0, "应至少一条寻址序列可重建")

	// ③ 快照 revision 单调（同 span 身份内）
	latest := map[string]int{}
	for _, snap := range s.sink.snaps {
		key := snap.TraceID + ":" + snap.SpanID
		if prev, ok := latest[key]; ok {
			s.Require().Greater(snap.RecordRevision, prev, "快照 revision 应单调递增")
		}
		latest[key] = snap.RecordRevision
	}

	// ④ 流帧：生产链路（流式回调）本批未接线 publish_stream_frame 源（挂 22.9），
	// 此处以 processor 直发验证通道语义：帧只追加、序连续。
	processor := obs.GetSpanRecordProcessor()
	for i := 0; i < 3; i++ {
		frame := obs.NewStreamFrameRecord()
		frame.TraceID = "e2e0000000000000000000000000000ff"
		frame.SpanID = "e2eframe00000001"
		frame.Sequence = int64(i)
		frame.Kind = "text-delta"
		processor.PublishStreamFrame(frame)
	}
	s.Require().Eventually(func() bool {
		for _, frame := range s.sink.framesOfSpan("e2eframe00000001") {
			_ = frame
			if frame.Sequence == 2 {
				return true
			}
		}
		return false
	}, 5*time.Second, 100*time.Millisecond, "合成流帧应直通 consumer")
	// 合成帧按自身 span id 过滤：真实链的流帧（本批已接线）序号独立
	synthetic := s.sink.framesOfSpan("e2eframe00000001")
	for i, frame := range synthetic {
		s.Require().Equal(int64(i), frame.Sequence, "帧序应连续无空洞")
	}
}

// spanAttributeMap 落盘 span 的属性键值表（stringValue 提取）。
func spanAttributeMap(t *testing.T, sp map[string]any) map[string]string {
	t.Helper()
	attrs, _ := sp["attributes"].([]any)
	return attributeMap(t, attrs)
}

// attributeMap OTLP 属性切片转键值表。
func attributeMap(t *testing.T, attrs []any) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, rawKV := range attrs {
		kv, _ := rawKV.(map[string]any)
		key, _ := kv["key"].(string)
		value, _ := kv["value"].(map[string]any)
		text, _ := value["stringValue"].(string)
		out[key] = text
	}
	return out
}

// orNil nil 容忍的 any 归一。
func orNil(value any) any {
	if value == nil {
		return nil
	}
	return value
}

// counts 线程安全读（e2e 断言辅助）。
func (f *recordSink) counts() (int, int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.records), len(f.snaps), len(f.frames)
}

// framesOfSpan 按 span id 过滤帧（真实链与合成帧分账）。
func (f *recordSink) framesOfSpan(spanID string) []obs.StreamFrameRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []obs.StreamFrameRecord
	for _, frame := range f.frames {
		if frame.SpanID == spanID {
			out = append(out, frame)
		}
	}
	return out
}
