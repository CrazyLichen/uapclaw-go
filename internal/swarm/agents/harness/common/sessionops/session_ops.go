package sessionops

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	ceinterface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	agentsession "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	singleagentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/schema"
	agentmode "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/tools/agent_mode"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/utils"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ForkSessionParams fork_session 参数
type ForkSessionParams struct {
	// SourceSessionID 源会话标识
	SourceSessionID string
	// TargetSessionID 目标会话标识
	TargetSessionID string
	// Title 分叉标题（可选）
	Title string
	// ChannelID 通道标识
	ChannelID string
	// CutoffMessageID 截断消息标识
	CutoffMessageID string
	// CutoffRole 截断消息角色
	CutoffRole string
	// CutoffContent 截断消息内容
	CutoffContent string
	// CutoffTimestamp 截断消息时间戳
	CutoffTimestamp any
	// SessionEquipmentOverride 会话设备覆盖
	SessionEquipmentOverride map[string]any
}

// ForkSessionResult fork_session 返回值
type ForkSessionResult struct {
	// SessionID 新会话标识
	SessionID string
	// SourceSessionID 源会话标识
	SourceSessionID string
	// Title 最终标题
	Title string
	// MoaEnabled 多模型协作开关
	MoaEnabled bool
}

// ValueError 业务校验错误（对齐 Python ValueError）。
// handler 层据此映射为 BAD_REQUEST；其他 error 走通用异常分支（无 code）。
type ValueError struct {
	// Message 错误消息
	Message string
}

// Error 返回错误消息（实现 error 接口）
func (e *ValueError) Error() string { return e.Message }

// RewindSessionParams rewind_session 参数
type RewindSessionParams struct {
	// SessionID 会话标识
	SessionID string
	// TurnIndex 回退到的用户 turn 索引（从 1 开始）
	TurnIndex int
}

// RewindSessionResult rewind_session 返回值
type RewindSessionResult struct {
	// SessionID 会话标识
	SessionID string
	// TurnIndex 回退到的 turn 索引
	TurnIndex int
	// Content 被移除的 turn 内容
	Content string
	// ContentPreview 内容预览（前 80 字符）
	ContentPreview string
	// RemainingRecords 截断后剩余记录数
	RemainingRecords int
	// RemovedRecords 移除的记录数
	RemovedRecords int
}

// CompactPartialSessionParams compact_partial_session 参数
type CompactPartialSessionParams struct {
	// SessionID 会话标识
	SessionID string
	// TurnIndex 目标用户 turn 索引（从 1 开始）
	TurnIndex int
	// Direction 方向："from"（默认，保留前缀）或 "up_to"（保留尾部）
	Direction string
	// LLMSummary 可选的 LLM 摘要文本（对应 Python llm_summary）
	LLMSummary *string
}

// CompactPartialSessionResult compact_partial_session 返回值
type CompactPartialSessionResult struct {
	// SessionID 会话标识
	SessionID string
	// TurnIndex 目标 turn 索引
	TurnIndex int
	// Content 被移除/摘要的 turn 内容
	Content string
	// ContentPreview 内容预览（前 80 字符）
	ContentPreview string
	// RemainingRecords 剩余记录数（对齐 Python remaining + 2）
	RemainingRecords int
	// RemovedRecords 移除记录数
	RemovedRecords int
	// SummarizedMessages 被摘要消息数
	SummarizedMessages int
	// Direction 方向
	Direction string
}

// SessionTurnInfo 单个用户 turn 信息
type SessionTurnInfo struct {
	// TurnIndex turn 索引（从 1 开始）
	TurnIndex int
	// ContentPreview 内容预览
	ContentPreview string
	// Timestamp 时间戳
	Timestamp float64
	// ID 消息 ID
	ID string
	// RequestID 请求 ID
	RequestID string
	// Stats diff 统计
	Stats map[string]int
	// Files 变更文件列表
	Files []TurnFileInfo
}

// TurnFileInfo turn 中变更的文件信息
type TurnFileInfo struct {
	// Path 文件路径
	Path string
	// LinesAdded 新增行数
	LinesAdded int
	// LinesRemoved 删除行数
	LinesRemoved int
	// IsNewFile 是否为新建文件
	IsNewFile bool
}

// ListSessionTurnsResult list_session_turns 返回值
type ListSessionTurnsResult struct {
	// Turns turn 列表
	Turns []SessionTurnInfo
	// Total 用户消息总数
	Total int
}

// RestoreSessionFilesResult restore_session_files 返回值
type RestoreSessionFilesResult struct {
	// SessionID 会话标识
	SessionID string
	// TurnIndex 目标 turn 索引
	TurnIndex int
	// RestoredFiles 恢复的文件列表
	RestoredFiles []string
	// DeletedFiles 删除的文件列表
	DeletedFiles []string
	// Errors 恢复错误列表
	Errors []FileRestoreError
}

// FileRestoreError 文件恢复错误
type FileRestoreError struct {
	// File 文件路径
	File string
	// Error 错误消息
	Error string
}

// RedoSessionFilesResult redo_session_files 返回值
type RedoSessionFilesResult struct {
	// SessionID 会话标识
	SessionID string
	// TurnIndex 目标 turn 索引
	TurnIndex int
	// RedoneFiles 重新应用的文件列表
	RedoneFiles []string
	// DeletedFiles 重新删除的文件列表
	DeletedFiles []string
	// Errors 重新应用错误列表
	Errors []FileRestoreError
}

// LastModifiedTurnInfo get_last_modified_turn_info 返回值
type LastModifiedTurnInfo struct {
	// TurnIndex 最后有文件修改的轮次序号（0 表示无）
	TurnIndex int
	// Timestamp 该轮起始时间戳（秒；0 表示无可用时间戳）
	Timestamp float64
}

// ──────────────────────────── 常量 ────────────────────────────
const (
	// logComponent 日志组件标识
	logComponent = logger.ComponentChannel
)

// forkContextMarkerMetadataKey 分叉溯源标记的 metadata 键。
// Python: session_ops_service.py _FORK_CONTEXT_MARKER_METADATA_KEY
const forkContextMarkerMetadataKey = "fork_context_marker"

// ──────────────────────────── 全局变量 ────────────────────────────
var (
	// nonUserAuthoredTags 非用户 authored 的标签，对齐 Python _NON_USER_AUTHORED_TAGS
	nonUserAuthoredTags = []string{
		"<local-command-stdout>",
		"<local-command-stderr>",
		"<bash-stdout>",
		"<bash-stderr>",
		"<task-notification>",
		"<tick>",
		"<teammate-message",
	}

	// fileContentRe 剥离 <file-content> 块的正则
	fileContentRe = regexp.MustCompile(`(?s)<file-content[^>]*>.*?</file-content>`)
	// turnMutationLocksMu 保护 turnMutationLocks 的并发读写
	turnMutationLocksMu sync.Mutex
	// turnMutationLocks 按 session 惰性创建的轮次变更互斥锁。
	// Python: session_ops_service.py _TURN_MUTATION_LOCKS
	turnMutationLocks = map[string]*sync.Mutex{}

	// forkHistorySessionKeys 分叉复制历史时按目标会话重绑的会话标识键。
	// Python: session_ops_service.py _FORK_HISTORY_SESSION_KEYS
	forkHistorySessionKeys = map[string]bool{
		"session_id":           true,
		"parent_session_id":    true,
		"product_session_id":   true,
		"execution_session_id": true,
		"sessionId":            true,
		"parentSessionId":      true,
		"productSessionId":     true,
		"executionSessionId":   true,
	}
)

