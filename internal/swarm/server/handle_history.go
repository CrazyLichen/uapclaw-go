package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
	serverutils "github.com/uapclaw/uapclaw-go/internal/swarm/server/utils"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// historyCursorPageSize cursor 协议页大小与 limit 上限（Python _HISTORY_PAGE_SIZE=50，
	// wire_truncate.py:33；Go 既有 page_idx 分页 20 为历史行为，维持不变）
	historyCursorPageSize = 50
	// historyPageSize 历史记录每页大小，对齐 Python _HISTORY_PAGE_SIZE（50）
	historyPageSize = 50
	// historyNotFoundError 历史不可用时的错误文案。
	// 这是**协议约定串**，不是给人看的说明文字：Web 前端按它做白名单过滤
	// （frontend/src/hooks/useWebSocket.ts:1566 用 includes 判定后静默吞掉，
	// 因为「新会话尚无 history.json」是正常态）。一旦翻译成中文，白名单失配，
	// 界面就会把正常态渲染成红色错误。必须与 Python
	// agent_ws_server.py 的 "invalid page_idx or session history not found" 逐字一致。
	historyNotFoundError = "invalid page_idx or session history not found"
)

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// restorableAssistantEventTypes 可恢复的助手事件类型集合。
	// Python: _HISTORY_RESTORABLE_ASSISTANT_EVENT_TYPES（wire_truncate.py:84-110）。
	restorableAssistantEventTypes = map[string]bool{
		"chat.reasoning":           true,
		"chat.final":               true,
		"chat.tool_call":           true,
		"chat.tool_result":         true,
		"chat.subtask_update":      true,
		"chat.subagent_activity":   true,
		"chat.usage_summary":       true,
		"chat.file":                true,
		"chat.ask_user_question":   true,
		"chat.ask_user_answer":     true,
		"chat.error":               true,
		"team.message":             true,
		"context.usage":            true,
		"context.compact_boundary": true,
		"context.compact_summary":  true,
		"context.rewind_summary":   true,
	}
)

// ──────────────────────────── 非导出函数 ────────────────────────────

// isRestorableHistoryRecord 判断历史记录是否可恢复，对齐 Python _is_restorable_history_record。
// 规则：
//   - record 非 dict → false
//   - role=="user" → content 非空字符串
//   - event_type 存在 → event_type 在 restorableAssistantEventTypes 中
//   - event_type 不存在 → content 非空字符串
func isRestorableHistoryRecord(record map[string]any) bool {
	role, _ := record["role"].(string)
	content, _ := record["content"].(string)
	hasContent := strings.TrimSpace(content) != ""
	hasMedia := isNonEmptySlice(record["media_items"]) || isNonEmptySlice(record["mediaItems"])
	if files, ok := record["files"].(map[string]any); ok {
		hasMedia = hasMedia || isNonEmptySlice(files["uploaded_images"])
	}

	if role == "user" {
		mode, _ := record["mode"].(string)
		if schema.IsTeamMode(mode) {
			channelID, _ := record["channel_id"].(string)
			if channelID != "web" && channelID != "tui" {
				return false
			}
		}
		return hasContent || hasMedia
	}

	// 检查 event_type
	eventType, hasEventType := record["event_type"].(string)
	if !hasEventType || eventType == "" {
		// 无 event_type 时，需要 content 非空
		return hasContent
	}

	// 有 event_type 时，判断是否在可恢复集合中
	return restorableAssistantEventTypes[eventType]
}

// isNonEmptySlice 判断值是否为非空列表（对齐 Python isinstance(v,list) and bool(v)）。
func isNonEmptySlice(value any) bool {
	if value == nil {
		return false
	}
	rv := reflect.ValueOf(value)
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		return rv.Len() > 0
	default:
		return false
	}
}

