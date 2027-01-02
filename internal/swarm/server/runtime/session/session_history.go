package session

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	common "github.com/uapclaw/uapclaw-go/internal/common"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/utils"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// historyWriteItem 写入队列项。
type historyWriteItem struct {
	// sessionID 会话标识
	sessionID string
	// subagentID 子代理标识（非空时写入父会话 subagents/<id>/ 分桶）
	subagentID string
	// record 待写入记录
	record map[string]any
	// flushDone 哨兵项专用：FlushHistoryQueue 发送后 worker 确认的通道
	flushDone chan struct{}
	// writeDone 单条写入回执：worker 写完即 close（nil 表示不需要回执）
	writeDone chan struct{}
}

// TruncateResult 截断结果，对齐 Python truncate_history_records 返回 dict
type TruncateResult struct {
	// RemainingRecords 保留记录数
	RemainingRecords int
	// RemovedRecords 删除记录数
	RemovedRecords int
}

// ──────────────────────────── 常量 ────────────────────────────
const (
	// historyQueueSize 写入队列容量，对齐 Python _WRITE_QUEUE maxsize=20000
	historyQueueSize = 20000
	// teamHistoryReadMaxRetries 读取重试次数，对齐 Python read_team_history_records 最多 5 次
	teamHistoryReadMaxRetries = 5
	// flushDrainTimeoutSeconds 重置 worker 后等待残留写入收尾的上限（秒）
	flushDrainTimeoutSeconds = 1.0
	// crossSessionMessageOrigin 跨会话消息来源标记（message_origin）
	// Python: gateway/common/session_message.py SESSION_MESSAGE_ORIGIN
	crossSessionMessageOrigin = "cross_session_agent"
)

// ──────────────────────────── 全局变量 ────────────────────────────
var (
	// historyWriteQueue 异步写入队列。
	historyWriteQueue chan historyWriteItem
	// historyFileMu 文件锁（read-modify-write 期间持锁）。
	historyFileMu sync.Mutex
	// historyWorkerOnce 保证 worker 只启动一次。
	historyWorkerOnce sync.Once
	// historyWorkerMu 保护队列指针与 Once 的读写；
	// worker goroutine 也只读队列参数，重置不会与它竞争
	historyWorkerMu sync.RWMutex
	// teamRelevantEventTypes team 相关事件类型集合
	// Python: _TEAM_RELEVANT_EVENT_TYPES
	teamRelevantEventTypes = map[string]bool{
		"team.message":      true,
		"chat.tool_call":    true,
		"chat.tracer_agent": true,
		"chat.final":        true,
		"chat.tool_result":  true,
		"chat.file":         true,
	}
)

// sessionRequestTerminalStatuses 请求终态白名单。
// Python: session_history.py:40 SESSION_REQUEST_TERMINAL_STATUSES
var sessionRequestTerminalStatuses = map[string]bool{
	"success": true, "error": true, "cancelled": true,
	"failed": true, "waiting_user": true, "unknown": true,
}

// toolResultTerminalFields tool_result 终态字段集合。
// Python: session_history.py _TOOL_RESULT_TERMINAL_FIELDS
var toolResultTerminalFields = []string{"result", "error", "status", "success", "is_error"}

// ──────────────────────────── 导出函数 ────────────────────────────
// FlushHistoryQueue 等待 history 异步写入队列刷盘。
// timeoutSeconds 为等待上限；返回是否在超时前全部写完。
// Python: session_history.py:1384 flush_pending_writes(timeout: float = 10) -> bool
func FlushHistoryQueue(timeoutSeconds float64) bool {
	// 如果 worker 还没启动，无需等待
	queue := historyWorkerQueue()
	if queue == nil {
		return true
	}
	// 发送哨兵项，worker 处理后会向 flushDone 发送确认。
	// 容量 1：worker 用非阻塞投递确认，无缓冲时若确认先于等待方进入 select 就会丢，
	// 表现为偶发"队列空却刷盘超时"（-race 下放大）
	flushDone := make(chan struct{}, 1)
	queue <- historyWriteItem{flushDone: flushDone}
	// 等待 worker 确认，确保所有之前的写入已完成
	timer := time.NewTimer(time.Duration(timeoutSeconds * float64(time.Second)))
	defer timer.Stop()
	select {
	case <-flushDone:
		return true
	case <-timer.C:
		logger.Warn(logComponent).Float64("timeout_seconds", timeoutSeconds).
			Msg("FlushHistoryQueue timed out")
		return false
	}
}

