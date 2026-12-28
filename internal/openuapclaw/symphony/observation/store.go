package observation

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/uapclaw/uapclaw-go/internal/common/pythonsem"
)

// ──────────────────────────── 常量 ────────────────────────────

// 存储 schema 常量（对齐 store.py:18-20）。
const (
	// EvidenceSchema 证据日志 schema 版本
	EvidenceSchema = "symphony.graph-evidence.v2"
	// ObservationSchema 观测 overlay schema 版本
	ObservationSchema = "symphony.graph-observation.v2"
	// MergedSchema 合并清单 schema 版本
	MergedSchema = "symphony.graph-merged.v2"
)

// ──────────────────────────── 结构体 ────────────────────────────

// EvidenceAppendResult 证据追加结果（对齐 store.py:23）。
type EvidenceAppendResult struct {
	// Sequence 证据序号
	Sequence int
	// Duplicate 是否为幂等重复
	Duplicate bool
	// Eligible 是否具备投影资格
	Eligible bool
	// Reason 资格/重复原因
	Reason string
}

// EvidenceRecord 一条已追加证据（iter_after 元素）。
type EvidenceRecord struct {
	// Sequence 证据序号
	Sequence int
	// Eligible 是否具备投影资格
	Eligible bool
	// Payload 规范化证据载荷
	Payload NormalizedEvidence
}

// NormalizedTaskOutcome 规范化证据载荷内的任务结果（对齐 service.py normalized.task_outcome）。
type NormalizedTaskOutcome struct {
	// Label 任务结果标签
	Label string `json:"label"`
	// EvidenceStrength 证据强度
	EvidenceStrength string `json:"evidence_strength"`
	// FailureDomain 失败域（无则 null）
	FailureDomain *string `json:"failure_domain"`
}

// NormalizedEdge 规范化证据载荷中的边观测（对齐 service.py normalized.edges）。
type NormalizedEdge struct {
	// IdentitySchema 点边身份 schema
	IdentitySchema string `json:"identity_schema"`
	// SourceID 源能力 ID
	SourceID string `json:"source_id"`
	// TargetID 目标能力 ID
	TargetID string `json:"target_id"`
	// RelationType 关系类型
	RelationType string `json:"relation_type"`
	// SourceContentHash 源端内容哈希
	SourceContentHash string `json:"source_content_hash"`
	// TargetContentHash 目标端内容哈希
	TargetContentHash string `json:"target_content_hash"`
	// EdgeIdentity 点边身份哈希
	EdgeIdentity string `json:"edge_identity"`
	// Outcome success/failure
	Outcome string `json:"outcome"`
	// ObservedAsStatic 是否命中静态图边
	ObservedAsStatic bool `json:"observed_as_static"`
}

// NormalizedEvidence 规范化证据载荷（对齐 service.py normalize 产物）。
type NormalizedEvidence struct {
	// SchemaVersion schema 版本
	SchemaVersion string `json:"schema_version"`
	// EvidenceID 证据 ID
	EvidenceID string `json:"evidence_id"`
	// GraphScopeID 图作用域
	GraphScopeID string `json:"graph_scope_id"`
	// ObservedAt 观测时间（Python isoformat UTC 文本）
	ObservedAt string `json:"observed_at"`
	// StaticRevision 静态图版本
	StaticRevision string `json:"static_revision"`
	// TrajectoryIDHash 轨迹 ID 哈希
	TrajectoryIDHash string `json:"trajectory_id_hash"`
	// SessionIDHash 会话 ID 哈希
	SessionIDHash string `json:"session_id_hash"`
	// RequestIDHash 请求 ID 哈希（无则 null）
	RequestIDHash *string `json:"request_id_hash"`
	// CaptureMode 捕获模式
	CaptureMode string `json:"capture_mode"`
	// TraceRefs 合并排序后的 trace 引用
	TraceRefs []string `json:"trace_refs"`
	// TaskOutcome 任务结果
	TaskOutcome NormalizedTaskOutcome `json:"task_outcome"`
	// TaskClusterID 任务簇 ID（无则 null）
	TaskClusterID *string `json:"task_cluster_id"`
	// Edges 边观测列表
	Edges []NormalizedEdge `json:"edges"`
}

