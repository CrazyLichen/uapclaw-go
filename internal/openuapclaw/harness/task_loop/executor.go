package task_loop

import (
	"context"
	"fmt"
	"os"
	"strconv"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/controller/modules"
	cschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/controller/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interaction"
	sessioninterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/interfaces"
	hschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/turnctx"
)

// ──────────────────────────── 结构体 ────────────────────────────

// TaskLoopEventExecutor 任务循环事件执行器。
// 实现 modules.TaskExecutor 接口，将深层 Agent 的 ReAct 循环
// 封装为 Controller 领域的标准任务执行流程。
// Python: TaskLoopEventExecutor
type TaskLoopEventExecutor struct {
	// deps 任务执行器依赖
	deps *modules.TaskExecutorDependencies
	// provider 深层 Agent 提供者
	provider interfaces.DeepAgentInterface
}

// ──────────────────────────── 全局变量 ────────────────────────────

// 编译时接口检查：TaskLoopEventExecutor 必须满足 modules.TaskExecutor
// _ 编译时验证 TaskLoopEventExecutor 满足 TaskExecutor 接口
var _ modules.TaskExecutor = (*TaskLoopEventExecutor)(nil)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewTaskLoopEventExecutor 创建任务循环事件执行器。
// Python: TaskLoopEventExecutor.__init__
func NewTaskLoopEventExecutor(deps *modules.TaskExecutorDependencies, provider interfaces.DeepAgentInterface) *TaskLoopEventExecutor {
	return &TaskLoopEventExecutor{
		deps:     deps,
		provider: provider,
	}
}

