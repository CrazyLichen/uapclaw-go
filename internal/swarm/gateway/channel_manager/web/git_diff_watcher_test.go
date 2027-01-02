package web

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ──────────────────────────── 测试辅助 ────────────────────────────

// watcherEvent 记录的事件帧。
type watcherEvent struct {
	name    string
	payload map[string]any
}

// watcherTestWS 注册表测试用 /ws/git 连接替身。
type watcherTestWS struct {
	mu       sync.Mutex
	key      string
	userID   string
	frames   []map[string]any
	writeErr error
}

// WriteJSON 记录事件帧；writeErr 非空时返回错误模拟推送失败。
func (w *watcherTestWS) WriteJSON(v any) error {
	frame, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("frame must be map[string]any, got %T", v)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.writeErr != nil {
		return w.writeErr
	}
	w.frames = append(w.frames, frame)
	return nil
}

// ReadMessage 注册表测试不使用读取循环。
func (w *watcherTestWS) ReadMessage() (int, []byte, error) {
	return 0, nil, io.EOF
}

// ConnectionUserID 返回连接级 user_id。
func (w *watcherTestWS) ConnectionUserID() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.userID
}

// WatchKey 返回连接身份键。
func (w *watcherTestWS) WatchKey() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.key
}

// setWriteErr 设置写帧错误。
func (w *watcherTestWS) setWriteErr(err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.writeErr = err
}

// setUserID 设置连接级 user_id。
func (w *watcherTestWS) setUserID(userID string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.userID = userID
}

// events 返回已记录的 event 帧快照。
func (w *watcherTestWS) events() []watcherEvent {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]watcherEvent, 0, len(w.frames))
	for _, frame := range w.frames {
		if frame["type"] != "event" {
			continue
		}
		name, _ := frame["event"].(string)
		payload, _ := frame["payload"].(map[string]any)
		out = append(out, watcherEvent{name: name, payload: payload})
	}
	return out
}

// eventsByName 返回指定事件名的 payload 列表。
func (w *watcherTestWS) eventsByName(name string) []map[string]any {
	var out []map[string]any
	for _, ev := range w.events() {
		if ev.name == name {
			out = append(out, ev.payload)
		}
	}
	return out
}

// eventNames 返回已记录事件名列表。
func (w *watcherTestWS) eventNames() []string {
	events := w.events()
	names := make([]string, 0, len(events))
	for _, ev := range events {
		names = append(names, ev.name)
	}
	return names
}

// clearEvents 清空已记录帧。
func (w *watcherTestWS) clearEvents() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.frames = nil
}

// watcherFetcher 可控 diff 状态获取器替身，记录所有请求。
type watcherFetcher struct {
	mu       sync.Mutex
	requests []map[string]any
	fn       func(request map[string]any) (bool, map[string]any)
}

// fetch 实现 GitDiffStatusFetcher。
func (f *watcherFetcher) fetch(request map[string]any) (bool, map[string]any) {
	reqCopy := make(map[string]any, len(request))
	for k, v := range request {
		reqCopy[k] = v
	}
	f.mu.Lock()
	f.requests = append(f.requests, reqCopy)
	fn := f.fn
	f.mu.Unlock()
	if fn == nil {
		return true, map[string]any{}
	}
	return fn(request)
}

// setFn 设置响应函数。
func (f *watcherFetcher) setFn(fn func(request map[string]any) (bool, map[string]any)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fn = fn
}

// requestsSnapshot 返回请求记录快照。
func (f *watcherFetcher) requestsSnapshot() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]map[string]any, len(f.requests))
	copy(out, f.requests)
	return out
}

// count 返回请求总数。
func (f *watcherFetcher) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

// reset 清空请求记录。
func (f *watcherFetcher) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = nil
}

// watcherStatusFixture 构造一份完整 diff status 快照（每次调用返回全新嵌套 map）。
func watcherStatusFixture() map[string]any {
	return map[string]any{
		"project_id":   "proj-1",
		"session_id":   "sess-1",
		"generated_at": 1000,
		"repo": map[string]any{
			"is_git":                    true,
			"repo_root":                 "/repo",
			"branch":                    "main",
			"head":                      "abc123",
			"transient":                 false,
			"repo_is_parent_of_project": false,
		},
		"current": map[string]any{
			"kind":            "working_tree",
			"is_dirty":        true,
			"files_truncated": false,
			"files_limit":     200,
			"stats": map[string]any{
				"files_changed": 1,
				"lines_added":   2,
				"lines_removed": 0,
			},
			"files": map[string]any{
				"/repo/a.txt": map[string]any{
					"file_path":       "/repo/a.txt",
					"status":          "modified",
					"change_type":     "modified",
					"lines_added":     2,
					"lines_removed":   0,
					"is_binary":       false,
					"is_new_file":     false,
					"is_deleted_file": false,
					"is_untracked":    false,
					"is_large_file":   false,
					"is_truncated":    false,
					"hunks": []any{
						map[string]any{
							"old_start": 1,
							"old_lines": 1,
							"new_start": 1,
							"new_lines": 1,
							"lines":     []any{"-old\n", "+new\n"},
						},
					},
				},
			},
		},
		"last_turn": map[string]any{
			"kind":                 "conversation_turn",
			"change_set_id":        "cs-1",
			"turn_index":           2,
			"request_id":           "req-1",
			"assistant_message_id": "msg-a",
			"user_message_id":      "msg-u",
			"status":               "completed",
			"stats": map[string]any{
				"files_changed": 1,
				"lines_added":   1,
				"lines_removed": 0,
			},
			"files": map[string]any{
				"/repo/b.txt": map[string]any{
					"file_path":     "/repo/b.txt",
					"status":        "added",
					"change_type":   "added",
					"lines_added":   1,
					"lines_removed": 0,
					"hunks": []any{
						map[string]any{
							"old_start": 0,
							"old_lines": 0,
							"new_start": 1,
							"new_lines": 1,
							"lines":     []any{"+hello\n"},
						},
					},
				},
			},
		},
	}
}

// newWatcherTestRegistry 构造挂好真实 WebChannel 的注册表，使用短周期便于测试。
func newWatcherTestRegistry(t *testing.T, fetcher *watcherFetcher) (*GitDiffWatcherRegistry, *WebChannel) {
	t.Helper()
	wc := NewWebChannel(WebChannelConfig{Enabled: true}, nil, nil)
	reg := NewGitDiffWatcherRegistry()
	reg.SetChannel(wc)
	if fetcher != nil {
		reg.SetDiffStatusFetcher(fetcher.fetch)
	}
	reg.pollInterval = 20 * time.Millisecond
	reg.debounceDelay = 5 * time.Millisecond
	reg.errorBackoff = 5 * time.Millisecond
	t.Cleanup(func() {
		reg.Shutdown()
		if wc.trajectoryStop != nil {
			wc.stopTrajectoryUpdates()
		}
	})
	return reg, wc
}

// addWatcherTestWatch 以无 onInitial 方式注册 watch（不发 mark_dirty、不启动轮询）。
func addWatcherTestWatch(t *testing.T, reg *GitDiffWatcherRegistry, ws gitWatchConn, projectID, sessionID string, includeLastTurn bool) *GitDiffWatch {
	t.Helper()
	watch, err := reg.addWatch(ws, projectID, sessionID, "summary", includeLastTurn, nil)
	require.NoError(t, err)
	require.NotNil(t, watch)
	return watch
}

// waitForWatcherCondition 轮询等待条件成立。
func waitForWatcherCondition(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for condition: %s", desc)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// waitForWatcherEvent 等待指定事件到达并返回 payload。
func waitForWatcherEvent(t *testing.T, ws *watcherTestWS, name string, timeout time.Duration) map[string]any {
	t.Helper()
	var got map[string]any
	waitForWatcherCondition(t, timeout, fmt.Sprintf("event %s", name), func() bool {
		payloads := ws.eventsByName(name)
		if len(payloads) > 0 {
			got = payloads[len(payloads)-1]
			return true
		}
		return false
	})
	return got
}

// waitForTaskDone 等待轮询任务结束。
func waitForTaskDone(t *testing.T, task *gitDiffPollTask, timeout time.Duration) {
	t.Helper()
	select {
	case <-task.done:
	case <-time.After(timeout):
		t.Fatal("timeout waiting for poll task done")
	}
}

// watcherTask 读取指定 project 的轮询任务句柄。
func watcherTask(reg *GitDiffWatcherRegistry, projectID string) *gitDiffPollTask {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	return reg.pollTasks[projectID]
}

// watcherWatchCount 返回注册表中的 watch 数量。
func watcherWatchCount(reg *GitDiffWatcherRegistry) int {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	return len(reg.watches)
}

// watcherFilesSource 读取 watch 的 filesSource。
func watcherFilesSource(reg *GitDiffWatcherRegistry, watch *GitDiffWatch) string {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	return watch.filesSource
}

// watcherDetailState 读取 watch 的 detailSource/detailFiles/lastDetailFingerprint。
func watcherDetailState(reg *GitDiffWatcherRegistry, watch *GitDiffWatch) (string, []string, string) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	files := make([]string, 0, len(watch.detailFiles))
	for path := range watch.detailFiles {
		files = append(files, path)
	}
	return watch.detailSource, files, watch.lastDetailFingerprint
}

// watcherFilesFingerprint 读取 watch 的 lastFilesFingerprint。
func watcherFilesFingerprint(reg *GitDiffWatcherRegistry, watch *GitDiffWatch) string {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	return watch.lastFilesFingerprint
}

// watcherSummaryFingerprint 读取 watch 的 lastSummaryFingerprint。
func watcherSummaryFingerprint(reg *GitDiffWatcherRegistry, watch *GitDiffWatch) string {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	return watch.lastSummaryFingerprint
}

// watcherPushFailures 读取 watch 的连续推送失败计数。
func watcherPushFailures(reg *GitDiffWatcherRegistry, watch *GitDiffWatch) int {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	return watch.pushFailures
}

