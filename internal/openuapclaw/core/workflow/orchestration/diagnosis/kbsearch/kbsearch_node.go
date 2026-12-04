package kbsearch

// ──────────────────────────── 导入 ────────────────────────────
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
	// guidance 判别式引导运行时（nil = 引导能力不可用，多向按超限路径兜底；
	// 31.5b 决议 3：判定树接管后降级为排查步骤素材缺失时的兜底卡）
	guidance *guidance.GuidanceRuntime
	// probe TripleProbe 三入口探测（31.5b 决议 2；nil 安全——Probe 恒空回落聚合）
	probe *TripleProbe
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
	// Phase 快道（2026-12-16 用户拍板 1：状态枚举驱动）——card_pending =
	// 排查/引导卡挂起中（用户未应答的引擎重放）：跳过检索与 LLM 生成，
	// 直接用 loop.LastCard 快照幂等重挂。消费语义由读后清保证（新实例载入
	// 即清 state，不会重复消费）；有应答 → 消费后清 Phase 落入主流程
	// （归并 Extras → 真重检索一次不省）。
	if st.Phase == diagstate.PhaseCardPending && loop.LastCard != nil {
		logger.Info(logComponentNode).
			Str("scope", string(n.scope())).
			Str("last_card_root", loop.LastCardRoot).
			Msg("kbsearch replay: phase=card_pending, skip retrieval/LLM, re-interact cached card")
		ans, err := sess.InteractWithResult(ctx, loop.LastCard)
		if err != nil {
			return nil, err // 重放无应答 → 幂等再挂起
		}
		// 有应答 → 清 Phase。消费语义按卡类型分流（用户定稿）：LastCardRoot
		// 空 = 表象选择卡（kbsearch 唯一自发中断）——点卡锁定表象走单表象
		// 流程；自由文本先 LLM 判别同意与否，不同意进 Extras 重查过滤循环。
		st.Phase = diagstate.PhaseRetrieved
		am := unwrapAnswer(ans)
		if loop.LastCardRoot != "" {
			// 兼容残留防御（排查卡通道已退役）：按自由文本归并
			if am != nil {
				guidance.MergeGuidanceAnswers(st, nil, rawAnswerText(ans))
			}
			loop.SentRootCauses = append(loop.SentRootCauses, loop.LastCardRoot)
			loop.LastCard, loop.LastCardRoot = nil, ""
			n.saveState(sess, st, loop)
		} else if am != nil {
			if t := pickOption(am, symptomOptions(loop.LastCard)); t != "" {
				// 点卡锁定表象：SentSymptoms 防重弹 + 从快照取该表象根因集，
				// 走单表象流程（Top1 直答 confirm；无根因 → 升级）
				loop.SentSymptoms = append(loop.SentSymptoms, t)
				loop.LastCard, loop.LastCardRoot = nil, ""
				n.saveState(sess, st, loop)
				subRoots := filterUnsent(rootsBySymptom(loop.LastRes)[t], loop.SentRootCauses)
				if len(subRoots) == 0 {
					out, err := n.exitAction(sess, st, loop, n.scope())
					return out, err
				}
				steps := collectRootSteps(loop.LastRes)[subRoots[0]]
				loop.SentRootCauses = append(loop.SentRootCauses, subRoots[0])
				_, out, err := n.submitTreeConclusion(sess, st, loop, loop.LastRes,
					nil, nil, n.scope(), subRoots[0], strings.Join(steps, "；"))
				return out, err
			}
			// 自由文本：先 LLM 判别是否认同某表象（guidance.MatchSymptom）——
			// 同意 → 锁定该表象走单表象流程；不同意/不确定 → Extras → 重查过滤
			text := rawAnswerText(ans)
			matched := ""
			if n.guidance != nil {
				if m, merr := n.guidance.MatchSymptom(ctx, symptomOptions(loop.LastCard), text); merr == nil && m != "" {
					matched = m
				} else if merr != nil {
					logger.Warn(logComponentNode).Err(merr).
						Msg("symptom agreement classify failed, treat as disagree")
				}
			}
			if matched != "" {
				loop.SentSymptoms = append(loop.SentSymptoms, matched)
				loop.LastCard, loop.LastCardRoot = nil, ""
				n.saveState(sess, st, loop)
				subRoots := filterUnsent(rootsBySymptom(loop.LastRes)[matched], loop.SentRootCauses)
				if len(subRoots) == 0 {
					out, err := n.exitAction(sess, st, loop, n.scope())
					return out, err
				}
				steps := collectRootSteps(loop.LastRes)[subRoots[0]]
				loop.SentRootCauses = append(loop.SentRootCauses, subRoots[0])
				_, out, err := n.submitTreeConclusion(sess, st, loop, loop.LastRes,
					nil, nil, n.scope(), subRoots[0], strings.Join(steps, "；"))
				return out, err
			}
			guidance.MergeGuidanceAnswers(st, nil, rawAnswerText(ans))
			loop.LastCard, loop.LastCardRoot = nil, ""
			n.saveState(sess, st, loop)
		} else if text := rawAnswerText(ans); text != "" {
			// 裸文本恢复（sendResume query）unwrap 后 am 为 nil——
			// 走表象锁定/判别（与 map 形态应答同语义，用户定稿）
			matched := ""
			if n.guidance != nil {
				if m, merr := n.guidance.MatchSymptom(ctx, symptomOptions(loop.LastCard), text); merr == nil && m != "" {
					matched = m
				} else if merr != nil {
					logger.Warn(logComponentNode).Err(merr).
						Msg("symptom agreement classify failed, treat as disagree")
				}
			}
			if matched != "" {
				loop.SentSymptoms = append(loop.SentSymptoms, matched)
				loop.LastCard, loop.LastCardRoot = nil, ""
				n.saveState(sess, st, loop)
				subRoots := filterUnsent(rootsBySymptom(loop.LastRes)[matched], loop.SentRootCauses)
				if len(subRoots) == 0 {
					out, err := n.exitAction(sess, st, loop, n.scope())
					return out, err
				}
				steps := collectRootSteps(loop.LastRes)[subRoots[0]]
				loop.SentRootCauses = append(loop.SentRootCauses, subRoots[0])
				_, out, err := n.submitTreeConclusion(sess, st, loop, loop.LastRes,
					nil, nil, n.scope(), subRoots[0], strings.Join(steps, "；"))
				return out, err
			}
			guidance.MergeGuidanceAnswers(st, nil, text)
			loop.LastCard, loop.LastCardRoot = nil, ""
			n.saveState(sess, st, loop)
		} else {
			loop.LastCard, loop.LastCardRoot = nil, ""
		}
	}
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
		// ②候选确定性聚合（三元组链字段聚合，无聚类算法；31.8：迁 loop state）+
		// 组件后过滤排序（31.5b 决议 5：一次检索，匹配者排前，空集降级全量）
		res = FavorComponent(res, st.Features.Component)
		cands := AggregateCandidates(res)
		loop.RecallCandidates = cands
		hitDocs := collectHitDocIDs(res)
		// ③判方向（31.5b：history 由判定树接管——决议 1；business 保持个数制
		// 特例，graph 扩展由 KB.Retrieve 编排层 beam search 承担）
		if n.history {
			handled, out, terr := n.executeTree(ctx, sess, st, loop, res, cands,
				hitDocs, scope, &rewritten)
			if terr != nil {
				return nil, terr
			}
			if handled {
				return out, nil
			}
			continue // 判定树挂起恢复/归并后重检索
		}
		dir, act := JudgeDirection(cands, scope, st.GuidanceRounds, n.cfg.GuidanceRoundsLimit)
		// 业务库特例：普通文档命中（无三元组根因分歧，cands 空）→ 即确认出口
		// （主 spec §3.3"业务库命中→wait_confirm"；根因两跳验证是历史库语义）
		if act == ActRewriteOrAgent && len(res) > 0 && len(cands) == 0 {
			dir, act = diagstate.DirectionSingle, ActConfirm
		}
		switch act {
		case ActConfirm:
			// 提交（business 域无自身去重——"已提出转升级"语义由上游 history 层
			// 承担（31.7 §5.2 升级判定在 history dedup 出口）；business 是升级
			// 终点库，提交必须幂等：ConfirmNode 挂起触发引擎全图重放时本节点
			// 二次执行（J7_2 探针实证 business judge ×2），dedup 会把刚提交的
			// 结论误判"无新结论"→agent 缺位→settle→方案段丢失。
			// ConfirmNode Presented 防重播兜底外发重复（同 key 静默、新 key 外发）。
			topDoc := topDocID(res)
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
		rewrite: rewrite, history: history, component: component,
		probe: NewTripleProbe(deps)}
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
	// LLM 生成结果缓存进 loop.LastCard + Phase（用户拍板 1）：恢复重放直接
	// 复用已生成卡幂等重挂，不再重复调 LLM（B 分支挂死根因）
	loop.LastCard, loop.LastCardRoot = card, firstRoot(cands)
	st.Phase = diagstate.PhaseCardPending
	st.GuidanceRounds++
	n.saveState(sess, st, loop)
	ans, err := sess.InteractWithResult(ctx, card)
	if err != nil {
		return false, err // 首调挂起 panic 向上传播（questioner 同链）
	}
	st.GuidanceRounds--
	st.Phase = diagstate.PhaseRetrieved
	loop.LastCard, loop.LastCardRoot = nil, ""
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

