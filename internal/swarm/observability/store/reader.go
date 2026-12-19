// Gateway 侧对轨迹 SQLite 库的只读视图。
// Python: jiuwenswarm/observability/store.py:1665-3299 AsyncTrajectoryReader
// 及其行/内容助手。
package store

import (
	"bufio"
	"container/list"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

const readerLogComponent = logger.ComponentChannel

// ──────────────────────────── 结构体 ────────────────────────────

// AsyncTrajectoryReader 轨迹 SQLite 库的 Gateway 侧只读视图。
// Python: store.py:1665-1672。
type AsyncTrajectoryReader struct {
	// DatabasePath 会话库根目录（session_scoped 时逐会话解析文件）
	DatabasePath string
	// SessionScoped 会话分库模式
	SessionScoped bool

	usageLocksMu sync.Mutex
	usageLocks   map[string]*sync.Mutex
	usageCacheMu sync.Mutex
	usageCache   map[string]*usageCacheEntry
}

// usageCacheEntry 会话用量缓存：epoch + 水位 + 事实表。
type usageCacheEntry struct {
	storeEpoch string
	watermark  int64
	facts      map[string]usageFact
}

// NewAsyncTrajectoryReader 构造。
func NewAsyncTrajectoryReader(databasePath string, sessionScoped bool) *AsyncTrajectoryReader {
	return &AsyncTrajectoryReader{
		DatabasePath:  databasePath,
		SessionScoped: sessionScoped,
		usageLocks:    map[string]*sync.Mutex{},
		usageCache:    map[string]*usageCacheEntry{},
	}
}

// usageLockFor 会话用量互斥（懒建）。
func (r *AsyncTrajectoryReader) usageLockFor(sessionID string) *sync.Mutex {
	r.usageLocksMu.Lock()
	defer r.usageLocksMu.Unlock()
	lock, ok := r.usageLocks[sessionID]
	if !ok {
		lock = &sync.Mutex{}
		r.usageLocks[sessionID] = lock
	}
	return lock
}

// connect 打开只读连接并校验 schema 版本；库缺失或版本不符返回 nil。
// Python: store.py:2401-2432 _connect。
func (r *AsyncTrajectoryReader) connect(sessionID string) (*sql.DB, error) {
	databasePath := r.DatabasePath
	if r.SessionScoped {
		databasePath = SessionDatabasePath(databasePath, sessionID)
	}
	if _, err := os.Stat(databasePath); err != nil {
		return nil, nil // 库缺失：读者按"无库"处理
	}
	dsn := fmt.Sprintf("file:%s?mode=ro&_busy_timeout=%d", databasePath, busyTimeoutMs)
	connection, err := sql.Open("sqlite3", dsn)
	if err != nil {
		logger.Error(readerLogComponent).Err(err).Str("path", databasePath).
			Msg("[trajectory] failed to open reader connection")
		return nil, err
	}
	var version int
	if err := connection.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		_ = connection.Close()
		return nil, err
	}
	if version != schemaVersion {
		// 另一 schema 版本的库会在写者下次打开时归档替换；在那之前按"无库"
		// 读取，绝不按会被读者误读的行读取。
		_ = connection.Close()
		return nil, nil
	}
	return connection, nil
}

// fetchOne 单行查询助手。Python: _fetch_one :2434-2438。
func fetchOne(connection *sql.DB, query string, args ...any) (*sql.Row, error) {
	return connection.QueryRow(query, args...), nil
}

// ──────────────────────────── 导出函数 ────────────────────────────

// GetSessionRequestUsage 返回按执行主体分区的会话累计用量。
// Python: store.py:1674-1726 get_session_request_usage。
func (r *AsyncTrajectoryReader) GetSessionRequestUsage(sessionID string) ([]map[string]any, string, error) {
	lock := r.usageLockFor(sessionID)
	lock.Lock()
	defer lock.Unlock()
	connection, err := r.connect(sessionID)
	if err != nil {
		return nil, "", err
	}
	if connection == nil {
		return []map[string]any{}, absentStoreEpoch, nil
	}
	defer func() { _ = connection.Close() }()
	storeEpoch, err := readStoreEpoch(connection)
	if err != nil {
		return nil, "", err
	}
	watermark, err := sessionRevisionWatermark(connection, sessionID)
	if err != nil {
		return nil, "", err
	}
	r.usageCacheMu.Lock()
	cache, hasCache := r.usageCache[sessionID]
	cacheValid := hasCache && cache.storeEpoch == storeEpoch && cache.watermark <= watermark
	afterRevision := int64(0)
	facts := map[string]usageFact{}
	if cacheValid {
		afterRevision = cache.watermark
		for k, v := range cache.facts {
			facts[k] = v
		}
	}
	r.usageCacheMu.Unlock()
	rows, err := connection.Query(
		"SELECT current.trace_id AS trace_id, current.start_time_unix_nano AS start_time_unix_nano, "+
			"current.change_seq AS change_seq, "+currentRawJSONExpr+" AS raw_json "+
			"FROM trajectory_current_records AS current "+currentArchiveJoin+
			" WHERE current.session_id = ? AND current.change_seq > ? ORDER BY current.change_seq ASC",
		sessionID, afterRevision)
	if err != nil {
		logger.Error(readerLogComponent).Err(err).Str("session_id", sessionID).
			Msg("[trajectory] failed to read usage records")
		return nil, "", err
	}
	for rows.Next() {
		var traceID string
		var startTime int64
		var rawJSON []byte
		if scanErr := rows.Scan(&traceID, &startTime, new(int), &rawJSON); scanErr != nil {
			_ = rows.Close()
			return nil, "", scanErr
		}
		fact := requestUsageFact(decodePayload(rawJSON), traceID, startTime)
		if fact != nil {
			facts[fact.TraceID+"\x00"+fact.InferenceID] = *fact
		}
	}
	_ = rows.Close()
	r.usageCacheMu.Lock()
	r.usageCache[sessionID] = &usageCacheEntry{storeEpoch: storeEpoch, watermark: watermark, facts: facts}
	r.usageCacheMu.Unlock()
	checkpointRows, err := readCheckpointRows(connection, sessionID)
	if err != nil {
		return nil, "", err
	}
	retired := map[string]map[string]int64{}
	for _, row := range checkpointRows {
		usageMap := map[string]int64{}
		if stateMap, ok := row.state["usage"].(map[string]any); ok {
			for key, value := range stateMap {
				usageMap[key] = parseIntAny(value)
			}
		}
		retired[row.subjectID] = usageMap
	}
	return cumulativeRequestUsage(facts, retired), storeEpoch, nil
}

