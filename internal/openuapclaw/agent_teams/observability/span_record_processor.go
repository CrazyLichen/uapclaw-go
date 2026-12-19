// Package observability 的帧通道数据面：三类 record、consumer 协议与惰性编码。
// Python: openjiuwen/extensions/observability/span_record_processor.py:41-263 一比一。
//
// 帧通道是标准 exporter 链之外的第二条出线（SpanRecordProcessor，Task 5 实现
// 主体）：span 结束编码为带寻址引用的单 span OTLP record；运行中推快照；
// 流帧独立于快照路径传递。consumer 必须快（通常是有界 put_nowait），
// 持久化、重试与队列归属属于宿主应用而非本面。
package observability

import (
	"context"
	"errors"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// ──────────────────────────── 常量 ────────────────────────────

// 帧通道控制面错误（Python ValueError/RuntimeError/TimeoutError 的对应物）
var (
	errConsumerMissingConsume       = errors.New("span record consumer must define consume(record)")
	errConsumerUnregisterInProgress = errors.New("span record consumer unregister is still in progress")
	errNegativeTimeout              = errors.New("timeout_millis must be non-negative")
	errCrossConsumerUnregister      = errors.New("cannot unregister another consumer leased by the current on_end call")
	errUnregisterTimeout            = errors.New("timed out waiting for span record consumer callbacks")
	errSpanIdentityMissing          = errors.New("span is missing a valid trace/span identity")
	errRecordNeedsTimestamps        = errors.New("span record requires start and end timestamps")
	errSnapshotNeedsTimestamp       = errors.New("span snapshot requires a start timestamp")
)

// ──────────────────────────── 结构体 ────────────────────────────

// lazyOtlpPayload 一个冻结 span 的 OTLP JSON：首次读取时才编码而非捕获时。
//
// SpanProcessor 回调运行在开启/结束 span 的线程上——异步运行时里通常是
// 事件循环。在那里编码的代价比冻结 span 高约两个数量级，且一份随后被
// consumer 合并掉的快照就白编了。持有冻结 span、首次读取时编码，把代价
// 挪到 consumer 自己的线程，无人读取的 record 则完全跳过。
// 被包装的 span 必须已不可变：已结束的 ReadableSpan，或仍记录中的
// snapshot_readable_span 拷贝。
// Python: span_record_processor.py:41-101 _LazyOtlpPayload
type lazyOtlpPayload struct {
	encodeFn func() ([]byte, []AddressedSequence)

	once      sync.Once
	encoded   []byte
	sequences []AddressedSequence
}

// newLazyOtlpPayload 构造惰性编码负载（encodeFn 在首次读取时执行一次）。
func newLazyOtlpPayload(encodeFn func() ([]byte, []AddressedSequence)) *lazyOtlpPayload {
	return &lazyOtlpPayload{encodeFn: encodeFn}
}

// encodeOnce 首次访问时编码并返回 OTLP JSON 字节。
// Python: span_record_processor.py:63-75 _encode_once
func (p *lazyOtlpPayload) encodeOnce() ([]byte, []AddressedSequence) {
	p.once.Do(func() {
		p.encoded, p.sequences = p.encodeFn()
	})
	return p.encoded, p.sequences
}

// RawJSON 返回携带寻址引用的单 span OTLP 请求字节。
// Python: span_record_processor.py:77-79
func (p *lazyOtlpPayload) RawJSON() []byte {
	encoded, _ := p.encodeOnce()
	return encoded
}

// Sequences 返回该 record 引用的内容寻址序列。
// Python: span_record_processor.py:81-84
func (p *lazyOtlpPayload) Sequences() []AddressedSequence {
	_, sequences := p.encodeOnce()
	return sequences
}

// LogicalSizeBytes 返回引用重建后该 record 的大小。
// Python: span_record_processor.py:86-90
func (p *lazyOtlpPayload) LogicalSizeBytes() int64 {
	total := int64(0)
	for _, sequence := range p.Sequences() {
		total += sequence.LogicalBytes
	}
	return total
}

// OtlpSpanRecord 一条完整的单 span OTLP 请求加不可变路由提示。
// 身份字段单独决定 record 等价：payload 由它们派生，比较它会强制本类型
// 存在所要推迟的编码。
// Python: span_record_processor.py:103-142 OtlpSpanRecord
type OtlpSpanRecord struct {
	payload *lazyOtlpPayload

	TraceID                     string  `json:"trace_id"`
	SpanID                      string  `json:"span_id"`
	ParentSpanID                *string `json:"parent_span_id,omitempty"`
	StartTimeUnixNano           int64   `json:"start_time_unix_nano"`
	EndTimeUnixNano             int64   `json:"end_time_unix_nano"`
	SessionID                   *string `json:"session_id,omitempty"`
	RequestID                   *string `json:"request_id,omitempty"`
	RunID                       *string `json:"run_id,omitempty"`
	AgentMode                   *string `json:"agent_mode,omitempty"`
	SchemaVersion               string  `json:"schema_version"`
	RecordRevision              int     `json:"record_revision"`
	ObservedTimeUnixNano        int64   `json:"observed_time_unix_nano"`
	Lifecycle                   string  `json:"lifecycle"`
	ExecutionSubjectID          *string `json:"execution_subject_id,omitempty"`
	ExecutionSubjectDisplayName *string `json:"execution_subject_display_name,omitempty"`
	ExecutionSubjectKind        *string `json:"execution_subject_kind,omitempty"`
	ExecutionSubjectParentID    *string `json:"execution_subject_parent_id,omitempty"`
	ExecutionSubjectSessionID   *string `json:"execution_subject_session_id,omitempty"`
}

// IdentityEqual 身份字段等价判定（payload 刻意不参与：比较它会强制编码）。
// Python: dataclass compare=False 语义
func (r OtlpSpanRecord) IdentityEqual(other OtlpSpanRecord) bool {
	return r.TraceID == other.TraceID &&
		r.SpanID == other.SpanID &&
		r.ParentSpanID == other.ParentSpanID &&
		r.StartTimeUnixNano == other.StartTimeUnixNano &&
		r.EndTimeUnixNano == other.EndTimeUnixNano
}

// RawJSON 返回携带引用的单 span OTLP 请求字节。Python: :129-132
func (r OtlpSpanRecord) RawJSON() []byte { return r.payload.RawJSON() }

// Sequences 返回该 record 引用的内容寻址序列。Python: :134-137
func (r OtlpSpanRecord) Sequences() []AddressedSequence { return r.payload.Sequences() }

// LogicalSizeBytes 返回引用重建后该 record 的大小。Python: :139-142
func (r OtlpSpanRecord) LogicalSizeBytes() int64 { return r.payload.LogicalSizeBytes() }

// OtlpSpanSnapshotRecord 一个 recording span 的、可独立恢复的当前快照。
// Python: span_record_processor.py:145-181 OtlpSpanSnapshotRecord
type OtlpSpanSnapshotRecord struct {
	payload *lazyOtlpPayload

	TraceID                     string  `json:"trace_id"`
	SpanID                      string  `json:"span_id"`
	ParentSpanID                *string `json:"parent_span_id,omitempty"`
	Name                        string  `json:"name"`
	StartTimeUnixNano           int64   `json:"start_time_unix_nano"`
	ObservedTimeUnixNano        int64   `json:"observed_time_unix_nano"`
	RecordRevision              int     `json:"record_revision"`
	UpdateKind                  string  `json:"update_kind"`
	SessionID                   *string `json:"session_id,omitempty"`
	RequestID                   *string `json:"request_id,omitempty"`
	RunID                       *string `json:"run_id,omitempty"`
	AgentMode                   *string `json:"agent_mode,omitempty"`
	SchemaVersion               string  `json:"schema_version"`
	Lifecycle                   string  `json:"lifecycle"`
	ExecutionSubjectID          *string `json:"execution_subject_id,omitempty"`
	ExecutionSubjectDisplayName *string `json:"execution_subject_display_name,omitempty"`
	ExecutionSubjectKind        *string `json:"execution_subject_kind,omitempty"`
	ExecutionSubjectParentID    *string `json:"execution_subject_parent_id,omitempty"`
	ExecutionSubjectSessionID   *string `json:"execution_subject_session_id,omitempty"`
}

// RawJSON 返回携带序列引用的 OTLP 形状字节。Python: :173-176
func (r OtlpSpanSnapshotRecord) RawJSON() []byte { return r.payload.RawJSON() }

// Sequences 返回该快照引用的内容寻址序列。Python: :178-181
func (r OtlpSpanSnapshotRecord) Sequences() []AddressedSequence { return r.payload.Sequences() }

// LogicalSizeBytes 返回引用重建后该快照的大小。
func (r OtlpSpanSnapshotRecord) LogicalSizeBytes() int64 { return r.payload.LogicalSizeBytes() }

// StreamFrameRecord 一条绕过 span 快照路径传递的模型流帧。
//
// 一条流式回答产生几百帧。以 span 事件承载会让每帧付出整份 span 快照的
// 代价，且幸存内容受 SDK 单 span 事件数上限约束——上限逐出的是*最老*的
// 事件，长答案的开头被静默丢失。帧改走自己的通道，span 只保留数量有界的
// 相位标记。字段名跟随 OpenTelemetry LogRecord 形状：logs pipeline 转正后
// 可无缝替换本传输面，帧的含义不变。
//
// Python: span_record_processor.py:187-241 StreamFrameRecord（18 字段全量）
type StreamFrameRecord struct {
	// EventName 帧事件名，如 "uapclaw.stream.chunk"
	EventName string `json:"event_name"`
	// TimestampUnixNano 帧自身的墙钟时刻
	TimestampUnixNano int64 `json:"timestamp_unix_nano"`
	// ObservedTimestampUnixNano 本 record 构建的墙钟时刻
	ObservedTimestampUnixNano int64 `json:"observed_timestamp_unix_nano"`
	// TraceID 所属 span 的 trace id，小写 hex
	TraceID string `json:"trace_id"`
	// SpanID 所属 span 的 id，小写 hex
	SpanID string `json:"span_id"`
	// Sequence 每 span 帧计数器，读者据此发现缺口
	Sequence int64 `json:"sequence"`
	// Kind 取值 text-delta / reasoning-delta / tool-call-delta / usage
	Kind string `json:"kind"`
	// SessionID 帧所属会话
	SessionID *string `json:"session_id,omitempty"`
	// ExecutionSubjectID 拥有链路的执行主体
	ExecutionSubjectID *string `json:"execution_subject_id,omitempty"`
	// ExecutionSubjectSessionID 主体创建时会话
	ExecutionSubjectSessionID *string `json:"execution_subject_session_id,omitempty"`
	// Text 文本或思考增量（kind 携带时）
	Text *string `json:"text,omitempty"`
	// ToolCallID 帧贡献到的工具调用（有时）
	ToolCallID *string `json:"tool_call_id,omitempty"`
	// ToolName 帧指名的工具（有时）
	ToolName *string `json:"tool_name,omitempty"`
	// ArgumentsDelta 工具参数增量（帧携带时）
	ArgumentsDelta *string `json:"arguments_delta,omitempty"`
	// RequestID 请求关联 id
	RequestID *string `json:"request_id,omitempty"`
	// RunID 运行关联 id
	RunID *string `json:"run_id,omitempty"`
	// AgentMode 所属 span 的 agent 模式
	AgentMode *string `json:"agent_mode,omitempty"`
	// SchemaVersion 帧模式版本
	SchemaVersion string `json:"schema_version"`
}

// NewOtlpSpanRecord 构造带 Python dataclass 默认值的 record
// （schema_version=轨迹 span 版本、record_revision=1、lifecycle="final"）。
// Python: span_record_processor.py:116-120 字段默认
func NewOtlpSpanRecord() OtlpSpanRecord {
	return OtlpSpanRecord{
		SchemaVersion:  TrajectorySpanSchemaVersion,
		RecordRevision: 1,
		Lifecycle:      "final",
	}
}

// NewOtlpSpanSnapshotRecord 构造带 Python dataclass 默认值的快照记录
// （schema_version=轨迹 span 版本、lifecycle="running"）。Python: :161-165
func NewOtlpSpanSnapshotRecord() OtlpSpanSnapshotRecord {
	return OtlpSpanSnapshotRecord{
		SchemaVersion: TrajectorySpanSchemaVersion,
		Lifecycle:     "running",
	}
}

// NewStreamFrameRecord 构造带 Python dataclass 默认值的流帧（schema_version="1"）。
// Python: span_record_processor.py:240
func NewStreamFrameRecord() StreamFrameRecord {
	return StreamFrameRecord{SchemaVersion: "1"}
}

// OtlpSpanRecordConsumer SpanProcessor.on_end 使用的快速同步下沉面。
// Python: span_record_processor.py:243-248 OtlpSpanRecordConsumer
type OtlpSpanRecordConsumer interface {
	// Consume 接收 record，不得执行阻塞式持久化
	Consume(record OtlpSpanRecord)
}

// OtlpSpanSnapshotConsumer 已结束 span consumer 的可选存活快照能力。
// Python: span_record_processor.py:250-255
type OtlpSpanSnapshotConsumer interface {
	// ConsumeSnapshot 接收一条 recording span 快照，不阻塞
	ConsumeSnapshot(record OtlpSpanSnapshotRecord)
}

// StreamFrameConsumer 已结束 span consumer 的可选模型流帧能力。
// Python: span_record_processor.py:257-262
type StreamFrameConsumer interface {
	// ConsumeStreamFrame 接收一条模型流帧，不阻塞
	ConsumeStreamFrame(record StreamFrameRecord)
}

// consumerRegistration 消费者注册项（身份去重 + 注销竞态状态）。
// Python: span_record_processor.py:265-275 _ConsumerRegistration
type consumerRegistration struct {
	consumer          OtlpSpanRecordConsumer
	accepting         bool
	inFlight          int
	unregisterWaiters int
	leaseThreads      map[uint64]int
}

// snapshotConsumerOf consumer 的可选快照能力（鸭子式：未实现则无）。
// Python: _accepts_snapshots :275-280
func snapshotConsumerOf(consumer OtlpSpanRecordConsumer) OtlpSpanSnapshotConsumer {
	sc, ok := consumer.(OtlpSpanSnapshotConsumer)
	if !ok {
		return nil
	}
	return sc
}

// frameConsumerOf consumer 的可选流帧能力（鸭子式：未实现则无）。
// Python: _accepts_stream_frames :282-287
func frameConsumerOf(consumer OtlpSpanRecordConsumer) StreamFrameConsumer {
	fc, ok := consumer.(StreamFrameConsumer)
	if !ok {
		return nil
	}
	return fc
}

// ──────────────────────────── 内部助手 ────────────────────────────

// spanIdentity span 的 (32 位 trace hex, 16 位 span hex) 身份；缺失即错。
// Python: :642-648 _span_identity
func spanIdentity(span trace.Span) ([2]string, error) {
	sc := span.SpanContext()
	if !sc.IsValid() {
		return [2]string{}, errSpanIdentityMissing
	}
	return [2]string{sc.TraceID().String(), sc.SpanID().String()}, nil
}

// spanIdentityOfReadOnly ReadOnlySpan 直取身份（不绕 trace.Span 断言）。
func spanIdentityOfReadOnly(span sdktrace.ReadOnlySpan) ([2]string, error) {
	sc := span.SpanContext()
	if !sc.IsValid() {
		return [2]string{}, errSpanIdentityMissing
	}
	return [2]string{sc.TraceID().String(), sc.SpanID().String()}, nil
}

// spanIsRecording recording span 是否仍在记录。Python: span.is_recording()
// ReadOnlySpan 无 IsRecording 面：SDK recording span 额外实现（鸭子式断言）；
// 已结束 span 由 SDK 内部实现该面，noop/自实现 span 判 false（保守不发布）。
func spanIsRecording(span sdktrace.ReadOnlySpan) bool {
	if rs, ok := span.(interface{ IsRecording() bool }); ok {
		return rs.IsRecording()
	}
	return false
}

// parentSpanIDOf 父 span id 小写 hex（无父为 nil）。Python: :653-654
func parentSpanIDOf(span sdktrace.ReadOnlySpan) *string {
	sc := span.Parent()
	if !sc.IsValid() {
		return nil
	}
	text := sc.SpanID().String()
	return &text
}

// attributesMap span 属性转键值表。Python: attributes = span.attributes or {}
func attributesMap(span sdktrace.ReadOnlySpan) map[string]attribute.Value {
	out := make(map[string]attribute.Value)
	for _, kv := range span.Attributes() {
		out[string(kv.Key)] = kv.Value
	}
	return out
}

// attributeTextPtr 属性文本值（缺失/空为 nil）；Python str(value).strip() 语义。
// Python: :289-301 _attribute_text
func attributeTextPtr(attributes map[string]attribute.Value, keys ...string) *string {
	for _, key := range keys {
		value, ok := attributes[key]
		if !ok {
			continue
		}
		text := strings.TrimSpace(value.String())
		if text == "" {
			continue
		}
		if value.Type() == attribute.STRING {
			text = strings.TrimSpace(value.AsString())
			if text == "" {
				continue
			}
		}
		return &text
	}
	return nil
}

// agentModeOf 显式请求模式；无则按 Team 身份推断 "team"。Python: :303-311
func agentModeOf(attributes map[string]attribute.Value) *string {
	if explicit := attributeTextPtr(attributes, UCAgentMode); explicit != nil {
		return explicit
	}
	if attributeTextPtr(attributes, ATTeamID, ATTeamName) != nil {
		text := "team"
		return &text
	}
	return nil
}

// goroutineID 当前 goroutine 标识（Python threading.get_ident 的对应物）。
func goroutineID() uint64 {
	var buffer [64]byte
	n := runtime.Stack(buffer[:], false)
	// 形如 "goroutine 123 [running]:"
	fields := strings.Fields(string(buffer[:n]))
	if len(fields) < 2 {
		return 0
	}
	id, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return 0
	}
	return id
}

