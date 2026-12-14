package observability

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	hinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/interfaces"
)

// fakeTeamMember 团队成员测试替身（鸭子面：TeamIdentity + GetMemberName）。
// 嵌入 BaseAgent 接口（未实现方法不会在鸭子链上命中）。
type fakeTeamMember struct {
	agentinterfaces.BaseAgent
	identity *hinterfaces.TeamIdentity
	name     string
}

func (f *fakeTeamMember) TeamIdentity() *hinterfaces.TeamIdentity { return f.identity }
func (f *fakeTeamMember) GetMemberName() string                   { return f.name }
func (f *fakeTeamMember) Card() *agentschema.AgentCard            { return nil }

// newTestTeamMember 构造带身份的替身。
func newTestTeamMember(role, team, member string, turn func() (string, int)) *fakeTeamMember {
	return &fakeTeamMember{
		identity: &hinterfaces.TeamIdentity{
			Role: role, TeamName: team, MemberName: member, TurnProvider: turn,
		},
		name: member,
	}
}

// newRecordableTeamSpan 开一个可断言属性的 team root span（recorder 收集）。
func newRecordableTeamSpan(t *testing.T, teamName string) trace.Span {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	_, span := tp.Tracer("team_rail_test").Start(context.Background(), "team."+teamName)
	return span
}

// assertSpanAttrAbsent 断言 span 上无某属性（经 recorderEnded 快照）。
func assertSpanAttrAbsent(t *testing.T, span trace.Span, key string) {
	t.Helper()
	ro, ok := span.(sdktrace.ReadOnlySpan)
	if !ok {
		// 运行中 span 需先快照（22.2 已知 sdk 1.48 限制）：经 SpanStubFromReadOnlySpan
		// 往返不可行——这里用最直接的方式：clone 快照断言。
		t.Fatalf("span 未实现 ReadOnlySpan，无法断言")
	}
	for _, kv := range ro.Attributes() {
		if string(kv.Key) == key {
			t.Fatalf("span 不应携带属性 %q", key)
		}
	}
}

// assertSpanAttrString 断言 span 属性值。
func assertSpanAttrString(t *testing.T, span trace.Span, key, want string) {
	t.Helper()
	ro, ok := span.(sdktrace.ReadOnlySpan)
	if !ok {
		t.Fatalf("span 未实现 ReadOnlySpan，无法断言")
	}
	for _, kv := range ro.Attributes() {
		if string(kv.Key) == key {
			if kv.Value.String() != want {
				t.Fatalf("%s = %q, want %q", key, kv.Value.String(), want)
			}
			return
		}
	}
	t.Fatalf("span 缺少属性 %q", key)
}

var _ = attribute.String // 保持 attribute 引用（真实断言经 ReadOnlySpan）

// TestTeamObservabilityRail_装饰park与collect before_invoke 后装饰可经鸭子接口取回。
func TestTeamObservabilityRail_装饰park与collect(t *testing.T) {
	ResetSpanContextState()
	defer ResetSpanContextState()
	SetCurrentSessionID("s-team-1")
	defer ClearCurrentSessionID()

	member := newTestTeamMember("member", "alpha", "alice", func() (string, int) { return "turn-7", 7 })
	rail := &TeamObservabilityRail{}
	cbc := agentinterfaces.NewAgentCallbackContext(member, nil, nil)
	if err := rail.BeforeInvoke(context.Background(), cbc); err != nil {
		t.Fatalf("BeforeInvoke: %v", err)
	}
	raw, ok := cbc.Extra()[decorationCtxKeyDecoration].(*teamSpanDecoration)
	if !ok {
		t.Fatal("装饰未 park 到 ctx.extra")
	}
	got := map[string]string{}
	for _, kv := range raw.DecorationAttributes() {
		got[string(kv.Key)] = kv.Value.String()
	}
	if got["agentteam.agent.id"] != "alpha_alice" {
		t.Fatalf("agent.id = %q, want alpha_alice", got["agentteam.agent.id"])
	}
	if got["agentteam.member.name"] != "alice" {
		t.Fatalf("member.name = %q", got["agentteam.member.name"])
	}
	if got["agentteam.agent.role"] != "member" {
		t.Fatalf("agent.role = %q", got["agentteam.agent.role"])
	}
	if got["agentteam.team.id"] != "alpha" {
		t.Fatalf("team.id = %q", got["agentteam.team.id"])
	}
	if got["gen_ai.conversation.id"] != "s-team-1" {
		t.Fatalf("conversation.id = %q", got["gen_ai.conversation.id"])
	}
	if got["uapclaw.turn.id"] != "turn-7" || got["uapclaw.turn.number"] != "7" {
		t.Fatalf("turn 属性 = %v", got)
	}
}

