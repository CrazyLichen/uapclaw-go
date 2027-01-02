// DiffStatusService 面向 Web 的 diff 状态聚合服务。
// Python: jiuwenswarm/server/runtime/session/git_diff_status.py
//
// 聚合"当前工作区 diff"与"上一轮对话 diff"两路来源，复用
// DiffService 的 GetGitDiff / GetTurnDiffSummaries 并转换为 snake_case schema，
// 合并 ProjectGitService 的 repo 状态。
//
// 结构偏差登记（Python → Go）：Python 该模块位于
// server/runtime/session/git_diff_status.py 并直接 import server.utils.diff_service；
// Go 侧 server/utils 包已依赖 server/runtime/session（diff_service.go），
// 反向导入会形成包循环依赖，因此本文件落在 server/utils 包内，
// 函数与步骤逐一对齐 Python。
package utils

import (
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// ──────────────────────────── 结构体 ────────────────────────────

// DiffStats Diff 变更统计，DiffSummary 和 DiffTurnSummary 共用。
// Python: DiffStats
type DiffStats struct {
	// FilesChanged 变更文件数
	FilesChanged int
	// LinesAdded 新增行数
	LinesAdded int
	// LinesRemoved 删除行数
	LinesRemoved int
}

// DiffHunk 单个 hunk 的结构化表示。
// Python: DiffHunk
type DiffHunk struct {
	// OldStart 旧文件起始行号
	OldStart int
	// OldLines 旧文件行数
	OldLines int
	// NewStart 新文件起始行号
	NewStart int
	// NewLines 新文件行数
	NewLines int
	// Lines diff 行列表
	Lines []string
}

// DiffFileEntry 单个文件的 diff 条目。
// Python: DiffFileEntry
type DiffFileEntry struct {
	// FilePath 相对仓库根的文件路径
	FilePath string
	// Status 文件状态：modified | added | deleted | renamed | missing
	Status string
	// LinesAdded 新增行数
	LinesAdded int
	// LinesRemoved 删除行数
	LinesRemoved int
	// IsBinary 是否二进制文件
	IsBinary bool
	// IsNewFile 是否新文件
	IsNewFile bool
	// IsDeletedFile 是否已删除文件
	IsDeletedFile bool
	// IsUntracked 是否未跟踪文件
	IsUntracked bool
	// IsLargeFile 是否大文件
	IsLargeFile bool
	// IsTruncated 是否被截断
	IsTruncated bool
	// Hunks diff 块列表
	Hunks []DiffHunk
}

// DiffSummary 当前工作区 diff 的摘要对象。
// Python: DiffSummary
type DiffSummary struct {
	// IsDirty 工作区是否有改动
	IsDirty bool
	// Stats 统计信息
	Stats DiffStats
	// Files 文件条目映射（相对路径）
	Files map[string]*DiffFileEntry
	// Kind 摘要类型（固定 working_tree）
	Kind string
	// FilesTruncated 是否因预览上限截断
	FilesTruncated bool
	// FilesLimit 预览文件数上限
	FilesLimit int
}

// DiffTurnSummary 上一轮对话 diff 的摘要对象。
// Python: DiffTurnSummary
type DiffTurnSummary struct {
	// TurnIndex 轮次序号
	TurnIndex int
	// Timestamp 轮次时间戳（ISO 8601）
	Timestamp string
	// UserPromptPreview 用户消息预览
	UserPromptPreview string
	// Stats 统计信息
	Stats DiffStats
	// Files 文件条目映射
	Files map[string]*DiffFileEntry
	// Kind 摘要类型（固定 conversation_turn）
	Kind string
	// ChangeSetID 变更集稳定标识
	ChangeSetID string
	// RequestID 请求 ID
	RequestID string
	// AssistantMessageID 助手消息 ID
	AssistantMessageID string
	// UserMessageID 用户消息 ID
	UserMessageID string
	// Status 变更集状态
	Status string
}

// DiffRepoInfo Diff 状态中的仓库元信息子对象。
// Python: DiffRepoInfo
type DiffRepoInfo struct {
	// IsGit 是否为 git 仓库
	IsGit bool
	// RepoRoot 仓库根目录
	RepoRoot *string
	// Branch 当前分支
	Branch *string
	// Head 当前提交
	Head *string
	// Transient 是否处于中间状态
	Transient bool
	// RepoIsParentOfProject 仓库根是否为项目目录的严格祖先
	RepoIsParentOfProject bool
}

// ProjectGitDiffStatus Diff 状态聚合的顶层返回对象。
// Python: ProjectGitDiffStatus
type ProjectGitDiffStatus struct {
	// ProjectID 项目标识
	ProjectID string
	// SessionID 会话标识（可空）
	SessionID *string
	// WorkMode 工作模式
	WorkMode string
	// Repo 仓库元信息
	Repo DiffRepoInfo
	// Current 当前工作区 diff 摘要
	Current *DiffSummary
	// LastTurn 上一轮对话 diff 摘要
	LastTurn *DiffTurnSummary
	// GeneratedAt 生成时间（Unix 秒，浮点）
	GeneratedAt float64
}

// DiffStatusService 面向 Web 的 diff 状态聚合服务。
// Python: DiffStatusService
type DiffStatusService struct{}

// repoContext 历史轮次回放使用的仓库上下文（三键，值可空）。
type repoContext struct {
	// RepoRoot 仓库根目录
	RepoRoot *string
	// Branch 当前分支
	Branch *string
	// BaseHead 基线 HEAD
	BaseHead *string
}

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// diffStatusServiceOnce DiffStatusService 单例初始化器
	diffStatusServiceOnce sync.Once
	// diffStatusServiceInstance DiffStatusService 单例实例
	diffStatusServiceInstance *DiffStatusService
)

