package subagent_runtime

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	sessioninterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	executionsubject "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/execution_subject"
)

// plainSessionFacade 只满足 SessionFacade 而无 PreRun/CloseStream 的测试会话。
type plainSessionFacade struct {
	sessionFacadeStub
}

// cardOnlyAgent 仅有 AgentCard 能力、无 Stream/Invoke 的测试子代理。
type cardOnlyAgent struct{}

// Card 返回 nil 卡片。
func (*cardOnlyAgent) Card() *agentschema.AgentCard { return nil }

// fakeTurnSession 记录 PreRun/CloseStream 调用的测试会话。
type fakeTurnSession struct {
	sessionFacadeStub
	mu         sync.Mutex
	preRun     int
	closeCalls int
	preRunErr  error
	closeErr   error
}

func (s *fakeTurnSession) PreRun(_ context.Context, _ ...map[string]any) error {
	s.mu.Lock()
	s.preRun++
	s.mu.Unlock()
	return s.preRunErr
}

func (s *fakeTurnSession) CloseStream() error {
	s.mu.Lock()
	s.closeCalls++
	s.mu.Unlock()
	return s.closeErr
}

func (s *fakeTurnSession) counts() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.preRun, s.closeCalls
}

// fakeStreamAgent 支持 Stream 与任务资源钩子的测试子代理。
type fakeStreamAgent struct {
	mu           sync.Mutex
	queries      []string
	inputs       []map[string]any
	streamFn     func(ctx context.Context, inputs map[string]any) (<-chan stream.Schema, error)
	prepareCalls int
	cleanupCalls int
	prepareErr   error
	cleanupErr   error
}

// Card 返回 nil 卡片（满足 SubagentAgent）。
func (a *fakeStreamAgent) Card() *agentschema.AgentCard { return nil }

func (a *fakeStreamAgent) Stream(ctx context.Context, inputs map[string]any, _ ...agentinterfaces.AgentOption) (<-chan stream.Schema, error) {
	query, _ := inputs["query"].(string)
	a.mu.Lock()
	a.queries = append(a.queries, query)
	cp := make(map[string]any, len(inputs))
	for k, v := range inputs {
		cp[k] = v
	}
	a.inputs = append(a.inputs, cp)
	fn := a.streamFn
	a.mu.Unlock()
	if fn == nil {
		return closedChunkStream(stream.OutputSchema{Type: "answer", Payload: map[string]any{"output": "ok", "result_type": "answer"}}), nil
	}
	return fn(ctx, inputs)
}

func (a *fakeStreamAgent) PrepareTaskResources(context.Context) error {
	a.mu.Lock()
	a.prepareCalls++
	err := a.prepareErr
	a.mu.Unlock()
	return err
}

func (a *fakeStreamAgent) CleanupTaskResources(context.Context) error {
	a.mu.Lock()
	a.cleanupCalls++
	err := a.cleanupErr
	a.mu.Unlock()
	return err
}

func (a *fakeStreamAgent) queryList() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]string, len(a.queries))
	copy(out, a.queries)
	return out
}

func (a *fakeStreamAgent) inputList() []map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]map[string]any, len(a.inputs))
	copy(out, a.inputs)
	return out
}

// fakeInvokeAgent 仅支持 Invoke 的测试子代理。
type fakeInvokeAgent struct {
	mu      sync.Mutex
	calls   int
	result  map[string]any
	err     error
	inputs  map[string]any
}

// Card 返回 nil 卡片（满足 SubagentAgent）。
func (a *fakeInvokeAgent) Card() *agentschema.AgentCard { return nil }

func (a *fakeInvokeAgent) Invoke(_ context.Context, inputs map[string]any, _ ...agentinterfaces.AgentOption) (map[string]any, error) {
	a.mu.Lock()
	a.calls++
	cp := make(map[string]any, len(inputs))
	for k, v := range inputs {
		cp[k] = v
	}
	a.inputs = cp
	res, err := a.result, a.err
	a.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if res == nil {
		return map[string]any{"output": "invoke ok", "result_type": "answer"}, nil
	}
	return res, nil
}

func closedChunkStream(chunks ...stream.Schema) <-chan stream.Schema {
	ch := make(chan stream.Schema, len(chunks))
	for _, c := range chunks {
		ch <- c
	}
	close(ch)
	return ch
}

func floatPtr(v float64) *float64 { return &v }

