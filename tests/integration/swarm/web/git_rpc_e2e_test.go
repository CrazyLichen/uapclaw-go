//go:build integration

// 27.6 批三 Git RPC / turn diff / watcher 确定性集成套件。
//
// 真实网关 /ws 与 /ws/git + 真实 AgentServer + 本地临时 git 仓库与 bare remote，
// 跨子系统：
// gateway（project.git.* 薄代理与 mark_dirty 回调 / /ws/git diff watcher 与事件推送）
// → server（project.git 执行平面、DiffStatusService / DiffService turn diff、discard/redo）
// → server/runtime/session（project_store、project_git 探测/初始化/分支/提交/推送、会话绑定）
// → server/utils（diff_status / diff_service 真实 git 状态与文件写回）。
// 对应 Python 代码：gateway/channel_manager/web/app_web_handlers.py（_project_git_* 代理）
// + gateway/channel_manager/web/git_ws_handler.py + git_diff_watcher.py
// + jiuwenswarm/server/runtime/gateway_adapter/project_adapter.py（git 域）
// + jiuwenswarm/server/runtime/session/project_git.py
// + jiuwenswarm/server/utils/diff_status_service.py（diff_status / turn diff / discard / redo）。
package web_test

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	modelclients "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway"
	webpkg "github.com/uapclaw/uapclaw-go/internal/swarm/gateway/channel_manager/web"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/routing"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server"
	swarmsession "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
	"github.com/uapclaw/uapclaw-go/internal/swarm/transport"
	isuite "github.com/uapclaw/uapclaw-go/tests/integration/suite"
)

// ──────────────────────────── 结构体 ────────────────────────────

// GitRPCE2ESuite 批三真实网关 + AgentServer Git RPC/turn diff/watcher 套件。
type GitRPCE2ESuite struct {
	isuite.BaseIntegrationSuite
	// providerName 测试用 mock 模型 provider 名称
	providerName string
	// wsPort Web WS 监听端口（UAPCLAW_WEB_PORT）
	wsPort int
	// gatewayPort 网关多路由端口（UAPCLAW_GATEWAY_PORT）
	gatewayPort int
	// dataDir 套件隔离数据目录
	dataDir string
	// agentServer 受测 AgentServer
	agentServer *server.AgentServer
	// gwServer 受测 AppGatewayServer
	gwServer *gateway.AppGatewayServer
	// agentClient 网关到 AgentServer 的在进程客户端
	agentClient *routing.AgentClient
	// envBackup 环境变量备份（suite 结束还原）
	envBackup [][3]string
	// origWd 套件启动前工作目录
	origWd string
	// seq 请求 ID / 名称序号
	seq int
}

// gitRPCDiffFixture turn diff 测试夹具：项目 + 会话历史 + file_ops + 工作区改动。
type gitRPCDiffFixture struct {
	// projectID 项目标识
	projectID string
	// sessionID 会话标识
	sessionID string
	// repo 项目仓库目录
	repo string
	// aPath 被修改文件绝对路径
	aPath string
	// base 历史时间基线（Unix 秒）
	base float64
	// fileOpsPath 项目 .agent_history 下 file_ops 文件路径
	fileOpsPath string
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// gitRPCEventDiffChanged /ws/git summary diff 变更事件名
	gitRPCEventDiffChanged = "project.git.diff_changed"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// TestGitRPCE2ESuite 批三 Git RPC 确定性集成套件入口。
func TestGitRPCE2ESuite(t *testing.T) {
	suite.Run(t, new(GitRPCE2ESuite))
}

// TestGitRPCCreateAutoInitAndProbe 验证 code 模式空目录自动初始化与 status/probe 快照。
func (s *GitRPCE2ESuite) TestGitRPCCreateAutoInitAndProbe() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	emptyDir := filepath.Join(s.dataDir, "projects", s.uniqueName("git-empty"))
	createFrame, _ := s.createProjectViaWS(conn, s.uniqueName("git-empty-name"), emptyDir, "code")
	s.Require().True(createFrame.OK, "project.create(空目录) 应成功: %+v", createFrame)
	projectID, _ := createFrame.Payload["project_id"].(string)
	s.Require().NotEmpty(projectID)
	gitInfo := gitRPCMap(s.T(), createFrame.Payload["git"], "create.git")
	s.Equal("ready", gitInfo["status"])
	s.Equal(true, gitInfo["enabled"])
	s.Equal(true, gitInfo["initialized_by_jiuwenswarm"])
	gitDirInfo, err := os.Stat(filepath.Join(emptyDir, ".git"))
	s.Require().NoError(err, "空目录 code 项目应由服务端初始化 .git")
	s.True(gitDirInfo.IsDir())

	// status：仓库就绪、main 分支、无提交时 head 为空
	statusFrame, _ := s.wsCall(conn, s.nextReqID(), "project.git.status", map[string]any{
		"project_id": projectID,
	})
	s.Require().True(statusFrame.OK, "project.git.status 应成功: %+v", statusFrame)
	s.Equal(projectID, statusFrame.Payload["project_id"])
	s.Equal(emptyDir, statusFrame.Payload["project_dir"])
	s.Equal("code", statusFrame.Payload["work_mode"])
	statusRepo := gitRPCMap(s.T(), statusFrame.Payload["repo"], "status.repo")
	s.Equal(true, statusRepo["is_git"])
	s.Equal(emptyDir, statusRepo["repo_root"])
	s.Equal("main", statusRepo["branch"])
	s.Nil(statusRepo["head"])
	statusWT := gitRPCMap(s.T(), statusFrame.Payload["working_tree"], "status.working_tree")
	s.Equal(false, statusWT["is_dirty"])
	statusBranches := gitRPCMap(s.T(), statusFrame.Payload["branches"], "status.branches")
	s.Equal("main", statusBranches["current"])
	s.Contains(gitRPCStrings(s.T(), statusBranches["locals"], "status.branches.locals"), "main")

	// 写入未跟踪文件后 probe 应刷新并持久化 dirty 快照
	gitRPCWrite(s.T(), filepath.Join(emptyDir, "notes.txt"), "hello\n")
	probeFrame, _ := s.wsCall(conn, s.nextReqID(), "project.git.probe", map[string]any{
		"project_id": projectID,
	})
	s.Require().True(probeFrame.OK, "project.git.probe 应成功: %+v", probeFrame)
	probeRepo := gitRPCMap(s.T(), probeFrame.Payload["repo"], "probe.repo")
	s.Equal(true, probeRepo["is_git"])
	probeWT := gitRPCMap(s.T(), probeFrame.Payload["working_tree"], "probe.working_tree")
	s.Equal(true, probeWT["is_dirty"])
	s.Equal(1, gitRPCInt(s.T(), probeWT["untracked"], "probe.working_tree.untracked"))

	// project.list 应读到 probe 持久化的 git 快照
	listFrame, _ := s.wsCall(conn, s.nextReqID(), "project.list", map[string]any{})
	s.Require().True(listFrame.OK, "project.list 应成功: %+v", listFrame)
	listItem := findProjectItem(projectListItems(s.T(), listFrame), projectID)
	s.Require().NotNil(listItem, "project.list 应包含新建项目")
	listGit := gitRPCMap(s.T(), listItem["git"], "list.git")
	s.Equal(true, listGit["is_dirty"])
	s.Equal("ready", listGit["status"])
}

// TestGitRPCCreateNonGitAndInit 验证 code 模式非空非 git 目录不自动 init 与
// project.git.init 的非法分支拒绝/合法初始化。
func (s *GitRPCE2ESuite) TestGitRPCCreateNonGitAndInit() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	nonGitDir := filepath.Join(s.dataDir, "projects", s.uniqueName("git-nongit"))
	s.Require().NoError(os.MkdirAll(nonGitDir, 0o755))
	gitRPCWrite(s.T(), filepath.Join(nonGitDir, "keep.txt"), "keep\n")
	createFrame, _ := s.createProjectViaWS(conn, s.uniqueName("git-nongit-name"), nonGitDir, "code")
	s.Require().True(createFrame.OK, "project.create(非 git 目录) 应成功: %+v", createFrame)
	projectID, _ := createFrame.Payload["project_id"].(string)
	s.Require().NotEmpty(projectID)
	gitInfo := gitRPCMap(s.T(), createFrame.Payload["git"], "create.git")
	s.Equal("not_git", gitInfo["status"])
	s.Equal(false, gitInfo["enabled"])
	s.Equal(false, gitInfo["initialized_by_jiuwenswarm"])
	_, statErr := os.Stat(filepath.Join(nonGitDir, ".git"))
	s.True(os.IsNotExist(statErr), "非空非 git 目录不应被自动初始化")

	// status 结构化错误：NOT_GIT_REPOSITORY
	statusFrame, _ := s.wsCall(conn, s.nextReqID(), "project.git.status", map[string]any{
		"project_id": projectID,
	})
	statusDetail := requireGitError(s.T(), statusFrame, "NOT_GIT_REPOSITORY", "not a git repository")
	s.Require().NotNil(statusDetail)
	s.Equal("git rev-parse --show-toplevel", statusDetail["command"])
	if hint, ok := statusDetail["hint"].(string); ok {
		s.Contains(hint, "project.git.init")
	}

	// init 非法分支名：校验先于 init，不得创建 .git
	initBad, _ := s.wsCall(conn, s.nextReqID(), "project.git.init", map[string]any{
		"project_id":     projectID,
		"initial_branch": "bad..name",
	})
	badDetail := requireGitError(s.T(), initBad, "BRANCH_INVALID", "invalid branch name")
	s.Require().NotNil(badDetail)
	s.Equal("git check-ref-format --branch", badDetail["command"])
	_, statErr = os.Stat(filepath.Join(nonGitDir, ".git"))
	s.True(os.IsNotExist(statErr), "非法初始分支名不应创建 .git")

	// 合法 init 默认 main 分支，未跟踪文件保留
	initFrame, _ := s.wsCall(conn, s.nextReqID(), "project.git.init", map[string]any{
		"project_id": projectID,
	})
	s.Require().True(initFrame.OK, "project.git.init 应成功: %+v", initFrame)
	initRepo := gitRPCMap(s.T(), initFrame.Payload["repo"], "init.repo")
	s.Equal(true, initRepo["is_git"])
	s.Equal(nonGitDir, initRepo["repo_root"])
	s.Equal("main", initRepo["branch"])
	initWT := gitRPCMap(s.T(), initFrame.Payload["working_tree"], "init.working_tree")
	s.Equal(1, gitRPCInt(s.T(), initWT["untracked"], "init.working_tree.untracked"))
	_, statErr = os.Stat(filepath.Join(nonGitDir, ".git"))
	s.Require().NoError(statErr)
	s.Equal("keep\n", gitRPCRead(s.T(), filepath.Join(nonGitDir, "keep.txt")))
}

