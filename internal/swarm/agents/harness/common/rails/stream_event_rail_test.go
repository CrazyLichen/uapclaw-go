package rails

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	cb "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
	sessioninterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	sainterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	sysop "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/sys_operation"
	hschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/schema"
	hworkspace "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/workspace"

	// blank import 触发 local 包 init()：向 GlobalRegistry 注册 fs/shell/code 本地实现
	_ "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/sys_operation/local"
)

// ──────────────────────────── 新建 ────────────────────────────

func TestNewJiuClawStreamEventRail(t *testing.T) {
	rail := NewJiuClawStreamEventRail()
	if rail == nil {
		t.Fatal("NewJiuClawStreamEventRail 返回 nil")
	}
	if rail.Priority() != 80 {
		t.Errorf("Priority = %d, want 80", rail.Priority())
	}
}

// ──────────────────────────── 暂停/恢复/终止 ────────────────────────────

func TestJiuClawStreamEventRail_PauseResume(t *testing.T) {
	rail := NewJiuClawStreamEventRail()

	// 暂停
	rail.Pause("session-1")

	// 在另一个 goroutine 中恢复
	done := make(chan struct{})
	go func() {
		time.Sleep(50 * time.Millisecond)
		rail.Resume("session-1")
		close(done)
	}()

	// checkpointWait 应阻塞直到 Resume
	start := time.Now()
	rail.checkpointWait(context.Background(), "session-1")
	elapsed := time.Since(start)

	if elapsed < 40*time.Millisecond {
		t.Error("checkpointWait 应该阻塞直到 Resume")
	}
	<-done
}

func TestJiuClawStreamEventRail_Abort(t *testing.T) {
	rail := NewJiuClawStreamEventRail()

	// 暂停后终止
	rail.Pause("session-1")
	rail.Abort("session-1")

	// Abort 应同时 Resume 暂停，以便 checkpoint 可以检查 abort 标记
	if !rail.isAbortRequested("session-1") {
		t.Error("abort 标记应已设置")
	}
	// checkpointWait 不应阻塞（Abort 会 Resume）
	rail.checkpointWait(context.Background(), "session-1")
}

func TestJiuClawStreamEventRail_CheckpointWait_Context取消(t *testing.T) {
	rail := NewJiuClawStreamEventRail()
	rail.Pause("session-1")

	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan struct{})
	go func() {
		rail.checkpointWait(ctx, "session-1")
		close(done)
	}()

	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case <-done:
		// context 取消后应退出等待
	case <-time.After(200 * time.Millisecond):
		t.Error("context 取消后 checkpointWait 应返回")
	}
}

func TestJiuClawStreamEventRail_ResetAbort(t *testing.T) {
	rail := NewJiuClawStreamEventRail()
	rail.Abort("session-1")
	rail.ResetAbort("session-1")

	if rail.isAbortRequested("session-1") {
		t.Error("reset_abort 应清除终止标记")
	}
}

func TestJiuClawStreamEventRail_ResetForNewTask(t *testing.T) {
	rail := NewJiuClawStreamEventRail()
	rail.Pause("session-1")
	rail.mu.Lock()
	rail.conversationIDs["session-1"] = "conv-1"
	rail.mainSessions["session-1"] = &fakeSession{}
	rail.mu.Unlock()

	rail.ResetForNewTask("session-1")

	// 应恢复暂停
	rail.checkpointWait(context.Background(), "session-1") // 不应阻塞

	// 应清除 conversation_id 和 session
	rail.mu.Lock()
	_, hasConvID := rail.conversationIDs["session-1"]
	_, hasSession := rail.mainSessions["session-1"]
	rail.mu.Unlock()
	if hasConvID {
		t.Error("reset_for_new_task 应清除 conversation_id")
	}
	if hasSession {
		t.Error("reset_for_new_task 应清除 main_session")
	}

	// 但不应清除 abort 标记
	rail.Abort("session-1")
	rail.ResetForNewTask("session-1")
	if !rail.isAbortRequested("session-1") {
		t.Error("reset_for_new_task 不应清除 abort 标记")
	}
}

