// history cursor 快照协议（读取层）。
// Python: session_history.py cursor 段——_encode_history_cursor/_decode_history_cursor
// （:864-895）、_history_snapshot_id（:880）、_cursor_stream_key（:858）、
// _ensure_cursor_jsonl_path（:897，legacy JSON→JSONL 原子迁移）、
// _iter_reverse_jsonl_lines（:913）、read_history_cursor_page（:959）。
// 错误类型 InvalidHistoryCursor/HistorySnapshotChanged（:59-66）。
package session

import (
	"bufio"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ──────────────────────────── 常量 ────────────────────────────

// InvalidHistoryCursor 游标非法（版本不符/字段缺失/跨流）。
// Python: session_history.py InvalidHistoryCursor(ValueError)（:59）
type InvalidHistoryCursor struct{ msg string }

// Error 返回游标非法的错误消息（实现 error 接口）。
func (e *InvalidHistoryCursor) Error() string { return e.msg }

// HistorySnapshotChanged 快照文件在恢复期间被替换/截断。
// Python: session_history.py HistorySnapshotChanged(RuntimeError)（:63）
type HistorySnapshotChanged struct{ msg string }

// Error 返回快照被替换或截断的错误消息（实现 error 接口）。
func (e *HistorySnapshotChanged) Error() string { return e.msg }

// NextCursorIsNull next_cursor 是否语义为 null（无更多页）。
func (p *historyCursorPage) NextCursorIsNull() bool { return p.nextCursorNull }

// historyCursorPage 游标分页读取结果。
type historyCursorPage struct {
	// Messages 最新在前的记录页
	Messages []map[string]any
	// NextCursor 下一页游标（无更多则 nil）
	NextCursor *string
	// HasMore 是否还有更早记录
	HasMore bool
	// SnapshotID 快照标识（stream_key:dev:ino:end 的 sha256）
	SnapshotID *string
	// SnapshotEnd 快照字节长度
	SnapshotEnd int64
	// nextCursorNull true 表示 next_cursor 语义为 null（无更多）
	nextCursorNull bool
}

// reverseJSONLScanner 从指定位置向前倒扫 JSONL 行（UTF-8 安全）。
// Python: _iter_reverse_jsonl_lines（:913-955）——生成器状态（data/search_end/
// tail/position）跨 yield 持久化：行内推进只收缩 searchEnd，块级推进才换 data。
type reverseJSONLScanner struct {
	fh        *os.File
	position  int64  // 下一块的读取下界（块起始绝对位置）
	tail      []byte // 上一块未扫描前缀（绝对区间 [position, dataBase+len(data)) 内）
	data      []byte // 当前块拼接缓冲（绝对区间 [dataBase, dataBase+len(data))）
	dataBase  int64  // data[0] 的绝对位置
	searchEnd int    // 行内搜索上界（data 内索引）
}

// next 产出 (line, start, end)；到文件头返回 ok=false。
func (s *reverseJSONLScanner) next(readBlockBytes int) (line []byte, start, end int64, ok bool) {
	for {
		if s.data == nil {
			if s.position <= 0 {
				// 文件头：残余 tail 即最老的一段（Python :951-954）
				break
			}
			readStart := s.position - int64(readBlockBytes)
			if readStart < 0 {
				readStart = 0
			}
			chunk := make([]byte, s.position-readStart)
			if _, err := s.fh.ReadAt(chunk, readStart); err != nil && len(chunk) == 0 {
				return nil, 0, 0, false
			}
			s.dataBase = readStart
			s.data = append(append([]byte{}, chunk...), s.tail...)
			s.searchEnd = len(s.data)
		}
		// 行内搜索：searchEnd 只收缩（跨 yield 持久化）
		for {
			newline := lastByteIndex(s.data[:s.searchEnd], '\n')
			if newline < 0 {
				break
			}
			lineStart := newline + 1
			lineBytes := trimCR(s.data[lineStart:s.searchEnd])
			// Python: line_end = read_start + search_end（'\n' 位置），
			// 先取 end 再收缩——resume 语义依赖它（边界行落到下一页首条）
			end := s.dataBase + int64(s.searchEnd)
			s.searchEnd = newline
			return lineBytes, s.dataBase + int64(lineStart), end, true
		}
		// 本块穷举：tail=data[:searchEnd]，position 推进到块起始
		s.tail = s.data[:s.searchEnd]
		s.position = s.dataBase
		s.data = nil
	}
	if len(s.tail) > 0 {
		lineBytes := trimCR(s.tail)
		s.tail = nil
		return lineBytes, 0, int64(len(lineBytes)), true
	}
	return nil, 0, 0, false
}

// ──────────────────────────── 常量 ────────────────────────────
const (
	// jsonlHistoryFileName JSONL 历史文件名（Python _JSONL_HISTORY_FILENAME=:37）
	jsonlHistoryFileName = "history.jsonl"
	// historyCursorVersion cursor 协议版本（Python _HISTORY_CURSOR_VERSION=:55）
	historyCursorVersion = 1
	// HistoryCursorReadBlockBytes 倒扫块大小（Python _HISTORY_CURSOR_READ_BLOCK_BYTES）
	HistoryCursorReadBlockBytes = 64 * 1024
)

// ──────────────────────────── 导出函数 ────────────────────────────
// NewInvalidHistoryCursor 构造游标错误（跨包错误帧需要）。
func NewInvalidHistoryCursor(msg string) *InvalidHistoryCursor {
	return &InvalidHistoryCursor{msg: msg}
}

// CursorStreamKey 游标流键（会话/子代理维度隔离）。
// Python: _cursor_stream_key（:858-861）——sha256(f"{sid}\0{subagent or ”}")。
func CursorStreamKey(sessionID, subagentID string) string {
	raw := sessionID + "\x00" + subagentID
	sum := sha256.Sum256([]byte(raw))
	return fmt.Sprintf("%x", sum)
}

// ReadHistoryCursorPage 从固定文件快照按最新→最旧读一批 JSONL 记录。
// Python: read_history_cursor_page（:959-1084）。
// 首次调用（cursor=nil）先排空写队列再固定 snapshot_end；后续调用校验同一
// 文件身份、不读追加点之后的字节——同一 cursor 重复调用幂等。
// isRestorable 为记录过滤谓词（调用方注入，Python 传 _is_restorable_history_record）。
func ReadHistoryCursorPage(
	sessionID, cursor string, cursorGiven bool, limit int,
	isRestorable func(map[string]any) bool,
	subagentID string,
) (*historyCursorPage, error) {
	normalized := strings.TrimSpace(sessionID)
	if normalized == "" {
		return nil, &InvalidHistoryCursor{msg: "invalid session_id"}
	}
	if limit <= 0 {
		return nil, &InvalidHistoryCursor{msg: "history limit must be positive"}

	}
	streamKey := CursorStreamKey(normalized, strings.TrimSpace(subagentID))
	var cursorPayload map[string]any
	if cursorGiven {
		if strings.TrimSpace(cursor) == "" {
			// Gateway/查询串可能把 null 丢成空串：视作首页（Python :8599-8600）
			cursorGiven = false
		} else {
			payload, err := decodeHistoryCursor(cursor)
			if err != nil {
				return nil, err
			}
			cursorPayload = payload
			if stream, _ := payload["stream"].(string); stream != streamKey {
				return nil, &InvalidHistoryCursor{msg: "history cursor belongs to a different session"}
			}
		}
	}

	// Python: cursor=nil 时先 WRITE_QUEUE.join()——排空在途写入，保证
	// snapshot 覆盖已接收的全部记录。Go 写链为异步队列，FlushHistoryQueue 等价。
	if cursorPayload == nil {
		FlushHistoryQueue(10.0)
	}
	// FILE_LOCK（Python 全局文件锁）：Go 写链自带队列互斥；读侧与写侧的
	// 并发由"先 flush 再 stat"的顺序保证，无需额外锁（偏差：无全局文件锁，
	// 同 cursor 幂等性由 snapshot_end 校验兜底）。
	path, err := ensureCursorJSONLPath(normalized, strings.TrimSpace(subagentID))
	if err != nil {
		return nil, err
	}
	info, statErr := os.Stat(path)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return &historyCursorPage{Messages: []map[string]any{}}, nil
		}
		return nil, statErr
	}
	dev, ino := fileIdentity(info)

	var snapshotEnd, startPosition int64
	if cursorPayload == nil {
		snapshotEnd = info.Size()
		startPosition = snapshotEnd
	} else {
		expectedDev, expectedIno, payloadEnd, payloadPos, fieldErr := cursorFields(cursorPayload)
		if fieldErr != nil {
			return nil, fieldErr
		}
		if dev != expectedDev || ino != expectedIno || info.Size() < payloadEnd {
			return nil, &HistorySnapshotChanged{msg: "history snapshot changed during restore"}
		}
		snapshotEnd = payloadEnd
		startPosition = payloadPos
		if startPosition < 0 || startPosition > snapshotEnd {
			return nil, &InvalidHistoryCursor{msg: "history cursor position is outside the snapshot"}
		}
	}
	snapshotID := historySnapshotID(streamKey, dev, ino, snapshotEnd)

	fh, openErr := os.Open(path)
	if openErr != nil {
		return nil, openErr
	}
	defer func() { _ = fh.Close() }()

	records := make([]map[string]any, 0, limit)
	nextPosition := startPosition
	hasMore := false
	scanner := &reverseJSONLScanner{fh: fh, position: startPosition}
	for {
		line, lineStart, lineEnd, ok := scanner.next(HistoryCursorReadBlockBytes)
		if !ok {
			break
		}
		nextPosition = lineStart
		trimmed := strings.TrimSpace(string(line))
		if trimmed == "" {
			continue
		}
		var item map[string]any
		if err := json.Unmarshal([]byte(trimmed), &item); err != nil {
			// Python: 单条损坏跳过并记日志（:1036-1043）
			continue
		}
		if isRestorable != nil && !isRestorable(item) {
			continue
		}
		if len(records) >= limit {
			hasMore = true
			nextPosition = lineEnd
			break
		}
		// Python: user/human 记录的 <file-content> 内联正文折叠为 @path（:1057-1063）
		if role, _ := item["role"].(string); role == "user" || role == "human" {
			if content, ok := item["content"].(string); ok && strings.Contains(content, "<file-content") {
				item["content"] = CollapseFileContentBlocks(content)
			}
		}
		records = append(records, item)
	}

	result := &historyCursorPage{
		Messages:    records,
		HasMore:     hasMore,
		SnapshotID:  &snapshotID,
		SnapshotEnd: snapshotEnd,
	}
	if hasMore {
		encoded := encodeHistoryCursor(map[string]any{
			"v":      historyCursorVersion,
			"stream": streamKey,
			"dev":    dev,
			"ino":    ino,
			"end":    snapshotEnd,
			"pos":    nextPosition,
		})
		result.NextCursor = &encoded
	} else {
		// Python: next_cursor=None（无更多）——JSON 序列化后为 null
		nextCursor := ""
		result.NextCursor = &nextCursor
		result.nextCursorNull = true
	}
	return result, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// encodeHistoryCursor 游标编码：json（sort_keys+compact）→ urlsafe base64 去 padding。
