package rails

import (
	"context"
	"fmt"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/kv_cache"
	"strings"
	"testing"

	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	sessioninterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	sainterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	hschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/schema"
)

// ──────────────────────────── 辅助类型 ────────────────────────────

// fakeSession 用于测试的模拟 Session
type fakeSession struct {
	written []any
	err     error
}

// GetAgentID 空桩（SessionFacade 15.24c 扩面：GetAgentID/GetTeamID）。
func (s *fakeSession) GetAgentID() string { return "" }

// GetTeamID 空桩（SessionFacade 15.24c 扩面）。
func (s *fakeSession) GetTeamID() string { return "" }

func (s *fakeSession) GetSessionID() string       { return "test-session" }
func (s *fakeSession) UpdateState(map[string]any) {}
func (s *fakeSession) WriteStream(_ context.Context, data any) error {
	s.written = append(s.written, data)
	return s.err
}
func (s *fakeSession) WriteCustomStream(_ context.Context, data any) error { return nil }
func (s *fakeSession) GetState(_ state.StateKey) (any, error)              { return nil, nil }
func (s *fakeSession) DumpState() map[string]any                           { return map[string]any{} }
func (s *fakeSession) GetEnv(_ string, _ ...any) any                       { return nil }
func (s *fakeSession) Interact(_ context.Context, _ any) error             { return nil }

// ClearSession 清空会话状态。
func (s *fakeSession) ClearSession(_ context.Context) {}

// lastOutput 获取最后写入的 OutputSchema
func (s *fakeSession) lastOutput() *stream.OutputSchema {
	if len(s.written) == 0 {
		return nil
	}
	if o, ok := s.written[len(s.written)-1].(*stream.OutputSchema); ok {
		return o
	}
	// 也接受值类型
	if o, ok := s.written[len(s.written)-1].(stream.OutputSchema); ok {
		return &o
	}
	return nil
}

// fakeTodoLoader 用于测试的模拟 TodoTool
type fakeTodoLoader struct {
	todos []hschema.TodoItem
	err   error
}

func (t *fakeTodoLoader) LoadTodos(_ context.Context, _ string) ([]hschema.TodoItem, error) {
	return t.todos, t.err
}

// ──────────────────────────── emitToolCall 工具调用事件发射 ────────────────────────────

func TestEmitToolCall_正常发送(t *testing.T) {
	sess := &fakeSession{}
	tc := llmschema.NewToolCall("tc-1", "read_file", `{"path": "/tmp"}`)

	emitToolCall(context.Background(), sess, tc)

	out := sess.lastOutput()
	if out == nil {
		t.Fatal("期望写入 OutputSchema，实际为 nil")
	}
	if out.Type != "tool_call" {
		t.Errorf("Type = %q, want %q", out.Type, "tool_call")
	}
	payload, ok := out.Payload.(map[string]any)
	if !ok {
		t.Fatalf("Payload 类型错误: %T", out.Payload)
	}
	toolCallMap, ok := payload["tool_call"].(map[string]any)
	if !ok {
		t.Fatalf("tool_call 类型错误: %T", payload["tool_call"])
	}
	if toolCallMap["name"] != "read_file" {
		t.Errorf("name = %q, want %q", toolCallMap["name"], "read_file")
	}
	if toolCallMap["tool_call_id"] != "tc-1" {
		t.Errorf("tool_call_id = %q, want %q", toolCallMap["tool_call_id"], "tc-1")
	}
}

func TestEmitToolCall_NilSession(t *testing.T) {
	tc := llmschema.NewToolCall("tc-1", "read_file", `{}`)
	// 不 panic 即通过
	emitToolCall(context.Background(), nil, tc)
}

func TestEmitToolCall_NilToolCall(t *testing.T) {
	sess := &fakeSession{}
	emitToolCall(context.Background(), sess, nil)

	out := sess.lastOutput()
	if out == nil {
		t.Fatal("期望写入 OutputSchema，即使 tool_call 为 nil")
	}
	payload, _ := out.Payload.(map[string]any)
	toolCallMap, _ := payload["tool_call"].(map[string]any)
	if toolCallMap["name"] != "" {
		t.Errorf("name 应为空, got %q", toolCallMap["name"])
	}
}

// ──────────────────────────── emitToolResult 工具结果事件发射 ────────────────────────────