// getConversationHistory 获取会话历史记录，对齐 Python get_conversation_history。
// 流程：校验参数 → 校验历史存在 → 读取（JSONL/legacy JSON，支持 subagent）→
// 过滤可恢复记录 → 倒序 → 按 page_idx(1-indexed) 和 historyPageSize 分页。
// 返回 nil 表示参数无效或主会话历史不存在/解析失败；子代理历史不存在时按 Python
// 返回空消息页（total_pages=1 + subagent_id）。
func getConversationHistory(sessionID string, pageIdx int, subagentID string) map[string]any {
	// 1. 校验 session_id / page_idx
	if strings.TrimSpace(sessionID) == "" {
		return nil
	}
	if pageIdx <= 0 {
		return nil
	}
	sid := strings.TrimSpace(sessionID)
	normalizedSubagent := strings.TrimSpace(subagentID)

	// 2. 历史存在性校验（Python: history_exists）
	if normalizedSubagent != "" {
		if !session.HistoryExists(sid, normalizedSubagent) {
			return map[string]any{
				"messages":    []map[string]any{},
				"total_pages": 1,
				"page_idx":    pageIdx,
				"subagent_id": normalizedSubagent,
			}
		}
	} else if !session.HistoryExists(sid, "") {
		return nil
	}

	// 3. 读取记录（Python: load_history_records；解析失败返回 None）
	raw, err := session.ReadHistoryRecordsFor(sid, normalizedSubagent)
	if err != nil {
		return nil
	}

	// 4. 过滤可恢复记录
	restorable := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if isRestorableHistoryRecord(item) {
			restorable = append(restorable, item)
		}
	}

	// 5. 计算分页（total_pages = max(1, ceil(total / page_size))）
	total := len(restorable)
	totalPages := int(math.Ceil(float64(total) / float64(historyPageSize)))
	if totalPages < 1 {
		totalPages = 1
	}
	if pageIdx > totalPages {
		return nil
	}

	// 6. 倒序 + 分页
	ordered := make([]map[string]any, total)
	for i, item := range restorable {
		ordered[total-1-i] = item
	}
	start := (pageIdx - 1) * historyPageSize
	end := start + historyPageSize
	if end > total {
		end = total
	}
	pageMessages := ordered[start:end]

	result := map[string]any{
		"messages":    pageMessages,
		"total_pages": totalPages,
		"page_idx":    pageIdx,
	}
	if normalizedSubagent != "" {
		result["subagent_id"] = normalizedSubagent
	}
	return result
}

// handleHistoryGet 处理 history.get 非流式请求，对齐 Python _handle_history_get。
// 非流式整页塞进单个 wire 帧：所有通道统一走 sanitizeHistoryRecordForWire 裁剪。
func (s *AgentServer) handleHistoryGet(_ context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	// 1. 解析 params（缺失但类型错误由 unmarshal 失败兜底为 0/空；page_idx 不再默认 1，
	//    与 Python get_conversation_history 对无效 page_idx 返回 None 一致）
	var params struct {
		SessionID  string `json:"session_id"`
		PageIdx    int    `json:"page_idx"`
		SubagentID string `json:"subagent_id"`
	}
	if request.Params != nil {
		if err := json.Unmarshal(request.Params, &params); err != nil {
			logger.Warn(logComponent).
				Err(err).
				Str("request_id", request.RequestID).
				Msg("history.get failed to parse params")
		}
	}

	// 2. 调用 getConversationHistory
	data := getConversationHistory(params.SessionID, params.PageIdx, params.SubagentID)
	if data == nil {
		// Python: ok=False, payload={"error": "invalid page_idx or session history not found"}
		return schema.NewAgentResponse(request.RequestID, request.ChannelID,
			schema.WithResponseOK(false),
			schema.WithPayload(map[string]any{"error": historyNotFoundError}),
		), nil
	}

	// 3. 逐条 sanitize（仅保留对象记录，与 Python list comprehension 一致）
	if messages, ok := data["messages"].([]map[string]any); ok {
		sanitized := make([]map[string]any, 0, len(messages))
		for _, record := range messages {
			sanitized = append(sanitized, sanitizeHistoryRecordForWire(record))
		}
		data["messages"] = sanitized
	}

	return schema.NewAgentResponse(request.RequestID, request.ChannelID,
		schema.WithPayload(data),
	), nil
}

