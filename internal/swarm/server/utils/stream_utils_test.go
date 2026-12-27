package utils

import (
	"strings"
	"testing"
	"time"

	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// makeOutput 创建 OutputSchema 用于测试
func makeOutput(chunkType string, payload map[string]any) *stream.OutputSchema {
	return &stream.OutputSchema{
		Type:    chunkType,
		Payload: payload,
	}
}

func TestParseStreamChunk_nil(t *testing.T) {
	result := ParseStreamChunk(nil, nil, nil, nil, false)
	if result != nil {
		t.Errorf("nil input 应返回 nil, 实际 %v", result)
	}
}

func TestParseStreamChunk_controllerOutput_taskCompletion(t *testing.T) {
	output := makeOutput("controller_output", map[string]any{"type": "task_completion"})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result != nil {
		t.Errorf("task_completion 应返回 nil, 实际 %v", result)
	}
}

func TestParseStreamChunk_controllerOutput_taskFailed(t *testing.T) {
	output := makeOutput("controller_output", map[string]any{
		"type": "task_failed",
		"data": []any{
			map[string]any{"text": "执行超时"},
			map[string]any{"code": 500},
		},
	})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result["event_type"] != "chat.error" {
		t.Errorf("期望 chat.error, 实际 %v", result["event_type"])
	}
	if result["error"] != "执行超时" {
		t.Errorf("期望 '执行超时', 实际 %v", result["error"])
	}
}

func TestParseStreamChunk_controllerOutput_taskFailed_无data(t *testing.T) {
	output := makeOutput("controller_output", map[string]any{"type": "task_failed"})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result["event_type"] != "chat.error" {
		t.Errorf("期望 chat.error, 实际 %v", result["event_type"])
	}
	if result["error"] != "任务执行失败" {
		t.Errorf("期望默认错误信息, 实际 %v", result["error"])
	}
}

func TestParseStreamChunk_controllerOutput_interaction(t *testing.T) {
	// S-04: 对齐 Python — controller_output 先搜索 __interaction__，找到则委托 converter 解析
	output := makeOutput("controller_output", map[string]any{
		"type":    "__interaction__",
		"payload": map[string]any{"request_id": "req-1"},
	})
	converter := func(interactions []map[string]any) map[string]any {
		return map[string]any{"event_type": "chat.ask_user_question", "data": interactions}
	}
	result := ParseStreamChunk(output, nil, nil, converter, false)
	// controller_output 搜索到 __interaction__ 后委托 converter，返回 chat.ask_user_question
	if result["event_type"] != "chat.ask_user_question" {
		t.Errorf("controller_output 发现 __interaction__ 后应委托 converter, 期望 chat.ask_user_question, 实际 %v", result["event_type"])
	}
}

func TestParseStreamChunk_controllerOutput_default(t *testing.T) {
	output := makeOutput("controller_output", map[string]any{"type": "other", "data": "hello"})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result["event_type"] != "chat.delta" {
		t.Errorf("期望 chat.delta, 实际 %v", result["event_type"])
	}
}

func TestParseStreamChunk_contentChunk(t *testing.T) {
	output := makeOutput("content_chunk", map[string]any{"content": "hello"})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result["event_type"] != "chat.delta" {
		t.Errorf("期望 chat.delta, 实际 %v", result["event_type"])
	}
	if result["content"] != "hello" {
		t.Errorf("期望 hello, 实际 %v", result["content"])
	}
}

func TestParseStreamChunk_contentChunk_空内容(t *testing.T) {
	output := makeOutput("content_chunk", map[string]any{"content": ""})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result != nil {
		t.Errorf("空内容应返回 nil, 实际 %v", result)
	}
}

func TestParseStreamChunk_contentChunk_空白内容(t *testing.T) {
	output := makeOutput("content_chunk", map[string]any{"content": "   "})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result != nil {
		t.Errorf("空白内容应返回 nil, 实际 %v", result)
	}
}

func TestParseStreamChunk_answer_默认(t *testing.T) {
	output := makeOutput("answer", map[string]any{"output": "最终答案"})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result["event_type"] != "chat.final" {
		t.Errorf("期望 chat.final, 实际 %v", result["event_type"])
	}
	if result["content"] != "最终答案" {
		t.Errorf("期望 content='最终答案', 实际 %v", result["content"])
	}
}

// answer 载荷缺少 output 时 Python 取 `payload.get("output", {})` → content=""，
// 直接返回 None（不下发空答案）。此前 Go 用 fmt 打出 "<nil>" 当内容，凭空造出
// 一条 chat.final，前端会看到字面量 <nil>。
func TestParseStreamChunk_answer_缺output不下发(t *testing.T) {
	output := makeOutput("answer", map[string]any{"content": "最终答案"})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result != nil {
		t.Errorf("缺 output 应返回 nil, 实际 %v", result)
	}
}

func TestParseStreamChunk_answer_resultTypeError(t *testing.T) {
	output := makeOutput("answer", map[string]any{
		"result_type": "error",
		"output":      "未知错误",
	})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result["event_type"] != "chat.error" {
		t.Errorf("期望 chat.error, 实际 %v", result["event_type"])
	}
	if result["error"] != "未知错误" {
		t.Errorf("期望 '未知错误', 实际 %v", result["error"])
	}
}

func TestParseStreamChunk_answer_chunked(t *testing.T) {
	output := makeOutput("answer", map[string]any{
		"output": map[string]any{"output": "部分内容", "chunked": true},
	})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result["event_type"] != "chat.delta" {
		t.Errorf("is_chunked=true 期望 chat.delta, 实际 %v", result["event_type"])
	}
}

func TestParseStreamChunk_answer_hasStreamedContent(t *testing.T) {
	output := makeOutput("answer", map[string]any{
		"output": map[string]any{"output": "最终内容", "chunked": false},
	})
	result := ParseStreamChunk(output, nil, nil, nil, true)
	if result["event_type"] != "chat.final" {
		t.Errorf("hasStreamedContent=true 期望 chat.final, 实际 %v", result["event_type"])
	}
}

func TestParseStreamChunk_toolCall(t *testing.T) {
	output := makeOutput("tool_call", map[string]any{"name": "read_file"})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result["event_type"] != "chat.tool_call" {
		t.Errorf("期望 chat.tool_call, 实际 %v", result["event_type"])
	}
}

func TestParseStreamChunk_toolUpdate(t *testing.T) {
	output := makeOutput("tool_update", map[string]any{
		"tool_update": map[string]any{"progress": "50%", "status": "running"},
	})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result["event_type"] != "chat.tool_update" {
		t.Errorf("期望 chat.tool_update, 实际 %v", result["event_type"])
	}
	if result["progress"] != "50%" {
		t.Errorf("期望 progress='50%%', 实际 %v", result["progress"])
	}
	if result["status"] != "running" {
		t.Errorf("期望 status='running', 实际 %v", result["status"])
	}
}

func TestParseStreamChunk_toolResult(t *testing.T) {
	output := makeOutput("tool_result", map[string]any{
		"tool_result": map[string]any{
			"result":       "文件内容",
			"tool_name":    "read_file",
			"tool_call_id": "call-1",
			"success":      true,
		},
	})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result["event_type"] != "chat.tool_result" {
		t.Errorf("期望 chat.tool_result, 实际 %v", result["event_type"])
	}
	if result["result"] != "文件内容" {
		t.Errorf("期望 result='文件内容', 实际 %v", result["result"])
	}
	if result["tool_name"] != "read_file" {
		t.Errorf("期望 tool_name='read_file', 实际 %v", result["tool_name"])
	}
	if result["tool_call_id"] != "call-1" {
		t.Errorf("期望 tool_call_id='call-1', 实际 %v", result["tool_call_id"])
	}
	if result["success"] != true {
		t.Errorf("期望 success=true, 实际 %v", result["success"])
	}
}

func TestParseStreamChunk_toolResult_toolName回退(t *testing.T) {
	output := makeOutput("tool_result", map[string]any{
		"tool_result": map[string]any{
			"result": "ok",
			"name":   "legacy_name",
		},
	})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result["tool_name"] != "legacy_name" {
		t.Errorf("tool_name 应回退到 name, 实际 %v", result["tool_name"])
	}
}

func TestParseStreamChunk_toolResult_toolCallId回退(t *testing.T) {
	output := makeOutput("tool_result", map[string]any{
		"tool_result": map[string]any{
			"result":     "ok",
			"toolCallId": "tc-123",
		},
	})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result["tool_call_id"] != "tc-123" {
		t.Errorf("tool_call_id 应回退到 toolCallId, 实际 %v", result["tool_call_id"])
	}
}

func TestParseStreamChunk_toolResult_rawOutput回退(t *testing.T) {
	output := makeOutput("tool_result", map[string]any{
		"tool_result": map[string]any{
			"result":    "ok",
			"rawOutput": "raw data",
		},
	})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result["raw_output"] != "raw data" {
		t.Errorf("raw_output 应回退到 rawOutput, 实际 %v", result["raw_output"])
	}
}

func TestParseStreamChunk_toolResult_空result保持空串(t *testing.T) {
	// 工具执行失败时 result 就是空串（对齐 Python result_info.get("result", ...) 命中键），
	// 不能回退成整体 map 的字符串，否则前端会渲染出 map[result:… tool_name:…]。
	output := makeOutput("tool_result", map[string]any{
		"tool_result": map[string]any{
			"result":       "",
			"tool_name":    "write_file",
			"tool_call_id": "call-1",
		},
	})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result["result"] != "" {
		t.Errorf("空 result 应保持空串, 实际 %v", result["result"])
	}
	if result["tool_name"] != "write_file" {
		t.Errorf("期望 tool_name='write_file', 实际 %v", result["tool_name"])
	}
}

func TestParseStreamChunk_toolResult_result键缺失回退整体(t *testing.T) {
	// Python: result_info.get("result", str(result_info)) —— 只有键缺失才回退；
	// 回退文本走 PyText（紧凑 JSON），不再是 fmt 的 map[k:v] 形态。
	output := makeOutput("tool_result", map[string]any{
		"tool_result": map[string]any{
			"tool_name": "write_file",
		},
	})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	resultText, ok := result["result"].(string)
	if !ok || !strings.Contains(resultText, `"tool_name":"write_file"`) {
		t.Errorf("result 键缺失时应回退为紧凑 JSON, 实际 %v", result["result"])
	}
	if strings.HasPrefix(resultText, "map[") {
		t.Errorf("回退文本不应是 map[...] 形态, 实际 %v", resultText)
	}
}

func TestParseStreamChunk_error(t *testing.T) {
	output := makeOutput("error", map[string]any{"error": "something broke"})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result["event_type"] != "chat.error" {
		t.Errorf("期望 chat.error, 实际 %v", result["event_type"])
	}
}

func TestParseStreamChunk_thinking(t *testing.T) {
	output := makeOutput("thinking", map[string]any{"content": "思考中"})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result["event_type"] != "chat.processing_status" {
		t.Errorf("期望 chat.processing_status, 实际 %v", result["event_type"])
	}
	if result["is_processing"] != true {
		t.Errorf("期望 is_processing=true, 实际 %v", result["is_processing"])
	}
	if result["current_task"] != "thinking" {
		t.Errorf("期望 current_task=thinking, 实际 %v", result["current_task"])
	}
}

func TestParseStreamChunk_todoUpdated(t *testing.T) {
	output := makeOutput("todo.updated", map[string]any{
		"todos": []any{map[string]any{"id": "1", "text": "任务1"}},
	})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result["event_type"] != "todo.updated" {
		t.Errorf("期望 todo.updated, 实际 %v", result["event_type"])
	}
	todos, ok := result["todos"].([]any)
	if !ok || len(todos) != 1 {
		t.Errorf("期望 todos 列表长度 1, 实际 %v", result["todos"])
	}
}

func TestParseStreamChunk_todoUpdated_无todos(t *testing.T) {
	output := makeOutput("todo.updated", map[string]any{})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result["event_type"] != "todo.updated" {
		t.Errorf("期望 todo.updated, 实际 %v", result["event_type"])
	}
	todos, ok := result["todos"].([]any)
	if !ok || len(todos) != 0 {
		t.Errorf("无 todos 应返回空列表, 实际 %v", result["todos"])
	}
}

// TestParseStreamChunk_todoUpdated_结构体切片todos 覆盖生产端真实 payload 形态。
// stream_event_emit.formatTodosForFrontend 产出 []map[string]any，
// 只断言 []any 时该 payload 会被吞成空列表，前端任务栏表现为「永远暂无任务」。
func TestParseStreamChunk_todoUpdated_结构体切片todos(t *testing.T) {
	output := makeOutput("todo.updated", map[string]any{
		"todos": []map[string]any{
			{"id": "1", "content": "任务1", "activeForm": "执行任务1", "status": "in_progress"},
			{"id": "2", "content": "任务2", "activeForm": "执行任务2", "status": "pending"},
		},
	})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result["event_type"] != "todo.updated" {
		t.Fatalf("期望 todo.updated, 实际 %v", result["event_type"])
	}
	todos, ok := result["todos"].([]any)
	if !ok {
		t.Fatalf("todos 类型 = %T, want []any", result["todos"])
	}
	if len(todos) != 2 {
		t.Fatalf("期望 todos 列表长度 2, 实际 %v", result["todos"])
	}
	first, isMap := todos[0].(map[string]any)
	if !isMap || first["id"] != "1" || first["status"] != "in_progress" {
		t.Errorf("todos[0] = %v, want map[id:1 status:in_progress]", todos[0])
	}
}

// TestParseStreamChunk_todoUpdated_非法形态 未知形态不得 panic，按空列表下发（并打 Warn）。
func TestParseStreamChunk_todoUpdated_非法形态(t *testing.T) {
	output := makeOutput("todo.updated", map[string]any{"todos": "not-a-list"})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result["event_type"] != "todo.updated" {
		t.Fatalf("期望 todo.updated, 实际 %v", result["event_type"])
	}
	todos, ok := result["todos"].([]any)
	if !ok {
		t.Fatalf("todos 类型 = %T, want []any", result["todos"])
	}
	if len(todos) != 0 {
		t.Errorf("非法形态应下发空列表, 实际 %v", todos)
	}
}

func TestParseStreamChunk_contextUsage(t *testing.T) {
	usage := &UsageAccumulator{}
	// 载荷是 context-usage.v1 快照：必须整份展开，不能只挑 3 个旧键
	output := makeOutput("context.usage", map[string]any{
		"event_type":                "context.usage",
		"schema_version":            "context-usage.v1",
		"phase":                     "post_call",
		"request_id":                "sess-1-123",
		"product_session_id":        "sess-1",
		"context_window":            map[string]any{"limit_tokens": 128000, "input_tokens": 64000},
		"parts":                     map[string]any{"messages": map[string]any{"tokens": 64000}},
		"session_kv_cache_hit_rate": nil,
	})
	result := ParseStreamChunk(output, usage, nil, nil, false)
	if result["event_type"] != "context.usage" {
		t.Errorf("期望 context.usage, 实际 %v", result["event_type"])
	}
	// 前端校验的三要素必须透传
	if result["schema_version"] != "context-usage.v1" {
		t.Errorf("期望透传 schema_version, 实际 %v", result["schema_version"])
	}
	if result["phase"] != "post_call" {
		t.Errorf("期望透传 phase, 实际 %v", result["phase"])
	}
	if result["request_id"] != "sess-1-123" {
		t.Errorf("期望透传 request_id, 实际 %v", result["request_id"])
	}
	window, ok := result["context_window"].(map[string]any)
	if !ok {
		t.Fatalf("期望 context_window 为对象, 实际 %T", result["context_window"])
	}
	if window["input_tokens"] != 64000 {
		t.Errorf("期望 context_window.input_tokens=64000, 实际 %v", window["input_tokens"])
	}
	if _, ok := result["parts"].(map[string]any); !ok {
		t.Fatalf("期望 parts 为对象, 实际 %T", result["parts"])
	}
}

func TestParseStreamChunk_contextCompressionState(t *testing.T) {
	output := makeOutput("context.compression_state", map[string]any{
		"status":       "in_progress",
		"phase":        "compressing",
		"processor":    "test_processor",
		"summary":      "test summary",
		"operation_id": "op-123",
	})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result["event_type"] != "context.compression_state" {
		t.Errorf("期望 context.compression_state, 实际 %v", result["event_type"])
	}
	if result["status"] != "in_progress" {
		t.Errorf("期望 status=in_progress, 实际 %v", result["status"])
	}
	if result["phase"] != "compressing" {
		t.Errorf("期望 phase=compressing, 实际 %v", result["phase"])
	}
	if result["processor"] != "test_processor" {
		t.Errorf("期望 processor=test_processor, 实际 %v", result["processor"])
	}
	if result["summary"] != "test summary" {
		t.Errorf("期望 summary=test summary, 实际 %v", result["summary"])
	}
	if result["operation_id"] != "op-123" {
		t.Errorf("期望 operation_id=op-123, 实际 %v", result["operation_id"])
	}
}

func TestParseStreamChunk_askUserQuestion_去重(t *testing.T) {
	emittedIDs := map[string]bool{}
	output := makeOutput("ask_user_question", map[string]any{"request_id": "req-1", "questions": []any{}})

	// 第一次应返回事件
	result1 := ParseStreamChunk(output, nil, emittedIDs, nil, false)
	if result1["event_type"] != "chat.ask_user_question" {
		t.Errorf("第一次应返回 ask_user_question, 实际 %v", result1["event_type"])
	}

	// 第二次相同 requestID 应返回 nil（去重）
	result2 := ParseStreamChunk(output, nil, emittedIDs, nil, false)
	if result2 != nil {
		t.Errorf("去重后应返回 nil, 实际 %v", result2)
	}
}

func TestParseStreamChunk_askUserQuestion_无RequestID不去重(t *testing.T) {
	emittedIDs := map[string]bool{}
	output := makeOutput("ask_user_question", map[string]any{"questions": []any{}})
	result := ParseStreamChunk(output, nil, emittedIDs, nil, false)
	if result["event_type"] != "chat.ask_user_question" {
		t.Errorf("无 requestID 不去重, 期望 ask_user_question, 实际 %v", result["event_type"])
	}
}

func TestParseStreamChunk_interaction_有converter(t *testing.T) {
	converter := func(interactions []map[string]any) map[string]any {
		return map[string]any{
			"event_type": "chat.ask_user_question",
			"payload":    interactions,
		}
	}
	// 非 activate_confirm 类型 → 走 converter
	output := makeOutput("__interaction__", map[string]any{"type": "ask_user"})
	result := ParseStreamChunk(output, nil, nil, converter, false)
	if result["event_type"] != "chat.ask_user_question" {
		t.Errorf("有 converter 且非 activate_confirm 时应委托转换, 实际 %v", result["event_type"])
	}
}

func TestParseStreamChunk_interaction_activateConfirm(t *testing.T) {
	// S-03: activate_confirm 先于 converter 检查
	converter := func(interactions []map[string]any) map[string]any {
		return map[string]any{"event_type": "chat.ask_user_question"}
	}
	output := makeOutput("__interaction__", map[string]any{
		"interaction_type": "activate_confirm",
		"interaction_id":   "int-123",
		"extension_name":   "test_ext",
		"runtime_path":     "/tmp/runtime",
	})
	result := ParseStreamChunk(output, nil, nil, converter, false)
	if result["event_type"] != "harness.activate_interaction" {
		t.Errorf("activate_confirm 应返回 harness.activate_interaction, 实际 %v", result["event_type"])
	}
	if result["interaction_type"] != "activate_confirm" {
		t.Errorf("期望 interaction_type=activate_confirm, 实际 %v", result["interaction_type"])
	}
	if result["interaction_id"] != "int-123" {
		t.Errorf("期望 interaction_id=int-123, 实际 %v", result["interaction_id"])
	}
}

func TestParseStreamChunk_interaction_无converter(t *testing.T) {
	output := makeOutput("__interaction__", map[string]any{"type": "ask_user"})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result["event_type"] != "chat.interaction" {
		t.Errorf("无 converter 时应回退为 chat.interaction, 实际 %v", result["event_type"])
	}
}

func TestParseStreamChunk_specialTypes(t *testing.T) {
	// S-04: 五种 harness 类型各有独立的 event_type 和结构
	tests := []struct {
		chunkType string
		payload   map[string]any
		wantEvent string
	}{
		{"message", map[string]any{"content": "hello", "stage": "test"}, "harness.message"},
		{"stage_result", map[string]any{"stage": "build", "status": "success"}, "harness.stage_result"},
		{"extension_ready", map[string]any{"extension_name": "ext1"}, "harness.extension_ready"},
		{"harness_session_finished", map[string]any{"pipeline": "p1", "status": "success"}, "harness.session_finished"},
	}
	for _, tt := range tests {
		output := makeOutput(tt.chunkType, tt.payload)
		result := ParseStreamChunk(output, nil, nil, nil, false)
		if result["event_type"] != tt.wantEvent {
			t.Errorf("类型 %s 期望 %s, 实际 %v", tt.chunkType, tt.wantEvent, result["event_type"])
		}
	}

	// activate_testing_guide 特殊：返回 chat.delta
	output := makeOutput("activate_testing_guide", map[string]any{"text": "guide text"})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result["event_type"] != "chat.delta" {
		t.Errorf("activate_testing_guide 期望 chat.delta, 实际 %v", result["event_type"])
	}
}

func TestParseStreamChunk_defaultFallback(t *testing.T) {
	// M-04: default 分支对非 team 事件透传所有键，event_type = "chat." + chunkType
	output := makeOutput("custom_event", map[string]any{"content": "value"})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result["event_type"] != "chat.custom_event" {
		t.Errorf("默认类型期望 chat.custom_event, 实际 %v", result["event_type"])
	}
	if result["content"] != "value" {
		t.Errorf("期望 content=value, 实际 %v", result["content"])
	}
}

func TestParseStreamChunk_defaultFallback_team(t *testing.T) {
	output := makeOutput("team_event", map[string]any{
		"event_type": "team.runtime_ready",
		"status":     "ok",
	})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result["event_type"] != "team.runtime_ready" {
		t.Errorf("team 命名空间应直传, 实际 %v", result["event_type"])
	}
}

func TestParseStreamChunk_defaultFallback_空payload(t *testing.T) {
	output := makeOutput("custom_empty", map[string]any{})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result["event_type"] != "chat.custom_empty" {
		t.Errorf("空 payload 期望 chat.{chunkType}, 实际 %v", result["event_type"])
	}
}

func TestAccumulateUsage(t *testing.T) {
	usage := &UsageAccumulator{}
	AccumulateUsage(usage, map[string]any{
		"usage_metadata": map[string]any{
			"input_tokens":  100,
			"output_tokens": 50,
			"total_tokens":  150,
			"input_cost":    0.01,
			"output_cost":   0.02,
			"total_cost":    0.03,
		},
	})
	if usage.InputTokens != 100 {
		t.Errorf("InputTokens 期望 100, 实际 %d", usage.InputTokens)
	}
	if usage.OutputTokens != 50 {
		t.Errorf("OutputTokens 期望 50, 实际 %d", usage.OutputTokens)
	}
	if usage.InputCost != 0.01 {
		t.Errorf("InputCost 期望 0.01, 实际 %f", usage.InputCost)
	}
}

func TestAccumulateUsage_累加(t *testing.T) {
	usage := &UsageAccumulator{}
	AccumulateUsage(usage, map[string]any{"usage_metadata": map[string]any{"input_tokens": 100}})
	AccumulateUsage(usage, map[string]any{"usage_metadata": map[string]any{"input_tokens": 50}})
	if usage.InputTokens != 150 {
		t.Errorf("累加 InputTokens 期望 150, 实际 %d", usage.InputTokens)
	}
}

// TestAccumulateUsage_无usageMetadata不计入 锁定 Python 侧口径：
// usage_meta = payload.get("usage_metadata", {})，payload 顶层 token 键不参与累加。
// 平铺形状（payload 顶层直接放 input_tokens）是历史错误形状，必须落 0 而不是
// 悄悄累加，避免同一字段出现两套口径。
func TestAccumulateUsage_无usageMetadata不计入(t *testing.T) {
	usage := &UsageAccumulator{}
	AccumulateUsage(usage, map[string]any{"input_tokens": 100, "total_tokens": 150})
	if usage.InputTokens != 0 || usage.TotalTokens != 0 {
		t.Errorf("无 usage_metadata 时不应累加顶层 token 键，实际 %+v", *usage)
	}
}

func TestAccumulateUsage_nil(t *testing.T) {
	AccumulateUsage(nil, map[string]any{"usage_metadata": map[string]any{"input_tokens": 100}}) // 不 panic
	AccumulateUsage(&UsageAccumulator{}, nil)                                                   // 不 panic
}

// TestAccumulateUsage_非法usageMetadata 验证 usage_metadata 为非桥接形态
// （字符串等）时安全跳过：不 panic，也不累加。
func TestAccumulateUsage_非法usageMetadata(t *testing.T) {
	usage := &UsageAccumulator{}
	AccumulateUsage(usage, map[string]any{"usage_metadata": "not-a-map"})
	if usage.InputTokens != 0 || usage.TotalTokens != 0 {
		t.Errorf("非法 usage_metadata 不应累加，实际 %+v", *usage)
	}
}

// TestAccumulateUsage_嵌套usageMetadata 验证 llm_usage 的真实形状能被累加。
// 生产端 react_model_call.go 写的是 {"usage_metadata": {...}, "result_type": "answer"}，
// Python 侧读嵌套（interface_deep.py L4723-4736）；只读平铺键会得到 0，
// 进而因 usage.TotalTokens > 0 门禁导致 chat.usage_summary 整条丢失。
func TestAccumulateUsage_嵌套usageMetadata(t *testing.T) {
	usage := &UsageAccumulator{}
	AccumulateUsage(usage, map[string]any{
		"usage_metadata": map[string]any{
			"input_tokens":  1000,
			"output_tokens": 100,
			"total_tokens":  1100,
			"input_cost":    0.01,
			"output_cost":   0.02,
			"total_cost":    0.03,
		},
		"result_type": "answer",
	})
	if usage.InputTokens != 1000 || usage.OutputTokens != 100 || usage.TotalTokens != 1100 {
		t.Errorf("嵌套 usage_metadata 应被累加，实际 %+v", *usage)
	}
	if usage.TotalCost != 0.03 {
		t.Errorf("TotalCost 期望 0.03, 实际 %f", usage.TotalCost)
	}
}

// TestAccumulateUsage_嵌套结构体usageMetadata 验证 usage_metadata 为
// *llmschema.UsageMetadata 结构体时（未经 JSON 化的内存形态）同样能累加。
func TestAccumulateUsage_嵌套结构体usageMetadata(t *testing.T) {
	usage := &UsageAccumulator{}
	AccumulateUsage(usage, map[string]any{
		"usage_metadata": &llmschema.UsageMetadata{
			ModelName:    "mock-model",
			InputTokens:  120,
			OutputTokens: 20,
			TotalTokens:  140,
		},
	})
	if usage.InputTokens != 120 || usage.TotalTokens != 140 {
		t.Errorf("结构体形态 usage_metadata 应被累加，实际 %+v", *usage)
	}
}

func TestExtractStringFromPayload(t *testing.T) {
	payload := map[string]any{"key": "value"}
	if ExtractStringFromPayload(payload, "key") != "value" {
		t.Errorf("期望 value")
	}
	if ExtractStringFromPayload(payload, "missing") != "" {
		t.Errorf("缺失键期望空")
	}
}

func TestExtractIntFromPayload(t *testing.T) {
	payload := map[string]any{"count": float64(42)}
	if ExtractIntFromPayload(payload, "count") != 42 {
		t.Errorf("期望 42")
	}
}

func TestExtractFloatFromPayload(t *testing.T) {
	payload := map[string]any{"cost": float64(0.5)}
	if ExtractFloatFromPayload(payload, "cost") != 0.5 {
		t.Errorf("期望 0.5")
	}
}

func TestParseInteractionPayload_有converter(t *testing.T) {
	converter := func(interactions []map[string]any) map[string]any {
		return map[string]any{"event_type": "custom.event", "data": interactions}
	}
	result := ParseInteractionPayload(map[string]any{"type": "test"}, converter)
	if result["event_type"] != "custom.event" {
		t.Errorf("期望 custom.event, 实际 %v", result["event_type"])
	}
}

func TestParseInteractionPayload_无converter(t *testing.T) {
	payload := map[string]any{"type": "ask_user", "questions": []any{}}
	result := ParseInteractionPayload(payload, nil)
	if result["event_type"] != "chat.interaction" {
		t.Errorf("期望 chat.interaction, 实际 %v", result["event_type"])
	}
}

func TestSerializeValue_time(t *testing.T) {
	now := time.Now()
	result := SerializeValue(now)
	s, ok := result.(string)
	if !ok {
		t.Fatalf("期望 string, 实际 %T", result)
	}
	_, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Errorf("期望 RFC3339Nano 格式, 解析失败: %v", err)
	}
}