// ──────────────────────────── 导出函数 ────────────────────────────

// ToDict 将 DiffStats 转为 snake_case 映射。
// Python: DiffStats.to_dict
func (s DiffStats) ToDict() map[string]any {
	return map[string]any{
		"files_changed": s.FilesChanged,
		"lines_added":   s.LinesAdded,
		"lines_removed": s.LinesRemoved,
	}
}

// ToDict 将 DiffHunk 转为 snake_case 映射。
// Python: DiffHunk.to_dict
func (h DiffHunk) ToDict() map[string]any {
	lines := make([]string, len(h.Lines))
	copy(lines, h.Lines)
	return map[string]any{
		"old_start": h.OldStart,
		"old_lines": h.OldLines,
		"new_start": h.NewStart,
		"new_lines": h.NewLines,
		"lines":     lines,
	}
}

// ToDict 将 DiffFileEntry 转为 snake_case 映射。
// Python: DiffFileEntry.to_dict
func (e *DiffFileEntry) ToDict(includeHunks bool) map[string]any {
	hunks := make([]any, 0)
	if includeHunks {
		hunks = make([]any, 0, len(e.Hunks))
		for _, h := range e.Hunks {
			hunks = append(hunks, h.ToDict())
		}
	}
	return map[string]any{
		"file_path":       e.FilePath,
		"status":          e.Status,
		"change_type":     e.Status,
		"lines_added":     e.LinesAdded,
		"lines_removed":   e.LinesRemoved,
		"is_binary":       e.IsBinary,
		"is_new_file":     e.IsNewFile,
		"is_deleted_file": e.IsDeletedFile,
		"is_untracked":    e.IsUntracked,
		"is_large_file":   e.IsLargeFile,
		"is_truncated":    e.IsTruncated,
		"hunks":           hunks,
	}
}

// ToDict 将 DiffSummary 转为 snake_case 映射。
// Python: DiffSummary.to_dict
func (s *DiffSummary) ToDict(includeHunks bool) map[string]any {
	files := make(map[string]any, len(s.Files))
	for k, v := range s.Files {
		files[k] = v.ToDict(includeHunks)
	}
	return map[string]any{
		"kind":            s.Kind,
		"is_dirty":        s.IsDirty,
		"stats":           s.Stats.ToDict(),
		"files":           files,
		"files_truncated": s.FilesTruncated,
		"files_limit":     s.FilesLimit,
	}
}

// ToDict 将 DiffTurnSummary 转为 snake_case 映射。
// Python: DiffTurnSummary.to_dict
func (s *DiffTurnSummary) ToDict(includeHunks bool) map[string]any {
	files := make(map[string]any, len(s.Files))
	for k, v := range s.Files {
		files[k] = v.ToDict(includeHunks)
	}
	result := map[string]any{
		"kind":                s.Kind,
		"turn_index":          s.TurnIndex,
		"timestamp":           s.Timestamp,
		"user_prompt_preview": s.UserPromptPreview,
		"stats":               s.Stats.ToDict(),
		"files":               files,
	}
	if s.ChangeSetID != "" {
		result["change_set_id"] = s.ChangeSetID
		result["request_id"] = s.RequestID
		result["assistant_message_id"] = s.AssistantMessageID
		result["user_message_id"] = s.UserMessageID
		result["status"] = s.Status
	}
	return result
}

// ToDict 将 DiffRepoInfo 转为 snake_case 映射。
// Python: DiffRepoInfo.to_dict
func (r DiffRepoInfo) ToDict() map[string]any {
	return map[string]any{
		"is_git":                    r.IsGit,
		"repo_root":                 nullableStringValue(r.RepoRoot),
		"branch":                    nullableStringValue(r.Branch),
		"head":                      nullableStringValue(r.Head),
		"transient":                 r.Transient,
		"repo_is_parent_of_project": r.RepoIsParentOfProject,
	}
}

// ToDict 将 ProjectGitDiffStatus 转为 snake_case 映射。
// Python: ProjectGitDiffStatus.to_dict
func (p *ProjectGitDiffStatus) ToDict(includeHunks bool) map[string]any {
	var current any
	if p.Current != nil {
		current = p.Current.ToDict(includeHunks)
	}
	var lastTurn any
	if p.LastTurn != nil {
		lastTurn = p.LastTurn.ToDict(includeHunks)
	}
	return map[string]any{
		"project_id":   p.ProjectID,
		"session_id":   nullableStringValue(p.SessionID),
		"work_mode":    p.WorkMode,
		"repo":         p.Repo.ToDict(),
		"current":      current,
		"last_turn":    lastTurn,
		"generated_at": p.GeneratedAt,
	}
}

// GetDiffStatusService 返回 DiffStatusService 单例。
// Python: get_diff_status_service
func GetDiffStatusService() *DiffStatusService {
	diffStatusServiceOnce.Do(func() {
		diffStatusServiceInstance = &DiffStatusService{}
	})
	return diffStatusServiceInstance
}