// handleHistoryGetStream 处理 history.get 流式请求，对齐 Python _handle_history_get_stream。
// 调用 getConversationHistory 获取数据，按通道裁剪（web 切片 / 其他 sanitize），
// 逐条发送 AgentResponseChunk（event_type=history.message），首屏补 todo.updated
// 快照，最后发送 done chunk（主会话带 session_usage）。
func (s *AgentServer) handleHistoryGetStream(_ context.Context, request *schema.AgentRequest) ([]*schema.AgentResponseChunk, error) {
	// 1. 解析 params
	var params struct {
		SessionID  string          `json:"session_id"`
		PageIdx    int             `json:"page_idx"`
		Cursor     json.RawMessage `json:"cursor"`
		Limit      int             `json:"limit"`
		SubagentID string          `json:"subagent_id"`
	}
	if request.Params != nil {
		if err := json.Unmarshal(request.Params, &params); err != nil {
			logger.Warn(logComponent).
				Err(err).
				Str("request_id", request.RequestID).
				Msg("history.get stream failed to parse params")
		}
	}

	// 2. cursor 协议判定（Python :8591 cursor_protocol = "cursor" in params——
	// 按 key 存在判定，null 也算；Gateway/查询串可能把 null 丢成空串：视作首页）
	cursorGiven := len(params.Cursor) > 0
	requestCursor := ""
	if cursorGiven {
		cursorRaw := strings.TrimSpace(string(params.Cursor))
		cursorRaw = strings.Trim(cursorRaw, `"`)
		if cursorRaw == "null" {
			cursorRaw = ""
		}
		requestCursor = cursorRaw
	}

	if cursorGiven {
		return s.handleHistoryGetStreamCursor(request, params.SessionID, requestCursor, params.Limit, params.SubagentID)
	}

	// 3. 旧 page_idx 协议（Python get_conversation_history 分支）
	data := getConversationHistory(params.SessionID, params.PageIdx, params.SubagentID)
	if data == nil {
		// 参数无效或文件不存在，发送错误 chunk
		// 文案必须是英文协议串（见 historyNotFoundError）：前端靠它识别「新会话正常态」
		chunk := schema.NewAgentResponseChunk(request.RequestID, request.ChannelID,
			map[string]any{
				"event_type": "chat.error",
				"error":      historyNotFoundError,
			},
			schema.WithChunkIsComplete(true),
		)
		return []*schema.AgentResponseChunk{chunk}, nil
	}

	// 4. 提取数据
	messages, _ := data["messages"].([]map[string]any)
	totalPages, _ := data["total_pages"].(int)
	pageIdx, _ := data["page_idx"].(int)
	responseSubagentID, _ := data["subagent_id"].(string)
	if responseSubagentID == "" {
		responseSubagentID = params.SubagentID
	}

	// 5. 逐条发送 history.message（web 通道切片，其他通道 sanitize 单帧）
	chunks := make([]*schema.AgentResponseChunk, 0, len(messages)+2)
	for _, item := range messages {
		for _, chunkRecord := range historyRecordsForStream(item, request.ChannelID) {
			chunk := schema.NewAgentResponseChunk(request.RequestID, request.ChannelID,
				map[string]any{
					"event_type":   "history.message",
					"message":      chunkRecord,
					"session_id":   params.SessionID,
					"subagent_id":  responseSubagentID,
					"total_pages":  totalPages,
					"page_idx":     pageIdx,
					"cursor":       nil,
					"next_cursor":  nil,
					"has_more":     false,
					"snapshot_id":  nil,
					"snapshot_end": 0,
				},
				schema.WithChunkIsComplete(false),
			)
			chunks = append(chunks, chunk)
		}
	}

	// 6. 首屏（page_idx=1）补 todo.updated 快照
	if params.PageIdx == 1 && strings.TrimSpace(params.SessionID) != "" {
		sid := strings.TrimSpace(params.SessionID)
		chunks = append(chunks, schema.NewAgentResponseChunk(request.RequestID, request.ChannelID,
			map[string]any{
				"event_type": "todo.updated",
				"todos":      loadHistoryTodoSnapshot(sid),
				"session_id": sid,
			},
			schema.WithChunkIsComplete(false),
		))
	}

	// 7. 完成消息块（主会话带累计 session_usage）
	donePayload := map[string]any{
		"event_type":   "history.message",
		"status":       "done",
		"session_id":   params.SessionID,
		"subagent_id":  responseSubagentID,
		"total_pages":  totalPages,
		"page_idx":     pageIdx,
		"cursor":       nil,
		"next_cursor":  nil,
		"has_more":     false,
		"snapshot_id":  nil,
		"snapshot_end": 0,
	}
	if strings.TrimSpace(params.SubagentID) == "" && strings.TrimSpace(params.SessionID) != "" {
		if usage := historySessionUsageForDone(strings.TrimSpace(params.SessionID)); usage != nil {
			donePayload["session_usage"] = usage
		}
	}
	doneChunk := schema.NewAgentResponseChunk(request.RequestID, request.ChannelID,
		donePayload,
		schema.WithChunkIsComplete(true),
	)
	chunks = append(chunks, doneChunk)
	return chunks, nil
}

