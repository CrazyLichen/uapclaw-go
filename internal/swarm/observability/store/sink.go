// 有界 AgentServer 消费者与 SQLite 写者，承载 Core OTLP 记录。
// Python: jiuwenswarm/observability/sink.py 全量。
package store

import (
	"container/list"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	agentteamsobs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
)

const sinkLogComponent = logger.ComponentChannel

// ──────────────────────────── 常量 ────────────────────────────

// sink 周期与阈值常量（Python: sink.py:26-53）。
const (
	// RetentionIntervalSeconds 写者线程上过期清理的间隔
	RetentionIntervalSeconds = 3600
	// StaleDatabaseSweepIntervalSeconds 路由器查找过期会话库的间隔
	StaleDatabaseSweepIntervalSeconds = 3600
	// SessionWriterIdleSeconds 会话写者空闲退休阈值
	SessionWriterIdleSeconds = 300.0
	// maxFramesPerBatch 单批帧上限：快速流的一窗帧远多于 span，帧要排到
	// 记录批大小之外，不能积压出越来越长的滞后
	maxFramesPerBatch = 512
)

// writeRetryDelaysSeconds 瞬态 SQLite 争用的重试延迟。两次五秒 busy 等待加上
// 一次重试延迟仍低于默认十五秒关停期限。Python: _WRITE_RETRY_DELAYS_SECONDS :30。
var writeRetryDelaysSeconds = []time.Duration{50 * time.Millisecond}

// 队列条目种类：三类共用一条路由决策（哪个会话拥有该记录）。
// Python: _RECORD_FINAL/_RECORD_SNAPSHOT/_RECORD_FRAME :44-47。
const (
	recordKindFinal    = "final"
	recordKindSnapshot = "snapshot"
	recordKindFrame    = "frame"
)

// CommitCallback 提交后通知回调。Python: CommitCallback :25。
type CommitCallback func([]CommittedTraceUpdate)

// ──────────────────────────── 结构体 ────────────────────────────

// TrajectoryRecordSink 以有界队列和一个写者 goroutine 支撑的快速 Core 消费者。
// Python: sink.py:66-101 TrajectoryRecordSink。
type TrajectoryRecordSink struct {
	settings config.TrajectoryStoreSettings
	store    *TrajectoryStore

	onCommit CommitCallback

	queueMu       sync.Mutex
	queue         *list.List
	snapshotMu    sync.Mutex
	snapshotOrder *list.List
	snapshotPending map[string]*agentteamsobs.OtlpSpanSnapshotRecord
	frameQueue    *list.List

	workAvailable *sync.Cond
	stateLock     sync.Mutex
	statsLock     sync.Mutex
	ready         chan struct{}
	readyOnce     sync.Once
	stopRequested chan struct{}
	stopOnce      sync.Once
	writing       chan struct{}
	writingSet    bool

	writerStarted bool

	startupError error
	accepting    bool

	accepted           int64
	committed          int64
	dropped            int64
	failed             int64
	conflicts          int64
	coalesced          int64
	evictedProvisional int64
	droppedFinal       int64
	staleIgnored       int64
	droppedFrames      int64
}

// NewTrajectoryRecordSink 构造（store 可注入，缺省按 settings 新建）。
// Python: :74-101。
func NewTrajectoryRecordSink(settings config.TrajectoryStoreSettings, onCommit CommitCallback, store *TrajectoryStore) *TrajectoryRecordSink {
	if store == nil {
		store = NewTrajectoryStore(
			settings.DatabasePath,
			settings.RetentionDays,
			settings.DiscardFinalSpanFrames,
		)
	}
	sink := &TrajectoryRecordSink{
		settings:        settings,
		store:           store,
		onCommit:        onCommit,
		queue:           list.New(),
		snapshotOrder:   list.New(),
		snapshotPending: map[string]*agentteamsobs.OtlpSpanSnapshotRecord{},
		frameQueue:      list.New(),
	}
	sink.workAvailable = sync.NewCond(&sink.stateLock)
	return sink
}

// recordIdentity (trace_id, span_id) 身份键。
func recordIdentity(traceID, spanID string) string {
	return strings.ToLower(strings.TrimSpace(traceID)) + "\x00" + strings.ToLower(strings.TrimSpace(spanID))
}

// TrajectorySinkRecord sink 路由记录的封闭联合面（final/snapshot/frame 三类）。
// Python 侧鸭子式传入 record 对象；Go 侧以适配器收敛为强类型联合（替代原
// any 口径），身份/归属/类别读取全部走方法，写者侧经类型断言还原原始记录。
type TrajectorySinkRecord interface {
	// RecordKind 记录类别：recordKindFinal / recordKindSnapshot / recordKindFrame。
	RecordKind() string
	// Identity 归一化的 (trace_id, span_id)。
	Identity() (traceID, spanID string)
	// OwnerSessions (session_id, execution_subject_session_id) 归属。
	OwnerSessions() (sessionID, subjectSessionID string)
}

// finalTrajectoryRecord 终态 Core 记录适配器。
type finalTrajectoryRecord struct{ record agentteamsobs.OtlpSpanRecord }

// RecordKind 类别常量。
func (f finalTrajectoryRecord) RecordKind() string { return recordKindFinal }

// Identity 归一化 (trace_id, span_id)。
func (f finalTrajectoryRecord) Identity() (string, string) {
	return strings.ToLower(strings.TrimSpace(f.record.TraceID)), strings.ToLower(strings.TrimSpace(f.record.SpanID))
}

// OwnerSessions 归属会话。
func (f finalTrajectoryRecord) OwnerSessions() (string, string) {
	return strings.TrimSpace(derefOr(f.record.SessionID, "")), strings.TrimSpace(derefOr(f.record.ExecutionSubjectSessionID, ""))
}

// snapshotTrajectoryRecord 存活快照适配器。
type snapshotTrajectoryRecord struct{ record agentteamsobs.OtlpSpanSnapshotRecord }

// RecordKind 类别常量。
func (s snapshotTrajectoryRecord) RecordKind() string { return recordKindSnapshot }

