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
	Payload map[string]any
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
func NewEvidenceStore(root string) *EvidenceStore {
	evolutionRoot := filepath.Join(root, "evolution")
	return &EvidenceStore{
		root:     evolutionRoot,
		path:     filepath.Join(evolutionRoot, "evidence.sqlite3"),
		lockPath: filepath.Join(evolutionRoot, ".evidence.lock"),
	}
}

// Append 追加一条证据；同 scope+evidence_id 同内容幂等返回 duplicate，不同内容报错。
func (s *EvidenceStore) Append(graphScopeID, evidenceID, observedAt string, eligible bool, reason string, payload map[string]any) (EvidenceAppendResult, error) {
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
	defer connection.Close()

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
func (s *EvidenceStore) IterAfter(graphScopeID string, sequence int) ([]EvidenceRecord, error) {
	if err := s.ensureSchema(); err != nil {
		return nil, err
	}
	connection, err := s.connect()
	if err != nil {
		return nil, err
	}
	defer connection.Close()
	rows, err := connection.Query(
		`SELECT sequence, eligible, payload_json FROM evidence WHERE graph_scope_id = ? AND sequence > ? ORDER BY sequence ASC`,
		graphScopeID, sequence,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := []EvidenceRecord{}
	for rows.Next() {
		var rowSequence, eligible int
		var payloadJSON string
		if err := rows.Scan(&rowSequence, &eligible, &payloadJSON); err != nil {
			return nil, err
		}
		decoder := json.NewDecoder(strings.NewReader(payloadJSON))
		decoder.UseNumber()
		var decoded any
		if err := decoder.Decode(&decoded); err != nil {
			continue
		}
		payload, ok := normalizeDecodedJSON(decoded).(map[string]any)
		if !ok {
			continue
		}
		records = append(records, EvidenceRecord{Sequence: rowSequence, Eligible: eligible != 0, Payload: payload})
	}
	return records, rows.Err()
}

// ScopeIDs 返回证据日志中出现过的所有 scope（升序去重）。
func (s *EvidenceStore) ScopeIDs() ([]string, error) {
	if err := s.ensureSchema(); err != nil {
		return nil, err
	}
	connection, err := s.connect()
	if err != nil {
		return nil, err
	}
	defer connection.Close()
	rows, err := connection.Query(`SELECT DISTINCT graph_scope_id FROM evidence ORDER BY graph_scope_id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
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
func NewRevisionStore(root string) *RevisionStore {
	evolutionRoot := filepath.Join(root, "evolution")
	return &RevisionStore{root: evolutionRoot, lockPath: filepath.Join(evolutionRoot, ".revision.lock")}
}

// ProjectionLock 获取指定 scope 的投影事务锁（对齐 store.py:153）。
func (s *RevisionStore) ProjectionLock(graphScopeID string) (func(), error) {
	scopeRoot := s.scopeRoot(graphScopeID)
	if err := os.MkdirAll(scopeRoot, 0o755); err != nil {
		return nil, err
	}
	return acquireFileLock(filepath.Join(scopeRoot, ".projection.lock"), defaultLockTimeout)
}

// ReadOverlay 读取指定 scope 当前观测 overlay；无 current 或 revision 空返回 nil。
func (s *RevisionStore) ReadOverlay(graphScopeID string) (map[string]any, error) {
	current, err := s.readCurrent(graphScopeID)
	if err != nil || current == nil {
		return nil, err
	}
	scopeRoot := s.scopeRoot(graphScopeID)
	revision := pyString(current["observation_revision"])
	if revision == "" {
		return nil, nil
	}
	overlay, err := readJSON(fmt.Sprintf("%s/observations/%s/overlay.json", scopeRoot, revision))
	if err != nil {
		return nil, err
	}
	return overlay, nil
}

// ReadSnapshot 读取指定 scope 的不可变静态+观测快照（mergedRevision 空表示当前版本）。
func (s *RevisionStore) ReadSnapshot(graphScopeID, mergedRevision string) (*GraphSnapshot, error) {
	pointer, err := s.readCurrent(graphScopeID)
	if err != nil || pointer == nil {
		return nil, err
	}
	scopeRoot := s.scopeRoot(graphScopeID)
	if mergedRevision != "" {
		manifestPath := filepath.Join(scopeRoot, "merged", mergedRevision, "manifest.json")
		if info, statErr := os.Stat(manifestPath); statErr != nil || info.IsDir() {
			return nil, fmt.Errorf("Unknown Symphony merged revision: %s", mergedRevision)
		}
		pointer, err = readJSON(manifestPath)
		if err != nil {
			return nil, err
		}
	}
	observationRevision := pyString(pointer["observation_revision"])
	overlay, err := readJSON(filepath.Join(scopeRoot, "observations", observationRevision, "overlay.json"))
	if err != nil {
		return nil, err
	}
	return NewGraphSnapshot(
		graphScopeID,
		pyString(pointer["static_revision"]),
		observationRevision,
		pyString(pointer["merged_revision"]),
		intFromAny(pointer["high_water_sequence"]),
		overlay,
	)
}

// Publish 发布不可变 observation/merged revision 并原子更新 current.json。
func (s *RevisionStore) Publish(graphScopeID, staticRevision string, highWaterSequence int, edges map[string]map[string]any, generatedAt, projectionStatus string, diagnostics []string) (*GraphSnapshot, error) {
	if projectionStatus == "" {
		projectionStatus = "ready"
	}
	sortedEdges := make(map[string]any, len(edges))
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
	canonicalOverlay := map[string]any{
		"schema_version":      ObservationSchema,
		"graph_scope_id":      graphScopeID,
		"static_revision":     staticRevision,
		"high_water_sequence": highWaterSequence,
		"edges":               sortedEdges,
		"projection_status":   projectionStatus,
		"diagnostics":         sortedDiagnostics,
	}
	observationRevision := "observation-" + StableHash(canonicalOverlay)[:20]
	overlay := copyMap(canonicalOverlay)
	overlay["observation_revision"] = observationRevision
	overlay["generated_at"] = generatedAt
	canonicalMerged := map[string]any{
		"schema_version":       MergedSchema,
		"graph_scope_id":       graphScopeID,
		"static_revision":      staticRevision,
		"observation_revision": observationRevision,
	}
	mergedRevision := "merged-" + StableHash(canonicalMerged)[:20]
	manifest := copyMap(canonicalMerged)
	manifest["merged_revision"] = mergedRevision
	manifest["high_water_sequence"] = highWaterSequence
	manifest["generated_at"] = generatedAt
	current := map[string]any{
		"schema_version":       MergedSchema,
		"graph_scope_id":       graphScopeID,
		"static_revision":      staticRevision,
		"observation_revision": observationRevision,
		"merged_revision":      mergedRevision,
		"high_water_sequence":  highWaterSequence,
		"generated_at":         generatedAt,
	}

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
	overlayRead, err := readJSON(observationPath)
	if err != nil {
		return nil, err
	}
	if err := writeImmutableJSON(mergedPath, manifest); err != nil {
		return nil, err
	}
	manifestRead, err := readJSON(mergedPath)
	if err != nil {
		return nil, err
	}
	current["generated_at"] = manifestRead["generated_at"]
	if err := writeJSONAtomic(filepath.Join(scopeRoot, "current.json"), current); err != nil {
		return nil, err
	}
	return NewGraphSnapshot(graphScopeID, staticRevision, observationRevision, mergedRevision, highWaterSequence, overlayRead)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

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
	defer connection.Close()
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

func (s *RevisionStore) readCurrent(graphScopeID string) (map[string]any, error) {
	path := filepath.Join(s.scopeRoot(graphScopeID), "current.json")
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	return readJSON(path)
}

func (s *RevisionStore) scopeRoot(graphScopeID string) string {
	scopeHash := StableHash(map[string]any{"graph_scope_id": graphScopeID})[:20]
	return filepath.Join(s.root, "scopes", scopeHash)
}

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

func writeImmutableJSON(path string, payload map[string]any) error {
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		existing, readErr := readJSON(path)
		if readErr != nil {
			return readErr
		}
		existingCanonical := copyMap(existing)
		delete(existingCanonical, "generated_at")
		requestedCanonical := copyMap(payload)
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

func writeJSONAtomic(path string, payload map[string]any) error {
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

func marshalIndentedNoEscape(payload map[string]any) ([]byte, error) {
	var builder strings.Builder
	if err := writePythonJSON(&builder, payload, 0); err != nil {
		return nil, err
	}
	return []byte(builder.String()), nil
}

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
		builder.WriteString(fmt.Sprintf("%d", typed))
		return nil
	case int64:
		builder.WriteString(fmt.Sprintf("%d", typed))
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

func writeIndent(builder *strings.Builder, level int) {
	for i := 0; i < level; i++ {
		builder.WriteString("  ")
	}
}

func randomHex(byteCount int) string {
	buffer := make([]byte, byteCount)
	if _, err := rand.Read(buffer); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(buffer)
}

func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func intFromAny(value any) int {
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case int:
		return typed
	case int64:
		return int(typed)
	case json.Number:
		parsed, _ := typed.Int64()
		return int(parsed)
	case nil:
		return 0
	default:
		var parsed int
		_, _ = fmt.Sscanf(pyString(value), "%d", &parsed)
		return parsed
	}
}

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
