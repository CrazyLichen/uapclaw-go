package subagent_runtime

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	sessioninterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	executionsubject "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/execution_subject"
	subagentlifecycle "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/subagent_lifecycle"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SubagentInstanceParams SubagentInstance 构造参数。
// Python: SubagentInstance.__init__ (instance.py:49-105) 的关键字参数。
type SubagentInstanceParams struct {
	// SubagentID 子代理标识
	SubagentID string
	// SubagentType 子代理类型
	SubagentType string
	// DisplayName 展示名称
	DisplayName string
	// Role 角色描述
	Role string
	// ParentSessionID 父会话标识
	ParentSessionID string
	// ParentSubjectID 父执行主体标识（空串缺省 "main"）
	ParentSubjectID string
	// Agent 子代理执行体（支持 Stream/Invoke 的 DeepAgent 或测试替身）
	Agent any
	// SessionFactory 每轮创建子会话的工厂
	SessionFactory func() any
	// RunningSemaphore 运行并发信号量（缓冲 channel，容量 max_concurrent_running）
	RunningSemaphore chan struct{}
	// OnChunk 每消费一个流 chunk 后的回调（可空）
	OnChunk func(ctx context.Context, chunk any) error
	// TurnTimeoutS 单轮超时秒数（nil 表示不超时）
	TurnTimeoutS *float64
	// IncludeParentSessionID 流输入是否携带 parent_session_id
	IncludeParentSessionID bool
	// OnTurnStart 每轮开始回调（可空）
	OnTurnStart func(ctx context.Context, session any) error
	// OnTurnFinished 每轮收尾回调（可空）
	OnTurnFinished func(ctx context.Context, session any, succeeded bool) error
	// OnStatusChanged 状态变更回调（可空）
	OnStatusChanged func(ctx context.Context, status SubagentStatus) error
	// OnTurnStreamStart 转写流开始回调（可空）
	OnTurnStreamStart func(ctx context.Context, op UserInputOp) error
	// OnTurnStreamEnd 转写流结束回调（可空）
	OnTurnStreamEnd func(ctx context.Context, op UserInputOp, aggregator *TurnOutputAggregator) error
}

// SubagentInstance 单个活子代理实例，持有一个串行 worker 与每轮会话工厂。
// Python: SubagentInstance (instance.py:46)
type SubagentInstance struct {
	// SubagentID 子代理标识
	SubagentID string
	// SubagentType 子代理类型
	SubagentType string
	// DisplayName 展示名称
	DisplayName string
	// Role 角色描述
	Role string
	// ParentSessionID 父会话标识
	ParentSessionID string
	// ExecutionSubject 本实例执行主体（subagent:<id>）
	ExecutionSubject executionsubject.ExecutionSubject
	// Status 状态发布/订阅通道
	Status *StatusChannel

	// mu 保护以下可变字段（Go 并发需锁，偏差 D-25.8a-7）
	mu sync.Mutex
	// lastOutput 最近一轮成功输出（可空）
	lastOutput *string
	// lastTaskID 最近一轮成功任务标识（可空）
	lastTaskID *string
	// currentTaskID 当前轮任务标识（可空）
	currentTaskID *string
	// agent 子代理执行体
	agent any
	// sessionFactory 每轮会话工厂
	sessionFactory func() any
	// onChunk 流 chunk 回调
	onChunk func(ctx context.Context, chunk any) error
	// turnTimeoutS 单轮超时秒数（nil 不超时）
	turnTimeoutS *float64
	// includeParentSessionID 是否在输入中携带 parent_session_id
	includeParentSessionID bool
	// onTurnStart 每轮开始回调
	onTurnStart func(ctx context.Context, session any) error
	// onTurnFinished 每轮收尾回调
	onTurnFinished func(ctx context.Context, session any, succeeded bool) error
	// onStatusChanged 状态变更回调
	onStatusChanged func(ctx context.Context, status SubagentStatus) error
	// onTurnStreamStart 转写流开始回调
	onTurnStreamStart func(ctx context.Context, op UserInputOp) error
	// onTurnStreamEnd 转写流结束回调
	onTurnStreamEnd func(ctx context.Context, op UserInputOp, aggregator *TurnOutputAggregator) error
	// ops 无界串行操作队列（对齐 asyncio.Queue()）
	ops *subagentOpQueue
	// workerDone worker 退出信号（nil 表示未启动）
	workerDone chan struct{}
	// currentRun 当前执行中的轮次（可空）
	currentRun *subagentTurnRun
	// turnClaimed 是否已认领轮次（等待信号量阶段也为 true）
	turnClaimed bool
	// runningSemaphore 运行并发信号量
	runningSemaphore chan struct{}
	// interruptRequested 当前轮是否由 interrupt() 请求取消
	interruptRequested bool
	// closed 实例是否已关闭
	closed bool
}