// ResetHistoryWorker 关闭并重置 history worker（供测试使用）。
//
// 重置前先把已入队的记录写完（不足 1 秒），避免它们随旧队列一起被丢弃：
// 用例之间共享包级 worker，上一个用例的写入若被丢弃，下一个用例可能读到旧目录。
// 关闭队列后旧 worker 处理完剩余记录自行退出，重置后下一次写入会重启 worker。
func ResetHistoryWorker() {
	historyWorkerMu.Lock()
	queue := historyWriteQueue
	// 先清指针，防止重置期间又有新记录入队后又随旧队列一起被关闭
	historyWriteQueue = nil
	historyWorkerOnce = sync.Once{}
	historyWorkerMu.Unlock()
	if queue == nil {
		return
	}

	// 排空已入队记录：哨兵排在队尾，收到确认就说明前面的都写完了
	drained := make(chan struct{}, 1)
	select {
	case queue <- historyWriteItem{flushDone: drained}:
		timer := time.NewTimer(resetDrainTimeout)
		select {
		case <-drained:
		case <-timer.C:
		}
		timer.Stop()
	default:
		// 队列已满（极端情况）：直接关，不排空
	}

	// 关闭队列，worker 处理完剩余记录后退出 range 循环
	close(queue)
}

// ResetDrainedQueues 排空并重置包内两个异步写入 worker。
// 仅供测试使用：用例开始/结束时调用，保证下一个用例看到空的队列与新的 worker，
// 且不会有遗留写入落在已删除的临时目录上。
//
// 顺序不可颠倒：必须先 Flush 把已入队记录写完，再 Reset 关队列。
// 先 Reset 会把排队项连同旧队列一起丢弃，随后的 Flush 只是对新队列
// 立即返回，等于没排空。
func ResetDrainedQueues() {
	// 排空：哨兵排在已入队条目之后，收到确认即说明前面的都写完了
	FlushHistoryQueue(flushDrainTimeoutSeconds)
	FlushMetadataQueue(flushDrainTimeoutSeconds)
	ResetHistoryWorker()
	ResetMetadataWorker()
}

// EnqueueHistoryRequestCompletion 在此前已入队的 history 之后追加一条请求终态完成行，
// 返回落盘回执（worker 写完即 close）。rid 为空或心跳前缀会话不入队（回执 nil）。
// Python: session_history.py:1592 enqueue_history_request_completion
func EnqueueHistoryRequestCompletion(sessionID, requestID, terminalStatus string) (<-chan struct{}, error) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		sid = "default"
	}
	rid := strings.TrimSpace(requestID)
	if rid == "" || strings.HasPrefix(sid, heartbeatSessionPrefix) {
		return nil, nil
	}
	status := strings.ToLower(strings.TrimSpace(terminalStatus))
	if !sessionRequestTerminalStatuses[status] {
		return nil, fmt.Errorf("unsupported request terminal status: %q", terminalStatus)
	}
	// 取队列快照：重置（测试用）可能把队列指针置空
	queue := historyWorkerQueue()
	receipt := make(chan struct{}, 1)
	queue <- historyWriteItem{
		sessionID: sid,
		record: map[string]any{
			"id":            rid + ":request_completed",
			"role":          "assistant",
			"request_id":    rid,
			"channel_id":    "",
			"timestamp":     float64(time.Now().UnixNano()) / 1e9,
			"content":       "",
			"event_type":    string(schema.EventTypeSessionRequestCompleted),
			"feedback_only": true,
			"status":        status,
		},
		writeDone: receipt,
	}
	return receipt, nil
}

// AppendHistoryRecord 向指定 session 的 history.json 异步追加一条记录。
// Python: append_history_record(session_id, request_id, channel_id, role, content, timestamp, event_type, extra, channel_metadata, mode)
// 入队成功后联动更新元数据（UpdateSessionMetadata + SetSessionDeliveryContext），联动失败仅 Warn。
func AppendHistoryRecord(sessionID, requestID, channelID, role, content string,
	timestamp float64, eventType string, extra map[string]any,
	channelMetadata map[string]any, mode string) {
	appendHistoryRecordInternal(sessionID, "", requestID, channelID, role, content,
		timestamp, eventType, extra, channelMetadata, mode)
}

// AppendSubagentHistoryRecord 向父会话下的子代理历史分桶追加一条记录。
// Python: append_history_record(..., subagent_id=subagent_id)
func AppendSubagentHistoryRecord(sessionID, subagentID, requestID, channelID, role, content string,
	timestamp float64, eventType string, extra map[string]any,
	channelMetadata map[string]any, mode string) {
	appendHistoryRecordInternal(sessionID, subagentID, requestID, channelID, role, content,
		timestamp, eventType, extra, channelMetadata, mode)
}

// ListSessionSubagentIDs 返回父会话目录下可发现的子代理标识列表。
// Python: session_history.py:400 list_session_subagent_ids
func ListSessionSubagentIDs(sessionID string) []string {
	parentDir, _, err := common.ResolveSessionDir(strings.TrimSpace(sessionID), GetSessionsDir())
	if err != nil || parentDir == "" {
		return nil
	}
	root := filepath.Join(parentDir, "subagents")
	info, statErr := os.Stat(root)
	if statErr != nil || !info.IsDir() {
		return nil
	}
	children, readErr := os.ReadDir(root)
	if readErr != nil {
		return nil
	}
	discovered := make([]string, 0)
	seen := make(map[string]bool)
	for _, child := range children {
		if !child.IsDir() || strings.HasPrefix(child.Name(), ".") {
			continue
		}
		subDir := filepath.Join(root, child.Name())
		sid := peekSubagentIDFromHistoryDir(subDir)
		if sid == "" && common.IsValidSessionID(child.Name()) {
			sid = child.Name()
		}
		if sid == "" || seen[sid] {
			continue
		}
		seen[sid] = true
		discovered = append(discovered, sid)
	}
	return discovered
}

