package subagent_runtime

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
)

// fakeStreamWriter 记录父会话流写入的测试替身。
type fakeStreamWriter struct {
	mu      sync.Mutex
	outputs []stream.OutputSchema
	err     error
	written chan struct{}
}

func newFakeStreamWriter() *fakeStreamWriter {
	return &fakeStreamWriter{written: make(chan struct{}, 128)}
}

func (f *fakeStreamWriter) WriteStream(_ context.Context, data any) error {
	f.mu.Lock()
	err := f.err
	if err == nil {
		if out, ok := data.(stream.OutputSchema); ok {
			f.outputs = append(f.outputs, out)
		}
	}
	f.mu.Unlock()
	if err != nil {
		return err
	}
	select {
	case f.written <- struct{}{}:
	default:
	}
	return nil
}

func (f *fakeStreamWriter) snapshot() []stream.OutputSchema {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := make([]stream.OutputSchema, len(f.outputs))
	copy(cp, f.outputs)
	return cp
}

// TestActivityProjector_思考节流与边界投影 校验思考缓冲、节流、边界与截断。
func TestActivityProjector_思考节流与边界投影(t *testing.T) {
	cfg := DefaultSubagentRuntimeConfig()
	cfg.ActivityThrottleMs = 1e9 // 关闭节流，专注缓冲与 flush
	cfg.ActivityTextMaxLen = 20
	p := NewActivityProjector("s1", cfg)
	p.ResetForTurn("t1")

	// 思考 chunk 缓冲（首块 lastThink=0，当前毫秒必然超过节流阈值 → 立即发射一次）
	out := p.Project(stream.OutputSchema{Type: "llm_reasoning", Payload: map[string]any{"content": "abc"}}, "t1")
	if len(out) != 1 || out[0].Kind != "thinking" || out[0].Summary != "abc" || out[0].PhaseID != 1 {
		t.Fatalf("思考发射不对: %+v", out)
	}
	// 再次思考（距上次阈值 1e9ms 未到 → 缓冲）
	out = p.Project(map[string]any{"type": "llm_reasoning", "payload": map[string]any{"content": "def"}}, "t1")
	if len(out) != 0 {
		t.Fatalf("应被节流: %+v", out)
	}
	// tool_call 边界：先 flush 思考尾部，再发 tool_call
	out = p.Project(stream.OutputSchema{Type: "tool_call", Payload: map[string]any{
		"tool_call": map[string]any{"tool_name": "read_file", "tool_call_id": "c1", "arguments": map[string]any{"path": "a.go"}},
	}}, "t1")
	if len(out) != 2 || out[0].Kind != "thinking" || out[0].Summary != "def" || out[1].Kind != "tool_call" {
		t.Fatalf("边界投影不对: %+v", out)
	}
	if out[1].ToolName == nil || *out[1].ToolName != "read_file" || out[1].ToolCallID == nil || *out[1].ToolCallID != "c1" {
		t.Fatalf("工具字段不对: %+v", out[1])
	}
	if !strings.Contains(out[1].Summary, "read_file(path=a.go)") {
		t.Fatalf("summary=%q", out[1].Summary)
	}
	if out[0].Seq != 2 || out[1].Seq != 3 {
		t.Fatalf("seq 不连续: %d %d", out[0].Seq, out[1].Seq)
	}

	// tool_result 边界
	okTrue := true
	out = p.Project(map[string]any{"type": "tool_result", "payload": map[string]any{
		"tool_result": map[string]any{"name": "read_file", "success": okTrue, "summary": "done"},
	}}, "t1")
	if len(out) != 1 || out[0].Kind != "tool_result" || out[0].OK == nil || !*out[0].OK || out[0].Summary != "done" {
		t.Fatalf("tool_result 不对: %+v", out)
	}

	// error 边界
	out = p.Project(map[string]any{"type": "error", "payload": map[string]any{"message": "boom"}}, "t1")
	if len(out) != 1 || out[0].Kind != "error" || out[0].Summary != "boom" {
		t.Fatalf("error 不对: %+v", out)
	}

	// flush_pending：缓冲为空返回空
	if got := p.FlushPending("t1"); len(got) != 0 {
		t.Fatalf("空缓冲 flush 应返回空: %+v", got)
	}
	p.Project(map[string]any{"type": "llm_reasoning", "payload": map[string]any{"content": "tail"}}, "t1")
	got := p.FlushPending("")
	if len(got) != 1 || got[0].Summary != "tail" {
		t.Fatalf("flush_pending 不对: %+v", got)
	}
	// 换 task 自动 reset
	out = p.Project(map[string]any{"type": "llm_reasoning", "payload": map[string]any{"content": "new"}}, "t2")
	if len(out) != 1 || out[0].PhaseID != 3 {
		t.Fatalf("新轮 phase 应在旧基础上递增: %+v", out)
	}
	if p.PhaseID() != 3 {
		t.Fatalf("phase_id=%d", p.PhaseID())
	}
}