func TestJiuClawStreamEventRail_CleanupSession(t *testing.T) {
	rail := NewJiuClawStreamEventRail()
	rail.Abort("session-1")
	rail.Pause("session-1")
	rail.mu.Lock()
	rail.conversationIDs["session-1"] = "conv-1"
	rail.mainSessions["session-1"] = &fakeSession{}
	rail.cancelledToolResults["session-1"] = []map[string]any{{"key": "val"}}
	rail.mu.Unlock()

	rail.CleanupSession("session-1")

	rail.mu.Lock()
	defer rail.mu.Unlock()
	if rail.abortRequested["session-1"] {
		t.Error("cleanup 应清除 abort 标记")
	}
	if _, ok := rail.pauseConds["session-1"]; ok {
		t.Error("cleanup 应清除 pause_cond")
	}
	if _, ok := rail.conversationIDs["session-1"]; ok {
		t.Error("cleanup 应清除 conversation_id")
	}
	if _, ok := rail.mainSessions["session-1"]; ok {
		t.Error("cleanup 应清除 main_session")
	}
	if _, ok := rail.cancelledToolResults["session-1"]; ok {
		t.Error("cleanup 应清除 cancelled_tool_results")
	}
}

// ──────────────────────────── 取消工具结果 ────────────────────────────

func TestJiuClawStreamEventRail_CollectAndGetCancelledToolResults(t *testing.T) {
	rail := NewJiuClawStreamEventRail()
	rail.mu.Lock()
	rail.inflightToolCalls["tc-1"] = inflightToolCallInfo{
		toolCall:  llmschema.NewToolCall("tc-1", "read_file", `{}`),
		sessionID: "session-1",
	}
	rail.inflightToolCalls["tc-2"] = inflightToolCallInfo{
		toolCall:  llmschema.NewToolCall("tc-2", "write_file", `{}`),
		sessionID: "session-2",
	}
	rail.mu.Unlock()

	// 只收集 session-1 的工具
	rail.CollectCancelledToolUpdates("session-1")

	results := rail.GetCancelledToolResults("session-1")
	if len(results) != 1 {
		t.Fatalf("应收集 1 个取消工具，实际 %d", len(results))
	}
	if results[0]["tool_call_id"] != "tc-1" {
		t.Errorf("tool_call_id = %q, want %q", results[0]["tool_call_id"], "tc-1")
	}
	if results[0]["status"] != "error" {
		t.Errorf("status = %q, want %q", results[0]["status"], "error")
	}

	// session-2 的工具不应被收集
	rail.mu.Lock()
	_, hasTC2 := rail.inflightToolCalls["tc-2"]
	rail.mu.Unlock()
	if !hasTC2 {
		t.Error("tc-2 不属于 session-1，不应被移除")
	}
}

func TestJiuClawStreamEventRail_ClearCancelledToolResults(t *testing.T) {
	rail := NewJiuClawStreamEventRail()
	rail.mu.Lock()
	rail.cancelledToolResults["session-1"] = []map[string]any{{"key": "val"}}
	rail.mu.Unlock()

	rail.ClearCancelledToolResults("session-1")

	rail.mu.Lock()
	_, has := rail.cancelledToolResults["session-1"]
	rail.mu.Unlock()
	if has {
		t.Error("clear 应移除 cancelled_tool_results")
	}
}

// ──────────────────────────── resolveSID 会话 ID 解析 ────────────────────────────

func TestJiuClawStreamEventRail_ResolveSID_从Extra(t *testing.T) {
	rail := NewJiuClawStreamEventRail()
	cbc := sainterfaces.NewAgentCallbackContext(nil, nil, nil)
	cbc.SetExtra(sidKey, "session-from-extra")

	sid := rail.resolveSID(cbc, nil)
	if sid != "session-from-extra" {
		t.Errorf("sid = %q, want %q", sid, "session-from-extra")
	}
}