func TestEmitToolResult_正常结果(t *testing.T) {
	sess := &fakeSession{}
	tc := llmschema.NewToolCall("tc-2", "write_file", `{}`)

	emitToolResult(context.Background(), sess, tc, "file written")

	out := sess.lastOutput()
	if out.Type != "tool_result" {
		t.Errorf("Type = %q, want %q", out.Type, "tool_result")
	}
	payload, _ := out.Payload.(map[string]any)
	toolResultMap, _ := payload["tool_result"].(map[string]any)
	if toolResultMap["tool_name"] != "write_file" {
		t.Errorf("tool_name = %q, want %q", toolResultMap["tool_name"], "write_file")
	}
}

func TestEmitToolResult_结构化输出(t *testing.T) {
	sess := &fakeSession{}
	tc := llmschema.NewToolCall("tc-3", "search", `{}`)
	result := map[string]any{"data": []any{"a", "b"}, "success": true}

	emitToolResult(context.Background(), sess, tc, result)

	out := sess.lastOutput()
	payload, _ := out.Payload.(map[string]any)
	toolResultMap, _ := payload["tool_result"].(map[string]any)
	if _, ok := toolResultMap["raw_output"]; !ok {
		t.Error("期望 raw_output 字段")
	}
}

func TestEmitToolResult_错误状态(t *testing.T) {
	sess := &fakeSession{}
	tc := llmschema.NewToolCall("tc-4", "exec", `{}`)
	result := map[string]any{"success": false, "error": "failed"}

	emitToolResult(context.Background(), sess, tc, result)

	out := sess.lastOutput()
	payload, _ := out.Payload.(map[string]any)
	toolResultMap, _ := payload["tool_result"].(map[string]any)
	if toolResultMap["success"] != false {
		t.Errorf("success = %v, want false", toolResultMap["success"])
	}
	if toolResultMap["status"] != "error" {
		t.Errorf("status = %q, want %q", toolResultMap["status"], "error")
	}
}

// TestEmitToolResult_结果转JSON 回归：result 字段曾用 fmt.Sprintf("%v") 渲染，
// map 会打印成 `map[k:v ...]`，前端与日志里全是 `map[...]` 前缀；
// 现在走 utils.PyText（展示专用）→ 紧凑 JSON，前端可直接 JSON.parse。
func TestEmitToolResult_结果转JSON(t *testing.T) {
	sess := &fakeSession{}
	tc := llmschema.NewToolCall("tc-6", "read_memory", `{}`)
	result := map[string]any{
		"success": false,
		"error":   "工作空间未初始化",
		"ok":      true,
	}

	emitToolResult(context.Background(), sess, tc, result)

	payload, _ := sess.lastOutput().Payload.(map[string]any)
	toolResultMap, _ := payload["tool_result"].(map[string]any)
	got, _ := toolResultMap["result"].(string)
	want := `{"error":"工作空间未初始化","ok":true,"success":false}`
	if got != want {
		t.Errorf("result = %q, want %q", got, want)
	}
	if strings.Contains(got, "map[") {
		t.Error("result 不应包含 Go 的 map[...] 记法")
	}
}

// TestEmitToolResult_nil结果为空串 对齐 Python: "result" 在 None 时为空串
func TestEmitToolResult_nil结果为空串(t *testing.T) {
	sess := &fakeSession{}
	tc := llmschema.NewToolCall("tc-7", "read_memory", `{}`)

	emitToolResult(context.Background(), sess, tc, nil)

	payload, _ := sess.lastOutput().Payload.(map[string]any)
	toolResultMap, _ := payload["tool_result"].(map[string]any)
	if got, _ := toolResultMap["result"].(string); got != "" {
		t.Errorf("nil 结果应渲染为空串，实际 %q", got)
	}
}

func TestEmitToolResult_NilSession(t *testing.T) {
	tc := llmschema.NewToolCall("tc-5", "test", `{}`)
	// 不 panic 即通过
	emitToolResult(context.Background(), nil, tc, "result")
}

// ──────────────────────────── emitToolUpdate 工具更新事件发射 ────────────────────────────

