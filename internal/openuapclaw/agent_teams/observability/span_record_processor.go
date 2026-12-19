// Package observability 的帧通道数据面：三类 record、consumer 协议与惰性编码。
// Python: openjiuwen/extensions/observability/span_record_processor.py:41-263 一比一。
//
// 帧通道是标准 exporter 链之外的第二条出线（SpanRecordProcessor，Task 5 实现
// 主体）：span 结束编码为带寻址引用的单 span OTLP record；运行中推快照；
// 流帧独立于快照路径传递。consumer 必须快（通常是有界 put_nowait），
// 持久化、重试与队列归属属于宿主应用而非本面。
package observability

import (
	"sync"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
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
	consumer  OtlpSpanRecordConsumer
	accepting bool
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

// ensureSdkReadable 编译期锚点：快照编码面依赖 ReadOnlySpan 读属性。
var _ = sdktrace.ReadOnlySpan(nil)
