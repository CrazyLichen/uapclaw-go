package subagent

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/subagent_runtime"
)

// ──────────────────────────── 结构体 ────────────────────────────

// eventsFakeWriter 记录写入流事件的父会话替身。
type eventsFakeWriter struct {
	mu     sync.Mutex
	events []any
	err    error
}

// eventsFakeForwarder 记录转发 chunk 与 flush 的转发器替身。
type eventsFakeForwarder struct {
	mu      sync.Mutex
	chunks  []stream.Schema
	flushed int
}

// eventsFakeHook 记录调用入参并执行 run 的钩子替身。
type eventsFakeHook struct {
	mu     sync.Mutex
	calls  int
	last   TaskToolEventRequest
	runErr error
}

// ──────────────────────────── 非导出函数 ────────────────────────────

func (w *eventsFakeWriter) WriteStream(_ context.Context, data any) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return w.err
	}
	w.events = append(w.events, data)
	return nil
}

func (f *eventsFakeForwarder) ForwardChunk(_ context.Context, chunk stream.Schema) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.chunks = append(f.chunks, chunk)
	return nil
}

func (f *eventsFakeForwarder) Flush(context.Context) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.flushed++
}

func (h *eventsFakeHook) Invoke(
	_ context.Context,
	req TaskToolEventRequest,
	run func(forwarder TaskToolChunkForwarder) (map[string]any, error),
) (map[string]any, error) {
	h.mu.Lock()
	h.calls++
	h.last = req
	err := h.runErr
	h.mu.Unlock()
	forwarder := &eventsFakeForwarder{}
	result, runErr := run(forwarder)
	if runErr != nil {
		return result, runErr
	}
	return result, err
}

// ──────────────────────────── 测试 ────────────────────────────

// TestSubagentEvents_重导出与运行时一致 校验常量与状态映射包装。
func TestSubagentEvents_重导出与运行时一致(t *testing.T) {
	if SubagentUpdatedEventType != "subagent_updated" {
		t.Fatalf("事件类型=%q", SubagentUpdatedEventType)
	}
	if SubagentUpdatedEventType != subagent_runtime.SubagentUpdatedEventType {
		t.Fatalf("事件类型未与运行时对齐: %q", SubagentUpdatedEventType)
	}
	errCode := "E1"
	statuses := []subagent_runtime.SubagentStatus{
		subagent_runtime.PendingInitStatus(),
		subagent_runtime.RunningStatus(),
		subagent_runtime.CompletedStatus(nil),
		subagent_runtime.InterruptedStatus(),
		subagent_runtime.ErroredStatus("boom", &errCode),
		subagent_runtime.ClosedStatus("manual"),
		subagent_runtime.NotFoundStatus(),
	}
	for _, status := range statuses {
		if got, want := IsTurnFinished(status), subagent_runtime.IsTurnFinished(status); got != want {
			t.Fatalf("IsTurnFinished(%v)=%v，期望 %v", status.Kind, got, want)
		}
		if got, want := IsInstanceClosed(status), subagent_runtime.IsInstanceClosed(status); got != want {
			t.Fatalf("IsInstanceClosed(%v)=%v，期望 %v", status.Kind, got, want)
		}
		if got, want := IsExternallyClosed(status), subagent_runtime.IsExternallyClosed(status); got != want {
			t.Fatalf("IsExternallyClosed(%v)=%v，期望 %v", status.Kind, got, want)
		}
		gotView := MapStatusToView(status)
		wantView := subagent_runtime.MapStatusToView(status)
		if len(gotView) != len(wantView) {
			t.Fatalf("MapStatusToView(%v) 字段数=%d，期望 %d", status.Kind, len(gotView), len(wantView))
		}
		for key, wantValue := range wantView {
			if !reflect.DeepEqual(gotView[key], wantValue) {
				t.Fatalf("MapStatusToView(%v)[%s]=%v，期望 %v", status.Kind, key, gotView[key], wantValue)
			}
		}
		gotOutcome := ResolveTurnOutcome(status)
		wantOutcome := subagent_runtime.ResolveTurnOutcome(status)
		if (gotOutcome == nil) != (wantOutcome == nil) {
			t.Fatalf("ResolveTurnOutcome(%v)=%v，期望 %v", status.Kind, gotOutcome, wantOutcome)
		}
		if gotOutcome != nil && wantOutcome != nil && *gotOutcome != *wantOutcome {
			t.Fatalf("ResolveTurnOutcome(%v)=%q，期望 %q", status.Kind, *gotOutcome, *wantOutcome)
		}
	}
}

