package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// ──────────────────────────── 测试辅助 ────────────────────────────

// fakeGitWatch handler 可见的 watch 句柄测试替身。
type fakeGitWatch struct {
	watchID   string
	sessionID string
}

// WatchID 返回 watch 标识。
func (w *fakeGitWatch) WatchID() string { return w.watchID }

// SessionID 返回订阅会话 id。
func (w *fakeGitWatch) SessionID() string { return w.sessionID }

// fakeGitWSConn /ws/git 连接测试替身：记录写出的帧，按序吐出待读帧。
type fakeGitWSConn struct {
	mu       sync.Mutex
	frames   []map[string]any
	incoming [][]byte
	userID   string
	key      string
}

// WriteJSON 记录一帧。
func (c *fakeGitWSConn) WriteJSON(v any) error {
	frame, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("帧必须是 map[string]any，收到 %T", v)
	}
	c.mu.Lock()
	c.frames = append(c.frames, frame)
	c.mu.Unlock()
	return nil
}

// ReadMessage 读取下一条预置原始帧；耗尽返回 io.EOF。
func (c *fakeGitWSConn) ReadMessage() (int, []byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.incoming) == 0 {
		return 0, nil, io.EOF
	}
	raw := c.incoming[0]
	c.incoming = c.incoming[1:]
	return websocket.TextMessage, raw, nil
}

// ConnectionUserID 返回连接级 user_id。
func (c *fakeGitWSConn) ConnectionUserID() string { return c.userID }

// WatchKey 返回连接身份键。
func (c *fakeGitWSConn) WatchKey() string { return c.key }

// framesSnapshot 返回已写出帧的副本。
func (c *fakeGitWSConn) framesSnapshot() []map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]map[string]any, len(c.frames))
	copy(out, c.frames)
	return out
}

// lastFrame 返回最近写出的帧。
func (c *fakeGitWSConn) lastFrame() map[string]any {
	frames := c.framesSnapshot()
	if len(frames) == 0 {
		return nil
	}
	return frames[len(frames)-1]
}

// fakeGitRegistry 调用记录。
type fakeGitAddCall struct {
	projectID       string
	sessionID       string
	scope           string
	includeLastTurn bool
	watchKey        string
	userID          string
}

type fakeGitUpdateFilesCall struct {
	watchID           string
	source            string
	expectedProjectID string
	expectedWatchKey  string
}

type fakeGitUpdateDetailCall struct {
	watchID           string
	source            string
	detailFiles       []string
	expectedProjectID string
	expectedWatchKey  string
}

type fakeGitCommitFilesCall struct {
	watchID    string
	statusDict map[string]any
	source     string
}

type fakeGitCommitDetailCall struct {
	watchID     string
	statusDict  map[string]any
	source      string
	detailFiles []string
}

type fakeGitRemoveCall struct {
	watchID          string
	scope            string
	expectedWatchKey string
}

// fakeGitWatcherRegistry gitWatcherRegistry 测试替身。
type fakeGitWatcherRegistry struct {
	mu                sync.Mutex
	next              int
	watches           map[string]*fakeGitWatch
	addCalls          []fakeGitAddCall
	updateFilesCalls  []fakeGitUpdateFilesCall
	updateDetailCalls []fakeGitUpdateDetailCall
	commitFilesCalls  []fakeGitCommitFilesCall
	commitDetailCalls []fakeGitCommitDetailCall
	removeCalls       []fakeGitRemoveCall
	dirtyProjects     []string
	cleanedKeys       []string
	cleanedProjects   []string
	addErr            error
	updateFilesErr    error
	updateDetailErr   error
	removeErr         error
	missingWatch      bool
}

// seedWatch 预置一个已注册 watch（供 files/detail 更新用）。
func (r *fakeGitWatcherRegistry) seedWatch(watchID, sessionID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.watches[watchID] = &fakeGitWatch{watchID: watchID, sessionID: sessionID}
}

// AddWatch 记录调用并执行 onInitial 回调。
func (r *fakeGitWatcherRegistry) AddWatch(
	ws gitWatchConn,
	projectID, sessionID, scope string,
	includeLastTurn bool,
	onInitial func(watch gitWatchHandle) (map[string]any, error),
) error {
	r.mu.Lock()
	r.addCalls = append(r.addCalls, fakeGitAddCall{
		projectID:       projectID,
		sessionID:       sessionID,
		scope:           scope,
		includeLastTurn: includeLastTurn,
		watchKey:        ws.WatchKey(),
		userID:          ws.ConnectionUserID(),
	})
	addErr := r.addErr
	if addErr != nil {
		r.mu.Unlock()
		return addErr
	}
	r.next++
	watch := &fakeGitWatch{
		watchID:   fmt.Sprintf("fake-watch-%d", r.next),
		sessionID: sessionID,
	}
	r.watches[watch.watchID] = watch
	r.mu.Unlock()
	if onInitial != nil {
		if _, err := onInitial(watch); err != nil {
			return err
		}
	}
	return nil
}

// UpdateFilesWithRestore 记录调用并执行 onSnapshot 回调。
func (r *fakeGitWatcherRegistry) UpdateFilesWithRestore(
	watchID, source string,
	expectedWS gitWatchConn,
	expectedProjectID string,
	onSnapshot func(watch gitWatchHandle) error,
) (gitWatchHandle, error) {
	r.mu.Lock()
	call := fakeGitUpdateFilesCall{
		watchID:           watchID,
		source:            source,
		expectedProjectID: expectedProjectID,
	}
	if expectedWS != nil {
		call.expectedWatchKey = expectedWS.WatchKey()
	}
	r.updateFilesCalls = append(r.updateFilesCalls, call)
	updateErr := r.updateFilesErr
	watch := r.watches[watchID]
	missing := r.missingWatch
	r.mu.Unlock()
	if updateErr != nil {
		return nil, updateErr
	}
	if missing || watch == nil {
		return nil, nil
	}
	if onSnapshot != nil {
		if err := onSnapshot(watch); err != nil {
			return nil, err
		}
	}
	return watch, nil
}

// UpdateDetailWithRestore 记录调用并执行 onSnapshot 回调。
func (r *fakeGitWatcherRegistry) UpdateDetailWithRestore(
	watchID, source string,
	detailFiles []string,
	expectedWS gitWatchConn,
	expectedProjectID string,
	onSnapshot func(watch gitWatchHandle) error,
) (gitWatchHandle, error) {
	r.mu.Lock()
	call := fakeGitUpdateDetailCall{
		watchID:           watchID,
		source:            source,
		detailFiles:       append([]string(nil), detailFiles...),
		expectedProjectID: expectedProjectID,
	}
	if expectedWS != nil {
		call.expectedWatchKey = expectedWS.WatchKey()
	}
	r.updateDetailCalls = append(r.updateDetailCalls, call)
	updateErr := r.updateDetailErr
	watch := r.watches[watchID]
	missing := r.missingWatch
	r.mu.Unlock()
	if updateErr != nil {
		return nil, updateErr
	}
	if missing || watch == nil {
		return nil, nil
	}
	if onSnapshot != nil {
		if err := onSnapshot(watch); err != nil {
			return nil, err
		}
	}
	return watch, nil
}

// CommitInitialFiles 记录 files 快照提交。
func (r *fakeGitWatcherRegistry) CommitInitialFiles(watchID string, statusDict map[string]any, source string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.commitFilesCalls = append(r.commitFilesCalls, fakeGitCommitFilesCall{
		watchID: watchID, statusDict: statusDict, source: source,
	})
}

// CommitInitialDetail 记录 detail 快照提交。
func (r *fakeGitWatcherRegistry) CommitInitialDetail(
	watchID string, statusDict map[string]any, source string, detailFiles []string,
) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.commitDetailCalls = append(r.commitDetailCalls, fakeGitCommitDetailCall{
		watchID: watchID, statusDict: statusDict, source: source,
		detailFiles: append([]string(nil), detailFiles...),
	})
}

// RemoveWatch 记录移除调用。
func (r *fakeGitWatcherRegistry) RemoveWatch(watchID, scope string, expectedWS gitWatchConn) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	call := fakeGitRemoveCall{watchID: watchID, scope: scope}
	if expectedWS != nil {
		call.expectedWatchKey = expectedWS.WatchKey()
	}
	r.removeCalls = append(r.removeCalls, call)
	return r.removeErr
}

// MarkDirty 记录脏标记调用。
func (r *fakeGitWatcherRegistry) MarkDirty(projectID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dirtyProjects = append(r.dirtyProjects, projectID)
}

// CleanupWS 记录连接清理调用。
func (r *fakeGitWatcherRegistry) CleanupWS(ws gitWatchConn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ws != nil {
		r.cleanedKeys = append(r.cleanedKeys, ws.WatchKey())
	}
}

// CleanupProject 记录项目清理调用（Python GitDiffWatcherRegistry.cleanup_project）。
func (r *fakeGitWatcherRegistry) CleanupProject(projectID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cleanedProjects = append(r.cleanedProjects, projectID)
}

// lastAdd 返回最近一次 AddWatch 记录。
func (r *fakeGitWatcherRegistry) lastAdd() fakeGitAddCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.addCalls) == 0 {
		return fakeGitAddCall{}
	}
	return r.addCalls[len(r.addCalls)-1]
}

// lastUpdateFiles 返回最近一次 UpdateFilesWithRestore 记录。
func (r *fakeGitWatcherRegistry) lastUpdateFiles() fakeGitUpdateFilesCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.updateFilesCalls) == 0 {
		return fakeGitUpdateFilesCall{}
	}
	return r.updateFilesCalls[len(r.updateFilesCalls)-1]
}

