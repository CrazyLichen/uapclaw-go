// Git diff 实时监控注册表（轮询 / 指纹 / 脏标记 / 事件推送）。
// Python: gateway/channel_manager/web/git_diff_watcher.py
//
// 职责：
//   - 按 project_id 聚合底层 diff 计算（多 watcher 共享一次 fetch）
//   - 维护每个 watch 的 summary / files / detail 三层指纹
//   - 指纹变化时经 WebChannel.sendEventTo 推送
//     project.git.diff_changed / diff_files_changed / diff_detail_changed / project.git.error
//   - mark_dirty 唤醒轮询立即重算；cleanup_ws / cleanup_project 释放资源
package web

import (
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// ──────────────────────────── 结构体 ────────────────────────────

// GitDiffWatch 单条 diff 监控订阅。
// Python: @dataclass class GitDiffWatch
//
// 同一 watch_id 下维护 summary / files / detail 三套 fingerprint：
//   - summary：当前工作区 + last_turn 的统计信息指纹
//   - files：文件列表指纹（按 files_source 区分 current / last_turn）
//   - detail：已订阅文件的 hunk 内容指纹（按 detail_source + detail_files 区分）
type GitDiffWatch struct {
	// watchID 监控标识
	watchID string
	// projectID 项目标识
	projectID string
	// sessionID 会话标识
	sessionID string
	// ws 所属 /ws/git 连接
	ws gitWatchConn
	// scope 订阅范围（当前仅 summary）
	scope string
	// filesSource 文件列表来源（"" / "current" / "last_turn"）
	filesSource string
	// detailSource 详情来源（"" / "current" / "last_turn"）
	detailSource string
	// detailFiles 已订阅详情的文件集合
	detailFiles map[string]struct{}
	// includeLastTurn 是否监控 last_turn
	includeLastTurn bool
	// lastSummaryFingerprint 最近一次 summary 指纹
	lastSummaryFingerprint string
	// lastFilesFingerprint 最近一次 files 指纹
	lastFilesFingerprint string
	// lastDetailFingerprint 最近一次 detail 指纹
	lastDetailFingerprint string
	// pushFailures 连续推送失败计数（达到阈值后自动回收孤儿 watcher）
	pushFailures int
}

// GitDiffFilesState files 订阅状态快照（首次快照失败回滚用）。
// Python: @dataclass(frozen=True, slots=True) class GitDiffFilesState
type GitDiffFilesState struct {
	// filesSource 文件列表来源
	filesSource string
	// lastFilesFingerprint 文件列表指纹
	lastFilesFingerprint string
}

// GitDiffDetailState detail 订阅状态快照（首次快照失败回滚用）。
// Python: @dataclass(frozen=True, slots=True) class GitDiffDetailState
type GitDiffDetailState struct {
	// detailSource 详情来源
	detailSource string
	// detailFiles 已订阅文件集合
	detailFiles map[string]struct{}
	// lastDetailFingerprint 详情指纹
	lastDetailFingerprint string
}

// GitDiffStatusFetcher diff 状态获取器（经 E2A 转发到目标 AgentServer）。
// Python: diff_status_fetcher(request) -> (ok, payload)
type GitDiffStatusFetcher func(request map[string]any) (bool, map[string]any)

// gitDiffPollTask 单个 project 的后台轮询任务句柄。
// Python: asyncio.Task + 各 watch 的 asyncio.Event；Go 用 stop/wake 通道等价。
type gitDiffPollTask struct {
	// stop 取消信号
	stop chan struct{}
	// wake 脏标记唤醒信号（缓冲 1，合并连续 mark_dirty）
	wake chan struct{}
	// done 任务结束信号
	done chan struct{}
	// stopOnce 保证 stop 只关闭一次
	stopOnce sync.Once
}

// GitDiffWatcherRegistry diff 实时监控注册中心。
// Python: class GitDiffWatcherRegistry
type GitDiffWatcherRegistry struct {
	// mu 保护 watches / 索引映射 / watch 可变字段 / pollTasks
	mu sync.Mutex
	// channel 事件发送通道（WebChannel 实例）
	channel *WebChannel
	// watches watch_id → watch
	watches map[string]*GitDiffWatch
	// wsWatches 连接键 → watch_id 集合
	wsWatches map[string]map[string]struct{}
	// projectWatches project_id → watch_id 集合
	projectWatches map[string]map[string]struct{}
	// pollTasks project_id → 轮询任务句柄
	pollTasks map[string]*gitDiffPollTask
	// diffStatusFetcher diff 状态提供方（nil 时报 GIT_COMMAND_FAILED）
	diffStatusFetcher GitDiffStatusFetcher
	// pollInterval 轮询间隔（默认 2s，测试可注入短周期）
	pollInterval time.Duration
	// debounceDelay mark_dirty 后的合并窗口（默认 0.3s）
	debounceDelay time.Duration
	// errorBackoff 错误退避基数（默认 5s）
	errorBackoff time.Duration
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// gitDiffPollIntervalSec 轮询间隔（秒）：summary 层的默认刷新周期
	// Python: POLL_INTERVAL_SEC = 2.0
	gitDiffPollIntervalSec = 2
	// gitDiffDebounceSec mark_dirty 后的最小 debounce 等待，合并连续 mark_dirty
	// Python: DEBOUNCE_SEC = 0.3
	gitDiffDebounceSec = 300 * time.Millisecond
	// gitDiffErrorBackoffSec Git 命令失败时的退避基数
	// Python: ERROR_BACKOFF_SEC = 5.0
	gitDiffErrorBackoffSec = 5 * time.Second
	// gitDiffMaxPushFailures 连续推送失败阈值，达到后自动回收孤儿 watcher
	// Python: MAX_PUSH_FAILURES = 3
	gitDiffMaxPushFailures = 3
	// gitDiffErrorEventMessage 错误事件默认消息
	gitDiffErrorEventMessage = "监控过程中发生错误"
	// gitDiffErrorEventHint 错误事件默认提示
	gitDiffErrorEventHint = "请刷新项目 Git 状态后重试"
	// gitDiffFetchFailedMessage 远程 fetch 失败默认消息
	gitDiffFetchFailedMessage = "diff fetch failed"
)

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// gitDiffStructuralErrorCodes 结构性错误码：不可重试，watcher 应暂停
	// Python: _STRUCTURAL_ERROR_CODES = frozenset({"NOT_GIT_REPOSITORY", "PROJECT_DIR_MISSING"})
	gitDiffStructuralErrorCodes = map[string]bool{
		"NOT_GIT_REPOSITORY":  true,
		"PROJECT_DIR_MISSING": true,
	}
	// gitDiffRegistryInstance 全局单例
	gitDiffRegistryInstance *GitDiffWatcherRegistry
	// gitDiffRegistryMu 保护全局单例初始化/重置
	gitDiffRegistryMu sync.Mutex
)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewGitDiffWatcherRegistry 创建空的 diff 监控注册表。
// Python: GitDiffWatcherRegistry.__init__
func NewGitDiffWatcherRegistry() *GitDiffWatcherRegistry {
	return &GitDiffWatcherRegistry{
		watches:        make(map[string]*GitDiffWatch),
		wsWatches:      make(map[string]map[string]struct{}),
		projectWatches: make(map[string]map[string]struct{}),
		pollTasks:      make(map[string]*gitDiffPollTask),
		pollInterval:   time.Duration(gitDiffPollIntervalSec) * time.Second,
		debounceDelay:  gitDiffDebounceSec,
		errorBackoff:   gitDiffErrorBackoffSec,
	}
}