// Identity 归一化 (trace_id, span_id)。
func (s snapshotTrajectoryRecord) Identity() (string, string) {
	return strings.ToLower(strings.TrimSpace(s.record.TraceID)), strings.ToLower(strings.TrimSpace(s.record.SpanID))
}

// OwnerSessions 归属会话。
func (s snapshotTrajectoryRecord) OwnerSessions() (string, string) {
	return strings.TrimSpace(derefOr(s.record.SessionID, "")), strings.TrimSpace(derefOr(s.record.ExecutionSubjectSessionID, ""))
}

// frameTrajectoryRecord 模型流帧适配器。
type frameTrajectoryRecord struct{ record agentteamsobs.StreamFrameRecord }

// RecordKind 类别常量。
func (f frameTrajectoryRecord) RecordKind() string { return recordKindFrame }

// Identity 归一化 (trace_id, span_id)。
func (f frameTrajectoryRecord) Identity() (string, string) {
	return strings.ToLower(strings.TrimSpace(f.record.TraceID)), strings.ToLower(strings.TrimSpace(f.record.SpanID))
}

// OwnerSessions 归属会话。
func (f frameTrajectoryRecord) OwnerSessions() (string, string) {
	return strings.TrimSpace(derefOr(f.record.SessionID, "")), strings.TrimSpace(derefOr(f.record.ExecutionSubjectSessionID, ""))
}

// recordOwnerIsConsistent 拒收执行会话属于其他会话的 subagent 记录。
// Python: sink.py:56-64。
func recordOwnerIsConsistent(record TrajectorySinkRecord) bool {
	sessionID, subjectSession := record.OwnerSessions()
	if sessionID == "" || subjectSession == "" || subjectSession == sessionID {
		return true
	}
	return strings.HasPrefix(subjectSession, sessionID+"_sub_")
}

// Start 在写者线程上初始化 SQLite 并放开快速消费。初始化失败或超时报错。
// Python: :103-139 start。
func (s *TrajectoryRecordSink) Start(timeout time.Duration) error {
	s.stateLock.Lock()
	if s.writerStarted {
		s.stateLock.Unlock()
		if s.startupError != nil {
			return fmt.Errorf("Trajectory writer failed to initialize: %w", s.startupError)
		}
		return nil
	}
	s.startupError = nil
	s.stopRequested = make(chan struct{})
	s.ready = make(chan struct{})
	s.writing = make(chan struct{})
	var writerStarted bool
	go s.writerMain()
	s.writerStarted = true
	writerStarted = true
	s.stateLock.Unlock()
	_ = writerStarted

	select {
	case <-s.ready:
	case <-time.After(maxDuration(100*time.Millisecond, timeout)):
		s.RequestStop()
		return errors.New("Trajectory writer initialization timed out")
	}
	if s.startupError != nil {
		return fmt.Errorf("Trajectory writer failed to initialize: %w", s.startupError)
	}
	s.stateLock.Lock()
	defer s.stateLock.Unlock()
	if s.stopRequestedClosed() || !s.writerStarted {
		return errors.New("Trajectory writer stopped during initialization")
	}
	s.accepting = true
	return nil
}

// stopRequestedClosed stop_requested 是否已触发。
func (s *TrajectoryRecordSink) stopRequestedClosed() bool {
	select {
	case <-s.stopRequested:
		return true
	default:
		return false
	}
}

// Consume 原子接收一条冻结的 Core 记录，不做存储工作。
// Core 的 processor 发布不可变记录，raw_json 首读时才编码。载荷校验、复制、
// 哈希与 SQLite 工作都留在写者线程，因此满队保持常数成本决策，无人需要的
// 载荷永不被编码。Python: :141-175 consume。
func (s *TrajectoryRecordSink) Consume(record agentteamsobs.OtlpSpanRecord) {
	if !recordOwnerIsConsistent(finalTrajectoryRecord{record}) {
		s.increment("failed", 1)
		logger.Warn(sinkLogComponent).
			Str("session_id", derefOr(record.SessionID, "")).
			Str("subject_session_id", derefOr(record.ExecutionSubjectSessionID, "")).
			Msg("Trajectory record rejected because execution subject belongs to another session")
		return
	}
	s.stateLock.Lock()
	if !s.accepting {
		s.stateLock.Unlock()
		s.increment("dropped", 1)
		logger.Warn(sinkLogComponent).Msg("Trajectory record dropped because the sink is not accepting records")
		return
	}
	identity := recordIdentity(record.TraceID, record.SpanID)
	if _, pending := s.snapshotPending[identity]; pending {
		delete(s.snapshotPending, identity)
		s.removeFromSnapshotOrder(identity)
		s.increment("coalesced", 1)
	}
	// 非阻塞入队与 close() 共用一把锁：每条被接受的记录因此在写者收到停止
	// 请求之前可见。
	if s.queue.Len() >= s.settings.QueueSize {
		s.stateLock.Unlock()
		s.increment("dropped", 1)
		s.increment("dropped_final", 1)
		logger.Warn(sinkLogComponent).
			Str("trace_id", record.TraceID).
			Str("span_id", record.SpanID).
			Msg("Trajectory queue is full; SQLite fan-out dropped the record while other configured exporters remain unaffected")
		return
	}
	s.queue.PushBack(queuedItem{payload: finalTrajectoryRecord{record}})
	s.workAvailable.Signal()
	s.stateLock.Unlock()
	s.increment("accepted", 1)
}

// queuedItem 队列条目。
type queuedItem struct {
	payload TrajectorySinkRecord
}

// removeFromSnapshotOrder 从快照顺序表移除。
func (s *TrajectoryRecordSink) removeFromSnapshotOrder(identity string) {
	for element := s.snapshotOrder.Front(); element != nil; element = element.Next() {
		if element.Value.(string) == identity {
			s.snapshotOrder.Remove(element)
			return
		}
	}
}

