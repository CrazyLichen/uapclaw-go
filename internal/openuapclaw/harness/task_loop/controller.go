package task_loop

import (
	"context"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/controller"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/controller/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
)

// ──────────────────────────── 结构体 ────────────────────────────

// interactionQueuesProvider 类型断言接口，用于从 EventHandler 获取 LoopQueues。
// Python: getattr(handler, "interaction_queues", None)
// ⤴️ 9.6 回填：TaskLoopEventHandler 已实现此接口。
type interactionQueuesProvider interface {
	InteractionQueues() *LoopQueues
}

// TaskLoopController 任务循环控制器，嵌入 Controller 并扩展轮次管理能力。
// 封装轮次提交/等待/完成、follow-up 队列操作和循环退出逻辑，
// 是 DeepAgent 外层循环的"方向盘"。
// Python: TaskLoopController(Controller)
type TaskLoopController struct {
	*controller.Controller
}

// roundOptions 选项收集结果
type roundOptions struct {
	// taskID 调用方指定的调度任务标识
	taskID string
	// turnNumber 本轮所属成员 turn 号（0 表示未设置）
	turnNumber int
	// resumeContinuation 本轮是否在既有上下文上续跑
	resumeContinuation bool
	// inputParts 本轮原始输入批次（未 join），供 ON_USER_MESSAGE rails 看到接缝
	inputParts []string
	// extraMeta 附加任务元数据（随 event metadata 过队列，executor 侧读取）。
	// 23.8：_multimodal_image_files 借此跨队列传递（ctx 不跨队列边界）。
	extraMeta map[string]any
}

// ──────────────────────────── 枚举 ────────────────────────────
// RoundOption SubmitRound 的 keyword-only 参数。
// Python: submit_round 的 `*` 之后参数（task_id / turn_number / resume_continuation）
type RoundOption func(*roundOptions)

// ──────────────────────────── 全局变量 ────────────────────────────
// 确保 TaskLoopController 满足 ControllerInterface
// _ 编译时验证 TaskLoopController 满足 ControllerInterface 接口
var _ controller.ControllerInterface = (*TaskLoopController)(nil)

// ──────────────────────────── 导出函数 ────────────────────────────
// WithRoundMetadata 附加任务元数据。
// Python: submit_round 的 kwargs 由 task loop task 继承（contextvar 语义的
// Go 等价——队列边界不透传 ctx，改以 metadata 载体）。
func WithRoundMetadata(meta map[string]any) RoundOption {
	return func(ro *roundOptions) { ro.extraMeta = meta }
}

// WithTurnNumber 设置本轮成员 turn 号。
// Python: submit_round(turn_number=...)
func WithTurnNumber(n int) RoundOption {
	return func(o *roundOptions) { o.turnNumber = n }
}

// WithResumeContinuation 标记本轮为续跑轮。
// Python: submit_round(resume_continuation=True)
func WithResumeContinuation(v bool) RoundOption {
	return func(o *roundOptions) { o.resumeContinuation = v }
}

// WithInputParts 携带本轮原始输入批次（未 join）。
// Python: InputEvent 的多条 TextDataFrame（executor 据此还原 _input_parts）
func WithInputParts(parts []string) RoundOption {
	return func(o *roundOptions) { o.inputParts = parts }
}

// NewTaskLoopController 创建任务循环控制器。
// 必须随后调用 Init() 完成初始化（与 Controller 相同）。
// Python: TaskLoopController.__init__
func NewTaskLoopController() *TaskLoopController {
	return &TaskLoopController{
		Controller: controller.NewController(),
	}
}

// SubmitRound 提交一轮任务：prepare_round → 构建 InputEvent → 注入元数据 → 发布。
// runKind 为运行模式（normal/heartbeat/cron），零值空串表示未设置。
// runContext 为结构化运行时上下文（心跳等场景），nil 表示无上下文。
// Python: TaskLoopController.submit_round
// [Go 扩展] isStreaming 参数：Python 中 _streaming=True 在 executor 内硬编码，
// Go 特有此参数用于区分 invoke(非流式) / stream(流式) 调用模式，
// 因为 Go 的 buffered channel 需要显式区分以避免阻塞。
func (tc *TaskLoopController) SubmitRound(
	ctx context.Context,
	sess *session.Session,
	query string,
	isFollowUp bool,
	isStreaming bool,
	runKind agentinterfaces.RunKind,
	runContext *agentinterfaces.RunContext,
	opts ...RoundOption,
) error {
	handler := tc.EventHandler()
	if handler == nil {
		logger.Error(logComponent).Msg("SubmitRound: EventHandler is nil")
		return nil
	}

	roundID := handler.PrepareRound()

	event, err := schema.FromUserInput(query)
	if err != nil {
		logger.Error(logComponent).Err(err).Str("query", query).Msg("SubmitRound: failed to build InputEvent")
		return err
	}

	meta := event.GetMetadata()
	if meta == nil {
		meta = make(map[string]any)
	}
	meta["_handler_round_id"] = roundID
	if isFollowUp {
		meta["is_follow_up"] = true
	}
	// Python: _streaming=True 传递给 executor
	// Python 中始终为 True（unbounded queue 不阻塞），
	// Go 中按需区分（buffered channel 需要区分以避免阻塞）
	meta["_streaming"] = isStreaming
	if runKind != "" {
		meta["run_kind"] = string(runKind)
	}
	if runContext != nil {
		meta["run_context"] = runContext
	}
	ro := roundOptions{}
	for _, opt := range opts {
		opt(&ro)
	}
	if ro.taskID != "" {
		// Python: if task_id is not None: event.metadata["task_id"] = task_id
		meta["task_id"] = ro.taskID
	}
	if ro.turnNumber > 0 {
		// Python: event.metadata["_turn_number"] = turn_number
		meta["_turn_number"] = ro.turnNumber
	}
	if ro.resumeContinuation {
		// Python: event.metadata["_resume_continuation"] = True
		meta["_resume_continuation"] = true
	}
	if len(ro.inputParts) > 1 {
		// Python: 多条输入合成一个 InputEvent 的多个 TextDataFrame
		meta["_input_parts"] = append([]string(nil), ro.inputParts...)
	}
	for k, v := range ro.extraMeta {
		meta[k] = v
	}
	event.SetMetadata(meta)

	logger.Info(logComponent).
		Int("round_id", roundID).
		Bool("is_follow_up", isFollowUp).
		Bool("is_streaming", isStreaming).
		Str("run_kind", string(runKind)).
		Msg("submitting task round")

	return tc.PublishEventAsync(ctx, sess, event)
}