// subagentTurnRun 一次执行中的轮次任务句柄。
type subagentTurnRun struct {
	// cancel 取消本轮上下文
	cancel context.CancelFunc
	// done 本轮执行结束信号（含 finalize 收尾）
	done chan struct{}
}

// subagentOpQueue 带锁无界串行操作队列。
// Python: asyncio.Queue[SubagentOp]（无界）；Go 以 mutex + slice + 广播 chan 等价实现。
type subagentOpQueue struct {
	// mu 保护 items/closed/notify
	mu sync.Mutex
	// items 待消费操作
	items []SubagentOp
	// notify 广播通知通道（每次入队换新并关闭旧通道）
	notify chan struct{}
}

// subagentStreamer 子代理流式执行体可选能力。
// Python: agent.stream(inputs, session=session)
type subagentStreamer interface {
	Stream(ctx context.Context, inputs map[string]any, opts ...agentinterfaces.AgentOption) (<-chan stream.Schema, error)
}

// subagentInvoker 子代理非流式执行体可选能力（无 Stream 时回落）。
// Python: agent.invoke(inputs, session=session)
type subagentInvoker interface {
	Invoke(ctx context.Context, inputs map[string]any, opts ...agentinterfaces.AgentOption) (map[string]any, error)
}

// ──────────────────────────── 全局变量 ────────────────────────────

// errTurnCancelled 外部取消（非 interrupt 请求）导致 worker 退出的哨兵错误。
var errTurnCancelled = errors.New("subagent turn cancelled")

// observabilityRegisterOwnerHook 观测根别名注册钩子。
// Python: instance.py:292-308 内延迟 import harness/observability.span_context；
// Go 因 subagent_runtime ← tools/subagent ← harness/rails ← observability 的
// 反向依赖无法直接 import，由 harness 包经 SetObservabilityOwnerHooks 注入
// （未注入时等价 Python try 失败路径：返回 nil）。
var observabilityRegisterOwnerHook func(parentSessionID, subagentID string) any

// observabilityUnregisterOwnerHook 观测根别名注销钩子。
var observabilityUnregisterOwnerHook func(ownerRoot any, subagentID string)

// observabilityHooksMu 保护观测钩子变量的并发读写（Go 并发偏差 D-25.8a-7）。
var observabilityHooksMu sync.RWMutex

// ──────────────────────────── 导出函数 ────────────────────────────

// NewSubagentInstance 创建子代理实例（不启动 worker）。
// Python: SubagentInstance.__init__ (instance.py:49)
func NewSubagentInstance(params SubagentInstanceParams) *SubagentInstance {
	parentSubjectID := params.ParentSubjectID
	if parentSubjectID == "" {
		parentSubjectID = "main"
	}
	var turnTimeout *float64
	if params.TurnTimeoutS != nil {
		v := *params.TurnTimeoutS
		turnTimeout = &v
	}
	return &SubagentInstance{
		SubagentID:      params.SubagentID,
		SubagentType:    params.SubagentType,
		DisplayName:     params.DisplayName,
		Role:            params.Role,
		ParentSessionID: params.ParentSessionID,
		ExecutionSubject: executionsubject.ExecutionSubject{
			SubjectID:       "subagent:" + params.SubagentID,
			DisplayName:     params.DisplayName,
			Kind:            "subagent",
			ParentSubjectID: parentSubjectID,
			SessionID:       params.SubagentID,
		},
		Status: NewStatusChannel(nil),
		agent:  params.Agent,

		sessionFactory:         params.SessionFactory,
		onChunk:                params.OnChunk,
		turnTimeoutS:           turnTimeout,
		includeParentSessionID: params.IncludeParentSessionID,
		onTurnStart:            params.OnTurnStart,
		onTurnFinished:         params.OnTurnFinished,
		onStatusChanged:        params.OnStatusChanged,
		onTurnStreamStart:      params.OnTurnStreamStart,
		onTurnStreamEnd:        params.OnTurnStreamEnd,
		ops:                    newSubagentOpQueue(),
		runningSemaphore:       params.RunningSemaphore,
	}
}

