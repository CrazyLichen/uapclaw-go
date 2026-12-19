// Package trajectory 回答 trajectory.* 读请求，直查本机轨迹存储。
// Python: jiuwenswarm/server/trajectory/host.py 全量（TrajectoryQueryError/
// TrajectoryHost/_HeldBlob/_required_int/_bounded_int/_write_archive_zip）。
package trajectory

import (
	"archive/zip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/uapclaw/uapclaw-go/internal/common/config"
	hookscfg "github.com/uapclaw/uapclaw-go/internal/common/hooks"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/swarm/observability/store"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

const logComponent = logger.ComponentChannel

// ──────────────────────────── 常量 ────────────────────────────

// TrajectoryArchiveEntryName 归档 zip 的唯一条目名。Python: host.py:32。
const TrajectoryArchiveEntryName = "trajectory.jsonl"

// host 常量（Python: host.py:33-42）。
const (
	chunkBytes           = 2 * 1024 * 1024
	archiveSpoolMaxBytes = 16 * 1024 * 1024
	archiveWriteChunk    = 1024 * 1024
	maxHeldBlobs         = 32
	maxSQLiteInteger     = int64(^uint64(0) >> 1)
	maxFramePage         = 2000
	maxSequenceRequest   = 200
)

// 身份哈希形态（Python: :40-42）。
var (
	traceIDPattern      = regexp.MustCompile(`^[0-9a-f]{32}$`)
	spanIDPattern       = regexp.MustCompile(`^[0-9a-f]{16}$`)
	sequenceHashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// jsonMethods JSON 查询方法闭集。Python: _JSON_METHODS :44-55。
var jsonMethods = map[schema.ReqMethod]bool{
	schema.ReqMethodTrajectorySubjectsList:    true,
	schema.ReqMethodTrajectoryStreamFramesGet: true,
	schema.ReqMethodTrajectorySequencesGet:    true,
	schema.ReqMethodTrajectoryCheckpointsGet:  true,
	schema.ReqMethodTrajectoryUsageGet:        true,
	schema.ReqMethodTrajectorySubjectGet:      true,
	schema.ReqMethodTrajectoryRawGet:          true,
	schema.ReqMethodTrajectoryArchiveOpen:     true,
}

// ──────────────────────────── 结构体 ────────────────────────────

// TrajectoryQueryError 轨迹查询错误（message+code+status）。
// Python: host.py:58-66。
type TrajectoryQueryError struct {
	Message string
	Code    string
	Status  int
}

// Error 实现 error。
func (e *TrajectoryQueryError) Error() string { return e.Message }

// newQueryError 构造。
func newQueryError(message, code string, status int) *TrajectoryQueryError {
	return &TrajectoryQueryError{Message: message, Code: code, Status: status}
}

// HeldBlob 已导出待分块搬运的 blob。Python: host.py:68-88。
type HeldBlob struct {
	mu       sync.Mutex
	reader   *os.File
	size     int64
	inMemory []byte
}

// Read 从偏移读一段。Python: :80-85。
func (b *HeldBlob) Read(offset int64, count int64) ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.inMemory != nil {
		if offset >= int64(len(b.inMemory)) {
			return nil, nil
		}
		end := offset + count
		if end > int64(len(b.inMemory)) {
			end = int64(len(b.inMemory))
		}
		return b.inMemory[offset:end], nil
	}
	buf := make([]byte, count)
	n, err := b.reader.ReadAt(buf, offset)
	if err != nil && err != io.EOF {
		return nil, err
	}
	return buf[:n], nil
}

// Close 关闭底层文件。Python: :86-88。
func (b *HeldBlob) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.reader != nil {
		_ = b.reader.Close()
		b.reader = nil
	}
}

// TrajectoryHost 回答 trajectory.* 读请求。Python: host.py:91-113。
type TrajectoryHost struct {
	mu                 sync.Mutex
	pinnedSettings     *config.TrajectoryStoreSettings
	readerOverride     *store.AsyncTrajectoryReader
	reader             *store.AsyncTrajectoryReader
	readerDatabasePath string
	blobs              map[string]*HeldBlob
	blobOrder          []string
}