// TestGitRPCDiffStatusTurnDiffAndWatch 验证 diff_status/turn_diff_list/turn_diff 契约与
// /ws/git diff_watch 首次快照、文件变化后的 diff_changed/files/detail/unwatch 链路。
func (s *GitRPCE2ESuite) TestGitRPCDiffStatusTurnDiffAndWatch() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()
	fixture := s.setupDiffFixture(conn, "git-diff")

	// 默认摘要：files 为空，stats 仍返回
	summaryFrame, _ := s.wsCall(conn, s.nextReqID(), "project.git.diff_status", map[string]any{
		"project_id": fixture.projectID,
		"session_id": fixture.sessionID,
	})
	s.Require().True(summaryFrame.OK, "project.git.diff_status(摘要) 应成功: %+v", summaryFrame)
	s.Equal(fixture.projectID, summaryFrame.Payload["project_id"])
	s.Equal(fixture.sessionID, summaryFrame.Payload["session_id"])
	s.Equal("code", summaryFrame.Payload["work_mode"])
	summaryRepo := gitRPCMap(s.T(), summaryFrame.Payload["repo"], "summary.repo")
	s.Equal(true, summaryRepo["is_git"])
	s.Equal(fixture.repo, summaryRepo["repo_root"])
	s.Equal("main", summaryRepo["branch"])
	s.NotEmpty(summaryRepo["head"])
	s.Equal(false, summaryRepo["transient"])
	s.Equal(false, summaryRepo["repo_is_parent_of_project"])
	summaryCurrent := gitRPCMap(s.T(), summaryFrame.Payload["current"], "summary.current")
	s.Equal("working_tree", summaryCurrent["kind"])
	s.Equal(true, summaryCurrent["is_dirty"])
	s.Len(gitRPCMap(s.T(), summaryCurrent["files"], "summary.current.files"), 0)
	summaryCurrentStats := gitRPCMap(s.T(), summaryCurrent["stats"], "summary.current.stats")
	s.Equal(1, gitRPCInt(s.T(), summaryCurrentStats["files_changed"], "current.stats.files_changed"))
	s.Equal(2, gitRPCInt(s.T(), summaryCurrentStats["lines_added"], "current.stats.lines_added"))
	s.Equal(0, gitRPCInt(s.T(), summaryCurrentStats["lines_removed"], "current.stats.lines_removed"))
	summaryLastTurn := gitRPCMap(s.T(), summaryFrame.Payload["last_turn"], "summary.last_turn")
	s.Equal("conversation_turn", summaryLastTurn["kind"])
	s.Equal(2, gitRPCInt(s.T(), summaryLastTurn["turn_index"], "summary.last_turn.turn_index"))
	s.Equal("req-2", summaryLastTurn["request_id"])
	s.Equal("u2", summaryLastTurn["user_message_id"])
	s.Equal("a2", summaryLastTurn["assistant_message_id"])
	s.Equal("completed", summaryLastTurn["status"])
	lastTurnChangeSetID, _ := summaryLastTurn["change_set_id"].(string)
	s.Require().True(strings.HasPrefix(lastTurnChangeSetID, "cs_"+fixture.sessionID+"_2_"),
		"last_turn.change_set_id 前缀不符: %q", lastTurnChangeSetID)
	s.Len(gitRPCMap(s.T(), summaryLastTurn["files"], "summary.last_turn.files"), 0)

	// include_hunks：current 与 last_turn 均含文件与 hunk
	hunkFrame, _ := s.wsCall(conn, s.nextReqID(), "project.git.diff_status", map[string]any{
		"project_id":    fixture.projectID,
		"session_id":    fixture.sessionID,
		"include_hunks": true,
	})
	s.Require().True(hunkFrame.OK, "project.git.diff_status(include_hunks) 应成功: %+v", hunkFrame)
	currentEntry := gitRPCMap(s.T(),
		gitRPCMap(s.T(), hunkFrame.Payload["current"], "hunk.current")["files"], "current.files")["a.txt"]
	currentFile := gitRPCMap(s.T(), currentEntry, "current.files[a.txt]")
	s.Equal("a.txt", currentFile["file_path"])
	s.Equal("modified", currentFile["status"])
	s.Equal(2, gitRPCInt(s.T(), currentFile["lines_added"], "current.files[a.txt].lines_added"))
	s.Len(gitRPCList(s.T(), currentFile["hunks"], "current.files[a.txt].hunks"), 1)
	hunkLastTurn := gitRPCMap(s.T(), hunkFrame.Payload["last_turn"], "hunk.last_turn")
	s.Equal(1, gitRPCInt(s.T(),
		gitRPCMap(s.T(), hunkLastTurn["stats"], "hunk.last_turn.stats")["lines_added"],
		"last_turn.stats.lines_added"))
	lastTurnFile := gitRPCMap(s.T(),
		gitRPCMap(s.T(), hunkLastTurn["files"], "hunk.last_turn.files")["a.txt"],
		"hunk.last_turn.files[a.txt]")
	lastTurnHunks := gitRPCList(s.T(), lastTurnFile["hunks"], "last_turn.hunks")
	s.Require().Len(lastTurnHunks, 1)
	lastTurnHunk := gitRPCMap(s.T(), lastTurnHunks[0], "last_turn.hunks[0]")
	s.Contains(gitRPCStrings(s.T(), lastTurnHunk["lines"], "last_turn.hunk.lines"), "+second")

	// turn_diff_list：倒序两轮
	listFrame, _ := s.wsCall(conn, s.nextReqID(), "project.git.turn_diff_list", map[string]any{
		"project_id": fixture.projectID,
		"session_id": fixture.sessionID,
	})
	s.Require().True(listFrame.OK, "project.git.turn_diff_list 应成功: %+v", listFrame)
	s.Equal(fixture.repo, listFrame.Payload["repo_root"])
	s.Equal("main", listFrame.Payload["branch"])
	s.NotEmpty(listFrame.Payload["base_head"])
	s.Equal(2, gitRPCInt(s.T(), listFrame.Payload["total"], "turn_diff_list.total"))
	s.Equal(0, gitRPCInt(s.T(), listFrame.Payload["cursor"], "turn_diff_list.cursor"))
	s.Equal(2, gitRPCInt(s.T(), listFrame.Payload["next_cursor"], "turn_diff_list.next_cursor"))
	s.Equal(false, listFrame.Payload["has_more"])
	turns := gitRPCList(s.T(), listFrame.Payload["turns"], "turn_diff_list.turns")
	s.Require().Len(turns, 2)
	firstTurn := gitRPCMap(s.T(), turns[0], "turn_diff_list.turns[0]")
	secondTurn := gitRPCMap(s.T(), turns[1], "turn_diff_list.turns[1]")
	s.Equal(2, gitRPCInt(s.T(), firstTurn["turn_index"], "turns[0].turn_index"))
	s.Equal("req-2", firstTurn["request_id"])
	s.Equal("completed", firstTurn["status"])
	s.True(strings.HasPrefix(firstTurn["change_set_id"].(string), "cs_"+fixture.sessionID+"_2_"))
	firstTurnFile := gitRPCMap(s.T(),
		gitRPCMap(s.T(), firstTurn["files"], "turns[0].files")["a.txt"], "turns[0].files[a.txt]")
	s.Len(gitRPCList(s.T(), firstTurnFile["hunks"], "turns[0].files[a.txt].hunks"), 0)
	s.Equal(1, gitRPCInt(s.T(), secondTurn["turn_index"], "turns[1].turn_index"))
	s.Equal("req-1", secondTurn["request_id"])
	s.Equal("completed", secondTurn["status"])

	// turn_diff 按 turn_index 查询 hunk
	turnFrame, _ := s.wsCall(conn, s.nextReqID(), "project.git.turn_diff", map[string]any{
		"project_id": fixture.projectID,
		"session_id": fixture.sessionID,
		"turn_index": 2,
	})
	s.Require().True(turnFrame.OK, "project.git.turn_diff 应成功: %+v", turnFrame)
	s.Equal(2, gitRPCInt(s.T(), turnFrame.Payload["turn_index"], "turn_diff.turn_index"))
	s.Equal("completed", turnFrame.Payload["status"])
	s.Equal("req-2", turnFrame.Payload["request_id"])
	s.NotEmpty(turnFrame.Payload["change_set_id"])
	turnFile := gitRPCMap(s.T(),
		gitRPCMap(s.T(), turnFrame.Payload["files"], "turn_diff.files")["a.txt"],
		"turn_diff.files[a.txt]")
	turnHunks := gitRPCList(s.T(), turnFile["hunks"], "turn_diff.files[a.txt].hunks")
	s.Require().Len(turnHunks, 1)
	turnHunk := gitRPCMap(s.T(), turnHunks[0], "turn_diff.hunks[0]")
	s.Contains(gitRPCStrings(s.T(), turnHunk["lines"], "turn_diff.hunk.lines"), "+second")
	s.Contains(turnHunk, "old_start")
	s.Contains(turnHunk, "old_lines")
	s.Contains(turnHunk, "new_start")
	s.Contains(turnHunk, "new_lines")

	// /ws/git diff_watch 首次快照
	gitConn := s.dialGit()
	defer func() { _ = gitConn.Close() }()
	watchFrame, _ := gitWSRequest(s.T(), gitConn, "gw-watch-1", "project.git.diff_watch", map[string]any{
		"project_id":        fixture.projectID,
		"session_id":        fixture.sessionID,
		"scope":             "summary",
		"include_last_turn": true,
	}, 30*time.Second)
	s.Require().True(watchFrame.OK, "diff_watch 应成功: %+v", watchFrame)
	watchPayload := watchFrame.Payload
	watchID, _ := watchPayload["watch_id"].(string)
	s.Require().NotEmpty(watchID)
	s.Equal("summary", watchPayload["scope"])
	snapshot := gitRPCMap(s.T(), watchPayload["snapshot"], "watch.snapshot")
	s.Equal(fixture.projectID, snapshot["project_id"])
	s.Equal(fixture.sessionID, snapshot["session_id"])
	s.NotEmpty(snapshot["revision"])
	snapRepo := gitRPCMap(s.T(), snapshot["repo"], "snapshot.repo")
	s.Equal(true, snapRepo["is_git"])
	s.Equal("main", snapRepo["branch"])
	snapCurrent := gitRPCMap(s.T(), snapshot["current"], "snapshot.current")
	s.Equal("working_tree", snapCurrent["kind"])
	s.Equal(true, snapCurrent["is_dirty"])
	snapStats := gitRPCMap(s.T(), snapCurrent["stats"], "snapshot.current.stats")
	s.Equal(1, gitRPCInt(s.T(), snapStats["files_changed"], "snapshot.current.stats.files_changed"))
	s.Equal(2, gitRPCInt(s.T(), snapStats["lines_added"], "snapshot.current.stats.lines_added"))
	snapLastTurn := gitRPCMap(s.T(), snapshot["last_turn"], "snapshot.last_turn")
	s.Equal("conversation_turn", snapLastTurn["kind"])
	s.Equal(2, gitRPCInt(s.T(), snapLastTurn["turn_index"], "snapshot.last_turn.turn_index"))
	s.Equal("req-2", snapLastTurn["request_id"])
	s.Equal("completed", snapLastTurn["status"])
	s.True(strings.HasPrefix(snapLastTurn["change_set_id"].(string), "cs_"+fixture.sessionID+"_2_"))

	// 修改文件后等待 watcher 轮询推送 diff_changed
	gitRPCWrite(s.T(), fixture.aPath, "one\nfirst\nsecond\nthird\n")
	event := gitWSWaitEvent(s.T(), gitConn, gitRPCEventDiffChanged, 12*time.Second, func(ev projectEvent) bool {
		id, _ := ev.Payload["watch_id"].(string)
		return id == watchID
	})
	s.Equal(fixture.projectID, event.Payload["project_id"])
	s.Equal(fixture.sessionID, event.Payload["session_id"])
	s.Equal("summary", event.Payload["scope"])
	s.Equal("summary", event.Payload["change_type"])
	s.NotEmpty(event.Payload["revision"])
	eventCurrent := gitRPCMap(s.T(), event.Payload["current"], "event.current")
	s.Equal(true, eventCurrent["is_dirty"])
	eventStats := gitRPCMap(s.T(), eventCurrent["stats"], "event.current.stats")
	s.Equal(1, gitRPCInt(s.T(), eventStats["files_changed"], "event.current.stats.files_changed"))
	s.Equal(3, gitRPCInt(s.T(), eventStats["lines_added"], "event.current.stats.lines_added"))
	eventLastTurn := gitRPCMap(s.T(), event.Payload["last_turn"], "event.last_turn")
	s.Equal(2, gitRPCInt(s.T(), eventLastTurn["turn_index"], "event.last_turn.turn_index"))
	s.True(strings.HasPrefix(eventLastTurn["change_set_id"].(string), "cs_"+fixture.sessionID+"_2_"))

	// diff_files_watch：当前工作区文件列表（不含 hunk）
	filesFrame, _ := gitWSRequest(s.T(), gitConn, "gw-files-1", "project.git.diff_files_watch", map[string]any{
		"project_id": fixture.projectID,
		"watch_id":   watchID,
		"source":     "current",
	}, 30*time.Second)
	s.Require().True(filesFrame.OK, "diff_files_watch 应成功: %+v", filesFrame)
	s.Equal(watchID, filesFrame.Payload["watch_id"])
	filesScope := gitRPCMap(s.T(), filesFrame.Payload["files_scope"], "files_scope")
	s.Equal("current", filesScope["source"])
	filesMap := gitRPCMap(s.T(), filesFrame.Payload["files"], "files")
	filesEntry := gitRPCMap(s.T(), filesMap["a.txt"], "files[a.txt]")
	s.Equal("a.txt", filesEntry["file_path"])
	s.Equal("modified", filesEntry["status"])
	s.Equal(3, gitRPCInt(s.T(), filesEntry["lines_added"], "files[a.txt].lines_added"))
	s.Len(gitRPCList(s.T(), filesEntry["hunks"], "files[a.txt].hunks"), 0)

	// diff_detail_watch：指定文件 hunk 内容
	detailFrame, _ := gitWSRequest(s.T(), gitConn, "gw-detail-1", "project.git.diff_detail_watch", map[string]any{
		"project_id": fixture.projectID,
		"watch_id":   watchID,
		"source":     "current",
		"files":      []any{"a.txt"},
	}, 30*time.Second)
	s.Require().True(detailFrame.OK, "diff_detail_watch 应成功: %+v", detailFrame)
	detailScope := gitRPCMap(s.T(), detailFrame.Payload["detail_scope"], "detail_scope")
	s.Equal("current", detailScope["source"])
	s.Equal([]string{"a.txt"}, gitRPCStrings(s.T(), detailScope["files"], "detail_scope.files"))
	detailFiles := gitRPCMap(s.T(), detailFrame.Payload["files"], "detail.files")
	detailEntry := gitRPCMap(s.T(), detailFiles["a.txt"], "detail.files[a.txt]")
	detailHunks := gitRPCList(s.T(), detailEntry["hunks"], "detail.files[a.txt].hunks")
	s.Require().NotEmpty(detailHunks)
	foundThird := false
	for _, rawHunk := range detailHunks {
		hunk := gitRPCMap(s.T(), rawHunk, "detail.hunk")
		if containsString(gitRPCStrings(s.T(), hunk["lines"], "detail.hunk.lines"), "+third") {
			foundThird = true
		}
	}
	s.True(foundThird, "detail hunk 应包含 +third 行")

	// diff_unwatch(all) 后旧 watch 再订阅返回 NOT_FOUND
	unwatchFrame, _ := gitWSRequest(s.T(), gitConn, "gw-unwatch-1", "project.git.diff_unwatch", map[string]any{
		"watch_id": watchID,
		"scope":    "all",
	}, 30*time.Second)
	s.Require().True(unwatchFrame.OK, "diff_unwatch 应成功: %+v", unwatchFrame)
	s.Equal(watchID, unwatchFrame.Payload["watch_id"])
	s.Equal(true, unwatchFrame.Payload["cancelled"])
	s.Equal("all", unwatchFrame.Payload["scope"])
	goneFrame, _ := gitWSRequest(s.T(), gitConn, "gw-files-gone", "project.git.diff_files_watch", map[string]any{
		"project_id": fixture.projectID,
		"watch_id":   watchID,
		"source":     "current",
	}, 30*time.Second)
	requireGitError(s.T(), goneFrame, "NOT_FOUND", "watch not found")
}