// TestActivityProjector_单轮截断 校验超过 activity_queue_size 后产生 truncated 标记。
func TestActivityProjector_单轮截断(t *testing.T) {
	cfg := DefaultSubagentRuntimeConfig()
	cfg.ActivityQueueSize = 2
	cfg.ActivityThrottleMs = 0
	p := NewActivityProjector("s1", cfg)
	mkErr := func() []SubagentActivity {
		return p.Project(map[string]any{"type": "error", "payload": map[string]any{"message": "e"}}, "t1")
	}
	if out := mkErr(); len(out) != 1 || out[0].Kind != "error" {
		t.Fatalf("第 1 条: %+v", out)
	}
	if out := mkErr(); len(out) != 1 || out[0].Kind != "error" {
		t.Fatalf("第 2 条: %+v", out)
	}
	out := mkErr()
	if len(out) != 1 || out[0].Kind != "truncated" || out[0].Dropped == nil || *out[0].Dropped != 1 {
		t.Fatalf("第 3 条应截断: %+v", out)
	}
	// 与 Python 一致：truncated 置位后 _enter_truncated 返回 None，边界事件恢复正常发射
	if out := mkErr(); len(out) != 1 || out[0].Kind != "error" {
		t.Fatalf("截断置位后边界恢复发射: %+v", out)
	}
	// 截断后 reasoning 直接忽略
	if out := p.Project(map[string]any{"type": "llm_reasoning", "payload": map[string]any{"content": "x"}}, "t1"); len(out) != 0 {
		t.Fatalf("截断后 reasoning 应忽略: %+v", out)
	}
}

// TestActivityEmitter_发射与丢弃 校验后台 drain、事件格式与满队列丢弃最旧。
func TestActivityEmitter_发射与丢弃(t *testing.T) {
	cfg := DefaultSubagentRuntimeConfig()
	cfg.ActivityQueueSize = 2
	writer := newFakeStreamWriter()
	e := NewActivityEmitter(writer, cfg)
	e.Start()
	defer e.Close()
	e.Offer(SubagentActivity{SubagentID: "s1", TaskID: "t", Kind: "tool_call", Summary: "a"})
	e.Offer(SubagentActivity{SubagentID: "s1", TaskID: "t", Kind: "tool_call", Summary: "b"})
	waitFor(t, func() bool { return len(writer.snapshot()) >= 1 })
	outs := writer.snapshot()
	if outs[0].Type != SubagentActivityEventType || outs[0].Index != 0 {
		t.Fatalf("事件形态不对: %+v", outs[0])
	}
	payload, _ := outs[0].Payload.(map[string]any)
	if _, ok := payload["subagent_activity"]; !ok {
		t.Fatalf("payload 键不对: %+v", payload)
	}
	// 关闭场景：Offer 仍不阻塞（队列满时 drop-oldest）
	for i := 0; i < 10; i++ {
		e.Offer(SubagentActivity{SubagentID: "s1", Kind: "error", Summary: "x"})
	}
	e.Close()
}