// GetGitDiffWatcherRegistry 返回全局单例（首次调用时创建）。
// Python: get_git_diff_watcher_registry
func GetGitDiffWatcherRegistry() *GitDiffWatcherRegistry {
	gitDiffRegistryMu.Lock()
	defer gitDiffRegistryMu.Unlock()
	if gitDiffRegistryInstance == nil {
		gitDiffRegistryInstance = NewGitDiffWatcherRegistry()
	}
	return gitDiffRegistryInstance
}

// ResetGitDiffWatcherRegistry 重置全局单例（仅供测试）。
// Python: reset_git_diff_watcher_registry
func ResetGitDiffWatcherRegistry() {
	gitDiffRegistryMu.Lock()
	old := gitDiffRegistryInstance
	gitDiffRegistryInstance = nil
	gitDiffRegistryMu.Unlock()
	if old != nil {
		old.Shutdown()
	}
}

// WatchID 实现 gitWatchHandle 接口：返回 watch 标识。
func (w *GitDiffWatch) WatchID() string {
	if w == nil {
		return ""
	}
	return w.watchID
}

// SessionID 实现 gitWatchHandle 接口：返回订阅会话 id。
func (w *GitDiffWatch) SessionID() string {
	if w == nil {
		return ""
	}
	return w.sessionID
}

// SetChannel 注入 WebChannel 实例（用于发送事件）。
// Python: GitDiffWatcherRegistry.set_channel
func (r *GitDiffWatcherRegistry) SetChannel(channel *WebChannel) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.channel = channel
}

// SetDiffStatusFetcher 注入 diff 状态获取器，将状态计算委托给目标 AgentServer。
// Python: GitDiffWatcherRegistry.set_diff_status_fetcher
func (r *GitDiffWatcherRegistry) SetDiffStatusFetcher(fetcher GitDiffStatusFetcher) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.diffStatusFetcher = fetcher
}

// AddWatch 注册 summary watch 并执行 onInitial 首次快照回调（实现 gitWatcherRegistry）。
// Python: add_watch（Go 接口收敛为仅返回错误；watch 句柄经 onInitial 回调传入）。
func (r *GitDiffWatcherRegistry) AddWatch(
	ws gitWatchConn,
	projectID, sessionID, scope string,
	includeLastTurn bool,
	onInitial func(watch gitWatchHandle) (map[string]any, error),
) error {
	_, err := r.addWatch(ws, projectID, sessionID, scope, includeLastTurn, onInitial)
	return err
}

// addWatch 注册 watch；返回创建出的 watch 句柄（供内部与同包测试使用）。
func (r *GitDiffWatcherRegistry) addWatch(
	ws gitWatchConn,
	projectID, sessionID, scope string,
	includeLastTurn bool,
	onInitial func(watch gitWatchHandle) (map[string]any, error),
) (*GitDiffWatch, error) {
	// session_id 为空串时强制关闭 include_last_turn。
	effectiveIncludeLastTurn := includeLastTurn && sessionID != ""
	sessionPart := sessionID
	if sessionPart == "" {
		sessionPart = "noss"
	}
	watchID := fmt.Sprintf("gitdiff_%s_%s_%s", projectID, sessionPart, hexUUID()[:12])
	watch := &GitDiffWatch{
		watchID:         watchID,
		projectID:       projectID,
		sessionID:       sessionID,
		ws:              ws,
		scope:           scope,
		includeLastTurn: effectiveIncludeLastTurn,
		detailFiles:     make(map[string]struct{}),
	}
	wsKey := ws.WatchKey()
	r.mu.Lock()
	r.watches[watchID] = watch
	if r.wsWatches[wsKey] == nil {
		r.wsWatches[wsKey] = make(map[string]struct{})
	}
	r.wsWatches[wsKey][watchID] = struct{}{}
	if r.projectWatches[projectID] == nil {
		r.projectWatches[projectID] = make(map[string]struct{})
	}
	r.projectWatches[projectID][watchID] = struct{}{}
	r.mu.Unlock()

	if onInitial == nil {
		// 旧行为：调用方自行 commit。
		return watch, nil
	}

	statusDict, err := onInitial(watch)
	if err != nil {
		// 回调失败：原子移除 watcher，避免泄漏；向上抛让 handler 发送错误响应。
		_ = r.RemoveWatch(watchID, "all", ws)
		return nil, err
	}
	// 成功：seed fingerprint + mark_dirty（Registry 内部完成）。
	r.CommitInitialSummary(watchID, statusDict)
	return watch, nil
}

// RemoveWatch 取消监控（scope：all / files / detail）。实现 gitWatcherRegistry。
// Python: GitDiffWatcherRegistry.remove_watch
func (r *GitDiffWatcherRegistry) RemoveWatch(watchID, scope string, expectedWS gitWatchConn) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	watch := r.watches[watchID]
	if watch == nil {
		return nil
	}
	if expectedWS != nil && watch.ws != expectedWS {
		return nil
	}
	switch scope {
	case "all":
		r.removeWatchInternalLocked(watchID)
	case "files":
		watch.filesSource = ""
		watch.lastFilesFingerprint = ""
	case "detail":
		watch.detailSource = ""
		watch.detailFiles = make(map[string]struct{})
		watch.lastDetailFingerprint = ""
	}
	return nil
}

// UpdateFiles 开启或切换文件列表监控。
// Python: GitDiffWatcherRegistry.update_files
func (r *GitDiffWatcherRegistry) UpdateFiles(
	watchID, source string,
	expectedWS gitWatchConn,
	expectedProjectID string,
) *GitDiffWatch {
	r.mu.Lock()
	defer r.mu.Unlock()
	watch := r.watches[watchID]
	if watch == nil {
		return nil
	}
	if expectedWS != nil && watch.ws != expectedWS {
		return nil
	}
	if watch.projectID != expectedProjectID {
		return nil
	}
	watch.filesSource = source
	watch.lastFilesFingerprint = ""
	return watch
}

// SnapshotFilesState 捕获 files 订阅状态（回滚用）。
// Python: GitDiffWatcherRegistry.snapshot_files_state
func (r *GitDiffWatcherRegistry) SnapshotFilesState(
	watchID string,
	expectedWS gitWatchConn,
	expectedProjectID string,
) *GitDiffFilesState {
	r.mu.Lock()
	defer r.mu.Unlock()
	watch := r.watches[watchID]
	if watch == nil {
		return nil
	}
	if expectedWS != nil && watch.ws != expectedWS {
		return nil
	}
	if watch.projectID != expectedProjectID {
		return nil
	}
	return &GitDiffFilesState{
		filesSource:          watch.filesSource,
		lastFilesFingerprint: watch.lastFilesFingerprint,
	}
}

// RestoreFilesState 恢复 files 订阅状态（首次快照失败回滚用）。
// Python: GitDiffWatcherRegistry.restore_files_state
func (r *GitDiffWatcherRegistry) RestoreFilesState(
	watchID string,
	state *GitDiffFilesState,
	expectedWS gitWatchConn,
) {
	if state == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	watch := r.watches[watchID]
	if watch == nil {
		return
	}
	if expectedWS != nil && watch.ws != expectedWS {
		return
	}
	watch.filesSource = state.filesSource
	watch.lastFilesFingerprint = state.lastFilesFingerprint
}