// lastUpdateDetail 返回最近一次 UpdateDetailWithRestore 记录。
func (r *fakeGitWatcherRegistry) lastUpdateDetail() fakeGitUpdateDetailCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.updateDetailCalls) == 0 {
		return fakeGitUpdateDetailCall{}
	}
	return r.updateDetailCalls[len(r.updateDetailCalls)-1]
}

// lastCommitFiles 返回最近一次 CommitInitialFiles 记录。
func (r *fakeGitWatcherRegistry) lastCommitFiles() fakeGitCommitFilesCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.commitFilesCalls) == 0 {
		return fakeGitCommitFilesCall{}
	}
	return r.commitFilesCalls[len(r.commitFilesCalls)-1]
}

// lastCommitDetail 返回最近一次 CommitInitialDetail 记录。
func (r *fakeGitWatcherRegistry) lastCommitDetail() fakeGitCommitDetailCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.commitDetailCalls) == 0 {
		return fakeGitCommitDetailCall{}
	}
	return r.commitDetailCalls[len(r.commitDetailCalls)-1]
}

// lastRemove 返回最近一次 RemoveWatch 记录。
func (r *fakeGitWatcherRegistry) lastRemove() fakeGitRemoveCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.removeCalls) == 0 {
		return fakeGitRemoveCall{}
	}
	return r.removeCalls[len(r.removeCalls)-1]
}

// dirtySnapshot 返回脏标记记录副本。
func (r *fakeGitWatcherRegistry) dirtySnapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.dirtyProjects...)
}

// cleanedSnapshot 返回连接清理记录副本。
func (r *fakeGitWatcherRegistry) cleanedSnapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.cleanedKeys...)
}

// cleanedProjectsSnapshot 返回项目清理记录副本。
func (r *fakeGitWatcherRegistry) cleanedProjectsSnapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.cleanedProjects...)
}

// newGitHandlerEnv 装配含 Agent 桩与假 registry 的 handler 环境。
func newGitHandlerEnv(t *testing.T) (*WebChannel, *fakeGitWatcherRegistry, *lifecycleStubServer) {
	t.Helper()
	stub, ac := newLifecycleStubServer(t)
	wc := NewWebChannel(WebChannelConfig{Enabled: true}, nil, nil)
	wc.SetAgentClient(ac)
	reg := &fakeGitWatcherRegistry{watches: map[string]*fakeGitWatch{}}
	wc.SetGitWatcherRegistry(reg)
	return wc, reg, stub
}

// sendRawFrame 向 handler 投递一条裸消息并返回最后写出的帧。
func sendRawFrame(t *testing.T, h *GitDiffWebSocketHandler, conn *fakeGitWSConn, raw string) map[string]any {
	t.Helper()
	before := len(conn.framesSnapshot())
	h.handleMessage(conn, []byte(raw))
	frames := conn.framesSnapshot()
	require.Greater(t, len(frames), before, "handler 未写出任何帧")
	return frames[len(frames)-1]
}

// reqFrame 构造 req 帧 JSON 文本。
func reqFrame(t *testing.T, id, method string, params map[string]any) string {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"type": "req", "id": id, "method": method, "params": params,
	})
	require.NoError(t, err)
	return string(data)
}

// gitStatusFixture 构造一份完整的 diff status 响应载荷（覆盖 summary/files/detail 所需字段）。
func gitStatusFixture() map[string]any {
	return map[string]any{
		"project_id": "proj-1",
		"session_id": "sess-1",
		"repo": map[string]any{
			"is_git":                    true,
			"repo_root":                 "/repo",
			"branch":                    "main",
			"head":                      "abc123",
			"transient":                 false,
			"repo_is_parent_of_project": true,
		},
		"current": map[string]any{
			"kind":     "working_tree",
			"is_dirty": true,
			"stats": map[string]any{
				"files": 1, "lines_added": 3, "lines_removed": 1,
			},
			"files": map[string]any{
				"/repo/a.txt": map[string]any{
					"file_path":     "/repo/a.txt",
					"status":        "modified",
					"change_type":   "modified",
					"lines_added":   3,
					"lines_removed": 1,
					"is_binary":     false,
					"is_new_file":   false,
					"hunks": []any{
						map[string]any{"old_start": 1, "new_start": 1},
					},
				},
			},
			"files_truncated": false,
			"files_limit":     200,
		},
		"last_turn": map[string]any{
			"kind":                 "conversation_turn",
			"change_set_id":        "cs-1",
			"turn_index":           2,
			"request_id":           "req-1",
			"assistant_message_id": "asst-1",
			"user_message_id":      "user-1",
			"status":               "completed",
			"stats": map[string]any{
				"files": 1, "lines_added": 3, "lines_removed": 1,
			},
			"files": map[string]any{
				"/repo/b.txt": map[string]any{
					"file_path":   "/repo/b.txt",
					"status":      "added",
					"lines_added": 3,
					"hunks": []any{
						map[string]any{"old_start": 0, "new_start": 0},
					},
				},
			},
		},
	}
}

// ──────────────────────────── git_diff_status.go helper ────────────────────────────

// TestGitDiffStatusHelpers_条目转换 验证 fileEntryToDictNoHunks / fileMapToDictNoHunks 对齐 Python。
func TestGitDiffStatusHelpers_条目转换(t *testing.T) {
	// 缺省字段全部回填
	out := fileEntryToDictNoHunks(map[string]any{})
	assert.Equal(t, "", out["file_path"])
	assert.Equal(t, "modified", out["status"])
	assert.Equal(t, "modified", out["change_type"])
	assert.Equal(t, 0, out["lines_added"])
	assert.Equal(t, 0, out["lines_removed"])
	assert.Equal(t, false, out["is_binary"])
	assert.Equal(t, false, out["is_new_file"])
	assert.Equal(t, false, out["is_deleted_file"])
	assert.Equal(t, false, out["is_untracked"])
	assert.Equal(t, false, out["is_large_file"])
	assert.Equal(t, false, out["is_truncated"])
	assert.Equal(t, []any{}, out["hunks"])

	// change_type 缺失时回退 status；hunks 固定空数组
	out = fileEntryToDictNoHunks(map[string]any{
		"file_path":       "/repo/a.txt",
		"status":          "deleted",
		"lines_added":     2,
		"lines_removed":   5,
		"is_binary":       true,
		"is_new_file":     true,
		"is_deleted_file": true,
		"is_untracked":    true,
		"is_large_file":   true,
		"is_truncated":    true,
		"hunks":           []any{map[string]any{"old_start": 1}},
	})
	assert.Equal(t, "deleted", out["change_type"])
	assert.Equal(t, []any{}, out["hunks"], "hunks 必须固定为空数组")
	assert.Equal(t, "/repo/a.txt", out["file_path"])
	assert.Equal(t, true, out["is_binary"])
	assert.Equal(t, true, out["is_truncated"])

	// change_type 显式值优先
	out = fileEntryToDictNoHunks(map[string]any{"status": "added", "change_type": "renamed"})
	assert.Equal(t, "added", out["status"])
	assert.Equal(t, "renamed", out["change_type"])
	// 键存在但值为 nil 时不回退默认（Python dict.get 语义）
	out = fileEntryToDictNoHunks(map[string]any{"change_type": nil, "lines_added": nil})
	assert.Nil(t, out["change_type"])
	assert.Nil(t, out["lines_added"])

	// 批量转换：空/nil 返回空 map；非 dict 条目过滤
	assert.Empty(t, fileMapToDictNoHunks(nil))
	assert.Empty(t, fileMapToDictNoHunks(map[string]any{}))
	files := map[string]any{
		"/repo/a.txt": map[string]any{"file_path": "/repo/a.txt", "status": "modified"},
		"/repo/bad":   "not-a-map",
		"/repo/nil":   nil,
	}
	converted := fileMapToDictNoHunks(files)
	require.Len(t, converted, 1)
	entry, ok := converted["/repo/a.txt"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "modified", entry["status"])
	assert.Equal(t, []any{}, entry["hunks"])
}