// ExecuteAbility 执行任务，返回输出分片 channel。
// 17 步流程：获取 Agent → 查询任务 → 构建查询 → 加载状态/计划 →
// 构建迭代输入 → 触发前置回调 → 注入 steering 队列 → 调用 ReActAgent → 触发后置回调 → 发送结果。
// Python: TaskLoopEventExecutor.execute_ability
func (e *TaskLoopEventExecutor) ExecuteAbility(
	ctx context.Context,
	taskID string,
	sess sessioninterfaces.SessionFacade,
) (<-chan *stream.OutputSchema, error) {
	ch := make(chan *stream.OutputSchema, 1)

	// 步骤 1：获取 provider 和 ReActAgent
	agent := e.provider
	reactAgent := agent.ReactAgent()
	if reactAgent == nil {
		logger.Warn(logComponent).
			Str("task_id", taskID).
			Msg("ReActAgent is nil, closing output channel")
		close(ch)
		return ch, nil
	}

	// 步骤 2：查询任务
	tasks, err := e.deps.TaskManager.GetTask(ctx, &modules.TaskFilter{TaskID: taskID})
	if err != nil {
		logger.Error(logComponent).
			Err(err).
			Str("task_id", taskID).
			Str("event_type", "LLM_CALL_ERROR").
			Msg("failed to query task")
		close(ch)
		return ch, err
	}
	if len(tasks) == 0 {
		logger.Warn(logComponent).
			Str("task_id", taskID).
			Msg("task not found")
		close(ch)
		return ch, nil
	}

	task := tasks[0]

	// 步骤 3：提取 query 和 rawInput
	query := taskID
	var rawInput *interaction.InteractiveInput

	if task.Description != "" {
		query = task.Description
	}
	var inputEvt *cschema.InputEvent
	for _, evt := range task.Inputs {
		if ie, ok := evt.(*cschema.InputEvent); ok {
			inputEvt = ie
			rawInput = ExtractInteractiveInput(ie)
			break
		}
	}

	// 步骤 4：加载状态，尝试从计划中获取任务信息
	state := agent.LoadState(sess)
	planTask := e.getPlanTask(state, taskID)
	if planTask != nil {
		if planTask.Description != "" {
			query = planTask.Content + ": " + planTask.Description
		} else {
			query = planTask.Content
		}
	}

	// 步骤 5：获取 conversationID
	// Python: cid = session.get_session_id() (line 119，在 is_follow_up 之前)
	cid := sess.GetSessionID()

	// 步骤 6：判断是否为 follow-up
	isFollowUp := false
	if task.Metadata != nil {
		if v, ok := task.Metadata["is_follow_up"]; ok {
			isFollowUp, _ = v.(bool)
		}
	}

	// 步骤 7：获取迭代次数
	var iteration int
	coordinator := agent.LoopCoordinator()
	if coordinator != nil {
		iteration = coordinator.Iteration() + 1
	} else {
		iteration = 1
	}

	// 步骤 8：日志（敏感/非敏感双模式）
	if isSensitive() {
		logger.Info(logComponent).
			Str("task_id", taskID).
			Int("iteration", iteration).
			Bool("is_follow_up", isFollowUp).
			Msg("starting task iteration (sensitive mode, hiding query content)")
	} else {
		queryPreview := query
		if len(queryPreview) > 120 {
			queryPreview = queryPreview[:120]
		}
		logger.Info(logComponent).
			Str("task_id", taskID).
			Int("iteration", iteration).
			Bool("is_follow_up", isFollowUp).
			Str("query_preview", queryPreview).
			Msg("starting task iteration")
	}

	// 步骤 9：构建 loopEvent
	loopEvent, _ := cschema.FromUserInput(query)

	// 步骤 10：构建迭代输入和回调上下文
	// Python: iter_inputs = TaskIterationInputs(query=query, ...)
	iterInputs := &agentinterfaces.TaskIterationInputs{
		Iteration:      iteration,
		LoopEvent:      loopEvent,
		ConversationID: cid,
		Query:          query,
		IsFollowUp:     isFollowUp,
	}
	// 从 task metadata 回填 run_kind / run_context（对齐 Python executor L154-193，
	// run_kind/run_context 只经 task.Metadata 传播，与下方 effective 的写入同源）。
	if task.Metadata != nil {
		if rk, ok := task.Metadata["run_kind"].(string); ok {
			iterInputs.RunKind = agentinterfaces.RunKind(rk)
		}
		if rc, ok := task.Metadata["run_context"].(*agentinterfaces.RunContext); ok {
			iterInputs.RunContext = rc
		}
	}
	// Python: AgentCallbackContext(agent=agent, inputs=iter_inputs, session=session)
	// 运行时 provider 为 *DeepAgent，满足 BaseAgent 接口
	var baseAgent agentinterfaces.BaseAgent
	if ba, ok := e.provider.(agentinterfaces.BaseAgent); ok {
		baseAgent = ba
	} else {
		logger.Warn(logComponent).Msg("provider does not satisfy BaseAgent interface, callbacks will not fire")
	}
	cbCtx := agentinterfaces.NewAgentCallbackContext(baseAgent, iterInputs, sess)

	// 步骤 11：标记计划任务为进行中
	if planTask != nil && state != nil && state.TaskPlan != nil {
		if markErr := state.TaskPlan.MarkInProgress(taskID); markErr != nil {
			logger.Warn(logComponent).
				Err(markErr).
				Str("task_id", taskID).
				Msg("failed to mark task as in progress")
		}
	}

	// 步骤 12：触发 before_task_iteration 回调
	if fireErr := cbCtx.Fire(ctx, agentinterfaces.CallbackBeforeTaskIteration); fireErr != nil {
		logger.Warn(logComponent).
			Err(fireErr).
			Str("event_type", "before_task_iteration").
			Msg("failed to trigger pre-callback")
	}

	// 步骤 13：确定有效查询
	// Python: effective_query = raw_input or iter_inputs.query or query
	var effectiveQuery any = query
	if rawInput != nil {
		effectiveQuery = rawInput
	} else if iterInputs.Query != "" {
		effectiveQuery = iterInputs.Query
	}

	// 步骤 14：构建有效输入
	effective := map[string]any{
		"query": effectiveQuery,
	}
	// Python: if input_parts is not None and iter_inputs.query == query
	// (task_loop_event_executor.py L216-219) —— parts 描述的是原始批次，
	// rail 在 before_task_iteration 改写了 query 就以改写后的为准。
	parts := extractInputParts(inputEvt)
	if parts == nil {
		// 批量 follow-up：SubmitRound 以单条 join 文本建 event，原始批次经
		// metadata 携带（Python 侧是多条 TextDataFrame，等价语义）。
		if v, ok := task.Metadata["_input_parts"]; ok {
			if ps, isParts := v.([]string); isParts && len(ps) > 1 {
				parts = ps
			}
		}
	}
	if parts != nil && iterInputs.Query == query {
		effective["_input_parts"] = parts
	}
	// Python: if cid: effective["conversation_id"] = cid
	if cid != "" {
		effective["conversation_id"] = cid
	}
	if task.Metadata != nil {
		if rk, ok := task.Metadata["run_kind"]; ok {
			effective["run_kind"] = rk
		}
		if rc, ok := task.Metadata["run_context"]; ok {
			effective["run_context"] = rc
		}
		// Python: _streaming=True 传递给 ReActAgent.invoke
		// Python 中 task_loop_event_executor 始终传 _streaming=True，
		// [Go 扩展] Go 特有 isStreaming 参数，用于区分 invoke/stream 调用模式，
		if sv, ok := task.Metadata["_streaming"]; ok {
			effective["_streaming"] = sv
		}
		if v, ok := task.Metadata["_turn_number"]; ok && v != nil {
			effective["_turn_number"] = v
		}
		// 续跑轮：内层循环不得追加新的 user turn
		if v, ok := task.Metadata["_resume_continuation"]; ok {
			if b, isBool := v.(bool); isBool && b {
				effective["_resume_continuation"] = true
			}
		}
	}

	// 23.8 步骤 2.5（消费侧终站）：本轮图片附件从任务元数据取出挂进轮次 ctx，
	// before_model_call rail 经该 ctx 读取（对齐 Python task 级 contextvar，
	// interface_deep.py:18412；Go 侧 ctx 不跨队列，metadata 为载体）。
	if raw, hasImg := task.Metadata["_multimodal_image_files"]; hasImg && raw != nil {
		if files := turnctx.PopTurnMultimodalImageFiles(map[string]any{"_multimodal_image_files": raw}); len(files) > 0 {
			ctx = turnctx.WithTurnMultimodalImageFiles(ctx, files)
		}
	}

	// 步骤 15：注入 steering_queue
	handler := agent.EventHandler()
	if handler != nil {
		if provider, ok := handler.(interactionQueuesProvider); ok {
			queues := provider.InteractionQueues()
			if queues != nil {
				effective["_steering_queue"] = queues.steering
			}
		}
	}

	// 步骤 16-18：异步执行 ReActAgent 并发送结果
	// ctx 断链修复：轮次经事件队列跨 goroutine（SubmitRound 提交方 ctx 上的
	// SpanState/cwd/worktree 会话态到不了消费侧，Go ctx 不跨队列、Python
	// contextvar 自动继承），消费侧经 provider 重建观测链路——缺注入时
	// 流式轮 LLM/tool span 永不闭合（22.2 e2e 实证）。
	ctx = agent.AttachObservabilityContext(ctx)

	go func() {
		defer close(ch)

		// afterFired 守卫：保证成功/失败路径只触发一次 after_task_iteration。
		// Python: after_fired = False (task_loop_event_executor.py L247)
		afterFired := false

		// 测试覆写优先（对齐 runSingleRoundInvoke 的 override 逻辑）
		var result map[string]any
		var invokeErr error
		if override := agent.InnerInvokeOverride(); override != nil {
			result, invokeErr = override(ctx, effective, agentinterfaces.WithSession(sess))
		} else {
			result, invokeErr = reactAgent.Invoke(ctx, effective, agentinterfaces.WithSession(sess))
		}

		if invokeErr != nil {
			// 错误路径：标记取消 + 发送失败事件
			logger.Error(logComponent).
				Err(invokeErr).
				Str("task_id", taskID).
				Int("iteration", iteration).
				Str("event_type", "LLM_CALL_ERROR").
				Msg("task execution failed")

			if e.getPlanTask(state, taskID) != nil {
				if state != nil && state.TaskPlan != nil {
					_ = state.TaskPlan.MarkCancelled(taskID, invokeErr.Error())
				}
			}

			// Python: 失败路径也触发 AFTER_TASK_ITERATION（task_loop_event_executor.py L310-331），
			// 带 error-shaped result + exception，让 goal rail 能读到「这轮摔死了」；
			// 回调出错只 log 不掩盖原错误（上游 try/except 吞掉）。
			if !afterFired {
				iterInputs.Result = map[string]any{
					"result_type": "error",
					"error":       invokeErr.Error(),
				}
				cbCtx.SetInputs(iterInputs)
				cbCtx.SetException(invokeErr)
				if fireErr := cbCtx.Fire(ctx, agentinterfaces.CallbackAfterTaskIteration); fireErr != nil {
					logger.Warn(logComponent).
						Err(fireErr).
						Str("event_type", "after_task_iteration").
						Msg("failed to trigger post-callback on error path")
				}
			}

			// 消费方提前退出时不阻塞泄漏（对齐上游 ctx 语义）
			select {
			case ch <- &stream.OutputSchema{
				// Python: ControllerOutputChunk.type 固定默认值 "controller_output"
				// （不传 type 参数），事件语义在内层 payload.type="task_failed"。
				// 原实现外层写 "task_failed" 使消费端 case "controller_output"
				// 永不命中，task_failed 走兜底分支产出错误事件名。
				Type: cschema.ControllerOutputChunkType,
				Payload: &cschema.ControllerOutputPayload{
					Type: string(cschema.EventTaskFailed),
					Data: []cschema.DataFrame{&cschema.TextDataFrame{Text: invokeErr.Error()}},
					Metadata: map[string]any{
						"task_id": taskID,
					},
				},
				IsLastSchema: true,
			}:
			case <-ctx.Done():
				return
			}
			return
		}

		// 成功路径：标记完成 + 触发后置回调 + 发送完成事件
		resultMap := result
		if resultMap == nil {
			resultMap = make(map[string]any)
		}

		// 检查是否被中断（interrupt），中断时跳过 MarkCompleted
		// Python: result.get("result_type") != "interrupt"
		resultType := resultMap["result_type"]
		if resultType != "interrupt" {
			if e.getPlanTask(state, taskID) != nil {
				if state != nil && state.TaskPlan != nil {
					summary := ""
					if output, ok := resultMap["output"]; ok {
						s := fmt.Sprintf("%v", output)
						if len(s) > 200 {
							s = s[:200]
						}
						summary = s
					}
					_ = state.TaskPlan.MarkCompleted(taskID, summary)
				}
			}
		}

		// 更新回调上下文并触发 after_task_iteration
		afterFired = true
		iterInputs.Result = resultMap
		cbCtx.SetInputs(iterInputs)
		if fireErr := cbCtx.Fire(ctx, agentinterfaces.CallbackAfterTaskIteration); fireErr != nil {
			logger.Warn(logComponent).
				Err(fireErr).
				Str("event_type", "after_task_iteration").
				Msg("failed to trigger post-callback")
		}

		// 完成日志（敏感/非敏感双模式）
		if isSensitive() {
			logger.Info(logComponent).
				Int("iteration", iteration).
				Str("task_id", taskID).
				Msg("outer loop iteration completed")
		} else {
			outputPreview := ""
			if output, ok := resultMap["output"]; ok {
				s := fmt.Sprintf("%v", output)
				if len(s) > 200 {
					s = s[:200]
				}
				outputPreview = s
			}
			logger.Info(logComponent).
				Int("iteration", iteration).
				Str("task_id", taskID).
				Str("output", outputPreview).
				Msg("outer loop iteration completed")
		}

		// 消费方提前退出时不阻塞泄漏（对齐上游 ctx 语义）
		select {
		case ch <- &stream.OutputSchema{
			// Python: ControllerOutputChunk.type 固定默认值 "controller_output"，
			// 完成语义在内层 payload.type="task_completion"（消费端返回 nil 丢弃）。
			Type: cschema.ControllerOutputChunkType,
			Payload: &cschema.ControllerOutputPayload{
				Type: string(cschema.EventTaskCompletion),
				Data: []cschema.DataFrame{&cschema.JsonDataFrame{Data: resultMap}},
				Metadata: map[string]any{
					"task_id": taskID,
				},
			},
			IsLastSchema: true,
		}:
		case <-ctx.Done():
			return
		}
	}()

	return ch, nil
}

