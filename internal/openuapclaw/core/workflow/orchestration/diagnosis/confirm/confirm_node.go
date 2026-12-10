package confirm

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	iface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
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
// ②WriteStream 结论段先行（31.6：answer 帧 → runner ParseStreamChunk 映射 →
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
	// 参考来源统一拼接（31.5y 勘误：引用文本不进 Solution——kbsearch 侧经
	// Conclusion.CitationsText 结构化承载，此处渲染期拼接；文档名/工单号形态
	// 由 RenderCitations 代码层保证，LLM 无集合外引用）
	citationText := st.Conclusion.CitationsText
	// 2026-12-07 用户定稿：工单面结构化三节——问题根因/解决方案/参考来源。
	// Solution（润色一行）保留原文；根因节 kbsearch 路径有 brief、agent 路径
	// 未产根因（空时节省略）；来源节 CitationsText 空时整节省略。
	answer := ""
	if rc := st.Conclusion.RootCause; rc != "" {
		answer += "问题根因：" + rc + "\n\n"
	}
	answer += "解决方案：" + solution
	if citationText != "" {
		answer += "\n\n" + citationText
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
		// ②结论段先行（31.6 勘误：answer 帧——runner ParseStreamChunk 同款映射
		// → chat.final；EndNodeStream 特判已删，全节点统一聊天协议）
		if err := sess.WriteStream(ctx, stream.OutputSchema{
			Type:  "answer",
			Index: 0,
			Payload: map[string]any{
				"output":      answer,
				"result_type": "answer",
				"chunked":     false,
			},
		}); err != nil {
			return nil, err
		}
		// 31.6：呈现的方案文本用户可见 → assistant History 事件（忠实重放）
		st.AppendHistory(diagstate.HistoryEvent{Role: "assistant", Stage: "confirm", Text: answer})
		cstate.Presented = true
		cstate.PresentedKey = presentationKey(solution, src)
		saveConfirmState(sess, cstate) // 呈现标记入私有 comp state（挂起 commitCMP 前落盘）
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
	kind, via, supplement := ClassifyUserInput(ctx, n.classifier, userInput)
	cstate.Answer = kind
	saveConfirmState(sess, cstate)
	// 31.6：用户应答（原话）→ user History 事件；kind/via 内部判定走日志字段
	st.AppendHistory(diagstate.HistoryEvent{Role: "user", Stage: "confirm", Text: userInput})
	if kind != diagstate.ConfirmAnswered && userInput != "" {
		// 31.7b 决议 2：Extras 只收"新信息"——LLM 途径收 supplement（纯否定
		// 空串不进，杜绝"结论不对"污染检索查询）；保留字途径无补充不进；
		// fallback 途径（无分类器）无抽取能力维持整句并入（spec 已知偏差）。
		extra := supplement
		if via == viaFallback {
			extra = userInput
		}
		if extra != "" {
			st.Features.Extras = append(st.Features.Extras, extra)
		}
		// 31.7b 决议 4：Phase 置 back_kb（kbsearch 重入分流标记；兼具清
		// card_pending 防快道劫持——替代原 PhaseRetrieved 置位）
		st.Phase = diagstate.PhaseBackKb
	}
	logger.Info(logComponentConfirm).
		Str("answer", string(kind)).
		Str("via", via).
		Str("source", string(src)).
		Str("input", truncate(userInput, 80)).
		Msg("confirm answer classified")
	if kind == diagstate.ConfirmAnswered {
		return map[string]any{"action": ActionOutSettle, "diagnosis_state": st}, nil
	}
	// 用户原话已入 History（user/confirm）+ Extras（31.8 决议载体）——
	// 下游（kbsearch 重入归并 / agent 增量 query）从状态链取，不新增字段
	return map[string]any{
		"action":          ActionOutBack,
		"back_source":     string(src),
		"diagnosis_state": st,
	}, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// loadState comp state 优先装载（Serialize 纯数据 map，kbsearch_node.go 同款）；
// comp state 缺失 → inputs 归一化结果回落（首跑形态）。
func (n *ConfirmNode) loadState(sess *session.NodeSessionFacade,
	inputs map[string]any) *diagstate.DiagnosisState {
	// 31.8 修复（J7_2 实证）：diagnosis_state 一律 inputs 装载——confirm 是
	// 状态消费方非写入方：comp state 里是自己上次 saveState 的旧快照，back
	// 重新进入时会把上游最新结论压掉（fresh 误判 false → 方案段不发）。
	// 挂起恢复重放从头执行 Execute 且 inputs 快照全量（④逻辑重跑），无信息丢失。
	_ = sess // 会话仅用于 confirmState 交互私有态（loadConfirmState），不再承载共享态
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
