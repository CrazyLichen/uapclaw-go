// Git 网关侧结构化错误类型与错误响应 helper。
// Python: gateway/channel_manager/web/project_git.py
package web

import (
	"errors"
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/routing"
)

// ──────────────────────────── 结构体 ────────────────────────────

// GitError Git 操作失败时的结构化错误对象。
// Python: @dataclass(slots=True) class GitError
type GitError struct {
	// Code 错误码
	Code string
	// Message 错误信息
	Message string
	// Command 失败的命令（可空）
	Command string
	// ExitCode 退出码（nil 表示空）
	ExitCode *int
	// Stdout 标准输出（事件回写时截断到 4000 字符）
	Stdout string
	// Stderr 标准错误（事件回写时截断到 4000 字符）
	Stderr string
	// Hint 操作提示（可空）
	Hint string
	// Retryable 是否可重试
	Retryable bool
	// Repo 仓库信息（可空）
	Repo map[string]any
}

// GitOperationError Git 操作失败，携带结构化 GitError 供 handler 映射错误码。
// Python: class GitOperationError(RuntimeError)
type GitOperationError struct {
	// GitError 结构化错误对象
	GitError *GitError
}

// gitProxyMethodSpec Git RPC 薄代理配置项。
// Python: _make_git_proxy_handler(req_method, label, mark_dirty=..., mark_dirty_on_failure=...)
type gitProxyMethodSpec struct {
	// method WS 方法名（与 E2A req_method 一致）
	method string
	// label 日志标签
	label string
	// markDirty 成功后是否唤醒 /ws/git watcher
	markDirty bool
	// markDirtyOnFailure 失败后是否也唤醒 watcher（仅 commit）
	markDirtyOnFailure bool
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// gitOutputTruncate stdout/stderr 回写截断长度（Python _GIT_OUTPUT_TRUNCATE）
	gitOutputTruncate = 4000
)

// ──────────────────────────── 全局变量 ────────────────────────────

// gitProxyMethodSpecs Git RPC 10 个薄代理方法配置（对齐 Python app_web_handlers.py:3560-3643）。
// 顺序与 Python 注册顺序一致（app_web_handlers.py:5719-5728）。
var gitProxyMethodSpecs = []gitProxyMethodSpec{
	{method: "project.git.status", label: "project.git.status"},
	{method: "project.git.probe", label: "project.git.probe", markDirty: true},
	{method: "project.git.init", label: "project.git.init", markDirty: true},
	{method: "project.git.switch_branch", label: "project.git.switch_branch", markDirty: true},
	{method: "project.git.create_branch", label: "project.git.create_branch", markDirty: true},
	{
		method:             "project.git.commit",
		label:              "project.git.commit",
		markDirty:          true,
		markDirtyOnFailure: true,
	},
	{method: "project.git.push", label: "project.git.push", markDirty: true},
	{method: "project.git.diff_status", label: "project.git.diff_status"},
	{method: "project.git.turn_diff_list", label: "project.git.turn_diff_list"},
	{method: "project.git.turn_diff", label: "project.git.turn_diff"},
}

// ──────────────────────────── 导出函数 ────────────────────────────

// Error 实现 error 接口。
func (e *GitOperationError) Error() string {
	if e != nil && e.GitError != nil {
		return e.GitError.Message
	}
	return ""
}

// ToDict 序列化结构化错误（stdout/stderr 截断 4000 字符）。
// Python: GitError.to_dict
func (e *GitError) ToDict() map[string]any {
	if e == nil {
		return map[string]any{}
	}
	return map[string]any{
		"code":      e.Code,
		"message":   e.Message,
		"command":   e.Command,
		"exit_code": e.ExitCode,
		"stdout":    truncateGitOutput(e.Stdout),
		"stderr":    truncateGitOutput(e.Stderr),
		"hint":      e.Hint,
		"retryable": e.Retryable,
		"repo":      e.Repo,
	}
}

