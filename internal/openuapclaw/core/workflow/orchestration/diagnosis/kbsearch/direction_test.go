package kbsearch

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// candsN 构造 n 个不同根因方向的候选
func candsN(n int) []diagstate.RootCauseCandidate {
	out := make([]diagstate.RootCauseCandidate, 0, n)
	for i := range n {
		out = append(out, diagstate.RootCauseCandidate{RootCause: "rc-" + string(rune('a'+i))})
	}
	return out
}

// TestJudgeDirection 主 spec §3.3 状态转移表逐行（31.5 spec §3.1 双节点出口）
func TestJudgeDirection(t *testing.T) {
	cases := []struct {
		name    string
		cands   []diagstate.RootCauseCandidate
		scope   diagstate.DiagnosisScope
		rounds  int
		limit   int
		wantDir diagstate.DiagnosisDirection
		wantAct ScopeAction
	}{
		{"单向高置信", candsN(1), diagstate.ScopeHistory, 0, 3, diagstate.DirectionSingle, ActConfirm},
		{"多向未超轮数", candsN(2), diagstate.ScopeHistory, 0, 3, diagstate.DirectionMulti, ActGuide},
		{"多向达改写轮（limit-1）→ 节点侧改写后放行 Agent", candsN(2), diagstate.ScopeHistory, 2, 3, diagstate.DirectionMulti, ActAgent},
		{"history 多向超限→Agent", candsN(3), diagstate.ScopeHistory, 3, 3, diagstate.DirectionMulti, ActAgent},
		{"business 多向→top1 确认（永不引导，2026-12-05 裁决）", candsN(3), diagstate.ScopeBusiness, 0, 3, diagstate.DirectionMulti, ActConfirm},
		{"business 多向达改写轮→top1 确认", candsN(3), diagstate.ScopeBusiness, 3, 3, diagstate.DirectionMulti, ActConfirm},
		{"无命中非末端→改写或升级", nil, diagstate.ScopeHistory, 0, 3, diagstate.DirectionNone, ActRewriteOrUpgrade},
		{"无命中末端→改写或 Agent", nil, diagstate.ScopeBusiness, 0, 3, diagstate.DirectionNone, ActRewriteOrAgent},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir, act := JudgeDirection(c.cands, c.scope, c.rounds, c.limit)
			require.Equal(t, c.wantDir, dir)
			require.Equal(t, c.wantAct, act)
		})
	}
}

// TestWeightByHitCount hit_count 业务加权：final = score × (1+log1p(hc))，hc=0 无损、单调
func TestWeightByHitCount(t *testing.T) {
	in := []common.RetrievalResult{
		{DocID: "d1", Score: 0.9}, // hc=0 → 无损
		{DocID: "d2", Score: 0.5}, // hc=10 → 明显加权
		{DocID: "d3", Score: 0.4}, // hc=1 → 轻微加权
	}
	hits := map[string]int{"d2": 10, "d3": 1}
	out := WeightByHitCount(in, hits)
	// 保真：Score 不被改写（加权只影响排序），按 DocID 断言
	require.Equal(t, 0.9, mustScore(out, "d1"))
	require.Equal(t, 0.5, mustScore(out, "d2"))
	// 排序：d2(0.5×(1+ln11)) > d1(0.9) > d3(0.4×(1+ln2))
	if !(out[0].DocID == "d2" && out[1].DocID == "d1" && out[2].DocID == "d3") {
		t.Fatalf("排序不符: got %s,%s,%s", out[0].DocID, out[1].DocID, out[2].DocID)
	}
}

func mustScore(rs []common.RetrievalResult, id string) float64 {
	for _, r := range rs {
		if r.DocID == id {
			return r.Score
		}
	}
	return -1
}

// TestHitCountWeight 单调性与零值无损
func TestHitCountWeight(t *testing.T) {
	require.InDelta(t, 1.0, hitCountWeight(0), 1e-9)
	require.Greater(t, hitCountWeight(10), hitCountWeight(1))
	require.Greater(t, hitCountWeight(1), 1.0)
}
