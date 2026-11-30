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
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/guidance"
)

const logComponentNode = logger.ComponentAgentCore

// retrieveTopK 检索候选集大小（判定输入；业界 rerank 候选 50-75 上限内的
// 节点侧收敛值——召回/精排在 KB 编排层已按其 TopK 完成）
const retrieveTopK = 8

// guidancePendingKey 挂起标记的 comp state 键（与诊断状态分立——挂起卡已抛出、
// 恢复入口需先消费应答再重检索的语义标记）
const guidancePendingKey = "kbsearch_guidance_pending"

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
	cfg *diagnosis.WorkflowConfig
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
	// pendingCardQuestions 挂起卡的问题清单（挂起与恢复两次调用间经节点实例传递；
	// 引擎重放同实例语义下卡绑定，生产装配节点实例常驻）
	pendingCardQuestions []map[string]any
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewHistoryKBSearchNode 构造历史工单库检索节点（sys-diagnosis-history 实例注入）
func NewHistoryKBSearchNode(cfg *diagnosis.WorkflowConfig, deps RetrievalDeps,
	guidanceRt *guidance.GuidanceRuntime, rewrite QueryRewriteFunc) *KBSearchNode {
	return newKBSearchNode(cfg, deps, guidanceRt, rewrite, true, "history_kbsearch")
}

// NewBusinessKBSearchNode 构造业务知识库检索节点（sys-diagnosis-business 实例注入）
func NewBusinessKBSearchNode(cfg *diagnosis.WorkflowConfig, deps RetrievalDeps,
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
	st, err := loadState(inputs)
	if err != nil {
		return nil, err
	}
	// 恢复路径：挂起标记在 → 消费判别卡应答（队列必有输入，Interact 同步返回）
	// 并入特征后再重检索（31.4 示例语义：特征并入 → 重新检索）
	if pending, _ := sess.GetState(state.StringKey(diagnosis.StateKey() + ":pending")); pending != nil {
		mergedSt, merr := n.consumePendingGuidance(ctx, sess)
		if merr != nil {
			return nil, merr
		}
		if mergedSt != nil {
			st = mergedSt
		}
	}
	rewritten := false // 改写重查每轮判定最多一次（防闩锁+失败降级的无限循环）
	scope := n.scope()
	for {
		// ①检索 + hit 加权（kb 域编排层已含 rerank 精排与阈值粗筛）
		res, rerr := RetrievalAndRank(ctx, n.deps, st.QueryText, retrieveTopK)
		if rerr != nil {
			return nil, rerr
		}
		// ②候选确定性聚合（三元组链字段聚合，无聚类算法）
		cands := AggregateCandidates(res)
		st.RecallCandidates = cands
		// ③判方向
		dir, act := JudgeDirection(cands, scope, st.GuidanceRounds, n.cfg.GuidanceRoundsLimit)
		st.HitDocIDs = collectHitDocIDs(res)
		// 业务库特例：普通文档命中（无三元组根因分歧，cands 空）→ 即确认出口
		// （主 spec §3.3"业务库命中→wait_confirm"；根因两跳验证是历史库语义）
		if !n.history && act == ActRewriteOrAgent && len(res) > 0 && len(cands) == 0 {
			dir, act = diagnosis.DirectionSingle, ActConfirm
		}
		switch act {
		case ActConfirm:
			proposal, citations := n.buildProposal(res)
			st.Trail = append(st.Trail, traceEntry("kbsearch", fmt.Sprintf(
				"scope=%s direction=single hit_docs=%d", scope, len(st.HitDocIDs))))
			n.saveState(sess, st)
			logger.Info(logComponentNode).
				Str("scope", string(scope)).
				Int("hit_docs", len(st.HitDocIDs)).
				Msg("kbsearch single hit, submitting proposal")
			return map[string]any{
				"action":          "confirm",
				"diagnosis_state": st,
				"proposal":        proposal,
				"citations":       citations,
			}, nil
		case ActGuide:
			if gerr := n.runGuidance(ctx, sess, st, cands); gerr != nil {
				return nil, gerr // GraphInterrupt 挂起向上传播（IntentNode 同链）
			}
			continue // 恢复后经入口消费应答 → 重检索
		case ActRewriteOrUpgrade, ActRewriteOrAgent, ActAgent:
			// 三出口共用改写前援（31.4 §4：无命中+Extras 非空 / 仍多向且
			// rounds≥上限-1 → 触发改写再检索一次；闩锁/配置裁决在 ShouldRewrite）
			if !rewritten && diagnosis.ShouldRewrite(st, dir, n.cfg.GuidanceRoundsLimit, n.cfg.QueryRewrite) {
				// 改写重查一次（闩锁置位进图状态；失败回落确定性结果照跑）
				diagnosis.LatchRewrite(st)
				if n.rewrite != nil {
					if q, qerr := n.rewrite(ctx, st.QueryText); qerr == nil && q != "" {
						st.QueryText = q
					} else if qerr != nil {
						logger.Warn(logComponentNode).Err(qerr).
							Msg("query rewrite failed, fallback to deterministic query")
					}
				}
				rewritten = true
				n.saveState(sess, st)
				continue
			}
			if !diagnosis.ShouldRewrite(st, dir, n.cfg.GuidanceRoundsLimit, n.cfg.QueryRewrite) && dir == diagnosis.DirectionNone {
				logger.Info(logComponentNode).
					Str("scope", string(scope)).
					Str("reason", "no_supplement").
					Msg("rewrite_skipped")
			}
			return n.exitAction(sess, st, scope)
		}
	}
}