// NewTrajectoryHost 构造；settings 为 nil 时每次调用读活设置。
func NewTrajectoryHost(settings *config.TrajectoryStoreSettings, reader *store.AsyncTrajectoryReader) *TrajectoryHost {
	return &TrajectoryHost{
		pinnedSettings: settings,
		readerOverride: reader,
		blobs:          map[string]*HeldBlob{},
	}
}

// Settings 返回钉住的快照或活设置。
// Python :114-121 settings —— 每次 load_trajectory_store_settings() 读活配置；
// Go 经全局配置 scope 读 yaml 语义的等价物（hooks.GetGlobalConfigForScope）。
func (h *TrajectoryHost) Settings() config.TrajectoryStoreSettings {
	if h.pinnedSettings != nil {
		return *h.pinnedSettings
	}
	cfgData := map[string]any{}
	if global := hookscfg.GetGlobalConfigForScope(); global != nil {
		if data, err := global.Load(); err == nil {
			cfgData = data
		}
	}
	return config.LoadTrajectoryStoreSettings(cfgData)
}

// ReaderFor 返回绑定 settings.database_path 的读者。Python: :122-134。
func (h *TrajectoryHost) ReaderFor(settings config.TrajectoryStoreSettings) *store.AsyncTrajectoryReader {
	if h.readerOverride != nil {
		return h.readerOverride
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.reader == nil || h.readerDatabasePath != settings.DatabasePath {
		h.reader = store.NewAsyncTrajectoryReader(settings.DatabasePath, true)
		h.readerDatabasePath = settings.DatabasePath
	}
	return h.reader
}

// Call 运行一次轨迹读并返回 (ok, payload)。user_id 为兼容 Gateway fetch 签名
// 接受：store 在本机且不按该 id 分区。Python: :136-168 call。
func (h *TrajectoryHost) Call(method schema.ReqMethod, params map[string]any) (bool, map[string]any) {
	payload, err := h.call(method, params)
	if err != nil {
		if queryErr, isQuery := err.(*TrajectoryQueryError); isQuery {
			return false, map[string]any{"error": queryErr.Message, "code": queryErr.Code, "status": queryErr.Status}
		}
		logger.Error(logComponent).Err(err).Str("method", string(method)).
			Msg("[trajectory] query failed")
		return false, map[string]any{"error": "trajectory query failed", "code": "TRAJECTORY_QUERY_FAILED", "status": 500}
	}
	return true, payload
}

// call 内部分发。Python: :141-164 分支体。
func (h *TrajectoryHost) call(method schema.ReqMethod, params map[string]any) (map[string]any, error) {
	switch method {
	case schema.ReqMethodTrajectoryBlobRead:
		return h.readBlob(params)
	case schema.ReqMethodTrajectoryBlobClose:
		return h.closeBlob(params)
	default:
		if !jsonMethods[method] {
			return nil, newQueryError(fmt.Sprintf("unsupported trajectory method: %s", method), "BAD_REQUEST", 400)
		}
		current := h.Settings()
		if !current.Enabled {
			return nil, newQueryError("trajectory UI is disabled", "TRAJECTORY_DISABLED", 503)
		}
		return h.query(method, params, current)
	}
}

// query JSON 查询分发。Python: :214-240 _query。
func (h *TrajectoryHost) query(method schema.ReqMethod, params map[string]any, settings config.TrajectoryStoreSettings) (map[string]any, error) {
	sessionID, _ := params["session_id"].(string)
	reader := h.ReaderFor(settings)
	switch method {
	case schema.ReqMethodTrajectorySubjectsList:
		return h.listSubjects(reader, sessionID, params)
	case schema.ReqMethodTrajectoryStreamFramesGet:
		return h.streamFrames(reader, sessionID, params)
	case schema.ReqMethodTrajectorySequencesGet:
		return h.sequences(reader, sessionID, params)
	case schema.ReqMethodTrajectoryCheckpointsGet:
		return h.checkpoints(reader, sessionID)
	case schema.ReqMethodTrajectoryUsageGet:
		return h.usage(reader, sessionID)
	case schema.ReqMethodTrajectorySubjectGet:
		return h.subject(reader, sessionID, params, settings)
	case schema.ReqMethodTrajectoryRawGet:
		return h.raw(reader, sessionID, params)
	case schema.ReqMethodTrajectoryArchiveOpen:
		return h.archive(reader, sessionID)
	default:
		return nil, newQueryError(fmt.Sprintf("unsupported trajectory method: %s", method), "BAD_REQUEST", 400)
	}
}

// listSubjects 主体列表。Python: :242-251。
func (h *TrajectoryHost) listSubjects(reader *store.AsyncTrajectoryReader, sessionID string, params map[string]any) (map[string]any, error) {
	afterRevision, err := requiredInt(params["after_revision"], "after_revision")
	if err != nil {
		return nil, err
	}
	items, storeEpoch, watermark, err := reader.ListSubjects(sessionID, afterRevision)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []map[string]any{}
	}
	return h.jsonBody(map[string]any{
		"schema_version": 1,
		"session_id":     sessionID,
		"items":          items,
		"watermark":      watermark,
		"store_epoch":    storeEpoch,
	})
}