// TestGitRPCCommitPushMarkDirty 验证真实提交（git log 验证）、推送 bare remote（远端引用验证）
// 与 /ws 写方法触发 watcher diff_changed 推送。
func (s *GitRPCE2ESuite) TestGitRPCCommitPushMarkDirty() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	repo := gitRPCNewRepo(s.T(), filepath.Join(s.dataDir, "projects", s.uniqueName("git-commit")))
	bare := filepath.Join(s.dataDir, "remotes", s.uniqueName("git-bare"))
	s.Require().NoError(os.MkdirAll(bare, 0o755))
	gitRPCRun(s.T(), bare, "init", "--bare", "-b", "main")
	gitRPCRun(s.T(), repo, "remote", "add", "origin", bare)

	createFrame, _ := s.createProjectViaWS(conn, s.uniqueName("git-commit-name"), repo, "code")
	s.Require().True(createFrame.OK, "project.create 应成功: %+v", createFrame)
	projectID, _ := createFrame.Payload["project_id"].(string)
	s.Require().NotEmpty(projectID)

	// 先注册 /ws/git watch（干净工作区快照），后续 /ws commit 经 mark_dirty 唤醒推送
	gitConn := s.dialGit()
	defer func() { _ = gitConn.Close() }()
	watchFrame, _ := gitWSRequest(s.T(), gitConn, "gc-watch-1", "project.git.diff_watch", map[string]any{
		"project_id":        projectID,
		"scope":             "summary",
		"include_last_turn": false,
	}, 30*time.Second)
	s.Require().True(watchFrame.OK, "diff_watch 应成功: %+v", watchFrame)
	watchID, _ := watchFrame.Payload["watch_id"].(string)
	s.Require().NotEmpty(watchID)
	snap := gitRPCMap(s.T(), watchFrame.Payload["snapshot"], "watch.snapshot")
	initHead := gitRPCRun(s.T(), repo, "rev-parse", "--short", "HEAD")
	s.Equal(initHead, gitRPCMap(s.T(), snap["repo"], "snapshot.repo")["head"])
	snapCurrent := gitRPCMap(s.T(), snap["current"], "snapshot.current")
	s.Equal(false, snapCurrent["is_dirty"])
	s.Nil(snap["last_turn"], "无会话不应包含 last_turn")

	// 修改并提交：生成真实 git 提交
	gitRPCWrite(s.T(), filepath.Join(repo, "a.txt"), "one\nchanged\n")
	commitFrame, _ := s.wsCall(conn, s.nextReqID(), "project.git.commit", map[string]any{
		"project_id": projectID,
		"message":    "first change",
		"stage_all":  true,
	})
	s.Require().True(commitFrame.OK, "project.git.commit 应成功: %+v", commitFrame)
	s.Equal(true, commitFrame.Payload["committed"])
	s.Equal(false, commitFrame.Payload["amended"])
	shortHead := gitRPCRun(s.T(), repo, "rev-parse", "--short", "HEAD")
	s.Equal(shortHead, commitFrame.Payload["commit_hash"])
	s.Equal("first change", gitRPCRun(s.T(), repo, "log", "-1", "--format=%s"))
	commitStatus := gitRPCMap(s.T(), commitFrame.Payload["status"], "commit.status")
	commitRepo := gitRPCMap(s.T(), commitStatus["repo"], "commit.status.repo")
	s.Equal(shortHead, commitRepo["head"])
	commitWT := gitRPCMap(s.T(), commitStatus["working_tree"], "commit.status.working_tree")
	s.Equal(false, commitWT["is_dirty"])

	// watcher 应收到提交后的摘要变化推送
	start := time.Now()
	event := gitWSWaitEvent(s.T(), gitConn, gitRPCEventDiffChanged, 12*time.Second, func(ev projectEvent) bool {
		if id, _ := ev.Payload["watch_id"].(string); id != watchID {
			return false
		}
		repoMap, _ := ev.Payload["repo"].(map[string]any)
		return repoMap != nil && repoMap["head"] == shortHead
	})
	s.T().Logf("commit 后 watch diff_changed 到达耗时 %s", time.Since(start))
	s.Equal(projectID, event.Payload["project_id"])
	s.Equal("summary", event.Payload["scope"])
	s.Equal("summary", event.Payload["change_type"])
	s.Equal(shortHead, gitRPCMap(s.T(), event.Payload["repo"], "event.repo")["head"])
	eventCurrent := gitRPCMap(s.T(), event.Payload["current"], "event.current")
	s.Equal(false, eventCurrent["is_dirty"])

	// 无改动 commit：NOTHING_TO_COMMIT 结构化错误
	emptyCommit, _ := s.wsCall(conn, s.nextReqID(), "project.git.commit", map[string]any{
		"project_id": projectID,
		"message":    "empty",
		"stage_all":  true,
	})
	emptyDetail := requireGitError(s.T(), emptyCommit, "NOTHING_TO_COMMIT", "nothing to commit, staged area is empty")
	s.Require().NotNil(emptyDetail)
	s.Equal("git diff --cached --quiet", emptyDetail["command"])
	s.Equal(0, gitRPCInt(s.T(), emptyDetail["exit_code"], "empty.detail.exit_code"))

	// 推送 bare remote 并验证远端引用
	pushFrame, _ := s.wsCall(conn, s.nextReqID(), "project.git.push", map[string]any{
		"project_id":   projectID,
		"set_upstream": true,
	})
	s.Require().True(pushFrame.OK, "project.git.push 应成功: %+v", pushFrame)
	s.Equal(true, pushFrame.Payload["pushed"])
	s.Equal("origin", pushFrame.Payload["remote"])
	s.Equal("main", pushFrame.Payload["branch"])
	s.Equal(false, pushFrame.Payload["deleted"])
	s.Equal(true, pushFrame.Payload["upstream_set"])
	pushStatus := gitRPCMap(s.T(), pushFrame.Payload["status"], "push.status")
	pushRepo := gitRPCMap(s.T(), pushStatus["repo"], "push.status.repo")
	s.Equal("origin/main", pushRepo["upstream"])
	localHead := gitRPCRun(s.T(), repo, "rev-parse", "HEAD")
	remoteHead := gitRPCRun(s.T(), bare, "rev-parse", "refs/heads/main")
	s.Equal(localHead, remoteHead, "bare remote 引用应与本地 HEAD 一致")

	// 推送不存在 remote：REMOTE_NOT_FOUND 结构化错误
	missingPush, _ := s.wsCall(conn, s.nextReqID(), "project.git.push", map[string]any{
		"project_id": projectID,
		"remote":     "missing",
	})
	missingDetail := requireGitError(s.T(), missingPush, "REMOTE_NOT_FOUND", "remote not found: missing")
	s.Require().NotNil(missingDetail)
	s.Equal("git remote get-url missing", missingDetail["command"])
}

