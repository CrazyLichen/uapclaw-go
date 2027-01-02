package utils

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/tools/filesystem"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// ──────────────────────────── 结构体 ────────────────────────────

// DiffService 提供 turn-based diff 查询服务。
// Python: DiffService (diff_service.py line 20-465)
type DiffService struct {
	// agentID Agent 标识，默认 "jiuwenswarm"
	agentID string
}

// TurnDiff 单轮对话的 diff 信息。
// Python: _compute_turn_diffs / _apply_change_set_entry 的 turn dict
type TurnDiff struct {
	// TurnIndex 轮次序号（1-based，与 history 中第 N 条 user 消息对齐）
	TurnIndex int `json:"turnIndex"`
	// UserPromptPreview 用户消息预览（前 30 字符）
	UserPromptPreview string `json:"userPromptPreview"`
	// Timestamp 轮次时间戳（ISO 8601）
	Timestamp string `json:"timestamp"`
	// StartTimestamp 轮次起始时间戳
	StartTimestamp *float64 `json:"start_timestamp"`
	// EndTimestamp 轮次结束时间戳（下一个 user 消息的时间，可为空）
	EndTimestamp *float64 `json:"end_timestamp"`
	// RequestID 用户请求 ID
	RequestID string `json:"request_id"`
	// UserMessageID 用户消息 ID
	UserMessageID string `json:"user_message_id"`
	// AssistantMessageID 助手消息 ID
	AssistantMessageID string `json:"assistant_message_id"`
	// ChangeSetID 变更集 ID（由 change_sets 回填）
	ChangeSetID string `json:"change_set_id"`
	// Status 变更集状态：completed 或 discarded
	Status string `json:"status"`
	// RepoRoot 变更集关联仓库根
	RepoRoot *string `json:"repo_root"`
	// Branch 变更集关联分支
	Branch *string `json:"branch"`
	// BaseHead 变更集基线 HEAD
	BaseHead *string `json:"base_head"`
	// Files 文件变更详情
	Files map[string]*FileDiff `json:"files"`
	// Stats 统计信息
	Stats TurnStats `json:"stats"`
}

// FileDiff 单个文件的 diff 信息。
// Python: turn.files 的 file entry dict
type FileDiff struct {
	// FilePath 文件路径
	FilePath string `json:"filePath"`
	// Hunks diff 块列表
	Hunks []Hunk `json:"hunks"`
	// IsNewFile 是否是新建文件
	IsNewFile bool `json:"isNewFile"`
	// IsDeletedFile 是否是删除文件
	IsDeletedFile bool `json:"isDeletedFile"`
	// IsBinary 是否是二进制文件
	IsBinary bool `json:"isBinary"`
	// IsLargeFile 是否超过大小阈值的大文件
	IsLargeFile bool `json:"isLargeFile"`
	// IsTruncated 是否被截断（始终 false）
	IsTruncated bool `json:"isTruncated"`
	// IsUntracked 是否未跟踪文件
	IsUntracked bool `json:"isUntracked"`
	// LinesAdded 新增行数
	LinesAdded int `json:"linesAdded"`
	// LinesRemoved 删除行数
	LinesRemoved int `json:"linesRemoved"`
	// LastEditTime 最后编辑时间
	LastEditTime *string `json:"lastEditTime"`
}

// Hunk 一个 diff hunk。
type Hunk struct {
	// OldStart 旧文件起始行号
	OldStart int `json:"oldStart"`
	// OldLines 旧文件行数
	OldLines int `json:"oldLines"`
	// NewStart 新文件起始行号
	NewStart int `json:"newStart"`
	// NewLines 新文件行数
	NewLines int `json:"newLines"`
	// Lines diff 行列表（+/- 前缀标记）
	Lines []string `json:"lines"`
}

// TurnStats 轮次统计信息。
type TurnStats struct {
	// FilesChanged 变更文件数
	FilesChanged int `json:"filesChanged"`
	// LinesAdded 新增行数
	LinesAdded int `json:"linesAdded"`
	// LinesRemoved 删除行数
	LinesRemoved int `json:"linesRemoved"`
}

// FileRestoreInfo 文件恢复信息。
type FileRestoreInfo struct {
	// RestoreContent 恢复内容（nil 表示应删除文件）
	RestoreContent *string `json:"restore_content"`
	// Action 操作类型："write" 或 "delete"
	Action string `json:"action"`
}

// FileRedoInfo 文件重做信息。
// Python: get_files_to_redo 返回的每文件字典
type FileRedoInfo struct {
	// Content 重新应用内容（nil 表示应删除文件）
	Content *string `json:"content"`
	// Action 操作类型："write" 或 "delete"
	Action string `json:"action"`
}

// DiffHistoryExpiredError 历史 diff 索引仍存在但详情已无法重建。
// Python: DiffHistoryExpiredError(RuntimeError)
type DiffHistoryExpiredError struct {
	// Message 错误说明
	Message string
}

// Error 实现 error 接口。
func (e *DiffHistoryExpiredError) Error() string { return e.Message }

// historyRecord 会话历史记录。
// Python: load_history_records 返回的记录字典（按 diff 所需字段解析）
type historyRecord struct {
	// Role 角色（user/assistant）
	Role string `json:"role"`
	// Content 消息内容
	Content string `json:"content"`
	// Timestamp 时间戳
	Timestamp float64 `json:"timestamp"`
	// RequestID 请求 ID
	RequestID string `json:"request_id,omitempty"`
	// ID 消息 ID
	ID string `json:"id,omitempty"`
	// EventType 事件类型
	EventType string `json:"event_type,omitempty"`
	// Status 事件状态
	Status string `json:"status,omitempty"`
}

// changeSetEntry change_sets.json 中的单条变更集索引。
// Python: _new_change_set_entry 返回的 entry dict
type changeSetEntry struct {
	// ChangeSetID 变更集 ID
	ChangeSetID string `json:"change_set_id"`
	// TurnIndex 轮次序号
	TurnIndex int `json:"turn_index"`
	// RequestID 请求 ID
	RequestID string `json:"request_id"`
	// AssistantMessageID 助手消息 ID
	AssistantMessageID string `json:"assistant_message_id"`
	// UserMessageID 用户消息 ID
	UserMessageID string `json:"user_message_id"`
	// Timestamp 轮次时间戳
	Timestamp string `json:"timestamp"`
	// StartTimestamp 轮次起始时间戳
	StartTimestamp *float64 `json:"start_timestamp"`
	// EndTimestamp 轮次结束时间戳
	EndTimestamp *float64 `json:"end_timestamp"`
	// UserPromptPreview 用户消息预览
	UserPromptPreview string `json:"user_prompt_preview"`
	// Status 状态（completed/discarded）
	Status string `json:"status"`
	// RepoRoot 仓库根
	RepoRoot *string `json:"repo_root"`
	// Branch 分支
	Branch *string `json:"branch"`
	// BaseHead 基线 HEAD
	BaseHead *string `json:"base_head"`
	// Stats 统计信息
	Stats TurnStats `json:"stats"`
}

// opEntry 操作历史条目
type opEntry struct {
	// Action 操作类型（write/delete）
	Action string `json:"action"`
	// Timestamp 操作时间戳
	Timestamp string `json:"timestamp"`
	// OldContent 操作前内容
	OldContent *string `json:"old_content"`
	// NewContent 操作后内容
	NewContent *string `json:"new_content"`
}

// opCode diff 操作码，对齐 Python difflib.SequenceMatcher.get_opcodes() 输出
type opCode struct {
	tag string // 操作标签："equal"、"delete"、"insert"、"replace"
	i1  int    // 旧文件起始索引
	i2  int    // 旧文件结束索引（不含）
	j1  int    // 新文件起始索引
	j2  int    // 新文件结束索引（不含）
}

// fileEditInfo 单文件在时间范围内的编辑记录集合。
// Python: _find_file_edits_by_time_range 返回的 {file_path, operations} 字典
type fileEditInfo struct {
	// FilePath 文件路径
	FilePath string
	// Operations 命中的操作记录列表
	Operations []filesystem.OpHistoryEntry
}

// GitDiffEntry 工作区单个文件的 diff 条目。
// Python: get_git_diff 返回的 files 值字典
type GitDiffEntry struct {
	// FilePath 文件绝对路径
	FilePath string `json:"filePath"`
	// Status 文件状态：added/modified/deleted/renamed/missing
	Status string `json:"status"`
	// Hunks diff 块列表
	Hunks []Hunk `json:"hunks"`
	// IsNewFile 是否新文件
	IsNewFile bool `json:"isNewFile"`
	// IsDeletedFile 是否已删除文件
	IsDeletedFile bool `json:"isDeletedFile"`
	// IsBinary 是否二进制文件
	IsBinary bool `json:"isBinary"`
	// IsLargeFile 是否超过大小阈值的大文件
	IsLargeFile bool `json:"isLargeFile"`
	// IsTruncated 是否被截断（始终 false）
	IsTruncated bool `json:"isTruncated"`
	// IsUntracked 是否未跟踪文件
	IsUntracked bool `json:"isUntracked"`
	// LinesAdded 新增行数
	LinesAdded int `json:"linesAdded"`
	// LinesRemoved 删除行数
	LinesRemoved int `json:"linesRemoved"`
	// LastEditTime 最后编辑时间（工作区 diff 恒为 null）
	LastEditTime *string `json:"lastEditTime"`
}

// GitDiffStats 工作区 diff 统计信息。
// Python: get_git_diff 返回的 stats 字典
type GitDiffStats struct {
	// FilesChanged 实际变更文件总数
	FilesChanged int `json:"filesChanged"`
	// LinesAdded 新增行数
	LinesAdded int `json:"linesAdded"`
	// LinesRemoved 删除行数
	LinesRemoved int `json:"linesRemoved"`
}

// GitDiffResult 工作区 git diff 结果。
// Python: get_git_diff 返回值
type GitDiffResult struct {
	// Stats 统计信息
	Stats GitDiffStats `json:"stats"`
	// Files 按绝对路径索引的文件条目
	Files map[string]*GitDiffEntry `json:"files"`
	// FilesTruncated 是否因超过预览上限被截断
	FilesTruncated bool `json:"files_truncated"`
	// FilesLimit 预览文件数上限
	FilesLimit int `json:"files_limit"`
}

// gitDiffFileStats numstat 解析得到的单文件统计
type gitDiffFileStats struct {
	// Added 新增行数
	Added int
	// Removed 删除行数
	Removed int
	// IsBinary 是否二进制文件
	IsBinary bool
}

// gitShortstat 解析 git diff --shortstat 得到的规模统计
type gitShortstat struct {
	// FilesChanged 变更文件数
	FilesChanged int
	// LinesAdded 新增行数
	LinesAdded int
	// LinesRemoved 删除行数
	LinesRemoved int
}

// ──────────────────────────── 常量 ────────────────────────────

// logComponent 日志组件标识
const logComponent = logger.ComponentGateway

const (
	// maxFiles 工作区 diff 预览文件数上限（Python: MAX_FILES）
	maxFiles = 50
	// maxDiffSizeBytes 单文件 diff 内容字节上限（Python: MAX_DIFF_SIZE_BYTES）
	maxDiffSizeBytes = 1_000_000
	// maxFilesForDetails 变更文件数超过该值时仅返回统计（Python: MAX_FILES_FOR_DETAILS）
	maxFilesForDetails = 500
)

const (
	// rewoundKey file_ops 条目上的 conversation rewind 软删除标记
	// Python: _REWOUND_KEY = "rewound_out"
	rewoundKey = "rewound_out"
	// discardedKey file_ops 条目上的 discard 软删除标记
	// Python: _DISCARDED_KEY = "discarded_out"
	discardedKey = "discarded_out"
	// historyPriorityProjectRoot 项目目录 file_ops 优先级（Python: HISTORY_PRIORITY_PROJECT_ROOT）
	historyPriorityProjectRoot = 0
	// historyPrioritySharedWorkspace 公共 workspace file_ops 优先级（Python: HISTORY_PRIORITY_SHARED_WORKSPACE）
	historyPrioritySharedWorkspace = 10
	// historyPriorityExtraRoot 额外历史根 file_ops 优先级（Python: HISTORY_PRIORITY_EXTRA_ROOT）
	historyPriorityExtraRoot = 20
	// historyPriorityUnknown 未知来源 file_ops 优先级（Python: HISTORY_PRIORITY_UNKNOWN）
	historyPriorityUnknown = 50
)

// ──────────────────────────── 全局变量 ────────────────────────────

// diffServiceInstance DiffService 单例实例
var diffServiceInstance *DiffService

// diffServiceOnce 单例初始化 Once
var diffServiceOnce sync.Once

// changeSetMu change_sets.json 写入锁，保证同一进程内多线程惰性回填不互相覆盖。
// Python: _CHANGE_SET_LOCK = threading.Lock()
var changeSetMu sync.Mutex

// worktreeHistoryContainers 已知本地 worktree 容器目录（相对项目根）。
// Python: WORKTREE_HISTORY_CONTAINERS
var worktreeHistoryContainers = [][]string{
	{".worktrees"},
	{".jiuwen", "worktrees"},
}

// internalUntrackedDirs 不计入工作区 diff 的内部目录（Python: INTERNAL_UNTRACKED_DIRS）
var internalUntrackedDirs = map[string]bool{".agent_history": true}

// gitFileHeaderNewRe diff 新增文件头匹配（Python: file_header_new_re）
var gitFileHeaderNewRe = regexp.MustCompile(`^\+\+\+ (b/.*|".*")$`)

// gitFileHeaderOldRe diff 旧文件头匹配（Python: file_header_old_re）
var gitFileHeaderOldRe = regexp.MustCompile(`^--- (a/.*|".*")$`)

// gitHunkHeaderRe diff hunk 头匹配（Python: hunk_header_re，Go 用捕获组替代非捕获组）
var gitHunkHeaderRe = regexp.MustCompile(`^@@\s+-(\d+)(,(\d+))?\s+\+(\d+)(,(\d+))?\s+@@`)

// gitNumstatRenameRe numstat 花括号重命名匹配（Python: _parse_git_numstat 内联正则）
var gitNumstatRenameRe = regexp.MustCompile(`\{([^{}]*)\s=>\s([^{}]*)\}`)

// gitShortstatRe shortstat 输出匹配（Python: _parse_shortstat 内联正则）
var gitShortstatRe = regexp.MustCompile(`^(\d+)\s+files?\s+changed(,\s+(\d+)\s+insertions?\(\+\))?(,\s+(\d+)\s+deletions?\(-\))?`)

// gitDiffNewHeaderMultilineRe 分块匹配新增文件头（Python: _split_large_file_diffs 内联正则）
var gitDiffNewHeaderMultilineRe = regexp.MustCompile(`(?m)^\+\+\+ (b/.*|".*")$`)

// gitDiffOldHeaderMultilineRe 分块匹配旧文件头（Python: _split_large_file_diffs 内联正则）
var gitDiffOldHeaderMultilineRe = regexp.MustCompile(`(?m)^--- (a/.*|".*")$`)

// ──────────────────────────── 导出函数 ────────────────────────────

// GetDiffService 获取 DiffService 单例实例。
// Python: get_diff_service() (line 470-475)
func GetDiffService() *DiffService {
	diffServiceOnce.Do(func() {
		diffServiceInstance = &DiffService{
			agentID: "jiuwenswarm",
		}
	})
	return diffServiceInstance
}

