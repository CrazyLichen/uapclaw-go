package agent

// AgentNode 诊断兜底节点（31.6）：harness DeepAgent 完整装配，结论流式透传。
// spec: docs/superpowers/specs/2026-12-05-domain31-31.6-agent-node-design.md §2/§3。
//
// 31.6 KReal4 终版形态（用户拍板 2026-12-05）：**每轮重建实例 + 全量重播种**
//（contextPool 是实例内存态，对话唯一事实源=state.History——重建后从 History
// 重播种语义等价，无缓存生命周期/租约/守卫链复杂度；实例复用形态曾实证与
// checkpointer 交互引发 graph suite 挂死，已回退）。task loop 流式形态
//（EnableTaskLoop=true + Stream）承载 tool_call/reasoning 帧产出面。
//
// 对应 Python 代码：无（Go 侧 31.6 新增域件）。

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	iface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	gsession "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/components"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
)

const logComponentAgent = logger.ComponentAgentCore

// ──────────────────────────── 常量 ────────────────────────────

const (
	// NodeID 图装配节点标识（graph_router.go NodeAgent 同值）
	NodeID = "agent"
	// ComponentMarker 交互/日志组件标记
	ComponentMarker = "diagnosis_agent"
	// ActionOutConfirm 出口动作（kbsearch.ActionOutConfirm 同值——固定单边 confirm）
	ActionOutConfirm = "confirm"
	// failureNotice invoke 失败告知文本（凡出口经确认——失败也走 confirm 卡，
	// 用户可补充重试；spec 31.6 §6）
	failureNotice = "诊断执行失败（模型调用异常）。请补充更多线索后重试，或联系人工排查。"
)

// ──────────────────────────── 结构体 ────────────────────────────

// Deps 依赖注入面（生产装配在 server 侧 diagnosis_assembly；测试注入 fake）。
type Deps struct {
	// BuildAgent DeepAgent 构造（生产=harness.CreateDeepAgent 完整装配：
	// 诊断 skill 目录 + SkillEvolutionRail + SystemPrompt 替换 identity 节；
	// 测试=stub 模型客户端注册 + 真 harness 工厂——真实链纪律）
	BuildAgent func(ctx context.Context) (*harness.DeepAgent, error)
	// BuildInputs 首轮 inputs 装配（生产=server 侧复用 BuildUserPrompt 原函数：
	// query=诊断指引、files=文档五字段元数据、多模态图片=_multimodal_image_files；
	// conversation_id 由节点统一覆写；测试=fake）
	BuildInputs func(ctx context.Context, st *diagstate.DiagnosisState) map[string]any
	// PrepareHistory 播种前 History 视图改写（可选，nil 恒等）。生产=附件路径
	// 物化改写（History 忠实重放持有沙箱外原始路径，read_file 沙箱=workspace
	// root 必拒——播种视图统一替换为物化路径，state History 原样不动）；
	// KReal4 真模型实证：模型优先采信 History 中的原始路径，拒绝后放弃读取。
	PrepareHistory func([]diagstate.HistoryEvent) []diagstate.HistoryEvent
}

// AgentNode 诊断兜底节点。
type AgentNode struct {
	// WorkflowComponent 8.17 组件基座（槽位模式，勿 override 基座两方法——8.20 拍板⚠️）
	components.WorkflowComponent
	deps Deps
}

// NewAgentNode 构造。
func NewAgentNode(deps Deps) *AgentNode {
	n := &AgentNode{deps: deps}
	// 组件基座执行槽（8.17 槽位模式：InvokeFn 承载 Invoke 面四钩子适配）
	n.InvokeFn = func(ctx context.Context, inputs map[string]any,
		sess *session.NodeSessionFacade, _ iface.ModelContext) (map[string]any, error) {
		return n.Execute(ctx, inputs, sess)
	}
	return n
}