func newTestInstance(t *testing.T, agent SubagentAgent, mutate func(p *SubagentInstanceParams)) (*SubagentInstance, *fakeTurnSession) {
	t.Helper()
	sess := &fakeTurnSession{}
	params := SubagentInstanceParams{
		SubagentID:      "s1",
		SubagentType:    "general_purpose_agent",
		DisplayName:     "Subagent One",
		Role:            "helper",
		ParentSessionID: "parent-1",
		Agent:           agent,
		SessionFactory:  func() sessioninterfaces.SessionFacade { return sess },
	}
	if mutate != nil {
		mutate(&params)
	}
	inst := NewSubagentInstance(params)
	inst.StartWorker()
	t.Cleanup(func() { inst.Shutdown("test_cleanup") })
	return inst, sess
}

func waitStatusFinal(t *testing.T, inst *SubagentInstance) SubagentStatus {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return inst.SubscribeStatus().WaitForFinal(ctx)
}

func TestInstance_无界入队与顺序消费(t *testing.T) {
	agent := &fakeStreamAgent{}
	sess := &fakeTurnSession{}
	inst := NewSubagentInstance(SubagentInstanceParams{
		SubagentID:      "s1",
		SubagentType:    "general_purpose_agent",
		DisplayName:     "Subagent One",
		Role:            "helper",
		ParentSessionID: "parent-1",
		Agent:           agent,
		SessionFactory:  func() sessioninterfaces.SessionFacade { return sess },
	})
	t.Cleanup(func() { inst.Shutdown("test_cleanup") })

	// 队列无界且入队不阻塞（未启动 worker 前压入 1000 条）
	const total = 1000
	start := time.Now()
	for i := 0; i < total; i++ {
		inst.Enqueue(UserInputOp{Query: "q", TaskID: string(rune('a' + i%26))})
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("enqueue 不应阻塞: %v", elapsed)
	}
	if got := len(agent.queryList()); got != 0 {
		t.Fatalf("未启动 worker 不应执行: %d", got)
	}

	// 已排队时 has_pending_work/has_active_turn 为 true
	if !inst.HasPendingWork() || !inst.HasActiveTurn() {
		t.Fatal("排队中应报告 pending/active")
	}
	if inst.IsEvictable() {
		t.Fatal("排队中不可驱逐")
	}

	inst.StartWorker()
	inst.StartWorker() // 幂等：已运行时不重复启动
	waitFor(t, func() bool { return len(agent.queryList()) == total })
	// 等待状态完成
	st := waitStatusFinal(t, inst)
	if st.Kind != SubagentStatusCompleted {
		t.Fatalf("status=%+v", st)
	}
	queries := agent.queryList()
	if len(queries) != total || queries[0] != "q" || queries[total-1] != "q" {
		t.Fatalf("顺序消费异常 len=%d", len(queries))
	}
	pre, closed := sess.counts()
	if pre < total || closed < total {
		t.Fatalf("session calls pre=%d close=%d", pre, closed)
	}
	if !inst.IsEvictable() {
		t.Fatal("完成后空闲应可驱逐")
	}
	if inst.CurrentTaskID() != "l" || inst.LastTaskID() != "l" || inst.LastOutput() != "ok" {
		t.Fatalf("字段异常 current=%q last=%q out=%q", inst.CurrentTaskID(), inst.LastTaskID(), inst.LastOutput())
	}
}