// UpdateFilesWithRestore 原子地更新 files 订阅，回调失败时自动回滚。
// Python: GitDiffWatcherRegistry.update_files_with_restore
func (r *GitDiffWatcherRegistry) UpdateFilesWithRestore(
	watchID, source string,
	expectedWS gitWatchConn,
	expectedProjectID string,
	onSnapshot func(watch gitWatchHandle) error,
) (gitWatchHandle, error) {
	previousState := r.SnapshotFilesState(watchID, expectedWS, expectedProjectID)
	watch := r.UpdateFiles(watchID, source, expectedWS, expectedProjectID)
	if watch == nil {
		return nil, nil
	}
	if onSnapshot == nil {
		return watch, nil
	}
	if err := onSnapshot(watch); err != nil {
		if previousState != nil {
			r.RestoreFilesState(watchID, previousState, expectedWS)
		}
		return nil, err
	}
	return watch, nil
}

// UpdateDetail 切换文件内容监控对象。
// Python: GitDiffWatcherRegistry.update_detail
func (r *GitDiffWatcherRegistry) UpdateDetail(
	watchID, source string,
	files []string,
	expectedWS gitWatchConn,
	expectedProjectID string,
) *GitDiffWatch {
	r.mu.Lock()
	defer r.mu.Unlock()
	watch := r.watches[watchID]
	if watch == nil {
		return nil
	}
	if expectedWS != nil && watch.ws != expectedWS {
		return nil
	}
	if watch.projectID != expectedProjectID {
		return nil
	}
	watch.detailSource = source
	watch.detailFiles = make(map[string]struct{}, len(files))
	for _, path := range files {
		watch.detailFiles[path] = struct{}{}
	}
	watch.lastDetailFingerprint = ""
	return watch
}

// SnapshotDetailState 捕获 detail 订阅状态（回滚用）。
// Python: GitDiffWatcherRegistry.snapshot_detail_state
func (r *GitDiffWatcherRegistry) SnapshotDetailState(
	watchID string,
	expectedWS gitWatchConn,
	expectedProjectID string,
) *GitDiffDetailState {
	r.mu.Lock()
	defer r.mu.Unlock()
	watch := r.watches[watchID]
	if watch == nil {
		return nil
	}
	if expectedWS != nil && watch.ws != expectedWS {
		return nil
	}
	if watch.projectID != expectedProjectID {
		return nil
	}
	files := make(map[string]struct{}, len(watch.detailFiles))
	for path := range watch.detailFiles {
		files[path] = struct{}{}
	}
	return &GitDiffDetailState{
		detailSource:          watch.detailSource,
		detailFiles:           files,
		lastDetailFingerprint: watch.lastDetailFingerprint,
	}
}

// RestoreDetailState 恢复 detail 订阅状态（首次快照失败回滚用）。
// Python: GitDiffWatcherRegistry.restore_detail_state
func (r *GitDiffWatcherRegistry) RestoreDetailState(
	watchID string,
	state *GitDiffDetailState,
	expectedWS gitWatchConn,
) {
	if state == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	watch := r.watches[watchID]
	if watch == nil {
		return
	}
	if expectedWS != nil && watch.ws != expectedWS {
		return
	}
	watch.detailSource = state.detailSource
	files := make(map[string]struct{}, len(state.detailFiles))
	for path := range state.detailFiles {
		files[path] = struct{}{}
	}
	watch.detailFiles = files
	watch.lastDetailFingerprint = state.lastDetailFingerprint
}

// UpdateDetailWithRestore 原子地更新 detail 订阅，回调失败时自动回滚。
// Python: GitDiffWatcherRegistry.update_detail_with_restore
func (r *GitDiffWatcherRegistry) UpdateDetailWithRestore(
	watchID, source string,
	detailFiles []string,
	expectedWS gitWatchConn,
	expectedProjectID string,
	onSnapshot func(watch gitWatchHandle) error,
) (gitWatchHandle, error) {
	previousState := r.SnapshotDetailState(watchID, expectedWS, expectedProjectID)
	watch := r.UpdateDetail(watchID, source, detailFiles, expectedWS, expectedProjectID)
	if watch == nil {
		return nil, nil
	}
	if onSnapshot == nil {
		return watch, nil
	}
	if err := onSnapshot(watch); err != nil {
		if previousState != nil {
			r.RestoreDetailState(watchID, previousState, expectedWS)
		}
		return nil, err
	}
	return watch, nil
}

// MarkDirty 标记项目 diff 需重算并唤醒轮询。
// 只唤醒仍存在 watcher 的 project；结构性错误暂停后重建轮询任务。
// Python: GitDiffWatcherRegistry.mark_dirty
func (r *GitDiffWatcherRegistry) MarkDirty(projectID string) {
	r.markDirty(projectID, "")
}

// SeedSummaryFingerprint 用首次快照种子 summary fingerprint。
// Python: GitDiffWatcherRegistry.seed_summary_fingerprint
func (r *GitDiffWatcherRegistry) SeedSummaryFingerprint(watchID string, statusDict map[string]any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	watch := r.watches[watchID]
	if watch == nil {
		return
	}
	watch.lastSummaryFingerprint = gitDiffSummaryFingerprint(statusDict, watch.includeLastTurn)
}

// SeedFilesFingerprint 用首次快照种子 files fingerprint。
// Python: GitDiffWatcherRegistry.seed_files_fingerprint
func (r *GitDiffWatcherRegistry) SeedFilesFingerprint(watchID string, statusDict map[string]any, source string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	watch := r.watches[watchID]
	if watch == nil {
		return
	}
	filesDict := extractFilesFromStatus(statusDict, source)
	watch.lastFilesFingerprint = gitDiffFilesFingerprint(filesDict)
}

// SeedDetailFingerprint 用首次快照种子 detail fingerprint。
// Python: GitDiffWatcherRegistry.seed_detail_fingerprint
func (r *GitDiffWatcherRegistry) SeedDetailFingerprint(watchID string, statusDict map[string]any, source string, detailFiles []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	watch := r.watches[watchID]
	if watch == nil {
		return
	}
	filesDict := extractFilesFromStatus(statusDict, source)
	watch.lastDetailFingerprint = gitDiffDetailFingerprint(filesDict, detailFiles)
}

