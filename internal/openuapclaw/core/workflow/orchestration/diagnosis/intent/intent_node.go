package intent

// ──────────────────────────── 导入 ────────────────────────────

import (
	"context"
	"encoding/json"
	"fmt"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	iface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/components"
)

// ──────────────────────────── 常量 ────────────────────────────

// ──────────────────────────── 结构体 ────────────────────────────

// IntentNode 意图识别节点（spec 31.3 §1-6；决议 16/17/18 职责收窄：
// 只做图片识别 + 查询文本合成 + 就绪判定，不碰日志原文——日志分析归 AgentNode）。
// 执行步骤顺序忠实 spec §3：①入口归一化 ②特征归集（人工池/机器池）③组件归属
// 三级漏斗 ④就绪判定（零生成式）⑤QueryText 合成；不就绪 → 固定模板中断卡挂起。
type IntentNode struct {
	// WorkflowComponent 8.17 组件基座（槽位模式，勿 override 基座两方法——8.20 拍板⚠️）
	components.WorkflowComponent
	// cfg 诊断工作流自有配置（diagstate.LoadWorkflowConfig 产物）
	cfg *diagstate.WorkflowConfig
	// vision 视觉抽取器（nil 时图片附件降级跳过）
	vision *VisionExtractor
	// funnel 漏斗运行时（31.9 装配注入；nil 时仅漏斗①）
	funnel *FunnelRuntime
}

