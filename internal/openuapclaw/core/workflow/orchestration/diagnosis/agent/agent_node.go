package agent

// AgentNode 诊断兜底节点（31.6）：harness DeepAgent 完整装配，结论流式透传。
// spec: docs/superpowers/specs/2026-12-05-domain31-31.6-agent-node-design.md §2/§3。
//
// 31.6 KReal4 形态（用户拍板 2026-12-05）：每轮重建实例 + 全量重播种。
// **恢复专项 v4（用户拍板 2026-12-06）改会话级续聊**：同 sessionID 跨轮复用
// DeepAgent 实例（上下文 engine 按 sessionID 存实例内跨 Stream 保留；反馈作为
// user query 续聊，聊天同款），每轮新建 agentSess（emitter 一次性通道——上一
// 轮 CloseStream 后旧 agentSess 不可重写）。graph suite I3 挂死与实例复用无关
// 已定案（回退后基线同挂，根因=基座 DeepCopyMap 递归，基座专项已修，suite
// 3.5s 全绿）。task loop 流式形态（EnableTaskLoop=true + Stream）承载
// tool_call/reasoning 帧产出面。
//
// 对应 Python 代码：无（Go 侧 31.6 新增域件）。

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	commonutils "github.com/uapclaw/uapclaw-go/internal/common/utils"
	iface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	gsession "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/components"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	"strings"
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
}

// agentSessionEntry 续聊会话缓存条目（恢复专项 v4：同诊断 sessionID 跨轮
// 复用 DeepAgent 实例，反馈作为 user query 续聊，免每轮重建+整轮重放）。
type agentSessionEntry struct {
	deepAgent *harness.DeepAgent
	// lastActive 最后活跃时间（TTL 惰性清理——诊断会话终态无显式回调，
	// 过期条目 Stop 释放 task loop goroutine）
	lastActive time.Time
}

// agentSessionTTL 续聊缓存存活窗口（诊断单轮交互分钟级；超时视为会话放弃）
const agentSessionTTL = 30 * time.Minute