func TestSerializeValue_普通值(t *testing.T) {
	if SerializeValue("hello") != "hello" {
		t.Error("字符串应直传")
	}
	if SerializeValue(42) != 42 {
		t.Error("整数应直传")
	}
	if SerializeValue(nil) != nil {
		t.Error("nil 应直传")
	}
}

func TestFindInteractionPayloads_type为Interaction(t *testing.T) {
	obj := map[string]any{
		"type":    "__interaction__",
		"payload": map[string]any{"request_id": "req-1"},
	}
	result := FindInteractionPayloads(obj)
	if len(result) != 1 {
		t.Fatalf("期望 1 个结果, 实际 %d", len(result))
	}
	m, ok := result[0].(map[string]any)
	if !ok {
		t.Fatalf("期望 map, 实际 %T", result[0])
	}
	if m["request_id"] != "req-1" {
		t.Errorf("期望 req-1, 实际 %v", m["request_id"])
	}
}

func TestFindInteractionPayloads_askUserQuestion(t *testing.T) {
	obj := map[string]any{
		"event_type": "chat.ask_user_question",
		"request_id": "req-2",
		"questions":  []any{map[string]any{"question": "是否继续？"}},
	}
	result := FindInteractionPayloads(obj)
	if len(result) != 1 {
		t.Fatalf("期望 1 个结果, 实际 %d", len(result))
	}
	m, ok := result[0].(map[string]any)
	if !ok {
		t.Fatalf("期望 map, 实际 %T", result[0])
	}
	if m["id"] != "req-2" {
		t.Errorf("期望 req-2, 实际 %v", m["id"])
	}
}

