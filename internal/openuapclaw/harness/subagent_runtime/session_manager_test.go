package subagent_runtime

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	commonSchema "github.com/uapclaw/uapclaw-go/internal/common/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/kv_cache"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/checkpointer"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
)

// ──────────────────────────── 测试替身 ────────────────────────────

// testSubagent 带 Card 方法的测试子代理。
type testSubagent struct {
	fakeStreamAgent
	card *agentschema.AgentCard
}

// Card 返回代理卡片（对齐 Python subagent.card）。
func (a *testSubagent) Card() *agentschema.AgentCard {
	return a.card
}

// fakeParentAgent 模拟父代理的 CreateSubagent 与 DeepConfig。
type fakeParentAgent struct {
	mu          sync.Mutex
	createCalls []string
	createErr   error
	makeAgent   func(subagentType, subagentID string) any
	deepConfig  any
}

// CreateSubagent 记录调用并返回测试子代理。
func (p *fakeParentAgent) CreateSubagent(_ context.Context, subagentType, subSessionID string) (any, error) {
	p.mu.Lock()
	p.createCalls = append(p.createCalls, subagentType+":"+subSessionID)
	err := p.createErr
	makeFn := p.makeAgent
	p.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if makeFn != nil {
		return makeFn(subagentType, subSessionID), nil
	}
	return &testSubagent{card: newTestAgentCard(subagentType, subagentType)}, nil
}

// DeepConfig 返回父代理深配置。
func (p *fakeParentAgent) DeepConfig() any {
	return p.deepConfig
}

// createdIDs 返回 CreateSubagent 调用记录副本。
func (p *fakeParentAgent) createdIDs() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, len(p.createCalls))
	copy(out, p.createCalls)
	return out
}

// testDeepConfig 测试用深配置（Subagents + Workspace）。
type testDeepConfig struct {
	Subagents []any
	Workspace any
}

// testSubagentSpec 测试用子代理规格（含 display_name/role 字段）。
type testSubagentSpec struct {
	AgentCard   *agentschema.AgentCard
	DisplayName string
	Role        string
}

// SpecName 返回规格名。
func (s *testSubagentSpec) SpecName() string {
	return s.DisplayName
}

// fakeControlSession 模拟父会话的会话状态、流写入与提交能力。
type fakeControlSession struct {
	mu          sync.Mutex
	state       map[string]any
	events      []any
	commitCalls int
	commitErr   error
	streamErr   error
}

// newFakeControlSession 创建父会话替身。
func newFakeControlSession() *fakeControlSession {
	return &fakeControlSession{state: map[string]any{}}
}

// GetState 读取子代理命名空间状态。
func (s *fakeControlSession) GetState(key state.StateKey) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state[key.String()], nil
}

// UpdateState 写入子代理命名空间状态。
func (s *fakeControlSession) UpdateState(data map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, v := range data {
		s.state[k] = v
	}
}

// WriteStream 记录写入的流事件。
func (s *fakeControlSession) WriteStream(_ context.Context, data any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.streamErr != nil {
		return s.streamErr
	}
	s.events = append(s.events, data)
	return nil
}

// Commit 记录提交调用。
func (s *fakeControlSession) Commit(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.commitCalls++
	return s.commitErr
}

// eventTypes 返回已记录流事件的类型序列。
func (s *fakeControlSession) eventTypes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.events))
	for _, ev := range s.events {
		if outSchema, ok := ev.(stream.OutputSchema); ok {
			out = append(out, outSchema.Type)
		}
	}
	return out
}

// countEventType 统计指定类型流事件条数。
func (s *fakeControlSession) countEventType(eventType string) int {
	count := 0
	for _, current := range s.eventTypes() {
		if current == eventType {
			count++
		}
	}
	return count
}

// statusUpdates 返回所有 subagent_updated 事件载荷。
func (s *fakeControlSession) statusUpdates() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]map[string]any, 0)
	for _, ev := range s.events {
		outSchema, ok := ev.(stream.OutputSchema)
		if !ok || outSchema.Type != SubagentUpdatedEventType {
			continue
		}
		payload, ok := outSchema.Payload.(map[string]any)
		if !ok {
			continue
		}
		projection, ok := payload["subagent_updated"].(map[string]any)
		if !ok {
			continue
		}
		out = append(out, projection)
	}
	return out
}