// EdgeStats 单个点边身份的累积观测统计（overlay edges 值，对齐 service.py _apply_evidence/_rebind）。
type EdgeStats struct {
	// IdentitySchema 点边身份 schema
	IdentitySchema string `json:"identity_schema"`
	// EdgeIdentity 点边身份哈希
	EdgeIdentity string `json:"edge_identity"`
	// SourceID 源能力 ID
	SourceID string `json:"source_id"`
	// TargetID 目标能力 ID
	TargetID string `json:"target_id"`
	// RelationType 关系类型
	RelationType string `json:"relation_type"`
	// SourceContentHash 源端内容哈希
	SourceContentHash string `json:"source_content_hash"`
	// TargetContentHash 目标端内容哈希
	TargetContentHash string `json:"target_content_hash"`
	// SuccessCount 成功次数
	SuccessCount int `json:"success_count"`
	// FailureCount 失败次数
	FailureCount int `json:"failure_count"`
	// AttemptCount 尝试次数
	AttemptCount int `json:"attempt_count"`
	// SuccessSessionHashes 成功会话哈希集合
	SuccessSessionHashes []string `json:"success_session_hashes"`
	// SuccessSessionsByRevision 按静态版本的成功会话哈希集合
	SuccessSessionsByRevision map[string][]string `json:"success_sessions_by_revision"`
	// FailureSessionHashes 失败会话哈希集合
	FailureSessionHashes []string `json:"failure_session_hashes"`
	// TaskClusterIDs 任务簇 ID 集合
	TaskClusterIDs []string `json:"task_cluster_ids"`
	// EverStatic 是否曾命中静态图
	EverStatic bool `json:"ever_static"`
	// FirstObservedAt 首次观测时间
	FirstObservedAt string `json:"first_observed_at"`
	// LastObservedAt 最近观测时间
	LastObservedAt string `json:"last_observed_at"`
	// LastEvidenceStaticRevision 最近证据静态版本
	LastEvidenceStaticRevision string `json:"last_evidence_static_revision"`
	// RuntimeAdjustment 运行期权重调整值
	RuntimeAdjustment float64 `json:"runtime_adjustment"`
	// RuntimeWeight 运行期权重
	RuntimeWeight float64 `json:"runtime_weight"`
	// BindingStatus 绑定状态
	BindingStatus string `json:"binding_status"`
}

// overlayCanonical 观测 overlay 的可哈希规范载荷（对齐 store.py canonical_overlay）。
type overlayCanonical struct {
	// SchemaVersion schema 版本
	SchemaVersion string `json:"schema_version"`
	// GraphScopeID 图作用域
	GraphScopeID string `json:"graph_scope_id"`
	// StaticRevision 静态图版本
	StaticRevision string `json:"static_revision"`
	// HighWaterSequence 已投影高水位序号
	HighWaterSequence int `json:"high_water_sequence"`
	// Edges 按边身份聚合的统计
	Edges map[string]*EdgeStats `json:"edges"`
	// ProjectionStatus 投影状态
	ProjectionStatus string `json:"projection_status"`
	// Diagnostics 去重排序诊断
	Diagnostics []string `json:"diagnostics"`
}

// ObservationOverlay 观测 overlay 文档（对齐 store.py overlay.json）。
type ObservationOverlay struct {
	// SchemaVersion schema 版本
	SchemaVersion string `json:"schema_version"`
	// GraphScopeID 图作用域
	GraphScopeID string `json:"graph_scope_id"`
	// StaticRevision 静态图版本
	StaticRevision string `json:"static_revision"`
	// HighWaterSequence 已投影高水位序号
	HighWaterSequence int `json:"high_water_sequence"`
	// Edges 按边身份聚合的统计
	Edges map[string]*EdgeStats `json:"edges"`
	// ProjectionStatus 投影状态
	ProjectionStatus string `json:"projection_status"`
	// Diagnostics 去重排序诊断
	Diagnostics []string `json:"diagnostics"`
	// ObservationRevision 观测 revision
	ObservationRevision string `json:"observation_revision"`
	// GeneratedAt 生成时间
	GeneratedAt string `json:"generated_at"`
}

