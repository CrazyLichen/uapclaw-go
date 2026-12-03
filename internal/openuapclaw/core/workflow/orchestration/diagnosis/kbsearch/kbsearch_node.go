package kbsearch

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/components"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/guidance"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

const logComponentNode = logger.ComponentAgentCore

// retrieveTopK 检索候选集大小（判定输入；业界 rerank 候选 50-75 上限内的
// 节点侧收敛值——召回/精排在 KB 编排层已按其 TopK 完成）
const retrieveTopK = 8

// ActionOut 条件边出口动作常量（Execute 返回 outputs["action"] 的取值闭集；
// 31.9 装配层 router 表驱动消费，禁止魔法串）。
const (
	// ActionOutConfirm 单向命中 → ConfirmNode（⤴️31.7，本批缺位走边界出口）
	ActionOutConfirm = "confirm"
	// ActionOutUpgradeBusiness history 无命中/超限 → scope 置位 business 升级重查
	ActionOutUpgradeBusiness = "upgrade_business"
	// ActionOutAgent business 无命中/超限 → 放行 AgentNode（⤴️31.6，本批缺位走边界出口）
	ActionOutAgent = "agent"
)

// QueryRewriteFunc 查询改写执行（13.24 QueryRewriter 包装注入；nil=改写不可用，
// 走确定性查询照跑——31.4 §4.2 失败降级纪律）
type QueryRewriteFunc func(ctx context.Context, query string) (string, error)

// ──────────────────────────── 结构体 ────────────────────────────