// waitCondWithTimeout 带超时的 Cond.Wait（Go 无原生面：到期定时器广播唤醒）。
func waitCondWithTimeout(cond *sync.Cond, timeout time.Duration) {
	timer := time.AfterFunc(timeout, func() {
		cond.L.Lock()
		cond.Broadcast()
		cond.L.Unlock()
	})
	cond.Wait()
	timer.Stop()
}

// 编译期锚点：实现 SpanProcessor 接口。
var _ sdktrace.SpanProcessor = (*SpanRecordProcessor)(nil)

// ──────────────────────────── 主体（Task 5） ────────────────────────────

// SpanRecordProcessor 把每条结束 span 编码一次并扇出给已登记消费者。
// consumer 按对象身份去重；其 consume 实现必须保持快速（通常是有界
// put_nowait）；持久化、重试与队列归属属于宿主应用而非 Agent Core。
// Python: span_record_processor.py:320-753 SpanRecordProcessor
type SpanRecordProcessor struct {
	registrations   []*consumerRegistration
	spanRevisions   map[[2]string]int
	callbackCurrent *consumerRegistration
	callbackDepth   int
	mu              sync.Mutex
	cond            *sync.Cond
}

// NewSpanRecordProcessor 构造。Python: span_record_processor.py:328-333
func NewSpanRecordProcessor() *SpanRecordProcessor {
	p := &SpanRecordProcessor{
		spanRevisions: map[[2]string]int{},
	}
	p.cond = sync.NewCond(&p.mu)
	return p
}

