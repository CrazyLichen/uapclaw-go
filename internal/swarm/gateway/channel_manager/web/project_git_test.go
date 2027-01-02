// Git RPC 薄代理与错误编码测试（27.6 Task 30）。
// 覆盖：10 个 Git RPC 方法注册、参数/session_id 透传、结构化错误保留、
// mark_dirty 触发矩阵、AgentServer 不可达、错误响应 helper、项目移除
// watcher 清理与 busy 清理、lifecycle idle 清理钩子。
package web

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/routing"
)

// ──────────────────────────── 测试辅助 ────────────────────────────

// panickingMarkDirtyRegistry 覆盖 MarkDirty 触发 panic 的假 registry，
// 用于验证 markGitWatcherDirty 异常隔离（Python try/except 仅记 debug）。
type panickingMarkDirtyRegistry struct {
	*fakeGitWatcherRegistry
}

// MarkDirty 触发 panic。
func (r *panickingMarkDirtyRegistry) MarkDirty(string) {
	panic("mark_dirty boom")
}

// expectedGitDirtyOnSuccess 按 Python app_web_handlers.py:3560-3643 的
// mark_dirty 配置列出各方法成功后是否唤醒 watcher。
func expectedGitDirtyOnSuccess() map[string]bool {
	return map[string]bool{
		"project.git.status":         false,
		"project.git.probe":          true,
		"project.git.init":           true,
		"project.git.switch_branch":  true,
		"project.git.create_branch":  true,
		"project.git.commit":         true,
		"project.git.push":           true,
		"project.git.diff_status":    false,
		"project.git.turn_diff_list": false,
		"project.git.turn_diff":      false,
	}
}

// gitDirtyDelta 返回调用前后 fake registry 脏标记记录的新增部分。
func gitDirtyDelta(before, after []string) []string {
	if len(after) <= len(before) {
		return nil
	}
	return after[len(before):]
}

// dispatchWithReqID 以指定 request_id 调用已注册方法（避开 AgentClient
// 对已消费 request_id 的 cancelled 残留标记）。
func dispatchWithReqID(wc *WebChannel, reqID, method string, params map[string]any, sessionID string) (map[string]any, error) {
	wc.methodsMu.RLock()
	handler, ok := wc.methodHandlers[method]
	wc.methodsMu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("方法 %q 未找到", method)
	}
	collector := &frameCollector{}
	handler(collector, reqID, params, sessionID)
	if len(collector.frames) == 0 {
		return map[string]any{}, fmt.Errorf("handler 未写任何帧")
	}
	frame := collector.frames[len(collector.frames)-1]
	payload, _ := frame["payload"].(map[string]any)
	if payload == nil {
		payload = map[string]any{}
	}
	if okVal, _ := frame["ok"].(bool); okVal {
		return payload, nil
	}
	errMsg, _ := frame["error"].(string)
	code, _ := frame["code"].(string)
	return payload, &wsCallError{msg: errMsg, code: code}
}

// ──────────────────────────── 注册与参数透传 ────────────────────────────

// TestProjectGitProxies_注册十方法 验证 10 个 Git RPC 薄代理均已注册。
func TestProjectGitProxies_注册十方法(t *testing.T) {
	d := RegisterWebHandlers(nil)
	for _, method := range []string{
		"project.git.status",
		"project.git.probe",
		"project.git.init",
		"project.git.switch_branch",
		"project.git.create_branch",
		"project.git.commit",
		"project.git.push",
		"project.git.diff_status",
		"project.git.turn_diff_list",
		"project.git.turn_diff",
	} {
		_, ok := d.methodHandlers[method]
		assert.True(t, ok, "Git RPC 方法未注册: %s", method)
	}
	assert.Len(t, gitProxyMethodSpecs, 10)
}