// HasPersistableAssistantPayload 过滤空 assistant 壳记录。
// Python: session_history.py _has_persistable_assistant_payload
func HasPersistableAssistantPayload(content, eventType string, extra map[string]any) bool {
	trimmed := strings.TrimSpace(content)
	if trimmed == "HEALTH_CHECK_OK" || trimmed == "HEARTBEAT_OK" {
		return false
	}
	et := strings.TrimSpace(eventType)
	payload := extra
	if payload == nil {
		payload = map[string]any{}
	}
	if et == "chat.tool_result" {
		return isStructurallyValidToolResult(payload)
	}
	if trimmed != "" {
		return true
	}
	if s, _ := payload["reasoning_content"].(string); strings.TrimSpace(s) != "" {
		return true
	}
	if et == "context.usage" {
		_, hasWindow := payload["context_window"].(map[string]any)
		_, hasParts := payload["parts"].(map[string]any)
		return hasWindow && hasParts
	}
	if et == "chat.usage_summary" {
		if usage, ok := payload["usage"].(map[string]any); ok {
			return len(usage) > 0
		}
	}
	if et == "chat.file" && nonEmptyValue(payload["files"]) {
		return true
	}
	if et == "chat.tool_call" && (nonEmptyValue(payload["tool_call"]) || nonEmptyValue(payload["tool_calls"])) {
		return true
	}
	if nonEmptyValue(payload["error"]) || nonEmptyValue(payload["files"]) {
		return true
	}
	if nonEmptyValue(payload["tool_call"]) || nonEmptyValue(payload["tool_calls"]) {
		return true
	}
	if et == "chat.subagent_activity" {
		if _, ok := payload["subagent_activity"].(map[string]any); ok {
			return true
		}
	}
	if et == "chat.subtask_update" {
		for _, key := range []string{"subagent_id", "subagentId", "description"} {
			if s, _ := payload[key].(string); strings.TrimSpace(s) != "" {
				return true
			}
		}
		return false
	}
	if et == "chat.ask_user_question" {
		return nonEmptyList(payload["questions"])
	}
	if et == "chat.ask_user_answer" {
		return nonEmptyList(payload["answers"])
	}
	if et == "chat.llm_call_start" {
		if s, _ := payload["prompt"].(string); strings.TrimSpace(s) != "" {
			return true
		}
	}
	if et == "chat.usage_metadata" {
		return nonEmptyValue(payload["metadata"])
	}
	if et == "chat.llm_call_end" {
		return true
	}
	if strings.HasPrefix(et, "chat.") || et == "" || et == "chat.final" {
		return false
	}
	return len(payload) > 0
}

// AppendCompactHistoryRecords 写入 context compact 的 boundary + summary 记录。
// Python: append_compact_history_records(session_id, request_id, channel_id, summary, timestamp, trigger, stats, mode)
func AppendCompactHistoryRecords(sessionID, requestID, channelID, summary string,
	timestamp float64, trigger string, stats map[string]any, mode string) {
	// 1. 写入 context.compact_boundary 记录
	metadata := map[string]any{
		"compact_metadata": map[string]any{
			"trigger": trigger,
		},
	}
	if stats != nil {
		cm := metadata["compact_metadata"].(map[string]any)
		for k, v := range stats {
			cm[k] = v
		}
	}
	AppendHistoryRecord(sessionID, requestID, channelID, "assistant",
		"Conversation compacted", timestamp, "context.compact_boundary",
		metadata, nil, mode)

	// 2. 如果 summary 非空，写入 context.compact_summary 记录
	cleanSummary := strings.TrimSpace(summary)
	if cleanSummary == "" {
		return
	}
	summaryMetadata := map[string]any{}
	for k, v := range metadata {
		summaryMetadata[k] = v
	}
	summaryMetadata["is_compact_summary"] = true
	summaryMetadata["transcript_only"] = true
	AppendHistoryRecord(sessionID, requestID, channelID, "assistant",
		cleanSummary, timestamp+0.001, "context.compact_summary",
		summaryMetadata, nil, mode)
}

// AppendCompactHistoryFromPayload 从 payload 中提取 compact 信息并写入 history。
// Python: _append_compact_history_from_payload(payload, session_id, request_id, channel_id, mode)
func AppendCompactHistoryFromPayload(payload map[string]any, sessionID, requestID, channelID, mode string) {
	summaryText := ""
	if s, ok := payload["compact_summary"]; ok {
		summaryText = strings.TrimSpace(fmt.Sprint(s))
	}
	if summaryText == "" || !isSuccessfulCompactionPayload(payload) {
		return
	}
	AppendCompactHistoryRecords(sessionID, requestID, channelID,
		summaryText, CurrentTimestamp(), "auto",
		compactStatsFromPayload(payload), mode)
}

