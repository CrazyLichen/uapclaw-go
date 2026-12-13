package kbsearch

// ──────────────────────────── 导入 ────────────────────────────
import (
	"context"
	"encoding/json"
	"errors"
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

// KBSearchNode 检索节点（31.5 spec §3 双节点形态：HistoryKBSearchNode /
// BusinessKBSearchNode 共享同一执行体，差异仅 scope 与无命中终点——
// 主 spec §3.6"单节点参数化"勘误后的业界对齐形态）。
// 编排序（spec §3.2 八步，规则 9.3 步骤边界可对应）：⓪首轮/confirm 重入查询
// 改写（2026-12-06 拍板：改写只此两触发点，WeKnora rewrite_query 固定第一步
// 对齐）→ ①检索（RetrievalAndRank）②候选确定性聚合（三元组链"表象→根因类别"
// 字段聚合）③判方向（JudgeDirection 纯函数）→ 分支：单向提交（含引用）/
// 多向判别式引导挂起 / 无命中直接 scope 升级或放行 AgentNode。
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
	// rewrite 查询改写执行（nil=不可用）
	rewrite QueryRewriteFunc
	// history scope 形态：true=HistoryKBSearchNode / false=BusinessKBSearchNode
	history bool
	// polish 结论润色运行时（31.5y；nil = 既有确定性 proposal 路径零行为变更）
	polish *PolishRuntime
	// component 卡片组件名（挂起卡 component 字段）
	component string
}

// ──────────────────────────── 枚举 ────────────────────────────
// QueryRewriteFunc 查询改写执行（13.24 QueryRewriter 包装注入；nil=改写不可用，
// 走确定性查询照跑——31.4 §4.2 失败降级纪律）。
// 31.6：携带 DiagnosisState——改写器历史源=History 对话史（真实 SessionModelContext
// 装配），组装装在 server 侧（buildDiagnosisRewrite），节点侧零感知。
type QueryRewriteFunc func(ctx context.Context, st *diagstate.DiagnosisState, query string) (string, error)

// ──────────────────────────── 常量 ────────────────────────────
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