// ConsumeSnapshot 以身份键控的 latest-wins 合并接收存活快照。
// 此处不读载荷：之后被合并掉的快照绝不该付出一次 OTLP 编码。
// Python: :177-232 consume_snapshot。
func (s *TrajectoryRecordSink) ConsumeSnapshot(record agentteamsobs.OtlpSpanSnapshotRecord) {
	if !recordOwnerIsConsistent(snapshotTrajectoryRecord{record}) {
		s.increment("failed", 1)
		return
	}
	identity := recordIdentity(record.TraceID, record.SpanID)
	revision := record.RecordRevision
	if identity == "\x00" || revision < 1 {
		s.increment("failed", 1)
		logger.Warn(sinkLogComponent).Msg("Trajectory snapshot rejected before queueing: invalid identity or revision")
		return
	}
	s.stateLock.Lock()
	if !s.accepting {
		s.stateLock.Unlock()
		s.increment("dropped", 1)
		return
	}
	if current, pending := s.snapshotPending[identity]; pending {
		if revision <= current.RecordRevision {
			s.stateLock.Unlock()
			s.increment("stale_ignored", 1)
			return
		}
		s.snapshotPending[identity] = &record
		s.moveToSnapshotEnd(identity)
		s.increment("coalesced", 1)
		s.workAvailable.Signal()
		s.stateLock.Unlock()
		s.increment("accepted", 1)
		return
	}
	if s.queue.Len()+len(s.snapshotPending) >= s.settings.QueueSize {
		if len(s.snapshotPending) > 0 {
			s.evictOldestSnapshot()
			s.increment("evicted_provisional", 1)
			s.increment("dropped", 1)
		} else {
			s.stateLock.Unlock()
			s.increment("dropped", 1)
			return
		}
	}
	s.snapshotPending[identity] = &record
	s.snapshotOrder.PushBack(identity)
	s.workAvailable.Signal()
	s.stateLock.Unlock()
	s.increment("accepted", 1)
}

// evictOldestSnapshot 淘汰最旧的待写快照。
func (s *TrajectoryRecordSink) evictOldestSnapshot() {
	if s.snapshotOrder.Len() == 0 {
		return
	}
	oldest := s.snapshotOrder.Front().Value.(string)
	delete(s.snapshotPending, oldest)
	s.snapshotOrder.Remove(s.snapshotOrder.Front())
}

// moveToSnapshotEnd 刷新快照的 LRU 位置。
func (s *TrajectoryRecordSink) moveToSnapshotEnd(identity string) {
	s.removeFromSnapshotOrder(identity)
	s.snapshotOrder.PushBack(identity)
}

// ConsumeStreamFrame 接收一条模型流帧；帧只追加、绝不合并。
// 与 consume_snapshot 不同，这里不合并：一帧陈述一段后文不再重述的增量，
// 丢一帧就是读者在 span 结束前无法填补的空洞。Python: :234-268。
func (s *TrajectoryRecordSink) ConsumeStreamFrame(record agentteamsobs.StreamFrameRecord) {
	if !recordOwnerIsConsistent(frameTrajectoryRecord{record}) {
		s.increment("failed", 1)
		return
	}
	s.stateLock.Lock()
	if !s.accepting {
		s.stateLock.Unlock()
		s.increment("dropped", 1)
		return
	}
	if s.frameQueue.Len() >= s.settings.QueueSize {
		s.stateLock.Unlock()
		s.increment("dropped", 1)
		s.increment("dropped_frames", 1)
		logger.Warn(sinkLogComponent).
			Str("trace_id", record.TraceID).
			Str("span_id", record.SpanID).
			Msg("Trajectory frame queue is full; the live stream will show a gap until the span's complete output arrives")
		return
	}
	s.frameQueue.PushBack(record)
	s.workAvailable.Signal()
	s.stateLock.Unlock()
	s.increment("accepted", 1)
}

// RequestStop 停止接收并请写者排空，但不等待。
// 让持有多 sink 的调用方先启动每个排空再逐个等待，使关停交叠而非串行。
// Python: :270-279。
func (s *TrajectoryRecordSink) RequestStop() {
	s.stateLock.Lock()
	s.accepting = false
	s.stateLock.Unlock()
	s.stopOnce.Do(func() { close(s.stopRequested) })
	s.workAvailable.Broadcast()
}

