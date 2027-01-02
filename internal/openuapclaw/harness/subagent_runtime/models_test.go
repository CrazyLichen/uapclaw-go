package subagent_runtime

import (
	"encoding/json"
	"strings"
	"testing"

	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
)

// TestDefaultSubagentRuntimeConfig_默认值对齐上游 校验配置默认值与 Python 一致。
func TestDefaultSubagentRuntimeConfig_默认值对齐上游(t *testing.T) {
	c := DefaultSubagentRuntimeConfig()
	if c.MaxSubagents != 10 || c.MaxConcurrentRunning != 5 {
		t.Fatalf("容量默认值不对: %+v", c)
	}
	if c.TurnTimeoutS != 2400.0 || c.ActivityQueueSize != 256 || c.ActivityThrottleMs != 500.0 {
		t.Fatalf("配置默认值不对: %+v", c)
	}
	if !c.EnableLRUEviction || !c.EnableActivityStream || !c.EnableTranscriptStream {
		t.Fatalf("开关默认值不对: %+v", c)
	}
	if WaitTimeoutMsDefault != 2400000 || WaitTimeoutMsMin != 10000 || WaitTimeoutMsMax != 3600000 {
		t.Fatalf("wait 超时边界不对: %d %d %d", WaitTimeoutMsDefault, WaitTimeoutMsMin, WaitTimeoutMsMax)
	}
}

// TestSubagentStatus_IsFinal 校验终态判定集合与 Python 一致。
func TestSubagentStatus_IsFinal(t *testing.T) {
	cases := map[SubagentStatusKind]bool{
		SubagentStatusPendingInit: false,
		SubagentStatusRunning:     false,
		SubagentStatusInterrupted: false,
		SubagentStatusCompleted:   true,
		SubagentStatusErrored:     true,
		SubagentStatusClosed:      true,
		SubagentStatusNotFound:    true,
	}
	for kind, want := range cases {
		if got := (SubagentStatus{Kind: kind}).IsFinal(); got != want {
			t.Fatalf("%s: got %v want %v", kind, got, want)
		}
	}
}

// TestSubagentStatus_构造器字段 校验各状态构造器字段。
func TestSubagentStatus_构造器字段(t *testing.T) {
	msg := "done"
	if s := CompletedStatus(&msg); s.Kind != SubagentStatusCompleted || s.Message == nil || *s.Message != "done" {
		t.Fatalf("completed: %+v", s)
	}
	code := "E1"
	if s := ErroredStatus("bad", &code); s.Kind != SubagentStatusErrored || *s.Message != "bad" || *s.ErrorCode != "E1" {
		t.Fatalf("errored: %+v", s)
	}
	if s := ClosedStatus("manual"); s.Kind != SubagentStatusClosed || s.CloseReason == nil || *s.CloseReason != "manual" {
		t.Fatalf("closed: %+v", s)
	}
	if s := NotFoundStatus(); s.Kind != SubagentStatusNotFound {
		t.Fatalf("not_found: %+v", s)
	}
	if s := PendingInitStatus(); s.Kind != SubagentStatusPendingInit {
		t.Fatalf("pending_init: %+v", s)
	}
	if s := RunningStatus(); s.Kind != SubagentStatusRunning {
		t.Fatalf("running: %+v", s)
	}
	if s := InterruptedStatus(); s.Kind != SubagentStatusInterrupted {
		t.Fatalf("interrupted: %+v", s)
	}
}