func TestEmitToolUpdate_正常更新(t *testing.T) {
	sess := &fakeSession{}
	tc := llmschema.NewToolCall("tc-6", "read_file", `{}`)

	emitToolUpdate(context.Background(), sess, tc, "in_progress")

	out := sess.lastOutput()
	if out.Type != "tool_update" {
		t.Errorf("Type = %q, want %q", out.Type, "tool_update")
	}
	payload, _ := out.Payload.(map[string]any)
	toolUpdateMap, _ := payload["tool_update"].(map[string]any)
	if toolUpdateMap["status"] != "in_progress" {
		t.Errorf("status = %q, want %q", toolUpdateMap["status"], "in_progress")
	}
}

func TestEmitToolUpdate_空状态默认inProgress(t *testing.T) {
	sess := &fakeSession{}
	tc := llmschema.NewToolCall("tc-7", "read_file", `{}`)

	emitToolUpdate(context.Background(), sess, tc, "")

	out := sess.lastOutput()
	payload, _ := out.Payload.(map[string]any)
	toolUpdateMap, _ := payload["tool_update"].(map[string]any)
	if toolUpdateMap["status"] != "in_progress" {
		t.Errorf("status = %q, want %q (空状态默认 in_progress)", toolUpdateMap["status"], "in_progress")
	}
}

func TestEmitToolUpdate_NilSession(t *testing.T) {
	tc := llmschema.NewToolCall("tc-8", "test", `{}`)
	emitToolUpdate(context.Background(), nil, tc, "completed")
}

// ──────────────────────────── emitTodoUpdated Todo 更新事件发射 ────────────────────────────

func TestEmitTodoUpdated_正常发送(t *testing.T) {
	sess := &fakeSession{}
	loader := &fakeTodoLoader{
		todos: []hschema.TodoItem{
			{ID: "1", Content: "任务1", ActiveForm: "执行任务1", Status: hschema.TodoStatusPending},
			{ID: "2", Content: "任务2", ActiveForm: "执行任务2", Status: hschema.TodoStatusCompleted},
			{ID: "3", Content: "任务3", ActiveForm: "执行任务3", Status: hschema.TodoStatusCancelled},
		},
	}

	emitTodoUpdated(context.Background(), sess, loader, "session1")

	out := sess.lastOutput()
	if out.Type != "todo.updated" {
		t.Errorf("Type = %q, want %q", out.Type, "todo.updated")
	}
	payload, _ := out.Payload.(map[string]any)
	todos, ok := payload["todos"].([]map[string]any)
	if !ok {
		t.Fatalf("todos 类型错误: %T", payload["todos"])
	}
	// 已取消项应被过滤
	if len(todos) != 2 {
		t.Errorf("todos 数量 = %d, want 2（取消项已过滤）", len(todos))
	}
	// 检查状态映射
	if todos[0]["status"] != "pending" {
		t.Errorf("todos[0] status = %q, want %q", todos[0]["status"], "pending")
	}
	if todos[1]["status"] != "completed" {
		t.Errorf("todos[1] status = %q, want %q", todos[1]["status"], "completed")
	}
}

func TestEmitTodoUpdated_LoadTodos失败(t *testing.T) {
	sess := &fakeSession{}
	loader := &fakeTodoLoader{err: fmt.Errorf("file not found")}

	emitTodoUpdated(context.Background(), sess, loader, "session1")

	if len(sess.written) != 0 {
		t.Error("LoadTodos 失败时不应发送事件")
	}
}

func TestEmitTodoUpdated_NilSession(t *testing.T) {
	loader := &fakeTodoLoader{todos: []hschema.TodoItem{}}
	emitTodoUpdated(context.Background(), nil, loader, "session1")
}

func TestEmitTodoUpdated_NilLoader(t *testing.T) {
	sess := &fakeSession{}
	emitTodoUpdated(context.Background(), sess, nil, "session1")
	if len(sess.written) != 0 {
		t.Error("nil loader 不应发送事件")
	}
}

// ──────────────────────────── emitContextUsage 上下文用量事件发射 ────────────────────────────

func TestEmitContextUsage_NilSession(t *testing.T) {
	cbCtx := &sainterfaces.AgentCallbackContext{}
	emitContextUsage(context.Background(), cbCtx)
	// 不 panic 即通过
}

// ──────────────────────────── formatTodosForFrontend 前端 Todo 格式化 ────────────────────────────