// ──────────────────────────── 判定树执行段（31.5b，追加） ────────────────────────────

// judgeTree 构造判定树输入并判定（TripleProbe 接线——决议 2；候选聚合回落）。
func (n *KBSearchNode) judgeTree(ctx context.Context, st *diagstate.DiagnosisState,
	loop *kbsearchLoopState, res []common.RetrievalResult,
	cands []diagstate.RootCauseCandidate) TreeOut {
	titles := candidateTitles(res)
	probe := n.probe.Probe(ctx, st, titles)
	return JudgeTree(TreeInput{
		Roots:        mergeRoots(probe, cands),
		RootSteps:    collectRootSteps(res),
		Symptoms:     SortSymptoms(titles),
		SentRoots:    loop.SentRootCauses,
		SentSymptoms: loop.SentSymptoms,
		HasResults:   len(res) > 0,
	})
}

// executeTree 判定树执行段（31.5b 决议 1/3/4/7；返回 handled=true 表示已产出
// 出口 map；false 表示挂起恢复/归并后需重检索——调用方 continue 外层循环）。
func (n *KBSearchNode) executeTree(ctx context.Context, sess *session.NodeSessionFacade,
	st *diagstate.DiagnosisState, loop *kbsearchLoopState, res []common.RetrievalResult,
	cands []diagstate.RootCauseCandidate, hitDocs []string, scope diagstate.DiagnosisScope,
	rewritten *bool) (bool, map[string]any, error) {
	tree := n.judgeTree(ctx, st, loop, res, cands)
	switch tree.Action {
	case TreeConfirmRoot:
		return n.submitTreeConclusion(sess, st, loop, res, cands, hitDocs, scope,
			tree.RootCause, strings.Join(tree.Steps, "；"))
	case TreeProbeSteps:
		// 2026-12-16 用户定稿：单表象多根因（含单根因同步骤）**不发排查卡**
		// ——Top1 根因直接出结论走 confirm；confirm 循环不受 round 限制，
		// 升级由"无新结果"驱动（SentRootCauses 过滤后 roots 空 → JudgeTree
		// upgrade）。未解决 back 回来（Phase 已由 confirm 清回）重检索 +
		// 重写，SentRootCauses（语义=已出过结论的根因）过滤推进下一个。
		return n.submitTreeConclusion(sess, st, loop, res, cands, hitDocs, scope,
			tree.RootCause, strings.Join(tree.Steps, "；"))
	case TreeSelectSymptom:
		// 表象选择卡受 round 限制（用户定稿：confirm 循环不受限，表象卡受限
		// 达上限直接升级）；守卫判据=已发过的表象数（SentSymptoms 累积）
		if len(loop.SentSymptoms) >= n.cfg.GuidanceRoundsLimit-1 {
			out, err := n.exitAction(sess, st, loop, scope)
			return true, out, err
		}
		card := buildSymptomCard(n.component, tree.Symptoms)
		// 表象选择卡 = kbsearch 唯一自行发卡的中断：Phase 快道承载重放幂等
		//（重放跳过检索直接重挂此卡，零向量调用）
		loop.LastCard, loop.LastCardRoot = card, ""
		loop.LastRes = res // 锁定表象后从快照取根因集（恢复重放跳过检索）
		st.Phase = diagstate.PhaseCardPending
		n.saveState(sess, st, loop)
		ans, err := sess.InteractWithResult(ctx, card)
		if err != nil {
			return false, nil, err // 首调挂起 panic 向上传播（重放不计轮数）
		}
		st.Phase = diagstate.PhaseRetrieved
		loop.LastCard, loop.LastCardRoot = nil, ""
		am := unwrapAnswer(ans)
		if am != nil && pickOption(am, tree.Symptoms) != "" {
			// 点卡表象 → 锁定该表象根因集（决议 1：不同表象返回对应根因）：
			// 单根因 → confirm；多根因 → 当轮转排查步骤卡；已发完 → 升级
			t := pickOption(am, tree.Symptoms)
			loop.SentSymptoms = append(loop.SentSymptoms, t)
			subRoots := filterUnsent(rootsBySymptom(res)[t], loop.SentRootCauses)
			n.saveState(sess, st, loop)
			switch {
			case len(subRoots) == 0:
				out, err := n.exitAction(sess, st, loop, scope)
				return true, out, err
			case len(subRoots) == 1:
				return n.submitTreeConclusion(sess, st, loop, res, cands, hitDocs,
					scope, subRoots[0], strings.Join(collectRootSteps(res)[subRoots[0]], "；"))
			default:
				// 锁定表象后仍多根因：Top1 直答（用户定稿——单表象多根因与
				// 单根因同一步骤，统一走 confirm 确认；不发散查卡）
				steps := collectRootSteps(res)[subRoots[0]]
				return n.submitTreeConclusion(sess, st, loop, res, cands, hitDocs,
					scope, subRoots[0], strings.Join(steps, "；"))
			}
		}
		// 自由文本（用户定稿 3）：先走 guidance LLM 确认用户是否认同某个表象——
		// 同意 → 缩小根因范围（锁定该表象）走单表象流程（Top1 直答 confirm）；
		// 不同意/不确定 → 用户答复进 Extras → 重查并过滤已发过的表象和根因循环
		text := rawAnswerText(ans)
		matched := ""
		if n.guidance != nil {
			if m, merr := n.guidance.MatchSymptom(ctx, tree.Symptoms, text); merr == nil && m != "" {
				matched = m
			} else if merr != nil {
				logger.Warn(logComponentNode).Err(merr).
					Msg("symptom agreement classify failed, treat as disagree")
			}
		}
		if matched != "" {
			// LLM 确认同意某表象 → 锁定该表象根因集走单表象流程
			loop.SentSymptoms = append(loop.SentSymptoms, matched)
			subRoots := filterUnsent(rootsBySymptom(res)[matched], loop.SentRootCauses)
			switch {
			case len(subRoots) == 0:
				out, err := n.exitAction(sess, st, loop, scope)
				return true, out, err
			default:
				steps := collectRootSteps(res)[subRoots[0]]
				loop.SentRootCauses = append(loop.SentRootCauses, subRoots[0])
				return n.submitTreeConclusion(sess, st, loop, res, cands, hitDocs,
					scope, subRoots[0], strings.Join(steps, "；"))
			}
		}
		// 不同意：答复进 Extras → 重查过滤已发表象+根因循环
		guidance.MergeGuidanceAnswers(st, nil, text)
		st.Trail = append(st.Trail, traceEntry("kbsearch",
			fmt.Sprintf("scope=%s select_symptom disagree requery", scope)))
		n.saveState(sess, st, loop)
		return false, nil, nil
	case TreeUpgrade:
		if tree.Exhausted {
			st.Trail = append(st.Trail, traceEntry("kbsearch",
				fmt.Sprintf("scope=%s tree_exhausted roots=%d symptoms=%d",
					scope, len(tree.RootCause), len(tree.Symptoms))))
			out, err := n.exitAction(sess, st, loop, scope)
			return true, out, err
		}
		// 非穷尽（无命中）：history 原改写前援语义保留（决议 4 重查同结果升级
		// 由闩锁一次+exit 语义承担）
		if !*rewritten && diagstate.ShouldRewrite(st, loop.RewriteLatched,
			diagstate.DirectionNone, n.cfg.GuidanceRoundsLimit, n.cfg.QueryRewrite) {
			loop.RewriteLatched = true
			if n.rewrite != nil {
				if q, qerr := n.rewrite(ctx, composeQuery(st, loop)); qerr == nil && q != "" {
					loop.RewrittenCore = q
				} else if qerr != nil {
					logger.Warn(logComponentNode).Err(qerr).
						Msg("query rewrite failed, fallback to deterministic query")
				}
			}
			*rewritten = true
			n.saveState(sess, st, loop)
			return false, nil, nil
		}
		out, err := n.exitAction(sess, st, loop, scope)
		return true, out, err
	}
	out, err := n.exitAction(sess, st, loop, scope)
	return true, out, err
}