// ──────────────────────────── 指纹辅助测试 ────────────────────────────

// TestGitDiffWatcherFingerprintHelpers 验证 Python 风格 JSON 指纹与三层指纹变化检测。
func TestGitDiffWatcherFingerprintHelpers(t *testing.T) {
	// 与 Python _fingerprint 已知向量逐字节对齐
	got := gitDiffFingerprint("a", 1, map[string]any{"b": []any{true, nil}, "c": "中"})
	assert.Equal(t, "01d2645b8ed10a975a65cee3bf54feac", got)

	filesDict := map[string]any{
		"/a": map[string]any{
			"file_path":     "/a",
			"status":        "modified",
			"lines_added":   1,
			"lines_removed": 0,
			"hunks":         []any{},
		},
	}
	assert.Equal(t, "175bfa3aab72a20f898d5be946299680", gitDiffFilesFingerprint(filesDict))

	// summary 指纹：hunk 变化不影响；stats / is_dirty / last_turn 统计影响
	v1 := watcherStatusFixture()
	baseSummary := gitDiffSummaryFingerprint(v1, true)
	withHunk := watcherStatusFixture()
	withHunk["current"].(map[string]any)["files"].(map[string]any)["/repo/a.txt"].(map[string]any)["hunks"].([]any)[0].(map[string]any)["lines"] = []any{"-x\n", "+y\n"}
	assert.Equal(t, baseSummary, gitDiffSummaryFingerprint(withHunk, true), "summary 不应包含 hunk 内容")

	withStats := watcherStatusFixture()
	withStats["current"].(map[string]any)["stats"].(map[string]any)["files_changed"] = 9
	assert.NotEqual(t, baseSummary, gitDiffSummaryFingerprint(withStats, true))

	withDirty := watcherStatusFixture()
	withDirty["current"].(map[string]any)["is_dirty"] = false
	assert.NotEqual(t, baseSummary, gitDiffSummaryFingerprint(withDirty, true), "is_dirty 应纳入 summary 指纹")

	withLastTurn := watcherStatusFixture()
	withLastTurn["last_turn"].(map[string]any)["stats"].(map[string]any)["files_changed"] = 7
	assert.NotEqual(t, baseSummary, gitDiffSummaryFingerprint(withLastTurn, true))
	assert.Equal(t, gitDiffSummaryFingerprint(v1, false), gitDiffSummaryFingerprint(withLastTurn, false),
		"include_last_turn=false 应跳过 last_turn 统计")

	withRepo := watcherStatusFixture()
	withRepo["repo"].(map[string]any)["branch"] = "feature"
	assert.NotEqual(t, baseSummary, gitDiffSummaryFingerprint(withRepo, true))

	// files 指纹：hunk 变化不影响；行数/状态影响
	baseFiles := gitDiffFilesFingerprint(extractFilesFromStatus(v1, "current"))
	hunkOnly := watcherStatusFixture()
	hunkOnly["current"].(map[string]any)["files"].(map[string]any)["/repo/a.txt"].(map[string]any)["hunks"].([]any)[0].(map[string]any)["lines"] = []any{"+changed\n"}
	assert.Equal(t, baseFiles, gitDiffFilesFingerprint(extractFilesFromStatus(hunkOnly, "current")))

	linesChanged := watcherStatusFixture()
	linesChanged["current"].(map[string]any)["files"].(map[string]any)["/repo/a.txt"].(map[string]any)["lines_added"] = 9
	assert.NotEqual(t, baseFiles, gitDiffFilesFingerprint(extractFilesFromStatus(linesChanged, "current")))

	assert.Equal(t, "empty", gitDiffFilesFingerprint(nil))
	assert.Equal(t, "empty", gitDiffFilesFingerprint(map[string]any{}))

	// detail 指纹：仅已订阅文件 hunk；未订阅文件变化不影响；缺失文件有占位语义
	baseDetail := gitDiffDetailFingerprint(extractFilesFromStatus(v1, "current"), []string{"/repo/a.txt"})
	assert.NotEqual(t, baseDetail, gitDiffDetailFingerprint(extractFilesFromStatus(hunkOnly, "current"), []string{"/repo/a.txt"}),
		"hunk 变化应导致 detail 指纹变化")

	unrelatedChanged := watcherStatusFixture()
	unrelatedChanged["current"].(map[string]any)["files"].(map[string]any)["/repo/other.txt"] = map[string]any{
		"file_path": "/repo/other.txt", "status": "added", "lines_added": 3, "lines_removed": 0,
		"hunks": []any{map[string]any{"lines": []any{"+x\n"}}},
	}
	assert.Equal(t, baseDetail, gitDiffDetailFingerprint(extractFilesFromStatus(unrelatedChanged, "current"), []string{"/repo/a.txt"}),
		"未订阅文件变化不应改变 detail 指纹")

	missingFp := gitDiffDetailFingerprint(extractFilesFromStatus(v1, "current"), []string{"/repo/missing.txt"})
	assert.NotEqual(t, "empty", missingFp)
	assert.Equal(t, "empty", gitDiffDetailFingerprint(nil, []string{"/repo/missing.txt"}))
	assert.Equal(t, "empty", gitDiffDetailFingerprint(extractFilesFromStatus(v1, "current"), nil))

	// 重复路径按 set 语义去重
	assert.Equal(t, baseDetail, gitDiffDetailFingerprint(extractFilesFromStatus(v1, "current"), []string{"/repo/a.txt", "/repo/a.txt"}))

	// revision 格式
	rev := gitDiffBuildRevision("gitdiff", "abcdef1234567890")
	assert.Regexp(t, regexp.MustCompile(`^gitdiff:\d+:abcdef12$`), rev)
	assert.Regexp(t, regexp.MustCompile(`^gitdiff:\d+:00000000$`), gitDiffBuildRevision("gitdiff", ""))
}

// ──────────────────────────── watch 生命周期 ────────────────────────────

// TestGitDiffWatcherRegistry_AddWatchSeedsAndOnInitialError 验证注册、指纹种子与回调失败原子清理。
func TestGitDiffWatcherRegistry_AddWatchSeedsAndOnInitialError(t *testing.T) {
	fetcher := &watcherFetcher{}
	status := watcherStatusFixture()
	fetcher.setFn(func(request map[string]any) (bool, map[string]any) {
		return true, status
	})
	reg, _ := newWatcherTestRegistry(t, fetcher)
	ws := &watcherTestWS{key: "ws-add", userID: "user-1"}

	var capturedID string
	err := reg.AddWatch(ws, "proj-1", "sess-1", "summary", true, func(watch gitWatchHandle) (map[string]any, error) {
		capturedID = watch.WatchID()
		assert.Equal(t, "sess-1", watch.SessionID())
		return status, nil
	})
	require.NoError(t, err)
	assert.Regexp(t, regexp.MustCompile(`^gitdiff_proj-1_sess-1_[0-9a-f]{12}$`), capturedID)

	watch := reg.GetWatch(capturedID)
	require.NotNil(t, watch)
	assert.True(t, watch.includeLastTurn)
	assert.Equal(t, gitDiffSummaryFingerprint(status, true), watcherSummaryFingerprint(reg, watch))
	// commit_initial_summary 触发 mark_dirty → 启动轮询任务
	task := watcherTask(reg, "proj-1")
	require.NotNil(t, task)
	waitForWatcherCondition(t, time.Second, "initial poll fetch", func() bool { return fetcher.count() >= 1 })
	// 种子指纹避免首轮冗余 diff_changed
	time.Sleep(60 * time.Millisecond)
	assert.Empty(t, ws.eventsByName("project.git.diff_changed"))

	// 空 session_id 时强制关闭 include_last_turn；watch_id 用 noss
	var capturedEmptyID string
	err = reg.AddWatch(ws, "proj-1", "", "summary", true, func(watch gitWatchHandle) (map[string]any, error) {
		capturedEmptyID = watch.WatchID()
		return status, nil
	})
	require.NoError(t, err)
	assert.Regexp(t, regexp.MustCompile(`^gitdiff_proj-1_noss_[0-9a-f]{12}$`), capturedEmptyID)
	emptyWatch := reg.GetWatch(capturedEmptyID)
	require.NotNil(t, emptyWatch)
	assert.False(t, emptyWatch.includeLastTurn)

	// onInitial 失败：移除 watch 并向上抛错
	wsErr := &watcherTestWS{key: "ws-err", userID: "user-2"}
	var failedID string
	initialErr := errors.New("snapshot failed")
	err = reg.AddWatch(wsErr, "proj-err", "sess-err", "summary", true, func(watch gitWatchHandle) (map[string]any, error) {
		failedID = watch.WatchID()
		return nil, initialErr
	})
	assert.ErrorIs(t, err, initialErr)
	assert.Nil(t, reg.GetWatch(failedID))
	assert.Nil(t, watcherTask(reg, "proj-err"))
	reg.mu.Lock()
	_, hasProject := reg.projectWatches["proj-err"]
	_, hasWS := reg.wsWatches["ws-err"]
	reg.mu.Unlock()
	assert.False(t, hasProject)
	assert.False(t, hasWS)

	// onInitial=nil：仅注册，不启动轮询
	watchNil, err := reg.addWatch(ws, "proj-nil", "sess-nil", "summary", false, nil)
	require.NoError(t, err)
	require.NotNil(t, watchNil)
	assert.Nil(t, watcherTask(reg, "proj-nil"))
	assert.False(t, watchNil.includeLastTurn)
}

