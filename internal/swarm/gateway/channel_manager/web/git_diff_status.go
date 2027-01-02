// Git diff 事件字典辅助函数（从 AgentServer 已序列化的 diff status 构造事件格式）。
// Python: gateway/channel_manager/web/git_diff_status.py
package web

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// fileEntryToDictNoHunks 将已序列化的文件条目 map 转换为不含 hunk 的事件格式。
// Python: file_entry_to_dict_no_hunks
func fileEntryToDictNoHunks(entry map[string]any) map[string]any {
	status, ok := entry["status"]
	if !ok {
		status = "modified"
	}
	changeType, ok := entry["change_type"]
	if !ok {
		changeType = gitPyGet(entry, "status", "modified")
	}
	return map[string]any{
		"file_path":       gitPyGet(entry, "file_path", ""),
		"status":          status,
		"change_type":     changeType,
		"lines_added":     gitPyGet(entry, "lines_added", 0),
		"lines_removed":   gitPyGet(entry, "lines_removed", 0),
		"is_binary":       gitPyGet(entry, "is_binary", false),
		"is_new_file":     gitPyGet(entry, "is_new_file", false),
		"is_deleted_file": gitPyGet(entry, "is_deleted_file", false),
		"is_untracked":    gitPyGet(entry, "is_untracked", false),
		"is_large_file":   gitPyGet(entry, "is_large_file", false),
		"is_truncated":    gitPyGet(entry, "is_truncated", false),
		"hunks":           []any{},
	}
}

// fileMapToDictNoHunks 批量转换文件映射：去除 hunk，过滤非 dict 条目。
// Python: file_map_to_dict_no_hunks
func fileMapToDictNoHunks(filesDict map[string]any) map[string]any {
	result := map[string]any{}
	if len(filesDict) == 0 {
		return result
	}
	for path, entry := range filesDict {
		entryMap, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		result[path] = fileEntryToDictNoHunks(entryMap)
	}
	return result
}

// extractFilesFromStatus 从已序列化的 diff status 中提取指定 source 的 files 映射。
// Python: extract_files_from_status
func extractFilesFromStatus(statusDict map[string]any, source string) map[string]any {
	var entry map[string]any
	switch source {
	case "current":
		entry = gitStatusSection(statusDict, "current")
	case "last_turn":
		entry = gitStatusSection(statusDict, "last_turn")
	default:
		return nil
	}
	if entry == nil {
		return nil
	}
	raw, exists := entry["files"]
	if !exists || raw == nil {
		return nil
	}
	files, _ := raw.(map[string]any)
	return files
}

// buildSummaryEntry 构造 summary 事件中的 current 条目（files 固定 {}）。
// Python: build_summary_entry
func buildSummaryEntry(current map[string]any) map[string]any {
	if len(current) == 0 {
		return nil
	}
	return map[string]any{
		"kind":            gitPyGet(current, "kind", "working_tree"),
		"is_dirty":        gitPyGet(current, "is_dirty", false),
		"stats":           gitPyGet(current, "stats", map[string]any{}),
		"files":           map[string]any{},
		"files_truncated": gitPyBool(gitPyGet(current, "files_truncated", false)),
		"files_limit":     gitPyInt(gitFalsyToZero(gitPyGet(current, "files_limit", 0))),
	}
}

// buildTurnSummaryEntry 构造 summary 事件中的 last_turn 条目（files 固定 {}）。
// Python: build_turn_summary_entry
func buildTurnSummaryEntry(lastTurn map[string]any) map[string]any {
	if len(lastTurn) == 0 {
		return nil
	}
	return map[string]any{
		"kind":                 gitPyGet(lastTurn, "kind", "conversation_turn"),
		"change_set_id":        gitPyGet(lastTurn, "change_set_id", ""),
		"turn_index":           gitPyGet(lastTurn, "turn_index", 0),
		"request_id":           gitPyGet(lastTurn, "request_id", ""),
		"assistant_message_id": gitPyGet(lastTurn, "assistant_message_id", ""),
		"user_message_id":      gitPyGet(lastTurn, "user_message_id", ""),
		"status":               gitPyGet(lastTurn, "status", "completed"),
		"stats":                gitPyGet(lastTurn, "stats", map[string]any{}),
		"files":                map[string]any{},
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// gitStatusSection 读取 status_dict 下的 current/last_turn 段。
// Python: `(status_dict.get("current") or {})` 语义——缺失/None/空 dict 返回 nil。
func gitStatusSection(statusDict map[string]any, key string) map[string]any {
	raw, exists := statusDict[key]
	if !exists || raw == nil {
		return nil
	}
	section, ok := raw.(map[string]any)
	if !ok || len(section) == 0 {
		return nil
	}
	return section
}

// gitPyGet 对应 Python dict.get(key, default)：仅键缺失时返回 default。
func gitPyGet(m map[string]any, key string, def any) any {
	if m == nil {
		return def
	}
	if v, exists := m[key]; exists {
		return v
	}
	return def
}

// gitPyTruthy 按 Python 真值判定（None/False/0/空串/空容器为假）。
func gitPyTruthy(v any) bool {
	switch val := v.(type) {
	case nil:
		return false
	case bool:
		return val
	case int:
		return val != 0
	case int64:
		return val != 0
	case float64:
		return val != 0
	case string:
		return val != ""
	case []any:
		return len(val) > 0
	case map[string]any:
		return len(val) > 0
	default:
		return true
	}
}

// gitPyBool 对应 Python bool(x)。
func gitPyBool(v any) bool {
	return gitPyTruthy(v)
}

// gitPyInt 对应 Python int(x)（bool→0/1；float 截断；字符串数字解析；失败回退 0）。
func gitPyInt(v any) int {
	switch val := v.(type) {
	case bool:
		if val {
			return 1
		}
		return 0
	case int:
		return val
	case int64:
		return int(val)
	case float64:
		if math.IsNaN(val) || math.IsInf(val, 0) {
			return 0
		}
		return int(val)
	case string:
		text := strings.TrimSpace(val)
		if n, err := strconv.Atoi(text); err == nil {
			return n
		}
		if f, err := strconv.ParseFloat(text, 64); err == nil {
			return int(f)
		}
		return 0
	default:
		return 0
	}
}

// gitFalsyToZero 对应 Python `value or 0`。
func gitFalsyToZero(v any) any {
	if !gitPyTruthy(v) {
		return 0
	}
	return v
}

// gitStrOrEmpty 对应 Python `str(value or "")`。
func gitStrOrEmpty(v any) string {
	if !gitPyTruthy(v) {
		return ""
	}
	return gitStr(v)
}

// gitStr 对应 Python str(value)。
func gitStr(v any) string {
	switch val := v.(type) {
	case string:
		return val
	case bool:
		if val {
			return "True"
		}
		return "False"
	case int:
		return strconv.Itoa(val)
	case int64:
		return strconv.FormatInt(val, 10)
	case float64:
		return strconv.FormatFloat(val, 'f', -1, 64)
	case nil:
		return "None"
	default:
		return fmt.Sprintf("%v", v)
	}
}