// SetObservabilityOwnerHooks 注入观测根别名注册/注销钩子（由 harness 包装配调用）。
func SetObservabilityOwnerHooks(
	register func(parentSessionID, subagentID string) any,
	unregister func(ownerRoot any, subagentID string),
) {
	observabilityHooksMu.Lock()
	observabilityRegisterOwnerHook = register
	observabilityUnregisterOwnerHook = unregister
	observabilityHooksMu.Unlock()
}

// AgentStatus 返回当前代理状态快照。
// Python: SubagentInstance.agent_status (instance.py:107)
func (i *SubagentInstance) AgentStatus() SubagentStatus {
	return i.Status.Current()
}

// Revision 返回当前状态修订号。
// Python: SubagentInstance.revision (instance.py:110)
func (i *SubagentInstance) Revision() int {
	return i.Status.Version()
}

// SubscribeStatus 创建状态订阅端。
// Python: SubagentInstance.subscribe_status (instance.py:113)
func (i *SubagentInstance) SubscribeStatus() *StatusReceiver {
	return i.Status.Subscribe()
}

// Enqueue 入队操作（无界、不阻塞）。
// Python: SubagentInstance.enqueue (instance.py:116)
func (i *SubagentInstance) Enqueue(op SubagentOp) {
	i.ops.put(op)
}

// Interrupt 取消当前执行中的轮次并等待其结束；无活动轮次返回 false。
// Python: SubagentInstance.interrupt (instance.py:119)
func (i *SubagentInstance) Interrupt() bool {
	i.mu.Lock()
	run := i.currentRun
	if run == nil || run.finished() {
		i.mu.Unlock()
		return false
	}
	i.interruptRequested = true
	i.mu.Unlock()
	run.cancel()
	<-run.done
	return true
}

// StartWorker 启动常驻串行 worker（已运行或已结束时按 Python 语义重启）。
// Python: SubagentInstance.start_worker (instance.py:128)
func (i *SubagentInstance) StartWorker() {
	i.mu.Lock()
	if i.workerDone != nil {
		select {
		case <-i.workerDone:
		default:
			i.mu.Unlock()
			return
		}
	}
	done := make(chan struct{})
	i.workerDone = done
	i.mu.Unlock()
	go func() {
		defer close(done)
		i.workerMain()
	}()
}

// Shutdown 请求中断当前轮、入队 ShutdownOp 并等待 worker 退出。
// Python: SubagentInstance.shutdown (instance.py:132)
func (i *SubagentInstance) Shutdown(reason string) {
	i.Interrupt()
	i.Enqueue(ShutdownOp{Reason: reason})
	i.mu.Lock()
	done := i.workerDone
	i.mu.Unlock()
	if done != nil {
		<-done
	}
}

// IsEvictable 判断实例当前是否可被 LRU 驱逐。
// Python: SubagentInstance.is_evictable (instance.py:138)
func (i *SubagentInstance) IsEvictable() bool {
	i.mu.Lock()
	closed := i.closed
	run := i.currentRun
	i.mu.Unlock()
	if closed {
		return false
	}
	kind := i.Status.Current().Kind
	if kind == SubagentStatusRunning {
		return false
	}
	if run != nil && !run.finished() {
		if kind == SubagentStatusRunning || kind == SubagentStatusPendingInit {
			return false
		}
	}
	return i.ops.empty()
}

// IsClosed 实例是否已关闭。
// Python: SubagentInstance.is_closed (instance.py:149)
func (i *SubagentInstance) IsClosed() bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.closed
}

// HasPendingWork 是否仍有进行中或已排队的工作。
// Python: SubagentInstance.has_pending_work (instance.py:152)
func (i *SubagentInstance) HasPendingWork() bool {
	i.mu.Lock()
	closed := i.closed
	run := i.currentRun
	i.mu.Unlock()
	if closed {
		return false
	}
	if !i.ops.empty() {
		return true
	}
	if run != nil && !run.finished() {
		return true
	}
	kind := i.Status.Current().Kind
	return kind == SubagentStatusPendingInit || kind == SubagentStatusRunning
}