// GetTurnDiffs 获取 session 的所有 turn diff（完整信息）。
// Python: DiffService.get_turn_diffs(session_id, project_dir, repo_context, extra_history_roots)
//
// 返回值：turn diff 列表，按时间倒序排列（最近的优先）
func (ds *DiffService) GetTurnDiffs(
	sessionID string,
	projectDir string,
	repoContext map[string]any,
	extraHistoryRoots []string,
) []TurnDiff {
	turns := ds.computeTurnDiffs(sessionID, projectDir, extraHistoryRoots)
	ds.enrichWithChangeSets(sessionID, turns, repoContext)
	// Python: list(reversed(turns))
	reversed := make([]TurnDiff, len(turns))
	for i, t := range turns {
		reversed[len(turns)-1-i] = t
	}
	return reversed
}

// GetTurnDiffSummaries 获取 session 的历史 turn diff 摘要，包含已持久化快照。
// Python: DiffService.get_turn_diff_summaries
//
// 与 GetTurnDiffs 不同，此方法会把当前 file_ops 已经无法重建、但仍存在于
// change_sets/snapshot 中的历史轮次也返回出来（例如已撤销的 turn）。
func (ds *DiffService) GetTurnDiffSummaries(
	sessionID string,
	projectDir string,
	repoContext map[string]any,
	extraHistoryRoots []string,
) []TurnDiff {
	turns := ds.computeTurnDiffs(sessionID, projectDir, extraHistoryRoots)
	ds.enrichWithChangeSets(sessionID, turns, repoContext)
	byTurn := make(map[int]TurnDiff)
	for _, t := range turns {
		byTurn[t.TurnIndex] = t
	}
	for _, entry := range ds.loadChangeSets(sessionID) {
		if entry.TurnIndex <= 0 {
			continue
		}
		if _, exists := byTurn[entry.TurnIndex]; exists {
			continue
		}
		snapshot := ds.loadTurnSnapshot(sessionID, entry.ChangeSetID)
		var turn TurnDiff
		if snapshot == nil {
			turn = *turnFromChangeSetEntry(&entry)
		} else {
			turn = *snapshot
		}
		byTurn[entry.TurnIndex] = turn
	}
	// Rewind retains snapshots, but their former turn indexes can now
	// belong to different user messages. Do not expose those stale cards.
	history := ds.readHistory(sessionID)
	userRecords := make([]historyRecord, 0, len(history))
	for _, record := range history {
		if record.Role == "user" {
			userRecords = append(userRecords, record)
		}
	}
	currentTurns := make([]TurnDiff, 0, len(byTurn))
	for index, turn := range byTurn {
		var prevRecord *historyRecord
		if index > 0 && index <= len(userRecords) {
			rec := userRecords[index-1]
			prevRecord = &rec
		}
		t := turn
		if turnMatchesHistoryRecord(&t, prevRecord) {
			currentTurns = append(currentTurns, t)
		}
	}
	sort.SliceStable(currentTurns, func(i, j int) bool {
		return currentTurns[i].TurnIndex > currentTurns[j].TurnIndex
	})
	return currentTurns
}

// GetTurnDiff 获取指定轮次的 turn diff。
// Python: DiffService.get_turn_diff
//
// 优先按 changeSetID 查询；未提供时按 turnIndex 查询。两者均不提供时返回 nil。
// 索引存在但快照损坏时返回 *DiffHistoryExpiredError。
func (ds *DiffService) GetTurnDiff(
	sessionID string,
	turnIndex *int,
	changeSetID string,
	projectDir string,
	repoContext map[string]any,
	extraHistoryRoots []string,
) (*TurnDiff, error) {
	if changeSetID == "" && turnIndex == nil {
		return nil, nil
	}
	if changeSetID != "" {
		entries := ds.loadChangeSets(sessionID)
		foundEntry := false
		for _, entry := range entries {
			if entry.ChangeSetID == changeSetID {
				foundEntry = true
				break
			}
		}
		if !foundEntry {
			if ds.loadTurnSnapshot(sessionID, changeSetID) != nil {
				return nil, &DiffHistoryExpiredError{
					Message: fmt.Sprintf("diff history expired for change_set_id=%s", changeSetID),
				}
			}
			return nil, nil
		}
		snapshot := ds.loadTurnSnapshot(sessionID, changeSetID)
		if snapshot != nil {
			return snapshot, nil
		}
		turns := ds.GetTurnDiffs(sessionID, projectDir, repoContext, extraHistoryRoots)
		for i := range turns {
			if turns[i].ChangeSetID == changeSetID {
				return &turns[i], nil
			}
		}
		return nil, &DiffHistoryExpiredError{
			Message: fmt.Sprintf("diff history expired for change_set_id=%s", changeSetID),
		}
	}
	turns := ds.GetTurnDiffs(sessionID, projectDir, repoContext, extraHistoryRoots)
	for i := range turns {
		if turns[i].TurnIndex == *turnIndex {
			return &turns[i], nil
		}
	}
	if turnIndex != nil {
		for _, entry := range ds.loadChangeSets(sessionID) {
			if entry.TurnIndex == *turnIndex {
				snapshot := ds.loadTurnSnapshot(sessionID, entry.ChangeSetID)
				if snapshot != nil {
					return snapshot, nil
				}
				return nil, &DiffHistoryExpiredError{
					Message: fmt.Sprintf("diff history expired for turn_index=%d", *turnIndex),
				}
			}
		}
	}
	return nil, nil
}

// TurnMatchesHistoryRecord 将 turn 快照与当前 history 中的 user 消息记录进行匹配。
// Python: DiffService.turn_matches_history_record
func (ds *DiffService) TurnMatchesHistoryRecord(turn *TurnDiff, record map[string]any) bool {
	if turn == nil || record == nil {
		return false
	}
	requestID, _ := record["request_id"].(string)
	id, _ := record["id"].(string)
	rec := historyRecord{
		RequestID: requestID,
		ID:        id,
		Timestamp: anyToFloat(record["timestamp"]),
	}
	return turnMatchesHistoryRecord(turn, &rec)
}

// GetFilesToRestore 返回需要恢复的文件及其目标内容。
// Python: DiffService.get_files_to_restore
//
// 对于在 turn_index 及之后所有 turn 中被修改的文件，
// 找到它们在 turn_index 开始前的状态（old_content of the first edit at/after the target turn），
// 以便恢复操作将文件写回。
func (ds *DiffService) GetFilesToRestore(
	sessionID string,
	turnIndex int,
	projectDir string,
	extraHistoryRoots []string,
) map[string]*FileRestoreInfo {
	history := ds.readHistory(sessionID)
	if len(history) == 0 {
		return nil
	}

	// 1. 找到目标 turn 的起始时间（第 N 条 user 消息的 timestamp）
	var targetTimestamp float64
	userCount := 0
	for _, record := range history {
		if record.Role == "user" {
			userCount++
			if userCount == turnIndex {
				targetTimestamp = record.Timestamp
				break
			}
		}
	}

	if targetTimestamp == 0 {
		return nil
	}

	// 2. 读取 file_ops 日志
	//    include_rewound=true: 之前的 conversation 回退只截断了对话、没有动
	//    工作区，那些被软删除的快照仍是对应文件唯一的原始内容来源，必须纳入。
	agentHistory := ds.readAgentHistory(sessionID, projectDir, extraHistoryRoots, true)

	// 3. 对于每个文件，找到第一条 timestamp >= target_timestamp 的 entry
	filesToRestore := make(map[string]*FileRestoreInfo)
	for filePath, entries := range agentHistory {
		for _, entry := range entries {
			editTime := isoToTimestamp(entry.Timestamp)
			if editTime >= targetTimestamp {
				if entry.OldContent != nil {
					filesToRestore[filePath] = &FileRestoreInfo{
						RestoreContent: entry.OldContent,
						Action:         "write",
					}
				} else {
					// 文件由 agent 创建，恢复时应删除
					filesToRestore[filePath] = &FileRestoreInfo{
						RestoreContent: nil,
						Action:         "delete",
					}
				}
				break // 只需要第一条匹配的 entry
			}
		}
	}

	return filesToRestore
}

// GetFilesToRedo 返回需要重新应用的文件及其新内容（与 GetFilesToRestore 对称）。
// Python: DiffService.get_files_to_redo
//
// discard(soft) 后 file_ops 中 timestamp >= target 的条目被标记 discarded_out。
// 本方法找出这些条目，返回它们的 new_content，供 redo 写回文件。
func (ds *DiffService) GetFilesToRedo(
	sessionID string,
	turnIndex int,
	projectDir string,
	extraHistoryRoots []string,
) map[string]*FileRedoInfo {
	history := ds.readHistory(sessionID)
	if len(history) == 0 {
		return nil
	}

	// 1. 找到目标 turn 的起始时间
	var targetTimestamp float64
	userCount := 0
	for _, record := range history {
		if record.Role == "user" {
			userCount++
			if userCount == turnIndex {
				targetTimestamp = record.Timestamp
				break
			}
		}
	}
	if targetTimestamp == 0 {
		return nil
	}

	// 2. 读取 file_ops 日志（include_rewound=true 才能看到 discarded_out 条目）
	agentHistory := ds.readAgentHistory(sessionID, projectDir, extraHistoryRoots, true)

	// 3. 对每个文件，遍历所有 timestamp >= target_timestamp 且被 discard 标记
	//    的 entry，取最后一条的 new_content（同一 turn 内可能多次编辑）。
	filesToRedo := make(map[string]*FileRedoInfo)
	for filePath, entries := range agentHistory {
		lastIndex := -1
		for idx, entry := range entries {
			if !entry.DiscardedOut {
				continue // 只看被 discard 标记的条目（非 rewind 的 rewound_out）
			}
			editTime := isoToTimestamp(entry.Timestamp)
			if editTime >= targetTimestamp {
				lastIndex = idx // 持续覆盖，保留最后一条
			}
		}
		if lastIndex < 0 {
			continue
		}
		lastEntry := entries[lastIndex]
		if lastEntry.NewContent != nil {
			filesToRedo[filePath] = &FileRedoInfo{
				Content: lastEntry.NewContent,
				Action:  "write",
			}
		} else {
			// new_content 为 nil：文件被 agent 删除，redo 时应删除
			filesToRedo[filePath] = &FileRedoInfo{
				Content: nil,
				Action:  "delete",
			}
		}
	}
	return filesToRedo
}

// MarkTurnDiscarded 将指定 turn 的 change_set 状态标记为 discarded。
// Python: DiffService.mark_turn_discarded
//
// target 为调用方已查到的该轮 turn diff 时直接复用；为 nil 时按 turnIndex 内部自查。
// 返回变更集 ID；无可标记时返回空串（Python None）。
func (ds *DiffService) MarkTurnDiscarded(
	sessionID string,
	turnIndex int,
	projectDir string,
	extraHistoryRoots []string,
	target *TurnDiff,
) string {
	if turnIndex <= 0 {
		return ""
	}
	if target == nil {
		idx := turnIndex
		var err error
		target, err = ds.GetTurnDiff(sessionID, &idx, "", projectDir, nil, extraHistoryRoots)
		if err != nil {
			target = nil
		}
	}
	if target == nil || target.ChangeSetID == "" {
		return ""
	}
	changeSetID := target.ChangeSetID
	changeSetMu.Lock()
	entries := ds.loadChangeSets(sessionID)
	changed := false
	for i := range entries {
		if entries[i].ChangeSetID == changeSetID {
			entries[i].Status = "discarded"
			changed = true
			break
		}
	}
	if changed {
		ds.saveChangeSets(sessionID, entries)
	}
	changeSetMu.Unlock()

	snapshot := ds.loadTurnSnapshot(sessionID, changeSetID)
	if snapshot == nil {
		snapshot = target
	}
	if snapshot != nil {
		snapshot.Status = "discarded"
		ds.saveTurnSnapshot(sessionID, snapshot)
	}
	return changeSetID
}

// UnmarkTurnDiscarded 将指定 turn 的 status 恢复为 completed（与 MarkTurnDiscarded 对称）。
// Python: DiffService.unmark_turn_discarded
func (ds *DiffService) UnmarkTurnDiscarded(
	sessionID string,
	turnIndex int,
	projectDir string,
	extraHistoryRoots []string,
	target *TurnDiff,
) string {
	if turnIndex <= 0 {
		return ""
	}
	if target == nil {
		idx := turnIndex
		var err error
		target, err = ds.GetTurnDiff(sessionID, &idx, "", projectDir, nil, extraHistoryRoots)
		if err != nil {
			target = nil
		}
	}
	if target == nil || target.ChangeSetID == "" {
		return ""
	}
	changeSetID := target.ChangeSetID

	// 1. 将 change_sets 的 status 显式设回 completed
	changeSetMu.Lock()
	entries := ds.loadChangeSets(sessionID)
	changed := false
	for i := range entries {
		if entries[i].ChangeSetID == changeSetID {
			entries[i].Status = "completed"
			changed = true
			break
		}
	}
	if changed {
		ds.saveChangeSets(sessionID, entries)
	}
	changeSetMu.Unlock()

	// 2. 将 snapshot 的 status 显式设回 completed
	snapshot := ds.loadTurnSnapshot(sessionID, changeSetID)
	if snapshot == nil {
		snapshot = target
	}
	if snapshot != nil {
		snapshot.Status = "completed"
		ds.saveTurnSnapshot(sessionID, snapshot)
	}

	// 3. 去掉 file_ops 中该轮条目的 discarded_out 标记
	history := ds.readHistory(sessionID)
	userCount := 0
	var targetTimestamp *float64
	for _, record := range history {
		if record.Role == "user" {
			userCount++
			if userCount == turnIndex {
				ts := record.Timestamp
				targetTimestamp = &ts
				break
			}
		}
	}
	if targetTimestamp != nil {
		ds.RestoreRewoundEntriesByTimestamp(
			sessionID, *targetTimestamp, projectDir, extraHistoryRoots, true,
		)
	}
	return changeSetID
}

