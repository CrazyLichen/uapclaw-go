// 子代理事件投影、落史与并行批次顺序。
// Python 源：jiuwenswarm/server/runtime/agent_adapter/interface_deep.py
//   - _clear_subagent_progress_batch（:20850）
//   - _resolve_subagent_parallel_fields（:20857）
//   - _resolve_subagent_legacy_status（:20888）
//   - _project_subagent_updated_for_web（:20915）
//   - _persist_subagent_transcript_message（:20960）
//   - _persist_subagent_activity（:21073，后一个定义覆盖前一个）
//   - _persist_subagent_roster_history（:21045）
//   - _parse_stream_chunk 的 subagent_updated / subagent_message / subagent_activity 分支（:21319-21355）
package adapter

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	sessionmd "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// ──────────────────────────── 结构体 ────────────────────────────

// subagentProgressBatchStore 按父会话维护子代理并行批次的展示顺序。
// Python: JiuWenSwarmDeepAdapter._subagent_progress_batches + _subagent_progress_batches_lock
type subagentProgressBatchStore struct {
	// mu 互斥锁（对齐 Python _subagent_progress_batches_lock）
	mu sync.Mutex
	// batches 父会话标识 → 活动子代理顺序表
	batches map[string][]string
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// subagentSubtaskUpdateEvent 子代理花名册投影到前端的事件类型
	subagentSubtaskUpdateEvent = "chat.subtask_update"
	// subagentActivityEvent 子代理活动事件类型
	subagentActivityEvent = "chat.subagent_activity"
	// subagentInternalChannel 子代理历史记录的 channel_id
	subagentInternalChannel = "subagent"
)

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// subagentProgressBatches 全进程共享的并行批次顺序表。
	// Python: 类属性 _subagent_progress_batches（所有适配器实例共享）
	subagentProgressBatches = newSubagentProgressBatchStore()
)

// ──────────────────────────── 非导出函数 ────────────────────────────

// clearSubagentProgressBatch 清理指定父会话的并行批次顺序。
// Python: _clear_subagent_progress_batch（:20850）
func clearSubagentProgressBatch(parentSessionID string) {
	subagentProgressBatches.clear(parentSessionID)
}

// newSubagentProgressBatchStore 创建并行批次顺序表。
func newSubagentProgressBatchStore() *subagentProgressBatchStore {
	return &subagentProgressBatchStore{
		batches: make(map[string][]string),
	}
}

// clear 清理指定父会话的并行批次顺序。
// Python: _clear_subagent_progress_batch（:20850-20854）
func (s *subagentProgressBatchStore) clear(parentSessionID string) {
	if parentSessionID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.batches, parentSessionID)
}

// clearAll 清空所有父会话的并行批次顺序（测试隔离用）。
// Python: clear_subagent_progress_batches（:21571）
func (s *subagentProgressBatchStore) clearAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.batches = make(map[string][]string)
}

