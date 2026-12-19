// Swarm 轨迹持久化边界的类型化记录。
// Python: jiuwenswarm/observability/models.py 全量。
package store

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/rs/zerolog"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	agentteamsobs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SequenceNodeData 内容寻址序列的一个前缀。Python: models.py:49-55
type SequenceNodeData struct {
	// SeqHash 本前缀链哈希
	SeqHash string
	// PrevHash 前一前缀链哈希；首元素为空串（落库为 NULL）
	PrevHash string
	// BlobHash 本元素内容哈希
	BlobHash string
	// Depth 前缀深度（1 起）
	Depth int
}

// AddressedSequenceData 一条以链表达的属性值重述，及其引入的内容。
// GenAI 约定让每次调用陈述全部输入；存储对每个不同元素只存一份、每个不同
// 前缀只存一个节点，因此一段会话只按新增计费而非重述计费。
// Python: models.py:57-99 AddressedSequenceData
type AddressedSequenceData struct {
	// Key 序列来源的属性
	Key string
	// SeqHash 完整序列哈希（record 保存的引用）
	SeqHash string
	// Depth 元素个数
	Depth int
	// Nodes 全链节点，最浅在前
	Nodes []SequenceNodeData
	// Blobs 元素内容，按 blob 哈希
	Blobs map[string][]byte
}

// FromCoreSequence 原样复制一条 Agent Core 发布的序列。
// Python: models.py:81-99 from_core_sequence（类方法）。
func AddressedSequenceDataFromCore(sequence *agentteamsobs.AddressedSequence) (AddressedSequenceData, error) {
	if len(sequence.Nodes) == 0 {
		return AddressedSequenceData{}, errors.New("an addressed sequence states no nodes")
	}
	nodes := make([]SequenceNodeData, 0, len(sequence.Nodes))
	for _, node := range sequence.Nodes {
		nodes = append(nodes, SequenceNodeData{
			SeqHash:  node.SeqHash,
			PrevHash: node.PrevHash,
			BlobHash: node.BlobHash,
			Depth:    node.Depth,
		})
	}
	blobs := make(map[string][]byte, len(sequence.Blobs))
	for k, v := range sequence.Blobs {
		copied := make([]byte, len(v))
		copy(copied, v)
		blobs[k] = copied
	}
	return AddressedSequenceData{
		Key:     sequence.Key,
		SeqHash: sequence.SeqHash,
		Depth:   sequence.Depth,
		Nodes:   nodes,
		Blobs:   blobs,
	}, nil
}

// StreamFrameData 写线程队列收到的单条模型流帧不可变副本。
// 帧是增量而非快照：它陈述模型答案的一段，只在与其相邻帧并置时才有意义。
// 任何环节不得合并帧——丢一帧即丢一段后文不再重述的增量。
// Python: models.py:117-145 StreamFrameData
type StreamFrameData struct {
	// SessionID 帧所属会话
	SessionID string
	// ExecutionSubjectID 拥有链路的执行主体
	ExecutionSubjectID string
	// TraceID 所属 trace
	TraceID string
	// SpanID 所属 span
	SpanID string
	// Sequence 每 span 帧计数器
	Sequence int64
	// Kind 帧种类（闭集代码名）
	Kind string
	// TimestampUnixNano 模型产出帧的时刻；帧在数毫秒内落库，不带独立写时间戳
	TimestampUnixNano int64
	// Text 文本/思考增量
	Text *string
	// ToolCallID 帧贡献到的工具调用
	ToolCallID *string
	// ToolName 帧指名的工具
	ToolName *string
	// ArgumentsDelta 工具参数增量
	ArgumentsDelta *string
}

// StreamFrameDataFromCore 复制一条 Agent Core 发出的流帧。
// Python: models.py:147-190 from_core_frame（类方法）。
func StreamFrameDataFromCore(record agentteamsobs.StreamFrameRecord) (StreamFrameData, error) {
	traceID := normalizeText(&record.TraceID, true)
	spanID := normalizeText(&record.SpanID, true)
	if traceID == nil || spanID == nil {
		return StreamFrameData{}, errors.New("trace_id and span_id are required")
	}
	sessionID := normalizeText(record.SessionID, false)
	if sessionID == nil {
		return StreamFrameData{}, errors.New("session_id is required")
	}
	if record.Sequence < 0 {
		return StreamFrameData{}, errors.New("sequence must be non-negative")
	}
	kind := normalizeText(&record.Kind, false)
	if kind == nil {
		return StreamFrameData{}, errors.New("kind is required")
	}
	if record.TimestampUnixNano < 0 {
		return StreamFrameData{}, errors.New("frame timestamp must be non-negative")
	}
	return StreamFrameData{
		SessionID:          *sessionID,
		ExecutionSubjectID: derefOr(normalizeText(record.ExecutionSubjectID, false), ""),
		TraceID:            *traceID,
		SpanID:             *spanID,
		Sequence:           record.Sequence,
		Kind:               *kind,
		TimestampUnixNano:  record.TimestampUnixNano,
		Text:               frameText(record.Text),
		ToolCallID:         normalizeText(record.ToolCallID, false),
		ToolName:           normalizeText(record.ToolName, false),
		ArgumentsDelta:     frameText(record.ArgumentsDelta),
	}, nil
}

