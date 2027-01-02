package utils

import (
	"bytes"
	"context"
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
	"unicode/utf8"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/tools/filesystem"
)

// ──────────────────────────── 结构体 ────────────────────────────

// DiffService 提供 turn-based diff 查询服务。
// Python: DiffService (diff_service.py line 20-465)
type DiffService struct {
	// agentID Agent 标识，默认 "jiuwenswarm"
	agentID string
}

// TurnDiff 单轮对话的 diff 信息。
// Python: _compute_turn_diffs 返回值中的每个 turn dict
type TurnDiff struct {
	// TurnIndex 轮次序号（1-based）
	TurnIndex int `json:"turnIndex"`
	// UserPromptPreview 用户消息预览（前 30 字符）
	UserPromptPreview string `json:"userPromptPreview"`
	// Timestamp 轮次时间戳（ISO 8601）
	Timestamp string `json:"timestamp"`
	// StartTimestamp 轮次起始时间戳
	StartTimestamp float64 `json:"start_timestamp"`
	// EndTimestamp 轮次结束时间戳（下一个 user 消息的时间）
	EndTimestamp float64 `json:"end_timestamp"`
	// Files 文件变更详情
	Files map[string]*FileDiff `json:"files"`
	// Stats 统计信息
	Stats TurnStats `json:"stats"`
}

