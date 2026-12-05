package interaction

import (
	"context"
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/graph/pregel"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/constants"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
)

// ──────────────────────────── 结构体 ────────────────────────────

// InteractionOutput 交互输出数据，标识一次交互的节点和值。
// 中断值经 stream.OutputSchema{Type: "__interaction__", Index, Payload: 本类型} 承载
// （Python 复用同一个 OutputSchema，Go 侧 8.7 起同构）。
// Payload 统一为本类型：Python 中 wait_user_inputs 的 payload 是 InteractionOutput，
// 而 user_latest_input 传的是 tuple（node_id, value）；Go 侧统一为 InteractionOutput
// 更一致且类型安全（该统一是 8.7 删除 InteractionOutputSchema 时保留的既有决策）。
// json tag 必须小写：Python 侧是 dataclass/pydantic，序列化后键名为字段名 id/value；
// 消费端（interrupt.ConvertInteractionsToAskUserQuestion → extractInteractionParts）
// 读的是 m["id"]/m["value"]，缺 tag 时 JSON 往返得到 "ID"/"Value" 会导致交互事件丢失。
// Python: openjiuwen/core/session/interaction/interaction.py (InteractionOutput)
type InteractionOutput struct {
	// ID 节点/可执行 ID
	ID string `json:"id"`
	// Value 交互携带的值
	Value any `json:"value"`
	// Kind 交互种类判别式（M-11）。
	// "latest_input" 表示「等待用户最近一次输入」占位交互：Python 侧用裸元组
	// (node_id, value) 表达，前端解析器认不出元组因而不会弹任何框。Go 若沿用统一
	// 结构体且不带判别式，前端会把 {id, value} 当成权限审批兜底，凭空弹一个
	// 空问题的「本次允许/总是允许/拒绝」框。omitempty 保证其余交互的报文一字不变。
	Kind string `json:"kind,omitempty"`
}

// WorkflowInteraction 工作流交互，通过 GraphInterrupt 暂停工作流图执行。
// Python: openjiuwen/core/session/interaction/interaction.py (WorkflowInteraction)
type WorkflowInteraction struct {
	// BaseInteraction 嵌入交互基类
	*BaseInteraction
}

// SimpleAgentInteraction 简单 Agent 交互，不管理输入队列。
// 仅保存检查点并触发 AgentInterrupt，无流输出。
// Python: openjiuwen/core/session/interaction/interaction.py (SimpleAgentInteraction)
type SimpleAgentInteraction struct {
	// session Agent 内部会话
	session interfaces.InnerSession
}

// AgentInteraction 完整 Agent 交互，管理输入队列 + checkpointer + stream 输出。
// Python: openjiuwen/core/session/interaction/interaction.py (AgentInteraction)
type AgentInteraction struct {
	// BaseInteraction 嵌入交互基类（内含 session 字段）
	*BaseInteraction
}

// ──────────────────────────── 常量 ────────────────────────────

// InteractionKindLatestInput user_latest_input 占位交互的种类判别式（M-11）。
// 该交互只是「图挂起等用户输入」的信号，不是需要用户点击的卡片；前端转换器
// 见到它就跳过（对齐 Python 用元组表达、转换器认不出的效果）。
const InteractionKindLatestInput = "latest_input"

// ──────────────────────────── 导出函数 ────────────────────────────