// submitTreeConclusion 判定树 confirm 出口（同库去重 + Conclusion 结构化 +
// proposal/citations 兼容键——business ActConfirm 同语义）
func (n *KBSearchNode) submitTreeConclusion(sess *session.NodeSessionFacade,
	st *diagstate.DiagnosisState, loop *kbsearchLoopState,
	res []common.RetrievalResult, cands []diagstate.RootCauseCandidate,
	hitDocs []string, scope diagstate.DiagnosisScope, rc, trouble string,
) (bool, map[string]any, error) {
	// 按 rc 过滤案例（2026-12-16 定稿语义：Top1 直答的 proposal/topDoc 必须取
	// 该根因的案例——全量 res 的 top1 可能是已提过的其他根因案例，dedup 会
	// 误判"无新结论"提前升级；SentRootCauses 过滤推进的正是根因维度）
	var resForRoot []common.RetrievalResult
	if rc != "" {
		for _, r := range res {
			ocr := metaRootCause(r.Metadata)
			obj := fmt.Sprint(r.Metadata["object"])
			matched := ocr == rc || obj == rc
			if !matched {
				// triple JSON 兜底（tripleChunk 场景 object 在嵌套 JSON 串内；
				// fmt.Sprint 类型无关——checkpoint 往返后键值可能退化非 string）
				if tjv, tok := r.Metadata["triple"]; tok {
					var tr map[string]any
					if json.Unmarshal([]byte(fmt.Sprint(tjv)), &tr) == nil {
						matched = fmt.Sprint(tr["object"]) == rc
					}
				}
			}
			if matched {
				resForRoot = append(resForRoot, r)
			}
		}
	}
	if len(resForRoot) == 0 && rc != "" {
		logger.Info(logComponentNode).
			Str("root_cause", rc).
			Int("total", len(res)).
			Msg("kbsearch submit: no cases matched root, upgrade")
		out, err := n.exitAction(sess, st, loop, scope)
		return true, out, err
	}
	proposal, citations := n.buildProposal(resForRoot)
	topDoc := topDocID(resForRoot)
	if containsDocID(loop.ProposedByScope[string(scope)], topDoc) {
		logger.Info(logComponentNode).
			Str("scope", string(scope)).
			Str("top_doc", topDoc).
			Msg("kbsearch reentry: top1 already proposed, no new conclusion")
		st.Trail = append(st.Trail, traceEntry("kbsearch",
			fmt.Sprintf("scope=%s dedup_hit doc=%s", scope, topDoc)))
		out, err := n.exitAction(sess, st, loop, scope)
		return true, out, err
	}
	loop.ProposedByScope = appendProposedDocID(loop.ProposedByScope, string(scope), topDoc)
	if rc != "" {
		dup := false
		for _, r := range loop.SentRootCauses {
			if r == rc {
				dup = true
				break
			}
		}
		if !dup {
			loop.SentRootCauses = append(loop.SentRootCauses, rc)
		}
	}
	st.Conclusion = diagstate.DiagnosisConclusion{
		RootCause:       rc,
		Troubleshooting: trouble,
		Solution:        proposal,
		Citations:       hitDocs,
		SourceScope:     scope,
	}
	loop.ProposedDigest = true
	st.Trail = append(st.Trail, traceEntry("kbsearch", fmt.Sprintf(
		"scope=%s direction=single hit_docs=%d", scope, len(hitDocs))))
	n.saveState(sess, st, loop)
	logger.Info(logComponentNode).
		Str("scope", string(scope)).
		Int("hit_docs", len(hitDocs)).
		Msg("kbsearch tree confirm, submitting conclusion")
	return true, map[string]any{
		"action":          ActionOutConfirm,
		"diagnosis_state": st,
		"proposal":        proposal,
		"citations":       citations,
	}, nil
}