// TestGitDiffStatusHelpers_提取与Summary条目 验证 extractFilesFromStatus / buildSummaryEntry / buildTurnSummaryEntry。
func TestGitDiffStatusHelpers_提取与Summary条目(t *testing.T) {
	status := map[string]any{
		"current": map[string]any{
			"files": map[string]any{"/repo/a.txt": map[string]any{"status": "modified"}},
		},
		"last_turn": map[string]any{
			"files": map[string]any{"/repo/b.txt": map[string]any{"status": "added"}},
		},
	}
	currentFiles := extractFilesFromStatus(status, "current")
	require.NotNil(t, currentFiles)
	_, hasCurrent := currentFiles["/repo/a.txt"]
	assert.True(t, hasCurrent)
	lastTurnFiles := extractFilesFromStatus(status, "last_turn")
	require.NotNil(t, lastTurnFiles)
	_, hasLastTurn := lastTurnFiles["/repo/b.txt"]
	assert.True(t, hasLastTurn)
	assert.Nil(t, extractFilesFromStatus(status, "other"))

	// None/空 dict/缺 files 键 → nil；files 为空 dict → 非 nil 空 map
	assert.Nil(t, extractFilesFromStatus(map[string]any{"current": nil}, "current"))
	assert.Nil(t, extractFilesFromStatus(map[string]any{"current": map[string]any{}}, "current"))
	assert.Nil(t, extractFilesFromStatus(map[string]any{"current": map[string]any{"kind": "x"}}, "current"))
	assert.Nil(t, extractFilesFromStatus(map[string]any{"current": map[string]any{"files": nil}}, "current"))
	emptyFiles := extractFilesFromStatus(map[string]any{"current": map[string]any{"files": map[string]any{}}}, "current")
	assert.NotNil(t, emptyFiles)
	assert.Empty(t, emptyFiles)

	// buildSummaryEntry
	assert.Nil(t, buildSummaryEntry(nil))
	assert.Nil(t, buildSummaryEntry(map[string]any{}))
	summary := buildSummaryEntry(map[string]any{
		"kind":            "working_tree",
		"is_dirty":        true,
		"stats":           map[string]any{"files": 2},
		"files":           map[string]any{"/repo/a.txt": map[string]any{}},
		"files_truncated": 1,
		"files_limit":     "12",
	})
	require.NotNil(t, summary)
	assert.Equal(t, "working_tree", summary["kind"])
	assert.Equal(t, true, summary["is_dirty"])
	assert.Equal(t, map[string]any{"files": 2}, summary["stats"])
	assert.Equal(t, map[string]any{}, summary["files"], "summary 条目 files 固定为空 map")
	assert.Equal(t, true, summary["files_truncated"])
	assert.Equal(t, 12, summary["files_limit"])
	defaults := buildSummaryEntry(map[string]any{"kind": "working_tree"})
	require.NotNil(t, defaults)
	assert.Equal(t, false, defaults["is_dirty"])
	assert.Equal(t, map[string]any{}, defaults["stats"])
	assert.Equal(t, map[string]any{}, defaults["files"])
	assert.Equal(t, false, defaults["files_truncated"])
	assert.Equal(t, 0, defaults["files_limit"])
	// files_limit nil / float64 截断
	assert.Equal(t, 0, buildSummaryEntry(map[string]any{"files_limit": nil})["files_limit"])
	assert.Equal(t, 5, buildSummaryEntry(map[string]any{"files_limit": float64(5)})["files_limit"])
	assert.Equal(t, 0, buildSummaryEntry(map[string]any{"files_limit": "bad"})["files_limit"])

	// buildTurnSummaryEntry
	assert.Nil(t, buildTurnSummaryEntry(nil))
	assert.Nil(t, buildTurnSummaryEntry(map[string]any{}))
	turn := buildTurnSummaryEntry(map[string]any{
		"kind":                 "conversation_turn",
		"change_set_id":        "cs-1",
		"turn_index":           2,
		"request_id":           "req-1",
		"assistant_message_id": "asst-1",
		"user_message_id":      "user-1",
		"status":               "completed",
		"stats":                map[string]any{"files": 1},
		"files":                map[string]any{"/repo/b.txt": map[string]any{}},
	})
	require.NotNil(t, turn)
	assert.Equal(t, "conversation_turn", turn["kind"])
	assert.Equal(t, "cs-1", turn["change_set_id"])
	assert.Equal(t, 2, turn["turn_index"])
	assert.Equal(t, "req-1", turn["request_id"])
	assert.Equal(t, "asst-1", turn["assistant_message_id"])
	assert.Equal(t, "user-1", turn["user_message_id"])
	assert.Equal(t, "completed", turn["status"])
	assert.Equal(t, map[string]any{"files": 1}, turn["stats"])
	assert.Equal(t, map[string]any{}, turn["files"])
	defaultsTurn := buildTurnSummaryEntry(map[string]any{"change_set_id": "cs"})
	require.NotNil(t, defaultsTurn)
	assert.Equal(t, "conversation_turn", defaultsTurn["kind"])
	assert.Equal(t, 0, defaultsTurn["turn_index"])
	assert.Equal(t, "", defaultsTurn["request_id"])
	assert.Equal(t, "completed", defaultsTurn["status"])
	assert.Equal(t, map[string]any{}, defaultsTurn["stats"])
}

// TestGitBoolAndParamHelpers 验证 parseGitBoolParam / gitFilesParamList / 字符串辅助。
func TestGitBoolAndParamHelpers(t *testing.T) {
	cases := []struct {
		name  string
		value any
		want  bool
	}{
		{"缺失用默认", nil, true},
		{"bool true", true, true},
		{"bool false", false, false},
		{"字符串 true", "true", true},
		{"字符串 TRUE 带空格", " TRUE ", true},
		{"字符串 1", "1", true},
		{"字符串 yes", "yes", true},
		{"字符串 false", "false", false},
		{"字符串 0", "0", false},
		{"字符串 no", "NO", false},
		{"无法识别用默认", "maybe", true},
		{"数字 1", 1, true},
		{"数字 0", 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			params := map[string]any{}
			if tc.value != nil {
				params["flag"] = tc.value
			}
			assert.Equal(t, tc.want, parseGitBoolParam(params, "flag", true))
		})
	}
	// 默认 false 时缺失也返回 false
	assert.False(t, parseGitBoolParam(map[string]any{}, "flag", false))
	// nil 值等价缺失（Python raw is None → default）
	assert.False(t, parseGitBoolParam(map[string]any{"flag": nil}, "flag", false))

	list, ok := gitFilesParamList([]any{"a", "b"})
	assert.True(t, ok)
	assert.Equal(t, []any{"a", "b"}, list)
	list, ok = gitFilesParamList([]string{"x"})
	assert.True(t, ok)
	assert.Equal(t, []any{"x"}, list)
	_, ok = gitFilesParamList("not-list")
	assert.False(t, ok)
	_, ok = gitFilesParamList(nil)
	assert.False(t, ok)

	assert.Equal(t, "", gitStrOrEmpty(nil))
	assert.Equal(t, "", gitStrOrEmpty(""))
	assert.Equal(t, "", gitStrOrEmpty(false))
	assert.Equal(t, "", gitStrOrEmpty(0))
	assert.Equal(t, "x", gitStrOrEmpty("x"))
	assert.Equal(t, "True", gitStr(true))
	assert.Equal(t, "False", gitStr(false))
	assert.Equal(t, "12", gitStr(12))
	assert.Equal(t, "1.5", gitStr(1.5))
	assert.Equal(t, "None", gitStr(nil))
}

// ──────────────────────────── 消息帧校验与分发 ────────────────────────────

// TestGitWSHandler_消息帧校验 验证非法帧与未知方法均回 BAD_REQUEST 且文案对齐 Python。
func TestGitWSHandler_消息帧校验(t *testing.T) {
	wc, reg, _ := newGitHandlerEnv(t)
	h := NewGitDiffWebSocketHandler(wc, reg)
	conn := &fakeGitWSConn{userID: "u1", key: "k1"}

	// 非法 JSON
	frame := sendRawFrame(t, h, conn, "{not-json")
	assert.Equal(t, "res", frame["type"])
	assert.Equal(t, "", frame["id"])
	assert.Equal(t, false, frame["ok"])
	assert.Equal(t, "invalid json", frame["error"])
	assert.Equal(t, "BAD_REQUEST", frame["code"])
	assert.Equal(t, map[string]any{}, frame["payload"])

	// 非 dict JSON
	frame = sendRawFrame(t, h, conn, `[1,2]`)
	assert.Equal(t, "", frame["id"])
	assert.Equal(t, "invalid request", frame["error"])
	assert.Equal(t, "BAD_REQUEST", frame["code"])

	// type 非 req（id 为字符串时回包保留 id）
	frame = sendRawFrame(t, h, conn, `{"type":"res","id":"r-type","method":"project.git.diff_watch"}`)
	assert.Equal(t, "r-type", frame["id"])
	assert.Equal(t, "invalid request", frame["error"])
	assert.Equal(t, "BAD_REQUEST", frame["code"])

	// id 非字符串 → 回包 id 为空串
	frame = sendRawFrame(t, h, conn, `{"type":"req","id":123,"method":"project.git.diff_watch"}`)
	assert.Equal(t, "", frame["id"])
	assert.Equal(t, "invalid request", frame["error"])
	assert.Equal(t, "BAD_REQUEST", frame["code"])

	// method 非字符串 → 回包保留 id
	frame = sendRawFrame(t, h, conn, `{"type":"req","id":"r-method","method":7}`)
	assert.Equal(t, "r-method", frame["id"])
	assert.Equal(t, "invalid request", frame["error"])
	assert.Equal(t, "BAD_REQUEST", frame["code"])

	// 未知方法
	frame = sendRawFrame(t, h, conn, `{"type":"req","id":"r-unknown","method":"foo.bar"}`)
	assert.Equal(t, "r-unknown", frame["id"])
	assert.Equal(t, false, frame["ok"])
	assert.Equal(t, "unknown method: foo.bar", frame["error"])
	assert.Equal(t, "BAD_REQUEST", frame["code"])

	// params 非 dict 时等价空 map：diff_watch 继续执行（缺省 scope=summary）
	_, _, stub := newGitHandlerEnv(t)
	stub.setPayload("project.git.diff_status", gitStatusFixture())
	frame = sendRawFrame(t, h, conn, `{"type":"req","id":"r-params","method":"project.git.diff_watch","params":"not-a-dict"}`)
	require.Equal(t, true, frame["ok"], "frame=%v", frame)
}