// AgentNode 诊断兜底节点。
type AgentNode struct {
	// WorkflowComponent 8.17 组件基座（槽位模式，勿 override 基座两方法——8.20 拍板⚠️）
	components.WorkflowComponent
	deps Deps
	// sessMu 会话缓存锁（单会话图内串行，跨会话并发防护）
	sessMu sync.Mutex
	// sessions 续聊缓存（键=agentSessionID；命中=续聊，未命中=首次建会话）
	sessions map[string]*agentSessionEntry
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

	// ②DeepAgent 获取：续聊缓存命中 → 复用实例（跳过重建/初始化/播种——
	// 上下文 engine 按 sessionID 存实例内跨 Stream 保留）；未命中 → 首次建会话
	sessionID := agentSessionID(st)
	deepAgent, resumed := n.acquireSession(ctx, sessionID)
	if !resumed {
		var err error
		deepAgent, err = n.deps.BuildAgent(ctx)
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
		if _, err := deepAgent.CreateNewContextEngine(ctx, sessionID,
			diagstate.HistoryToMessages(st.History)); err != nil {
			logger.Error(logComponentAgent).Err(err).
				Str("component", ComponentMarker).
				Msg("diagnosis agent context seed failed")
			return n.failOutput(st, sess, fmt.Errorf("context seed: %w", err))
		}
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
	// 每轮新建 agentSess：emitter 一次性通道（上一轮 CloseStream 后旧通道
	// closed 不可重写——复用会空流；实例复用点=context engine/runtime state）
	agentSess := gsession.NewSession(gsession.WithSessionID(sessionID))
	ch, err := deepAgent.Stream(ctx, inputsMap, agentinterfaces.WithSession(agentSess))
	if err != nil {
		logger.Error(logComponentAgent).Err(err).
			Str("component", ComponentMarker).
			Msg("diagnosis agent stream start failed")
		return n.failOutput(st, sess, fmt.Errorf("agent stream: %w", err))
	}
	proposal, toolCalls, streamErr := n.consumeStream(ctx, sess, ch, st)
	// 恢复专项 v4：续聊保留实例不 Stop（聊天同款；TTL 惰性清理负责释放）
	n.rememberSession(sessionID, deepAgent)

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
	ch <-chan stream.Schema, st *diagstate.DiagnosisState) (string, int, error) {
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
			// 31.6b：工具调用证据入 History（恢复重放时模型可见上次工具
			// 轨迹——对齐聊天 History 忠实重放原则；Stage=agent_tool）
			if name := agentToolName(payload); name != "" {
				st.AppendHistory(diagstate.HistoryEvent{
					Role: "assistant", Stage: "agent_tool",
					Text: "tool_call: " + name,
				})
			}
		case "tool_result":
			// 31.6b：工具结果摘要入 History（截断防膨胀——恢复重放免重取
			// 只读工具；full 结果由透传帧承载）
			if summary := agentToolResultSummary(payload); summary != "" {
				st.AppendHistory(diagstate.HistoryEvent{
					Role: "assistant", Stage: "agent_tool",
					Text: summary,
				})
			}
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

// agentToolName 从 tool_call 帧提取工具名（payload["tool_call"]["name"]，runner
// stream_utils 同款子对象形态；缺失回落空串不入 History）。
func agentToolName(payload map[string]any) string {
	info, _ := payload["tool_call"].(map[string]any)
	if info == nil {
		info = payload
	}
	name, _ := info["name"].(string)
	return strings.TrimSpace(name)
}

// agentToolResultMaxLen 工具结果摘要上限（History 防膨胀——恢复重放只需
// 证据线索，full 结果由透传帧承载）
const agentToolResultMaxLen = 300

// agentToolResultSummary tool_result 帧摘要（工具名+结果截断；runner
// stream_utils tool_result 分支同款取子对象与 result 键——键缺失回落整体）。
func agentToolResultSummary(payload map[string]any) string {
	info, _ := payload["tool_result"].(map[string]any)
	if info == nil {
		info = payload
	}
	name, _ := info["tool_name"].(string)
	var resultText string
	if raw, ok := info["result"]; ok {
		resultText = commonutils.PyText(raw)
	} else {
		resultText = commonutils.PyText(info)
	}
	resultText = strings.TrimSpace(resultText)
	if len([]rune(resultText)) > agentToolResultMaxLen {
		runes := []rune(resultText)
		resultText = string(runes[:agentToolResultMaxLen]) + "…(截断)"
	}
	if name != "" {
		return "tool_result[" + name + "]: " + resultText
	}
	return "tool_result: " + resultText
}

// acquireSession 续聊缓存获取：命中返回实例（resumed=true，调用方跳过重建/
// 播种，agentSess 由 Execute 每轮新建）；顺带惰性清理过期条目（TTL）。
func (n *AgentNode) acquireSession(ctx context.Context, sessionID string) (*harness.DeepAgent, bool) {
	n.sessMu.Lock()
	defer n.sessMu.Unlock()
	if n.sessions == nil {
		n.sessions = map[string]*agentSessionEntry{}
	}
	for sid, e := range n.sessions {
		if time.Since(e.lastActive) > agentSessionTTL {
			_ = e.deepAgent.Stop(context.Background())
			delete(n.sessions, sid)
		}
	}
	if e, ok := n.sessions[sessionID]; ok {
		e.lastActive = time.Now()
		return e.deepAgent, true
	}
	return nil, false
}

// rememberSession 写回/刷新续聊缓存（首次建会话后调用）。
func (n *AgentNode) rememberSession(sessionID string, deepAgent *harness.DeepAgent) {
	n.sessMu.Lock()
	defer n.sessMu.Unlock()
	if n.sessions == nil {
		n.sessions = map[string]*agentSessionEntry{}
	}
	if e, ok := n.sessions[sessionID]; ok {
		e.lastActive = time.Now()
		return
	}
	n.sessions[sessionID] = &agentSessionEntry{
		deepAgent:  deepAgent,
		lastActive: time.Now(),
	}
}