// streamFrames 流帧页。Python: :253-264。
func (h *TrajectoryHost) streamFrames(reader *store.AsyncTrajectoryReader, sessionID string, params map[string]any) (map[string]any, error) {
	sinceFrameSeq, err := requiredInt(params["since_frame_seq"], "since_frame_seq")
	if err != nil {
		return nil, err
	}
	limit, err := boundedInt(params["limit"], "limit", 1, maxFramePage)
	if err != nil {
		return nil, err
	}
	result, err := reader.GetStreamFrames(sessionID, sinceFrameSeq, int(limit))
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, newQueryError("session not found", "NOT_FOUND", 404)
	}
	return h.jsonBody(mergeMaps(map[string]any{"schema_version": 1, "session_id": sessionID}, result))
}

// sequences 解析链。Python: :266-289。
func (h *TrajectoryHost) sequences(reader *store.AsyncTrajectoryReader, sessionID string, params map[string]any) (map[string]any, error) {
	rawHashes := params["hashes"]
	var requested []string
	switch value := rawHashes.(type) {
	case string:
		for _, item := range strings.Split(value, ",") {
			if item != "" {
				requested = append(requested, item)
			}
		}
	case []any:
		for _, item := range value {
			text := strings.TrimSpace(asString(item))
			if text != "" {
				requested = append(requested, text)
			}
		}
	}
	if len(requested) == 0 {
		return nil, newQueryError("at least one sequence hash is required", "BAD_REQUEST", 400)
	}
	if len(requested) > maxSequenceRequest {
		return nil, newQueryError(fmt.Sprintf("at most %d sequences per request", maxSequenceRequest), "BAD_REQUEST", 400)
	}
	for _, value := range requested {
		if !sequenceHashPattern.MatchString(value) {
			return nil, newQueryError("invalid sequence hash", "BAD_REQUEST", 400)
		}
	}
	sinceRevision, err := requiredInt(params["since_revision"], "since_revision")
	if err != nil {
		return nil, err
	}
	resolved, err := reader.ResolveSequences(sessionID, requested, max64(0, sinceRevision))
	if err != nil {
		return nil, err
	}
	if resolved == nil {
		return nil, newQueryError("session not found", "NOT_FOUND", 404)
	}
	return h.jsonBody(mergeMaps(map[string]any{"schema_version": 1, "session_id": sessionID}, resolved))
}

// checkpoints checkpoint 列表。Python: :291-301。
func (h *TrajectoryHost) checkpoints(reader *store.AsyncTrajectoryReader, sessionID string) (map[string]any, error) {
	result, err := reader.GetRetentionCheckpoints(sessionID)
	if err != nil {
		return nil, err
	}
	if result == nil {
		result = map[string]any{
			"store_epoch": "absent",
			"checkpoints": []any{},
			"sequences":   map[string]any{},
			"blobs":       map[string]any{},
		}
	}
	return h.jsonBody(mergeMaps(map[string]any{"schema_version": 1, "session_id": sessionID}, result))
}