// TraceRecordData Swarm 排队时的不可变副本，不解析也不改写原始 JSON。
// Python: models.py:192-247 TraceRecordData
type TraceRecordData struct {
	// RawJSON 原始 OTLP 字节
	RawJSON []byte
	// RawSha256 未压缩字节的摘要
	RawSha256 string
	// TraceID 小写 hex
	TraceID string
	// SpanID 小写 hex
	SpanID string
	// ParentSpanID 父 span
	ParentSpanID *string
	// StartTimeUnixNano span 开始
	StartTimeUnixNano int64
	// EndTimeUnixNano span 结束
	EndTimeUnixNano int64
	// SessionID 会话
	SessionID *string
	// RequestID 请求
	RequestID *string
	// RunID 运行
	RunID *string
	// AgentMode agent 模式
	AgentMode *string
	// SchemaVersion schema 版本
	SchemaVersion string
	// Source 摄取来源标签（仅诊断用）
	Source string
	// CreatedAt 摄取时刻（Unix 秒）
	CreatedAt int64
	// ExecutionSubjectID 规范轨迹链的归属主体。Agent Core 按
	// (session_id, subject_id) 键控上下文窗口，viewer 按同一对分组与回放；
	// 落列使读者无需解析每个载荷即可跟随一条链。
	ExecutionSubjectID string
	// ExecutionSubjectDisplayName 主体显示名
	ExecutionSubjectDisplayName *string
	// ExecutionSubjectKind 主体种类
	ExecutionSubjectKind *string
	// ExecutionSubjectParentID 主体父级
	ExecutionSubjectParentID *string
	// Lifecycle 生命周期（final/running/abandoned）
	Lifecycle string
	// RecordRevision 记录修订号
	RecordRevision int
	// ObservedTimeUnixNano 观察时刻
	ObservedTimeUnixNano int64
	// UpdateKind 更新种类
	UpdateKind string
	// LogicalSizeBytes 引用重建后该记录的大小。读者按其收到的内容计预算，
	// 它收到的是重建后的 span，所以 raw_json 的携带引用长度会低估一页。
	LogicalSizeBytes int64
	// Sequences 该记录引用的内容寻址序列
	Sequences []AddressedSequenceData
}

// TraceRecordDataFromCore 复制一条 Core 记录并保留原始 UTF-8 字节。
// Python: models.py:249-312 from_core_record（类方法）。
func TraceRecordDataFromCore(record agentteamsobs.OtlpSpanRecord, source string, createdAt *int64) (TraceRecordData, error) {
	rawJSON := record.RawJSON()
	traceID := normalizeText(&record.TraceID, true)
	spanID := normalizeText(&record.SpanID, true)
	if traceID == nil || spanID == nil {
		return TraceRecordData{}, errors.New("trace_id and span_id are required")
	}
	startTime := record.StartTimeUnixNano
	endTime := record.EndTimeUnixNano
	if startTime < 0 || endTime < 0 {
		return TraceRecordData{}, errors.New("span timestamps must be non-negative")
	}
	sourceValue := trimSpaceASCII(source)
	if sourceValue == "" {
		return TraceRecordData{}, errors.New("source is required")
	}
	revision := record.RecordRevision
	if revision < 1 {
		revision = 1
	}
	observed := record.ObservedTimeUnixNano
	if observed <= 0 {
		observed = endTime
	}
	if observed < 0 {
		observed = 0
	}
	sequences, seqErr := addressedSequencesOf(record.Sequences())
	if seqErr != nil {
		return TraceRecordData{}, seqErr
	}
	var createdAtValue int64
	if createdAt != nil {
		createdAtValue = *createdAt
	} else {
		createdAtValue = time.Now().Unix()
	}
	schemaVersion := trimSpaceASCII(record.SchemaVersion)
	if schemaVersion == "" {
		schemaVersion = "2"
	}
	return TraceRecordData{
		RawJSON:                     rawJSON,
		RawSha256:                   sha256Hex(rawJSON),
		TraceID:                     *traceID,
		SpanID:                      *spanID,
		ParentSpanID:                normalizeText(record.ParentSpanID, true),
		StartTimeUnixNano:           startTime,
		EndTimeUnixNano:             endTime,
		SessionID:                   normalizeText(record.SessionID, false),
		RequestID:                   normalizeText(record.RequestID, false),
		RunID:                       normalizeText(record.RunID, false),
		AgentMode:                   normalizeText(record.AgentMode, false),
		SchemaVersion:               schemaVersion,
		Source:                      sourceValue,
		CreatedAt:                   createdAtValue,
		ExecutionSubjectID:          subjectIDOf(record.ExecutionSubjectID),
		ExecutionSubjectDisplayName: normalizeText(record.ExecutionSubjectDisplayName, false),
		ExecutionSubjectKind:        normalizeText(record.ExecutionSubjectKind, false),
		ExecutionSubjectParentID:    normalizeText(record.ExecutionSubjectParentID, false),
		Lifecycle:                   "final",
		RecordRevision:              revision,
		ObservedTimeUnixNano:        observed,
		UpdateKind:                  "completed",
		LogicalSizeBytes:            logicalSizeOf(record.LogicalSizeBytes(), rawJSON),
		Sequences:                   sequences,
	}, nil
}

