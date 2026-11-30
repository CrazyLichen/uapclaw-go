package diagnosis

// ──────────────────────────── 导入 ────────────────────────────

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/interaction"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/components"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// problemInputKey 节点输入键（runner 首提传入 ProblemInput）
	problemInputKey = "problem_input"
	// customOptionLabel 中断卡组件项"以上都不是"入口（新组件合法入口，人工确认即 governance）
	customOptionLabel = "以上都不是（请填写）"
)

// ──────────────────────────── 结构体 ────────────────────────────

// IntentNode 意图识别节点（spec 31.3 §1-6；决议 16/17/18 职责收窄：
// 只做图片识别 + 查询文本合成 + 就绪判定，不碰日志原文——日志分析归 AgentNode）。
// 执行步骤顺序忠实 spec §3：①入口归一化 ②特征归集（人工池/机器池）③组件归属
// 三级漏斗 ④就绪判定（零生成式）⑤QueryText 合成；不就绪 → 固定模板中断卡挂起。
type IntentNode struct {
	// WorkflowComponent 8.17 组件基座（槽位模式，勿 override 基座两方法——8.20 拍板⚠️）
	components.WorkflowComponent
	// cfg 诊断工作流自有配置（LoadWorkflowConfig 产物）
	cfg *WorkflowConfig
	// vision 视觉抽取器（nil 时图片附件降级跳过）
	vision *VisionExtractor
	// funnel 漏斗运行时（31.9 装配注入；nil 时仅漏斗①）
	funnel *FunnelRuntime
}