func TestFindInteractionPayloads_嵌套(t *testing.T) {
	obj := map[string]any{
		"controller_output": map[string]any{
			"type":    "__interaction__",
			"payload": map[string]any{"data": "nested"},
		},
	}
	result := FindInteractionPayloads(obj)
	if len(result) != 1 {
		t.Fatalf("期望 1 个结果, 实际 %d", len(result))
	}
}

func TestFindInteractionPayloads_列表(t *testing.T) {
	obj := []any{
		map[string]any{"type": "__interaction__", "payload": "first"},
		map[string]any{"type": "__interaction__", "payload": "second"},
	}
	result := FindInteractionPayloads(obj)
	if len(result) != 2 {
		t.Fatalf("期望 2 个结果, 实际 %d", len(result))
	}
}

func TestFindInteractionPayloads_深度限制(t *testing.T) {
	// 构造 10 层嵌套
	inner := map[string]any{"type": "__interaction__", "payload": "deep"}
	for i := 0; i < 10; i++ {
		inner = map[string]any{"nested": inner}
	}
	result := FindInteractionPayloads(inner)
	if len(result) != 0 {
		t.Errorf("超过深度限制应返回空, 实际 %d", len(result))
	}
}

func TestFindInteractionPayloads_循环检测(t *testing.T) {
	// 用共享子 map 模拟循环引用
	shared := map[string]any{"type": "normal"}
	obj := map[string]any{
		"a": shared,
		"b": shared,
	}
	// 不应死循环
	result := FindInteractionPayloads(obj)
	_ = result
}