// Python: _encode_history_cursor（:864-868）。
func encodeHistoryCursor(payload map[string]any) string {
	// Python sort_keys=True：Go 侧手工按字典序拼字段，保证跨语言解码一致。
	keys := make([]string, 0, len(payload))
	for k := range payload {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		value, _ := json.Marshal(payload[k])
		key, _ := json.Marshal(k)
		parts = append(parts, string(key)+":"+string(value))
	}
	raw := "{" + strings.Join(parts, ",") + "}"
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// decodeHistoryCursor 游标解码（版本校验）。
// Python: _decode_history_cursor（:870-895）。
func decodeHistoryCursor(cursor string) (map[string]any, error) {
	if strings.TrimSpace(cursor) == "" {
		return nil, &InvalidHistoryCursor{msg: "history cursor must be a non-empty string"}
	}
	decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(cursor))
	if err != nil {
		// 兼容带 padding 的 cursor
		if decoded2, err2 := base64.URLEncoding.DecodeString(strings.TrimSpace(cursor)); err2 == nil {
			decoded = decoded2
		} else {
			return nil, &InvalidHistoryCursor{msg: "history cursor is malformed"}
		}
	}
	var payload map[string]any
	if err := json.Unmarshal(decoded, &payload); err != nil {
		return nil, &InvalidHistoryCursor{msg: "history cursor is malformed"}
	}
	if payload == nil {
		return nil, &InvalidHistoryCursor{msg: "history cursor is malformed"}
	}
	version, _ := payload["v"].(float64)
	if int(version) != historyCursorVersion {
		return nil, &InvalidHistoryCursor{msg: "history cursor version is unsupported"}
	}
	return payload, nil
}