// firstRoot 候选首根因（兜底卡 root 归档用）
func firstRoot(cands []diagstate.RootCauseCandidate) string {
	for _, c := range cands {
		if c.RootCause != "" {
			return c.RootCause
		}
	}
	return ""
}

// metaKeysStr 多键按序取值，类型无关（checkpoint/SQLite 往返后值可能退化非
// string——探针实证 string 断言失败导致过滤恒空的断裂链）。
func metaKeysStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if str := fmt.Sprint(v); str != "" && str != "<nil>" {
				return str
			}
		}
	}
	return ""
}

// metaRootCause 根因键双形态：settle 归档写 root_cause_brief（settle_archive.go），
// 测试种子/旧行为写 root_cause——kbsearch 读取必须双兼容。
func metaRootCause(m map[string]any) string {
	return metaKeysStr(m, "root_cause", "root_cause_brief")
}

// metaSymptom 表象键双形态：settle 写 symptom_brief，种子/旧行为写 title。
func metaSymptom(m map[string]any) string {
	return metaKeysStr(m, "title", "symptom_brief")
}

// rootsBySymptom 表象 → 根因集合（候选案例 metadata.title/root_cause 聚合；
// select 卡恢复路由用）
func rootsBySymptom(res []common.RetrievalResult) map[string][]string {
	out := map[string][]string{}
	for _, r := range res {
		t := metaSymptom(r.Metadata)
		rc := metaRootCause(r.Metadata)
		if t == "" || rc == "" {
			continue
		}
		dup := false
		for _, e := range out[t] {
			if e == rc {
				dup = true
				break
			}
		}
		if !dup {
			out[t] = append(out[t], rc)
		}
	}
	return out
}