// TruncateFileOpsByTimestamp 截断 file_ops 日志，移除 timestamp >= cutoffTS 的条目。
// Python: DiffService.truncate_file_ops_by_timestamp
//
// soft=false 时物理删除；soft=true 时打上软删除标记（discarded=true 打 discarded_out，
// 否则打 rewound_out）保留 old_content 供还原层使用。
func (ds *DiffService) TruncateFileOpsByTimestamp(
	sessionID string,
	cutoffTS float64,
	projectDir string,
	soft bool,
	extraHistoryRoots []string,
	discarded bool,
) {
	marker := rewoundKey
	if discarded {
		marker = discardedKey
	}
	fileOpsPaths := ds.collectSessionFileOpsPaths(sessionID, projectDir, extraHistoryRoots)
	for _, fileOpsPath := range fileOpsPaths {
		data, err := readJSONMapFile(fileOpsPath)
		if err != nil {
			logger.Warn(logComponent).Str("file_ops_path", fileOpsPath).Err(err).
				Msg("truncate_file_ops: failed to process")
			continue
		}
		if data == nil {
			continue
		}
		truncated := false
		newData := make(map[string]any)
		for filePath, entriesRaw := range data {
			entries, ok := entriesRaw.([]any)
			if !ok {
				continue
			}
			filtered := make([]any, 0, len(entries))
			for _, eRaw := range entries {
				e, ok := eRaw.(map[string]any)
				if !ok {
					filtered = append(filtered, eRaw)
					continue
				}
				entryTS, ok := parseTimestampStrict(anyToString(e["timestamp"]))
				if !ok {
					filtered = append(filtered, e) // 无法解析的条目保留
					continue
				}
				if entryTS < cutoffTS {
					filtered = append(filtered, e)
				} else if soft {
					// 保留快照(old_content)，仅对显示层隐藏
					if !truthyAny(e[marker]) {
						e[marker] = true
						truncated = true
					}
					filtered = append(filtered, e)
				} else {
					truncated = true
				}
			}
			if len(filtered) != len(entries) {
				truncated = true
			}
			if len(filtered) > 0 {
				newData[filePath] = filtered
			}
		}
		if truncated {
			if writeErr := writeJSONIndentFile(fileOpsPath, newData); writeErr != nil {
				logger.Warn(logComponent).Str("file_ops_path", fileOpsPath).Err(writeErr).
					Msg("truncate_file_ops: failed to write file_ops")
				continue
			}
			logger.Info(logComponent).
				Str("file_ops_path", filepath.Base(fileOpsPath)).
				Float64("cutoff_ts", cutoffTS).
				Bool("soft", soft).
				Str("marker", marker).
				Msg("truncate_file_ops: cleaned file_ops")
		}
	}
}

// RestoreRewoundEntriesByTimestamp 去掉 file_ops 中 timestamp >= cutoffTS 的条目的软删除标记。
// Python: DiffService.restore_rewound_entries_by_timestamp
func (ds *DiffService) RestoreRewoundEntriesByTimestamp(
	sessionID string,
	cutoffTS float64,
	projectDir string,
	extraHistoryRoots []string,
	discarded bool,
) {
	marker := rewoundKey
	if discarded {
		marker = discardedKey
	}
	fileOpsPaths := ds.collectSessionFileOpsPaths(sessionID, projectDir, extraHistoryRoots)
	for _, fileOpsPath := range fileOpsPaths {
		data, err := readJSONMapFile(fileOpsPath)
		if err != nil {
			logger.Warn(logComponent).Str("file_ops_path", fileOpsPath).Err(err).
				Msg("restore_rewound_entries: failed to process")
			continue
		}
		if data == nil {
			continue
		}
		restored := false
		newData := make(map[string]any)
		for filePath, entriesRaw := range data {
			entries, ok := entriesRaw.([]any)
			if !ok {
				continue
			}
			filtered := make([]any, 0, len(entries))
			for _, eRaw := range entries {
				e, ok := eRaw.(map[string]any)
				if !ok {
					filtered = append(filtered, eRaw)
					continue
				}
				entryTS, ok := parseTimestampStrict(anyToString(e["timestamp"]))
				if !ok {
					filtered = append(filtered, e)
					continue
				}
				if entryTS >= cutoffTS && truthyAny(e[marker]) {
					delete(e, marker)
					restored = true
				}
				filtered = append(filtered, e)
			}
			if len(filtered) > 0 {
				newData[filePath] = filtered
			}
		}
		if restored {
			if writeErr := writeJSONIndentFile(fileOpsPath, newData); writeErr != nil {
				logger.Warn(logComponent).Str("file_ops_path", fileOpsPath).Err(writeErr).
					Msg("restore_rewound_entries: failed to write file_ops")
				continue
			}
			logger.Info(logComponent).
				Str("file_ops_path", filepath.Base(fileOpsPath)).
				Float64("cutoff_ts", cutoffTS).
				Str("marker", marker).
				Msg("restore_rewound_entries: restored file_ops")
		}
	}
}

// GetProjectDirFromMetadata 从 session metadata.json 中读取项目目录。
// Python: _get_project_dir_from_metadata
//
// 读取顺序（任一命中即返回）：
//  1. channel_metadata.cwd
//  2. delivery_context.route_metadata.cwd
//  3. 顶层 project_dir（Web 等通道由 init_session_metadata 写入）
func (ds *DiffService) GetProjectDirFromMetadata(sessionID string) string {
	sessionsDir := workspace.AgentSessionsDir()
	metadataFile := filepath.Join(sessionsDir, sessionID, "metadata.json")

	data, err := os.ReadFile(metadataFile)
	if err != nil {
		return ""
	}

	var metadata map[string]any
	if err := json.Unmarshal(data, &metadata); err != nil {
		logger.Debug(logComponent).Str("metadata_file", metadataFile).Err(err).
			Msg("Failed to read metadata file")
		return ""
	}

	// 1. channel_metadata.cwd
	channelMeta, ok := metadata["channel_metadata"].(map[string]any)
	if ok {
		if cwd, ok := channelMeta["cwd"].(string); ok && strings.TrimSpace(cwd) != "" {
			return strings.TrimSpace(cwd)
		}
	}

	// 2. delivery_context.route_metadata.cwd
	deliveryCtx, ok := metadata["delivery_context"].(map[string]any)
	if ok {
		routeMeta, ok := deliveryCtx["route_metadata"].(map[string]any)
		if ok {
			if cwd, ok := routeMeta["cwd"].(string); ok && strings.TrimSpace(cwd) != "" {
				return strings.TrimSpace(cwd)
			}
		}
	}

	// 3. 顶层 project_dir（新 schema）
	if topLevel, ok := metadata["project_dir"].(string); ok && strings.TrimSpace(topLevel) != "" {
		return strings.TrimSpace(topLevel)
	}

	return ""
}

// ResolveProjectDir 解析 session 的项目目录（GetProjectDirFromMetadata 的公开入口）。
// Python: DiffService.resolve_project_dir
func (ds *DiffService) ResolveProjectDir(sessionID string) string {
	return ds.GetProjectDirFromMetadata(sessionID)
}