// ResetDiffStatusService 重置单例（仅供测试）。
// Python: reset_diff_status_service
func ResetDiffStatusService() {
	diffStatusServiceInstance = nil
	diffStatusServiceOnce = sync.Once{}
}

// GetSessionExtraHistoryRoots 返回会话的团队/成员/worktree/子代理历史监控根目录。
// Python: get_session_extra_history_roots
func GetSessionExtraHistoryRoots(sessionID string) []string {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return []string{}
	}
	safeSid := safeTeamPathSegment(sid, "_")
	metadata := session.ReadSessionMetadata(session.GetSessionsDir(), sid)
	if metadata == nil {
		metadata = map[string]any{}
	}
	rawRootsRaw := metadata["team_file_monitor_roots"]
	roots := []string{}
	seen := map[string]bool{}

	addRoot := func(raw any) {
		text, ok := raw.(string)
		if !ok || strings.TrimSpace(text) == "" {
			return
		}
		root := strings.TrimSpace(text)
		expanded := expandUserHome(root)
		key := resolvePath(expanded)
		if key == "" {
			key = root
		}
		if seen[key] {
			return
		}
		seen[key] = true
		roots = append(roots, root)
	}

	rawRoots, _ := rawRootsRaw.([]any)
	for _, raw := range rawRoots {
		addRoot(raw)
		text, ok := raw.(string)
		if !ok || strings.TrimSpace(text) == "" {
			continue
		}
		rawPath := expandUserHome(strings.TrimSpace(text))
		if filepath.Base(rawPath) == "team-workspace" {
			addRoot(filepath.Join(filepath.Dir(rawPath), "workspaces"))
		}
	}

	teamName := ""
	if value, ok := metadata["team_name"]; ok && truthyAny(value) {
		teamName = strings.TrimSpace(anyToString(value))
	}
	if teamName != "" {
		spawnedMemberNames := sessionTeamMemberNames(sid)
		for _, raw := range rawRoots {
			text, ok := raw.(string)
			if !ok || !strings.Contains(text, teamName) {
				continue
			}
			path := expandUserHome(strings.TrimSpace(text))
			parts := pathParts(path)
			idx := -1
			for i := len(parts) - 1; i >= 0; i-- {
				if parts[i] == teamName {
					idx = i
					break
				}
			}
			if idx >= 0 {
				home := pathFromParts(parts[:idx+1])
				addRoot(filepath.Join(home, "team-workspace"))
				addRoot(filepath.Join(home, "workspaces"))
				addRoot(filepath.Join(home, "sessions", safeSid, "worktrees"))
				for _, memberName := range spawnedMemberNames {
					safeMember := safeTeamPathSegment(memberName, "_")
					addRoot(filepath.Join(home, "workspaces", safeMember+"_workspace"))
				}
			}
		}
		home := agent_teams.TeamHome(teamName)
		addRoot(filepath.Join(home, "team-workspace"))
		addRoot(filepath.Join(home, "workspaces"))
		addRoot(agent_teams.TeamSessionWorktreesDir(teamName, sid))
		for _, memberName := range spawnedMemberNames {
			safeMember := safeTeamPathSegment(memberName, "_")
			addRoot(filepath.Join(home, "workspaces", safeMember+"_workspace"))
			addRoot(agent_teams.IndependentMemberWorkspace(memberName))
		}
	}

	discoverSubAgentWorkspaces(sid, addRoot)
	return roots
}

// FileEntryToDictNoHunks 将已序列化的文件条目 dict 转换为不含 hunk 的事件格式。
// Python: file_entry_to_dict_no_hunks
func FileEntryToDictNoHunks(entry map[string]any) map[string]any {
	return map[string]any{
		"file_path":       mapGetDefault(entry, "file_path", ""),
		"status":          mapGetDefault(entry, "status", "modified"),
		"change_type":     mapGetDefault(entry, "change_type", mapGetDefault(entry, "status", "modified")),
		"lines_added":     mapGetDefault(entry, "lines_added", 0),
		"lines_removed":   mapGetDefault(entry, "lines_removed", 0),
		"is_binary":       mapGetDefault(entry, "is_binary", false),
		"is_new_file":     mapGetDefault(entry, "is_new_file", false),
		"is_deleted_file": mapGetDefault(entry, "is_deleted_file", false),
		"is_untracked":    mapGetDefault(entry, "is_untracked", false),
		"is_large_file":   mapGetDefault(entry, "is_large_file", false),
		"is_truncated":    mapGetDefault(entry, "is_truncated", false),
		"hunks":           []any{},
	}
}

// FileMapToDictNoHunks 批量转换文件映射：去除 hunk，过滤非 dict 条目。
// Python: file_map_to_dict_no_hunks
func FileMapToDictNoHunks(filesDict map[string]any) map[string]any {
	result := map[string]any{}
	if len(filesDict) == 0 {
		return result
	}
	for path, raw := range filesDict {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		result[path] = FileEntryToDictNoHunks(entry)
	}
	return result
}

