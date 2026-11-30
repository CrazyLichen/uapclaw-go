package kbsearch

import (
	"math"
	"sort"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// ──────────────────────────── 枚举 ────────────────────────────

// ScopeAction scope 转移动作（主 spec §3.3 状态转移表出口；Pregel 条件边消费）
type ScopeAction string

const (
	// ActConfirm 单向高置信 → 提交方案进 ConfirmNode
	ActConfirm ScopeAction = "confirm"
	// ActGuide 多向未超轮数 → 判别式引导挂起（31.4 纯方法）
	ActGuide ScopeAction = "guide"
	// ActRewriteOrUpgrade 无命中非末端 → 节点按 31.4 ShouldRewrite 裁决：改写重查或升级 business
	ActRewriteOrUpgrade ScopeAction = "rewrite_or_upgrade"
	// ActRewriteOrAgent 无命中末端（business/agent 前最后一级）→ 改写重查或放行 AgentNode
	ActRewriteOrAgent ScopeAction = "rewrite_or_agent"
	// ActAgent 多向达改写轮（limit-1，节点侧先改写重查一次）或超限 → 放行 AgentNode
	ActAgent ScopeAction = "agent"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// JudgeDirection scope 判方向纯函数（主 spec §3.3 状态转移表；2026-11-27 审查
// 拍板：判定收纯函数、KBSearch 节点只做"检索+调判定+产出候选"，条件边消费本结果）。
//
// 三分支（31.4 G-31-4-5 数据量判据）：
//   - 无命中 → 非末端 ActRewriteOrUpgrade / 末端 ActRewriteOrAgent（改写裁决
//     由节点调 31.4 ShouldRewrite：Extras 非空才改写）
//   - 单向 → ActConfirm（永不触发改写）
//   - 多向 → rounds < limit-1 ActGuide；rounds ≥ limit-1 ActAgent
//     （31.4 §4：仍多向且 rounds≥上限-1 → 节点改写再检索一次，仍多向放行 Agent）
func JudgeDirection(cands []diagstate.RootCauseCandidate, scope diagstate.DiagnosisScope,
	rounds, limit int) (diagstate.DiagnosisDirection, ScopeAction) {
	switch {
	case len(cands) == 0:
		if scope == diagstate.ScopeHistory {
			return diagstate.DirectionNone, ActRewriteOrUpgrade
		}
		return diagstate.DirectionNone, ActRewriteOrAgent
	case len(cands) == 1:
		return diagstate.DirectionSingle, ActConfirm
	default:
		// 2026-12-05 用户裁决（节点逻辑区分审查）：business 永不引导——多文档
		// 命中取 rerank top1 即结论（主 spec §3.3"业务库命中→wait_confirm"无
		// 多向分支；业务库 LLM 抽取三元组可能产多候选，不属于"根因分歧"语义）；
		// 仅 history 多向触发判别式引导，超限放行
		if scope != diagstate.ScopeHistory {
			return diagstate.DirectionMulti, ActConfirm
		}
		if rounds < limit-1 {
			return diagstate.DirectionMulti, ActGuide
		}
		return diagstate.DirectionMulti, ActAgent
	}
}

// WeightByHitCount hit_count 业务加权（spec 主 §3.6"检索器外编排层做"；
// 2026-12-05 拍板 14：诊断域职责，rerank 已在 KB 检索编排层完成）。
// final_score = score × f(log(hit_count))，f = 1+math.Log1p(hc)：hc=0 无损、单调递增。
// 出口 Score 保真不改写（加权只决定排序）；按加权值稳定降序排列返回。
func WeightByHitCount(in []common.RetrievalResult, hits map[string]int) []common.RetrievalResult {
	out := make([]common.RetrievalResult, len(in))
	copy(out, in)
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Score*hitCountWeight(hits[out[i].DocID]) >
			out[j].Score*hitCountWeight(hits[out[j].DocID])
	})
	return out
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// hitCountWeight f(log(hit_count))：hc=0 → 1（无损）；hc>0 → 1+math.Log1p(hc)
func hitCountWeight(hitCount int) float64 {
	if hitCount <= 0 {
		return 1
	}
	return 1 + math.Log1p(float64(hitCount))
}