// GetGitDiff 获取工作区相对于 HEAD 的 git diff，含未跟踪文件行数。
// Python: DiffService.get_git_diff (line 2025-2244)
//
// 已跟踪文件走 git diff HEAD；untracked 文件（含 unborn HEAD 仓库无 commit 场景）
// 读取内容计算行数与 hunk，并累加进 stats。项目目录位于仓库根的子目录时（探测
// 继承外层仓库），统计范围仍是整个仓库：files 预览按 maxFiles 截断且项目目录内
// 文件优先，并通过 files_truncated / files_limit 提示实际文件数超出预览上限。
func (ds *DiffService) GetGitDiff(
	projectDir string,
	includeFiles, includeHunks bool,
	hunkPaths []string,
) *GitDiffResult {
	if projectDir == "" {
		return nil
	}
	repoDir, ok := getGitToplevel(projectDir)
	if !ok || repoDir == "" {
		return nil
	}
	if isInTransientGitState(repoDir) {
		return nil
	}
	effectiveIncludeFiles := includeFiles || includeHunks
	requestedHunkPaths := normalizeHunkPaths(repoDir, hunkPaths)
	priorityPrefix := projectPriorityPrefix(repoDir, projectDir)

	isPriority := func(relPath string) bool {
		return priorityPrefix != nil && strings.HasPrefix(relPath, *priorityPrefix)
	}

	files := make(map[string]*GitDiffEntry)
	totalFilesChanged := 0
	totalAdded := 0
	totalRemoved := 0

	// 1. 已跟踪文件的改动: git diff HEAD
	// 先用 --shortstat 快速探测规模，避免对超大 diff 加载完整内容
	shortstat, shortstatOK := runGitCommand(repoDir, []string{"diff", "HEAD", "--shortstat"})
	hasTrackedChanges := shortstatOK && strings.TrimSpace(shortstat) != ""

	// 解析 shortstat 取得准确的文件/行数总计
	var shortstatStats *gitShortstat
	if hasTrackedChanges {
		shortstatStats = parseShortstat(shortstat)
	}
	if shortstatStats != nil && shortstatStats.FilesChanged > maxFilesForDetails {
		// 文件数过多，仅返回统计以避免加载数百 MB 内容
		untrackedPaths := ds.listUntrackedPaths(repoDir)
		return &GitDiffResult{
			Stats: GitDiffStats{
				FilesChanged: shortstatStats.FilesChanged + len(untrackedPaths),
				LinesAdded:   shortstatStats.LinesAdded,
				LinesRemoved: shortstatStats.LinesRemoved,
			},
			Files:          map[string]*GitDiffEntry{},
			FilesTruncated: true,
			FilesLimit:     maxFiles,
		}
	}

	perFileStats := make(map[string]*gitDiffFileStats)
	perFileStatus := make(map[string]string)
	if hasTrackedChanges && !effectiveIncludeFiles && shortstatStats != nil {
		totalFilesChanged += shortstatStats.FilesChanged
		totalAdded += shortstatStats.LinesAdded
		totalRemoved += shortstatStats.LinesRemoved
	} else if hasTrackedChanges {
		numstatOutput, numstatOK := runGitCommand(repoDir, []string{"diff", "HEAD", "--numstat"})
		if numstatOK && numstatOutput != "" {
			perFileStats = parseGitNumstat(numstatOutput)
			totalFilesChanged += len(perFileStats)
			for _, stats := range perFileStats {
				totalAdded += stats.Added
				totalRemoved += stats.Removed
			}

			if effectiveIncludeFiles {
				nameStatusOutput, _ := runGitCommand(repoDir, []string{"diff", "HEAD", "--name-status"})
				porcelainStatusOutput, _ := runGitCommand(
					repoDir, []string{"-c", "core.quotepath=false", "status", "--porcelain=v1"},
				)
				perFileStatus = parseGitNameStatus(nameStatusOutput)
				for p, s := range parseGitPorcelainStatus(porcelainStatusOutput) {
					perFileStatus[p] = s
				}
			}
		}
	}

	// 2. untracked 全量路径（只列路径不读内容，行数仅统计预览内的文件），
	//    保证 stats.filesChanged 是实际总数而非预览截断后的数量。
	untrackedPaths := ds.listUntrackedPaths(repoDir)
	totalFilesChanged += len(untrackedPaths)

	// 3. 预览选择: 项目目录内文件优先（tracked 与 untracked 合并排序），
	//    上限 maxFiles，避免项目外文件（外层仓库场景）占满预览名额。
	trackedKeys := make([]string, 0, len(perFileStats))
	for p := range perFileStats {
		trackedKeys = append(trackedKeys, p)
	}
	sort.Strings(trackedKeys)
	trackedOrdered := stablePriorityOrder(trackedKeys, isPriority)
	untrackedOrdered := stablePriorityOrder(untrackedPaths, isPriority)
	var selected, selectedTracked, selectedUntracked []string
	if effectiveIncludeFiles {
		groups := [][]string{
			filterByPriority(trackedOrdered, isPriority, true),
			filterByPriority(untrackedOrdered, isPriority, true),
			filterByPriority(trackedOrdered, isPriority, false),
			filterByPriority(untrackedOrdered, isPriority, false),
		}
		for _, group := range groups {
			if len(selected) >= maxFiles {
				break
			}
			remaining := maxFiles - len(selected)
			if len(group) > remaining {
				group = group[:remaining]
			}
			selected = append(selected, group...)
		}
		for _, p := range selected {
			if _, exists := perFileStats[p]; exists {
				selectedTracked = append(selectedTracked, p)
			} else {
				selectedUntracked = append(selectedUntracked, p)
			}
		}
	} else {
		// summary 层不返回文件列表；untracked 行数统计仍取前 maxFiles 个
		// （项目目录优先），与旧口径保持一致。
		selected = []string{}
		selectedTracked = []string{}
		if len(untrackedOrdered) > maxFiles {
			selectedUntracked = untrackedOrdered[:maxFiles]
		} else {
			selectedUntracked = untrackedOrdered
		}
	}

	// 4. tracked 预览条目 + hunks
	allHunks := make(map[string][]Hunk)
	largeFiles := make(map[string]bool)
	if len(selectedTracked) > 0 && includeHunks {
		// 一次 git diff 会先把所有文件的 patch 聚合到一个字符串，
		// 即使稍后跳过 >1MB 的文件也已经造成峰值内存。按文件流式获取，
		// 超过阈值后停止保留 stdout；前端详情层通常只传当前选中的路径，
		// 因此也避免为未查看文件生成 patch。
		var detailPaths []string
		if requestedHunkPaths == nil {
			detailPaths = selectedTracked[:min(maxFiles, len(selectedTracked))]
		} else {
			for p := range requestedHunkPaths {
				if _, exists := perFileStats[p]; exists {
					detailPaths = append(detailPaths, p)
				}
			}
			sort.Strings(detailPaths)
		}
		for _, relPath := range detailPaths {
			diffOutput, isLarge, ok := runGitDiffLimited(
				repoDir,
				[]string{"--literal-pathspecs", "diff", "HEAD", "--", relPath},
				maxDiffSizeBytes,
			)
			if isLarge {
				largeFiles[relPath] = true
				continue
			}
			if !ok || diffOutput == "" {
				continue
			}
			filteredOutput, fileLarge := splitLargeFileDiffs(diffOutput)
			for p := range fileLarge {
				largeFiles[p] = true
			}
			if filteredOutput != "" {
				for p, hs := range parseGitDiffHunks(filteredOutput) {
					allHunks[p] = hs
				}
			}
		}
	}

	// 5. untracked 预览条目（仅读取选中文件的内容）
	untrackedEntries := buildUntrackedEntries(
		repoDir,
		selectedUntracked,
		includeHunks,
		requestedHunkPaths,
	)
	// 6. 按 selected 顺序组装 files（项目目录内文件优先），tracked/untracked 交错。
	for _, relPath := range selected {
		absPath := filepath.Join(repoDir, relPath)
		trackedStats, isTracked := perFileStats[relPath]
		if isTracked {
			isBinary := trackedStats.IsBinary
			isLarge := largeFiles[relPath]
			var hunks []Hunk
			if isBinary || isLarge {
				hunks = []Hunk{}
			} else if hs, exists := allHunks[relPath]; exists && hs != nil {
				hunks = hs
			} else {
				hunks = []Hunk{}
			}
			status, exists := perFileStatus[relPath]
			if !exists {
				status = "modified"
			}
			files[absPath] = &GitDiffEntry{
				FilePath:      absPath,
				Status:        status,
				Hunks:         hunks,
				IsNewFile:     status == "added",
				IsDeletedFile: status == "deleted",
				IsBinary:      isBinary,
				IsLargeFile:   isLarge,
				IsTruncated:   false,
				IsUntracked:   false,
				LinesAdded:    trackedStats.Added,
				LinesRemoved:  trackedStats.Removed,
				LastEditTime:  nil,
			}
		} else {
			entry := untrackedEntries[absPath]
			if entry == nil {
				continue
			}
			entry.Status = "added"
			files[absPath] = entry
		}
	}
	// untracked 文件无 git diff 可统计，buildUntrackedEntries 已按文件内容
	// 计算行数；此处补回 stats，避免 unborn HEAD 等场景下 lines_added 恒为 0。
	for _, entry := range untrackedEntries {
		totalAdded += entry.LinesAdded
		totalRemoved += entry.LinesRemoved
	}

	if totalFilesChanged <= 0 && len(files) == 0 {
		return nil
	}

	return &GitDiffResult{
		Stats: GitDiffStats{
			FilesChanged: totalFilesChanged,
			LinesAdded:   totalAdded,
			LinesRemoved: totalRemoved,
		},
		Files:          files,
		FilesTruncated: totalFilesChanged > maxFiles,
		FilesLimit:     maxFiles,
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// lineBreakAt 判断 s[i:] 是否以 Python str.splitlines 的行分隔符开头。
// 返回分隔符字节长度（0 表示不是分隔符）；\r\n 合并计为一个分隔符。
// Python: _LINE_BREAK_RE / _LINE_BREAK_CHARS
func lineBreakAt(s string, i int) int {
	if i >= len(s) {
		return 0
	}
	switch s[i] {
	case '\r':
		if i+1 < len(s) && s[i+1] == '\n' {
			return 2
		}
		return 1
	case '\n', '\v', '\f', 0x1c, 0x1d, 0x1e:
		return 1
	}
	r, size := utf8.DecodeRuneInString(s[i:])
	switch r {
	case '\u0085', '\u2028', '\u2029':
		return size
	}
	return 0
}

// splitLines 对齐 Python str.splitlines()（不带 keepends）。
// 按行分割，不保留行尾符，末尾空行不产生额外元素。
// 行分隔符集合与 Python 一致（\r\n、\n、\r、\v、\f、\x1c-\x1e、\x85、\u2028、\u2029）。
func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	var lines []string
	start := 0
	for i := 0; i < len(s); {
		breakLen := lineBreakAt(s, i)
		if breakLen > 0 {
			lines = append(lines, s[start:i])
			i += breakLen
			start = i
			continue
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		if size <= 0 {
			size = 1
		}
		i += size
	}
	// 末尾无换行符时，剩余内容作为最后一行
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

// splitLinesKeepEnds 对齐 Python str.splitlines(keepends=True)。
// 按行分割，保留行尾符，末尾空行不产生额外元素。
func splitLinesKeepEnds(s string) []string {
	if s == "" {
		return nil
	}
	var lines []string
	start := 0
	for i := 0; i < len(s); {
		breakLen := lineBreakAt(s, i)
		if breakLen > 0 {
			lines = append(lines, s[start:i+breakLen])
			i += breakLen
			start = i
			continue
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		if size <= 0 {
			size = 1
		}
		i += size
	}
	// 末尾无换行符时，剩余内容作为最后一行
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

// countTextLines 返回 Python str.splitlines() 的行数（不分配行列表）。
// Python: DiffService._count_text_lines
func countTextLines(content string) int {
	if content == "" {
		return 0
	}
	count := 0
	for i := 0; i < len(content); {
		breakLen := lineBreakAt(content, i)
		if breakLen > 0 {
			count++
			i += breakLen
			continue
		}
		_, size := utf8.DecodeRuneInString(content[i:])
		if size <= 0 {
			size = 1
		}
		i += size
	}
	lastRune, _ := utf8.DecodeLastRuneInString(content)
	switch lastRune {
	case '\n', '\r', '\v', '\f', 0x1c, 0x1d, 0x1e, '\u0085', '\u2028', '\u2029':
		return count
	}
	return count + 1
}

// computeTurnDiffs 计算 turn-based diffs。
// Python: _compute_turn_diffs
func (ds *DiffService) computeTurnDiffs(
	sessionID string,
	projectDir string,
	extraHistoryRoots []string,
) []TurnDiff {
	history := ds.readHistory(sessionID)
	if len(history) == 0 {
		return nil
	}

	agentHistory := ds.readAgentHistory(sessionID, projectDir, extraHistoryRoots, false)

	turns := make([]TurnDiff, 0)
	userCount := 0

	for i, record := range history {
		if record.Role == "user" {
			userCount++
			turnStart := record.Timestamp
			// Use next user message timestamp as turn end boundary.
			turnEnd := ds.findNextUserTime(history, i)
			turn := TurnDiff{
				TurnIndex:          userCount,
				UserPromptPreview:  truncate(record.Content, 30),
				Timestamp:          timestampToISO(record.Timestamp),
				StartTimestamp:     &turnStart,
				EndTimestamp:       turnEnd,
				RequestID:          record.RequestID,
				UserMessageID:      record.ID,
				AssistantMessageID: ds.findAssistantMessageID(history, i),
				Files:              make(map[string]*FileDiff),
				Stats:              TurnStats{},
			}
			turns = append(turns, turn)
		}
	}

	for i := range turns {
		fileEdits := ds.findFileEditsByTimeRange(
			agentHistory,
			*turns[i].StartTimestamp,
			turns[i].EndTimestamp,
		)

		for filePath, editInfo := range fileEdits {
			if turns[i].Files[filePath] == nil {
				turns[i].Files[filePath] = &FileDiff{
					FilePath: filePath,
					Hunks:    []Hunk{},
				}
			}

			fileEntry := turns[i].Files[filePath]
			// 累积本文件本轮全部 hunk 并按字节统一判定大文件（与工作区
			// diff 的 splitLargeFileDiffs 口径一致）。
			fileHunks := []Hunk{}
			fileDiffBytes := 0
			for _, op := range editInfo.Operations {
				remainingBytes := maxDiffSizeBytes - fileDiffBytes
				if remainingBytes < 0 {
					remainingBytes = 0
				}
				opHunks, opAdded, opRemoved, opBytes, opLarge := computeHunks(
					op.OldContent, op.NewContent, &remainingBytes,
				)
				ts := op.Timestamp
				fileEntry.LastEditTime = &ts

				if op.Action == "write" && op.OldContent == nil {
					fileEntry.IsNewFile = true
				}
				if op.NewContent == nil && op.OldContent != nil {
					fileEntry.IsDeletedFile = true
				}

				fileEntry.LinesAdded += opAdded
				fileEntry.LinesRemoved += opRemoved
				fileDiffBytes += opBytes
				if !opLarge && fileDiffBytes <= maxDiffSizeBytes {
					fileHunks = append(fileHunks, opHunks...)
				}
			}

			if fileDiffBytes > maxDiffSizeBytes {
				fileEntry.IsLargeFile = true
				fileEntry.Hunks = []Hunk{}
			} else {
				fileEntry.Hunks = fileHunks
			}
		}

		turns[i].Stats.FilesChanged = len(turns[i].Files)
		turns[i].Stats.LinesAdded = sumLinesAdded(turns[i].Files)
		turns[i].Stats.LinesRemoved = sumLinesRemoved(turns[i].Files)
	}

	// 只保留有文件变更的 turn；保留原 turnIndex（与 history 用户消息序号对齐）
	turnsWithFiles := make([]TurnDiff, 0, len(turns))
	for _, t := range turns {
		if len(t.Files) > 0 {
			turnsWithFiles = append(turnsWithFiles, t)
		}
	}
	return turnsWithFiles
}

// findNextUserTime 查找下一次 user 消息的时间戳。
// Python: _find_next_user_time
func (ds *DiffService) findNextUserTime(history []historyRecord, userIndex int) *float64 {
	for j := userIndex + 1; j < len(history); j++ {
		if history[j].Role == "user" {
			ts := history[j].Timestamp
			return &ts
		}
	}
	return nil
}

// findAssistantMessageID 查找当前 user turn 后第一条 assistant 消息 ID。
// Python: _find_assistant_message_id
func (ds *DiffService) findAssistantMessageID(history []historyRecord, userIndex int) string {
	requestID := history[userIndex].RequestID
	for j := userIndex + 1; j < len(history); j++ {
		record := history[j]
		if record.Role == "user" {
			break
		}
		if record.Role != "assistant" {
			continue
		}
		if requestID != "" {
			assistantRequestID := record.RequestID
			if assistantRequestID != "" && assistantRequestID != requestID {
				continue
			}
		}
		return record.ID
	}
	return ""
}

// readHistory 读取 session history。
// Python: _read_history -> load_history_records
func (ds *DiffService) readHistory(sessionID string) []historyRecord {
	records, err := session.ReadHistoryRecordsFor(sessionID, "")
	if err != nil {
		return nil
	}
	result := make([]historyRecord, 0, len(records))
	for _, item := range records {
		if item == nil {
			continue
		}
		role, _ := item["role"].(string)
		content, _ := item["content"].(string)
		timestamp := anyToFloat(item["timestamp"])
		requestID, _ := item["request_id"].(string)
		id, _ := item["id"].(string)
		eventType, _ := item["event_type"].(string)
		status, _ := item["status"].(string)
		result = append(result, historyRecord{
			Role:      role,
			Content:   content,
			Timestamp: timestamp,
			RequestID: requestID,
			ID:        id,
			EventType: eventType,
			Status:    status,
		})
	}
	return result
}

// isTurnEnd 判断一条记录是否是 turn 的结束。
// Python: _is_turn_end
func isTurnEnd(record historyRecord) bool {
	if record.EventType == "chat.final" {
		return true
	}
	return record.EventType == "chat.evolution_status" && record.Status == "end"
}

// readAgentHistory 读取 .agent_history（同时读取全局与 session-specific 文件并合并）。
// Python: _read_agent_history
//
// includeRewound 为 false 时过滤带 rewound_out/discarded_out 标记的软删除条目；
// 显示层（turn diff）传 false，还原层（get_files_to_restore/redo）传 true。
func (ds *DiffService) readAgentHistory(
	sessionID string,
	projectDir string,
	extraHistoryRoots []string,
	includeRewound bool,
) map[string][]filesystem.OpHistoryEntry {
	result := make(map[string][]filesystem.OpHistoryEntry)
	filePriorities := make(map[string]int)
	resultEntryPriorities := make(map[string][]int)
	resultPathByComparableKey := make(map[string]string)

	var paths []string
	addHistoryFile := func(path string, priority int) {
		paths = append(paths, path)
		key := pathKeyForHistory(path)
		if _, exists := filePriorities[key]; !exists {
			filePriorities[key] = priority
		}
	}

	// 1. 从 Agent Workspace 和 User Workspace 读取（公共位置）
	addHistoryFile(
		filepath.Join(workspace.AgentWorkspaceDir(), ".agent_history", fmt.Sprintf("file_ops_%s.json", ds.agentID)),
		historyPrioritySharedWorkspace,
	)
	addHistoryFile(
		filepath.Join(workspace.WorkspaceDir(), ".agent_history", fmt.Sprintf("file_ops_%s.json", ds.agentID)),
		historyPrioritySharedWorkspace,
	)

	// 2. session-specific file_ops 文件
	if sessionID != "" {
		for _, baseDir := range []string{workspace.AgentWorkspaceDir(), workspace.WorkspaceDir()} {
			histDir := filepath.Join(baseDir, ".agent_history")
			if info, err := os.Stat(histDir); err != nil || !info.IsDir() {
				continue
			}
			entries, err := os.ReadDir(histDir)
			if err != nil {
				continue
			}
			for _, entry := range entries {
				if ds.isValidFileOpsFile(entry.Name(), sessionID, true) {
					addHistoryFile(filepath.Join(histDir, entry.Name()), historyPrioritySharedWorkspace)
				}
			}
		}
	}

	// 3. 从项目目录读取（实际写入位置）
	if projectDir == "" && sessionID != "" {
		projectDir = ds.GetProjectDirFromMetadata(sessionID)
	}
	if projectDir != "" {
		projectHistDir := filepath.Join(projectDir, ".agent_history")
		if info, err := os.Stat(projectHistDir); err == nil && info.IsDir() {
			entries, err := os.ReadDir(projectHistDir)
			if err == nil {
				for _, entry := range entries {
					if ds.isValidFileOpsFile(entry.Name(), sessionID, false) {
						addHistoryFile(filepath.Join(projectHistDir, entry.Name()), historyPriorityProjectRoot)
					}
				}
			}
			globalFile := filepath.Join(projectHistDir, fmt.Sprintf("file_ops_%s.json", ds.agentID))
			if _, err := os.Stat(globalFile); err == nil {
				addHistoryFile(globalFile, historyPriorityProjectRoot)
			}
		}
	}

	// 额外历史根目录（含 worktree 容器与子 workspace）
	extraRoots := historyRootsWithWorktreeContainers(projectDir, extraHistoryRoots)
	for _, projectHistDir := range agentHistoryDirsForRoots(extraRoots, true) {
		if info, err := os.Stat(projectHistDir); err != nil || !info.IsDir() {
			continue
		}
		entries, err := os.ReadDir(projectHistDir)
		if err == nil {
			for _, entry := range entries {
				if ds.isValidFileOpsFile(entry.Name(), sessionID, false) {
					addHistoryFile(filepath.Join(projectHistDir, entry.Name()), historyPriorityExtraRoot)
				}
			}
		}
		globalFile := filepath.Join(projectHistDir, fmt.Sprintf("file_ops_%s.json", ds.agentID))
		if _, err := os.Stat(globalFile); err == nil {
			addHistoryFile(globalFile, historyPriorityExtraRoot)
		}
	}

	worktreeRootCache := make(map[string]*string)
	worktreeRootCached := make(map[string]bool)
	mappedFilePathForHistory := func(filePath string, historyFile string) string {
		sourceRoot := filepath.Dir(filepath.Dir(historyFile))
		sourceKey := resolvePath(sourceRoot)
		if !worktreeRootCached[sourceKey] {
			worktreeRootCache[sourceKey] = getGitCommonWorktreeRoot(sourceRoot)
			worktreeRootCached[sourceKey] = true
		}
		return mapWorktreeFilePath(filePath, sourceRoot, worktreeRootCache[sourceKey])
	}

	// 合并所有文件
	for _, historyFile := range paths {
		if _, err := os.Stat(historyFile); err != nil {
			continue
		}
		data, err := os.ReadFile(historyFile)
		if err != nil {
			continue
		}

		var fileData map[string]any
		if err := json.Unmarshal(data, &fileData); err != nil {
			logger.Warn(logComponent).
				Str("history_file", historyFile).
				Err(err).
				Msg("failed to read agent history file")
			continue
		}

		historyPriority, exists := filePriorities[pathKeyForHistory(historyFile)]
		if !exists {
			historyPriority = historyPriorityUnknown
		}

		for filePath, entriesRaw := range fileData {
			mappedFilePath := mappedFilePathForHistory(filePath, historyFile)
			normalizedPath := normalizePath(mappedFilePath)
			comparableKey := strings.ToLower(normalizedPath)
			if existingPath, ok := resultPathByComparableKey[comparableKey]; ok {
				normalizedPath = existingPath
			} else {
				resultPathByComparableKey[comparableKey] = normalizedPath
			}
			if _, ok := result[normalizedPath]; !ok {
				result[normalizedPath] = []filesystem.OpHistoryEntry{}
				resultEntryPriorities[normalizedPath] = []int{}
			}

			entriesList, ok := entriesRaw.([]any)
			if !ok {
				continue
			}
			for _, entryRaw := range entriesList {
				entryMap, ok := entryRaw.(map[string]any)
				if !ok {
					continue
				}
				entry := parseOpEntry(entryMap)
				if entry == nil {
					continue
				}
				// 软删除的快照默认对显示层不可见
				if !includeRewound && (entry.RewoundOut || entry.DiscardedOut) {
					continue
				}
				duplicateIndex := -1
				for idx, existing := range result[normalizedPath] {
					if opEntriesDuplicate(existing, *entry) {
						duplicateIndex = idx
						break
					}
				}
				if duplicateIndex >= 0 {
					priorities := resultEntryPriorities[normalizedPath]
					if duplicateIndex < len(priorities) && historyPriority < priorities[duplicateIndex] {
						result[normalizedPath][duplicateIndex] = *entry
						priorities[duplicateIndex] = historyPriority
						resultEntryPriorities[normalizedPath] = priorities
					}
					continue
				}
				result[normalizedPath] = append(result[normalizedPath], *entry)
				resultEntryPriorities[normalizedPath] = append(resultEntryPriorities[normalizedPath], historyPriority)
			}
		}
	}

	return result
}

// findFileEditsByTimeRange 根据时间范围查找文件编辑记录。
// Python: _find_file_edits_by_time_range (line 283-313)
//
// 时间区间：[startTime, endTime) 左闭右开；endTime 为 nil 表示不限上界。
func (ds *DiffService) findFileEditsByTimeRange(
	agentHistory map[string][]filesystem.OpHistoryEntry,
	startTime float64,
	endTime *float64,
) map[string]*fileEditInfo {
	fileEdits := make(map[string]*fileEditInfo)

	for filePath, entries := range agentHistory {
		for _, entry := range entries {
			editTime := isoToTimestamp(entry.Timestamp)

			if editTime >= startTime {
				if endTime == nil || editTime < *endTime {
					info, ok := fileEdits[filePath]
					if !ok {
						info = &fileEditInfo{
							FilePath:   filePath,
							Operations: []filesystem.OpHistoryEntry{},
						}
						fileEdits[filePath] = info
					}
					info.Operations = append(info.Operations, filesystem.OpHistoryEntry{
						Action:     entry.Action,
						Timestamp:  entry.Timestamp,
						OldContent: entry.OldContent,
						NewContent: entry.NewContent,
					})
				}
			}
		}
	}

	return fileEdits
}

// isValidFileOpsFile 检查文件名是否是有效的 file_ops 文件。
// Python: _is_valid_file_ops_file
//
// 文件名约定 file_ops_{agent_id}_{session_id}.json；session_id 对应父会话时
// 也接受子 agent 会话（后缀 _sub_{type}_{suffix}）的 file_ops 文件。
func (ds *DiffService) isValidFileOpsFile(name string, sessionID string, requireSession bool) bool {
	if !strings.HasPrefix(name, "file_ops_") {
		return false
	}
	if !strings.HasSuffix(name, ".json") {
		return false
	}
	if sessionID == "" {
		return !requireSession
	}
	if strings.HasSuffix(name, "_"+sessionID+".json") {
		return true
	}
	subMarker := "_" + sessionID + "_sub_"
	idx := strings.Index(name[len("file_ops_"):], subMarker)
	if idx < 0 {
		return false
	}
	markerPos := len("file_ops_") + idx
	agentID := name[len("file_ops_"):markerPos]
	return agentID != "" && !strings.Contains(agentID, "_")
}

// ──────────────────────────── change_sets 持久化 ────────────────────────────

// changeSetPath change_sets.json 路径。
// Python: _change_sets_path
func changeSetPath(sessionID string) string {
	return filepath.Join(workspace.AgentSessionsDir(), sessionID, "change_sets.json")
}

// changeSetSnapshotDir change_set 快照目录。
// Python: _change_set_snapshots_dir
func changeSetSnapshotDir(sessionID string) string {
	return filepath.Join(workspace.AgentSessionsDir(), sessionID, "change_sets")
}

// sanitizeChangeSetID 过滤 change_set_id 中不允许出现在文件名里的字符。
// Python: _change_set_snapshot_path 的 safe_id（isalnum 或 -/_ 保留，其余替换为 _）
func sanitizeChangeSetID(changeSetID string) string {
	var sb strings.Builder
	for _, ch := range changeSetID {
		if unicode.IsLetter(ch) || unicode.IsDigit(ch) || ch == '-' || ch == '_' {
			sb.WriteRune(ch)
		} else {
			sb.WriteRune('_')
		}
	}
	return sb.String()
}

// changeSetSnapshotPath turn 快照路径。
// Python: _change_set_snapshot_path
func changeSetSnapshotPath(sessionID, changeSetID string) string {
	return filepath.Join(changeSetSnapshotDir(sessionID), sanitizeChangeSetID(changeSetID)+".json")
}

// loadChangeSets 读取 change_sets.json。
// Python: _load_change_sets
func (ds *DiffService) loadChangeSets(sessionID string) []changeSetEntry {
	path := changeSetPath(sessionID)
	if _, err := os.Stat(path); err != nil {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			logger.Warn(logComponent).Str("path", path).Err(err).
				Msg("Failed to read change_sets.json")
		}
		return nil
	}
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		logger.Warn(logComponent).Str("path", path).Err(err).
			Msg("Failed to read change_sets.json")
		return nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil
	}
	entries := make([]changeSetEntry, 0, len(list))
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		entries = append(entries, changeSetEntryFromMap(m))
	}
	return entries
}

// changeSetEntryFromMap 将 change_sets.json 中的 dict 转为 changeSetEntry。
func changeSetEntryFromMap(m map[string]any) changeSetEntry {
	entry := changeSetEntry{
		ChangeSetID:        anyToString(m["change_set_id"]),
		TurnIndex:          int(anyToFloat(m["turn_index"])),
		RequestID:          anyToString(m["request_id"]),
		AssistantMessageID: anyToString(m["assistant_message_id"]),
		UserMessageID:      anyToString(m["user_message_id"]),
		Timestamp:          anyToString(m["timestamp"]),
		StartTimestamp:     floatPtrFromAny(m["start_timestamp"]),
		EndTimestamp:       floatPtrFromAny(m["end_timestamp"]),
		UserPromptPreview:  anyToString(m["user_prompt_preview"]),
		Status:             anyToString(m["status"]),
		RepoRoot:           stringPtrFromAny(m["repo_root"]),
		Branch:             stringPtrFromAny(m["branch"]),
		BaseHead:           stringPtrFromAny(m["base_head"]),
		Stats:              turnStatsFromAny(m["stats"]),
	}
	return entry
}

// floatPtrFromAny 从 JSON 数值提取 *float64（非数值/缺失返回 nil）。
func floatPtrFromAny(v any) *float64 {
	if v == nil {
		return nil
	}
	f, ok := anyToFloatOK(v)
	if !ok {
		return nil
	}
	return &f
}

// stringPtrFromAny 从 JSON 字符串提取 *string（非字符串/空串返回 nil）。
func stringPtrFromAny(v any) *string {
	s, ok := v.(string)
	if !ok || s == "" {
		return nil
	}
	return &s
}

// turnStatsFromAny 将 JSON dict 转为 TurnStats（非 dict 返回零值统计）。
func turnStatsFromAny(v any) TurnStats {
	m, ok := v.(map[string]any)
	if !ok {
		return TurnStats{}
	}
	return TurnStats{
		FilesChanged: int(anyToFloat(m["filesChanged"])),
		LinesAdded:   int(anyToFloat(m["linesAdded"])),
		LinesRemoved: int(anyToFloat(m["linesRemoved"])),
	}
}

// saveChangeSets 原子写入 change_sets.json。
// Python: _save_change_sets
func (ds *DiffService) saveChangeSets(sessionID string, changeSets []changeSetEntry) {
	path := changeSetPath(sessionID)
	if changeSets == nil {
		changeSets = []changeSetEntry{}
	}
	if err := writeJSONFileAtomic(path, changeSets); err != nil {
		logger.Warn(logComponent).Str("path", path).Err(err).
			Msg("Failed to write change_sets.json")
	}
}

// loadTurnSnapshot 读取并规范化 turn 快照。
// Python: _load_turn_snapshot
func (ds *DiffService) loadTurnSnapshot(sessionID, changeSetID string) *TurnDiff {
	if changeSetID == "" {
		return nil
	}
	path := changeSetSnapshotPath(sessionID, changeSetID)
	if _, err := os.Stat(path); err != nil {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			logger.Warn(logComponent).Str("path", path).Err(err).
				Msg("Failed to read change_set snapshot")
		}
		return nil
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	var turn TurnDiff
	if err := json.Unmarshal(trimmed, &turn); err != nil {
		logger.Warn(logComponent).Str("path", path).Err(err).
			Msg("Failed to read change_set snapshot")
		return nil
	}
	normalizeSnapshotDiffSizes(&turn)
	return &turn
}

// normalizeSnapshotDiffSizes 对已持久化快照施加单文件预览上限。
// Python: _normalize_snapshot_diff_sizes
func normalizeSnapshotDiffSizes(turn *TurnDiff) {
	if turn == nil || turn.Files == nil {
		return
	}
	for _, entry := range turn.Files {
		if entry == nil || entry.IsLargeFile {
			continue
		}
		diffBytes := 0
		isLarge := false
		for _, hunk := range entry.Hunks {
			for _, line := range hunk.Lines {
				diffBytes += len(line)
				if diffBytes > maxDiffSizeBytes {
					isLarge = true
					break
				}
			}
			if isLarge {
				break
			}
		}
		if isLarge {
			entry.IsLargeFile = true
			entry.Hunks = []Hunk{}
		}
	}
}

// saveTurnSnapshot 原子写入 turn 快照。
// Python: _save_turn_snapshot
func (ds *DiffService) saveTurnSnapshot(sessionID string, turn *TurnDiff) {
	if turn == nil {
		return
	}
	changeSetID := turn.ChangeSetID
	if changeSetID == "" {
		return
	}
	path := changeSetSnapshotPath(sessionID, changeSetID)
	if err := writeJSONFileAtomic(path, turn); err != nil {
		logger.Warn(logComponent).Str("path", path).Err(err).
			Msg("Failed to write change_set snapshot")
	}
}

// entryMatchesTurn 校验 change_set entry 是否仍属于当前 turn。
// Python: _entry_matches_turn
func entryMatchesTurn(entry *changeSetEntry, turn *TurnDiff) bool {
	entryTS := entry.Timestamp
	turnTS := turn.Timestamp
	if entryTS == "" || entryTS != turnTS {
		return false
	}
	entryRID := entry.RequestID
	turnRID := turn.RequestID
	if entryRID != "" || turnRID != "" {
		return entryRID != "" && turnRID != "" && entryRID == turnRID
	}
	return true
}

// turnFromChangeSetEntry 仅凭 change_set 索引条目重建摘要 turn。
// Python: _turn_from_change_set_entry
func turnFromChangeSetEntry(entry *changeSetEntry) *TurnDiff {
	status := entry.Status
	if status == "" {
		status = "completed"
	}
	return &TurnDiff{
		TurnIndex:          entry.TurnIndex,
		Timestamp:          entry.Timestamp,
		StartTimestamp:     entry.StartTimestamp,
		EndTimestamp:       entry.EndTimestamp,
		UserPromptPreview:  entry.UserPromptPreview,
		RequestID:          entry.RequestID,
		ChangeSetID:        entry.ChangeSetID,
		AssistantMessageID: entry.AssistantMessageID,
		UserMessageID:      entry.UserMessageID,
		Status:             status,
		RepoRoot:           entry.RepoRoot,
		Branch:             entry.Branch,
		BaseHead:           entry.BaseHead,
		Stats:              entry.Stats,
		Files:              map[string]*FileDiff{},
	}
}

// applyChangeSetEntry 把 change_set 索引元数据写回 turn。
// Python: _apply_change_set_entry
func applyChangeSetEntry(turn *TurnDiff, entry *changeSetEntry) {
	turn.ChangeSetID = entry.ChangeSetID
	if entry.RequestID != "" {
		turn.RequestID = entry.RequestID
	}
	turn.AssistantMessageID = entry.AssistantMessageID
	turn.UserMessageID = entry.UserMessageID
	status := entry.Status
	if status == "" {
		status = "completed"
	}
	turn.Status = status
	turn.RepoRoot = entry.RepoRoot
	turn.Branch = entry.Branch
	turn.BaseHead = entry.BaseHead
}

// pickRepoContextString 优先取 repo_context 中的非空字符串字段，否则回退 turn 原值。
func pickRepoContextString(repoContext map[string]any, key string, fallback *string) *string {
	if repoContext != nil {
		if v, ok := repoContext[key]; ok && truthyAny(v) {
			if s, ok := v.(string); ok {
				return &s
			}
		}
	}
	return fallback
}

// newChangeSetEntry 为 turn 创建新的 change_set 索引条目。
// Python: _new_change_set_entry
func newChangeSetEntry(sessionID string, turn *TurnDiff, turnIndex int, repoContext map[string]any) changeSetEntry {
	requestID := turn.RequestID
	csID := fmt.Sprintf("cs_%s_%d_%s", sessionID, turnIndex, randomHex(4))
	userMsgID := turn.UserMessageID
	assistantMsgID := turn.AssistantMessageID
	if requestID != "" {
		if userMsgID == "" {
			userMsgID = requestID + ":user"
		}
		if assistantMsgID == "" {
			assistantMsgID = requestID + ":assistant"
		}
	}
	return changeSetEntry{
		ChangeSetID:        csID,
		TurnIndex:          turnIndex,
		RequestID:          requestID,
		AssistantMessageID: assistantMsgID,
		UserMessageID:      userMsgID,
		Timestamp:          turn.Timestamp,
		StartTimestamp:     turn.StartTimestamp,
		EndTimestamp:       turn.EndTimestamp,
		UserPromptPreview:  turn.UserPromptPreview,
		Status:             "completed",
		RepoRoot:           pickRepoContextString(repoContext, "repo_root", turn.RepoRoot),
		Branch:             pickRepoContextString(repoContext, "branch", turn.Branch),
		BaseHead:           pickRepoContextString(repoContext, "base_head", turn.BaseHead),
		Stats:              turn.Stats,
	}
}

// enrichWithChangeSets 惰性回填 change_set 索引并合并元数据到每轮 turn。
// Python: _enrich_with_change_sets
func (ds *DiffService) enrichWithChangeSets(sessionID string, turns []TurnDiff, repoContext map[string]any) {
	if len(turns) == 0 {
		return
	}
	changeSetMu.Lock()
	defer changeSetMu.Unlock()

	existing := ds.loadChangeSets(sessionID)
	indexByTurn := make(map[int]changeSetEntry, len(existing))
	for _, entry := range existing {
		indexByTurn[entry.TurnIndex] = entry
	}

	newEntries := make([]changeSetEntry, 0)
	for i := range turns {
		turnIndex := turns[i].TurnIndex
		entry, ok := indexByTurn[turnIndex]
		if ok && entryMatchesTurn(&entry, &turns[i]) {
			applyChangeSetEntry(&turns[i], &entry)
		} else {
			entry = newChangeSetEntry(sessionID, &turns[i], turnIndex, repoContext)
			applyChangeSetEntry(&turns[i], &entry)
			newEntries = append(newEntries, entry)
			indexByTurn[turnIndex] = entry
		}
		ds.saveTurnSnapshot(sessionID, &turns[i])
	}

	if len(newEntries) > 0 {
		allEntries := make([]changeSetEntry, 0, len(indexByTurn))
		for _, entry := range indexByTurn {
			allEntries = append(allEntries, entry)
		}
		sort.SliceStable(allEntries, func(i, j int) bool {
			return allEntries[i].TurnIndex < allEntries[j].TurnIndex
		})
		ds.saveChangeSets(sessionID, allEntries)
	}
}

// turnMatchesHistoryRecord 把 turn 快照与 rewind 后当前 user 消息进行匹配。
// Python: DiffService.turn_matches_history_record
func turnMatchesHistoryRecord(turn *TurnDiff, record *historyRecord) bool {
	if record == nil {
		return false
	}
	turnRID := turn.RequestID
	recordRID := record.RequestID
	if turnRID != "" || recordRID != "" {
		return turnRID != "" && recordRID != "" && turnRID == recordRID
	}
	turnUID := turn.UserMessageID
	recordID := record.ID
	if turnUID != "" || recordID != "" {
		return turnUID != "" && recordID != "" && turnUID == recordID
	}
	if turn.StartTimestamp == nil {
		return false
	}
	return *turn.StartTimestamp == record.Timestamp
}

// randomHex 生成 nBytes 字节随机数据的十六进制字符串。
func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		now := uint64(time.Now().UnixNano())
		for i := range b {
			b[i] = byte(now >> ((uint(i) % 8) * 8))
		}
	}
	return hex.EncodeToString(b)
}