// cursorFields 提取游标四元组（dev/ino/end/pos）。
// Python: read_history_cursor_page（:986-1000）。
func cursorFields(payload map[string]any) (dev, ino uint64, end, pos int64, err error) {
	toUint := func(v any) (uint64, bool) {
		switch n := v.(type) {
		case float64:
			return uint64(n), true
		}
		return 0, false
	}
	toInt := func(v any) (int64, bool) {
		switch n := v.(type) {
		case float64:
			return int64(n), true
		}
		return 0, false
	}
	var ok bool
	if dev, ok = toUint(payload["dev"]); !ok {
		return 0, 0, 0, 0, &InvalidHistoryCursor{msg: "history cursor fields are invalid"}
	}
	if ino, ok = toUint(payload["ino"]); !ok {
		return 0, 0, 0, 0, &InvalidHistoryCursor{msg: "history cursor fields are invalid"}
	}
	if end, ok = toInt(payload["end"]); !ok {
		return 0, 0, 0, 0, &InvalidHistoryCursor{msg: "history cursor fields are invalid"}
	}
	if pos, ok = toInt(payload["pos"]); !ok {
		return 0, 0, 0, 0, &InvalidHistoryCursor{msg: "history cursor fields are invalid"}
	}
	return dev, ino, end, pos, nil
}