// TestGitRPCBranchOperations 验证 create_branch/switch_branch 正常链路与
// BRANCH_* / WORKTREE_DIRTY / worktree 占用错误。
func (s *GitRPCE2ESuite) TestGitRPCBranchOperations() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	repo := gitRPCNewRepo(s.T(), filepath.Join(s.dataDir, "projects", s.uniqueName("git-branch")))
	createFrame, _ := s.createProjectViaWS(conn, s.uniqueName("git-branch-name"), repo, "code")
	s.Require().True(createFrame.OK, "project.create 应成功: %+v", createFrame)
	projectID, _ := createFrame.Payload["project_id"].(string)
	s.Require().NotEmpty(projectID)

	// create_branch 默认切换
	createBranch, _ := s.wsCall(conn, s.nextReqID(), "project.git.create_branch", map[string]any{
		"project_id": projectID,
		"branch":     "feature",
	})
	s.Require().True(createBranch.OK, "project.git.create_branch 应成功: %+v", createBranch)
	s.Equal(true, createBranch.Payload["created"])
	s.Equal(true, createBranch.Payload["checked_out"])
	s.Equal("feature", createBranch.Payload["branch"])
	createStatus := gitRPCMap(s.T(), createBranch.Payload["status"], "create.status")
	s.Equal("feature", gitRPCMap(s.T(), createStatus["repo"], "create.status.repo")["branch"])
	createBranches := gitRPCMap(s.T(), createStatus["branches"], "create.status.branches")
	s.Equal("feature", createBranches["current"])
	locals := gitRPCStrings(s.T(), createBranches["locals"], "create.status.branches.locals")
	s.Contains(locals, "main")
	s.Contains(locals, "feature")
	s.Equal("feature", gitRPCRun(s.T(), repo, "symbolic-ref", "--short", "HEAD"))

	// switch_branch 切回 main（入参 trim）
	switchMain, _ := s.wsCall(conn, s.nextReqID(), "project.git.switch_branch", map[string]any{
		"project_id": projectID,
		"branch":     " main ",
	})
	s.Require().True(switchMain.OK, "project.git.switch_branch 应成功: %+v", switchMain)
	s.Equal(true, switchMain.Payload["switched"])
	s.Equal("feature", switchMain.Payload["previous_branch"])
	s.Equal("main", switchMain.Payload["current_branch"])
	switchStatus := gitRPCMap(s.T(), switchMain.Payload["status"], "switch.status")
	s.Equal("main", gitRPCMap(s.T(), switchStatus["repo"], "switch.status.repo")["branch"])
	s.Equal("main", gitRPCRun(s.T(), repo, "symbolic-ref", "--short", "HEAD"))

	// 错误路径：缺 branch / 分支不存在 / 已存在 / 非法分支名 / 非法 start_point
	missingBranch, _ := s.wsCall(conn, s.nextReqID(), "project.git.switch_branch", map[string]any{
		"project_id": projectID,
	})
	requireGitError(s.T(), missingBranch, "BAD_REQUEST", "branch is required")
	notFound, _ := s.wsCall(conn, s.nextReqID(), "project.git.switch_branch", map[string]any{
		"project_id": projectID,
		"branch":     "nope",
	})
	notFoundDetail := requireGitError(s.T(), notFound, "BRANCH_NOT_FOUND", "branch not found")
	s.Require().NotNil(notFoundDetail)
	already, _ := s.wsCall(conn, s.nextReqID(), "project.git.create_branch", map[string]any{
		"project_id": projectID,
		"branch":     "main",
	})
	requireGitError(s.T(), already, "BRANCH_ALREADY_EXISTS", "branch already exists")
	badName, _ := s.wsCall(conn, s.nextReqID(), "project.git.switch_branch", map[string]any{
		"project_id": projectID,
		"branch":     "bad..name",
	})
	badNameDetail := requireGitError(s.T(), badName, "BRANCH_INVALID", "invalid branch name")
	s.Require().NotNil(badNameDetail)
	s.Equal("git check-ref-format --branch", badNameDetail["command"])
	badStart, _ := s.wsCall(conn, s.nextReqID(), "project.git.create_branch", map[string]any{
		"project_id":  projectID,
		"branch":      "evil",
		"start_point": "-x",
	})
	requireGitError(s.T(), badStart, "BRANCH_INVALID", "invalid start_point: -x")

	// create_branch checkout=false 不切换当前分支
	sideFrame, _ := s.wsCall(conn, s.nextReqID(), "project.git.create_branch", map[string]any{
		"project_id": projectID,
		"branch":     "side",
		"checkout":   false,
	})
	s.Require().True(sideFrame.OK, "project.git.create_branch(checkout=false) 应成功: %+v", sideFrame)
	s.Equal(false, sideFrame.Payload["checked_out"])
	sideStatus := gitRPCMap(s.T(), sideFrame.Payload["status"], "side.status")
	s.Equal("main", gitRPCMap(s.T(), sideStatus["repo"], "side.status.repo")["branch"])

	// require_clean 阻止脏切换；未传 require_clean 时允许切换
	gitRPCWrite(s.T(), filepath.Join(repo, "a.txt"), "one\ndirty\n")
	dirtySwitch, _ := s.wsCall(conn, s.nextReqID(), "project.git.switch_branch", map[string]any{
		"project_id":    projectID,
		"branch":        "feature",
		"require_clean": true,
	})
	requireGitError(s.T(), dirtySwitch, "WORKTREE_DIRTY", "tracked files have uncommitted changes")
	dirtyOK, _ := s.wsCall(conn, s.nextReqID(), "project.git.switch_branch", map[string]any{
		"project_id": projectID,
		"branch":     "feature",
	})
	s.Require().True(dirtyOK.OK, "未传 require_clean 时允许脏切换: %+v", dirtyOK)
	s.Equal("main", dirtyOK.Payload["previous_branch"])
	s.Equal("feature", dirtyOK.Payload["current_branch"])
	// 本地恢复干净工作区与 main 分支，供 worktree 占用场景使用
	gitRPCRun(s.T(), repo, "checkout", "--", "a.txt")
	gitRPCRun(s.T(), repo, "checkout", "main")

	// live worktree 占用目标分支：GIT_COMMAND_FAILED + hint 含占用 worktree 路径
	gitRPCRun(s.T(), repo, "branch", "occupied")
	wtPath := filepath.Join(s.dataDir, "worktrees", s.uniqueName("git-wt"), "wt-occupied")
	s.Require().NoError(os.MkdirAll(filepath.Dir(wtPath), 0o755))
	gitRPCRun(s.T(), repo, "worktree", "add", wtPath, "occupied")
	defer func() {
		_ = gitRPCTryRun(repo, "worktree", "remove", "--force", wtPath)
		_ = gitRPCTryRun(repo, "worktree", "prune")
	}()
	occupiedFrame, _ := s.wsCall(conn, s.nextReqID(), "project.git.switch_branch", map[string]any{
		"project_id": projectID,
		"branch":     "occupied",
	})
	occupiedDetail := requireGitError(s.T(), occupiedFrame, "GIT_COMMAND_FAILED", "分支被其他 worktree 占用")
	s.Require().NotNil(occupiedDetail)
	hint, _ := occupiedDetail["hint"].(string)
	s.Contains(hint, "wt-occupied")
	s.Contains(hint, "git checkout --detach")
}