func TestJiuClawStreamEventRail_ResolveSID_回退Default(t *testing.T) {
	rail := NewJiuClawStreamEventRail()
	cbc := sainterfaces.NewAgentCallbackContext(nil, nil, nil)

	sid := rail.resolveSID(cbc, nil)
	if sid != defaultSessionID {
		t.Errorf("sid = %q, want %q", sid, defaultSessionID)
	}
}

func TestJiuClawStreamEventRail_ResolveSID_从Session匹配(t *testing.T) {
	rail := NewJiuClawStreamEventRail()
	sess := &fakeSession{}

	rail.mu.Lock()
	rail.mainSessions["known-sid"] = sess
	rail.mu.Unlock()

	cbc := sainterfaces.NewAgentCallbackContext(nil, nil, nil)
	sid := rail.resolveSID(cbc, sess)
	if sid != "known-sid" {
		t.Errorf("sid = %q, want %q", sid, "known-sid")
	}
}

// ──────────────────────────── BeforeInvoke 调用前钩子 ────────────────────────────

func TestJiuClawStreamEventRail_BeforeInvoke(t *testing.T) {
	rail := NewJiuClawStreamEventRail()
	sess := &fakeSession{}

	cbc := sainterfaces.NewAgentCallbackContext(nil, &sainterfaces.InvokeInputs{
		ConversationID: "conv-123",
	}, sess)

	err := rail.BeforeInvoke(context.Background(), cbc)
	if err != nil {
		t.Errorf("BeforeInvoke 返回错误: %v", err)
	}

	// 验证 conversation_id 和 session 被记录
	rail.mu.Lock()
	convID := rail.conversationIDs["conv-123"]
	storedSession := rail.mainSessions["conv-123"]
	rail.mu.Unlock()
	if convID != "conv-123" {
		t.Errorf("conversation_id = %q, want %q", convID, "conv-123")
	}
	if storedSession != sess {
		t.Error("main_session 未正确记录")
	}

	// 验证 extra 中设置了 sid
	if v, _ := cbc.GetExtra(sidKey); v != "conv-123" {
		t.Errorf("extra[sidKey] = %v, want %q", v, "conv-123")
	}
}

func TestJiuClawStreamEventRail_BeforeInvoke_NilSession(t *testing.T) {
	rail := NewJiuClawStreamEventRail()
	cbc := sainterfaces.NewAgentCallbackContext(nil, &sainterfaces.InvokeInputs{}, nil)

	err := rail.BeforeInvoke(context.Background(), cbc)
	if err != nil {
		t.Errorf("BeforeInvoke 应不返回错误: %v", err)
	}

	// 子代理 session 为 nil，不应记录
	rail.mu.Lock()
	count := len(rail.mainSessions)
	rail.mu.Unlock()
	if count != 0 {
		t.Errorf("main_sessions 数量 = %d, want 0", count)
	}
}

func TestJiuClawStreamEventRail_BeforeInvoke_NonInvokeInputs(t *testing.T) {
	rail := NewJiuClawStreamEventRail()
	sess := &fakeSession{}
	cbc := sainterfaces.NewAgentCallbackContext(nil, &sainterfaces.ModelCallInputs{}, sess)

	err := rail.BeforeInvoke(context.Background(), cbc)
	if err != nil {
		t.Errorf("BeforeInvoke 应不返回错误: %v", err)
	}
}

// ──────────────────────────── BeforeModelCall 模型调用前钩子 ────────────────────────────

func TestJiuClawStreamEventRail_BeforeModelCall_Abort(t *testing.T) {
	rail := NewJiuClawStreamEventRail()
	rail.Abort("test-sid")

	cbc := sainterfaces.NewAgentCallbackContext(nil, nil, nil)
	cbc.SetExtra(sidKey, "test-sid")

	err := rail.BeforeModelCall(context.Background(), cbc)
	var abortErr *cb.AbortError
	if !errors.As(err, &abortErr) {
		t.Fatalf("终止应返回 AbortError（对齐 Python CancelledError 穿透 trigger），实际 %v", err)
	}
}