// RevisionPointer merged manifest 与 current.json 共用指针结构（对齐 store.py）。
type RevisionPointer struct {
	// SchemaVersion schema 版本
	SchemaVersion string `json:"schema_version"`
	// GraphScopeID 图作用域
	GraphScopeID string `json:"graph_scope_id"`
	// StaticRevision 静态图版本
	StaticRevision string `json:"static_revision"`
	// ObservationRevision 观测 revision
	ObservationRevision string `json:"observation_revision"`
	// MergedRevision 合并 revision
	MergedRevision string `json:"merged_revision"`
	// HighWaterSequence 已投影高水位序号
	HighWaterSequence int `json:"high_water_sequence"`
	// GeneratedAt 生成时间
	GeneratedAt string `json:"generated_at"`
}

// mergedCanonical merged revision 的可哈希规范载荷（对齐 store.py canonical_merged）。
type mergedCanonical struct {
	// SchemaVersion schema 版本
	SchemaVersion string `json:"schema_version"`
	// GraphScopeID 图作用域
	GraphScopeID string `json:"graph_scope_id"`
	// StaticRevision 静态图版本
	StaticRevision string `json:"static_revision"`
	// ObservationRevision 观测 revision
	ObservationRevision string `json:"observation_revision"`
}

// EvidenceStore 全 scope 共用的只追加 SQLite 证据日志（对齐 store.py:31）。
type EvidenceStore struct {
	root     string
	path     string
	lockPath string
}