// TestGitRPCDiscardRedoAndTurnDiffHunk 验证 /ws/git discard/redo 工作区写回与状态流转，
// 以及 turn_diff hunk 内容。
func (s *GitRPCE2ESuite) TestGitRPCDiscardRedoAndTurnDiffHunk() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()
	fixture := s.setupDiffFixture(conn, "git-discard")

	// turn_diff hunk：turn 2 添加 second 行
	turnFrame, _ := s.wsCall(conn, s.nextReqID(), "project.git.turn_diff", map[string]any{
		"project_id": fixture.projectID,
		"session_id": fixture.sessionID,
		"turn_index": 2,
	})
	s.Require().True(turnFrame.OK, "project.git.turn_diff 应成功: %+v", turnFrame)
	s.Equal("completed", turnFrame.Payload["status"])
	changeSetID, _ := turnFrame.Payload["change_set_id"].(string)
	s.Require().NotEmpty(changeSetID)
	s.True(strings.HasPrefix(changeSetID, "cs_"+fixture.sessionID+"_2_"))
	turnFiles := gitRPCMap(s.T(), turnFrame.Payload["files"], "turn_diff.files")
	turnEntry := gitRPCMap(s.T(), turnFiles["a.txt"], "turn_diff.files[a.txt]")
	turnHunks := gitRPCList(s.T(), turnEntry["hunks"], "turn_diff.files[a.txt].hunks")
	s.Require().NotEmpty(turnHunks)
	turnHunk := gitRPCMap(s.T(), turnHunks[0], "turn_diff.hunks[0]")
	s.Contains(gitRPCStrings(s.T(), turnHunk["lines"], "turn_diff.hunk.lines"), "+second")

	// 按 change_set_id 查询 turn_diff 一致
	byIDFrame, _ := s.wsCall(conn, s.nextReqID(), "project.git.turn_diff", map[string]any{
		"project_id":    fixture.projectID,
		"session_id":    fixture.sessionID,
		"change_set_id": changeSetID,
	})
	s.Require().True(byIDFrame.OK, "project.git.turn_diff(change_set_id) 应成功: %+v", byIDFrame)
	s.Equal(changeSetID, byIDFrame.Payload["change_set_id"])
	s.Equal(2, gitRPCInt(s.T(), byIDFrame.Payload["turn_index"], "turn_diff.turn_index"))

	gitConn := s.dialGit()
	defer func() { _ = gitConn.Close() }()

	// 目标变化与参数校验错误（/ws/git 代理透传结构化错误）
	wrongTarget, _ := gitWSRequest(s.T(), gitConn, "gr-wrong", "project.git.discard_turn_changes", map[string]any{
		"project_id":    fixture.projectID,
		"session_id":    fixture.sessionID,
		"change_set_id": "cs_wrong",
	}, 30*time.Second)
	wrongDetail := requireGitError(s.T(), wrongTarget, "TURN_TARGET_CHANGED", "no longer the last modified turn")
	s.Nil(wrongDetail)
	_, hasResult := wrongTarget.Payload["result"]
	s.False(hasResult, "dual_merge 合并时剔除 result")

	noSession, _ := gitWSRequest(s.T(), gitConn, "gr-nosid", "project.git.discard_turn_changes", map[string]any{
		"project_id": fixture.projectID,
	}, 30*time.Second)
	requireGitError(s.T(), noSession, "BAD_REQUEST", "session_id is required")

	// discard 写回 turn 2 开始前内容并标记 file_ops
	discardFrame, _ := gitWSRequest(s.T(), gitConn, "gr-discard", "project.git.discard_turn_changes", map[string]any{
		"project_id":    fixture.projectID,
		"session_id":    fixture.sessionID,
		"change_set_id": changeSetID,
	}, 30*time.Second)
	s.Require().True(discardFrame.OK, "discard_turn_changes 应成功: %+v", discardFrame)
	s.Equal(fixture.sessionID, discardFrame.Payload["session_id"])
	s.Equal(2, gitRPCInt(s.T(), discardFrame.Payload["turn_index"], "discard.turn_index"))
	s.Equal(changeSetID, discardFrame.Payload["change_set_id"])
	s.Contains(gitRPCStrings(s.T(), discardFrame.Payload["restored_files"], "discard.restored_files"), fixture.aPath)
	s.Len(gitRPCList(s.T(), discardFrame.Payload["deleted_files"], "discard.deleted_files"), 0)
	s.Len(gitRPCList(s.T(), discardFrame.Payload["errors"], "discard.errors"), 0)
	s.Equal(true, discardFrame.Payload["file_ops_truncated"])
	s.Equal(false, discardFrame.Payload["global_file_ops_truncated"])
	s.Equal(false, discardFrame.Payload["partial"])
	s.Equal("one\nfirst\n", gitRPCRead(s.T(), fixture.aPath), "discard 后应恢复 turn2 开始前内容")
	opsAfterDiscard := gitRPCReadFileOps(s.T(), fixture.fileOpsPath)
	entriesAfterDiscard := gitRPCList(s.T(), opsAfterDiscard[fixture.aPath], "file_ops[a.txt]")
	s.Require().Len(entriesAfterDiscard, 2)
	s.NotEqual(true, gitRPCMap(s.T(), entriesAfterDiscard[0], "file_ops[0]")["discarded_out"])
	s.Equal(true, gitRPCMap(s.T(), entriesAfterDiscard[1], "file_ops[1]")["discarded_out"])

	afterDiscard, _ := s.wsCall(conn, s.nextReqID(), "project.git.turn_diff", map[string]any{
		"project_id": fixture.projectID,
		"session_id": fixture.sessionID,
		"turn_index": 2,
	})
	s.Require().True(afterDiscard.OK, "discard 后 turn_diff 应成功: %+v", afterDiscard)
	s.Equal("discarded", afterDiscard.Payload["status"])

	// 重复 discard 拒绝
	discardAgain, _ := gitWSRequest(s.T(), gitConn, "gr-discard-again", "project.git.discard_turn_changes", map[string]any{
		"project_id":    fixture.projectID,
		"session_id":    fixture.sessionID,
		"change_set_id": changeSetID,
	}, 30*time.Second)
	requireGitError(s.T(), discardAgain, "NOTHING_TO_DISCARD", "already discarded")

	// redo 重新应用并清除 discarded_out 标记
	redoFrame, _ := gitWSRequest(s.T(), gitConn, "gr-redo", "project.git.redo_turn_changes", map[string]any{
		"project_id": fixture.projectID,
		"session_id": fixture.sessionID,
	}, 30*time.Second)
	s.Require().True(redoFrame.OK, "redo_turn_changes 应成功: %+v", redoFrame)
	s.Equal(fixture.sessionID, redoFrame.Payload["session_id"])
	s.Equal(2, gitRPCInt(s.T(), redoFrame.Payload["turn_index"], "redo.turn_index"))
	s.Equal(changeSetID, redoFrame.Payload["change_set_id"])
	s.Contains(gitRPCStrings(s.T(), redoFrame.Payload["redone_files"], "redo.redone_files"), fixture.aPath)
	s.Len(gitRPCList(s.T(), redoFrame.Payload["deleted_files"], "redo.deleted_files"), 0)
	s.Len(gitRPCList(s.T(), redoFrame.Payload["errors"], "redo.errors"), 0)
	s.Equal(false, redoFrame.Payload["partial"])
	s.Equal("one\nfirst\nsecond\n", gitRPCRead(s.T(), fixture.aPath), "redo 后应重新应用 turn2 改动")
	opsAfterRedo := gitRPCReadFileOps(s.T(), fixture.fileOpsPath)
	entriesAfterRedo := gitRPCList(s.T(), opsAfterRedo[fixture.aPath], "file_ops[a.txt]")
	s.Require().Len(entriesAfterRedo, 2)
	s.NotEqual(true, gitRPCMap(s.T(), entriesAfterRedo[1], "file_ops[1]")["discarded_out"])

	afterRedo, _ := s.wsCall(conn, s.nextReqID(), "project.git.turn_diff", map[string]any{
		"project_id": fixture.projectID,
		"session_id": fixture.sessionID,
		"turn_index": 2,
	})
	s.Require().True(afterRedo.OK, "redo 后 turn_diff 应成功: %+v", afterRedo)
	s.Equal("completed", afterRedo.Payload["status"])

	// 非 discarded 状态重复 redo 拒绝
	redoAgain, _ := gitWSRequest(s.T(), gitConn, "gr-redo-again", "project.git.redo_turn_changes", map[string]any{
		"project_id": fixture.projectID,
		"session_id": fixture.sessionID,
	}, 30*time.Second)
	requireGitError(s.T(), redoAgain, "NOTHING_TO_REDO", "nothing to redo")
}