// TestProjectGitProxies_参数与sessionID透传 验证 10 个方法经 E2A 转发时
// params 原样透传、信封 session_id 取请求帧解析值、响应 payload 原样回写。
func TestProjectGitProxies_参数与sessionID透传(t *testing.T) {
	stub, ac := newLifecycleStubServer(t)
	_, conn := startProjectWSServer(t, ac)

	for _, method := range []string{
		"project.git.status",
		"project.git.probe",
		"project.git.init",
		"project.git.switch_branch",
		"project.git.create_branch",
		"project.git.commit",
		"project.git.push",
		"project.git.diff_status",
		"project.git.turn_diff_list",
		"project.git.turn_diff",
	} {
		stub.setPayload(method, map[string]any{
			"project_id": "p1",
			"echo":       method,
		})
		reqID := "r-" + method
		res, events := callProjectWS(t, conn, reqID, method, map[string]any{
			"project_id": "p1",
			"session_id": "sess-1",
			"extra":      "v",
		})
		require.Equal(t, true, res["ok"], "方法 %s 应成功", method)
		payload, _ := res["payload"].(map[string]any)
		assert.Equal(t, method, payload["echo"])
		assert.Empty(t, events, "Git 代理不得产生网关侧事件")

		params := stub.lastRequestParams(method)
		require.NotNil(t, params, "方法 %s 应转发到 AgentServer", method)
		assert.Equal(t, "p1", params["project_id"])
		assert.Equal(t, "sess-1", params["session_id"])
		assert.Equal(t, "v", params["extra"])
		assert.Equal(t, "sess-1", stub.lastRequestSessionID(method))
	}
}

// TestProjectGitProxies_结构化错误原样透出 验证 AgentServer 失败响应保留
// 完整结构化 payload（error/code/detail），帧 error/code 取顶层字段。
func TestProjectGitProxies_结构化错误原样透出(t *testing.T) {
	stub, ac := newLifecycleStubServer(t)
	_, conn := startProjectWSServer(t, ac)

	failure := map[string]any{
		"error": "branch not found",
		"code":  "NOT_FOUND",
		"detail": map[string]any{
			"code":      "NOT_FOUND",
			"message":   "branch not found",
			"command":   "git rev-parse --verify missing",
			"exit_code": 128,
			"stdout":    "",
			"stderr":    "fatal: Needed a single revision",
			"hint":      "check branch name",
			"retryable": false,
		},
	}
	for _, method := range []string{"project.git.status", "project.git.commit"} {
		stub.setFailure(method, failure)
		res, _ := callProjectWS(t, conn, "r-fail-"+method, method, map[string]any{"project_id": "p1"})
		require.Equal(t, false, res["ok"], "方法 %s 应失败", method)
		assert.Equal(t, "branch not found", res["error"])
		assert.Equal(t, "NOT_FOUND", res["code"])
		payload, _ := res["payload"].(map[string]any)
		assert.Equal(t, "branch not found", payload["error"])
		assert.Equal(t, "NOT_FOUND", payload["code"])
		detail, _ := payload["detail"].(map[string]any)
		require.NotNil(t, detail, "结构化 detail 必须原样透出")
		assert.Equal(t, "NOT_FOUND", detail["code"])
		assert.Equal(t, "git rev-parse --verify missing", detail["command"])
		assert.Equal(t, float64(128), detail["exit_code"])
		assert.Equal(t, "check branch name", detail["hint"])
		assert.Equal(t, false, detail["retryable"])
	}
}