// IntentNodeResult 就绪路径返回（跨节点提交前 KBSearchNode 消费）
type IntentNodeResult struct {
	// State 最新诊断状态（含 QueryText/Findings/Component）
	State *DiagnosisState `json:"diagnosis_state"`
	// Ready 是否就绪（超限放行为 false，KBSearchNode 兜底无组件维度硬凑）
	Ready bool `json:"ready"`
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewIntentNodeComponent 构造 IntentNode 组件（vision/funnel 允许 nil——降级路径）。
func NewIntentNodeComponent(cfg *WorkflowConfig, vision *VisionExtractor, funnel *FunnelRuntime) *IntentNode {
	if cfg == nil {
		cfg = LoadWorkflowConfig("")
	}
	return &IntentNode{cfg: cfg, vision: vision, funnel: funnel}
}

// Execute 节点执行体（对齐 questioner invokeEntry 挂起/恢复语义）。
// 恢复信箱：sess.InteractWithResult 首调 PanicGraphInterrupt 挂起（questioner
// comp.go:635 同款），恢复后返回用户应答 → MergeUserInput 归并 → 重判。
func (n *IntentNode) Execute(ctx context.Context, inputs map[string]any, sess *session.NodeSessionFacade) (map[string]any, error) {
	st, fresh, err := n.loadOrCreateState(sess, inputs)
	if err != nil {
		return nil, err
	}
	// ②特征归集（首跑一次，挂起恢复不重跑视觉抽取）：Symptom 已在装载时合成；
	// 本步做附件预处理（仅图片；document 只取元信息进查询合成，不解析）
	if fresh {
		n.collectFeatures(st, inputs)
	}
	for {
		// ④就绪判定（零生成式）
		if IsReady(st) || st.GuidanceRounds >= n.cfg.GuidanceRoundsLimit {
			// ⑤QueryText 合成（就绪路径；超限放行路径同样合成——空字段跳过）
			st.QueryText = BuildQueryText(st, problemAttachments(inputs))
			n.saveState(sess, st)
			ready := IsReady(st)
			logger.Info(logComponent).
				Bool("ready", ready).
				Int("guidance_rounds", st.GuidanceRounds).
				Msg("intent node finished")
			return map[string]any{"diagnosis_state": st, "ready": ready}, nil
		}
		// 不就绪 → 轮数预增 → 固定模板中断卡（首调 PanicGraphInterrupt 挂起）。
		// 轮数语义 = 卡片抛出次数：调用返回 = 消费了待用恢复输入（未真正抛新卡）
		// → 回退计数；panic 挂起路径计数保留（挂起态携带轮数，spec §3.4）。
		st.GuidanceRounds++
		n.saveState(sess, st)
		ans, err := sess.InteractWithResult(ctx, buildIntentCard(st, n.funnel))
		if err != nil {
			return nil, err
		}
		st.GuidanceRounds--
		// 恢复归并：点卡应答与裸聊天文本收敛同一入口（节点不感知入口差异）
		MergeUserInput(st, answerText(ans), n.componentList(), n.funnel)
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// loadOrCreateState 状态装载：comp state（挂起恢复可见，CommitCmp 保证）优先，
// 回落 global state（引擎重放/新节点会话）；两者皆缺 → 从 inputs 的 ProblemInput
// 新建（首跑）。spec 31.3 实现注记：诊断状态以同键 diagnosis_state 双写
// comp+global（comp 保挂起恢复可见性，global 供 runner/引擎节点完成时 commit 消费——
// 31.9 装配回填验证）。
func (n *IntentNode) loadOrCreateState(sess *session.NodeSessionFacade, inputs map[string]any) (*DiagnosisState, bool, error) {
	if v, err := sess.GetState(state.StringKey(diagnosisGraphStateKey)); err == nil && v != nil {
		if st, ok := v.(*DiagnosisState); ok {
			return st, false, nil
		}
	}
	if v, err := sess.GetGlobalState(state.StringKey(diagnosisGraphStateKey)); err == nil && v != nil {
		if st, ok := v.(*DiagnosisState); ok {
			return st, false, nil
		}
	}
	// 首跑：从 ProblemInput 新建（31.1 Validate 必填校验已在上游完成）
	pi, ok := inputs[problemInputKey].(*ProblemInput)
	if !ok || pi == nil {
		return nil, false, fmt.Errorf("intent node: 缺少 problem_input（首跑必传）")
	}
	// ②特征归集·人工池：Symptom = title+description 归一化原貌（零提取，spec §3 第 2 条）
	return &DiagnosisState{
		Features: DiagnosisFeatures{
			Symptom: NormalizeText(pi.Title) + " " + NormalizeText(pi.Description),
		},
	}, true, nil
}

// collectFeatures 特征归集（首跑）：Symptom 已在 loadOrCreateState 合成；
// 本步做附件预处理（仅 Kind=image → 视觉抽取；document 只取元信息进查询合成，
// 不解析——日志分析归 AgentNode）。
func (n *IntentNode) collectFeatures(st *DiagnosisState, inputs map[string]any) {
	atts := problemAttachments(inputs)
	if n.vision == nil || len(atts) == 0 {
		return
	}
	var images []ProblemAttachment
	for _, a := range atts {
		if a.Kind == "image" {
			images = append(images, a)
		}
	}
	if len(images) == 0 {
		return
	}
	mf, err := n.vision.ExtractImages(context.Background(), images)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("vision extraction failed, skipping")
		return
	}
	st.MachineFindings = mf
}

// saveState 双写 comp+global（见 loadOrCreateState 注记）。
func (n *IntentNode) saveState(sess *session.NodeSessionFacade, st *DiagnosisState) {
	sess.UpdateState(map[string]any{diagnosisGraphStateKey: st})
	sess.UpdateGlobalState(ToGraphState(st))
}

// componentList 卡片 options 的清单来源：funnel 合并清单优先（含库内聚合），
// 回落静态配置清单。
func (n *IntentNode) componentList() []ComponentConfig {
	if n.funnel != nil && len(n.funnel.Components) > 0 {
		return n.funnel.Components
	}
	return n.cfg.Components
}

// problemAttachments 从 inputs 取附件引用（缺省空）。
func problemAttachments(inputs map[string]any) []ProblemAttachment {
	pi, ok := inputs[problemInputKey].(*ProblemInput)
	if !ok || pi == nil {
		return nil
	}
	return pi.Attachments
}

// answerText 恢复应答取文本：string 直取；InteractiveInput 取 RawInputs 文本
// （PlainText 契约）；其他 fmt 化（宁多勿丢）。
func answerText(ans any) string {
	switch v := ans.(type) {
	case nil:
		return ""
	case string:
		return v
	default:
		if ii, ok := v.(*interaction.InteractiveInput); ok {
			return ii.PlainText()
		}
		return fmt.Sprintf("%v", v)
	}
}

// buildIntentCard 固定模板 ask_user 卡（零生成式，spec §6）：questions 只列缺的
// 字段（现状下实际只缺组件）；组件项 options = 合并清单（funnel 有向量面时按
// 与 Symptom 相似度预排序）+ 尾部"以上都不是（请填写）"custom_input；漏斗③
// hint 拼进组件项 question 文案。
func buildIntentCard(st *DiagnosisState, funnel *FunnelRuntime) map[string]any {
	questions := []map[string]any{}
	if strings.TrimSpace(st.Features.Component) == "" {
		question := "请选择出现问题的组件（可直接输入填写）："
		if funnel != nil && funnel.Embedder != nil {
			if hint, ok := extractComponentHint(funnel, st); ok {
				question = fmt.Sprintf("您提到了「%s」，是否属于以下组件？也可直接输入填写：", hint)
			}
		}
		questions = append(questions, map[string]any{
			"key":          "component",
			"question":     question,
			"options":      cardOptions(st, funnel),
			"multi_select": false,
			"custom_input": true,
		})
	}
	return map[string]any{
		"component": "intent",
		"questions": questions,
	}
}

// cardOptions 组件项 options：合并清单按与 Symptom 的 embedding 相似度预排序
// （最可能排前，提升点选率；无向量面保持清单序）+ 尾部 custom_input 入口。
func cardOptions(st *DiagnosisState, funnel *FunnelRuntime) []string {
	comps := funnelComponentNames(funnel)
	if funnel != nil && funnel.Embedder != nil && len(funnel.Vecs) > 0 {
		qv, err := funnel.Embedder.EmbedQuery(context.Background(), st.Features.Symptom)
		if err == nil {
			type scored struct {
				name  string
				score float64
			}
			list := make([]scored, 0, len(comps))
			for _, name := range comps {
				s := 0.0
				if v, has := funnel.Vecs[name]; has {
					s = CosineSimilarity(qv, v)
				}
				list = append(list, scored{name, s})
			}
			sort.SliceStable(list, func(i, j int) bool { return list[i].score > list[j].score })
			comps = make([]string, 0, len(list))
			for _, it := range list {
				comps = append(comps, it.name)
			}
		}
	}
	return append(comps, customOptionLabel)
}

// funnelComponentNames funnel 合并清单名字列表（nil 回落 nil，由调用方处理）。
func funnelComponentNames(funnel *FunnelRuntime) []string {
	if funnel == nil {
		return nil
	}
	names := make([]string, 0, len(funnel.Components))
	for _, c := range funnel.Components {
		names = append(names, c.Name)
	}
	return names
}

// extractComponentHint 漏斗③（LLM 结构化抽取清单外提及，不采信只提示）。
// LLM 调用挂在 FunnelRuntime（31.9 装配注入 hintInvoker）；无注入则跳过。
func extractComponentHint(funnel *FunnelRuntime, st *DiagnosisState) (string, bool) {
	if funnel.HintInvoker == nil {
		return "", false
	}
	return funnel.HintInvoker(st.Features.Symptom)
}
