package kbsearch

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// probeEdge 探测缝返回边（缩写构造）
func probeEdge(subject, predicate, object string) common.SearchResult {
	return common.SearchResult{Text: subject + " " + predicate + " " + object,
		Score: 0.9, ID: "d-" + subject,
		Metadata: map[string]any{"subject": subject, "predicate": predicate,
			"object": object, "case_doc_id": "case-" + subject}}
}

// TestTripleProbe_两入口_候选聚合（决议 2 收窄勘误 2026-12-06）：入口①表象归类边
// + 入口②召回案例 title 兜底——集合全量进 CandidateRootCauses（原"影响边确定性
// 验证"依赖 Features.Component，组件判定收窄退役后无来源，随改删除）。
func TestTripleProbe_两入口_候选聚合(t *testing.T) {
	var calls []map[string]any
	p := NewTripleProbeWithSearch(func(ctx context.Context, query string, topK int,
		filters map[string]any) ([]common.SearchResult, error) {
		calls = append(calls, filters)
		// 归类边（表象 → 两根因，同症多因拓扑）
		return []common.SearchResult{
			probeEdge("收不到消息", "归类", "证书过期"),
			probeEdge("收不到消息", "归类", "下游限流"),
		}, nil
	})
	st := &diagstate.DiagnosisState{Features: diagstate.DiagnosisFeatures{
		Symptom: "收不到消息"}}
	out := p.Probe(context.Background(), st, []string{"收不到消息"})
	require.Len(t, out.CandidateRootCauses, 2)
	require.Empty(t, out.RootCauses, "组件判定退役后无影响边验证，集合全量走候选")
	assert.Contains(t, out.CandidateRootCauses, "证书过期")
	assert.Contains(t, out.CandidateRootCauses, "下游限流")
	// 两入口确有发起（predicate=归类 过滤）且无影响边探测（组件概念退役）
	require.NotEmpty(t, calls)
	for _, f := range calls {
		if f != nil {
			assert.Equal(t, "归类", f["predicate"])
			_, hasObject := f["object"]
			assert.False(t, hasObject, "不应再按 object=组件 发起影响边探测")
		}
	}
}

// TestTripleProbe_缝故障_恒空（判定树回落候选聚合；零 panic）
func TestTripleProbe_缝故障_恒空(t *testing.T) {
	p := NewTripleProbeWithSearch(func(ctx context.Context, query string, topK int,
		filters map[string]any) ([]common.SearchResult, error) {
		return nil, errors.New("store down")
	})
	st := &diagstate.DiagnosisState{Features: diagstate.DiagnosisFeatures{Symptom: "s"}}
	out := p.Probe(context.Background(), st, nil)
	require.Empty(t, out.RootCauses)
	require.Empty(t, out.CandidateRootCauses)
	// 未装配缝 → 同语义
	var nilProbe *TripleProbe
	assert.Empty(t, nilProbe.Probe(context.Background(), st, nil))
}