// HasActiveTurn 是否有用户输入轮次已认领、排队或正在执行。
// Python: SubagentInstance.has_active_turn (instance.py:164)
func (i *SubagentInstance) HasActiveTurn() bool {
	i.mu.Lock()
	claimed := i.turnClaimed
	run := i.currentRun
	i.mu.Unlock()
	if claimed || !i.ops.empty() {
		return true
	}
	return run != nil && !run.finished()
}

// CurrentTaskID 返回当前轮任务标识（无则空串）。
// Python: SubagentInstance.current_task_id (instance.py:86)
func (i *SubagentInstance) CurrentTaskID() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return stringValueOrEmpty(i.currentTaskID)
}

// LastTaskID 返回最近成功轮次的任务标识（无则空串）。
// Python: SubagentInstance.last_task_id (instance.py:85)
func (i *SubagentInstance) LastTaskID() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return stringValueOrEmpty(i.lastTaskID)
}

// LastOutput 返回最近成功轮次的输出文本（无则空串）。
// Python: SubagentInstance.last_output (instance.py:84)
func (i *SubagentInstance) LastOutput() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return stringValueOrEmpty(i.lastOutput)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// finished 轮次是否已结束。
func (r *subagentTurnRun) finished() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

// newSubagentOpQueue 创建无界操作队列。
func newSubagentOpQueue() *subagentOpQueue {
	return &subagentOpQueue{notify: make(chan struct{})}
}

// put 入队（永不阻塞）。
func (q *subagentOpQueue) put(op SubagentOp) {
	q.mu.Lock()
	q.items = append(q.items, op)
	old := q.notify
	q.notify = make(chan struct{})
	q.mu.Unlock()
	close(old)
}

// empty 队列是否为空。
func (q *subagentOpQueue) empty() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.items) == 0
}

// get 取队首操作；为空时等待入队或 ctx 取消。
func (q *subagentOpQueue) get(ctx context.Context) (SubagentOp, bool) {
	for {
		q.mu.Lock()
		if len(q.items) > 0 {
			op := q.items[0]
			q.items = q.items[1:]
			q.mu.Unlock()
			return op, true
		}
		wait := q.notify
		q.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, false
		case <-wait:
		}
	}
}

// stringValueOrEmpty 未导出字符串指针转字符串（nil 返回空串）。
func stringValueOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// closeSessionQuietly 安静关闭会话流（无 close_stream 或失败不抛出）。
// Python: _close_session_quietly (instance.py:30)
func closeSessionQuietly(session any) {
	if session == nil {
		return
	}
	closer, ok := session.(interface{ CloseStream() error })
	if !ok {
		return
	}
	if err := closer.CloseStream(); err != nil {
		logger.Debug(logComponent).Err(err).
			Msg("Failed to close subagent session stream quietly")
	}
}

// setStatus 发布状态并触发回调。
// Python: SubagentInstance._set_status (instance.py:171)
func (i *SubagentInstance) setStatus(ctx context.Context, status SubagentStatus) error {
	if i.onStatusChanged == nil {
		i.Status.Set(status)
		return nil
	}
	return i.Status.setWithCallback(status, func() error {
		return i.onStatusChanged(ctx, status)
	})
}

// workerMain 常驻串行消费操作队列。
// Python: SubagentInstance._worker_main (instance.py:176)
func (i *SubagentInstance) workerMain() {
	for {
		op, ok := i.ops.get(context.Background())
		if !ok {
			return
		}
		switch o := op.(type) {
		case ShutdownOp:
			i.handleShutdown(o.Reason)
			return
		case *ShutdownOp:
			if o != nil {
				i.handleShutdown(o.Reason)
				return
			}
		case UserInputOp:
			if err := i.handleUserInput(o); err != nil {
				if errors.Is(err, errTurnCancelled) {
					return
				}
				logger.Warn(logComponent).Err(err).
					Str("subagent_id", i.SubagentID).
					Msg("[SubagentInstance] worker stopped")
				return
			}
		case *UserInputOp:
			if o != nil {
				if err := i.handleUserInput(*o); err != nil {
					if errors.Is(err, errTurnCancelled) {
						return
					}
					logger.Warn(logComponent).Err(err).
						Str("subagent_id", i.SubagentID).
						Msg("[SubagentInstance] worker stopped")
					return
				}
			}
		}
	}
}

