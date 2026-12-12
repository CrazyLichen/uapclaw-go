package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/session"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// historyCursorPageSize cursor 协议页大小与 limit 上限（Python _HISTORY_PAGE_SIZE=50，
	// wire_truncate.py:33；Go 既有 page_idx 分页 20 为历史行为，维持不变）
	historyCursorPageSize = 50
	// historyPageSize 历史记录每页大小，对齐 Python _HISTORY_PAGE_SIZE
	historyPageSize = 20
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
	// restorableAssistantEventTypes 可恢复的助手事件类型集合，对齐 Python _HISTORY_RESTORABLE_ASSISTANT_EVENT_TYPES
	restorableAssistantEventTypes = map[string]bool{
		"chat.final":               true,
		"chat.tool_call":           true,
		"chat.tool_result":         true,
		"chat.usage_summary":       true,
		"chat.file":                true,
		"team.message":             true,
		"context.compact_boundary": true,
		"context.compact_summary":  true,
		// 31.10 诊断模式：挂起卡入历史恢复面（主 spec §4.2③——history.get
		// 为断线重连兜底，AskUserQuestionPayload 前端已有渲染且历史恢复可重弹）
		"chat.ask_user_question": true,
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

	// role == "user" 时，需要 content 非空
	if role == "user" {
		return hasContent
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

// getConversationHistory 获取会话历史记录，对齐 Python get_conversation_history。
// 流程：校验参数 → 读取 history.json → 过滤可恢复记录 → 倒序 → 按 page_idx(1-indexed) 和 historyPageSize 分页。
// 返回 nil 表示参数无效或文件不存在。
func getConversationHistory(sessionID string, pageIdx int) map[string]any {
	// 1. 校验 session_id
	if strings.TrimSpace(sessionID) == "" {
		return nil
	}
	// 2. 校验 page_idx
	if pageIdx <= 0 {
		return nil
	}

	// 3. 读取 history.json（对齐 Python: get_agent_sessions_dir() 全局函数）
	sessionsDir := session.GetSessionsDir()
	historyPath := sessionsDir + "/" + strings.TrimSpace(sessionID) + "/history.json"

	data, err := os.ReadFile(historyPath)
	if err != nil {
		return nil
	}

	// 4. 解析 JSON
	var raw []any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil
	}

	// 5. 过滤可恢复记录
	var restorable []any
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok && isRestorableHistoryRecord(m) {
			restorable = append(restorable, item)
		}
	}

	// 6. 计算分页
	total := len(restorable)
	totalPages := int(math.Ceil(float64(total) / float64(historyPageSize)))
	if totalPages < 1 {
		totalPages = 1
	}
	if pageIdx > totalPages {
		return nil
	}

	// 7. 倒序
	ordered := make([]any, total)
	for i, item := range restorable {
		ordered[total-1-i] = item
	}

	// 8. 分页
	start := (pageIdx - 1) * historyPageSize
	end := start + historyPageSize
	if end > total {
		end = total
	}
	pageMessages := ordered[start:end]

	return map[string]any{
		"messages":    pageMessages,
		"total_pages": totalPages,
		"page_idx":    pageIdx,
	}
}

// handleHistoryGet 处理 history.get 非流式请求，对齐 Python _handle_history_get。
// 从 request.Params 读取 session_id 和 page_idx，调用 getConversationHistory 分页返回。
func (s *AgentServer) handleHistoryGet(_ context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	// 1. 解析 params
	var params struct {
		SessionID string `json:"session_id"`
		PageIdx   int    `json:"page_idx"`
	}
	if request.Params != nil {
		if err := json.Unmarshal(request.Params, &params); err != nil {
			logger.Warn(logComponent).
				Err(err).
				Str("request_id", request.RequestID).
				Msg("history.get failed to parse params")
		}
	}

	// 2. 默认 page_idx=1
	if params.PageIdx <= 0 {
		params.PageIdx = 1
	}

	// 3. 调用 getConversationHistory
	data := getConversationHistory(params.SessionID, params.PageIdx)
	if data == nil {
		// 参数无效或文件不存在，返回空历史（对齐 Python：session_id 无效/文件不存在返回 None，Go 统一返回空）
		return schema.NewAgentResponse(request.RequestID, request.ChannelID,
			schema.WithPayload(map[string]any{
				"messages":    []any{},
				"total_pages": 0,
				"page_idx":    params.PageIdx,
			}),
		), nil
	}

	return schema.NewAgentResponse(request.RequestID, request.ChannelID,
		schema.WithPayload(data),
	), nil
}