// Close 停止接收、排空队列并关闭 SQLite。返回写者是否在超时前排干并停止。
// Python: :281-306 close。
func (s *TrajectoryRecordSink) Close(timeout time.Duration) bool {
	s.RequestStop()
	s.stateLock.Lock()
	started := s.writerStarted
	s.stateLock.Unlock()
	if !started {
		return true
	}
	// 等写者退出：writerMain 结束时关 ready 通道之外的 goroutine 状态。
	deadline := time.Now().Add(maxDuration(100*time.Millisecond, timeout))
	for {
		s.stateLock.Lock()
		writingActive := s.writingSet
		hasWork := s.queue.Len() > 0 || len(s.snapshotPending) > 0 || s.frameQueue.Len() > 0
		s.stateLock.Unlock()
		if !writingActive && !hasWork && s.stopRequestedClosed() {
			s.stateLock.Lock()
			s.writerStarted = false
			s.stateLock.Unlock()
			return true
		}
		if time.Now().After(deadline) {
			s.stateLock.Lock()
			queued := s.queue.Len()
			s.stateLock.Unlock()
			logger.Warn(sinkLogComponent).Int("queued", queued).
				Msg("Trajectory writer shutdown timed out")
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Stats 返回 sink 计数器的原子快照。Python: :308-330。
func (s *TrajectoryRecordSink) Stats() TraceSinkStats {
	s.statsLock.Lock()
	defer s.statsLock.Unlock()
	s.stateLock.Lock()
	queued := s.queue.Len() + len(s.snapshotPending) + s.frameQueue.Len()
	s.stateLock.Unlock()
	return TraceSinkStats{
		Accepted:           s.accepted,
		Committed:          s.committed,
		Dropped:            s.dropped,
		Failed:             s.failed,
		Conflicts:          s.conflicts,
		Queued:             int64(queued),
		Coalesced:          s.coalesced,
		EvictedProvisional: s.evictedProvisional,
		DroppedFinal:       s.droppedFinal,
		StaleIgnored:       s.staleIgnored,
	}
}

// SetCommitCallback 原子替换提交后通知回调。Python: :332-336。
func (s *TrajectoryRecordSink) SetCommitCallback(onCommit CommitCallback) {
	s.stateLock.Lock()
	defer s.stateLock.Unlock()
	s.onCommit = onCommit
}

// IsIdle 队列空且无提交进行中。Python: :338-346。
func (s *TrajectoryRecordSink) IsIdle() bool {
	s.stateLock.Lock()
	defer s.stateLock.Unlock()
	return s.queue.Len() == 0 && len(s.snapshotPending) == 0 &&
		s.frameQueue.Len() == 0 && !s.writingSet
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// writerMain 写者主循环：初始化 store、循环取批写入、周期过期清理。
// Python: :348-381 _writer_main。
func (s *TrajectoryRecordSink) writerMain() {
	defer func() {
		if err := recover(); err != nil {
			logger.Error(sinkLogComponent).Msg("[trajectory] writer panicked")
		}
		_ = s.store.Close()
	}()
	if err := s.store.Initialize(); err != nil {
		s.startupError = err
		s.readyOnce.Do(func() { close(s.ready) })
		logger.Error(sinkLogComponent).Err(err).Msg("Trajectory writer initialization failed")
		return
	}
	if _, err := s.store.DeleteExpired(nil); err != nil {
		logger.Error(sinkLogComponent).Err(err).Msg("Initial trajectory retention cleanup failed")
	}
	s.readyOnce.Do(func() { close(s.ready) })
	nextRetentionAt := time.Now().Add(RetentionIntervalSeconds * time.Second)
	flushTimeout := time.Duration(s.settings.FlushIntervalMs) * time.Millisecond
	for {
		s.stateLock.Lock()
		hasWork := s.queue.Len() > 0 || len(s.snapshotPending) > 0 || s.frameQueue.Len() > 0
		stopped := s.stopRequestedClosed()
		s.stateLock.Unlock()
		if stopped && !hasWork {
			return
		}
		s.setWriting(true)
		batch := s.takeBatch(flushTimeout)
		frames := s.takeFrameBatch()
		if len(batch) > 0 || len(frames) > 0 {
			s.writeBatch(batch, frames)
		}
		s.setWriting(false)
		if time.Now().After(nextRetentionAt) {
			if _, err := s.store.DeleteExpired(nil); err != nil {
				logger.Error(sinkLogComponent).Err(err).Msg("Trajectory retention cleanup failed")
			}
			nextRetentionAt = time.Now().Add(RetentionIntervalSeconds * time.Second)
		}
	}
}

// setWriting 置位/清位写中标志。
func (s *TrajectoryRecordSink) setWriting(value bool) {
	s.stateLock.Lock()
	s.writingSet = value
	s.stateLock.Unlock()
}

// takeBatch 取一批（终态记录 + 到期快照）。Python: :383-406 _take_batch。
func (s *TrajectoryRecordSink) takeBatch(timeout time.Duration) []queuedItem {
	s.waitForWork(timeout)
	var batch []queuedItem
	s.stateLock.Lock()
	for len(batch) < s.settings.BatchSize && s.queue.Len() > 0 {
		front := s.queue.Front()
		s.queue.Remove(front)
		batch = append(batch, front.Value.(queuedItem))
	}
	for len(batch) < s.settings.BatchSize && s.snapshotOrder.Len() > 0 {
		identity := s.snapshotOrder.Front().Value.(string)
		s.snapshotOrder.Remove(s.snapshotOrder.Front())
		if snapshot, ok := s.snapshotPending[identity]; ok {
			delete(s.snapshotPending, identity)
			batch = append(batch, queuedItem{payload: snapshotTrajectoryRecord{*snapshot}})
		}
	}
	if s.queue.Len() > 0 || s.snapshotOrder.Len() > 0 {
		s.workAvailable.Signal()
	}
	s.stateLock.Unlock()
	return batch
}

// waitForWork 等待工作可用信号（Cond 语义：持锁等待，超时唤醒兜底）。
func (s *TrajectoryRecordSink) waitForWork(timeout time.Duration) {
	s.stateLock.Lock()
	defer s.stateLock.Unlock()
	if s.queue.Len() > 0 || s.snapshotOrder.Len() > 0 || s.frameQueue.Len() > 0 || s.stopRequestedClosed() {
		return
	}
	timer := time.AfterFunc(maxDuration(time.Millisecond, timeout), func() {
		s.workAvailable.Broadcast()
	})
	s.workAvailable.Wait()
	timer.Stop()
}

// takeFrameBatch 排走已到达的帧，保持其发出顺序。
// 批上限远高于 batch_size：帧小且不能被落下——一条流每个 flush 窗口产出很多
// 帧，推迟它们会让读者看到的答案随模型说话越久滞后越大。
// Python: :408-428 _take_frame_batch。
func (s *TrajectoryRecordSink) takeFrameBatch() []agentteamsobs.StreamFrameRecord {
	limit := s.settings.BatchSize
	if limit < maxFramesPerBatch {
		limit = maxFramesPerBatch
	}
	var frames []agentteamsobs.StreamFrameRecord
	s.stateLock.Lock()
	for len(frames) < limit && s.frameQueue.Len() > 0 {
		front := s.frameQueue.Front()
		s.frameQueue.Remove(front)
		frames = append(frames, front.Value.(agentteamsobs.StreamFrameRecord))
	}
	s.stateLock.Unlock()
	return frames
}

// writeBatch 转换并写入一批。Python: :430-490 _write_batch。
func (s *TrajectoryRecordSink) writeBatch(batch []queuedItem, frameBatch []agentteamsobs.StreamFrameRecord) {
	var records []TraceRecordData
	var commitCount int64
	for _, item := range batch {
		var record TraceRecordData
		var err error
		switch payload := item.payload.(type) {
		case finalTrajectoryRecord:
			record, err = TraceRecordDataFromCore(payload.record, "processor", nil)
		case snapshotTrajectoryRecord:
			record, err = TraceRecordDataFromCoreSnapshot(payload.record, "processor_snapshot", nil)
		default:
			err = errors.New("unknown queued payload kind")
		}
		if err != nil {
			s.increment("failed", 1)
			logger.Warn(sinkLogComponent).Err(err).Msg("Trajectory record rejected by writer")
			continue
		}
		records = append(records, record)
	}
	var frames []StreamFrameData
	for _, frame := range frameBatch {
		converted, err := StreamFrameDataFromCore(frame)
		if err != nil {
			s.increment("failed", 1)
			logger.Warn(sinkLogComponent).Err(err).Msg("Trajectory frame rejected by writer")
			continue
		}
		frames = append(frames, converted)
	}
	if len(records) == 0 && len(frames) == 0 {
		return
	}
	result, writeErr := s.writeRecordsWithRetry(records, frames)
	if writeErr != nil {
		s.increment("failed", int64(len(records)))
		logger.Error(sinkLogComponent).Err(writeErr).
			Msg("Trajectory batch commit failed; records remain available only through existing exporters")
		return
	}
	commitCount = int64(result.Inserted)
	s.increment("committed", commitCount)
	s.increment("conflicts", int64(result.Conflicts))
	s.stateLock.Lock()
	onCommit := s.onCommit
	s.stateLock.Unlock()
	if len(result.Updates) > 0 && onCommit != nil {
		func() {
			defer func() {
				if r := recover(); r != nil {
					logger.Error(sinkLogComponent).Msg("Trajectory commit notification callback failed")
				}
			}()
			onCommit(result.Updates)
		}()
	}
}

// writeRecordsWithRetry 重试瞬态 SQLite 争用而不制造无限排空。
// Python: :492-514 _write_records_with_retry。
func (s *TrajectoryRecordSink) writeRecordsWithRetry(records []TraceRecordData, frames []StreamFrameData) (WriteBatchResult, error) {
	for attempt, delay := range append(writeRetryDelaysSeconds, time.Duration(0)) {
		result, err := s.store.WriteRecords(records, frames)
		if err == nil {
			return result, nil
		}
		retryable := strings.Contains(strings.ToLower(err.Error()), "locked") ||
			strings.Contains(strings.ToLower(err.Error()), "busy")
		lastAttempt := attempt == len(writeRetryDelaysSeconds)
		if !retryable || lastAttempt {
			return WriteBatchResult{}, err
		}
		logger.Warn(sinkLogComponent).Int("attempt", attempt+1).
			Msg("Trajectory SQLite commit contention; retrying batch")
		time.Sleep(delay)
	}
	return WriteBatchResult{}, nil
}

// increment 计数器递增。Python: :516-537。
func (s *TrajectoryRecordSink) increment(counter string, amount int64) {
	s.statsLock.Lock()
	defer s.statsLock.Unlock()
	switch counter {
	case "accepted":
		s.accepted += amount
	case "committed":
		s.committed += amount
	case "dropped":
		s.dropped += amount
	case "failed":
		s.failed += amount
	case "conflicts":
		s.conflicts += amount
	case "coalesced":
		s.coalesced += amount
	case "evicted_provisional":
		s.evictedProvisional += amount
	case "dropped_final":
		s.droppedFinal += amount
	case "stale_ignored":
		s.staleIgnored += amount
	case "dropped_frames":
		s.droppedFrames += amount
	default:
		logger.Error(sinkLogComponent).Str("counter", counter).Msg("unknown trajectory counter")
	}
}

// maxDuration 较大时长。
func maxDuration(a, b time.Duration) time.Duration {
	if a > b {
		return a
	}
	return b
}

// ──────────────────────────── 会话路由器 ────────────────────────────

// sessionWriter 一个会话的写者加上决定何时退休它的时钟。
// 路由器在自己的线程直接喂 sink；两处交接都是有界非阻塞入队，这里的专属
// goroutine 只会把记录在两条队列之间搬来搬去。Python: :539-550 _SessionWriter。
type sessionWriter struct {
	sink         *TrajectoryRecordSink
	lastActivity time.Time
	stopping     bool
}

// TrajectorySessionSinkRouter 非阻塞的进程 sink，把每个会话路由到隔离写者。
// Python: :552-604。
type TrajectorySessionSinkRouter struct {
	settings    config.TrajectoryStoreSettings
	onCommit    CommitCallback
	sinkFactory func(config.TrajectoryStoreSettings, CommitCallback) *TrajectoryRecordSink

	queue      *list.List
	queueMu    sync.Mutex
	writers    map[string]*sessionWriter
	writersMu  sync.Mutex
	orphanPending *list.List
	orphansMu  sync.Mutex

	stateLock sync.Mutex
	statsLock sync.Mutex

	stopRequested chan struct{}
	stopOnce      sync.Once
	ready         chan struct{}
	readyOnce     sync.Once

	accepting    bool
	accepted     int64
	dropped      int64
	failed       int64
	droppedFinal int64

	nextSweepAt time.Time
}

// NewTrajectorySessionSinkRouter 构造。Python: :556-584。
func NewTrajectorySessionSinkRouter(settings config.TrajectoryStoreSettings, onCommit CommitCallback, sinkFactory func(config.TrajectoryStoreSettings, CommitCallback) *TrajectoryRecordSink) *TrajectorySessionSinkRouter {
	if sinkFactory == nil {
		sinkFactory = createSessionSink
	}
	return &TrajectorySessionSinkRouter{
		settings:      settings,
		onCommit:      onCommit,
		sinkFactory:   sinkFactory,
		queue:         list.New(),
		writers:       map[string]*sessionWriter{},
		orphanPending: list.New(),
		nextSweepAt:   time.Time{},
	}
}

// createSessionSink 缺省会话 sink 工厂。Python: :981-984。
func createSessionSink(settings config.TrajectoryStoreSettings, onCommit CommitCallback) *TrajectoryRecordSink {
	return NewTrajectoryRecordSink(settings, onCommit, nil)
}

// Start 启动轻量路由 goroutine，不打开 SQLite。Python: :586-604 start。
func (r *TrajectorySessionSinkRouter) Start(timeout time.Duration) error {
	r.stateLock.Lock()
	if r.ready != nil {
		r.stateLock.Unlock()
		return nil
	}
	r.stopRequested = make(chan struct{})
	r.ready = make(chan struct{})
	go r.run()
	r.stateLock.Unlock()
	select {
	case <-r.ready:
	case <-time.After(maxDuration(100*time.Millisecond, timeout)):
		r.Stop()
		return errors.New("Trajectory session router initialization timed out")
	}
	r.stateLock.Lock()
	defer r.stateLock.Unlock()
	if !r.accepting {
		r.accepting = true
	}
	return nil
}

// Consume 以一次常数成本入队接受一条终态 Core 记录。Python: :606-608。
func (r *TrajectorySessionSinkRouter) Consume(record agentteamsobs.OtlpSpanRecord) {
	r.consume(finalTrajectoryRecord{record})
}

// ConsumeSnapshot 以一次常数成本入队接受一条存活快照。Python: :610-612。
func (r *TrajectorySessionSinkRouter) ConsumeSnapshot(record agentteamsobs.OtlpSpanSnapshotRecord) {
	r.consume(snapshotTrajectoryRecord{record})
}

// ConsumeStreamFrame 以一次常数成本入队接受一条模型流帧。
func (r *TrajectorySessionSinkRouter) ConsumeStreamFrame(record agentteamsobs.StreamFrameRecord) {
	r.consume(frameTrajectoryRecord{record})
}

// consume 统一入队入口。Python: :727-781 _consume。
func (r *TrajectorySessionSinkRouter) consume(record TrajectorySinkRecord) {
	isFinal := record.RecordKind() == recordKindFinal
	sessionID, subjectSession := record.OwnerSessions()
	traceID, spanID := record.Identity()
	if sessionID != strings.TrimSpace(sessionID) || traceID == "" || spanID == "" {
		r.increment("failed", 1)
		return
	}
	if !recordOwnerIsConsistent(record) {
		r.increment("failed", 1)
		return
	}
	if sessionID != "" && !TrajectorySessionAcceptsRecords(sessionID) {
		r.increment("dropped", 1)
		if isFinal {
			r.increment("dropped_final", 1)
		}
		return
	}
	r.stateLock.Lock()
	if sessionID != "" && !TrajectorySessionAcceptsRecords(sessionID) {
		r.stateLock.Unlock()
		r.increment("dropped", 1)
		if isFinal {
			r.increment("dropped_final", 1)
		}
		return
	}
	if !r.accepting {
		r.stateLock.Unlock()
		r.increment("dropped", 1)
		return
	}
	r.queueMu.Lock()
	if r.queue.Len() >= r.settings.QueueSize {
		r.queueMu.Unlock()
		r.stateLock.Unlock()
		r.increment("dropped", 1)
		if isFinal {
			r.increment("dropped_final", 1)
		}
		return
	}
	r.queue.PushBack(routedItem{sessionID: sessionID, payload: record})
	r.queueMu.Unlock()
	r.stateLock.Unlock()
	r.increment("accepted", 1)
	_ = subjectSession
}

// routedItem 路由队列条目。
type routedItem struct {
	sessionID string
	payload   TrajectorySinkRecord
}

// run 路由主循环。Python: :783-823 _run。
func (r *TrajectorySessionSinkRouter) run() {
	r.readyOnce.Do(func() { close(r.ready) })
	for {
		r.stateLock.Lock()
		stopped := r.stopRequestedClosed()
		r.stateLock.Unlock()
		r.queueMu.Lock()
		hasWork := r.queue.Len() > 0
		r.queueMu.Unlock()
		if stopped && !hasWork {
			r.dropAllOrphans()
			return
		}
		var item *list.Element
		r.queueMu.Lock()
		item = r.queue.Front()
		var routed routedItem
		if item != nil {
			routed = item.Value.(routedItem)
			r.queue.Remove(item)
		}
		r.queueMu.Unlock()
		if item == nil {
			r.retireIdleRoutes()
			r.sweepIfDue()
			time.Sleep(10 * time.Millisecond)
			continue
		}
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					logger.Error(sinkLogComponent).Msg("[trajectory] router panicked routing item")
				}
			}()
			if routed.sessionID == "" {
				r.bufferOrphan(routed)
				return
			}
			traceID, _ := routed.payload.Identity()
			r.writersMu.Lock()
			writer, ok := r.writers[routed.sessionID]
			if !ok {
				writer = r.createWriter(routed.sessionID)
				r.writers[routed.sessionID] = writer
			}
			writer.lastActivity = time.Now()
			routedItems := r.takeOrphansLocked(traceID)
			routedItems = append(routedItems, routed)
			sink := writer.sink
			r.writersMu.Unlock()
			// 在路由锁外交接：每次 consume 都是有界非阻塞入队，自己计数丢弃。
			for _, routedRecord := range routedItems {
				switch payload := routedRecord.payload.(type) {
				case finalTrajectoryRecord:
					sink.Consume(payload.record)
				case snapshotTrajectoryRecord:
					sink.ConsumeSnapshot(payload.record)
				case frameTrajectoryRecord:
					sink.ConsumeStreamFrame(payload.record)
				}
			}
		}()
	}
}

// Close 停止接收并排空路由器与每个会话写者。Python: :652-676 close。
func (r *TrajectorySessionSinkRouter) Close(timeout time.Duration) bool {
	deadline := time.Now().Add(maxDuration(100*time.Millisecond, timeout))
	r.stateLock.Lock()
	r.accepting = false
	r.stateLock.Unlock()
	r.stopOnce.Do(func() {
		if r.stopRequested != nil {
			close(r.stopRequested)
		}
	})
	// 先请每个写者排空再逐个等待，使会话关停在同一个期限内交叠。
	r.writersMu.Lock()
	sinks := make([]*TrajectoryRecordSink, 0, len(r.writers))
	for _, writer := range r.writers {
		sinks = append(sinks, writer.sink)
	}
	r.writersMu.Unlock()
	stopped := true
	for _, sink := range sinks {
		sink.RequestStop()
	}
	for _, sink := range sinks {
		stopped = sink.Close(time.Until(deadline)) && stopped
	}
	return stopped
}

// Stop 停止路由线程。
func (r *TrajectorySessionSinkRouter) Stop() {
	r.stateLock.Lock()
	accepting := false
	r.accepting = accepting
	r.stateLock.Unlock()
	r.stopOnce.Do(func() {
		if r.stopRequested != nil {
			close(r.stopRequested)
		}
	})
}

// Stats 汇总路由器与全部子 sink 的计数。Python: :631-660 stats。
func (r *TrajectorySessionSinkRouter) Stats() TraceSinkStats {
	r.statsLock.Lock()
	accepted, dropped, failed, droppedFinal := r.accepted, r.dropped, r.failed, r.droppedFinal
	r.statsLock.Unlock()
	r.writersMu.Lock()
	var children []TraceSinkStats
	for _, writer := range r.writers {
		children = append(children, writer.sink.Stats())
	}
	r.writersMu.Unlock()
	merged := TraceSinkStats{Accepted: accepted, Dropped: dropped, Failed: failed, DroppedFinal: droppedFinal}
	for _, child := range children {
		merged.Committed += child.Committed
		merged.Conflicts += child.Conflicts
		merged.Queued += child.Queued
		merged.Coalesced += child.Coalesced
		merged.EvictedProvisional += child.EvictedProvisional
		merged.DroppedFinal += child.DroppedFinal
		merged.StaleIgnored += child.StaleIgnored
	}
	return merged
}

// SetCommitCallback 替换既有与未来会话写者的回调。Python: :662-670。
func (r *TrajectorySessionSinkRouter) SetCommitCallback(onCommit CommitCallback) {
	r.stateLock.Lock()
	r.onCommit = onCommit
	r.stateLock.Unlock()
	r.writersMu.Lock()
	sinks := make([]*TrajectoryRecordSink, 0, len(r.writers))
	for _, writer := range r.writers {
		sinks = append(sinks, writer.sink)
	}
	r.writersMu.Unlock()
	for _, sink := range sinks {
		sink.SetCommitCallback(onCommit)
	}
}

// BeginSessionDelete 墓碑安装后排空并关闭一个会话路由。
// Python: :672-697 begin_session_delete。
func (r *TrajectorySessionSinkRouter) BeginSessionDelete(sessionID string) error {
	resolved, err := requireSessionID(sessionID)
	if err != nil {
		return err
	}
	deadline := time.Now().Add(15 * time.Second)
	r.writersMu.Lock()
	writer, ok := r.writers[resolved]
	if ok {
		writer.stopping = true
		writer.sink.RequestStop()
	}
	r.writersMu.Unlock()
	if !ok {
		return nil
	}
	if writer.sink.Close(time.Until(deadline)) {
		r.writersMu.Lock()
		if r.writers[resolved] == writer {
			delete(r.writers, resolved)
		}
		r.writersMu.Unlock()
		return nil
	}
	return errors.New("Trajectory Session writer did not stop before deletion")
}

// AbortSessionDelete 允许回滚的会话惰性重建新路由。Python: :699-704。
func (r *TrajectorySessionSinkRouter) AbortSessionDelete(sessionID string) error {
	if _, err := requireSessionID(sessionID); err != nil {
		return err
	}
	return nil
}

// CommitSessionDelete 幂等删除一个已关闭会话的数据库与伴生文件。
// Python: :706-718 commit_session_delete。
func (r *TrajectorySessionSinkRouter) CommitSessionDelete(sessionID string) error {
	resolved, err := requireSessionID(sessionID)
	if err != nil {
		return err
	}
	if err := r.BeginSessionDelete(resolved); err != nil {
		return err
	}
	databasePath := SessionDatabasePath(r.settings.DatabasePath, resolved)
	for _, candidate := range databaseFiles(databasePath) {
		_ = os.Remove(candidate)
	}
	return nil
}

// SweepStaleDatabases 删除整个保留窗口无人写过的会话数据库。
// 库内 retention 在该会话的写者上运行，而写者只在会话活跃时存在，因此转静的
// 会话会永远留着文件。每次提交都更新文件 mtime，使 mtime 即最后一次写入而无需
// 打开任何东西。在路由线程上运行（唯一创建写者的线程），因此会话不可能在
// 检查与 unlink 之间获得写者。保留天数为零时禁用。Python: :720-763。
func (r *TrajectorySessionSinkRouter) SweepStaleDatabases(now *time.Time) int {
	if r.settings.RetentionDays == 0 {
		return 0
	}
	root := r.settings.DatabasePath
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return 0
	}
	currentTime := time.Now()
	if now != nil {
		currentTime = *now
	}
	cutoff := currentTime.Add(-time.Duration(r.settings.RetentionDays) * 24 * time.Hour)
	r.writersMu.Lock()
	live := map[string]bool{}
	for sessionID := range r.writers {
		live[SessionDatabasePath(root, sessionID)] = true
	}
	r.writersMu.Unlock()
	removed := 0
	shards, err := os.ReadDir(root)
	if err != nil {
		return 0
	}
	for _, shard := range shards {
		if !shard.IsDir() {
			continue
		}
		shardPath := root + "/" + shard.Name()
		databases, err := os.ReadDir(shardPath)
		if err != nil {
			continue
		}
		for _, entry := range databases {
			if entry.Name()[len(entry.Name())-len(".sqlite3"):] != ".sqlite3" {
				continue
			}
			database := shardPath + "/" + entry.Name()
			if live[database] {
				continue
			}
			stat, err := os.Stat(database)
			if err != nil || stat.ModTime().After(cutoff) {
				continue
			}
			for _, candidate := range databaseFiles(database) {
				_ = os.Remove(candidate)
			}
			removed++
			// 其他会话可能仍共享该分片目录；非空 rmdir 失败属正常。
			_ = os.Remove(shardPath)
		}
	}
	if removed > 0 {
		logger.Info(sinkLogComponent).Int("removed", removed).
			Msg("Trajectory swept stale session database(s)")
	}
	return removed
}