// TestGitDiffWatcherRegistry_RemoveWatchScopesAndCleanup 验证 unwatch scope、归属校验与清理。
func TestGitDiffWatcherRegistry_RemoveWatchScopesAndCleanup(t *testing.T) {
	reg, _ := newWatcherTestRegistry(t, nil)
	ws1 := &watcherTestWS{key: "ws-1"}
	ws2 := &watcherTestWS{key: "ws-2"}
	status := watcherStatusFixture()

	w1 := addWatcherTestWatch(t, reg, ws1, "proj-1", "sess-1", true)
	w2 := addWatcherTestWatch(t, reg, ws2, "proj-1", "sess-2", true)
	w3 := addWatcherTestWatch(t, reg, ws1, "proj-2", "sess-3", false)

	// 开启 files/detail 并种子指纹
	require.NotNil(t, reg.UpdateFiles(w1.watchID, "current", ws1, "proj-1"))
	reg.SeedFilesFingerprint(w1.watchID, status, "current")
	require.NotNil(t, reg.UpdateDetail(w1.watchID, "current", []string{"/repo/a.txt", "/repo/a.txt", "/repo/b.txt"}, ws1, "proj-1"))
	reg.SeedDetailFingerprint(w1.watchID, status, "current", []string{"/repo/a.txt"})
	oldFilesFp := watcherFilesFingerprint(reg, w1)
	_, detailFiles, oldDetailFp := watcherDetailState(reg, w1)
	assert.ElementsMatch(t, []string{"/repo/a.txt", "/repo/b.txt"}, detailFiles)
	assert.NotEmpty(t, oldFilesFp)

	// scope=files 只清 files
	require.NoError(t, reg.RemoveWatch(w1.watchID, "files", ws1))
	assert.Equal(t, "", watcherFilesSource(reg, w1))
	assert.Equal(t, "", watcherFilesFingerprint(reg, w1))
	detailSource, detailFiles, detailFp := watcherDetailState(reg, w1)
	assert.Equal(t, "current", detailSource)
	assert.ElementsMatch(t, []string{"/repo/a.txt", "/repo/b.txt"}, detailFiles)
	assert.Equal(t, oldDetailFp, detailFp)
	assert.NotNil(t, reg.GetWatch(w1.watchID))

	// scope=detail 只清 detail
	reg.SeedFilesFingerprint(w1.watchID, status, "current")
	require.NotNil(t, reg.UpdateFiles(w1.watchID, "current", ws1, "proj-1"))
	require.NoError(t, reg.RemoveWatch(w1.watchID, "detail", ws1))
	detailSource, detailFiles, detailFp = watcherDetailState(reg, w1)
	assert.Equal(t, "", detailSource)
	assert.Empty(t, detailFiles)
	assert.Equal(t, "", detailFp)
	assert.Equal(t, "current", watcherFilesSource(reg, w1))
	assert.NotNil(t, reg.GetWatch(w1.watchID))

	// 归属校验：ws 不匹配按不存在处理
	require.NoError(t, reg.RemoveWatch(w1.watchID, "all", ws2))
	assert.NotNil(t, reg.GetWatch(w1.watchID))
	assert.Nil(t, reg.UpdateFiles(w1.watchID, "last_turn", ws2, "proj-1"))
	assert.Nil(t, reg.UpdateFiles(w1.watchID, "last_turn", ws1, "proj-other"))
	assert.Nil(t, reg.UpdateDetail(w1.watchID, "last_turn", []string{"/x"}, ws2, "proj-1"))
	assert.Nil(t, reg.UpdateDetail(w1.watchID, "last_turn", []string{"/x"}, ws1, "proj-other"))
	assert.Nil(t, reg.SnapshotFilesState(w1.watchID, ws2, "proj-1"))
	assert.Nil(t, reg.SnapshotFilesState(w1.watchID, ws1, "proj-other"))
	assert.Nil(t, reg.SnapshotDetailState(w1.watchID, ws2, "proj-1"))
	assert.Nil(t, reg.SnapshotDetailState(w1.watchID, ws1, "proj-other"))

	// scope=all：移除 w1；同项目 w2 保留
	require.NoError(t, reg.RemoveWatch(w1.watchID, "all", ws1))
	assert.Nil(t, reg.GetWatch(w1.watchID))
	assert.NotNil(t, reg.GetWatch(w2.watchID))
	assert.NotNil(t, reg.GetWatch(w3.watchID))
	reg.mu.Lock()
	_, w1InWS := reg.wsWatches["ws-1"][w1.watchID]
	_, w3InWS := reg.wsWatches["ws-1"][w3.watchID]
	_, proj1HasW2 := reg.projectWatches["proj-1"][w2.watchID]
	reg.mu.Unlock()
	assert.False(t, w1InWS)
	assert.True(t, w3InWS)
	assert.True(t, proj1HasW2)

	// 不存在的 watch / 未知 scope 幂等
	require.NoError(t, reg.RemoveWatch("missing", "all", ws1))
	require.NoError(t, reg.RemoveWatch(w2.watchID, "unknown", ws2))
	assert.NotNil(t, reg.GetWatch(w2.watchID))

	// cleanup_ws(ws1) 移除 w3，不影响 ws2 的 w2
	reg.CleanupWS(ws1)
	assert.Nil(t, reg.GetWatch(w3.watchID))
	assert.NotNil(t, reg.GetWatch(w2.watchID))
	reg.mu.Lock()
	_, ws1KeyExists := reg.wsWatches["ws-1"]
	_, proj2KeyExists := reg.projectWatches["proj-2"]
	reg.mu.Unlock()
	assert.False(t, ws1KeyExists)
	assert.False(t, proj2KeyExists)

	// cleanup_project 清理 w2 与索引
	reg.CleanupProject("proj-1")
	assert.Nil(t, reg.GetWatch(w2.watchID))
	assert.Equal(t, 0, watcherWatchCount(reg))
	reg.mu.Lock()
	assert.Empty(t, reg.projectWatches)
	assert.Empty(t, reg.wsWatches)
	reg.mu.Unlock()
	reg.CleanupWS(nil)
}

// TestGitDiffWatcherRegistry_UpdateWithRestoreRollback 验证首次快照失败自动回滚。
func TestGitDiffWatcherRegistry_UpdateWithRestoreRollback(t *testing.T) {
	reg, _ := newWatcherTestRegistry(t, nil)
	ws := &watcherTestWS{key: "ws-restore"}
	status := watcherStatusFixture()
	watch := addWatcherTestWatch(t, reg, ws, "proj-1", "sess-1", false)

	// files：初始种子 → 失败更新回滚 → 成功后切换
	reg.SeedFilesFingerprint(watch.watchID, status, "current")
	initialFp := watcherFilesFingerprint(reg, watch)
	require.NotEmpty(t, initialFp)

	snap := reg.SnapshotFilesState(watch.watchID, ws, "proj-1")
	require.NotNil(t, snap)
	require.NotNil(t, reg.UpdateFiles(watch.watchID, "last_turn", ws, "proj-1"))
	reg.RestoreFilesState(watch.watchID, snap, ws)
	assert.Equal(t, "", watcherFilesSource(reg, watch))
	assert.Equal(t, initialFp, watcherFilesFingerprint(reg, watch))

	snapErr := errors.New("snapshot boom")
	updated, err := reg.UpdateFilesWithRestore(watch.watchID, "current", ws, "proj-1", func(w gitWatchHandle) error {
		assert.Equal(t, watch.watchID, w.WatchID())
		return snapErr
	})
	assert.ErrorIs(t, err, snapErr)
	assert.Nil(t, updated)
	assert.Equal(t, "", watcherFilesSource(reg, watch), "失败后应回滚到更新前状态")
	assert.Equal(t, initialFp, watcherFilesFingerprint(reg, watch), "失败后指纹应保留")

	updated, err = reg.UpdateFilesWithRestore(watch.watchID, "current", ws, "proj-1", func(w gitWatchHandle) error { return nil })
	require.NoError(t, err)
	require.NotNil(t, updated)
	assert.Equal(t, "current", watcherFilesSource(reg, watch))
	assert.Equal(t, "", watcherFilesFingerprint(reg, watch))

	// 无回调直接返回更新后 watch
	updated, err = reg.UpdateFilesWithRestore(watch.watchID, "last_turn", ws, "proj-1", nil)
	require.NoError(t, err)
	require.NotNil(t, updated)
	assert.Equal(t, "last_turn", watcherFilesSource(reg, watch))

	// 归属不匹配返回 nil, nil 且不执行回调
	called := false
	updated, err = reg.UpdateFilesWithRestore(watch.watchID, "current", ws, "other-proj", func(w gitWatchHandle) error {
		called = true
		return nil
	})
	require.NoError(t, err)
	assert.Nil(t, updated)
	assert.False(t, called)
	updated, err = reg.UpdateFilesWithRestore("missing-watch", "current", ws, "proj-1", nil)
	require.NoError(t, err)
	assert.Nil(t, updated)

	// detail：种子 → 失败回滚 → 成功切换
	require.NotNil(t, reg.UpdateDetail(watch.watchID, "current", []string{"/repo/a.txt"}, ws, "proj-1"))
	reg.SeedDetailFingerprint(watch.watchID, status, "current", []string{"/repo/a.txt"})
	_, _, initialDetailFp := watcherDetailState(reg, watch)
	require.NotEmpty(t, initialDetailFp)

	snapDetail := reg.SnapshotDetailState(watch.watchID, ws, "proj-1")
	require.NotNil(t, snapDetail)
	require.NotNil(t, reg.UpdateDetail(watch.watchID, "last_turn", []string{"/repo/b.txt"}, ws, "proj-1"))
	reg.RestoreDetailState(watch.watchID, snapDetail, ws)
	detailSource, detailFiles, detailFp := watcherDetailState(reg, watch)
	assert.Equal(t, "current", detailSource)
	assert.ElementsMatch(t, []string{"/repo/a.txt"}, detailFiles)
	assert.Equal(t, initialDetailFp, detailFp)

	updated, err = reg.UpdateDetailWithRestore(watch.watchID, "last_turn", []string{"/repo/b.txt"}, ws, "proj-1", func(w gitWatchHandle) error {
		return snapErr
	})
	assert.ErrorIs(t, err, snapErr)
	assert.Nil(t, updated)
	detailSource, detailFiles, detailFp = watcherDetailState(reg, watch)
	assert.Equal(t, "current", detailSource, "失败后应回滚 detailSource")
	assert.ElementsMatch(t, []string{"/repo/a.txt"}, detailFiles)
	assert.Equal(t, initialDetailFp, detailFp)

	updated, err = reg.UpdateDetailWithRestore(watch.watchID, "last_turn", []string{"/repo/b.txt"}, ws, "proj-1", func(w gitWatchHandle) error {
		assert.Equal(t, watch.watchID, w.WatchID())
		return nil
	})
	require.NoError(t, err)
	require.NotNil(t, updated)
	detailSource, detailFiles, detailFp = watcherDetailState(reg, watch)
	assert.Equal(t, "last_turn", detailSource)
	assert.ElementsMatch(t, []string{"/repo/b.txt"}, detailFiles)
	assert.Equal(t, "", detailFp)

	updated, err = reg.UpdateDetailWithRestore(watch.watchID, "current", []string{"/x"}, ws, "other-proj", nil)
	require.NoError(t, err)
	assert.Nil(t, updated)
	updated, err = reg.UpdateDetailWithRestore("missing-watch", "current", []string{"/x"}, ws, "proj-1", nil)
	require.NoError(t, err)
	assert.Nil(t, updated)
}