// TestGitWSHandler_HandleConnection循环 验证消息循环按序处理多帧并在读到 EOF 后退出。
func TestGitWSHandler_HandleConnection循环(t *testing.T) {
	wc, reg, _ := newGitHandlerEnv(t)
	h := NewGitDiffWebSocketHandler(wc, reg)
	conn := &fakeGitWSConn{
		userID: "u1",
		key:    "k-loop",
		incoming: [][]byte{
			[]byte(`{"type":"req","id":"a","method":"unknown.one"}`),
			[]byte(`{bad`),
		},
	}
	h.HandleConnection(conn, map[string]string{"user_id": "u1"})
	frames := conn.framesSnapshot()
	require.Len(t, frames, 2)
	assert.Equal(t, "a", frames[0]["id"])
	assert.Equal(t, "unknown method: unknown.one", frames[0]["error"])
	assert.Equal(t, "invalid json", frames[1]["error"])
}

// ──────────────────────────── diff_watch 首次快照 ────────────────────────────

// TestGitWSHandler_DiffWatch首次快照与参数传播 验证 summary 快照结构、include_last_turn 与 session 传播。
func TestGitWSHandler_DiffWatch首次快照与参数传播(t *testing.T) {
	wc, reg, stub := newGitHandlerEnv(t)
	stub.setPayload("project.git.diff_status", gitStatusFixture())
	h := NewGitDiffWebSocketHandler(wc, reg)
	conn := &fakeGitWSConn{userID: "u1", key: "conn-1"}

	// 默认 include_last_turn=true：传 session_id、返回 last_turn
	frame := sendRawFrame(t, h, conn, reqFrame(t, "w-1", "project.git.diff_watch", map[string]any{
		"project_id": " proj-1 ",
		"session_id": " sess-1 ",
	}))
	require.Equal(t, true, frame["ok"])
	assert.Equal(t, "w-1", frame["id"])
	payload, _ := frame["payload"].(map[string]any)
	require.NotNil(t, payload)
	assert.Equal(t, "fake-watch-1", payload["watch_id"])
	assert.Equal(t, "summary", payload["scope"])
	snapshot, _ := payload["snapshot"].(map[string]any)
	require.NotNil(t, snapshot)
	assert.Equal(t, "proj-1", snapshot["project_id"])
	assert.Equal(t, "sess-1", snapshot["session_id"])
	assert.Regexp(t, `^gitdiff:\d+:init$`, snapshot["revision"])

	repo, _ := snapshot["repo"].(map[string]any)
	require.NotNil(t, repo)
	assert.Equal(t, true, repo["is_git"])
	assert.Equal(t, "/repo", repo["repo_root"])
	assert.Equal(t, "main", repo["branch"])
	assert.Equal(t, "abc123", repo["head"])
	assert.Equal(t, false, repo["transient"])
	assert.Equal(t, true, repo["repo_is_parent_of_project"])

	current, _ := snapshot["current"].(map[string]any)
	require.NotNil(t, current)
	assert.Equal(t, "working_tree", current["kind"])
	assert.Equal(t, true, current["is_dirty"])
	assert.Equal(t, map[string]any{
		"files": float64(1), "lines_added": float64(3), "lines_removed": float64(1),
	}, current["stats"])
	assert.Equal(t, map[string]any{}, current["files"], "current 条目 files 固定为空")
	assert.Equal(t, false, current["files_truncated"])
	assert.Equal(t, 200, current["files_limit"])

	lastTurn, _ := snapshot["last_turn"].(map[string]any)
	require.NotNil(t, lastTurn)
	assert.Equal(t, "conversation_turn", lastTurn["kind"])
	assert.Equal(t, "cs-1", lastTurn["change_set_id"])
	assert.EqualValues(t, 2, lastTurn["turn_index"])
	assert.Equal(t, "req-1", lastTurn["request_id"])
	assert.Equal(t, "asst-1", lastTurn["assistant_message_id"])
	assert.Equal(t, "user-1", lastTurn["user_message_id"])
	assert.Equal(t, "completed", lastTurn["status"])
	assert.Equal(t, map[string]any{}, lastTurn["files"], "last_turn 条目 files 固定为空")

	add := reg.lastAdd()
	assert.Equal(t, "proj-1", add.projectID)
	assert.Equal(t, "sess-1", add.sessionID)
	assert.Equal(t, "summary", add.scope)
	assert.True(t, add.includeLastTurn)
	assert.Equal(t, "conn-1", add.watchKey)
	assert.Equal(t, "u1", add.userID)
	params := stub.lastRequestParams("project.git.diff_status")
	require.NotNil(t, params)
	assert.Equal(t, "proj-1", params["project_id"])
	assert.Equal(t, "sess-1", params["session_id"])
	assert.Equal(t, false, params["include_files"])
	assert.Equal(t, false, params["include_hunks"])

	// include_last_turn=false：不传 session_id、last_turn 为 null
	stub.setPayload("project.git.diff_status", gitStatusFixture())
	frame = sendRawFrame(t, h, conn, reqFrame(t, "w-2", "project.git.diff_watch", map[string]any{
		"project_id":        "proj-1",
		"session_id":        "sess-1",
		"include_last_turn": false,
	}))
	require.Equal(t, true, frame["ok"])
	payload, _ = frame["payload"].(map[string]any)
	snapshot, _ = payload["snapshot"].(map[string]any)
	assert.Nil(t, snapshot["last_turn"], "include_last_turn=false 时 last_turn 必须为 null")
	assert.NotNil(t, snapshot["current"])
	add = reg.lastAdd()
	assert.False(t, add.includeLastTurn)
	params = stub.lastRequestParams("project.git.diff_status")
	assert.NotContains(t, params, "session_id", "include_last_turn=false 时不得传 session_id")

	// 字符串形式 include_last_turn="no" 解析为 false
	frame = sendRawFrame(t, h, conn, reqFrame(t, "w-3", "project.git.diff_watch", map[string]any{
		"project_id":        "proj-1",
		"include_last_turn": "no",
	}))
	require.Equal(t, true, frame["ok"])
	assert.False(t, reg.lastAdd().includeLastTurn)

	// scope 校验（trim 后判断）
	frame = sendRawFrame(t, h, conn, reqFrame(t, "w-4", "project.git.diff_watch", map[string]any{
		"project_id": "proj-1", "scope": " files ",
	}))
	assert.Equal(t, false, frame["ok"])
	assert.Equal(t, "invalid scope: files, only 'summary' is supported", frame["error"])
	assert.Equal(t, "BAD_REQUEST", frame["code"])
}

// TestGitWSHandler_DiffWatch错误映射 验证首次快照失败的结构化错误与兜底分支。
func TestGitWSHandler_DiffWatch错误映射(t *testing.T) {
	wc, reg, stub := newGitHandlerEnv(t)
	h := NewGitDiffWebSocketHandler(wc, reg)
	conn := &fakeGitWSConn{userID: "u1", key: "conn-err"}

	// 结构化错误：保留 code/detail
	stub.setFailure("project.git.diff_status", map[string]any{
		"error": "not a git repository", "code": "NOT_GIT_REPOSITORY",
	})
	frame := sendRawFrame(t, h, conn, reqFrame(t, "e-1", "project.git.diff_watch", map[string]any{
		"project_id": "proj-1",
	}))
	assert.Equal(t, false, frame["ok"])
	assert.Equal(t, "not a git repository", frame["error"])
	assert.Equal(t, "NOT_GIT_REPOSITORY", frame["code"])
	payload, _ := frame["payload"].(map[string]any)
	detail, _ := payload["detail"].(map[string]any)
	require.NotNil(t, detail)
	assert.Equal(t, "NOT_GIT_REPOSITORY", detail["code"])
	assert.Equal(t, "not a git repository", detail["message"])
	assert.Equal(t, "", detail["command"])
	assert.Nil(t, detail["exit_code"])
	assert.Equal(t, "", detail["stdout"])
	assert.Equal(t, "", detail["stderr"])
	assert.Equal(t, "", detail["hint"])
	assert.Equal(t, false, detail["retryable"])
	assert.Nil(t, detail["repo"])

	// 失败无 code：fetch_agent_unary 默认补 BAD_REQUEST → 仍走结构化 detail
	stub.setFailure("project.git.diff_status", map[string]any{"error": "boom"})
	frame = sendRawFrame(t, h, conn, reqFrame(t, "e-2", "project.git.diff_watch", map[string]any{
		"project_id": "proj-1",
	}))
	assert.Equal(t, false, frame["ok"])
	assert.Equal(t, "boom", frame["error"])
	assert.Equal(t, "BAD_REQUEST", frame["code"])
	payload, _ = frame["payload"].(map[string]any)
	detail, _ = payload["detail"].(map[string]any)
	require.NotNil(t, detail)
	assert.Equal(t, "BAD_REQUEST", detail["code"])
	assert.Equal(t, "boom", detail["message"])

	// 失败无 error → 缺省 "<method> failed" + code 保留
	stub.setFailure("project.git.diff_status", map[string]any{"code": "PROJECT_NOT_FOUND"})
	frame = sendRawFrame(t, h, conn, reqFrame(t, "e-3", "project.git.diff_watch", map[string]any{
		"project_id": "proj-1",
	}))
	assert.Equal(t, false, frame["ok"])
	assert.Equal(t, "project.git.diff_status failed", frame["error"])
	assert.Equal(t, "PROJECT_NOT_FOUND", frame["code"])

	// registry 自身返回普通错误 → INTERNAL_ERROR 兜底
	reg.addErr = errors.New("registry failed")
	frame = sendRawFrame(t, h, conn, reqFrame(t, "e-4", "project.git.diff_watch", map[string]any{
		"project_id": "proj-1",
	}))
	assert.Equal(t, false, frame["ok"])
	assert.Equal(t, "handler error: registry failed", frame["error"])
	assert.Equal(t, "INTERNAL_ERROR", frame["code"])
	reg.addErr = nil

	// AgentServer 不可用（channel 无 agentClient）→ SERVICE_UNAVAILABLE
	wcNoAgent := NewWebChannel(WebChannelConfig{Enabled: true}, nil, nil)
	regNoAgent := &fakeGitWatcherRegistry{watches: map[string]*fakeGitWatch{}}
	wcNoAgent.SetGitWatcherRegistry(regNoAgent)
	hNoAgent := NewGitDiffWebSocketHandler(wcNoAgent, regNoAgent)
	frame = sendRawFrame(t, hNoAgent, conn, reqFrame(t, "e-5", "project.git.diff_watch", map[string]any{
		"project_id": "proj-1",
	}))
	assert.Equal(t, false, frame["ok"])
	assert.Equal(t, "AgentServer is unavailable", frame["error"])
	assert.Equal(t, "SERVICE_UNAVAILABLE", frame["code"])
}