// CanPause 检查任务是否可暂停。深层 Agent 任务不支持暂停。
// Python: TaskLoopEventExecutor.can_pause
func (e *TaskLoopEventExecutor) CanPause(_ context.Context, _ string, _ sessioninterfaces.SessionFacade) (bool, string, error) {
	return false, "深层 Agent 任务不支持暂停", nil
}

// Pause 暂停任务。深层 Agent 任务不支持暂停，始终返回 false。
// Python: TaskLoopEventExecutor.pause
func (e *TaskLoopEventExecutor) Pause(_ context.Context, _ string, _ sessioninterfaces.SessionFacade) (bool, error) {
	return false, nil
}

// CanCancel 检查任务是否可取消。深层 Agent 任务始终可取消。
// Python: TaskLoopEventExecutor.can_cancel
func (e *TaskLoopEventExecutor) CanCancel(_ context.Context, _ string, _ sessioninterfaces.SessionFacade) (bool, string, error) {
	return true, "", nil
}

// Cancel 取消任务：标记计划任务为已取消 + 请求中止循环。
// Python: TaskLoopEventExecutor.cancel
func (e *TaskLoopEventExecutor) Cancel(_ context.Context, taskID string, sess sessioninterfaces.SessionFacade) (bool, error) {
	state := e.getState(sess)
	if e.getPlanTask(state, taskID) != nil {
		if state != nil && state.TaskPlan != nil {
			_ = state.TaskPlan.MarkCancelled(taskID, "cancelled")
		}
	}
	coordinator := e.provider.LoopCoordinator()
	if coordinator != nil {
		coordinator.RequestAbort()
	}
	return true, nil
}

