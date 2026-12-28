package server

import (
	"fmt"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/uapclaw/uapclaw-go/internal/common/utils"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// historyWireStringLimit 单个字符串字段的 wire 上限（16KB）。
	historyWireStringLimit = 16 * 1024
	// historyWireMetadataStringLimit 元数据标量字段的 wire 上限（256B）。
	historyWireMetadataStringLimit = 256
	// historyWireListLimit 列表字段保留元素上限。
	historyWireListLimit = 100
	// historyWireDepthLimit 递归深度上限。
	historyWireDepthLimit = 8
	// historyWireRecordMaxBytes 单条记录 wire 预算（64KB）。
	historyWireRecordMaxBytes = 64 * 1024
	// historyWireRecordPartBytes chat.final 切片时每片 content 字节预算（32KB）。
	historyWireRecordPartBytes = 32 * 1024
	// historyWireTruncateSuffix 截断后缀。
	historyWireTruncateSuffix = " [truncated]"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// historySplitEventTypes 仅这些 event_type 走流式切片。
// Python: _HISTORY_SPLIT_EVENT_TYPES（wire_truncate.py:42）。
var historySplitEventTypes = map[string]bool{"chat.final": true}

// historyCollapseKeepKeys 超大记录折叠时保留的元数据键。
// Python: _HISTORY_COLLAPSE_KEEP_KEYS（wire_truncate.py:112-131）。
var historyCollapseKeepKeys = map[string]bool{
	"id": true, "role": true, "request_id": true, "channel_id": true,
	"session_id": true, "timestamp": true, "event_type": true, "mode": true,
	"member_name": true, "member_id": true, "source_member": true, "name": true,
	"status": true, "goal_id": true, "is_goal_objective_message": true,
	"is_goal_completed_message": true, "evidence": true, "agent_template_name": true,
}

// historyCollapseEventKeepKeys event 子对象折叠时保留的键。
var historyCollapseEventKeepKeys = []string{
	"type", "member_id", "task_id", "id", "status", "new_status", "team_id",
}

// historyRecordFallbackSeq 无 id/request_id 时生成唯一 record_id 的序列号。
var historyRecordFallbackSeq atomic.Uint64

// ──────────────────────────── 导出函数 ────────────────────────────

// sanitizeHistoryRecordForWire 裁剪单条历史记录至 wire 安全形态。
// Python: _sanitize_history_record_for_wire（wire_truncate.py:254-264）：
// 字符串 ≤16KB / 列表 ≤100 / 深度 ≤8；mcp_app 块原样保留；整体 >64KB 折叠为
// 元数据 stub（content 512 + truncated=true）。
func sanitizeHistoryRecordForWire(record any) map[string]any {
	recordMap, ok := record.(map[string]any)
	if !ok {
		return map[string]any{
			"content":   sanitizeHistoryWireValue(record, 0),
			"truncated": true,
		}
	}
	sanitized := sanitizeHistoryWireValue(recordMap, 0)
	sanitizedMap, ok := sanitized.(map[string]any)
	if !ok {
		return map[string]any{
			"content":   fmt.Sprint(sanitized),
			"truncated": true,
		}
	}
	restoreMcpAppBlock(recordMap, sanitizedMap)
	if jsonWireSize(sanitizedMap) <= historyWireRecordMaxBytes {
		return sanitizedMap
	}
	return collapseOversizedHistoryRecord(sanitizedMap)
}

// splitHistoryRecordForStream 把单条 record 切成 history.get 流式响应帧。
// Python: split_history_record_for_stream（wire_truncate.py:267-343）。
// 仅 chat.final 且 content 非空字符串走切片；其余走 sanitize 单帧。
// partBytes 可选（默认 32KB）。
func splitHistoryRecordForStream(record any, partBytes ...int) []map[string]any {
	eventType := ""
	if recordMap, ok := record.(map[string]any); ok {
		eventType, _ = recordMap["event_type"].(string)
	}
	if !historySplitEventTypes[eventType] {
		return []map[string]any{sanitizeHistoryRecordForWire(record)}
	}
	recordMap, ok := record.(map[string]any)
	if !ok {
		return []map[string]any{sanitizeHistoryRecordForWire(record)}
	}
	content, ok := recordMap["content"].(string)
	if !ok || content == "" {
		return []map[string]any{sanitizeHistoryRecordForWire(record)}
	}

	metadata := make(map[string]any, len(recordMap))
	for key, value := range recordMap {
		if key == "content" {
			continue
		}
		metadata[key] = sanitizeHistoryWireValue(value, 0)
	}
	full := make(map[string]any, len(metadata)+1)
	for key, value := range metadata {
		full[key] = value
	}
	full["content"] = content
	if jsonWireSize(full) <= historyWireRecordMaxBytes {
		return []map[string]any{full}
	}

	recordID := ""
	if id, ok := full["id"].(string); ok && id != "" {
		recordID = id
	} else if reqID, ok := full["request_id"].(string); ok && reqID != "" {
		recordID = reqID
	}
	if recordID == "" {
		recordID = fmt.Sprintf("hist-%d", historyRecordFallbackSeq.Add(1))
	}

	partLimit := historyWireRecordPartBytes
	if len(partBytes) > 0 && partBytes[0] > 0 {
		partLimit = partBytes[0]
	}
	charsPerPart := partLimit / 4
	if charsPerPart < 256 {
		charsPerPart = 256
	}
	runes := []rune(content)
	total := (len(runes) + charsPerPart - 1) / charsPerPart
	if total < 1 {
		total = 1
	}
	chunks := make([]map[string]any, 0, total)
	for idx := 0; idx < total; idx++ {
		start := idx * charsPerPart
		end := start + charsPerPart
		if end > len(runes) {
			end = len(runes)
		}
		chunk := make(map[string]any, len(metadata)+2)
		for key, value := range metadata {
			chunk[key] = value
		}
		chunk["content"] = string(runes[start:end])
		chunk["_part"] = map[string]any{
			"record_id":   recordID,
			"part_idx":    idx,
			"total_parts": total,
		}
		chunks = append(chunks, chunk)
	}
	return chunks
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// jsonWireSize 值的 JSON wire 编码 UTF-8 字节数。
// Python: _json_wire_size（wire_truncate.py:140-146）。
func jsonWireSize(value any) int {
	if data, err := utils.MarshalNoEscape(value); err == nil {
		return len(data)
	}
	return len([]byte(fmt.Sprint(value)))
}

// truncateStringByBytes 按 UTF-8 字节截断字符串并追加 [truncated] 后缀。
// Python: _truncate_string_by_bytes（wire_truncate.py:155-166）：不截断半个字符。
func truncateStringByBytes(value string, maxBytes int) string {
	if len(value) <= maxBytes {
		return value
	}
	suffixBytes := len(historyWireTruncateSuffix)
	budget := maxBytes - suffixBytes
	if budget < 0 {
		budget = 0
	}
	raw := []byte(value)
	end := 0
	for end < budget && end < len(raw) {
		_, size := utf8.DecodeRune(raw[end:])
		if size == 0 || end+size > budget {
			break
		}
		end += size
	}
	return string(raw[:end]) + historyWireTruncateSuffix
}

// compactWireMetadataValue 压缩元数据标量为短 wire-safe 值。
// Python: _compact_wire_metadata_value（wire_truncate.py:169-175）。
func compactWireMetadataValue(value any) any {
	switch v := value.(type) {
	case string:
		return truncateStringByBytes(v, historyWireMetadataStringLimit)
	case bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return v
	case nil:
		return nil
	default:
		return truncateStringByBytes(fmt.Sprint(v), historyWireMetadataStringLimit)
	}
}

// sanitizeHistoryWireValue 递归限制值：字符串/列表长度/递归深度。
// Python: _sanitize_history_wire_value（wire_truncate.py:178-203）。
func sanitizeHistoryWireValue(value any, depth int) any {
	if depth > historyWireDepthLimit {
		return "<truncated>"
	}
	switch v := value.(type) {
	case string:
		return truncateStringByBytes(v, historyWireStringLimit)
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[fmt.Sprint(key)] = sanitizeHistoryWireValue(item, depth+1)
		}
		return out
	case []any:
		limit := len(v)
		if limit > historyWireListLimit {
			limit = historyWireListLimit
		}
		out := make([]any, limit)
		for i := 0; i < limit; i++ {
			out[i] = sanitizeHistoryWireValue(v[i], depth+1)
		}
		return out
	case []map[string]any:
		limit := len(v)
		if limit > historyWireListLimit {
			limit = historyWireListLimit
		}
		out := make([]any, limit)
		for i := 0; i < limit; i++ {
			out[i] = sanitizeHistoryWireValue(v[i], depth+1)
		}
		return out
	default:
		return value
	}
}

// collapseOversizedHistoryRecord 把超大记录折叠为元数据 stub + 短 content。
// Python: _collapse_oversized_history_record（wire_truncate.py:206-224）。
func collapseOversizedHistoryRecord(record map[string]any) map[string]any {
	collapsed := make(map[string]any)
	for key, value := range record {
		if historyCollapseKeepKeys[key] {
			collapsed[key] = sanitizeHistoryWireValue(value, 0)
		}
	}
	if content, ok := record["content"].(string); ok && strings.TrimSpace(content) != "" {
		collapsed["content"] = truncateStringByBytes(content, 512)
	}
	if event, ok := record["event"].(map[string]any); ok {
		eventOut := make(map[string]any)
		for _, key := range historyCollapseEventKeepKeys {
			if value, exists := event[key]; exists {
				eventOut[key] = sanitizeHistoryWireValue(value, 0)
			}
		}
		collapsed["event"] = eventOut
	}
	collapsed["truncated"] = true
	return collapsed
}

// restoreMcpAppBlock 保留 raw_output.mcp_app 块字节不变（app 结构化数据不可裁剪）。
// Python: _restore_mcp_app_block（wire_truncate.py:241-251）。
func restoreMcpAppBlock(original, sanitized map[string]any) {
	rawOutput, ok := original["raw_output"].(map[string]any)
	if !ok {
		return
	}
	block, ok := rawOutput["mcp_app"].(map[string]any)
	if !ok {
		return
	}
	sanitizedRaw, ok := sanitized["raw_output"].(map[string]any)
	if !ok {
		return
	}
	sanitizedRaw["mcp_app"] = block
}