// ──────────────────────────── 直接 compute 推送 ────────────────────────────

// TestGitDiffWatcherRegistry_ComputeAndPushSummaryAndFiles 验证 summary/files 事件与抓取请求构造。
func TestGitDiffWatcherRegistry_ComputeAndPushSummaryAndFiles(t *testing.T) {
	status := watcherStatusFixture()
	fetcher := &watcherFetcher{}
	fetcher.setFn(func(request map[string]any) (bool, map[string]any) { return true, status })
	reg, _ := newWatcherTestRegistry(t, fetcher)
	ws := &watcherTestWS{key: "ws-events", userID: " user-1 "}
	watch := addWatcherTestWatch(t, reg, ws, "proj-1", "sess-1", true)
	reg.SeedSummaryFingerprint(watch.watchID, status)

	// ── 初始状态：种子指纹匹配，不推送 ──
	require.NoError(t, reg.computeAndPush("proj-1", reg.getWatchesForProject("proj-1")))
	assert.Empty(t, ws.eventsByName("project.git.diff_changed"))
	reqs := fetcher.requestsSnapshot()
	require.Len(t, reqs, 2, "current + session 两次 fetch")
	assert.Equal(t, "proj-1", reqs[0]["project_id"])
	assert.Nil(t, reqs[0]["session_id"])
	assert.Equal(t, false, reqs[0]["include_files"])
	assert.Equal(t, false, reqs[0]["include_hunks"])
	assert.Equal(t, "user-1", reqs[0]["user_id"])
	assert.Nil(t, reqs[0]["hunk_paths"])
	assert.Equal(t, "sess-1", reqs[1]["session_id"])
	assert.Equal(t, false, reqs[1]["include_files"])
	assert.Nil(t, reqs[1]["hunk_paths"])

	// ── summary 变化：stats 变化 → diff_changed ──
	fetcher.reset()
	statusV2 := watcherStatusFixture()
	statusV2["current"].(map[string]any)["stats"].(map[string]any)["files_changed"] = 2
	statusV2["generated_at"] = 2000
	fetcher.setFn(func(request map[string]any) (bool, map[string]any) { return true, statusV2 })
	require.NoError(t, reg.computeAndPush("proj-1", reg.getWatchesForProject("proj-1")))
	summaries := ws.eventsByName("project.git.diff_changed")
	require.Len(t, summaries, 1)
	payload := summaries[0]
	assert.Equal(t, watch.watchID, payload["watch_id"])
	assert.Equal(t, "proj-1", payload["project_id"])
	assert.Equal(t, "sess-1", payload["session_id"])
	assert.Equal(t, "summary", payload["scope"])
	assert.Equal(t, "summary", payload["change_type"])
	assert.Regexp(t, regexp.MustCompile(`^gitdiff:\d+:[0-9a-f]{8}$`), payload["revision"])
	repo := payload["repo"].(map[string]any)
	assert.Equal(t, map[string]any{
		"is_git":                    true,
		"repo_root":                 "/repo",
		"branch":                    "main",
		"head":                      "abc123",
		"transient":                 false,
		"repo_is_parent_of_project": false,
	}, repo)
	currentEntry := payload["current"].(map[string]any)
	assert.Equal(t, "working_tree", currentEntry["kind"])
	assert.Equal(t, true, currentEntry["is_dirty"])
	assert.Equal(t, false, currentEntry["files_truncated"])
	assert.Equal(t, 200, currentEntry["files_limit"])
	assert.Equal(t, map[string]any{}, currentEntry["files"], "summary 事件 files 必须为空 map")
	assert.Equal(t, map[string]any{"files_changed": 2, "lines_added": 2, "lines_removed": 0}, currentEntry["stats"])
	lastTurnEntry := payload["last_turn"].(map[string]any)
	assert.Equal(t, "conversation_turn", lastTurnEntry["kind"])
	assert.Equal(t, "cs-1", lastTurnEntry["change_set_id"])
	assert.Equal(t, 2, lastTurnEntry["turn_index"])
	assert.Equal(t, "req-1", lastTurnEntry["request_id"])
	assert.Equal(t, "msg-a", lastTurnEntry["assistant_message_id"])
	assert.Equal(t, "msg-u", lastTurnEntry["user_message_id"])
	assert.Equal(t, "completed", lastTurnEntry["status"])
	assert.Equal(t, map[string]any{}, lastTurnEntry["files"])
	assert.Equal(t, statusV2["last_turn"].(map[string]any)["stats"], lastTurnEntry["stats"])
	ws.clearEvents()

	// include_last_turn=false 时 last_turn 固定 nil
	statusV3 := watcherStatusFixture()
	fetcher.reset()
	reg2, _ := newWatcherTestRegistry(t, fetcher)
	ws2 := &watcherTestWS{key: "ws-nolt-2"}
	w2 := addWatcherTestWatch(t, reg2, ws2, "proj-2", "sess-2", false)
	reg2.SeedSummaryFingerprint(w2.watchID, statusV3)
	statusV4 := watcherStatusFixture()
	statusV4["current"].(map[string]any)["stats"].(map[string]any)["files_changed"] = 9
	fetcher.setFn(func(request map[string]any) (bool, map[string]any) { return true, statusV4 })
	require.NoError(t, reg2.computeAndPush("proj-2", reg2.getWatchesForProject("proj-2")))
	ltPayload := waitForWatcherEvent(t, ws2, "project.git.diff_changed", time.Second)
	assert.Nil(t, ltPayload["last_turn"], "include_last_turn=false 时 last_turn 固定为 nil")

	// ── files(current) 订阅：首轮种子不推，变化后推 diff_files_changed（去 hunk） ──
	ws.clearEvents()
	fetcher.reset()
	fetcher.setFn(func(request map[string]any) (bool, map[string]any) { return true, statusV2 })
	updated, err := reg.UpdateFilesWithRestore(watch.watchID, "current", ws, "proj-1", nil)
	require.NoError(t, err)
	require.NotNil(t, updated)
	reg.SeedFilesFingerprint(watch.watchID, statusV2, "current")
	require.NoError(t, reg.computeAndPush("proj-1", []*GitDiffWatch{watch}))
	assert.Empty(t, ws.eventsByName("project.git.diff_files_changed"))
	filesReq := fetcher.requestsSnapshot()[0]
	assert.Equal(t, true, filesReq["include_files"])
	assert.Equal(t, false, filesReq["include_hunks"])
	assert.Nil(t, filesReq["hunk_paths"])

	statusV3Files := watcherStatusFixture()
	statusV3Files["current"].(map[string]any)["stats"].(map[string]any)["files_changed"] = 2
	statusV3Files["current"].(map[string]any)["files"].(map[string]any)["/repo/a.txt"].(map[string]any)["lines_added"] = 7
	fetcher.setFn(func(request map[string]any) (bool, map[string]any) { return true, statusV3Files })
	require.NoError(t, reg.computeAndPush("proj-1", []*GitDiffWatch{watch}))
	filesEvents := ws.eventsByName("project.git.diff_files_changed")
	require.Len(t, filesEvents, 1)
	filesPayload := filesEvents[0]
	assert.Equal(t, watch.watchID, filesPayload["watch_id"])
	assert.Equal(t, "proj-1", filesPayload["project_id"])
	assert.Equal(t, "sess-1", filesPayload["session_id"])
	assert.Equal(t, "current", filesPayload["source"])
	assert.Equal(t, "files", filesPayload["change_type"])
	assert.Regexp(t, regexp.MustCompile(`^gitdiff:\d+:[0-9a-f]{8}$`), filesPayload["revision"])
	_, hasChangeSet := filesPayload["change_set_id"]
	assert.False(t, hasChangeSet, "source=current 不附带 last_turn 元数据")
	filesMap := filesPayload["files"].(map[string]any)
	entry := filesMap["/repo/a.txt"].(map[string]any)
	assert.Equal(t, "/repo/a.txt", entry["file_path"])
	assert.Equal(t, "modified", entry["status"])
	assert.Equal(t, 7, entry["lines_added"])
	assert.Equal(t, []any{}, entry["hunks"], "files 事件必须剥离 hunks")
	ws.clearEvents()

	// ── files(last_turn) 订阅：source 切换、metadata 附带、session fetch 参数 ──
	fetcher.reset()
	_, err = reg.UpdateFilesWithRestore(watch.watchID, "last_turn", ws, "proj-1", nil)
	require.NoError(t, err)
	reg.SeedFilesFingerprint(watch.watchID, statusV3Files, "last_turn")
	require.NoError(t, reg.computeAndPush("proj-1", []*GitDiffWatch{watch}))
	assert.Empty(t, ws.eventsByName("project.git.diff_files_changed"))
	lastTurnReq := fetcher.requestsSnapshot()
	require.Len(t, lastTurnReq, 2)
	assert.Equal(t, false, lastTurnReq[0]["include_files"], "current 仅 last_turn 订阅时无需 files")
	assert.Equal(t, "sess-1", lastTurnReq[1]["session_id"])
	assert.Equal(t, true, lastTurnReq[1]["include_files"])
	assert.Equal(t, false, lastTurnReq[1]["include_hunks"])

	statusV4LT := watcherStatusFixture()
	statusV4LT["last_turn"].(map[string]any)["files"].(map[string]any)["/repo/b.txt"].(map[string]any)["lines_added"] = 4
	statusV4LT["last_turn"].(map[string]any)["change_set_id"] = "cs-2"
	fetcher.setFn(func(request map[string]any) (bool, map[string]any) { return true, statusV4LT })
	require.NoError(t, reg.computeAndPush("proj-1", []*GitDiffWatch{watch}))
	lastTurnEvents := ws.eventsByName("project.git.diff_files_changed")
	require.Len(t, lastTurnEvents, 1)
	ltFilesPayload := lastTurnEvents[0]
	assert.Equal(t, "last_turn", ltFilesPayload["source"])
	assert.Equal(t, "cs-2", ltFilesPayload["change_set_id"])
	assert.Equal(t, 2, ltFilesPayload["turn_index"])
	assert.Equal(t, "msg-a", ltFilesPayload["assistant_message_id"])
	assert.Equal(t, "msg-u", ltFilesPayload["user_message_id"])
	assert.Equal(t, "req-1", ltFilesPayload["request_id"])
	assert.Equal(t, "completed", ltFilesPayload["status"])
	ltEntry := ltFilesPayload["files"].(map[string]any)["/repo/b.txt"].(map[string]any)
	assert.Equal(t, 4, ltEntry["lines_added"])
	assert.Equal(t, []any{}, ltEntry["hunks"])
}