// ──────────────────────────── 历史目录与 worktree 路径 ────────────────────────────

// pathKeyForHistory 规范化历史文件路径作为去重键（对齐 os.path.normcase(resolve)）。
func pathKeyForHistory(p string) string {
	key := normalizePath(p)
	if filepath.Separator == '\\' {
		key = strings.ToLower(key)
	}
	return key
}

// expandUserHome 展开开头的 ~ / ~/（对齐 Path.expanduser 常见场景）。
func expandUserHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// defaultWorktreeHistoryRoots 返回项目根下已知的本地 worktree 容器目录。
// Python: _default_worktree_history_roots
func defaultWorktreeHistoryRoots(projectDir string) []string {
	if projectDir == "" {
		return nil
	}
	return []string{
		filepath.Join(projectDir, ".worktrees"),
		filepath.Join(projectDir, ".jiuwen", "worktrees"),
	}
}

// historyRootsWithWorktreeContainers 返回显式 roots 及每个 root 下的 worktree 容器。
// Python: _history_roots_with_worktree_containers
func historyRootsWithWorktreeContainers(projectDir string, extraHistoryRoots []string) []string {
	var roots []string
	seen := make(map[string]bool)

	addRoot := func(value string) {
		raw := strings.TrimSpace(value)
		if raw == "" {
			return
		}
		key := pathKeyForHistory(expandUserHome(raw))
		if seen[key] {
			return
		}
		seen[key] = true
		roots = append(roots, raw)
	}

	for _, root := range defaultWorktreeHistoryRoots(projectDir) {
		addRoot(root)
	}
	for _, root := range extraHistoryRoots {
		raw := strings.TrimSpace(root)
		if raw == "" {
			continue
		}
		addRoot(raw)
		for _, childRoot := range defaultWorktreeHistoryRoots(raw) {
			addRoot(childRoot)
		}
	}
	return roots
}