// ──────────────────────────── 导出函数 ────────────────────────────
// ForkSession 分叉会话：复制/截断 history、添加 forked_from 与元数据继承。
// Python: session_ops_service.py fork_session（:393-578）
func ForkSession(params ForkSessionParams) (*ForkSessionResult, error) {
	sessionsDir := workspace.AgentSessionsDir()
	sourceDir := filepath.Join(sessionsDir, params.SourceSessionID)
	targetDir := filepath.Join(sessionsDir, params.TargetSessionID)

	if _, err := os.Stat(sourceDir); os.IsNotExist(err) {
		return nil, &ValueError{Message: "source session not found"}
	}
	if _, err := os.Stat(targetDir); !os.IsNotExist(err) {
		return nil, &ValueError{Message: "target session already exists"}
	}

	hasMessageCutoff := strings.TrimSpace(params.CutoffMessageID) != "" ||
		strings.TrimSpace(params.CutoffRole) != "" ||
		params.CutoffContent != "" ||
		params.CutoffTimestamp != nil

	var historyRecords []map[string]any
	historyPresent := false
	var selectedRecord map[string]any
	// Python: flush_history_writes()
	session.FlushHistoryQueue(5.0)
	if session.HistoryExists(params.SourceSessionID, "") {
		data, err := session.ReadHistoryRecordsFor(params.SourceSessionID, "")
		if err != nil {
			if hasMessageCutoff {
				return nil, &ValueError{Message: "fork cutoff message not found"}
			}
			logger.Warn(logComponent).Err(err).
				Str("session_id", params.SourceSessionID).
				Msg("fork: failed to read source history")
		} else if data != nil {
			historyRecords = data
			historyPresent = true
		}
	}

	if hasMessageCutoff {
		if len(historyRecords) == 0 {
			return nil, &ValueError{Message: "fork cutoff message not found"}
		}
		prefix, selected, prefixErr := forkHistoryPrefix(
			historyRecords,
			params.CutoffMessageID,
			params.CutoffRole,
			params.CutoffContent,
			params.CutoffTimestamp,
		)
		if prefixErr != nil {
			return nil, prefixErr
		}
		historyRecords = prefix
		selectedRecord = selected
	}

	// Python: target_dir.mkdir(parents=True, exist_ok=True)
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建目标目录失败: %w", err)
	}

	if historyPresent {
		forkedRecords := make([]map[string]any, 0, len(historyRecords))
		for _, record := range historyRecords {
			copied, _ := copyForkHistoryValue(record, params.SourceSessionID, params.TargetSessionID).(map[string]any)
			if copied == nil {
				copied = map[string]any{}
			}
			originalID := any("")
			if v, ok := record["id"]; ok {
				originalID = v
			}
			copied["forked_from"] = map[string]any{
				"session_id":  params.SourceSessionID,
				"original_id": originalID,
			}
			forkedRecords = append(forkedRecords, copied)
		}
		if len(forkedRecords) > 0 {
			if writeErr := session.RewriteHistoryRecords(params.TargetSessionID, forkedRecords); writeErr != nil {
				if hasMessageCutoff {
					_ = os.RemoveAll(targetDir)
					return nil, writeErr
				}
				logger.Warn(logComponent).Err(writeErr).
					Msg("fork: failed to add forked_from to history")
			}
		}
	}

	// Python: source_meta = get_session_metadata(source_session_id)
	sourceMeta := session.GetSessionMetadata(params.SourceSessionID)

	// Python: 决定 base_name
	baseName := ""
	if params.Title != "" {
		baseName = params.Title
	} else if title, _ := sourceMeta["title"].(string); title != "" {
		baseName = title
	}

	// Python: existing_titles = {session.get("title","") ...}
	existingTitles := map[string]bool{}
	allSessions, _ := session.GetAllSessionsMetadata(100000, 0)
	for _, meta := range allSessions {
		if title, ok := meta["title"].(string); ok && title != "" {
			existingTitles[title] = true
		}
	}

	finalTitle := getUniqueForkName(baseName, existingTitles)

	// Python: source_mode = source_meta.get("mode", "code.normal")
	var sourceMode any = "code.normal"
	if v, ok := sourceMeta["mode"]; ok {
		sourceMode = v
	}
	var selectedTimestamp *float64
	if selectedRecord != nil {
		selectedTimestamp = forkTimestampSeconds(selectedRecord["timestamp"])
	}

	lastMessageAt := forkSourceDefault(sourceMeta, "last_message_at", 0)
	var lastMessage any = lastMessageAt
	if selectedTimestamp != nil {
		lastMessage = *selectedTimestamp
	}
	var messageCount any
	if hasMessageCutoff && historyPresent {
		messageCount = len(historyRecords)
	} else {
		messageCount = forkSourceDefault(sourceMeta, "message_count", 0)
	}
	moaEnabled := false
	if v, ok := sourceMeta["moa_enabled"].(bool); ok && v {
		moaEnabled = true
	}

	metadata := map[string]any{
		"session_id":      params.TargetSessionID,
		"channel_id":      params.ChannelID,
		"user_id":         forkSourceDefault(sourceMeta, "user_id", ""),
		"created_at":      session.CurrentTimestamp(),
		"last_message_at": lastMessage,
		"title":           finalTitle,
		"message_count":   messageCount,
		"mode":            sourceMode,
		"forked_from":     params.SourceSessionID,
		// 复制源会话的项目归属字段，确保分叉会话继承原项目归属
		"project_id":  forkSourceDefault(sourceMeta, "project_id", ""),
		"project_dir": forkSourceDefault(sourceMeta, "project_dir", ""),
		"moa_enabled": moaEnabled,
	}
	if v, ok := sourceMeta["model_selection"]; ok {
		metadata["model_selection"] = deepCopyJSONValue(v)
	}
	if v, ok := sourceMeta["model"]; ok {
		metadata["model"] = v
	}
	sourceEquipment, sourceEquipmentOK := sourceMeta["session_equipment"].(map[string]any)
	if sourceEquipmentOK || len(params.SessionEquipmentOverride) > 0 {
		equipment := map[string]any{}
		if sourceEquipmentOK {
			if copied, ok := deepCopyJSONValue(sourceEquipment).(map[string]any); ok {
				equipment = copied
			}
		}
		for key, value := range params.SessionEquipmentOverride {
			if key == "agent_template_name" {
				if s, ok := value.(string); ok {
					equipment[key] = strings.TrimSpace(s)
				}
			} else if key == "plugin_names" || key == "mcp" {
				equipment[key] = normalizeForkEquipmentNames(value)
			}
		}
		metadata["session_equipment"] = equipment
	}
	if selectedRecord != nil {
		metadata["forked_at"] = map[string]any{
			"message_id":   forkRecordIDText(selectedRecord),
			"record_count": len(historyRecords),
		}
	}
	if rawChannelMeta, ok := sourceMeta["channel_metadata"]; ok {
		if chMeta, isMap := rawChannelMeta.(map[string]any); isMap && len(chMeta) > 0 {
			copied := make(map[string]any, len(chMeta))
			for k, v := range chMeta {
				copied[k] = v
			}
			metadata["channel_metadata"] = copied
		}
	}
	// Python: _enqueue_write(target_session_id, metadata, sync_write=True)
	session.EnqueueMetadataWrite(params.TargetSessionID, metadata)
	session.FlushMetadataQueue(10)

	return &ForkSessionResult{
		SessionID:       params.TargetSessionID,
		SourceSessionID: params.SourceSessionID,
		Title:           finalTitle,
		MoaEnabled:      moaEnabled,
	}, nil
}

// RewindSession 回退会话：截断 history.json 到指定 turn + 更新 message_count。
// Python: rewind_session(*, session_id, turn_index)
func RewindSession(params RewindSessionParams) (*RewindSessionResult, error) {
	if params.TurnIndex < 1 {
		return nil, &ValueError{Message: "turn_index must be >= 1"}
	}

	sessionsDir := workspace.AgentSessionsDir()
	historyPath := filepath.Join(sessionsDir, params.SessionID, "history.json")
	if _, err := os.Stat(historyPath); os.IsNotExist(err) {
		return nil, &ValueError{Message: "session history not found"}
	}

	// Python: 读取 history 定位用户 turn
	data, err := os.ReadFile(historyPath)
	if err != nil {
		return nil, fmt.Errorf("读取 history.json 失败: %w", err)
	}
	var history []map[string]any
	if err := json.Unmarshal(data, &history); err != nil {
		return nil, &ValueError{Message: "invalid history format"}
	}

	userPositions := []int{}
	for i, record := range history {
		if role, _ := record["role"].(string); role == "user" {
			userPositions = append(userPositions, i)
		}
	}

	totalTurns := len(userPositions)
	if totalTurns == 0 {
		return nil, &ValueError{Message: "no user messages in session"}
	}
	if params.TurnIndex > totalTurns {
		return nil, &ValueError{Message: fmt.Sprintf("turn_index %d exceeds total turns (%d)", params.TurnIndex, totalTurns)}
	}

	// Python: cut_index = target_user_index
	cutIndex := userPositions[params.TurnIndex-1]

	// Python: 提取被移除的 turn 内容
	removedTurnContent := ""
	if cutIndex < len(history) {
		content := history[cutIndex]["content"]
		raw := ""
		switch v := content.(type) {
		case string:
			raw = v
		default:
			raw = fmt.Sprintf("%v", v)
		}
		// Python: 剥离 <file-content> 块
		removedTurnContent = fileContentRe.ReplaceAllString(raw, "")
		removedTurnContent = strings.TrimSpace(removedTurnContent)
	}

	// Python: result = truncate_history_records(session_id=session_id, cut_index=cut_index)
	result, err := session.TruncateHistoryRecords(params.SessionID, cutIndex)
	if err != nil {
		return nil, fmt.Errorf("截断 history 失败: %w", err)
	}

	// Python: update_session_metadata(session_id=session_id, set_message_count=result["remaining_records"])
	// 勘误 E3: 使用 SessionMetadataUpdate 结构体
	remaining := result.RemainingRecords
	session.UpdateSessionMetadata(session.SessionMetadataUpdate{
		SessionID:       params.SessionID,
		SetMessageCount: &remaining,
	})

	contentPreview := truncRunes(removedTurnContent, 80)

	return &RewindSessionResult{
		SessionID:        params.SessionID,
		TurnIndex:        params.TurnIndex,
		Content:          removedTurnContent,
		ContentPreview:   contentPreview,
		RemainingRecords: result.RemainingRecords,
		RemovedRecords:   result.RemovedRecords,
	}, nil
}