// sweepIfDue 到点清扫。Python: :765-775。
func (r *TrajectorySessionSinkRouter) sweepIfDue() {
	now := time.Now()
	if !r.nextSweepAt.IsZero() && now.Before(r.nextSweepAt) {
		return
	}
	r.nextSweepAt = now.Add(StaleDatabaseSweepIntervalSeconds * time.Second)
	r.SweepStaleDatabases(nil)
}

// createWriter 打开一个会话的写者，把失败的挡在重试路径之外。
// 失败的 sink 保留注册：它经自己的计数器拒收记录；逐记录重试 start 会让
// 其他会话的路由卡在重复初始化超时上。Python: :825-840 _create_writer。
func (r *TrajectorySessionSinkRouter) createWriter(sessionID string) *sessionWriter {
	sessionSettings := r.settings
	sessionSettings.DatabasePath = SessionDatabasePath(r.settings.DatabasePath, sessionID)
	sink := r.sinkFactory(sessionSettings, r.onCommit)
	if err := sink.Start(10 * time.Second); err != nil {
		logger.Error(sinkLogComponent).Err(err).Str("session_id", sessionID).
			Msg("Trajectory session writer initialization failed")
	}
	return &sessionWriter{sink: sink, lastActivity: time.Now()}
}

// retireIdleRoutes 退休空闲路由。Python: :842-868 _retire_idle_routes。
func (r *TrajectorySessionSinkRouter) retireIdleRoutes() {
	now := time.Now()
	type candidate struct {
		sessionID string
		writer    *sessionWriter
	}
	var candidates []candidate
	r.writersMu.Lock()
	for sessionID, writer := range r.writers {
		idleLongEnough := now.Sub(writer.lastActivity) >= SessionWriterIdleSeconds*time.Second &&
			writer.sink.IsIdle()
		if writer.stopping || idleLongEnough {
			candidates = append(candidates, candidate{sessionID, writer})
			writer.stopping = true
			writer.sink.RequestStop()
		}
	}
	r.writersMu.Unlock()
	for _, c := range candidates {
		// 只忘掉真正停止的写者：同一会话的第二个写者会开到同一库的第二个连接。
		if !c.writer.sink.Close(time.Second) {
			continue
		}
		r.writersMu.Lock()
		if r.writers[c.sessionID] == c.writer {
			delete(r.writers, c.sessionID)
		}
		r.writersMu.Unlock()
	}
}