// handleUserInput 处理一轮用户输入：取信号量、运行、超时/取消映射。
// Python: SubagentInstance._handle_user_input (instance.py:187)
func (i *SubagentInstance) handleUserInput(op UserInputOp) error {
	// 等待共享并发槽前先认领轮次：此间操作已出队且 current_run 尚未创建，
	// 仅凭 queued/current_run 两个信号会误判实例空闲。
	i.mu.Lock()
	i.turnClaimed = true
	taskID := op.TaskID
	i.currentTaskID = &taskID
	i.mu.Unlock()

	defer func() {
		i.mu.Lock()
		i.turnClaimed = false
		i.mu.Unlock()
	}()

	if i.runningSemaphore != nil {
		i.runningSemaphore <- struct{}{}
		defer func() { <-i.runningSemaphore }()
	}

	i.mu.Lock()
	i.interruptRequested = false
	i.mu.Unlock()
	if err := i.setStatus(context.Background(), RunningStatus()); err != nil {
		return err
	}

	turnCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	run := &subagentTurnRun{cancel: cancel, done: make(chan struct{})}
	i.mu.Lock()
	i.currentRun = run
	i.mu.Unlock()

	resultCh := make(chan error, 1)
	go func() {
		defer close(run.done)
		resultCh <- i.runOneTurn(turnCtx, op)
	}()

	timeoutS := 0.0
	if i.turnTimeoutS != nil {
		timeoutS = *i.turnTimeoutS
	}
	var runErr error
	timedOut := false
	if timeoutS > 0 {
		timer := time.NewTimer(time.Duration(timeoutS * float64(time.Second)))
		select {
		case runErr = <-resultCh:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		case <-timer.C:
			timedOut = true
			cancel()
			<-resultCh
			runErr = nil
		}
	} else {
		runErr = <-resultCh
	}

	i.mu.Lock()
	i.currentRun = nil
	i.mu.Unlock()

	if timedOut || errors.Is(runErr, context.DeadlineExceeded) {
		i.onTurnTimeout()
	} else if errors.Is(runErr, context.Canceled) {
		if i.onTurnCancelled() {
			return errTurnCancelled
		}
	} else if runErr != nil {
		logger.Warn(logComponent).Err(runErr).
			Str("subagent_id", i.SubagentID).
			Msg("[SubagentInstance] turn failed")
		if !i.Status.Current().IsFinal() {
			if err := i.setStatus(context.Background(), ErroredStatus(runErr.Error(), nil)); err != nil {
				logger.Warn(logComponent).Err(err).
					Msg("[SubagentInstance] set errored status failed")
			}
		}
	}
	return nil
}

// onTurnTimeout 处理轮次超时（非终态则置 errored/TIMEOUT）。
// Python: SubagentInstance._on_turn_timeout (instance.py:221)
func (i *SubagentInstance) onTurnTimeout() {
	if !i.Status.Current().IsFinal() {
		code := "TIMEOUT"
		if err := i.setStatus(context.Background(), ErroredStatus("turn timeout", &code)); err != nil {
			logger.Warn(logComponent).Err(err).Msg("[SubagentInstance] set timeout status failed")
		}
	}
}

// onTurnCancelled 处理轮次取消；返回 true 表示需把取消继续上抛（停止 worker）。
// Python: SubagentInstance._on_turn_cancelled (instance.py:227)
func (i *SubagentInstance) onTurnCancelled() bool {
	if !i.Status.Current().IsFinal() {
		if err := i.setStatus(context.Background(), InterruptedStatus()); err != nil {
			logger.Warn(logComponent).Err(err).Msg("[SubagentInstance] set interrupted status failed")
		}
	}
	i.mu.Lock()
	requested := i.interruptRequested
	if requested {
		i.interruptRequested = false
	}
	run := i.currentRun
	i.mu.Unlock()
	if requested {
		return false
	}
	if run != nil && !run.finished() {
		run.cancel()
	}
	return true
}