// fileContentBlockPattern 匹配 agent 侧内联的 <file-content path="..."> 块。
// Python: _FILE_CONTENT_BLOCK_RE（session_history.py:51-54）。
var fileContentBlockPattern = regexp.MustCompile(`(?s)\n?<file-content\s+path="([^"]*)">.*?</file-content>\n?`)

// collapseBlankLinesPattern 连续 3+ 换行折叠为 2 换行。
var collapseBlankLinesPattern = regexp.MustCompile(`\n{3,}`)

// CollapseFileContentBlocks 把内联 <file-content> 正文替换为 @path 引用。
// Python: collapse_file_content_blocks（session_history.py:312-329）。
func CollapseFileContentBlocks(content string) string {
	if content == "" || !strings.Contains(content, "<file-content") {
		return content
	}
	collapsed := fileContentBlockPattern.ReplaceAllStringFunc(content, func(match string) string {
		sub := fileContentBlockPattern.FindStringSubmatch(match)
		path := ""
		if len(sub) > 1 {
			path = sub[1]
		}
		if path == "" {
			return "\n"
		}
		ref := "@" + path
		if strings.IndexFunc(path, unicode.IsSpace) >= 0 {
			ref = `@"` + path + `"`
		}
		return "\n" + ref + "\n"
	})
	collapsed = collapseBlankLinesPattern.ReplaceAllString(collapsed, "\n\n")
	return strings.TrimSpace(collapsed)
}

// SubagentHistoryDirName 返回子代理历史桶的安全目录名。
// Python: subagent_history_dir_name（session_history.py:332-341）：
// 合法 session id 直用，否则 sub_<sha256 前 16 位>，杜绝路径穿越。
func SubagentHistoryDirName(subagentID string) string {
	normalized := strings.TrimSpace(subagentID)
	if common.IsValidSessionID(normalized) {
		return normalized
	}
	digest := sha256.Sum256([]byte(normalized))
	return "sub_" + hex.EncodeToString(digest[:])[:16]
}

// resolveHistoryFilePath 解析历史读取文件路径（优先 JSONL，回退 legacy JSON）。
// Python: get_read_history_path / _history_jsonl_file / resolve_session_dir。
func resolveHistoryFilePath(sessionID, subagentID string) string {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return ""
	}
	sessionDir, _, err := common.ResolveSessionDir(sid, GetSessionsDir())
	if err != nil || sessionDir == "" {
		return ""
	}
	dir := sessionDir
	if sub := strings.TrimSpace(subagentID); sub != "" {
		dir = filepath.Join(sessionDir, "subagents", SubagentHistoryDirName(sub))
	}
	jsonlPath := filepath.Join(dir, jsonlHistoryFileName)
	if _, statErr := os.Stat(jsonlPath); statErr == nil {
		return jsonlPath
	}
	legacyPath := filepath.Join(dir, "history.json")
	if _, statErr := os.Stat(legacyPath); statErr == nil {
		return legacyPath
	}
	return jsonlPath
}

// HistoryExists 判断会话（或子代理）历史文件是否存在。
// Python: history_exists（session_history.py:700-701）。
func HistoryExists(sessionID, subagentID string) bool {
	path := resolveHistoryFilePath(sessionID, subagentID)
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// ReadHistoryRecordsFor 读取指定 session（或子代理）的全部 history 记录。
// Python: load_history_records（session_history.py:771-775）。
func ReadHistoryRecordsFor(sessionID, subagentID string) ([]map[string]any, error) {
	path := resolveHistoryFilePath(sessionID, subagentID)
	if path == "" {
		return nil, fmt.Errorf("invalid session_id")
	}
	if strings.HasSuffix(strings.ToLower(path), ".jsonl") {
		return readHistoryJSONLFile(path)
	}
	records, err := readHistoryFileCompat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return []map[string]any{}, nil
		}
		return nil, err
	}
	return records, nil
}

// readHistoryJSONLFile 读取 JSONL 历史文件。
// Python: _read_history_jsonl（session_history.py:727-768）：按 "\n" 分帧，
// 跳过坏行与非对象行；user/human 的 <file-content> 内联正文折叠为 @path。
func readHistoryJSONLFile(path string) ([]map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return []map[string]any{}, nil
		}
		return nil, err
	}
	records := make([]map[string]any, 0)
	for lineno, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(strings.TrimRight(rawLine, "\r"))
		if line == "" {
			continue
		}
		var item map[string]any
		if unmarshalErr := json.Unmarshal([]byte(line), &item); unmarshalErr != nil {
			logger.Warn(logComponent).Int("line", lineno+1).Err(unmarshalErr).
				Msg("failed to parse history.jsonl line, skipped")
			continue
		}
		if item == nil {
			logger.Warn(logComponent).Int("line", lineno+1).
				Msg("history.jsonl line is not an object, skipped")
			continue
		}
		if role, _ := item["role"].(string); role == "user" || role == "human" {
			if content, ok := item["content"].(string); ok && strings.Contains(content, "<file-content") {
				item["content"] = CollapseFileContentBlocks(content)
			}
		}
		records = append(records, item)
	}
	return records, nil
}