// usage 会话累计用量。Python: :303-310。
func (h *TrajectoryHost) usage(reader *store.AsyncTrajectoryReader, sessionID string) (map[string]any, error) {
	items, storeEpoch, err := reader.GetSessionRequestUsage(sessionID)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []map[string]any{}
	}
	return h.jsonBody(map[string]any{
		"schema_version": 1,
		"session_id":     sessionID,
		"store_epoch":    storeEpoch,
		"scope":          "session",
		"items":          items,
	})
}

// subject 主体详情页（含其引用链的解析）。Python: :312-354。
func (h *TrajectoryHost) subject(reader *store.AsyncTrajectoryReader, sessionID string, params map[string]any, settings config.TrajectoryStoreSettings) (map[string]any, error) {
	subjectID := strings.TrimSpace(asString(params["subject_id"]))
	if subjectID == "" || len(subjectID) > 256 {
		return nil, newQueryError("invalid subject_id", "BAD_REQUEST", 400)
	}
	sinceRevision, err := requiredInt(params["since_revision"], "since_revision")
	if err != nil {
		return nil, err
	}
	limit, err := boundedInt(params["limit"], "limit", 1, 1000)
	if err != nil {
		return nil, err
	}
	result, err := reader.GetSubjectRecords(sessionID, subjectID, sinceRevision, int(limit), int64(settings.DetailMaxBytes))
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, newQueryError("subject not found", "NOT_FOUND", 404)
	}
	headHashSet := map[string]bool{}
	if records, ok := result["records"].([]map[string]any); ok {
		for _, record := range records {
			if refs, ok := record["sequences"].(map[string][2]any); ok {
				for _, reference := range refs {
					if hash, ok := reference[0].(string); ok && hash != "" {
						headHashSet[hash] = true
					}
				}
			}
		}
	}
	resolved := map[string]any{"sequences": map[string]any{}, "blobs": map[string]any{}}
	if len(headHashSet) > 0 {
		heads := make([]string, 0, len(headHashSet))
		for hash := range headHashSet {
			heads = append(heads, hash)
		}
		sortStrings(heads)
		found, err := reader.ResolveSequences(sessionID, heads, sinceRevision)
		if err != nil {
			return nil, err
		}
		if found != nil {
			resolved = found
		}
	}
	return h.jsonBody(mergeMaps(
		map[string]any{"schema_version": 1, "session_id": sessionID, "subject_id": subjectID},
		result, resolved))
}

// raw 原始记录字节。Python: :356-372。
func (h *TrajectoryHost) raw(reader *store.AsyncTrajectoryReader, sessionID string, params map[string]any) (map[string]any, error) {
	traceID := strings.ToLower(strings.TrimSpace(asString(params["trace_id"])))
	spanID := strings.ToLower(strings.TrimSpace(asString(params["span_id"])))
	if !traceIDPattern.MatchString(traceID) {
		return nil, newQueryError("invalid trace_id", "BAD_REQUEST", 400)
	}
	if !spanIDPattern.MatchString(spanID) {
		return nil, newQueryError("invalid span_id", "BAD_REQUEST", 400)
	}
	rawJSON, err := reader.GetRawRecord(sessionID, traceID, spanID)
	if err != nil {
		return nil, err
	}
	if rawJSON == nil {
		return nil, newQueryError("span not found", "NOT_FOUND", 404)
	}
	if int64(len(rawJSON)) > chunkBytes {
		return h.holdBytes(rawJSON, "application/json")
	}
	return map[string]any{"raw_b64": base64.StdEncoding.EncodeToString(rawJSON)}, nil
}

