package runtime

import (
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/constants"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interaction"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interfaces"
	sessionstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/workflowbase"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/rails/interrupt"
	serverutils "github.com/uapclaw/uapclaw-go/internal/swarm/server/utils"
)

const logComponentRunner = logger.ComponentAgentServer

// ──────────────────────────── 结构体 ────────────────────────────

// DiagnosisRunner 诊断模式 runner（31.10 三单元之一：协议适配 + 恢复执行 +
// 流式聚合；只懂帧/协议，不懂诊断业务语义——语义判定收 state 包纯函数）。
// 消费 workflow 原始 chunk 流不经 adapter；产出经 emit 缝（Task 4 编排注入
// ChunkWriter 实现）推 E2A 下行，gateway 纯透传。
type DiagnosisRunner struct {
	// workflowRef 诊断工作流图引用（AssembleDiagnosisWorkflow 产出；可重入：
	// 跨 Invoke 恢复须重建实例，装配函数每次调用产新图）
	workflowRef *workflow.Workflow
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

// NewDiagnosisRunner 构造 runner。
func NewDiagnosisRunner(wf *workflow.Workflow) *DiagnosisRunner {
	return &DiagnosisRunner{workflowRef: wf}
}

// ConsumeWorkflowOutput 消费一轮 Invoke 产出的 chunk 流（协议适配主入口）：
// 节点提交帧 → 一条完整 chat.final；__interaction__ 帧 → 通用转换链按类型映射；
// delta/中间帧一律吞掉（每段恰好一条 final）。
func (r *DiagnosisRunner) ConsumeWorkflowOutput(out *workflowbase.WorkflowOutput) []emittedEvent {
	chunks, _ := out.Result.([]stream.Schema)
	return consumeWorkflowChunkStream(schemaSliceToAny(chunks))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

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