// TestGitDiffWatcherRegistry_ComputeAndPushDetail 验证 detail 指纹与事件 payload。
func TestGitDiffWatcherRegistry_ComputeAndPushDetail(t *testing.T) {
	status := watcherStatusFixture()
	fetcher := &watcherFetcher{}
	fetcher.setFn(func(request map[string]any) (bool, map[string]any) { return true, status })
	reg, _ := newWatcherTestRegistry(t, fetcher)
	ws := &watcherTestWS{key: "ws-detail"}
	watch := addWatcherTestWatch(t, reg, ws, "proj-1", "sess-1", false)
	reg.SeedSummaryFingerprint(watch.watchID, status)

	detailFiles := []string{"/repo/a.txt", "/repo/missing.txt"}
	updated, err := reg.UpdateDetailWithRestore(watch.watchID, "current", detailFiles, ws, "proj-1", nil)
	require.NoError(t, err)
	require.NotNil(t, updated)
	reg.SeedDetailFingerprint(watch.watchID, status, "current", detailFiles)
	require.NoError(t, reg.computeAndPush("proj-1", reg.getWatchesForProject("proj-1")))
	assert.Empty(t, ws.events())

	reqs := fetcher.requestsSnapshot()
	require.Len(t, reqs, 1, "include_last_turn=false 且无 last_turn 订阅，仅 current fetch")
	assert.Nil(t, reqs[0]["session_id"])
	assert.Equal(t, true, reqs[0]["include_files"])
	assert.Equal(t, true, reqs[0]["include_hunks"])
	assert.Equal(t, []string{"/repo/a.txt", "/repo/missing.txt"}, reqs[0]["hunk_paths"])

	// hunk 变化 → 只推 diff_detail_changed
	fetcher.reset()
	statusV2 := watcherStatusFixture()
	statusV2["current"].(map[string]any)["files"].(map[string]any)["/repo/a.txt"].(map[string]any)["hunks"].([]any)[0].(map[string]any)["lines"] = []any{"-old\n", "+brand new\n"}
	fetcher.setFn(func(request map[string]any) (bool, map[string]any) { return true, statusV2 })
	require.NoError(t, reg.computeAndPush("proj-1", reg.getWatchesForProject("proj-1")))
	assert.Empty(t, ws.eventsByName("project.git.diff_changed"))
	assert.Empty(t, ws.eventsByName("project.git.diff_files_changed"))
	detailEvents := ws.eventsByName("project.git.diff_detail_changed")
	require.Len(t, detailEvents, 1)
	detailPayload := detailEvents[0]
	assert.Equal(t, watch.watchID, detailPayload["watch_id"])
	assert.Equal(t, "proj-1", detailPayload["project_id"])
	assert.Equal(t, "sess-1", detailPayload["session_id"])
	assert.Equal(t, "current", detailPayload["source"])
	assert.Equal(t, "detail", detailPayload["change_type"])
	assert.Regexp(t, regexp.MustCompile(`^gitdiff:\d+:[0-9a-f]{8}$`), detailPayload["revision"])
	payloadFiles := detailPayload["files"].(map[string]any)
	require.Len(t, payloadFiles, 2)
	aEntry := payloadFiles["/repo/a.txt"].(map[string]any)
	assert.Equal(t, "/repo/a.txt", aEntry["file_path"])
	hunks := aEntry["hunks"].([]any)
	require.Len(t, hunks, 1)
	assert.Equal(t, []any{"-old\n", "+brand new\n"}, hunks[0].(map[string]any)["lines"])
	missingVal, exists := payloadFiles["/repo/missing.txt"]
	assert.True(t, exists)
	assert.Nil(t, missingVal)
	ws.clearEvents()

	// 未订阅文件变化（保持上一步 hunk）：summary/detail 指纹均不变 → 无事件
	fetcher.reset()
	statusV3 := watcherStatusFixture()
	statusV3["current"].(map[string]any)["files"].(map[string]any)["/repo/a.txt"].(map[string]any)["hunks"].([]any)[0].(map[string]any)["lines"] = []any{"-old\n", "+brand new\n"}
	statusV3["current"].(map[string]any)["files"].(map[string]any)["/repo/other.txt"] = map[string]any{
		"file_path": "/repo/other.txt", "status": "added", "change_type": "added",
		"lines_added": 3, "lines_removed": 0,
		"hunks": []any{map[string]any{"old_start": 0, "old_lines": 0, "new_start": 1, "new_lines": 1, "lines": []any{"+x\n"}}},
	}
	fetcher.setFn(func(request map[string]any) (bool, map[string]any) { return true, statusV3 })
	require.NoError(t, reg.computeAndPush("proj-1", reg.getWatchesForProject("proj-1")))
	assert.Empty(t, ws.events())

	// 切到 last_turn detail：请求参数与事件附带元数据
	fetcher.reset()
	updated, err = reg.UpdateDetailWithRestore(watch.watchID, "last_turn", []string{"/repo/b.txt"}, ws, "proj-1", nil)
	require.NoError(t, err)
	require.NotNil(t, updated)
	reg.SeedDetailFingerprint(watch.watchID, statusV3, "last_turn", []string{"/repo/b.txt"})
	statusV3["last_turn"].(map[string]any)["files"].(map[string]any)["/repo/b.txt"].(map[string]any)["hunks"].([]any)[0].(map[string]any)["lines"] = []any{"+hello v2\n"}
	// 首次 compute 使用 seed 时 statusV3 已变异会触发事件；先恢复与 seed 一致再测无冗余不可行，
	// 因此直接验证变化后的 push 事件。
	require.NoError(t, reg.computeAndPush("proj-1", reg.getWatchesForProject("proj-1")))
	ltDetailEvents := ws.eventsByName("project.git.diff_detail_changed")
	require.Len(t, ltDetailEvents, 1)
	ltDetail := ltDetailEvents[0]
	assert.Equal(t, "last_turn", ltDetail["source"])
	assert.Equal(t, "detail", ltDetail["change_type"])
	assert.Equal(t, "cs-1", ltDetail["change_set_id"])
	assert.Equal(t, 2, ltDetail["turn_index"])
	assert.Equal(t, "req-1", ltDetail["request_id"])
	assert.Equal(t, "msg-a", ltDetail["assistant_message_id"])
	assert.Equal(t, "msg-u", ltDetail["user_message_id"])
	assert.Equal(t, "completed", ltDetail["status"])
	ltDetailFiles := ltDetail["files"].(map[string]any)
	ltEntry := ltDetailFiles["/repo/b.txt"].(map[string]any)
	assert.Equal(t, "/repo/b.txt", ltEntry["file_path"])
	ltReqs := fetcher.requestsSnapshot()
	require.GreaterOrEqual(t, len(ltReqs), 2)
	assert.Equal(t, false, ltReqs[0]["include_files"], "只有 last_turn detail 时 current fetch 不需要 files")
	assert.Equal(t, false, ltReqs[0]["include_hunks"])
	assert.Nil(t, ltReqs[0]["hunk_paths"])
	assert.Equal(t, "sess-1", ltReqs[1]["session_id"])
	assert.Equal(t, true, ltReqs[1]["include_files"])
	assert.Equal(t, true, ltReqs[1]["include_hunks"])
	assert.Nil(t, ltReqs[1]["hunk_paths"], "last_turn detail 不传 hunk_paths")
}