// TestProjectGitProxies_markDirty触发矩阵 对齐 Python 各方法的
// mark_dirty / mark_dirty_on_failure 配置；project_id 去空白后传 registry。
func TestProjectGitProxies_markDirty触发矩阵(t *testing.T) {
	stub, ac := newLifecycleStubServer(t)
	wc, conn := startProjectWSServer(t, ac)
	reg := &fakeGitWatcherRegistry{watches: map[string]*fakeGitWatch{}}
	wc.SetGitWatcherRegistry(reg)

	expectedSuccess := expectedGitDirtyOnSuccess()
	for method, wantDirty := range expectedSuccess {
		stub.setPayload(method, map[string]any{"project_id": "proj-1"})
		before := reg.dirtySnapshot()
		res, _ := callProjectWS(t, conn, "r-dirty-ok-"+method, method, map[string]any{
			"project_id": "  proj-1  ",
		})
		require.Equal(t, true, res["ok"], "方法 %s 应成功", method)
		delta := gitDirtyDelta(before, reg.dirtySnapshot())
		if wantDirty {
			assert.Equal(t, []string{"proj-1"}, delta, "方法 %s 成功应 mark_dirty（project_id 去空白）", method)
		} else {
			assert.Empty(t, delta, "方法 %s 成功不应 mark_dirty", method)
		}
	}

	// 失败：仅 commit（mark_dirty_on_failure=true）触发；其余失败不触发。
	for method := range expectedSuccess {
		stub.setFailure(method, map[string]any{"error": "boom", "code": "GIT_FAILED"})
		before := reg.dirtySnapshot()
		res, _ := callProjectWS(t, conn, "r-dirty-fail-"+method, method, map[string]any{
			"project_id": "proj-1",
		})
		require.Equal(t, false, res["ok"], "方法 %s 应失败", method)
		delta := gitDirtyDelta(before, reg.dirtySnapshot())
		if method == "project.git.commit" {
			assert.Equal(t, []string{"proj-1"}, delta, "commit 失败也应 mark_dirty（局部变更可能已发生）")
		} else {
			assert.Empty(t, delta, "方法 %s 失败不应 mark_dirty", method)
		}
	}
}

// TestProjectGitProxies_无registry与markDirty异常隔离 验证未注入 registry
// 时静默跳过，registry.MarkDirty panic 时不影响 RPC 响应。
func TestProjectGitProxies_无registry与markDirty异常隔离(t *testing.T) {
	stub, ac := newLifecycleStubServer(t)
	stub.setPayload("project.git.probe", map[string]any{"project_id": "p1"})

	// 无 registry：成功返回且不 panic。
	wc := NewWebChannel(WebChannelConfig{}, nil, nil)
	RegisterWebHandlers(&WebHandlersBindParams{Channel: wc, AgentClient: ac})
	payload, err := dispatchWithReqID(wc, "r-probe-noreg", "project.git.probe", map[string]any{"project_id": "p1"}, "s")
	require.NoError(t, err)
	assert.Equal(t, "p1", payload["project_id"])

	// 有 registry 但 MarkDirty panic：异常被吞并记录，响应照常成功。
	panicking := &panickingMarkDirtyRegistry{
		fakeGitWatcherRegistry: &fakeGitWatcherRegistry{watches: map[string]*fakeGitWatch{}},
	}
	wcPanic := NewWebChannel(WebChannelConfig{}, nil, nil)
	RegisterWebHandlers(&WebHandlersBindParams{Channel: wcPanic, AgentClient: ac})
	wcPanic.SetGitWatcherRegistry(panicking)
	payload, err = dispatchWithReqID(wcPanic, "r-probe-panic", "project.git.probe", map[string]any{"project_id": "p1"}, "s")
	require.NoError(t, err, "mark_dirty panic 不得影响 RPC 响应")
	assert.Equal(t, "p1", payload["project_id"])
}

// TestProjectGitProxies_AgentServer不可达 缺 AgentClient 时回
// SERVICE_UNAVAILABLE「AgentServer is unavailable」。
func TestProjectGitProxies_AgentServer不可达(t *testing.T) {
	wc := RegisterWebHandlers(nil)
	for _, method := range []string{
		"project.git.status",
		"project.git.probe",
		"project.git.commit",
		"project.git.push",
		"project.git.diff_status",
	} {
		_, err := dispatch(wc, method, map[string]any{"project_id": "p1"}, "s")
		require.Error(t, err, "方法 %s 无 AgentServer 应失败", method)
		assert.Equal(t, "SERVICE_UNAVAILABLE", errorCode(err))
		assert.Equal(t, "AgentServer is unavailable", err.Error())
	}
}

