package utils

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// diffStatusTestGitRun 在隔离环境执行 git 命令。
func diffStatusTestGitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var env []string
	for _, item := range os.Environ() {
		name := item
		if idx := strings.IndexByte(item, '='); idx >= 0 {
			name = item[:idx]
		}
		switch strings.ToUpper(name) {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
			"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR":
			continue
		}
		env = append(env, item)
	}
	cmd.Env = append(env, "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

// gitDiffTestRepo 创建带初始提交的临时 git 仓库。
func gitDiffTestRepo(t *testing.T, fileName, content string) string {
	t.Helper()
	dir := t.TempDir()
	diffStatusTestGitRun(t, dir, "init", "-b", "main")
	diffStatusTestGitRun(t, dir, "config", "user.email", "tester@example.com")
	diffStatusTestGitRun(t, dir, "config", "user.name", "Tester")
	if err := os.WriteFile(filepath.Join(dir, fileName), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	diffStatusTestGitRun(t, dir, "add", fileName)
	diffStatusTestGitRun(t, dir, "commit", "-m", "init")
	return dir
}

func TestDiffStatusService_ToDict与事件Payload(t *testing.T) {
	stats := DiffStats{FilesChanged: 2, LinesAdded: 3, LinesRemoved: 4}
	statsDict := stats.ToDict()
	if statsDict["files_changed"] != 2 || statsDict["lines_added"] != 3 || statsDict["lines_removed"] != 4 {
		t.Fatalf("DiffStats.ToDict = %+v", statsDict)
	}

	hunk := DiffHunk{OldStart: 1, OldLines: 2, NewStart: 1, NewLines: 2, Lines: []string{" a", "-b", "+c"}}
	hunkDict := hunk.ToDict()
	if hunkDict["old_start"] != 1 || hunkDict["new_lines"] != 2 {
		t.Fatalf("DiffHunk.ToDict = %+v", hunkDict)
	}
	if len(hunkDict["lines"].([]string)) != 3 {
		t.Fatalf("DiffHunk lines = %+v", hunkDict["lines"])
	}

	entry := &DiffFileEntry{
		FilePath: "a.txt", Status: "added", LinesAdded: 5, LinesRemoved: 1,
		IsNewFile: true, Hunks: []DiffHunk{hunk},
	}
	entryDict := entry.ToDict(true)
	if entryDict["file_path"] != "a.txt" || entryDict["status"] != "added" ||
		entryDict["change_type"] != "added" || entryDict["is_new_file"] != true {
		t.Fatalf("DiffFileEntry.ToDict(true) = %+v", entryDict)
	}
	if len(entryDict["hunks"].([]any)) != 1 {
		t.Fatalf("DiffFileEntry hunks = %+v", entryDict["hunks"])
	}
	entryNoHunks := entry.ToDict(false)
	if len(entryNoHunks["hunks"].([]any)) != 0 {
		t.Fatalf("DiffFileEntry.ToDict(false) hunks 应为空: %+v", entryNoHunks["hunks"])
	}

	summary := &DiffSummary{
		Kind: "working_tree", IsDirty: true, Stats: stats,
		Files:          map[string]*DiffFileEntry{"a.txt": entry},
		FilesTruncated: true, FilesLimit: 50,
	}
	summaryDict := summary.ToDict(true)
	if summaryDict["kind"] != "working_tree" || summaryDict["is_dirty"] != true ||
		summaryDict["files_truncated"] != true || summaryDict["files_limit"] != 50 {
		t.Fatalf("DiffSummary.ToDict = %+v", summaryDict)
	}
	files := summaryDict["files"].(map[string]any)
	if _, ok := files["a.txt"].(map[string]any); !ok {
		t.Fatalf("DiffSummary files 缺少 a.txt: %+v", files)
	}

	turn := &DiffTurnSummary{
		Kind: "conversation_turn", TurnIndex: 2, Timestamp: "2026-01-01T00:00:00Z",
		UserPromptPreview: "改文件", Stats: stats,
		Files:       map[string]*DiffFileEntry{"a.txt": entry},
		ChangeSetID: "cs_1_2_abcd", RequestID: "req-1",
		AssistantMessageID: "a1", UserMessageID: "u1", Status: "discarded",
	}
	turnDict := turn.ToDict(true)
	if turnDict["change_set_id"] != "cs_1_2_abcd" || turnDict["status"] != "discarded" ||
		turnDict["request_id"] != "req-1" || turnDict["assistant_message_id"] != "a1" ||
		turnDict["user_message_id"] != "u1" || turnDict["turn_index"] != 2 {
		t.Fatalf("DiffTurnSummary.ToDict = %+v", turnDict)
	}
	turnNoCS := &DiffTurnSummary{Kind: "conversation_turn", TurnIndex: 1, Files: map[string]*DiffFileEntry{}}
	turnNoCSDict := turnNoCS.ToDict(false)
	if _, exists := turnNoCSDict["change_set_id"]; exists {
		t.Fatalf("change_set_id 为空时不应输出绑定字段: %+v", turnNoCSDict)
	}

	rootA := "/repo"
	branch := "main"
	repoInfo := DiffRepoInfo{
		IsGit: true, RepoRoot: &rootA, Branch: &branch,
		Transient: false, RepoIsParentOfProject: true,
	}
	repoDict := repoInfo.ToDict()
	if repoDict["repo_root"] != "/repo" || repoDict["branch"] != "main" ||
		repoDict["head"] != nil || repoDict["repo_is_parent_of_project"] != true {
		t.Fatalf("DiffRepoInfo.ToDict = %+v", repoDict)
	}

	status := &ProjectGitDiffStatus{
		ProjectID: "p1", SessionID: nil, WorkMode: "code",
		Repo: repoInfo, Current: summary, LastTurn: turn, GeneratedAt: 1.5,
	}
	statusDict := status.ToDict(true)
	if statusDict["project_id"] != "p1" || statusDict["session_id"] != nil ||
		statusDict["work_mode"] != "code" || statusDict["generated_at"] != 1.5 {
		t.Fatalf("ProjectGitDiffStatus.ToDict = %+v", statusDict)
	}
	if statusDict["current"].(map[string]any)["kind"] != "working_tree" {
		t.Fatalf("current 转换异常: %+v", statusDict["current"])
	}
	if statusDict["last_turn"].(map[string]any)["turn_index"] != 2 {
		t.Fatalf("last_turn 转换异常: %+v", statusDict["last_turn"])
	}
	emptyStatus := &ProjectGitDiffStatus{ProjectID: "p2"}
	emptyDict := emptyStatus.ToDict(false)
	if emptyDict["current"] != nil || emptyDict["last_turn"] != nil {
		t.Fatalf("空 current/last_turn 应为 nil: %+v", emptyDict)
	}
}

func TestDiffStatusService_事件PayloadHelper(t *testing.T) {
	entry := map[string]any{
		"file_path": "a.txt", "status": "modified", "change_type": "modified",
		"lines_added": 2, "lines_removed": 1, "is_binary": false,
		"is_new_file": false, "is_deleted_file": false, "is_untracked": true,
		"is_large_file": false, "is_truncated": false,
		"hunks": []any{map[string]any{"old_start": 1}},
	}
	noHunks := FileEntryToDictNoHunks(entry)
	if noHunks["file_path"] != "a.txt" || noHunks["lines_added"] != 2 ||
		len(noHunks["hunks"].([]any)) != 0 {
		t.Fatalf("FileEntryToDictNoHunks = %+v", noHunks)
	}
	defaults := FileEntryToDictNoHunks(map[string]any{"status": "deleted"})
	if defaults["file_path"] != "" || defaults["change_type"] != "deleted" ||
		defaults["lines_added"] != 0 || defaults["is_binary"] != false {
		t.Fatalf("FileEntryToDictNoHunks 默认值异常: %+v", defaults)
	}
	mapped := FileMapToDictNoHunks(map[string]any{
		"a.txt": entry,
		"bad":   42,
	})
	if len(mapped) != 1 || mapped["a.txt"].(map[string]any)["file_path"] != "a.txt" {
		t.Fatalf("FileMapToDictNoHunks = %+v", mapped)
	}
	if len(FileMapToDictNoHunks(nil)) != 0 {
		t.Fatal("nil files map 应返回空 map")
	}

	files := map[string]any{"a.txt": map[string]any{"file_path": "a.txt"}}
	statusDict := map[string]any{
		"current":   map[string]any{"files": files},
		"last_turn": map[string]any{"files": map[string]any{"b.txt": map[string]any{}}},
	}
	if got := ExtractFilesFromStatus(statusDict, "current"); len(got) != 1 || got["a.txt"] == nil {
		t.Fatalf("ExtractFilesFromStatus current = %+v", got)
	}
	if got := ExtractFilesFromStatus(statusDict, "last_turn"); len(got) != 1 || got["b.txt"] == nil {
		t.Fatalf("ExtractFilesFromStatus last_turn = %+v", got)
	}
	if got := ExtractFilesFromStatus(statusDict, "other"); got != nil {
		t.Fatalf("未知 source 应返回 nil: %+v", got)
	}
	if got := ExtractFilesFromStatus(map[string]any{"current": nil}, "current"); got != nil {
		t.Fatalf("current 为 nil 应返回 nil: %+v", got)
	}
	if got := ExtractFilesFromStatus(map[string]any{"current": map[string]any{}}, "current"); got != nil {
		t.Fatalf("current 为空 map 应返回 nil: %+v", got)
	}
	if got := ExtractFilesFromStatus(map[string]any{"current": map[string]any{"is_dirty": true}}, "current"); got != nil {
		t.Fatalf("缺少 files 应返回 nil: %+v", got)
	}

	if got := BuildSummaryEntry(nil); got != nil {
		t.Fatalf("nil current 应返回 nil: %+v", got)
	}
	current := map[string]any{
		"kind": "working_tree", "is_dirty": true,
		"stats":           map[string]any{"files_changed": 1},
		"files":           map[string]any{"a.txt": map[string]any{}},
		"files_truncated": true, "files_limit": float64(50),
	}
	summaryEntry := BuildSummaryEntry(current)
	if summaryEntry["kind"] != "working_tree" || summaryEntry["is_dirty"] != true ||
		summaryEntry["files_truncated"] != true || summaryEntry["files_limit"] != 50 {
		t.Fatalf("BuildSummaryEntry = %+v", summaryEntry)
	}
	if len(summaryEntry["files"].(map[string]any)) != 0 {
		t.Fatalf("summary files 应固定为空: %+v", summaryEntry["files"])
	}
	if BuildSummaryEntry(map[string]any{"files_limit": "7"})["files_limit"] != 7 {
		t.Fatal("files_limit 字符串应可按 int() 解析")
	}
	if BuildSummaryEntry(map[string]any{"files_limit": "bad"})["files_limit"] != 0 {
		t.Fatal("非法 files_limit 应回退 0")
	}

	if got := BuildTurnSummaryEntry(nil); got != nil {
		t.Fatalf("nil last_turn 应返回 nil: %+v", got)
	}
	turnEntry := BuildTurnSummaryEntry(turnSummaryFixture())
	if turnEntry["kind"] != "conversation_turn" || turnEntry["change_set_id"] != "cs_1_2_abcd" ||
		turnEntry["turn_index"] != 2 || turnEntry["status"] != "completed" ||
		len(turnEntry["files"].(map[string]any)) != 0 {
		t.Fatalf("BuildTurnSummaryEntry = %+v", turnEntry)
	}
}

func turnSummaryFixture() map[string]any {
	return map[string]any{
		"kind": "conversation_turn", "change_set_id": "cs_1_2_abcd",
		"turn_index": 2, "request_id": "req-1",
		"assistant_message_id": "a1", "user_message_id": "u1",
		"status": "completed", "stats": map[string]any{"files_changed": 1},
		"files": map[string]any{"a.txt": map[string]any{}},
	}
}

func TestDiffStatusService_额外历史根与团队根(t *testing.T) {
	cleanup := setupTestWorkspace(t)
	defer cleanup()

	if roots := GetSessionExtraHistoryRoots(""); len(roots) != 0 {
		t.Fatalf("空 session_id 应返回空 roots: %+v", roots)
	}
	if got := safeTeamPathSegment("  a//b__..  ", "_"); got != "a_b" {
		t.Fatalf("safeTeamPathSegment = %q, want a_b", got)
	}
	if got := safeTeamPathSegment("...---", "_"); got != "_" {
		t.Fatalf("safeTeamPathSegment 空值应回退，实际 %q", got)
	}
	if got := safeTeamPathSegment(strings.Repeat("a", 120), "_"); len(got) != 96 {
		t.Fatalf("safeTeamPathSegment 应截断 96 字符，实际 %d", len(got))
	}

	sid := "team-session"
	teamName := "team-alpha"
	customBase := t.TempDir()
	rawTeamRoot := filepath.Join(customBase, teamName, "team-workspace")
	otherRoot := filepath.Join(customBase, "other-root")
	writeSessionMetadata(t, sid, map[string]any{
		"session_id": sid,
		"team_name":  teamName,
		"team_file_monitor_roots": []any{
			rawTeamRoot,
			otherRoot,
			"",
			123,
			rawTeamRoot,
		},
	})
	// 团队事件：写入含 extra.event 的原始 history JSON
	sessionDir := filepath.Join(workspace.AgentSessionsDir(), sid)
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatal(err)
	}
	historyRaw, err := json.Marshal([]map[string]any{
		{"role": "assistant", "content": "spawn", "extra": map[string]any{
			"event": map[string]any{"type": "team.member.spawned", "name": "member-a", "member_id": "member-b"},
		}},
		{"role": "assistant", "content": "dup", "extra": map[string]any{
			"event": map[string]any{"type": "team.member.spawned", "name": "member-a"},
		}},
		{"role": "assistant", "content": "ignored", "extra": map[string]any{
			"event": map[string]any{"type": "other.event", "name": "member-c"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessionDir, "history.json"), historyRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	// 子代理工作区目录
	subAgentsDir := filepath.Join(workspace.AgentWorkspaceDir(), "sub_agents")
	matchingSub := filepath.Join(subAgentsDir, sid+"_sub_research_1")
	unrelatedSub := filepath.Join(subAgentsDir, "other_sub_research_1")
	for _, dir := range []string{matchingSub, unrelatedSub} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	roots := GetSessionExtraHistoryRoots(sid)
	if len(roots) == 0 {
		t.Fatal("应返回团队与子代理 roots")
	}
	if roots[0] != rawTeamRoot {
		t.Fatalf("首个 root 应为原始 raw root %q，实际 %q", rawTeamRoot, roots[0])
	}
	teamHome := agent_teams.TeamHome(teamName)
	expected := []string{
		rawTeamRoot,
		otherRoot,
		filepath.Join(customBase, teamName, "workspaces"),
		filepath.Join(customBase, teamName, "sessions", safeTeamPathSegment(sid, "_"), "worktrees"),
		filepath.Join(customBase, teamName, "workspaces", "member-a_workspace"),
		filepath.Join(customBase, teamName, "workspaces", "member-b_workspace"),
		filepath.Join(teamHome, "team-workspace"),
		filepath.Join(teamHome, "workspaces"),
		agent_teams.TeamSessionWorktreesDir(teamName, sid),
		filepath.Join(teamHome, "workspaces", "member-a_workspace"),
		filepath.Join(teamHome, "workspaces", "member-b_workspace"),
		agent_teams.IndependentMemberWorkspace("member-a"),
		agent_teams.IndependentMemberWorkspace("member-b"),
		matchingSub,
	}
	rootSet := map[string]bool{}
	for _, root := range roots {
		if rootSet[root] {
			t.Fatalf("roots 存在重复项: %q", root)
		}
		rootSet[root] = true
	}
	for _, want := range expected {
		if !rootSet[want] {
			t.Errorf("roots 缺少 %q，实际=%v", want, roots)
		}
	}
	if rootSet[unrelatedSub] {
		t.Errorf("不应包含无关子代理目录 %q", unrelatedSub)
	}
}

func TestDiffStatusService_聚合查询与过期(t *testing.T) {
	cleanup := setupTestWorkspace(t)
	defer cleanup()

	repo := gitDiffTestRepo(t, "a.txt", "one\n")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sid := "ds-sid"
	base := 1736941800.0
	writeSessionHistory(t, sid, []historyRecord{
		{Role: "user", Content: "改文件", Timestamp: base, RequestID: "req-1", ID: "u1"},
		{Role: "assistant", Content: "ok", Timestamp: base + 10, RequestID: "req-1", ID: "a1"},
	})
	aPath := filepath.Join(repo, "a.txt")
	writeAgentHistoryFile(t, repo, "file_ops_jiuwenswarm_"+sid+".json", map[string]any{
		aPath: []any{
			map[string]any{
				"action": "edit", "timestamp": timestampToISO(base + 5),
				"old_content": "one\n", "new_content": "two\n",
			},
		},
	})
	writeSessionMetadata(t, sid, map[string]any{
		"session_id": sid, "project_id": "proj-1", "project_dir": repo,
	})
	proj := &session.Project{ProjectID: "proj-1", ProjectDir: repo, WorkMode: "code"}

	service := GetDiffStatusService()
	if service != GetDiffStatusService() {
		t.Fatal("GetDiffStatusService 应返回单例")
	}
	ResetDiffStatusService()
	if GetDiffStatusService() == nil {
		t.Fatal("ResetDiffStatusService 后应可重新获取单例")
	}
	service = GetDiffStatusService()

	status, err := service.GetProjectDiffStatus(proj, &sid, true, true, nil)
	if err != nil {
		t.Fatalf("GetProjectDiffStatus 返回错误: %v", err)
	}
	if status.ProjectID != "proj-1" || status.SessionID == nil || *status.SessionID != sid ||
		status.WorkMode != "code" || status.GeneratedAt <= 0 {
		t.Fatalf("status 顶层字段异常: %+v", status)
	}
	if !status.Repo.IsGit || status.Repo.RepoRoot == nil || *status.Repo.RepoRoot != normalizePath(repo) ||
		status.Repo.Branch == nil || *status.Repo.Branch != "main" || status.Repo.Head == nil ||
		status.Repo.Transient || status.Repo.RepoIsParentOfProject {
		t.Fatalf("repo 信息异常: %+v", status.Repo)
	}
	if status.Current == nil || !status.Current.IsDirty ||
		status.Current.Stats.FilesChanged != 1 || status.Current.Stats.LinesAdded != 1 ||
		status.Current.Stats.LinesRemoved != 1 {
		t.Fatalf("current 摘要异常: %+v", status.Current)
	}
	currentEntry := status.Current.Files["a.txt"]
	if currentEntry == nil || currentEntry.Status != "modified" ||
		currentEntry.LinesAdded != 1 || currentEntry.LinesRemoved != 1 || len(currentEntry.Hunks) != 1 {
		t.Fatalf("current a.txt 条目异常: %+v", currentEntry)
	}
	if status.LastTurn == nil || status.LastTurn.TurnIndex != 1 ||
		!strings.HasPrefix(status.LastTurn.ChangeSetID, "cs_"+sid+"_1_") ||
		status.LastTurn.Status != "completed" || status.LastTurn.Timestamp == "" {
		t.Fatalf("last_turn 异常: %+v", status.LastTurn)
	}
	lastEntry := status.LastTurn.Files["a.txt"]
	if lastEntry == nil || len(lastEntry.Hunks) != 1 || lastEntry.Status != "modified" {
		t.Fatalf("last_turn a.txt 条目异常: %+v", lastEntry)
	}
	dict := status.ToDict(true)
	if dict["project_id"] != "proj-1" || dict["session_id"] != sid {
		t.Fatalf("ToDict 顶层异常: %+v", dict)
	}
	dictNoHunks := status.ToDict(false)
	curFiles := dictNoHunks["current"].(map[string]any)["files"].(map[string]any)
	if len(curFiles["a.txt"].(map[string]any)["hunks"].([]any)) != 0 {
		t.Fatal("ToDict(false) 应清空 hunks")
	}

	// 默认不返回 files/hunks 且无 session_id 时 last_turn 为空
	emptyStatus, err := service.GetProjectDiffStatus(proj, nil, false, false, nil)
	if err != nil {
		t.Fatalf("GetProjectDiffStatus(无session) 错误: %v", err)
	}
	if emptyStatus.LastTurn != nil || emptyStatus.Current == nil || len(emptyStatus.Current.Files) != 0 {
		t.Fatalf("无 session/无 include_files 输出异常: %+v", emptyStatus)
	}

	// 错误路径：项目目录不存在 → GitOperationError
	badProject := &session.Project{ProjectID: "bad", ProjectDir: filepath.Join(t.TempDir(), "missing"), WorkMode: "code"}
	if _, err := service.GetProjectDiffStatus(badProject, nil, false, false, nil); err == nil {
		t.Fatal("缺失项目目录应返回错误")
	} else {
		var opErr *session.GitOperationError
		if !errors.As(err, &opErr) || opErr.GitError == nil {
			t.Fatalf("错误应为 GitOperationError: %T %v", err, err)
		}
	}

	// 父仓库场景：仓库根是项目目录的严格祖先
	childDir := filepath.Join(repo, "sub")
	if err := os.MkdirAll(childDir, 0o755); err != nil {
		t.Fatal(err)
	}
	childProject := &session.Project{ProjectID: "child", ProjectDir: childDir, WorkMode: "code"}
	childStatus, err := service.GetProjectDiffStatus(childProject, nil, false, false, nil)
	if err != nil {
		t.Fatalf("子目录项目 diff 错误: %v", err)
	}
	if !childStatus.Repo.RepoIsParentOfProject || *childStatus.Repo.RepoRoot != normalizePath(repo) {
		t.Fatalf("父仓库标记异常: %+v", childStatus.Repo)
	}

	// 非 git 目录回退
	plainDir := t.TempDir()
	plainProject := &session.Project{ProjectID: "plain", ProjectDir: plainDir, WorkMode: "code"}
	plainStatus, err := service.GetProjectDiffStatus(plainProject, nil, true, true, nil)
	if err != nil {
		t.Fatalf("非 git 目录应回退成功: %v", err)
	}
	if plainStatus.Repo.IsGit || plainStatus.Repo.RepoRoot == nil ||
		*plainStatus.Repo.RepoRoot != plainDir || plainStatus.Repo.Branch != nil ||
		plainStatus.Repo.Head != nil || plainStatus.Repo.Transient || plainStatus.Current != nil {
		t.Fatalf("非 git 回退字段异常: %+v", plainStatus)
	}
	if rc := repoContextForHistory(plainProject); rc.RepoRoot == nil || *rc.RepoRoot != plainDir ||
		rc.Branch != nil || rc.BaseHead != nil {
		t.Fatalf("非 git 历史上下文回退异常: %+v", rc)
	}

	// transient 状态：current 为 nil 但返回成功；rejectTransient 抛出 GIT_TRANSIENT_STATE
	transientRepo := gitDiffTestRepo(t, "a.txt", "one\n")
	if err := os.WriteFile(filepath.Join(transientRepo, ".git", "MERGE_HEAD"), []byte("deadbeef\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	transientProject := &session.Project{ProjectID: "transient", ProjectDir: transientRepo, WorkMode: "code"}
	transientStatus, err := service.GetProjectDiffStatus(transientProject, nil, true, true, nil)
	if err != nil {
		t.Fatalf("transient 状态应成功返回: %v", err)
	}
	if !transientStatus.Repo.Transient || transientStatus.Current != nil {
		t.Fatalf("transient 输出异常: %+v", transientStatus)
	}
	if _, err := repoContextFromStatus(transientProject, true); err == nil {
		t.Fatal("rejectTransient 应返回错误")
	} else {
		var opErr *session.GitOperationError
		if !errors.As(err, &opErr) || opErr.GitError == nil || opErr.GitError.Code != "GIT_TRANSIENT_STATE" ||
			opErr.GitError.Hint == "" || opErr.GitError.Repo["project_id"] != "transient" {
			t.Fatalf("transient GitError 异常: %+v", opErr)
		}
	}
	if rc, err := repoContextFromStatus(transientProject, false); err != nil || rc.RepoRoot == nil || rc.Branch == nil {
		t.Fatalf("非 rejectTransient 应返回正常上下文: %+v err=%v", rc, err)
	}

	// 列表分页
	list, err := service.GetTurnDiffList(proj, sid, 50, 0)
	if err != nil {
		t.Fatalf("GetTurnDiffList 错误: %v", err)
	}
	if list["project_id"] != "proj-1" || list["session_id"] != sid || list["total"] != 1 ||
		list["cursor"] != 0 || list["next_cursor"] != 1 || list["has_more"] != false ||
		list["limit"] != 50 || list["repo_root"] == nil || list["branch"] != "main" || list["base_head"] == nil {
		t.Fatalf("GetTurnDiffList 输出异常: %+v", list)
	}
	turns := list["turns"].([]map[string]any)
	if len(turns) != 1 || turns[0]["turn_index"] != 1 ||
		len(turns[0]["files"].(map[string]any)["a.txt"].(map[string]any)["hunks"].([]any)) != 0 {
		t.Fatalf("turns 摘要异常: %+v", turns)
	}
	listClamped, err := service.GetTurnDiffList(proj, sid, 0, -2)
	if err != nil {
		t.Fatalf("GetTurnDiffList 负 cursor 错误: %v", err)
	}
	if listClamped["cursor"] != 0 || listClamped["limit"] != 0 || len(listClamped["turns"].([]map[string]any)) != 1 {
		t.Fatalf("limit=0/cursor<0 应返回全部: %+v", listClamped)
	}
	listPast, err := service.GetTurnDiffList(proj, sid, 1, 5)
	if err != nil {
		t.Fatalf("GetTurnDiffList 越界 cursor 错误: %v", err)
	}
	if listPast["cursor"] != 1 || listPast["next_cursor"] != 1 || listPast["has_more"] != false ||
		len(listPast["turns"].([]map[string]any)) != 0 {
		t.Fatalf("越界 cursor 应钳制到 total: %+v", listPast)
	}

	// 详情：turn_index / change_set_id
	turnIndex := 1
	detail, err := service.GetTurnDiffDetail(proj, sid, &turnIndex, "", true, true)
	if err != nil {
		t.Fatalf("GetTurnDiffDetail 错误: %v", err)
	}
	if detail == nil || detail["project_id"] != "proj-1" || detail["session_id"] != sid ||
		detail["turn_index"] != 1 || detail["repo_root"] == nil || detail["branch"] != "main" ||
		detail["base_head"] == nil {
		t.Fatalf("detail 顶层异常: %+v", detail)
	}
	detailFiles := detail["files"].(map[string]any)
	if len(detailFiles["a.txt"].(map[string]any)["hunks"].([]any)) != 1 {
		t.Fatalf("detail 应包含 hunks: %+v", detailFiles)
	}
	changeSetID, _ := detail["change_set_id"].(string)
	if changeSetID == "" {
		t.Fatalf("detail 缺少 change_set_id: %+v", detail)
	}
	detailByCS, err := service.GetTurnDiffDetail(proj, sid, nil, changeSetID, false, false)
	if err != nil {
		t.Fatalf("GetTurnDiffDetail(change_set_id) 错误: %v", err)
	}
	if detailByCS == nil || detailByCS["turn_index"] != 1 || len(detailByCS["files"].(map[string]any)) != 0 {
		t.Fatalf("include_files=false 详情异常: %+v", detailByCS)
	}
	missingIndex := 99
	if got, err := service.GetTurnDiffDetail(proj, sid, &missingIndex, "", true, true); err != nil || got != nil {
		t.Fatalf("不存在轮次应返回 nil,nil: %+v err=%v", got, err)
	}

	// 快照丢失且无法从 file_ops 重建 → DiffHistoryExpiredError
	snapshotPath := filepath.Join(workspace.AgentSessionsDir(), sid, "change_sets", changeSetID+".json")
	if err := os.Remove(snapshotPath); err != nil {
		t.Fatalf("删除快照失败: %v", err)
	}
	writeAgentHistoryFile(t, repo, "file_ops_jiuwenswarm_"+sid+".json", map[string]any{})
	if _, err := service.GetTurnDiffDetail(proj, sid, nil, changeSetID, true, true); err == nil {
		t.Fatal("快照丢失应返回过期错误")
	} else {
		var expired *DiffHistoryExpiredError
		if !errors.As(err, &expired) {
			t.Fatalf("错误类型应为 DiffHistoryExpiredError: %T %v", err, err)
		}
	}
	if _, err := service.GetTurnDiffDetail(proj, sid, &turnIndex, "", true, true); err == nil {
		t.Fatal("turn_index 快照丢失应返回过期错误")
	} else {
		var expired *DiffHistoryExpiredError
		if !errors.As(err, &expired) {
			t.Fatalf("错误类型应为 DiffHistoryExpiredError: %T %v", err, err)
		}
	}
}

func TestDiffStatusService_辅助函数与错误判定(t *testing.T) {
	if supportsNoGitFallback(nil) {
		t.Fatal("nil 错误不支持回退")
	}
	if !supportsNoGitFallback(&session.GitError{Code: "NOT_GIT_REPOSITORY"}) ||
		!supportsNoGitFallback(&session.GitError{Code: "GIT_NOT_FOUND"}) {
		t.Fatal("NOT_GIT_REPOSITORY/GIT_NOT_FOUND 应支持回退")
	}
	if supportsNoGitFallback(&session.GitError{Code: "GIT_TIMEOUT"}) {
		t.Fatal("其他错误不应支持回退")
	}

	if got := inferFileStatus(" renamed ", false, false, false); got != "renamed" {
		t.Fatalf("inferFileStatus 显式状态 = %q", got)
	}
	if got := inferFileStatus("", true, false, true); got != "added" {
		t.Fatalf("inferFileStatus untracked 优先 = %q", got)
	}
	if got := inferFileStatus("", false, false, true); got != "deleted" {
		t.Fatalf("inferFileStatus deleted = %q", got)
	}
	if got := inferFileStatus("", false, false, false); got != "modified" {
		t.Fatalf("inferFileStatus 默认 = %q", got)
	}

	root := filepath.Join(t.TempDir(), "repo")
	child := filepath.Join(root, "sub")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	if !repoIsParentOfProject(&root, &child) {
		t.Fatal("root 应为 child 的祖先")
	}
	if repoIsParentOfProject(&child, &root) || repoIsParentOfProject(&root, &root) ||
		repoIsParentOfProject(nil, &child) || repoIsParentOfProject(&root, nil) {
		t.Fatal("非严格祖先判定错误")
	}
	if got := toRelativePath(filepath.Join(root, "a.txt"), &root); got != "a.txt" {
		t.Fatalf("toRelativePath = %q", got)
	}
	if got := toRelativePath("", &root); got != "" {
		t.Fatalf("空路径 toRelativePath = %q", got)
	}
	if got := toRelativePath("/abc/a.txt", nil); got != "/abc/a.txt" {
		t.Fatalf("nil repoRoot 应原样返回: %q", got)
	}

	// pathParts/pathFromParts 绝对与相对路径
	absParts := pathParts(filepath.Join(root, "a", "b"))
	if len(absParts) == 0 || absParts[0] != string(filepath.Separator) {
		t.Fatalf("pathParts 绝对路径首段应为根: %+v", absParts)
	}
	if got := pathFromParts(absParts); got != filepath.Clean(filepath.Join(root, "a", "b")) {
		t.Fatalf("pathParts/pathFromParts 绝对路径 roundtrip = %q", got)
	}
	if got := pathFromParts(absParts[:2]); got != "/tmp" && got != "/" {
		t.Fatalf("pathParts/pathFromParts 前缀还原异常 = %q", got)
	}
	relParts := pathParts(filepath.Join("a", "b"))
	if pathFromParts(relParts) != filepath.Join("a", "b") {
		t.Fatalf("相对路径 roundtrip = %q", pathFromParts(relParts))
	}

	// convertCurrentDiff nil / 空文件
	if s := convertCurrentDiff(nil, nil, true, true, true); !s.IsDirty ||
		s.Stats != (DiffStats{}) || len(s.Files) != 0 || s.Kind != "working_tree" {
		t.Fatalf("nil diff 转换异常: %+v", s)
	}
	emptyTurn := convertTurnDiff(nil, nil, true, true)
	if emptyTurn != nil {
		t.Fatalf("nil turn 应返回 nil: %+v", emptyTurn)
	}
	turn := &TurnDiff{
		TurnIndex: 1, Files: map[string]*FileDiff{},
		Stats: TurnStats{FilesChanged: 0},
	}
	turnSummary := convertTurnDiff(turn, nil, true, true)
	if turnSummary == nil || turnSummary.Kind != "conversation_turn" || turnSummary.Status != "completed" {
		t.Fatalf("turn 空状态应默认 completed: %+v", turnSummary)
	}

	// convertGitDiffFileMap 过滤 nil 条目 / includeFiles=false
	diffEntry := &GitDiffEntry{FilePath: "/repo/a.txt", Status: "modified", LinesAdded: 1, Hunks: []Hunk{{OldStart: 1, Lines: []string{"+a"}}}}
	if got := convertGitDiffFileMap(map[string]*GitDiffEntry{"/repo/a.txt": diffEntry, "/repo/nil": nil}, nil, true, true); len(got) != 1 {
		t.Fatalf("convertGitDiffFileMap 应过滤 nil 条目: %+v", got)
	}
	if got := convertGitDiffFileMap(map[string]*GitDiffEntry{"/repo/a.txt": diffEntry}, nil, false, true); len(got) != 0 {
		t.Fatalf("includeFiles=false 应返回空: %+v", got)
	}
	turnFiles := convertTurnFileMap(map[string]*FileDiff{
		"/repo/a.txt": {FilePath: "/repo/a.txt", IsUntracked: true, LinesAdded: 2},
		"/repo/nil":   nil,
	}, nil, true, true)
	if len(turnFiles) != 1 || turnFiles["/repo/a.txt"] == nil {
		t.Fatalf("convertTurnFileMap 过滤 nil 条目失败: %+v", turnFiles)
	}
	if got := turnFiles["/repo/a.txt"].Status; got != "added" {
		t.Fatalf("convertTurnFileMap untracked 状态 = %q", got)
	}
	if turnFiles["/repo/a.txt"].FilePath != "/repo/a.txt" {
		t.Fatalf("nil repoRoot 时路径应原样: %q", turnFiles["/repo/a.txt"].FilePath)
	}
	if got := convertTurnFileMap(map[string]*FileDiff{
		"/repo/a.txt": {FilePath: "/repo/a.txt"},
	}, nil, false, true); len(got) != 0 {
		t.Fatalf("convertTurnFileMap includeFiles=false 应返回空: %+v", got)
	}
}