func TestFindInteractionPayloads_nil(t *testing.T) {
	result := FindInteractionPayloads(nil)
	if len(result) != 0 {
		t.Errorf("nil 应返回空, 实际 %d", len(result))
	}
}

func TestFindInteractionPayload_有匹配(t *testing.T) {
	obj := map[string]any{"type": "__interaction__", "payload": "found"}
	result := FindInteractionPayload(obj)
	if result != "found" {
		t.Errorf("期望 found, 实际 %v", result)
	}
}

func TestFindInteractionPayload_无匹配(t *testing.T) {
	result := FindInteractionPayload(map[string]any{"type": "other"})
	if result != nil {
		t.Errorf("无匹配应返回 nil, 实际 %v", result)
	}
}

// TestExtractAnySliceFromPayload 覆盖 payload 列表字段的两种真实形态与非法形态。
// payload 里的 list 在进程内有两种类型：JSON 反序列化得到 []any，
// 业务代码直接构造得到 []map[string]any（如 todo.updated 的 todos）。
// 只断言其中一种都会让另一种整块丢失。
func TestExtractAnySliceFromPayload(t *testing.T) {
	anyItems := []any{map[string]any{"id": "1"}}
	mapItems := []map[string]any{{"id": "1"}, {"id": "2"}}

	tests := []struct {
		name    string
		payload map[string]any
		wantLen int
		wantOK  bool
		wantID  string
	}{
		{name: "键缺失", payload: map[string]any{}, wantLen: 0, wantOK: true},
		{name: "值为nil", payload: map[string]any{"todos": nil}, wantLen: 0, wantOK: true},
		{name: "any切片", payload: map[string]any{"todos": anyItems}, wantLen: 1, wantOK: true, wantID: "1"},
		{name: "结构体切片", payload: map[string]any{"todos": mapItems}, wantLen: 2, wantOK: true, wantID: "1"},
		{name: "非法形态", payload: map[string]any{"todos": "not-a-list"}, wantLen: 0, wantOK: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := ExtractAnySliceFromPayload(tt.payload, "todos")
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOK)
			}
			if len(got) != tt.wantLen {
				t.Fatalf("len(got) = %d, want %d", len(got), tt.wantLen)
			}
			if tt.wantID == "" {
				return
			}
			first, isMap := got[0].(map[string]any)
			if !isMap {
				t.Fatalf("got[0] 类型 = %T, want map[string]any", got[0])
			}
			if first["id"] != tt.wantID {
				t.Errorf("got[0][id] = %v, want %v", first["id"], tt.wantID)
			}
		})
	}
}