// ──────────────────────────── 错误编码 helper ────────────────────────────

// TestSendGitErrorResponse_结构化与通用分支 验证结构化 Git 错误与普通错误的
// 响应帧形状（payload.detail / code / error）。
func TestSendGitErrorResponse_结构化与通用分支(t *testing.T) {
	wc := newTestChannel()

	// 结构化分支（含 errors.As 包装）。
	exitCode := 128
	opErr := &GitOperationError{GitError: &GitError{
		Code:      "NOT_GIT_REPOSITORY",
		Message:   "not a git repository",
		Command:   "git status",
		ExitCode:  &exitCode,
		Stdout:    strings.Repeat("x", 5000),
		Stderr:    "fatal: not a git repository",
		Hint:      "run git init",
		Retryable: true,
		Repo:      map[string]any{"is_git": false},
	}}
	collector := &frameCollector{}
	sendGitErrorResponse(wc, collector, "r-git-err", fmt.Errorf("wrap: %w", opErr))
	require.Len(t, collector.frames, 1)
	frame := collector.frames[0]
	assert.Equal(t, "res", frame["type"])
	assert.Equal(t, "r-git-err", frame["id"])
	assert.Equal(t, false, frame["ok"])
	assert.Equal(t, "not a git repository", frame["error"])
	assert.Equal(t, "NOT_GIT_REPOSITORY", frame["code"])
	payload, _ := frame["payload"].(map[string]any)
	detail, _ := payload["detail"].(map[string]any)
	require.NotNil(t, detail)
	assert.Equal(t, "NOT_GIT_REPOSITORY", detail["code"])
	assert.Equal(t, "git status", detail["command"])
	assert.Equal(t, 128, *detail["exit_code"].(*int))
	assert.Equal(t, strings.Repeat("x", 4000), detail["stdout"])
	assert.Equal(t, "fatal: not a git repository", detail["stderr"])
	assert.Equal(t, "run git init", detail["hint"])
	assert.Equal(t, true, detail["retryable"])
	assert.Equal(t, map[string]any{"is_git": false}, detail["repo"])

	// 普通 error 分支。
	collector = &frameCollector{}
	sendGitErrorResponse(wc, collector, "r-generic", errors.New("boom"))
	require.Len(t, collector.frames, 1)
	frame = collector.frames[0]
	assert.Equal(t, false, frame["ok"])
	assert.Equal(t, "handler error: boom", frame["error"])
	assert.Equal(t, WsErrInternalError, frame["code"])
	payload, _ = frame["payload"].(map[string]any)
	assert.Empty(t, payload)
}

// TestGitErrorToDict_截断与空接收者 验证 4000 rune 截断（多字节不截断半边）
// 与 nil 接收者返回空 map。
func TestGitErrorToDict_截断与空接收者(t *testing.T) {
	var nilErr *GitError
	assert.Equal(t, map[string]any{}, nilErr.ToDict())

	gitErr := &GitError{
		Code:   "GIT_COMMAND_FAILED",
		Stdout: strings.Repeat("界", 4001),
		Stderr: strings.Repeat("a", 4000),
	}
	dict := gitErr.ToDict()
	assert.Equal(t, strings.Repeat("界", 4000), dict["stdout"])
	assert.Equal(t, 4000, len([]rune(dict["stdout"].(string))))
	assert.Equal(t, strings.Repeat("a", 4000), dict["stderr"])
	assert.Nil(t, dict["exit_code"])
	assert.Nil(t, dict["repo"])
}

// ──────────────────────────── 项目移除 / lifecycle 清理接线 ────────────────────────────