// TraceRecordDataFromCoreSnapshot 复制一条可独立恢复的存活 span 快照。
// Python: models.py:314-377 from_core_snapshot（类方法）。
func TraceRecordDataFromCoreSnapshot(record agentteamsobs.OtlpSpanSnapshotRecord, source string, createdAt *int64) (TraceRecordData, error) {
	rawJSON := record.RawJSON()
	traceID := normalizeText(&record.TraceID, true)
	spanID := normalizeText(&record.SpanID, true)
	if traceID == nil || spanID == nil {
		return TraceRecordData{}, errors.New("trace_id and span_id are required")
	}
	startTime := record.StartTimeUnixNano
	observedTime := record.ObservedTimeUnixNano
	revision := record.RecordRevision
	if startTime < 0 || observedTime < 0 {
		return TraceRecordData{}, errors.New("span timestamps must be non-negative")
	}
	if revision < 1 {
		return TraceRecordData{}, errors.New("record_revision must be positive")
	}
	sourceValue := trimSpaceASCII(source)
	updateKind := trimSpaceASCII(record.UpdateKind)
	// running 是现行存储契约；兼容地接受更早的 provisional 别名，但在重启恢复
	// 与终态状态机看到记录之前先归一化。
	snapshotLifecycle := trimSpaceASCII(record.Lifecycle)
	if snapshotLifecycle == "" {
		snapshotLifecycle = "running"
	}
	snapshotLifecycle = trimSpaceASCII(lowerASCII(snapshotLifecycle))
	if sourceValue == "" || updateKind == "" {
		return TraceRecordData{}, errors.New("source and update_kind are required")
	}
	if snapshotLifecycle != "running" && snapshotLifecycle != "provisional" {
		return TraceRecordData{}, errors.New("snapshot lifecycle must be running or provisional")
	}
	sequences, seqErr := addressedSequencesOf(record.Sequences())
	if seqErr != nil {
		return TraceRecordData{}, seqErr
	}
	var createdAtValue int64
	if createdAt != nil {
		createdAtValue = *createdAt
	} else {
		createdAtValue = time.Now().Unix()
	}
	schemaVersion := trimSpaceASCII(record.SchemaVersion)
	if schemaVersion == "" {
		schemaVersion = "2"
	}
	return TraceRecordData{
		RawJSON:                     rawJSON,
		RawSha256:                   sha256Hex(rawJSON),
		TraceID:                     *traceID,
		SpanID:                      *spanID,
		ParentSpanID:                normalizeText(record.ParentSpanID, true),
		StartTimeUnixNano:           startTime,
		EndTimeUnixNano:             0,
		SessionID:                   normalizeText(record.SessionID, false),
		RequestID:                   normalizeText(record.RequestID, false),
		RunID:                       normalizeText(record.RunID, false),
		AgentMode:                   normalizeText(record.AgentMode, false),
		SchemaVersion:               schemaVersion,
		Source:                      sourceValue,
		CreatedAt:                   createdAtValue,
		ExecutionSubjectID:          subjectIDOf(record.ExecutionSubjectID),
		ExecutionSubjectDisplayName: normalizeText(record.ExecutionSubjectDisplayName, false),
		ExecutionSubjectKind:        normalizeText(record.ExecutionSubjectKind, false),
		ExecutionSubjectParentID:    normalizeText(record.ExecutionSubjectParentID, false),
		Lifecycle:                   "running",
		RecordRevision:              revision,
		ObservedTimeUnixNano:        observedTime,
		UpdateKind:                  updateKind,
		LogicalSizeBytes:            logicalSizeOf(-1, rawJSON),
		Sequences:                   sequences,
	}, nil
}