// NewWorkflowInteraction 创建工作流交互实例。
// nodeID 通过类型断言 ExecutableIDProvider 从 session 获取（Python 中 executable_id 只在 NodeSession 上有）。
// 构造时从 workflow_state 读取并清除 INTERACTIVE_INPUT，作为 defaultInput 传入 BaseInteraction。
// Python: WorkflowInteraction.__init__(session)
// 类型断言 WorkflowState 失败时对齐 Python AttributeError：Log Error + Panic。
func NewWorkflowInteraction(session interfaces.InnerSession) *WorkflowInteraction {
	// 类型断言获取 WorkflowState
	ws, ok := session.State().(state.WorkflowState)
	if !ok {
		logger.Error(logComponent).
			Str("action", "new_workflow_interaction").
			Str("state_type", fmt.Sprintf("%T", session.State())).
			Msg("current state does not support Workflow operations, aligning with Python AttributeError")
		panic(fmt.Sprintf("当前状态 %T 不支持 Workflow 操作（未实现 WorkflowState 接口），对齐 Python AttributeError", session.State()))
	}

	// 从 workflow_state 读取本节点路由队列（恢复注入按 {nodeID: value} 路由——
	// 对齐 Python 按节点队列语义；共享域必达，绕开 Go 节点 view 物化时序）
	var nodeID string
	if p, ok := session.(interfaces.ExecutableIDProvider); ok {
		nodeID = p.ExecutableID() // getExecutableID 同款探测（base.go 惯例）
	}
	raw := ws.GetWorkflowState(state.StringKey(InteractiveInputKey))
	// 形态判据（优先级序）：
	// ①map 且含 RawInteractiveInputMarker 包装键 → raw_inputs 整体语义（checkpointer
	//   processInteractiveInputs RawInputs 分支产物——点卡 {"answers":...} map 若裸写
	//   会被②误判为路由形态丢信，故写侧显式包装消歧）
	// ②map 且键含本节点 ID → 恢复注入路由形态（取本节点队列+读后清本键）
	// ③其余 → 整体即本节点队列（raw_inputs 兼容形态 / 单测直写，读后清整体）
	var workflowInteractiveInput any
	switch m, isMap := raw.(map[string]any); {
	case isMap && len(m) == 1 && m[constants.RawInteractiveInputMarker] != nil:
		// ①raw_inputs 包装形态：整体即本节点队列，读后清整体
		workflowInteractiveInput = m[constants.RawInteractiveInputMarker]
		ws.UpdateAndCommitWorkflowState(map[string]any{InteractiveInputKey: nil})
	case isMap && nodeID != "":
		// ②路由形态 {nodeID: value}：取本节点队列，读后清本键
		if q, has := m[nodeID]; has {
			workflowInteractiveInput = q
			rest := make(map[string]any, len(m))
			for k, v := range m {
				if k != nodeID {
					rest[k] = v
				}
			}
			if len(rest) == 0 {
				ws.UpdateAndCommitWorkflowState(map[string]any{InteractiveInputKey: nil})
			} else {
				ws.UpdateAndCommitWorkflowState(map[string]any{InteractiveInputKey: rest})
			}
		}
	case raw != nil:
		// ③其余裸值：整体即本节点队列（raw_inputs 兼容形态 / 单测直写），读后清整体
		workflowInteractiveInput = raw
		ws.UpdateAndCommitWorkflowState(map[string]any{InteractiveInputKey: nil})
	}

	// 构造 BaseInteraction，workflowInteractiveInput 作为 defaultInput
	bi := NewBaseInteraction(session, workflowInteractiveInput)

	return &WorkflowInteraction{
		BaseInteraction: bi,
	}
}

// NewSimpleAgentInteraction 创建简单 Agent 交互实例。
// Python: SimpleAgentInteraction.__init__(session)
func NewSimpleAgentInteraction(session interfaces.InnerSession) *SimpleAgentInteraction {
	return &SimpleAgentInteraction{session: session}
}

// NewAgentInteraction 创建完整 Agent 交互实例。
// nodeID 通过类型断言 ExecutableIDProvider 从 session 获取（Python 中 executable_id 只在 NodeSession 上有）。
// Python: AgentInteraction.__init__(session)
func NewAgentInteraction(session interfaces.InnerSession) *AgentInteraction {
	bi := NewBaseInteraction(session)
	return &AgentInteraction{
		BaseInteraction: bi,
	}
}