// TestSubagentEvents_构建与发射投影 校验 payload 字段与写流事件结构。
func TestSubagentEvents_构建与发射投影(t *testing.T) {
	payload := BuildSubagentUpdatedPayload(subagent_runtime.SubagentUpdatedPayloadParams{
		SubagentID:      "sub-1",
		SubagentType:    "explore_agent",
		DisplayName:     "探索",
		Role:            "researcher",
		ParentSessionID: "parent-1",
		TaskDescription: "分析代码",
		CreatedAtMs:     1000,
		UpdatedAtMs:     2000,
		Status:          subagent_runtime.PendingInitStatus(),
		Revision:        3,
	})
	if payload["subagent_id"] != "sub-1" || payload["subagent_type"] != "explore_agent" ||
		payload["display_name"] != "探索" || payload["status"] != "running" {
		t.Fatalf("payload 字段异常: %#v", payload)
	}
	if payload["revision"] != 3 {
		t.Fatalf("revision=%v，期望 3", payload["revision"])
	}

	writer := &eventsFakeWriter{}
	EmitSubagentUpdated(context.Background(), writer, payload)
	if len(writer.events) != 1 {
		t.Fatalf("写出事件数=%d，期望 1", len(writer.events))
	}
	outSchema, ok := writer.events[0].(stream.OutputSchema)
	if !ok {
		t.Fatalf("写出类型=%T，期望 stream.OutputSchema", writer.events[0])
	}
	if outSchema.Type != SubagentUpdatedEventType || outSchema.Index != 0 {
		t.Fatalf("OutputSchema type=%q index=%d", outSchema.Type, outSchema.Index)
	}
	payloadMap, ok := outSchema.Payload.(map[string]any)
	if !ok {
		t.Fatalf("OutputSchema.Payload 类型=%T", outSchema.Payload)
	}
	projected, _ := payloadMap["subagent_updated"].(map[string]any)
	if projected["subagent_id"] != "sub-1" {
		t.Fatalf("payload 投影异常: %#v", payloadMap)
	}

	// 写流失败仅告警不 panic；nil 会话安全
	EmitSubagentUpdated(context.Background(), &eventsFakeWriter{err: errors.New("boom")}, payload)
	EmitSubagentUpdated(context.Background(), nil, payload)
}

// TestSubagentEvents_钩子安装与调用 校验 SetTaskToolEventHook 幂等、nil 安全与请求字段传递。
func TestSubagentEvents_钩子安装与调用(t *testing.T) {
	if getTaskToolEventHook() != nil {
		t.Fatal("默认钩子应为 nil")
	}
	hook := &eventsFakeHook{}
	SetTaskToolEventHook(hook)
	if getTaskToolEventHook() != hook {
		t.Fatal("SetTaskToolEventHook 后应返回同一钩子")
	}
	// 幂等重复设置
	SetTaskToolEventHook(hook)
	if getTaskToolEventHook() != hook {
		t.Fatal("重复设置应保持同一钩子")
	}

	writer := &eventsFakeWriter{}
	req := TaskToolEventRequest{
		ParentSession:   writer,
		ParentSessionID: "parent-1",
		SubSessionID:    "parent-1_sub_explore_agent_abcd",
		NormalizedType:  "explore_agent",
		DisplayName:     "Explore",
		TaskDescription: "分析代码",
		TaskTool:        "task-tool",
	}
	result, err := getTaskToolEventHook().Invoke(context.Background(), req,
		func(forwarder TaskToolChunkForwarder) (map[string]any, error) {
			if err := forwarder.ForwardChunk(context.Background(), stream.OutputSchema{
				Type:    "llm_output",
				Payload: map[string]any{"content": "hi"},
			}); err != nil {
				return nil, err
			}
			forwarder.Flush(context.Background())
			return map[string]any{"output": "done"}, nil
		})
	if err != nil {
		t.Fatalf("钩子调用返回错误: %v", err)
	}
	if result["output"] != "done" {
		t.Fatalf("结果=%v", result)
	}
	if hook.calls != 1 || hook.last.ParentSessionID != "parent-1" ||
		hook.last.SubSessionID != req.SubSessionID ||
		hook.last.NormalizedType != "explore_agent" ||
		hook.last.DisplayName != "Explore" ||
		hook.last.TaskDescription != "分析代码" ||
		hook.last.TaskTool != "task-tool" {
		t.Fatalf("钩子入参异常: %#v", hook.last)
	}

	// nil 还原
	SetTaskToolEventHook(nil)
	if getTaskToolEventHook() != nil {
		t.Fatal("SetTaskToolEventHook(nil) 后应为 nil")
	}
	// typed nil 还原
	var typedNil *eventsFakeHook
	SetTaskToolEventHook(typedNil)
	if getTaskToolEventHook() != nil {
		t.Fatal("typed nil 钩子应归一为 nil")
	}
	// 并发读安全
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = getTaskToolEventHook()
		}()
	}
	wg.Wait()
}
