package adapter

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/interfaces"
	subagenttools "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/tools/subagent"
)

// ──────────────────────────── 结构体 ────────────────────────────

// hookRecordingSession 记录写入帧的父会话替身（并发安全）。
// Python: _RecordingSession (test_task_tool_event_forwarding.py:43)
type hookRecordingSession struct {
	// mu 保护 frames/attempts
	mu sync.Mutex
	// frames 已写入的帧
	frames []any
	// attempts 写入尝试次数
	attempts int
	// failFor 判定第 N 次写入是否失败（nil = 全部成功）
	failFor func(attempt int) bool
}

// hookTestSubagent 仅暴露 Card 的钩子测试子代理替身。
type hookTestSubagent struct {
	interfaces.DeepAgentInterface
	// card 子代理卡片
	card *agentschema.AgentCard
}

// ──────────────────────────── 导出函数 ────────────────────────────

// Card 返回子代理卡片。
func (s *hookTestSubagent) Card() *agentschema.AgentCard {
	return s.card
}

// TestSubagentEventHook_转发花名册与活动帧 校验成功委派的完整事件序列。
func TestSubagentEventHook_转发花名册与活动帧(t *testing.T) {
	session := &hookRecordingSession{}
	hook := NewSubagentEventHook()
	req := newHookTestRequest(session)
	chunks := []stream.Schema{
		stream.OutputSchema{Type: "llm_output", Payload: map[string]any{"content": "partial"}},
		hookToolCallChunk(),
		stream.OutputSchema{Type: "answer", Payload: map[string]any{"content": "done"}},
	}

	result, err := hook.Invoke(context.Background(), req,
		func(forwarder subagenttools.TaskToolChunkForwarder) (map[string]any, error) {
			if forwarder == nil {
				t.Fatal("完整字段下应注入非 nil 活动转发器")
			}
			for _, chunk := range chunks {
				if forwardErr := forwarder.ForwardChunk(context.Background(), chunk); forwardErr != nil {
					t.Errorf("ForwardChunk 返回错误: %v", forwardErr)
				}
			}
			return map[string]any{"output": "done"}, nil
		})
	if err != nil {
		t.Fatalf("Invoke 不应返回错误: %v", err)
	}
	if result["output"] != "done" {
		t.Fatalf("返回值异常: %v", result)
	}

	roster := hookRosterPayloads(session)
	activities := hookActivityPayloads(session)
	if len(roster) < 2 {
		t.Fatalf("花名册帧不足: %d", len(roster))
	}
	if roster[0]["status"] != "running" || roster[0]["turn_outcome"] != nil {
		t.Fatalf("首帧花名册异常: %v", roster[0])
	}
	last := roster[len(roster)-1]
	if last["status"] != "idle" || last["turn_outcome"] != "completed" {
		t.Fatalf("尾帧花名册异常: %v", last)
	}
	for _, frame := range roster {
		if frame["subagent_id"] != "sess_sub_browser_agent_ab12" {
			t.Fatalf("subagent_id 异常: %v", frame["subagent_id"])
		}
		if frame["parent_session_id"] != "parent-sess-1" {
			t.Fatalf("parent_session_id 异常: %v", frame["parent_session_id"])
		}
	}
	if len(activities) != 1 {
		t.Fatalf("活动帧数量应为 1，实际 %d", len(activities))
	}
	activity := activities[0]
	if activity["kind"] != "tool_call" || activity["tool_name"] != "browser_navigate" {
		t.Fatalf("活动帧内容异常: %v", activity)
	}
	if activity["subagent_id"] != "sess_sub_browser_agent_ab12" ||
		activity["task_id"] != "sess_sub_browser_agent_ab12" ||
		activity["parent_session_id"] != "parent-sess-1" {
		t.Fatalf("活动帧标识异常: %v", activity)
	}
	if activity["seq"] != 1 {
		t.Fatalf("活动序号应从 1 开始，实际 %v", activity["seq"])
	}
}