// GetRetentionCheckpoints 返回 retention 为一个会话留下的 checkpoint 及其内容。
// Python: store.py:1728-1779 get_retention_checkpoints。
func (r *AsyncTrajectoryReader) GetRetentionCheckpoints(sessionID string) (map[string]any, error) {
	connection, err := r.connect(sessionID)
	if err != nil {
		return nil, err
	}
	if connection == nil {
		return nil, nil
	}
	defer func() { _ = connection.Close() }()
	storeEpoch, err := readStoreEpoch(connection)
	if err != nil {
		return nil, err
	}
	rows, err := readCheckpointRows(connection, sessionID)
	if err != nil {
		return nil, err
	}
	// 保序去重链头。
	seen := map[string]bool{}
	var heads []string
	for _, row := range rows {
		for _, head := range CheckpointSequenceHeads(row.state) {
			if !seen[head] {
				seen[head] = true
				heads = append(heads, head)
			}
		}
	}
	nodes, err := fetchSequenceNodes(connection, heads)
	if err != nil {
		return nil, err
	}
	sequences := map[string][]string{}
	var needed []string
	for _, head := range heads {
		elements := chainElements(head, nodes)
		if len(elements) > 0 {
			sequences[head] = elements
			needed = append(needed, elements...)
		}
	}
	blobSeen := map[string]bool{}
	var distinct []string
	for _, element := range needed {
		if !blobSeen[element] {
			blobSeen[element] = true
			distinct = append(distinct, element)
		}
	}
	blobs, err := fetchBlobTexts(connection, distinct, 0)
	if err != nil {
		return nil, err
	}
	checkpointList := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		checkpointList = append(checkpointList, checkpointResponse(row))
	}
	return map[string]any{
		"store_epoch": storeEpoch,
		"checkpoints": checkpointList,
		"sequences":   sequences,
		"blobs":       blobs,
	}, nil
}