// TestGitDiffWatcherRegistry_ComputeErrorsAndErrorEvent 验证 fetch 失败/结构化错误事件/PROJECT_NOT_FOUND 清理。
func TestGitDiffWatcherRegistry_ComputeErrorsAndErrorEvent(t *testing.T) {
	t.Run("缺少 fetcher", func(t *testing.T) {
		reg, _ := newWatcherTestRegistry(t, nil)
		ws := &watcherTestWS{key: "ws-nofetch"}
		watch := addWatcherTestWatch(t, reg, ws, "proj-1", "sess-1", false)
		err := reg.computeAndPush("proj-1", []*GitDiffWatch{watch})
		var opErr *GitOperationError
		require.ErrorAs(t, err, &opErr)
		require.NotNil(t, opErr.GitError)
		assert.Equal(t, "GIT_COMMAND_FAILED", opErr.GitError.Code)
		assert.Equal(t, "gateway git watch requires the AgentServer diff fetcher", opErr.GitError.Message)
		assert.False(t, opErr.GitError.Retryable)
	})

	t.Run("fetch 失败默认错误码与 retryable", func(t *testing.T) {
		fetcher := &watcherFetcher{}
		fetcher.setFn(func(request map[string]any) (bool, map[string]any) {
			return false, map[string]any{"error": "boom"}
		})
		reg, _ := newWatcherTestRegistry(t, fetcher)
		ws := &watcherTestWS{key: "ws-fail"}
		watch := addWatcherTestWatch(t, reg, ws, "proj-1", "sess-1", false)
		err := reg.computeAndPush("proj-1", []*GitDiffWatch{watch})
		var opErr *GitOperationError
		require.ErrorAs(t, err, &opErr)
		assert.Equal(t, "GIT_COMMAND_FAILED", opErr.GitError.Code)
		assert.Equal(t, "boom", opErr.GitError.Message)
		assert.True(t, opErr.GitError.Retryable, "缺少 retryable 时默认 true")

		reg.pushErrorEvent("proj-1", err)
		events := ws.eventsByName("project.git.error")
		require.Len(t, events, 1)
		ev := events[0]
		assert.Equal(t, watch.watchID, ev["watch_id"])
		assert.Equal(t, "proj-1", ev["project_id"])
		detail := ev["detail"].(map[string]any)
		assert.Equal(t, map[string]any{
			"code":      "GIT_COMMAND_FAILED",
			"message":   "boom",
			"command":   "",
			"exit_code": nil,
			"stdout":    "",
			"stderr":    "",
			"hint":      gitDiffErrorEventHint,
			"retryable": true,
		}, detail)
	})

	t.Run("fetch 失败显式错误码与 retryable=false", func(t *testing.T) {
		fetcher := &watcherFetcher{}
		fetcher.setFn(func(request map[string]any) (bool, map[string]any) {
			return false, map[string]any{"code": "GIT_COMMAND_FAILED", "error": "fatal", "retryable": false}
		})
		reg, _ := newWatcherTestRegistry(t, fetcher)
		ws := &watcherTestWS{key: "ws-fail2"}
		watch := addWatcherTestWatch(t, reg, ws, "proj-1", "sess-1", false)
		err := reg.computeAndPush("proj-1", []*GitDiffWatch{watch})
		var opErr *GitOperationError
		require.ErrorAs(t, err, &opErr)
		assert.Equal(t, "GIT_COMMAND_FAILED", opErr.GitError.Code)
		assert.Equal(t, "fatal", opErr.GitError.Message)
		assert.False(t, opErr.GitError.Retryable)
		reg.pushErrorEvent("proj-1", err)
		ev := ws.eventsByName("project.git.error")
		require.Len(t, ev, 1)
		detail := ev[0]["detail"].(map[string]any)
		assert.Equal(t, false, detail["retryable"])
		assert.Equal(t, "fatal", detail["message"])
	})

	t.Run("fetch 失败缺省消息", func(t *testing.T) {
		fetcher := &watcherFetcher{}
		fetcher.setFn(func(request map[string]any) (bool, map[string]any) {
			return false, map[string]any{}
		})
		reg, _ := newWatcherTestRegistry(t, fetcher)
		ws := &watcherTestWS{key: "ws-fail3"}
		watch := addWatcherTestWatch(t, reg, ws, "proj-1", "sess-1", false)
		err := reg.computeAndPush("proj-1", []*GitDiffWatch{watch})
		var opErr *GitOperationError
		require.ErrorAs(t, err, &opErr)
		assert.Equal(t, gitDiffFetchFailedMessage, opErr.GitError.Message)
	})

	t.Run("通用错误事件兜底", func(t *testing.T) {
		reg, _ := newWatcherTestRegistry(t, nil)
		ws := &watcherTestWS{key: "ws-generic"}
		watch := addWatcherTestWatch(t, reg, ws, "proj-1", "sess-1", false)
		reg.pushErrorEvent("proj-1", errors.New("plain failure"))
		events := ws.eventsByName("project.git.error")
		require.Len(t, events, 1)
		detail := events[0]["detail"].(map[string]any)
		assert.Equal(t, "GIT_COMMAND_FAILED", detail["code"])
		assert.Equal(t, "plain failure", detail["message"])
		assert.Equal(t, "", detail["command"])
		assert.Nil(t, detail["exit_code"])
		assert.Equal(t, "", detail["stdout"])
		assert.Equal(t, "", detail["stderr"])
		assert.Equal(t, gitDiffErrorEventHint, detail["hint"])
		assert.Equal(t, true, detail["retryable"])
		assert.Equal(t, watch.watchID, events[0]["watch_id"])
	})

	t.Run("远端 PROJECT_NOT_FOUND 清理 watcher", func(t *testing.T) {
		fetcher := &watcherFetcher{}
		fetcher.setFn(func(request map[string]any) (bool, map[string]any) {
			return false, map[string]any{"code": "PROJECT_NOT_FOUND", "error": "gone"}
		})
		reg, _ := newWatcherTestRegistry(t, fetcher)
		ws := &watcherTestWS{key: "ws-gone"}
		watch := addWatcherTestWatch(t, reg, ws, "proj-gone", "sess-1", false)
		require.NoError(t, reg.computeAndPush("proj-gone", []*GitDiffWatch{watch}))
		assert.Nil(t, reg.GetWatch(watch.watchID))
		assert.Equal(t, 0, watcherWatchCount(reg))
		reg.mu.Lock()
		_, hasProject := reg.projectWatches["proj-gone"]
		_, hasWS := reg.wsWatches["ws-gone"]
		reg.mu.Unlock()
		assert.False(t, hasProject)
		assert.False(t, hasWS)
	})
}

// TestGitDiffWatcherRegistry_SessionGroupingAndDegrade 验证同 session 共享 fetch 与 last_turn 失败降级。
func TestGitDiffWatcherRegistry_SessionGroupingAndDegrade(t *testing.T) {
	status := watcherStatusFixture()
	fetcher := &watcherFetcher{}
	fetcher.setFn(func(request map[string]any) (bool, map[string]any) { return true, status })
	reg, _ := newWatcherTestRegistry(t, fetcher)
	ws := &watcherTestWS{key: "ws-group", userID: "u-shared"}
	w1 := addWatcherTestWatch(t, reg, ws, "proj-1", "sess-1", true)
	w2 := addWatcherTestWatch(t, reg, ws, "proj-1", "sess-1", true)
	reg.SeedSummaryFingerprint(w1.watchID, status)
	reg.SeedSummaryFingerprint(w2.watchID, status)

	require.NoError(t, reg.computeAndPush("proj-1", reg.getWatchesForProject("proj-1")))
	reqs := fetcher.requestsSnapshot()
	require.Len(t, reqs, 2, "同 session 两 watcher 共享 current + session 两次 fetch")
	assert.Nil(t, reqs[0]["session_id"])
	assert.Equal(t, "sess-1", reqs[1]["session_id"])
	assert.Equal(t, "u-shared", reqs[0]["user_id"])

	// 变化时两个 watcher 都收到事件
	fetcher.reset()
	statusV2 := watcherStatusFixture()
	statusV2["current"].(map[string]any)["stats"].(map[string]any)["files_changed"] = 3
	fetcher.setFn(func(request map[string]any) (bool, map[string]any) { return true, statusV2 })
	require.NoError(t, reg.computeAndPush("proj-1", reg.getWatchesForProject("proj-1")))
	events := ws.eventsByName("project.git.diff_changed")
	require.Len(t, events, 2)
	watchIDs := []string{events[0]["watch_id"].(string), events[1]["watch_id"].(string)}
	assert.ElementsMatch(t, []string{w1.watchID, w2.watchID}, watchIDs)

	// 不同 session：各自独立 session fetch
	ws.clearEvents()
	fetcher.reset()
	reg3, _ := newWatcherTestRegistry(t, fetcher)
	ws3 := &watcherTestWS{key: "ws-group2", userID: "u-3"}
	wA := addWatcherTestWatch(t, reg3, ws3, "proj-3", "sess-A", true)
	wB := addWatcherTestWatch(t, reg3, ws3, "proj-3", "sess-B", true)
	reg3.SeedSummaryFingerprint(wA.watchID, statusV2)
	reg3.SeedSummaryFingerprint(wB.watchID, statusV2)
	require.NoError(t, reg3.computeAndPush("proj-3", reg3.getWatchesForProject("proj-3")))
	reqs = fetcher.requestsSnapshot()
	require.Len(t, reqs, 3, "1 current + 2 session fetch")
	sessionIDs := map[string]bool{}
	for _, req := range reqs {
		if sid, ok := req["session_id"].(string); ok {
			sessionIDs[sid] = true
		} else {
			assert.Nil(t, req["session_id"])
		}
	}
	assert.True(t, sessionIDs["sess-A"])
	assert.True(t, sessionIDs["sess-B"])

	// last_turn 获取失败降级：status["last_turn"]=nil、session_id 保留
	fetcher.reset()
	statusV4 := watcherStatusFixture()
	statusV4["current"].(map[string]any)["stats"].(map[string]any)["files_changed"] = 4
	fetcher.setFn(func(request map[string]any) (bool, map[string]any) {
		if request["session_id"] == "sess-D" {
			return false, map[string]any{"code": "GIT_COMMAND_FAILED", "error": "session failed"}
		}
		return true, statusV4
	})
	reg4, _ := newWatcherTestRegistry(t, fetcher)
	ws4 := &watcherTestWS{key: "ws-degrade"}
	wD := addWatcherTestWatch(t, reg4, ws4, "proj-4", "sess-D", true)
	reg4.SeedSummaryFingerprint(wD.watchID, status)
	require.NoError(t, reg4.computeAndPush("proj-4", reg4.getWatchesForProject("proj-4")))
	payload := waitForWatcherEvent(t, ws4, "project.git.diff_changed", time.Second)
	assert.Nil(t, payload["last_turn"], "last_turn fetch 失败应降级为 nil")
	assert.Equal(t, "sess-D", payload["session_id"])
	currentEntry := payload["current"].(map[string]any)
	assert.Equal(t, map[string]any{"files_changed": 4, "lines_added": 2, "lines_removed": 0}, currentEntry["stats"])
}