// CommitInitialSummary 提交 summary 首次快照并唤醒轮询。
// Python: GitDiffWatcherRegistry.commit_initial_summary
func (r *GitDiffWatcherRegistry) CommitInitialSummary(watchID string, statusDict map[string]any) {
	r.mu.Lock()
	if _, exists := r.watches[watchID]; !exists {
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()
	r.SeedSummaryFingerprint(watchID, statusDict)
	r.mu.Lock()
	watch := r.watches[watchID]
	var projectID string
	if watch != nil {
		projectID = watch.projectID
	}
	r.mu.Unlock()
	if watch == nil {
		return
	}
	r.markDirty(projectID, watchID)
}

// CommitInitialFiles 提交 files 首次快照并唤醒轮询。
// Python: GitDiffWatcherRegistry.commit_initial_files
func (r *GitDiffWatcherRegistry) CommitInitialFiles(watchID string, statusDict map[string]any, source string) {
	r.mu.Lock()
	if _, exists := r.watches[watchID]; !exists {
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()
	r.SeedFilesFingerprint(watchID, statusDict, source)
	r.mu.Lock()
	watch := r.watches[watchID]
	var projectID string
	if watch != nil {
		projectID = watch.projectID
	}
	r.mu.Unlock()
	if watch == nil {
		return
	}
	r.markDirty(projectID, watchID)
}

// CommitInitialDetail 提交 detail 首次快照并唤醒轮询。
// Python: GitDiffWatcherRegistry.commit_initial_detail
func (r *GitDiffWatcherRegistry) CommitInitialDetail(watchID string, statusDict map[string]any, source string, detailFiles []string) {
	r.mu.Lock()
	if _, exists := r.watches[watchID]; !exists {
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()
	r.SeedDetailFingerprint(watchID, statusDict, source, detailFiles)
	r.mu.Lock()
	watch := r.watches[watchID]
	var projectID string
	if watch != nil {
		projectID = watch.projectID
	}
	r.mu.Unlock()
	if watch == nil {
		return
	}
	r.markDirty(projectID, watchID)
}

// CleanupWS 清理该连接下所有 watcher。实现 gitWatcherRegistry。
// Python: GitDiffWatcherRegistry.cleanup_ws
func (r *GitDiffWatcherRegistry) CleanupWS(ws gitWatchConn) {
	if ws == nil {
		return
	}
	wsKey := ws.WatchKey()
	r.mu.Lock()
	defer r.mu.Unlock()
	watchIDs := make([]string, 0, len(r.wsWatches[wsKey]))
	for wid := range r.wsWatches[wsKey] {
		watchIDs = append(watchIDs, wid)
	}
	delete(r.wsWatches, wsKey)
	for _, watchID := range watchIDs {
		watch := r.watches[watchID]
		if watch == nil {
			continue
		}
		delete(r.watches, watchID)
		pid := watch.projectID
		if pw := r.projectWatches[pid]; pw != nil {
			delete(pw, watchID)
			if len(pw) == 0 {
				delete(r.projectWatches, pid)
				r.cancelPollTaskLocked(pid)
			}
		}
	}
}

// CleanupProject 清理该项目下所有 watcher。
// Python: GitDiffWatcherRegistry.cleanup_project
func (r *GitDiffWatcherRegistry) CleanupProject(projectID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	watchIDs := make([]string, 0, len(r.projectWatches[projectID]))
	for wid := range r.projectWatches[projectID] {
		watchIDs = append(watchIDs, wid)
	}
	for _, watchID := range watchIDs {
		watch := r.watches[watchID]
		if watch == nil {
			continue
		}
		delete(r.watches, watchID)
		if watch.ws != nil {
			wsKey := watch.ws.WatchKey()
			if wsSet := r.wsWatches[wsKey]; wsSet != nil {
				delete(wsSet, watchID)
				if len(wsSet) == 0 {
					delete(r.wsWatches, wsKey)
				}
			}
		}
	}
	delete(r.projectWatches, projectID)
	r.cancelPollTaskLocked(projectID)
}

// Shutdown 取消所有轮询任务，释放后台资源（供单例重置/进程退出时调用）。
// Python: GitDiffWatcherRegistry.shutdown
func (r *GitDiffWatcherRegistry) Shutdown() {
	r.mu.Lock()
	defer r.mu.Unlock()
	projectIDs := make([]string, 0, len(r.pollTasks))
	for projectID := range r.pollTasks {
		projectIDs = append(projectIDs, projectID)
	}
	for _, projectID := range projectIDs {
		r.cancelPollTaskLocked(projectID)
	}
}

// GetWatch 返回指定 watch 句柄（nil 表示不存在）。
func (r *GitDiffWatcherRegistry) GetWatch(watchID string) *GitDiffWatch {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.watches[watchID]
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// markDirty 唤醒项目轮询（watchID 仅对齐 Python 签名，当前不使用）。
func (r *GitDiffWatcherRegistry) markDirty(projectID, _ string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.projectWatches[projectID]) == 0 {
		return
	}
	task := r.ensurePollTaskLocked(projectID)
	if task != nil {
		select {
		case task.wake <- struct{}{}:
		default:
		}
	}
}

// removeWatchInternalLocked 从所有索引中移除 watcher（调用方需持锁）。
// Python: GitDiffWatcherRegistry._remove_watch_internal
func (r *GitDiffWatcherRegistry) removeWatchInternalLocked(watchID string) *GitDiffWatch {
	watch := r.watches[watchID]
	if watch == nil {
		return nil
	}
	delete(r.watches, watchID)
	if watch.ws != nil {
		wsKey := watch.ws.WatchKey()
		if wsSet := r.wsWatches[wsKey]; wsSet != nil {
			delete(wsSet, watchID)
			if len(wsSet) == 0 {
				delete(r.wsWatches, wsKey)
			}
		}
	}
	pid := watch.projectID
	if pw := r.projectWatches[pid]; pw != nil {
		delete(pw, watchID)
		if len(pw) == 0 {
			delete(r.projectWatches, pid)
			r.cancelPollTaskLocked(pid)
		}
	}
	return watch
}

// ensurePollTaskLocked 确保该 project 的轮询任务已启动（调用方需持锁）。
// Python: GitDiffWatcherRegistry._ensure_poll_task
func (r *GitDiffWatcherRegistry) ensurePollTaskLocked(projectID string) *gitDiffPollTask {
	if existing := r.pollTasks[projectID]; existing != nil {
		select {
		case <-existing.done:
			// 已完成的任务清理后重新创建
			delete(r.pollTasks, projectID)
		default:
			return existing
		}
	}
	task := &gitDiffPollTask{
		stop: make(chan struct{}),
		wake: make(chan struct{}, 1),
		done: make(chan struct{}),
	}
	r.pollTasks[projectID] = task
	go r.pollLoop(projectID, task)
	return task
}

// cancelPollTaskLocked 取消并移除该 project 的轮询任务（调用方需持锁）。
// Python: GitDiffWatcherRegistry._cancel_poll_task
func (r *GitDiffWatcherRegistry) cancelPollTaskLocked(projectID string) {
	task := r.pollTasks[projectID]
	if task == nil {
		return
	}
	delete(r.pollTasks, projectID)
	task.stopOnce.Do(func() {
		close(task.stop)
	})
}

// getWatchesForProject 获取该 project 的所有活跃 watcher 快照。
// Python: GitDiffWatcherRegistry._get_watches_for_project
func (r *GitDiffWatcherRegistry) getWatchesForProject(projectID string) []*GitDiffWatch {
	r.mu.Lock()
	defer r.mu.Unlock()
	ids := r.projectWatches[projectID]
	if len(ids) == 0 {
		return nil
	}
	result := make([]*GitDiffWatch, 0, len(ids))
	for wid := range ids {
		if watch := r.watches[wid]; watch != nil {
			result = append(result, watch)
		}
	}
	return result
}

// pollLoop 每个 project_id 一个轮询任务，共享 diff 计算。
// Python: GitDiffWatcherRegistry._poll_loop
func (r *GitDiffWatcherRegistry) pollLoop(projectID string, task *gitDiffPollTask) {
	defer close(task.done)
	logger.Debug(logComponent).
		Str("project_id", projectID).
		Msg("[GitDiffWatcher] poll loop started")

	consecutiveErrors := 0
	for {
		watches := r.getWatchesForProject(projectID)
		if len(watches) == 0 {
			logger.Debug(logComponent).
				Str("project_id", projectID).
				Msg("[GitDiffWatcher] no watches, exiting poll loop")
			return
		}
		err := r.computeAndPush(projectID, watches)
		if err != nil {
			var opErr *GitOperationError
			if errors.As(err, &opErr) && opErr != nil && opErr.GitError != nil {
				errCode := opErr.GitError.Code
				if gitDiffStructuralErrorCodes[errCode] {
					r.pushErrorEvent(projectID, err)
					logger.Info(logComponent).
						Str("code", errCode).
						Str("project_id", projectID).
						Msg("[GitDiffWatcher] structural error, pausing poll loop (watches kept, will resume on mark_dirty)")
					return
				}
			}
			consecutiveErrors++
			backoff := time.Duration(consecutiveErrors) * r.errorBackoff
			maxBackoff := r.errorBackoff * 3
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
			logger.Warn(logComponent).
				Str("project_id", projectID).
				Int("count", consecutiveErrors).
				Err(err).
				Msg("[GitDiffWatcher] poll loop error")
			r.pushErrorEvent(projectID, err)
			select {
			case <-time.After(backoff):
			case <-task.stop:
				logger.Debug(logComponent).
					Str("project_id", projectID).
					Msg("[GitDiffWatcher] poll loop cancelled")
				return
			}
			continue
		}
		consecutiveErrors = 0

		// 等待：wake 唤醒或轮询间隔超时（task.stop 取消）
		timer := time.NewTimer(r.pollInterval)
		woke := false
		select {
		case <-task.wake:
			woke = true
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		case <-timer.C:
		case <-task.stop:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			logger.Debug(logComponent).
				Str("project_id", projectID).
				Msg("[GitDiffWatcher] poll loop cancelled")
			return
		}
		if woke {
			// debounce：被 wake 唤醒时短暂等待合并连续 mark_dirty
			select {
			case <-time.After(r.debounceDelay):
			case <-task.stop:
				logger.Debug(logComponent).
					Str("project_id", projectID).
					Msg("[GitDiffWatcher] poll loop cancelled")
				return
			}
			// consume pending wake，确保下一轮只计算一次
			select {
			case <-task.wake:
			default:
			}
		}
	}
}

// computeAndPush 计算 diff 并对变化的 watcher 推送事件。
// Python: GitDiffWatcherRegistry._compute_and_push
func (r *GitDiffWatcherRegistry) computeAndPush(projectID string, watches []*GitDiffWatch) error {
	r.mu.Lock()
	fetcher := r.diffStatusFetcher
	r.mu.Unlock()
	if fetcher == nil {
		return &GitOperationError{GitError: &GitError{
			Code:      "GIT_COMMAND_FAILED",
			Message:   "gateway git watch requires the AgentServer diff fetcher",
			Retryable: false,
		}}
	}
	return r.computeAndPushRemote(projectID, watches, fetcher)
}

// computeAndPushRemote 经注入的 diff 状态获取器计算 diff 并推送。
// Python: GitDiffWatcherRegistry._compute_and_push_remote
func (r *GitDiffWatcherRegistry) computeAndPushRemote(
	projectID string,
	watches []*GitDiffWatch,
	fetcher GitDiffStatusFetcher,
) error {
	currentNeedFiles := false
	currentDetailFileSet := make(map[string]struct{})
	for _, watch := range watches {
		filesSource, detailSource, detailFiles := r.watchFilesDetailState(watch)
		if filesSource == "current" || (detailSource == "current" && len(detailFiles) > 0) {
			currentNeedFiles = true
		}
		if detailSource == "current" && len(detailFiles) > 0 {
			for _, path := range detailFiles {
				currentDetailFileSet[path] = struct{}{}
			}
		}
	}
	currentDetailFiles := make([]string, 0, len(currentDetailFileSet))
	for path := range currentDetailFileSet {
		currentDetailFiles = append(currentDetailFiles, path)
	}
	sort.Strings(currentDetailFiles)
	currentNeedHunks := len(currentDetailFiles) > 0

	userID := r.resolveWatchUserID(watches)
	currentRequest := map[string]any{
		"project_id":    projectID,
		"session_id":    nil,
		"include_files": currentNeedFiles,
		"include_hunks": currentNeedHunks,
		"hunk_paths":    nil,
		"user_id":       userID,
	}
	if len(currentDetailFiles) > 0 {
		currentRequest["hunk_paths"] = currentDetailFiles
	}
	ok, currentStatus := fetcher(currentRequest)
	if !ok {
		errorCode := "GIT_COMMAND_FAILED"
		if rawCode := gitPyGet(currentStatus, "code", nil); gitPyTruthy(rawCode) {
			errorCode = gitStr(rawCode)
		}
		if errorCode == "PROJECT_NOT_FOUND" {
			// 远端项目已删除/隐藏：回收 Gateway 侧桥接 watcher
			logger.Debug(logComponent).
				Str("project_id", projectID).
				Msg("[GitDiffWatcher] remote project gone, cleaning watches")
			r.CleanupProject(projectID)
			return nil
		}
		message := gitDiffFetchFailedMessage
		if rawMessage := gitPyGet(currentStatus, "error", nil); gitPyTruthy(rawMessage) {
			message = gitStr(rawMessage)
		}
		retryable := gitPyTruthy(gitPyGet(currentStatus, "retryable", true))
		return &GitOperationError{GitError: &GitError{
			Code:      errorCode,
			Message:   message,
			Retryable: retryable,
		}}
	}

	generatedAt := any(0)
	if currentStatus != nil {
		if v, exists := currentStatus["generated_at"]; exists {
			generatedAt = v
		}
	}
	revision := gitDiffBuildRevision("gitdiff", gitDiffFingerprint(projectID, generatedAt))

	// 按 session_id 分组（保持首次出现顺序，对应 Python dict 插入序）
	sessionOrder := make([]string, 0)
	sessionGroups := make(map[string][]*GitDiffWatch)
	for _, watch := range watches {
		sessionID := watch.sessionID
		if _, exists := sessionGroups[sessionID]; !exists {
			sessionOrder = append(sessionOrder, sessionID)
		}
		sessionGroups[sessionID] = append(sessionGroups[sessionID], watch)
	}

	for _, sessionID := range sessionOrder {
		groupWatches := sessionGroups[sessionID]
		lastTurnNeedFiles := false
		lastTurnNeedHunks := false
		groupNeedsLastTurn := false
		for _, watch := range groupWatches {
			filesSource, detailSource, detailFiles := r.watchFilesDetailState(watch)
			if filesSource == "last_turn" || (detailSource == "last_turn" && len(detailFiles) > 0) {
				lastTurnNeedFiles = true
			}
			if detailSource == "last_turn" && len(detailFiles) > 0 {
				lastTurnNeedHunks = true
			}
			if r.watchIncludeLastTurn(watch) || filesSource == "last_turn" || detailSource == "last_turn" {
				groupNeedsLastTurn = true
			}
		}

		statusDict := currentStatus
		if statusDict == nil {
			statusDict = map[string]any{}
		}
		if sessionID != "" && groupNeedsLastTurn {
			ok, sessionStatus := fetcher(map[string]any{
				"project_id":    projectID,
				"session_id":    sessionID,
				"include_files": lastTurnNeedFiles,
				"include_hunks": lastTurnNeedHunks,
				"hunk_paths":    nil,
				"user_id":       userID,
			})
			if ok {
				statusDict = sessionStatus
				if statusDict == nil {
					statusDict = map[string]any{}
				}
			} else {
				// last_turn 获取失败：降级为仅 current（last_turn=None）
				degraded := make(map[string]any, len(currentStatus)+2)
				for k, v := range currentStatus {
					degraded[k] = v
				}
				degraded["session_id"] = sessionID
				degraded["last_turn"] = nil
				statusDict = degraded
			}
		}

		for _, watch := range groupWatches {
			summaryFP := gitDiffSummaryFingerprint(statusDict, r.watchIncludeLastTurn(watch))
			if r.updateSummaryFingerprint(watch, summaryFP) {
				r.pushDiffChanged(watch, statusDict, summaryFP, revision)
			}

			filesSource, detailSource, detailFiles := r.watchFilesDetailState(watch)
			if filesSource != "" {
				filesDict := extractFilesFromStatus(statusDict, filesSource)
				filesFP := gitDiffFilesFingerprint(filesDict)
				if r.updateFilesFingerprint(watch, filesFP) {
					r.pushFilesChanged(watch, statusDict, filesDict, filesFP, revision)
				}
			}

			if detailSource != "" && len(detailFiles) > 0 {
				filesDict := extractFilesFromStatus(statusDict, detailSource)
				detailFP := gitDiffDetailFingerprint(filesDict, detailFiles)
				if r.updateDetailFingerprint(watch, detailFP) {
					r.pushDetailChanged(watch, statusDict, filesDict, detailFP, revision)
				}
			}
		}
	}
	return nil
}

// resolveWatchUserID 返回该项目 watcher 的路由 user_id（取首个非空连接级 user_id）。
// Python: GitDiffWatcherRegistry._resolve_watch_user_id
func (r *GitDiffWatcherRegistry) resolveWatchUserID(watches []*GitDiffWatch) any {
	r.mu.Lock()
	channel := r.channel
	r.mu.Unlock()
	if channel == nil {
		return nil
	}
	for _, watch := range watches {
		if watch.ws == nil {
			continue
		}
		uid := strings.TrimSpace(watch.ws.ConnectionUserID())
		if uid != "" {
			return uid
		}
	}
	return nil
}

// watchFilesDetailState 读取 watch 的 files/detail 动态状态快照。
func (r *GitDiffWatcherRegistry) watchFilesDetailState(watch *GitDiffWatch) (string, string, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	filesSource := watch.filesSource
	detailSource := watch.detailSource
	detailFiles := make([]string, 0, len(watch.detailFiles))
	for path := range watch.detailFiles {
		detailFiles = append(detailFiles, path)
	}
	return filesSource, detailSource, detailFiles
}

// watchIncludeLastTurn 读取 watch 的 includeLastTurn（创建后不变）。
func (r *GitDiffWatcherRegistry) watchIncludeLastTurn(watch *GitDiffWatch) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return watch.includeLastTurn
}

// updateSummaryFingerprint 比较并更新 summary 指纹，返回是否变化。
func (r *GitDiffWatcherRegistry) updateSummaryFingerprint(watch *GitDiffWatch, fingerprint string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if watch.lastSummaryFingerprint == fingerprint {
		return false
	}
	watch.lastSummaryFingerprint = fingerprint
	return true
}

// updateFilesFingerprint 比较并更新 files 指纹，返回是否变化。
func (r *GitDiffWatcherRegistry) updateFilesFingerprint(watch *GitDiffWatch, fingerprint string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if watch.lastFilesFingerprint == fingerprint {
		return false
	}
	watch.lastFilesFingerprint = fingerprint
	return true
}

// updateDetailFingerprint 比较并更新 detail 指纹，返回是否变化。
func (r *GitDiffWatcherRegistry) updateDetailFingerprint(watch *GitDiffWatch, fingerprint string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if watch.lastDetailFingerprint == fingerprint {
		return false
	}
	watch.lastDetailFingerprint = fingerprint
	return true
}

// pushDiffChanged 推送 project.git.diff_changed 事件。
// Python: GitDiffWatcherRegistry._push_diff_changed
func (r *GitDiffWatcherRegistry) pushDiffChanged(
	watch *GitDiffWatch,
	statusDict map[string]any,
	fingerprint, revision string,
) {
	r.mu.Lock()
	channel := r.channel
	r.mu.Unlock()
	if channel == nil {
		return
	}
	repo, _ := statusDict["repo"].(map[string]any)
	if repo == nil {
		repo = map[string]any{}
	}
	var current map[string]any
	if rawCurrent, exists := statusDict["current"]; exists {
		if m, ok := rawCurrent.(map[string]any); ok && len(m) > 0 {
			current = m
		}
	}
	var lastTurn map[string]any
	if r.watchIncludeLastTurn(watch) {
		if rawLastTurn, exists := statusDict["last_turn"]; exists {
			if m, ok := rawLastTurn.(map[string]any); ok && len(m) > 0 {
				lastTurn = m
			}
		}
	}
	payloadRevision := revision
	if payloadRevision == "" {
		payloadRevision = gitDiffBuildRevision("gitdiff", fingerprint)
	}
	var currentEntry any
	if current != nil {
		entry := buildSummaryEntry(current)
		if entry == nil {
			entry = map[string]any{}
		}
		currentEntry = entry
	}
	var lastTurnEntry any
	if lastTurn != nil {
		if entry := buildTurnSummaryEntry(lastTurn); entry != nil {
			lastTurnEntry = entry
		}
	}
	payload := map[string]any{
		"watch_id":    watch.watchID,
		"project_id":  watch.projectID,
		"session_id":  watch.sessionID,
		"scope":       "summary",
		"change_type": "summary",
		"revision":    payloadRevision,
		"repo": map[string]any{
			"is_git":                    gitPyGet(repo, "is_git", false),
			"repo_root":                 gitPyGet(repo, "repo_root", nil),
			"branch":                    gitPyGet(repo, "branch", nil),
			"head":                      gitPyGet(repo, "head", nil),
			"transient":                 gitPyGet(repo, "transient", false),
			"repo_is_parent_of_project": gitPyGet(repo, "repo_is_parent_of_project", false),
		},
		"current":   currentEntry,
		"last_turn": lastTurnEntry,
	}
	r.sendWatchEvent(watch, "project.git.diff_changed", payload, "diff_changed")
}

// pushFilesChanged 推送 project.git.diff_files_changed 事件。
// Python: GitDiffWatcherRegistry._push_files_changed
func (r *GitDiffWatcherRegistry) pushFilesChanged(
	watch *GitDiffWatch,
	statusDict map[string]any,
	filesDict map[string]any,
	fingerprint, revision string,
) {
	r.mu.Lock()
	channel := r.channel
	source := watch.filesSource
	r.mu.Unlock()
	if channel == nil {
		return
	}
	payloadRevision := revision
	if payloadRevision == "" {
		payloadRevision = gitDiffBuildRevision("gitdiff", fingerprint)
	}
	payload := map[string]any{
		"watch_id":    watch.watchID,
		"project_id":  watch.projectID,
		"session_id":  watch.sessionID,
		"source":      source,
		"change_type": "files",
		"revision":    payloadRevision,
		"files":       fileMapToDictNoHunks(filesDict),
	}
	if source == "last_turn" {
		for k, v := range gitDiffLastTurnEventMetadata(statusDict) {
			payload[k] = v
		}
	}
	r.sendWatchEvent(watch, "project.git.diff_files_changed", payload, "files_changed")
}

// pushDetailChanged 推送 project.git.diff_detail_changed 事件。
// Python: GitDiffWatcherRegistry._push_detail_changed
func (r *GitDiffWatcherRegistry) pushDetailChanged(
	watch *GitDiffWatch,
	statusDict map[string]any,
	filesDict map[string]any,
	fingerprint, revision string,
) {
	r.mu.Lock()
	channel := r.channel
	source := watch.detailSource
	detailFiles := make([]string, 0, len(watch.detailFiles))
	for path := range watch.detailFiles {
		detailFiles = append(detailFiles, path)
	}
	r.mu.Unlock()
	if channel == nil {
		return
	}
	detailMap := make(map[string]any)
	if len(filesDict) > 0 {
		for _, path := range detailFiles {
			entry, exists := filesDict[path]
			if !exists {
				detailMap[path] = nil
				continue
			}
			if entryMap, ok := entry.(map[string]any); ok {
				detailMap[path] = entryMap
			} else {
				detailMap[path] = nil
			}
		}
	}
	payloadRevision := revision
	if payloadRevision == "" {
		payloadRevision = gitDiffBuildRevision("gitdiff", fingerprint)
	}
	payload := map[string]any{
		"watch_id":    watch.watchID,
		"project_id":  watch.projectID,
		"session_id":  watch.sessionID,
		"source":      source,
		"change_type": "detail",
		"revision":    payloadRevision,
		"files":       detailMap,
	}
	if source == "last_turn" {
		for k, v := range gitDiffLastTurnEventMetadata(statusDict) {
			payload[k] = v
		}
	}
	r.sendWatchEvent(watch, "project.git.diff_detail_changed", payload, "detail_changed")
}

// sendWatchEvent 发送 watch 事件；成功重置失败计数，失败计入并在达阈值后回收 watch。
func (r *GitDiffWatcherRegistry) sendWatchEvent(watch *GitDiffWatch, event string, payload map[string]any, label string) {
	r.mu.Lock()
	channel := r.channel
	r.mu.Unlock()
	if channel == nil {
		return
	}
	if err := channel.sendEventTo(watch.ws, event, payload); err != nil {
		logger.Debug(logComponent).
			Str("watch_id", watch.watchID).
			Err(err).
			Msgf("[GitDiffWatcher] push %s failed", label)
		r.onPushFailure(watch)
		return
	}
	r.mu.Lock()
	watch.pushFailures = 0
	r.mu.Unlock()
}

// onPushFailure 推送失败计数；连续失败达到阈值后回收 watcher。
// Python: GitDiffWatcherRegistry._on_push_failure
func (r *GitDiffWatcherRegistry) onPushFailure(watch *GitDiffWatch) {
	r.mu.Lock()
	defer r.mu.Unlock()
	watch.pushFailures++
	if watch.pushFailures < gitDiffMaxPushFailures {
		return
	}
	logger.Info(logComponent).
		Str("watch_id", watch.watchID).
		Int("push_failures", watch.pushFailures).
		Msg("[GitDiffWatcher] removing watch after consecutive push failures")
	r.removeWatchInternalLocked(watch.watchID)
}

// pushErrorEvent 推送 project.git.error 事件。
// Python: GitDiffWatcherRegistry._push_error_event
func (r *GitDiffWatcherRegistry) pushErrorEvent(projectID string, exc error) {
	r.mu.Lock()
	channel := r.channel
	r.mu.Unlock()
	if channel == nil {
		return
	}
	watches := r.getWatchesForProject(projectID)
	detail := gitDiffErrorEventDetail(exc)
	for _, watch := range watches {
		payload := map[string]any{
			"watch_id":   watch.watchID,
			"project_id": projectID,
			"detail":     detail,
		}
		if err := channel.sendEventTo(watch.ws, "project.git.error", payload); err != nil {
			r.onPushFailure(watch)
			continue
		}
		r.mu.Lock()
		watch.pushFailures = 0
		r.mu.Unlock()
	}
}

// ──────────────────────────── 纯函数辅助 ────────────────────────────

// gitDiffFingerprint 对任意可序列化部分计算稳定指纹（MD5，对齐 Python json.dumps 格式）。
// Python: _fingerprint(*parts)
func gitDiffFingerprint(parts ...any) string {
	payload := gitDiffPythonJSON(parts)
	sum := md5.Sum([]byte(payload))
	return hex.EncodeToString(sum[:])
}

// gitDiffSummaryFingerprint summary 层指纹：repo 元信息 + current/last_turn 统计 + dirty 状态。
// Python: _summary_fingerprint
func gitDiffSummaryFingerprint(statusDict map[string]any, includeLastTurn bool) string {
	repo := map[string]any{}
	if rawRepo, exists := statusDict["repo"]; exists {
		if m, ok := rawRepo.(map[string]any); ok {
			repo = m
		}
	}
	var current map[string]any
	if rawCurrent, exists := statusDict["current"]; exists {
		if m, ok := rawCurrent.(map[string]any); ok && len(m) > 0 {
			current = m
		}
	}
	var lastTurn map[string]any
	if rawLastTurn, exists := statusDict["last_turn"]; exists {
		if m, ok := rawLastTurn.(map[string]any); ok && len(m) > 0 {
			lastTurn = m
		}
	}
	var curStats any
	var curIsDirty any
	if current != nil {
		if v, exists := current["stats"]; exists {
			curStats = v
		}
		if v, exists := current["is_dirty"]; exists {
			curIsDirty = v
		}
	}
	var ltStats any
	if lastTurn != nil && includeLastTurn {
		if v, exists := lastTurn["stats"]; exists {
			ltStats = v
		}
	}
	return gitDiffFingerprint(
		gitPyGet(repo, "is_git", nil),
		gitPyGet(repo, "repo_root", nil),
		gitPyGet(repo, "branch", nil),
		gitPyGet(repo, "head", nil),
		gitPyGet(repo, "transient", nil),
		curIsDirty,
		curStats,
		ltStats,
	)
}

// gitDiffFilesFingerprint 文件列表层指纹：覆盖文件路径、状态、行数统计（不含 hunk）。
// Python: _files_fingerprint
func gitDiffFilesFingerprint(filesDict map[string]any) string {
	if len(filesDict) == 0 {
		return "empty"
	}
	type fileFingerprintItem struct {
		path    string
		status  string
		added   int
		removed int
	}
	items := make([]fileFingerprintItem, 0, len(filesDict))
	for _, entry := range filesDict {
		entryMap, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		items = append(items, fileFingerprintItem{
			path:    gitStr(gitPyGet(entryMap, "file_path", "")),
			status:  gitStr(gitPyGet(entryMap, "status", "")),
			added:   gitPyInt(gitFalsyToZero(gitPyGet(entryMap, "lines_added", 0))),
			removed: gitPyInt(gitFalsyToZero(gitPyGet(entryMap, "lines_removed", 0))),
		})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].path != items[j].path {
			return items[i].path < items[j].path
		}
		if items[i].status != items[j].status {
			return items[i].status < items[j].status
		}
		if items[i].added != items[j].added {
			return items[i].added < items[j].added
		}
		return items[i].removed < items[j].removed
	})
	encoded := make([]any, 0, len(items))
	for _, item := range items {
		encoded = append(encoded, []any{item.path, item.status, item.added, item.removed})
	}
	return gitDiffFingerprint(encoded)
}