// ExtractFilesFromStatus 从 ProjectGitDiffStatus.to_dict() 中提取指定 source 的 files 映射。
// Python: extract_files_from_status
func ExtractFilesFromStatus(statusDict map[string]any, source string) map[string]any {
	var raw any
	switch source {
	case "current":
		raw = statusDict["current"]
	case "last_turn":
		raw = statusDict["last_turn"]
	default:
		return nil
	}
	if raw == nil {
		return nil
	}
	section, ok := raw.(map[string]any)
	if !ok || len(section) == 0 {
		return nil
	}
	files, ok := section["files"].(map[string]any)
	if !ok {
		return nil
	}
	return files
}

// BuildSummaryEntry 构造 summary 事件/快照中的 current 条目（files 固定 {}）。
// Python: build_summary_entry
func BuildSummaryEntry(current map[string]any) map[string]any {
	if len(current) == 0 {
		return nil
	}
	filesLimit, _ := pyIntFromAny(mapGetDefault(current, "files_limit", 0))
	return map[string]any{
		"kind":            mapGetDefault(current, "kind", "working_tree"),
		"is_dirty":        mapGetDefault(current, "is_dirty", false),
		"stats":           mapGetDefault(current, "stats", map[string]any{}),
		"files":           map[string]any{},
		"files_truncated": truthyAny(mapGetDefault(current, "files_truncated", false)),
		"files_limit":     filesLimit,
	}
}

// BuildTurnSummaryEntry 构造 summary 事件/快照中的 last_turn 条目（files 固定 {}）。
// Python: build_turn_summary_entry
func BuildTurnSummaryEntry(lastTurn map[string]any) map[string]any {
	if len(lastTurn) == 0 {
		return nil
	}
	return map[string]any{
		"kind":                 mapGetDefault(lastTurn, "kind", "conversation_turn"),
		"change_set_id":        mapGetDefault(lastTurn, "change_set_id", ""),
		"turn_index":           mapGetDefault(lastTurn, "turn_index", 0),
		"request_id":           mapGetDefault(lastTurn, "request_id", ""),
		"assistant_message_id": mapGetDefault(lastTurn, "assistant_message_id", ""),
		"user_message_id":      mapGetDefault(lastTurn, "user_message_id", ""),
		"status":               mapGetDefault(lastTurn, "status", "completed"),
		"stats":                mapGetDefault(lastTurn, "stats", map[string]any{}),
		"files":                map[string]any{},
	}
}

// GetProjectDiffStatus 聚合当前工作区 diff 和上一轮对话 diff。
// Python: DiffStatusService.get_project_diff_status
func (s *DiffStatusService) GetProjectDiffStatus(
	project *session.Project,
	sessionID *string,
	includeFiles bool,
	includeHunks bool,
	hunkPaths []string,
) (*ProjectGitDiffStatus, error) {
	projectID := project.ProjectID
	projectDir := project.ProjectDir
	workMode := project.WorkMode
	if workMode == "" {
		workMode = "work"
	}
	effectiveIncludeFiles := includeFiles || includeHunks

	gitService := session.GetProjectGitService()
	repoStatus := gitService.Status(project)
	noGitFallback := repoStatus.Error != nil && supportsNoGitFallback(repoStatus.Error)
	if repoStatus.Error != nil && !noGitFallback {
		return nil, &session.GitOperationError{GitError: repoStatus.Error}
	}

	var repoRoot *string
	if repoStatus.RepoRoot != nil && *repoStatus.RepoRoot != "" {
		repoRoot = repoStatus.RepoRoot
	} else if noGitFallback && projectDir != "" {
		value := projectDir
		repoRoot = &value
	}
	var projectDirPtr *string
	if projectDir != "" {
		value := projectDir
		projectDirPtr = &value
	}
	transient := false
	if !noGitFallback {
		transient = repoStatus.Transient
	}
	repoInfo := DiffRepoInfo{
		IsGit:                 repoStatus.IsGit && !noGitFallback,
		RepoRoot:              repoRoot,
		Branch:                nilIf(noGitFallback, repoStatus.Branch),
		Head:                  nilIf(noGitFallback, repoStatus.Head),
		Transient:             transient,
		RepoIsParentOfProject: repoIsParentOfProject(repoRoot, projectDirPtr),
	}

	var current *DiffSummary
	repoIsGit := repoStatus.IsGit
	repoIsTransient := repoStatus.Transient
	if repoIsGit && !repoIsTransient {
		rawDiff := GetDiffService().GetGitDiff(projectDir, effectiveIncludeFiles, includeHunks, hunkPaths)
		current = convertCurrentDiff(rawDiff, repoRoot, effectiveIncludeFiles, includeHunks, repoStatus.IsDirty)
	}

	var lastTurn *DiffTurnSummary
	if sessionID != nil && *sessionID != "" {
		extraHistoryRoots := GetSessionExtraHistoryRoots(*sessionID)
		repoCtxMap := map[string]any{
			"repo_root": nullableStringValue(repoRoot),
			"branch":    nullableStringValue(repoInfo.Branch),
			"base_head": nullableStringValue(repoInfo.Head),
		}
		turns := GetDiffService().GetTurnDiffSummaries(*sessionID, projectDir, repoCtxMap, extraHistoryRoots)
		if len(turns) > 0 {
			lastTurn = convertTurnDiff(&turns[0], repoRoot, effectiveIncludeFiles, includeHunks)
		}
	}

	return &ProjectGitDiffStatus{
		ProjectID:   projectID,
		SessionID:   sessionID,
		WorkMode:    workMode,
		Repo:        repoInfo,
		Current:     current,
		LastTurn:    lastTurn,
		GeneratedAt: float64(time.Now().UnixNano()) / float64(time.Second),
	}, nil
}