// candidateTitles 候选案例表象标识（metadata.title 非空，检索序保序）
func candidateTitles(res []common.RetrievalResult) []string {
	out := make([]string, 0, len(res))
	for _, r := range res {
		if t := metaSymptom(r.Metadata); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// mergeRoots 根因集合合并（probe 验证根因优先 → 未验证候选 → 聚合回落，去重保序）
func mergeRoots(probe TripleProbeResult, cands []diagstate.RootCauseCandidate) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(probe.RootCauses)+len(cands))
	add := func(rc string) {
		if rc != "" && !seen[rc] {
			seen[rc] = true
			out = append(out, rc)
		}
	}
	for _, rc := range probe.RootCauses {
		add(rc)
	}
	for _, rc := range probe.CandidateRootCauses {
		add(rc)
	}
	for _, c := range cands {
		add(c.RootCause)
	}
	return out
}

// collectRootSteps 根因 → 排查检查点聚合（候选案例 metadata.discriminative；
// sqlite store 内存 []string / JSON 往返 []any 双形态——类型无关取值）
func collectRootSteps(res []common.RetrievalResult) map[string][]string {
	out := map[string][]string{}
	for _, r := range res {
		rc, _ := r.Metadata["root_cause"].(string)
		if rc == "" {
			continue
		}
		for _, s := range metadataStrings(r.Metadata["discriminative"]) {
			dup := false
			for _, e := range out[rc] {
				if e == s {
					dup = true
					break
				}
			}
			if !dup {
				out[rc] = append(out[rc], s)
			}
		}
	}
	return out
}