// TestTeamObservabilityRail_非leader不回填team输出 teammate 输出不上 team root。
func TestTeamObservabilityRail_非leader不回填team输出(t *testing.T) {
	ResetTeamSpanRegistry()
	defer ResetTeamSpanRegistry()
	teamSpan := newRecordableTeamSpan(t, "beta")
	SetTeamSpan("beta", teamSpan)

	member := newTestTeamMember("member", "beta", "bob", nil)
	rail := &TeamObservabilityRail{}
	cbc := agentinterfaces.NewAgentCallbackContext(member,
		&agentinterfaces.TaskIterationInputs{Result: map[string]any{"answer": "x"}}, nil)
	if err := rail.AfterTaskIteration(context.Background(), cbc); err != nil {
		t.Fatalf("AfterTaskIteration: %v", err)
	}
	assertSpanAttrAbsent(t, teamSpan, UCSpanOutput)
}

// TestTeamObservabilityRail_leader回填team输出 leader 结果（脱敏后）上 team root。
func TestTeamObservabilityRail_leader回填team输出(t *testing.T) {
	ResetTeamSpanRegistry()
	defer ResetTeamSpanRegistry()
	teamSpan := newRecordableTeamSpan(t, "gamma")
	SetTeamSpan("gamma", teamSpan)

	leader := newTestTeamMember("leader", "gamma", "boss", nil)
	rail := &TeamObservabilityRail{}
	cbc := agentinterfaces.NewAgentCallbackContext(leader,
		&agentinterfaces.TaskIterationInputs{Result: map[string]any{"answer": "final"}}, nil)
	if err := rail.AfterTaskIteration(context.Background(), cbc); err != nil {
		t.Fatalf("AfterTaskIteration: %v", err)
	}
	assertSpanAttrString(t, teamSpan, UCSpanOutput, `{"answer":"final"}`)
}

// TestTeamObservabilityRail_无活team根不回填 注册表缺根时静默跳过。
func TestTeamObservabilityRail_无活team根不回填(t *testing.T) {
	ResetTeamSpanRegistry()
	defer ResetTeamSpanRegistry()
	leader := newTestTeamMember("leader", "delta", "boss", nil)
	rail := &TeamObservabilityRail{}
	cbc := agentinterfaces.NewAgentCallbackContext(leader,
		&agentinterfaces.TaskIterationInputs{Result: map[string]any{"answer": "x"}}, nil)
	if err := rail.AfterTaskIteration(context.Background(), cbc); err != nil {
		t.Fatalf("AfterTaskIteration: %v", err)
	}
}

// TestMaybeTeamObservabilityRail_未初始化返回nil 守卫分支。
func TestMaybeTeamObservabilityRail_未初始化返回nil(t *testing.T) {
	ShutdownObservability()
	if MaybeTeamObservabilityRail() != nil {
		t.Fatal("未初始化应返回 nil")
	}
}

// TestCallbackPriorityFor_12 团队轨先于 agent rail（10）执行。
func TestCallbackPriorityFor_12(t *testing.T) {
	rail := &TeamObservabilityRail{}
	if got := rail.CallbackPriorityFor(agentinterfaces.CallbackBeforeInvoke); got != 12 {
		t.Fatalf("priority = %d, want 12", got)
	}
}