// gitDiffDetailFingerprint 详情层指纹：仅覆盖已订阅文件的 hunk 内容。
// Python: _detail_fingerprint
func gitDiffDetailFingerprint(filesDict map[string]any, detailFiles []string) string {
	// Python set(detail_files) 语义：去重后排序
	seen := make(map[string]struct{}, len(detailFiles))
	paths := make([]string, 0, len(detailFiles))
	for _, path := range detailFiles {
		if _, exists := seen[path]; exists {
			continue
		}
		seen[path] = struct{}{}
		paths = append(paths, path)
	}
	sort.Strings(paths)
	if len(filesDict) == 0 || len(paths) == 0 {
		return "empty"
	}
	items := make([]any, 0, len(paths))
	for _, path := range paths {
		entry := filesDict[path]
		entryMap, isMap := entry.(map[string]any)
		if !isMap || entry == nil {
			items = append(items, []any{path, "missing"})
			continue
		}
		hunks, _ := entryMap["hunks"].([]any)
		hunkSigs := make([]string, 0)
		for _, rawHunk := range hunks {
			hunk, ok := rawHunk.(map[string]any)
			if !ok {
				continue
			}
			sig := fmt.Sprintf("%s:%s:%s:%s:%s",
				gitStr(gitPyGet(hunk, "old_start", 0)),
				gitStr(gitPyGet(hunk, "old_lines", 0)),
				gitStr(gitPyGet(hunk, "new_start", 0)),
				gitStr(gitPyGet(hunk, "new_lines", 0)),
				gitDiffJoinLines(gitPyGet(hunk, "lines", nil)),
			)
			hunkSigs = append(hunkSigs, sig)
		}
		items = append(items, []any{path, strings.Join(hunkSigs, "|")})
	}
	return gitDiffFingerprint(items)
}

