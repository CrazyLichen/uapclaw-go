package confirm

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	iface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/constants"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/components"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// ActionOutSettle 确认解决 → settle（条件边出口动作）
	ActionOutSettle = "settle"
	// ActionOutBack 未解决/补充 → 按 back_source 退回源节点（条件边寻址）
	ActionOutBack = "back"
	// ComponentMarker 挂起卡 component 标记（工单模式 runner 拦截键；聊天桥按
	// payload questions 形态零改动渲染，与该值无关——spec 31.7 §3）
	ComponentMarker = "diagnosis_confirm"
	// confirmQuestion 卡面 plain query（标准 ask_user 形态；聊天端渲染文案）
	confirmQuestion = "问题解决了吗？（确认解决请回复 resolved；未解决请直接描述现状）"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ConfirmNode 统一确认节点（spec 31.7 §2 四步执行体；零路由逻辑——路由归
// NewConfirmRouter 条件边）。产出与确认分离（决议 10）：方案段由上游产出、本
// 节点只发卡；重放不重播长文。
type ConfirmNode struct {
	// WorkflowComponent 8.17 组件基座（槽位模式，勿 override 基座两方法）
	components.WorkflowComponent
	// classifier LLM 三态分类客户端（nil = 未配置 → 恒兜底 unresolved_supplement）
	classifier *IntentClassifier
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewConfirmNode 构造（classifier 装配侧注入，nil 降级纪律与 VisionExtractor
// 同款；真实模型接线 ⤴️31.12）
func NewConfirmNode(cfg *diagstate.WorkflowConfig, classifier *IntentClassifier) *ConfirmNode {
	_ = cfg // cfg 预留：confirm 域参数（低置信阈值等）⤴️diagnosis_workflow.yaml confirm 段
	n := &ConfirmNode{classifier: classifier}
	n.InvokeFn = func(ctx context.Context, inputs map[string]any,
		sess *session.NodeSessionFacade, _ iface.ModelContext) (map[string]any, error) {
		return n.Execute(ctx, inputs, sess)
	}
	return n
}

// Execute 四步执行体（spec 31.7 §2.3）：
// ①归一化取数防御（inputs 已由 ConfirmInputs transformer 归一）
// ②WriteStream 结论段先行（EndNodeStream 帧 → runner mapNodeCommitChunk →
//
//	chat.final；INPUT_REQUIRED 时 Invoke 保留全部 chunks——workflow.go:193-198）
//
// ③标准中断挂起（payload=标准 ask_user 形态 + component 标记；工单模式由
//
//	runner 拦截、聊天桥按形态渲染）
//
// ④恢复三层判定（user_input 恒 string——spec 31.7 §7）
func (n *ConfirmNode) Execute(ctx context.Context, inputs map[string]any,
	sess *session.NodeSessionFacade) (map[string]any, error) {
	// ①归一化取数 + 防御（31.8 决议 14：结论消费改 DiagnosisConclusion 结构化
	// 载体——comp state 最新态携带；inputs proposal/proposal_source 兼容键回落）
	ready, _ := inputs["ready"].(bool)
	if !ready {
		logger.Error(logComponentConfirm).
			Str("component", ComponentMarker).
			Msg("confirm node: proposal missing (upstream produced empty)")
		return nil, fmt.Errorf("confirm node: proposal missing")
	}
	// comp state 优先装载（挂起恢复重放时 inputs 为陈旧快照，自身 comp state
	// 最新——kbsearch loadOrCreateState 同款纪律）
	st := n.loadState(sess, inputs)
	cstate := loadConfirmState(sess)
	solution := st.Conclusion.Solution
	if solution == "" {
		solution = diagStr(inputs["proposal"])
	}
	src := st.Conclusion.SourceScope
	if src == "" {
		src = diagstate.DiagnosisScope(diagStr(inputs["proposal_source"]))
	}
	// 结论段仅在"新方案首次呈现"时外发（挂起恢复重放防重播——同结论已呈现则
	// 跳过 WriteStream；back→重检索出新结论时照常外发；31.8：呈现标记迁私有
	// comp state，以"结论内容+来源"为呈现指纹）
	fresh := !cstate.Presented || cstate.PresentedKey != presentationKey(solution, src)
	if fresh {
		// ②结论段先行（EndNodeStream 帧；runner 消费端 Payload{"response": 整段}）
		if err := sess.WriteStream(ctx, stream.OutputSchema{
			Type:  constants.EndNodeStream,
			Index: 0,
			Payload: map[string]any{
				"response": solution,
			},
		}); err != nil {
			return nil, err
		}
		cstate.Presented = true
		cstate.PresentedKey = presentationKey(solution, src)
		saveConfirmState(sess, cstate) // 呈现标记入私有 comp state（挂起 commitCMP 前落盘）
		// diagnosis_state 同批落盘（挂起恢复后 loadState comp state 优先——
		// 不落盘则恢复回落 inputs 归一化结果，Features/Conclusion 部分字段丢失）
		n.saveState(sess, st)
	}
	// ③挂起（恢复重放重新到达本调用点，队列应答同步弹出——InteractWithResult
	// 首调 PanicGraphInterrupt，IntentNode/kbsearch 同链）
	card := map[string]any{"component": ComponentMarker, "questions": []map[string]any{
		{"question": confirmQuestion, "type": "plain"},
	}}
	ans, err := sess.InteractWithResult(ctx, card)
	if err != nil {
		return nil, err
	}
	// ④三层判定（恢复路径；31.8 决议 14：判定结果迁 confirm 私有 comp state——
	// 路由由本节点 outputs.action 自决，不写共享 state）
	userInput := extractUserInput(ans)
	kind, via := ClassifyUserInput(ctx, n.classifier, userInput)
	cstate.Answer = kind
	saveConfirmState(sess, cstate)
	st.Trail = append(st.Trail, fmt.Sprintf("confirm: answer=%s via=%s input=%q",
		kind, via, truncate(userInput, 80)))
	if kind != diagstate.ConfirmAnswered && userInput != "" {
		// 未解决/纯补充：用户文本并入共享 Extras（31.8 决议——kbsearch 退回重入
		// 经 loop.ProposedDigest 感知后重检索，补充特征由 Extras 携带）
		st.Features.Extras = append(st.Features.Extras, userInput)
	}
	n.saveState(sess, st)
	logger.Info(logComponentConfirm).
		Str("answer", string(kind)).
		Str("via", via).
		Str("source", string(src)).
		Msg("confirm answer classified")
	if kind == diagstate.ConfirmAnswered {
		return map[string]any{"action": ActionOutSettle, "diagnosis_state": st}, nil
	}
	return map[string]any{
		"action":          ActionOutBack,
		"back_source":     string(src),
		"feedback":        userInput, // 未解决补充文本 → kbsearch 重入归并
		"diagnosis_state": st,
	}, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// loadState comp state 优先装载（Serialize 纯数据 map，kbsearch_node.go 同款）；
// comp state 缺失 → inputs 归一化结果回落（首跑形态）。
func (n *ConfirmNode) loadState(sess *session.NodeSessionFacade,
	inputs map[string]any) *diagstate.DiagnosisState {
	if ws, ok := sess.InnerNodeSession().State().(state.WorkflowState); ok {
		ws.CommitCmp()
	}
	if v, err := sess.GetState(state.StringKey(diagstate.StateKey())); err == nil && v != nil {
		if m, ok := v.(map[string]any); ok {
			if st := diagstate.FromMap(m); st != nil && st.Conclusion.Solution != "" {
				return st
			}
		}
	}
	// 回落优先取上游全量态（31.8 集成实证：恢复从头重执行语义下 Features 等
	// 字段随链续传；proposal/proposal_source 兼容键仅覆盖结论两字段）
	if raw, ok := inputs["diagnosis_state"]; ok && raw != nil {
		data, merr := json.Marshal(raw)
		if merr == nil {
			st := &diagstate.DiagnosisState{}
			if uerr := json.Unmarshal(data, st); uerr == nil {
				if st.Conclusion.Solution == "" {
					st.Conclusion.Solution = diagStr(inputs["proposal"])
				}
				if st.Conclusion.SourceScope == "" {
					if src, ok := inputs["proposal_source"].(string); ok {
						st.Conclusion.SourceScope = diagstate.DiagnosisScope(src)
					}
				}
				return st
			}
		}
	}
	st := &diagstate.DiagnosisState{Conclusion: diagstate.DiagnosisConclusion{
		Solution: diagStr(inputs["proposal"]),
	}}
	if src, ok := inputs["proposal_source"].(string); ok {
		st.Conclusion.SourceScope = diagstate.DiagnosisScope(src)
	}
	return st
}

// saveState 写 comp state（挂起恢复可见；Serialize 纯数据 map）
func (n *ConfirmNode) saveState(sess *session.NodeSessionFacade, st *diagstate.DiagnosisState) {
	sess.UpdateState(map[string]any{diagstate.StateKey(): st.Serialize()})
}

// extractUserInput 恢复应答 → string（形态解包：{"answers": ...} 包装 / 裸 string
// / 裸 map——kbsearch 恢复解包同款纪律；集成 J-2/J-3 钉死形态）
func extractUserInput(ans any) string {
	if s, ok := ans.(string); ok {
		return s
	}
	if m, ok := ans.(map[string]any); ok {
		if inner, has := m["answers"]; has {
			if s, ok := inner.(string); ok {
				return s
			}
			if mm, ok := inner.(map[string]any); ok {
				// 工单回调 answers={"confirm": "resolved"} 包裹形态（runner
				// 结构建；正常路径已在 runner 侧拆为 string——此为兜底解包）
				if v, has := mm["confirm"]; has {
					return diagStr(v)
				}
				if q, has := mm["user_input"]; has {
					return diagStr(q)
				}
			}
		}
		// 裸 {"confirm": ...} 无 answers 包裹（runner 分支缺失时的兜底）
		if v, has := m["confirm"]; has {
			return diagStr(v)
		}
	}
	return ""
}

// diagStr any → string 安全提取
func diagStr(v any) string { s, _ := v.(string); return s }

// presentationKey 呈现指纹（结论内容+来源——防重播判定键，31.8 迁私有 comp state）
func presentationKey(solution string, src diagstate.DiagnosisScope) string {
	return string(src) + "|" + solution
}

// truncate 审计文案截断
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