// TestSubagentEventHook_Flush刷出思考尾部 校验流结束刷出缓冲的思考活动。
func TestSubagentEventHook_Flush刷出思考尾部(t *testing.T) {
	session := &hookRecordingSession{}
	hook := NewSubagentEventHook()
	req := newHookTestRequest(session)

	_, err := hook.Invoke(context.Background(), req,
		func(forwarder subagenttools.TaskToolChunkForwarder) (map[string]any, error) {
			_ = forwarder.ForwardChunk(context.Background(), stream.OutputSchema{
				Type:    "llm_reasoning",
				Payload: map[string]any{"content": "thinking hard"},
			})
			forwarder.Flush(context.Background())
			return map[string]any{"output": "done"}, nil
		})
	if err != nil {
		t.Fatalf("Invoke 不应返回错误: %v", err)
	}
	activities := hookActivityPayloads(session)
	var thinking []map[string]any
	for _, frame := range activities {
		if frame["kind"] == "thinking" {
			thinking = append(thinking, frame)
		}
	}
	if len(thinking) != 1 {
		t.Fatalf("思考尾部活动数量应为 1，实际 %d", len(thinking))
	}
	summary, _ := thinking[0]["summary"].(string)
	if !strings.Contains(summary, "thinking hard") {
		t.Fatalf("思考活动摘要异常: %q", summary)
	}
}

// TestSubagentEventHook_失败写errored花名册 校验 run 返回错误时的花名册终态。
func TestSubagentEventHook_失败写errored花名册(t *testing.T) {
	session := &hookRecordingSession{}
	hook := NewSubagentEventHook()
	req := newHookTestRequest(session)
	runErr := errors.New("boom")

	_, err := hook.Invoke(context.Background(), req,
		func(_ subagenttools.TaskToolChunkForwarder) (map[string]any, error) {
			return nil, runErr
		})
	if !errors.Is(err, runErr) {
		t.Fatalf("应返回原始错误，实际: %v", err)
	}
	roster := hookRosterPayloads(session)
	if len(roster) < 2 {
		t.Fatalf("花名册帧不足: %d", len(roster))
	}
	if roster[0]["status"] != "running" || roster[0]["turn_outcome"] != nil {
		t.Fatalf("首帧花名册异常: %v", roster[0])
	}
	last := roster[len(roster)-1]
	if last["turn_outcome"] != "failed" {
		t.Fatalf("尾帧 turn_outcome 应为 failed: %v", last)
	}
	errorInfo, ok := last["error"].(map[string]any)
	if !ok || errorInfo["message"] != "boom" {
		t.Fatalf("错误信息异常: %v", last["error"])
	}
}

// TestSubagentEventHook_panic写errored并重抛 校验 panic 时仍发射 errored 花名册。
func TestSubagentEventHook_panic写errored并重抛(t *testing.T) {
	session := &hookRecordingSession{}
	hook := NewSubagentEventHook()
	req := newHookTestRequest(session)
	defer func() {
		recovered := recover()
		if recovered == nil {
			t.Fatal("run panic 应被重抛")
		}
		roster := hookRosterPayloads(session)
		if len(roster) == 0 {
			t.Fatal("panic 时应发射 errored 花名册")
		}
		last := roster[len(roster)-1]
		errorInfo, _ := last["error"].(map[string]any)
		if last["turn_outcome"] != "failed" || errorInfo["message"] != "explode" {
			t.Fatalf("panic 终态花名册异常: %v", last)
		}
	}()
	_, _ = hook.Invoke(context.Background(), req,
		func(_ subagenttools.TaskToolChunkForwarder) (map[string]any, error) {
			panic("explode")
		})
}

// TestSubagentEventHook_字段缺失直通 校验父会话/子会话/类型/父会话标识缺失时直通执行。
func TestSubagentEventHook_字段缺失直通(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(req *subagenttools.TaskToolEventRequest)
	}{
		{"缺父会话", func(req *subagenttools.TaskToolEventRequest) { req.ParentSession = nil }},
		{"缺子会话标识", func(req *subagenttools.TaskToolEventRequest) { req.SubSessionID = "  " }},
		{"缺子代理类型", func(req *subagenttools.TaskToolEventRequest) { req.NormalizedType = "" }},
		{"缺父会话标识", func(req *subagenttools.TaskToolEventRequest) { req.ParentSessionID = "" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			session := &hookRecordingSession{}
			hook := NewSubagentEventHook()
			req := newHookTestRequest(session)
			tc.mutate(&req)
			called := false
			result, err := hook.Invoke(context.Background(), req,
				func(forwarder subagenttools.TaskToolChunkForwarder) (map[string]any, error) {
					called = true
					if forwarder != nil {
						t.Fatal("直通路径不应注入转发器")
					}
					return map[string]any{"output": "done"}, nil
				})
			if err != nil || !called || result["output"] != "done" {
				t.Fatalf("直通执行异常: called=%v err=%v result=%v", called, err, result)
			}
			if len(session.snapshotFrames()) != 0 {
				t.Fatalf("直通路径不应写入事件帧: %v", session.snapshotFrames())
			}
		})
	}
}