// commitCount 返回提交调用次数。
func (s *fakeControlSession) commitCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.commitCalls
}

// newTestAgentCard 构造测试用代理卡片。
func newTestAgentCard(id, name string) *agentschema.AgentCard {
	return &agentschema.AgentCard{
		BaseCard: commonSchema.BaseCard{ID: id, Name: name},
	}
}

// useFreshCheckpointer 替换全局默认检查点器并在测试结束时恢复。
func useFreshCheckpointer(t *testing.T) {
	t.Helper()
	prev := checkpointer.GetCheckpointer()
	checkpointer.SetDefaultCheckpointer(checkpointer.NewInMemoryCheckpointer())
	t.Cleanup(func() {
		checkpointer.SetDefaultCheckpointer(prev)
	})
}

// seedSubagentCheckpoint 通过真实会话 PreRun 让检查点器登记子代理会话。
func seedSubagentCheckpoint(t *testing.T, sessionID string, card *agentschema.AgentCard) {
	t.Helper()
	sess := session.NewSession(
		session.WithSessionID(sessionID),
		session.WithCard(card),
	)
	if err := sess.PreRun(context.Background()); err != nil {
		t.Fatalf("seed pre_run 失败: %v", err)
	}
}

// assertBaseErrorStatus 断言错误为指定状态码的 BaseError。
func assertBaseErrorStatus(t *testing.T, err error, want exception.StatusCode) {
	t.Helper()
	if err == nil {
		t.Fatalf("期望错误状态 %v，实际 nil", want)
	}
	var baseErr *exception.BaseError
	if !errors.As(err, &baseErr) {
		t.Fatalf("期望 BaseError，实际 %T: %v", err, err)
	}
	if baseErr.Status() != want {
		t.Fatalf("错误状态=%v，期望 %v (%v)", baseErr.Status(), want, err)
	}
}

// ──────────────────────────── 会话管理器测试 ────────────────────────────