// WaitRoundCompletion 等待当前轮次完成。
// timeout 为超时时间（秒），nil 表示不超时。
// Python: TaskLoopController.wait_round_completion
func (tc *TaskLoopController) WaitRoundCompletion(ctx context.Context, timeout *float64) map[string]any {
	handler := tc.EventHandler()
	if handler == nil {
		logger.Warn(logComponent).Msg("WaitRoundCompletion: EventHandler is nil, returning empty result")
		return nil
	}

	var d time.Duration
	if timeout != nil && *timeout > 0 {
		d = time.Duration(*timeout * float64(time.Second))
	}

	return handler.WaitCompletion(ctx, d)
}

// DrainFollowUp 排空 follow-up 消息。
// Python: TaskLoopController.drain_follow_up
func (tc *TaskLoopController) DrainFollowUp() []string {
	queues := tc.getInteractionQueues()
	if queues != nil {
		return queues.DrainFollowUp()
	}
	return nil
}

// EnqueueFollowUp 入队 follow-up 消息（Rails 用于请求继续/确认轮次）。
// Python: TaskLoopController.enqueue_follow_up
func (tc *TaskLoopController) EnqueueFollowUp(msg string) {
	queues := tc.getInteractionQueues()
	if queues != nil {
		queues.PushFollowUp(msg)
		return
	}
	logger.Warn(logComponent).Str("msg", msg).Msg("EnqueueFollowUp: no InteractionQueues, message discarded")
}

// WithTaskID 指定本轮调度任务标识，供 task_scheduler.cancel_task 定向取消。
// Python: submit_round(..., task_id=task_id) → event.metadata["task_id"]
func WithTaskID(id string) RoundOption {
	return func(o *roundOptions) { o.taskID = id }
}

// EnqueueSteer 入队 steering 指令（交互层 STEER 分支使用）。
// Python: TaskLoopController.enqueue_steer
func (tc *TaskLoopController) EnqueueSteer(msg string) {
	queues := tc.getInteractionQueues()
	if queues != nil {
		queues.PushSteer(msg)
		return
	}
	logger.Warn(logComponent).Str("msg", msg).Msg("EnqueueSteer: no InteractionQueues, message discarded")
}

// Queues 返回底层双队列（nil 安全；投递链需直接判定 steering 队列存在性）。
// [Go 扩展] Python duck-typing getattr(handler, "interaction_queues", None)。
func (tc *TaskLoopController) Queues() *LoopQueues {
	return tc.getInteractionQueues()
}

// HasFollowUp 检查是否有待处理的 follow-up 消息。
// Python: TaskLoopController.has_follow_up
func (tc *TaskLoopController) HasFollowUp() bool {
	queues := tc.getInteractionQueues()
	if queues != nil {
		return queues.HasFollowUp()
	}
	return false
}

// FollowUpLen 返回 follow-up 队列当前长度（只读）。
// [Go 扩展] Python 无此方法：asyncio 单线程 FIFO 保证测试中
// follow_up 发布先于外层循环退出检查被消费，无需显式同步；
// Go 真并行下 MQ 消费者 goroutine 与外层循环自由竞争，
// 集成测试需轮询本访问器确认消息真实入队后再释放被阻塞的内层调用，
// 消除 follow_up→release 之间的竞态窗口。
func (tc *TaskLoopController) FollowUpLen() int {
	queues := tc.getInteractionQueues()
	if queues != nil {
		return queues.FollowUpLen()
	}
	return 0
}

// SteerLen 返回 steering 队列当前长度（只读）。
// [Go 扩展] 与 FollowUpLen 同族：Steer 事件经 MQ 消费者 goroutine
// 异步推入 steering 队列，集成测试需轮询本访问器确认 steer 已入队
// 再继续（ReAct 迭代 drain 与消费者 goroutine 竞争，asyncio 单线程
// FIFO 语义在 Go 真并行下无保证）。
func (tc *TaskLoopController) SteerLen() int {
	queues := tc.getInteractionQueues()
	if queues != nil {
		return queues.SteerLen()
	}
	return 0
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// getInteractionQueues 从 EventHandler 防御性获取 LoopQueues。
// 使用类型断言对齐 Python getattr(handler, "interaction_queues", None) 语义。
// 只有实现了 interactionQueuesProvider 接口的 EventHandler 才能返回非 nil。
// Python: TaskLoopController._get_interaction_queues
func (tc *TaskLoopController) getInteractionQueues() *LoopQueues {
	handler := tc.EventHandler()
	if handler == nil {
		return nil
	}
	provider, ok := handler.(interactionQueuesProvider)
	if !ok {
		return nil
	}
	return provider.InteractionQueues()
}
