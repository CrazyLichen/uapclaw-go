package observation

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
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

// StaticGraphSource 静态图工件读取面（由 orchestration.GraphArtifactStore 实现）。
// 说明：orchestration/planning 已依赖 observation，Go 包粒度下 observation 不能反向
// import orchestration，故以最小读取接口注入（偏差 D-16.10-12）。
type StaticGraphSource interface {
	CurrentVersion() (string, error)
	Read(version string) (map[string]any, error)
}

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
	staticStore   StaticGraphSource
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

	aggregateMu     sync.Mutex
	staticIndexMu   sync.Mutex
	staticIndexes   map[string]*StaticGraphIndex
	staticClosingMu sync.Mutex
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewGraphObservationService 构造观测服务并启动单 worker 聚合器。
func NewGraphObservationService(graphArtifactRoot string, staticStore StaticGraphSource) *GraphObservationService {
	service := &GraphObservationService{
		staticStore:   staticStore,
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
func (s *GraphObservationService) Submit(value *GraphEvolutionInput) (*ObservationReceipt, error) {
	if value == nil {
		return nil, fmt.Errorf("value must be a GraphEvolutionInput")
	}
	var eligible bool
	var reason string
	var normalized map[string]any
	staticIndex, staticErr := s.staticIndex(value.GraphSnapshot.StaticRevision)
	if staticErr != nil {
		currentRevision, currentIndex, currentErr := s.currentStaticIndex()
		if currentErr != nil {
			return nil, currentErr
		}
		eligible, reason, normalized = s.qualify(value, currentRevision, currentIndex)
		eligible = false
		if reason == "" {
			reason = "unknown_static_revision"
		} else {
			reason = "unknown_static_revision," + reason
		}
	} else {
		eligible, reason, normalized = s.qualify(value, value.GraphSnapshot.StaticRevision, staticIndex)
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
		s.schedule(value.GraphScopeID)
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
func (s *GraphObservationService) Reproject(graphScopeID string) (*GraphSnapshot, error) {
	s.aggregateMu.Lock()
	defer s.aggregateMu.Unlock()
	return s.aggregate(graphScopeID)
}

// ReprojectAll 重投影全部已知 scope（对齐 service.py:143）。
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
func (s *GraphObservationService) PublishSafeFallback(graphScopeID, reason string) (*GraphSnapshot, error) {
	staticRevision, _, err := s.currentStaticIndex()
	if err != nil {
		return nil, err
	}
	return s.revisionStore.Publish(
		graphScopeID,
		staticRevision,
		0,
		map[string]map[string]any{},
		formatPythonUTC(time.Now()),
		"safe_fallback",
		[]string{reason},
	)
}

// Close 等待并停止观测 worker（对齐 service.py:184）。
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

func (s *GraphObservationService) removeTask(target *aggregateTask) {
	for i, task := range s.tasks {
		if task == target {
			s.tasks = append(s.tasks[:i], s.tasks[i+1:]...)
			return
		}
	}
}

func (s *GraphObservationService) schedule(scope string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return
	}
	s.dirty[scope] = true
	if s.scheduled[scope] {
		return
	}
	s.scheduled[scope] = true
	task := &aggregateTask{done: make(chan struct{})}
	s.tasks = append(s.tasks, task)
	s.queue = append(s.queue, queuedScope{scope: scope, task: task})
	s.cond.Signal()
}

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
		current = map[string]any{}
	}
	highWater := intFromAny(current["high_water_sequence"])
	edges := map[string]map[string]any{}
	if rawEdges, ok := current["edges"].(map[string]any); ok {
		for key, rawValue := range rawEdges {
			if value, isMap := rawValue.(map[string]any); isMap {
				edges[key] = value
			}
		}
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

func (s *GraphObservationService) qualify(value *GraphEvolutionInput, staticRevision string, staticIndex *StaticGraphIndex) (bool, string, map[string]any) {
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
	if snapshotReason := s.snapshotReferenceReason(value); snapshotReason != "" {
		reasons = append(reasons, snapshotReason)
	}
	normalizedEdges := make([]any, 0, len(value.ExecutionGraph.Edges))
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
		item := identity.ToDict()
		item["edge_identity"] = identity.IdentityHash()
		item["outcome"] = outcome
		_, observedStatic := staticIndex.EdgesByIdentity[identity.IdentityHash()]
		item["observed_as_static"] = observedStatic
		normalizedEdges = append(normalizedEdges, item)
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
	var requestHash any
	if value.Trace.RequestID != nil && *value.Trace.RequestID != "" {
		requestHash = privateHash(*value.Trace.RequestID)
	}
	var failureDomain any
	if value.Task.Outcome.FailureDomain != nil {
		failureDomain = string(*value.Task.Outcome.FailureDomain)
	}
	var taskClusterID any
	if value.Task.TaskClusterID != nil {
		taskClusterID = *value.Task.TaskClusterID
	}
	var queryHashless any
	_ = queryHashless
	normalized := map[string]any{
		"schema_version":     value.SchemaVersion,
		"evidence_id":        value.EvidenceID,
		"graph_scope_id":     value.GraphScopeID,
		"observed_at":        formatPythonUTC(value.ObservedAt),
		"static_revision":    staticRevision,
		"trajectory_id_hash": privateHash(value.Trace.TrajectoryID),
		"session_id_hash":    privateHash(value.Trace.SessionID),
		"request_id_hash":    requestHash,
		"capture_mode":       value.Trace.CaptureMode,
		"trace_refs":         sortedTraceRefs,
		"task_outcome": map[string]any{
			"label":             string(value.Task.Outcome.Label),
			"evidence_strength": string(value.Task.Outcome.EvidenceStrength),
			"failure_domain":    failureDomain,
		},
		"task_cluster_id": taskClusterID,
		"edges":           normalizedEdges,
	}
	return len(reasons) == 0, strings.Join(reasons, ","), normalized
}

func (s *GraphObservationService) snapshotReferenceReason(value *GraphEvolutionInput) string {
	if value.GraphSnapshot.MergedRevision == nil {
		return ""
	}
	snapshot, err := s.revisionStore.ReadSnapshot(value.GraphScopeID, *value.GraphSnapshot.MergedRevision)
	if err != nil || snapshot == nil {
		return "unknown_merged_revision"
	}
	if snapshot.StaticRevision != value.GraphSnapshot.StaticRevision {
		return "merged_static_revision_mismatch"
	}
	if snapshot.ObservationRevision != value.GraphSnapshot.ObservationRevision {
		return "merged_observation_revision_mismatch"
	}
	return ""
}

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

func applyEvidence(edges map[string]map[string]any, payload map[string]any, staticIndex *StaticGraphIndex) {
	if pyString(payload["schema_version"]) != GraphEvolutionInputSchema {
		return
	}
	sessionHash := pyString(payload["session_id_hash"])
	staticRevision := pyString(payload["static_revision"])
	taskClusterID := strings.TrimSpace(pyString(payload["task_cluster_id"]))
	observedAt := pyString(payload["observed_at"])
	for _, item := range sliceMaps(payload["edges"]) {
		edgeIdentity := pyString(item["edge_identity"])
		if edgeIdentity == "" {
			continue
		}
		stats := edges[edgeIdentity]
		if stats == nil {
			stats = map[string]any{
				"identity_schema":              PointEdgeIdentitySchema,
				"edge_identity":                edgeIdentity,
				"source_id":                    item["source_id"],
				"target_id":                    item["target_id"],
				"relation_type":                item["relation_type"],
				"source_content_hash":          item["source_content_hash"],
				"target_content_hash":          item["target_content_hash"],
				"success_count":                0,
				"failure_count":                0,
				"attempt_count":                0,
				"success_session_hashes":       []any{},
				"success_sessions_by_revision": map[string]any{},
				"failure_session_hashes":       []any{},
				"task_cluster_ids":             []any{},
				"ever_static":                  false,
				"first_observed_at":            observedAt,
			}
			edges[edgeIdentity] = stats
		}
		outcome := pyString(item["outcome"])
		successSessions := stringSliceOf(stats["success_session_hashes"])
		failureSessions := stringSliceOf(stats["failure_session_hashes"])
		if outcome == "success" {
			if sessionHash != "" && !containsString(successSessions, sessionHash) {
				stats["success_count"] = intFromAny(stats["success_count"]) + 1
			}
			appendUnique(stats, "success_session_hashes", sessionHash)
			sessionsByRevision := mapOfAny(stats["success_sessions_by_revision"])
			revisionSessions := stringSliceOf(sessionsByRevision[staticRevision])
			if sessionHash != "" && !containsString(revisionSessions, sessionHash) {
				revisionSessions = append(revisionSessions, sessionHash)
			}
			sort.Strings(revisionSessions)
			sessionsByRevision[staticRevision] = toAnySlice(revisionSessions)
			stats["success_sessions_by_revision"] = sessionsByRevision
		} else if outcome == "failure" {
			if sessionHash != "" && !containsString(failureSessions, sessionHash) {
				stats["failure_count"] = intFromAny(stats["failure_count"]) + 1
			}
			appendUnique(stats, "failure_session_hashes", sessionHash)
		}
		attemptSet := map[string]bool{}
		for _, value := range stringSliceOf(stats["success_session_hashes"]) {
			attemptSet[value] = true
		}
		for _, value := range stringSliceOf(stats["failure_session_hashes"]) {
			attemptSet[value] = true
		}
		stats["attempt_count"] = len(attemptSet)
		if taskClusterID != "" {
			appendUnique(stats, "task_cluster_ids", taskClusterID)
		}
		stats["last_observed_at"] = observedAt
		stats["last_evidence_static_revision"] = staticRevision
		everStatic := boolFromAny(stats["ever_static"])
		if boolFromAny(item["observed_as_static"]) {
			everStatic = true
		}
		if _, exists := staticIndex.EdgesByIdentity[edgeIdentity]; exists {
			everStatic = true
		}
		stats["ever_static"] = everStatic
		adjustment := runtimeAdjustment(stats)
		stats["runtime_adjustment"] = adjustment
		stats["runtime_weight"] = 1.0 + adjustment
	}
}

func rebind(stats map[string]any, staticIndex *StaticGraphIndex) {
	sourceID := pyString(stats["source_id"])
	targetID := pyString(stats["target_id"])
	edgeIdentity := pyString(stats["edge_identity"])
	switch {
	case pyString(stats["identity_schema"]) != PointEdgeIdentitySchema:
		stats["binding_status"] = "legacy_ignored"
	case !staticIndex.CapabilityIDs[sourceID] || !staticIndex.CapabilityIDs[targetID]:
		stats["binding_status"] = "orphaned"
	case staticIndex.ContentHashByID[sourceID] != pyString(stats["source_content_hash"]) ||
		staticIndex.ContentHashByID[targetID] != pyString(stats["target_content_hash"]):
		stats["binding_status"] = "invalidated"
	default:
		if _, exists := staticIndex.EdgesByIdentity[edgeIdentity]; exists {
			stats["binding_status"] = "active_static"
			stats["ever_static"] = true
		} else if boolFromAny(stats["ever_static"]) && pyString(stats["last_evidence_static_revision"]) != staticIndex.Revision {
			stats["binding_status"] = "quarantined"
		} else {
			sessionsByRevision := mapOfAny(stats["success_sessions_by_revision"])
			currentSuccessSessions := len(stringSliceOf(sessionsByRevision[staticIndex.Revision]))
			if currentSuccessSessions >= minRuntimeOnlySuccessSessions && intFromAny(stats["failure_count"]) == 0 {
				stats["binding_status"] = "active_runtime_only"
			} else {
				stats["binding_status"] = "insufficient_evidence"
			}
		}
	}
	adjustment := runtimeAdjustment(stats)
	stats["runtime_adjustment"] = adjustment
	stats["runtime_weight"] = 1.0 + adjustment
}

func runtimeAdjustment(stats map[string]any) float64 {
	successCount := intFromAny(stats["success_count"])
	failureCount := intFromAny(stats["failure_count"])
	raw := runtimeAdjustmentStep * float64(successCount-failureCount)
	if raw < minRuntimeAdjustment {
		return minRuntimeAdjustment
	}
	if raw > maxRuntimeAdjustment {
		return maxRuntimeAdjustment
	}
	return raw
}

func privateHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func appendUnique(stats map[string]any, key, value string) {
	if value == "" {
		return
	}
	values := stringSliceOf(stats[key])
	if containsString(values, value) {
		return
	}
	values = append(values, value)
	sort.Strings(values)
	stats[key] = toAnySlice(values)
}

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

func sliceMaps(raw any) []map[string]any {
	switch typed := raw.(type) {
	case []map[string]any:
		return typed
	case []any:
		out := make([]map[string]any, 0, len(typed))
		for _, item := range typed {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	default:
		return nil
	}
}

func stringSliceOf(raw any) []string {
	switch typed := raw.(type) {
	case []string:
		return append([]string{}, typed...)
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if text, ok := item.(string); ok {
				out = append(out, text)
			}
		}
		return out
	default:
		return nil
	}
}

func toAnySlice(values []string) []any {
	out := make([]any, len(values))
	for i := range values {
		out[i] = values[i]
	}
	return out
}

func mapOfAny(raw any) map[string]any {
	if typed, ok := raw.(map[string]any); ok {
		return typed
	}
	return map[string]any{}
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func boolFromAny(raw any) bool {
	switch typed := raw.(type) {
	case bool:
		return typed
	case int:
		return typed != 0
	case float64:
		return typed != 0
	case int64:
		return typed != 0
	default:
		return false
	}
}