// TestProjectRemove_清理watcher与busy remove 成功回调清理该项目 watcher、
// 清 stopped_sessions 的 busy 缓存（其余会话 busy 保留）并广播 project.removed。
func TestProjectRemove_清理watcher与busy(t *testing.T) {
	stub, ac := newLifecycleStubServer(t)
	wc := NewWebChannel(WebChannelConfig{}, nil, nil)
	RegisterWebHandlers(&WebHandlersBindParams{Channel: wc, AgentClient: ac})
	reg := &fakeGitWatcherRegistry{watches: map[string]*fakeGitWatch{}}
	wc.SetGitWatcherRegistry(reg)

	seedBusy := func(sids ...string) {
		wc.sessionBusyMu.Lock()
		defer wc.sessionBusyMu.Unlock()
		for _, sid := range sids {
			wc.sessionBusy[sid] = true
		}
	}
	seedBusy("s1", "s2", "s3")

	stub.setPayload("project.remove", map[string]any{
		"project_id":        "p1",
		"hidden":            true,
		"affected_sessions": 2,
		"stopped_sessions":  []any{"s1", "s2"},
	})
	_, err := dispatchWithReqID(wc, "r-remove-ok", "project.remove", map[string]any{"project_id": " p1 "}, "sid")
	require.NoError(t, err)
	assert.Equal(t, []string{"p1"}, reg.cleanedProjectsSnapshot())
	assert.False(t, wc.isSessionBusy("s1"), "s1 应清 busy")
	assert.False(t, wc.isSessionBusy("s2"), "s2 应清 busy")
	assert.True(t, wc.isSessionBusy("s3"), "未在 stopped_sessions 的 s3 保持 busy")

	// 失败不触发清理。
	stub.setFailure("project.remove", map[string]any{"error": "not found", "code": "NOT_FOUND"})
	_, err = dispatchWithReqID(wc, "r-remove-fail", "project.remove", map[string]any{"project_id": "p2"}, "sid")
	require.Error(t, err)
	assert.Equal(t, []string{"p1"}, reg.cleanedProjectsSnapshot(), "失败不得清理 watcher")
}

// TestLifecycleHandlers_markSessionsIdle与clearExpertProcessing 验证
// session.archive 成功后清 session busy 与专家处理记录（Python
// lifecycle_handlers.py:130/225）。
func TestLifecycleHandlers_markSessionsIdle与clearExpertProcessing(t *testing.T) {
	stub, ac := newLifecycleStubServer(t)
	wc := NewWebChannel(WebChannelConfig{Enabled: true}, nil, nil)
	conn := startLifecycleWSServer(t, wc, ac)

	wc.sessionBusyMu.Lock()
	wc.sessionBusy["s1"] = true
	wc.sessionBusy["s2"] = true
	wc.expertProcessingRequests["s1"] = map[gitExpertRequestKey]struct{}{
		{RequestID: "req-expert"}: {},
	}
	wc.sessionBusyMu.Unlock()

	stub.setPayload("session.archive", map[string]any{"session_id": "s1"})
	res, _ := callProjectWS(t, conn, "r-arch-1", "session.archive", map[string]any{"session_id": "s1"})
	require.Equal(t, true, res["ok"])

	wc.sessionBusyMu.Lock()
	defer wc.sessionBusyMu.Unlock()
	assert.False(t, wc.sessionBusy["s1"], "归档收尾应清 s1 busy")
	assert.True(t, wc.sessionBusy["s2"], "未涉及会话 s2 保持 busy")
	_, hasExpert := wc.expertProcessingRequests["s1"]
	assert.False(t, hasExpert, "归档事件派生应清 s1 专家处理记录")
}

// 编译期确认 fake 实现接口（含 CleanupProject）。
var _ gitWatcherRegistry = (*fakeGitWatcherRegistry)(nil)

// 确保 routing 包被引用（startProjectWSServer 的 AgentClient 类型推断用）。
var _ *routing.AgentClient