// ReadHistoryRecords 读取指定 session 的全部 history 记录。
// Python: read_history_records(session_id)
func ReadHistoryRecords(sessionID string) ([]map[string]any, error) {
	sid := NormalizeSessionID(sessionID)
	fpath := historyFilePath(sid)

	historyFileMu.Lock()
	defer historyFileMu.Unlock()

	return readHistoryFile(fpath)
}

// TruncateHistoryRecords 截断 history 到指定位置索引（rewind 使用）。
// Python: truncate_history_records(session_id, cut_index: int) → dict
// 先等异步队列刷盘（FlushHistoryQueue 哨兵机制等价 Python _WRITE_QUEUE.join()），再截断到 cutIndex。
func TruncateHistoryRecords(sessionID string, cutIndex int) (TruncateResult, error) {
	// Python: _WRITE_QUEUE.join()，先等异步队列刷盘再截断
	// 上游 join() 无超时上限；Go 保留 5 秒有界等待（既有行为，不因签名改造而变更）
	FlushHistoryQueue(5.0)

	sid := NormalizeSessionID(sessionID)
	fpath := historyFilePath(sid)

	historyFileMu.Lock()
	defer historyFileMu.Unlock()

	records, err := readHistoryFile(fpath)
	if err != nil {
		if os.IsNotExist(err) {
			return TruncateResult{}, nil
		}
		return TruncateResult{}, err
	}

	total := len(records)
	if cutIndex < 0 {
		cutIndex = 0
	}
	if cutIndex > total {
		cutIndex = total
	}

	truncated := records[:cutIndex]
	if err := writeHistoryFile(fpath, truncated); err != nil {
		return TruncateResult{}, err
	}
	return TruncateResult{
		RemainingRecords: len(truncated),
		RemovedRecords:   total - len(truncated),
	}, nil
}

// IsTeamRelevant 判断记录是否为 team 相关事件。
// Python: _is_team_relevant(item)
func IsTeamRelevant(item map[string]any) bool {
	et, ok := item["event_type"].(string)
	if !ok || !teamRelevantEventTypes[et] {
		return false
	}
	switch et {
	case "chat.tool_call", "chat.tracer_agent":
		mode, _ := item["mode"].(string)
		return strings.TrimSpace(strings.ToLower(mode)) == "team"
	case "chat.final", "chat.tool_result", "chat.file":
		role, _ := item["role"].(string)
		return strings.TrimSpace(strings.ToLower(role)) == "teammate"
	case "team.message":
		return true
	default:
		return false
	}
}