// resolveParallelFields 计算并行批次 index/total/is_parallel 并维护顺序表。
// Python: _resolve_subagent_parallel_fields（:20857-20886）
func (s *subagentProgressBatchStore) resolveParallelFields(parentSessionID, subagentID, legacyStatus string) (int, int, bool) {
	if parentSessionID == "" || subagentID == "" {
		return 0, 1, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	order, exists := s.batches[parentSessionID]
	if !exists {
		order = []string{}
		s.batches[parentSessionID] = order
	}
	if legacyStatus == "completed" || legacyStatus == "error" {
		index := stringSliceIndex(order, subagentID)
		if index < 0 {
			return 0, 1, false
		}
		total := len(order)
		if total < 1 {
			total = 1
		}
		order = append(append([]string{}, order[:index]...), order[index+1:]...)
		if len(order) == 0 {
			delete(s.batches, parentSessionID)
		} else {
			s.batches[parentSessionID] = order
		}
		return index, total, total > 1
	}
	if stringSliceIndex(order, subagentID) < 0 {
		order = append(order, subagentID)
		s.batches[parentSessionID] = order
	}
	index := stringSliceIndex(order, subagentID)
	total := len(order)
	return index, total, total > 1
}

// resolveSubagentParallelFields 包级入口（Python classmethod 语义）。
// Python: _resolve_subagent_parallel_fields
func resolveSubagentParallelFields(parentSessionID, subagentID, legacyStatus string) (int, int, bool) {
	return subagentProgressBatches.resolveParallelFields(parentSessionID, subagentID, legacyStatus)
}

// stringSliceIndex 查找字符串在切片中的下标（不存在返回 -1）。
func stringSliceIndex(items []string, target string) int {
	for i, item := range items {
		if item == target {
			return i
		}
	}
	return -1
}

// pyTruthy 对齐 Python `or` 的真值判断（nil/零值/空集合为假）。
func pyTruthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case int:
		return v != 0
	case int8:
		return v != 0
	case int16:
		return v != 0
	case int32:
		return v != 0
	case int64:
		return v != 0
	case uint:
		return v != 0
	case uint8:
		return v != 0
	case uint16:
		return v != 0
	case uint32:
		return v != 0
	case uint64:
		return v != 0
	case float32:
		return v != 0
	case float64:
		return v != 0
	case []any:
		return len(v) > 0
	case []string:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	default:
		return true
	}
}

// pyStringOr 对齐 Python `str(value or fallback)`。
func pyStringOr(value any, fallback string) string {
	if pyTruthy(value) {
		return pyString(value)
	}
	return fallback
}

// pyString 对齐 Python 常见标量的 str() 输出。
func pyString(value any) string {
	switch v := value.(type) {
	case nil:
		return "None"
	case bool:
		if v {
			return "True"
		}
		return "False"
	case string:
		return v
	default:
		return fmt.Sprint(v)
	}
}

// pyFloat 把数值转 float64（对齐 Python float(x) 数值分支）。
func pyFloat(value any) (float64, bool) {
	switch v := value.(type) {
	case int:
		return float64(v), true
	case int8:
		return float64(v), true
	case int16:
		return float64(v), true
	case int32:
		return float64(v), true
	case int64:
		return float64(v), true
	case uint:
		return float64(v), true
	case uint8:
		return float64(v), true
	case uint16:
		return float64(v), true
	case uint32:
		return float64(v), true
	case uint64:
		return float64(v), true
	case float32:
		return float64(v), true
	case float64:
		return v, true
	default:
		return 0, false
	}
}

// pyInt 对齐 Python int(x)，失败返回 0（对应上游 try/except ValueError/TypeError → 0）。
func pyInt(value any) int {
	switch v := value.(type) {
	case nil:
		return 0
	case bool:
		if v {
			return 1
		}
		return 0
	case int:
		return v
	case int8:
		return int(v)
	case int16:
		return int(v)
	case int32:
		return int(v)
	case int64:
		return int(v)
	case uint:
		return int(v)
	case uint64:
		return int(v)
	case float32:
		return int(v)
	case float64:
		return int(v)
	case string:
		parsed, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return 0
		}
		return parsed
	default:
		return 0
	}
}

// pythonTimeNow 当前 Unix 秒（对齐 Python time.time()）。
func pythonTimeNow() float64 {
	return float64(time.Now().UnixNano()) / 1e9
}

// projectionTimestamp 取 projection 的毫秒时间戳并转秒；缺失/0 时返回当前时间。
func projectionTimestamp(field any) float64 {
	if pyTruthy(field) {
		if ms, ok := pyFloat(field); ok {
			return ms / 1000
		}
	}
	return pythonTimeNow()
}

// resolveSubagentLegacyStatus 返回 Web SubtaskProgress 兼容状态与错误消息。
// Python: _resolve_subagent_legacy_status（:20888-20913）
func resolveSubagentLegacyStatus(projection map[string]any) (string, string) {
	status := pyStringOr(projection["status"], "running")
	closedReason := projection["closed_reason"]
	message := ""
	legacyStatus := "starting"
	if status == "closed" {
		if closedReason == "failed" {
			legacyStatus = "error"
			if errMap, ok := projection["error"].(map[string]any); ok {
				message = pyStringOr(errMap["message"], "")
			}
		} else {
			legacyStatus = "completed"
		}
	} else if status == "idle" {
		if projection["turn_outcome"] == "failed" {
			legacyStatus = "error"
			if errMap, ok := projection["error"].(map[string]any); ok {
				message = pyStringOr(errMap["message"], "")
			}
		} else {
			legacyStatus = "completed"
		}
	}
	return legacyStatus, message
}