func TestJiuClawStreamEventRail_BeforeModelCall_正常(t *testing.T) {
	rail := NewJiuClawStreamEventRail()

	cbc := sainterfaces.NewAgentCallbackContext(nil, nil, nil)
	cbc.SetExtra(sidKey, "test-sid")

	err := rail.BeforeModelCall(context.Background(), cbc)
	if err != nil {
		t.Errorf("正常时应不返回错误: %v", err)
	}
}

// ──────────────────────────── BeforeToolCall 工具调用前钩子 ────────────────────────────

func TestJiuClawStreamEventRail_BeforeToolCall_正常(t *testing.T) {
	rail := NewJiuClawStreamEventRail()
	sess := &fakeSession{}
	tc := llmschema.NewToolCall("tc-1", "read_file", `{"path": "/tmp"}`)

	cbc := sainterfaces.NewAgentCallbackContext(nil, &sainterfaces.ToolCallInputs{ToolCall: tc, ToolName: "read_file"}, sess)
	cbc.SetExtra(sidKey, "test-sid")

	err := rail.BeforeToolCall(context.Background(), cbc)
	if err != nil {
		t.Errorf("BeforeToolCall 返回错误: %v", err)
	}

	// 验证 inflight 跟踪
	rail.mu.Lock()
	info, has := rail.inflightToolCalls["tc-1"]
	rail.mu.Unlock()
	if !has {
		t.Fatal("inflight_tool_calls 应包含 tc-1")
	}
	if info.sessionID != "test-sid" {
		t.Errorf("sessionID = %q, want %q", info.sessionID, "test-sid")
	}
}

func TestJiuClawStreamEventRail_BeforeToolCall_Abort(t *testing.T) {
	rail := NewJiuClawStreamEventRail()
	rail.Abort("test-sid")

	cbc := sainterfaces.NewAgentCallbackContext(nil, nil, nil)
	cbc.SetExtra(sidKey, "test-sid")

	err := rail.BeforeToolCall(context.Background(), cbc)
	var abortErr *cb.AbortError
	if !errors.As(err, &abortErr) {
		t.Fatalf("终止应返回 AbortError（对齐 Python CancelledError 穿透 trigger），实际 %v", err)
	}
}

// ──────────────────────────── AfterToolCall 工具调用后钩子 ────────────────────────────

func TestJiuClawStreamEventRail_AfterToolCall_正常(t *testing.T) {
	rail := NewJiuClawStreamEventRail()
	sess := &fakeSession{}
	tc := llmschema.NewToolCall("tc-1", "read_file", `{}`)

	// 设置 inflight 跟踪
	rail.mu.Lock()
	rail.inflightToolCalls["tc-1"] = inflightToolCallInfo{toolCall: tc, sessionID: "test-sid"}
	rail.conversationIDs["test-sid"] = "conv-1"
	rail.mu.Unlock()

	cbc := sainterfaces.NewAgentCallbackContext(nil, &sainterfaces.ToolCallInputs{
		ToolCall:   tc,
		ToolName:   "read_file",
		ToolResult: "file content",
	}, sess)
	cbc.SetExtra(sidKey, "test-sid")

	err := rail.AfterToolCall(context.Background(), cbc)
	if err != nil {
		t.Errorf("AfterToolCall 返回错误: %v", err)
	}

	// 验证 inflight 被移除
	rail.mu.Lock()
	_, has := rail.inflightToolCalls["tc-1"]
	rail.mu.Unlock()
	if has {
		t.Error("inflight_tool_calls 应移除 tc-1")
	}
}

// ──────────────────────────── GetCallbacks 回调注册 ────────────────────────────