// agentHistoryDirsForRoots 返回 roots 及可选一级子 workspace 的 .agent_history 目录。
// Python: _agent_history_dirs_for_roots
func agentHistoryDirsForRoots(historyRoots []string, includeChildWorkspaces bool) []string {
	result := make([]string, 0, len(historyRoots))
	seen := make(map[string]bool)

	addHistoryDir := func(histDir string) {
		key := resolvePath(histDir)
		if seen[key] {
			return
		}
		seen[key] = true
		result = append(result, histDir)
	}

	for _, historyRoot := range historyRoots {
		addHistoryDir(filepath.Join(historyRoot, ".agent_history"))
		if !includeChildWorkspaces {
			continue
		}
		if info, err := os.Stat(historyRoot); err != nil || !info.IsDir() {
			continue
		}
		children, err := os.ReadDir(historyRoot)
		if err != nil {
			continue
		}
		for _, child := range children {
			childPath := filepath.Join(historyRoot, child.Name())
			if info, err := os.Stat(childPath); err == nil && info.IsDir() {
				addHistoryDir(filepath.Join(childPath, ".agent_history"))
			}
		}
	}
	return result
}

// getGitCommonWorktreeRoot 返回 linked git worktree 对应的 canonical 仓库根。
// Python: _get_git_common_worktree_root
func getGitCommonWorktreeRoot(worktreeRoot string) *string {
	if info, err := os.Stat(worktreeRoot); err != nil || !info.IsDir() {
		return nil
	}
	commonDir, ok := runGitCommand(worktreeRoot, []string{"rev-parse", "--git-common-dir"})
	if !ok || strings.TrimSpace(commonDir) == "" {
		return nil
	}
	commonPath := strings.TrimSpace(commonDir)
	if !filepath.IsAbs(commonPath) {
		commonPath = filepath.Join(worktreeRoot, commonPath)
	}
	commonPath = resolvePath(commonPath)
	if filepath.Base(commonPath) != ".git" {
		return nil
	}
	canonicalRoot := filepath.Dir(commonPath)
	worktreeResolved := resolvePath(worktreeRoot)
	canonicalResolved := resolvePath(canonicalRoot)
	if worktreeResolved == canonicalResolved {
		return nil
	}
	return &canonicalResolved
}

// mapWorktreeFilePath 将 linked worktree 中的 file_op 路径映射回 canonical 仓库。
// Python: _map_worktree_file_path
func mapWorktreeFilePath(filePath, sourceRoot string, targetRoot *string) string {
	if targetRoot == nil {
		return filePath
	}
	path := resolvePath(expandUserHome(filePath))
	source := resolvePath(expandUserHome(sourceRoot))
	rel, err := filepath.Rel(source, path)
	if err != nil {
		return filePath
	}
	if rel == "." {
		return *targetRoot
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filePath
	}
	return filepath.Join(*targetRoot, rel)
}

// collectSessionFileOpsPaths 收集所有 session-specific file_ops 文件路径。
// Python: _collect_session_file_ops_paths
func (ds *DiffService) collectSessionFileOpsPaths(sessionID, projectDir string, extraHistoryRoots []string) []string {
	var fileOpsPaths []string
	addIfNew := func(p string) {
		clean := filepath.Clean(p)
		for _, existing := range fileOpsPaths {
			if filepath.Clean(existing) == clean {
				return
			}
		}
		fileOpsPaths = append(fileOpsPaths, p)
	}

	for _, baseDir := range []string{workspace.AgentWorkspaceDir(), workspace.WorkspaceDir()} {
		histDir := filepath.Join(baseDir, ".agent_history")
		if info, err := os.Stat(histDir); err != nil || !info.IsDir() {
			continue
		}
		entries, err := os.ReadDir(histDir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if ds.isValidFileOpsFile(entry.Name(), sessionID, true) {
				fileOpsPaths = append(fileOpsPaths, filepath.Join(histDir, entry.Name()))
			}
		}
	}

	resolvedProjectDir := projectDir
	if resolvedProjectDir == "" {
		resolvedProjectDir = ds.GetProjectDirFromMetadata(sessionID)
	}
	if resolvedProjectDir != "" {
		projectHistDir := filepath.Join(resolvedProjectDir, ".agent_history")
		if info, err := os.Stat(projectHistDir); err == nil && info.IsDir() {
			entries, err := os.ReadDir(projectHistDir)
			if err == nil {
				for _, entry := range entries {
					if ds.isValidFileOpsFile(entry.Name(), sessionID, true) {
						addIfNew(filepath.Join(projectHistDir, entry.Name()))
					}
				}
			}
		}
	}

	extraRoots := historyRootsWithWorktreeContainers(resolvedProjectDir, extraHistoryRoots)
	for _, histDir := range agentHistoryDirsForRoots(extraRoots, true) {
		if info, err := os.Stat(histDir); err != nil || !info.IsDir() {
			continue
		}
		entries, err := os.ReadDir(histDir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if ds.isValidFileOpsFile(entry.Name(), sessionID, true) {
				addIfNew(filepath.Join(histDir, entry.Name()))
			}
		}
	}
	return fileOpsPaths
}

// ──────────────────────────── 通用解析与文件 JSON 辅助 ────────────────────────────

// anyToFloatOK 将 JSON 值转为 float64（支持数值与可解析字符串）。
func anyToFloatOK(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case int32:
		return float64(x), true
	case uint64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return 0, false
		}
		return f, true
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0, false
		}
		return f, true
	}
	return 0, false
}

// anyToFloat 将 JSON 值转为 float64，失败返回 0。
func anyToFloat(v any) float64 {
	f, _ := anyToFloatOK(v)
	return f
}