// IntentNodeResult 就绪路径返回（跨节点提交前 KBSearchNode 消费）
type IntentNodeResult struct {
	// State 最新诊断状态（含 Features/Conclusion 等）
	State *diagstate.DiagnosisState `json:"diagnosis_state"`
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewIntentNodeComponent 构造 IntentNode 组件（vision/funnel 允许 nil——降级路径）。
// InvokeFn 槽承载 execute（8.17 组件基座批入批出钩子，modelContext 诊断链不消费
// 直传弃用；GraphInterrupt panic 经引擎 vertex.Call recover 转中断 error，
// questioner 同链）。
func NewIntentNodeComponent(cfg *diagstate.WorkflowConfig, vision *VisionExtractor, funnel *FunnelRuntime) *IntentNode {
	if cfg == nil {
		cfg = diagstate.LoadWorkflowConfig("")
	}
	n := &IntentNode{cfg: cfg, vision: vision, funnel: funnel}
	n.InvokeFn = func(ctx context.Context, inputs map[string]any, sess *session.NodeSessionFacade,
		_ iface.ModelContext) (map[string]any, error) {
		return n.Execute(ctx, inputs, sess)
	}
	return n
}

// Execute 节点执行体（对齐 questioner invokeEntry 挂起/恢复语义）。
// 恢复信箱：sess.InteractWithResult 首调 PanicGraphInterrupt 挂起（questioner
// comp.go:635 同款），恢复后返回用户应答 → MergeUserInput 归并 → 重判。
func (n *IntentNode) Execute(ctx context.Context, inputs map[string]any, sess *session.NodeSessionFacade) (map[string]any, error) {
	pi, err := parseProblemInput(inputs)
	if err != nil {
		return nil, err
	}
	st, fresh, err := n.loadOrCreateState(sess, pi)
	if err != nil {
		return nil, err
	}
	logger.Info(logComponent).
		Str("session_id", sess.GetSessionID()).
		Str("node_id", sess.GetComponentID()).
		Bool("fresh", fresh).
		Str("problem_id", pi.ProblemID).
		Int("guidance_rounds", st.GuidanceRounds).
		Msg("intent node entered")
	// ②特征归集（首跑一次，挂起恢复不重跑视觉抽取）：Symptom 已在装载时合成；
	// 本步做附件预处理（仅图片；document 只取元信息进查询合成，不解析）
	if fresh {
		n.collectFeatures(ctx, st, pi)
	}
	for {
		// ④就绪判定（零生成式）
		if diagstate.IsReady(st) || st.GuidanceRounds >= n.cfg.GuidanceRoundsLimit {
			// ⑤QueryText 合成已迁 kbsearch 现拼（31.8 决议 12：State 不携带查询，
			// 各节点按章节标签规则自拼）
			n.saveState(sess, st)
			ready := diagstate.IsReady(st)
			logger.Info(logComponent).
				Bool("ready", ready).
				Int("guidance_rounds", st.GuidanceRounds).
				Msg("intent node finished")
			// ready 键删除（31.5b 决议 6：kbsearch 经 state.Features.Component
			// 自判 IsReady——跨节点映射面收敛，31.8 §3 同方向）
			return map[string]any{"diagnosis_state": st}, nil
		}
		// 不就绪 → 轮数预增 → 固定模板中断卡（首调 PanicGraphInterrupt 挂起）。
		// 轮数语义 = 卡片抛出次数：调用返回 = 消费了待用恢复输入（未真正抛新卡）
		// → 回退计数；panic 挂起路径计数保留（挂起态携带轮数，spec §3.4）。
		st.GuidanceRounds++
		// 31.6：卡文案用户可见 → assistant History 事件（忠实重放）
		card := buildIntentCard(ctx, st, n.componentList(), n.funnel)
		st.AppendHistory(diagstate.HistoryEvent{Role: "assistant", Stage: "intent", Text: cardQuestionText(card)})
		n.saveState(sess, st)
		logger.Info(logComponent).
			Str("session_id", sess.GetSessionID()).
			Int("round", st.GuidanceRounds+1).
			Int("limit", n.cfg.GuidanceRoundsLimit).
			Str("question", cardQuestionText(card)).
			Msg("intent node suspend: features not ready, emit clarify card")
		ans, err := sess.InteractWithResult(ctx, card)
		if err != nil {
			return nil, err
		}
		st.GuidanceRounds--
		// 恢复归并：点卡应答与裸聊天文本收敛同一入口（节点不感知入口差异）
		answers := ExtractUserAnswer(ans)
		MergeUserInput(ctx, st, answers, n.componentList(), n.funnel)
		logger.Info(logComponent).
			Str("session_id", sess.GetSessionID()).
			Int("answers", len(answers)).
			Str("component", st.Features.Component).
			Int("extras", len(st.Features.Extras)).
			Msg("intent node resumed: user answer merged")
	}
}

// cardQuestionText 卡面首个 question 文本（31.6：History 卡事件取文案用；
// 形态异常返回空串——AppendHistory 空文本不产出）。plain 降级卡（空清单）无
// questions，回退 message 字段（buildIntentCard plain 分支同源）。
func cardQuestionText(card map[string]any) string {
	qs, _ := card["questions"].([]any)
	if len(qs) == 0 {
		if m, ok := card["message"].(string); ok {
			return m
		}
		return ""
	}
	qm, _ := qs[0].(map[string]any)
	if qm == nil {
		return ""
	}
	q, _ := qm["question"].(string)
	return q
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// parseProblemInput 节点输入契约解析（用户拍板 2026-11-30 终版：**inputs 整体即
// diagstate.ProblemInput 形态**——title/description/attachments/problem_id 顶层平铺，无包裹
// 键；diagnose_problem 工具参数/工单 send params/图编排 io_state 透传同形态，联调
// 接入时运维工具运行可直接输入）。JSON 往返承载（JSON 友好载体往返安全），多余
// 键（引擎注入等）由 Unmarshal 忽略，必填校验走 diagstate.ProblemInput.Validate。
func parseProblemInput(inputs map[string]any) (*diagstate.ProblemInput, error) {
	data, err := json.Marshal(inputs)
	if err != nil {
		return nil, fmt.Errorf("intent node: inputs 序列化失败: %w", err)
	}
	pi := &diagstate.ProblemInput{}
	if err := json.Unmarshal(data, pi); err != nil {
		return nil, fmt.Errorf("intent node: inputs 形态不符（应为 diagstate.ProblemInput JSON 形态）: %w", err)
	}
	if err := pi.Validate(); err != nil {
		return nil, fmt.Errorf("intent node: %w", err)
	}
	return pi, nil
}

// loadOrCreateState 状态装载：comp state（挂起恢复可见，CommitCmp 保证）。
// 值形态两收：内存路径为 *diagstate.DiagnosisState；checkpoint 恢复路径经 JSON 往返为
// map（diagstate.FromMap 还原）——questioner Serialize 同款持久化纪律。皆缺 → 从
// diagstate.ProblemInput 新建（首跑，Validate 已在 parseProblemInput 完成）。
// 决议 22 修订（2026-11-30）：不再双写 global——跨节点流转走节点返回值 →
// 引擎 postInvoke 自动写 io_state（vertex.go:1374-1375），下游经
// GetOutputs/inputsSchema 消费；global 更新不被 CommitCmp/Dump 提交链覆盖。
func (n *IntentNode) loadOrCreateState(sess *session.NodeSessionFacade, pi *diagstate.ProblemInput) (*diagstate.DiagnosisState, bool, error) {
	if v, err := sess.GetState(state.StringKey(diagstate.StateKey())); err == nil && v != nil {
		if m, ok := v.(map[string]any); ok {
			if st := diagstate.FromMap(m); st != nil {
				return st, false, nil
			}
		}
		if st, ok := v.(*diagstate.DiagnosisState); ok {
			return st, false, nil
		}
	}
	// ②特征归集·人工池：Symptom = title+description 归一化原貌（零提取，spec §3 第 2 条）
	st := &diagstate.DiagnosisState{
		Features: diagstate.DiagnosisFeatures{
			Symptom: diagstate.NormalizeText(pi.Title) + " " + diagstate.NormalizeText(pi.Description),
		},
		// 31.8：原始输入随状态链携带（settle 归档 metadata 消费）
		Input: *pi,
	}
	// 31.6：首问与附件引用入 History（忠实重放——AgentNode/改写器的对话史
	// 必须携带首问原文与附件路径，KReal4 真模型实证缺失导致模型"看不到
	// 首问/日志路径"）
	st.AppendHistory(diagstate.HistoryEvent{Role: "user", Stage: "intent",
		Text: st.Features.Symptom})
	for _, a := range pi.Attachments {
		st.AppendHistory(diagstate.HistoryEvent{Role: "user", Stage: "intent",
			Text: fmt.Sprintf("附件[%s] %s：%s", a.Kind, a.Filename, a.Path)})
	}
	return st, true, nil
}

// collectFeatures 特征归集（首跑）：Symptom 已在 loadOrCreateState 合成；
// 本步做附件预处理（仅 Kind=image → 视觉抽取；document 只取元信息进查询合成，
// 不解析——日志分析归 AgentNode）。
func (n *IntentNode) collectFeatures(ctx context.Context, st *diagstate.DiagnosisState, pi *diagstate.ProblemInput) {
	atts := pi.Attachments
	if n.vision == nil || len(atts) == 0 {
		return
	}
	var images []diagstate.ProblemAttachment
	for _, a := range atts {
		if a.Kind == "image" {
			images = append(images, a)
		}
	}
	if len(images) == 0 {
		return
	}
	mf, err := n.vision.ExtractImages(ctx, images)
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("vision extraction failed, skipping")
		return
	}
	st.MachineFindings = mf
}

// saveState 写 comp state（挂起恢复可见，CommitCmp 在挂起前提交）。
// 存 Serialize() 纯数据字段 map（checkpointer JSON 往返安全，questioner 同款：
// UpdateState(map{key: 字段map})，GetState 直得字段 map）。
func (n *IntentNode) saveState(sess *session.NodeSessionFacade, st *diagstate.DiagnosisState) {
	sess.UpdateState(map[string]any{diagstate.StateKey(): st.Serialize()})
}

// componentList 卡片 options 的清单来源：funnel 合并清单优先（含库内聚合），
// 回落静态配置清单。
func (n *IntentNode) componentList() []diagstate.ComponentConfig {
	if n.funnel != nil && len(n.funnel.Components) > 0 {
		return n.funnel.Components
	}
	return n.cfg.Components
}

// ExtractUserAnswer 恢复队列元素 → 归并文本段列表（用户拍板 2026-11-30：
// 对齐聊天模式双形态——点卡=map、文本直答=string，节点内部自判）。
// 形态①（点卡主链，runtime buildInteractiveInputFromAnswers 产出，经 checkpointer
// processInteractiveInputs UserInputs[nodeID] 路由进节点队列，base.go:198-205）：
// map{"answers": {问题文本: 答案string 或 []string}}——逐条取值（__free_text__
// 键同样取值）。
// 形态②（文本直答，聊天框纯文本经 react 桥 buildInteractiveInput fmt.Sprint，
// 或诊断 runner 透传文本）：string 原样。
// 兜底：其他形态 fmt 化（宁多勿丢）。空值不产出段。
func ExtractUserAnswer(ans any) []string {
	switch v := ans.(type) {
	case nil:
		return nil
	case string:
		if s := strings.TrimSpace(v); s != "" {
			return []string{s}
		}
		return nil
	case map[string]any:
		answers, ok := v["answers"].(map[string]any)
		if !ok {
			// 非契约形态的 map：整值 fmt 化兜底（宁多勿丢）
			return []string{fmt.Sprintf("%v", v)}
		}
		var texts []string
		for _, val := range answers {
			switch a := val.(type) {
			case string:
				if s := strings.TrimSpace(a); s != "" {
					texts = append(texts, s)
				}
			case []any:
				var parts []string
				for _, item := range a {
					if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
						parts = append(parts, s)
					}
				}
				if len(parts) > 0 {
					texts = append(texts, strings.Join(parts, ", "))
				}
			case nil:
			default:
				texts = append(texts, fmt.Sprintf("%v", a))
			}
		}
		return texts
	default:
		return []string{fmt.Sprintf("%v", v)}
	}
}