// TestSessionManager_Create与实例管理 校验创建、查找、列举、事件钩子与移除。
func TestSessionManager_Create与实例管理(t *testing.T) {
	useFreshCheckpointer(t)
	parent := &fakeParentAgent{
		makeAgent: func(subagentType, subagentID string) any {
			return &testSubagent{
				fakeStreamAgent: fakeStreamAgent{
					streamFn: func(context.Context, map[string]any) (<-chan stream.Schema, error) {
						return closedChunkStream(
							stream.OutputSchema{Type: "llm_reasoning", Payload: map[string]any{"content": "思考"}},
							stream.OutputSchema{Type: "answer", Payload: map[string]any{"output": "最终答案", "result_type": "answer"}},
						), nil
					},
				},
				card: newTestAgentCard(subagentType, "General Agent"),
			}
		},
	}

	var (
		mu           sync.Mutex
		statuses     []SubagentStatusKind
		activities   []SubagentActivity
		transcripts  []SubagentMessage
		transcriptFn = func(_ context.Context, msg SubagentMessage) error {
			mu.Lock()
			transcripts = append(transcripts, msg)
			mu.Unlock()
			return nil
		}
	)
	mgr := NewSubagentSessionManager(parent, DefaultSubagentRuntimeConfig(), make(chan struct{}, 2), SubagentSessionManagerOptions{
		StatusChangeHandler: func(_ context.Context, _ string, status SubagentStatus) error {
			mu.Lock()
			statuses = append(statuses, status.Kind)
			mu.Unlock()
			return nil
		},
		ActivityHandler: func(activity SubagentActivity) {
			mu.Lock()
			activities = append(activities, activity)
			mu.Unlock()
		},
		TranscriptHandler: transcriptFn,
	})

	ctx := context.Background()
	inst, err := mgr.Create(ctx, SubagentCreateParams{
		SubagentType:    "general_purpose_agent",
		SubagentID:      "sm-sid-1",
		ParentSessionID: "sm-parent-1",
		DisplayName:     "Helper",
		Role:            "worker",
	})
	if err != nil {
		t.Fatalf("Create 失败: %v", err)
	}
	t.Cleanup(func() { inst.Shutdown("test_cleanup") })

	if inst.SubagentID != "sm-sid-1" || inst.SubagentType != "general_purpose_agent" ||
		inst.DisplayName != "Helper" || inst.Role != "worker" || inst.ParentSessionID != "sm-parent-1" {
		t.Fatalf("实例字段不对: %+v", inst)
	}
	if got := parent.createdIDs(); len(got) != 1 || got[0] != "general_purpose_agent:sm-sid-1" {
		t.Fatalf("CreateSubagent 调用记录不对: %v", got)
	}

	// sessionFactory 构造真实客户端会话
	factorySession := inst.sessionFactory()
	sess, ok := factorySession.(*session.Session)
	if !ok {
		t.Fatalf("sessionFactory 应返回 *session.Session，实际 %T", factorySession)
	}
	if sess.GetSessionID() != "sm-sid-1" || sess.GetParentSessionID() != "sm-parent-1" ||
		sess.GetAgentName() != "General Agent" {
		t.Fatalf("会话属性不对: id=%q parent=%q name=%q",
			sess.GetSessionID(), sess.GetParentSessionID(), sess.GetAgentName())
	}
	if env := sess.GetEnv(kv_cache.KVCacheAffinityParentSessionIDEnv); env != nil {
		t.Fatalf("未启用亲和时不应注入 KVC envs: %v", env)
	}

	if mgr.Find("sm-sid-1") != inst {
		t.Fatal("Find 未返回同一实例")
	}
	gotInst, err := mgr.Get("sm-sid-1")
	if err != nil || gotInst != inst {
		t.Fatalf("Get 失败: inst=%v err=%v", gotInst, err)
	}
	if _, err := mgr.Get("missing"); err == nil {
		t.Fatal("Get 不存在应报错")
	} else {
		assertBaseErrorStatus(t, err, exception.StatusDeepagentSubagentNotFound)
	}
	if ids := mgr.ListIDs(); len(ids) != 1 || ids[0] != "sm-sid-1" {
		t.Fatalf("ListIDs=%v", ids)
	}

	// 执行一轮，验证状态/活动/转写钩子
	inst.Enqueue(UserInputOp{Query: "do it", TaskID: "task-1"})
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, kind := range statuses {
			if kind == SubagentStatusCompleted {
				return true
			}
		}
		return false
	})
	mu.Lock()
	if len(statuses) < 2 || statuses[0] != SubagentStatusRunning || statuses[len(statuses)-1] != SubagentStatusCompleted {
		mu.Unlock()
		t.Fatalf("状态回调序列不对: %v", statuses)
	}
	if len(activities) == 0 {
		mu.Unlock()
		t.Fatal("活动回调应收到事件")
	}
	if len(transcripts) == 0 {
		mu.Unlock()
		t.Fatal("转写回调应收到消息")
	}
	mu.Unlock()

	// Remove 幂等：第一次返回实例，第二次返回 nil
	removed := mgr.Remove("sm-sid-1", "manual")
	if removed != inst {
		t.Fatalf("Remove 应返回实例: %v", removed)
	}
	if mgr.Find("sm-sid-1") != nil {
		t.Fatal("Remove 后 Find 应为 nil")
	}
	if _, err := mgr.Get("sm-sid-1"); err == nil {
		t.Fatal("Remove 后 Get 应报错")
	}
	if ids := mgr.ListIDs(); len(ids) != 0 {
		t.Fatalf("Remove 后 ListIDs=%v", ids)
	}
	if mgr.Remove("sm-sid-1", "manual") != nil {
		t.Fatal("重复 Remove 应返回 nil")
	}
	if !inst.IsClosed() {
		t.Fatal("Remove 后实例应关闭")
	}
}