// ──────────────────────────── 轮询 / 脏标记 / 清理 ────────────────────────────

// TestGitDiffWatcherRegistry_MarkDirtyWakesPollLoop 验证 mark_dirty 立即唤醒并合并连续唤醒。
func TestGitDiffWatcherRegistry_MarkDirtyWakesPollLoop(t *testing.T) {
	status := watcherStatusFixture()
	var mu sync.Mutex
	current := status
	fetcher := &watcherFetcher{}
	fetcher.setFn(func(request map[string]any) (bool, map[string]any) {
		mu.Lock()
		defer mu.Unlock()
		return true, current
	})
	reg, _ := newWatcherTestRegistry(t, fetcher)
	// 轮询间隔拉长，验证靠 mark_dirty 唤醒而非定时轮询
	reg.pollInterval = 5 * time.Second
	ws := &watcherTestWS{key: "ws-dirty"}
	watch := addWatcherTestWatch(t, reg, ws, "proj-1", "sess-1", false)

	reg.MarkDirty("unknown-project")
	assert.Nil(t, watcherTask(reg, "unknown-project"))

	reg.SeedSummaryFingerprint(watch.watchID, status)
	reg.MarkDirty("proj-1")
	task := watcherTask(reg, "proj-1")
	require.NotNil(t, task)
	// 初始 mark_dirty 会触发立即重算 + 一次等待期唤醒重算
	waitForWatcherCondition(t, time.Second, "initial poll fetches", func() bool { return fetcher.count() >= 2 })
	// 等待轮询进入长间隔等待
	time.Sleep(60 * time.Millisecond)
	assert.Empty(t, ws.events())

	mu.Lock()
	v2 := watcherStatusFixture()
	v2["current"].(map[string]any)["stats"].(map[string]any)["files_changed"] = 6
	current = v2
	mu.Unlock()
	fetcher.reset()
	// 连续多次 mark_dirty 应合并为一次重算
	reg.MarkDirty("proj-1")
	reg.MarkDirty("proj-1")
	reg.MarkDirty("proj-1")
	payload := waitForWatcherEvent(t, ws, "project.git.diff_changed", 700*time.Millisecond)
	time.Sleep(30 * time.Millisecond)
	assert.Equal(t, 6, payload["current"].(map[string]any)["stats"].(map[string]any)["files_changed"])
	assert.Len(t, ws.eventsByName("project.git.diff_changed"), 1)
	// 一次当前重算 + 首次 mark_dirty 唤醒残留不超过 2 次 fetch
	assert.LessOrEqual(t, fetcher.count(), 2)
}

// TestGitDiffWatcherRegistry_CommitInitialFilesAndDetailNoRedundantEvents 验证种子指纹不回推冗余事件与增量事件分类。
func TestGitDiffWatcherRegistry_CommitInitialFilesAndDetailNoRedundantEvents(t *testing.T) {
	v1 := watcherStatusFixture()
	var mu sync.Mutex
	current := v1
	fetcher := &watcherFetcher{}
	fetcher.setFn(func(request map[string]any) (bool, map[string]any) {
		mu.Lock()
		defer mu.Unlock()
		return true, current
	})
	reg, _ := newWatcherTestRegistry(t, fetcher)
	reg.pollInterval = 5 * time.Second
	ws := &watcherTestWS{key: "ws-commit"}

	var watchID string
	err := reg.AddWatch(ws, "proj-1", "sess-1", "summary", false, func(watch gitWatchHandle) (map[string]any, error) {
		watchID = watch.WatchID()
		return v1, nil
	})
	require.NoError(t, err)
	require.NotEmpty(t, watchID)

	// 初始 poll 完成（种子指纹匹配，无事件）
	waitForWatcherCondition(t, time.Second, "initial poll fetches", func() bool { return fetcher.count() >= 2 })
	time.Sleep(60 * time.Millisecond)
	assert.Empty(t, ws.events())

	// 提交 files 首快照：种子指纹 → 无冗余 diff_files_changed
	_, err = reg.UpdateFilesWithRestore(watchID, "current", ws, "proj-1", nil)
	require.NoError(t, err)
	reg.CommitInitialFiles(watchID, v1, "current")
	waitForWatcherCondition(t, time.Second, "poll includes files", func() bool {
		for _, req := range fetcher.requestsSnapshot() {
			if req["include_files"] == true {
				return true
			}
		}
		return false
	})
	time.Sleep(60 * time.Millisecond)
	assert.Empty(t, ws.eventsByName("project.git.diff_files_changed"))

	// 提交 detail 首快照：种子指纹 → 无冗余 diff_detail_changed
	_, err = reg.UpdateDetailWithRestore(watchID, "current", []string{"/repo/a.txt"}, ws, "proj-1", nil)
	require.NoError(t, err)
	reg.CommitInitialDetail(watchID, v1, "current", []string{"/repo/a.txt"})
	waitForWatcherCondition(t, time.Second, "poll includes hunks", func() bool {
		for _, req := range fetcher.requestsSnapshot() {
			if req["include_hunks"] == true {
				return true
			}
		}
		return false
	})
	time.Sleep(60 * time.Millisecond)
	assert.Empty(t, ws.eventsByName("project.git.diff_detail_changed"))

	// 仅 hunk 变化 → 只推 detail 事件
	mu.Lock()
	v2 := watcherStatusFixture()
	v2["current"].(map[string]any)["files"].(map[string]any)["/repo/a.txt"].(map[string]any)["hunks"].([]any)[0].(map[string]any)["lines"] = []any{"-old\n", "+changed\n"}
	current = v2
	mu.Unlock()
	reg.MarkDirty("proj-1")
	waitForWatcherEvent(t, ws, "project.git.diff_detail_changed", 700*time.Millisecond)
	time.Sleep(50 * time.Millisecond)
	assert.Empty(t, ws.eventsByName("project.git.diff_files_changed"))
	assert.Empty(t, ws.eventsByName("project.git.diff_changed"))
	assert.Len(t, ws.eventsByName("project.git.diff_detail_changed"), 1)

	// 仅文件行数/状态变化（保持上一步 hunk）→ 只推 files 事件
	mu.Lock()
	v3 := watcherStatusFixture()
	v3["current"].(map[string]any)["files"].(map[string]any)["/repo/a.txt"].(map[string]any)["lines_added"] = 9
	v3["current"].(map[string]any)["files"].(map[string]any)["/repo/a.txt"].(map[string]any)["hunks"].([]any)[0].(map[string]any)["lines"] = []any{"-old\n", "+changed\n"}
	current = v3
	mu.Unlock()
	reg.MarkDirty("proj-1")
	waitForWatcherEvent(t, ws, "project.git.diff_files_changed", 700*time.Millisecond)
	time.Sleep(50 * time.Millisecond)
	assert.Len(t, ws.eventsByName("project.git.diff_detail_changed"), 1, "hunk 未变不应重复推 detail 事件")
	assert.Len(t, ws.eventsByName("project.git.diff_files_changed"), 1)
	assert.Empty(t, ws.eventsByName("project.git.diff_changed"))

	// stats 变化（保持 hunk 与文件行数）→ 推 summary 事件
	mu.Lock()
	v4 := watcherStatusFixture()
	v4["current"].(map[string]any)["files"].(map[string]any)["/repo/a.txt"].(map[string]any)["lines_added"] = 9
	v4["current"].(map[string]any)["files"].(map[string]any)["/repo/a.txt"].(map[string]any)["hunks"].([]any)[0].(map[string]any)["lines"] = []any{"-old\n", "+changed\n"}
	v4["current"].(map[string]any)["stats"].(map[string]any)["lines_added"] = 42
	current = v4
	mu.Unlock()
	reg.MarkDirty("proj-1")
	waitForWatcherEvent(t, ws, "project.git.diff_changed", 700*time.Millisecond)
	time.Sleep(50 * time.Millisecond)
	assert.Len(t, ws.eventsByName("project.git.diff_changed"), 1)
	assert.Len(t, ws.eventsByName("project.git.diff_detail_changed"), 1)
	assert.Len(t, ws.eventsByName("project.git.diff_files_changed"), 1)
}