// ReadTeamHistoryRecords 读取指定会话的 team 相关历史记录。
// Python: read_team_history_records(session_id)
// 带 5 次递增间隔重试（0.2s × attempt），防止读到截断窗口空文件。
func ReadTeamHistoryRecords(sessionID string) ([]map[string]any, error) {
	sid := NormalizeSessionID(sessionID)
	fpath := historyFilePath(sid)

	allRecords, err := ReadHistoryRecords(sid)
	if err != nil {
		return nil, err
	}

	// 重试：空结果且文件存在时触发
	if len(allRecords) == 0 {
		if _, statErr := os.Stat(fpath); statErr == nil {
			for attempt := 1; attempt <= teamHistoryReadMaxRetries; attempt++ {
				time.Sleep(time.Duration(200*attempt) * time.Millisecond)
				allRecords, err = ReadHistoryRecords(sid)
				if err != nil {
					return nil, err
				}
				if len(allRecords) > 0 {
					logger.Info(logComponent).
						Int("attempt", attempt).
						Str("session_id", sid).
						Msg("ReadTeamHistoryRecords retry succeeded")
					break
				}
			}
			if len(allRecords) == 0 {
				fileSize := int64(0)
				if fi, statErr2 := os.Stat(fpath); statErr2 == nil {
					fileSize = fi.Size()
				}
				logger.Warn(logComponent).
					Str("session_id", sid).
					Int64("file_size", fileSize).
					Msg("ReadTeamHistoryRecords retries exhausted, file may be empty")
			}
		}
	}

	// 过滤 team 相关记录
	result := make([]map[string]any, 0)
	for _, item := range allRecords {
		if IsTeamRelevant(item) {
			result = append(result, item)
		}
	}
	return result, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// appendHistoryRecordInternal 追加一条历史记录（根会话或子代理分桶共用路径）。
// Python: session_history.py:1470 append_history_record
func appendHistoryRecordInternal(sessionID, subagentID, requestID, channelID, role, content string,
	timestamp float64, eventType string, extra map[string]any,
	channelMetadata map[string]any, mode string) {
	// 规范化（Python: sid = (session_id or "default").strip() or "default"）
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		sid = "default"
	}
	if isEphemeralHeartbeatSession(sid) {
		logger.Debug(logComponent).
			Str("session_id", sid).
			Str("event_type", eventType).
			Msg("skip heartbeat session history")
		return
	}
	subID := strings.TrimSpace(subagentID)
	rid := strings.TrimSpace(requestID)
	cid := strings.TrimSpace(channelID)
	roleNorm := "assistant"
	if role != "assistant" {
		roleNorm = "user"
	}
	contentText := content
	// 子代理分桶路径按上游 append_history_record 规则过滤空壳 assistant 记录；
	// 父会话既有路径保持历史行为（调用方 runtime stream recorder 已做同款过滤，
	// 既有回归用例依赖未过滤写入，见 plan Task 18「既有回归保持」）。
	if roleNorm == "assistant" && subID != "" && !HasPersistableAssistantPayload(contentText, eventType, extra) {
		logger.Debug(logComponent).
			Str("session_id", sid).
			Str("event_type", eventType).
			Msg("skip empty assistant history")
		return
	}

	// 构建记录项（字段顺序对齐 Python item 构造）
	item := map[string]any{
		"id":         rid + ":" + roleNorm,
		"role":       roleNorm,
		"request_id": rid,
		"channel_id": cid,
		"timestamp":  timestamp,
		"content":    contentText,
	}
	if subID != "" {
		item["subagent_id"] = subID
	}
	if eventType != "" && (roleNorm == "assistant" || strings.HasPrefix(eventType, "design.")) {
		item["event_type"] = eventType
	}
	serializedExtra := SerializeValue(extra)
	if m, ok := serializedExtra.(map[string]any); ok && len(m) > 0 {
		for k, v := range m {
			item[k] = v
		}
	}
	if mode != "" {
		item["mode"] = mode
	}

	isCrossSessionUser := roleNorm == "user" && extra != nil &&
		fmt.Sprint(extra["message_origin"]) == crossSessionMessageOrigin

	// 取队列快照（启动 worker 后取，重置期间为空不会 panic）
	queue := historyWorkerQueue()
	select {
	case queue <- historyWriteItem{sessionID: sid, subagentID: subID, record: item}:
	default:
		// 队列满时退化为同步写，避免丢失记录
		writeHistoryItem(sid, subID, item)
	}

	// Python: append_history_record 内部的元数据联动（第 176-200 行）
	// 同步调用，对齐 Python 行为。联动失败仅 log.Warn，不影响主流程
	func() {
		defer func() {
			if r := recover(); r != nil {
				logger.Warn(logComponent).Any("recover", r).Msg("session metadata linkage panic recovered")
			}
		}()
		userContent := contentText
		if roleNorm != "user" || isCrossSessionUser {
			userContent = ""
		}
		// ChannelID/Mode 仅在非空时覆盖：runner assistant 事件落史可能缺
		// channel_id（空串）——无条件覆盖会把分流同步/普通链路已首次锁定的
		// channel_id/mode 抹回空串，导致会话被侧栏 project.get_sessions 的
		// channel_id!="web" 硬过滤排除（任务列表看不到诊断会话）。
		linkage := SessionMetadataUpdate{
			SessionID:             sid,
			IncrementMessageCount: true,
			UserContent:           PtrStr(userContent),
			ChannelMetadata:       channelMetadata,
		}
		if cid != "" {
			linkage.ChannelID = PtrStr(cid)
		}
		// 子代理记录自带历史 mode，但属于父产品会话，不得用内部 "subagent"
		// 覆盖父会话路由 mode（Python: mode=None if subagent_id else mode）。
		if subID == "" && mode != "" {
			linkage.Mode = PtrStr(mode)
		}
		if roleNorm == "user" && !isCrossSessionUser {
			lastUser := timestamp
			linkage.LastUserMessageAt = &lastUser
		}
		UpdateSessionMetadata(linkage)
		// 子代理内部 channel 不是外部回传路由，不得覆盖父会话 delivery context。
		if roleNorm == "user" && subID == "" && !isCrossSessionUser {
			SetSessionDeliveryContext(sid, PtrStr(cid), PtrStr(rid), channelMetadata)
		}
	}()
}

// isEphemeralHeartbeatSession 判断是否为一发探活/心跳会话（不落历史）。
// Python: session_history.py:439 _is_ephemeral_heartbeat_session
func isEphemeralHeartbeatSession(sessionID string) bool {
	return strings.HasPrefix(sessionID, "health_check_") || strings.HasPrefix(sessionID, "heartbeat_")
}

// peekSubagentIDFromHistoryDir 从子代理历史桶尽力读取 subagent_id。
// Python: session_history.py:372 _peek_subagent_id_from_history_dir
func peekSubagentIDFromHistoryDir(subDir string) string {
	jsonlPath := filepath.Join(subDir, jsonlHistoryFileName)
	legacyPath := filepath.Join(subDir, "history.json")
	for _, path := range []string{jsonlPath, legacyPath} {
		info, err := os.Stat(path)
		if err != nil || info.IsDir() {
			continue
		}
		var records []map[string]any
		if strings.HasSuffix(strings.ToLower(path), ".jsonl") {
			records, _ = readHistoryJSONLFile(path)
		} else {
			records, _ = readHistoryFileCompat(path)
		}
		for _, record := range records {
			if sid := strings.TrimSpace(stringField(record["subagent_id"])); sid != "" {
				return sid
			}
			if nested, ok := record["subagent_activity"].(map[string]any); ok {
				if sid := strings.TrimSpace(stringField(nested["subagent_id"])); sid != "" {
					return sid
				}
			}
		}
	}
	return ""
}