// GetTurnDiffList 返回历史轮次摘要列表。
// Python: DiffStatusService.get_turn_diff_list
func (s *DiffStatusService) GetTurnDiffList(
	project *session.Project,
	sessionID string,
	limit int,
	cursor int,
) (map[string]any, error) {
	projectID := project.ProjectID
	projectDir := project.ProjectDir
	rc := repoContextForHistory(project)
	extraHistoryRoots := GetSessionExtraHistoryRoots(sessionID)
	turns := GetDiffService().GetTurnDiffSummaries(sessionID, projectDir, rc.toMap(), extraHistoryRoots)
	total := len(turns)
	if cursor < 0 {
		cursor = 0
	}
	if cursor > total {
		cursor = total
	}
	pageTurns := turns[cursor:]
	if limit > 0 && len(pageTurns) > limit {
		pageTurns = pageTurns[:limit]
	}
	nextCursor := cursor + len(pageTurns)
	summaries := make([]map[string]any, 0, len(pageTurns))
	for i := range pageTurns {
		summaries = append(summaries, convertTurnSummary(&pageTurns[i], rc))
	}
	result := map[string]any{
		"project_id":  projectID,
		"session_id":  sessionID,
		"turns":       summaries,
		"cursor":      cursor,
		"next_cursor": nextCursor,
		"has_more":    nextCursor < total,
		"limit":       limit,
		"total":       total,
	}
	for k, v := range rc.toMap() {
		result[k] = v
	}
	return result, nil
}

// GetTurnDiffDetail 返回指定轮次详情，优先按 change_set_id 查询。
// Python: DiffStatusService.get_turn_diff_detail
func (s *DiffStatusService) GetTurnDiffDetail(
	project *session.Project,
	sessionID string,
	turnIndex *int,
	changeSetID string,
	includeFiles bool,
	includeHunks bool,
) (map[string]any, error) {
	projectID := project.ProjectID
	projectDir := project.ProjectDir
	rc := repoContextForHistory(project)
	repoRoot := rc.RepoRoot

	extraHistoryRoots := GetSessionExtraHistoryRoots(sessionID)
	turn, err := GetDiffService().GetTurnDiff(sessionID, turnIndex, changeSetID, projectDir, rc.toMap(), extraHistoryRoots)
	if err != nil {
		return nil, err
	}
	if turn == nil {
		return nil, nil
	}
	turnRepoRoot := repoRoot
	if turn.RepoRoot != nil && *turn.RepoRoot != "" {
		turnRepoRoot = turn.RepoRoot
	}
	turnSummary := convertTurnDiff(turn, turnRepoRoot, includeFiles || includeHunks, includeHunks)
	result := turnSummary.ToDict(includeHunks)
	result["project_id"] = projectID
	result["session_id"] = sessionID
	for k, v := range rc.toMap() {
		result[k] = v
	}
	hist := historicalRepoContext(turn, rc)
	for k, v := range hist.toMap() {
		result[k] = v
	}
	return result, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// safeTeamPathSegment 将值净化为团队工作区路径的单段。
// Python: _safe_team_path_segment
func safeTeamPathSegment(value, fallback string) string {
	normalized := safeTeamSegmentRe.ReplaceAllString(strings.TrimSpace(value), "_")
	normalized = strings.Trim(normalized, "._-")
	if len(normalized) > 96 {
		normalized = normalized[:96]
	}
	if normalized == "" {
		return fallback
	}
	return normalized
}

// sessionTeamMemberNames 返回会话持久化团队事件中观察到的成员名称。
// Python: _session_team_member_names
func sessionTeamMemberNames(sessionID string) []string {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return []string{}
	}
	history, err := session.ReadHistoryRecordsFor(sid, "")
	if err != nil || history == nil {
		return []string{}
	}
	names := []string{}
	seen := map[string]bool{}
	addName := func(raw any) {
		text, ok := raw.(string)
		if !ok || strings.TrimSpace(text) == "" {
			return
		}
		name := strings.TrimSpace(text)
		if seen[name] {
			return
		}
		seen[name] = true
		names = append(names, name)
	}
	for _, record := range history {
		if record == nil {
			continue
		}
		extra, ok := record["extra"].(map[string]any)
		if !ok {
			continue
		}
		event, ok := extra["event"].(map[string]any)
		if !ok {
			continue
		}
		if event["type"] != "team.member.spawned" {
			continue
		}
		addName(event["name"])
		addName(event["member_id"])
	}
	return names
}

// repoIsParentOfProject 仓库根是否为项目目录的严格祖先。
// Python: _repo_is_parent_of_project
func repoIsParentOfProject(repoRoot, projectDir *string) bool {
	if repoRoot == nil || *repoRoot == "" || projectDir == nil || *projectDir == "" {
		return false
	}
	root := resolvePath(*repoRoot)
	project := resolvePath(*projectDir)
	if root == project {
		return false
	}
	prefix := root
	if !strings.HasSuffix(prefix, string(filepath.Separator)) {
		prefix += string(filepath.Separator)
	}
	return strings.HasPrefix(project, prefix)
}