func TestInstance_流式输出与钩子链路(t *testing.T) {
	agent := &fakeStreamAgent{
		streamFn: func(_ context.Context, inputs map[string]any) (<-chan stream.Schema, error) {
			if inputs["parent_session_id"] != "parent-1" {
				return nil, errors.New("missing parent_session_id")
			}
			return closedChunkStream(
				stream.OutputSchema{Type: "llm_output", Payload: map[string]any{"content": "part-"}},
				stream.OutputSchema{Type: "answer", Payload: map[string]any{"content": "tail"}},
				stream.OutputSchema{Type: "llm_output", Payload: map[string]any{"content": "!"}},
			), nil
		},
	}
	var (
		mu          sync.Mutex
		statuses    []SubagentStatusKind
		chunks      int
		streamStart []string
		streamEnd   []string
		finished    []bool
		subjectSeen string
	)
	inst, sess := newTestInstance(t, agent, func(p *SubagentInstanceParams) {
		p.IncludeParentSessionID = true
		p.OnStatusChanged = func(_ context.Context, st SubagentStatus) error {
			mu.Lock()
			statuses = append(statuses, st.Kind)
			mu.Unlock()
			return nil
		}
		p.OnChunk = func(_ context.Context, _ any) error {
			mu.Lock()
			chunks++
			mu.Unlock()
			return nil
		}
		p.OnTurnStart = func(ctx context.Context, _ sessioninterfaces.SessionFacade) error {
			if subj := executionsubject.ExecutionSubjectFromCtx(ctx); subj != nil {
				mu.Lock()
				subjectSeen = subj.SubjectID
				mu.Unlock()
			}
			return nil
		}
		p.OnTurnStreamStart = func(_ context.Context, op UserInputOp) error {
			mu.Lock()
			streamStart = append(streamStart, op.TaskID)
			mu.Unlock()
			return nil
		}
		p.OnTurnStreamEnd = func(_ context.Context, op UserInputOp, _ *TurnOutputAggregator) error {
			mu.Lock()
			streamEnd = append(streamEnd, op.TaskID)
			mu.Unlock()
			return nil
		}
		p.OnTurnFinished = func(_ context.Context, _ sessioninterfaces.SessionFacade, succeeded bool) error {
			mu.Lock()
			finished = append(finished, succeeded)
			mu.Unlock()
			return nil
		}
	})
	inst.Enqueue(UserInputOp{Query: "hello", TaskID: "t1"})
	st := waitStatusFinal(t, inst)
	if st.Kind != SubagentStatusCompleted {
		t.Fatalf("status=%+v", st)
	}
	if st.Message == nil || *st.Message != "part-tail!" {
		t.Fatalf("message=%v", st.Message)
	}
	waitFor(t, func() bool {
		pre, closed := sess.counts()
		agent.mu.Lock()
		prepare, cleanup := agent.prepareCalls, agent.cleanupCalls
		agent.mu.Unlock()
		mu.Lock()
		finishedCount := len(finished)
		mu.Unlock()
		return pre == 1 && closed == 1 && prepare == 1 && cleanup == 1 && finishedCount == 1
	})
	if inst.LastOutput() != "part-tail!" || inst.LastTaskID() != "t1" {
		t.Fatalf("last output=%q task=%q", inst.LastOutput(), inst.LastTaskID())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(statuses) != 2 || statuses[0] != SubagentStatusRunning || statuses[1] != SubagentStatusCompleted {
		t.Fatalf("statuses=%v", statuses)
	}
	if chunks != 3 {
		t.Fatalf("chunks=%d", chunks)
	}
	if len(streamStart) != 1 || streamStart[0] != "t1" || len(streamEnd) != 1 || streamEnd[0] != "t1" {
		t.Fatalf("stream hooks start=%v end=%v", streamStart, streamEnd)
	}
	if len(finished) != 1 || !finished[0] {
		t.Fatalf("finished=%v", finished)
	}
	if subjectSeen != "subagent:s1" {
		t.Fatalf("subject=%q", subjectSeen)
	}
	inputs := agent.inputList()
	if len(inputs) != 1 || inputs[0]["query"] != "hello" || inputs[0]["conversation_id"] != "s1" {
		t.Fatalf("inputs=%v", inputs)
	}
	pre, closed := sess.counts()
	if pre != 1 || closed != 1 {
		t.Fatalf("session calls pre=%d close=%d", pre, closed)
	}
	agent.mu.Lock()
	prepare, cleanup := agent.prepareCalls, agent.cleanupCalls
	agent.mu.Unlock()
	if prepare != 1 || cleanup != 1 {
		t.Fatalf("resource hooks prepare=%d cleanup=%d", prepare, cleanup)
	}
}

func TestInstance_错误结果与错误映射(t *testing.T) {
	t.Run("result_type_error", func(t *testing.T) {
		agent := &fakeStreamAgent{
			streamFn: func(context.Context, map[string]any) (<-chan stream.Schema, error) {
				return closedChunkStream(stream.OutputSchema{
					Type:    "answer",
					Payload: map[string]any{"result_type": "error", "output": "boom"},
				}), nil
			},
		}
		inst, _ := newTestInstance(t, agent, nil)
		inst.Enqueue(UserInputOp{Query: "q", TaskID: "t-error"})
		st := waitStatusFinal(t, inst)
		if st.Kind != SubagentStatusErrored || st.Message == nil || *st.Message != "boom" {
			t.Fatalf("status=%+v", st)
		}
		if st.ErrorCode != nil {
			t.Fatalf("error_code should be nil: %v", *st.ErrorCode)
		}
	})

	t.Run("result_type_error_empty_output", func(t *testing.T) {
		agent := &fakeStreamAgent{
			streamFn: func(context.Context, map[string]any) (<-chan stream.Schema, error) {
				return closedChunkStream(stream.OutputSchema{
					Type:    "answer",
					Payload: map[string]any{"result_type": "error", "output": ""},
				}), nil
			},
		}
		inst, _ := newTestInstance(t, agent, nil)
		inst.Enqueue(UserInputOp{Query: "q", TaskID: "t-error2"})
		st := waitStatusFinal(t, inst)
		if st.Kind != SubagentStatusErrored || st.Message == nil || *st.Message != "subagent stream reported error" {
			t.Fatalf("status=%+v", st)
		}
	})

	t.Run("BaseError保留状态名", func(t *testing.T) {
		baseErr := BuildSubagentRuntimeError("runtime boom", nil)
		agent := &fakeStreamAgent{
			streamFn: func(context.Context, map[string]any) (<-chan stream.Schema, error) {
				return nil, baseErr
			},
		}
		inst, _ := newTestInstance(t, agent, nil)
		inst.Enqueue(UserInputOp{Query: "q", TaskID: "t-base"})
		st := waitStatusFinal(t, inst)
		if st.Kind != SubagentStatusErrored || st.ErrorCode == nil || *st.ErrorCode != exception.StatusDeepagentSubagentRuntimeError.Name() {
			t.Fatalf("status=%+v", st)
		}
		if st.Message == nil || *st.Message != baseErr.Error() {
			t.Fatalf("message=%v want %q", st.Message, baseErr.Error())
		}
	})

	t.Run("通用错误映射", func(t *testing.T) {
		agent := &fakeStreamAgent{
			streamFn: func(context.Context, map[string]any) (<-chan stream.Schema, error) {
				return nil, errors.New("stream exploded")
			},
		}
		inst, sess := newTestInstance(t, agent, nil)
		inst.Enqueue(UserInputOp{Query: "q", TaskID: "t-generic"})
		st := waitStatusFinal(t, inst)
		if st.Kind != SubagentStatusErrored || st.Message == nil || *st.Message != "stream exploded" {
			t.Fatalf("status=%+v", st)
		}
		waitFor(t, func() bool { _, closed := sess.counts(); return closed == 1 })
	})

	t.Run("Stream返回错误后finalize仍执行", func(t *testing.T) {
		agent := &fakeStreamAgent{
			streamFn: func(context.Context, map[string]any) (<-chan stream.Schema, error) {
				return nil, errors.New("no stream")
			},
		}
		var (
			finMu             sync.Mutex
			finishedSucceeded []bool
		)
		inst, sess := newTestInstance(t, agent, func(p *SubagentInstanceParams) {
			p.OnTurnFinished = func(_ context.Context, _ sessioninterfaces.SessionFacade, succeeded bool) error {
				finMu.Lock()
				finishedSucceeded = append(finishedSucceeded, succeeded)
				finMu.Unlock()
				return nil
			}
		})
		inst.Enqueue(UserInputOp{Query: "q", TaskID: "t-fin"})
		_ = waitStatusFinal(t, inst)
		waitFor(t, func() bool {
			agent.mu.Lock()
			cleanup := agent.cleanupCalls
			agent.mu.Unlock()
			_, closed := sess.counts()
			finMu.Lock()
			n := len(finishedSucceeded)
			finMu.Unlock()
			return cleanup == 1 && closed == 1 && n == 1
		})
		finMu.Lock()
		first := finishedSucceeded[0]
		finMu.Unlock()
		if first {
			t.Fatal("failed turn succeeded 应为 false")
		}
	})
}

func TestInstance_Invoke回落与缺失执行体(t *testing.T) {
	t.Run("Invoke回落", func(t *testing.T) {
		agent := &fakeInvokeAgent{}
		var gotChunk int
		inst, _ := newTestInstance(t, agent, func(p *SubagentInstanceParams) {
			p.OnChunk = func(context.Context, any) error {
				gotChunk++
				return nil
			}
		})
		inst.Enqueue(UserInputOp{Query: "invoke q", TaskID: "t-invoke"})
		st := waitStatusFinal(t, inst)
		if st.Kind != SubagentStatusCompleted || st.Message == nil || *st.Message != "invoke ok" {
			t.Fatalf("status=%+v", st)
		}
		if gotChunk != 1 {
			t.Fatalf("invoke fallback chunk=%d", gotChunk)
		}
		agent.mu.Lock()
		defer agent.mu.Unlock()
		if agent.calls != 1 || agent.inputs["query"] != "invoke q" {
			t.Fatalf("invoke calls=%d inputs=%v", agent.calls, agent.inputs)
		}
	})

	t.Run("缺失Stream与Invoke", func(t *testing.T) {
		var gotErr error
		inst, sess := newTestInstance(t, &cardOnlyAgent{}, nil)
		inst.Enqueue(UserInputOp{Query: "q", TaskID: "t-nosup"})
		st := waitStatusFinal(t, inst)
		gotErr = errors.New("")
		if st.Kind != SubagentStatusErrored || st.Message == nil || !strings.Contains(*st.Message, "does not support stream or invoke") {
			t.Fatalf("status=%+v err=%v", st, gotErr)
		}
		waitFor(t, func() bool { _, closed := sess.counts(); return closed == 1 })
	})

	t.Run("会话不支持PreRun", func(t *testing.T) {
		agent := &fakeStreamAgent{}
		params := SubagentInstanceParams{
			SubagentID:      "s2",
			SubagentType:    "t",
			DisplayName:     "d",
			ParentSessionID: "p",
			Agent:           agent,
			SessionFactory:  func() sessioninterfaces.SessionFacade { return &plainSessionFacade{} },
		}
		inst := NewSubagentInstance(params)
		inst.StartWorker()
		t.Cleanup(func() { inst.Shutdown("test_cleanup") })
		inst.Enqueue(UserInputOp{Query: "q", TaskID: "t-badsess"})
		st := waitStatusFinal(t, inst)
		if st.Kind != SubagentStatusErrored || st.Message == nil || !strings.Contains(*st.Message, "does not support pre_run") {
			t.Fatalf("status=%+v", st)
		}
	})

	t.Run("会话为空", func(t *testing.T) {
		agent := &fakeStreamAgent{}
		params := SubagentInstanceParams{
			SubagentID:      "s3",
			SubagentType:    "t",
			DisplayName:     "d",
			ParentSessionID: "p",
			Agent:           agent,
			SessionFactory:  func() sessioninterfaces.SessionFacade { return nil },
		}
		inst := NewSubagentInstance(params)
		inst.StartWorker()
		t.Cleanup(func() { inst.Shutdown("test_cleanup") })
		inst.Enqueue(UserInputOp{Query: "q", TaskID: "t-nilsess"})
		st := waitStatusFinal(t, inst)
		if st.Kind != SubagentStatusErrored || st.Message == nil || !strings.Contains(*st.Message, "session is nil") {
			t.Fatalf("status=%+v", st)
		}
	})
}

func TestInstance_超时转errored_TIMEOUT(t *testing.T) {
	started := make(chan struct{})
	agent := &fakeStreamAgent{
		streamFn: func(ctx context.Context, _ map[string]any) (<-chan stream.Schema, error) {
			ch := make(chan stream.Schema)
			go func() {
				close(started)
				<-ctx.Done()
				close(ch)
			}()
			return ch, nil
		},
	}
	finished := make(chan bool, 1)
	inst, sess := newTestInstance(t, agent, func(p *SubagentInstanceParams) {
		p.TurnTimeoutS = floatPtr(0.05)
		p.OnTurnFinished = func(_ context.Context, _ sessioninterfaces.SessionFacade, succeeded bool) error {
			finished <- succeeded
			return nil
		}
	})
	inst.Enqueue(UserInputOp{Query: "slow", TaskID: "t-timeout"})
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("turn did not start")
	}
	st := waitStatusFinal(t, inst)
	if st.Kind != SubagentStatusErrored || st.Message == nil || *st.Message != "turn timeout" {
		t.Fatalf("status=%+v", st)
	}
	if st.ErrorCode == nil || *st.ErrorCode != "TIMEOUT" {
		t.Fatalf("error_code=%v", st.ErrorCode)
	}
	select {
	case ok := <-finished:
		if ok {
			t.Fatal("timeout turn succeeded 应为 false")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("finalize 未执行")
	}
	waitFor(t, func() bool { _, closed := sess.counts(); return closed == 1 })
}

func TestInstance_Interrupt与Shutdown(t *testing.T) {
	started := make(chan struct{}, 4)
	blockNext := atomic.Bool{}
	agent := &fakeStreamAgent{
		streamFn: func(ctx context.Context, _ map[string]any) (<-chan stream.Schema, error) {
			if blockNext.Load() {
				started <- struct{}{}
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return closedChunkStream(stream.OutputSchema{
				Type:    "answer",
				Payload: map[string]any{"output": "done", "result_type": "answer"},
			}), nil
		},
	}
	inst, _ := newTestInstance(t, agent, nil)

	if inst.Interrupt() {
		t.Fatal("无活动轮次 interrupt 应返回 false")
	}
	if inst.IsEvictable() != true {
		t.Fatal("初始空闲 pending_init 且无操作应可驱逐")
	}

	blockNext.Store(true)
	inst.Enqueue(UserInputOp{Query: "long", TaskID: "t-long"})
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("turn did not start")
	}
	if !inst.HasActiveTurn() {
		t.Fatal("运行中 has_active_turn 应为 true")
	}
	if inst.IsEvictable() {
		t.Fatal("运行中不可驱逐")
	}
	waitFor(t, func() bool { return inst.Status.Current().Kind == SubagentStatusRunning })
	if !inst.Interrupt() {
		t.Fatal("interrupt 应返回 true")
	}
	waitFor(t, func() bool { return inst.Status.Current().Kind == SubagentStatusInterrupted })
	if inst.IsClosed() {
		t.Fatal("interrupt 后实例不应关闭")
	}

	// interrupt 后 worker 仍可处理下一轮
	blockNext.Store(false)
	inst.Enqueue(UserInputOp{Query: "next", TaskID: "t-next"})
	st := waitStatusFinal(t, inst)
	if st.Kind != SubagentStatusCompleted {
		t.Fatalf("next turn status=%+v", st)
	}

	// Shutdown 处理取消当前轮并置 closed 状态、关闭通道
	blockNext.Store(true)
	inst.Enqueue(UserInputOp{Query: "shutdown-turn", TaskID: "t-shutdown"})
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown turn did not start")
	}
	inst.Shutdown("manual")
	status := inst.Status.Current()
	if status.Kind != SubagentStatusClosed || status.CloseReason == nil || *status.CloseReason != "manual" {
		t.Fatalf("shutdown status=%+v", status)
	}
	if !inst.IsClosed() {
		t.Fatal("关闭后 IsClosed 应为 true")
	}
	if inst.IsEvictable() || inst.HasPendingWork() || inst.HasActiveTurn() {
		t.Fatal("关闭后不应 pending/evictable/active")
	}
	// 重复 shutdown 幂等（worker 已退出，handleShutdown 的 closed 早退由新一轮 worker 触发）
	inst.StartWorker()
	inst.Enqueue(ShutdownOp{Reason: "again"})
	waitFor(t, func() bool {
		select {
		case <-inst.workerDone:
			return true
		default:
			return false
		}
	})
	if inst.Status.Current().CloseReason == nil || *inst.Status.Current().CloseReason != "manual" {
		t.Fatalf("重复关闭不应改写状态: %+v", inst.Status.Current())
	}
}