// projectSubagentUpdatedForWeb 将 runtime subagent_updated 投影为 Web 帧（不覆盖 canonical status）。
// Python: _project_subagent_updated_for_web（:20915-20958）
func projectSubagentUpdatedForWeb(projection map[string]any) map[string]any {
	subagentID := pyStringOr(projection["subagent_id"], "")
	description := strings.TrimSpace(pyStringOr(projection["display_name"], ""))
	if description == "" {
		description = strings.TrimSpace(pyStringOr(projection["task_description"], ""))
	}
	if description == "" {
		description = subagentID
	}
	legacyStatus, message := resolveSubagentLegacyStatus(projection)

	parentSessionID := pyStringOr(projection["parent_session_id"], "")
	index, total, isParallel := resolveSubagentParallelFields(parentSessionID, subagentID, legacyStatus)

	// Python: {"event_type": "chat.subtask_update", **projection, ...}
	payload := map[string]any{"event_type": subagentSubtaskUpdateEvent}
	for k, v := range projection {
		payload[k] = v
	}
	payload["task_id"] = subagentID
	payload["description"] = description
	payload["content"] = description
	payload["legacy_status"] = legacyStatus
	payload["index"] = index
	payload["total"] = total
	payload["is_parallel"] = isParallel
	if message != "" {
		payload["message"] = message
	}
	if parentSessionID != "" {
		sessionUsage := sessionmd.GetSessionTokenUsage(parentSessionID)
		if revision, ok := pyFloat(sessionUsage["revision"]); ok && revision > 0 {
			payload["session_usage"] = sessionUsage
		}
	}
	return payload
}

// persistSubagentTranscriptMessage 将子代理对话消息投影写入父会话下子代理历史桶。
// Python: _persist_subagent_transcript_message（:20960-21001）
func persistSubagentTranscriptMessage(projection map[string]any) {
	parentSessionID := strings.TrimSpace(pyStringOr(projection["parent_session_id"], ""))
	subagentID := strings.TrimSpace(pyStringOr(projection["subagent_id"], ""))
	if parentSessionID == "" || subagentID == "" {
		return
	}
	seq := projection["seq"]
	requestID := subagentID
	if seq != nil {
		requestID = subagentID + ":" + pyString(seq)
	}
	role := pyStringOr(projection["role"], "assistant")
	eventType := strings.TrimSpace(pyStringOr(projection["event_type"], ""))
	content := pyStringOr(projection["content"], "")
	timestamp := projectionTimestamp(projection["at_ms"])

	extra := map[string]any{}
	if reasoning, ok := projection["reasoning_content"].(string); ok && strings.TrimSpace(reasoning) != "" {
		extra["reasoning_content"] = strings.TrimSpace(reasoning)
	}
	if phaseID := pyInt(projection["phase_id"]); phaseID > 0 {
		extra["phase_id"] = phaseID
	}
	if nested, ok := projection["extra"].(map[string]any); ok {
		for k, v := range nested {
			extra[k] = v
		}
	}
	extra["parent_session_id"] = parentSessionID
	if role != "assistant" {
		eventType = ""
	}
	sessionmd.AppendSubagentHistoryRecord(
		parentSessionID, subagentID, requestID, subagentInternalChannel,
		role, content, timestamp, eventType, extra, nil, "subagent",
	)
}