// toRelativePath 将绝对路径转换为相对 repo_root 的路径；无法转换时返回原路径。
// Python: _to_relative_path
func toRelativePath(filePath string, repoRoot *string) string {
	if filePath == "" {
		return filePath
	}
	if repoRoot != nil && *repoRoot != "" {
		rel, err := filepath.Rel(*repoRoot, filePath)
		if err != nil {
			return filePath
		}
		return rel
	}
	return filePath
}

// inferFileStatus 从 DiffService 文件条目推断 DiffFileEntry.status。
// Python: _infer_file_status
func inferFileStatus(statusText string, isUntracked, isNewFile, isDeletedFile bool) string {
	if trimmed := strings.TrimSpace(statusText); trimmed != "" {
		return trimmed
	}
	if isUntracked || isNewFile {
		return "added"
	}
	if isDeletedFile {
		return "deleted"
	}
	return "modified"
}

// convertStatsFromGitStats 转换 camelCase GitDiffStats → DiffStats。
// Python: _convert_stats
func convertStatsFromGitStats(raw GitDiffStats) DiffStats {
	return DiffStats{
		FilesChanged: raw.FilesChanged,
		LinesAdded:   raw.LinesAdded,
		LinesRemoved: raw.LinesRemoved,
	}
}

// convertStatsFromTurnStats 转换 TurnStats → DiffStats。
// Python: _convert_stats
func convertStatsFromTurnStats(raw TurnStats) DiffStats {
	return DiffStats{
		FilesChanged: raw.FilesChanged,
		LinesAdded:   raw.LinesAdded,
		LinesRemoved: raw.LinesRemoved,
	}
}

// discoverSubAgentWorkspaces 扫描 workspace/sub_agents 下属于 sessionID 的子代理目录。
// Python: _discover_sub_agent_workspaces
func discoverSubAgentWorkspaces(sessionID string, addRoot func(any)) {
	subAgentsDir := filepath.Join(workspace.AgentWorkspaceDir(), "sub_agents")
	info, err := os.Stat(subAgentsDir)
	if err != nil || !info.IsDir() {
		return
	}
	entries, err := os.ReadDir(subAgentsDir)
	if err != nil {
		return
	}
	prefix := sessionID + "_sub_"
	for _, child := range entries {
		if !child.IsDir() {
			continue
		}
		if strings.HasPrefix(child.Name(), prefix) {
			addRoot(filepath.Join(subAgentsDir, child.Name()))
		}
	}
}

// convertHunks 转换 camelCase Hunk 列表 → snake_case DiffHunk 列表。
// Python: _convert_hunks
func convertHunks(rawHunks []Hunk) []DiffHunk {
	if len(rawHunks) == 0 {
		return []DiffHunk{}
	}
	result := make([]DiffHunk, 0, len(rawHunks))
	for _, raw := range rawHunks {
		lines := make([]string, len(raw.Lines))
		copy(lines, raw.Lines)
		result = append(result, DiffHunk{
			OldStart: raw.OldStart,
			OldLines: raw.OldLines,
			NewStart: raw.NewStart,
			NewLines: raw.NewLines,
			Lines:    lines,
		})
	}
	return result
}

// convertGitDiffFileEntry 转换单个工作区 diff 文件条目 → DiffFileEntry。
// Python: _convert_file_entry
func convertGitDiffFileEntry(filePath string, entry *GitDiffEntry, repoRoot *string, includeHunks bool) *DiffFileEntry {
	relPath := toRelativePath(filePath, repoRoot)
	var hunks []DiffHunk
	if includeHunks {
		hunks = convertHunks(entry.Hunks)
	} else {
		hunks = []DiffHunk{}
	}
	return &DiffFileEntry{
		FilePath:      relPath,
		Status:        inferFileStatus(entry.Status, entry.IsUntracked, entry.IsNewFile, entry.IsDeletedFile),
		LinesAdded:    entry.LinesAdded,
		LinesRemoved:  entry.LinesRemoved,
		IsBinary:      entry.IsBinary,
		IsNewFile:     entry.IsNewFile,
		IsDeletedFile: entry.IsDeletedFile,
		IsUntracked:   entry.IsUntracked,
		IsLargeFile:   entry.IsLargeFile,
		IsTruncated:   entry.IsTruncated,
		Hunks:         hunks,
	}
}

// convertTurnFileEntry 转换单个 turn diff 文件条目 → DiffFileEntry。
// Python: _convert_file_entry
func convertTurnFileEntry(filePath string, entry *FileDiff, repoRoot *string, includeHunks bool) *DiffFileEntry {
	relPath := toRelativePath(filePath, repoRoot)
	var hunks []DiffHunk
	if includeHunks {
		hunks = convertHunks(entry.Hunks)
	} else {
		hunks = []DiffHunk{}
	}
	return &DiffFileEntry{
		FilePath:      relPath,
		Status:        inferFileStatus("", entry.IsUntracked, entry.IsNewFile, entry.IsDeletedFile),
		LinesAdded:    entry.LinesAdded,
		LinesRemoved:  entry.LinesRemoved,
		IsBinary:      entry.IsBinary,
		IsNewFile:     entry.IsNewFile,
		IsDeletedFile: entry.IsDeletedFile,
		IsUntracked:   entry.IsUntracked,
		IsLargeFile:   entry.IsLargeFile,
		IsTruncated:   entry.IsTruncated,
		Hunks:         hunks,
	}
}