// historyRecordsForStream 按通道裁剪单条记录：web 走切片（_part 重组），
// 其他通道走 sanitize 单帧。Python: handlers/session.py handle_history_get_stream。
func historyRecordsForStream(record map[string]any, channelID string) []map[string]any {
	if channelID == "web" {
		return splitHistoryRecordForStream(record)
	}
	return []map[string]any{sanitizeHistoryRecordForWire(record)}
}

// loadHistoryTodoSnapshot 读取会话待办快照（元数据定位 project_dir/work_mode/mode）。
func loadHistoryTodoSnapshot(sessionID string) []map[string]any {
	meta := session.GetSessionMetadata(sessionID)
	projectDir, workMode, mode := "", "", ""
	if meta != nil {
		if s, ok := meta["project_dir"].(string); ok {
			projectDir = strings.TrimSpace(s)
		}
		if s, ok := meta["work_mode"].(string); ok {
			workMode = s
		}
		if s, ok := meta["mode"].(string); ok {
			mode = s
		}
	}
	return serverutils.LoadTodoSnapshotForFrontend(sessionID, projectDir, workMode, mode)
}

// historySessionUsageForDone 读取累计用量快照（仅 revision>0 时附带）。
func historySessionUsageForDone(sessionID string) map[string]any {
	usage := session.GetSessionTokenUsage(sessionID)
	if usage == nil {
		return nil
	}
	revision, ok := usage["revision"].(int)
	if !ok || revision <= 0 {
		return nil
	}
	return usage
}