// AggregateCandidates 导出供测试与 AgentNode 复用（委托非导出实现）。
func AggregateCandidates(res []common.RetrievalResult) []diagnosis.RootCauseCandidate {
	return aggregateCandidates(res)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// newKBSearchNode 共享构造（InvokeFn 槽承载 Execute，8.17 基座同款）
func newKBSearchNode(cfg *diagnosis.WorkflowConfig, deps RetrievalDeps,
	guidanceRt *guidance.GuidanceRuntime, rewrite QueryRewriteFunc,
	history bool, component string) *KBSearchNode {
	if cfg == nil {
		cfg = diagnosis.LoadWorkflowConfig("")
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
func (n *KBSearchNode) scope() diagnosis.DiagnosisScope {
	if n.history {
		return diagnosis.ScopeHistory
	}
	return diagnosis.ScopeBusiness
}

// loadState 节点状态装载：inputs["diagnosis_state"]（IntentNode io_state 透传）
// 经 JSON 往返还原；缺失 → 空状态（QueryText 空，检索照跑兜底）
func loadState(inputs map[string]any) (*diagnosis.DiagnosisState, error) {
	raw, ok := inputs["diagnosis_state"]
	if !ok || raw == nil {
		return &diagnosis.DiagnosisState{}, nil
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("kbsearch node: diagnosis_state 序列化失败: %w", err)
	}
	st := &diagnosis.DiagnosisState{}
	if err := json.Unmarshal(data, st); err != nil {
		return nil, fmt.Errorf("kbsearch node: diagnosis_state 形态不符: %w", err)
	}
	return st, nil
}

// saveState 写 comp state（挂起恢复可见；Serialize 纯数据 map，questioner 同款）
func (n *KBSearchNode) saveState(sess *session.NodeSessionFacade, st *diagnosis.DiagnosisState) {
	sess.UpdateState(map[string]any{diagnosis.StateKey(): st.Serialize()})
}

// aggregateCandidates 候选聚合：三元组 chunk（metadata.triple）predicate 含
// "根因/root" → Object 为根因类别，同 Object 聚合并累计 hit_count；普通 chunk
// 不产候选（仅计 hit 文档）。检索侧确定性聚合，无聚类算法（31.4 §2.1 决议）。
func aggregateCandidates(res []common.RetrievalResult) []diagnosis.RootCauseCandidate {
	order := []string{}
	byRC := map[string]*diagnosis.RootCauseCandidate{}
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
			c = &diagnosis.RootCauseCandidate{RootCause: rc, CaseSummary: r.Text}
			byRC[rc] = c
			order = append(order, rc)
		}
		if hc, _ := r.Metadata["hit_count"].(float64); hc > 0 {
			c.HitCount += int(hc)
		}
	}
	out := make([]diagnosis.RootCauseCandidate, 0, len(order))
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

// runGuidance 判别式引导挂起：GenerateQuestions（失败回落 FallbackQuestions，
// 轮数照常）→ 轮数预增 + 挂起标记落 comp state → InteractWithResult 挂起
// （首调 PanicGraphInterrupt；恢复经 Execute 入口 consumePendingGuidance 消费）。
func (n *KBSearchNode) runGuidance(ctx context.Context, sess *session.NodeSessionFacade,
	st *diagnosis.DiagnosisState, cands []diagnosis.RootCauseCandidate) error {
	qs, err := n.guidance.GenerateQuestions(ctx, cands, st)
	if err != nil || len(qs) == 0 {
		if err != nil {
			logger.Warn(logComponentNode).Err(err).
				Msg("guidance generation failed, fallback card")
		}
		qs = guidance.FallbackQuestions()
	}
	n.pendingCardQuestions = qs // 卡绑定（恢复消费时与应答对齐）
	card := map[string]any{"component": n.component, "questions": qs}
	st.GuidanceRounds++
	sess.UpdateState(map[string]any{
		diagnosis.StateKey():              st.Serialize(),
		diagnosis.StateKey() + ":pending": true,
	})
	_, err = sess.InteractWithResult(ctx, card)
	return err // 首调 panic（GraphInterrupt）向上传播；恢复路径经入口消费
}

// consumePendingGuidance 恢复入口：消费挂起卡应答（队列同步返回）→ 解包
// {"answers":{...}}（runtime buildInteractiveInputFromAnswers 形态）→
// MergeGuidanceAnswers 入 Extras+Trail → 清挂起标记。失配丢弃不计数（31.4）。
// 返回归并后的最新状态（nil=失配丢弃或状态缺失，调用方沿用原状态）
func (n *KBSearchNode) consumePendingGuidance(ctx context.Context, sess *session.NodeSessionFacade) (*diagnosis.DiagnosisState, error) {
	qs := n.pendingCardQuestions
	ans, err := sess.InteractWithResult(ctx, map[string]any{"component": n.component, "questions": qs})
	if err != nil {
		return nil, err
	}
	// 清标记（先清后归并：归并失配也不重复消费）
	sess.UpdateState(map[string]any{diagnosis.StateKey() + ":pending": false})
	if m, ok := ans.(map[string]any); ok {
		if inner, has := m["answers"]; has {
			ans = inner
		}
	}
	st := n.loadCompState(sess)
	if st == nil {
		return nil, nil
	}
	_, merged := guidance.MergeGuidanceAnswers(st, qs, ans)
	if merged {
		n.saveState(sess, st)
		logger.Info(logComponentNode).
			Int("extras_count", len(st.Features.Extras)).
			Msg("guidance answer merged, re-retrieving")
		return st, nil
	}
	return nil, nil
}

// loadCompState 从 comp state 读回诊断状态（恢复路径；Save 为 map 形态）
func (n *KBSearchNode) loadCompState(sess *session.NodeSessionFacade) *diagnosis.DiagnosisState {
	v, err := sess.GetState(state.StringKey(diagnosis.StateKey()))
	if err != nil || v == nil {
		return nil
	}
	if m, ok := v.(map[string]any); ok {
		return diagnosis.FromMap(m)
	}
	if st, ok := v.(*diagnosis.DiagnosisState); ok {
		return st
	}
	return nil
}

// exitAction scope 升级/放行动作出口：history → upgrade_business（scope 置位
// business）；business → agent（scope 置位 agent——只进不退，主 spec §3.3 状态机）
func (n *KBSearchNode) exitAction(sess *session.NodeSessionFacade,
	st *diagnosis.DiagnosisState, scope diagnosis.DiagnosisScope) (map[string]any, error) {
	st.Trail = append(st.Trail, traceEntry("kbsearch", fmt.Sprintf(
		"scope=%s exit=no_final_hit", scope)))
	if n.history {
		st.Scope = diagnosis.ScopeBusiness
		n.saveState(sess, st)
		return map[string]any{"action": "upgrade_business", "diagnosis_state": st}, nil
	}
	st.Scope = diagnosis.ScopeAgent
	n.saveState(sess, st)
	return map[string]any{"action": "agent", "diagnosis_state": st}, nil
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