// TestActivityEmitter_连续失败禁用 校验连续 3 次写流失败后禁用并停止发射。
func TestActivityEmitter_连续失败禁用(t *testing.T) {
	cfg := DefaultSubagentRuntimeConfig()
	cfg.ActivityQueueSize = 8
	writer := newFakeStreamWriter()
	writer.err = errors.New("write fail")
	e := NewActivityEmitter(writer, cfg)
	e.Start()
	for i := 0; i < 4; i++ {
		e.Offer(SubagentActivity{SubagentID: "s1", Kind: "error", Summary: "x"})
	}
	waitFor(t, func() bool { return e.Disabled() })
	e.Offer(SubagentActivity{SubagentID: "s1", Kind: "error", Summary: "after"})
	e.Close()
	if !e.Disabled() {
		t.Fatal("应保持禁用")
	}
}

// TestTranscriptProjector_全流程投影 校验 begin/tool_call/tool_result/error/end_turn。
func TestTranscriptProjector_全流程投影(t *testing.T) {
	p := NewTranscriptProjector("s1", "parent")
	user := p.BeginTurn("t1", "请分析")
	if user.Role != "user" || user.Content != "请分析" || user.Seq != 1 {
		t.Fatalf("begin_turn: %+v", user)
	}
	if msg := p.Project(map[string]any{"type": "llm_reasoning", "payload": map[string]any{"content": "思考"}}, "t1"); msg != nil {
		t.Fatalf("reasoning 不产生消息: %+v", msg)
	}
	call := p.Project(map[string]any{"type": "tool_call", "payload": map[string]any{
		"tool_call": map[string]any{"name": "grep", "tool_call_id": "c1", "args": "foo"},
	}}, "t1")
	if call == nil || call.EventType != "chat.tool_call" || call.Content != "grep(foo)" ||
		call.ReasoningContent == nil || *call.ReasoningContent != "思考" || call.PhaseID != 1 {
		t.Fatalf("tool_call 投影不对: %+v", call)
	}
	res := p.Project(map[string]any{"type": "tool_result", "payload": map[string]any{
		"tool_call": map[string]any{"tool_name": "grep", "status": "failed", "result": "err text"},
	}}, "t1")
	if res == nil || res.EventType != "chat.tool_result" || res.Content != "err text" || res.Success == nil || *res.Success {
		t.Fatalf("tool_result 投影不对: %+v", res)
	}
	errMsg := p.Project(map[string]any{"type": "error", "payload": map[string]any{"error": "炸了"}}, "t1")
	if errMsg == nil || errMsg.EventType != "chat.error" || errMsg.Content != "炸了" {
		t.Fatalf("error 投影不对: %+v", errMsg)
	}
	agg := NewTurnOutputAggregator()
	agg.Consume(map[string]any{"type": "answer", "payload": map[string]any{"output": "done"}})
	finalMsg := p.EndTurn("t1", agg)
	if finalMsg.EventType != "chat.final" || finalMsg.Content != "done" || finalMsg.Role != "assistant" {
		t.Fatalf("end_turn: %+v", finalMsg)
	}
	// 错误结果
	errAgg := NewTurnOutputAggregator()
	errAgg.Consume(map[string]any{"type": "answer", "payload": map[string]any{"result_type": "error"}})
	errFinal := p.EndTurn("t1", errAgg)
	if errFinal.EventType != "chat.error" || errFinal.Content != "subagent error" {
		t.Fatalf("错误 end_turn: %+v", errFinal)
	}
	// 无工具参数时 content 为工具名
	call2 := p.Project(map[string]any{"type": "tool_call", "payload": map[string]any{"tool_call": map[string]any{}}}, "t1")
	if call2.Content != "tool" {
		t.Fatalf("缺省工具名: %q", call2.Content)
	}
	res2 := p.Project(map[string]any{"type": "tool_result", "payload": map[string]any{"tool_call": map[string]any{"is_error": true}}}, "t1")
	if res2.Success == nil || *res2.Success || res2.Content == "" {
		t.Fatalf("is_error 结果: %+v", res2)
	}
}