// IterSessionArchiveLines 按提交序产出内容寻址行流的一次导出遍历。
// 整个遍历读同一 SQLite 快照，行描述单一一致状态。记录按 change_seq 序经单一
// 游标分批读取，其引用内容逐批解析：blob/sequence 行恰在第一条需要它的行之前
// 发出，父先于子。跨批留在内存的只有已发出哈希集合，因此行流的任意前缀都可
// 独立重放。流帧不在归档内。Python: store.py:1781-1950。
func (r *AsyncTrajectoryReader) IterSessionArchiveLines(sessionID string, yield func(map[string]any) bool) error {
	lineCount := 0
	recordCount := 0
	emit := func(line map[string]any) bool {
		lineCount++
		return yield(line)
	}
	header := map[string]any{
		"type":            "header",
		"format":          TrajectoryArchiveFormat,
		"archive_version": TrajectoryArchiveVersion,
		"session_id":      sessionID,
		"exported_at":     time.Now().UTC().Format("2006-01-02T15:04:05.000000Z"),
		"store_epoch":     absentStoreEpoch,
		"revision":        "0",
		"stream_frames":   false,
	}
	connection, err := r.connect(sessionID)
	if err != nil {
		return err
	}
	if connection == nil {
		if !yield(header) {
			return nil
		}
		lineCount++
		yield(map[string]any{"type": "end", "records": 0, "lines": lineCount})
		return nil
	}
	defer func() { _ = connection.Close() }()
	emittedSequences := map[string]bool{}
	emittedBlobs := map[string]bool{}
	facts := map[string]usageFact{}
	storeEpoch, err := readStoreEpoch(connection)
	if err != nil {
		return err
	}
	header["store_epoch"] = storeEpoch
	watermark, err := sessionRevisionWatermark(connection, sessionID)
	if err != nil {
		return err
	}
	header["revision"] = strconvFormatInt(watermark)
	if !yield(header) {
		return nil
	}
	lineCount++
	checkpointRows, err := readCheckpointRows(connection, sessionID)
	if err != nil {
		return err
	}
	for _, row := range checkpointRows {
		heads := CheckpointSequenceHeads(row.state)
		nodes, err := fetchSequenceNodes(connection, heads)
		if err != nil {
			return err
		}
		var needed []string
		for _, head := range heads {
			needed = append(needed, chainElements(head, nodes)...)
		}
		blobSeen := map[string]bool{}
		var distinct []string
		for _, element := range needed {
			if !blobSeen[element] {
				blobSeen[element] = true
				distinct = append(distinct, element)
			}
		}
		blobs, err := fetchBlobTexts(connection, distinct, 0)
		if err != nil {
			return err
		}
		if !emitLines(archiveContentLines(heads, nodes, blobs, emittedSequences, emittedBlobs), yield, &lineCount) {
			return nil
		}
		line := checkpointResponse(row)
		line["type"] = "checkpoint"
		if !emit(line) {
			return nil
		}
	}
	rows, err := connection.Query(
		"WITH "+eligibleTracesCTE+
			" SELECT current.trace_id AS trace_id, current.span_id AS span_id, current.parent_span_id AS parent_span_id,"+
			" current.session_id AS session_id, current.request_id AS request_id, current.run_id AS run_id,"+
			" current.agent_mode AS agent_mode, current.execution_subject_id AS execution_subject_id,"+
			" current.lifecycle AS lifecycle, current.record_revision AS record_revision, current.change_seq AS change_seq,"+
			" current.start_time_unix_nano AS start_time_unix_nano, current.observed_time_unix_nano AS observed_time_unix_nano,"+
			" current.end_time_unix_nano AS end_time_unix_nano, current.schema_version AS schema_version,"+
			" current.source AS source, current.created_at AS created_at, "+currentRawJSONExpr+" AS raw_json,"+
			" current.raw_size_bytes AS raw_size_bytes, current.raw_sha256 AS raw_sha256, current.update_kind AS update_kind"+
			" FROM trajectory_current_records AS current "+currentArchiveJoin+
			" INNER JOIN eligible_traces ON eligible_traces.trace_id = current.trace_id"+
			" WHERE current.session_id = ? ORDER BY current.change_seq ASC",
		append(trajectoryScopeParams(), sessionID)...)
	if err != nil {
		logger.Error(readerLogComponent).Err(err).Str("session_id", sessionID).
			Msg("[trajectory] failed to read archive records")
		return err
	}
	defer func() { _ = rows.Close() }()
	batch := make([]archiveRow, 0, archiveRecordBatch)
	flush := func() (bool, error) {
		if len(batch) == 0 {
			return true, nil
		}
		var heads []string
		var decoded []struct {
			row  archiveRow
			raw  []byte
			otlp map[string]any
		}
		for _, row := range batch {
			raw := decodePayload(row.rawJSON)
			otlp := StrictOtlpPayloadOrNil(raw)
			decoded = append(decoded, struct {
				row  archiveRow
				raw  []byte
				otlp map[string]any
			}{row, raw, otlp})
			for _, head := range referenceHeads(recordSequenceReferences(otlp)) {
				heads = append(heads, head)
			}
		}
		sort.Strings(heads)
		nodes, err := fetchSequenceNodes(connection, heads)
		if err != nil {
			return false, err
		}
		blobSet := map[string]bool{}
		for _, node := range nodes {
			blobSet[node.blobHash] = true
		}
		var pendingBlobs []string
		for hash := range blobSet {
			if !emittedBlobs[hash] {
				pendingBlobs = append(pendingBlobs, hash)
			}
		}
		sort.Strings(pendingBlobs)
		blobs, err := fetchBlobTexts(connection, pendingBlobs, 0)
		if err != nil {
			return false, err
		}
		for _, item := range decoded {
			refs := recordSequenceReferences(item.otlp)
			for _, line := range archiveContentLines(referenceHeads(refs), nodes, blobs, emittedSequences, emittedBlobs) {
				if !yield(line) {
					return false, nil
				}
				lineCount++
			}
			line := archiveRecordLine(item.row, item.raw, item.otlp, refs)
			if !yield(line) {
				return false, nil
			}
			lineCount++
			recordCount++
			if item.otlp == nil {
				continue
			}
			fact := requestUsageFactFromPayload(item.otlp, item.row.traceID, item.row.startTimeUnixNano)
			if fact != nil {
				facts[fact.TraceID+"\x00"+fact.InferenceID] = *fact
			}
		}
		batch = batch[:0]
		return true, nil
	}
	for rows.Next() {
		row, scanErr := scanArchiveRow(rows)
		if scanErr != nil {
			return scanErr
		}
		batch = append(batch, row)
		if len(batch) >= archiveRecordBatch {
			if cont, err := flush(); err != nil || !cont {
				return err
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := flush(); err != nil {
		return err
	}
	retired := map[string]map[string]int64{}
	for item := range facts {
		_ = item
	}
	for _, item := range cumulativeRequestUsage(facts, retired) {
		line := item
		line["type"] = "usage"
		if !emit(line) {
			return nil
		}
	}
	yield(map[string]any{"type": "end", "records": recordCount, "lines": lineCount})
	return nil
}

// archiveRow 归档遍历的一行（Python zip 元组的 Go 形态）。
type archiveRow struct {
	traceID             string
	spanID              string
	parentSpanID        *string
	sessionID           *string
	requestID           *string
	runID               *string
	agentMode           *string
	executionSubjectID  string
	lifecycle           string
	recordRevision      int
	changeSeq           int64
	startTimeUnixNano   int64
	observedTimeUnixNano int64
	endTimeUnixNano     int64
	schemaVersion       string
	source              string
	createdAt           int64
	rawJSON             []byte
	rawSizeBytes        int64
	rawSha256           string
	updateKind          string
}

// scanArchiveRow 扫描归档行。
func scanArchiveRow(rows *sql.Rows) (archiveRow, error) {
	var row archiveRow
	var parentSpanID, sessionID, requestID, runID, agentMode sql.NullString
	err := rows.Scan(
		&row.traceID, &row.spanID, &parentSpanID, &sessionID, &requestID, &runID,
		&agentMode, &row.executionSubjectID, &row.lifecycle, &row.recordRevision,
		&row.changeSeq, &row.startTimeUnixNano, &row.observedTimeUnixNano, &row.endTimeUnixNano,
		&row.schemaVersion, &row.source, &row.createdAt, &row.rawJSON,
		&row.rawSizeBytes, &row.rawSha256, &row.updateKind,
	)
	if err != nil {
		return row, err
	}
	optional := func(n sql.NullString) *string {
		if n.Valid {
			return &n.String
		}
		return nil
	}
	row.parentSpanID = optional(parentSpanID)
	row.sessionID = optional(sessionID)
	row.requestID = optional(requestID)
	row.runID = optional(runID)
	row.agentMode = optional(agentMode)
	return row, nil
}

// emitLines 逐行发出。
func emitLines(lines []map[string]any, yield func(map[string]any) bool, lineCount *int) bool {
	for _, line := range lines {
		if !yield(line) {
			return false
		}
		*lineCount++
	}
	return true
}

// ListSubjects 汇总一个会话中拥有链的每个执行主体。
// Python: store.py:1952-2007 list_subjects。
func (r *AsyncTrajectoryReader) ListSubjects(sessionID string, afterRevision int64) ([]map[string]any, string, int64, error) {
	connection, err := r.connect(sessionID)
	if err != nil {
		return nil, "", 0, err
	}
	if connection == nil {
		return []map[string]any{}, absentStoreEpoch, 0, nil
	}
	defer func() { _ = connection.Close() }()
	storeEpoch, err := readStoreEpoch(connection)
	if err != nil {
		return nil, "", 0, err
	}
	watermark, err := sessionRevisionWatermark(connection, sessionID)
	if err != nil {
		return nil, "", 0, err
	}
	rows, err := connection.Query(
		"WITH "+eligibleTracesCTE+
			" SELECT records.execution_subject_id AS subject_id,"+
			" MAX(records.execution_subject_display_name) AS display_name,"+
			" MAX(records.execution_subject_kind) AS kind,"+
			" MAX(records.execution_subject_parent_id) AS parent_id,"+
			" COUNT(*) AS record_count, COUNT(DISTINCT records.trace_id) AS trace_count,"+
			" MIN(records.start_time_unix_nano) AS first_start_time_unix_nano,"+
			" MAX(records.observed_time_unix_nano) AS last_observed_time_unix_nano,"+
			" MIN(records.change_seq) AS first_revision, MAX(records.change_seq) AS revision,"+
			" SUM(records.has_error) AS error_count,"+
			" SUM(CASE WHEN records.lifecycle = 'running' THEN 1 ELSE 0 END) AS running_count"+
			" FROM trajectory_current_records AS records"+
			" INNER JOIN eligible_traces ON eligible_traces.trace_id = records.trace_id"+
			" WHERE records.session_id = ?"+
			" GROUP BY records.execution_subject_id"+
			" HAVING MAX(records.change_seq) > ?"+
			" ORDER BY MIN(records.start_time_unix_nano) ASC, records.execution_subject_id ASC",
		append(trajectoryScopeParams(), sessionID, max64(0, afterRevision))...)
	if err != nil {
		logger.Error(readerLogComponent).Err(err).Str("session_id", sessionID).
			Msg("[trajectory] failed to list subjects")
		return nil, "", 0, err
	}
	defer func() { _ = rows.Close() }()
	var summaries []map[string]any
	for rows.Next() {
		var subjectID string
		var displayName, kind, parentID sql.NullString
		var recordCount, traceCount int
		var firstStart, lastObserved int64
		var firstRevision, revision int64
		var errorCount, runningCount sql.NullInt64
		if scanErr := rows.Scan(&subjectID, &displayName, &kind, &parentID, &recordCount,
			&traceCount, &firstStart, &lastObserved, &firstRevision, &revision,
			&errorCount, &runningCount); scanErr != nil {
			return nil, "", 0, scanErr
		}
		summary := map[string]any{
			"subject_id":                   subjectID,
			"record_count":                 recordCount,
			"trace_count":                  traceCount,
			"first_start_time_unix_nano":   strconvFormatInt(firstStart),
			"last_observed_time_unix_nano": strconvFormatInt(lastObserved),
			"first_revision":               firstRevision,
			"revision":                     revision,
			"has_error":                    errorCount.Int64 > 0,
			"running":                      runningCount.Int64 > 0,
		}
		if displayName.Valid {
			summary["display_name"] = displayName.String
		}
		if kind.Valid {
			summary["kind"] = kind.String
		}
		if parentID.Valid {
			summary["parent_id"] = parentID.String
		}
		summaries = append(summaries, summary)
	}
	return summaries, storeEpoch, watermark, rows.Err()
}

// GetSubjectRecords 按提交序读一个执行主体链的一页。
// 链按 (session, subject) 键控——Agent Core 以此提交、viewer 以此回放。分页沿
// 链推进而非跨链，一页结束于其上的窗口即下一页首个 delta 的基窗。
// Python: store.py:2009-2178 get_subject_records。
func (r *AsyncTrajectoryReader) GetSubjectRecords(sessionID, subjectID string, sinceRevision int64, limit int, maxBytes int64) (map[string]any, error) {
	connection, err := r.connect(sessionID)
	if err != nil {
		return nil, err
	}
	if connection == nil {
		return nil, nil
	}
	defer func() { _ = connection.Close() }()
	aggregate := map[string]any{}
	var firstRevision, currentRevision sql.NullInt64
	err = connection.QueryRow(
		"WITH "+eligibleTracesCTE+
			" SELECT MIN(records.change_seq) AS first_revision, MAX(records.change_seq) AS current_revision"+
			" FROM trajectory_current_records AS records"+
			" INNER JOIN eligible_traces ON eligible_traces.trace_id = records.trace_id"+
			" WHERE records.session_id = ? AND records.execution_subject_id = ?",
		append(trajectoryScopeParams(), sessionID, subjectID)...,
	).Scan(&firstRevision, &currentRevision)
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	if !currentRevision.Valid {
		return nil, nil
	}
	first := firstRevision.Int64
	current := currentRevision.Int64
	reset := sinceRevision > current || (sinceRevision > 0 && sinceRevision < first)
	effectiveSince := sinceRevision
	if reset {
		effectiveSince = 0
	}
	// 详情是合并后的当前态 delta，不是每条 journal 修订的回放。每条当前记录都是
	// 一次完整 upsert 快照。未来任何在不轮换 store_epoch 的情况下移除身份的操作
	// 都必须先加持久墓碑，此查询才能安全支持它。
	metadataRows, err := queryDetailMetadata(connection, sessionID, subjectID, effectiveSince, limit+1)
	if err != nil {
		return nil, err
	}
	type selected struct {
		row       detailRow
		omitted   bool
	}
	var selectedMetadata []selected
	projectedRawBytes := int64(0)
	byteBudget := max64(1, maxBytes)
	for _, row := range metadataRows {
		if len(selectedMetadata) >= limit {
			break
		}
		rawSize := max64(0, row.rawSizeBytes)
		if len(selectedMetadata) == 0 && rawSize > byteBudget {
			selectedMetadata = append(selectedMetadata, selected{row, true})
			break
		}
		if projectedRawBytes+rawSize > byteBudget {
			break
		}
		selectedMetadata = append(selectedMetadata, selected{row, false})
		projectedRawBytes += rawSize
	}
	rawByRevision := map[int64]detailRow{}
	var fetchable []detailRow
	for _, item := range selectedMetadata {
		if !item.omitted {
			fetchable = append(fetchable, item.row)
		}
	}
	if len(fetchable) > 0 {
		lastFetchRevision := fetchable[len(fetchable)-1].ingestSeq
		rawRows, err := queryDetailRaw(connection, sessionID, subjectID, effectiveSince, lastFetchRevision)
		if err != nil {
			return nil, err
		}
		for _, row := range rawRows {
			rawByRevision[row.ingestSeq] = row
		}
	}
	records := make([]map[string]any, 0, len(selectedMetadata))
	for _, item := range selectedMetadata {
		if item.omitted {
			records = append(records, omittedDetailRecord(item.row))
		} else {
			records = append(records, detailRecord(rawByRevision[item.row.ingestSeq]))
		}
	}
	hasMore := len(metadataRows) > len(selectedMetadata)
	nextSince := effectiveSince
	if len(selectedMetadata) > 0 {
		nextSince = selectedMetadata[len(selectedMetadata)-1].row.ingestSeq
	}
	aggregate["revision"] = current
	aggregate["reset"] = reset
	aggregate["records"] = records
	aggregate["has_more"] = hasMore
	aggregate["next_since_revision"] = nextSince
	aggregate["projected_raw_bytes"] = projectedRawBytes
	aggregate["max_projected_raw_bytes"] = byteBudget
	return aggregate, nil
}

// detailRow 详情查询的元数据行。
type detailRow struct {
	ingestSeq            int64
	traceID              string
	spanID               string
	recordRevision       int
	lifecycle            string
	observedTimeUnixNano int64
	rawSizeBytes         int64
	rawJSON              []byte
}

// queryDetailMetadata 查详情元数据（不含载荷）。
func queryDetailMetadata(connection *sql.DB, sessionID, subjectID string, effectiveSince int64, limit int) ([]detailRow, error) {
	rows, err := connection.Query(
		"WITH "+eligibleTracesCTE+
			" SELECT current.change_seq AS ingest_seq, current.trace_id AS trace_id, current.span_id AS span_id,"+
			" current.record_revision AS record_revision, current.lifecycle AS lifecycle,"+
			" current.observed_time_unix_nano AS observed_time_unix_nano, current.raw_size_bytes AS raw_size_bytes"+
			" FROM trajectory_current_records AS current"+
			" INNER JOIN eligible_traces ON eligible_traces.trace_id = current.trace_id"+
			" WHERE current.session_id = ? AND current.execution_subject_id = ? AND current.change_seq > ?"+
			" ORDER BY current.change_seq ASC LIMIT ?",
		append(trajectoryScopeParams(), sessionID, subjectID, effectiveSince, limit)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []detailRow
	for rows.Next() {
		var row detailRow
		if scanErr := rows.Scan(&row.ingestSeq, &row.traceID, &row.spanID, &row.recordRevision,
			&row.lifecycle, &row.observedTimeUnixNano, &row.rawSizeBytes); scanErr != nil {
			return nil, scanErr
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// queryDetailRaw 查详情行含载荷。
func queryDetailRaw(connection *sql.DB, sessionID, subjectID string, effectiveSince, lastFetchRevision int64) ([]detailRow, error) {
	rows, err := connection.Query(
		"WITH "+eligibleTracesCTE+
			" SELECT current.change_seq AS ingest_seq, current.trace_id AS trace_id, current.span_id AS span_id,"+
			" current.record_revision AS record_revision, current.lifecycle AS lifecycle,"+
			" current.observed_time_unix_nano AS observed_time_unix_nano, current.raw_size_bytes AS raw_size_bytes,"+
			" "+currentRawJSONExpr+" AS raw_json"+
			" FROM trajectory_current_records AS current "+currentArchiveJoin+
			" INNER JOIN eligible_traces ON eligible_traces.trace_id = current.trace_id"+
			" WHERE current.session_id = ? AND current.execution_subject_id = ?"+
			" AND current.change_seq > ? AND current.change_seq <= ?"+
			" ORDER BY current.change_seq ASC",
		append(trajectoryScopeParams(), sessionID, subjectID, effectiveSince, lastFetchRevision)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []detailRow
	for rows.Next() {
		var row detailRow
		if scanErr := rows.Scan(&row.ingestSeq, &row.traceID, &row.spanID, &row.recordRevision,
			&row.lifecycle, &row.observedTimeUnixNano, &row.rawSizeBytes, &row.rawJSON); scanErr != nil {
			return nil, scanErr
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// detailRecord 组装一条详情记录。Python: :3096-3118 _detail_record_from_row。
func detailRecord(row detailRow) map[string]any {
	rawJSON := decodePayload(row.rawJSON)
	otlp := StrictOtlpPayloadOrNil(rawJSON)
	references := recordSequenceReferences(otlp)
	record := map[string]any{
		"ingest_seq":               row.ingestSeq,
		"change_seq":               row.ingestSeq,
		"record_id":                row.traceID + ":" + row.spanID,
		"trace_id":                 row.traceID,
		"span_id":                  row.spanID,
		"record_revision":          row.recordRevision,
		"lifecycle":                row.lifecycle,
		"operation":                "upsert",
		"observed_time_unix_nano":  strconvFormatInt(row.observedTimeUnixNano),
		"raw_size_bytes":           row.rawSizeBytes,
		"otlp":                     otlp,
		"raw_valid":                otlp != nil,
	}
	if len(references) > 0 {
		record["sequences"] = references
	}
	return record
}

// omittedDetailRecord 描述超出投影预算而未加载的记录。
// Python: :3120-3137 _omitted_detail_record_from_row。
func omittedDetailRecord(row detailRow) map[string]any {
	return map[string]any{
		"ingest_seq":              row.ingestSeq,
		"change_seq":              row.ingestSeq,
		"record_id":               row.traceID + ":" + row.spanID,
		"trace_id":                row.traceID,
		"span_id":                 row.spanID,
		"record_revision":         row.recordRevision,
		"lifecycle":               row.lifecycle,
		"operation":               "upsert",
		"observed_time_unix_nano": strconvFormatInt(row.observedTimeUnixNano),
		"raw_size_bytes":          row.rawSizeBytes,
		"otlp":                    nil,
		"raw_valid":               nil,
		"projection_omitted":      "record_too_large",
	}
}

// ResolveSessions 把链解析为其元素与读者缺失的内容。
// 遍历是对每条请求链的一次递归查询，边走边去重：一段会话的多个 span 共享
// 前缀，因此无论多少条请求它，前缀只走一次。Python: :2180-2255。
func (r *AsyncTrajectoryReader) ResolveSequences(sessionID string, seqHashes []string, sinceRevision int64) (map[string]any, error) {
	seen := map[string]bool{}
	var wanted []string
	for _, hash := range seqHashes {
		if hash != "" && !seen[hash] {
			seen[hash] = true
			wanted = append(wanted, hash)
		}
	}
	if len(wanted) == 0 {
		return map[string]any{"sequences": map[string]any{}, "blobs": map[string]any{}}, nil
	}
	connection, err := r.connect(sessionID)
	if err != nil {
		return nil, err
	}
	if connection == nil {
		return nil, nil
	}
	defer func() { _ = connection.Close() }()
	nodes, err := fetchSequenceNodes(connection, wanted)
	if err != nil {
		return nil, err
	}
	sequences := map[string][]string{}
	var needed []string
	for _, head := range wanted {
		elements := chainElements(head, nodes)
		if len(elements) > 0 {
			sequences[head] = elements
			needed = append(needed, elements...)
		}
	}
	blobSeen := map[string]bool{}
	var distinct []string
	for _, element := range needed {
		if !blobSeen[element] {
			blobSeen[element] = true
			distinct = append(distinct, element)
		}
	}
	blobs, err := fetchBlobTexts(connection, distinct, sinceRevision)
	if err != nil {
		return nil, err
	}
	return map[string]any{"sequences": sequences, "blobs": blobs}, nil
}

// GetStreamFrames 按提交序读一个会话流帧的一页。
// 这是落后读者追赶的方式。帧是增量的，读者从其持有的最后一帧恢复并向前回放，
// 而不是等答案写完。帧经与记录相同的 trace 资格过滤：帧属于一个 span，读者
// 不可见的 span 不得经此路径泄漏其内容。会话自身无需过滤——它选择文件，文件
// 里每帧都是它自己的。Python: store.py:2257-2376。
func (r *AsyncTrajectoryReader) GetStreamFrames(sessionID string, sinceFrameSeq int64, limit int) (map[string]any, error) {
	connection, err := r.connect(sessionID)
	if err != nil {
		return nil, err
	}
	if connection == nil {
		return nil, nil
	}
	defer func() { _ = connection.Close() }()
	var firstFrameSeq, currentFrameSeq sql.NullInt64
	scopeArgs := trajectoryScopeParams()
	err = connection.QueryRow(
		"WITH "+eligibleTracesCTE+
			" SELECT (SELECT frames.frame_seq FROM trajectory_stream_frames AS frames"+
			" WHERE "+eligibleFramePredicate+" ORDER BY frames.frame_seq ASC LIMIT 1) AS first_frame_seq,"+
			" (SELECT frames.frame_seq FROM trajectory_stream_frames AS frames"+
			" WHERE "+eligibleFramePredicate+" ORDER BY frames.frame_seq DESC LIMIT 1) AS current_frame_seq",
		scopeArgs...,
	).Scan(&firstFrameSeq, &currentFrameSeq)
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	if !currentFrameSeq.Valid {
		return map[string]any{
			"frame_seq": 0, "reset": false, "frames": []any{},
			"has_more": false, "next_since_frame_seq": sinceFrameSeq,
		}, nil
	}
	first := firstFrameSeq.Int64
	current := currentFrameSeq.Int64
	// 超前于库意味着库已重建；落后于首帧意味着读者想要的下一帧已不在——被
	// retention 退役，或被产出它的 span 的终态记录释放。无论哪种，读者都得
	// 从头开始而不是恢复进一个它看不见的缺口。从头只花掉那些自身记录现已
	// 陈述更多的 span 的帧。
	reset := sinceFrameSeq > current || (sinceFrameSeq > 0 && sinceFrameSeq < first-1)
	effectiveSince := sinceFrameSeq
	if reset {
		effectiveSince = 0
	}
	rows, err := connection.Query(
		"WITH "+eligibleTracesCTE+
			" SELECT frames.frame_seq AS frame_seq, spans.trace_id AS trace_id, spans.span_id AS span_id,"+
			" spans.execution_subject_id AS execution_subject_id, frames.sequence AS sequence,"+
			" frames.kind AS kind, frames.text AS text, frames.tool_call_id AS tool_call_id,"+
			" frames.tool_name AS tool_name, frames.arguments_delta AS arguments_delta,"+
			" frames.timestamp_unix_nano AS timestamp_unix_nano"+
			" FROM trajectory_stream_frames AS frames"+
			" INNER JOIN trajectory_frame_spans AS spans ON spans.span_ref = frames.span_ref"+
			" WHERE frames.frame_seq > ? AND "+eligibleFramePredicate+
			" ORDER BY frames.frame_seq ASC LIMIT ?",
		append(trajectoryScopeParams(), effectiveSince, limit+1)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var frameList []map[string]any
	var lastSeq int64
	for rows.Next() {
		var frameSeq int64
		var traceID, spanID, subjectID string
		var sequence int64
		var kindCode int64
		var timestamp int64
		var text, toolCallID, toolName, argumentsDelta sql.NullString
		if scanErr := rows.Scan(&frameSeq, &traceID, &spanID, &subjectID, &sequence, &kindCode,
			&text, &toolCallID, &toolName, &argumentsDelta, &timestamp); scanErr != nil {
			return nil, scanErr
		}
		frame := map[string]any{
			"frame_seq":           frameSeq,
			"trace_id":            traceID,
			"span_id":             spanID,
			"subject_id":          subjectID,
			"sequence":            sequence,
			"kind":                frameKindNames[int(kindCode)],
			"timestamp_unix_nano": timestamp,
		}
		// 文本字段原样透传：帧文本是答案的增量，其空格是内容而非格式。
		for column, value := range map[string]sql.NullString{
			"text": text, "tool_call_id": toolCallID, "tool_name": toolName, "arguments_delta": argumentsDelta,
		} {
			if value.Valid {
				frame[column] = value.String
			}
		}
		frameList = append(frameList, frame)
		lastSeq = frameSeq
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	hasMore := false
	if len(frameList) > limit {
		hasMore = true
		frameList = frameList[:limit]
	}
	nextSince := effectiveSince
	if len(frameList) > 0 {
		nextSince = lastSeq
		if int64(len(frameList)) > 0 && hasMore {
			// 截断后 lastSeq 可能超出 limit；重算到第 limit 条的 frame_seq 由
			// 上面的顺序遍历保证（frameList 已按 frame_seq 升序）。
			nextSince = frameList[len(frameList)-1]["frame_seq"].(int64)
		}
	}
	return map[string]any{
		"frame_seq":            current,
		"reset":                reset,
		"frames":               frameList,
		"has_more":             hasMore,
		"next_since_frame_seq": nextSince,
	}, nil
}

// GetRawRecord 身份属于该会话时返回精确原始字节。Python: :2378-2400。
func (r *AsyncTrajectoryReader) GetRawRecord(sessionID, traceID, spanID string) ([]byte, error) {
	connection, err := r.connect(sessionID)
	if err != nil {
		return nil, err
	}
	if connection == nil {
		return nil, nil
	}
	defer func() { _ = connection.Close() }()
	var rawJSON []byte
	err = connection.QueryRow(
		"WITH "+eligibleTracesCTE+
			" SELECT records.raw_json FROM otlp_span_records AS records"+
			" INNER JOIN eligible_traces ON eligible_traces.trace_id = records.trace_id"+
			" WHERE records.session_id = ? AND records.trace_id = ? AND records.span_id = ?",
		append(trajectoryScopeParams(), sessionID, traceID, spanID)...,
	).Scan(&rawJSON)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodePayload(rawJSON), nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// readStoreEpoch 读库 epoch；无表/无行即 absent。Python: :2440-2462。
func readStoreEpoch(connection *sql.DB) (string, error) {
	var name string
	err := connection.QueryRow(
		"SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'trajectory_store_state'").Scan(&name)
	if err == sql.ErrNoRows {
		return absentStoreEpoch, nil
	}
	if err != nil {
		return "", err
	}
	var storeEpoch string
	err = connection.QueryRow(
		"SELECT store_epoch FROM trajectory_store_state WHERE singleton = 1").Scan(&storeEpoch)
	if err == sql.ErrNoRows {
		return absentStoreEpoch, nil
	}
	if err != nil {
		return "", err
	}
	if storeEpoch == "" {
		return absentStoreEpoch, nil
	}
	return storeEpoch, nil
}

// sessionRevisionWatermark 会话的当前最大 change_seq（限定合格 trace）。
// Python: :2864-2883。
func sessionRevisionWatermark(connection *sql.DB, sessionID string) (int64, error) {
	var revision int64
	err := connection.QueryRow(
		"WITH "+eligibleTracesCTE+
			" SELECT COALESCE(MAX(records.change_seq), 0) AS revision_ingest_seq"+
			" FROM trajectory_current_records AS records"+
			" INNER JOIN eligible_traces ON eligible_traces.trace_id = records.trace_id"+
			" WHERE records.session_id = ?",
		append(trajectoryScopeParams(), sessionID)...,
	).Scan(&revision)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return revision, err
}

// checkpointRowsResult checkpoint 行（状态已解析）。
type checkpointRowData struct {
	subjectID         string
	boundaryTurnID    *string
	boundaryChangeSeq int64
	updatedAt         int64
	state             map[string]any
}

// readCheckpointRows 读一个会话的 retention checkpoint，状态已解析。
// Python: :2503-2520。
func readCheckpointRows(connection *sql.DB, sessionID string) ([]checkpointRowData, error) {
	rows, err := connection.Query(
		"SELECT subject_id, boundary_turn_id, boundary_change_seq, state_json, updated_at"+
			" FROM trajectory_retention_checkpoints WHERE session_id = ? ORDER BY subject_id ASC",
		checkpointSessionKey(sessionID))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []checkpointRowData
	for rows.Next() {
		var data checkpointRowData
		var boundary sql.NullString
		var stateJSON string
		if scanErr := rows.Scan(&data.subjectID, &boundary, &data.boundaryChangeSeq, &stateJSON, &data.updatedAt); scanErr != nil {
			return nil, scanErr
		}
		if boundary.Valid {
			data.boundaryTurnID = &boundary.String
		}
		if err := json.Unmarshal([]byte(stateJSON), &data.state); err != nil {
			logger.Error(readerLogComponent).Err(err).Str("subject_id", data.subjectID).
				Msg("[trajectory] failed to parse checkpoint state")
			return nil, err
		}
		out = append(out, data)
	}
	return out, rows.Err()
}

// checkpointResponse 把一行 checkpoint 整形为 wire/归档行形状。
// Python: :2521-2530。
func checkpointResponse(row checkpointRowData) map[string]any {
	var boundary any
	if row.boundaryTurnID != nil {
		boundary = *row.boundaryTurnID
	}
	return map[string]any{
		"subject_id":          row.subjectID,
		"boundary_turn_id":    boundary,
		"boundary_change_seq": strconvFormatInt(row.boundaryChangeSeq),
		"state":               row.state,
	}
}

// fetchSequenceNodes 取给定链头可达的每个链节点。每 chunk 一次递归查询，边走
// 边去重。丢祖先的链只贡献更少的节点。Python: :2464-2501。
func fetchSequenceNodes(connection *sql.DB, heads []string) (map[string]*sequenceNodeRef, error) {
	nodes := map[string]*sequenceNodeRef{}
	for start := 0; start < len(heads); start += sequenceFetchChunk {
		end := start + sequenceFetchChunk
		if end > len(heads) {
			end = len(heads)
		}
		chunk := heads[start:end]
		marks := strings.Repeat("?,", len(chunk))
		marks = marks[:len(marks)-1]
		args := make([]any, 0, len(chunk))
		for _, head := range chunk {
			args = append(args, head)
		}
		query := strings.Replace(reachableNodesSQL, "IN (?)", "IN ("+marks+")", 1)
		rows, err := connection.Query(query, args...)
		if err != nil {
			logger.Error(readerLogComponent).Err(err).Msg("[trajectory] failed to fetch sequence nodes")
			return nil, err
		}
		for rows.Next() {
			var seqHash, blobHash string
			var prevHash any
			var depth int64
			if scanErr := rows.Scan(&seqHash, &prevHash, &blobHash, &depth); scanErr != nil {
				_ = rows.Close()
				return nil, scanErr
			}
			ref := &sequenceNodeRef{blobHash: blobHash, depth: depth}
			if prev, isStr := prevHash.(string); isStr {
				ref.prevHash = &prev
			}
			nodes[seqHash] = ref
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}
	return nodes, nil
}

// sequenceNodeRef 链节点引用。
type sequenceNodeRef struct {
	prevHash *string
	blobHash string
	depth    int64
}

// chainElements 从已取节点返回一条链的元素哈希，根在前。
// 内存遍历每元素一次字典查找；丢祖先的链提前停止而非循环。
// Python: :2477-2491 _chain_elements。
func chainElements(head string, nodes map[string]*sequenceNodeRef) []string {
	var elements []string
	cursor := head
	for cursor != "" {
		node, ok := nodes[cursor]
		if !ok {
			break
		}
		elements = append(elements, node.blobHash)
		if node.prevHash == nil {
			break
		}
		cursor = *node.prevHash
	}
	for i, j := 0, len(elements)-1; i < j; i, j = i+1, j-1 {
		elements[i], elements[j] = elements[j], elements[i]
	}
	return elements
}

// fetchBlobTexts 按哈希取元素内容，分批以适配变量上限。
// Python: :2532-2560。
func fetchBlobTexts(connection *sql.DB, blobHashes []string, sinceRevision int64) (map[string]string, error) {
	blobs := map[string]string{}
	for start := 0; start < len(blobHashes); start += sequenceFetchChunk {
		end := start + sequenceFetchChunk
		if end > len(blobHashes) {
			end = len(blobHashes)
		}
		chunk := blobHashes[start:end]
		marks := strings.Repeat("?,", len(chunk))
		marks = marks[:len(marks)-1]
		args := make([]any, 0, len(chunk)+1)
		for _, hash := range chunk {
			args = append(args, hash)
		}
		args = append(args, max64(0, sinceRevision))
		rows, err := connection.Query(
			"SELECT blob_hash, content, first_change_seq FROM trajectory_blobs"+
				" WHERE blob_hash IN ("+marks+") AND first_change_seq > ?", args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var hash string
			var content []byte
			if scanErr := rows.Scan(&hash, &content, new(int64)); scanErr != nil {
				_ = rows.Close()
				return nil, scanErr
			}
			blobs[hash] = string(decodePayload(content))
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}
	return blobs, nil
}

// requestUsageFact 从原始载荷提取用量事实。
func requestUsageFact(rawJSON []byte, traceID string, startTimeUnixNano int64) *usageFact {
	payload, err := StrictOtlpPayload(rawJSON)
	if err != nil {
		return nil
	}
	return requestUsageFactFromPayload(payload, traceID, startTimeUnixNano)
}

// cumulativeRequestUsage 按请求序累计每主体的用量。
// Python: _cumulative_request_usage :3023-3059。
func cumulativeRequestUsage(facts map[string]usageFact, retired map[string]map[string]int64) []map[string]any {
	cumulativeBySubject := map[string]map[string]int64{}
	for subjectID, usage := range retired {
		cumulative := map[string]int64{}
		for key, value := range usage {
			cumulative[key] = value
		}
		cumulativeBySubject[subjectID] = cumulative
	}
	ordered := make([]usageFact, 0, len(facts))
	for _, fact := range facts {
		ordered = append(ordered, fact)
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].SubjectID != ordered[j].SubjectID {
			return ordered[i].SubjectID < ordered[j].SubjectID
		}
		if ordered[i].StartTimeUnixNano != ordered[j].StartTimeUnixNano {
			return ordered[i].StartTimeUnixNano < ordered[j].StartTimeUnixNano
		}
		if ordered[i].TraceID != ordered[j].TraceID {
			return ordered[i].TraceID < ordered[j].TraceID
		}
		return ordered[i].InferenceID < ordered[j].InferenceID
	})
	result := make([]map[string]any, 0, len(ordered))
	for _, fact := range ordered {
		cumulative, ok := cumulativeBySubject[fact.SubjectID]
		if !ok {
			cumulative = map[string]int64{}
			cumulativeBySubject[fact.SubjectID] = cumulative
		}
		for key, value := range fact.Usage {
			cumulative[key] += value
		}
		cumulativeCopy := map[string]any{}
		for key, value := range cumulative {
			cumulativeCopy[key] = value
		}
		usageCopy := map[string]any{}
		for key, value := range fact.Usage {
			usageCopy[key] = value
		}
		result = append(result, map[string]any{
			"trace_id":            fact.TraceID,
			"inference_id":        fact.InferenceID,
			"subject_id":          fact.SubjectID,
			"start_time_unix_nano": strconvFormatInt(fact.StartTimeUnixNano),
			"usage":               usageCopy,
			"cumulative_usage":    cumulativeCopy,
		})
	}
	return result
}

// recordSequenceReferences 返回一条记录引用的链，按属性键。
// 读者把这些哈希与其已持有的比较：哈希相等即属性未变，无需再取、解析或投影。
// Python: :3061-3094。
func recordSequenceReferences(otlp map[string]any) map[string][2]any {
	references := map[string][2]any{}
	if otlp == nil {
		return references
	}
	resources, _ := otlp["resourceSpans"].([]any)
	for _, resourceSpan := range resources {
		resourceMap, ok := resourceSpan.(map[string]any)
		if !ok {
			continue
		}
		scopeSpans, _ := resourceMap["scopeSpans"].([]any)
		for _, scopeSpan := range scopeSpans {
			scopeMap, ok := scopeSpan.(map[string]any)
			if !ok {
				continue
			}
			spans, _ := scopeMap["spans"].([]any)
			for _, span := range spans {
				spanMap, ok := span.(map[string]any)
				if !ok {
					continue
				}
				attributes, _ := spanMap["attributes"].([]any)
				for _, attribute := range attributes {
					attributeMap, ok := attribute.(map[string]any)
					if !ok {
						continue
					}
					value, ok := attributeMap["value"].(map[string]any)
					if !ok {
						continue
					}
					stated, _ := value["stringValue"].(string)
					seqHash, depth, parsed := parseSequenceReferenceText(stated)
					if !parsed {
						continue
					}
					key, _ := attributeMap["key"].(string)
					references[key] = [2]any{seqHash, depth}
				}
			}
		}
	}
	return references
}

// referenceHeads 按属性序返回引用命名的链头。Python: :3141-3148。
func referenceHeads(references map[string][2]any) []string {
	var heads []string
	for _, reference := range references {
		if hash, ok := reference[0].(string); ok && hash != "" {
			heads = append(heads, hash)
		}
	}
	return heads
}

// StrictOtlpPayloadOrNil 解析失败即 nil。
func StrictOtlpPayloadOrNil(rawJSON []byte) map[string]any {
	payload, err := StrictOtlpPayload(rawJSON)
	if err != nil {
		return nil
	}
	return payload
}

// archiveContentLines 定义一条记录即将引用且尚无行陈述的内容。
// 每条链只走回到第一个已发出的节点，然后根先于子陈述：一条 sequence 行跟随
// 其元素的 blob 行与其父的 sequence 行，读者读到每个哈希时即能解析。库不再
// 持有的节点或元素被跳过；需要它的引用保持未解析，与存活读者所见一致。
// Python: :3188-3247。
func archiveContentLines(heads []string, nodes map[string]*sequenceNodeRef, blobs map[string]string, emittedSequences, emittedBlobs map[string]bool) []map[string]any {
	var lines []map[string]any
	for _, head := range heads {
		var path []string
		cursor := head
		for cursor != "" && !emittedSequences[cursor] {
			node, ok := nodes[cursor]
			if !ok {
				break
			}
			path = append(path, cursor)
			if node.prevHash == nil {
				break
			}
			cursor = *node.prevHash
		}
		for i := len(path) - 1; i >= 0; i-- {
			seqHash := path[i]
			node := nodes[seqHash]
			if !emittedBlobs[node.blobHash] {
				if text, ok := blobs[node.blobHash]; ok {
					emittedBlobs[node.blobHash] = true
					lines = append(lines, map[string]any{"type": "blob", "hash": node.blobHash, "text": text})
				}
			}
			emittedSequences[seqHash] = true
			var prev any
			if node.prevHash != nil {
				prev = *node.prevHash
			}
			lines = append(lines, map[string]any{
				"type": "sequence", "hash": seqHash, "prev": prev,
				"blob": node.blobHash, "depth": node.depth,
			})
		}
	}
	return lines
}

// archiveRecordLine 构造一条无损、版本无关的归档记录行。
// 载荷只携带一次，即已存字节：可解码为 UTF-8 文本，否则 base64。读者自行
// 解析，因此行不再以解析后的 OTLP 第二次重述它。Python: :3249-3296。
func archiveRecordLine(row archiveRow, rawJSON []byte, otlp map[string]any, references map[string][2]any) map[string]any {
	line := map[string]any{
		"type":                     "record",
		"record_id":                row.traceID + ":" + row.spanID,
		"trace_id":                 row.traceID,
		"span_id":                  row.spanID,
		"subject_id":               row.executionSubjectID,
		"record_revision":          row.recordRevision,
		"lifecycle":                row.lifecycle,
		"operation":                "upsert",
		"change_seq":               strconvFormatInt(row.changeSeq),
		"start_time_unix_nano":     strconvFormatInt(row.startTimeUnixNano),
		"observed_time_unix_nano":  strconvFormatInt(row.observedTimeUnixNano),
		"end_time_unix_nano":       strconvFormatInt(row.endTimeUnixNano),
		"schema_version":           row.schemaVersion,
		"source":                   row.source,
		"created_at":               row.createdAt,
		"update_kind":              row.updateKind,
		"raw_sha256":               row.rawSha256,
		"raw_size_bytes":           row.rawSizeBytes,
		"raw_valid":                otlp != nil,
	}
	if text := string(rawJSON); isUTF8(rawJSON) {
		line["raw_json"] = text
	} else {
		line["raw_json_base64"] = base64.StdEncoding.EncodeToString(rawJSON)
	}
	for _, key := range []string{"parent_span_id", "session_id", "request_id", "run_id", "agent_mode"} {
		var value *string
		switch key {
		case "parent_span_id":
			value = row.parentSpanID
		case "session_id":
			value = row.sessionID
		case "request_id":
			value = row.requestID
		case "run_id":
			value = row.runID
		case "agent_mode":
			value = row.agentMode
		}
		if value != nil {
			line[key] = *value
		}
	}
	if len(references) > 0 {
		line["sequences"] = references
	}
	return line
}

// isUTF8 字节是否合法 UTF-8。
func isUTF8(data []byte) bool {
	// UTF-8 校验经合法解码实现。
	for _, b := range string(data) {
		_ = b
	}
	return utf8Valid(data)
}

// utf8Valid 逐字节 UTF-8 校验。
func utf8Valid(data []byte) bool {
	i := 0
	for i < len(data) {
		b := data[i]
		switch {
		case b < 0x80:
			i++
		case b&0xE0 == 0xC0:
			if i+1 >= len(data) || data[i+1]&0xC0 != 0x80 {
				return false
			}
			i += 2
		case b&0xF0 == 0xE0:
			if i+2 >= len(data) || data[i+1]&0xC0 != 0x80 || data[i+2]&0xC0 != 0x80 {
				return false
			}
			i += 3
		case b&0xF8 == 0xF0:
			if i+3 >= len(data) || data[i+1]&0xC0 != 0x80 || data[i+2]&0xC0 != 0x80 || data[i+3]&0xC0 != 0x80 {
				return false
			}
			i += 4
		default:
			return false
		}
	}
	return true
}

// max64 较大 int64。
func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// 供归档遍历的批量常量。Python: _ARCHIVE_RECORD_BATCH :348。
const archiveRecordBatch = 500

// eligibleFramePredicate 帧对合格 trace 的存在性测试（须与 eligibleTracesCTE
// 同语句）。Python: _ELIGIBLE_FRAME_PREDICATE :70-79。
const eligibleFramePredicate = `
EXISTS (
    SELECT 1
    FROM trajectory_frame_spans AS eligible_spans
    INNER JOIN eligible_traces
        ON eligible_traces.trace_id = eligible_spans.trace_id
    WHERE eligible_spans.span_ref = frames.span_ref
)`

// eligibleTracesCTE 合格 trace 公共表表达式。Python: _ELIGIBLE_TRACES_CTE :35-68。
var eligibleTracesCTE = buildEligibleTracesCTE()

// buildEligibleTracesCTE 以模式闭集构造 CTE。
func buildEligibleTracesCTE() string {
	modes := trajectoryModeValues
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(modes)), ",")
	return fmt.Sprintf(`eligible_traces AS (
    SELECT trace_id
    FROM trajectory_current_records
    GROUP BY trace_id
    HAVING SUM(
        CASE
            WHEN agent_mode IS NOT NULL
             AND TRIM(agent_mode) <> ''
             AND LOWER(TRIM(agent_mode)) IN (%s)
            THEN 1 ELSE 0
        END
    ) > 0
       AND SUM(
        CASE
            WHEN agent_mode IS NOT NULL
             AND TRIM(agent_mode) <> ''
             AND LOWER(TRIM(agent_mode)) NOT IN (%s)
            THEN 1 ELSE 0
        END
    ) = 0
)`, placeholders, placeholders)
}

// trajectoryScopeParams 模式闭集 ×2 的绑定参数（CTE 两个占位组）。
func trajectoryScopeParams() []any {
	args := make([]any, 0, len(trajectoryModeValues)*2)
	for _, mode := range trajectoryModeValues {
		args = append(args, mode)
	}
	for _, mode := range trajectoryModeValues {
		args = append(args, mode)
	}
	return args
}

// _ 保留 bufio 引用（行流写侧由 host 使用）。
var _ = bufio.NewReader
var _ = config.LoadTrajectoryStoreSettings
var _ = list.New