// stringField 把任意值按字符串读取（缺失/nil 返回空串）。
func stringField(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

// isStructurallyValidToolResult 校验 tool_result 结构与终态字段。
// Python: session_history.py _is_structurally_valid_tool_result
func isStructurallyValidToolResult(payload map[string]any) bool {
	nestedRaw, hasNested := payload["tool_result"]
	nested, nestedIsMap := nestedRaw.(map[string]any)
	if hasNested && !nestedIsMap {
		return false
	}
	flatID, flatValid := candidateToolCallID(payload)
	nestedPayload := map[string]any{}
	if nestedIsMap {
		nestedPayload = nested
	}
	nestedID, nestedValid := candidateToolCallID(nestedPayload)
	if !flatValid || !nestedValid {
		return false
	}
	if flatID != "" && nestedID != "" && flatID != nestedID {
		return false
	}
	isComplete := func(candidate map[string]any, toolCallID string) bool {
		if toolCallID == "" {
			return false
		}
		for _, field := range toolResultTerminalFields {
			if _, ok := candidate[field]; ok {
				return true
			}
		}
		return false
	}
	if hasNested {
		return isComplete(nestedPayload, nestedID)
	}
	return isComplete(payload, flatID)
}

// candidateToolCallID 读取候选 tool_call_id（缺失合法，非法/空串不合法）。
func candidateToolCallID(candidate map[string]any) (string, bool) {
	raw, exists := candidate["tool_call_id"]
	if !exists {
		return "", true
	}
	s, ok := raw.(string)
	if !ok || strings.TrimSpace(s) == "" {
		return "", false
	}
	return strings.TrimSpace(s), true
}

// nonEmptyValue 判断值是否非空（nil/空串/false/空集合为假）。
func nonEmptyValue(v any) bool {
	switch val := v.(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(val) != ""
	case []any:
		return len(val) > 0
	case []string:
		return len(val) > 0
	case []map[string]any:
		return len(val) > 0
	case map[string]any:
		return len(val) > 0
	default:
		return truthyAny(v)
	}
}

// nonEmptyList 判断是否为非空列表（[]any/[]string/[]map）。
func nonEmptyList(v any) bool {
	switch val := v.(type) {
	case []any:
		return len(val) > 0
	case []string:
		return len(val) > 0
	case []map[string]any:
		return len(val) > 0
	default:
		return false
	}
}

// truthyAny 解释任意值为真假（对齐 Python bool() 常见分支）。
func truthyAny(v any) bool {
	switch val := v.(type) {
	case nil:
		return false
	case bool:
		return val
	case string:
		return val != ""
	case float64:
		return val != 0
	case int:
		return val != 0
	case int64:
		return val != 0
	default:
		return true
	}
}

// historyWorkerQueue 启动（如尚未启动）并返回当前写入队列。
func historyWorkerQueue() chan historyWriteItem {
	ensureHistoryWorker()
	historyWorkerMu.RLock()
	defer historyWorkerMu.RUnlock()
	return historyWriteQueue
}

// ensureHistoryWorker 启动异步写入 worker（单 goroutine，sync.Once 保证）。
func ensureHistoryWorker() {
	historyWorkerMu.Lock()
	defer historyWorkerMu.Unlock()
	historyWorkerOnce.Do(func() {
		historyWriteQueue = make(chan historyWriteItem, historyQueueSize)
		// 队列以参数传入，worker 不再读全局变量，重置后不会与新队列混淆
		go historyWorker(historyWriteQueue)
	})
}

// historyWorker 写入队列消费者。
func historyWorker(queue chan historyWriteItem) {
	for item := range queue {
		// 哨兵项：FlushHistoryQueue 发送的空项，跳过写入但确认完成
		if item.sessionID == "" && item.record == nil {
			if item.flushDone != nil {
				// flushDone 由 FlushHistoryQueue 创建：无缓冲，且等待方有超时。
				// 等待方超时后无人接收，直接发送会让整个 worker 永久阻塞，
				// 故用非阻塞投递（有等待方则收到，无等待方则丢弃确认）。
				select {
				case item.flushDone <- struct{}{}:
				default:
				}
			}
			continue
		}
		writeHistoryItem(item.sessionID, item.subagentID, item.record)
		// 10.7.2: 单条落盘回执（fork 推送前等待完成行写盘）
		if item.writeDone != nil {
			close(item.writeDone)
		}
	}
}

// writeHistoryItem 同步写入单条记录（持文件锁）。
// Python: session_history.py _write_item
func writeHistoryItem(sessionID, subagentID string, record map[string]any) {
	historyFileMu.Lock()
	defer historyFileMu.Unlock()

	if strings.TrimSpace(subagentID) != "" {
		writeSubagentHistoryItem(sessionID, subagentID, record)
		return
	}

	fpath := historyFilePath(sessionID)
	records, _ := readHistoryFile(fpath)
	records = append(records, record)

	if err := writeHistoryFile(fpath, records); err != nil {
		logger.Error(logComponent).Err(err).Str("session_id", sessionID).Msg("history  write failed")
	}
}

// writeSubagentHistoryItem 写入子代理历史分桶（legacy JSON 存在则追加 JSON，否则追加 JSONL 行）。
// Python: session_history.py _write_item 的 subagent 分支（:1249-1273）
func writeSubagentHistoryItem(sessionID, subagentID string, record map[string]any) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		sid = "default"
	}
	subID := strings.TrimSpace(subagentID)
	sessionDir, _, err := common.ResolveSessionDir(sid, GetSessionsDir())
	if err != nil || sessionDir == "" {
		logger.Warn(logComponent).Err(err).Str("session_id", sid).Str("subagent_id", subID).
			Msg("skip subagent history write: invalid session_id")
		return
	}
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		logger.Warn(logComponent).Err(err).Str("session_id", sid).Str("subagent_id", subID).
			Msg("skip subagent history write: create session dir failed")
		return
	}
	subDir := filepath.Join(sessionDir, "subagents", SubagentHistoryDirName(subID))
	legacyPath := filepath.Join(subDir, "history.json")
	if info, statErr := os.Stat(legacyPath); statErr == nil && !info.IsDir() {
		records, _ := readHistoryFileCompat(legacyPath)
		records = append(records, record)
		if err := writeHistoryFile(legacyPath, records); err != nil {
			logger.Error(logComponent).Err(err).Str("session_id", sid).Str("subagent_id", subID).
				Msg("subagent history write failed")
		}
		return
	}
	jsonlPath := filepath.Join(subDir, jsonlHistoryFileName)
	if err := appendHistoryJSONLRecord(jsonlPath, record); err != nil {
		logger.Error(logComponent).Err(err).Str("session_id", sid).Str("subagent_id", subID).
			Msg("subagent history write failed")
	}
}