// TestGitDiffWatcherRegistry_ErrorBackoffAndStructuralResume 验证结构性错误暂停与 mark_dirty 恢复、瞬时错误退避重试。
func TestGitDiffWatcherRegistry_ErrorBackoffAndStructuralResume(t *testing.T) {
	t.Run("结构性错误暂停并保留 watch", func(t *testing.T) {
		v1 := watcherStatusFixture()
		fetcher := &watcherFetcher{}
		fetcher.setFn(func(request map[string]any) (bool, map[string]any) {
			return false, map[string]any{"code": "NOT_GIT_REPOSITORY", "error": "not a git repo", "retryable": false}
		})
		reg, _ := newWatcherTestRegistry(t, fetcher)
		ws := &watcherTestWS{key: "ws-struct"}
		var watchID string
		err := reg.AddWatch(ws, "proj-1", "sess-1", "summary", false, func(watch gitWatchHandle) (map[string]any, error) {
			watchID = watch.WatchID()
			return v1, nil
		})
		require.NoError(t, err)
		task := watcherTask(reg, "proj-1")
		require.NotNil(t, task)
		errEvent := waitForWatcherEvent(t, ws, "project.git.error", time.Second)
		detail := errEvent["detail"].(map[string]any)
		assert.Equal(t, "NOT_GIT_REPOSITORY", detail["code"])
		assert.Equal(t, "not a git repo", detail["message"])
		assert.Equal(t, false, detail["retryable"])
		waitForTaskDone(t, task, time.Second)
		// watch 保留、任务句柄保留但已结束
		require.NotNil(t, reg.GetWatch(watchID))
		assert.Same(t, task, watcherTask(reg, "proj-1"))
		assert.Equal(t, 1, fetcher.count())

		// 模拟 git init 后：切换为成功响应，mark_dirty 重建任务并推变化事件
		v2 := watcherStatusFixture()
		v2["current"].(map[string]any)["stats"].(map[string]any)["files_changed"] = 4
		fetcher.setFn(func(request map[string]any) (bool, map[string]any) { return true, v2 })
		ws.clearEvents()
		reg.MarkDirty("proj-1")
		newTask := watcherTask(reg, "proj-1")
		require.NotNil(t, newTask)
		assert.NotSame(t, task, newTask, "已完成任务应被替换")
		payload := waitForWatcherEvent(t, ws, "project.git.diff_changed", time.Second)
		assert.Equal(t, map[string]any{"files_changed": 4, "lines_added": 2, "lines_removed": 0},
			payload["current"].(map[string]any)["stats"])
	})

	t.Run("瞬时错误退避后自动重试", func(t *testing.T) {
		v1 := watcherStatusFixture()
		var mu sync.Mutex
		calls := 0
		fetcher := &watcherFetcher{}
		fetcher.setFn(func(request map[string]any) (bool, map[string]any) {
			mu.Lock()
			calls++
			call := calls
			mu.Unlock()
			if call == 1 {
				return false, map[string]any{"code": "GIT_COMMAND_FAILED", "error": "transient"}
			}
			v2 := watcherStatusFixture()
			v2["current"].(map[string]any)["stats"].(map[string]any)["files_changed"] = 8
			return true, v2
		})
		reg, _ := newWatcherTestRegistry(t, fetcher)
		reg.pollInterval = 5 * time.Second
		ws := &watcherTestWS{key: "ws-transient"}
		var watchID string
		err := reg.AddWatch(ws, "proj-1", "sess-1", "summary", false, func(watch gitWatchHandle) (map[string]any, error) {
			watchID = watch.WatchID()
			return v1, nil
		})
		require.NoError(t, err)
		require.NotEmpty(t, watchID)
		errEvent := waitForWatcherEvent(t, ws, "project.git.error", time.Second)
		assert.Equal(t, "transient", errEvent["detail"].(map[string]any)["message"])
		diffEvent := waitForWatcherEvent(t, ws, "project.git.diff_changed", time.Second)
		assert.Equal(t, map[string]any{"files_changed": 8, "lines_added": 2, "lines_removed": 0},
			diffEvent["current"].(map[string]any)["stats"])
		// 轮询任务仍存活
		task := watcherTask(reg, "proj-1")
		require.NotNil(t, task)
		select {
		case <-task.done:
			t.Fatal("瞬时错误不应结束轮询任务")
		default:
		}
		assert.NotNil(t, reg.GetWatch(watchID), "watch 应保留")
	})
}

// TestGitDiffWatcherRegistry_PushFailureThreshold 验证连续推送失败回收与成功重置计数。
func TestGitDiffWatcherRegistry_PushFailureThreshold(t *testing.T) {
	reg, _ := newWatcherTestRegistry(t, nil)
	ws := &watcherTestWS{key: "ws-pushfail"}
	watch := addWatcherTestWatch(t, reg, ws, "proj-1", "sess-1", false)
	seedStatus := watcherStatusFixture()
	seedStatus["current"].(map[string]any)["stats"].(map[string]any)["files_changed"] = 0
	reg.SeedSummaryFingerprint(watch.watchID, seedStatus)

	ws.setWriteErr(errors.New("broken pipe"))
	var fn func(request map[string]any) (bool, map[string]any)
	fetcher := &watcherFetcher{}
	fetcher.setFn(func(request map[string]any) (bool, map[string]any) { return fn(request) })
	reg.SetDiffStatusFetcher(fetcher.fetch)

	computeWithStats := func(filesChanged int) {
		v := watcherStatusFixture()
		v["current"].(map[string]any)["stats"].(map[string]any)["files_changed"] = filesChanged
		fn = func(request map[string]any) (bool, map[string]any) { return true, v }
		require.NoError(t, reg.computeAndPush("proj-1", []*GitDiffWatch{watch}))
	}

	// 失败 1 次：保留
	computeWithStats(1)
	assert.NotNil(t, reg.GetWatch(watch.watchID))
	assert.Equal(t, 1, watcherPushFailures(reg, watch))

	// 成功 1 次：计数重置
	ws.setWriteErr(nil)
	computeWithStats(2)
	assert.NotNil(t, reg.GetWatch(watch.watchID))
	assert.Equal(t, 0, watcherPushFailures(reg, watch))
	require.Len(t, ws.eventsByName("project.git.diff_changed"), 1)

	// 再连续失败 3 次：达到 MAX_PUSH_FAILURES 自动回收
	ws.setWriteErr(errors.New("broken pipe"))
	computeWithStats(3)
	assert.NotNil(t, reg.GetWatch(watch.watchID))
	assert.Equal(t, 1, watcherPushFailures(reg, watch))
	computeWithStats(4)
	assert.NotNil(t, reg.GetWatch(watch.watchID))
	assert.Equal(t, 2, watcherPushFailures(reg, watch))
	computeWithStats(5)
	assert.Nil(t, reg.GetWatch(watch.watchID))
	assert.Equal(t, 0, watcherWatchCount(reg))

	// error 事件推送失败同样计数
	ws2 := &watcherTestWS{key: "ws-pushfail-err"}
	w2 := addWatcherTestWatch(t, reg, ws2, "proj-2", "sess-2", false)
	ws2.setWriteErr(errors.New("broken pipe"))
	for i := 0; i < gitDiffMaxPushFailures; i++ {
		reg.pushErrorEvent("proj-2", errors.New("err"))
	}
	assert.Nil(t, reg.GetWatch(w2.watchID))
}

// TestGitDiffWatcherRegistry_CleanupStopsPollLoopAndShutdown 验证断连清理停止轮询、不影响其他连接与 Shutdown。
func TestGitDiffWatcherRegistry_CleanupStopsPollLoopAndShutdown(t *testing.T) {
	status := watcherStatusFixture()
	fetcher := &watcherFetcher{}
	fetcher.setFn(func(request map[string]any) (bool, map[string]any) { return true, status })
	reg, _ := newWatcherTestRegistry(t, fetcher)
	reg.pollInterval = 30 * time.Millisecond
	wsA := &watcherTestWS{key: "ws-A"}
	wsB := &watcherTestWS{key: "ws-B"}

	var idA, idB string
	require.NoError(t, reg.AddWatch(wsA, "proj-A", "sess-A", "summary", false, func(watch gitWatchHandle) (map[string]any, error) {
		idA = watch.WatchID()
		return status, nil
	}))
	require.NoError(t, reg.AddWatch(wsB, "proj-B", "sess-B", "summary", false, func(watch gitWatchHandle) (map[string]any, error) {
		idB = watch.WatchID()
		return status, nil
	}))
	taskA := watcherTask(reg, "proj-A")
	taskB := watcherTask(reg, "proj-B")
	require.NotNil(t, taskA)
	require.NotNil(t, taskB)
	waitForWatcherCondition(t, time.Second, "both projects fetched", func() bool {
		projects := map[string]bool{}
		for _, req := range fetcher.requestsSnapshot() {
			if pid, ok := req["project_id"].(string); ok {
				projects[pid] = true
			}
		}
		return projects["proj-A"] && projects["proj-B"]
	})

	reg.CleanupWS(wsA)
	assert.Nil(t, reg.GetWatch(idA))
	assert.NotNil(t, reg.GetWatch(idB), "其他连接 watch 不受影响")
	waitForTaskDone(t, taskA, time.Second)
	assert.Nil(t, watcherTask(reg, "proj-A"))
	reg.mu.Lock()
	_, wsAExists := reg.wsWatches["ws-A"]
	_, projAExists := reg.projectWatches["proj-A"]
	reg.mu.Unlock()
	assert.False(t, wsAExists)
	assert.False(t, projAExists)

	// 清理后 proj-A 不再继续轮询（proj-B 仍按 30ms 周期轮询）
	countProject := func(projectID string) int {
		n := 0
		for _, req := range fetcher.requestsSnapshot() {
			if pid, _ := req["project_id"].(string); pid == projectID {
				n++
			}
		}
		return n
	}
	countABefore := countProject("proj-A")
	time.Sleep(90 * time.Millisecond)
	assert.Equal(t, countABefore, countProject("proj-A"), "断连后 proj-A 不应继续轮询")

	// Shutdown 取消所有轮询任务（不删除 watch 映射）
	reg.Shutdown()
	waitForTaskDone(t, taskB, time.Second)
	assert.Nil(t, watcherTask(reg, "proj-B"))
	assert.NotNil(t, reg.GetWatch(idB), "Shutdown 只取消轮询任务")
	countAfterShutdown := fetcher.count()
	time.Sleep(60 * time.Millisecond)
	assert.Equal(t, countAfterShutdown, fetcher.count())
}

// TestGitDiffWatcherRegistry_GlobalSingleton 验证全局单例获取与重置。
func TestGitDiffWatcherRegistry_GlobalSingleton(t *testing.T) {
	ResetGitDiffWatcherRegistry()
	t.Cleanup(ResetGitDiffWatcherRegistry)
	r1 := GetGitDiffWatcherRegistry()
	r2 := GetGitDiffWatcherRegistry()
	require.NotNil(t, r1)
	assert.Same(t, r1, r2)
	ResetGitDiffWatcherRegistry()
	r3 := GetGitDiffWatcherRegistry()
	require.NotNil(t, r3)
	assert.NotSame(t, r1, r3)
}