// handleHistoryGetStreamCursor cursor 协议流式响应。
// Python: _handle_history_get_stream cursor 分支（:8591-8643）+
// handlers/session.py:1281-1390（帧字段/通道裁剪/首屏 todo.updated/error 帧/done 帧）。
func (s *AgentServer) handleHistoryGetStreamCursor(
	request *schema.AgentRequest, sessionID, requestCursor string, limit int, subagentID string,
) ([]*schema.AgentResponseChunk, error) {
	// Python: limit 上限 _HISTORY_PAGE_SIZE（agent_ws_server.py:13465-13468）
	if limit <= 0 || limit > historyCursorPageSize {
		limit = historyCursorPageSize
	}
	data, err := getConversationHistoryCursor(sessionID, requestCursor, limit, subagentID)
	if err != nil {
		// Python :8602-8626 错误帧：status=error + INVALID_HISTORY_CURSOR /
		// HISTORY_SNAPSHOT_CHANGED（前端 historyRestore 以 status==='error' fail）
		code := "INVALID_HISTORY_CURSOR"
		var snapErr *session.HistorySnapshotChanged
		if errors.As(err, &snapErr) {
			code = "HISTORY_SNAPSHOT_CHANGED"
		}
		return []*schema.AgentResponseChunk{schema.NewAgentResponseChunk(request.RequestID, request.ChannelID,
			map[string]any{
				"event_type":  "history.message",
				"status":      "error",
				"error":       err.Error(),
				"code":        code,
				"session_id":  sessionID,
				"subagent_id": subagentID,
				"cursor":      cursorWireValue(requestCursor, requestCursor),
			},
			schema.WithChunkIsComplete(true),
		)}, nil
	}

	messages, _ := data["messages"].([]map[string]any)
	var nextCursor any
	if data["next_cursor"] != nil {
		nextCursor = data["next_cursor"]
	}
	hasMore := data["has_more"]
	snapshotID := data["snapshot_id"]
	snapshotEnd := data["snapshot_end"]
	responseSubagentID, _ := data["subagent_id"].(string)
	if responseSubagentID == "" {
		responseSubagentID = subagentID
	}

	chunks := make([]*schema.AgentResponseChunk, 0, len(messages)+2)
	for _, item := range messages {
		for _, chunkRecord := range historyRecordsForStream(item, request.ChannelID) {
			chunk := schema.NewAgentResponseChunk(request.RequestID, request.ChannelID,
				map[string]any{
					"event_type":   "history.message",
					"message":      chunkRecord,
					"session_id":   sessionID,
					"subagent_id":  responseSubagentID,
					"total_pages":  nil,
					"page_idx":     nil,
					"cursor":       cursorWireValue(requestCursor, requestCursor),
					"next_cursor":  nextCursor,
					"has_more":     hasMore,
					"snapshot_id":  snapshotID,
					"snapshot_end": snapshotEnd,
				},
				schema.WithChunkIsComplete(false),
			)
			chunks = append(chunks, chunk)
		}
	}

	// 首屏（cursor 首页）补 todo.updated 快照
	if strings.TrimSpace(requestCursor) == "" && strings.TrimSpace(sessionID) != "" {
		sid := strings.TrimSpace(sessionID)
		chunks = append(chunks, schema.NewAgentResponseChunk(request.RequestID, request.ChannelID,
			map[string]any{
				"event_type": "todo.updated",
				"todos":      loadHistoryTodoSnapshot(sid),
				"session_id": sid,
			},
			schema.WithChunkIsComplete(false),
		))
	}

	donePayload := map[string]any{
		"event_type":   "history.message",
		"status":       "done",
		"session_id":   sessionID,
		"subagent_id":  responseSubagentID,
		"total_pages":  nil,
		"page_idx":     nil,
		"cursor":       cursorWireValue(requestCursor, requestCursor),
		"next_cursor":  nextCursor,
		"has_more":     hasMore,
		"snapshot_id":  snapshotID,
		"snapshot_end": snapshotEnd,
	}
	if strings.TrimSpace(subagentID) == "" && strings.TrimSpace(sessionID) != "" {
		if usage := historySessionUsageForDone(strings.TrimSpace(sessionID)); usage != nil {
			donePayload["session_usage"] = usage
		}
	}
	chunks = append(chunks, schema.NewAgentResponseChunk(request.RequestID, request.ChannelID,
		donePayload,
		schema.WithChunkIsComplete(true),
	))
	return chunks, nil
}

// getConversationHistoryCursor cursor 协议历史读取 wrapper。
// Python: agent_ws_server.py get_conversation_history_cursor（:13455-13476）。
func getConversationHistoryCursor(
	sessionID, cursor string, limit int, subagentID string,
) (map[string]any, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, session.NewInvalidHistoryCursor("session_id is required")
	}
	if limit < 1 || limit > historyCursorPageSize {
		return nil, session.NewInvalidHistoryCursor(
			"history limit must be between 1 and " + itoa(historyCursorPageSize))
	}
	normalizedSubagent := strings.TrimSpace(subagentID)
	cursorGiven := true
	// 空串视作首页（Python :8599-8600 同语义；ReadHistoryCursorPage 内部再兜底）
	_ = strings.TrimSpace(cursor)
	page, err := session.ReadHistoryCursorPage(
		sessionID, cursor, cursorGiven, limit, isRestorableHistoryRecord, normalizedSubagent)
	if err != nil {
		return nil, err
	}
	result := map[string]any{
		"messages":     page.Messages,
		"next_cursor":  nil,
		"has_more":     page.HasMore,
		"snapshot_id":  nil,
		"snapshot_end": page.SnapshotEnd,
	}
	if page.NextCursor != nil && !page.NextCursorIsNull() {
		result["next_cursor"] = *page.NextCursor
	}
	if page.SnapshotID != nil {
		result["snapshot_id"] = *page.SnapshotID
	}
	if normalizedSubagent != "" {
		result["subagent_id"] = normalizedSubagent
	}
	return result, nil
}

// itoa int 转字符串（避免 strconv 单点引入）。
func itoa(v int) string {
	return fmt.Sprintf("%d", v)
}

// cursorWireValue 游标 wire 值：空串归一为 nil（JSON null，对齐 Python
// request_cursor None / next_cursor None 的 null 语义，前端 readHistoryCursorMeta
// 依赖 has_more/next_cursor 的 boolean/null 三态）。
func cursorWireValue(value, fallback string) any {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return fallback
}
