// /ws/git 路由的消息分发与首次快照构造。
// Python: gateway/channel_manager/web/git_ws_handler.py
//
// 职责：
//   - 处理 /ws/git 连接的消息循环
//   - 分发 diff_watch / diff_files_watch / diff_detail_watch / diff_unwatch 请求
//   - 首次响应通过 channel.send_response 返回快照
//   - 后续变化由 GitDiffWatcherRegistry 通过 channel.sendEventTo 推送
//   - 转发 project.git.discard_turn_changes / redo_turn_changes 并做 busy 校验
package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/wswrite"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/routing"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// gitWatchConn /ws/git 一侧连接（读帧 + 写帧 + registry 身份键 + 连接级 user_id）。
// Python: ws 对象 duck typing；Go 用窄接口承载 handler 所需能力。
type gitWatchConn interface {
	wsSender
	// ReadMessage 读取一条文本帧
	ReadMessage() (messageType int, p []byte, err error)
	// ConnectionUserID 返回连接级 user_id（query user_id 或 X-User-Id 头）
	ConnectionUserID() string
	// WatchKey 返回连接身份键（Python id(ws)，供 registry 建索引与断连清理）
	WatchKey() string
}

// gitWatchHandle handler 可见的 watch 句柄（registry 注册后传入回调）。
// Python: GitDiffWatch（watch_id / session_id 两字段被 handler 读取）。
type gitWatchHandle interface {
	// WatchID 返回 watch 标识
	WatchID() string
	// SessionID 返回订阅会话 id
	SessionID() string
}

// gitWatcherRegistry /ws/git watcher 注册表（Task 29 *GitDiffWatcherRegistry 实现）。
// Python: GitDiffWatcherRegistry 中 handler 直接调用的方法子集。
type gitWatcherRegistry interface {
	// AddWatch 注册 summary watch 并执行 onInitial 首次快照回调
	AddWatch(
		ws gitWatchConn,
		projectID, sessionID, scope string,
		includeLastTurn bool,
		onInitial func(watch gitWatchHandle) (map[string]any, error),
	) error
	// UpdateFilesWithRestore 切换 files 监控；watch 不存在返回 nil, nil
	UpdateFilesWithRestore(
		watchID, source string,
		expectedWS gitWatchConn,
		expectedProjectID string,
		onSnapshot func(watch gitWatchHandle) error,
	) (gitWatchHandle, error)
	// UpdateDetailWithRestore 切换 detail 监控；watch 不存在返回 nil, nil
	UpdateDetailWithRestore(
		watchID, source string,
		detailFiles []string,
		expectedWS gitWatchConn,
		expectedProjectID string,
		onSnapshot func(watch gitWatchHandle) error,
	) (gitWatchHandle, error)
	// CommitInitialFiles 提交 files 首次快照并种子指纹
	CommitInitialFiles(watchID string, statusDict map[string]any, source string)
	// CommitInitialDetail 提交 detail 首次快照并种子指纹
	CommitInitialDetail(watchID string, statusDict map[string]any, source string, detailFiles []string)
	// RemoveWatch 按 scope（all/files/detail）取消监控
	RemoveWatch(watchID, scope string, expectedWS gitWatchConn) error
	// MarkDirty 标记项目 diff 需重算并唤醒轮询
	MarkDirty(projectID string)
	// CleanupWS 连接断开清理该连接的全部 watch
	CleanupWS(ws gitWatchConn)
	// CleanupProject 项目移除后清理该项目的全部 watch
	CleanupProject(projectID string)
}

// GitDiffWebSocketHandler /ws/git socket 的消息分发与推送。
// Python: class GitDiffWebSocketHandler
type GitDiffWebSocketHandler struct {
	// channel 所属 WebChannel
	channel *WebChannel
	// registry watcher 注册表
	registry gitWatcherRegistry
}