// buildIntentCard 固定模板 ask_user 卡（零生成式，spec §6）：questions 只列缺的
// 字段（现状下实际只缺组件）；组件项 options = 合并清单（funnel 有向量面时按
// 与 Symptom 相似度预排序）+ "Other" 由 converter 内建追加（custom 填写入口）；
// 漏斗③ hint 拼进组件项 question 文案。
// options 契约（interrupt/helpers.go:273-291）：[{label, description}] map 形态，
// 字符串选项会被 converter 丢弃——D-c 修复（2026-11-30）。
// 组件清单为空（无静态配置且库内聚合无果）时降级 plain ask_user（tool_name=
// ask_user + message，converter buildPlainAskUserQuestion 分支）：前端纯自由
// 输入框——结构化空 options 卡连 Other 也会被 converter 吞掉，点选无从谈起。
func buildIntentCard(ctx context.Context, st *diagstate.DiagnosisState, comps []diagstate.ComponentConfig, funnel *FunnelRuntime) map[string]any {
	if strings.TrimSpace(st.Features.Component) == "" && len(comps) == 0 {
		return map[string]any{
			"component": "intent",
			"tool_name": "ask_user",
			"message":   "请描述出现问题的组件：",
		}
	}
	questions := []map[string]any{}
	if strings.TrimSpace(st.Features.Component) == "" {
		question := "请选择出现问题的组件（可选 Other 手动填写）："
		if funnel != nil && funnel.Embedder != nil {
			if hint, ok := extractComponentHint(funnel, st); ok {
				question = fmt.Sprintf("您提到了「%s」，是否属于以下组件？也可选 Other 手动填写：", hint)
			}
		}
		questions = append(questions, map[string]any{
			"question":     question,
			"options":      cardOptions(ctx, st, comps, funnel),
			"multi_select": false,
		})
	}
	return map[string]any{
		"component": "intent",
		"questions": questions,
	}
}