// buildStreamInputs 构建本轮子代理流输入。
// Python: SubagentInstance._build_stream_inputs (instance.py:240)
func (i *SubagentInstance) buildStreamInputs(op UserInputOp) map[string]any {
	inputs := map[string]any{
		"query":           op.Query,
		"conversation_id": i.SubagentID,
	}
	if i.includeParentSessionID {
		inputs["parent_session_id"] = i.ParentSessionID
	}
	return inputs
}

// runOneTurn 执行一轮子代理推理、流消费、终态落定与 finalize 收尾。
// Python: SubagentInstance._run_one_turn (instance.py:249)
func (i *SubagentInstance) runOneTurn(ctx context.Context, op UserInputOp) (retErr error) {
	var session any
	if i.sessionFactory != nil {
		session = i.sessionFactory()
	}
	aggregator := NewTurnOutputAggregator()
	succeeded := false
	ownerRoot := i.registerObservabilityOwner()
	defer i.unregisterObservabilityOwner(ownerRoot)

	ctx = executionsubject.WithExecutionSubject(ctx, i.ExecutionSubject)

	// 对应内层 try/finally：先执行异常映射（下面 defer），再 finalize 收尾
	defer func() {
		i.finalizeTurn(session, succeeded)
	}()
	defer func() {
		if retErr == nil {
			return
		}
		if errors.Is(retErr, context.Canceled) {
			return
		}
		var baseErr *exception.BaseError
		if errors.As(retErr, &baseErr) {
			code := baseErr.Status().Name()
			if err := i.setStatus(context.Background(), ErroredStatus(baseErr.Error(), &code)); err != nil {
				logger.Warn(logComponent).Err(err).
					Msg("[SubagentInstance] set errored status failed")
			}
			return
		}
		if err := i.setStatus(context.Background(), ErroredStatus(retErr.Error(), nil)); err != nil {
			logger.Warn(logComponent).Err(err).
				Msg("[SubagentInstance] set errored status failed")
		}
	}()

	if session == nil {
		return fmt.Errorf("subagent session is nil")
	}
	preRunner, ok := session.(interface {
		PreRun(ctx context.Context, inputs ...map[string]any) error
	})
	if !ok {
		return fmt.Errorf("subagent session does not support pre_run")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := preRunner.PreRun(ctx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := subagentlifecycle.PrepareSubagentTaskResources(ctx, i.agent); err != nil {
		return err
	}
	if i.onTurnStart != nil {
		if err := i.onTurnStart(ctx, session); err != nil {
			return err
		}
	}
	if i.onTurnStreamStart != nil {
		if err := i.onTurnStreamStart(ctx, op); err != nil {
			return err
		}
	}
	inputs := i.buildStreamInputs(op)

	opts := make([]agentinterfaces.AgentOption, 0, 1)
	if facade, ok := session.(sessioninterfaces.SessionFacade); ok {
		opts = append(opts, agentinterfaces.WithSession(facade))
	}
	if streamer, ok := i.agent.(subagentStreamer); ok {
		streamCtx, streamCancel := context.WithCancel(ctx)
		defer streamCancel()
		ch, err := streamer.Stream(streamCtx, inputs, opts...)
		if err != nil {
			return err
		}
		for chunk := range ch {
			if err := ctx.Err(); err != nil {
				return err
			}
			aggregator.Consume(chunk)
			if i.onChunk != nil {
				if err := i.onChunk(ctx, chunk); err != nil {
					return err
				}
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	} else if invoker, ok := i.agent.(subagentInvoker); ok {
		if err := ctx.Err(); err != nil {
			return err
		}
		result, err := invoker.Invoke(ctx, inputs, opts...)
		if err != nil {
			return err
		}
		chunk := stream.OutputSchema{Type: "answer", Index: 0, Payload: result}
		aggregator.Consume(chunk)
		if i.onChunk != nil {
			if err := i.onChunk(ctx, chunk); err != nil {
				return err
			}
		}
	} else {
		return fmt.Errorf("subagent agent does not support stream or invoke")
	}

	// 先排空轮次尾部再落终态：终态同时是轮次结束信号，其后不得再发射事件。
	if i.onTurnStreamEnd != nil {
		if err := i.onTurnStreamEnd(ctx, op, aggregator); err != nil {
			return err
		}
	}
	if err := i.settleTurn(ctx, op, aggregator); err != nil {
		return err
	}
	succeeded = !aggregator.IsError() && i.Status.Current().Kind == SubagentStatusCompleted
	return nil
}

// registerObservabilityOwner 把父运行根 span 别名到本子代理的隔离会话。
// Python: SubagentInstance._register_observability_owner (instance.py:292)
func (i *SubagentInstance) registerObservabilityOwner() any {
	observabilityHooksMu.RLock()
	register := observabilityRegisterOwnerHook
	observabilityHooksMu.RUnlock()
	if register == nil {
		return nil
	}
	var ownerRoot any
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				logger.Debug(logComponent).Any("error", rec).
					Msg("[SubagentInstance] Failed to bind observability owner")
				ownerRoot = nil
			}
		}()
		ownerRoot = register(i.ParentSessionID, i.SubagentID)
	}()
	return ownerRoot
}

// unregisterObservabilityOwner 移除子会话的根 span 别名。
// Python: SubagentInstance._unregister_observability_owner (instance.py:310)
func (i *SubagentInstance) unregisterObservabilityOwner(ownerRoot any) {
	if ownerRoot == nil {
		return
	}
	observabilityHooksMu.RLock()
	unregister := observabilityUnregisterOwnerHook
	observabilityHooksMu.RUnlock()
	if unregister == nil {
		return
	}
	defer func() {
		if rec := recover(); rec != nil {
			logger.Debug(logComponent).Any("error", rec).
				Msg("[SubagentInstance] Failed to unbind observability owner")
		}
	}()
	unregister(ownerRoot, i.SubagentID)
}

// settleTurn 根据聚合结果落定轮次终态。
// Python: SubagentInstance._settle_turn (instance.py:324)
func (i *SubagentInstance) settleTurn(ctx context.Context, op UserInputOp, aggregator *TurnOutputAggregator) error {
	output := aggregator.Output()
	if aggregator.IsError() {
		msg := output
		if msg == "" {
			msg = "subagent stream reported error"
		}
		return i.setStatus(ctx, ErroredStatus(msg, nil))
	}
	i.mu.Lock()
	out := output
	i.lastOutput = &out
	taskID := op.TaskID
	i.lastTaskID = &taskID
	i.mu.Unlock()
	return i.setStatus(ctx, CompletedStatus(&output))
}

// finalizeTurn 以独立 goroutine 执行收尾并等待完成（屏蔽取消语义）。
// Python: SubagentInstance._finalize_turn (instance.py:335)
func (i *SubagentInstance) finalizeTurn(session any, succeeded bool) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		i.finalizeTurnInner(session, succeeded)
	}()
	<-done
}