// gitDiffBuildRevision 构造 revision 字符串（prefix:unix:fingerprint前8位）。
// Python: _build_revision
func gitDiffBuildRevision(prefix, fingerprint string) string {
	ts := time.Now().Unix()
	short := "00000000"
	if fingerprint != "" {
		if len(fingerprint) >= 8 {
			short = fingerprint[:8]
		} else {
			short = fingerprint
		}
	}
	return fmt.Sprintf("%s:%d:%s", prefix, ts, short)
}

// gitDiffJoinLines 拼接 hunk lines（Python ”.join(h.get('lines', []) or [])）。
func gitDiffJoinLines(raw any) string {
	switch lines := raw.(type) {
	case nil:
		return ""
	case string:
		return lines
	case []string:
		return strings.Join(lines, "")
	case []any:
		var b strings.Builder
		for _, item := range lines {
			if s, ok := item.(string); ok {
				b.WriteString(s)
			}
		}
		return b.String()
	default:
		return ""
	}
}

// gitDiffLastTurnEventMetadata 提取 last_turn 稳定绑定元数据。
// Python: GitDiffWatcherRegistry._last_turn_event_metadata
func gitDiffLastTurnEventMetadata(statusDict map[string]any) map[string]any {
	lastTurn, ok := statusDict["last_turn"].(map[string]any)
	if !ok {
		return map[string]any{}
	}
	return map[string]any{
		"change_set_id":        gitPyGet(lastTurn, "change_set_id", ""),
		"turn_index":           gitPyGet(lastTurn, "turn_index", 0),
		"assistant_message_id": gitPyGet(lastTurn, "assistant_message_id", ""),
		"user_message_id":      gitPyGet(lastTurn, "user_message_id", ""),
		"request_id":           gitPyGet(lastTurn, "request_id", ""),
		"status":               gitPyGet(lastTurn, "status", "completed"),
	}
}