// TestSubagentMetadata_JSONTagSnakeCase 校验 wire 字段名逐键对齐。
func TestSubagentMetadata_JSONTagSnakeCase(t *testing.T) {
	b, err := json.Marshal(SubagentMetadata{
		SubagentID:      "s1",
		SubagentType:    "explore_agent",
		DisplayName:     "d",
		Role:            "r",
		ParentSessionID: "p1",
		CreatedAtMs:     123,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, k := range []string{`"subagent_id"`, `"subagent_type"`, `"display_name"`, `"parent_session_id"`, `"created_at_ms"`} {
		if !strings.Contains(string(b), k) {
			t.Fatalf("缺字段 %s: %s", k, b)
		}
	}
}

// TestResolvePresentation_展示名与角色回退 校验回退链与卡片描述截断。
func TestResolvePresentation_展示名与角色回退(t *testing.T) {
	dn, role := ResolvePresentation("explore_agent", nil, nil, nil)
	if dn != "explore_agent" || role != "" {
		t.Fatalf("无卡片回退: %q %q", dn, role)
	}
	long := strings.Repeat("x", 260)
	card := &agentschema.AgentCard{}
	card.Name = "Explorer"
	card.Description = long
	dn, role = ResolvePresentation("t", nil, nil, card)
	if dn != "Explorer" || len(role) != 200 {
		t.Fatalf("卡片回退: %q len=%d", dn, len(role))
	}
	explicit := "  MyName "
	explicitRole := "  MyRole "
	dn, role = ResolvePresentation("t", &explicit, &explicitRole, card)
	if dn != "MyName" || role != "MyRole" {
		t.Fatalf("显式覆盖: %q %q", dn, role)
	}
}

// TestSubagentRecord_字典往返 校验记录序列化与反序列化。
func TestSubagentRecord_字典往返(t *testing.T) {
	closedAt := 456.0
	reason := "manual"
	r := SubagentRecord{
		SubagentID: "s1", SubagentType: "t", DisplayName: "d", Role: "r",
		TaskDescription: "task", CreatedAtMs: 123, UpdatedAtMs: 456,
		ClosedAtMs: &closedAt, ClosedReason: &reason,
	}
	got := SubagentRecordFromDict(r.ToDict())
	if got.SubagentID != r.SubagentID || got.ClosedAtMs == nil || *got.ClosedAtMs != 456 || got.ClosedReason == nil || *got.ClosedReason != "manual" {
		t.Fatalf("往返不一致: %+v", got)
	}
	if !got.IsClosed() {
		t.Fatal("closed_at_ms 非空应为 closed")
	}
	if (SubagentRecord{}).IsClosed() {
		t.Fatal("空记录不应 closed")
	}
}

// TestSubagentTurn_字典往返 校验轮次序列化与反序列化（含 output_file 可选）。
func TestSubagentTurn_字典往返(t *testing.T) {
	out := "/tmp/a.md"
	raw := SubagentTurn{SubagentID: "s", TaskID: "t", Seq: 2, Prompt: "q", Answer: strPtr("a"), CreatedAtMs: 10, OutputFile: &out}.ToDict()
	if raw["output_file"] != out {
		t.Fatalf("output_file: %v", raw["output_file"])
	}
	got := SubagentTurnFromDict(raw)
	if got.Seq != 2 || got.Answer == nil || *got.Answer != "a" || got.OutputFile == nil || *got.OutputFile != out {
		t.Fatalf("往返不一致: %+v", got)
	}
}

// TestSubagentActivity_字典往返与可持久化 校验活动序列化与 is_persistable。
func TestSubagentActivity_字典往返与可持久化(t *testing.T) {
	ok := true
	dropped := 3
	a := SubagentActivity{
		SubagentID: "s", TaskID: "t", Seq: 1, Kind: "tool_call", Summary: "sum",
		ToolName: strPtr("read_file"), ToolCallID: strPtr("c1"), OK: &ok, AtMs: 99, Dropped: &dropped, PhaseID: 2,
	}
	got := SubagentActivityFromDict(a.ToDict())
	if got.Kind != "tool_call" || got.OK == nil || !*got.OK || got.Dropped == nil || *got.Dropped != 3 || got.PhaseID != 2 {
		t.Fatalf("往返不一致: %+v", got)
	}
	if !a.IsPersistable() || (SubagentActivity{Kind: "thinking"}).IsPersistable() {
		t.Fatal("is_persistable 不对")
	}
}

// TestSubagentMessage_字典往返 校验消息序列化与反序列化。
func TestSubagentMessage_字典往返(t *testing.T) {
	success := false
	m := SubagentMessage{
		SubagentID: "s", ParentSessionID: "p", TaskID: "t", Seq: 3, Role: "assistant",
		EventType: "chat.tool_result", Content: "c", ReasoningContent: strPtr("r"),
		ToolName: strPtr("grep"), ToolCallID: strPtr("id"), Success: &success,
		Extra: map[string]any{"k": "v"}, AtMs: 1, PhaseID: 4,
	}
	got := SubagentMessageFromDict(m.ToDict())
	if got.Role != "assistant" || got.Content != "c" || got.ReasoningContent == nil || *got.ReasoningContent != "r" ||
		got.Success == nil || *got.Success || got.Extra["k"] != "v" || got.PhaseID != 4 {
		t.Fatalf("往返不一致: %+v", got)
	}
	if (SubagentMessageFromDict(map[string]any{})).Role != "assistant" {
		t.Fatal("缺省 role 应为 assistant")
	}
}

// TestBuildSubagentID_粘性与随机 校验 ID 格式与 sticky 语义。
func TestBuildSubagentID_粘性与随机(t *testing.T) {
	if got := BuildSubagentID("p", " explore_agent ", true); got != "p_sub_explore_agent" {
		t.Fatalf("sticky: %q", got)
	}
	got := BuildSubagentID("p", "explore_agent", false)
	if !strings.HasPrefix(got, "p_sub_explore_agent_") || len(got) != len("p_sub_explore_agent_")+8 {
		t.Fatalf("随机: %q", got)
	}
	if id := NewTaskID(); len(id) != 32 {
		t.Fatalf("task id: %q", id)
	}
}

// TestErrors_错误码构造 校验三个错误码与文案。
func TestErrors_错误码构造(t *testing.T) {
	e1 := RaiseSubagentNotFound("s1")
	if !strings.Contains(e1.Error(), "123029") && !strings.Contains(e1.Error(), "subagent_id=s1") {
		t.Fatalf("not found: %v", e1)
	}
	e2 := RaiseSubagentCapacityInvalid(10, 10)
	if !strings.Contains(e2.Error(), "123030") && !strings.Contains(e2.Error(), "used=10, limit=10") {
		t.Fatalf("capacity: %v", e2)
	}
	e3 := BuildSubagentRuntimeError("boom", nil)
	if !strings.Contains(e3.Error(), "123031") && !strings.Contains(e3.Error(), "boom") {
		t.Fatalf("runtime: %v", e3)
	}
}

// TestSubagentMetadataBuildParams_ToMetadata 校验元数据构造（task_id 与毫秒时间）。
func TestSubagentMetadataBuildParams_ToMetadata(t *testing.T) {
	p := SubagentMetadataBuildParams{
		SubagentID: "s", SubagentType: "t", TaskID: "k", DisplayName: "d", Role: "r", TaskDescription: "desc",
	}
	m := p.ToMetadata("parent")
	if m.ParentSessionID != "parent" || m.CurrentTaskID == nil || *m.CurrentTaskID != "k" {
		t.Fatalf("metadata: %+v", m)
	}
	if m.CreatedAtMs == 0 || m.UpdatedAtMs == 0 {
		t.Fatalf("未填毫秒时间: %+v", m)
	}
}

// strPtr 测试辅助：字符串指针。
func strPtr(s string) *string { return &s }