// ──────────────────────────── files / detail 快照 ────────────────────────────

// TestGitWSHandler_FilesWatch快照与提交 验证 files 快照去 hunk、source 校验与 session 传播。
func TestGitWSHandler_FilesWatch快照与提交(t *testing.T) {
	wc, reg, stub := newGitHandlerEnv(t)
	stub.setPayload("project.git.diff_status", gitStatusFixture())
	h := NewGitDiffWebSocketHandler(wc, reg)
	conn := &fakeGitWSConn{userID: "u1", key: "conn-files"}
	reg.seedWatch("watch-1", "sess-watch")

	// source=current：不传 session_id；files 来自 current 且剥离 hunk
	frame := sendRawFrame(t, h, conn, reqFrame(t, "f-1", "project.git.diff_files_watch", map[string]any{
		"project_id": "proj-1",
		"watch_id":   "watch-1",
		"source":     "current",
		"session_id": "sess-override",
	}))
	require.Equal(t, true, frame["ok"])
	payload, _ := frame["payload"].(map[string]any)
	require.NotNil(t, payload)
	assert.Equal(t, "watch-1", payload["watch_id"])
	assert.Equal(t, map[string]any{"source": "current"}, payload["files_scope"])
	assert.Regexp(t, `^gitdiff:\d+:init$`, payload["revision"])
	files, _ := payload["files"].(map[string]any)
	require.Len(t, files, 1)
	entry, _ := files["/repo/a.txt"].(map[string]any)
	require.NotNil(t, entry)
	assert.Equal(t, "/repo/a.txt", entry["file_path"])
	assert.Equal(t, "modified", entry["status"])
	assert.Equal(t, "modified", entry["change_type"])
	assert.Equal(t, []any{}, entry["hunks"], "files 快照不得带 hunk")
	assert.Equal(t, false, entry["is_binary"])

	params := stub.lastRequestParams("project.git.diff_status")
	assert.NotContains(t, params, "session_id", "source=current 不得传 session_id")
	assert.Equal(t, true, params["include_files"])
	assert.Equal(t, false, params["include_hunks"])
	update := reg.lastUpdateFiles()
	assert.Equal(t, "watch-1", update.watchID)
	assert.Equal(t, "current", update.source)
	assert.Equal(t, "proj-1", update.expectedProjectID)
	assert.Equal(t, "conn-files", update.expectedWatchKey)
	commit := reg.lastCommitFiles()
	assert.Equal(t, "watch-1", commit.watchID)
	assert.Equal(t, "current", commit.source)
	assert.Equal(t, "proj-1", commit.statusDict["project_id"])

	// source=last_turn：显式 session_id 覆盖
	frame = sendRawFrame(t, h, conn, reqFrame(t, "f-2", "project.git.diff_files_watch", map[string]any{
		"project_id": "proj-1",
		"watch_id":   "watch-1",
		"source":     "last_turn",
		"session_id": "sess-override",
	}))
	require.Equal(t, true, frame["ok"])
	payload, _ = frame["payload"].(map[string]any)
	files, _ = payload["files"].(map[string]any)
	require.Len(t, files, 1)
	entry, _ = files["/repo/b.txt"].(map[string]any)
	require.NotNil(t, entry)
	assert.Equal(t, "added", entry["status"])
	assert.Equal(t, []any{}, entry["hunks"])
	params = stub.lastRequestParams("project.git.diff_status")
	assert.Equal(t, "sess-override", params["session_id"])
	assert.Equal(t, "last_turn", reg.lastCommitFiles().source)

	// source=last_turn 且 params 无 session_id → 回退 watch.session_id
	frame = sendRawFrame(t, h, conn, reqFrame(t, "f-3", "project.git.diff_files_watch", map[string]any{
		"project_id": "proj-1",
		"watch_id":   "watch-1",
		"source":     "last_turn",
	}))
	require.Equal(t, true, frame["ok"])
	params = stub.lastRequestParams("project.git.diff_status")
	assert.Equal(t, "sess-watch", params["session_id"])

	// 校验：watch_id 缺失
	frame = sendRawFrame(t, h, conn, reqFrame(t, "f-4", "project.git.diff_files_watch", map[string]any{
		"project_id": "proj-1", "source": "current",
	}))
	assert.Equal(t, false, frame["ok"])
	assert.Equal(t, "watch_id is required", frame["error"])
	assert.Equal(t, "BAD_REQUEST", frame["code"])

	// 校验：非法 source
	frame = sendRawFrame(t, h, conn, reqFrame(t, "f-5", "project.git.diff_files_watch", map[string]any{
		"project_id": "proj-1", "watch_id": "watch-1", "source": "other",
	}))
	assert.Equal(t, false, frame["ok"])
	assert.Equal(t, "invalid source: other, must be 'current' or 'last_turn'", frame["error"])
	assert.Equal(t, "BAD_REQUEST", frame["code"])

	// watch 不存在 → NOT_FOUND
	frame = sendRawFrame(t, h, conn, reqFrame(t, "f-6", "project.git.diff_files_watch", map[string]any{
		"project_id": "proj-1", "watch_id": "missing", "source": "current",
	}))
	assert.Equal(t, false, frame["ok"])
	assert.Equal(t, "watch not found", frame["error"])
	assert.Equal(t, "NOT_FOUND", frame["code"])

	// registry 错误 → 兜底 INTERNAL_ERROR
	reg.updateFilesErr = errors.New("restore failed")
	frame = sendRawFrame(t, h, conn, reqFrame(t, "f-7", "project.git.diff_files_watch", map[string]any{
		"project_id": "proj-1", "watch_id": "watch-1", "source": "current",
	}))
	assert.Equal(t, false, frame["ok"])
	assert.Equal(t, "handler error: restore failed", frame["error"])
	assert.Equal(t, "INTERNAL_ERROR", frame["code"])
	reg.updateFilesErr = nil

	// 快照获取失败（fetch 补默认 BAD_REQUEST）→ 结构化 detail 错误
	stub.setFailure("project.git.diff_status", map[string]any{"error": "snapshot failed"})
	frame = sendRawFrame(t, h, conn, reqFrame(t, "f-8", "project.git.diff_files_watch", map[string]any{
		"project_id": "proj-1", "watch_id": "watch-1", "source": "current",
	}))
	assert.Equal(t, false, frame["ok"])
	assert.Equal(t, "snapshot failed", frame["error"])
	assert.Equal(t, "BAD_REQUEST", frame["code"])
	payload, _ = frame["payload"].(map[string]any)
	detail, _ := payload["detail"].(map[string]any)
	require.NotNil(t, detail)
	assert.Equal(t, "snapshot failed", detail["message"])
}