// FileDiff 单个文件的 diff 信息。
type FileDiff struct {
	// FilePath 文件路径
	FilePath string `json:"filePath"`
	// Hunks diff 块列表
	Hunks []Hunk `json:"hunks"`
	// IsNewFile 是否是新建文件
	IsNewFile bool `json:"isNewFile"`
	// LinesAdded 新增行数
	LinesAdded int `json:"linesAdded"`
	// LinesRemoved 删除行数
	LinesRemoved int `json:"linesRemoved"`
	// LastEditTime 最后编辑时间
	LastEditTime string `json:"lastEditTime"`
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

// historyRecord 会话历史记录
type historyRecord struct {
	// Role 角色（user/assistant）
	Role string `json:"role"`
	// Content 消息内容
	Content string `json:"content"`
	// Timestamp 时间戳
	Timestamp float64 `json:"timestamp"`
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

// ──────────────────────────── 全局变量 ────────────────────────────

// diffServiceInstance DiffService 单例实例
var diffServiceInstance *DiffService

// diffServiceOnce 单例初始化 Once
var diffServiceOnce sync.Once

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
// Python: DiffService.get_turn_diffs(session_id, project_dir) (line 26-37)
//
// 返回值：turn diff 列表，按时间倒序排列（最近的优先）
func (ds *DiffService) GetTurnDiffs(sessionID string, projectDir string) []TurnDiff {
	turns := ds.computeTurnDiffs(sessionID, projectDir)
	// Python: list(reversed(turns))
	reversed := make([]TurnDiff, len(turns))
	for i, t := range turns {
		reversed[len(turns)-1-i] = t
	}
	return reversed
}

// GetFilesToRestore 返回需要恢复的文件及其目标内容。
// Python: DiffService.get_files_to_restore(session_id, turn_index, project_dir) (line 405-464)
//
// 对于在 turn_index 及之后所有 turn 中被修改的文件，
// 找到它们在 turn_index 开始前的状态（old_content of the first edit at/after the target turn），
// 以便恢复操作将文件写回。
func (ds *DiffService) GetFilesToRestore(sessionID string, turnIndex int, projectDir string) map[string]*FileRestoreInfo {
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

	// 2. 读取 file_ops 日志
	agentHistory := ds.readAgentHistory(sessionID, projectDir)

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

// GetProjectDirFromMetadata 从 session metadata.json 中读取项目目录。
// Python: _get_project_dir_from_metadata (line 159-181)
func (ds *DiffService) GetProjectDirFromMetadata(sessionID string) string {
	sessionsDir := workspace.AgentSessionsDir()
	metadataFile := filepath.Join(sessionsDir, sessionID, "metadata.json")

	data, err := os.ReadFile(metadataFile)
	if err != nil {
		return ""
	}

	var metadata map[string]any
	if err := json.Unmarshal(data, &metadata); err != nil {
		return ""
	}

	// 从 channel_metadata.cwd 或 delivery_context.route_metadata.cwd 获取
	channelMeta, ok := metadata["channel_metadata"].(map[string]any)
	if ok {
		if cwd, ok := channelMeta["cwd"].(string); ok && cwd != "" {
			return strings.TrimSpace(cwd)
		}
	}

	deliveryCtx, ok := metadata["delivery_context"].(map[string]any)
	if ok {
		routeMeta, ok := deliveryCtx["route_metadata"].(map[string]any)
		if ok {
			if cwd, ok := routeMeta["cwd"].(string); ok && cwd != "" {
				return strings.TrimSpace(cwd)
			}
		}
	}

	return ""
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

// splitLines 对齐 Python str.splitlines()（不带 keepends）。
// 按行分割，不保留行尾符，末尾空行不产生额外元素。
// 正确处理 \r\n 和 \r 行尾符。
func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	var lines []string
	start := 0
	for i := 0; i < len(s); {
		c := s[i]
		var lineEnd int
		var nextStart int
		switch c {
		case '\r':
			if i+1 < len(s) && s[i+1] == '\n' {
				lineEnd = i // 不含 \r\n
				nextStart = i + 2
			} else {
				lineEnd = i // 不含 \r
				nextStart = i + 1
			}
		case '\n':
			lineEnd = i // 不含 \n
			nextStart = i + 1
		default:
			i++
			continue
		}
		lines = append(lines, s[start:lineEnd])
		start = nextStart
		i = nextStart
	}
	// 末尾无换行符时，剩余内容作为最后一行
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

// splitLinesKeepEnds 对齐 Python str.splitlines(keepends=True)。
// 按行分割，保留行尾符（\n、\r\n、\r），末尾空行不产生额外元素。
func splitLinesKeepEnds(s string) []string {
	if s == "" {
		return nil
	}
	var lines []string
	start := 0
	for i := 0; i < len(s); {
		c := s[i]
		var lineEnd int
		var nextStart int
		switch c {
		case '\r':
			if i+1 < len(s) && s[i+1] == '\n' {
				lineEnd = i + 2 // 含 \r\n
				nextStart = i + 2
			} else {
				lineEnd = i + 1 // 含 \r
				nextStart = i + 1
			}
		case '\n':
			lineEnd = i + 1 // 含 \n
			nextStart = i + 1
		default:
			i++
			continue
		}
		lines = append(lines, s[start:lineEnd])
		start = nextStart
		i = nextStart
	}
	// 末尾无换行符时，剩余内容作为最后一行
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

// computeTurnDiffs 计算 turn-based diffs。
// Python: _compute_turn_diffs (line 39-125)
func (ds *DiffService) computeTurnDiffs(sessionID string, projectDir string) []TurnDiff {
	history := ds.readHistory(sessionID)
	agentHistory := ds.readAgentHistory(sessionID, projectDir)

	if len(history) == 0 {
		return nil
	}

	var turns []TurnDiff

	for i, record := range history {
		if record.Role == "user" {
			turnStart := record.Timestamp
			turnEnd := ds.findNextUserTime(history, i)

			turn := TurnDiff{
				TurnIndex:         len(turns) + 1,
				UserPromptPreview: truncate(record.Content, 30),
				Timestamp:         timestampToISO(record.Timestamp),
				StartTimestamp:    turnStart,
				EndTimestamp:      turnEnd,
				Files:             make(map[string]*FileDiff),
				Stats:             TurnStats{},
			}
			turns = append(turns, turn)
		}
	}

	// 为每个 turn 匹配文件编辑
	for i := range turns {
		fileEdits := ds.findFileEditsByTimeRange(
			agentHistory,
			turns[i].StartTimestamp,
			turns[i].EndTimestamp,
		)

		for filePath, editInfo := range fileEdits {
			if turns[i].Files[filePath] == nil {
				turns[i].Files[filePath] = &FileDiff{
					FilePath: filePath,
				}
			}

			for _, op := range editInfo {
				hunks := computeHunks(op.OldContent, op.NewContent)
				turns[i].Files[filePath].Hunks = append(turns[i].Files[filePath].Hunks, hunks...)
				turns[i].Files[filePath].LastEditTime = op.Timestamp

				if op.Action == "write" && op.OldContent == nil {
					turns[i].Files[filePath].IsNewFile = true
				}

				for _, hunk := range hunks {
					for _, line := range hunk.Lines {
						if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") {
							turns[i].Files[filePath].LinesAdded++
						} else if strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---") {
							turns[i].Files[filePath].LinesRemoved++
						}
					}
				}
			}
		}

		turns[i].Stats.FilesChanged = len(turns[i].Files)
		turns[i].Stats.LinesAdded = sumLinesAdded(turns[i].Files)
		turns[i].Stats.LinesRemoved = sumLinesRemoved(turns[i].Files)
	}

	// 只保留有文件变更的 turn
	var turnsWithFiles []TurnDiff
	for _, t := range turns {
		if len(t.Files) > 0 {
			turnsWithFiles = append(turnsWithFiles, t)
		}
	}
	return turnsWithFiles
}

// findNextUserTime 查找下一次 user 消息的时间戳。
// Python: _find_next_user_time (line 138-145)
// 返回 0 表示"无下一个用户消息"（对齐 Python 返回 None，Go 用 0 表示语义等价，下游以 endTime == 0 判断）
func (ds *DiffService) findNextUserTime(history []historyRecord, userIndex int) float64 {
	for j := userIndex + 1; j < len(history); j++ {
		if history[j].Role == "user" {
			return history[j].Timestamp
		}
	}
	return 0
}

// readHistory 读取 session history。
// Python: _read_history (line 148-156)
func (ds *DiffService) readHistory(sessionID string) []historyRecord {
	sessionsDir := workspace.AgentSessionsDir()
	historyFile := filepath.Join(sessionsDir, sessionID, "history.json")

	data, err := os.ReadFile(historyFile)
	if err != nil {
		return nil
	}

	var records []historyRecord
	if err := json.Unmarshal(data, &records); err != nil {
		return nil
	}
	return records
}

// readAgentHistory 读取 .agent_history 目录下多个文件并合并。
// Python: _read_agent_history (line 195-281)
func (ds *DiffService) readAgentHistory(sessionID string, projectDir string) map[string][]filesystem.OpHistoryEntry {
	result := make(map[string][]filesystem.OpHistoryEntry)

	// 收集所有 history 文件路径
	var paths []string

	// 1. 从 Agent Workspace 和 User Workspace 读取
	agentHistDir := filepath.Join(workspace.AgentWorkspaceDir(), ".agent_history")
	userHistDir := filepath.Join(workspace.WorkspaceDir(), ".agent_history")

	paths = append(paths,
		filepath.Join(agentHistDir, fmt.Sprintf("file_ops_%s.json", ds.agentID)),
		filepath.Join(userHistDir, fmt.Sprintf("file_ops_%s.json", ds.agentID)),
	)

	// 2. session-specific file_ops 文件
	for _, baseDir := range []string{workspace.AgentWorkspaceDir(), workspace.WorkspaceDir()} {
		histDir := filepath.Join(baseDir, ".agent_history")
		entries, err := os.ReadDir(histDir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if ds.isValidFileOpsFile(entry.Name(), sessionID, true) {
				paths = append(paths, filepath.Join(histDir, entry.Name()))
			}
		}
	}

	// 3. 从项目目录读取
	if projectDir == "" && sessionID != "" {
		projectDir = ds.GetProjectDirFromMetadata(sessionID)
	}
	if projectDir != "" {
		projectHistDir := filepath.Join(projectDir, ".agent_history")
		entries, err := os.ReadDir(projectHistDir)
		if err == nil {
			for _, entry := range entries {
				if ds.isValidFileOpsFile(entry.Name(), sessionID, false) {
					paths = append(paths, filepath.Join(projectHistDir, entry.Name()))
				}
			}
			// 全局 file_ops 文件
			globalFile := filepath.Join(projectHistDir, fmt.Sprintf("file_ops_%s.json", ds.agentID))
			if _, err := os.Stat(globalFile); err == nil {
				paths = append(paths, globalFile)
			}
		}
	}

	// 合并所有文件
	for _, historyFile := range paths {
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

		for filePath, entriesRaw := range fileData {
			normalizedPath := normalizePath(filePath)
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

				// 去重：检查时间戳相近（±2秒）的相同操作
				if !isDuplicateEntry(result[normalizedPath], entry) {
					result[normalizedPath] = append(result[normalizedPath], *entry)
				}
			}
		}
	}

	// 对每个文件的 entries 按时间排序
	for filePath, entries := range result {
		sort.Slice(entries, func(i, j int) bool {
			return isoToTimestamp(entries[i].Timestamp) < isoToTimestamp(entries[j].Timestamp)
		})
		result[filePath] = entries
	}

	return result
}

// findFileEditsByTimeRange 根据时间范围查找文件编辑记录。
// Python: _find_file_edits_by_time_range (line 283-313)
func (ds *DiffService) findFileEditsByTimeRange(
	agentHistory map[string][]filesystem.OpHistoryEntry,
	startTime, endTime float64,
) map[string][]filesystem.OpHistoryEntry {
	fileEdits := make(map[string][]filesystem.OpHistoryEntry)

	for filePath, entries := range agentHistory {
		for _, entry := range entries {
			editTime := isoToTimestamp(entry.Timestamp)

			if editTime >= startTime {
				if endTime == 0 || editTime < endTime {
					fileEdits[filePath] = append(fileEdits[filePath], entry)
				}
			}
		}
	}

	return fileEdits
}

// isValidFileOpsFile 检查文件名是否是有效的 file_ops 文件。
// Python: _is_valid_file_ops_file (line 183-193)
func (ds *DiffService) isValidFileOpsFile(name string, sessionID string, requireSession bool) bool {
	prefix := fmt.Sprintf("file_ops_%s_", ds.agentID)
	if !strings.HasPrefix(name, prefix) {
		return false
	}
	if !strings.HasSuffix(name, ".json") {
		return false
	}
	if requireSession {
		return sessionID != "" && strings.Contains(name, sessionID)
	}
	return sessionID == "" || strings.Contains(name, sessionID)
}

// computeHunks 计算结构化 diff hunks（line-level）。
// Python: _compute_hunks (line 327-392)
// 使用简易行级 diff 算法（对齐 Python difflib.SequenceMatcher 的 line-level 输出）
func computeHunks(oldContent, newContent *string) []Hunk {
	// 处理删除文件的情况：newContent 为 nil
	if newContent == nil {
		if oldContent == nil {
			return nil
		}
		lines := splitLines(*oldContent)
		hunkLines := make([]string, len(lines))
		for i, line := range lines {
			hunkLines[i] = "-" + line
		}
		return []Hunk{
			{
				OldStart: 1,
				OldLines: len(lines),
				NewStart: 0,
				NewLines: 0,
				Lines:    hunkLines,
			},
		}
	}

	// 处理新建文件的情况：oldContent 为 nil
	if oldContent == nil {
		lines := splitLines(*newContent)
		hunkLines := make([]string, len(lines))
		for i, line := range lines {
			hunkLines[i] = "+" + line
		}
		return []Hunk{
			{
				OldStart: 0,
				OldLines: 0,
				NewStart: 1,
				NewLines: len(lines),
				Lines:    hunkLines,
			},
		}
	}

	// 行级 diff：对齐 Python difflib.SequenceMatcher(None, old_lines, new_lines)
	oldLines := splitLinesKeepEnds(*oldContent)
	newLines := splitLinesKeepEnds(*newContent)

	if len(oldLines) == 0 && len(newLines) == 0 {
		return nil
	}

	// 使用 LCS（最长公共子序列）计算 line-level opcodes
	opcodes := computeLineOpCodes(oldLines, newLines)

	var hunks []Hunk
	var currentHunk *Hunk

	for _, op := range opcodes {
		switch op.tag {
		case "equal":
			if currentHunk != nil {
				hunks = append(hunks, *currentHunk)
				currentHunk = nil
			}

		case "delete":
			if currentHunk == nil {
				currentHunk = &Hunk{
					OldStart: op.i1 + 1,
					NewStart: op.j1 + 1,
				}
			}
			for k := op.i1; k < op.i2; k++ {
				// Python: line.rstrip() 去除行尾符
				currentHunk.Lines = append(currentHunk.Lines, "-"+strings.TrimRight(oldLines[k], "\r\n"))
			}
			currentHunk.OldLines += op.i2 - op.i1

		case "insert":
			if currentHunk == nil {
				currentHunk = &Hunk{
					OldStart: op.i1 + 1,
					NewStart: op.j1 + 1,
				}
			}
			for k := op.j1; k < op.j2; k++ {
				// Python: line.rstrip() 去除行尾符
				currentHunk.Lines = append(currentHunk.Lines, "+"+strings.TrimRight(newLines[k], "\r\n"))
			}
			currentHunk.NewLines += op.j2 - op.j1

		case "replace":
			if currentHunk == nil {
				currentHunk = &Hunk{
					OldStart: op.i1 + 1,
					NewStart: op.j1 + 1,
				}
			}
			for k := op.i1; k < op.i2; k++ {
				// Python: line.rstrip() 去除行尾符
				currentHunk.Lines = append(currentHunk.Lines, "-"+strings.TrimRight(oldLines[k], "\r\n"))
			}
			currentHunk.OldLines += op.i2 - op.i1
			for k := op.j1; k < op.j2; k++ {
				// Python: line.rstrip() 去除行尾符
				currentHunk.Lines = append(currentHunk.Lines, "+"+strings.TrimRight(newLines[k], "\r\n"))
			}
			currentHunk.NewLines += op.j2 - op.j1
		}
	}

	if currentHunk != nil {
		hunks = append(hunks, *currentHunk)
	}

	return hunks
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
		Action:     action,
		Timestamp:  timestamp,
		OldContent: oldContent,
		NewContent: newContent,
	}
}

// isDuplicateEntry 检查是否是重复条目（时间戳相近 ±2秒，相同操作）
func isDuplicateEntry(existing []filesystem.OpHistoryEntry, newEntry *filesystem.OpHistoryEntry) bool {
	for _, e := range existing {
		if e.Action == newEntry.Action {
			t1 := isoToTimestamp(e.Timestamp)
			t2 := isoToTimestamp(newEntry.Timestamp)
			if abs(t1-t2) < 2 {
				return true
			}
		}
	}
	return false
}

// truncate 截断字符串到指定长度
func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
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