// CompactPartialSession 压缩式部分回退会话。
// Python: compact_partial_session(*, session_id, turn_index, direction="from", llm_summary=None)
//
// direction=="from"：保留前缀（截断到 turn_index 的用户消息位置），摘要尾部；
// direction=="up_to"：保留尾部（从 turn_index 的用户消息位置开始），摘要前缀。
// 两种方向都会追加 context.compact_boundary / context.rewind_summary 记录，
// 可选追加 context.compact_summary（llm_summary 非空时）。
func CompactPartialSession(params CompactPartialSessionParams) (*CompactPartialSessionResult, error) {
	if params.TurnIndex < 1 {
		return nil, &ValueError{Message: "turn_index must be >= 1"}
	}
	direction := params.Direction
	if direction == "" {
		direction = "from"
	}

	sessionsDir := workspace.AgentSessionsDir()
	historyPath := filepath.Join(sessionsDir, params.SessionID, "history.json")
	if _, err := os.Stat(historyPath); os.IsNotExist(err) {
		return nil, &ValueError{Message: "session history not found"}
	}

	// Python: history = load_history_records(session_id)
	data, err := os.ReadFile(historyPath)
	if err != nil {
		return nil, fmt.Errorf("读取 history.json 失败: %w", err)
	}
	var history []map[string]any
	if err := json.Unmarshal(data, &history); err != nil {
		return nil, &ValueError{Message: "invalid history format"}
	}

	userPositions := []int{}
	for i, record := range history {
		if role, _ := record["role"].(string); role == "user" {
			userPositions = append(userPositions, i)
		}
	}
	totalTurns := len(userPositions)
	if totalTurns == 0 {
		return nil, &ValueError{Message: "no user messages in session"}
	}
	if params.TurnIndex > totalTurns {
		return nil, &ValueError{Message: fmt.Sprintf("turn_index %d exceeds total turns (%d)", params.TurnIndex, totalTurns)}
	}

	targetUserIndex := userPositions[params.TurnIndex-1]

	// Python: 提取目标用户消息内容（剥离 <file-content> 块）
	removedTurnContent := ""
	if targetUserIndex >= 0 && targetUserIndex < len(history) {
		raw := ""
		if content, ok := history[targetUserIndex]["content"]; ok && content != nil {
			if s, ok2 := content.(string); ok2 {
				raw = s
			} else {
				raw = fmt.Sprintf("%v", content)
			}
		}
		removedTurnContent = fileContentRe.ReplaceAllString(raw, "")
		removedTurnContent = strings.TrimSpace(removedTurnContent)
	}

	var remaining, removed, summarizedCount int
	switch direction {
	case "from":
		summarizedCount = len(history) - targetUserIndex
		// Python: 在 update_session_metadata 之前解析 project_dir（diff 软截断 ⤵️ Task 26 回填）
		result, truncErr := session.TruncateHistoryRecords(params.SessionID, targetUserIndex)
		if truncErr != nil {
			return nil, fmt.Errorf("截断 history 失败: %w", truncErr)
		}
		remaining = result.RemainingRecords
		removed = result.RemovedRecords
	case "up_to":
		kept := history[targetUserIndex:]
		summarizedCount = targetUserIndex
		removed = summarizedCount
		remaining = len(kept)

		// Python: WRITE_QUEUE.join(); with FILE_LOCK: _write_records_to_path(history_path, kept)
		if err := session.RewriteHistoryRecords(params.SessionID, kept); err != nil {
			return nil, fmt.Errorf("写回 history.json 失败: %w", err)
		}
	default:
		return nil, &ValueError{Message: fmt.Sprintf("unknown direction: %s", direction)}
	}

	// Python: update_session_metadata(session_id=session_id, set_message_count=remaining)
	remainingCount := remaining
	session.UpdateSessionMetadata(session.SessionMetadataUpdate{
		SessionID:       params.SessionID,
		SetMessageCount: &remainingCount,
	})

	requestID := uuid.New().String()
	now := float64(time.Now().UnixNano()) / 1e9

	shortText := fmt.Sprintf("Summarized %d messages from this point.", summarizedCount)
	if direction != "from" {
		shortText = fmt.Sprintf("Summarized %d messages up to this point.", summarizedCount)
	}

	compactMetadata := map[string]any{
		"trigger":             "manual_rewind",
		"direction":           direction,
		"turn_index":          params.TurnIndex,
		"summarized_messages": summarizedCount,
	}

	boundaryRecord := map[string]any{
		"id":               requestID + ":assistant",
		"role":             "assistant",
		"request_id":       requestID,
		"channel_id":       "tui",
		"timestamp":        now,
		"content":          "Conversation compacted",
		"event_type":       "context.compact_boundary",
		"compact_metadata": compactMetadata,
	}
	summaryRecord := map[string]any{
		"id":                 requestID + ":assistant_summary",
		"role":               "assistant",
		"request_id":         requestID,
		"channel_id":         "tui",
		"timestamp":          now + 0.001,
		"content":            shortText,
		"event_type":         "context.rewind_summary",
		"compact_metadata":   compactMetadata,
		"is_compact_summary": true,
	}

	// Python: WRITE_QUEUE.join(); with FILE_LOCK: existing = load_history_records(...)
	existing, readErr := session.ReadHistoryRecords(params.SessionID)
	if readErr != nil {
		existing = []map[string]any{}
	}
	existing = append(existing, boundaryRecord, summaryRecord)
	if params.LLMSummary != nil && *params.LLMSummary != "" {
		compactSummaryRecord := map[string]any{
			"id":                 requestID + ":assistant_csummary",
			"role":               "assistant",
			"request_id":         requestID,
			"channel_id":         "tui",
			"timestamp":          now + 0.002,
			"content":            *params.LLMSummary,
			"event_type":         "context.compact_summary",
			"compact_metadata":   compactMetadata,
			"is_compact_summary": true,
			"transcript_only":    true,
		}
		existing = append(existing, compactSummaryRecord)
	}
	if err := session.RewriteHistoryRecords(params.SessionID, existing); err != nil {
		return nil, fmt.Errorf("写回 history.json 失败: %w", err)
	}

	contentPreview := ""
	if removedTurnContent != "" {
		contentPreview = truncRunes(removedTurnContent, 80)
	}

	return &CompactPartialSessionResult{
		SessionID:          params.SessionID,
		TurnIndex:          params.TurnIndex,
		Content:            removedTurnContent,
		ContentPreview:     contentPreview,
		RemainingRecords:   remaining + 2,
		RemovedRecords:     removed,
		SummarizedMessages: summarizedCount,
		Direction:          direction,
	}, nil
}

// ListSessionTurns 列出会话中所有用户 turn（含 diff 统计）。
// Python: list_session_turns(*, session_id)
//
// T-12: Turns 序列化语义对齐 Python 空列表 []——所有返回点返回非 nil 空切片，
// 避免 JSON null（消费方遍历时 nil slice 与空 slice 行为一致，但跨语言
// 消费方拿到 null 需额外判空）。
// T-10: Total 与 Turns 口径差异（对齐 Python 有意行为）——
// Total 统计所有 user 角色消息（含不可选的系统注入类消息），
// Turns 只含 _is_selectable_user_message 通过的可选消息，两者可以不等。
func ListSessionTurns(sessionID string) *ListSessionTurnsResult {
	sessionsDir := workspace.AgentSessionsDir()
	historyPath := filepath.Join(sessionsDir, sessionID, "history.json")

	if _, err := os.Stat(historyPath); os.IsNotExist(err) {
		return &ListSessionTurnsResult{Turns: []SessionTurnInfo{}, Total: 0}
	}

	data, err := os.ReadFile(historyPath)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("list_session_turns: failed to read history.json")
		return &ListSessionTurnsResult{Turns: []SessionTurnInfo{}, Total: 0}
	}

	var history []map[string]any
	if err := json.Unmarshal(data, &history); err != nil {
		return &ListSessionTurnsResult{Turns: []SessionTurnInfo{}, Total: 0}
	}

	// Python: 获取 diff 统计
	diffStatsMap := map[int]map[string]int{}
	diffFilesMap := map[int][]TurnFileInfo{}
	ds := utils.GetDiffService()
	// 勘误 E2: 使用 DiffService.GetProjectDirFromMetadata
	projectDir := ds.GetProjectDirFromMetadata(sessionID)
	turnDiffs := ds.GetTurnDiffs(sessionID, projectDir, nil, nil)
	for _, td := range turnDiffs {
		ti := td.TurnIndex
		if ti > 0 {
			diffStatsMap[ti] = map[string]int{
				"filesChanged": td.Stats.FilesChanged,
				"linesAdded":   td.Stats.LinesAdded,
				"linesRemoved": td.Stats.LinesRemoved,
			}
			// 勘误 E6: TurnDiff.Files 是 map[string]*FileDiff，不是切片
			for fp, f := range td.Files {
				diffFilesMap[ti] = append(diffFilesMap[ti], TurnFileInfo{
					Path:         fp,
					LinesAdded:   f.LinesAdded,
					LinesRemoved: f.LinesRemoved,
					IsNewFile:    f.IsNewFile,
				})
			}
		}
	}

	// Python: 遍历 history，过滤用户 turn
	turns := []SessionTurnInfo{}
	userCount := 0
	for _, record := range history {
		role, _ := record["role"].(string)
		if role != "user" {
			continue
		}
		userCount++

		content, _ := record["content"].(string)
		// Python: if isinstance(content, str) and not _is_selectable_user_message(content): continue
		if !isSelectableUserMessage(content) {
			continue
		}

		// Python: 剥离 <file-content> 块
		cleaned := fileContentRe.ReplaceAllString(content, "")
		preview := strings.TrimSpace(cleaned)
		// S-19: rune 截断对齐 Python preview[:80]（字符语义）
		preview = truncRunes(preview, 80)

		stats := diffStatsMap[userCount]
		if stats == nil {
			stats = map[string]int{"filesChanged": 0, "linesAdded": 0, "linesRemoved": 0}
		}

		id, _ := record["id"].(string)
		requestID, _ := record["request_id"].(string)
		timestamp, _ := record["timestamp"].(float64)

		turns = append(turns, SessionTurnInfo{
			TurnIndex:      userCount,
			ContentPreview: preview,
			Timestamp:      timestamp,
			ID:             id,
			RequestID:      requestID,
			Stats:          stats,
			Files:          diffFilesMap[userCount],
		})
	}

	// T-12: 尾部防御——history 非空但无可选 turn 时 turns 保持非 nil 空切片
	if turns == nil {
		turns = []SessionTurnInfo{}
	}
	return &ListSessionTurnsResult{Turns: turns, Total: userCount}
}