// BuildDeepExecutor 构建 hschema.DeepTaskType 执行器的工厂闭包。
// 返回的闭包捕获 provider，供 TaskExecutorRegistry 注册。
// ✅ 9.7 已实现 BuildDeepExecutor，在 9.1 的 _setup_task_loop 中注册到 TaskExecutorRegistry
func BuildDeepExecutor(provider interfaces.DeepAgentInterface) func(deps *modules.TaskExecutorDependencies) modules.TaskExecutor {
	return func(deps *modules.TaskExecutorDependencies) modules.TaskExecutor {
		return NewTaskLoopEventExecutor(deps, provider)
	}
}

// ExtractInteractiveInput 从 InputEvent 提取交互式输入。
// 仅从 JsonDataFrame.data["query"] 中提取 *InteractiveInput（中断恢复路径）。
// Python: TaskLoopEventExecutor._extract_interactive_input
// Python 不从 TextDataFrame 构造 InteractiveInput，TextDataFrame 走纯字符串路径。
func ExtractInteractiveInput(event *cschema.InputEvent) *interaction.InteractiveInput {
	if event == nil || len(event.InputData) == 0 {
		return nil
	}
	for _, df := range event.InputData {
		// Python: data.get("query"), isinstance(query, InteractiveInput)
		if jsonDF, ok := df.(*cschema.JsonDataFrame); ok {
			if q, ok := jsonDF.Data["query"]; ok {
				if ii, ok := q.(*interaction.InteractiveInput); ok {
					return ii
				}
			}
		}
	}
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// getState 从会话加载 DeepAgentState。
// Python: TaskLoopEventExecutor._get_state
func (e *TaskLoopEventExecutor) getState(sess sessioninterfaces.SessionFacade) *hschema.DeepAgentState {
	return e.provider.LoadState(sess)
}

// getPlanTask 从状态中获取指定任务 ID 的计划任务。
func (e *TaskLoopEventExecutor) getPlanTask(state *hschema.DeepAgentState, taskID string) *hschema.TodoItem {
	if state == nil || state.TaskPlan == nil {
		return nil
	}
	return state.TaskPlan.GetTask(taskID)
}

// isSensitive 读取 IS_SENSITIVE 环境变量，判断是否为敏感模式。
// 默认为敏感模式（true），IS_SENSITIVE=false 时为非敏感模式。
// Python: UserConfig.is_sensitive() + base_client.go 已有模式
func isSensitive() bool {
	if v := os.Getenv("IS_SENSITIVE"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return true
}

// extractInputParts 返回本轮输入未 join 的文本列表（多于一条时才有意义）。
// 一起排队的输入驱动同一轮，到达模型时是一条消息；但内层循环先把它们
// 作为列表交给 ON_USER_MESSAGE 的 rails，rails 因此可以整条丢弃被后续
// 取代的输入，而不必去解析 join 后的正文。单条输入不需要列表，内层自会
// 从 query 派生。
// Python: TaskLoopEventExecutor._extract_input_parts
// (harness/task_loop/task_loop_event_executor.py L431-448)
func extractInputParts(event *cschema.InputEvent) []string {
	if event == nil {
		return nil
	}
	texts := make([]string, 0, len(event.InputData))
	for _, df := range event.InputData {
		if td, ok := df.(*cschema.TextDataFrame); ok && td.Text != "" {
			texts = append(texts, td.Text)
		}
	}
	if len(texts) > 1 {
		return texts
	}
	return nil
}