// persistSubagentActivity 将子代理活动投影写入父会话下子代理历史桶。
// Python: _persist_subagent_activity（:21073-21095，后一个定义覆盖前一个）
func persistSubagentActivity(projection map[string]any) {
	parentSessionID := strings.TrimSpace(pyStringOr(projection["parent_session_id"], ""))
	subagentID := strings.TrimSpace(pyStringOr(projection["subagent_id"], ""))
	if parentSessionID == "" || subagentID == "" {
		return
	}
	taskID := strings.TrimSpace(pyStringOr(projection["task_id"], ""))
	if taskID == "" {
		taskID = "turn"
	}
	seq := projection["seq"]
	var seqPart string
	if seq != nil {
		seqPart = pyString(seq)
	} else {
		seqPart = pyStringOr(projection["at_ms"], "0")
	}
	requestID := fmt.Sprintf("%s:activity:%s:%s", subagentID, taskID, seqPart)
	timestamp := projectionTimestamp(projection["at_ms"])
	activity := copyMap(projection)
	activity["parent_session_id"] = parentSessionID
	content := pyStringOr(projection["summary"], "")
	sessionmd.AppendSubagentHistoryRecord(
		parentSessionID, subagentID, requestID, subagentInternalChannel,
		"assistant", content, timestamp, subagentActivityEvent,
		map[string]any{"subagent_activity": activity}, nil, "subagent",
	)
}

// persistSubagentRosterHistory 将花名册更新投影写入父会话下子代理历史桶。
// Python: _persist_subagent_roster_history（:21045-21071）
func persistSubagentRosterHistory(projection, webPayload map[string]any) {
	parentSessionID := strings.TrimSpace(pyStringOr(projection["parent_session_id"], ""))
	subagentID := strings.TrimSpace(pyStringOr(projection["subagent_id"], ""))
	if parentSessionID == "" || subagentID == "" {
		return
	}
	updatedAtMs := projection["updated_at_ms"]
	if !pyTruthy(updatedAtMs) {
		updatedAtMs = projection["created_at_ms"]
	}
	timestamp := pythonTimeNow()
	if pyTruthy(updatedAtMs) {
		if ms, ok := pyFloat(updatedAtMs); ok {
			timestamp = ms / 1000
		}
	}
	requestID := "subagent-roster-" + subagentID
	if revision, exists := projection["revision"]; exists && revision != nil {
		requestID = requestID + ":" + pyString(revision)
	}
	content := pyStringOr(webPayload["description"], subagentID)
	sessionmd.AppendSubagentHistoryRecord(
		parentSessionID, subagentID, requestID, subagentInternalChannel,
		"assistant", content, timestamp, subagentSubtaskUpdateEvent,
		webPayload, nil, "subagent",
	)
}

// handleSubagentStreamEvent 处理父会话流中的三类子代理 chunk。
// Python: _parse_stream_chunk 的 SUBAGENT_UPDATED/MESSAGE/ACTIVITY 分支（:21319-21355）
func (d *DeepAdapter) handleSubagentStreamEvent(
	_ context.Context,
	payload map[string]any,
	chunkType, sessionID string,
	_ *schema.AgentRequest,
	emitChunk func(map[string]any),
) {
	switch chunkType {
	case "subagent_updated":
		projection, ok := payload["subagent_updated"].(map[string]any)
		if !ok {
			return
		}
		webPayload := projectSubagentUpdatedForWeb(projection)
		persistSubagentRosterHistory(projection, webPayload)
		if emitChunk != nil {
			emitChunk(webPayload)
		}
	case "subagent_message":
		projection, ok := payload["subagent_message"].(map[string]any)
		if !ok {
			return
		}
		persistSubagentTranscriptMessage(projection)
	case "subagent_activity":
		projection, ok := payload["subagent_activity"].(map[string]any)
		if !ok {
			return
		}
		persistProjection := copyMap(projection)
		parentSessionID := strings.TrimSpace(pyStringOr(persistProjection["parent_session_id"], ""))
		if parentSessionID == "" {
			parentSessionID = strings.TrimSpace(sessionID)
		}
		if parentSessionID != "" {
			persistProjection["parent_session_id"] = parentSessionID
		}
		persistSubagentActivity(persistProjection)
		emitted := map[string]any{"event_type": subagentActivityEvent}
		for k, v := range projection {
			emitted[k] = v
		}
		if emitChunk != nil {
			emitChunk(emitted)
		}
	}
}