// TestSessionManager_Restore路径 校验恢复已有实例、缺失会话与检查点重建。
func TestSessionManager_Restore路径(t *testing.T) {
	useFreshCheckpointer(t)
	parent := &fakeParentAgent{}
	mgr := NewSubagentSessionManager(parent, DefaultSubagentRuntimeConfig(), make(chan struct{}, 2), SubagentSessionManagerOptions{})
	ctx := context.Background()

	live, err := mgr.Create(ctx, SubagentCreateParams{
		SubagentType:    "general_purpose_agent",
		SubagentID:      "sm-restore-live",
		ParentSessionID: "sm-parent-2",
		DisplayName:     "Live",
		Role:            "helper",
	})
	if err != nil {
		t.Fatalf("Create 失败: %v", err)
	}
	t.Cleanup(func() { live.Shutdown("test_cleanup") })

	// 已存活且未关闭：直接返回原实例，不再调用 CreateSubagent
	again, err := mgr.Restore(ctx, SubagentCreateParams{
		SubagentType:    "general_purpose_agent",
		SubagentID:      "sm-restore-live",
		ParentSessionID: "sm-parent-2",
		DisplayName:     "Live",
		Role:            "helper",
	})
	if err != nil {
		t.Fatalf("Restore 已存活实例失败: %v", err)
	}
	if again != live {
		t.Fatal("Restore 应返回已有实例")
	}
	if got := parent.createdIDs(); len(got) != 1 {
		t.Fatalf("已存活实例不应重复创建: %v", got)
	}

	// 检查点中不存在：报 123029
	if _, err := mgr.Restore(ctx, SubagentCreateParams{
		SubagentType:    "general_purpose_agent",
		SubagentID:      "sm-restore-missing",
		ParentSessionID: "sm-parent-2",
	}); err == nil {
		t.Fatal("Restore 缺失会话应报错")
	} else {
		assertBaseErrorStatus(t, err, exception.StatusDeepagentSubagentNotFound)
	}

	// 检查点中存在：重建实例
	card := newTestAgentCard("general_purpose_agent", "General Agent")
	seedSubagentCheckpoint(t, "sm-restore-ok", card)
	restored, err := mgr.Restore(ctx, SubagentCreateParams{
		SubagentType:    "general_purpose_agent",
		SubagentID:      "sm-restore-ok",
		ParentSessionID: "sm-parent-2",
		DisplayName:     "Restored",
		Role:            "helper",
	})
	if err != nil {
		t.Fatalf("Restore 失败: %v", err)
	}
	t.Cleanup(func() { restored.Shutdown("test_cleanup") })
	if restored == nil || restored.SubagentID != "sm-restore-ok" {
		t.Fatalf("Restore 返回实例不对: %+v", restored)
	}
	if mgr.Find("sm-restore-ok") != restored {
		t.Fatal("Restore 后应可 Find")
	}
	if got := parent.createdIDs(); len(got) != 2 || got[1] != "general_purpose_agent:sm-restore-ok" {
		t.Fatalf("Restore 应调用 CreateSubagent: %v", got)
	}
}