// gitDiffErrorEventDetail 构造 project.git.error 事件的 detail 字典。
// Python: GitDiffWatcherRegistry._push_error_event 内 _attr / detail 组装。
func gitDiffErrorEventDetail(exc error) map[string]any {
	var gitErr *GitError
	var opErr *GitOperationError
	if errors.As(exc, &opErr) && opErr != nil {
		gitErr = opErr.GitError
	}
	attr := func(name string, defaultValue any) any {
		var val any
		if gitErr != nil {
			switch name {
			case "code":
				if gitErr.Code != "" {
					val = gitErr.Code
				}
			case "command":
				if gitErr.Command != "" {
					val = gitErr.Command
				}
			case "exit_code":
				if gitErr.ExitCode != nil {
					val = *gitErr.ExitCode
				}
			case "stdout":
				if gitErr.Stdout != "" {
					val = gitErr.Stdout
				}
			case "stderr":
				if gitErr.Stderr != "" {
					val = gitErr.Stderr
				}
			case "hint":
				if gitErr.Hint != "" {
					val = gitErr.Hint
				}
			case "retryable":
				// Python False 不等于 None/""：显式保留 false
				val = gitErr.Retryable
			}
		}
		if s, ok := val.(string); ok && s == "" {
			val = nil
		}
		if val == nil {
			return defaultValue
		}
		return val
	}
	message := ""
	if exc != nil {
		message = exc.Error()
	}
	if message == "" {
		message = gitDiffErrorEventMessage
	}
	return map[string]any{
		"code":      attr("code", "GIT_COMMAND_FAILED"),
		"message":   message,
		"command":   attr("command", ""),
		"exit_code": attr("exit_code", nil),
		"stdout":    attr("stdout", ""),
		"stderr":    attr("stderr", ""),
		"hint":      attr("hint", gitDiffErrorEventHint),
		"retryable": gitPyBool(attr("retryable", true)),
	}
}