// AddConsumer 按对象身份登记 consumer 一次；身份已存在则幂等；
// 该身份的注销仍在进行中时报错。Python: :335-357 add_consumer
func (p *SpanRecordProcessor) AddConsumer(consumer OtlpSpanRecordConsumer) error {
	if consumer == nil {
		return errConsumerMissingConsume
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, registration := range p.registrations {
		if registration.consumer != consumer {
			continue
		}
		if registration.accepting {
			return nil
		}
		return errConsumerUnregisterInProgress
	}
	p.registrations = append(p.registrations, &consumerRegistration{
		consumer:     consumer,
		accepting:    true,
		leaseThreads: map[uint64]int{},
	})
	return nil
}

// RemoveConsumer 停收并等待已持租约的在途回调。
// 该等待是控制面屏障：on_end 从不等待其他线程或 consumer 持久化。
// 自我注销的 consumer 等待其他线程，但排除自己正在执行的回调——它在
// consume 返回时释放。Python: :359-408 remove_consumer
func (p *SpanRecordProcessor) RemoveConsumer(consumer OtlpSpanRecordConsumer, timeoutMillis int64) error {
	if timeoutMillis < 0 {
		return errNegativeTimeout
	}
	deadline := time.Now().Add(time.Duration(timeoutMillis) * time.Millisecond)
	threadID := goroutineID()
	p.mu.Lock()
	defer p.mu.Unlock()
	registration := p.findRegistrationLocked(consumer)
	if registration == nil {
		return nil
	}
	current := p.callbackCurrent
	ownsTargetCallback := current == registration
	sameThreadLeases := registration.leaseThreads[threadID]
	if sameThreadLeases > 0 && !ownsTargetCallback {
		return errCrossConsumerUnregister
	}
	registration.accepting = false
	excludedLeases := 0
	if ownsTargetCallback {
		excludedLeases = sameThreadLeases
	}
	registration.unregisterWaiters++
	defer func() {
		registration.unregisterWaiters--
		if registration.inFlight == 0 && registration.unregisterWaiters == 0 {
			p.discardRegistrationLocked(registration)
		}
	}()
	for registration.inFlight > excludedLeases {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return errUnregisterTimeout
		}
		waitCondWithTimeout(p.cond, remaining)
	}
	return nil
}