// TestTranscriptEmitter_发射与禁用 校验转写发射、开关与失败禁用。
func TestTranscriptEmitter_发射与禁用(t *testing.T) {
	cfg := DefaultSubagentRuntimeConfig()
	writer := newFakeStreamWriter()
	e := NewTranscriptEmitter(writer, cfg)
	msg := SubagentMessage{SubagentID: "s1", ParentSessionID: "p", TaskID: "t", Seq: 1, Role: "assistant", EventType: "chat.final", Content: "ok"}
	e.Emit(context.Background(), msg)
	outs := writer.snapshot()
	if len(outs) != 1 || outs[0].Type != SubagentMessageEventType {
		t.Fatalf("应发射 1 条: %+v", outs)
	}
	payload, _ := outs[0].Payload.(map[string]any)
	if _, ok := payload["subagent_message"]; !ok {
		t.Fatal("payload 缺 subagent_message")
	}
	// 配置关闭
	offCfg := cfg
	offCfg.EnableTranscriptStream = false
	offWriter := newFakeStreamWriter()
	NewTranscriptEmitter(offWriter, offCfg).Emit(context.Background(), msg)
	if len(offWriter.snapshot()) != 0 {
		t.Fatal("关闭时不应发射")
	}
	// 连续失败 3 次禁用
	failWriter := newFakeStreamWriter()
	failWriter.err = errors.New("fail")
	fe := NewTranscriptEmitter(failWriter, cfg)
	for i := 0; i < 3; i++ {
		fe.Emit(context.Background(), msg)
	}
	if !fe.Disabled() {
		t.Fatal("连续 3 次失败应禁用")
	}
	fe.Emit(context.Background(), msg)
}