// TestGitWSHandler_DetailWatch快照与校验 验证 detail 快照含 hunk、files 校验与 hunk_paths/session 传播。
func TestGitWSHandler_DetailWatch快照与校验(t *testing.T) {
	wc, reg, stub := newGitHandlerEnv(t)
	stub.setPayload("project.git.diff_status", gitStatusFixture())
	h := NewGitDiffWebSocketHandler(wc, reg)
	conn := &fakeGitWSConn{userID: "u1", key: "conn-detail"}
	reg.seedWatch("watch-1", "sess-watch")

	// 校验分支
	validationCases := []struct {
		name    string
		params  map[string]any
		wantErr string
	}{
		{
			"watch_id 缺失",
			map[string]any{"project_id": "proj-1", "source": "current", "files": []any{"a"}},
			"watch_id is required",
		},
		{
			"非法 source",
			map[string]any{"project_id": "proj-1", "watch_id": "watch-1", "source": "bad", "files": []any{"a"}},
			"invalid source: bad, must be 'current' or 'last_turn'",
		},
		{
			"files 缺失",
			map[string]any{"project_id": "proj-1", "watch_id": "watch-1", "source": "current"},
			"files must be a non-empty array of strings",
		},
		{
			"files 非 list",
			map[string]any{"project_id": "proj-1", "watch_id": "watch-1", "source": "current", "files": "a"},
			"files must be a non-empty array of strings",
		},
		{
			"files 空数组",
			map[string]any{"project_id": "proj-1", "watch_id": "watch-1", "source": "current", "files": []any{}},
			"files must be a non-empty array of strings",
		},
		{
			"files 含非字符串",
			map[string]any{"project_id": "proj-1", "watch_id": "watch-1", "source": "current", "files": []any{123}},
			"files must contain only non-empty strings",
		},
		{
			"files 含空白",
			map[string]any{"project_id": "proj-1", "watch_id": "watch-1", "source": "current", "files": []any{"  "}},
			"files must contain only non-empty strings",
		},
	}
	for index, tc := range validationCases {
		t.Run(tc.name, func(t *testing.T) {
			frame := sendRawFrame(t, h, conn, reqFrame(t, fmt.Sprintf("d-v-%d", index), "project.git.diff_detail_watch", tc.params))
			assert.Equal(t, false, frame["ok"])
			assert.Equal(t, tc.wantErr, frame["error"])
			assert.Equal(t, "BAD_REQUEST", frame["code"])
		})
	}

	// source=current：hunk_paths=detail_files（trim 后）、不传 session_id、响应含 hunk
	frame := sendRawFrame(t, h, conn, reqFrame(t, "d-1", "project.git.diff_detail_watch", map[string]any{
		"project_id": "proj-1",
		"watch_id":   "watch-1",
		"source":     "current",
		"files":      []any{" /repo/a.txt ", "/repo/missing.txt"},
		"session_id": "sess-override",
	}))
	require.Equal(t, true, frame["ok"], "frame=%v", frame)
	payload, _ := frame["payload"].(map[string]any)
	require.NotNil(t, payload)
	assert.Equal(t, "watch-1", payload["watch_id"])
	assert.Equal(t, map[string]any{
		"source": "current",
		"files":  []string{"/repo/a.txt", "/repo/missing.txt"},
	}, payload["detail_scope"])
	assert.Regexp(t, `^gitdiff:\d+:init$`, payload["revision"])
	files, _ := payload["files"].(map[string]any)
	require.Len(t, files, 2)
	entry, _ := files["/repo/a.txt"].(map[string]any)
	require.NotNil(t, entry, "detail 快照必须含完整条目")
	hunks, _ := entry["hunks"].([]any)
	require.Len(t, hunks, 1, "detail 快照必须保留 hunk")
	assert.Nil(t, files["/repo/missing.txt"], "缺失文件映射为 null")

	params := stub.lastRequestParams("project.git.diff_status")
	assert.NotContains(t, params, "session_id", "source=current 不得传 session_id")
	assert.Equal(t, true, params["include_files"])
	assert.Equal(t, true, params["include_hunks"])
	assert.Equal(t, []any{"/repo/a.txt", "/repo/missing.txt"}, params["hunk_paths"])
	update := reg.lastUpdateDetail()
	assert.Equal(t, "watch-1", update.watchID)
	assert.Equal(t, "current", update.source)
	assert.Equal(t, []string{"/repo/a.txt", "/repo/missing.txt"}, update.detailFiles)
	assert.Equal(t, "proj-1", update.expectedProjectID)
	assert.Equal(t, "conn-detail", update.expectedWatchKey)
	commit := reg.lastCommitDetail()
	assert.Equal(t, "watch-1", commit.watchID)
	assert.Equal(t, "current", commit.source)
	assert.Equal(t, []string{"/repo/a.txt", "/repo/missing.txt"}, commit.detailFiles)
	assert.Equal(t, "proj-1", commit.statusDict["project_id"])

	// source=last_turn：不传 hunk_paths；params 无 session_id 时回退 watch.session_id
	frame = sendRawFrame(t, h, conn, reqFrame(t, "d-2", "project.git.diff_detail_watch", map[string]any{
		"project_id": "proj-1",
		"watch_id":   "watch-1",
		"source":     "last_turn",
		"files":      []string{"/repo/b.txt"},
	}))
	require.Equal(t, true, frame["ok"], "frame=%v", frame)
	payload, _ = frame["payload"].(map[string]any)
	files, _ = payload["files"].(map[string]any)
	entry, _ = files["/repo/b.txt"].(map[string]any)
	require.NotNil(t, entry)
	assert.Equal(t, "added", entry["status"])
	params = stub.lastRequestParams("project.git.diff_status")
	assert.Equal(t, "sess-watch", params["session_id"])
	assert.NotContains(t, params, "hunk_paths", "source=last_turn 不得传 hunk_paths")
	scope, _ := payload["detail_scope"].(map[string]any)
	assert.Equal(t, []string{"/repo/b.txt"}, scope["files"])

	// source=last_turn 且显式 session_id 覆盖
	frame = sendRawFrame(t, h, conn, reqFrame(t, "d-3", "project.git.diff_detail_watch", map[string]any{
		"project_id": "proj-1",
		"watch_id":   "watch-1",
		"source":     "last_turn",
		"files":      []any{"/repo/b.txt"},
		"session_id": "sess-override",
	}))
	require.Equal(t, true, frame["ok"], "frame=%v", frame)
	params = stub.lastRequestParams("project.git.diff_status")
	assert.Equal(t, "sess-override", params["session_id"])

	// watch 不存在 → NOT_FOUND
	frame = sendRawFrame(t, h, conn, reqFrame(t, "d-4", "project.git.diff_detail_watch", map[string]any{
		"project_id": "proj-1", "watch_id": "nope", "source": "current", "files": []any{"/repo/a.txt"},
	}))
	assert.Equal(t, false, frame["ok"])
	assert.Equal(t, "watch not found", frame["error"])
	assert.Equal(t, "NOT_FOUND", frame["code"])

	// registry 错误 → 兜底
	reg.updateDetailErr = errors.New("detail restore failed")
	frame = sendRawFrame(t, h, conn, reqFrame(t, "d-5", "project.git.diff_detail_watch", map[string]any{
		"project_id": "proj-1", "watch_id": "watch-1", "source": "current", "files": []any{"/repo/a.txt"},
	}))
	assert.Equal(t, false, frame["ok"])
	assert.Equal(t, "handler error: detail restore failed", frame["error"])
	assert.Equal(t, "INTERNAL_ERROR", frame["code"])
}

// ──────────────────────────── unwatch ────────────────────────────

// TestGitWSHandler_Unwatch 验证 scope 校验、默认值、参数透传与幂等成功。
func TestGitWSHandler_Unwatch(t *testing.T) {
	wc, reg, _ := newGitHandlerEnv(t)
	h := NewGitDiffWebSocketHandler(wc, reg)
	conn := &fakeGitWSConn{userID: "u1", key: "conn-unwatch"}

	// watch_id 缺失
	frame := sendRawFrame(t, h, conn, reqFrame(t, "u-1", "project.git.diff_unwatch", map[string]any{}))
	assert.Equal(t, false, frame["ok"])
	assert.Equal(t, "watch_id is required", frame["error"])
	assert.Equal(t, "BAD_REQUEST", frame["code"])

	// 非法 scope
	frame = sendRawFrame(t, h, conn, reqFrame(t, "u-2", "project.git.diff_unwatch", map[string]any{
		"watch_id": "watch-1", "scope": "summary",
	}))
	assert.Equal(t, false, frame["ok"])
	assert.Equal(t, "invalid scope: summary, must be 'all', 'files', or 'detail'", frame["error"])
	assert.Equal(t, "BAD_REQUEST", frame["code"])

	// 默认 scope=all
	frame = sendRawFrame(t, h, conn, reqFrame(t, "u-3", "project.git.diff_unwatch", map[string]any{
		"watch_id": " watch-1 ",
	}))
	require.Equal(t, true, frame["ok"])
	assert.Equal(t, map[string]any{
		"watch_id": "watch-1", "cancelled": true, "scope": "all",
	}, frame["payload"])
	remove := reg.lastRemove()
	assert.Equal(t, "watch-1", remove.watchID)
	assert.Equal(t, "all", remove.scope)
	assert.Equal(t, "conn-unwatch", remove.expectedWatchKey)

	// scope=files
	frame = sendRawFrame(t, h, conn, reqFrame(t, "u-4", "project.git.diff_unwatch", map[string]any{
		"watch_id": "watch-1", "scope": "files",
	}))
	require.Equal(t, true, frame["ok"])
	assert.Equal(t, "files", reg.lastRemove().scope)

	// scope=detail（trim）
	frame = sendRawFrame(t, h, conn, reqFrame(t, "u-5", "project.git.diff_unwatch", map[string]any{
		"watch_id": "watch-1", "scope": " detail ",
	}))
	require.Equal(t, true, frame["ok"])
	assert.Equal(t, "detail", reg.lastRemove().scope)

	// registry RemoveWatch 返回错误：Python 不捕获 → Go 忽略且仍回包成功
	reg.removeErr = errors.New("remove failed")
	frame = sendRawFrame(t, h, conn, reqFrame(t, "u-6", "project.git.diff_unwatch", map[string]any{
		"watch_id": "watch-missing",
	}))
	require.Equal(t, true, frame["ok"])
	assert.Equal(t, "all", reg.lastRemove().scope)
}

// ──────────────────────────── discard / redo ────────────────────────────