// TestGitRPCErrorCodes 验证错误路径结构化 code：非 git 目录 diff_status 回退、
// 非 code 项目 FORBIDDEN、非法分支名、项目/会话缺失与 /ws/git 参数校验。
func (s *GitRPCE2ESuite) TestGitRPCErrorCodes() {
	conn := s.dial()
	defer func() { _ = conn.Close() }()

	// 项目参数缺失 / 不存在
	noProjectID, _ := s.wsCall(conn, s.nextReqID(), "project.git.status", map[string]any{})
	requireGitError(s.T(), noProjectID, "BAD_REQUEST", "project_id is required")
	missingProject, _ := s.wsCall(conn, s.nextReqID(), "project.git.status", map[string]any{
		"project_id": "proj_missing_git_itest",
	})
	requireGitError(s.T(), missingProject, "PROJECT_NOT_FOUND", "project not found")
	missingTurnList, _ := s.wsCall(conn, s.nextReqID(), "project.git.turn_diff_list", map[string]any{
		"project_id": "proj_missing_git_itest",
		"session_id": "sid-x",
	})
	requireGitError(s.T(), missingTurnList, "NOT_FOUND", "project not found")

	// 非 git 目录的 code 项目：diff_status 回退成功且 is_git=false
	plainDir := filepath.Join(s.dataDir, "projects", s.uniqueName("git-plain"))
	s.Require().NoError(os.MkdirAll(plainDir, 0o755))
	gitRPCWrite(s.T(), filepath.Join(plainDir, "hello.txt"), "hello\n")
	createPlain, _ := s.createProjectViaWS(conn, s.uniqueName("git-plain-name"), plainDir, "code")
	s.Require().True(createPlain.OK, "project.create(非 git 目录) 应成功: %+v", createPlain)
	plainID, _ := createPlain.Payload["project_id"].(string)
	s.Require().NotEmpty(plainID)
	diffFrame, _ := s.wsCall(conn, s.nextReqID(), "project.git.diff_status", map[string]any{
		"project_id": plainID,
	})
	s.Require().True(diffFrame.OK, "非 git 目录 diff_status 应回退成功: %+v", diffFrame)
	s.Equal("code", diffFrame.Payload["work_mode"])
	plainRepo := gitRPCMap(s.T(), diffFrame.Payload["repo"], "plain.repo")
	s.Equal(false, plainRepo["is_git"])
	s.Equal(plainDir, plainRepo["repo_root"])
	s.Nil(plainRepo["branch"])
	s.Nil(plainRepo["head"])
	s.Nil(diffFrame.Payload["current"])
	s.Nil(diffFrame.Payload["last_turn"])

	// 非 code 项目：FORBIDDEN
	workDir := filepath.Join(s.dataDir, "projects", s.uniqueName("git-work"))
	s.Require().NoError(os.MkdirAll(workDir, 0o755))
	createWork, _ := s.createProjectViaWS(conn, s.uniqueName("git-work-name"), workDir, "work")
	s.Require().True(createWork.OK, "project.create(work 模式) 应成功: %+v", createWork)
	workID, _ := createWork.Payload["project_id"].(string)
	s.Require().NotEmpty(workID)
	workStatus, _ := s.wsCall(conn, s.nextReqID(), "project.git.status", map[string]any{
		"project_id": workID,
	})
	requireGitError(s.T(), workStatus, "FORBIDDEN", "git operations not available for this project")
	workCommit, _ := s.wsCall(conn, s.nextReqID(), "project.git.commit", map[string]any{
		"project_id": workID,
		"message":    "m",
	})
	requireGitError(s.T(), workCommit, "FORBIDDEN", "git operations not available for this project")

	// 非法分支名：BRANCH_INVALID + git check-ref-format detail
	codeDir := filepath.Join(s.dataDir, "projects", s.uniqueName("git-code-err"))
	s.Require().NoError(os.MkdirAll(codeDir, 0o755))
	createCode, _ := s.createProjectViaWS(conn, s.uniqueName("git-code-err-name"), codeDir, "code")
	s.Require().True(createCode.OK, "project.create(code 模式) 应成功: %+v", createCode)
	codeID, _ := createCode.Payload["project_id"].(string)
	s.Require().NotEmpty(codeID)
	badInit, _ := s.wsCall(conn, s.nextReqID(), "project.git.init", map[string]any{
		"project_id":     codeID,
		"initial_branch": "bad..name",
	})
	badInitDetail := requireGitError(s.T(), badInit, "BRANCH_INVALID", "invalid branch name")
	s.Require().NotNil(badInitDetail)
	s.Equal("git check-ref-format --branch", badInitDetail["command"])

	// 会话绑定校验错误
	noSessionID, _ := s.wsCall(conn, s.nextReqID(), "project.git.turn_diff_list", map[string]any{
		"project_id": codeID,
	})
	requireGitError(s.T(), noSessionID, "BAD_REQUEST", "session_id is required")
	missingSession, _ := s.wsCall(conn, s.nextReqID(), "project.git.turn_diff_list", map[string]any{
		"project_id": codeID,
		"session_id": "sess_missing_git_itest",
	})
	requireGitError(s.T(), missingSession, "SESSION_NOT_FOUND", "session not found: sess_missing_git_itest")

	// /ws/git 参数校验与未知方法
	gitConn := s.dialGit()
	defer func() { _ = gitConn.Close() }()
	badScope, _ := gitWSRequest(s.T(), gitConn, "ge-scope", "project.git.diff_watch", map[string]any{
		"project_id": codeID,
		"scope":      "foo",
	}, 10*time.Second)
	requireGitError(s.T(), badScope, "BAD_REQUEST", "invalid scope: foo, only 'summary' is supported")
	missingWatchID, _ := gitWSRequest(s.T(), gitConn, "ge-wid", "project.git.diff_files_watch", map[string]any{
		"project_id": codeID,
		"source":     "current",
	}, 10*time.Second)
	requireGitError(s.T(), missingWatchID, "BAD_REQUEST", "watch_id is required")
	badSource, _ := gitWSRequest(s.T(), gitConn, "ge-src", "project.git.diff_files_watch", map[string]any{
		"project_id": codeID,
		"watch_id":   "w1",
		"source":     "bad",
	}, 10*time.Second)
	requireGitError(s.T(), badSource, "BAD_REQUEST", "invalid source: bad")
	emptyFiles, _ := gitWSRequest(s.T(), gitConn, "ge-files", "project.git.diff_detail_watch", map[string]any{
		"project_id": codeID,
		"watch_id":   "w1",
		"source":     "current",
		"files":      []any{},
	}, 10*time.Second)
	requireGitError(s.T(), emptyFiles, "BAD_REQUEST", "files must be a non-empty array of strings")
	badUnwatch, _ := gitWSRequest(s.T(), gitConn, "ge-unwatch", "project.git.diff_unwatch", map[string]any{
		"watch_id": "w1",
		"scope":    "bad",
	}, 10*time.Second)
	requireGitError(s.T(), badUnwatch, "BAD_REQUEST", "invalid scope: bad")
	unknownMethod, _ := gitWSRequest(s.T(), gitConn, "ge-unknown", "project.git.nope", map[string]any{}, 10*time.Second)
	requireGitError(s.T(), unknownMethod, "BAD_REQUEST", "unknown method: project.git.nope")
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// nextReqID 生成唯一请求 ID。
func (s *GitRPCE2ESuite) nextReqID() string {
	s.seq++
	return fmt.Sprintf("git-rpc-%d", s.seq)
}

// uniqueName 生成测试内唯一名称 / 路径段。
func (s *GitRPCE2ESuite) uniqueName(prefix string) string {
	s.seq++
	return fmt.Sprintf("%s-%d", prefix, s.seq)
}

// SetupSuite 装配进程内网关 + AgentServer + ChannelTransport。
func (s *GitRPCE2ESuite) SetupSuite() {
	s.BaseIntegrationSuite.SetupSuite()

	webpkg.ResetGitDiffWatcherRegistry()

	s.providerName = fmt.Sprintf("mock_git_itest_%d", time.Now().UnixNano())
	modelclients.GetClientRegistry().Register(s.providerName, "llm", s.MockLLM.Factory())

	s.dataDir = s.T().TempDir()
	wd, err := os.Getwd()
	s.Require().NoError(err)
	s.origWd = wd
	s.Require().NoError(os.Chdir(s.dataDir))
	configDir := filepath.Join(s.dataDir, "config")
	s.Require().NoError(os.MkdirAll(configDir, 0o755))
	s.Require().NoError(os.MkdirAll(filepath.Join(s.dataDir, "agent", "workspace"), 0o755))
	yaml := fmt.Sprintf(`workspace:
  path: %s
models:
  defaults:
    - model_id: mock_git_default_model
      model_client_config:
        model_name: mock-model
        client_provider: %s
        api_key: mock-api-key
        api_base: http://127.0.0.1:1
        client_id: %s
      is_default: true
`, s.dataDir, s.providerName, s.providerName)
	s.Require().NoError(os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(yaml), 0o644))

	repoRoot, err := filepath.Abs(filepath.Join(s.origWd, "..", "..", "..", ".."))
	s.Require().NoError(err)
	s.saveAndSetenv("UAPCLAW_RESOURCES_DIR", filepath.Join(repoRoot, "resources"))
	s.saveAndSetenv("UAPCLAW_DATA_DIR", s.dataDir)
	pathutil.ResetCache()

	_, err = workspace.Init(workspace.InitOption{Language: "zh"})
	s.Require().NoError(err)

	// 三子系统构造（integration-audit 调用跨度来源，勿移到 helper 包）
	tr := transport.NewChannelTransport()
	s.agentClient = routing.NewAgentClient(tr)

	for attempt := 1; attempt <= 3; attempt++ {
		s.wsPort = s.pickFreePort()
		s.gatewayPort = s.pickFreePort()
		if attempt == 1 {
			s.saveAndSetenv("UAPCLAW_WEB_PORT", fmt.Sprintf("%d", s.wsPort))
			s.saveAndSetenv("UAPCLAW_GATEWAY_PORT", fmt.Sprintf("%d", s.gatewayPort))
		} else {
			_ = os.Setenv("UAPCLAW_WEB_PORT", fmt.Sprintf("%d", s.wsPort))
			_ = os.Setenv("UAPCLAW_GATEWAY_PORT", fmt.Sprintf("%d", s.gatewayPort))
		}
		pathutil.ResetCache()

		cfg, cfgErr := configLoad()
		s.Require().NoError(cfgErr)

		if attempt == 1 {
			s.agentServer = server.NewAgentServer(cfg, tr)
			s.Require().NoError(s.agentServer.Start(s.Ctx))
		}
		gwServer, gwErr := gateway.NewAppGatewayServer(cfg, s.agentClient)
		s.Require().NoError(gwErr)
		s.Require().NoError(gwServer.Start(s.Ctx))

		if readyErr := waitTCPReady(s.wsPort, 3*time.Second); readyErr == nil {
			s.gwServer = gwServer
			break
		} else if attempt == 3 {
			s.FailNow("连续 3 次无法绑定 Web 端口")
		} else {
			s.T().Logf("第 %d 次绑定端口 %d 失败（疑似并发抢占）：%v，换号重试", attempt, s.wsPort, readyErr)
			_ = gwServer.Stop()
		}
	}
	// 等待 AgentClient 完成握手，避免 project 转发读到 ServerReady=false
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && !s.agentClient.ServerReady() {
		time.Sleep(20 * time.Millisecond)
	}
	s.Require().True(s.agentClient.ServerReady(), "网关应已连接 AgentServer")
}