// TestSubagentEventHook_续用子会话继续活动序号 校验同子会话跨轮活动序号连续。
// Python: test_resume_delegation_continues_activity_seq (test_task_tool_event_forwarding.py:216)
func TestSubagentEventHook_续用子会话继续活动序号(t *testing.T) {
	session := &hookRecordingSession{}
	hook := NewSubagentEventHook()
	req := newHookTestRequest(session)
	run := func(forwarder subagenttools.TaskToolChunkForwarder) (map[string]any, error) {
		_ = forwarder.ForwardChunk(context.Background(), hookToolCallChunk())
		return map[string]any{"output": "done"}, nil
	}
	if _, err := hook.Invoke(context.Background(), req, run); err != nil {
		t.Fatalf("首次 Invoke 失败: %v", err)
	}
	if _, err := hook.Invoke(context.Background(), req, run); err != nil {
		t.Fatalf("二次 Invoke 失败: %v", err)
	}
	activities := hookActivityPayloads(session)
	if len(activities) != 2 {
		t.Fatalf("活动帧数量应为 2，实际 %d", len(activities))
	}
	if activities[0]["seq"] != 1 || activities[1]["seq"] != 2 {
		t.Fatalf("续用同一子会话活动序号应为 [1,2]：%v, %v", activities[0]["seq"], activities[1]["seq"])
	}
}

// TestSubagentEventHook_新子会话从1开始 校验新子会话活动序号重新从 1 开始。
// Python: test_new_delegation_starts_activity_seq_from_one (test_task_tool_event_forwarding.py:237)
func TestSubagentEventHook_新子会话从1开始(t *testing.T) {
	session := &hookRecordingSession{}
	hook := NewSubagentEventHook()
	req := newHookTestRequest(session)
	run := func(forwarder subagenttools.TaskToolChunkForwarder) (map[string]any, error) {
		_ = forwarder.ForwardChunk(context.Background(), hookToolCallChunk())
		return map[string]any{"output": "done"}, nil
	}
	if _, err := hook.Invoke(context.Background(), req, run); err != nil {
		t.Fatalf("首次 Invoke 失败: %v", err)
	}
	secondReq := newHookTestRequest(session)
	secondReq.SubSessionID = "sess_sub_browser_agent_cd34"
	if _, err := hook.Invoke(context.Background(), secondReq, run); err != nil {
		t.Fatalf("二次 Invoke 失败: %v", err)
	}
	activities := hookActivityPayloads(session)
	if len(activities) != 2 {
		t.Fatalf("活动帧数量应为 2，实际 %d", len(activities))
	}
	if activities[0]["seq"] != 1 || activities[1]["seq"] != 1 {
		t.Fatalf("不同子会话活动序号应为 [1,1]：%v, %v", activities[0]["seq"], activities[1]["seq"])
	}
}

// TestSubagentEventHook_运行中心跳刷新花名册 校验心跳帧、单调修订号与停止后不再写入。
func TestSubagentEventHook_运行中心跳刷新花名册(t *testing.T) {
	session := &hookRecordingSession{}
	hook := NewSubagentEventHook()
	hook.heartbeatInterval = 20 * time.Millisecond
	req := newHookTestRequest(session)

	_, err := hook.Invoke(context.Background(), req,
		func(_ subagenttools.TaskToolChunkForwarder) (map[string]any, error) {
			time.Sleep(75 * time.Millisecond)
			return map[string]any{"output": "done"}, nil
		})
	if err != nil {
		t.Fatalf("Invoke 不应返回错误: %v", err)
	}
	settled := len(session.snapshotFrames())
	time.Sleep(50 * time.Millisecond)
	if len(session.snapshotFrames()) != settled {
		t.Fatalf("心跳停止后不应继续写入: settled=%d now=%d", settled, len(session.snapshotFrames()))
	}
	roster := hookRosterPayloads(session)
	if len(roster) < 3 {
		t.Fatalf("应存在至少一条运行中心跳帧，实际 %d", len(roster))
	}
	touches := roster[1 : len(roster)-1]
	prev := 0
	for _, frame := range touches {
		if frame["status"] != "running" {
			t.Fatalf("心跳帧状态应为 running: %v", frame)
		}
	}
	for _, frame := range roster {
		revision, ok := frame["revision"].(int)
		if !ok || revision <= prev {
			t.Fatalf("修订号应严格单调递增: 前=%d 当前=%v", prev, frame["revision"])
		}
		prev = revision
	}
	if roster[len(roster)-1]["turn_outcome"] != "completed" {
		t.Fatalf("尾帧应为 completed: %v", roster[len(roster)-1])
	}
}