// anyToString 将 JSON 值转为字符串（字符串原样返回，nil 返回空串）。
func anyToString(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

// truthyAny 对齐 Python 真值语义（nil/false/0/空串/空容器为 false）。
func truthyAny(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0
	case float32:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case int32:
		return x != 0
	case uint64:
		return x != 0
	case json.Number:
		f, err := x.Float64()
		return err == nil && f != 0
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

// parseTimestampStrict 严格解析 ISO 8601 时间戳（失败返回 ok=false）。
// Python: _iso_to_timestamp（datetime.fromisoformat 抛异常）
func parseTimestampStrict(isoStr string) (float64, bool) {
	if isoStr == "" {
		return 0, false
	}
	if t, err := time.Parse(time.RFC3339Nano, isoStr); err == nil {
		return float64(t.Unix()) + float64(t.Nanosecond())/1e9, true
	}
	if t, err := time.Parse(time.RFC3339, isoStr); err == nil {
		return float64(t.Unix()) + float64(t.Nanosecond())/1e9, true
	}
	naiveLayouts := []string{
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		"2006-01-02",
	}
	for _, layout := range naiveLayouts {
		if t, err := time.ParseInLocation(layout, isoStr, time.Local); err == nil {
			return float64(t.Unix()) + float64(t.Nanosecond())/1e9, true
		}
	}
	return 0, false
}

// readJSONMapFile 读取 JSON 对象文件（非 dict 或不存在返回 nil, nil/err）。
func readJSONMapFile(path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, nil
	}
	return m, nil
}

// encodeJSONIndent 序列化为 ensure_ascii=False, indent=2 风格 JSON（不转义 HTML）。
func encodeJSONIndent(data any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(data); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// writeJSONIndentFile 直接写回缩进 JSON（用于 file_ops 清理/恢复写盘）。
func writeJSONIndentFile(path string, data any) error {
	payload, err := encodeJSONIndent(data)
	if err != nil {
		return err
	}
	return os.WriteFile(path, payload, 0o644)
}

// writeJSONFileAtomic 同目录临时文件 + rename 原子写入缩进 JSON。
func writeJSONFileAtomic(path string, data any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	payload, err := encodeJSONIndent(data)
	if err != nil {
		return err
	}
	tmpPath := fmt.Sprintf("%s.%s.tmp", path, randomHex(16))
	if err := os.WriteFile(tmpPath, payload, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// computeHunks 计算结构化 diff hunks（与 git diff --unified=3 对齐）。
// Python: DiffService._compute_hunks
//
// 返回 (hunks, linesAdded, linesRemoved, diffBytes, isLarge)。
// maxDiffBytes 不为 nil 时超过额度立即停止构造 hunk；行数统计仍按完整改动返回。
func computeHunks(oldContent, newContent *string, maxDiffBytes *int) ([]Hunk, int, int, int, bool) {
	// 处理删除文件的情况：newContent 为 nil
	if newContent == nil {
		if oldContent == nil {
			return nil, 0, 0, 0, false
		}
		if maxDiffBytes != nil && utf8.RuneCountInString(*oldContent) > *maxDiffBytes {
			return nil, 0, countTextLines(*oldContent), *maxDiffBytes + 1, true
		}
		lines := splitLines(*oldContent)
		diffBytes := 0
		for _, line := range lines {
			diffBytes += len("-" + line)
		}
		if maxDiffBytes != nil && diffBytes > *maxDiffBytes {
			return nil, 0, len(lines), *maxDiffBytes + 1, true
		}
		hunkLines := make([]string, len(lines))
		for i, line := range lines {
			hunkLines[i] = "-" + line
		}
		return []Hunk{{
			OldStart: 1,
			OldLines: len(lines),
			NewStart: 0,
			NewLines: 0,
			Lines:    hunkLines,
		}}, 0, len(lines), diffBytes, false
	}

	// 处理新建文件的情况：oldContent 为 nil
	if oldContent == nil {
		if maxDiffBytes != nil && utf8.RuneCountInString(*newContent) > *maxDiffBytes {
			return nil, countTextLines(*newContent), 0, *maxDiffBytes + 1, true
		}
		lines := splitLines(*newContent)
		diffBytes := 0
		for _, line := range lines {
			diffBytes += len("+" + line)
		}
		if maxDiffBytes != nil && diffBytes > *maxDiffBytes {
			return nil, len(lines), 0, *maxDiffBytes + 1, true
		}
		hunkLines := make([]string, len(lines))
		for i, line := range lines {
			hunkLines[i] = "+" + line
		}
		return []Hunk{{
			OldStart: 0,
			OldLines: 0,
			NewStart: 1,
			NewLines: len(lines),
			Lines:    hunkLines,
		}}, len(lines), 0, diffBytes, false
	}

	if *oldContent == *newContent {
		return nil, 0, 0, 0, false
	}

	oldLines := splitLinesKeepEnds(*oldContent)
	newLines := splitLinesKeepEnds(*newContent)
	if len(oldLines) == 0 && len(newLines) == 0 {
		return nil, 0, 0, 0, false
	}

	contextLines := 3
	opcodes := computeLineOpCodes(oldLines, newLines)
	nOld := len(oldLines)
	nNew := len(newLines)

	hunks := make([]Hunk, 0)
	linesAdded := 0
	linesRemoved := 0
	for _, op := range opcodes {
		if op.tag == "insert" || op.tag == "replace" {
			linesAdded += op.j2 - op.j1
		}
		if op.tag == "delete" || op.tag == "replace" {
			linesRemoved += op.i2 - op.i1
		}
	}
	diffBytes := 0

	rendered := func(prefix, line string) string {
		return prefix + strings.TrimRightFunc(line, unicode.IsSpace)
	}
	addLine := func(dst *[]string, s string) bool {
		diffBytes += len(s)
		if maxDiffBytes != nil && diffBytes > *maxDiffBytes {
			return false
		}
		*dst = append(*dst, s)
		return true
	}

	i := 0
	for i < len(opcodes) {
		op := opcodes[i]
		if op.tag == "equal" {
			i++
			continue
		}

		// 该 hunk 的第一个变更是 opcodes[i]；吸收后续变更，只要它们之间
		// 的 equal 段长度不超过 2*contextLines（两侧上下文可桥接）。
		oLo := max(0, op.i1-contextLines)
		nLo := max(0, op.j1-contextLines)
		lastI2 := op.i2
		lastJ2 := op.j2
		k := i + 1
		for k < len(opcodes) {
			nop := opcodes[k]
			if nop.tag == "equal" {
				if nop.i2-nop.i1 > 2*contextLines {
					break
				}
				k++
				continue
			}
			lastI2 = nop.i2
			lastJ2 = nop.j2
			k++
		}
		oHi := min(nOld, lastI2+contextLines)
		nHi := min(nNew, lastJ2+contextLines)

		// 包含前导 equal（i-1）与尾随 equal（k 存在时）以输出上下文行。
		startIdx := i
		if i-1 >= 0 && opcodes[i-1].tag == "equal" {
			startIdx = i - 1
		}
		endIdx := k
		if k < len(opcodes) && opcodes[k].tag == "equal" {
			endIdx = k + 1
		}

		lines := make([]string, 0)
		tooLarge := false
		for idx := startIdx; idx < endIdx && !tooLarge; idx++ {
			op2 := opcodes[idx]
			switch op2.tag {
			case "equal":
				for m := max(op2.i1, oLo); m < min(op2.i2, oHi); m++ {
					if !addLine(&lines, rendered(" ", oldLines[m])) {
						tooLarge = true
						break
					}
				}
			case "delete":
				for m := max(op2.i1, oLo); m < min(op2.i2, oHi); m++ {
					if !addLine(&lines, rendered("-", oldLines[m])) {
						tooLarge = true
						break
					}
				}
			case "insert":
				for m := max(op2.j1, nLo); m < min(op2.j2, nHi); m++ {
					if !addLine(&lines, rendered("+", newLines[m])) {
						tooLarge = true
						break
					}
				}
			default: // replace
				for m := max(op2.i1, oLo); m < min(op2.i2, oHi); m++ {
					if !addLine(&lines, rendered("-", oldLines[m])) {
						tooLarge = true
						break
					}
				}
				if tooLarge {
					break
				}
				for m := max(op2.j1, nLo); m < min(op2.j2, nHi); m++ {
					if !addLine(&lines, rendered("+", newLines[m])) {
						tooLarge = true
						break
					}
				}
			}
		}
		if tooLarge {
			return nil, linesAdded, linesRemoved, *maxDiffBytes + 1, true
		}

		hunks = append(hunks, Hunk{
			OldStart: oLo + 1,
			OldLines: oHi - oLo,
			NewStart: nLo + 1,
			NewLines: nHi - nLo,
			Lines:    lines,
		})
		i = k
	}

	return hunks, linesAdded, linesRemoved, diffBytes, false
}

// isoToTimestamp 将 ISO 8601 字符串转换为 Unix timestamp。
// Python: _iso_to_timestamp (line 316-319)
func isoToTimestamp(isoStr string) float64 {
	if isoStr == "" {
		return 0
	}
	// 尝试多种格式
	t, err := time.Parse(time.RFC3339Nano, isoStr)
	if err != nil {
		t, err = time.Parse(time.RFC3339, isoStr)
		if err != nil {
			return 0
		}
	}
	return float64(t.Unix()) + float64(t.Nanosecond())/1e9
}

// timestampToISO 将 Unix timestamp 转换为 ISO 8601 字符串。
// Python: _timestamp_to_iso (line 322-325)
func timestampToISO(timestamp float64) string {
	sec := int64(timestamp)
	nsec := int64((timestamp - float64(sec)) * 1e9)
	t := time.Unix(sec, nsec).UTC()
	return t.Format(time.RFC3339Nano)
}

// normalizePath 规范化路径：解析符号链接 + 绝对路径，对齐 Python Path.resolve()
func normalizePath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return strings.ToLower(strings.ReplaceAll(p, "\\", "/"))
	}
	// Python: Path.resolve() —— 统一委托公共助手（宽松解析，允许目标不存在）
	return pathutil.ResolveSymlinksLenient(abs)
}

// parseOpEntry 从 map[string]any 解析操作历史条目
func parseOpEntry(m map[string]any) *filesystem.OpHistoryEntry {
	action, _ := m["action"].(string)
	timestamp, _ := m["timestamp"].(string)
	if action == "" || timestamp == "" {
		return nil
	}

	var oldContent, newContent *string
	if v, ok := m["old_content"]; ok && v != nil {
		s, ok := v.(string)
		if ok {
			oldContent = &s
		}
	}
	if v, ok := m["new_content"]; ok && v != nil {
		s, ok := v.(string)
		if ok {
			newContent = &s
		}
	}

	return &filesystem.OpHistoryEntry{
		Action:       action,
		Timestamp:    timestamp,
		OldContent:   oldContent,
		NewContent:   newContent,
		RewoundOut:   truthyAny(m[rewoundKey]),
		DiscardedOut: truthyAny(m[discardedKey]),
	}
}

// opEntriesDuplicate 检查两条操作记录是否属于「时间戳相近（<2 秒）的同一操作」。
// Python: _read_agent_history 内重复判定（同 action + 同 old/new_content + 同秒内）
//
// 任一 timestamp 无法按 ISO 解析时不判重（Python 捕获 ValueError 后跳过该条比较）。
func opEntriesDuplicate(existing, newEntry filesystem.OpHistoryEntry) bool {
	if existing.Action != newEntry.Action {
		return false
	}
	if !stringPtrEqual(existing.OldContent, newEntry.OldContent) {
		return false
	}
	if !stringPtrEqual(existing.NewContent, newEntry.NewContent) {
		return false
	}
	t1, ok1 := parseTimestampStrict(existing.Timestamp)
	t2, ok2 := parseTimestampStrict(newEntry.Timestamp)
	if !ok1 || !ok2 {
		return false
	}
	return abs(t1-t2) < 2
}

// stringPtrEqual 比较两个字符串指针的内容是否相等（nil 与 nil 相等）。
func stringPtrEqual(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// truncate 截断字符串到指定字符数（rune 语义，对齐 Python s[:maxLen]）
func truncate(s string, maxLen int) string {
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	return string(runes[:maxLen])
}

// abs 浮点绝对值
func abs(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}

// sumLinesAdded 计算所有文件的 LinesAdded 总和
func sumLinesAdded(files map[string]*FileDiff) int {
	total := 0
	for _, f := range files {
		total += f.LinesAdded
	}
	return total
}

// sumLinesRemoved 计算所有文件的 LinesRemoved 总和
func sumLinesRemoved(files map[string]*FileDiff) int {
	total := 0
	for _, f := range files {
		total += f.LinesRemoved
	}
	return total
}

// computeLineOpCodes 使用 LCS 算法计算行级 diff 操作码。
// Python: difflib.SequenceMatcher(None, old_lines, new_lines).get_opcodes()
func computeLineOpCodes(oldLines, newLines []string) []opCode {
	m := len(oldLines)
	n := len(newLines)

	// 构建 LCS 长度矩阵（标准 DP）
	dp := make([][]int, m+1)
	for i := range dp {
		dp[i] = make([]int, n+1)
	}
	for i := 1; i <= m; i++ {
		for j := 1; j <= n; j++ {
			if oldLines[i-1] == newLines[j-1] {
				dp[i][j] = dp[i-1][j-1] + 1
			} else if dp[i-1][j] >= dp[i][j-1] {
				dp[i][j] = dp[i-1][j]
			} else {
				dp[i][j] = dp[i][j-1]
			}
		}
	}

	// 回溯 LCS 得到匹配对
	var matches [][2]int
	i, j := m, n
	for i > 0 && j > 0 {
		if oldLines[i-1] == newLines[j-1] {
			matches = append(matches, [2]int{i - 1, j - 1})
			i--
			j--
		} else if dp[i-1][j] >= dp[i][j-1] {
			i--
		} else {
			j--
		}
	}

	// 反转（回溯是从尾部开始的）
	for left, right := 0, len(matches)-1; left < right; left, right = left+1, right-1 {
		matches[left], matches[right] = matches[right], matches[left]
	}

	// 从匹配对生成 opcodes
	var codes []opCode
	oi, nj := 0, 0

	for _, match := range matches {
		mi, mj := match[0], match[1]

		// 先处理未匹配区间
		if mi > oi || mj > nj {
			if mi > oi && mj > nj {
				codes = append(codes, opCode{tag: "replace", i1: oi, i2: mi, j1: nj, j2: mj})
			} else if mi > oi {
				codes = append(codes, opCode{tag: "delete", i1: oi, i2: mi, j1: nj, j2: nj})
			} else {
				codes = append(codes, opCode{tag: "insert", i1: oi, i2: oi, j1: nj, j2: mj})
			}
		}

		// 等行（单个匹配行）
		codes = append(codes, opCode{tag: "equal", i1: mi, i2: mi + 1, j1: mj, j2: mj + 1})
		oi = mi + 1
		nj = mj + 1
	}

	// 尾部未匹配部分
	if oi < m || nj < n {
		if oi < m && nj < n {
			codes = append(codes, opCode{tag: "replace", i1: oi, i2: m, j1: nj, j2: n})
		} else if oi < m {
			codes = append(codes, opCode{tag: "delete", i1: oi, i2: m, j1: nj, j2: n})
		} else {
			codes = append(codes, opCode{tag: "insert", i1: oi, i2: m, j1: nj, j2: n})
		}
	}

	// 合并连续的 equal opcodes
	var merged []opCode
	for _, code := range codes {
		if len(merged) > 0 && merged[len(merged)-1].tag == "equal" && code.tag == "equal" &&
			merged[len(merged)-1].i2 == code.i1 && merged[len(merged)-1].j2 == code.j1 {
			merged[len(merged)-1].i2 = code.i2
			merged[len(merged)-1].j2 = code.j2
		} else {
			merged = append(merged, code)
		}
	}

	return merged
}

// decodeCEscaped 解码 git 对已去引号路径段使用的 C 风格转义。
// Python: DiffService._decode_c_escaped (line 1390-1436)
//
// 处理 \t \n \r \a \b \v \f \" \\、八进制 \NNN 与十六进制 \xNN；
// 未知转义保留反斜杠字面量。
func decodeCEscaped(inner string) string {
	simple := map[byte]byte{
		'a': 0x07, 'b': 0x08, 't': 0x09, 'n': 0x0A,
		'v': 0x0B, 'f': 0x0C, 'r': 0x0D, '"': 0x22, '\\': 0x5C,
	}
	out := make([]byte, 0, len(inner))
	i := 0
	for i < len(inner) {
		ch := inner[i]
		if ch != '\\' {
			out = append(out, ch)
			i++
			continue
		}
		i++
		if i >= len(inner) {
			break
		}
		esc := inner[i]
		if mapped, ok := simple[esc]; ok {
			out = append(out, mapped)
			i++
			continue
		}
		if esc == 'x' {
			if i+3 <= len(inner) {
				hexd := inner[i+1 : i+3]
				if v, err := strconv.ParseUint(hexd, 16, 16); err == nil {
					out = append(out, byte(v&0xFF))
					i += 3
					continue
				}
			}
		}
		if esc >= '0' && esc <= '7' {
			j := i
			octDigits := 0
			val := 0
			for j < len(inner) && inner[j] >= '0' && inner[j] <= '7' && octDigits < 3 {
				val = val*8 + int(inner[j]-'0')
				j++
				octDigits++
			}
			out = append(out, byte(val&0xFF))
			i = j
			continue
		}
		// 未知转义：原样保留反斜杠与该字符
		out = append(out, '\\')
		out = append(out, esc)
		i++
	}
	return decodeUTF8Replace(out)
}

// decodeUTF8Replace 按 UTF-8 解码，非法序列替换为 U+FFFD（对齐 errors="replace"）。
func decodeUTF8Replace(b []byte) string {
	var sb strings.Builder
	sb.Grow(len(b))
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		if r == utf8.RuneError && size == 1 {
			sb.WriteRune(utf8.RuneError)
			b = b[1:]
			continue
		}
		sb.Write(b[:size])
		b = b[size:]
	}
	return sb.String()
}

// unquoteGitPath 将 git 加引号并 C 转义的路径还原为磁盘真实相对路径。
// Python: DiffService._unquote_git_path (line 1438-1453)
func unquoteGitPath(path string) string {
	if len(path) >= 2 && strings.HasPrefix(path, `"`) && strings.HasSuffix(path, `"`) {
		return decodeCEscaped(path[1 : len(path)-1])
	}
	return path
}

// extractDiffHeaderPath 从 --- a/ / +++ b/ 文件名 token 提取磁盘相对路径。
// Python: DiffService._extract_diff_header_path (line 1455-1473)
//
// /dev/null 返回 ("", false)。引号包裹时前缀处于引号内，剥前缀后解码。
func extractDiffHeaderPath(token string) (string, bool) {
	if token == "/dev/null" {
		return "", false
	}
	quoted := len(token) >= 2 && strings.HasPrefix(token, `"`) && strings.HasSuffix(token, `"`)
	inner := token
	if quoted {
		inner = token[1 : len(token)-1]
	}
	for _, prefix := range []string{"b/", "a/"} {
		if strings.HasPrefix(inner, prefix) {
			rel := inner[len(prefix):]
			if quoted {
				return decodeCEscaped(rel), true
			}
			return rel, true
		}
	}
	if quoted {
		return decodeCEscaped(inner), true
	}
	return inner, true
}

// runGitCommand 在 projectDir 中运行 git 命令（10s 超时），返回 stdout 与是否成功。
// Python: DiffService._run_git_command (line 1475-1493)
func runGitCommand(projectDir string, args []string) (string, bool) {
	return runGitCommandWithTimeout(projectDir, args, 10*time.Second)
}

// runGitCommandWithTimeout 按指定超时运行 git 命令，失败或超时返回 false。
func runGitCommandWithTimeout(projectDir string, args []string, timeout time.Duration) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = projectDir
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	return string(out), true
}

// runGitDiffLimited 运行单文件 git diff，超过 maxBytes 时停止保留输出。
// Python: DiffService._run_git_diff_limited (line 1495-1540)
//
// 返回 (output, isLarge, ok)。stdout 仍会持续读取直至子进程退出，以免 Git
// 因管道写满而阻塞；超过 maxBytes 后不再累积内容。执行失败时 ok=false。
func runGitDiffLimited(projectDir string, args []string, maxBytes int) (string, bool, bool) {
	cmd := exec.Command("git", args...)
	cmd.Dir = projectDir
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", false, false
	}
	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return "", false, false
	}
	defer devNull.Close()
	cmd.Stderr = devNull
	if err := cmd.Start(); err != nil {
		return "", false, false
	}

	output := make([]byte, 0)
	isLarge := false
	buf := make([]byte, 64*1024)
	for {
		n, readErr := stdout.Read(buf)
		if n > 0 && !isLarge {
			if len(output)+n > maxBytes {
				output = output[:0]
				isLarge = true
			} else {
				output = append(output, buf[:n]...)
			}
		}
		if readErr != nil {
			break
		}
	}

	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()
	select {
	case waitErr := <-done:
		if waitErr != nil {
			return "", false, false
		}
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		return "", false, false
	}
	if isLarge {
		return "", true, true
	}
	return decodeUTF8Replace(output), false, true
}

// getGitToplevel 返回 git 仓库根目录；project_dir 可以是仓库内任意子目录。
// Python: DiffService._get_git_toplevel (line 1542-1561)
func getGitToplevel(projectDir string) (string, bool) {
	out, ok := runGitCommandWithTimeout(projectDir, []string{"rev-parse", "--show-toplevel"}, 5*time.Second)
	if !ok {
		return "", false
	}
	root := strings.TrimSpace(out)
	if root == "" {
		return "", false
	}
	return resolvePath(root), true
}

// resolvePath 等价 Python Path.resolve()：绝对化并解析符号链接。
func resolvePath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = p
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return abs
}