// historySnapshotID 快照标识：sha256(f"{stream}:{dev}:{ino}:{end}")。
// Python: _history_snapshot_id（:880-884）。
func historySnapshotID(streamKey string, dev, ino uint64, snapshotEnd int64) string {
	raw := fmt.Sprintf("%s:%d:%d:%d", streamKey, dev, ino, snapshotEnd)
	sum := sha256.Sum256([]byte(raw))
	return fmt.Sprintf("%x", sum)
}

// ensureCursorJSONLPath 返回 JSONL 读取源；legacy history.json 原子迁移一次。
// Python: _ensure_cursor_jsonl_path（:897-911）。
func ensureCursorJSONLPath(sessionID, subagentID string) (string, error) {
	jsonlPath := historyJSONLFilePath(sessionID, subagentID)
	if _, err := os.Stat(jsonlPath); err == nil {
		return jsonlPath, nil
	}
	legacyPath := historyFilePathFor(sessionID, subagentID)
	records, readErr := readHistoryFileCompat(legacyPath)
	if readErr != nil {
		// 两个文件都不存在：确保父目录在，返回 JSONL 路径（Python :908-910）
		_ = os.MkdirAll(filepath.Dir(jsonlPath), 0o755)
		return jsonlPath, nil
	}
	if err := writeRecordsToJSONL(jsonlPath, records); err != nil {
		return "", err
	}
	return jsonlPath, nil
}

// historyJSONLFilePath JSONL 历史路径（子代理走独立目录）。
// Python: _history_jsonl_file（:657）/ subagents 目录规则（:355-372）。
func historyJSONLFilePath(sessionID, subagentID string) string {
	dir := historyDirFor(sessionID, subagentID)
	return filepath.Join(dir, jsonlHistoryFileName)
}

// historyDirFor 会话历史目录（子代理 → subagents/<id>/）。
func historyDirFor(sessionID, subagentID string) string {
	if strings.TrimSpace(subagentID) == "" {
		return filepath.Join(GetSessionsDir(), sessionID)
	}
	return filepath.Join(GetSessionsDir(), sessionID, "subagents", SubagentHistoryDirName(subagentID))
}

// historyFilePathFor 兼容读取路径：legacy history.json 优先，其次 JSONL。
func historyFilePathFor(sessionID, subagentID string) string {
	dir := historyDirFor(sessionID, subagentID)
	return filepath.Join(dir, "history.json")
}

// readHistoryFileCompat 读 legacy JSON 数组文件。
// 非对象元素跳过（Python _read_history 返回原列表，随后 restorable 过滤掉非 dict）。
func readHistoryFileCompat(path string) ([]map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var raw []any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out, nil
}

// writeRecordsToJSONL 把 legacy 记录整体落成 JSONL（一行一条）。
// Python: _write_records_to_path（:843-851 _append_record_unfenced 同格式：
// ensure_ascii=False + 单换行；Go json.Marshal 默认转义非 ASCII——
// 内容语义等价，字节布局差异登记偏差）。
func writeRecordsToJSONL(path string, records []map[string]any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	fh, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = fh.Close() }()
	writer := bufio.NewWriter(fh)
	for _, record := range records {
		line, err := json.Marshal(record)
		if err != nil {
			continue
		}
		if _, err := writer.Write(append(line, '\n')); err != nil {
			return err
		}
	}
	return writer.Flush()
}

// fileIdentity 文件设备/ inode 标识。
// Python: stat.st_dev / stat.st_ino。Windows 平台 syscall.Stat_t 无标准
// dev/ino 字段 → 返回 0/0，快照校验退化为 size 比对（偏差登记）。
func fileIdentity(info os.FileInfo) (uint64, uint64) {
	type statInterface interface {
		Sys() any
	}
	_ = statInterface(nil)
	return fileIdentityOf(info)
}

// lastByteIndex 从后往前找字节。
func lastByteIndex(data []byte, b byte) int {
	for i := len(data) - 1; i >= 0; i-- {
		if data[i] == b {
			return i
		}
	}
	return -1
}

// trimCR 去行尾 \r（rstrip(b"\r")）。
func trimCR(line []byte) []byte {
	for len(line) > 0 && line[len(line)-1] == '\r' {
		line = line[:len(line)-1]
	}
	return line
}