// gitDiffPythonJSON 按 Python json.dumps(sort_keys=True, ensure_ascii=False) 风格序列化。
func gitDiffPythonJSON(v any) string {
	switch val := v.(type) {
	case nil:
		return "null"
	case bool:
		if val {
			return "true"
		}
		return "false"
	case string:
		return gitDiffPythonJSONString(val)
	case int:
		return strconv.Itoa(val)
	case int8:
		return strconv.FormatInt(int64(val), 10)
	case int16:
		return strconv.FormatInt(int64(val), 10)
	case int32:
		return strconv.FormatInt(int64(val), 10)
	case int64:
		return strconv.FormatInt(val, 10)
	case uint:
		return strconv.FormatUint(uint64(val), 10)
	case uint8:
		return strconv.FormatUint(uint64(val), 10)
	case uint16:
		return strconv.FormatUint(uint64(val), 10)
	case uint32:
		return strconv.FormatUint(uint64(val), 10)
	case uint64:
		return strconv.FormatUint(val, 10)
	case float64:
		return gitDiffPythonFloat(val)
	case float32:
		return gitDiffPythonFloat(float64(val))
	case []any:
		parts := make([]string, 0, len(val))
		for _, item := range val {
			parts = append(parts, gitDiffPythonJSON(item))
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case []string:
		parts := make([]string, 0, len(val))
		for _, item := range val {
			parts = append(parts, gitDiffPythonJSONString(item))
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case map[string]any:
		if len(val) == 0 {
			return "{}"
		}
		keys := make([]string, 0, len(val))
		for key := range val {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, key := range keys {
			parts = append(parts, gitDiffPythonJSONString(key)+": "+gitDiffPythonJSON(val[key]))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	default:
		return gitDiffPythonJSONString(gitDiffPyStr(v))
	}
}

// gitDiffPythonJSONString 按 Python json.dumps(ensure_ascii=False) 规则转义字符串。
func gitDiffPythonJSONString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r >= 0 && r < 0x20 {
				b.WriteString(fmt.Sprintf(`\u%04x`, r))
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// gitDiffPythonFloat 对齐 Python float repr（整数值保留 .0）。
func gitDiffPythonFloat(f float64) string {
	if math.IsNaN(f) {
		return "NaN"
	}
	if math.IsInf(f, 1) {
		return "Infinity"
	}
	if math.IsInf(f, -1) {
		return "-Infinity"
	}
	text := strconv.FormatFloat(f, 'g', -1, 64)
	if !strings.ContainsAny(text, ".eE") {
		text += ".0"
	}
	return text
}

// gitDiffPyStr 对齐 Python str(value)（float 保留 .0 语义）。
func gitDiffPyStr(v any) string {
	if f, ok := v.(float64); ok {
		return gitDiffPythonFloat(f)
	}
	if f, ok := v.(float32); ok {
		return gitDiffPythonFloat(float64(f))
	}
	return gitStr(v)
}