// TestParseStreamChunk_chatSymphonyStatus 原样展开 payload
// （Python: interface_deep.py:21374-21380）。
func TestParseStreamChunk_chatSymphonyStatus(t *testing.T) {
	output := makeOutput("chat.symphony_status", map[string]any{
		"success": true, "graph_status": map[string]any{"exists": false},
	})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result == nil || result["event_type"] != "chat.symphony_status" {
		t.Fatalf("应输出 chat.symphony_status，实际 %v", result)
	}
	if result["success"] != true {
		t.Fatalf("success 应保留: %v", result)
	}
	if _, ok := result["graph_status"].(map[string]any); !ok {
		t.Fatalf("graph_status 应展开: %v", result)
	}
}

// TestParseStreamChunk_toolResult_Symphony字段 Python interface_deep.py:21239-21285
// 与 stream_utils.py:460-490 的字段并集应全部透传，raw_output 保持原载体。
func TestParseStreamChunk_toolResult_Symphony字段(t *testing.T) {
	resultInfo := map[string]any{
		"result":            "ok",
		"tool_name":         "symphony_compose_graph",
		"tool_call_id":      "call-1",
		"raw_output":        map[string]any{"planned_graph": map[string]any{"graph": map[string]any{"type": "planned_graph"}}},
		"rendered_result":   "rendered",
		"success":           true,
		"status":            "ready",
		"is_error":          false,
		"error":             "",
		"summary":           "summary",
		"reviewer_metadata": map[string]any{"k": "v"},
		"graph_status":      map[string]any{"exists": true},
		"graph_build":       map[string]any{"rebuilt": true},
		"direct_display":    true,
		"display_format":    "mermaid",
		"mermaid":           "graph TD",
	}
	output := makeOutput("tool_result", map[string]any{"tool_result": resultInfo})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if result == nil || result["event_type"] != "chat.tool_result" {
		t.Fatalf("应输出 chat.tool_result，实际 %v", result)
	}
	for _, key := range []string{
		"rendered_result", "error", "reviewer_metadata", "graph_status",
		"graph_build", "direct_display", "display_format", "mermaid",
		"success", "status", "is_error", "summary", "raw_output",
		"tool_name", "tool_call_id", "result",
	} {
		if _, exists := result[key]; !exists {
			t.Errorf("tool_result 缺字段 %q: %v", key, result)
		}
	}
}

// TestParseStreamChunk_toolResult_不含planned_graph顶层 planned_graph 维持 raw_output 载体。
func TestParseStreamChunk_toolResult_不含planned_graph顶层(t *testing.T) {
	output := makeOutput("tool_result", map[string]any{"tool_result": map[string]any{
		"result":     "ok",
		"raw_output": map[string]any{"planned_graph": map[string]any{"graph": map[string]any{"type": "planned_graph"}}},
	}})
	result := ParseStreamChunk(output, nil, nil, nil, false)
	if _, exists := result["planned_graph"]; exists {
		t.Fatalf("不应新增 planned_graph 顶层字段: %v", result)
	}
	if result["raw_output"] == nil {
		t.Fatal("raw_output 应保留")
	}
}