// cardOptions 组件项 options：合并清单（funnel 缺省回落节点配置清单——静态保
// 冷启动）按与 Symptom 的 embedding 相似度预排序（最可能排前，提升点选率；无
// 向量面保持清单序）；形态 [{label, description}]（converter 契约，
// helpers.go:282-291——字符串选项会被丢弃）；Other 由 converter 自动追加。
func cardOptions(ctx context.Context, st *diagstate.DiagnosisState, comps []diagstate.ComponentConfig, funnel *FunnelRuntime) []map[string]any {
	if funnel != nil && funnel.Embedder != nil && len(funnel.Vecs) > 0 {
		qv, err := funnel.Embedder.EmbedQuery(ctx, st.Features.Symptom)
		if err == nil {
			type scored struct {
				idx   int
				score float64
			}
			list := make([]scored, 0, len(comps))
			for i, c := range comps {
				s := 0.0
				// 原型集合 max 聚合（与漏斗②同判据，2026-11-30 勘误②）
				protoBest := -1.0
				if protos, has := funnel.Vecs[c.Name]; has {
					for _, p := range protos {
						if cs := CosineSimilarity(qv, p); cs > protoBest {
							protoBest = cs
						}
					}
				}
				s = protoBest
				list = append(list, scored{i, s})
			}
			sort.SliceStable(list, func(i, j int) bool { return list[i].score > list[j].score })
			ordered := make([]diagstate.ComponentConfig, 0, len(list))
			for _, it := range list {
				ordered = append(ordered, comps[it.idx])
			}
			comps = ordered
		}
	}
	options := make([]map[string]any, 0, len(comps))
	for _, c := range comps {
		options = append(options, map[string]any{"label": c.Name, "description": c.Description})
	}
	return options
}

// extractComponentHint 漏斗③（LLM 结构化抽取清单外提及，不采信只提示）。
// LLM 调用挂在 FunnelRuntime（31.9 装配注入 hintInvoker）；无注入则跳过。
func extractComponentHint(funnel *FunnelRuntime, st *diagstate.DiagnosisState) (string, bool) {
	if funnel.HintInvoker == nil {
		return "", false
	}
	return funnel.HintInvoker(st.Features.Symptom)
}
