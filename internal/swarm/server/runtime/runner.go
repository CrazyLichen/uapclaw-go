package runtime

import (
	"context"
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/constants"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interaction"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	sessionstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/workflowbase"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/interrupt"
	serverutils "github.com/uapclaw/uapclaw-go/internal/swarm/server/utils"
	"sync"
)

const logComponentRunner = logger.ComponentAgentServer

// ──────────────────────────── 结构体 ────────────────────────────

// DiagnosisRunner 诊断模式 runner（31.10 三单元之一：协议适配 + 恢复执行 +
// 流式聚合；只懂帧/协议，不懂诊断业务语义——语义判定收 state 包纯函数）。
// 消费 workflow 原始 chunk 流不经 adapter；产出经 sink 缝（server 侧适配注入
// writeChunk/历史追加，runtime 不得反向 import server——server 已 import runtime）
// 推 E2A 下行，gateway 纯透传。
type DiagnosisRunner struct {
	// assemble 图实例工厂（可重入：跨 Invoke 恢复须重建实例——31.9 集成实证
	// 复用实例会命中节点交互缓存旧应答；AssembleDiagnosisWorkflow 每调用产新图）
	assemble func() (WorkflowInvoker, error)
	// sink 下行发送缝（Task 5 装配注入；nil 时仅翻译不发送，供纯函数级测试）
	sink EventSink
	// seq chunk 序号自增（同请求内递增）
	seq int
	// sessions 会话门面注册表（进程内复用——pending 落 session state 为内存态，
	// 同会话须复用同一 facade；进程重启丢失走历史重放兜底，spec §4.2③）
	sessMu   sync.Mutex
	sessions map[string]interfaces.SessionFacade
}

// WorkflowInvoker 图执行缝（真实链 = *workflow.Workflow.Invoke；替身只落注入缝）。
type WorkflowInvoker interface {
	Invoke(ctx context.Context, inputs any, sess interfaces.SessionFacade,
		modelContext any, kwargs map[string]any) (any, error)
}

// EventSink runner 下行发送缝（依赖倒置：runtime 不得 import server；
// AgentServer 侧 Task 5 接线适配 writeChunk/历史追加）。
type EventSink interface {
	// WriteChunk E2A chunk 下行（AgentServer.writeChunk 适配）
	WriteChunk(requestID, channelID string, payload map[string]any, sequence int, isStream bool) bool
	// AppendHistory 追加历史记录（断线重放兜底源；白名单 chat.final/
	// chat.ask_user_question 由 runner emit 侧过滤）
	AppendHistory(sessionID string, record map[string]any)
}