func TestJiuClawStreamEventRail_GetCallbacks(t *testing.T) {
	rail := NewJiuClawStreamEventRail()
	callbacks := rail.GetCallbacks()

	expectedEvents := []sainterfaces.AgentCallbackEvent{
		sainterfaces.CallbackBeforeInvoke,
		sainterfaces.CallbackBeforeModelCall,
		sainterfaces.CallbackAfterModelCall,
		sainterfaces.CallbackBeforeToolCall,
		sainterfaces.CallbackAfterToolCall,
		sainterfaces.CallbackOnModelException,
		// 9.90e 8b：after_invoke 中断投影钩子
		sainterfaces.CallbackAfterInvoke,
	}

	for _, event := range expectedEvents {
		if _, ok := callbacks[event]; !ok {
			t.Errorf("GetCallbacks 缺少事件: %v", event)
		}
	}
	if len(callbacks) != len(expectedEvents) {
		t.Errorf("GetCallbacks 数量 = %d, want %d", len(callbacks), len(expectedEvents))
	}
}

// ──────────────────────────── SetTodoTool Todo 工具设置 ────────────────────────────

func TestJiuClawStreamEventRail_SetTodoTool(t *testing.T) {
	rail := NewJiuClawStreamEventRail()
	loader := &fakeTodoLoader{}
	rail.SetTodoTool(loader)

	rail.mu.Lock()
	stored := rail.todoTool
	rail.mu.Unlock()
	if stored != loader {
		t.Error("todoTool 未正确设置")
	}
}

// ──────────────────────────── pauseCond 单元测试 ────────────────────────────

func TestPauseCond_初始未暂停(t *testing.T) {
	pc := newPauseCond()
	// Wait 应立即返回
	done := make(chan struct{})
	go func() {
		pc.Wait()
		close(done)
	}()
	select {
	case <-done:
		// 正常分支
	case <-time.After(100 * time.Millisecond):
		t.Error("初始未暂停时 Wait 应立即返回")
	}
}

func TestPauseCond_PauseResume(t *testing.T) {
	pc := newPauseCond()
	pc.Pause()

	done := make(chan struct{})
	go func() {
		pc.Wait()
		close(done)
	}()

	time.Sleep(50 * time.Millisecond)
	pc.Resume()

	select {
	case <-done:
		// 正常分支
	case <-time.After(200 * time.Millisecond):
		t.Error("Resume 后 Wait 应返回")
	}
}

func TestPauseCond_并发Wait(t *testing.T) {
	pc := newPauseCond()
	pc.Pause()

	var wg sync.WaitGroup
	count := 3
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pc.Wait()
		}()
	}

	time.Sleep(50 * time.Millisecond)
	pc.Resume()
	wg.Wait()
	// 所有 goroutine 应已返回
}

func TestPauseCond_WaitWithContext_取消(t *testing.T) {
	pc := newPauseCond()
	pc.Pause()

	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan error, 1)
	go func() {
		err := pc.WaitWithContext(ctx)
		done <- err
	}()

	// 短暂延迟确保 goroutine 进入等待
	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err == nil {
			t.Error("context 取消时应返回错误")
		}
	case <-time.After(200 * time.Millisecond):
		t.Error("context 取消后 WaitWithContext 应返回")
	}
}

func TestPauseCond_WaitWithContext_正常恢复(t *testing.T) {
	pc := newPauseCond()
	pc.Pause()

	ctx := context.Background()

	done := make(chan error, 1)
	go func() {
		err := pc.WaitWithContext(ctx)
		done <- err
	}()

	time.Sleep(50 * time.Millisecond)
	pc.Resume()

	select {
	case err := <-done:
		if err != nil {
			t.Errorf("正常恢复时不应返回错误: %v", err)
		}
	case <-time.After(200 * time.Millisecond):
		t.Error("Resume 后 WaitWithContext 应返回")
	}
}

// ──────────────────────────── 确认接口实现 ────────────────────────────

var _ sainterfaces.AgentRail = (*JiuClawStreamEventRail)(nil)
var _ sessioninterfaces.SessionFacade = (*fakeSession)(nil)