// gitWSConn /ws/git 生产连接实现（包装 gorilla 连接）。
type gitWSConn struct {
	// conn 底层 WebSocket 连接
	conn *websocket.Conn
	// userID 连接级 user_id
	userID string
	// watchKey 连接身份键
	watchKey string
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// gitWSMethodDiffWatch 订阅 diff summary 监控
	gitWSMethodDiffWatch = "project.git.diff_watch"
	// gitWSMethodDiffFilesWatch 订阅变更文件列表
	gitWSMethodDiffFilesWatch = "project.git.diff_files_watch"
	// gitWSMethodDiffDetailWatch 订阅具体文件 diff 内容
	gitWSMethodDiffDetailWatch = "project.git.diff_detail_watch"
	// gitWSMethodDiffUnwatch 取消监控
	gitWSMethodDiffUnwatch = "project.git.diff_unwatch"
	// gitWSMethodDiscardTurnChanges 撤销本轮代码修改
	gitWSMethodDiscardTurnChanges = "project.git.discard_turn_changes"
	// gitWSMethodRedoTurnChanges 重新应用本轮被撤销的代码修改
	gitWSMethodRedoTurnChanges = "project.git.redo_turn_changes"
	// gitWSBadRequestCode 请求参数错误码
	gitWSBadRequestCode = "BAD_REQUEST"
	// gitWSNotFoundCode watch 不存在错误码
	gitWSNotFoundCode = "NOT_FOUND"
	// gitWSSessionBusyCode 会话忙碌错误码
	gitWSSessionBusyCode = "SESSION_BUSY"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// gitWSValidSources /ws/git 支持的 source 取值。
// Python: _VALID_SOURCES
var gitWSValidSources = map[string]bool{
	"current":   true,
	"last_turn": true,
}

// gitWSValidUnwatchScopes /ws/git 支持的 unwatch scope 取值。
// Python: _VALID_UNWATCH_SCOPES
var gitWSValidUnwatchScopes = map[string]bool{
	"all":    true,
	"files":  true,
	"detail": true,
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewGitDiffWebSocketHandler 创建 /ws/git 消息处理器。
// Python: GitDiffWebSocketHandler(channel, registry)
func NewGitDiffWebSocketHandler(channel *WebChannel, registry gitWatcherRegistry) *GitDiffWebSocketHandler {
	return &GitDiffWebSocketHandler{channel: channel, registry: registry}
}

// WriteJSON 写出一帧（实现 wsSender）。
func (c *gitWSConn) WriteJSON(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return wswrite.Write(c.conn, data)
}

// ReadMessage 读取一条消息（实现 gitWatchConn）。
func (c *gitWSConn) ReadMessage() (int, []byte, error) {
	return c.conn.ReadMessage()
}

// ConnectionUserID 返回连接级 user_id（实现 gitWatchConn）。
func (c *gitWSConn) ConnectionUserID() string {
	return c.userID
}

// WatchKey 返回连接身份键（实现 gitWatchConn）。
func (c *gitWSConn) WatchKey() string {
	return c.watchKey
}

// HandleConnection 处理 /ws/git 连接的消息循环。
// 断连清理由调用方（web_connect.go）在 finally 中等价执行 registry.CleanupWS。
// Python: GitDiffWebSocketHandler.handle_connection
func (h *GitDiffWebSocketHandler) HandleConnection(ws gitWatchConn, parsedQuery map[string]string) {
	defer func() {
		if r := recover(); r != nil {
			logger.Debug(logComponent).
				Str("panic", fmt.Sprintf("%v", r)).
				Msg("[GitWS] connection loop ended")
		}
	}()
	for {
		_, raw, err := ws.ReadMessage()
		if err != nil {
			logger.Debug(logComponent).Err(err).Msg("[GitWS] connection loop ended")
			return
		}
		h.handleMessage(ws, raw)
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// handleMessage 解析并分发单条消息。
// Python: GitDiffWebSocketHandler._handle_message
func (h *GitDiffWebSocketHandler) handleMessage(ws gitWatchConn, raw []byte) {
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		h.channel.sendResponse(ws, "", false, nil, "invalid json", gitWSBadRequestCode)
		return
	}
	data, ok := parsed.(map[string]any)
	if !ok {
		h.channel.sendResponse(ws, "", false, nil, "invalid request", gitWSBadRequestCode)
		return
	}

	reqType := data["type"]
	reqID, reqIDIsStr := data["id"].(string)
	method, methodIsStr := data["method"].(string)
	if reqType != "req" || !reqIDIsStr || !methodIsStr {
		id := ""
		if reqIDIsStr {
			id = reqID
		}
		h.channel.sendResponse(ws, id, false, nil, "invalid request", gitWSBadRequestCode)
		return
	}
	params, ok := data["params"].(map[string]any)
	if !ok {
		params = map[string]any{}
	}

	switch method {
	case gitWSMethodDiffWatch:
		h.handleDiffWatch(ws, reqID, params)
	case gitWSMethodDiffFilesWatch:
		h.handleDiffFilesWatch(ws, reqID, params)
	case gitWSMethodDiffDetailWatch:
		h.handleDiffDetailWatch(ws, reqID, params)
	case gitWSMethodDiffUnwatch:
		h.handleDiffUnwatch(ws, reqID, params)
	case gitWSMethodDiscardTurnChanges:
		h.handleDiscardTurnChanges(ws, reqID, params)
	case gitWSMethodRedoTurnChanges:
		h.handleRedoTurnChanges(ws, reqID, params)
	default:
		h.channel.sendResponse(ws, reqID, false, nil, "unknown method: "+method, gitWSBadRequestCode)
	}
}

// sendGitError 发送 Git 结构化错误响应（委托 project_git.sendGitErrorResponse）。
// Python: GitDiffWebSocketHandler._send_git_error_response
func (h *GitDiffWebSocketHandler) sendGitError(ws gitWatchConn, reqID string, err error) {
	sendGitErrorResponse(h.channel, ws, reqID, err)
}

// raiseDiffStatusError 将首次快照失败结果转为携带结构化 code 的错误。
// Python: GitDiffWebSocketHandler._raise_diff_status_error
func raiseDiffStatusError(statusDict map[string]any) error {
	message := "diff status failed"
	if raw, exists := statusDict["error"]; exists && gitPyTruthy(raw) {
		message = gitStr(raw)
	}
	code := strings.TrimSpace(gitStrOrEmpty(statusDict["code"]))
	if code == "" {
		return errors.New(message)
	}
	return &GitOperationError{GitError: &GitError{Code: code, Message: message}}
}

// fetchDiffStatusViaE2A 经 E2A 从 AgentServer 获取项目 diff 状态。
// Python: GitDiffWebSocketHandler._fetch_diff_status_via_e2a
func (h *GitDiffWebSocketHandler) fetchDiffStatusViaE2A(
	ws gitWatchConn,
	projectID, sessionID string,
	includeFiles, includeHunks bool,
	hunkPaths []string,
) (bool, map[string]any) {
	return routing.FetchGitDiffStatus(
		h.channel.agentClient,
		projectID,
		sessionID,
		includeFiles,
		includeHunks,
		hunkPaths,
		ws.ConnectionUserID(),
		"web",
	)
}

// proxyTurnMutation 转发 turn 改动写方法（busy 校验 + 成功后 mark_dirty）。
// Python: GitDiffWebSocketHandler._proxy_turn_mutation
func (h *GitDiffWebSocketHandler) proxyTurnMutation(
	ws gitWatchConn,
	reqID string,
	params map[string]any,
	reqMethod string,
	busyError string,
) {
	sessionID := strings.TrimSpace(gitStrOrEmpty(params["session_id"]))
	if sessionID != "" && h.channel.isSessionBusy(sessionID) {
		h.channel.sendResponse(ws, reqID, false, nil, busyError, gitWSSessionBusyCode)
		return
	}
	projectID := strings.TrimSpace(gitStrOrEmpty(params["project_id"]))
	connectionUserID := ws.ConnectionUserID()

	onDone := func(ok bool, payload map[string]any) {
		// 成功或"已发生局部变更的失败"（discard/redo 部分恢复）都唤醒 watcher，
		// 让前端立即重算 diff；完全失败的请求无需唤醒。
		if ok || gitPyTruthy(payload["partial"]) {
			h.registry.MarkDirty(projectID)
		}
	}
	routing.ProxyUnaryRequest(routing.ProxyUnaryRequestOptions{
		Channel:              h.channel,
		AgentClient:          h.channel.agentClient,
		WS:                   ws,
		ReqID:                reqID,
		Params:               params,
		SessionID:            sessionID,
		UserID:               connectionUserID,
		ReqMethod:            reqMethod,
		Label:                reqMethod,
		PreserveErrorPayload: true,
		OnDone:               onDone,
	})
}

// handleDiffWatch 订阅 diff summary 监控。
// Python: GitDiffWebSocketHandler._handle_diff_watch
func (h *GitDiffWebSocketHandler) handleDiffWatch(ws gitWatchConn, reqID string, params map[string]any) {
	projectID := strings.TrimSpace(gitStrOrEmpty(params["project_id"]))
	sessionID := strings.TrimSpace(gitStrOrEmpty(params["session_id"]))
	scope := strings.TrimSpace(gitStrOrEmpty(params["scope"]))
	if scope == "" {
		scope = "summary"
	}
	if scope != "summary" {
		h.channel.sendResponse(ws, reqID, false, nil,
			fmt.Sprintf("invalid scope: %s, only 'summary' is supported", scope), gitWSBadRequestCode)
		return
	}
	includeLastTurn := parseGitBoolParam(params, "include_last_turn", true)

	onInitial := func(watch gitWatchHandle) (map[string]any, error) {
		// 与轮询路径对齐：只在 include_last_turn 时传 session_id。
		sessionIDForStatus := ""
		if includeLastTurn {
			sessionIDForStatus = sessionID
		}
		ok, statusDict := h.fetchDiffStatusViaE2A(ws, projectID, sessionIDForStatus, false, false, nil)
		if !ok {
			return nil, raiseDiffStatusError(statusDict)
		}
		snapshot := buildSummarySnapshot(watch.WatchID(), statusDict, includeLastTurn)
		h.channel.sendResponse(ws, reqID, true, snapshot, "", "")
		return statusDict, nil
	}
	if err := h.registry.AddWatch(ws, projectID, sessionID, "summary", includeLastTurn, onInitial); err != nil {
		h.sendGitError(ws, reqID, err)
	}
}

// parseGitBoolParam 解析布尔参数：接受 bool 或字符串 true/false。
// Python: GitDiffWebSocketHandler._parse_bool_param
func parseGitBoolParam(params map[string]any, key string, defaultValue bool) bool {
	raw, exists := params[key]
	if !exists || raw == nil {
		return defaultValue
	}
	if b, ok := raw.(bool); ok {
		return b
	}
	text := strings.ToLower(strings.TrimSpace(gitStr(raw)))
	switch text {
	case "true", "1", "yes":
		return true
	case "false", "0", "no":
		return false
	default:
		return defaultValue
	}
}

// buildSummarySnapshot 构造 diff_watch 首次响应 payload。
// Python: GitDiffWebSocketHandler._build_summary_snapshot
func buildSummarySnapshot(watchID string, statusDict map[string]any, includeLastTurn bool) map[string]any {
	repo, _ := statusDict["repo"].(map[string]any)
	if repo == nil {
		repo = map[string]any{}
	}
	current, _ := statusDict["current"].(map[string]any)
	var lastTurn map[string]any
	if includeLastTurn {
		lastTurn, _ = statusDict["last_turn"].(map[string]any)
	}
	return map[string]any{
		"watch_id": watchID,
		"scope":    "summary",
		"snapshot": map[string]any{
			"project_id": gitPyGet(statusDict, "project_id", ""),
			"session_id": gitPyGet(statusDict, "session_id", nil),
			"repo": map[string]any{
				"is_git":                    gitPyGet(repo, "is_git", false),
				"repo_root":                 gitPyGet(repo, "repo_root", nil),
				"branch":                    gitPyGet(repo, "branch", nil),
				"head":                      gitPyGet(repo, "head", nil),
				"transient":                 gitPyGet(repo, "transient", false),
				"repo_is_parent_of_project": gitPyGet(repo, "repo_is_parent_of_project", false),
			},
			"current":   buildSummaryEntry(current),
			"last_turn": buildTurnSummaryEntry(lastTurn),
			"revision":  fmt.Sprintf("gitdiff:%d:init", time.Now().Unix()),
		},
	}
}

// handleDiffFilesWatch 订阅变更文件列表。
// Python: GitDiffWebSocketHandler._handle_diff_files_watch
func (h *GitDiffWebSocketHandler) handleDiffFilesWatch(ws gitWatchConn, reqID string, params map[string]any) {
	projectID := strings.TrimSpace(gitStrOrEmpty(params["project_id"]))
	watchID := strings.TrimSpace(gitStrOrEmpty(params["watch_id"]))
	source := strings.TrimSpace(gitStrOrEmpty(params["source"]))

	if watchID == "" {
		h.channel.sendResponse(ws, reqID, false, nil, "watch_id is required", gitWSBadRequestCode)
		return
	}
	if !gitWSValidSources[source] {
		h.channel.sendResponse(ws, reqID, false, nil,
			fmt.Sprintf("invalid source: %s, must be 'current' or 'last_turn'", source), gitWSBadRequestCode)
		return
	}

	onSnapshot := func(watch gitWatchHandle) error {
		sessionID := strings.TrimSpace(gitStrOrEmpty(params["session_id"]))
		if sessionID == "" {
			sessionID = watch.SessionID()
		}
		// 与轮询路径对齐：只在 source="last_turn" 时传 session_id。
		sessionIDForStatus := ""
		if source == "last_turn" {
			sessionIDForStatus = sessionID
		}
		ok, statusDict := h.fetchDiffStatusViaE2A(ws, projectID, sessionIDForStatus, true, false, nil)
		if !ok {
			return raiseDiffStatusError(statusDict)
		}
		filesDict := extractFilesFromStatus(statusDict, source)
		if filesDict == nil {
			filesDict = map[string]any{}
		}
		filesNoHunks := fileMapToDictNoHunks(filesDict)
		payload := map[string]any{
			"watch_id":    watchID,
			"files_scope": map[string]any{"source": source},
			"revision":    fmt.Sprintf("gitdiff:%d:init", time.Now().Unix()),
			"files":       filesNoHunks,
		}
		h.channel.sendResponse(ws, reqID, true, payload, "", "")
		// seed files fingerprint + mark_dirty（Registry 内部完成）
		h.registry.CommitInitialFiles(watchID, statusDict, source)
		return nil
	}

	watch, err := h.registry.UpdateFilesWithRestore(watchID, source, ws, projectID, onSnapshot)
	if err != nil {
		h.sendGitError(ws, reqID, err)
		return
	}
	if watch == nil {
		h.channel.sendResponse(ws, reqID, false, nil, "watch not found", gitWSNotFoundCode)
	}
}

// handleDiffDetailWatch 订阅具体文件的 diff 内容。
// Python: GitDiffWebSocketHandler._handle_diff_detail_watch
func (h *GitDiffWebSocketHandler) handleDiffDetailWatch(ws gitWatchConn, reqID string, params map[string]any) {
	projectID := strings.TrimSpace(gitStrOrEmpty(params["project_id"]))
	watchID := strings.TrimSpace(gitStrOrEmpty(params["watch_id"]))
	source := strings.TrimSpace(gitStrOrEmpty(params["source"]))
	filesParam, hasFiles := params["files"]

	if watchID == "" {
		h.channel.sendResponse(ws, reqID, false, nil, "watch_id is required", gitWSBadRequestCode)
		return
	}
	if !gitWSValidSources[source] {
		h.channel.sendResponse(ws, reqID, false, nil,
			fmt.Sprintf("invalid source: %s, must be 'current' or 'last_turn'", source), gitWSBadRequestCode)
		return
	}
	filesList, isList := gitFilesParamList(filesParam)
	if !hasFiles || !isList || len(filesList) == 0 {
		h.channel.sendResponse(ws, reqID, false, nil,
			"files must be a non-empty array of strings", gitWSBadRequestCode)
		return
	}
	detailFiles := make([]string, 0, len(filesList))
	for _, item := range filesList {
		text, isStr := item.(string)
		if !isStr || strings.TrimSpace(text) == "" {
			h.channel.sendResponse(ws, reqID, false, nil,
				"files must contain only non-empty strings", gitWSBadRequestCode)
			return
		}
		detailFiles = append(detailFiles, strings.TrimSpace(text))
	}

	onSnapshot := func(watch gitWatchHandle) error {
		sessionID := strings.TrimSpace(gitStrOrEmpty(params["session_id"]))
		if sessionID == "" {
			sessionID = watch.SessionID()
		}
		sessionIDForStatus := ""
		if source == "last_turn" {
			sessionIDForStatus = sessionID
		}
		var hunkPaths []string
		if source == "current" {
			hunkPaths = detailFiles
		}
		ok, statusDict := h.fetchDiffStatusViaE2A(ws, projectID, sessionIDForStatus, true, true, hunkPaths)
		if !ok {
			return raiseDiffStatusError(statusDict)
		}
		filesDict := extractFilesFromStatus(statusDict, source)
		if filesDict == nil {
			filesDict = map[string]any{}
		}
		detailFilesMap := map[string]any{}
		for _, path := range detailFiles {
			if entry, exists := filesDict[path]; exists {
				if entryMap, isMap := entry.(map[string]any); isMap {
					detailFilesMap[path] = entryMap
					continue
				}
			}
			detailFilesMap[path] = nil
		}
		payload := map[string]any{
			"watch_id":     watchID,
			"detail_scope": map[string]any{"source": source, "files": detailFiles},
			"revision":     fmt.Sprintf("gitdiff:%d:init", time.Now().Unix()),
			"files":        detailFilesMap,
		}
		h.channel.sendResponse(ws, reqID, true, payload, "", "")
		// seed detail fingerprint + mark_dirty（Registry 内部完成）
		h.registry.CommitInitialDetail(watchID, statusDict, source, detailFiles)
		return nil
	}

	watch, err := h.registry.UpdateDetailWithRestore(watchID, source, detailFiles, ws, projectID, onSnapshot)
	if err != nil {
		h.sendGitError(ws, reqID, err)
		return
	}
	if watch == nil {
		h.channel.sendResponse(ws, reqID, false, nil, "watch not found", gitWSNotFoundCode)
	}
}

// handleDiffUnwatch 取消监控并释放 watcher 资源。
// Python: GitDiffWebSocketHandler._handle_diff_unwatch
func (h *GitDiffWebSocketHandler) handleDiffUnwatch(ws gitWatchConn, reqID string, params map[string]any) {
	watchID := strings.TrimSpace(gitStrOrEmpty(params["watch_id"]))
	scope := strings.TrimSpace(gitStrOrEmpty(params["scope"]))
	if scope == "" {
		scope = "all"
	}

	if watchID == "" {
		h.channel.sendResponse(ws, reqID, false, nil, "watch_id is required", gitWSBadRequestCode)
		return
	}
	if !gitWSValidUnwatchScopes[scope] {
		h.channel.sendResponse(ws, reqID, false, nil,
			fmt.Sprintf("invalid scope: %s, must be 'all', 'files', or 'detail'", scope), gitWSBadRequestCode)
		return
	}

	_ = h.registry.RemoveWatch(watchID, scope, ws)
	h.channel.sendResponse(ws, reqID, true, map[string]any{
		"watch_id":  watchID,
		"cancelled": true,
		"scope":     scope,
	}, "", "")
}

// handleDiscardTurnChanges 撤销本轮代码修改。
// Python: GitDiffWebSocketHandler._handle_discard_turn_changes
func (h *GitDiffWebSocketHandler) handleDiscardTurnChanges(ws gitWatchConn, reqID string, params map[string]any) {
	h.proxyTurnMutation(
		ws, reqID, params,
		string(schema.ReqMethodProjectGitDiscardTurnChanges),
		"session is busy; stop the current run before discarding changes",
	)
}

// handleRedoTurnChanges 重新应用本轮被撤销的代码修改。
// Python: GitDiffWebSocketHandler._handle_redo_turn_changes
func (h *GitDiffWebSocketHandler) handleRedoTurnChanges(ws gitWatchConn, reqID string, params map[string]any) {
	h.proxyTurnMutation(
		ws, reqID, params,
		string(schema.ReqMethodProjectGitRedoTurnChanges),
		"session is busy; stop the current run before redoing changes",
	)
}

// gitFilesParamList 将 params.files 转为列表（Python 只接受 list；Go 兼容 []any 与 []string）。
func gitFilesParamList(raw any) ([]any, bool) {
	switch value := raw.(type) {
	case []any:
		return value, true
	case []string:
		out := make([]any, len(value))
		for i, item := range value {
			out[i] = item
		}
		return out, true
	default:
		return nil, false
	}
}