// TestSessionManager_错误路径 校验父代理接口缺失、错误传播与无卡片会话工厂。
func TestSessionManager_错误路径(t *testing.T) {
	ctx := context.Background()

	t.Run("父代理缺失CreateSubagent", func(t *testing.T) {
		mgr := NewSubagentSessionManager(struct{}{}, DefaultSubagentRuntimeConfig(), make(chan struct{}, 1), SubagentSessionManagerOptions{})
		_, err := mgr.Create(ctx, SubagentCreateParams{
			SubagentType:    "general_purpose_agent",
			SubagentID:      "sm-err-1",
			ParentSessionID: "p",
		})
		if err == nil || !strings.Contains(err.Error(), "does not support CreateSubagent") {
			t.Fatalf("错误不对: %v", err)
		}
		// nil 父代理也按缺失处理
		nilMgr := NewSubagentSessionManager(nil, DefaultSubagentRuntimeConfig(), make(chan struct{}, 1), SubagentSessionManagerOptions{})
		if _, err := nilMgr.Create(ctx, SubagentCreateParams{SubagentID: "sm-err-nil"}); err == nil {
			t.Fatal("nil 父代理应报错")
		}
	})

	t.Run("CreateSubagent签名不匹配", func(t *testing.T) {
		mgr := NewSubagentSessionManager(badSignatureParent{}, DefaultSubagentRuntimeConfig(), make(chan struct{}, 1), SubagentSessionManagerOptions{})
		_, err := mgr.Create(ctx, SubagentCreateParams{SubagentType: "t", SubagentID: "sm-err-2"})
		if err == nil || !strings.Contains(err.Error(), "signature mismatch") {
			t.Fatalf("错误不对: %v", err)
		}
	})

	t.Run("CreateSubagent返回错误", func(t *testing.T) {
		parent := &fakeParentAgent{createErr: errors.New("create boom")}
		mgr := NewSubagentSessionManager(parent, DefaultSubagentRuntimeConfig(), make(chan struct{}, 1), SubagentSessionManagerOptions{})
		_, err := mgr.Create(ctx, SubagentCreateParams{SubagentType: "t", SubagentID: "sm-err-3"})
		if err == nil || !strings.Contains(err.Error(), "create boom") {
			t.Fatalf("错误不对: %v", err)
		}
		if mgr.Find("sm-err-3") != nil {
			t.Fatal("创建失败不应注册实例")
		}
	})

	t.Run("子代理无卡片仍可创建", func(t *testing.T) {
		parent := &fakeParentAgent{
			makeAgent: func(subagentType, subagentID string) any {
				// 不带 Card 方法的纯 Stream 代理
				return &fakeStreamAgent{}
			},
		}
		mgr := NewSubagentSessionManager(parent, DefaultSubagentRuntimeConfig(), make(chan struct{}, 1), SubagentSessionManagerOptions{})
		inst, err := mgr.Create(ctx, SubagentCreateParams{
			SubagentType:    "general_purpose_agent",
			SubagentID:      "sm-err-4",
			ParentSessionID: "p",
		})
		if err != nil {
			t.Fatalf("无卡片创建失败: %v", err)
		}
		t.Cleanup(func() { inst.Shutdown("test_cleanup") })
		sess, ok := inst.sessionFactory().(*session.Session)
		if !ok {
			t.Fatal("sessionFactory 应返回会话")
		}
		if sess.GetAgentName() != "" {
			t.Fatalf("无卡片会话 name 应为空: %q", sess.GetAgentName())
		}
	})
}

// badSignatureParent 提供错误签名的 CreateSubagent。
type badSignatureParent struct{}

// CreateSubagent 签名与预期不符。
func (badSignatureParent) CreateSubagent(_ string, _ string) (any, error) {
	return nil, nil
}

// TestSessionManager_Remove后创建同名实例 校验移除后可重建同 ID。
func TestSessionManager_Remove后创建同名实例(t *testing.T) {
	useFreshCheckpointer(t)
	parent := &fakeParentAgent{}
	mgr := NewSubagentSessionManager(parent, DefaultSubagentRuntimeConfig(), make(chan struct{}, 2), SubagentSessionManagerOptions{})
	ctx := context.Background()

	first, err := mgr.Create(ctx, SubagentCreateParams{
		SubagentType:    "general_purpose_agent",
		SubagentID:      "sm-same",
		ParentSessionID: "p",
		DisplayName:     "First",
	})
	if err != nil {
		t.Fatalf("Create 失败: %v", err)
	}
	first.Enqueue(UserInputOp{Query: "q", TaskID: "t1"})
	waitFor(t, func() bool { return first.AgentStatus().Kind == SubagentStatusCompleted })

	if mgr.Remove("sm-same", "manual") != first {
		t.Fatal("Remove 应返回首个实例")
	}
	// 移除后的 Restore 走检查点路径（首个实例的 PreRun 已登记检查点）
	second, err := mgr.Restore(ctx, SubagentCreateParams{
		SubagentType:    "general_purpose_agent",
		SubagentID:      "sm-same",
		ParentSessionID: "p",
		DisplayName:     "Second",
	})
	if err != nil {
		t.Fatalf("Restore 失败: %v", err)
	}
	t.Cleanup(func() { second.Shutdown("test_cleanup") })
	if second == first {
		t.Fatal("重建应得到新实例")
	}
	if second.DisplayName != "Second" {
		t.Fatalf("display_name=%q", second.DisplayName)
	}
	if got := mgr.ListIDs(); len(got) != 1 || got[0] != "sm-same" {
		t.Fatalf("ListIDs=%v", got)
	}
}