// TurnMutationLock 返回按 session 串行化 discard/redo 等轮次状态变更的互斥锁。
// Python: turn_mutation_lock（session_ops_service.py:924-947）
//
// 状态校验（turn diff 的 status 检查）与状态变更（restore/mark/unmark/truncate）
// 之间不是原子的：并发请求可同时通过校验各自执行。本锁在变更全程按 session
// 互斥，按 session_id 惰性创建、进程生命周期内复用。
func TurnMutationLock(sessionID string) *sync.Mutex {
	turnMutationLocksMu.Lock()
	defer turnMutationLocksMu.Unlock()
	lock, exists := turnMutationLocks[sessionID]
	if !exists {
		lock = &sync.Mutex{}
		turnMutationLocks[sessionID] = lock
	}
	return lock
}

// GetLastModifiedTurnInfo 返回最后一个有文件修改的轮次的 turn_index 和 timestamp。
// Python: get_last_modified_turn_info（session_ops_service.py:958-1028）
//
// 纯对话轮（无文件修改）不构成撤销目标；已从会话回退（rewind）或被替换的轮次
// 按当前 history 的 user 消息身份校验排除。目标轮详情缺失（change_sets 有记录
// 但快照丢失）时返回该轮序号与零时间戳，由调用方按 DIFF_HISTORY_EXPIRED 拒绝。
func GetLastModifiedTurnInfo(
	sessionID string,
	projectDir string,
	extraHistoryRoots []string,
) (*LastModifiedTurnInfo, error) {
	userRecords := []map[string]any{}
	if session.HistoryExists(sessionID, "") {
		history, err := session.ReadHistoryRecordsFor(sessionID, "")
		if err != nil {
			return nil, err
		}
		if history != nil {
			for _, record := range history {
				if record == nil {
					continue
				}
				if role, _ := record["role"].(string); role == "user" {
					userRecords = append(userRecords, record)
				}
			}
		}
	}

	ds := utils.GetDiffService()
	turns := ds.GetTurnDiffSummaries(sessionID, projectDir, nil, extraHistoryRoots)
	for i := range turns {
		turn := &turns[i]
		turnIndex := turn.TurnIndex
		if turnIndex <= 0 {
			continue
		}
		var record map[string]any
		if turnIndex > 0 && turnIndex <= len(userRecords) {
			record = userRecords[turnIndex-1]
		}
		if !ds.TurnMatchesHistoryRecord(turn, record) {
			continue
		}
		if len(turn.Files) == 0 {
			logger.Warn(logComponent).Int("turn_index", turnIndex).
				Msg("get_last_modified_turn_info: turn has change_set records but no snapshot details")
			return &LastModifiedTurnInfo{TurnIndex: turnIndex, Timestamp: 0}, nil
		}
		timestamp := 0.0
		if turn.StartTimestamp != nil {
			timestamp = *turn.StartTimestamp
		} else if record != nil {
			if ts, ok := pythonNumericTimestamp(record["timestamp"]); ok {
				timestamp = ts
			}
		}
		return &LastModifiedTurnInfo{TurnIndex: turnIndex, Timestamp: timestamp}, nil
	}
	return &LastModifiedTurnInfo{TurnIndex: 0, Timestamp: 0}, nil
}

// RestoreSessionFiles 恢复文件到指定 turn 的状态。
// Python: restore_session_files(*, session_id, turn_index, project_dir=None, extra_history_roots=None)
func RestoreSessionFiles(sessionID string, turnIndex int) *RestoreSessionFilesResult {
	ds := utils.GetDiffService()
	// 勘误 E2: 使用 DiffService.GetProjectDirFromMetadata
	projectDir := ds.GetProjectDirFromMetadata(sessionID)
	return RestoreSessionFilesWithOptions(sessionID, turnIndex, projectDir, nil)
}

// RestoreSessionFilesWithOptions 恢复文件到指定 turn 的状态（支持显式项目目录与额外历史根）。
// Python: restore_session_files（session_ops_service.py:1043-1125）
func RestoreSessionFilesWithOptions(
	sessionID string,
	turnIndex int,
	projectDir string,
	extraHistoryRoots []string,
) *RestoreSessionFilesResult {
	ds := utils.GetDiffService()
	filesToRestore := ds.GetFilesToRestore(sessionID, turnIndex, projectDir, extraHistoryRoots)

	result := &RestoreSessionFilesResult{
		SessionID:     sessionID,
		TurnIndex:     turnIndex,
		RestoredFiles: []string{},
		DeletedFiles:  []string{},
		Errors:        []FileRestoreError{},
	}

	if len(filesToRestore) == 0 {
		return result
	}

	// Python: for file_path, info in files_to_restore.items():
	for filePath, info := range filesToRestore {
		switch info.Action {
		case "write":
			// 勘误 E5: FileRestoreInfo.RestoreContent 是 *string，不是 string
			if info.RestoreContent != nil {
				dir := filepath.Dir(filePath)
				if mkdirErr := os.MkdirAll(dir, 0o755); mkdirErr != nil {
					result.Errors = append(result.Errors, FileRestoreError{File: filePath, Error: mkdirErr.Error()})
					logger.Warn(logComponent).Str("dir", dir).Str("file", filePath).Err(mkdirErr).Msg("restore_session_files: failed to create directory")
					// M-32: 对齐 Python write 分支整体 try 语义——mkdir 失败
					// 直接进 except，不再执行 write（原实现缺 continue 会再触发
					// WriteFile 失败，同一文件产生双错误条目）。
					continue
				}
				if err := os.WriteFile(filePath, []byte(*info.RestoreContent), 0o644); err != nil {
					result.Errors = append(result.Errors, FileRestoreError{File: filePath, Error: err.Error()})
					logger.Warn(logComponent).Str("file", filePath).Err(err).Msg("restore_session_files: failed to write file back")
				} else {
					result.RestoredFiles = append(result.RestoredFiles, filePath)
				}
			} else {
				// T-03: RestoreContent 为 nil 时记录 warn（diff 记录可能损坏），不再静默跳过
				logger.Warn(logComponent).
					Str("file", filePath).Int("turn_index", turnIndex).
					Msg("restore_session_files: write action with nil RestoreContent, skipped")
			}
		case "delete":
			// 文件由 agent 在目标 turn 后创建，删除
			if _, err := os.Stat(filePath); err == nil {
				if err := os.Remove(filePath); err != nil {
					result.Errors = append(result.Errors, FileRestoreError{File: filePath, Error: err.Error()})
					logger.Warn(logComponent).Str("file", filePath).Err(err).Msg("restore_session_files: failed to delete file")
				} else {
					result.DeletedFiles = append(result.DeletedFiles, filePath)
				}
			}
		}
	}

	logger.Info(logComponent).
		Str("session_id", sessionID).
		Int("turn_index", turnIndex).
		Int("restored", len(result.RestoredFiles)).
		Int("deleted", len(result.DeletedFiles)).
		Int("errors", len(result.Errors)).
		Msg("restore_session_files completed")

	return result
}