// Execute 四步执行体（spec 31.6 §2）：
//
//	①comp state 优先装载（挂起恢复纪律同 confirm/kbsearch）
//	②上下文播种：History→BaseMessage（CreateNewContextEngine）+ 首条消息装配
//	③单轮 Stream，chunk 帧零加工透传（delta/answer/tool/reasoning 全放行）；
//	  answer 帧（result_type=answer）= 结论整段
//	④收口：结论入 Conclusion + assistant History 事件 → ActionOutConfirm；
//	  失败路径 proposal=失败告知文本（凡出口经确认）
func (n *AgentNode) Execute(ctx context.Context, inputs map[string]any,
	sess *session.NodeSessionFacade) (map[string]any, error) {
	// ①装载（inputs 优先，comp state 兜底——kbsearch loadOrCreateState 同款）
	st := n.loadState(inputs, sess)

	// ②DeepAgent 构造 + 上下文播种
	deepAgent, err := n.deps.BuildAgent(ctx)
	if err != nil {
		logger.Error(logComponentAgent).Err(err).
			Str("component", ComponentMarker).
			Msg("diagnosis agent build failed")
		return n.failOutput(st, sess, fmt.Errorf("agent build: %w", err))
	}
	// 先显式初始化（CreateNewContextEngine 依赖 reactAgent 就绪——
	// Stream 内部 ensureInitialized 是惰性的，播种必须前置）
	ctx, initErr := deepAgent.EnsureInitialized(ctx)
	if initErr != nil {
		logger.Error(logComponentAgent).Err(initErr).
			Str("component", ComponentMarker).
			Msg("diagnosis agent init failed")
		return n.failOutput(st, sess, fmt.Errorf("agent init: %w", initErr))
	}
	sessionID := agentSessionID(st)
	seeded := st.History
	if n.deps.PrepareHistory != nil {
		seeded = n.deps.PrepareHistory(st.History)
	}
	if _, err := deepAgent.CreateNewContextEngine(ctx, sessionID,
		diagstate.HistoryToMessages(seeded)); err != nil {
		logger.Error(logComponentAgent).Err(err).
			Str("component", ComponentMarker).
			Msg("diagnosis agent context seed failed")
		return n.failOutput(st, sess, fmt.Errorf("context seed: %w", err))
	}
	// 轮输入（用户拍板：agent 对象每轮重建、历史从 state.History 播种恢复）；
	// 用户反馈增量=History 末尾 user/confirm 事件（confirm 已把用户原话写入
	// History+Extras——决议载体，不新增字段），裸文本直发=用户原话
	var inputsMap map[string]any
	if ev, ok := lastUserEvent(st); ok {
		inputsMap = map[string]any{"query": ev.Text}
		logger.Info(logComponentAgent).
			Str("component", ComponentMarker).
			Int("feedback_len", len(ev.Text)).
			Msg("diagnosis agent resumed with user supplement")
	} else {
		inputsMap = n.deps.BuildInputs(ctx, st)
	}

	// ③单轮流式执行：帧零加工透传；answer/llm_output 攒段捕获结论
	//（resultFromStreamChunk 同款语义——answer 优先，无显式 answer 帧时
	// llm_output 攒段回落）
	// 31.6 KReal4 修订：task loop 模式（与聊天模式同构——tool_call/reasoning
	// 流帧仅 task loop 产出；单轮模式整条 core 无 tool 帧生产者）；session 显式
	// 传入（prepareSingleRoundSession 对 task loop 返回 nil——调用方持有语义）
	agentSess := gsession.NewSession(gsession.WithSessionID(sessionID))
	ch, err := deepAgent.Stream(ctx, inputsMap, agentinterfaces.WithSession(agentSess))
	if err != nil {
		logger.Error(logComponentAgent).Err(err).
			Str("component", ComponentMarker).
			Msg("diagnosis agent stream start failed")
		return n.failOutput(st, sess, fmt.Errorf("agent stream: %w", err))
	}
	proposal, toolCalls, streamErr := n.consumeStream(ctx, sess, ch)
	// task loop 首轮完成后 channel 保持开启（等下一轮输入）——结论已捕获即收口
	_ = deepAgent.Stop(context.Background())

	// ④收口（result_type=error answer 帧 → 失败出口；凡出口经确认）
	if streamErr != nil {
		return n.failOutput(st, sess, streamErr)
	}
	if proposal == "" {
		return n.failOutput(st, sess, fmt.Errorf("agent stream: empty answer"))
	}
	st.Conclusion.Solution = proposal
	st.Conclusion.SourceScope = diagstate.ScopeAgent
	st.AppendHistory(diagstate.HistoryEvent{
		Role: "assistant", Stage: "agent", Text: proposal,
	})
	n.saveState(sess, st)
	logger.Info(logComponentAgent).
		Str("component", ComponentMarker).
		Int("tool_calls", toolCalls).
		Int("solution_len", len(proposal)).
		Msg("diagnosis agent conclusion submitted")
	return map[string]any{
		"action":          ActionOutConfirm,
		"diagnosis_state": st,
		"proposal":        proposal,
	}, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// consumeStream 透传 chunk 帧并捕获结论。
//
//	透传：delta/tool_call/reasoning 等 OutputSchema 原样 WriteStream（runner
//	  侧 ParseStreamChunk 映射为 chat.delta/tool_call 等）；answer 帧**捕获不
//	  透传**——31.6 KReal4 真模型实证：透传 + confirm 呈现同文双发 final，
//	  段出口统一收敛到 ConfirmNode（每段恰好一条 final，spec 决议 24）。
//	捕获：answer 帧（result_type=answer）直接取 output；llm_output 攒段回落
//	  （deep_agent.go resultFromStreamChunk 同款语义——单轮模式无显式 answer 帧）。
func (n *AgentNode) consumeStream(ctx context.Context, sess *session.NodeSessionFacade,
	ch <-chan stream.Schema) (string, int, error) {
	proposal := ""
	var outputParts []string
	toolCalls := 0
	for chunk := range ch {
		os, ok := chunk.(stream.OutputSchema)
		if !ok {
			continue // trace 等非信封帧：跳过
		}
		payload, _ := os.Payload.(map[string]any)
		switch os.Type {
		case "answer":
			// answer 帧：result_type=error → 模型调用失败（runner 侧映射 chat.error
			// 供外部感知；节点侧转入失败出口）——resultFromStreamChunk 同款分支
			if rt, _ := payload["result_type"].(string); rt == "error" {
				errText, _ := payload["output"].(string)
				if err := sess.WriteStream(ctx, os); err != nil {
					logger.Warn(logComponentAgent).
						Str("component", ComponentMarker).
						Err(err).
						Str("chunk_type", os.Type).
						Msg("diagnosis agent write stream failed")
				}
				return "", toolCalls, fmt.Errorf("agent llm error: %s", errText)
			}
			// answer 帧：优先取 output 字段（resultFromStreamChunk 同款）；
			// 结论到手即收口（task loop 首轮后 channel 不关闭——等下轮输入）
			if text, _ := payload["output"].(string); text != "" {
				proposal = text
				return proposal, toolCalls, nil
			} else if text, _ := payload["content"].(string); text != "" {
				proposal = text
				return proposal, toolCalls, nil
			}
		case "llm_output":
			if text, _ := payload["content"].(string); text != "" {
				outputParts = append(outputParts, text)
			}
		case "tool_call":
			toolCalls++
		}
		// answer 帧捕获不透传（段出口统一 confirm——防同文双发 final）
		if os.Type == "answer" {
			continue
		}
		// 零加工透传（runner 全协议映射消费——31.6 §5）
		if err := sess.WriteStream(ctx, os); err != nil {
			logger.Warn(logComponentAgent).
				Str("component", ComponentMarker).
				Err(err).
				Str("chunk_type", os.Type).
				Msg("diagnosis agent write stream failed")
		}
	}
	if proposal == "" {
		proposal = joinParts(outputParts)
	}
	return proposal, toolCalls, nil
}

// joinParts 攒段归并（resultFromStreamChunk 语义：llm_output 段直接拼接）。
func joinParts(parts []string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += ""
		}
		out += p
	}
	return out
}