// metadataStrings metadata 列表字段类型无关取值（[]string / []any 双形态）
func metadataStrings(v any) []string {
	switch list := v.(type) {
	case []string:
		return list
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

// buildStepsCard 排查步骤卡（options=检查点文案；header=根因方向——恢复侧
// 按选项值匹配定根因）
func buildStepsCard(component, rootCause string, steps []string) map[string]any {
	opts := make([]map[string]any, 0, len(steps))
	for _, s := range steps {
		opts = append(opts, map[string]any{"label": s, "value": s})
	}
	qs := []map[string]any{{
		"question":     "请执行以下检查并回报对应情况（根因方向：" + rootCause + "）：",
		"options":      opts,
		"multi_select": false,
		"header":       rootCause,
	}}
	return map[string]any{"component": component, "questions": qs}
}

// buildSymptomCard 表象选择卡（options=候选表象 title；防重弹由 SentSymptoms）
func buildSymptomCard(component string, symptoms []string) map[string]any {
	opts := make([]map[string]any, 0, len(symptoms))
	for _, s := range symptoms {
		opts = append(opts, map[string]any{"label": s, "value": s})
	}
	qs := []map[string]any{{
		"question":     "以下哪项最接近你遇到的问题现象？",
		"options":      opts,
		"multi_select": false,
		"header":       "表象",
	}}
	return map[string]any{"component": component, "questions": qs}
}

// unwrapAnswer 恢复应答解包（双形态：buildInteractiveInputFromAnswers 包装
// {"answers":{q:val}}；runner 恢复通道实态为直 map {q:val}——runGuidance 同款）
func unwrapAnswer(ans any) map[string]any {
	if m, ok := ans.(map[string]any); ok {
		if inner, has := m["answers"]; has {
			if im, ok2 := inner.(map[string]any); ok2 {
				return im
			}
		}
		return m
	}
	return nil
}

// pickOption 应答 map 中命中选项集的值（点卡判定；自由文本返回空串）。
// 选项值双形态：string 直答 / []any（selected_options 数组——sendPointCard
// answers 契约经 runner 拆包后保留列表形态）
func pickOption(am map[string]any, options []string) string {
	optSet := map[string]bool{}
	for _, o := range options {
		optSet[o] = true
	}
	for _, v := range am {
		switch tv := v.(type) {
		case string:
			if optSet[tv] {
				return tv
			}
		case []any:
			for _, item := range tv {
				if s, ok := item.(string); ok && optSet[s] {
					return s
				}
			}
		}
	}
	return ""
}

// rawAnswerText 恢复应答的文本形态提取（裸 string 直用；map 取值拼接）
func rawAnswerText(ans any) string {
	if s, ok := ans.(string); ok {
		return s
	}
	if am := unwrapAnswer(ans); am != nil {
		parts := make([]string, 0, len(am))
		for _, v := range am {
			if s, ok := v.(string); ok {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, " ")
	}
	return ""
}

// symptomOptions 从表象卡快照反查表象选项（快道锁定用）
func symptomOptions(card map[string]any) []string {
	if card == nil {
		return nil
	}
	qs, _ := card["questions"].([]any)
	var opts []string
	for _, q := range qs {
		qm, ok := q.(map[string]any)
		if !ok {
			continue
		}
		ol, _ := qm["options"].([]any)
		for _, o := range ol {
			om, _ := o.(map[string]any)
			if lb, _ := om["label"].(string); lb != "" {
				opts = append(opts, lb)
			}
			if lb, _ := om["value"].(string); lb != "" && lb != "Other" {
				opts = append(opts, lb)
			}
		}
	}
	return opts
}