// TestSubagentEventHook_任务描述截断与展示名回退 校验 500 字符截断与展示名回退链。
func TestSubagentEventHook_任务描述截断与展示名回退(t *testing.T) {
	longText := strings.Repeat("a", 600)
	session := &hookRecordingSession{}
	hook := NewSubagentEventHook()
	req := newHookTestRequest(session)
	req.TaskDescription = longText

	if _, err := hook.Invoke(context.Background(), req,
		func(_ subagenttools.TaskToolChunkForwarder) (map[string]any, error) {
			return map[string]any{"output": "done"}, nil
		}); err != nil {
		t.Fatalf("Invoke 不应返回错误: %v", err)
	}
	roster := hookRosterPayloads(session)
	description, _ := roster[0]["task_description"].(string)
	if len([]rune(description)) != subagentEventMaxTaskDescriptionChars {
		t.Fatalf("任务描述应截断为 %d 字符，实际 %d", subagentEventMaxTaskDescriptionChars, len([]rune(description)))
	}
	if roster[0]["display_name"] != "browser_agent" {
		t.Fatalf("展示名应取 card.name: %v", roster[0]["display_name"])
	}
	if roster[0]["role"] != "" {
		t.Fatalf("role 应为空字符串: %v", roster[0]["role"])
	}
	if roster[0]["closed_at"] != nil {
		t.Fatalf("closed_at 应为 nil: %v", roster[0]["closed_at"])
	}

	if name := subagentEventDisplayName(&hookTestSubagent{card: agentschema.NewAgentCard()}, "explore_agent"); name != "explore_agent" {
		t.Fatalf("card.Name 为空应回退类型，实际 %q", name)
	}
	if name := subagentEventDisplayName(nil, ""); name != "subagent" {
		t.Fatalf("类型为空应回退 subagent，实际 %q", name)
	}
}

// TestSyncActivityEmitter_连续失败后禁用 校验连续 3 次发射失败后禁用且不再写流。
// Python: test_emitter_disables_after_repeated_failures (test_task_tool_event_forwarding.py:297)
func TestSyncActivityEmitter_连续失败后禁用(t *testing.T) {
	session := &hookRecordingSession{failFor: func(int) bool { return true }}
	hook := NewSubagentEventHook()
	emitter := newSyncActivityEmitter(hook, session, "parent-sess-1", "sess_sub_browser_agent_ab12")

	for i := 0; i < 5; i++ {
		if err := emitter.ForwardChunk(context.Background(), hookToolCallChunk()); err != nil {
			t.Fatalf("ForwardChunk 不应返回错误: %v", err)
		}
	}
	emitter.Flush(context.Background())

	if !emitter.disabled {
		t.Fatal("连续失败达到阈值后发射器应被禁用")
	}
	if attempts := session.snapshotAttempts(); attempts != subagentEventMaxConsecutiveFailures {
		t.Fatalf("写入尝试次数应为 %d，实际 %d", subagentEventMaxConsecutiveFailures, attempts)
	}
}