// SendGitErrorResponse 发送 Git 结构化错误响应。
// Python: send_git_error_response
func sendGitErrorResponse(wc *WebChannel, ws wsSender, reqID string, err error) {
	var gitErr *GitError
	var opErr *GitOperationError
	if errors.As(err, &opErr) && opErr != nil && opErr.GitError != nil {
		gitErr = opErr.GitError
	}
	if gitErr != nil {
		wc.sendResponse(ws, reqID, false, map[string]any{"detail": gitErr.ToDict()}, gitErr.Message, gitErr.Code)
		return
	}
	logger.Warn(logComponent).Err(err).Str("req_id", reqID).Msg("git handler error")
	wc.sendResponse(ws, reqID, false, nil, fmt.Sprintf("handler error: %v", err), WsErrInternalError)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// registerProjectGitProxies 注册 Git RPC 10 个薄代理方法。
// Python: app_web_handlers.py:5719-5728（_project_git_* 注册段）。
func registerProjectGitProxies(wc *WebChannel, agentClient *routing.AgentClient) {
	for _, spec := range gitProxyMethodSpecs {
		wc.registerMethod(spec.method, gitProxyHandler(wc, agentClient, spec), false)
	}
}

// gitProxyHandler 构造一个 Git RPC 薄代理 handler。
// Python: _make_git_proxy_handler（app_web_handlers.py:3531-3572）——
// 统一 preserve_error_payload=True；mark_dirty/mark_dirty_on_failure 经
// on_done 回调按成功/失败触发 _mark_git_watcher_dirty，user_id 留空
// （Python 默认 None，AgentOS 下由路由层按连接上下文注入）。
func gitProxyHandler(wc *WebChannel, agentClient *routing.AgentClient, spec gitProxyMethodSpec) methodHandler {
	return func(ws wsSender, reqID string, params map[string]any, sessionID string) {
		requestParams := params
		if requestParams == nil {
			requestParams = map[string]any{}
		}
		var onDone func(ok bool, payload map[string]any)
		if spec.markDirty || spec.markDirtyOnFailure {
			projectID := projectIDParam(requestParams)
			onDone = func(ok bool, _ map[string]any) {
				// 成功与"已发生局部变更的失败"都唤醒 watcher（commit 失败但 index
				// 已改变时同样需要刷新）。
				if ok || spec.markDirtyOnFailure {
					markGitWatcherDirty(wc, projectID)
				}
			}
		}
		routing.ProxyUnaryRequest(routing.ProxyUnaryRequestOptions{
			Channel:              wc,
			AgentClient:          agentClient,
			WS:                   ws,
			ReqID:                reqID,
			Params:               requestParams,
			SessionID:            sessionID,
			ReqMethod:            spec.method,
			Label:                spec.label,
			OnDone:               onDone,
			PreserveErrorPayload: true,
		})
	}
}

// markGitWatcherDirty 写操作成功后唤醒 /ws/git watcher（阶段 10 注入后生效）。
// Python: _mark_git_watcher_dirty（app_web_handlers.py:3510-3525）——
// registry 缺失直接返回，异常仅记 debug（不影响 RPC 响应）。
func markGitWatcherDirty(wc *WebChannel, projectID string) {
	if wc == nil {
		return
	}
	registry := wc.gitWatcherRegistry
	if registry == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			logger.Debug(logComponent).
				Str("project_id", projectID).
				Str("panic", fmt.Sprintf("%v", r)).
				Msg("mark_dirty failed")
		}
	}()
	registry.MarkDirty(projectID)
}

// truncateGitOutput 按字符截断 Git 输出（Python 切片语义，避免截断 UTF-8）。
func truncateGitOutput(text string) string {
	runes := []rune(text)
	if len(runes) <= gitOutputTruncate {
		return text
	}
	return string(runes[:gitOutputTruncate])
}