// ──────────────────────────── TodoTool 懒创建（S-15） ────────────────────────────

// fakeDeepConfigAgent 在 fakeBaseAgent 基础上暴露 DeepConfig（对齐 *harness.DeepAgent）。
type fakeDeepConfigAgent struct {
	*fakeBaseAgent
	cfg *hschema.DeepAgentConfig
}

// DeepConfig 返回 DeepAgent 运行时配置。
func (f *fakeDeepConfigAgent) DeepConfig() *hschema.DeepAgentConfig { return f.cfg }

// newTestDeepConfig 构造带临时工作目录与本地 SysOperation 的 deep_config。
func newTestDeepConfig(t *testing.T) (*hschema.DeepAgentConfig, string) {
	t.Helper()
	root := t.TempDir()
	return &hschema.DeepAgentConfig{
		Workspace: hworkspace.NewWorkspace(root, "cn"),
		SysOperation: sysop.NewLocalSysOperation(sysop.NewSysOperationCard(
			sysop.WithSysOpMode(sysop.OperationModeLocal),
		)),
		Language: "cn",
		Card:     agentschema.NewAgentCard(),
	}, root
}

// TestNewTodoToolFromDeepConfig_构造后可读写同一文件 验证从 deep_config 构造的句柄
// 指向 {workspace}/todo/{session}/todo.json（与模型调用的 todo_modify 同一持久层）。
func TestNewTodoToolFromDeepConfig_构造后可读写同一文件(t *testing.T) {
	cfg, root := newTestDeepConfig(t)

	loader := newTodoToolFromDeepConfig(cfg, "")
	if loader == nil {
		t.Fatal("正常 deep_config 应构造出 TodoTool")
	}
	saver, ok := loader.(interface {
		SaveTodos(ctx context.Context, sessionID string, todos []hschema.TodoItem) error
	})
	if !ok {
		t.Fatalf("构造出的 TodoTool 应支持 SaveTodos, got %T", loader)
	}

	// 预创建目录，避免依赖写接口的自动建目录行为
	sessionDir := filepath.Join(root, "todo", "sess-1")
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatal(err)
	}

	todos := []hschema.TodoItem{{ID: "a", Content: "任务a", Status: hschema.TodoStatusPending}}
	if err := saver.SaveTodos(context.Background(), "sess-1", todos); err != nil {
		t.Fatalf("SaveTodos 失败: %v", err)
	}

	// 文件落到 workspace todo 节点下
	if _, err := os.Stat(filepath.Join(sessionDir, "todo.json")); err != nil {
		t.Errorf("todo.json 应写入 workspace todo 节点: %v", err)
	}

	got, err := loader.LoadTodos(context.Background(), "sess-1")
	if err != nil {
		t.Fatalf("LoadTodos 失败: %v", err)
	}
	if len(got) != 1 || got[0].ID != "a" {
		t.Errorf("读回内容不符: %v", got)
	}
}

// TestNewTodoToolFromDeepConfig_依赖缺失返回nil 验证防御分支（Python 返回 None）。
func TestNewTodoToolFromDeepConfig_依赖缺失返回nil(t *testing.T) {
	cfg, _ := newTestDeepConfig(t)

	cases := []struct {
		name string
		cfg  *hschema.DeepAgentConfig
	}{
		{"nil 配置", nil},
		{"workspace 为 nil", &hschema.DeepAgentConfig{SysOperation: cfg.SysOperation}},
		{"sysOperation 为 nil", &hschema.DeepAgentConfig{Workspace: cfg.Workspace}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := newTodoToolFromDeepConfig(c.cfg, "cn"); got != nil {
				t.Errorf("依赖缺失应返回 nil, got %T", got)
			}
		})
	}
}