// TearDownSuite 关闭服务并还原工作目录与环境变量。
func (s *GitRPCE2ESuite) TearDownSuite() {
	if s.gwServer != nil {
		_ = s.gwServer.Stop()
	}
	if s.agentServer != nil {
		_ = s.agentServer.Stop()
	}
	webpkg.ResetGitDiffWatcherRegistry()
	swarmsession.FlushMetadataQueue(5.0)
	swarmsession.FlushHistoryQueue(5.0)
	swarmsession.ResetHistoryWorker()
	swarmsession.ClearAllSessionMetadataCache()
	swarmsession.InvalidateProjectCache()
	_ = os.Chdir(s.origWd)
	s.restoreEnv()
	pathutil.ResetCache()
	s.BaseIntegrationSuite.TearDownSuite()
}

// pickFreePort 取空闲端口。
func (s *GitRPCE2ESuite) pickFreePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}

// saveAndSetenv 环境变量备份式设置（suite 结束还原）。
func (s *GitRPCE2ESuite) saveAndSetenv(key, val string) {
	orig, had := os.LookupEnv(key)
	if had {
		s.envBackup = append(s.envBackup, [3]string{key, orig, "1"})
	} else {
		s.envBackup = append(s.envBackup, [3]string{key, "", "0"})
	}
	_ = os.Setenv(key, val)
}

// restoreEnv 还原环境变量。
func (s *GitRPCE2ESuite) restoreEnv() {
	for i := len(s.envBackup) - 1; i >= 0; i-- {
		entry := s.envBackup[i]
		if entry[2] == "1" {
			_ = os.Setenv(entry[0], entry[1])
		} else {
			_ = os.Unsetenv(entry[0])
		}
	}
}

// dial 真实 WS 拨号 /ws。
func (s *GitRPCE2ESuite) dial() *websocket.Conn {
	conn, _, err := websocket.DefaultDialer.Dial(
		fmt.Sprintf("ws://127.0.0.1:%d/ws", s.wsPort), nil)
	s.Require().NoError(err, "WS 拨号失败")
	return conn
}

// dialGit 真实 WS 拨号 /ws/git。
func (s *GitRPCE2ESuite) dialGit() *websocket.Conn {
	conn, _, err := websocket.DefaultDialer.Dial(
		fmt.Sprintf("ws://127.0.0.1:%d/ws/git", s.wsPort), nil)
	s.Require().NoError(err, "/ws/git 拨号失败")
	return conn
}

// wsCall 发送一元请求帧并收集响应前事件帧，返回同 id 响应帧。
func (s *GitRPCE2ESuite) wsCall(
	conn *websocket.Conn, id, method string, params map[string]any,
) (*wsFrame, []projectEvent) {
	s.Require().NotEmpty(id)
	if params == nil {
		params = map[string]any{}
	}
	req := map[string]any{"type": "req", "id": id, "method": method, "params": params}
	payload, err := json.Marshal(req)
	s.Require().NoError(err)
	s.Require().NoError(conn.SetWriteDeadline(time.Now().Add(10 * time.Second)))
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, payload))

	_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	var events []projectEvent
	for {
		_, raw, readErr := conn.ReadMessage()
		if readErr != nil {
			s.FailNow("WS 读连接失败: " + readErr.Error())
		}
		var envelope map[string]any
		if err := json.Unmarshal(raw, &envelope); err != nil {
			continue
		}
		frameType, _ := envelope["type"].(string)
		if frameType == "event" {
			ev := projectEvent{}
			if json.Unmarshal(raw, &ev) == nil {
				events = append(events, ev)
			}
			continue
		}
		if frameType != "res" && frameType != "response" && frameType != "" {
			continue
		}
		if envelope["id"] != id {
			continue
		}
		frame := &wsFrame{}
		_ = json.Unmarshal(raw, frame)
		if frame.Error == "" {
			if e, ok := envelope["error"].(string); ok {
				frame.Error = e
			}
		}
		return frame, events
	}
}

// createProjectViaWS 创建项目并返回响应帧与事件帧。
func (s *GitRPCE2ESuite) createProjectViaWS(
	conn *websocket.Conn, name, dir, workMode string,
) (*wsFrame, []projectEvent) {
	s.Require().NoError(os.MkdirAll(dir, 0o755))
	return s.wsCall(conn, s.nextReqID(), "project.create", map[string]any{
		"name":        name,
		"project_dir": dir,
		"work_mode":   workMode,
	})
}