// RedoSessionFiles 重新应用指定 turn 被 discard(soft) 撤销的文件修改。
// Python: redo_session_files（session_ops_service.py:1128-1224）
//
// 与 RestoreSessionFiles 对称：后者写回 old_content（撤销），本方法写回 new_content（重新应用）。
// delete 动作无论文件是否存在都记为已处理（目标状态已满足）。
func RedoSessionFiles(
	sessionID string,
	turnIndex int,
	projectDir string,
	extraHistoryRoots []string,
) *RedoSessionFilesResult {
	ds := utils.GetDiffService()
	filesToRedo := ds.GetFilesToRedo(sessionID, turnIndex, projectDir, extraHistoryRoots)

	result := &RedoSessionFilesResult{
		SessionID:    sessionID,
		TurnIndex:    turnIndex,
		RedoneFiles:  []string{},
		DeletedFiles: []string{},
		Errors:       []FileRestoreError{},
	}
	if len(filesToRedo) == 0 {
		return result
	}

	for filePath, info := range filesToRedo {
		switch info.Action {
		case "write":
			if info.Content != nil {
				dir := filepath.Dir(filePath)
				if mkdirErr := os.MkdirAll(dir, 0o755); mkdirErr != nil {
					result.Errors = append(result.Errors, FileRestoreError{File: filePath, Error: mkdirErr.Error()})
					logger.Warn(logComponent).Str("dir", dir).Str("file", filePath).Err(mkdirErr).
						Msg("redo_session_files: failed to create directory")
					continue
				}
				if err := os.WriteFile(filePath, []byte(*info.Content), 0o644); err != nil {
					result.Errors = append(result.Errors, FileRestoreError{File: filePath, Error: err.Error()})
					logger.Warn(logComponent).Str("file", filePath).Err(err).Msg("redo_session_files: failed to write file")
				} else {
					result.RedoneFiles = append(result.RedoneFiles, filePath)
				}
			} else {
				logger.Warn(logComponent).Str("file", filePath).Int("turn_index", turnIndex).
					Msg("redo_session_files: write action with nil Content, skipped")
			}
		case "delete":
			// 文件不存在属于"目标状态已满足"，仍记为已处理
			if _, err := os.Stat(filePath); err == nil {
				if rmErr := os.Remove(filePath); rmErr != nil {
					result.Errors = append(result.Errors, FileRestoreError{File: filePath, Error: rmErr.Error()})
					logger.Warn(logComponent).Str("file", filePath).Err(rmErr).Msg("redo_session_files: failed to delete file")
					continue
				}
			}
			result.DeletedFiles = append(result.DeletedFiles, filePath)
		}
	}

	logger.Info(logComponent).
		Str("session_id", sessionID).
		Int("turn_index", turnIndex).
		Int("redone", len(result.RedoneFiles)).
		Int("deleted", len(result.DeletedFiles)).
		Int("errors", len(result.Errors)).
		Msg("redo_session_files completed")

	return result
}

// RewindSessionContext 重建 context_engine：加载截断后的 history → 清空旧上下文 → 构建新上下文 → 持久化。
// Python: rewind_session_context(*, deep_agent, session_id, turn_index)
func RewindSessionContext(ctx context.Context, deepAgent *harness.DeepAgent, sessionID string, turnIndex int) bool {
	if deepAgent == nil {
		logger.Warn(logComponent).Str("session_id", sessionID).Msg("rewind_session_context: no deep_agent")
		return false
	}
	reactAgent := deepAgent.ReactAgent()
	if reactAgent == nil {
		logger.Warn(logComponent).Str("session_id", sessionID).Msg("rewind_session_context: no react_agent")
		return false
	}

	// --- 1. 读取截断后的 history.json ---
	sessionsDir := workspace.AgentSessionsDir()
	historyPath := filepath.Join(sessionsDir, sessionID, "history.json")
	if _, err := os.Stat(historyPath); os.IsNotExist(err) {
		logger.Warn(logComponent).Str("session_id", sessionID).Msg("rewind_session_context: history.json not found")
		return false
	}

	data, err := os.ReadFile(historyPath)
	if err != nil {
		logger.Warn(logComponent).Err(err).Str("session_id", sessionID).Msg("rewind_session_context: failed to read history.json")
		return false
	}

	var historyRecords []map[string]any
	if err := json.Unmarshal(data, &historyRecords); err != nil {
		logger.Warn(logComponent).Err(err).Str("session_id", sessionID).Msg("rewind_session_context: failed to parse history.json")
		return false
	}

	if len(historyRecords) == 0 {
		logger.Info(logComponent).Str("session_id", sessionID).Msg("rewind_session_context: empty history")
		return true
	}

	// --- 2. 转换 history.json 记录为 BaseMessage 列表 ---
	// Python: context_messages = []
	contextMessages := []llmschema.BaseMessage{}
	for _, record := range historyRecords {
		role := strings.TrimSpace(strings.ToLower(fmt.Sprintf("%v", record["role"])))
		content := record["content"]

		// Python: 处理 content 为 list 的情况
		contentStr := ""
		switch v := content.(type) {
		case string:
			contentStr = v
		case []any:
			parts := []string{}
			for _, p := range v {
				if s, ok := p.(string); ok {
					parts = append(parts, s)
				} else if m, ok := p.(map[string]any); ok {
					if t, _ := m["type"].(string); t == "text" {
						if text, _ := m["text"].(string); text != "" {
							parts = append(parts, text)
						}
					}
				}
			}
			contentStr = strings.Join(parts, " ")
		default:
			contentStr = fmt.Sprintf("%v", v)
		}

		if strings.TrimSpace(contentStr) == "" {
			continue
		}

		// Python: Only convert user / assistant / tool roles; skip system messages
		switch role {
		case "user":
			contextMessages = append(contextMessages, llmschema.NewUserMessage(contentStr))
		case "assistant":
			contextMessages = append(contextMessages, llmschema.NewAssistantMessage(contentStr))
		case "tool":
			toolCallID, _ := record["tool_call_id"].(string)
			if toolCallID == "" {
				toolCallID = "rewind-restored"
			}
			contextMessages = append(contextMessages, llmschema.NewToolMessage(toolCallID, contentStr))
		// system 及其他 role 跳过——由 agent 在下次 turn 重新生成
		default:
			// 跳过
		}
	}

	if len(contextMessages) == 0 {
		logger.Info(logComponent).Str("session_id", sessionID).Msg("rewind_session_context: no convertible messages")
		return true
	}

	// --- 3. 清空旧上下文 ---
	// Python: context_engine = react_agent.context_engine
	contextEngine := reactAgent.ContextEngine()
	// Python: context = context_engine.get_context(session_id=session_id)
	modelCtx := contextEngine.GetContext("default_context_id", sessionID)
	if modelCtx != nil {
		logger.Info(logComponent).
			Str("session_id", sessionID).
			Int("messages", modelCtx.Len()).
			Msg("rewind_session_context: clearing old context")
	}
	// 勘误 E1: WithSessionID 而非 WithClearSessionID
	if err := contextEngine.ClearContext(ctx, ceinterface.WithSessionID(sessionID)); err != nil {
		// M-16: 对齐 Python——该调用不在 try 内（session_ops_service.py L457），
		// 异常直接向上传播使整个 rewind 失败；原实现 Warn 后继续返回 true，
		// 旧上下文残留但调用方以为 rewind 成功。
		logger.Error(logComponent).Str("session_id", sessionID).Err(err).Msg("rewind_session_context: failed to clear context")
		return false
	}

	// --- 4. 构建新上下文 ---
	// Python: session = create_agent_session(session_id=session_id, card=deep_agent.card)
	card := deepAgent.Card()
	sess := agentsession.CreateAgentSession(sessionID, card, nil)
	if err := sess.PreRun(ctx); err != nil {
		logger.Warn(logComponent).Err(err).Str("session_id", sessionID).Msg("rewind_session_context: PreRun failed")
		return false
	}

	// Python: Wipe stale context / deep_agent_state in the checkpointer
	sess.UpdateState(map[string]any{"context": nil})
	sess.UpdateState(map[string]any{agentschema.SessionStateKey: nil})

	// Python: await context_engine.create_context(session=session, history_messages=context_messages)
	_, err = contextEngine.CreateContext(ctx, "default_context_id", sess,
		ceinterface.WithHistoryMessages(contextMessages))
	if err != nil {
		logger.Warn(logComponent).Err(err).Str("session_id", sessionID).Msg("rewind_session_context: CreateContext failed")
		return false
	}

	// --- 5. 持久化到 checkpointer ---
	persistOK := false
	// Python: await context_engine.save_contexts(session)
	saved, err := contextEngine.SaveContexts(ctx, sess, []string{"default_context_id"})
	if err != nil {
		logger.Warn(logComponent).Err(err).Str("session_id", sessionID).Msg("rewind_session_context: SaveContexts failed")
	} else {
		// Python: deep_agent.save_state(session)
		deepAgent.SaveState(sess, deepAgent.LoadState(sess))
		// Python: await session.post_run()
		if postErr := sess.PostRun(ctx); postErr != nil {
			logger.Warn(logComponent).Err(postErr).Str("session_id", sessionID).Msg("rewind_session_context: PostRun failed")
		}
		persistOK = saved != nil
	}

	logger.Info(logComponent).
		Str("session_id", sessionID).
		Int("turn_index", turnIndex).
		Int("messages", len(contextMessages)).
		Bool("persist", persistOK).
		Msg("rewind_session_context: context rebuild completed")

	return true
}