// OnStart 发布 started 快照。Python: :411-413 on_start
func (p *SpanRecordProcessor) OnStart(_ context.Context, span sdktrace.ReadWriteSpan) {
	p.PublishSnapshot(span, "started")
}

// PublishSnapshot 发布一份仍记录中 span 的完整当前快照。
// 入参收窄为 sdktrace.ReadOnlySpan（2026-12-19 用户裁决：显式契约优于宽接口；
// 生产 provider 恒为 sdktrace provider，recording span 天然实现该面；
// 非 SDK noop span 的跳过语义由调用方 asReadOnlySpan 承担）。
// Python: :415-443 publish_snapshot
func (p *SpanRecordProcessor) PublishSnapshot(span sdktrace.ReadOnlySpan, updateKind string) {
	registrations := p.acquireSnapshotLeases()
	if len(registrations) == 0 {
		return
	}
	identity, err := spanIdentityOfReadOnly(span)
	if err != nil {
		releaseAll(p, registrations)
		logger.Warn(logComponent).Err(err).Msg("span_record_processor: failed to identify recording span")
		return
	}
	if !spanIsRecording(span) {
		// Python: not span.is_recording() → 释放租约返回
		for _, registration := range registrations {
			p.releaseLease(registration)
		}
		return
	}
	p.mu.Lock()
	revision := p.spanRevisions[identity] + 1
	p.spanRevisions[identity] = revision
	p.mu.Unlock()
	record, err := p.buildSnapshotRecord(span, updateKind, revision)
	if err != nil {
		releaseAll(p, registrations)
		logger.Warn(logComponent).Err(err).Msg("span_record_processor: failed to encode recording span")
		return
	}
	p.deliverSnapshot(registrations, record)
}