func TestInstance_取消无interrupt请求时停止worker(t *testing.T) {
	agent := &fakeStreamAgent{
		streamFn: func(context.Context, map[string]any) (<-chan stream.Schema, error) {
			return nil, context.Canceled
		},
	}
	inst, _ := newTestInstance(t, agent, nil)
	inst.Enqueue(UserInputOp{Query: "cancel", TaskID: "t-cancel"})
	waitFor(t, func() bool {
		select {
		case <-inst.workerDone:
			return true
		default:
			return false
		}
	})
	st := inst.Status.Current()
	if st.Kind != SubagentStatusInterrupted {
		t.Fatalf("status=%+v", st)
	}
	if inst.IsClosed() {
		t.Fatal("取消不应关闭实例")
	}
}

func TestInstance_状态回调失败停止worker(t *testing.T) {
	agent := &fakeStreamAgent{}
	inst, _ := newTestInstance(t, agent, func(p *SubagentInstanceParams) {
		p.OnStatusChanged = func(context.Context, SubagentStatus) error {
			return errors.New("callback failed")
		}
	})
	inst.Enqueue(UserInputOp{Query: "q", TaskID: "t-cb"})
	waitFor(t, func() bool {
		select {
		case <-inst.workerDone:
			return true
		default:
			return false
		}
	})
	if inst.Status.Current().Kind != SubagentStatusRunning {
		t.Fatalf("status=%+v", inst.Status.Current())
	}
	if len(agent.queryList()) != 0 {
		t.Fatal("状态回调失败不应启动轮次")
	}
}