// KBSearchNode 检索节点（31.5 spec §3 双节点形态：HistoryKBSearchNode /
// BusinessKBSearchNode 共享同一执行体，差异仅 scope 与无命中终点——
// 主 spec §3.6"单节点参数化"勘误后的业界对齐形态）。
// 编排序（spec §3.2 八步，规则 9.3 步骤边界可对应）：①检索（RetrievalAndRank）
// ②候选确定性聚合（三元组链"表象→根因类别"字段聚合）③判方向（JudgeDirection
// 纯函数）→ 四分支：单向提交（含引用）/ 多向判别式引导挂起 / 无命中改写重查
// （31.4 ShouldRewrite+闩锁）/ scope 升级或放行 AgentNode。
type KBSearchNode struct {
	// WorkflowComponent 8.17 组件基座（槽位模式，勿 override 基座两方法）
	components.WorkflowComponent
	// cfg 诊断工作流配置（轮数上限/改写模式）
	cfg *diagstate.WorkflowConfig
	// deps 检索装配依赖（KB 具体类型；History 标记 scope 形态）
	deps RetrievalDeps
	// guidance 判别式引导运行时（nil = 引导能力不可用，多向按超限路径兜底）
	guidance *guidance.GuidanceRuntime
	// rewrite 查询改写执行（nil=不可用）
	rewrite QueryRewriteFunc
	// history scope 形态：true=HistoryKBSearchNode / false=BusinessKBSearchNode
	history bool
	// component 卡片组件名（挂起卡 component 字段）
	component string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewHistoryKBSearchNode 构造历史工单库检索节点（sys-diagnosis-history 实例注入）
func NewHistoryKBSearchNode(cfg *diagstate.WorkflowConfig, deps RetrievalDeps,
	guidanceRt *guidance.GuidanceRuntime, rewrite QueryRewriteFunc) *KBSearchNode {
	return newKBSearchNode(cfg, deps, guidanceRt, rewrite, true, "history_kbsearch")
}

// NewBusinessKBSearchNode 构造业务知识库检索节点（sys-diagnosis-business 实例注入）
func NewBusinessKBSearchNode(cfg *diagstate.WorkflowConfig, deps RetrievalDeps,
	guidanceRt *guidance.GuidanceRuntime, rewrite QueryRewriteFunc) *KBSearchNode {
	return newKBSearchNode(cfg, deps, guidanceRt, rewrite, false, "business_kbsearch")
}

// Execute 节点执行体（对齐 IntentNode 挂起/恢复语义：sess.InteractWithResult
// 首调 PanicGraphInterrupt 挂起，恢复后返回应答 → MergeGuidanceAnswers 归并 →
// 重检索；轮数语义 = 判别卡抛出次数，恢复消费不计数）。
// 返回 action 出口（Pregel 条件边消费）：
//
//	confirm          单向命中（proposal=方案文本+citations=参考来源）
//	upgrade_business history 无命中/超限 → 升级业务库
//	agent            business 无命中/超限 → 放行 AgentNode
func (n *KBSearchNode) Execute(ctx context.Context, inputs map[string]any,
	sess *session.NodeSessionFacade) (map[string]any, error) {
	st := n.loadOrCreateState(sess, inputs)
	loop := loadLoopState(sess)
	rewritten := false // 改写重查每轮判定最多一次（防闩锁+失败降级的无限循环）
	scope := n.scope()
	// ⓪confirm 重入感知（31.8 决议 14：不再读 inputs["confirm_feedback"] 传参键——
	// loop.ProposedDigest 非零 = 本节点已提出过结论 = confirm 未解决退回重跑；
	// 用户补充文本由 confirm 侧并入 Extras（共享特征池），此处无需重复归并）。
	// 查询现拼（新特征自动并入）+ 改写重检索；去重判定在检索后（先重写后比对，
	// spec 31.7 §5.1 用户纠偏顺序）。
	if loop.ProposedDigest {
		cur := composeQuery(st, loop)
		if n.cfg.QueryRewrite != diagstate.RewriteModeOff && n.rewrite != nil {
			if q, qerr := n.rewrite(ctx, cur); qerr == nil && q != "" {
				loop.RewrittenCore = q
			} else if qerr != nil {
				logger.Warn(logComponentNode).Err(qerr).
					Msg("confirm reentry: query rewrite failed, fallback to deterministic query")
			}
		}
		st.Trail = append(st.Trail, traceEntry("kbsearch", fmt.Sprintf(
			"confirm_reentry scope=%s extras=%d", scope, len(st.Features.Extras))))
		logger.Info(logComponentNode).
			Str("scope", string(scope)).
			Int("extras_count", len(st.Features.Extras)).
			Msg("kbsearch confirm reentry detected via loop state")
	}
	for {
		// ①检索 + hit 加权（kb 域编排层已含 rerank 精排与阈值粗筛；查询现拼——
		// 31.8 决议 12：核心段=RewrittenCore 或 Symptom+Extras，固定段现拼）
		res, rerr := RetrievalAndRank(ctx, n.deps, composeQuery(st, loop), retrieveTopK)
		if rerr != nil {
			return nil, rerr
		}
		// ②候选确定性聚合（三元组链字段聚合，无聚类算法；31.8：迁 loop state）
		cands := AggregateCandidates(res)
		loop.RecallCandidates = cands
		// ③判方向（scope=节点实例静态属性，31.8 决议 4：State 不携带 Scope）
		dir, act := JudgeDirection(cands, scope, st.GuidanceRounds, n.cfg.GuidanceRoundsLimit)
		hitDocs := collectHitDocIDs(res)
		// 业务库特例：普通文档命中（无三元组根因分歧，cands 空）→ 即确认出口
		// （主 spec §3.3"业务库命中→wait_confirm"；根因两跳验证是历史库语义）
		if !n.history && act == ActRewriteOrAgent && len(res) > 0 && len(cands) == 0 {
			dir, act = diagstate.DirectionSingle, ActConfirm
		}
		switch act {
		case ActConfirm:
			// 同库去重（31.7 §5.2；31.8 决议 14：分桶迁 loop state）：top1 doc_id
			// 与本库已提集合比对——已提出过 = 无新结论，转升级下行（不重复骚扰）；
			// 未提出过 = 登记 + 提交。首跑集合为空必通过（保底一次执行）。
			topDoc := topDocID(res)
			if containsDocID(loop.ProposedByScope[string(scope)], topDoc) {
				logger.Info(logComponentNode).
					Str("scope", string(scope)).
					Str("top_doc", topDoc).
					Msg("kbsearch reentry: top1 already proposed, no new conclusion")
				st.Trail = append(st.Trail, traceEntry("kbsearch", fmt.Sprintf(
					"scope=%s dedup_hit doc=%s", scope, topDoc)))
				return n.exitAction(sess, st, loop, scope)
			}
			loop.ProposedByScope = appendProposedDocID(loop.ProposedByScope, string(scope), topDoc)
			proposal, citations := n.buildProposal(res)
			// 结论入状态链（31.8 决议 14：DiagnosisConclusion 结构化载体——
			// RootCause 取候选聚合 top1；Troubleshooting 31.5b 判定树细化，
			// 案例排查段暂并入 Solution 全文）：
			rc := ""
			if len(cands) > 0 {
				rc = cands[0].RootCause
			}
			st.Conclusion = diagstate.DiagnosisConclusion{
				RootCause:   rc,
				Solution:    proposal,
				Citations:   hitDocs,
				SourceScope: scope,
			}
			loop.ProposedDigest = true
			st.Trail = append(st.Trail, traceEntry("kbsearch", fmt.Sprintf(
				"scope=%s direction=single hit_docs=%d", scope, len(hitDocs))))
			n.saveState(sess, st, loop)
			logger.Info(logComponentNode).
				Str("scope", string(scope)).
				Int("hit_docs", len(hitDocs)).
				Msg("kbsearch single hit, submitting conclusion")
			// 结论出口（31.8：outputs.conclusion 结构化；proposal/citations 独立键
			// 仅兼容保留——confirm transformer 31.7 接回批切 Conclusion 消费）
			return map[string]any{
				"action":          ActionOutConfirm,
				"diagnosis_state": st,
				"proposal":        proposal,
				"citations":       citations,
			}, nil
		case ActGuide:
			merged, gerr := n.runGuidance(ctx, sess, st, loop, cands)
			if gerr != nil {
				return nil, gerr // GraphInterrupt 挂起向上传播（IntentNode 同链）
			}
			// 恢复路径：Interact 同步返回队列应答（引擎重放到同一调用点，
			// 恢复输入只进绑定执行——决议 23）→ 就地归并 → 重检索
			// （31.4 示例语义：特征并入 → 重新检索）
			if !merged {
				continue // 失配丢弃不计数（31.4 引导版归并纪律）
			}
			n.saveState(sess, st, loop)
			continue
		case ActRewriteOrUpgrade, ActRewriteOrAgent, ActAgent:
			// 三出口共用改写前援（31.4 §4；31.8：闩锁/改写产物迁 loop state，
			// ShouldRewrite 闩锁入参化——固定段永不进改写，决议 12）
			if !rewritten && diagstate.ShouldRewrite(st, loop.RewriteLatched, dir, n.cfg.GuidanceRoundsLimit, n.cfg.QueryRewrite) {
				// 改写重查一次（闩锁置位 loop state；失败回落确定性结果照跑）
				loop.RewriteLatched = true
				if n.rewrite != nil {
					if q, qerr := n.rewrite(ctx, composeQuery(st, loop)); qerr == nil && q != "" {
						loop.RewrittenCore = q
					} else if qerr != nil {
						logger.Warn(logComponentNode).Err(qerr).
							Msg("query rewrite failed, fallback to deterministic query")
					}
				}
				rewritten = true
				n.saveState(sess, st, loop)
				continue
			}
			if !diagstate.ShouldRewrite(st, loop.RewriteLatched, dir, n.cfg.GuidanceRoundsLimit, n.cfg.QueryRewrite) && dir == diagstate.DirectionNone {
				logger.Info(logComponentNode).
					Str("scope", string(scope)).
					Str("reason", "no_supplement").
					Msg("rewrite_skipped")
			}
			return n.exitAction(sess, st, loop, scope)
		}
	}
}

// AggregateCandidates 导出供测试与 AgentNode 复用（委托非导出实现）。
func AggregateCandidates(res []common.RetrievalResult) []diagstate.RootCauseCandidate {
	return aggregateCandidates(res)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// newKBSearchNode 共享构造（InvokeFn 槽承载 Execute，8.17 基座同款）
func newKBSearchNode(cfg *diagstate.WorkflowConfig, deps RetrievalDeps,
	guidanceRt *guidance.GuidanceRuntime, rewrite QueryRewriteFunc,
	history bool, component string) *KBSearchNode {
	if cfg == nil {
		cfg = diagstate.LoadWorkflowConfig("")
	}
	n := &KBSearchNode{cfg: cfg, deps: deps, guidance: guidanceRt,
		rewrite: rewrite, history: history, component: component}
	n.InvokeFn = func(ctx context.Context, inputs map[string]any, sess *session.NodeSessionFacade,
		_ iface.ModelContext) (map[string]any, error) {
		return n.Execute(ctx, inputs, sess)
	}
	return n
}

// scope 节点 scope 形态
func (n *KBSearchNode) scope() diagstate.DiagnosisScope {
	if n.history {
		return diagstate.ScopeHistory
	}
	return diagstate.ScopeBusiness
}

// loadState 节点状态装载：inputs["diagnosis_state"]（图编排 ${src.diagnosis_state}
// 映射透传）经 JSON 往返还原；缺失 → nil（loadOrCreateState 回落空状态）
func loadState(inputs map[string]any) *diagstate.DiagnosisState {
	raw, ok := inputs["diagnosis_state"]
	if !ok || raw == nil {
		return nil
	}
	data, err := json.Marshal(raw)
	if err != nil {
		logger.Warn(logComponentNode).
			Err(err).
			Msg("kbsearch load state: marshal upstream diagnosis_state failed")
		return nil
	}
	st := &diagstate.DiagnosisState{}
	if err := json.Unmarshal(data, st); err != nil {
		logger.Warn(logComponentNode).
			Err(err).
			Msg("kbsearch load state: upstream diagnosis_state shape mismatch")
		return nil
	}
	return st
}

// loadOrCreateState 状态装载（对齐 IntentNode 同名纪律：comp state 优先——
// 挂起恢复重放时 inputs 经映射拿到的是上游 io_state 陈旧快照（判别轮数回退，
// 引导多轮挂起永不收敛），自身 comp state 才是最新（saveState 已提交）；
// 首跑 comp state 缺失时回落 inputs 映射（图编排上游透传）。
func (n *KBSearchNode) loadOrCreateState(sess *session.NodeSessionFacade,
	inputs map[string]any) *diagstate.DiagnosisState {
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
	if st := loadState(inputs); st != nil {
		return st
	}
	return &diagstate.DiagnosisState{}
}

// saveState 写 comp state（挂起恢复可见；Serialize 纯数据 map，questioner 同款；
// 31.8：同步保存节点私有 loop state——两键同 CommitCmp 提交）
func (n *KBSearchNode) saveState(sess *session.NodeSessionFacade, st *diagstate.DiagnosisState,
	loop *kbsearchLoopState) {
	sess.UpdateState(map[string]any{diagstate.StateKey(): st.Serialize()})
	saveLoopState(sess, loop)
}

// aggregateCandidates 候选聚合：三元组 chunk（metadata.triple）predicate 含
// "根因/root" → Object 为根因类别，同 Object 聚合并累计 hit_count；普通 chunk
// 不产候选（仅计 hit 文档）。检索侧确定性聚合，无聚类算法（31.4 §2.1 决议）。
func aggregateCandidates(res []common.RetrievalResult) []diagstate.RootCauseCandidate {
	order := []string{}
	byRC := map[string]*diagstate.RootCauseCandidate{}
	for _, r := range res {
		tripleJSON, _ := r.Metadata["triple"].(string)
		if tripleJSON == "" {
			continue
		}
		var tr common.Triple
		if err := json.Unmarshal([]byte(tripleJSON), &tr); err != nil {
			continue
		}
		if !isRootCausePredicate(tr.Predicate) {
			continue
		}
		rc := tr.Object
		if rc == "" {
			continue
		}
		c, ok := byRC[rc]
		if !ok {
			c = &diagstate.RootCauseCandidate{RootCause: rc, CaseSummary: r.Text}
			byRC[rc] = c
			order = append(order, rc)
		}
		if hc, _ := r.Metadata["hit_count"].(float64); hc > 0 {
			c.HitCount += int(hc)
		}
	}
	out := make([]diagstate.RootCauseCandidate, 0, len(order))
	for _, k := range order {
		out = append(out, *byRC[k])
	}
	return out
}

// isRootCausePredicate 根因谓词判定（确定性规则，对齐主 spec §5.3 谓词合法边表：
// "归类"=表象→根因类别（SettleNode 沉淀构造的标准谓词）；兼容"根因/root_cause"
// 自由文本变体——业务库 LLM OpenIE 抽取不产固定谓词，历史库以"归类"为准）
func isRootCausePredicate(predicate string) bool {
	return predicate == "归类" || containsAny(predicate, "根因", "root_cause")
}

// collectHitDocIDs 命中文档 id 汇集（去重保序；SettleNode 消费）
func collectHitDocIDs(res []common.RetrievalResult) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, r := range res {
		if r.DocID == "" || seen[r.DocID] {
			continue
		}
		seen[r.DocID] = true
		out = append(out, r.DocID)
	}
	return out
}

// buildProposal 方案文本 + 引用分节：top 结果整段文本（无 LLM 无 delta）+ 参考来源
func (n *KBSearchNode) buildProposal(res []common.RetrievalResult) (string, string) {
	top := ""
	if len(res) > 0 {
		top = res[0].Text
	}
	var hist, biz []common.RetrievalResult
	if n.history {
		hist = res
	} else {
		biz = res
	}
	return top, RenderCitations(hist, biz)
}

// runGuidance 判别式引导挂起（引擎标准中断流程）：GenerateQuestions（失败回落
// FallbackQuestions，轮数照常）→ 轮数预增 → InteractWithResult——首调
// PanicGraphInterrupt 挂起（卡随中断载荷出站）；恢复 = 引擎重启图循环、本节点
// 从头重新执行（非断点续跑），重跑的确定性路径（同库同查询 → 判方向结果不变）
// 再次到达本 Interact 调用点，队列应答被第一个 Interact 同步弹出 → 轮数回退 →
// 应答就地归并（问题清单 qs 为词法局部变量，天然绑定）。队列按 nodeID 分区
// （workflow_state 投递键 + compState 队列均为节点命名空间，读后即清），跨节点
// 无污染——即使恢复时检索波动致判方向翻转为单向、应答滞留本节点队列，也随
// 本节点终态消亡，不影响 ConfirmNode（不同 nodeID 分区）。
// 返回 (false, nil) = 归并失配（丢弃不计数，31.4）。
func (n *KBSearchNode) runGuidance(ctx context.Context, sess *session.NodeSessionFacade,
	st *diagstate.DiagnosisState, loop *kbsearchLoopState,
	cands []diagstate.RootCauseCandidate) (bool, error) {
	qs, err := n.guidance.GenerateQuestions(ctx, cands, st)
	if err != nil || len(qs) == 0 {
		if err != nil {
			logger.Warn(logComponentNode).Err(err).
				Msg("guidance generation failed, fallback card")
		}
		qs = guidance.FallbackQuestions()
	}
	card := map[string]any{"component": n.component, "questions": qs}
	st.GuidanceRounds++
	n.saveState(sess, st, loop)
	ans, err := sess.InteractWithResult(ctx, card)
	if err != nil {
		return false, err // 首调挂起 panic 向上传播（questioner 同链）
	}
	st.GuidanceRounds--
	// runtime buildInteractiveInputFromAnswers 产出形态解包（{"answers": {...}}；
	// 裸文本/裸 map 不经此包装——IntentNode.ExtractUserAnswer 同款）
	if m, ok := ans.(map[string]any); ok {
		if inner, has := m["answers"]; has {
			ans = inner
		}
	}
	_, merged := guidance.MergeGuidanceAnswers(st, qs, ans)
	if merged {
		logger.Info(logComponentNode).
			Int("extras_count", len(st.Features.Extras)).
			Msg("guidance answer merged, re-retrieving")
	}
	return merged, nil
}

// exitAction scope 升级/放行动作出口：history → upgrade_business；business → agent
// （只进不退，主 spec §3.3 状态机；31.8 决议 4：scope 不写 State——节点实例静态
// 属性承载，条件边按 outputs.action 路由）
func (n *KBSearchNode) exitAction(sess *session.NodeSessionFacade,
	st *diagstate.DiagnosisState, loop *kbsearchLoopState,
	scope diagstate.DiagnosisScope) (map[string]any, error) {
	st.Trail = append(st.Trail, traceEntry("kbsearch", fmt.Sprintf(
		"scope=%s exit=no_final_hit", scope)))
	// [31.7 拆除] 旧"空 proposal 键兜底"随 settle 双键模板一并撤销——终组件
	// inputs 置 nil 后无变量等待语义（spec 31.7 §8）
	if n.history {
		n.saveState(sess, st, loop)
		return map[string]any{"action": ActionOutUpgradeBusiness, "diagnosis_state": st}, nil
	}
	n.saveState(sess, st, loop)
	return map[string]any{"action": ActionOutAgent, "diagnosis_state": st}, nil
}

// traceEntry 沿用 guidance 包同款 Trail 条目形态
func traceEntry(header, text string) string {
	return header + ": " + text
}

// containsAny s 含任一子串
func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if sub != "" && strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// topDocID 检索结果 top1 的 doc_id（res[0]；空集返回空串）
func topDocID(res []common.RetrievalResult) string {
	if len(res) == 0 {
		return ""
	}
	return res[0].DocID
}

// containsDocID 分桶集合查重（nil/空集安全）
func containsDocID(ids []string, id string) bool {
	if id == "" {
		return false
	}
	for _, v := range ids {
		if v == id {
			return true
		}
	}
	return false
}

// appendProposedDocID 分桶集合登记（nil map 初始化；去重追加；31.8：键为 scope 字符串）
func appendProposedDocID(m map[string][]string, scope, id string) map[string][]string {
	if id == "" {
		return m
	}
	if m == nil {
		m = map[string][]string{}
	}
	if !containsDocID(m[scope], id) {
		m[scope] = append(m[scope], id)
	}
	return m
}

// diagStr any → string 安全提取（confirm 重入入口 feedback 提取用）
func diagStr(v any) string { s, _ := v.(string); return s }