// finalizeTurnInner 清理任务资源、安静关闭会话并触发轮次结束回调。
// Python: SubagentInstance._finalize_turn_inner (instance.py:342)
func (i *SubagentInstance) finalizeTurnInner(session any, succeeded bool) {
	subagentlifecycle.CleanupSubagentTaskResources(context.Background(), i.agent)
	closeSessionQuietly(session)
	if i.onTurnFinished != nil {
		if err := i.onTurnFinished(context.Background(), session, succeeded); err != nil {
			logger.Warn(logComponent).Err(err).
				Msg("[SubagentInstance] on_turn_finished failed")
		}
	}
}

// handleShutdown 关闭实例：取消在跑轮次、置 closed 状态并关闭状态通道。
// Python: SubagentInstance._handle_shutdown (instance.py:348)
func (i *SubagentInstance) handleShutdown(reason string) {
	i.mu.Lock()
	if i.closed {
		i.mu.Unlock()
		return
	}
	run := i.currentRun
	if run != nil && !run.finished() {
		i.interruptRequested = true
		i.mu.Unlock()
		run.cancel()
		<-run.done
	} else {
		i.mu.Unlock()
	}
	if err := i.setStatus(context.Background(), ClosedStatus(reason)); err != nil {
		logger.Warn(logComponent).Err(err).Msg("[SubagentInstance] set closed status failed")
	}
	i.Status.Close()
	i.mu.Lock()
	i.closed = true
	i.mu.Unlock()
}