// failOutput 失败出口：proposal=失败告知文本 + assistant History 失败凭据
// → ActionOutConfirm（凡出口经确认，用户可补充重试——spec 31.6 §6）。
func (n *AgentNode) failOutput(st *diagstate.DiagnosisState,
	sess *session.NodeSessionFacade, cause error) (map[string]any, error) {
	// 31.8 决议 14：结论消费统一走 Conclusion 结构化载体——失败告知文本
	// 同样入 Conclusion（confirm transformer 读 Conclusion.Solution，proposal
	// 键仅为兼容保留）
	st.Conclusion.Solution = failureNotice
	st.Conclusion.SourceScope = diagstate.ScopeAgent
	st.AppendHistory(diagstate.HistoryEvent{
		Role: "assistant", Stage: "agent", Text: failureNotice,
	})
	n.saveState(sess, st)
	logger.Error(logComponentAgent).
		Str("component", ComponentMarker).
		Err(cause).
		Str("event_type", "LLM_CALL_ERROR").
		Msg("diagnosis agent failed, routed to confirm")
	return map[string]any{
		"action":          ActionOutConfirm,
		"diagnosis_state": st,
		"proposal":        failureNotice,
	}, nil
}

// loadState 装载（inputs 优先，comp state 兜底——kbsearch loadOrCreateState 同款）。
func (n *AgentNode) loadState(inputs map[string]any,
	sess *session.NodeSessionFacade) *diagstate.DiagnosisState {
	if raw, ok := inputs["diagnosis_state"]; ok && raw != nil {
		if data, err := json.Marshal(raw); err == nil {
			st := &diagstate.DiagnosisState{}
			if err := json.Unmarshal(data, st); err == nil {
				return st
			}
		}
	}
	if ws, ok := sess.InnerNodeSession().State().(state.WorkflowState); ok {
		ws.CommitCmp()
	}
	if v, err := sess.GetState(state.StringKey(diagstate.StateKey())); err == nil && v != nil {
		if m, ok := v.(map[string]any); ok {
			if st := diagstate.FromMap(m); st != nil {
				return st
			}
		}
	}
	return &diagstate.DiagnosisState{}
}

// saveState 写 comp state（Serialize 纯数据 map——挂起恢复 JSON 往返纪律）。
func (n *AgentNode) saveState(sess *session.NodeSessionFacade, st *diagstate.DiagnosisState) {
	sess.UpdateState(map[string]any{diagstate.StateKey(): st.Serialize()})
}

// lastUserEvent 取 History 末尾最近一条 user 事件（confirm 未解决退回的补充
// 原话——增量 query 载体；无 user 事件（首轮）返回 false 走 BuildInputs）。
func lastUserEvent(st *diagstate.DiagnosisState) (diagstate.HistoryEvent, bool) {
	for i := len(st.History) - 1; i >= 0; i-- {
		if st.History[i].Role == "user" {
			return st.History[i], true
		}
	}
	return diagstate.HistoryEvent{}, false
}

// agentSessionID 稳定会话键（problem_id 优先；缺省回退默认——同图同会话）。
func agentSessionID(st *diagstate.DiagnosisState) string {
	if st.Input.ProblemID != "" {
		return "diag_agent_" + st.Input.ProblemID
	}
	return "diag_agent_default"
}