// SetPolish 注入结论润色运行时（31.5y 装配缝；nil = 确定性路径）
func (n *KBSearchNode) SetPolish(pr *PolishRuntime) { n.polish = pr }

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
	// （归并 Extras → 真重检索一次不省）。本轮消费标记 cardConsumed 区分
	// "快道消费后继续主流程"与"重放重入"（31.7b 决议 10）。
	cardConsumed := false
	if st.Phase == diagstate.PhaseCardPending && loop.LastCard != nil {
		logger.Info(logComponentNode).
			Str("scope", string(n.scope())).
			Str("last_card_root", loop.LastCardRoot).
			Msg("kbsearch replay: phase=card_pending, skip retrieval/LLM, re-interact cached card")
		ans, err := sess.InteractWithResult(ctx, loop.LastCard)
		if err != nil {
			return nil, err // 重放无应答 → 幂等再挂起
		}
		cardConsumed = true // 31.7b 决议 10：本轮已消费卡，不触发重放缓道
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
				appendSymptomLocked(loop, st, t)
				loop.LastCard, loop.LastCardRoot = nil, ""
				n.saveState(sess, st, loop)
				subRoots := filterUnsent(rootsBySymptom(loop.LastRes)[t], loop.SentRootCauses)
				if len(subRoots) == 0 {
					out, err := n.exitAction(sess, st, loop, n.scope())
					return out, err
				}
				steps := collectRootSteps(loop.LastRes)[subRoots[0]]
				loop.SentRootCauses = append(loop.SentRootCauses, subRoots[0])
				_, out, err := n.submitTreeConclusion(ctx, sess, st, loop, loop.LastRes,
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
				appendSymptomLocked(loop, st, matched)
				loop.LastCard, loop.LastCardRoot = nil, ""
				n.saveState(sess, st, loop)
				subRoots := filterUnsent(rootsBySymptom(loop.LastRes)[matched], loop.SentRootCauses)
				if len(subRoots) == 0 {
					out, err := n.exitAction(sess, st, loop, n.scope())
					return out, err
				}
				steps := collectRootSteps(loop.LastRes)[subRoots[0]]
				loop.SentRootCauses = append(loop.SentRootCauses, subRoots[0])
				_, out, err := n.submitTreeConclusion(ctx, sess, st, loop, loop.LastRes,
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
				appendSymptomLocked(loop, st, matched)
				loop.LastCard, loop.LastCardRoot = nil, ""
				n.saveState(sess, st, loop)
				subRoots := filterUnsent(rootsBySymptom(loop.LastRes)[matched], loop.SentRootCauses)
				if len(subRoots) == 0 {
					out, err := n.exitAction(sess, st, loop, n.scope())
					return out, err
				}
				steps := collectRootSteps(loop.LastRes)[subRoots[0]]
				loop.SentRootCauses = append(loop.SentRootCauses, subRoots[0])
				_, out, err := n.submitTreeConclusion(ctx, sess, st, loop, loop.LastRes,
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
	scope := n.scope()
	// 31.7b 三路分流（决议 6/7）：back 重入标记优先于重放判定——
	// ①重放（ProposedDigest 且非重入且本轮未消费卡）：缓存放案幂等重提交，
	//   零检索零改写零 LLM；顺带消除 history 重放 topDoc 去重误升级隐患
	//   （J7_2 business 撤去重规避的同源问题）。放案缓存缺失（旧态）降级正常流。
	// ②back 重入（PhaseBackKb）：清回 Phase；Extras 指纹未变（confirm 未产
	//   补充）→ 缓存继续：history 用 LastRes 跑判定树（SentRootCauses 过滤
	//   推进/升级）、business 直达 agent 出口；指纹已变 → 走既有改写+重检索。
	back := st.Phase == diagstate.PhaseBackKb
	if back {
		st.Phase = diagstate.PhaseRetrieved
	}
	if loop.ProposedDigest && !back && !cardConsumed && loop.LastConclusion.Solution != "" {
		// 结论复原（confirm/settle 以 Conclusion 为消费载体——重放入口的 st
		// 是上游陈旧快照，不带本轮结论）
		st.Conclusion = loop.LastConclusion
		logger.Info(logComponentNode).
			Str("scope", string(scope)).
			Msg("kbsearch replay: proposed digest cached, resubmit without retrieval/rewrite")
		return map[string]any{
			"action":          ActionOutConfirm,
			"diagnosis_state": st,
			"proposal":        st.Conclusion.Solution,
			"citations":       st.Conclusion.CitationsText,
		}, nil
	}
	if back && extrasDigest(st) == loop.ExtrasDigest {
		logger.Info(logComponentNode).
			Str("scope", string(scope)).
			Msg("kbsearch back reentry: extras unchanged, continue from cached results")
		if !n.history {
			return n.exitAction(sess, st, loop, scope)
		}
		cands := AggregateCandidates(loop.LastRes)
		loop.RecallCandidates = cands
		handled, out, terr := n.executeTree(ctx, sess, st, loop, loop.LastRes, cands,
			collectHitDocIDs(loop.LastRes), scope)
		if terr != nil {
			return nil, terr
		}
		if handled {
			return out, nil
		}
		// 判定树要求重检索（表象卡自由文本不同意归并 Extras）——此时 Extras
		// 已增长，指纹必然变化，落入下方正常流
	}
	// ⓪confirm 重入感知（31.8 决议 14：不再读 inputs["confirm_feedback"] 传参键——
	// loop.ProposedDigest 非零 = 本节点已提出过结论 = confirm 未解决退回重跑；
	// 用户补充文本由 confirm 侧并入 Extras（共享特征池），此处无需重复归并）。
	// 查询现拼（新特征自动并入）+ 改写重检索；去重判定在检索后（先重写后比对，
	// spec 31.7 §5.1 用户纠偏顺序）。
	if loop.ProposedDigest {
		cur := composeQuery(st, loop)
		if n.cfg.QueryRewrite != diagstate.RewriteModeOff && n.rewrite != nil {
			if q, qerr := n.rewrite(ctx, st, cur); qerr == nil && q != "" {
				loop.RewrittenCore = q
			} else if qerr != nil {
				logger.Warn(logComponentNode).Err(qerr).
					Msg("confirm reentry: query rewrite failed, fallback to deterministic query")
			}
		}
		logger.Info(logComponentNode).
			Str("scope", string(scope)).
			Int("extras_count", len(st.Features.Extras)).
			Msg("kbsearch confirm reentry detected via loop state")
	} else {
		// 首轮改写前移（2026-12-06 用户拍板 4：改写只在两个触发点——本轮首次
		// 检索与 confirm 重入；WeKnora pipeline rewrite_query 固定第一步对齐）。
		// 失败降级确定性查询照跑（31.4 §4.2 纪律）。
		if n.cfg.QueryRewrite != diagstate.RewriteModeOff && n.rewrite != nil {
			if q, qerr := n.rewrite(ctx, st, composeQuery(st, loop)); qerr == nil && q != "" {
				loop.RewrittenCore = q
			} else if qerr != nil {
				logger.Warn(logComponentNode).Err(qerr).
					Msg("first-round query rewrite failed, fallback to deterministic query")
			}
		}
	}
	for {
		// ①检索 + hit 加权（kb 域编排层已含 rerank 精排与阈值粗筛；查询现拼——
		// 31.8 决议 12：核心段=RewrittenCore 或 Symptom+Extras，固定段现拼）
		res, rerr := RetrievalAndRank(ctx, n.deps, composeQuery(st, loop), retrieveTopK)
		if rerr != nil {
			// 取消定位（2026-12-07）：节点 ctx 由工作流引擎/会话生命周期承载，
			// 运行期 Canceled 需区分来源（WS 断开/中断/重入顶替）
			if errors.Is(rerr, context.Canceled) {
				logger.Warn(logComponentNode).
					Str("event_type", "KBSEARCH_RETRIEVAL_CANCELED").
					Str("scope", string(n.scope())).
					Msg("kbsearch retrieval ctx canceled mid-run")
			}
			return nil, rerr
		}
		loop.LastRes = res // 31.7b 决议 8：检索结果快照（无新增快道/重放缓存来源）
		// ②business 已输出文档过滤（2026-12-18 用户拍板：business 整体渲染覆盖
		// 全部命中，confirm 未解决退回重检索时，已输出 doc_id 全量作为二次查询
		// 输出过滤条件——全被过滤=无新结果 → 直接升级 agent；history 不适用，
		// 由判定树 SentRootCauses 语义承担）
		if !n.history {
			if proposed := loop.ProposedByScope[string(scope)]; len(proposed) > 0 {
				filtered := make([]common.RetrievalResult, 0, len(res))
				for _, r := range res {
					if !containsDocID(proposed, r.DocID) {
						filtered = append(filtered, r)
					}
				}
				if len(filtered) == 0 {
					logger.Info(logComponentNode).
						Str("scope", string(scope)).
						Strs("proposed_docs", proposed).
						Msg("kbsearch business: all hits already proposed, upgrade")
					return n.exitAction(sess, st, loop, scope)
				}
				res = filtered
				loop.LastRes = res
				logger.Info(logComponentNode).
					Str("scope", string(scope)).
					Int("after_filter", len(filtered)).
					Msg("kbsearch business: proposed docs filtered from results")
			}
		}
		// ②候选确定性聚合（三元组链字段聚合，无聚类算法；31.8：迁 loop state）。
		// 2026-12-06 收窄：组件后过滤排序（31.5b 决议 5 FavorComponent）退役——
		// 检索与排序均不感知组件
		cands := AggregateCandidates(res)
		loop.RecallCandidates = cands
		hitDocs := collectHitDocIDs(res)
		// ③判方向（31.5b：history 由判定树接管——决议 1；business 保持个数制
		// 特例，graph 扩展由 KB.Retrieve 编排层 beam search 承担）
		if n.history {
			handled, out, terr := n.executeTree(ctx, sess, st, loop, res, cands,
				hitDocs, scope)
			if terr != nil {
				return nil, terr
			}
			if handled {
				return out, nil
			}
			continue // 判定树挂起恢复/归并后重检索
		}
		_, act := JudgeDirection(cands, scope, st.GuidanceRounds, n.cfg.GuidanceRoundsLimit)
		// 业务库特例：普通文档命中（无三元组根因分歧，cands 空）→ 即确认出口
		// （主 spec §3.3"业务库命中→wait_confirm"；根因两跳验证是历史库语义）
		if act == ActRewriteOrAgent && len(res) > 0 && len(cands) == 0 {
			act = ActConfirm
		}
		switch act {
		case ActConfirm:
			// 提交（business 是升级终点库，提交必须幂等：ConfirmNode 挂起触发
			// 引擎全图重放时本节点二次执行（J7_2 探针实证 business judge ×2），
			// 重放由缓存放案快道接管；真重入重复命中由检索后"已输出过滤"承担
			// ——2026-12-18 用户拍板，旧 topDoc 单点去重随之退役）。
			// ConfirmNode Presented 防重播兜底外发重复（同 key 静默、新 key 外发）。
			// 2026-12-18 用户拍板：business 整体渲染覆盖全部命中——已输出登记
			// 按命中全量（confirm 未解决退回重检索时作为二次查询输出过滤条件）。
			for _, id := range hitDocs {
				loop.ProposedByScope = appendProposedDocID(loop.ProposedByScope, string(scope), id)
			}
			// 结论入状态链（31.8 决议 14：DiagnosisConclusion 结构化载体——
			// RootCause 取候选聚合 top1；Troubleshooting 31.5b 判定树细化，
			// 案例排查段暂并入 Solution 全文）：
			rc := ""
			if len(cands) > 0 {
				rc = cands[0].RootCause
			}
			// 2026-12-18 用户定稿：结论全文为固定格式（##问题根因/##排查方案），
			// 结构化 rc 只参与 history 分类，呈现根因行优先用 rc、缺省润色概括
			proposal, citations := n.buildProposal(ctx, res, composeQuery(st, loop), rc)
			st.Conclusion = diagstate.DiagnosisConclusion{
				RootCause:     rc,
				Solution:      proposal,
				Citations:     hitDocs,
				CitationsText: citations,
				SourceScope:   scope,
			}
			loop.ProposedDigest = true
			// 31.7b 决议 5/6：提案缓存登记（重放缓道/指纹比对来源）
			loop.ExtrasDigest = extrasDigest(st)
			loop.LastConclusion = st.Conclusion
			// 31.6：方案提交即用户可见（confirm 代理呈现）→ assistant History 事件
			st.AppendHistory(diagstate.HistoryEvent{Role: "assistant", Stage: "kb_" + string(scope), Text: proposal})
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
		case ActRewriteOrUpgrade, ActRewriteOrAgent, ActAgent:
			// 无命中/多向超限直接出口（2026-12-06 用户拍板：改写只在首轮与
			// confirm 重入触发——无命中不再改写重查；scope 升级由 exitAction 承担）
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

// loadConfirmReentryState confirm 退回重入态装载（spec 31.7b）：inputs["confirm_state"]
// 经 JSON 往返还原，仅 PhaseBackKb 形态返回（其余 nil——走上游 diagnosis_state 轨）。
func loadConfirmReentryState(inputs map[string]any) *diagstate.DiagnosisState {
	raw, ok := inputs["confirm_state"]
	if !ok || raw == nil {
		return nil
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	st := &diagstate.DiagnosisState{}
	if err := json.Unmarshal(data, st); err != nil {
		logger.Warn(logComponentNode).
			Err(err).
			Msg("kbsearch load confirm reentry state: shape mismatch")
		return nil
	}
	if st.Phase != diagstate.PhaseBackKb {
		return nil
	}
	return st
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
	// 31.7b：confirm 退回重入态优先（confirm_state=confirm 节点 outputs 显式
	// 映射——携带并入的 Extras 与 PhaseBackKb 标记；上游 intent/history 的
	// diagnosis_state 是首轮快照，confirm 并入的补充不经此不可达）。仅
	// PhaseBackKb 形态消费（confirm 未完成的重放此键为空，不受影响）。
	if cst := loadConfirmReentryState(inputs); cst != nil {
		return cst
	}
	// inputs 优先（2026-12-16 对齐 confirm loadState 的 J7_2 语义）：back 重入
	// 时 inputs 携带 confirm 清回的 Phase=Retrieved——comp state 里是挂起时刻
	// 快照（card_pending），优先读会把快道误命中、表象卡重弹（D 用例探针铁证：
	// exec phase=card_pending sentS=[推送收不到] 混合态=两键提交时序分叉）。
	// comp state 仅在 inputs 缺失时兜底（挂起重放无新 inputs 场景）。
	if st := loadState(inputs); st != nil {
		return st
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

// saveState 写 comp state（挂起恢复可见；Serialize 纯数据 map，questioner 同款；
// 31.8：同步保存节点私有 loop state——两键同 CommitCmp 提交）
func (n *KBSearchNode) saveState(sess *session.NodeSessionFacade, st *diagstate.DiagnosisState,
	loop *kbsearchLoopState) {
	sess.UpdateState(map[string]any{diagstate.StateKey(): st.Serialize()})
	saveLoopState(sess, loop)
}

// aggregateCandidates 候选聚合：结果行 metadata 根因键（root_cause/root_cause_brief
// ——settle 归档案例行配对写入）→ 根因类别，同根因聚合并累计 hit_count；无根因键
// 的行（业务库普通文档/无元数据行）不产候选。检索侧确定性聚合，无聚类算法
// （31.4 §2.1 决议）。2026-12-07 改源：原 metadata.triple JSON 路径依赖 triples
// collection 行键——正文块行上不存在（beam 扩展只把边行当锚换回正文块），恒空
// 死路径，随 TripleProbe 退役一并切到结果行 brief。
func aggregateCandidates(res []common.RetrievalResult) []diagstate.RootCauseCandidate {
	order := []string{}
	byRC := map[string]*diagstate.RootCauseCandidate{}
	for _, r := range res {
		rc := metaRootCause(r.Metadata)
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

// buildProposal 方案文本（固定格式）+ 引用分节（2026-12-18 用户定稿二改）：
// history/business 统一由 LLM **整体一次渲染**最终格式（##问题根因/##排查方案，
// 来源标签代码注入、LLM 原样引用；history 只喂 Top1 案例一次渲染一个案例，
// business 喂全部命中）。渲染失败重试一次，仍失败 → 确定性拼装兜底
// （polishCases+assembleProposal）——任何情况下不回落检索原文全文。
// structuredRC（候选聚合 top1，仅 history 非空）作为根因参考注入提示词，保证
// 呈现根因与分类链同源。引用分节仍由 RenderCitations 代码层渲染（状态链/settle
// 消费，呈现侧不再拼接）。
func (n *KBSearchNode) buildProposal(ctx context.Context, res []common.RetrievalResult,
	query string, structuredRC string) (string, string) {
	proposal := ""
	if n.polish != nil {
		if rendered, ok := n.polish.Render(ctx, res, query, n.history, structuredRC); ok {
			proposal = rendered
		}
	}
	if proposal == "" {
		// LLM 渲染不可用/两败：确定性拼装兜底
		proposal = assembleProposal(n.polishCases(ctx, res, query), structuredRC)
	}
	var hist, biz []common.RetrievalResult
	if n.history {
		hist = res
	} else {
		biz = res
	}
	return proposal, RenderCitations(hist, biz)
}

// polishCases 确定性降级案例产出（LLM 渲染两败兜底路径——来源标签+metadata
// 根因摘要/首句+分句要点）
func (n *KBSearchNode) polishCases(ctx context.Context, res []common.RetrievalResult,
	query string) []PolishedCase {
	out := make([]PolishedCase, 0, len(res))
	seen := map[string]bool{}
	for _, r := range res {
		docID := r.DocID
		if docID == "" {
			docID, _ = r.Metadata["doc_id"].(string)
		}
		if docID == "" || seen[docID] {
			continue
		}
		seen[docID] = true
		out = append(out, PolishedCase{
			SourceLabel: sourceLabel(r, docID, n.history),
			RootCause:   fallbackRootCause(r),
			Steps:       fallbackSteps(r.Text),
		})
	}
	return out
}

// assembleProposal 固定格式组装（根因节逐案例一行；排查方案全案例连续编号）
func assembleProposal(cases []PolishedCase, structuredRC string) string {
	if len(cases) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("##问题根因\n")
	for i, c := range cases {
		rc := c.RootCause
		if i == 0 && structuredRC != "" {
			// 结构化根因（候选聚合，仅 history）优先——呈现与分类同源
			rc = structuredRC
		}
		if rc == "" {
			rc = "疑似案例要点未覆盖"
		}
		fmt.Fprintf(&b, "- 根据%s来看，可能是%s\n", c.SourceLabel, rc)
	}
	b.WriteString("##排查方案\n")
	n := 0
	for _, c := range cases {
		for _, step := range c.Steps {
			n++
			fmt.Fprintf(&b, "- %d. %s\n", n, step)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// exitAction scope 升级/放行动作出口：history → upgrade_business；business → agent
// （只进不退，主 spec §3.3 状态机；31.8 决议 4：scope 不写 State——节点实例静态
// 属性承载，条件边按 outputs.action 路由）
func (n *KBSearchNode) exitAction(sess *session.NodeSessionFacade,
	st *diagstate.DiagnosisState, loop *kbsearchLoopState,
	scope diagstate.DiagnosisScope) (map[string]any, error) {
	logger.Info(logComponentNode).
		Str("scope", string(scope)).
		Msg("kbsearch exit: no final hit")
	// [31.7 拆除] 旧"空 proposal 键兜底"随 settle 双键模板一并撤销——终组件
	// inputs 置 nil 后无变量等待语义（spec 31.7 §8）
	if n.history {
		n.saveState(sess, st, loop)
		return map[string]any{"action": ActionOutUpgradeBusiness, "diagnosis_state": st}, nil
	}
	n.saveState(sess, st, loop)
	return map[string]any{"action": ActionOutAgent, "diagnosis_state": st}, nil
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

// judgeTree 构造判定树输入并判定（2026-12-07 定稿：根因集/表象集全部来自
// 结果行 metadata——root_cause(_brief)/title/symptom_brief；TripleProbe 直查
// triples collection 与 triple JSON 聚合随改源退役，brief 只做判定与匹配键，
// 结论正文由润色运行时按 chunk 正文 LLM 生成）。
func (n *KBSearchNode) judgeTree(ctx context.Context, st *diagstate.DiagnosisState,
	loop *kbsearchLoopState, res []common.RetrievalResult,
	cands []diagstate.RootCauseCandidate) TreeOut {
	titles := candidateTitles(res)
	return JudgeTree(TreeInput{
		Roots:        candidateRoots(cands),
		RootSteps:    collectRootSteps(res),
		Symptoms:     SortSymptoms(titles),
		SentRoots:    loop.SentRootCauses,
		SentSymptoms: loop.SentSymptoms,
		HasResults:   len(res) > 0,
	})
}

// candidateRoots 候选根因有序集（聚合序=检索相似度序，去重）
func candidateRoots(cands []diagstate.RootCauseCandidate) []string {
	out := make([]string, 0, len(cands))
	for _, c := range cands {
		out = append(out, c.RootCause)
	}
	return out
}

// executeTree 判定树执行段（31.5b 决议 1/3/4/7；返回 handled=true 表示已产出
// 出口 map；false 表示挂起恢复/归并后需重检索——调用方 continue 外层循环）。
func (n *KBSearchNode) executeTree(ctx context.Context, sess *session.NodeSessionFacade,
	st *diagstate.DiagnosisState, loop *kbsearchLoopState, res []common.RetrievalResult,
	cands []diagstate.RootCauseCandidate, hitDocs []string, scope diagstate.DiagnosisScope,
) (bool, map[string]any, error) {
	tree := n.judgeTree(ctx, st, loop, res, cands)
	switch tree.Action {
	case TreeConfirmRoot:
		return n.submitTreeConclusion(ctx, sess, st, loop, res, cands, hitDocs, scope,
			tree.RootCause, strings.Join(tree.Steps, "；"))
	case TreeProbeSteps:
		// 2026-12-16 用户定稿：单表象多根因（含单根因同步骤）**不发排查卡**
		// ——Top1 根因直接出结论走 confirm；confirm 循环不受 round 限制，
		// 升级由"无新结果"驱动（SentRootCauses 过滤后 roots 空 → JudgeTree
		// upgrade）。未解决 back 回来（Phase 已由 confirm 清回）重检索 +
		// 重写，SentRootCauses（语义=已出过结论的根因）过滤推进下一个。
		return n.submitTreeConclusion(ctx, sess, st, loop, res, cands, hitDocs, scope,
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
		// 31.6：卡文案用户可见 → assistant History 事件（忠实重放）
		st.AppendHistory(diagstate.HistoryEvent{Role: "assistant", Stage: "kb_" + string(scope), Text: cardQuestionText(card)})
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
				return n.submitTreeConclusion(ctx, sess, st, loop, res, cands, hitDocs,
					scope, subRoots[0], strings.Join(collectRootSteps(res)[subRoots[0]], "；"))
			default:
				// 锁定表象后仍多根因：Top1 直答（用户定稿——单表象多根因与
				// 单根因同一步骤，统一走 confirm 确认；不发散查卡）
				steps := collectRootSteps(res)[subRoots[0]]
				return n.submitTreeConclusion(ctx, sess, st, loop, res, cands, hitDocs,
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
				return n.submitTreeConclusion(ctx, sess, st, loop, res, cands, hitDocs,
					scope, subRoots[0], strings.Join(steps, "；"))
			}
		}
		// 不同意：答复进 Extras → 重查过滤已发表象+根因循环
		guidance.MergeGuidanceAnswers(st, nil, text)
		logger.Info(logComponentNode).
			Str("scope", string(scope)).
			Msg("kbsearch select_symptom disagree, requery")
		n.saveState(sess, st, loop)
		return false, nil, nil
	case TreeUpgrade:
		if tree.Exhausted {
			logger.Info(logComponentNode).
				Str("scope", string(scope)).
				Int("roots", len(tree.RootCause)).
				Int("symptoms", len(tree.Symptoms)).
				Msg("kbsearch tree exhausted")
			out, err := n.exitAction(sess, st, loop, scope)
			return true, out, err
		}
		// 非穷尽（无命中）直接出口（2026-12-06 用户拍板：改写只在首轮与
		// confirm 重入触发——无命中不再改写重查）
		out, err := n.exitAction(sess, st, loop, scope)
		return true, out, err
	}
	out, err := n.exitAction(sess, st, loop, scope)
	return true, out, err
}

// submitTreeConclusion 判定树 confirm 出口（同库去重 + Conclusion 结构化 +
// proposal/citations 兼容键——business ActConfirm 同语义）
func (n *KBSearchNode) submitTreeConclusion(ctx context.Context, sess *session.NodeSessionFacade,
	st *diagstate.DiagnosisState, loop *kbsearchLoopState,
	res []common.RetrievalResult, cands []diagstate.RootCauseCandidate,
	hitDocs []string, scope diagstate.DiagnosisScope, rc, trouble string,
) (bool, map[string]any, error) {
	// 按 rc 过滤案例（2026-12-16 定稿语义：Top1 直答的 proposal/topDoc 必须取
	// 该根因的案例——全量 res 的 top1 可能是已提过的其他根因案例，dedup 会
	// 误判"无新结论"提前升级；SentRootCauses 过滤推进的正是根因维度）。
	// 2026-12-07 同源匹配：rc 与行键同源于结果行 root_cause(_brief)——原
	// object/triple.object 等值路径依赖 triples collection 行键，正文块上
	// 不存在（settle 正文行只有 root_cause_brief 简写），随 TripleProbe 退役删除。
	// 案例集：rc 非空按根因过滤（2026-12-16 定稿：Top1 直答的 proposal/topDoc
	// 必须取该根因的案例）；rc 空（无根因案例，2026-12-17 拍板兼容）→ 全量
	// 命中直答——统一走 LLM 渲染正文，结论不带根因段，过滤去重照常
	var resForRoot []common.RetrievalResult
	if rc != "" {
		for _, r := range res {
			if metaRootCause(r.Metadata) == rc {
				resForRoot = append(resForRoot, r)
			}
		}
	} else {
		resForRoot = res
	}
	// 空根因命中兼容（用户裁决 2026-12-17）：无根因案例（business 路径归档
	// /settle 抽取降级产物）不再降级升级——统一渲染直答；守卫前置（空命中
	// 依旧出口，交业务库/agent 兜底）
	if rc == "" && len(res) == 0 {
		logger.Info(logComponentNode).
			Str("scope", string(scope)).
			Msg("kbsearch submit: empty hit with no root cause, exit to upgrade")
		out, err := n.exitAction(sess, st, loop, scope)
		return true, out, err
	}
	if len(resForRoot) == 0 && rc != "" {
		// 诊断日志（2026-12-07 no-final-hit 排查）：逐条打出匹配三键实际值
		// 与判定树根因 rc 对账——定位是文本漂移（brief vs 归一实体）还是
		// 三键缺失（结果行本身不带三元组元数据）
		ev := logger.Info(logComponentNode).
			Str("root_cause", rc).
			Int("total", len(res))
		for i, r := range res {
			ev = ev.Str(fmt.Sprintf("item%d_doc_id", i), r.DocID).
				Str(fmt.Sprintf("item%d_root_cause_brief", i), metaRootCause(r.Metadata)).
				Str(fmt.Sprintf("item%d_object", i), fmt.Sprint(r.Metadata["object"])).
				Str(fmt.Sprintf("item%d_triple_object", i), tripleObjectOf(r.Metadata))
		}
		ev.Msg("kbsearch submit: no cases matched root, upgrade")
		out, err := n.exitAction(sess, st, loop, scope)
		return true, out, err
	}
	proposal, citations := n.buildProposal(ctx, resForRoot, composeQuery(st, loop), rc)
	topDoc := topDocID(resForRoot)
	if containsDocID(loop.ProposedByScope[string(scope)], topDoc) {
		logger.Info(logComponentNode).
			Str("scope", string(scope)).
			Str("top_doc", topDoc).
			Msg("kbsearch reentry: top1 already proposed, no new conclusion")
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
		CitationsText:   citations,
		SourceScope:     scope,
	}
	loop.ProposedDigest = true
	// 31.7b 决议 5/6：提案缓存登记（重放缓道/指纹比对来源）
	loop.ExtrasDigest = extrasDigest(st)
	loop.LastConclusion = st.Conclusion
	// 31.6：方案提交即用户可见（confirm 代理呈现）→ assistant History 事件
	st.AppendHistory(diagstate.HistoryEvent{Role: "assistant", Stage: "kb_" + string(scope), Text: proposal})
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

// appendSymptomLocked 表象锁定记账（判重 + Phase 清回——锁定后 kbsearch 重入
// 必须走正常检索流程：card_pending 残留会让快道误命中重挂表象卡，2026-12-16
// D 用例探针铁证 phase=card_pending → 表象卡重弹连环）。
func appendSymptomLocked(loop *kbsearchLoopState, st *diagstate.DiagnosisState, t string) {
	dup := false
	for _, e := range loop.SentSymptoms {
		if e == t {
			dup = true
			break
		}
	}
	if !dup {
		loop.SentSymptoms = append(loop.SentSymptoms, t)
	}
	st.Phase = diagstate.PhaseRetrieved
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

// collectRootSteps 根因 → 排查检查点聚合（候选案例 metadata.discriminative；
// sqlite store 内存 []string / JSON 往返 []any 双形态——类型无关取值。
// 根因键双形态 root_cause/root_cause_brief——与判定树根因集同源）
func collectRootSteps(res []common.RetrievalResult) map[string][]string {
	out := map[string][]string{}
	for _, r := range res {
		rc := metaRootCause(r.Metadata)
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

// cardQuestionText 卡面首个 question 文本（31.6：History 卡事件取文案用；
// 形态异常返回空串——AppendHistory 空文本不产出）。
func cardQuestionText(card map[string]any) string {
	qs, _ := card["questions"].([]any)
	if len(qs) == 0 {
		return ""
	}
	qm, _ := qs[0].(map[string]any)
	if qm == nil {
		return ""
	}
	q, _ := qm["question"].(string)
	return q
}

// unwrapAnswer 恢复应答解包（双形态：buildInteractiveInputFromAnswers 包装
// {"answers":{q:val}}；runner 恢复通道实态为直 map {q:val}）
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