// WaitUserInputs 等待用户输入。
// 1. 优先从输入队列获取（恢复场景）
// 2. 队列为空时：提交检查点 → 写流输出 → panic GraphInterrupt
// Python: WorkflowInteraction.wait_user_inputs(value)
func (w *WorkflowInteraction) WaitUserInputs(ctx context.Context, value any) (any, error) {
	res := w.consumeNextInteractiveInput()
	if res != nil {
		return res, nil
	}

	// 队列为空，需要中断等待用户输入
	commitCMP(w.session)

	nodeID := getExecutableID(w.session)
	payload := InteractionOutput{ID: nodeID, Value: value}
	if err := writeInteractionOutput(ctx, w.session, InteractionType, w.idx, payload); err != nil {
		// T-11：Python 是 await output_writer.write(...)，写失败先于 GraphInterrupt 上抛；
		// 吞掉会让图挂起等一个前端永远不会展示的输入。
		return nil, err
	}

	logger.Info(logComponent).
		Str("action", "workflow_interaction_interrupt").
		Str("node_id", nodeID).
		Int("index", w.idx).
		Msg("workflow interaction interrupted: waiting for user input")

	pregel.PanicGraphInterrupt(pregel.Interrupt{
		Value: stream.OutputSchema{
			Type:    InteractionType,
			Index:   w.idx,
			Payload: payload,
		},
	})
	return nil, nil // 不可达，panic 后不会执行
}

// UserLatestInput 获取最近一次用户输入。
// 1. 有缓存输入时直接返回并清空
// 2. 无缓存时：写流输出 → panic GraphInterrupt(resumable=true)
// Python: WorkflowInteraction.user_latest_input(value)
func (w *WorkflowInteraction) UserLatestInput(ctx context.Context, value any) (any, error) {
	if w.latestInteractiveInput != nil {
		res := w.latestInteractiveInput
		w.latestInteractiveInput = nil
		return res, nil
	}

	// 无缓存，需要中断
	nodeID := getExecutableID(w.session)
	// M-11：流输出带 Kind 判别式，前端据此跳过（对齐 Python 元组形状「认不出」的效果）
	streamPayload := InteractionOutput{ID: nodeID, Value: value, Kind: InteractionKindLatestInput}
	if err := writeInteractionOutput(ctx, w.session, InteractionType, w.idx, streamPayload); err != nil {
		return nil, err
	}
	// M-11：中断值不带真实 value（Python 为 (node_id, None)），恢复流程按 ns 定位节点
	interruptPayload := InteractionOutput{ID: nodeID, Kind: InteractionKindLatestInput}

	logger.Info(logComponent).
		Str("action", "workflow_latest_input_interrupt").
		Str("node_id", nodeID).
		Int("index", w.idx).
		Msg("workflow latest input interrupted: waiting for user input")

	pregel.PanicGraphInterrupt(pregel.Interrupt{
		Value: stream.OutputSchema{
			Type:    InteractionType,
			Index:   w.idx,
			Payload: interruptPayload,
		},
		Resumable: true,
		NS:        nodeID,
	})
	return nil, nil // 不可达
}

// WaitUserInputs 等待用户输入（简单模式）。
// 保存检查点后触发 AgentInterrupt，无输入队列和流输出。
// Python: SimpleAgentInteraction.wait_user_inputs(message)
// Python: await self._agent_session.checkpointer().interrupt_agent_execute(self._agent_session)
func (s *SimpleAgentInteraction) WaitUserInputs(ctx context.Context, message any) error {
	// Python: session.checkpointer().interrupt_agent_execute(session)
	if cp := s.session.Checkpointer(); cp != nil {
		if err := cp.InterruptAgentExecute(ctx, s.session); err != nil {
			return fmt.Errorf("检查点中断 Agent 执行失败: %w", err)
		}
	}

	logger.Info(logComponent).
		Str("action", "simple_agent_interaction_interrupt").
		Str("message", fmt.Sprintf("%v", message)).
		Msg("simple agent interaction interrupted")

	PanicAgentInterrupt(message)
	return nil // 不可达
}