// convertGitDiffFileMap 转换工作区 diff 文件映射 → DiffFileEntry 映射。
// Python: _convert_file_map
func convertGitDiffFileMap(rawFiles map[string]*GitDiffEntry, repoRoot *string, includeFiles, includeHunks bool) map[string]*DiffFileEntry {
	result := map[string]*DiffFileEntry{}
	if !includeFiles || len(rawFiles) == 0 {
		return result
	}
	for filePath, entry := range rawFiles {
		if entry == nil {
			continue
		}
		converted := convertGitDiffFileEntry(filePath, entry, repoRoot, includeHunks)
		result[converted.FilePath] = converted
	}
	return result
}

// convertTurnFileMap 转换 turn diff 文件映射 → DiffFileEntry 映射。
// Python: _convert_file_map
func convertTurnFileMap(rawFiles map[string]*FileDiff, repoRoot *string, includeFiles, includeHunks bool) map[string]*DiffFileEntry {
	result := map[string]*DiffFileEntry{}
	if !includeFiles || len(rawFiles) == 0 {
		return result
	}
	for filePath, entry := range rawFiles {
		if entry == nil {
			continue
		}
		converted := convertTurnFileEntry(filePath, entry, repoRoot, includeHunks)
		result[converted.FilePath] = converted
	}
	return result
}

// convertCurrentDiff 转换 GitDiffResult → DiffSummary。
// Python: _convert_current_diff
func convertCurrentDiff(rawDiff *GitDiffResult, repoRoot *string, includeFiles, includeHunks, repoIsDirty bool) *DiffSummary {
	if rawDiff == nil {
		return &DiffSummary{
			IsDirty: repoIsDirty,
			Stats:   DiffStats{},
			Files:   map[string]*DiffFileEntry{},
			Kind:    "working_tree",
		}
	}
	stats := convertStatsFromGitStats(rawDiff.Stats)
	files := convertGitDiffFileMap(rawDiff.Files, repoRoot, includeFiles, includeHunks)
	hasUntracked := false
	if includeFiles {
		for _, f := range files {
			if f.IsUntracked {
				hasUntracked = true
				break
			}
		}
	}
	return &DiffSummary{
		IsDirty:        stats.FilesChanged > 0 || hasUntracked || repoIsDirty,
		Stats:          stats,
		Files:          files,
		Kind:           "working_tree",
		FilesTruncated: rawDiff.FilesTruncated,
		FilesLimit:     rawDiff.FilesLimit,
	}
}

// convertTurnDiff 转换单个 turn diff → DiffTurnSummary。
// Python: _convert_turn_diff
func convertTurnDiff(turn *TurnDiff, repoRoot *string, includeFiles, includeHunks bool) *DiffTurnSummary {
	if turn == nil {
		return nil
	}
	stats := convertStatsFromTurnStats(turn.Stats)
	files := convertTurnFileMap(turn.Files, repoRoot, includeFiles, includeHunks)
	status := turn.Status
	if status == "" {
		status = "completed"
	}
	return &DiffTurnSummary{
		TurnIndex:          turn.TurnIndex,
		Timestamp:          turn.Timestamp,
		UserPromptPreview:  turn.UserPromptPreview,
		Stats:              stats,
		Files:              files,
		Kind:               "conversation_turn",
		ChangeSetID:        turn.ChangeSetID,
		RequestID:          turn.RequestID,
		AssistantMessageID: turn.AssistantMessageID,
		UserMessageID:      turn.UserMessageID,
		Status:             status,
	}
}

// historicalRepoContext 返回持久化的历史 Git 上下文，缺失时使用当前上下文兜底。
// Python: _historical_repo_context
func historicalRepoContext(turn *TurnDiff, fallback repoContext) repoContext {
	if turn == nil {
		return fallback
	}
	result := fallback
	if turn.RepoRoot != nil && *turn.RepoRoot != "" {
		result.RepoRoot = turn.RepoRoot
	}
	if turn.Branch != nil && *turn.Branch != "" {
		result.Branch = turn.Branch
	}
	if turn.BaseHead != nil && *turn.BaseHead != "" {
		result.BaseHead = turn.BaseHead
	}
	return result
}

// convertTurnSummary 转换单个 turn diff 为摘要（不含 hunks）。
// Python: _convert_turn_summary
func convertTurnSummary(turn *TurnDiff, rc repoContext) map[string]any {
	stats := convertStatsFromTurnStats(turn.Stats)
	hist := historicalRepoContext(turn, rc)
	files := convertTurnFileMap(turn.Files, hist.RepoRoot, true, false)
	filesDict := make(map[string]any, len(files))
	for k, v := range files {
		filesDict[k] = v.ToDict(false)
	}
	result := map[string]any{
		"kind":                "conversation_turn",
		"turn_index":          turn.TurnIndex,
		"timestamp":           turn.Timestamp,
		"user_prompt_preview": turn.UserPromptPreview,
		"stats":               stats.ToDict(),
		"files":               filesDict,
	}
	for k, v := range hist.toMap() {
		result[k] = v
	}
	if turn.ChangeSetID != "" {
		result["change_set_id"] = turn.ChangeSetID
		result["request_id"] = turn.RequestID
		result["assistant_message_id"] = turn.AssistantMessageID
		result["user_message_id"] = turn.UserMessageID
		status := turn.Status
		if status == "" {
			status = "completed"
		}
		result["status"] = status
	}
	return result
}