// testOwnerSpan 观测根 span 测试替身（仅 IsRecording 为 true，其余方法经内嵌接口委托）。
type testOwnerSpan struct {
	trace.Span
}

// IsRecording 返回 true，模拟可记录 span。
func (*testOwnerSpan) IsRecording() bool { return true }

func TestInstance_观测根钩子与panic恢复(t *testing.T) {
	span := &testOwnerSpan{}
	var hookMu sync.Mutex
	var queriedParent string
	var registered, unregistered []string
	port := ObservabilityPort{
		GetRootSpan: func(parentSessionID string) trace.Span {
			hookMu.Lock()
			queriedParent = parentSessionID
			hookMu.Unlock()
			return span
		},
		RegisterRunRootSpan: func(root trace.Span, subagentID string) {
			hookMu.Lock()
			if root == span {
				registered = append(registered, subagentID)
			}
			hookMu.Unlock()
		},
		UnregisterRunRootSpan: func(root trace.Span, subagentID string) {
			hookMu.Lock()
			if root == span {
				unregistered = append(unregistered, subagentID)
			}
			hookMu.Unlock()
		},
	}
	inst, _ := newTestInstance(t, &fakeStreamAgent{}, func(p *SubagentInstanceParams) {
		p.Observability = port
	})
	inst.Enqueue(UserInputOp{Query: "q", TaskID: "t-obs"})
	if st := waitStatusFinal(t, inst); st.Kind != SubagentStatusCompleted {
		t.Fatalf("status=%+v", st)
	}
	waitFor(t, func() bool {
		hookMu.Lock()
		defer hookMu.Unlock()
		return len(unregistered) == 1
	})
	hookMu.Lock()
	if queriedParent != "parent-1" || len(registered) != 1 || registered[0] != "s1" || unregistered[0] != "s1" {
		hookMu.Unlock()
		t.Fatalf("parent=%q registered=%v unregistered=%v", queriedParent, registered, unregistered)
	}
	hookMu.Unlock()

	// 非可记录 span 不注册别名
	nonRecording := ObservabilityPort{
		GetRootSpan: func(string) trace.Span {
			return trace.SpanFromContext(context.Background())
		},
		RegisterRunRootSpan: func(trace.Span, string) {
			t.Error("非可记录 span 不应注册")
		},
		UnregisterRunRootSpan: func(trace.Span, string) {
			t.Error("非可记录 span 不应注销")
		},
	}
	instNR, _ := newTestInstance(t, &fakeStreamAgent{}, func(p *SubagentInstanceParams) {
		p.Observability = nonRecording
	})
	instNR.Enqueue(UserInputOp{Query: "q", TaskID: "t-obs-nr"})
	if st := waitStatusFinal(t, instNR); st.Kind != SubagentStatusCompleted {
		t.Fatalf("non-recording status=%+v", st)
	}

	// 注册/注销 panic 均被恢复
	panicPort := ObservabilityPort{
		GetRootSpan:           func(string) trace.Span { return span },
		RegisterRunRootSpan:   func(trace.Span, string) { panic("register boom") },
		UnregisterRunRootSpan: func(trace.Span, string) { panic("unregister boom") },
	}
	inst2, _ := newTestInstance(t, &fakeStreamAgent{}, func(p *SubagentInstanceParams) {
		p.Observability = panicPort
	})
	inst2.Enqueue(UserInputOp{Query: "q", TaskID: "t-panic"})
	if st := waitStatusFinal(t, inst2); st.Kind != SubagentStatusCompleted {
		t.Fatalf("panic hook should degrade: %+v", st)
	}
}