// archive 建立 zip 导出 blob。Python: :374-382。
func (h *TrajectoryHost) archive(reader *store.AsyncTrajectoryReader, sessionID string) (map[string]any, error) {
	tmp, err := os.CreateTemp("", "trajectory-export-*.zip")
	if err != nil {
		return nil, err
	}
	writer := zip.NewWriter(tmp)
	entry, err := writer.CreateHeader(&zip.FileHeader{
		Name:   TrajectoryArchiveEntryName,
		Method: zip.Deflate,
	})
	if err != nil {
		_ = tmp.Close()
		return nil, err
	}
	buffered := newChunkBuffer(archiveWriteChunk)
	writeErr := reader.IterSessionArchiveLines(sessionID, func(line map[string]any) bool {
		encoded, marshalErr := json.Marshal(line)
		if marshalErr != nil {
			return false
		}
		buffered.append(encoded)
		buffered.append([]byte("\n"))
		buffered.flushTo(entry)
		return true
	})
	if writeErr != nil {
		_ = buffered.flushTo(entry)
		_ = writer.Close()
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return nil, writeErr
	}
	buffered.flushAll(entry)
	if err := writer.Close(); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	size, err := tmp.Seek(0, io.SeekEnd)
	if err != nil {
		_ = tmp.Close()
		return nil, err
	}
	_, _ = tmp.Seek(0, io.SeekStart)
	return h.holdFile(tmp, size, "application/zip")
}

// jsonBody 大载荷转 hold。Python: :384-388。
func (h *TrajectoryHost) jsonBody(result map[string]any) (map[string]any, error) {
	encoded, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	if int64(len(encoded)) > chunkBytes {
		return h.holdBytes(encoded, "application/json")
	}
	return map[string]any{"result": result}, nil
}

// holdBytes 压入内存 blob。Python: :390-401 _hold。
func (h *TrajectoryHost) holdBytes(data []byte, contentType string) (map[string]any, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for len(h.blobs) >= maxHeldBlobs {
		oldest := h.blobOrder[0]
		h.blobOrder = h.blobOrder[1:]
		if blob, ok := h.blobs[oldest]; ok {
			blob.Close()
			delete(h.blobs, oldest)
		}
	}
	exportID := strings.ReplaceAll(uuid.New().String(), "-", "")
	blob := &HeldBlob{inMemory: data, size: int64(len(data))}
	h.blobs[exportID] = blob
	h.blobOrder = append(h.blobOrder, exportID)
	return map[string]any{
		"chunked":      true,
		"export_id":    exportID,
		"size":         blob.size,
		"content_type": contentType,
	}, nil
}

// holdFile 压入文件 blob。
func (h *TrajectoryHost) holdFile(file *os.File, size int64, contentType string) (map[string]any, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for len(h.blobs) >= maxHeldBlobs {
		oldest := h.blobOrder[0]
		h.blobOrder = h.blobOrder[1:]
		if blob, ok := h.blobs[oldest]; ok {
			blob.Close()
			delete(h.blobs, oldest)
		}
	}
	exportID := strings.ReplaceAll(uuid.New().String(), "-", "")
	blob := &HeldBlob{reader: file, size: size}
	h.blobs[exportID] = blob
	h.blobOrder = append(h.blobOrder, exportID)
	return map[string]any{
		"chunked":      true,
		"export_id":    exportID,
		"size":         size,
		"content_type": contentType,
	}, nil
}

// readBlob 分块读 blob。Python: :403-418。
func (h *TrajectoryHost) readBlob(params map[string]any) (map[string]any, error) {
	exportID := asString(params["export_id"])
	h.mu.Lock()
	blob := h.blobs[exportID]
	h.mu.Unlock()
	if blob == nil {
		return nil, newQueryError("trajectory export not found", "NOT_FOUND", 404)
	}
	offset, err := requiredInt(params["offset"], "offset")
	if err != nil {
		return nil, err
	}
	var chunk []byte
	if int64(offset) < blob.size {
		chunk, err = blob.Read(int64(offset), chunkBytes)
		if err != nil {
			return nil, err
		}
	}
	nextOffset := int64(offset) + int64(len(chunk))
	return map[string]any{
		"data":        base64.StdEncoding.EncodeToString(chunk),
		"next_offset": nextOffset,
		"done":        nextOffset >= blob.size,
	}, nil
}