// CommittedTraceUpdate 一次写事务内某会话与 trace 的最高已提交修订。
// frame_seq 是第二个独立水位：记录与流帧按各自序列推进，若只看 revision，
// 读者永远学不到"某 span 记录未变但新帧已落"这件事。
// Python: models.py:379-395 CommittedTraceUpdate
type CommittedTraceUpdate struct {
	// SessionID 会话
	SessionID string
	// TraceID trace
	TraceID string
	// Revision 最高已提交修订
	Revision int
	// StoreEpoch epoch 快照
	StoreEpoch *string
	// Lifecycle 生命周期
	Lifecycle string
	// FrameSeq 帧水位（0 即无帧）
	FrameSeq int64
}

// WriteBatchResult 一次已提交写事务的结果。Python: models.py:397-401
type WriteBatchResult struct {
	// Inserted 落库条数
	Inserted int
	// Conflicts 冲突条数
	Conflicts int
	// Updates 各可见 trace 的提交更新
	Updates []CommittedTraceUpdate
}

// TraceSinkStats 记录 sink 计数器快照。Python: models.py:403-414
type TraceSinkStats struct {
	// Accepted 接收条数
	Accepted int64
	// Committed 提交条数
	Committed int64
	// Dropped 丢弃条数
	Dropped int64
	// Failed 失败条数
	Failed int64
	// Conflicts 冲突条数
	Conflicts int64
	// Queued 在队条数
	Queued int64
	// Coalesced 合并掉的快照条数
	Coalesced int64
	// EvictedProvisional 被挤出队列的 provisional 条数
	EvictedProvisional int64
	// DroppedFinal 被丢弃的终态条数
	DroppedFinal int64
	// StaleIgnored 因过期被忽略的条数
	StaleIgnored int64
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// normalizeText 去首尾空白；空得 nil。lowercase=true 时整体小写。
// Python: models.py:416-423 _normalize_text。
func normalizeText(value *string, lowercase bool) *string {
	if value == nil {
		return nil
	}
	normalized := trimSpaceASCII(*value)
	if normalized == "" {
		return nil
	}
	if lowercase {
		normalized = lowerASCII(normalized)
	}
	return &normalized
}

// addressedSequencesOf 复制 Core 记录引用的序列；未陈述序列的记录（早于内容
// 寻址）整条路径退化为按原样存载荷。Python: models.py:425-432。
func addressedSequencesOf(stated []agentteamsobs.AddressedSequence) ([]AddressedSequenceData, error) {
	if len(stated) == 0 {
		return nil, nil
	}
	out := make([]AddressedSequenceData, 0, len(stated))
	for i := range stated {
		copied, err := AddressedSequenceDataFromCore(&stated[i])
		if err != nil {
			loggerErrorOf(err)
			return nil, err
		}
		out = append(out, copied)
	}
	return out, nil
}

// logicalSizeOf 引用重建后读者收到的大小；未陈述即原始载荷长度。
// Python: models.py:434-443 _logical_size。
func logicalSizeOf(stated int64, rawJSON []byte) int64 {
	if stated > 0 {
		return stated
	}
	return int64(len(rawJSON))
}

// frameText 帧文本原样返回；不携带内容时为 nil。帧文本是模型答案的增量，
// 首尾空白即内容：按记录元数据那样修剪会在读者拼接流时把词粘连，还会丢掉
// 整帧只有一个空格的帧。Python: models.py:445-454 _frame_text。
func frameText(value *string) *string {
	if value == nil {
		return nil
	}
	if *value == "" {
		return nil
	}
	return value
}

// subjectIDOf 拥有该记录的执行主体；未显式陈述即主 agent——与 Agent Core
// 打点和 viewer 分组用同一个默认值。Python: models.py:456-462 _subject_id。
func subjectIDOf(value *string) string {
	if normalized := normalizeText(value, false); normalized != nil {
		return *normalized
	}
	return "main"
}

// sha256Hex 字节摘要的 hex。
func sha256Hex(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

// derefOr 指针取值，nil 时给默认。
func derefOr(value *string, fallback string) string {
	if value == nil {
		return fallback
	}
	return *value
}

// lowerASCII ASCII 小写。
func lowerASCII(s string) string {
	out := []byte(s)
	for i, b := range out {
		if b >= 'A' && b <= 'Z' {
			out[i] = b + 32
		}
	}
	return string(out)
}

// loggerErrorOf 模型层错误日志。
func loggerErrorOf(err error) {
	loggerOf().Err(err).Msg("[trajectory] record conversion failed")
}

// loggerOf 包内日志组件绑定（由 store.go 的 logComponent 提供）。
func loggerOf() *zerolog.Event {
	return logger.Error(logComponent)
}