// PublishStreamFrame 把一条模型流帧扇出给每个具备帧能力的 consumer。
// 帧是增量而非快照：下游任何环节都不得把它合并掉，丢一帧即永久丢失一份
// 增量。它保持廉价，靠的是帧只携带自己的增量而非整个 span。
// Python: :445-477 publish_stream_frame
func (p *SpanRecordProcessor) PublishStreamFrame(record StreamFrameRecord) {
	registrations := p.acquireStreamFrameLeases()
	if len(registrations) == 0 {
		return
	}
	p.mu.Lock()
	p.callbackDepth++
	p.mu.Unlock()
	for _, registration := range registrations {
		p.pushCallbackCurrent(registration)
		frameConsumerOf(registration.consumer).ConsumeStreamFrame(record)
		p.popCallbackCurrent()
		p.releaseLease(registration)
	}
	p.mu.Lock()
	p.callbackDepth--
	p.mu.Unlock()
}

// OnEnd 交付一条不可变 record，不影响业务路径。
// Python: :479-527 on_end
func (p *SpanRecordProcessor) OnEnd(span sdktrace.ReadOnlySpan) {
	registrations := p.acquireLeases()
	identity, idErr := spanIdentityOfReadOnly(span)
	if len(registrations) == 0 {
		if idErr != nil {
			logger.Warn(logComponent).Err(idErr).Msg("span_record_processor: failed to identify ended span")
			return
		}
		p.mu.Lock()
		delete(p.spanRevisions, identity)
		p.mu.Unlock()
		return
	}
	if idErr != nil {
		releaseAll(p, registrations)
		logger.Warn(logComponent).Err(idErr).Msg("span_record_processor: failed to identify ended span")
		return
	}
	revision := p.nextRevision(identity)
	record, err := p.buildRecord(span, revision)
	if err != nil {
		releaseAll(p, registrations)
		logger.Warn(logComponent).Err(err).Msg("span_record_processor: failed to encode ended span")
		return
	}
	for _, registration := range registrations {
		p.pushCallbackCurrent(registration)
		registration.consumer.Consume(record)
		p.popCallbackCurrent()
		p.releaseLease(registration)
	}
	p.mu.Lock()
	delete(p.spanRevisions, identity)
	p.mu.Unlock()
}

