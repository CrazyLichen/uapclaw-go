package runtime

import (
	"context"
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	gsession "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interaction"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	sessionstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/confirm"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/workflowbase"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/interrupt"
	serverutils "github.com/uapclaw/uapclaw-go/internal/swarm/server/utils"
	"sync"
)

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

// WorkflowStreamInvoker 流式图执行缝（31.6 用户拍板：wf.Stream 复用 session
// stream 通道逐帧实时外发，内部节点控制发什么）。真实链 *workflow.Workflow
// 实现此接口；测试 fake 只实现 Invoke 时回退批式路径。
type WorkflowStreamInvoker interface {
	WorkflowInvoker
	Stream(ctx context.Context, inputs any, sess interfaces.SessionFacade,
		modelContext any, streamModes []stream.StreamMode, kwargs map[string]any) (<-chan any, error)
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

// ──────────────────────────── 常量 ────────────────────────────
const logComponentRunner = logger.ComponentAgentServer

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
	f := gsession.NewSession(gsession.WithSessionID(sessionID))
	r.sessions[sessionID] = f
	return f
}

// ConsumeWorkflowOutput 消费一轮 Invoke 产出的 chunk 流（协议适配主入口）：
// 31.6 全协议映射（ParseStreamChunk 同款：delta/answer/tool/reasoning 透传，
// answer→chat.final）；__interaction__ 帧 → 通用转换链按类型映射；段边界 =
// 节点发帧契约（每节点恰好一条 answer/提交帧）。
func (r *DiagnosisRunner) ConsumeWorkflowOutput(out *workflowbase.WorkflowOutput) []emittedEvent {
	// 双形态：INPUT_REQUIRED → []stream.Schema（挂起帧流）；COMPLETED →
	// workflowGetOutputs(endCompID) map（终组件 outputs 平铺——非流式 Invoke
	// 的 stream chunks 被丢弃，workflow.go:379-383 双结果形态）。
	// [31.7 拆除 3] 终态 map 分支不再外发文本——方案段流出口由 ConfirmNode
	// WriteStream 代理（settle 占位 inputs 置 nil），保留平铺会把 confirm 已
	// 流出的结论再发一遍（重复 chat.final，spec 31.7 §8）。
	chunks, _ := out.Result.([]stream.Schema)
	return consumeWorkflowChunkStream(schemaSliceToAny(chunks))
}