// isInTransientGitState 检测是否处于 merge/rebase/cherry-pick/revert 等瞬态状态。
// Python: DiffService._is_in_transient_git_state (line 1563-1603)
//
// rebase 判据是 rebase-merge / rebase-apply 目录，不能用 REBASE_HEAD
// （rebase 收尾后会被 Git 遗留在 .git 下）；标记集合与 project_git._is_transient_state 一致。
func isInTransientGitState(projectDir string) bool {
	out, ok := runGitCommandWithTimeout(projectDir, []string{"rev-parse", "--git-dir"}, 5*time.Second)
	if !ok {
		return false
	}
	gitDir := strings.TrimSpace(out)
	if gitDir == "" {
		return false
	}
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(projectDir, gitDir)
	}
	transientMarkers := []string{
		"MERGE_HEAD",
		"rebase-merge",
		"rebase-apply",
		"CHERRY_PICK_HEAD",
		"REVERT_HEAD",
	}
	for _, name := range transientMarkers {
		if _, err := os.Stat(filepath.Join(gitDir, name)); err == nil {
			return true
		}
	}
	return false
}

// parseGitNumstat 解析 git diff --numstat 输出为 per-file 统计。
// Python: DiffService._parse_git_numstat (line 1605-1647)
func parseGitNumstat(output string) map[string]*gitDiffFileStats {
	result := make(map[string]*gitDiffFileStats)
	for _, line := range splitLines(strings.TrimSpace(output)) {
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 3 {
			continue
		}
		addedStr, removedStr := parts[0], parts[1]
		filePath := strings.Join(parts[2:], "\t")
		// rename 的 numstat 路径需归一化为新路径，否则与 _parse_git_diff_hunks
		// 从 "+++ b/new" 提取的 key 不一致，导致 hunks 丢失。
		// 两种形式：brace 简写 a/{b => c}/d.txt -> a/c/d.txt；裸形式 old => new -> new
		for {
			loc := gitNumstatRenameRe.FindStringSubmatchIndex(filePath)
			if loc == nil {
				break
			}
			filePath = filePath[:loc[0]] + filePath[loc[4]:loc[5]] + filePath[loc[1]:]
		}
		if idx := strings.LastIndex(filePath, " => "); idx >= 0 {
			filePath = strings.TrimSpace(filePath[idx+4:])
		}
		filePath = unquoteGitPath(filePath)
		isBinary := addedStr == "-" && removedStr == "-"
		added := 0
		removed := 0
		if !isBinary {
			if v, err := strconv.Atoi(addedStr); err == nil {
				added = v
			}
			if v, err := strconv.Atoi(removedStr); err == nil {
				removed = v
			}
		}
		result[filePath] = &gitDiffFileStats{
			Added:    added,
			Removed:  removed,
			IsBinary: isBinary,
		}
	}
	return result
}

// parseGitNameStatus 解析 git diff --name-status 输出为路径到状态的映射。
// Python: DiffService._parse_git_name_status (line 1649-1675)
func parseGitNameStatus(output string) map[string]string {
	result := make(map[string]string)
	for _, line := range splitLines(output) {
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 2 {
			continue
		}
		code := strings.TrimSpace(parts[0])
		statusLetter := byte('M')
		if len(code) > 0 {
			statusLetter = code[0]
		}
		var path string
		if statusLetter == 'R' && len(parts) >= 3 {
			path = strings.Join(parts[2:], "\t")
		} else {
			path = strings.Join(parts[1:], "\t")
		}
		path = unquoteGitPath(path)
		status := "modified"
		switch statusLetter {
		case 'A':
			status = "added"
		case 'D':
			status = "deleted"
		case 'R':
			status = "renamed"
		case 'C':
			status = "added"
		case 'T', 'M':
			status = "modified"
		}
		result[path] = status
	}
	return result
}

// parseGitPorcelainStatus 解析 git status --porcelain=v1 输出为路径到状态的映射。
// Python: DiffService._parse_git_porcelain_status (line 1677-1708)
func parseGitPorcelainStatus(output string) map[string]string {
	result := make(map[string]string)
	for _, line := range splitLines(output) {
		if len(line) < 4 {
			continue
		}
		xStatus := line[0]
		yStatus := line[1]
		rawPath := line[3:]
		var path string
		if strings.HasPrefix(rawPath, `"`) {
			path = unquoteGitPath(rawPath)
		} else if idx := strings.LastIndex(rawPath, " -> "); idx >= 0 {
			path = rawPath[idx+4:]
		} else {
			path = rawPath
		}
		path = unquoteGitPath(strings.TrimSpace(path))

		var status string
		switch {
		case xStatus == '?' && yStatus == '?':
			status = "added"
		case xStatus == 'R' || yStatus == 'R':
			status = "renamed"
		case yStatus == 'D' && xStatus != 'D':
			status = "missing"
		case xStatus == 'D' || yStatus == 'D':
			status = "deleted"
		case xStatus == 'A' || yStatus == 'A':
			status = "added"
		default:
			status = "modified"
		}
		result[path] = status
	}
	return result
}

// parseShortstat 解析 git diff --shortstat 输出。
// Python: DiffService._parse_shortstat (line 1710-1727)
func parseShortstat(output string) *gitShortstat {
	matches := gitShortstatRe.FindStringSubmatch(strings.TrimSpace(output))
	if matches == nil {
		return nil
	}
	filesChanged, _ := strconv.Atoi(matches[1])
	linesAdded := 0
	if matches[3] != "" {
		linesAdded, _ = strconv.Atoi(matches[3])
	}
	linesRemoved := 0
	if matches[5] != "" {
		linesRemoved, _ = strconv.Atoi(matches[5])
	}
	return &gitShortstat{
		FilesChanged: filesChanged,
		LinesAdded:   linesAdded,
		LinesRemoved: linesRemoved,
	}
}

// parseGitDiffHunks 解析 git diff 输出为按文件分组的 hunk 列表。
// Python: DiffService._parse_git_diff_hunks (line 1729-1811)
func parseGitDiffHunks(output string) map[string][]Hunk {
	files := make(map[string][]Hunk)
	var currentFile string
	var currentHunk *Hunk

	for _, line := range splitLines(output) {
		// 检测文件头（优先 +++ b/ 行）
		if m := gitFileHeaderNewRe.FindStringSubmatch(line); m != nil {
			if resolved, ok := extractDiffHeaderPath(m[1]); ok {
				currentFile = resolved
				if _, exists := files[currentFile]; !exists {
					files[currentFile] = []Hunk{}
				}
				currentHunk = nil
			}
			continue
		}
		// 回退：对于删除文件，+++ b/ 不匹配，从 --- a/ 行提取文件路径
		if m := gitFileHeaderOldRe.FindStringSubmatch(line); m != nil {
			if resolved, ok := extractDiffHeaderPath(m[1]); ok {
				currentFile = resolved
				if _, exists := files[currentFile]; !exists {
					files[currentFile] = []Hunk{}
				}
				currentHunk = nil
			}
			continue
		}
		if currentFile == "" {
			continue
		}
		// 检测 hunk 头
		if m := gitHunkHeaderRe.FindStringSubmatch(line); m != nil {
			oldStart, _ := strconv.Atoi(m[1])
			oldLines := 1
			if m[3] != "" {
				oldLines, _ = strconv.Atoi(m[3])
			}
			newStart, _ := strconv.Atoi(m[4])
			newLines := 1
			if m[6] != "" {
				newLines, _ = strconv.Atoi(m[6])
			}
			hunk := Hunk{
				OldStart: oldStart,
				OldLines: oldLines,
				NewStart: newStart,
				NewLines: newLines,
				Lines:    []string{},
			}
			files[currentFile] = append(files[currentFile], hunk)
			currentHunk = &files[currentFile][len(files[currentFile])-1]
			continue
		}
		if currentHunk == nil {
			continue
		}
		// 收集 hunk 行（+, -, 空格前缀的上下文行）
		if strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-") || strings.HasPrefix(line, " ") {
			currentHunk.Lines = append(currentHunk.Lines, line)
		}
	}
	return files
}

// splitLargeFileDiffs 将 git diff 输出按文件切分，跳过超过阈值的文件块。
// Python: DiffService._split_large_file_diffs (line 1813-1847)
func splitLargeFileDiffs(output string) (string, map[string]bool) {
	largeFiles := make(map[string]bool)
	if output == "" {
		return "", largeFiles
	}
	chunks := strings.Split(output, "diff --git ")
	var kept strings.Builder
	for _, chunk := range chunks {
		if chunk == "" {
			continue
		}
		full := "diff --git " + chunk
		if len(full) > maxDiffSizeBytes {
			if m := gitDiffNewHeaderMultilineRe.FindStringSubmatch(full); m != nil {
				if resolved, ok := extractDiffHeaderPath(m[1]); ok {
					largeFiles[resolved] = true
				}
			} else if m2 := gitDiffOldHeaderMultilineRe.FindStringSubmatch(full); m2 != nil {
				if resolved, ok := extractDiffHeaderPath(m2[1]); ok {
					largeFiles[resolved] = true
				}
			}
			continue
		}
		kept.WriteString(full)
	}
	return kept.String(), largeFiles
}

// listUntrackedPaths 枚举仓库内全部 untracked 相对路径（不读取文件内容）。
// Python: DiffService._list_untracked_paths (line 1849-1873)
func (ds *DiffService) listUntrackedPaths(repoDir string) []string {
	output, ok := runGitCommand(repoDir, []string{
		"-c", "core.quotepath=false", "ls-files", "--others", "--exclude-standard",
	})
	if !ok || strings.TrimSpace(output) == "" {
		return []string{}
	}
	paths := []string{}
	for _, line := range splitLines(strings.TrimSpace(output)) {
		relPath := strings.TrimSpace(line)
		if relPath == "" {
			continue
		}
		relPath = unquoteGitPath(relPath)
		if isInternalUntrackedPath(relPath) {
			continue
		}
		paths = append(paths, relPath)
	}
	return paths
}

// buildUntrackedEntries 为指定 untracked 相对路径构建条目（读取内容计算行数与 hunk）。
// Python: DiffService._build_untracked_entries (line 1875-1977)
func buildUntrackedEntries(
	repoDir string,
	relPaths []string,
	includeHunks bool,
	hunkPaths map[string]bool,
) map[string]*GitDiffEntry {
	files := make(map[string]*GitDiffEntry)
	for _, relPath := range relPaths {
		absPath := filepath.Join(repoDir, relPath)

		entry := &GitDiffEntry{
			FilePath:     absPath,
			Hunks:        []Hunk{},
			IsNewFile:    true,
			IsBinary:     false,
			IsLargeFile:  false,
			IsTruncated:  false,
			IsUntracked:  true,
			LinesAdded:   0,
			LinesRemoved: 0,
			LastEditTime: nil,
		}

		// 符号链接不解引用：避免未跟踪 symlink 指向工作区外敏感/超大文件
		if info, err := os.Lstat(absPath); err == nil && info.Mode()&os.ModeSymlink != 0 {
			files[absPath] = entry
			continue
		}

		// 二进制探测：前 8KB 出现 NUL 字节视为二进制，不计行数
		f, err := os.Open(absPath)
		if err != nil {
			files[absPath] = entry
			continue
		}
		head := make([]byte, 8192)
		n, _ := f.Read(head)
		_ = f.Close()
		if bytes.IndexByte(head[:n], 0) >= 0 {
			entry.IsBinary = true
			files[absPath] = entry
			continue
		}

		// 流式逐行读取：完整行数计入 stats；大文件判定按累加渲染后 diff
		// （"+{line}"）的 UTF-8 字节数，超过阈值标记 isLargeFile 且不返回内容。
		data, err := os.ReadFile(absPath)
		if err != nil {
			files[absPath] = entry
			continue
		}
		text := decodeUTF8Replace(data)
		hunkLines := []string{}
		totalLines := 0
		diffBytes := 0
		isLarge := false
		wantsHunks := includeHunks && (hunkPaths == nil || hunkPaths[relPath] || hunkPaths[absPath])
		for _, line := range splitLinesKeepEnds(text) {
			totalLines++
			if isLarge {
				continue
			}
			stripped := strings.TrimRight(line, "\r\n")
			diffBytes += len([]byte("+" + stripped))
			if diffBytes > maxDiffSizeBytes {
				isLarge = true
				hunkLines = hunkLines[:0]
			} else if wantsHunks {
				hunkLines = append(hunkLines, stripped)
			}
		}

		if isLarge {
			entry.IsLargeFile = true
		} else if wantsHunks {
			lines := make([]string, len(hunkLines))
			for i, l := range hunkLines {
				lines[i] = "+" + l
			}
			entry.Hunks = []Hunk{{
				OldStart: 0,
				OldLines: 0,
				NewStart: 1,
				NewLines: len(hunkLines),
				Lines:    lines,
			}}
		}
		entry.IsTruncated = false
		entry.LinesAdded = totalLines
		files[absPath] = entry
	}
	return files
}

// isInternalUntrackedPath 判断路径是否落在内部忽略目录中。
// Python: DiffService._is_internal_untracked_path (line 1979-1982)
func isInternalUntrackedPath(relPath string) bool {
	for _, part := range strings.Split(filepath.ToSlash(relPath), "/") {
		if internalUntrackedDirs[part] {
			return true
		}
	}
	return false
}

// normalizeHunkPaths 将请求的详情路径归一化为仓库相对 POSIX 路径集合。
// Python: DiffService._normalize_hunk_paths (line 1984-2006)
func normalizeHunkPaths(repoDir string, hunkPaths []string) map[string]bool {
	if len(hunkPaths) == 0 {
		return nil
	}
	result := make(map[string]bool)
	for _, raw := range hunkPaths {
		text := strings.TrimSpace(raw)
		if text == "" {
			continue
		}
		rel := text
		if filepath.IsAbs(text) {
			if r, err := filepath.Rel(repoDir, text); err == nil {
				rel = r
			}
		}
		rel = strings.ReplaceAll(rel, "\\", "/")
		rel = strings.TrimLeft(rel, "/")
		result[rel] = true
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

// projectPriorityPrefix 项目目录严格位于仓库根之内时，返回其相对路径前缀。
// Python: DiffService._project_priority_prefix (line 2008-2023)
func projectPriorityPrefix(repoDir, projectDir string) *string {
	rel, err := filepath.Rel(repoDir, resolvePath(projectDir))
	if err != nil {
		return nil
	}
	rel = strings.ReplaceAll(rel, "\\", "/")
	if rel == "" || rel == "." || strings.HasPrefix(rel, "../") {
		return nil
	}
	prefix := strings.TrimRight(rel, "/") + "/"
	return &prefix
}

// stablePriorityOrder 保持原顺序的稳定排序：priority 文件排前，非 priority 排后。
func stablePriorityOrder(paths []string, isPriority func(string) bool) []string {
	ordered := make([]string, len(paths))
	copy(ordered, paths)
	sort.SliceStable(ordered, func(i, j int) bool {
		return isPriority(ordered[i]) && !isPriority(ordered[j])
	})
	return ordered
}

// filterByPriority 按是否 priority 过滤保序切片。
func filterByPriority(paths []string, isPriority func(string) bool, want bool) []string {
	result := make([]string, 0, len(paths))
	for _, p := range paths {
		if isPriority(p) == want {
			result = append(result, p)
		}
	}
	return result
}