// ForceFlush 立即返回；consumer 自持队列与清空生命周期。
// Python 返回 True（:744-746）；Go SpanProcessor 接口形态为 error。
func (p *SpanRecordProcessor) ForceFlush(_ context.Context) error { return nil }

// Shutdown 把 consumer 生命周期留给宿主应用。
// 进程级 processor 可在全部 demand 释放后挂到重新初始化的 provider 上；
// 此处清空注册表会静默断开仍存活的 Swarm 队列；宿主在队列消失时显式注销。
// Python: :748-752
func (p *SpanRecordProcessor) Shutdown(_ context.Context) error { return nil }

// ──────────────────────────── 非导出方法 ────────────────────────────

// deliverSnapshot 把快照扇出给快照租约持有者。Python: :529-555 _deliver_snapshot
func (p *SpanRecordProcessor) deliverSnapshot(registrations []*consumerRegistration, record OtlpSpanSnapshotRecord) {
	for _, registration := range registrations {
		p.pushCallbackCurrent(registration)
		snapshotConsumerOf(registration.consumer).ConsumeSnapshot(record)
		p.popCallbackCurrent()
		p.releaseLease(registration)
	}
}

// findRegistrationLocked 按身份查找注册项（须持锁）。Python: :557-564
func (p *SpanRecordProcessor) findRegistrationLocked(consumer OtlpSpanRecordConsumer) *consumerRegistration {
	for _, registration := range p.registrations {
		if registration.consumer == consumer {
			return registration
		}
	}
	return nil
}