// supportsNoGitFallback 判断错误是否支持无 git 历史回退。
// Python: _supports_no_git_fallback
func supportsNoGitFallback(err *session.GitError) bool {
	if err == nil {
		return false
	}
	switch err.Code {
	case "NOT_GIT_REPOSITORY", "GIT_NOT_FOUND":
		return true
	default:
		return false
	}
}

// repoContextFromStatus 读取 Git 上下文，必要时返回结构化 Git 错误。
// Python: _repo_context_from_status
func repoContextFromStatus(project *session.Project, rejectTransient bool) (repoContext, error) {
	repoStatus := session.GetProjectGitService().Status(project)
	if repoStatus.Error != nil {
		if supportsNoGitFallback(repoStatus.Error) {
			var projectDirPtr *string
			if project.ProjectDir != "" {
				value := project.ProjectDir
				projectDirPtr = &value
			}
			return repoContext{RepoRoot: projectDirPtr}, nil
		}
		return repoContext{}, &session.GitOperationError{GitError: repoStatus.Error}
	}
	if rejectTransient && repoStatus.Transient {
		gitErr := &session.GitError{
			Code:      "GIT_TRANSIENT_STATE",
			Message:   "git is in transient state (merge/rebase)",
			Hint:      "请先解决中间状态(merge/rebase/cherry-pick)后重试",
			Retryable: false,
			Repo: map[string]any{
				"project_id":  project.ProjectID,
				"project_dir": project.ProjectDir,
				"repo_root":   nullableStringValue(repoStatus.RepoRoot),
				"branch":      nullableStringValue(repoStatus.Branch),
				"head":        nullableStringValue(repoStatus.Head),
				"transient":   repoStatus.Transient,
			},
		}
		return repoContext{}, &session.GitOperationError{GitError: gitErr}
	}
	return repoContext{
		RepoRoot: repoStatus.RepoRoot,
		Branch:   repoStatus.Branch,
		BaseHead: repoStatus.Head,
	}, nil
}

// repoContextForHistory 历史轮次回放专用：读取 Git 上下文，失败时降级为 project_dir 兜底。
// Python: _repo_context_for_history
func repoContextForHistory(project *session.Project) repoContext {
	rc, err := repoContextFromStatus(project, false)
	if err != nil {
		var projectDirPtr *string
		if project.ProjectDir != "" {
			value := project.ProjectDir
			projectDirPtr = &value
		}
		return repoContext{RepoRoot: projectDirPtr}
	}
	return rc
}

// toMap 将仓库上下文转为 Python 同构三键映射。
func (rc repoContext) toMap() map[string]any {
	return map[string]any{
		"repo_root": nullableStringValue(rc.RepoRoot),
		"branch":    nullableStringValue(rc.Branch),
		"base_head": nullableStringValue(rc.BaseHead),
	}
}

// nullableStringValue 指针字符串转 payload 可空值。
func nullableStringValue(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

// nilIf 条件为真时返回 nil，否则返回原指针。
func nilIf(condition bool, value *string) *string {
	if condition {
		return nil
	}
	return value
}

// mapGetDefault 读取映射值，键不存在时返回默认值（对齐 Python dict.get）。
func mapGetDefault(m map[string]any, key string, defaultValue any) any {
	if m == nil {
		return defaultValue
	}
	if value, ok := m[key]; ok {
		return value
	}
	return defaultValue
}

// pathParts 将路径拆为类 Python Path.parts 的片段（绝对路径首段为分隔符）。
func pathParts(path string) []string {
	cleaned := filepath.Clean(path)
	volume := filepath.VolumeName(cleaned)
	rest := strings.TrimPrefix(cleaned, volume)
	rooted := strings.HasPrefix(rest, string(filepath.Separator))
	rest = strings.Trim(rest, string(filepath.Separator))
	var parts []string
	if volume != "" || rooted {
		prefix := volume + string(filepath.Separator)
		parts = append(parts, prefix)
	}
	if rest != "" {
		parts = append(parts, strings.Split(rest, string(filepath.Separator))...)
	}
	if len(parts) == 0 {
		return []string{"."}
	}
	return parts
}

// pathFromParts 将路径片段拼回路径字符串（对齐 Python str(Path(*parts))）。
func pathFromParts(parts []string) string {
	if len(parts) == 0 {
		return ""
	}
	result := parts[0]
	for _, part := range parts[1:] {
		if strings.HasSuffix(result, string(filepath.Separator)) {
			result += part
		} else {
			result += string(filepath.Separator) + part
		}
	}
	return result
}

// safeTeamSegmentRe 团队路径段净化正则（Python _safe_team_path_segment）。
var safeTeamSegmentRe = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

// pyIntFromAny 按 Python int(value) 语义转换常见 JSON 值；空值/非法值返回 0。
func pyIntFromAny(value any) (int, bool) {
	switch v := value.(type) {
	case int:
		return v, true
	case int64:
		return int(v), true
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, false
		}
		return int(v), true
	case bool:
		if v {
			return 1, true
		}
		return 0, true
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return 0, false
		}
		n, err := strconv.Atoi(trimmed)
		if err != nil {
			return 0, false
		}
		return n, true
	default:
		return 0, false
	}
}