func TestInstance_操作队列与指针操作(t *testing.T) {
	q := newSubagentOpQueue()
	if !q.empty() {
		t.Fatal("新队列应为空")
	}
	q.put(UserInputOp{Query: "a", TaskID: "t1"})
	if q.empty() {
		t.Fatal("入队后非空")
	}
	op, ok := q.get(context.Background())
	if !ok || op.(UserInputOp).Query != "a" {
		t.Fatalf("get op=%v ok=%v", op, ok)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok := q.get(ctx); ok {
		t.Fatal("ctx 取消应返回 ok=false")
	}

	// 指针形态操作同样被 worker 识别
	agent := &fakeStreamAgent{}
	inst, _ := newTestInstance(t, agent, nil)
	inst.Enqueue(&UserInputOp{Query: "ptr", TaskID: "t-ptr"})
	if st := waitStatusFinal(t, inst); st.Kind != SubagentStatusCompleted {
		t.Fatalf("ptr user op status=%+v", st)
	}
	inst.StartWorker()
	inst.Enqueue(&ShutdownOp{Reason: "ptr-close"})
	waitFor(t, func() bool { return inst.IsClosed() })
}

func TestInstance_清理错误不覆盖结果(t *testing.T) {
	agent := &fakeStreamAgent{
		prepareErr: errors.New("prepare failed"),
	}
	inst, _ := newTestInstance(t, agent, nil)
	inst.Enqueue(UserInputOp{Query: "q", TaskID: "t-prep"})
	st := waitStatusFinal(t, inst)
	if st.Kind != SubagentStatusErrored || st.Message == nil || *st.Message != "prepare failed" {
		t.Fatalf("status=%+v", st)
	}
	waitFor(t, func() bool {
		agent.mu.Lock()
		defer agent.mu.Unlock()
		return agent.cleanupCalls == 1
	})

	cleanupErrAgent := &fakeStreamAgent{cleanupErr: errors.New("cleanup failed")}
	inst2, _ := newTestInstance(t, cleanupErrAgent, nil)
	inst2.Enqueue(UserInputOp{Query: "q", TaskID: "t-clean"})
	st2 := waitStatusFinal(t, inst2)
	if st2.Kind != SubagentStatusCompleted {
		t.Fatalf("cleanup error 不应覆盖结果: %+v", st2)
	}
}

func TestInstance_流回调与流结束回调错误(t *testing.T) {
	agent := &fakeStreamAgent{
		streamFn: func(context.Context, map[string]any) (<-chan stream.Schema, error) {
			return closedChunkStream(stream.OutputSchema{Type: "llm_output", Payload: map[string]any{"content": "x"}}), nil
		},
	}
	inst, _ := newTestInstance(t, agent, func(p *SubagentInstanceParams) {
		p.OnChunk = func(context.Context, any) error { return errors.New("chunk callback failed") }
	})
	inst.Enqueue(UserInputOp{Query: "q", TaskID: "t-chunkcb"})
	st := waitStatusFinal(t, inst)
	if st.Kind != SubagentStatusErrored || st.Message == nil || *st.Message != "chunk callback failed" {
		t.Fatalf("status=%+v", st)
	}

	agent2 := &fakeStreamAgent{}
	inst2, _ := newTestInstance(t, agent2, func(p *SubagentInstanceParams) {
		p.OnTurnStreamEnd = func(context.Context, UserInputOp, *TurnOutputAggregator) error {
			return errors.New("stream end failed")
		}
	})
	inst2.Enqueue(UserInputOp{Query: "q", TaskID: "t-strend"})
	st2 := waitStatusFinal(t, inst2)
	if st2.Kind != SubagentStatusErrored || st2.Message == nil || *st2.Message != "stream end failed" {
		t.Fatalf("status=%+v", st2)
	}

	agent3 := &fakeStreamAgent{
		prepareErr: nil,
	}
	inst3, _ := newTestInstance(t, agent3, func(p *SubagentInstanceParams) {
		p.OnTurnStart = func(context.Context, sessioninterfaces.SessionFacade) error { return errors.New("turn start failed") }
	})
	inst3.Enqueue(UserInputOp{Query: "q", TaskID: "t-start"})
	if st3 := waitStatusFinal(t, inst3); st3.Kind != SubagentStatusErrored || st3.Message == nil || *st3.Message != "turn start failed" {
		t.Fatalf("status=%+v", st3)
	}
}