// TestStatusEvents_状态视图与载荷 校验视图映射、生命周期字段与载荷字段。
func TestStatusEvents_状态视图与载荷(t *testing.T) {
	view := MapStatusToView(RunningStatus())
	if view["status"] != "running" || view["turn_outcome"] != nil {
		t.Fatalf("running 视图: %+v", view)
	}
	view = MapStatusToView(CompletedStatus(nil))
	if view["status"] != "idle" || view["turn_outcome"] != "completed" {
		t.Fatalf("completed 视图: %+v", view)
	}
	view = MapStatusToView(InterruptedStatus())
	if view["status"] != "idle" || view["turn_outcome"] != "cancelled" {
		t.Fatalf("interrupted 视图: %+v", view)
	}
	code := "E"
	view = MapStatusToView(ErroredStatus("bad", &code))
	errObj := view["error"].(map[string]any)
	if view["status"] != "idle" || errObj["code"] != "E" || errObj["message"] != "bad" {
		t.Fatalf("errored 视图: %+v", view)
	}
	// 缺省错误码与消息回退
	view = MapStatusToView(ErroredStatus("", nil))
	if view["error"].(map[string]any)["code"] != "ERROR" {
		t.Fatalf("缺省 code: %+v", view)
	}
	view = MapStatusToView(ClosedStatus("rail_uninit"))
	if view["status"] != "closed" || view["closed_reason"] != "parent_ended" {
		t.Fatalf("closed 视图: %+v", view)
	}
	view = MapStatusToView(ClosedStatus("evicted"))
	if view["closed_reason"] != "evicted" {
		t.Fatalf("evicted: %+v", view)
	}
	view = MapStatusToView(NotFoundStatus())
	if view["status"] != "closed" || view["closed_reason"] != "manual" {
		t.Fatalf("not_found 视图: %+v", view)
	}
	if MapStatusToView(SubagentStatus{Kind: "weird"})["status"] != "running" {
		t.Fatal("未知 kind 回退 running")
	}

	if got := ResolveTurnOutcome(CompletedStatus(nil)); got == nil || *got != "completed" {
		t.Fatalf("outcome completed: %v", got)
	}
	if got := ResolveTurnOutcome(InterruptedStatus()); got == nil || *got != "cancelled" {
		t.Fatalf("outcome cancelled: %v", got)
	}
	if got := ResolveTurnOutcome(ErroredStatus("x", nil)); got == nil || *got != "failed" {
		t.Fatalf("outcome failed: %v", got)
	}
	if ResolveTurnOutcome(RunningStatus()) != nil {
		t.Fatal("running 无 outcome")
	}
	if !IsTurnFinished(ClosedStatus("manual")) || IsTurnFinished(RunningStatus()) {
		t.Fatal("IsTurnFinished 不对")
	}
	if !IsInstanceClosed(NotFoundStatus()) || IsInstanceClosed(CompletedStatus(nil)) || !IsExternallyClosed(ClosedStatus("x")) {
		t.Fatal("IsInstanceClosed 不对")
	}

	closedAt := 999.0
	payload := BuildSubagentUpdatedPayload(SubagentUpdatedPayloadParams{
		SubagentID: "s1", SubagentType: "t", DisplayName: "d", Role: "r",
		ParentSessionID: "p", TaskDescription: "desc", CreatedAtMs: 1, UpdatedAtMs: 2,
		ClosedAtMs: &closedAt, Status: ClosedStatus("manual"), Revision: 2,
	})
	if payload["sub_session_id"] != "s1" || payload["status"] != "closed" || payload["closed_at"] != 999.0 ||
		payload["lifecycle"] != "closed" || payload["needs_resume"] != true || payload["revision"] != 2 {
		t.Fatalf("closed 载荷: %+v", payload)
	}
	runningPayload := BuildSubagentUpdatedPayload(SubagentUpdatedPayloadParams{
		SubagentID: "s1", CreatedAtMs: 1, UpdatedAtMs: 2, Status: RunningStatus(), Revision: 1,
	})
	if runningPayload["closed_at"] != nil || runningPayload["lifecycle"] != "live" || runningPayload["can_send_input"] != false {
		t.Fatalf("running 载荷: %+v", runningPayload)
	}
}

// TestEmitSubagentEvents_流写入与容错 校验 emit 载荷形态与失败吞错。
func TestEmitSubagentEvents_流写入与容错(t *testing.T) {
	writer := newFakeStreamWriter()
	EmitSubagentUpdated(context.Background(), writer, map[string]any{"subagent_id": "s"})
	EmitSubagentUpdated(context.Background(), nil, map[string]any{"x": 1})
	outs := writer.snapshot()
	if len(outs) != 1 || outs[0].Type != SubagentUpdatedEventType {
		t.Fatalf("emit updated: %+v", outs)
	}
	payload, _ := outs[0].Payload.(map[string]any)
	if _, ok := payload["subagent_updated"]; !ok {
		t.Fatal("payload 缺 subagent_updated")
	}
	bad := newFakeStreamWriter()
	bad.err = errors.New("boom")
	EmitSubagentUpdated(context.Background(), bad, map[string]any{"subagent_id": "s"})
	if err := EmitSubagentActivity(context.Background(), bad, map[string]any{"x": 1}); err == nil {
		t.Fatal("emit activity 应向上返回错误")
	}
	if err := EmitSubagentMessage(context.Background(), bad, map[string]any{"x": 1}); err == nil {
		t.Fatal("emit message 应向上返回错误")
	}
}

// waitFor 轮询等待条件成立（带超时）。
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("等待条件超时")
}