// discardRegistrationLocked 移除一个注册项（须持锁）。Python: :566-570
func (p *SpanRecordProcessor) discardRegistrationLocked(registration *consumerRegistration) {
	kept := p.registrations[:0]
	for _, existing := range p.registrations {
		if existing != registration {
			kept = append(kept, existing)
		}
	}
	p.registrations = kept
}

// acquireLeases 获取全部接受 record 的注册项租约。Python: :573-586
func (p *SpanRecordProcessor) acquireLeases() []*consumerRegistration {
	return p.acquireLeasesFiltered(func(registration *consumerRegistration) bool {
		return registration.accepting
	})
}

// acquireSnapshotLeases 获取具备存活快照能力的注册项租约。Python: :588-601
func (p *SpanRecordProcessor) acquireSnapshotLeases() []*consumerRegistration {
	return p.acquireLeasesFiltered(func(registration *consumerRegistration) bool {
		return registration.accepting && snapshotConsumerOf(registration.consumer) != nil
	})
}

// acquireStreamFrameLeases 获取具备流帧能力的注册项租约。Python: :603-616
func (p *SpanRecordProcessor) acquireStreamFrameLeases() []*consumerRegistration {
	return p.acquireLeasesFiltered(func(registration *consumerRegistration) bool {
		return registration.accepting && frameConsumerOf(registration.consumer) != nil
	})
}

// acquireLeasesFiltered 租约获取公共体：过滤 + in_flight/线程租约计数。
func (p *SpanRecordProcessor) acquireLeasesFiltered(accept func(*consumerRegistration) bool) []*consumerRegistration {
	threadID := goroutineID()
	p.mu.Lock()
	defer p.mu.Unlock()
	var registrations []*consumerRegistration
	for _, registration := range p.registrations {
		if accept(registration) {
			registrations = append(registrations, registration)
		}
	}
	for _, registration := range registrations {
		registration.inFlight++
		registration.leaseThreads[threadID] = registration.leaseThreads[threadID] + 1
	}
	return registrations
}

// nextRevision 身份内单调递增 revision。Python: :618-622
func (p *SpanRecordProcessor) nextRevision(identity [2]string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	revision := p.spanRevisions[identity] + 1
	p.spanRevisions[identity] = revision
	return revision
}

// releaseLease 释放一条租约；注销等待者满足后丢弃注册项并广播。
// Python: :624-640 _release_lease
func (p *SpanRecordProcessor) releaseLease(registration *consumerRegistration) {
	threadID := goroutineID()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.releaseLeaseLocked(registration, threadID)
	p.cond.Broadcast()
}

// releaseLeaseLocked releaseLease 的持锁体。
func (p *SpanRecordProcessor) releaseLeaseLocked(registration *consumerRegistration, threadID ...uint64) {
	id := goroutineID()
	if len(threadID) > 0 {
		id = threadID[0]
	}
	registration.inFlight--
	threadLeases := registration.leaseThreads[id] - 1
	if threadLeases > 0 {
		registration.leaseThreads[id] = threadLeases
	} else {
		delete(registration.leaseThreads, id)
	}
	if registration.inFlight == 0 && !registration.accepting && registration.unregisterWaiters == 0 {
		p.discardRegistrationLocked(registration)
	}
}

// releaseAll 全量释放（异常路径）。Python: except 分支的逐个 release
func releaseAll(p *SpanRecordProcessor, registrations []*consumerRegistration) {
	for _, registration := range registrations {
		p.releaseLease(registration)
	}
}

// pushCallbackCurrent 进入一个 consumer 的回调本地作用域。
// Python: threading.local current_registration 的 Go 等价（同一 goroutine 内
// 串行配对使用）。
func (p *SpanRecordProcessor) pushCallbackCurrent(registration *consumerRegistration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.callbackCurrent = registration
	p.callbackDepth++
}

// popCallbackCurrent 退出回调本地作用域。
func (p *SpanRecordProcessor) popCallbackCurrent() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.callbackDepth--
	if p.callbackDepth <= 0 {
		p.callbackCurrent = nil
	}
}