// CopySessionState 复制 DeepAgentState：读源 state → 深拷贝变换 → 写目标 checkpointer。
// Python: copy_session_state(source_session_id, target_session_id, card, deep_agent)
func CopySessionState(ctx context.Context, sourceSessionID, targetSessionID string, card *singleagentschema.AgentCard, deepAgent *harness.DeepAgent) bool {
	// Python: 如果有 deep_agent，先刷源状态到 checkpointer
	if deepAgent != nil {
		func() {
			defer func() {
				if r := recover(); r != nil {
					logger.Debug(logComponent).Any("panic", r).Msg("copy_session_state: flushSourceState panic")
				}
			}()
			flushSourceState(deepAgent, sourceSessionID)
		}()
	}

	// Python: 读源 state
	sourceSess := agentsession.CreateAgentSession(sourceSessionID, card, nil)
	// 对齐 Python try/except/finally（session_ops_service.py L550-566）：
	// post_run 在 finally 中，pre_run 失败 / get_state 抛错 / 中途 panic 都必须执行，
	// 且在读完 state 后立即执行（早于后续深拷贝与目标写入）。
	// PostRun 自带 postRunDone 幂等标记，重复调用无副作用。
	sourceStateRaw, readOK := func() (any, bool) {
		defer func() {
			if postErr := sourceSess.PostRun(ctx); postErr != nil {
				logger.Warn(logComponent).Err(postErr).Str("source", sourceSessionID).Msg("copy_session_state: source session PostRun failed")
			}
		}()

		if err := sourceSess.PreRun(ctx); err != nil {
			logger.Warn(logComponent).Err(err).Str("source", sourceSessionID).Msg("copy_session_state: source session PreRun failed")
			return nil, false
		}

		// 勘误 E7: GetState 返回 (any, error)，需要处理 error
		raw, stateErr := sourceSess.GetState(state.StringKey(agentschema.SessionStateKey))
		if stateErr != nil {
			logger.Warn(logComponent).Err(stateErr).Str("source", sourceSessionID).Msg("copy_session_state: failed to read source state")
			return nil, false
		}
		return raw, true
	}()
	if !readOK {
		return false
	}

	if sourceStateRaw == nil {
		logger.Info(logComponent).Str("source", sourceSessionID).Msg("copy_session_state: no DeepAgentState in source, skipping")
		return false
	}

	// Python: 深拷贝并变换
	sourceStateDict, ok := sourceStateRaw.(map[string]any)
	if !ok {
		logger.Warn(logComponent).Str("source", sourceSessionID).Msg("copy_session_state: state type is not map")
		return false
	}

	// T-04: 深拷贝失败时跳过 state 复制（宁可不复制，也不把空 map 写入目标会话）
	modifiedState, err := deepCopyMap(sourceStateDict)
	if err != nil {
		logger.Warn(logComponent).Err(err).Str("source", sourceSessionID).
			Msg("copy_session_state: deep copy failed, skipping state copy")
		return false
	}
	modifiedState["iteration"] = 0
	modifiedState["stop_condition_state"] = nil
	modifiedState["pending_follow_ups"] = []any{}

	// Python: 生成新 plan slug + 复制 plan 文件
	// M-01: 对齐 Python (L583-608) — plan_slug 无条件更新（复制失败也更新，仅 debug 日志）
	planMode, _ := modifiedState["plan_mode"].(map[string]any)
	if planMode != nil {
		oldSlug, _ := planMode["plan_slug"].(string)
		if oldSlug != "" {
			workspaceRoot := workspace.AgentWorkspaceDir()
			newSlug := agentmode.GetOrCreatePlanSlug(workspaceRoot)
			oldPlanPath := agentmode.ResolvePlanFilePath(workspaceRoot, oldSlug)
			newPlanPath := agentmode.ResolvePlanFilePath(workspaceRoot, newSlug)
			if _, err := os.Stat(oldPlanPath); err == nil {
				// M-04: 复制失败对齐 Python debug 日志（非关键路径）
				if err := copyFile(oldPlanPath, newPlanPath); err != nil {
					logger.Debug(logComponent).Err(err).
						Str("old_slug", oldSlug).Str("new_slug", newSlug).
						Msg("copy_session_state: plan file copy failed (non-critical)")
				} else {
					logger.Info(logComponent).
						Str("old_slug", oldSlug).
						Str("new_slug", newSlug).
						Msg("copy_session_state: plan file copied")
				}
			}
			// Python: plan_mode["plan_slug"] = new_slug — 无条件更新
			planMode["plan_slug"] = newSlug
			modifiedState["plan_mode"] = planMode
		}
	}

	// Python: 写目标 state
	targetSess := agentsession.CreateAgentSession(targetSessionID, card, nil)
	if err := targetSess.PreRun(ctx); err != nil {
		logger.Warn(logComponent).Err(err).Str("target", targetSessionID).Msg("copy_session_state: target session PreRun failed")
		return false
	}
	targetSess.UpdateState(map[string]any{agentschema.SessionStateKey: modifiedState})
	if postErr := targetSess.PostRun(ctx); postErr != nil {
		logger.Warn(logComponent).Err(postErr).Str("target", targetSessionID).Msg("copy_session_state: target session PostRun failed")
	}

	logger.Info(logComponent).
		Str("source", sourceSessionID).
		Str("target", targetSessionID).
		Msg("copy_session_state: DeepAgentState copied")

	return true
}

// CopySessionContext 复制内存上下文：读源 context → 在目标 session 创建相同 history 的 context。
// Python: copy_session_context(deep_agent, source_session_id, target_session_id)
func CopySessionContext(ctx context.Context, deepAgent *harness.DeepAgent, sourceSessionID, targetSessionID string) bool {
	if deepAgent == nil {
		logger.Warn(logComponent).Str("source", sourceSessionID).Msg("copy_session_context: deepAgent is nil")
		return false
	}
	// Python: messages = deep_agent.get_current_context(session_id=source_session_id)
	messages, err := deepAgent.GetCurrentContext(ctx, sourceSessionID, "default_context_id")
	if err != nil {
		logger.Warn(logComponent).Err(err).Str("source", sourceSessionID).Msg("copy_session_context: failed to read source context")
		return false
	}

	if len(messages) == 0 {
		logger.Info(logComponent).Str("source", sourceSessionID).Msg("copy_session_context: no messages in source, skipping")
		return false
	}

	// Python: await deep_agent.create_new_context_engine(session_id=target_session_id, messages=messages)
	_, err = deepAgent.CreateNewContextEngine(ctx, targetSessionID, messages)
	if err != nil {
		logger.Warn(logComponent).Err(err).Str("target", targetSessionID).Msg("copy_session_context: failed to create target context")
		return false
	}

	logger.Info(logComponent).
		Int("messages", len(messages)).
		Str("source", sourceSessionID).
		Str("target", targetSessionID).
		Msg("copy_session_context: context copied")

	return true
}

// CopySessionContextForceHistory 强制从目标会话已复制的磁盘历史重建消息上下文。
// Python: session_ops_service.py:2046 copy_session_context(..., force_history=True)
//
// 与 CopySessionContext 的差别：不读源会话的内存 context（源可能已被逐出或从未物化），
// 直接读 target 的 history.jsonl 重建，并加溯源标记。
func CopySessionContextForceHistory(
	ctx context.Context, deepAgent *harness.DeepAgent,
	sourceSessionID, targetSessionID string, sessionsDir string,
) bool {
	if deepAgent == nil {
		logger.Warn(logComponent).Str("source", sourceSessionID).
			Msg("copy_session_context(force_history): deepAgent is nil")
		return false
	}
	// Python: history_records = load_history_records(target_session_id)
	records, err := loadForkHistory(sessionsDir, targetSessionID)
	if err != nil {
		logger.Warn(logComponent).Err(err).Str("target", targetSessionID).
			Msg("copy_session_context(force_history): cannot read copied history")
		return false
	}
	// Python: messages, skipped = _build_context_messages_from_history(history_records)
	messages, skipped := buildContextMessagesFromHistory(records)
	if len(messages) == 0 {
		logger.Info(logComponent).Str("source", sourceSessionID).
			Int("skipped", skipped).
			Msg("copy_session_context(force_history): no rebuildable messages, skipping")
		return false
	}
	logger.Info(logComponent).Str("target", targetSessionID).
		Int("messages", len(messages)).Int("skipped", skipped).
		Msg("copy_session_context(force_history): rebuilt from copied history")
	// Python: messages = _mark_fork_context(messages, source_session_id)
	marked := markForkContext(messages, sourceSessionID)
	// Python: await deep_agent.create_new_context_engine(session_id=target, messages=messages)
	if _, err := deepAgent.CreateNewContextEngine(ctx, targetSessionID, marked); err != nil {
		logger.Warn(logComponent).Err(err).Str("target", targetSessionID).
			Msg("copy_session_context(force_history): failed to seed target context")
		return false
	}
	return true
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// pythonNumericTimestamp 按 Python isinstance(value, (int, float)) 语义读取时间戳。
func pythonNumericTimestamp(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case int32:
		return float64(v), true
	case bool:
		if v {
			return 1, true
		}
		return 0, true
	default:
		return 0, false
	}
}