// TestGitWSHandler_DiscardRedo代理与脏标记 验证 busy 校验、转发、部分失败与 mark_dirty 语义。
func TestGitWSHandler_DiscardRedo代理与脏标记(t *testing.T) {
	wc, reg, stub := newGitHandlerEnv(t)
	stub.setPayload("project.git.discard_turn_changes", map[string]any{"discarded": true})
	stub.setPayload("project.git.redo_turn_changes", map[string]any{"restored": true})
	h := NewGitDiffWebSocketHandler(wc, reg)
	conn := &fakeGitWSConn{userID: "u1", key: "conn-turn"}

	// discard 成功 → 响应成功 + mark_dirty
	frame := sendRawFrame(t, h, conn, reqFrame(t, "discard-1", "project.git.discard_turn_changes", map[string]any{
		"project_id": " proj-1 ", "session_id": " sess-1 ",
	}))
	require.Equal(t, true, frame["ok"])
	assert.Equal(t, map[string]any{"discarded": true}, frame["payload"])
	params := stub.lastRequestParams("project.git.discard_turn_changes")
	require.NotNil(t, params)
	// Python 透传原始 params（未 strip），mark_dirty 用 strip 后的 project_id
	assert.Equal(t, " proj-1 ", params["project_id"])
	assert.Equal(t, " sess-1 ", params["session_id"])
	assert.Contains(t, reg.dirtySnapshot(), "proj-1")

	// redo 成功 → mark_dirty
	frame = sendRawFrame(t, h, conn, reqFrame(t, "redo-1", "project.git.redo_turn_changes", map[string]any{
		"project_id": "proj-1", "session_id": "sess-1",
	}))
	require.Equal(t, true, frame["ok"])
	assert.Equal(t, map[string]any{"restored": true}, frame["payload"])
	assert.Len(t, reg.dirtySnapshot(), 2)

	// 部分失败（partial=true）→ 保留错误 payload 且仍 mark_dirty
	stub.setFailure("project.git.discard_turn_changes", map[string]any{
		"error":   "some files failed to restore",
		"code":    "RESTORE_FAILED",
		"partial": true,
		"errors":  []any{map[string]any{"file": "a.txt", "error": "permission denied"}},
	})
	frame = sendRawFrame(t, h, conn, reqFrame(t, "discard-2", "project.git.discard_turn_changes", map[string]any{
		"project_id": "proj-1", "session_id": "sess-1",
	}))
	assert.Equal(t, false, frame["ok"])
	assert.Equal(t, "some files failed to restore", frame["error"])
	assert.Equal(t, "RESTORE_FAILED", frame["code"])
	payload, _ := frame["payload"].(map[string]any)
	assert.Equal(t, true, payload["partial"])
	assert.NotNil(t, payload["errors"])
	assert.Len(t, reg.dirtySnapshot(), 3, "partial=true 也需唤醒 watcher")

	// 完全失败 → 不 mark_dirty
	stub.setFailure("project.git.redo_turn_changes", map[string]any{
		"error": "boom", "code": "FAILED",
	})
	frame = sendRawFrame(t, h, conn, reqFrame(t, "redo-2", "project.git.redo_turn_changes", map[string]any{
		"project_id": "proj-1", "session_id": "sess-1",
	}))
	assert.Equal(t, false, frame["ok"])
	assert.Equal(t, "boom", frame["error"])
	assert.Equal(t, "FAILED", frame["code"])
	payload, _ = frame["payload"].(map[string]any)
	assert.Equal(t, "boom", payload["error"])
	assert.Len(t, reg.dirtySnapshot(), 3, "完全失败不唤醒 watcher")
	stub.setFailure("project.git.redo_turn_changes", nil)

	// busy 校验：discard / redo 文案区分
	wc.sessionBusyMu.Lock()
	wc.sessionBusy["sess-busy"] = true
	wc.sessionBusyMu.Unlock()
	stub.mu.Lock()
	delete(stub.lastParams, "project.git.discard_turn_changes")
	delete(stub.lastParams, "project.git.redo_turn_changes")
	stub.mu.Unlock()
	req5 := sendRawFrame(t, h, conn, reqFrame(t, "discard-busy", "project.git.discard_turn_changes", map[string]any{
		"project_id": "proj-1", "session_id": "sess-busy",
	}))
	assert.Equal(t, false, req5["ok"])
	assert.Equal(t, "session is busy; stop the current run before discarding changes", req5["error"])
	assert.Equal(t, "SESSION_BUSY", req5["code"])
	assert.Nil(t, stub.lastRequestParams("project.git.discard_turn_changes"), "busy 拦截不得转发 AgentServer")

	req6 := sendRawFrame(t, h, conn, reqFrame(t, "redo-busy", "project.git.redo_turn_changes", map[string]any{
		"project_id": "proj-1", "session_id": "sess-busy",
	}))
	assert.Equal(t, false, req6["ok"])
	assert.Equal(t, "session is busy; stop the current run before redoing changes", req6["error"])
	assert.Equal(t, "SESSION_BUSY", req6["code"])
	assert.Nil(t, stub.lastRequestParams("project.git.redo_turn_changes"), "busy 拦截不得转发 AgentServer")

	// AgentServer 不可用 → SERVICE_UNAVAILABLE
	wcNoAgent := NewWebChannel(WebChannelConfig{Enabled: true}, nil, nil)
	regNoAgent := &fakeGitWatcherRegistry{watches: map[string]*fakeGitWatch{}}
	wcNoAgent.SetGitWatcherRegistry(regNoAgent)
	hNoAgent := NewGitDiffWebSocketHandler(wcNoAgent, regNoAgent)
	frame = sendRawFrame(t, hNoAgent, conn, reqFrame(t, "discard-unavail", "project.git.discard_turn_changes", map[string]any{
		"project_id": "proj-1", "session_id": "sess-1",
	}))
	assert.Equal(t, false, frame["ok"])
	assert.Equal(t, "AgentServer is unavailable", frame["error"])
	assert.Equal(t, "SERVICE_UNAVAILABLE", frame["code"])
	assert.Empty(t, regNoAgent.dirtySnapshot())
}

// ──────────────────────────── /ws/git 真实连接 ────────────────────────────

// readGitWSFrame 在超时内读取一帧。
func readGitWSFrame(t *testing.T, conn *websocket.Conn, timeout time.Duration) map[string]any {
	t.Helper()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(timeout)))
	_, data, err := conn.ReadMessage()
	require.NoError(t, err)
	var frame map[string]any
	require.NoError(t, json.Unmarshal(data, &frame))
	return frame
}

// startGitWSServer 起 /ws/git 测试服务（基于 HandleWebSocket 的路径分发）。
func startGitWSServer(t *testing.T, wc *WebChannel) string {
	t.Helper()
	require.NoError(t, wc.Start(t.Context()))
	t.Cleanup(func() { _ = wc.Stop(t.Context()) })
	mux := http.NewServeMux()
	mux.HandleFunc("/ws/git", wc.HandleWebSocket)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/git"
}

// TestWSGit连接_非法session拒绝 验证非法 session_id 以 1008 关闭连接。
func TestWSGit连接_非法session拒绝(t *testing.T) {
	wc, _, _ := newGitHandlerEnv(t)
	wsURL := startGitWSServer(t, wc)

	conn, _, err := websocket.DefaultDialer.Dial(wsURL+"?session_id=bad%20id", nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	_, _, err = conn.ReadMessage()
	var closeErr *websocket.CloseError
	require.ErrorAs(t, err, &closeErr)
	assert.Equal(t, websocket.ClosePolicyViolation, closeErr.Code)
	assert.Contains(t, closeErr.Text, "invalid session_id")
}

// TestWSGit连接_缺少registry 验证 registry 未注入时以 1011 关闭连接。
func TestWSGit连接_缺少registry(t *testing.T) {
	wc := NewWebChannel(WebChannelConfig{Enabled: true}, nil, nil)
	wsURL := startGitWSServer(t, wc)

	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	_, _, err = conn.ReadMessage()
	var closeErr *websocket.CloseError
	require.ErrorAs(t, err, &closeErr)
	assert.Equal(t, websocket.CloseInternalServerErr, closeErr.Code)
	assert.Equal(t, "git watcher registry not available", closeErr.Text)
}

// TestWSGit连接_消息分发与断连清理 验证真实连接下 req/res 往返、user_id 解析与 cleanup_ws。
func TestWSGit连接_消息分发与断连清理(t *testing.T) {
	wc, reg, stub := newGitHandlerEnv(t)
	stub.setPayload("project.git.diff_status", gitStatusFixture())
	wsURL := startGitWSServer(t, wc)

	conn, _, err := websocket.DefaultDialer.Dial(wsURL+"?session_id=git-sess-1&user_id=u-query", nil)
	require.NoError(t, err)

	reqData, _ := json.Marshal(map[string]any{
		"type": "req", "id": "gw-1", "method": "project.git.diff_watch",
		"params": map[string]any{"project_id": "proj-1", "session_id": "sess-1"},
	})
	require.NoError(t, conn.WriteMessage(websocket.TextMessage, reqData))
	res := readGitWSFrame(t, conn, 3*time.Second)
	require.Equal(t, "res", res["type"])
	assert.Equal(t, "gw-1", res["id"])
	assert.Equal(t, true, res["ok"])
	payload, _ := res["payload"].(map[string]any)
	assert.Equal(t, "summary", payload["scope"])
	add := reg.lastAdd()
	assert.Equal(t, "u-query", add.userID, "query user_id 应注入连接身份")
	assert.NotEmpty(t, add.watchKey)
	watchKey := add.watchKey

	// 未知方法 → BAD_REQUEST
	reqData, _ = json.Marshal(map[string]any{
		"type": "req", "id": "gw-2", "method": "foo.bar", "params": map[string]any{},
	})
	require.NoError(t, conn.WriteMessage(websocket.TextMessage, reqData))
	res = readGitWSFrame(t, conn, 3*time.Second)
	assert.Equal(t, "gw-2", res["id"])
	assert.Equal(t, "unknown method: foo.bar", res["error"])
	assert.Equal(t, "BAD_REQUEST", res["code"])

	// 客户端断开 → cleanup_ws 被调用
	_ = conn.Close()
	require.Eventually(t, func() bool {
		for _, key := range reg.cleanedSnapshot() {
			if key == watchKey {
				return true
			}
		}
		return false
	}, 2*time.Second, 20*time.Millisecond, "断连后必须调用 cleanup_ws")
}

// TestWSGit连接_头user_id与默认session 验证 query 无 user_id 时回退 X-User-Id 头，且缺省 session_id 自动生成。
func TestWSGit连接_头user_id与默认session(t *testing.T) {
	wc, reg, stub := newGitHandlerEnv(t)
	stub.setPayload("project.git.diff_status", gitStatusFixture())
	wsURL := startGitWSServer(t, wc)

	header := http.Header{}
	header.Set("X-User-Id", "u-header")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, header)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	reqData, _ := json.Marshal(map[string]any{
		"type": "req", "id": "gw-header", "method": "project.git.diff_watch",
		"params": map[string]any{"project_id": "proj-1"},
	})
	require.NoError(t, conn.WriteMessage(websocket.TextMessage, reqData))
	res := readGitWSFrame(t, conn, 3*time.Second)
	require.Equal(t, true, res["ok"])
	assert.Equal(t, "u-header", reg.lastAdd().userID)
}