// RevisionStore 按 scope 发布不可变 observation/merged 清单（对齐 store.py:146）。
type RevisionStore struct {
	root     string
	lockPath string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewEvidenceStore 构造证据日志存储（root/evolution/evidence.sqlite3）。
// NewEvidenceStore 按根目录创建证据存储。
func NewEvidenceStore(root string) *EvidenceStore {
	evolutionRoot := filepath.Join(root, "evolution")
	return &EvidenceStore{
		root:     evolutionRoot,
		path:     filepath.Join(evolutionRoot, "evidence.sqlite3"),
		lockPath: filepath.Join(evolutionRoot, ".evidence.lock"),
	}
}

// Append 追加一条证据；同 scope+evidence_id 同内容幂等返回 duplicate，不同内容报错。
// Append 追加一条证据记录并返回写入结果。
func (s *EvidenceStore) Append(graphScopeID, evidenceID, observedAt string, eligible bool, reason string, payload NormalizedEvidence) (EvidenceAppendResult, error) {
	if err := s.ensureSchema(); err != nil {
		return EvidenceAppendResult{}, err
	}
	serialized, err := canonicalJSON(payload)
	if err != nil {
		return EvidenceAppendResult{}, err
	}
	payloadDigest := StableHash(payload)
	release, err := acquireFileLock(s.lockPath, defaultLockTimeout)
	if err != nil {
		return EvidenceAppendResult{}, err
	}
	defer release()
	connection, err := s.connect()
	if err != nil {
		return EvidenceAppendResult{}, err
	}
	defer func() { _ = connection.Close() }()

	var existingSequence, existingEligible int
	var existingReason, existingDigest string
	rowErr := connection.QueryRow(
		`SELECT sequence, eligible, reason, payload_digest FROM evidence WHERE graph_scope_id = ? AND evidence_id = ?`,
		graphScopeID, evidenceID,
	).Scan(&existingSequence, &existingEligible, &existingReason, &existingDigest)
	if rowErr == nil {
		if existingDigest != payloadDigest {
			return EvidenceAppendResult{}, fmt.Errorf("evidence_id already refers to different evidence: %s", evidenceID)
		}
		return EvidenceAppendResult{Sequence: existingSequence, Duplicate: true, Eligible: existingEligible != 0, Reason: existingReason}, nil
	}
	if !errors.Is(rowErr, sql.ErrNoRows) {
		return EvidenceAppendResult{}, rowErr
	}
	insertResult, err := connection.Exec(
		`INSERT INTO evidence (graph_scope_id, evidence_id, observed_at, eligible, reason, payload_digest, payload_json)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		graphScopeID, evidenceID, observedAt, boolToInt(eligible), reason, payloadDigest, serialized,
	)
	if err != nil {
		return EvidenceAppendResult{}, err
	}
	sequence, err := insertResult.LastInsertId()
	if err != nil {
		return EvidenceAppendResult{}, err
	}
	return EvidenceAppendResult{Sequence: int(sequence), Duplicate: false, Eligible: eligible, Reason: reason}, nil
}

// IterAfter 返回指定 scope 中序号严格大于 sequence 的证据（按序号升序）。
// IterAfter 读取指定序号之后的证据记录。
func (s *EvidenceStore) IterAfter(graphScopeID string, sequence int) ([]EvidenceRecord, error) {
	if err := s.ensureSchema(); err != nil {
		return nil, err
	}
	connection, err := s.connect()
	if err != nil {
		return nil, err
	}
	defer func() { _ = connection.Close() }()
	rows, err := connection.Query(
		`SELECT sequence, eligible, payload_json FROM evidence WHERE graph_scope_id = ? AND sequence > ? ORDER BY sequence ASC`,
		graphScopeID, sequence,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	records := []EvidenceRecord{}
	for rows.Next() {
		var rowSequence, eligible int
		var payloadJSON string
		if err := rows.Scan(&rowSequence, &eligible, &payloadJSON); err != nil {
			return nil, err
		}
		trimmed := strings.TrimSpace(payloadJSON)
		if trimmed == "" || trimmed[0] != '{' {
			continue
		}
		var payload NormalizedEvidence
		if err := json.Unmarshal([]byte(payloadJSON), &payload); err != nil {
			continue
		}
		records = append(records, EvidenceRecord{Sequence: rowSequence, Eligible: eligible != 0, Payload: payload})
	}
	return records, rows.Err()
}

// ScopeIDs 返回证据日志中出现过的所有 scope（升序去重）。
// ScopeIDs 列出所有已存在的作用域标识。
func (s *EvidenceStore) ScopeIDs() ([]string, error) {
	if err := s.ensureSchema(); err != nil {
		return nil, err
	}
	connection, err := s.connect()
	if err != nil {
		return nil, err
	}
	defer func() { _ = connection.Close() }()
	rows, err := connection.Query(`SELECT DISTINCT graph_scope_id FROM evidence ORDER BY graph_scope_id ASC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	scopes := []string{}
	for rows.Next() {
		var scope string
		if err := rows.Scan(&scope); err != nil {
			return nil, err
		}
		scopes = append(scopes, scope)
	}
	return scopes, rows.Err()
}

// NewRevisionStore 构造 revision 存储。
// NewRevisionStore 按根目录创建版本存储。
func NewRevisionStore(root string) *RevisionStore {
	evolutionRoot := filepath.Join(root, "evolution")
	return &RevisionStore{root: evolutionRoot, lockPath: filepath.Join(evolutionRoot, ".revision.lock")}
}

// ProjectionLock 获取指定 scope 的投影事务锁（对齐 store.py:153）。
// ProjectionLock 获取指定作用域的投影锁，返回解锁函数。
func (s *RevisionStore) ProjectionLock(graphScopeID string) (func(), error) {
	scopeRoot := s.scopeRoot(graphScopeID)
	if err := os.MkdirAll(scopeRoot, 0o755); err != nil {
		return nil, err
	}
	return acquireFileLock(filepath.Join(scopeRoot, ".projection.lock"), defaultLockTimeout)
}

// ReadOverlay 读取指定 scope 当前观测 overlay；无 current 或 revision 空返回 nil。
// ReadOverlay 读取指定作用域的观测叠加层。
func (s *RevisionStore) ReadOverlay(graphScopeID string) (*ObservationOverlay, error) {
	current, err := s.readCurrent(graphScopeID)
	if err != nil || current == nil {
		return nil, err
	}
	scopeRoot := s.scopeRoot(graphScopeID)
	revision := current.ObservationRevision
	if revision == "" {
		return nil, nil
	}
	return readObservationOverlay(filepath.Join(scopeRoot, "observations", revision, "overlay.json"))
}

// ReadSnapshot 读取指定 scope 的不可变静态+观测快照（mergedRevision 空表示当前版本）。
// ReadSnapshot 读取指定合并版本的快照。
func (s *RevisionStore) ReadSnapshot(graphScopeID, mergedRevision string) (*GraphSnapshot, error) {
	pointer, err := s.readCurrent(graphScopeID)
	if err != nil || pointer == nil {
		return nil, err
	}
	scopeRoot := s.scopeRoot(graphScopeID)
	if mergedRevision != "" {
		manifestPath := filepath.Join(scopeRoot, "merged", mergedRevision, "manifest.json")
		if info, statErr := os.Stat(manifestPath); statErr != nil || info.IsDir() {
			// 包装 fs.ErrNotExist 对齐 Python manifest_path.is_file() 为假时抛
			// FileNotFoundError（service.py:184-185）；上层据此区分「版本不存在」
			// 与其它读错误（见 snapshotReferenceReason）。
			return nil, fmt.Errorf("Unknown Symphony merged revision: %s: %w", mergedRevision, fs.ErrNotExist)
		}
		pointer, err = readRevisionPointer(manifestPath)
		if err != nil {
			return nil, err
		}
	}
	observationRevision := pointer.ObservationRevision
	overlay, err := readObservationOverlay(filepath.Join(scopeRoot, "observations", observationRevision, "overlay.json"))
	if err != nil {
		return nil, err
	}
	return NewGraphSnapshot(
		graphScopeID,
		pointer.StaticRevision,
		observationRevision,
		pointer.MergedRevision,
		pointer.HighWaterSequence,
		overlay.toMap(),
	)
}

// Publish 发布不可变 observation/merged revision 并原子更新 current.json。
// Publish 发布一次投影结果并生成新快照。
func (s *RevisionStore) Publish(graphScopeID, staticRevision string, highWaterSequence int, edges map[string]*EdgeStats, generatedAt, projectionStatus string, diagnostics []string) (*GraphSnapshot, error) {
	if projectionStatus == "" {
		projectionStatus = "ready"
	}
	sortedEdges := make(map[string]*EdgeStats, len(edges))
	edgeKeys := make([]string, 0, len(edges))
	for key := range edges {
		edgeKeys = append(edgeKeys, key)
	}
	sort.Strings(edgeKeys)
	for _, key := range edgeKeys {
		sortedEdges[key] = edges[key]
	}
	diagnosticSet := map[string]bool{}
	for _, item := range diagnostics {
		if item != "" {
			diagnosticSet[item] = true
		}
	}
	sortedDiagnostics := make([]string, 0, len(diagnosticSet))
	for item := range diagnosticSet {
		sortedDiagnostics = append(sortedDiagnostics, item)
	}
	sort.Strings(sortedDiagnostics)
	canonicalOverlay := overlayCanonical{
		SchemaVersion:     ObservationSchema,
		GraphScopeID:      graphScopeID,
		StaticRevision:    staticRevision,
		HighWaterSequence: highWaterSequence,
		Edges:             sortedEdges,
		ProjectionStatus:  projectionStatus,
		Diagnostics:       sortedDiagnostics,
	}
	observationRevision := "observation-" + StableHash(canonicalOverlay)[:20]
	overlay := ObservationOverlay{
		SchemaVersion:       ObservationSchema,
		GraphScopeID:        graphScopeID,
		StaticRevision:      staticRevision,
		HighWaterSequence:   highWaterSequence,
		Edges:               sortedEdges,
		ProjectionStatus:    projectionStatus,
		Diagnostics:         sortedDiagnostics,
		ObservationRevision: observationRevision,
		GeneratedAt:         generatedAt,
	}
	canonicalMerged := mergedCanonical{
		SchemaVersion:       MergedSchema,
		GraphScopeID:        graphScopeID,
		StaticRevision:      staticRevision,
		ObservationRevision: observationRevision,
	}
	mergedRevision := "merged-" + StableHash(canonicalMerged)[:20]
	manifest := RevisionPointer{
		SchemaVersion:       MergedSchema,
		GraphScopeID:        graphScopeID,
		StaticRevision:      staticRevision,
		ObservationRevision: observationRevision,
		MergedRevision:      mergedRevision,
		HighWaterSequence:   highWaterSequence,
		GeneratedAt:         generatedAt,
	}
	current := manifest
	scopeRoot := s.scopeRoot(graphScopeID)
	release, err := acquireFileLock(s.lockPath, defaultLockTimeout)
	if err != nil {
		return nil, err
	}
	defer release()
	observationPath := filepath.Join(scopeRoot, "observations", observationRevision, "overlay.json")
	mergedPath := filepath.Join(scopeRoot, "merged", mergedRevision, "manifest.json")
	if err := writeImmutableJSON(observationPath, overlay); err != nil {
		return nil, err
	}
	if _, err := readObservationOverlay(observationPath); err != nil {
		return nil, err
	}
	if err := writeImmutableJSON(mergedPath, manifest); err != nil {
		return nil, err
	}
	if _, err := readRevisionPointer(mergedPath); err != nil {
		return nil, err
	}
	if err := writeJSONAtomic(filepath.Join(scopeRoot, "current.json"), current); err != nil {
		return nil, err
	}
	return NewGraphSnapshot(graphScopeID, staticRevision, observationRevision, mergedRevision, highWaterSequence, overlay.toMap())
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// ensureSchema 初始化证据存储所需的表结构。
func (s *EvidenceStore) ensureSchema() error {
	if err := os.MkdirAll(s.root, 0o755); err != nil {
		return err
	}
	release, err := acquireFileLock(s.lockPath, defaultLockTimeout)
	if err != nil {
		return err
	}
	defer release()
	connection, err := s.connect()
	if err != nil {
		return err
	}
	defer func() { _ = connection.Close() }()
	if _, err := connection.Exec(`CREATE TABLE IF NOT EXISTS evidence (
		sequence INTEGER PRIMARY KEY AUTOINCREMENT,
		graph_scope_id TEXT NOT NULL,
		evidence_id TEXT NOT NULL,
		observed_at TEXT NOT NULL,
		eligible INTEGER NOT NULL,
		reason TEXT NOT NULL,
		payload_digest TEXT NOT NULL,
		payload_json TEXT NOT NULL,
		UNIQUE(graph_scope_id, evidence_id)
	)`); err != nil {
		return err
	}
	if _, err := connection.Exec(`CREATE INDEX IF NOT EXISTS evidence_scope_sequence ON evidence(graph_scope_id, sequence)`); err != nil {
		return err
	}
	if _, err := connection.Exec(`PRAGMA user_version = 1`); err != nil {
		return err
	}
	return nil
}

// connect 打开证据存储的数据库连接。
func (s *EvidenceStore) connect() (*sql.DB, error) {
	connection, err := sql.Open("sqlite3", s.path)
	if err != nil {
		return nil, err
	}
	connection.SetMaxOpenConns(1)
	if _, err := connection.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		_ = connection.Close()
		return nil, err
	}
	if _, err := connection.Exec(`PRAGMA synchronous=NORMAL`); err != nil {
		_ = connection.Close()
		return nil, err
	}
	if _, err := connection.Exec(`PRAGMA busy_timeout=30000`); err != nil {
		_ = connection.Close()
		return nil, err
	}
	return connection, nil
}

// readCurrent 读取指定作用域当前的版本指针。
func (s *RevisionStore) readCurrent(graphScopeID string) (*RevisionPointer, error) {
	path := filepath.Join(s.scopeRoot(graphScopeID), "current.json")
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	return readRevisionPointer(path)
}

// scopeRoot 返回作用域对应的存储目录。
func (s *RevisionStore) scopeRoot(graphScopeID string) string {
	scopeHash := StableHash(map[string]any{"graph_scope_id": graphScopeID})[:20]
	return filepath.Join(s.root, "scopes", scopeHash)
}

// readRevisionPointer 从文件读取版本指针。
func readRevisionPointer(path string) (*RevisionPointer, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed[0] != '{' {
		return nil, fmt.Errorf("Symphony revision payload must be an object: %s", path)
	}
	var pointer RevisionPointer
	if err := json.Unmarshal(data, &pointer); err != nil {
		return nil, fmt.Errorf("Symphony revision payload must be an object: %s", path)
	}
	return &pointer, nil
}

// readObservationOverlay 从文件读取观测叠加层。
func readObservationOverlay(path string) (*ObservationOverlay, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed[0] != '{' {
		return nil, fmt.Errorf("Symphony revision payload must be an object: %s", path)
	}
	var overlay ObservationOverlay
	if err := json.Unmarshal(data, &overlay); err != nil {
		return nil, fmt.Errorf("Symphony revision payload must be an object: %s", path)
	}
	if overlay.Edges == nil {
		overlay.Edges = map[string]*EdgeStats{}
	}
	if overlay.Diagnostics == nil {
		overlay.Diagnostics = []string{}
	}
	return &overlay, nil
}

// readJSON 读取并解析 JSON 对象文件。
func readJSON(path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		return nil, fmt.Errorf("Symphony revision payload must be an object: %s", path)
	}
	payload, ok := normalizeDecodedJSON(decoded).(map[string]any)
	if !ok || payload == nil {
		return nil, fmt.Errorf("Symphony revision payload must be an object: %s", path)
	}
	return payload, nil
}

// writeImmutableJSON 写入不可变 JSON（已存在且内容一致则跳过）。
func writeImmutableJSON(path string, payload any) error {
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		existing, readErr := readJSON(path)
		if readErr != nil {
			return readErr
		}
		existingCanonical := copyMap(existing)
		delete(existingCanonical, "generated_at")
		normalizedPayload, normalizeErr := normalizeJSONValue(payload)
		if normalizeErr != nil {
			return normalizeErr
		}
		requestedMap, ok := normalizedPayload.(map[string]any)
		if !ok {
			return fmt.Errorf("Symphony revision payload must be an object: %s", path)
		}
		requestedCanonical := copyMap(requestedMap)
		delete(requestedCanonical, "generated_at")
		left, _ := canonicalJSON(existingCanonical)
		right, _ := canonicalJSON(requestedCanonical)
		if left != right {
			return fmt.Errorf("Immutable Symphony revision already exists with different content: %s", path)
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return writeJSONAtomic(path, payload)
}

// writeJSONAtomic 先写临时文件再原子重命名写入 JSON。
func writeJSONAtomic(path string, payload any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	var builder strings.Builder
	builder.WriteString(path + "." + randomHex(16) + ".tmp")
	temporary := builder.String()
	content, err := marshalIndentedNoEscape(payload)
	if err != nil {
		return err
	}
	if err := os.WriteFile(temporary, content, 0o644); err != nil {
		return err
	}
	if err := os.Rename(temporary, path); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	return nil
}

// marshalIndentedNoEscape 以 Python 风格缩进 JSON 序列化（不转义 HTML 字符）。
func marshalIndentedNoEscape(payload any) ([]byte, error) {
	normalized, err := normalizeJSONValue(payload)
	if err != nil {
		return nil, err
	}
	var builder strings.Builder
	if err := writePythonJSON(&builder, normalized, 0); err != nil {
		return nil, err
	}
	return []byte(builder.String()), nil
}

// toMap 将 overlay 投影为 GraphSnapshot.Overlay 兼容的通用 map 边界。
func (o *ObservationOverlay) toMap() map[string]any {
	edges := make(map[string]any, len(o.Edges))
	for key, stats := range o.Edges {
		if stats != nil {
			edges[key] = stats.toMap()
		}
	}
	diagnostics := make([]any, len(o.Diagnostics))
	for i, item := range o.Diagnostics {
		diagnostics[i] = item
	}
	return map[string]any{
		"schema_version":       o.SchemaVersion,
		"graph_scope_id":       o.GraphScopeID,
		"static_revision":      o.StaticRevision,
		"high_water_sequence":  o.HighWaterSequence,
		"edges":                edges,
		"projection_status":    o.ProjectionStatus,
		"diagnostics":          diagnostics,
		"observation_revision": o.ObservationRevision,
		"generated_at":         o.GeneratedAt,
	}
}

// toMap 将单边统计投影为兼容 map 边界。
func (s EdgeStats) toMap() map[string]any {
	sessions := make(map[string]any, len(s.SuccessSessionsByRevision))
	for revision, hashes := range s.SuccessSessionsByRevision {
		items := make([]any, len(hashes))
		for i, item := range hashes {
			items[i] = item
		}
		sessions[revision] = items
	}
	return map[string]any{
		"identity_schema":               s.IdentitySchema,
		"edge_identity":                 s.EdgeIdentity,
		"source_id":                     s.SourceID,
		"target_id":                     s.TargetID,
		"relation_type":                 s.RelationType,
		"source_content_hash":           s.SourceContentHash,
		"target_content_hash":           s.TargetContentHash,
		"success_count":                 s.SuccessCount,
		"failure_count":                 s.FailureCount,
		"attempt_count":                 s.AttemptCount,
		"success_session_hashes":        toAnySlice(s.SuccessSessionHashes),
		"success_sessions_by_revision":  sessions,
		"failure_session_hashes":        toAnySlice(s.FailureSessionHashes),
		"task_cluster_ids":              toAnySlice(s.TaskClusterIDs),
		"ever_static":                   s.EverStatic,
		"first_observed_at":             s.FirstObservedAt,
		"last_observed_at":              s.LastObservedAt,
		"last_evidence_static_revision": s.LastEvidenceStaticRevision,
		"runtime_adjustment":            s.RuntimeAdjustment,
		"runtime_weight":                s.RuntimeWeight,
		"binding_status":                s.BindingStatus,
	}
}

// writePythonJSON 按 Python json.dumps 风格递归写出 JSON。
func writePythonJSON(builder *strings.Builder, value any, level int) error {
	switch typed := value.(type) {
	case map[string]any:
		if len(typed) == 0 {
			builder.WriteString("{}")
			return nil
		}
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		builder.WriteString("{\n")
		for i, key := range keys {
			writeIndent(builder, level+1)
			encodedKey, err := encodeJSONString(key)
			if err != nil {
				return err
			}
			builder.WriteString(encodedKey)
			builder.WriteString(": ")
			if err := writePythonJSON(builder, typed[key], level+1); err != nil {
				return err
			}
			if i < len(keys)-1 {
				builder.WriteByte(',')
			}
			builder.WriteByte('\n')
		}
		writeIndent(builder, level)
		builder.WriteByte('}')
		return nil
	case map[string]string:
		converted := make(map[string]any, len(typed))
		for key, item := range typed {
			converted[key] = item
		}
		return writePythonJSON(builder, converted, level)
	case []any:
		if len(typed) == 0 {
			builder.WriteString("[]")
			return nil
		}
		builder.WriteString("[\n")
		for i, item := range typed {
			writeIndent(builder, level+1)
			if err := writePythonJSON(builder, item, level+1); err != nil {
				return err
			}
			if i < len(typed)-1 {
				builder.WriteByte(',')
			}
			builder.WriteByte('\n')
		}
		writeIndent(builder, level)
		builder.WriteByte(']')
		return nil
	case []string:
		items := make([]any, len(typed))
		for i := range typed {
			items[i] = typed[i]
		}
		return writePythonJSON(builder, items, level)
	case []map[string]any:
		items := make([]any, len(typed))
		for i := range typed {
			items[i] = typed[i]
		}
		return writePythonJSON(builder, items, level)
	case string:
		encoded, err := encodeJSONString(typed)
		if err != nil {
			return err
		}
		builder.WriteString(encoded)
		return nil
	case bool:
		if typed {
			builder.WriteString("true")
		} else {
			builder.WriteString("false")
		}
		return nil
	case nil:
		builder.WriteString("null")
		return nil
	case float64:
		builder.WriteString(pythonsem.PyFloatRepr(typed))
		return nil
	case float32:
		builder.WriteString(pythonsem.PyFloatRepr(float64(typed)))
		return nil
	case int:
		builder.WriteString(strconv.FormatInt(int64(typed), 10))
		return nil
	case int64:
		builder.WriteString(strconv.FormatInt(int64(typed), 10))
		return nil
	case json.Number:
		builder.WriteString(typed.String())
		return nil
	default:
		encoded, err := json.Marshal(typed)
		if err != nil {
			return err
		}
		builder.Write(encoded)
		return nil
	}
}

// writeIndent 写入指定层级的两空格缩进。
func writeIndent(builder *strings.Builder, level int) {
	for i := 0; i < level; i++ {
		builder.WriteString("  ")
	}
}

// randomHex 生成随机十六进制串（失败时退回时间戳）。
func randomHex(byteCount int) string {
	buffer := make([]byte, byteCount)
	if _, err := rand.Read(buffer); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(buffer)
}

// boolToInt 将布尔值转为 0/1。
func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

// copyMap 浅拷贝 map。
func copyMap(source map[string]any) map[string]any {
	out := make(map[string]any, len(source))
	for key, value := range source {
		out[key] = value
	}
	return out
}

// normalizeDecodedJSON 将 json.Number 归一为 Python json.loads 语义的 int/float。
func normalizeDecodedJSON(value any) any {
	switch typed := value.(type) {
	case json.Number:
		text := typed.String()
		if !strings.ContainsAny(text, ".eE") {
			if parsed, err := typed.Int64(); err == nil {
				return int(parsed)
			}
		}
		if parsed, err := typed.Float64(); err == nil {
			return parsed
		}
		return text
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = normalizeDecodedJSON(item)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i := range typed {
			out[i] = normalizeDecodedJSON(typed[i])
		}
		return out
	default:
		return typed
	}
}