// buildRecord 组装一条结束 span 的 record。Python: :651-696 _build_record
func (p *SpanRecordProcessor) buildRecord(span sdktrace.ReadOnlySpan, recordRevision int) (OtlpSpanRecord, error) {
	identity, idErr := spanIdentityOfReadOnly(span)
	if idErr != nil {
		return OtlpSpanRecord{}, idErr
	}
	traceID, spanID := identity[0], identity[1]
	if span.StartTime().IsZero() || span.EndTime().IsZero() {
		return OtlpSpanRecord{}, errRecordNeedsTimestamps
	}
	attributes := attributesMap(span)
	record := NewOtlpSpanRecord()
	// 已结束 span 天然不可变，无需防御拷贝。
	record.payload = newLazyOtlpPayload(func() ([]byte, []AddressedSequence) {
		return EncodeSpanWithAddressedSequences(span)
	})
	record.TraceID = traceID
	record.SpanID = spanID
	record.ParentSpanID = parentSpanIDOf(span)
	record.StartTimeUnixNano = span.StartTime().UnixNano()
	record.EndTimeUnixNano = span.EndTime().UnixNano()
	record.SessionID = attributeTextPtr(attributes, GenAIConversationID)
	record.RequestID = attributeTextPtr(attributes, UCRequestID)
	record.RunID = attributeTextPtr(attributes, UCRunID)
	record.AgentMode = agentModeOf(attributes)
	schemaVersion := attributeTextPtr(attributes, UCTrajectorySchemaVersion)
	if schemaVersion == nil {
		text := TrajectorySpanSchemaVersion
		schemaVersion = &text
	}
	record.SchemaVersion = *schemaVersion
	record.RecordRevision = recordRevision
	record.ObservedTimeUnixNano = time.Now().UnixNano()
	record.ExecutionSubjectID = attributeTextPtr(attributes, UCExecutionSubjectID)
	record.ExecutionSubjectDisplayName = attributeTextPtr(attributes, UCExecutionSubjectDisplayName)
	record.ExecutionSubjectKind = attributeTextPtr(attributes, UCExecutionSubjectKind)
	record.ExecutionSubjectParentID = attributeTextPtr(attributes, UCExecutionSubjectParentID)
	record.ExecutionSubjectSessionID = attributeTextPtr(attributes, UCExecutionSubjectSessionID)
	return record, nil
}

// buildSnapshotRecord 组装一条 recording span 的快照记录。
// Python: :698-742 _build_snapshot_record
func (p *SpanRecordProcessor) buildSnapshotRecord(span sdktrace.ReadOnlySpan, updateKind string, recordRevision int) (OtlpSpanSnapshotRecord, error) {
	identity, idErr := spanIdentityOfReadOnly(span)
	if idErr != nil {
		return OtlpSpanSnapshotRecord{}, idErr
	}
	traceID, spanID := identity[0], identity[1]
	if span.StartTime().IsZero() {
		return OtlpSpanSnapshotRecord{}, errSnapshotNeedsTimestamp
	}
	attributes := attributesMap(span)
	record := NewOtlpSpanSnapshotRecord()
	// span 仍在记录中：先冻结再交付。
	record.payload = newLazyOtlpPayload(func() ([]byte, []AddressedSequence) {
		return EncodeSpanWithAddressedSequences(snapshotOf(span))
	})
	record.TraceID = traceID
	record.SpanID = spanID
	record.ParentSpanID = parentSpanIDOf(span)
	record.Name = span.Name()
	record.StartTimeUnixNano = span.StartTime().UnixNano()
	record.ObservedTimeUnixNano = time.Now().UnixNano()
	record.RecordRevision = recordRevision
	record.UpdateKind = updateKind
	record.SessionID = attributeTextPtr(attributes, GenAIConversationID)
	record.RequestID = attributeTextPtr(attributes, UCRequestID)
	record.RunID = attributeTextPtr(attributes, UCRunID)
	record.AgentMode = agentModeOf(attributes)
	schemaVersion := attributeTextPtr(attributes, UCTrajectorySchemaVersion)
	if schemaVersion == nil {
		text := TrajectorySpanSchemaVersion
		schemaVersion = &text
	}
	record.SchemaVersion = *schemaVersion
	record.ExecutionSubjectID = attributeTextPtr(attributes, UCExecutionSubjectID)
	record.ExecutionSubjectDisplayName = attributeTextPtr(attributes, UCExecutionSubjectDisplayName)
	record.ExecutionSubjectKind = attributeTextPtr(attributes, UCExecutionSubjectKind)
	record.ExecutionSubjectParentID = attributeTextPtr(attributes, UCExecutionSubjectParentID)
	record.ExecutionSubjectSessionID = attributeTextPtr(attributes, UCExecutionSubjectSessionID)
	return record, nil
}