// truncRunes 按 rune 数截断字符串。
// S-19: Python 切片 s[:80] 是字符语义；Go 切片是字节语义，CJK 内容直接
// 字节截断会产出非法 UTF-8 乱码且预览量级缩小 3 倍，须按 rune 截断。
func truncRunes(s string, maxRune int) string {
	if utf8.RuneCountInString(s) <= maxRune {
		return s
	}
	return string([]rune(s)[:maxRune])
}

// getUniqueForkName 生成不重复的分叉标题。
// Python: _get_unique_fork_name(base_name, existing_titles)
func getUniqueForkName(baseName string, existingTitles map[string]bool) string {
	// Python: candidate = f"{base_name} (Branch)" if base_name else "(Branch)"
	candidate := ""
	if baseName != "" {
		candidate = baseName + " (Branch)"
	} else {
		candidate = "(Branch)"
	}
	if !existingTitles[candidate] {
		return candidate
	}

	// Python: pattern = re.compile(...)
	var pattern *regexp.Regexp
	if baseName != "" {
		pattern = regexp.MustCompile(`^` + regexp.QuoteMeta(baseName) + ` \(Branch(?: (\d+))?\)$`)
	} else {
		pattern = regexp.MustCompile(`^\(Branch(?: (\d+))?\)$`)
	}

	// Python: used_numbers: set[int] = {1}
	usedNumbers := map[int]bool{1: true}
	for title := range existingTitles {
		m := pattern.FindStringSubmatch(title)
		if m != nil {
			// S-03: 对齐 Python num = int(m.group(1)) if m.group(1) else 1
			if m[1] != "" {
				if n, err := strconv.Atoi(m[1]); err == nil {
					usedNumbers[n] = true
				}
			} else {
				usedNumbers[1] = true
			}
		}
	}

	// Python: next_number = 2; while next_number in used_numbers: next_number += 1
	nextNumber := 2
	for usedNumbers[nextNumber] {
		nextNumber++
	}

	if baseName != "" {
		return fmt.Sprintf("%s (Branch %d)", baseName, nextNumber)
	}
	return fmt.Sprintf("(Branch %d)", nextNumber)
}

// isSelectableUserMessage 判断消息是否为用户可选择的 turn（排除系统输出标签）。
// Python: _is_selectable_user_message(content)
func isSelectableUserMessage(content string) bool {
	for _, tag := range nonUserAuthoredTags {
		if strings.Contains(content, tag) {
			return false
		}
	}
	return true
}

// forkHistoryPrefix 返回截止到选中可见消息（含）的历史前缀。
// Python: session_ops_service.py _fork_history_prefix（:290-364）
func forkHistoryPrefix(
	records []map[string]any,
	messageID, role, content string,
	timestamp any,
) ([]map[string]any, map[string]any, error) {
	type forkCandidate struct {
		index  int
		record map[string]any
	}
	normalizedRole := strings.ToLower(strings.TrimSpace(role))
	candidates := make([]forkCandidate, 0, len(records))
	for index, record := range records {
		recordRole := strings.ToLower(strings.TrimSpace(forkStringOrEmpty(record["role"])))
		if normalizedRole == "" || recordRole == normalizedRole {
			candidates = append(candidates, forkCandidate{index: index, record: record})
		}
	}

	normalizedMessageID := strings.TrimSpace(messageID)
	if normalizedMessageID != "" {
		exact := make([]forkCandidate, 0)
		for _, item := range candidates {
			if strings.TrimSpace(forkStringOrEmpty(item.record["id"])) == normalizedMessageID {
				exact = append(exact, item)
			}
		}
		if content != "" {
			exactContent := make([]forkCandidate, 0)
			for _, item := range exact {
				if forkRecordContent(item.record) == content {
					exactContent = append(exactContent, item)
				}
			}
			if len(exactContent) > 0 {
				exact = exactContent
			}
		}
		if normalizedRole == "assistant" {
			exactFinal := make([]forkCandidate, 0)
			for _, item := range exact {
				eventType := strings.TrimSpace(forkStringOrEmpty(item.record["event_type"]))
				if eventType == "" || eventType == "chat.final" {
					exactFinal = append(exactFinal, item)
				}
			}
			if len(exactFinal) > 0 {
				exact = exactFinal
			}
		}
		if len(exact) > 0 {
			chosen := exact[len(exact)-1]
			return records[:chosen.index+1], chosen.record, nil
		}
	}

	if content != "" {
		contentMatches := make([]forkCandidate, 0)
		for _, item := range candidates {
			if forkRecordContent(item.record) == content {
				contentMatches = append(contentMatches, item)
			}
		}
		if len(contentMatches) > 0 {
			cutoffSeconds := forkTimestampSeconds(timestamp)
			var chosen forkCandidate
			if cutoffSeconds != nil {
				sort.SliceStable(contentMatches, func(i, j int) bool {
					vi := 0.0
					if ts := forkTimestampSeconds(contentMatches[i].record["timestamp"]); ts != nil {
						vi = *ts
					}
					vj := 0.0
					if ts := forkTimestampSeconds(contentMatches[j].record["timestamp"]); ts != nil {
						vj = *ts
					}
					return math.Abs(vi-*cutoffSeconds) < math.Abs(vj-*cutoffSeconds)
				})
				chosen = contentMatches[0]
			} else {
				chosen = contentMatches[len(contentMatches)-1]
			}
			return records[:chosen.index+1], chosen.record, nil
		}
	}

	cutoffSeconds := forkTimestampSeconds(timestamp)
	if cutoffSeconds != nil && len(candidates) > 0 {
		hasBest := false
		bestDistance := 0.0
		var best forkCandidate
		for _, item := range candidates {
			recordSeconds := forkTimestampSeconds(item.record["timestamp"])
			if recordSeconds == nil {
				continue
			}
			distance := math.Abs(*recordSeconds - *cutoffSeconds)
			if !hasBest || distance < bestDistance {
				hasBest = true
				bestDistance = distance
				best = item
			}
		}
		if hasBest && bestDistance <= 30 {
			return records[:best.index+1], best.record, nil
		}
	}
	return nil, nil, &ValueError{Message: "fork cutoff message not found"}
}

// forkRecordContent 读取历史记录正文（content 优先，其次 event_payload.content）。
// Python: session_ops_service.py _fork_record_content（:264-271）
func forkRecordContent(record map[string]any) string {
	if content, ok := record["content"].(string); ok && content != "" {
		return content
	}
	if payload, ok := record["event_payload"].(map[string]any); ok {
		if content, ok := payload["content"].(string); ok {
			return content
		}
	}
	if content, ok := record["content"].(string); ok {
		return content
	}
	return ""
}

// forkTimestampSeconds 解析时间戳为秒（数值/数字串/ISO 串）。
// Python: session_ops_service.py _fork_timestamp_seconds（:274-287）
func forkTimestampSeconds(value any) *float64 {
	switch v := value.(type) {
	case bool:
		f := 0.0
		if v {
			f = 1.0
		}
		return &f
	case int:
		f := float64(v)
		return &f
	case int8:
		f := float64(v)
		return &f
	case int16:
		f := float64(v)
		return &f
	case int32:
		f := float64(v)
		return &f
	case int64:
		f := float64(v)
		return &f
	case uint:
		f := float64(v)
		return &f
	case uint8:
		f := float64(v)
		return &f
	case uint16:
		f := float64(v)
		return &f
	case uint32:
		f := float64(v)
		return &f
	case uint64:
		f := float64(v)
		return &f
	case float32:
		f := float64(v)
		return &f
	case float64:
		f := v
		return &f
	case json.Number:
		if f, err := v.Float64(); err == nil {
			return &f
		}
		return nil
	case string:
		raw := strings.TrimSpace(v)
		if raw == "" {
			return nil
		}
		if f, err := strconv.ParseFloat(raw, 64); err == nil {
			return &f
		}
		iso := strings.ReplaceAll(raw, "Z", "+00:00")
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if t, err := time.Parse(layout, iso); err == nil {
				f := float64(t.Unix()) + float64(t.Nanosecond())/1e9
				return &f
			}
		}
		for _, layout := range []string{
			"2006-01-02T15:04:05", "2006-01-02 15:04:05",
			"2006-01-02T15:04", "2006-01-02 15:04", "2006-01-02",
		} {
			if t, err := time.ParseInLocation(layout, raw, time.Local); err == nil {
				f := float64(t.Unix()) + float64(t.Nanosecond())/1e9
				return &f
			}
		}
		return nil
	default:
		return nil
	}
}