// emittedEvent runner 翻译产物（纯判定结果；下行发送与历史追加由编排层落）。
type emittedEvent struct {
	// EventType E2A 事件类型（chat.final / chat.ask_user_question / chat.error /
	// chat.interaction……通用转换链输出面）
	EventType string
	// Payload 事件载荷（直接作为 AgentResponseChunk.Payload）
	Payload map[string]any
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewDiagnosisRunner 构造 runner（assemble：图实例工厂；sink：下行发送缝）。
func NewDiagnosisRunner(assemble func() (WorkflowInvoker, error), sink EventSink) *DiagnosisRunner {
	return &DiagnosisRunner{assemble: assemble, sink: sink, sessions: map[string]interfaces.SessionFacade{}}
}

// SessionFor 会话门面注册表（同会话复用同一 facade——pending 落 session state
// 内存态，跨 Invoke 恢复依赖同实例；重启丢失走历史重放兜底）。
func (r *DiagnosisRunner) SessionFor(sessionID string) interfaces.SessionFacade {
	r.sessMu.Lock()
	defer r.sessMu.Unlock()
	if r.sessions == nil {
		r.sessions = map[string]interfaces.SessionFacade{}
	}
	if f, ok := r.sessions[sessionID]; ok {
		return f
	}
	f := session.NewSession(session.WithSessionID(sessionID))
	r.sessions[sessionID] = f
	return f
}

// ConsumeWorkflowOutput 消费一轮 Invoke 产出的 chunk 流（协议适配主入口）：
// 节点提交帧 → 一条完整 chat.final；__interaction__ 帧 → 通用转换链按类型映射；
// delta/中间帧一律吞掉（每段恰好一条 final）。
func (r *DiagnosisRunner) ConsumeWorkflowOutput(out *workflowbase.WorkflowOutput) []emittedEvent {
	chunks, _ := out.Result.([]stream.Schema)
	return consumeWorkflowChunkStream(schemaSliceToAny(chunks))
}

// HandleSend chat.send 分流入口（envelope 层 Task 5 接线调用）。
//
//	首提（title 非空）：pending 活跃 → 单活跃提示帧；否则 ProblemInput 平铺
//	  Invoke → chunk 流翻译下行 → 挂起态 Save。
//	点卡（answers）：pending 缺失 → "没有进行中的诊断"提示；否则 UserInputs
//	  绑定组件恢复（buildInteractiveInput 同构）→ Invoke → 下行 → 终态 Clear。
//	裸文本（query）：pending 缺失 → 提示；否则 RawInputs 形态恢复（特征并入
//	  由图内归并，31.4 引导归并语义）。
//
// Python 对应物：AgentWebSocketServer._handle_message 诊断分支（域 31 新增）。
func (r *DiagnosisRunner) HandleSend(ctx context.Context, requestID, channelID, sessionID string,
	sess interfaces.SessionFacade, params map[string]any) error {
	pending := r.loadDiagnosisPending(sess)
	switch diagstate.ClassifySendInput(params) {
	case diagstate.SendKindFirstSubmit:
		if pending != nil {
			return r.emitOnly(ctx, requestID, channelID, sessionID, "chat.error", "已有进行中的诊断，请先回应挂起卡片或补充特征")
		}
		return r.invokeFirst(ctx, requestID, channelID, sessionID, sess, params)
	case diagstate.SendKindAnswers, diagstate.SendKindFreeText:
		if pending == nil {
			return r.emitOnly(ctx, requestID, channelID, sessionID, "chat.error", "没有进行中的诊断，请重新提交问题（title + 描述）")
		}
		return r.invokeResume(ctx, requestID, channelID, sessionID, sess, pending, params)
	default:
		return r.emitOnly(ctx, requestID, channelID, sessionID, "chat.error", "chat.send 载荷为空，无法识别意图")
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// emitOnly 只下行一条提示/错误帧（不 Invoke、不动 pending）。
func (r *DiagnosisRunner) emitOnly(_ context.Context, requestID, channelID, sessionID, eventType, message string) error {
	r.emit(requestID, channelID, sessionID, emittedEvent{
		EventType: eventType,
		Payload:   map[string]any{"event_type": eventType, "message": message},
	})
	return nil
}

// invokeFirst 首提：ProblemInput 校验 → Invoke 平铺 → 翻译下行 → 挂起 Save。
func (r *DiagnosisRunner) invokeFirst(ctx context.Context, requestID, channelID, sessionID string,
	sess interfaces.SessionFacade, params map[string]any) error {
	in := diagstate.ProblemInput{
		Title:       diagStrOf(params["title"]),
		Description: diagStrOf(params["query"]),
		ProblemID:   diagStrOf(params["problem_id"]),
	}
	if err := in.Validate(); err != nil {
		return r.emitOnly(ctx, requestID, channelID, sessionID, "chat.error", err.Error())
	}
	wf, err := r.assemble()
	if err != nil {
		return r.emitOnly(ctx, requestID, channelID, sessionID, "chat.error", "诊断工作流装配失败："+err.Error())
	}
	outAny, err := wf.Invoke(ctx, map[string]any{
		"title": in.Title, "description": in.Description,
	}, sess, nil, nil)
	if err != nil {
		logger.Error(logComponentRunner).Err(err).
			Str("request_id", requestID).
			Msg("diagnosis first invoke failed")
		return r.emitOnly(ctx, requestID, channelID, sessionID, "chat.error", "诊断执行失败："+err.Error())
	}
	return r.consumeAndPersist(ctx, requestID, channelID, sessionID, sess, outAny)
}

// invokeResume 恢复：buildInteractiveInput 同构寻址（点卡 UserInputs 绑定
// 组件 ID / 裸文本 RawInputs）→ Invoke → 下行 → 终态 Clear。
func (r *DiagnosisRunner) invokeResume(ctx context.Context, requestID, channelID, sessionID string,
	sess interfaces.SessionFacade, pending *diagstate.DiagnosisPendingState, params map[string]any) error {
	ii, err := r.buildInteractiveInput(params, pending)
	if err != nil {
		return r.emitOnly(ctx, requestID, channelID, sessionID, "chat.error", "恢复输入构造失败："+err.Error())
	}
	wf, err := r.assemble()
	if err != nil {
		return r.emitOnly(ctx, requestID, channelID, sessionID, "chat.error", "诊断工作流装配失败："+err.Error())
	}
	outAny, err := wf.Invoke(ctx, ii, sess, nil, nil)
	if err != nil {
		logger.Error(logComponentRunner).Err(err).
			Str("request_id", requestID).
			Str("component_id", pending.ComponentID).
			Msg("diagnosis resume invoke failed")
		return r.emitOnly(ctx, requestID, channelID, sessionID, "chat.error", "诊断恢复执行失败："+err.Error())
	}
	return r.consumeAndPersist(ctx, requestID, channelID, sessionID, sess, outAny)
}

// buildInteractiveInput 恢复输入构造。
// [实施偏差 D-31.10-2] 原计划按 react 桥 buildInteractiveInput 以 UserInputs
// 绑定组件 ID 寻址；31.5/31.9 引擎集成实证：workflow 节点交互恢复投递走
// RawInputs（workflow_state InteractiveInputKey，读后即清）——UserInputs 队列
// 在同节点多轮挂起下与消费游标错位（31.5 实测）。故点卡与裸文本统一
// RawInputs 形态（answers map / 文本串），ComponentID 保留在 pending 态供
// 卡面寻址与排障。回收条件：引擎恢复投递支持组件绑定寻址时切回 UserInputs。
func (r *DiagnosisRunner) buildInteractiveInput(params map[string]any,
	pending *diagstate.DiagnosisPendingState) (*interaction.InteractiveInput, error) {
	switch diagstate.ClassifySendInput(params) {
	case diagstate.SendKindAnswers:
		// 点卡主链形态（31.9 I2 实证）：RawInputs = {"answers": {...}} 包裹——
		// intent ExtractUserAnswer 形态②按 answers 键解包；裸 map 解析为空
		// → 归并空 → 节点重问（2026-12-14 集成实证）
		return interaction.NewInteractiveInput(map[string]any{"answers": params["answers"]})
	default:
		return interaction.NewInteractiveInput(diagStrOf(params["query"]))
	}
}

// consumeAndPersist 翻译下行 + 挂起态落 session state（终态清 pending）。
func (r *DiagnosisRunner) consumeAndPersist(ctx context.Context, requestID, channelID, sessionID string,
	sess interfaces.SessionFacade, outAny any) error {
	out, ok := outAny.(*workflowbase.WorkflowOutput)
	if !ok {
		return r.emitOnly(ctx, requestID, channelID, sessionID, "chat.error", "诊断执行返回形态异常")
	}
	events := r.ConsumeWorkflowOutput(out)
	for _, ev := range events {
		r.emit(requestID, channelID, sessionID, ev)
	}
	if out.State == workflowbase.WorkflowExecutionStateInputRequired {
		if p := r.extractPending(out); p != nil {
			r.saveDiagnosisPending(sess, p)
		}
		return nil
	}
	// 终态（completed/closed/abandoned）：挂起态清除
	r.clearDiagnosisPending(sess)
	return nil
}

// extractPending 从挂起输出提取 pending 态（首个 __interaction__ 帧：
// ComponentID = 交互 ID（节点寻址锚点），InteractionType = 转换链事件类型）。
func (r *DiagnosisRunner) extractPending(out *workflowbase.WorkflowOutput) *diagstate.DiagnosisPendingState {
	for _, ev := range r.ConsumeWorkflowOutput(out) {
		if ev.EventType == "chat.ask_user_question" {
			return &diagstate.DiagnosisPendingState{
				InteractionPayload: ev.Payload,
				ComponentID:        diagStrOf(ev.Payload["request_id"]),
				InteractionType:    ev.EventType,
			}
		}
	}
	return nil
}

// emit 下行发送 + 历史追加（白名单：chat.final / chat.ask_user_question 落
// history.json——断线重放兜底源；sink nil 时仅跳过下行，供纯判定测试形态）。
func (r *DiagnosisRunner) emit(requestID, channelID, sessionID string, ev emittedEvent) {
	if r.sink == nil {
		return
	}
	r.seq++
	r.sink.WriteChunk(requestID, channelID, ev.Payload, r.seq, true)
	switch ev.EventType {
	case "chat.final", "chat.ask_user_question":
		r.sink.AppendHistory(sessionID, ev.Payload)
	}
}

// diagStrOf any → string 安全提取（agent_manager_rsi.go 既有 strOf，此处独立命名）。
func diagStrOf(v any) string {
	s, _ := v.(string)
	return s
}

// schemaSliceToAny []stream.Schema → []any（映射纯函数收 any 切片，便于表驱动单测）。
func schemaSliceToAny(chunks []stream.Schema) []any {
	out := make([]any, 0, len(chunks))
	for _, c := range chunks {
		out = append(out, c)
	}
	return out
}

// mapNodeCommitChunk 节点提交块 → chat.final（EndNodeStream 完整帧，
// Payload{"response": 整段文本}；无前置 delta——spec §2.4 v3：每段恰好一条 final）。
func mapNodeCommitChunk(frame stream.OutputSchema) *emittedEvent {
	payload, ok := frame.Payload.(map[string]any)
	if !ok {
		return nil
	}
	text, _ := payload["response"].(string)
	if text == "" {
		return nil
	}
	return &emittedEvent{
		EventType: "chat.final",
		Payload:   map[string]any{"event_type": "chat.final", "content": text},
	}
}

// consumeWorkflowChunkStream chunk 流翻译（纯函数，表驱动可测）：
//
//	①stream.OutputSchema && Type==EndNodeStream → 节点提交块 → chat.final；
//	②stream.OutputSchema && Type==__interaction__ → 通用转换链
//	  （ConvertInteractionsToAskUserQuestion 既有 adapter 转换，兼容全部交互形态，
//	  不硬编码 ask_user）→ ask_user 卡；转换链不识别的形态 → chat.error
//	  （诊断图不该产生的交互，spec §3.1）；
//	③其余（delta/中间帧/trace）→ 吞掉不外发。
func consumeWorkflowChunkStream(chunks []any) []emittedEvent {
	events := make([]emittedEvent, 0, len(chunks))
	for _, c := range chunks {
		os, ok := c.(stream.OutputSchema)
		if !ok {
			continue // trace/delta/未知中间帧：吞掉
		}
		if os.Type == interaction.InteractionType {
			events = append(events, mapInteractionChunk(os.Payload))
			continue
		}
		if os.Type == constants.EndNodeStream {
			if ev := mapNodeCommitChunk(os); ev != nil {
				events = append(events, *ev)
			}
			continue
		}
		// 其余输出帧（中间产物）：诊断模式外部事件面外无 delta，一律吞掉
	}
	return events
}

// mapInteractionChunk __interaction__ 帧 → 通用转换链分发。
// payload 经 PayloadToMap 桥接为 map（InteractionOutput 对象/JSON 往返 map 双形态）；
// converter 契约 = interactions 列表（ParseInteractionPayload 内部已包列表）。
func mapInteractionChunk(payload any) emittedEvent {
	m := serverutils.PayloadToMap(payload)
	if m == nil {
		return emittedEvent{EventType: "chat.error", Payload: map[string]any{
			"event_type": "chat.error",
			"message":    "诊断交互帧 payload 无法桥接",
		}}
	}
	// 通用转换链：activate_confirm → harness.activate_interaction；
	// ask_user（结构化/plain/permission）→ chat.ask_user_question；
	// 其余 → nil（诊断图不该产生 → chat.error）
	event := serverutils.ParseInteractionPayload(m, interrupt.ConvertInteractionsToAskUserQuestion)
	eventType, _ := event["event_type"].(string)
	switch eventType {
	case "chat.interaction", "":
		logger.Warn(logComponentRunner).
			Str("interaction_id", fmt.Sprint(m["id"])).
			Msg("diagnosis graph produced unrecognized interaction type")
		return emittedEvent{EventType: "chat.error", Payload: map[string]any{
			"event_type": "chat.error",
			"message":    "诊断图产生未识别的交互类型",
		}}
	}
	return emittedEvent{EventType: eventType, Payload: event}
}

// ──────────────────────────── pending 存取 ────────────────────────────

// saveDiagnosisPending 保存诊断挂起态到 session state（react 桥
// saveInterruptionState 一比一：sess.UpdateState 写专用键）。
func (r *DiagnosisRunner) saveDiagnosisPending(sess interfaces.SessionFacade, p *diagstate.DiagnosisPendingState) {
	if sess == nil || p == nil {
		return
	}
	sess.UpdateState(map[string]any{diagstate.DiagnosisPendingKey: p})
}

// loadDiagnosisPending 加载挂起态；类型断言失败走 JSON marshal/unmarshal 重建
// （checkpoint 持久化往返把结构体指针降级为 map——react 桥
// loadInterruptionState:204-230 同款已知问题与兜底）。
func (r *DiagnosisRunner) loadDiagnosisPending(sess interfaces.SessionFacade) *diagstate.DiagnosisPendingState {
	if sess == nil {
		return nil
	}
	val, _ := sess.GetState(sessionstate.StringKey(diagstate.DiagnosisPendingKey))
	if val == nil {
		return nil
	}
	if p, ok := val.(*diagstate.DiagnosisPendingState); ok {
		return p
	}
	return diagstate.DiagnosisPendingFromMap(map[string]any{diagstate.DiagnosisPendingKey: val})
}

// clearDiagnosisPending 清除挂起态（键置 nil；react 桥 clearInterruptionState 同款）。
func (r *DiagnosisRunner) clearDiagnosisPending(sess interfaces.SessionFacade) {
	if sess == nil {
		return
	}
	sess.UpdateState(map[string]any{diagstate.DiagnosisPendingKey: nil})
}