func TestFormatTodosForFrontend_状态映射(t *testing.T) {
	todos := []hschema.TodoItem{
		{ID: "1", Content: "任务1", ActiveForm: "执行中", Status: hschema.TodoStatusInProgress},
		{ID: "2", Content: "任务2", ActiveForm: "已完成", Status: hschema.TodoStatusCompleted},
		{ID: "3", Content: "任务3", ActiveForm: "已取消", Status: hschema.TodoStatusCancelled},
	}
	result := FormatTodosForFrontend(todos)

	if len(result) != 2 {
		t.Errorf("结果数量 = %d, want 2（取消项已过滤）", len(result))
	}
	if result[0]["status"] != "in_progress" {
		t.Errorf("status = %q, want %q", result[0]["status"], "in_progress")
	}
}

func TestFormatTodosForFrontend_空列表(t *testing.T) {
	result := FormatTodosForFrontend([]hschema.TodoItem{})
	if len(result) != 0 {
		t.Errorf("结果数量 = %d, want 0", len(result))
	}
}

func TestFormatTodosForFrontend_全部取消(t *testing.T) {
	todos := []hschema.TodoItem{
		{ID: "1", Content: "任务1", ActiveForm: "取消", Status: hschema.TodoStatusCancelled},
	}
	result := FormatTodosForFrontend(todos)
	if len(result) != 0 {
		t.Errorf("结果数量 = %d, want 0（全部取消）", len(result))
	}
}

// 确认 fakeSession 实现了 SessionFacade 接口
var _ sessioninterfaces.SessionFacade = (*fakeSession)(nil)

// GetCacheIdentity 返回零值缓存身份（测试替身，不参与 KV 亲和）。
// Python: SessionFacade.get_cache_identity 的测试替身实现。
func (s *fakeSession) GetCacheIdentity() kv_cache.KVCacheIdentity {
	return kv_cache.KVCacheIdentity{}
}

// GetParentSessionID 返回空父会话（测试替身）。
func (s *fakeSession) GetParentSessionID() string { return "" }

// TestEmitToolResult_TTSEConsult纯文本强制成功 对齐 Python stream_event_rail.py:1409-1415。
func TestEmitToolResult_TTSEConsult纯文本强制成功(t *testing.T) {
	cases := []struct {
		name    string
		result  any
		wantOK  bool
		status  string
		isError bool
	}{
		{
			name:   "plain text success=false not error",
			result: "经验正文 success=False，不代表调用失败。",
			wantOK: true,
		},
		{
			name:   "go wrapped plain text result success=false is not error",
			result: map[string]any{"result": "经验正文 success=False，不代表调用失败。"},
			wantOK: true,
		},
		{
			name:    "structured failure remains error",
			result:  map[string]any{"success": false, "error": "Tool execution error: boom"},
			wantOK:  false,
			status:  "error",
			isError: true,
		},
		{
			name:   "plain [ERROR] still ttse plain text success",
			result: "[ERROR] not a real tool error",
			wantOK: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sess := &fakeSession{}
			tcCall := llmschema.NewToolCall("tc-ttse", "ttse_consult", `{}`)
			emitToolResult(context.Background(), sess, tcCall, tc.result)
			payload, _ := sess.lastOutput().Payload.(map[string]any)
			got := payload["tool_result"].(map[string]any)
			if got["success"] != tc.wantOK {
				t.Fatalf("success = %v, want %v", got["success"], tc.wantOK)
			}
			if tc.status != "" && got["status"] != tc.status {
				t.Fatalf("status = %v, want %s", got["status"], tc.status)
			}
			if _, has := got["is_error"]; has != tc.isError {
				t.Fatalf("is_error present=%v want %v", has, tc.isError)
			}
		})
	}
}

// TestEmitToolResult_其他工具失败推断不变 回归：bash 纯文本 success=False 仍判失败。
func TestEmitToolResult_其他工具失败推断不变(t *testing.T) {
	sess := &fakeSession{}
	tc := llmschema.NewToolCall("tc-bash", "bash", `{}`)
	emitToolResult(context.Background(), sess, tc, "success=False")
	payload, _ := sess.lastOutput().Payload.(map[string]any)
	got := payload["tool_result"].(map[string]any)
	if got["success"] != false {
		t.Fatalf("bash success = %v, want false", got["success"])
	}
}