// copyForkHistoryValue 深拷贝历史记录并按目标会话重绑会话标识字段。
// Python: session_ops_service.py _copy_fork_history_value（:230-261）
func copyForkHistoryValue(value any, sourceSessionID, targetSessionID string) any {
	switch v := value.(type) {
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = copyForkHistoryValue(item, sourceSessionID, targetSessionID)
		}
		return out
	case []map[string]any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = copyForkHistoryValue(item, sourceSessionID, targetSessionID)
		}
		return out
	case map[string]any:
		copied := make(map[string]any, len(v))
		for key, item := range v {
			if key == "session_usage" {
				continue
			}
			if forkHistorySessionKeys[key] {
				if s, ok := item.(string); ok && s == sourceSessionID {
					copied[key] = targetSessionID
					continue
				}
			}
			copied[key] = copyForkHistoryValue(item, sourceSessionID, targetSessionID)
		}
		return copied
	default:
		return value
	}
}

// deepCopyJSONValue 深拷贝 JSON 兼容值（map/slice 递归，标量原样）。
// Python: copy.deepcopy
func deepCopyJSONValue(value any) any {
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, item := range v {
			out[k] = deepCopyJSONValue(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = deepCopyJSONValue(item)
		}
		return out
	case []map[string]any:
		out := make([]map[string]any, len(v))
		for i, item := range v {
			if copied, ok := deepCopyJSONValue(item).(map[string]any); ok {
				out[i] = copied
			}
		}
		return out
	case []string:
		out := make([]string, len(v))
		copy(out, v)
		return out
	default:
		return value
	}
}

// normalizeForkEquipmentNames 归一化设备名单（去重保序，非字符串忽略）。
// Python: session_metadata.py _normalize_session_equipment_names（:1746-1760）
func normalizeForkEquipmentNames(value any) []string {
	var items []any
	switch v := value.(type) {
	case []any:
		items = v
	case []string:
		items = make([]any, len(v))
		for i, item := range v {
			items[i] = item
		}
	default:
		return []string{}
	}
	out := make([]string, 0, len(items))
	seen := map[string]bool{}
	for _, item := range items {
		s, ok := item.(string)
		if !ok {
			continue
		}
		name := strings.TrimSpace(s)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// forkSourceDefault 读取 source_meta.get(key, default) 语义（键存在即取原值）。
func forkSourceDefault(meta map[string]any, key string, fallback any) any {
	if v, ok := meta[key]; ok {
		return v
	}
	return fallback
}

// forkStringOrEmpty 对齐 Python str(record.get(key) or "") 的文本提取。
func forkStringOrEmpty(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case bool:
		if !v {
			return ""
		}
		return fmt.Sprintf("%v", v)
	default:
		return fmt.Sprintf("%v", v)
	}
}

// forkRecordIDText 对齐 Python str(selected_record.get("id") or "")。
func forkRecordIDText(record map[string]any) string {
	raw, ok := record["id"]
	if !ok || raw == nil {
		return ""
	}
	switch v := raw.(type) {
	case string:
		return v
	case bool:
		if !v {
			return ""
		}
		return fmt.Sprintf("%v", v)
	default:
		return fmt.Sprintf("%v", v)
	}
}

// copyFile 复制文件（对齐 Python shutil.copy2）
func copyFile(src, dst string) error {
	srcFile, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = srcFile.Close() }()

	dstFile, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer func() { _ = dstFile.Close() }()

	if _, err := io.Copy(dstFile, srcFile); err != nil {
		return err
	}

	// Python: shutil.copy2 — 复制权限
	srcInfo, err := os.Stat(src)
	if err != nil {
		return err
	}
	if err := os.Chmod(dst, srcInfo.Mode()); err != nil {
		return err
	}

	// T-13: shutil.copy2 同时复制 mtime/atime——补 Chtimes 完成对齐
	//（Chtimes 失败不影响数据完整性，对齐 copy2 的 best-effort 元数据语义）。
	if err := os.Chtimes(dst, srcInfo.ModTime(), srcInfo.ModTime()); err != nil {
		return err
	}
	return nil
}

// deepCopyMap 深拷贝 map[string]any（通过 JSON 序列化/反序列化）。
// T-04: 返回 error — 失败时调用方应跳过后续修改，避免把空 map 当深拷贝结果写入。
func deepCopyMap(m map[string]any) (map[string]any, error) {
	data, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	var result map[string]any
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, err
	}
	return result, nil
}

// flushSourceState 将运行时状态刷入 Checkpointer。
// Python: _flush_source_state(deep_agent, session_id)
func flushSourceState(deepAgent *harness.DeepAgent, sessionID string) {
	reactAgent := deepAgent.ReactAgent()
	if reactAgent == nil {
		return
	}
	modelCtx := reactAgent.ContextEngine().GetContext("default_context_id", sessionID)
	if modelCtx == nil {
		return
	}
	// Python: session_obj = getattr(ctx, "session", None)
	var sessRef = modelCtx.GetSessionRef()
	if sessRef != nil {
		deepAgent.SaveState(sessRef, deepAgent.LoadState(sessRef))
	}
}

// markForkContext 在消息头部加一条模型可见的分叉溯源 SystemMessage，
// 并剔除已带 marker 的祖先消息，避免重复叠加。
// Python: session_ops_service.py:174-199 _mark_fork_context
func markForkContext(messages []llmschema.BaseMessage, sourceSessionID string) []llmschema.BaseMessage {
	inherited := make([]llmschema.BaseMessage, 0, len(messages))
	for _, message := range messages {
		if !hasForkMarker(message) {
			inherited = append(inherited, message)
		}
	}
	marker := llmschema.NewSystemMessage(
		"This conversation was forked from chat "+sourceSessionID+
			". The messages that follow were inherited from that source chat and are available as prior conversation context. "+
			"When the user refers to the previous or source chat, answer directly from this inherited history.",
		llmschema.WithMetadata(map[string]any{forkContextMarkerMetadataKey: sourceSessionID}),
	)
	return append([]llmschema.BaseMessage{marker}, inherited...)
}

// hasForkMarker 判断消息是否已带分叉 marker。
func hasForkMarker(message llmschema.BaseMessage) bool {
	provider, ok := message.(interface{ GetMetadata() map[string]any })
	if !ok || provider == nil {
		return false
	}
	value, ok := provider.GetMetadata()[forkContextMarkerMetadataKey]
	if !ok || value == nil {
		return false
	}
	source, ok := value.(string)
	return ok && source != ""
}

// loadForkHistory 读取目标会话的 history.jsonl 记录。
// Python: load_history_records(target_session_id)
func loadForkHistory(sessionsDir, sessionID string) ([]map[string]any, error) {
	path := filepath.Join(sessionsDir, sessionID, "history.jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(string(data), "\n")
	records := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(trimmed), &record); err != nil {
			continue
		}
		records = append(records, record)
	}
	return records, nil
}

// buildContextMessagesFromHistory 把 history.jsonl 记录重建为 BaseMessage 序列。
// Python: session_ops_service.py:1211 _build_context_messages_from_history
//
// 第二个返回值是跳过（不可重建）的记录数。
//
// ⚠️ 上游该函数 297 行状态机（session_ops_service.py:1211-1508）（reasoning 缓冲 / tool_call 聚合 / tool_result
// 配对 / chat.final 收口 / 未解析 tool_call 清理）。Go 侧历史上从未迁移，
// 本轮先实现 `user` / `chat.final` 两类主干记录的重建，其余记录计入 skipped。
// 后果：force_history 分支 fork 出的会话会丢失 tool_call / tool_result 与推理内容。
// ⤵️ 完整状态机回填点：10.3.31f（IMPLEMENTATION_PLAN.md 已登记，含对拍用例要求）。
func buildContextMessagesFromHistory(records []map[string]any) ([]llmschema.BaseMessage, int) {
	messages := make([]llmschema.BaseMessage, 0, len(records))
	skipped := 0
	for _, record := range records {
		eventType, _ := record["event_type"].(string)
		switch eventType {
		case "chat.final":
			content, _ := record["content"].(string)
			if strings.TrimSpace(content) == "" {
				skipped++
				continue
			}
			messages = append(messages, llmschema.NewAssistantMessage(content))
		case "user":
			content, _ := record["content"].(string)
			if strings.TrimSpace(content) == "" {
				skipped++
				continue
			}
			messages = append(messages, llmschema.NewUserMessage(content))
		default:
			// reasoning 分片 / tool_call / tool_result / usage / 交互事件：
			// 完整状态机尚未迁移，本轮跳过。
			skipped++
		}
	}
	return messages, skipped
}