// setupDiffFixture 构造 diff 夹具：真实 git 仓库（初始提交 + 工作区改动）、
// code 项目、会话 metadata/history 与项目 file_ops。
func (s *GitRPCE2ESuite) setupDiffFixture(conn *websocket.Conn, prefix string) *gitRPCDiffFixture {
	repo := gitRPCNewRepo(s.T(), filepath.Join(s.dataDir, "projects", s.uniqueName(prefix+"-repo")))
	aPath := filepath.Join(repo, "a.txt")
	gitRPCWrite(s.T(), aPath, "one\nfirst\nsecond\n")

	createFrame, _ := s.createProjectViaWS(conn, s.uniqueName(prefix+"-name"), repo, "code")
	s.Require().True(createFrame.OK, "fixture project.create 应成功: %+v", createFrame)
	projectID, _ := createFrame.Payload["project_id"].(string)
	s.Require().NotEmpty(projectID)
	gitInfo := gitRPCMap(s.T(), createFrame.Payload["git"], "fixture.create.git")
	s.Equal("ready", gitInfo["status"])
	s.Equal(false, gitInfo["initialized_by_jiuwenswarm"])

	sessionID := fmt.Sprintf("gitdiff-itest-%d", s.seq)
	s.seq++

	// 直接写会话 metadata / history（确定性历史时间轴）+ 项目 file_ops
	sessionsDir := swarmsession.GetSessionsDir()
	swarmsession.FlushMetadataQueue(5.0)
	swarmsession.FlushHistoryQueue(5.0)
	sessionDir := filepath.Join(sessionsDir, sessionID)
	s.Require().NoError(os.MkdirAll(sessionDir, 0o755))
	metadata := map[string]any{
		"session_id":  sessionID,
		"channel_id":  "web",
		"title":       "diff",
		"project_id":  projectID,
		"project_dir": repo,
		"work_mode":   "code",
	}
	gitRPCWriteJSON(s.T(), filepath.Join(sessionDir, "metadata.json"), metadata)
	swarmsession.RemoveSessionMetadataCache(sessionID)

	base := 1736941800.0
	_ = os.Remove(filepath.Join(sessionDir, "history.jsonl"))
	history := []map[string]any{
		{"role": "user", "content": "第一轮", "timestamp": base, "request_id": "req-1", "id": "u1"},
		{"role": "assistant", "content": "done", "timestamp": base + 10, "request_id": "req-1", "id": "a1"},
		{"role": "user", "content": "第二轮 修改 a.txt", "timestamp": base + 20, "request_id": "req-2", "id": "u2"},
		{"role": "assistant", "content": "done2", "timestamp": base + 30, "request_id": "req-2", "id": "a2"},
	}
	gitRPCWriteJSON(s.T(), filepath.Join(sessionDir, "history.json"), history)

	fileOpsPath := filepath.Join(repo, ".agent_history", "file_ops_jiuwenswarm_"+sessionID+".json")
	fileOps := map[string]any{
		aPath: []any{
			map[string]any{
				"action":      "edit",
				"timestamp":   gitRPCISO(base + 5),
				"old_content": "one\n",
				"new_content": "one\nfirst\n",
			},
			map[string]any{
				"action":      "edit",
				"timestamp":   gitRPCISO(base + 25),
				"old_content": "one\nfirst\n",
				"new_content": "one\nfirst\nsecond\n",
			},
		},
	}
	gitRPCWriteJSON(s.T(), fileOpsPath, fileOps)

	return &gitRPCDiffFixture{
		projectID:   projectID,
		sessionID:   sessionID,
		repo:        repo,
		aPath:       aPath,
		base:        base,
		fileOpsPath: fileOpsPath,
	}
}

// gitRPCEnv 清理可能污染仓库定位的 GIT_* 环境变量并追加固定环境。
func gitRPCEnv() []string {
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
	return append(env, "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
}

// gitRPCRun 在 dir 执行真实 git 命令，失败终止测试。
func gitRPCRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = gitRPCEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

// gitRPCTryRun 执行 git 命令并返回错误（清理场景用，不终止测试）。
func gitRPCTryRun(dir string, args ...string) error {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = gitRPCEnv()
	return cmd.Run()
}

// gitRPCNewRepo 创建带初始提交的临时 git 仓库（main 分支，a.txt="one\n"）。
func gitRPCNewRepo(t *testing.T, dir string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o755))
	gitRPCRun(t, dir, "init", "-b", "main")
	gitRPCRun(t, dir, "config", "user.email", "itest@example.com")
	gitRPCRun(t, dir, "config", "user.name", "ITest")
	gitRPCWrite(t, filepath.Join(dir, "a.txt"), "one\n")
	gitRPCRun(t, dir, "add", "a.txt")
	gitRPCRun(t, dir, "commit", "-m", "init")
	return dir
}

// gitRPCWrite 写测试文件（自动建父目录）。
func gitRPCWrite(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
}

// gitRPCRead 读取测试文件内容。
func gitRPCRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(data)
}

// gitRPCWriteJSON 写入缩进 JSON 文件。
func gitRPCWriteJSON(t *testing.T, path string, value any) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	data, err := json.MarshalIndent(value, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0o644))
}

// gitRPCReadFileOps 读取 file_ops JSON 为通用映射。
func gitRPCReadFileOps(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}

// gitRPCISO 将 Unix 秒时间戳格式化为 UTC RFC3339Nano 字符串（对齐 Python isoformat）。
func gitRPCISO(timestamp float64) string {
	sec := int64(timestamp)
	nsec := int64((timestamp - float64(sec)) * 1e9)
	return time.Unix(sec, nsec).UTC().Format(time.RFC3339Nano)
}

// gitWSRequest 发送 /ws/git 请求帧并等待同 id 响应帧（收集期间事件帧）。
func gitWSRequest(
	t *testing.T, conn *websocket.Conn, id, method string, params map[string]any, timeout time.Duration,
) (*wsFrame, []projectEvent) {
	t.Helper()
	require.NotEmpty(t, id)
	if params == nil {
		params = map[string]any{}
	}
	req := map[string]any{"type": "req", "id": id, "method": method, "params": params}
	payload, err := json.Marshal(req)
	require.NoError(t, err)
	require.NoError(t, conn.SetWriteDeadline(time.Now().Add(10*time.Second)))
	require.NoError(t, conn.WriteMessage(websocket.TextMessage, payload))

	deadline := time.Now().Add(timeout)
	var events []projectEvent
	for {
		_ = conn.SetReadDeadline(deadline)
		_, raw, readErr := conn.ReadMessage()
		if readErr != nil {
			t.Fatalf("/ws/git 等待响应 %s(id=%s) 失败: %v", method, id, readErr)
		}
		var envelope map[string]any
		if err := json.Unmarshal(raw, &envelope); err != nil {
			continue
		}
		frameType, _ := envelope["type"].(string)
		if frameType == "event" {
			ev := projectEvent{}
			if json.Unmarshal(raw, &ev) == nil {
				events = append(events, ev)
			}
			continue
		}
		if envelope["id"] != id {
			continue
		}
		frame := &wsFrame{}
		_ = json.Unmarshal(raw, frame)
		if frame.Error == "" {
			if e, ok := envelope["error"].(string); ok {
				frame.Error = e
			}
		}
		return frame, events
	}
}

// gitWSWaitEvent 等待 /ws/git 推送事件帧直到匹配 match（超时终止测试）。
func gitWSWaitEvent(
	t *testing.T, conn *websocket.Conn, eventName string, timeout time.Duration, match func(projectEvent) bool,
) projectEvent {
	t.Helper()
	deadline := time.Now().Add(timeout)
	seen := make([]string, 0)
	for {
		_ = conn.SetReadDeadline(deadline)
		_, raw, readErr := conn.ReadMessage()
		if readErr != nil {
			t.Fatalf("/ws/git 等待事件 %s 失败: %v（已见事件=%v）", eventName, readErr, seen)
		}
		var envelope map[string]any
		if err := json.Unmarshal(raw, &envelope); err != nil {
			continue
		}
		if frameType, _ := envelope["type"].(string); frameType != "event" {
			continue
		}
		ev := projectEvent{}
		if json.Unmarshal(raw, &ev) != nil {
			continue
		}
		seen = append(seen, ev.Event)
		if ev.Event != eventName {
			continue
		}
		if match != nil && !match(ev) {
			continue
		}
		return ev
	}
}

// requireGitError 断言结构化错误帧（顶层 ok/code/error + payload code/detail）。
func requireGitError(t *testing.T, frame *wsFrame, code, errContains string) map[string]any {
	t.Helper()
	require.False(t, frame.OK, "应返回失败帧: %+v", frame)
	require.Equal(t, code, frame.Code, "错误码不符: %+v", frame)
	require.Contains(t, frame.Error, errContains, "错误信息不符: %+v", frame)
	if rawCode, exists := frame.Payload["code"]; exists {
		require.Equal(t, code, rawCode, "payload.code 不符: %+v", frame.Payload)
	}
	if detail, ok := frame.Payload["detail"].(map[string]any); ok {
		require.Equal(t, code, detail["code"], "detail.code 不符: %+v", detail)
		return detail
	}
	return nil
}

// gitRPCMap 断言 JSON 对象字段并返回映射。
func gitRPCMap(t *testing.T, value any, field string) map[string]any {
	t.Helper()
	m, ok := value.(map[string]any)
	require.True(t, ok, "字段 %s 应为对象, 实际=%T (%v)", field, value, value)
	return m
}

// gitRPCList 断言 JSON 数组字段并返回列表。
func gitRPCList(t *testing.T, value any, field string) []any {
	t.Helper()
	items, ok := value.([]any)
	require.True(t, ok, "字段 %s 应为数组, 实际=%T (%v)", field, value, value)
	return items
}

// gitRPCStrings 将 JSON 字符串数组转为 []string。
func gitRPCStrings(t *testing.T, value any, field string) []string {
	t.Helper()
	items := gitRPCList(t, value, field)
	out := make([]string, 0, len(items))
	for i, item := range items {
		text, ok := item.(string)
		require.True(t, ok, "字段 %s[%d] 应为字符串, 实际=%T (%v)", field, i, item, item)
		out = append(out, text)
	}
	return out
}

// gitRPCInt 接受 JSON 数值并转为 int。
func gitRPCInt(t *testing.T, value any, field string) int {
	t.Helper()
	switch n := value.(type) {
	case float64:
		require.Equal(t, float64(int(n)), n, "字段 %s 应为整数: %v", field, value)
		return int(n)
	case float32:
		return int(n)
	case int:
		return n
	case int32:
		return int(n)
	case int64:
		return int(n)
	default:
		t.Fatalf("字段 %s 不是数值: %T (%v)", field, value, value)
		return 0
	}
}

// containsString 判定字符串切片包含目标值。
func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}