// closeBlob 关闭 blob。Python: :420-426。
func (h *TrajectoryHost) closeBlob(params map[string]any) (map[string]any, error) {
	exportID := asString(params["export_id"])
	h.mu.Lock()
	blob := h.blobs[exportID]
	if blob != nil {
		delete(h.blobs, exportID)
		for i, id := range h.blobOrder {
			if id == exportID {
				h.blobOrder = append(h.blobOrder[:i], h.blobOrder[i+1:]...)
				break
			}
		}
	}
	h.mu.Unlock()
	if blob != nil {
		blob.Close()
	}
	return map[string]any{}, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// chunkBuffer 归档写入缓冲。
type chunkBuffer struct {
	limit   int
	pending []byte
}

// newChunkBuffer 构造。
func newChunkBuffer(limit int) *chunkBuffer {
	return &chunkBuffer{limit: limit}
}

// append 追加字节。
func (b *chunkBuffer) append(data []byte) {
	b.pending = append(b.pending, data...)
}

// flushTo 超 limit 即写。Python: _write_archive_zip 的分块语义。
func (b *chunkBuffer) flushTo(target io.Writer) bool {
	if int64(len(b.pending)) < int64(b.limit) {
		return true
	}
	if _, err := target.Write(b.pending); err != nil {
		logger.Error(logComponent).Err(err).Msg("[trajectory] failed to write archive chunk")
		b.pending = nil
		return false
	}
	b.pending = nil
	return true
}

// flushAll 写出全部剩余。
func (b *chunkBuffer) flushAll(target io.Writer) {
	if len(b.pending) == 0 {
		return
	}
	_, _ = target.Write(b.pending)
	b.pending = nil
}

// requiredInt 严格非负整数参数。Python: :428-448 _required_int。
func requiredInt(value any, name string) (int64, error) {
	if isBool(value) {
		return 0, newQueryError(name+" must be an integer", "BAD_REQUEST", 400)
	}
	var parsed int64
	switch v := value.(type) {
	case int:
		parsed = int64(v)
	case int64:
		parsed = v
	case float64:
		if v != float64(int64(v)) {
			return 0, newQueryError(name+" must be an integer", "BAD_REQUEST", 400)
		}
		parsed = int64(v)
	case string:
		neg := false
		body := strings.TrimSpace(v)
		if strings.HasPrefix(body, "-") {
			neg = true
			body = body[1:]
		}
		allDecimal := body != ""
		for _, r := range body {
			if r < '0' || r > '9' {
				allDecimal = false
				break
			}
		}
		if !allDecimal {
			return 0, newQueryError(name+" must be an integer", "BAD_REQUEST", 400)
		}
		for _, r := range body {
			parsed = parsed*10 + int64(r-'0')
			if parsed > maxSQLiteInteger {
				return 0, newQueryError(name+" is too large", "BAD_REQUEST", 400)
			}
		}
		if neg {
			parsed = -parsed
		}
	default:
		return 0, newQueryError(name+" must be an integer", "BAD_REQUEST", 400)
	}
	if parsed < 0 {
		return 0, newQueryError(name+" must be >= 0", "BAD_REQUEST", 400)
	}
	if parsed > maxSQLiteInteger {
		return 0, newQueryError(name+" is too large", "BAD_REQUEST", 400)
	}
	return parsed, nil
}

// boundedInt 闭区间整数参数。Python: :450-460 _bounded_int。
func boundedInt(value any, name string, low, high int64) (int64, error) {
	parsed, err := requiredInt(value, name)
	if err != nil {
		return 0, err
	}
	if parsed < low || parsed > high {
		return 0, newQueryError(fmt.Sprintf("%s must be between %d and %d", name, low, high), "BAD_REQUEST", 400)
	}
	return parsed, nil
}

// asString any → string。
func asString(value any) string {
	text, _ := value.(string)
	return text
}

// isBool any 是否布尔。
func isBool(value any) bool {
	_, ok := value.(bool)
	return ok
}

// sortStrings 升序排序。
func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

// mergeMaps 合并 map（后者覆盖前者）。
func mergeMaps(base map[string]any, overlays ...map[string]any) map[string]any {
	out := map[string]any{}
	for key, value := range base {
		out[key] = value
	}
	for _, overlay := range overlays {
		for key, value := range overlay {
			out[key] = value
		}
	}
	return out
}

// max64 较大 int64。
func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// _ 抑制未使用导入。
var (
	_ = errors.New
	_ = filepath.Join
	_ = time.Now
)