// HandleSend chat.send 分流入口（envelope 层 Task 5 接线调用）。
//
// [2026-12-16 方案A 拍板] pending 优先语义：pending（session state 的
// DiagnosisPendingKey）是"是否已有进行中诊断"的唯一真相源，载荷形态不再参与
// 单活跃判定——前端表单回填 title 不可靠，曾把自由文本误判成首提被拦截。
//
//	answers：pending 缺失 → "没有进行中的诊断"提示；否则 UserInputs
//	  绑定组件恢复（buildInteractiveInput 同构）→ Invoke → 下行 → 终态 Clear。
//	title/query（任意组合）：pending 存在 → 一律按特征恢复续跑（恢复文本
//	  query 优先、空则回落 title）；pending 缺失且 title 非空 → 首提
//	  ProblemInput 平铺 Invoke → chunk 流翻译下行 → 挂起态 Save；pending
//	  缺失且仅 query → "没有进行中的诊断"提示。
//	全空 → 载荷为空提示。
//
// Python 对应物：AgentWebSocketServer._handle_message 诊断分支（域 31 新增）。
func (r *DiagnosisRunner) HandleSend(ctx context.Context, requestID, channelID, sessionID string,
	sess interfaces.SessionFacade, params map[string]any) error {
	pending := r.loadDiagnosisPending(sess)
	kind := diagstate.ClassifySendInput(params)
	logger.Info(logComponentRunner).
		Str("session_id", sessionID).
		Str("request_id", requestID).
		Bool("pending_exists", pending != nil).
		Str("pending_component", pendingComponentID(pending)).
		Str("kind", sendKindName(kind)).
		Msg("diagnosis runner: chat.send classified")
	switch kind {
	case diagstate.SendKindAnswers:
		if pending == nil {
			return r.emitOnly(ctx, requestID, channelID, sessionID, "chat.error", "没有进行中的诊断，请重新提交问题（title + 描述）")
		}
		return r.invokeResume(ctx, requestID, channelID, sessionID, sess, pending, params)
	case diagstate.SendKindFirstSubmit, diagstate.SendKindFreeText:
		if pending != nil {
			// 方案A pending 优先：带 title 的载荷同样并入特征恢复，不再拦截
			return r.invokeResume(ctx, requestID, channelID, sessionID, sess, pending, params)
		}
		if kind == diagstate.SendKindFreeText {
			return r.emitOnly(ctx, requestID, channelID, sessionID, "chat.error", "没有进行中的诊断，请重新提交问题（title + 描述）")
		}
		return r.invokeFirst(ctx, requestID, channelID, sessionID, sess, params)
	default:
		return r.emitOnly(ctx, requestID, channelID, sessionID, "chat.error", "chat.send 载荷为空，无法识别意图")
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// pendingComponentID 挂起组件 ID 提取（nil 安全）。
func pendingComponentID(p *diagstate.DiagnosisPendingState) string {
	if p == nil {
		return ""
	}
	return p.ComponentID
}

// sendKindName send 输入形态枚举 → 日志可读名（int 枚举无 String 方法，
// 日志面显式映射）。
func sendKindName(k diagstate.SendInputKind) string {
	switch k {
	case diagstate.SendKindFirstSubmit:
		return "first_submit"
	case diagstate.SendKindAnswers:
		return "answers"
	case diagstate.SendKindFreeText:
		return "free_text"
	default:
		return "empty"
	}
}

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
	// 31.6：附件引用透传（chat.send 引用落盘记录 path——media.persist/
	// document.persist 先落盘，spec 主 spec 决议 19；AgentNode 按 path 读原文）
	for _, item := range diagSliceOf(params["attachments"]) {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		pa := diagstate.ProblemAttachment{
			Kind:     diagStrOf(m["kind"]),
			Filename: diagStrOf(m["filename"]),
			Path:     diagStrOf(m["path"]),
			MimeType: diagStrOf(m["mime_type"]),
		}
		if sz, ok := m["size_bytes"].(float64); ok {
			pa.SizeBytes = int64(sz)
		}
		if pa.Path != "" {
			in.Attachments = append(in.Attachments, pa)
		}
	}
	if err := in.Validate(); err != nil {
		return r.emitOnly(ctx, requestID, channelID, sessionID, "chat.error", err.Error())
	}
	wf, err := r.assemble()
	if err != nil {
		return r.emitOnly(ctx, requestID, channelID, sessionID, "chat.error", "诊断工作流装配失败："+err.Error())
	}
	inputs := map[string]any{
		"title": in.Title, "description": in.Description,
		"attachments": in.Attachments,
	}
	if r.streamInvokeAvailable(wf) {
		return r.streamAndPersist(ctx, requestID, channelID, sessionID, sess, wf, inputs)
	}
	outAny, err := wf.Invoke(ctx, inputs, sess, nil, nil)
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
	if r.streamInvokeAvailable(wf) {
		return r.streamAndPersist(ctx, requestID, channelID, sessionID, sess, wf, ii)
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

// buildInteractiveInput 恢复输入构造（一比一复用 chat 模式 react 恢复语义，
// react_workflow_interrupt.go buildInteractiveInput:435 同构）：
//
//	点卡：params["answers"] 为前端契约结构化列表（[{question, selected_options,
//	  custom_input}]）+ source/request_id/interrupt_id（卡面携带）→
//	  buildInteractiveInputFromAnswers（build_inputs.go，chat.resume 同款编排）
//	  → ii.Update(交互ID, {"answers": {...}} 归一化) 节点信箱绑定——信箱键=
//	  卡面交互 ID（转换链 request_id=InteractionOutput.ID=节点 executable ID）。
//	裸文本：恢复文本 query 优先、空则回落 title（方案A）；pending.ComponentID
//	  非空（诊断模式必能寻址）→ UserInputs 绑定
//	  （react 同款 componentIDs 非空分支：ii.Update(compID, text)——队列元素
//	  string，intent ExtractUserAnswer string 分支 / guidance MergeGuidanceAnswers
//	  string 分支（mergeFreeText→Extras）均可消费）；ComponentID 缺失才回落
//	  RawInputs（workflow_state 全局 InteractiveInputKey，react 裸 fallback 同款）。
//	[2026-12-14 定位纪要] 此前"UserInputs 队列不消费"判断有误：打点实证队列
//	  读写均通，重问根因是对照实验答案为裸 map——ExtractUserAnswer 形态②解包
//	  失败整串 fmt 兜底 → AliasMatch 不中 → Extras 并入 → Component 仍空 →
//	  重问。引擎读取侧无缺陷。
func (r *DiagnosisRunner) buildInteractiveInput(params map[string]any,
	pending *diagstate.DiagnosisPendingState) (*interaction.InteractiveInput, error) {
	switch diagstate.ClassifySendInput(params) {
	case diagstate.SendKindAnswers:
		answers, _ := params["answers"].([]any)
		requestID, _ := params["request_id"].(string)
		source, _ := params["source"].(string)
		interruptID, _ := params["interrupt_id"].(string)
		// 无寻址键（request_id/interrupt_id 均空）且 pending 可寻址 → 按挂起节点
		// 通用绑定注入原始 answers（回调语义判定归节点侧——confirm 三层判定
		// 自行解包 {"confirm":...}；runner 零节点感知，与裸文本分支同款寻址）。
		// 必须先于结构化构造：空寻址键会落入 buildInteractiveInputFromAnswers
		// 的 PermissionRail 默认分支产出空寻址 ii（Update("", payload)），
		// 应答悬挂永不消费（J7_1 实证）。
		if requestID == "" && interruptID == "" && pending != nil && pending.ComponentID != "" {
			ii, err := interaction.NewInteractiveInput()
			if err != nil {
				return nil, err
			}
			return ii, ii.Update(pending.ComponentID, params["answers"])
		}
		if ii := buildInteractiveInputFromAnswers(requestID, answers, source, interruptID); ii != nil {
			return ii, nil
		}
		// 不可寻址 → answers 包裹形态回落（intent ExtractUserAnswer 形态②；
		// 31.9 I2 同款）
		return interaction.NewInteractiveInput(map[string]any{"answers": params["answers"]})
	default:
		// 裸文本：恢复文本 query 优先，空则回落 title（方案A：pending 活跃时
		// title+query 同现/仅 title 的载荷并入特征恢复）。pending 可寻址 →
		// UserInputs 绑定（react 同款）；不可寻址 → RawInputs 全局回落
		text := diagStrOf(params["query"])
		if text == "" {
			text = diagStrOf(params["title"])
		}
		if pending != nil && pending.ComponentID != "" {
			ii, err := interaction.NewInteractiveInput()
			if err != nil {
				return nil, err
			}
			return ii, ii.Update(pending.ComponentID, text)
		}
		return interaction.NewInteractiveInput(text)
	}
}

// consumeAndPersist 翻译下行 + 挂起态落 session state（终态清 pending）。
// streamInvokeAvailable 真实链判定（*workflow.Workflow 实现 Stream——测试
// fake 只实现 Invoke 时回退批式路径）。
func (r *DiagnosisRunner) streamInvokeAvailable(wf WorkflowInvoker) bool {
	_, ok := wf.(WorkflowStreamInvoker)
	return ok
}

// streamAndPersist 流式消费：wf.Stream 逐帧实时翻译下行（31.6 用户拍板——
// 复用 session stream 通道，帧序与实时性由内部节点控制），挂起/终态按帧面判定：
//   - confirm 交互帧（含被拦截帧）→ pending 保存（寻址锚点）
//   - workflow_final 帧 → 终态 Clear
//   - channel 关闭且无 workflow_final → 挂起（图中断——交互帧即挂起证据）
func (r *DiagnosisRunner) streamAndPersist(ctx context.Context, requestID, channelID, sessionID string,
	sess interfaces.SessionFacade, wf WorkflowInvoker, inputs any) error {
	streamer := wf.(WorkflowStreamInvoker)
	frameCh, err := streamer.Stream(ctx, inputs, sess, nil, nil, nil)
	if err != nil {
		logger.Error(logComponentRunner).Err(err).
			Str("request_id", requestID).
			Msg("diagnosis stream invoke failed")
		return r.emitOnly(ctx, requestID, channelID, sessionID, "chat.error", "诊断执行失败："+err.Error())
	}
	var pending *diagstate.DiagnosisPendingState
	completed := false
	for chunk := range frameCh {
		os, ok := chunk.(stream.OutputSchema)
		if !ok {
			continue // trace 等非信封帧：跳过
		}
		// workflow_final = 终态补帧（end comp outputs）
		if os.Type == "workflow_final" {
			completed = true
			continue
		}
		// 原始交互帧（含工单拦截的 confirm 卡）→ pending 提取（不发事件）
		if os.Type == interaction.InteractionType {
			if p := r.pendingFromInteractionFrame(os); p != nil {
				pending = p
			}
		}
		// 逐帧实时翻译下行（复用既有纯函数——单帧表驱动）
		for _, ev := range consumeWorkflowChunkStream([]any{os}) {
			// 非拦截卡（intent/kbsearch/guidance）→ pending 提取（ask_user
			// 事件即挂起证据——extractPending 流式形态）
			if ev.EventType == "chat.ask_user_question" && pending == nil {
				pending = &diagstate.DiagnosisPendingState{
					InteractionPayload: ev.Payload,
					ComponentID:        diagStrOf(ev.Payload["request_id"]),
					InteractionType:    ev.EventType,
				}
			}
			r.emit(requestID, channelID, sessionID, ev)
		}
	}
	if pending != nil && !completed {
		r.saveDiagnosisPending(sess, pending)
		return nil
	}
	// 终态（workflow_final 补帧）：挂起态清除
	r.clearDiagnosisPending(sess)
	return nil
}

// pendingFromInteractionFrame 原始交互帧 → pending（extractPending 的流式形态）。
func (r *DiagnosisRunner) pendingFromInteractionFrame(os stream.OutputSchema) *diagstate.DiagnosisPendingState {
	pm := serverutils.PayloadToMap(os.Payload)
	if vm, ok := pm["value"].(map[string]any); ok && vm["component"] == confirm.ComponentMarker {
		return &diagstate.DiagnosisPendingState{
			InteractionPayload: vm,
			ComponentID:        diagStrOf(pm["id"]),
			InteractionType:    "chat.ask_user_question",
		}
	}
	return nil
}

// consumeAndPersist 消费工作流输出事件并逐个派发，同时把诊断结果落库。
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
	// [31.7] confirm 帧优先：工单模式下该帧被拦截（事件面无 ask_user 事件），
	// 必须从原始 Result 块直接提取——pending 链不断，寻址锚点切至 confirm 节点。
	if chunks, ok := out.Result.([]stream.Schema); ok {
		for _, c := range chunks {
			os, isSchema := c.(stream.OutputSchema)
			if !isSchema || os.Type != interaction.InteractionType {
				continue
			}
			pm := serverutils.PayloadToMap(os.Payload)
			if vm, ok := pm["value"].(map[string]any); ok && vm["component"] == confirm.ComponentMarker {
				return &diagstate.DiagnosisPendingState{
					InteractionPayload: vm,
					ComponentID:        diagStrOf(pm["id"]),
					InteractionType:    "chat.ask_user_question",
				}
			}
		}
	}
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
func diagSliceOf(v any) []any {
	if slice, ok := v.([]any); ok {
		return slice
	}
	return nil
}

// diagStrOf 把任意值按字符串取出（不是字符串时返回空串）。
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

// consumeWorkflowChunkStream chunk 流翻译（纯函数，表驱动可测）。
// 31.6 修订（spec 2026-12-05 §5）：全协议映射——复用 ParseStreamChunk 与普通
// 聊天模式同构（delta/answer→final/tool/reasoning/usage 全透传）；EndNodeStream
// 节点提交特判删除（ConfirmNode 已改 answer 帧，决议 24 v3 勘误）。段边界
// = 节点发帧契约（AgentNode 1 条 answer、ConfirmNode 1 条 answer）。
//
//	①stream.OutputSchema && Type==__interaction__ → 通用转换链
//	  （ConvertInteractionsToAskUserQuestion 既有 adapter 转换，兼容全部交互形态，
//	  不硬编码 ask_user）→ ask_user 卡；转换链不识别的形态 → chat.error
//	  （诊断图不该产生的交互，spec §3.1）；
//	②其余 → ParseStreamChunk 同款映射（hasStreamedContent 跨帧状态：
//	  本轮已发过 delta 时 answer→final 整段替换）。
func consumeWorkflowChunkStream(chunks []any) []emittedEvent {
	events := make([]emittedEvent, 0, len(chunks))
	usage := &serverutils.UsageAccumulator{}
	hasStreamedContent := false
	for _, c := range chunks {
		os, ok := c.(stream.OutputSchema)
		if !ok {
			continue // trace/未知中间帧：吞掉
		}
		if os.Type == interaction.InteractionType {
			if ev := mapInteractionChunk(os.Payload); ev != nil {
				events = append(events, *ev)
			}
			continue
		}
		payload := serverutils.ParseStreamChunk(&os, usage, nil, nil, hasStreamedContent)
		if payload == nil {
			continue // 空内容/任务完成/未知帧：吞掉
		}
		eventType, _ := payload["event_type"].(string)
		if eventType == "" {
			continue
		}
		if eventType == "chat.delta" {
			hasStreamedContent = true
		}
		if eventType == "task_completion" {
			continue
		}
		events = append(events, emittedEvent{EventType: eventType, Payload: payload})
	}
	return events
}

// mapInteractionChunk __interaction__ 帧 → 通用转换链分发（nil = 吞帧不外发）。
// payload 经 PayloadToMap 桥接为 map（InteractionOutput 对象/JSON 往返 map 双形态）；
// converter 契约 = interactions 列表（ParseInteractionPayload 内部已包列表）。
func mapInteractionChunk(payload any) *emittedEvent {
	m := serverutils.PayloadToMap(payload)
	if m == nil {
		return &emittedEvent{EventType: "chat.error", Payload: map[string]any{
			"event_type": "chat.error",
			"message":    "诊断交互帧 payload 无法桥接",
		}}
	}
	// [31.7] 工单模式拦截（spec 31.7 §3）：confirm 卡不推送给工单 UI——
	// 结论段已由 answer 帧先行 chat.final（31.6）；聊天桥按 payload questions
	// 形态零改动渲染（识别键与本标记无关）。
	if vm, ok := m["value"].(map[string]any); ok && vm["component"] == confirm.ComponentMarker {
		logger.Info(logComponentRunner).
			Str("interaction_id", fmt.Sprint(m["id"])).
			Msg("confirm interaction intercepted for ticket mode")
		return nil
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
		return &emittedEvent{EventType: "chat.error", Payload: map[string]any{
			"event_type": "chat.error",
			"message":    "诊断图产生未识别的交互类型",
		}}
	}
	return &emittedEvent{EventType: eventType, Payload: event}
}

// ──────────────────────────── pending 存取 ────────────────────────────

// saveDiagnosisPending 保存诊断挂起态到 session state（react 桥
// saveInterruptionState 一比一：sess.UpdateState 写专用键）。
// 恢复专项 v3（KReal11 实锚）：UpdateState 只进内存 SessionState——runner
// 重置/进程重启即丢；此处追加 InterruptAgentExecute 触发 agentStorage.Save
// 把 SessionState 快照落持久 checkpointer（挂起保存点语义，hooks 现成）。
func (r *DiagnosisRunner) saveDiagnosisPending(sess interfaces.SessionFacade, p *diagstate.DiagnosisPendingState) {
	if sess == nil || p == nil {
		return
	}
	sess.UpdateState(map[string]any{diagstate.DiagnosisPendingKey: p})
	r.persistSessionCheckpoint(context.Background(), sess, "save pending")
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
		// 恢复专项 v3：内存 SessionState 无值（runner 重置/进程重启后新 facade）
		// → PreAgentExecute 触发 agentStorage.Recover 从持久 checkpointer 回灌
		// SessionState 快照，再读一次（回灌失败保持 nil 走"没有进行中的诊断"）
		if r.recoverSessionCheckpoint(context.Background(), sess, "load pending") {
			val, _ = sess.GetState(sessionstate.StringKey(diagstate.DiagnosisPendingKey))
		}
		if val == nil {
			return nil
		}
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
	// 恢复专项 v3：终态清挂起后同步快照（nil pending 覆盖 kv 中旧值——
	// 防止重启后读到已终态会话的陈旧挂起态）
	r.persistSessionCheckpoint(context.Background(), sess, "clear pending")
}

// persistSessionCheckpoint 触发会话检查点落盘（facade 生命周期方法
// CommitInterrupt——"中断态落检查点"现成面，经 inner Checkpointer 走
// agentStorage.Save：SessionState 全量快照落持久 checkpointer）。
// 非 *session.Session（测试替身 facade）→ 跳过（pending 仍留内存，行为同旧）。
func (r *DiagnosisRunner) persistSessionCheckpoint(ctx context.Context, sess interfaces.SessionFacade, reason string) {
	ss, ok := sess.(*gsession.Session)
	if !ok {
		return
	}
	if err := ss.CommitInterrupt(ctx); err != nil {
		logger.Error(logComponentRunner).Err(err).
			Str("reason", reason).
			Str("event_type", "CHECKPOINT_SAVE_ERROR").
			Msg("session checkpoint persist failed")
	}
}

// recoverSessionCheckpoint 触发会话检查点恢复回灌（facade 生命周期方法
// PreRun——幂等；经 PreAgentExecute 走 agentStorage.Recover：持久
// checkpointer 的 SessionState 快照回灌内存 facade）。返回是否触发。
func (r *DiagnosisRunner) recoverSessionCheckpoint(ctx context.Context, sess interfaces.SessionFacade, reason string) bool {
	ss, ok := sess.(*gsession.Session)
	if !ok {
		return false
	}
	if err := ss.PreRun(ctx); err != nil {
		logger.Warn(logComponentRunner).Err(err).
			Str("reason", reason).
			Msg("session checkpoint recover failed")
		return false
	}
	return true
}