// appendHistoryJSONLRecord 向 JSONL 文件追加一行记录（不转义 HTML，对齐 Python ensure_ascii=False）。
func appendHistoryJSONLRecord(path string, record map[string]any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	line, err := utils.MarshalNoEscape(record)
	if err != nil {
		return err
	}
	fh, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = fh.Close() }()
	if _, err := fh.Write(append(line, '\n')); err != nil {
		return err
	}
	return nil
}

// historyFilePath 返回 history.json 的完整路径。
// Python: _history_file(session_id) 使用 get_agent_sessions_dir()
func historyFilePath(sessionID string) string {
	dir := filepath.Join(GetSessionsDir(), sessionID)
	_ = os.MkdirAll(dir, 0o755)
	return filepath.Join(dir, "history.json")
}

// readHistoryFile 读取 history.json 全量记录。
func readHistoryFile(fpath string) ([]map[string]any, error) {
	data, err := os.ReadFile(fpath)
	if err != nil {
		if os.IsNotExist(err) {
			return []map[string]any{}, nil
		}
		return nil, err
	}
	if len(data) == 0 {
		return []map[string]any{}, nil
	}
	var records []map[string]any
	if err := json.Unmarshal(data, &records); err != nil {
		// Python: _read_history: 读取失败时 Warn 日志 + 返回空列表，不阻断主流程
		logger.Warn(logComponent).Err(err).Str("path", fpath).Msg("failed to read history.json, ignored and rebuilt")
		return []map[string]any{}, nil
	}
	return records, nil
}

// writeHistoryFile 写入 history.json 全量记录。
// 序列化对齐 Python json.dumps(history, ensure_ascii=False, indent=2)
// （session_history.py:103-105）：不转义 < > &（Go json.MarshalIndent 默认会把
// 它们写成 \u003c/\u003e/\u0026，导致 `</heartbeat_user_task>` 这类文案在文件里
// 变成转义串，人工排查/grep 都会踩坑）。统一走 utils.MarshalIndentNoEscape。
func writeHistoryFile(fpath string, records []map[string]any) error {
	data, err := utils.MarshalIndentNoEscape(records)
	if err != nil {
		return err
	}
	return os.WriteFile(fpath, data, 0o644)
}

// isSuccessfulCompactionPayload 判断 payload 是否表示成功的压缩。
// Python: _is_successful_compaction_payload(payload)
func isSuccessfulCompactionPayload(payload map[string]any) bool {
	if v, ok := payload["error"]; ok && v != nil {
		return false
	}
	status := ""
	if s, ok := payload["status"]; ok {
		status = strings.TrimSpace(strings.ToLower(fmt.Sprint(s)))
	}
	return status != "error" && status != "failed" && status != "skipped"
}

// compactStatsFromPayload 从 payload 中提取压缩统计字段。
// Python: _compact_stats_from_payload(payload)
func compactStatsFromPayload(payload map[string]any) map[string]any {
	stats := make(map[string]any)
	for _, key := range []string{"status", "phase", "processor", "model", "before", "after", "saved", "duration_ms"} {
		if v, ok := payload[key]; ok {
			stats[key] = v
		}
	}
	return stats
}
