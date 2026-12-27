package observation

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	artifactstore "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/artifacts"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// minRuntimeOnlySuccessSessions 运行期专属边所需最少当前版本成功会话数（对齐 service.py:31）
	minRuntimeOnlySuccessSessions = 2
	// runtimeAdjustmentStep 每次成功/失败调整步长（对齐 service.py:32）
	runtimeAdjustmentStep = 0.05
	// minRuntimeAdjustment 运行期调整下界（对齐 service.py:33）
	minRuntimeAdjustment = -1.0
	// maxRuntimeAdjustment 运行期调整上界（对齐 service.py:34）
	maxRuntimeAdjustment = 1.0
)

// logComponent 观测包日志组件
const logComponent = logger.ComponentAgentCore

// ──────────────────────────── 结构体 ────────────────────────────

// aggregateTask 一次 scope 聚合任务（对应 Python Future）。
type aggregateTask struct {
	done chan struct{}
	err  error
}

// queuedScope 调度队列条目（同 scope 重复 submit 仅置 dirty，不重复入队）。
type queuedScope struct {
	scope string
	task  *aggregateTask
}

// GraphObservationService 拥有只追加证据日志与派生图 revision（对齐 service.py:38）。
type GraphObservationService struct {
	staticStore   *artifactstore.GraphArtifactStore
	evidenceStore *EvidenceStore
	revisionStore *RevisionStore

	mu           sync.Mutex
	cond         *sync.Cond
	queue        []queuedScope
	dirty        map[string]bool
	scheduled    map[string]bool
	tasks        []*aggregateTask
	workerErrors []error
	closing      bool
	workerWG     sync.WaitGroup

	aggregateMu   sync.Mutex
	staticIndexMu sync.Mutex
	staticIndexes map[string]*StaticGraphIndex
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewGraphObservationService 构造观测服务并启动单 worker 聚合器。
// NewGraphObservationService 按图产物根目录创建观测服务。
func NewGraphObservationService(graphArtifactRoot string) *GraphObservationService {
	service := &GraphObservationService{
		staticStore:   artifactstore.NewGraphArtifactStore(graphArtifactRoot),
		evidenceStore: NewEvidenceStore(graphArtifactRoot),
		revisionStore: NewRevisionStore(graphArtifactRoot),
		dirty:         map[string]bool{},
		scheduled:     map[string]bool{},
		staticIndexes: map[string]*StaticGraphIndex{},
	}
	service.cond = sync.NewCond(&service.mu)
	service.workerWG.Add(1)
	go service.workerLoop()
	return service
}

// Submit 追加一条规范观测证据并异步聚合（对齐 service.py:55）。
// Submit 提交一条图演化输入并返回观测回执。
func (s *GraphObservationService) Submit(value *GraphEvolutionInput) (*ObservationReceipt, error) {
	if value == nil {
		return nil, fmt.Errorf("value must be a GraphEvolutionInput")
	}
	var eligible bool
	var reason string
	var normalized NormalizedEvidence
	staticIndex, staticErr := s.staticIndex(value.GraphSnapshot.StaticRevision)
	if staticErr != nil {
		currentRevision, currentIndex, currentErr := s.currentStaticIndex()
		if currentErr != nil {
			return nil, currentErr
		}
		var qualifyErr error
		_, reason, normalized, qualifyErr = s.qualify(value, currentRevision, currentIndex)
		if qualifyErr != nil {
			return nil, qualifyErr
		}
		eligible = false
		if reason == "" {
			reason = "unknown_static_revision"
		} else {
			reason = "unknown_static_revision," + reason
		}
	} else {
		var qualifyErr error
		eligible, reason, normalized, qualifyErr = s.qualify(value, value.GraphSnapshot.StaticRevision, staticIndex)
		if qualifyErr != nil {
			return nil, qualifyErr
		}
	}
	appendResult, err := s.evidenceStore.Append(
		value.GraphScopeID,
		value.EvidenceID,
		formatPythonUTC(value.ObservedAt),
		eligible,
		reason,
		normalized,
	)
	if err != nil {
		return nil, err
	}
	if !appendResult.Duplicate {
		if err := s.schedule(value.GraphScopeID); err != nil {
			return nil, err
		}
	}
	status := "audit_only"
	if appendResult.Duplicate {
		status = "duplicate"
	} else if eligible {
		status = "accepted"
	}
	receipt, err := NewObservationReceipt(value.EvidenceID, value.GraphScopeID, appendResult.Sequence, status, appendResult.Reason)
	if err != nil {
		return nil, err
	}
	return receipt, nil
}

// GetSnapshot 返回绑定当前静态版本的快照（对齐 service.py:92）。
// GetSnapshot 按图作用域与合并版本读取快照。
func (s *GraphObservationService) GetSnapshot(graphScopeID, mergedRevision string) (*GraphSnapshot, error) {
	staticRevision, _, err := s.currentStaticIndex()
	if err != nil {
		return nil, err
	}
	snapshot, err := s.revisionStore.ReadSnapshot(graphScopeID, mergedRevision)
	if err != nil {
		return nil, err
	}
	if mergedRevision != "" {
		if snapshot == nil {
			return nil, fmt.Errorf("Unknown Symphony merged revision: %s", mergedRevision)
		}
		return snapshot, nil
	}
	needsProjection := snapshot == nil ||
		snapshot.StaticRevision != staticRevision ||
		pyString(snapshot.Overlay["projection_status"]) == "safe_fallback"
	if needsProjection {
		projected, reprojectErr := s.Reproject(graphScopeID)
		if reprojectErr != nil {
			logger.Warn(logComponent).Err(reprojectErr).
				Msg("Symphony observation projection failed; using the current static graph with neutral weights.")
			return s.PublishSafeFallback(graphScopeID, fmt.Sprintf("%T", reprojectErr))
		}
		return projected, nil
	}
	return snapshot, nil
}

// Flush 等待已提交观测聚合完成（对齐 service.py:121；timeout<=0 表示不设超时）。
// Flush 等待后台聚合在超时内处理完成。
func (s *GraphObservationService) Flush(timeout time.Duration) error {
	s.mu.Lock()
	tasks := append([]*aggregateTask{}, s.tasks...)
	s.mu.Unlock()
	if len(tasks) > 0 {
		var deadline time.Time
		if timeout > 0 {
			deadline = time.Now().Add(timeout)
		}
		for _, task := range tasks {
			if timeout > 0 {
				remaining := time.Until(deadline)
				if remaining <= 0 {
					return fmt.Errorf("Timed out waiting for Symphony graph observations to aggregate.")
				}
				timer := time.NewTimer(remaining)
				select {
				case <-task.done:
					timer.Stop()
				case <-timer.C:
					return fmt.Errorf("Timed out waiting for Symphony graph observations to aggregate.")
				}
			} else {
				<-task.done
			}
			if task.err != nil {
				return task.err
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.workerErrors) > 0 {
		first := s.workerErrors[0]
		s.workerErrors = s.workerErrors[1:]
		return fmt.Errorf("Symphony observation worker failed.: %v", first)
	}
	return nil
}

// Reproject 在静态图切换后重绑定累积观测（对齐 service.py:137）。
// Reproject 重新投影指定图作用域的快照。
func (s *GraphObservationService) Reproject(graphScopeID string) (*GraphSnapshot, error) {
	s.aggregateMu.Lock()
	defer s.aggregateMu.Unlock()
	return s.aggregate(graphScopeID)
}

// ReprojectAll 重投影全部已知 scope（对齐 service.py:143）。
// ReprojectAll 重新投影全部图作用域的快照。
func (s *GraphObservationService) ReprojectAll() ([]*GraphSnapshot, error) {
	if err := s.Flush(30 * time.Second); err != nil {
		return nil, err
	}
	scopes, err := s.evidenceStore.ScopeIDs()
	if err != nil {
		return nil, err
	}
	if len(scopes) == 0 {
		scopes = []string{"default"}
	}
	snapshots := make([]*GraphSnapshot, 0, len(scopes))
	for _, scope := range scopes {
		snapshot, reprojectErr := s.Reproject(scope)
		if reprojectErr != nil {
			return nil, reprojectErr
		}
		snapshots = append(snapshots, snapshot)
	}
	return snapshots, nil
}

// ReprojectAllSafely 重投影所有 scope，失败逐 scope 发布中性回退（对齐 service.py:150）。
// ReprojectAllSafely 安全重投影全部图作用域，单点失败不影响其余。
func (s *GraphObservationService) ReprojectAllSafely() ([]*GraphSnapshot, error) {
	if err := s.Flush(30 * time.Second); err != nil {
		logger.Warn(logComponent).Err(err).
			Msg("Symphony observation worker failed before static rebinding.")
	}
	scopes, err := s.evidenceStore.ScopeIDs()
	if err != nil {
		return nil, err
	}
	if len(scopes) == 0 {
		scopes = []string{"default"}
	}
	snapshots := make([]*GraphSnapshot, 0, len(scopes))
	for _, scope := range scopes {
		snapshot, reprojectErr := s.Reproject(scope)
		if reprojectErr != nil {
			logger.Warn(logComponent).Err(reprojectErr).
				Msgf("Symphony observation rebinding failed for scope %s; publishing a neutral fallback.", scope)
			fallback, fallbackErr := s.PublishSafeFallback(scope, fmt.Sprintf("%T", reprojectErr))
			if fallbackErr != nil {
				return nil, fallbackErr
			}
			snapshots = append(snapshots, fallback)
			continue
		}
		snapshots = append(snapshots, snapshot)
	}
	return snapshots, nil
}

// PublishSafeFallback 绑定当前静态版本到空的可重试 overlay（对齐 service.py:170）。
// PublishSafeFallback 在异常时发布带原因的兜底快照。
func (s *GraphObservationService) PublishSafeFallback(graphScopeID, reason string) (*GraphSnapshot, error) {
	staticRevision, _, err := s.currentStaticIndex()
	if err != nil {
		return nil, err
	}
	return s.revisionStore.Publish(
		graphScopeID,
		staticRevision,
		0,
		map[string]*EdgeStats{},
		formatPythonUTC(time.Now()),
		"safe_fallback",
		[]string{reason},
	)
}

// Close 等待并停止观测 worker（对齐 service.py:184）。
// Close 停止后台工作协程并释放资源。
func (s *GraphObservationService) Close() error {
	s.mu.Lock()
	if !s.closing {
		s.closing = true
		s.cond.Broadcast()
	}
	s.mu.Unlock()
	s.workerWG.Wait()
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// workerLoop 后台循环消费聚合任务。
func (s *GraphObservationService) workerLoop() {
	defer s.workerWG.Done()
	for {
		s.mu.Lock()
		for len(s.queue) == 0 && !s.closing {
			s.cond.Wait()
		}
		if len(s.queue) == 0 && s.closing {
			s.mu.Unlock()
			return
		}
		entry := s.queue[0]
		s.queue = s.queue[1:]
		s.mu.Unlock()
		s.drainScope(entry.scope, entry.task)
	}
}

// drainScope 排空指定作用域待处理的聚合任务。
func (s *GraphObservationService) drainScope(scope string, task *aggregateTask) {
	for {
		s.mu.Lock()
		s.dirty[scope] = false
		s.mu.Unlock()
		_, err := s.Reproject(scope)
		s.mu.Lock()
		if err != nil {
			delete(s.scheduled, scope)
			task.err = err
			s.workerErrors = append(s.workerErrors, err)
			s.removeTask(task)
			close(task.done)
			s.mu.Unlock()
			return
		}
		if s.dirty[scope] {
			s.mu.Unlock()
			continue
		}
		delete(s.scheduled, scope)
		s.removeTask(task)
		close(task.done)
		s.mu.Unlock()
		return
	}
}

// removeTask 从待处理任务映射中移除指定任务。
func (s *GraphObservationService) removeTask(target *aggregateTask) {
	for i, task := range s.tasks {
		if task == target {
			s.tasks = append(s.tasks[:i], s.tasks[i+1:]...)
			return
		}
	}
}

// schedule 为指定作用域安排一次聚合。
func (s *GraphObservationService) schedule(scope string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		// Python: close() 后 executor.shutdown，submit 抛 RuntimeError
		//（"cannot schedule new futures after shutdown"）。
		return fmt.Errorf("cannot schedule new futures after shutdown: Symphony observation worker closed")
	}
	s.dirty[scope] = true
	if s.scheduled[scope] {
		return nil
	}
	s.scheduled[scope] = true
	task := &aggregateTask{done: make(chan struct{})}
	s.tasks = append(s.tasks, task)
	s.queue = append(s.queue, queuedScope{scope: scope, task: task})
	s.cond.Signal()
	return nil
}

// aggregate 聚合指定作用域的证据并生成快照。
func (s *GraphObservationService) aggregate(graphScopeID string) (*GraphSnapshot, error) {
	release, err := s.revisionStore.ProjectionLock(graphScopeID)
	if err != nil {
		return nil, err
	}
	defer release()
	staticRevision, staticIndex, err := s.currentStaticIndex()
	if err != nil {
		return nil, err
	}
	current, err := s.revisionStore.ReadOverlay(graphScopeID)
	if err != nil {
		return nil, err
	}
	if current == nil {
		current = &ObservationOverlay{Edges: map[string]*EdgeStats{}}
	}
	highWater := current.HighWaterSequence
	edges := current.Edges
	if edges == nil {
		edges = map[string]*EdgeStats{}
	}
	records, err := s.evidenceStore.IterAfter(graphScopeID, highWater)
	if err != nil {
		return nil, err
	}
	for _, record := range records {
		highWater = record.Sequence
		if record.Eligible {
			applyEvidence(edges, record.Payload, staticIndex)
		}
	}
	for _, stats := range edges {
		rebind(stats, staticIndex)
	}
	return s.revisionStore.Publish(
		graphScopeID,
		staticRevision,
		highWater,
		edges,
		formatPythonUTC(time.Now()),
		"ready",
		nil,
	)
}

// qualify 判断输入是否可进入聚合，并返回判定原因与归一化证据。
func (s *GraphObservationService) qualify(value *GraphEvolutionInput, staticRevision string, staticIndex *StaticGraphIndex) (bool, string, NormalizedEvidence, error) {
	reasons := []string{}
	if value.Trace.Truncated {
		reasons = append(reasons, "truncated_trace")
	}
	if len(value.Trace.QualityFlags) > 0 {
		reasons = append(reasons, "trace_quality_flags")
	}
	if value.Task.Outcome.EvidenceStrength != EvidenceStrengthStrong {
		reasons = append(reasons, "outcome_not_strong")
	}
	nodeIDs := make([]string, 0, len(value.ExecutionGraph.Nodes))
	for nodeID := range value.ExecutionGraph.Nodes {
		nodeIDs = append(nodeIDs, nodeID)
	}
	if !staticIndex.ValidatesNodes(nodeIDs) {
		reasons = append(reasons, "capability_identity_mismatch")
	}
	if snapshotReason, err := s.snapshotReferenceReason(value); err != nil {
		return false, "", NormalizedEvidence{}, err
	} else if snapshotReason != "" {
		reasons = append(reasons, snapshotReason)
	}
	normalizedEdges := make([]NormalizedEdge, 0, len(value.ExecutionGraph.Edges))
	for i := range value.ExecutionGraph.Edges {
		edge := value.ExecutionGraph.Edges[i]
		identity := EdgeIdentityFromObservation(edge, staticIndex)
		if identity == nil {
			continue
		}
		outcome := edgeOutcome(value, edge.Metadata.Success, edge.Metadata.FailureDomain)
		if outcome == "" {
			continue
		}
		identityHash := identity.IdentityHash()
		_, observedStatic := staticIndex.EdgesByIdentity[identityHash]
		normalizedEdges = append(normalizedEdges, NormalizedEdge{
			IdentitySchema:    PointEdgeIdentitySchema,
			SourceID:          identity.SourceID,
			TargetID:          identity.TargetID,
			RelationType:      identity.RelationType,
			SourceContentHash: identity.SourceContentHash,
			TargetContentHash: identity.TargetContentHash,
			EdgeIdentity:      identityHash,
			Outcome:           outcome,
			ObservedAsStatic:  observedStatic,
		})
	}
	if len(normalizedEdges) == 0 {
		reasons = append(reasons, "no_qualified_edge_outcome")
	}
	traceRefs := map[string]bool{}
	for _, ref := range value.Trace.SpanRefs {
		traceRefs[ref] = true
	}
	for _, ref := range value.Trace.MemberTrajectoryRefs {
		traceRefs[ref] = true
	}
	sortedTraceRefs := make([]string, 0, len(traceRefs))
	for ref := range traceRefs {
		sortedTraceRefs = append(sortedTraceRefs, ref)
	}
	sort.Strings(sortedTraceRefs)
	var requestHash *string
	if value.Trace.RequestID != nil && *value.Trace.RequestID != "" {
		hash := privateHash(*value.Trace.RequestID)
		requestHash = &hash
	}
	var failureDomain *string
	if value.Task.Outcome.FailureDomain != nil {
		text := string(*value.Task.Outcome.FailureDomain)
		failureDomain = &text
	}
	normalized := NormalizedEvidence{
		SchemaVersion:    value.SchemaVersion,
		EvidenceID:       value.EvidenceID,
		GraphScopeID:     value.GraphScopeID,
		ObservedAt:       formatPythonUTC(value.ObservedAt),
		StaticRevision:   staticRevision,
		TrajectoryIDHash: privateHash(value.Trace.TrajectoryID),
		SessionIDHash:    privateHash(value.Trace.SessionID),
		RequestIDHash:    requestHash,
		CaptureMode:      value.Trace.CaptureMode,
		TraceRefs:        sortedTraceRefs,
		TaskOutcome:      NormalizedTaskOutcome{Label: string(value.Task.Outcome.Label), EvidenceStrength: string(value.Task.Outcome.EvidenceStrength), FailureDomain: failureDomain},
		TaskClusterID:    value.Task.TaskClusterID,
		Edges:            normalizedEdges,
	}
	return len(reasons) == 0, strings.Join(reasons, ","), normalized, nil
}

// snapshotReferenceReason 校验输入引用的快照是否有效。
func (s *GraphObservationService) snapshotReferenceReason(value *GraphEvolutionInput) (string, error) {
	if value.GraphSnapshot.MergedRevision == nil {
		return "", nil
	}
	snapshot, err := s.revisionStore.ReadSnapshot(value.GraphScopeID, *value.GraphSnapshot.MergedRevision)
	if err != nil {
		// Python: 只吞 FileNotFoundError（service.py:314-322 `except FileNotFoundError`），
		// 其余异常上抛。Go 的 ReadSnapshot 在 manifest 不存在时包装 fs.ErrNotExist。
		if errors.Is(err, fs.ErrNotExist) {
			return "unknown_merged_revision", nil
		}
		return "", err
	}
	if snapshot == nil {
		return "unknown_merged_revision", nil
	}
	if snapshot.StaticRevision != value.GraphSnapshot.StaticRevision {
		return "merged_static_revision_mismatch", nil
	}
	if snapshot.ObservationRevision != value.GraphSnapshot.ObservationRevision {
		return "merged_observation_revision_mismatch", nil
	}
	return "", nil
}

// edgeOutcome 根据成功/失败标记给出边的结果分类。
func edgeOutcome(value *GraphEvolutionInput, edgeSuccess *bool, edgeFailureDomain *FailureDomain) string {
	if value.Task.Outcome.Label == TaskOutcomeVerifiedSuccess {
		if edgeSuccess != nil && *edgeSuccess {
			return "success"
		}
		return ""
	}
	if value.Task.Outcome.Label != TaskOutcomeVerifiedFailure {
		return ""
	}
	isExplicitFailure := edgeSuccess != nil && !*edgeSuccess
	if !isExplicitFailure {
		return ""
	}
	isOrchestrationFailure := edgeFailureDomain != nil && *edgeFailureDomain == FailureDomainOrchestration &&
		value.Task.Outcome.FailureDomain != nil && *value.Task.Outcome.FailureDomain == FailureDomainOrchestration
	if isOrchestrationFailure {
		return "failure"
	}
	return ""
}

// applyEvidence 将归一化证据累加到边统计。
func applyEvidence(edges map[string]*EdgeStats, payload NormalizedEvidence, staticIndex *StaticGraphIndex) {
	if payload.SchemaVersion != GraphEvolutionInputSchema {
		return
	}
	sessionHash := payload.SessionIDHash
	staticRevision := payload.StaticRevision
	taskClusterID := ""
	if payload.TaskClusterID != nil {
		taskClusterID = strings.TrimSpace(*payload.TaskClusterID)
	}
	observedAt := payload.ObservedAt
	for i := range payload.Edges {
		item := payload.Edges[i]
		edgeIdentity := item.EdgeIdentity
		if edgeIdentity == "" {
			continue
		}
		stats := edges[edgeIdentity]
		if stats == nil {
			stats = &EdgeStats{
				IdentitySchema:            PointEdgeIdentitySchema,
				EdgeIdentity:              edgeIdentity,
				SourceID:                  item.SourceID,
				TargetID:                  item.TargetID,
				RelationType:              item.RelationType,
				SourceContentHash:         item.SourceContentHash,
				TargetContentHash:         item.TargetContentHash,
				SuccessSessionHashes:      []string{},
				SuccessSessionsByRevision: map[string][]string{},
				FailureSessionHashes:      []string{},
				TaskClusterIDs:            []string{},
				FirstObservedAt:           observedAt,
			}
			edges[edgeIdentity] = stats
		}
		outcome := item.Outcome
		switch outcome {
		case "success":
			if sessionHash != "" && !containsString(stats.SuccessSessionHashes, sessionHash) {
				stats.SuccessCount++
			}
			appendUniqueValue(&stats.SuccessSessionHashes, sessionHash)
			if stats.SuccessSessionsByRevision == nil {
				stats.SuccessSessionsByRevision = map[string][]string{}
			}
			revisionSessions := append([]string{}, stats.SuccessSessionsByRevision[staticRevision]...)
			if sessionHash != "" && !containsString(revisionSessions, sessionHash) {
				revisionSessions = append(revisionSessions, sessionHash)
			}
			sort.Strings(revisionSessions)
			stats.SuccessSessionsByRevision[staticRevision] = revisionSessions
		case "failure":
			if sessionHash != "" && !containsString(stats.FailureSessionHashes, sessionHash) {
				stats.FailureCount++
			}
			appendUniqueValue(&stats.FailureSessionHashes, sessionHash)
		}
		attemptSet := map[string]bool{}
		for _, value := range stats.SuccessSessionHashes {
			attemptSet[value] = true
		}
		for _, value := range stats.FailureSessionHashes {
			attemptSet[value] = true
		}
		stats.AttemptCount = len(attemptSet)
		if taskClusterID != "" {
			appendUniqueValue(&stats.TaskClusterIDs, taskClusterID)
		}
		stats.LastObservedAt = observedAt
		stats.LastEvidenceStaticRevision = staticRevision
		if item.ObservedAsStatic {
			stats.EverStatic = true
		}
		if _, exists := staticIndex.EdgesByIdentity[edgeIdentity]; exists {
			stats.EverStatic = true
		}
		adjustment := runtimeAdjustment(stats)
		stats.RuntimeAdjustment = adjustment
		stats.RuntimeWeight = 1.0 + adjustment
	}
}

// rebind 将统计边重新绑定到最新静态索引。
func rebind(stats *EdgeStats, staticIndex *StaticGraphIndex) {
	switch {
	case stats.IdentitySchema != PointEdgeIdentitySchema:
		stats.BindingStatus = "legacy_ignored"
	case !staticIndex.CapabilityIDs[stats.SourceID] || !staticIndex.CapabilityIDs[stats.TargetID]:
		stats.BindingStatus = "orphaned"
	case staticIndex.ContentHashByID[stats.SourceID] != stats.SourceContentHash ||
		staticIndex.ContentHashByID[stats.TargetID] != stats.TargetContentHash:
		stats.BindingStatus = "invalidated"
	default:
		if _, exists := staticIndex.EdgesByIdentity[stats.EdgeIdentity]; exists {
			stats.BindingStatus = "active_static"
			stats.EverStatic = true
		} else if stats.EverStatic && stats.LastEvidenceStaticRevision != staticIndex.Revision {
			stats.BindingStatus = "quarantined"
		} else {
			currentSuccessSessions := len(stats.SuccessSessionsByRevision[staticIndex.Revision])
			if currentSuccessSessions >= minRuntimeOnlySuccessSessions && stats.FailureCount == 0 {
				stats.BindingStatus = "active_runtime_only"
			} else {
				stats.BindingStatus = "insufficient_evidence"
			}
		}
	}
	adjustment := runtimeAdjustment(stats)
	stats.RuntimeAdjustment = adjustment
	stats.RuntimeWeight = 1.0 + adjustment
}

// runtimeAdjustment 计算运行时对边权重的修正量。
func runtimeAdjustment(stats *EdgeStats) float64 {
	raw := runtimeAdjustmentStep * float64(stats.SuccessCount-stats.FailureCount)
	if raw < minRuntimeAdjustment {
		return minRuntimeAdjustment
	}
	if raw > maxRuntimeAdjustment {
		return maxRuntimeAdjustment
	}
	return raw
}

// appendUniqueValue 追加不重复的字符串元素。
func appendUniqueValue(values *[]string, value string) {
	if value == "" {
		return
	}
	if containsString(*values, value) {
		return
	}
	*values = append(*values, value)
	sort.Strings(*values)
}

// privateHash 计算字符串的私有哈希值。
func privateHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// currentStaticIndex 返回当前静态索引及其修订号。
func (s *GraphObservationService) currentStaticIndex() (string, *StaticGraphIndex, error) {
	revision, err := s.staticStore.CurrentVersion()
	if err != nil {
		return "", nil, err
	}
	if revision == "" {
		return "", nil, fmt.Errorf("Symphony static graph must be published before observations are accepted.")
	}
	index, err := s.staticIndex(revision)
	if err != nil {
		return "", nil, err
	}
	return revision, index, nil
}

// staticIndex 按修订号加载静态索引。
func (s *GraphObservationService) staticIndex(revision string) (*StaticGraphIndex, error) {
	s.staticIndexMu.Lock()
	if cached, ok := s.staticIndexes[revision]; ok {
		s.staticIndexMu.Unlock()
		return cached, nil
	}
	s.staticIndexMu.Unlock()
	payload, err := s.staticStore.Read(revision)
	if err != nil {
		return nil, err
	}
	index := BuildStaticGraphIndex(revision, payload)
	s.staticIndexMu.Lock()
	s.staticIndexes[revision] = index
	s.staticIndexMu.Unlock()
	return index, nil
}

// ──────────────────────────── 通用辅助 ────────────────────────────

// toAnySlice 将字符串切片转为 []any。
func toAnySlice(values []string) []any {
	out := make([]any, len(values))
	for i := range values {
		out[i] = values[i]
	}
	return out
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