// ──────────────────────────── session busy 跟踪 ────────────────────────────

// TestWebChannelBusy_processingStatus 验证 chat.processing_status 事件维护 busy 映射。
func TestWebChannelBusy_processingStatus(t *testing.T) {
	wc := newTestChannel()
	// 未跟踪 session 默认不忙
	assert.False(t, wc.isSessionBusy("s1"))

	// 经 Send 入口事件维护（payload.session_id 优先）
	err := wc.Send(context.Background(), &schema.Message{
		Type:      schema.MessageTypeEvent,
		EventType: schema.EventType("chat.processing_status"),
		Payload: map[string]any{
			"session_id":    "s1",
			"is_processing": true,
			"event_type":    "chat.processing_status",
		},
	})
	require.NoError(t, err)
	assert.True(t, wc.isSessionBusy("s1"))

	// session_id 缺失回退 msg.SessionID
	err = wc.Send(context.Background(), &schema.Message{
		Type:      schema.MessageTypeEvent,
		EventType: schema.EventType("chat.processing_status"),
		SessionID: "s2",
		Payload:   map[string]any{"is_processing": true},
	})
	require.NoError(t, err)
	assert.True(t, wc.isSessionBusy("s2"))

	// is_processing=false → 清除
	wc.trackSessionBusy(&schema.Message{
		Type:      schema.MessageTypeEvent,
		EventType: schema.EventType("chat.processing_status"),
		Payload:   map[string]any{"session_id": "s1", "is_processing": false},
	})
	assert.False(t, wc.isSessionBusy("s1"))

	// output_suppressed=true 忽略
	wc.trackSessionBusy(&schema.Message{
		Type:      schema.MessageTypeEvent,
		EventType: schema.EventType("chat.processing_status"),
		Payload: map[string]any{
			"session_id": "s3", "is_processing": true, "output_suppressed": true,
		},
	})
	assert.False(t, wc.isSessionBusy("s3"))

	// 非 event 消息忽略（res 即使带 payload 也不更新）
	wc.trackSessionBusy(&schema.Message{
		Type:      schema.MessageTypeRes,
		EventType: schema.EventType("chat.processing_status"),
		Payload:   map[string]any{"session_id": "s3", "is_processing": true},
	})
	assert.False(t, wc.isSessionBusy("s3"))

	// EventType 为空时从 payload.event_type 读取
	wc.trackSessionBusy(&schema.Message{
		Type:    schema.MessageTypeEvent,
		Payload: map[string]any{"session_id": "s4", "is_processing": true, "event_type": "chat.processing_status"},
	})
	assert.True(t, wc.isSessionBusy("s4"))
}

// TestWebChannelBusy_interruptResult 验证 chat.interrupt_result 各 intent 的 busy 语义。
func TestWebChannelBusy_interruptResult(t *testing.T) {
	wc := newTestChannel()
	cases := []struct {
		intent string
		want   bool
	}{
		{"pause", true},
		{"supplement", true},
		{"resume", true},
		{"cancel", false},
	}
	for _, tc := range cases {
		wc.trackSessionBusy(&schema.Message{
			Type:      schema.MessageTypeEvent,
			EventType: schema.EventType("chat.interrupt_result"),
			SessionID: "s1",
			Payload:   map[string]any{"intent": tc.intent},
		})
		assert.Equal(t, tc.want, wc.isSessionBusy("s1"), "intent=%s", tc.intent)
	}
	// 缺省 intent=cancel → 非忙
	wc.sessionBusy["s1"] = true
	wc.trackSessionBusy(&schema.Message{
		Type:      schema.MessageTypeEvent,
		EventType: schema.EventType("chat.interrupt_result"),
		SessionID: "s1",
		Payload:   map[string]any{},
	})
	assert.False(t, wc.isSessionBusy("s1"))
	// payload 为 nil 同样默认 cancel
	wc.sessionBusy["s1"] = true
	wc.trackSessionBusy(&schema.Message{
		Type:      schema.MessageTypeEvent,
		EventType: schema.EventType("chat.interrupt_result"),
		SessionID: "s1",
	})
	assert.False(t, wc.isSessionBusy("s1"))
	// SessionID 为空不写入
	wc.trackSessionBusy(&schema.Message{
		Type:      schema.MessageTypeEvent,
		EventType: schema.EventType("chat.interrupt_result"),
		Payload:   map[string]any{"intent": "pause"},
	})
	assert.False(t, wc.isSessionBusy(""))
}

// TestWebChannelBusy_专家请求聚合 验证 org_ 事件专家请求聚合与 org_stop 清理。
func TestWebChannelBusy_专家请求聚合(t *testing.T) {
	wc := newTestChannel()

	// 专家开始处理（chat.processing_status + is_processing=true）→ 忙
	wc.trackSessionBusy(&schema.Message{
		Type:      schema.MessageTypeEvent,
		EventType: schema.EventType("chat.processing_status"),
		Payload: map[string]any{
			"session_id": "s1", "source": "org_worker", "team_id": "t1",
			"request_id": "r1", "is_processing": true,
		},
	})
	assert.True(t, wc.isSessionBusy("s1"))
	// 两个专家请求聚合：一个终态后仍忙
	wc.trackSessionBusy(&schema.Message{
		Type:      schema.MessageTypeEvent,
		EventType: schema.EventType("chat.processing_status"),
		Payload: map[string]any{
			"session_id": "s1", "source": "org_worker", "team_name": "t2",
			"request_id": "r2", "is_processing": true,
		},
	})
	wc.trackSessionBusy(&schema.Message{
		Type:      schema.MessageTypeEvent,
		EventType: schema.EventType("org.turn_completed"),
		Payload: map[string]any{
			"session_id": "s1", "source": "org_worker", "team_id": "t1", "request_id": "r1",
		},
	})
	assert.True(t, wc.isSessionBusy("s1"), "仍有未退出专家请求，必须保持忙碌")
	// chat.error（terminal）清除剩余专家请求
	wc.trackSessionBusy(&schema.Message{
		Type:      schema.MessageTypeEvent,
		EventType: schema.EventType("chat.error"),
		Payload: map[string]any{
			"session_id": "s1", "source": "org_worker", "team_name": "t2", "request_id": "r2",
		},
	})
	assert.False(t, wc.isSessionBusy("s1"))

	// 缺 request_id 的专家事件忽略
	wc.trackSessionBusy(&schema.Message{
		Type:      schema.MessageTypeEvent,
		EventType: schema.EventType("chat.processing_status"),
		Payload: map[string]any{
			"session_id": "s1", "source": "org_worker", "team_id": "t1", "is_processing": true,
		},
	})
	assert.False(t, wc.isSessionBusy("s1"))

	// org_stop 成功：清 busy 并清除列出的专家请求
	wc.trackSessionBusy(&schema.Message{
		Type:      schema.MessageTypeEvent,
		EventType: schema.EventType("chat.processing_status"),
		Payload: map[string]any{
			"session_id": "s1", "source": "org_worker", "team_id": "t1",
			"request_id": "r1", "is_processing": true,
		},
	})
	wc.sessionBusy["s1"] = true
	wc.trackSessionBusy(&schema.Message{
		Type:      schema.MessageTypeEvent,
		EventType: schema.EventType("chat.processing_status"),
		Payload: map[string]any{
			"session_id": "s1", "source": "org_stop", "success": true,
			"cancelled_requests": []any{
				map[string]any{"team_id": "t1", "request_id": "r1"},
				"bad-item",
			},
		},
	})
	assert.False(t, wc.isSessionBusy("s1"))

	// org_stop 失败：不改 busy
	wc.sessionBusy["s1"] = true
	wc.trackSessionBusy(&schema.Message{
		Type:      schema.MessageTypeEvent,
		EventType: schema.EventType("chat.processing_status"),
		Payload:   map[string]any{"session_id": "s1", "source": "org_stop", "success": false},
	})
	assert.True(t, wc.isSessionBusy("s1"))

	// clear_session_busy / clear_expert_processing
	wc.clearSessionBusy("")
	assert.True(t, wc.isSessionBusy("s1"))
	wc.clearSessionBusy("s1")
	assert.False(t, wc.isSessionBusy("s1"))
	wc.trackSessionBusy(&schema.Message{
		Type:      schema.MessageTypeEvent,
		EventType: schema.EventType("chat.processing_status"),
		Payload: map[string]any{
			"session_id": "s9", "source": "org_worker", "team_id": "t9",
			"request_id": "r9", "is_processing": true,
		},
	})
	assert.True(t, wc.isSessionBusy("s9"))
	wc.clearExpertProcessing("s9")
	assert.False(t, wc.isSessionBusy("s9"))
}