// WaitUserInputs 等待用户输入（完整 Agent 模式）。
// 1. 优先从输入队列获取（恢复场景）
// 2. 队列为空时：保存检查点 → 写流输出 → panic AgentInterrupt
// Python: AgentInteraction.wait_user_inputs(value)
// Python: await self._agent_session.checkpointer().interrupt_agent_execute(self._session)
func (a *AgentInteraction) WaitUserInputs(ctx context.Context, value any) (any, error) {
	inputs := a.consumeNextInteractiveInput()
	if inputs != nil {
		return inputs, nil
	}

	// 队列为空，需要中断
	// Python: session.checkpointer().interrupt_agent_execute(session)
	if cp := a.session.Checkpointer(); cp != nil {
		if err := cp.InterruptAgentExecute(ctx, a.session); err != nil {
			return nil, fmt.Errorf("检查点中断 Agent 执行失败: %w", err)
		}
	}

	nodeID := getExecutableID(a.session)
	payload := InteractionOutput{ID: nodeID, Value: value}
	if err := writeInteractionOutput(ctx, a.session, InteractionType, a.idx, payload); err != nil {
		return nil, err
	}

	logger.Info(logComponent).
		Str("action", "agent_interaction_interrupt").
		Str("executable_id", nodeID).
		Int("index", a.idx).
		Msg("agent interaction interrupted: waiting for user input")

	PanicAgentInterrupt(nil)
	return nil, nil // 不可达
}

// PopPendingInteractiveInput 取恢复队列中的下一个交互输入（无则 nil）。
// 供非 interact 语义的中断源（8.26 ReAct 层 2 中断桥）在节点重放时读取
// checkpointer 路由的用户反馈——与 WaitUserInputs 的队列消费同语义，
// 但不触发挂起。
func (w *WorkflowInteraction) PopPendingInteractiveInput() any {
	return w.consumeNextInteractiveInput()
}

// SuspendNodeInteraction 工作流节点级交互挂起：提交检查点 → 写交互帧 →
// PanicGraphInterrupt（复刻 WaitUserInputs 队列为空分支的三步，8.26 层 2
// 中断桥挂起外层 workflow 图执行用——react 中断不经过 interact 调用语义）。
// value 为交互载荷（挂起后外层恢复按节点 executable ID 路由反馈）。
// 写帧失败返回错误（T-11：写失败先于中断上抛，吞掉会让图等一个永不展示的输入）；
// 成功则 panic GraphInterrupt 不可达返回。
func (w *WorkflowInteraction) SuspendNodeInteraction(ctx context.Context, value any) error {
	// 挂起前清干恢复队列残留（8.26 轮转场景：恢复消费与挂起分属两个
	// interaction 实例，节点 state 为 CommitState 缓冲、清空写回时序不可靠；
	// 旧反馈已由恢复路径消费进 InterruptionState.CollectedInput，残留丢弃
	// 不丢数据——挂起语义即"等待新输入"）。
	for w.consumeNextInteractiveInput() != nil {
	}
	commitCMP(w.session)
	nodeID := getExecutableID(w.session)
	payload := InteractionOutput{ID: nodeID, Value: value}
	if err := writeInteractionOutput(ctx, w.session, InteractionType, w.idx, payload); err != nil {
		return err
	}
	logger.Info(logComponent).
		Str("action", "workflow_interaction_interrupt").
		Str("node_id", nodeID).
		Int("index", w.idx).
		Msg("workflow interaction interrupted: waiting for user input")
	pregel.PanicGraphInterrupt(pregel.Interrupt{
		Value: stream.OutputSchema{
			Type:    InteractionType,
			Index:   w.idx,
			Payload: payload,
		},
	})
	return nil // 不可达
}