// TestSyncActivityEmitter_成功重置失败计数 校验成功发射后连续失败计数归零。
func TestSyncActivityEmitter_成功重置失败计数(t *testing.T) {
	session := &hookRecordingSession{
		failFor: func(attempt int) bool {
			switch attempt {
			case 1, 2, 5, 6:
				return true
			default:
				return false
			}
		},
	}
	hook := NewSubagentEventHook()
	emitter := newSyncActivityEmitter(hook, session, "parent-sess-1", "sub-browser")

	for i := 0; i < 7; i++ {
		if err := emitter.ForwardChunk(context.Background(), hookToolCallChunk()); err != nil {
			t.Fatalf("ForwardChunk 不应返回错误: %v", err)
		}
	}
	if emitter.disabled {
		t.Fatal("中间成功应重置失败计数，发射器不应禁用")
	}
	if attempts := session.snapshotAttempts(); attempts != 7 {
		t.Fatalf("写入尝试次数应为 7，实际 %d", attempts)
	}
	if activities := hookActivityPayloads(session); len(activities) != 3 {
		t.Fatalf("成功写入的活动帧应为 3，实际 %d", len(activities))
	}
}

// TestSubagentEventHook_钩子安装幂等 校验钩子只安装一次且重复创建适配器不替换行为。
func TestSubagentEventHook_钩子安装幂等(t *testing.T) {
	first := ensureTaskToolEventHookInstalled()
	if first == nil {
		t.Fatal("首次安装应返回非 nil 钩子")
	}
	d1 := NewDeepAdapter()
	d2 := NewDeepAdapter()
	if d1 == nil || d2 == nil {
		t.Fatal("NewDeepAdapter 不应返回 nil")
	}
	second := ensureTaskToolEventHookInstalled()
	if second != first {
		t.Fatalf("重复安装应返回同一钩子实例: first=%p second=%p", first, second)
	}
	if installedTaskToolEventHook != first {
		t.Fatal("包级已安装钩子应与返回值一致")
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// WriteStream 记录写入帧（按 failFor 判定注入失败）。
func (s *hookRecordingSession) WriteStream(_ context.Context, data any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attempts++
	if s.failFor != nil && s.failFor(s.attempts) {
		return errors.New("stream closed")
	}
	s.frames = append(s.frames, data)
	return nil
}

// snapshotFrames 返回帧快照。
func (s *hookRecordingSession) snapshotFrames() []any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]any, len(s.frames))
	copy(out, s.frames)
	return out
}

// snapshotAttempts 返回写入尝试次数。
func (s *hookRecordingSession) snapshotAttempts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.attempts
}

// newHookTestRequest 构造默认钩子测试请求。
func newHookTestRequest(session subagenttools.ParentSessionWriter) subagenttools.TaskToolEventRequest {
	return subagenttools.TaskToolEventRequest{
		ParentSession:   session,
		ParentSessionID: "parent-sess-1",
		SubSessionID:    "sess_sub_browser_agent_ab12",
		NormalizedType:  "browser_agent",
		DisplayName:     "browser_agent",
		TaskDescription: "search the web",
		Subagent: &hookTestSubagent{
			card: agentschema.NewAgentCard(
				agentschema.WithAgentName("browser_agent"),
				agentschema.WithAgentID("openjiuwen.browser_agent"),
			),
		},
	}
}

// hookToolCallChunk 构造工具调用流块。
func hookToolCallChunk() stream.Schema {
	return stream.OutputSchema{
		Type: "tool_call",
		Payload: map[string]any{
			"tool_call": map[string]any{
				"tool_name": "browser_navigate",
				"arguments": map[string]any{"url": "https://example.com"},
			},
		},
	}
}

// hookRosterPayloads 提取所有 subagent_updated 载荷。
func hookRosterPayloads(session *hookRecordingSession) []map[string]any {
	var out []map[string]any
	for _, raw := range session.snapshotFrames() {
		frame, ok := raw.(stream.OutputSchema)
		if !ok || frame.Type != subagenttools.SubagentUpdatedEventType {
			continue
		}
		if payloadMap, ok := frame.Payload.(map[string]any); ok {
			if payload, ok := payloadMap["subagent_updated"].(map[string]any); ok {
				out = append(out, payload)
			}
		}
	}
	return out
}

// hookActivityPayloads 提取所有 subagent_activity 载荷。
func hookActivityPayloads(session *hookRecordingSession) []map[string]any {
	var out []map[string]any
	for _, raw := range session.snapshotFrames() {
		frame, ok := raw.(stream.OutputSchema)
		if !ok || frame.Type != "subagent_activity" {
			continue
		}
		if payloadMap, ok := frame.Payload.(map[string]any); ok {
			if payload, ok := payloadMap["subagent_activity"].(map[string]any); ok {
				out = append(out, payload)
			}
		}
	}
	return out
}