// bufferOrphan 扣住无会话的子记录，直到会话所有的 span 揭示其路由。
// Python: :870-889 _buffer_orphan。
func (r *TrajectorySessionSinkRouter) bufferOrphan(item routedItem) {
	traceID, spanID := item.payload.Identity()
	identity := traceID + "\x00" + spanID
	if item.payload.RecordKind() == recordKindFrame {
		// span 能标识记录却标识不了帧：帧是增量的，只按 span 键控会让每个新帧
		// 挤掉前一个，在流里留下空洞。
		var sequence int64
		if frame, ok := item.payload.(frameTrajectoryRecord); ok {
			sequence = frame.record.Sequence
		}
		identity = identity + "\x00" + strconvFormatInt(sequence)
	}
	r.orphansMu.Lock()
	if r.orphanPending.Len() >= r.settings.QueueSize {
		oldest := r.orphanPending.Front()
		r.orphanPending.Remove(oldest)
		evicted := oldest.Value.(routedItem)
		r.increment("dropped", 1)
		if evicted.payload.RecordKind() == recordKindFinal {
			r.increment("dropped_final", 1)
		}
	}
	r.orphanPending.PushBack(item)
	r.orphansMu.Unlock()
}

// takeOrphansLocked 取走该 trace 的全部孤儿（调用方持有 writers 锁）。
// Python: :891-895。
func (r *TrajectorySessionSinkRouter) takeOrphansLocked(traceID string) []routedItem {
	var items []routedItem
	var toRemove []*list.Element
	for element := r.orphanPending.Front(); element != nil; element = element.Next() {
		routed := element.Value.(routedItem)
		itemTraceID, _ := routed.payload.Identity()
		if itemTraceID == traceID {
			items = append(items, routed)
			toRemove = append(toRemove, element)
		}
	}
	for _, element := range toRemove {
		r.orphanPending.Remove(element)
	}
	return items
}