// TestGetTodoTool_懒创建并缓存 验证 rail 从 agent 的 deep_config 懒建并缓存（对齐 _get_todo_tool）。
func TestGetTodoTool_懒创建并缓存(t *testing.T) {
	cfg, _ := newTestDeepConfig(t)
	rail := NewJiuClawStreamEventRail()
	rail.deepAgent = &fakeDeepConfigAgent{fakeBaseAgent: &fakeBaseAgent{}, cfg: cfg}

	first := rail.getTodoTool()
	if first == nil {
		t.Fatal("deep_config 齐全时应懒创建 TodoTool")
	}
	second := rail.getTodoTool()
	if first != second {
		t.Error("第二次调用应返回缓存的同一实例")
	}
}

// TestGetTodoTool_非DeepAgent返回nil 验证 agent 不实现 deepConfigProvider 时返回 nil。
func TestGetTodoTool_非DeepAgent返回nil(t *testing.T) {
	rail := NewJiuClawStreamEventRail()
	if got := rail.getTodoTool(); got != nil {
		t.Errorf("deepAgent 为 nil 应返回 nil, got %T", got)
	}

	// fakeBaseAgent 无 DeepConfig() → 断言失败 → nil（对齐 Python rail 仅 DeepAgent 生效）
	rail.deepAgent = &fakeBaseAgent{}
	if got := rail.getTodoTool(); got != nil {
		t.Errorf("非 DeepAgent 应返回 nil, got %T", got)
	}
}

// TestStreamEventRail_装配钩子 补齐构造器/注入器/Init-Uninit 覆盖（15.20 遗留）。
func TestStreamEventRail_装配钩子(t *testing.T) {
	rail := NewJiuClawStreamEventRailWithIdentity("  MemberA ", " LEADER ")
	if rail.memberName != "MemberA" || rail.role != "leader" {
		t.Fatalf("构造应 Trim/ToLower: %q/%q", rail.memberName, rail.role)
	}
	if rail.Priority() != 80 {
		t.Fatal("优先级应 80")
	}
	if rail.RootPermissionQueue() != nil {
		t.Fatal("未注入应 nil")
	}
	var nilQueue RootPermissionQueueAccessor
	rail.SetRootPermissionQueue(nilQueue)
	if rail.RootPermissionQueue() != nilQueue {
		t.Fatal("注入后应可读回")
	}
	var emptyDeps InterruptionProjectionDeps
	rail.SetInterruptionProjectionDeps(emptyDeps)
	if rail.ProjectionDeps().ProjectCompleteInterruption != nil {
		t.Fatal("空依赖应可读回")
	}
	if err := rail.Init(context.Background(), nil); err != nil {
		t.Fatalf("Init 应无错: %v", err)
	}
	if err := rail.Uninit(nil); err != nil {
		t.Fatalf("Uninit 应无错: %v", err)
	}
}

// TestStreamEventRail_AfterModelCall与异常修复 补齐 AfterModelCall/OnModelException
// （15.20 遗留：nil ModelContext 走静默分支）。
func TestStreamEventRail_AfterModelCall与异常修复(t *testing.T) {
	rail := NewJiuClawStreamEventRailWithIdentity("m", "leader")
	cbc := sainterfaces.NewAgentCallbackContext(nil, nil, nil)
	if err := rail.AfterModelCall(context.Background(), cbc); err != nil {
		t.Fatalf("AfterModelCall 应无错: %v", err)
	}
	if err := rail.OnModelException(context.Background(), cbc); err != nil {
		t.Fatalf("nil ModelContext 应静默无错: %v", err)
	}
}

// TestStreamEventRail_GetPromptLanguage回落链 补齐语言解析分支（15.20 遗留）。
func TestStreamEventRail_GetPromptLanguage回落链(t *testing.T) {
	rail := NewJiuClawStreamEventRailWithIdentity("m", "leader")
	if got := rail.getPromptLanguage(); got != "cn" {
		t.Fatalf("nil deepAgent 应回落 cn, got %q", got)
	}
	rail.deepAgent = &fakeBaseAgent{}
	if got := rail.getPromptLanguage(); got != "cn" {
		t.Fatalf("空语言应回落 cn, got %q", got)
	}
}