// handleHistoryGetStream 处理 history.get 流式请求，对齐 Python _handle_history_get_stream。
// 调用 getConversationHistory 获取数据，逐条发送 AgentResponseChunk（event_type=history.message），
// 最后发送 done chunk。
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

	// 2b. 旧 page_idx 协议（Python :8601-8608 get_conversation_history 分支）
	if params.PageIdx <= 0 {
		params.PageIdx = 1
	}

	// 3. 调用 getConversationHistory
	data := getConversationHistory(params.SessionID, params.PageIdx)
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
	messages, _ := data["messages"].([]any)
	totalPages, _ := data["total_pages"].(int)
	pageIdx, _ := data["page_idx"].(int)

	// 5. 逐条发送 history.message chunk（web 渠道分帧字段对齐 Python
	// handlers/session.py:1300-1320：session_id/subagent_id/cursor 游标字段；
	// 旧协议 cursor_protocol=false → cursor 字段为 nil）
	chunks := make([]*schema.AgentResponseChunk, 0, len(messages)+1)
	for _, item := range messages {
		chunk := schema.NewAgentResponseChunk(request.RequestID, request.ChannelID,
			map[string]any{
				"event_type":   "history.message",
				"message":      item,
				"session_id":   params.SessionID,
				"subagent_id":  params.SubagentID,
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

	// 6. 完成消息块（字段同上，Python handlers/session.py:1365-1382）
	doneChunk := schema.NewAgentResponseChunk(request.RequestID, request.ChannelID,
		map[string]any{
			"event_type":   "history.message",
			"status":       "done",
			"session_id":   params.SessionID,
			"subagent_id":  params.SubagentID,
			"total_pages":  totalPages,
			"page_idx":     pageIdx,
			"cursor":       nil,
			"next_cursor":  nil,
			"has_more":     false,
			"snapshot_id":  nil,
			"snapshot_end": 0,
		},
		schema.WithChunkIsComplete(true),
	)
	chunks = append(chunks, doneChunk)

	return chunks, nil
}

// handleHistoryGetStreamCursor cursor 协议流式响应。
// Python: _handle_history_get_stream cursor 分支（:8591-8643）+
// handlers/session.py:1281-1390（帧字段/错误帧/done 帧）。
// session_usage / todo.updated 前置快照：Go 无等价来源，跳过（spec 偏差登记）。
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
				"cursor":      requestCursor,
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

	chunks := make([]*schema.AgentResponseChunk, 0)
	// Python: use_split（web 通道 _part 分片 + HistoryRecordReassembler 重组）
	// —— Go 无 split_history_record_for_stream 等价物，单帧直发（偏差登记）。
	for _, item := range messages {
		chunk := schema.NewAgentResponseChunk(request.RequestID, request.ChannelID,
			map[string]any{
				"event_type":   "history.message",
				"message":      item,
				"session_id":   sessionID,
				"subagent_id":  subagentID,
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

	doneChunk := schema.NewAgentResponseChunk(request.RequestID, request.ChannelID,
		map[string]any{
			"event_type":   "history.message",
			"status":       "done",
			"session_id":   sessionID,
			"subagent_id":  subagentID,
			"cursor":       cursorWireValue(requestCursor, requestCursor),
			"next_cursor":  nextCursor,
			"has_more":     hasMore,
			"snapshot_id":  snapshotID,
			"snapshot_end": snapshotEnd,
		},
		schema.WithChunkIsComplete(true),
	)
	chunks = append(chunks, doneChunk)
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
	if strings.TrimSpace(cursor) == "" {
		// 空串视作首页（Python :8599-8600 同语义；ReadHistoryCursorPage 内部再兜底）
	}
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