// dropAllOrphans 停止时丢弃全部孤儿。Python: :897-906。
func (r *TrajectorySessionSinkRouter) dropAllOrphans() {
	r.orphansMu.Lock()
	count := r.orphanPending.Len()
	finalCount := 0
	for element := r.orphanPending.Front(); element != nil; element = element.Next() {
		if element.Value.(routedItem).payload.RecordKind() == recordKindFinal {
			finalCount++
		}
	}
	r.orphanPending.Init()
	r.orphansMu.Unlock()
	if count == 0 {
		return
	}
	r.increment("dropped", int64(count))
	if finalCount > 0 {
		r.increment("dropped_final", int64(finalCount))
	}
}

// increment 路由器计数器。Python: :908-922。
func (r *TrajectorySessionSinkRouter) increment(counter string, amount int64) {
	r.statsLock.Lock()
	defer r.statsLock.Unlock()
	switch counter {
	case "accepted":
		r.accepted += amount
	case "dropped":
		r.dropped += amount
	case "failed":
		r.failed += amount
	case "dropped_final":
		r.droppedFinal += amount
	default:
		logger.Error(sinkLogComponent).Str("counter", counter).Msg("unknown trajectory router counter")
	}
}

// stopRequestedClosed 路由器停止位。
func (r *TrajectorySessionSinkRouter) stopRequestedClosed() bool {
	select {
	case <-r.stopRequested:
		return true
	default:
		return false
	}
}
