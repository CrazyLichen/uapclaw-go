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

// TestTripleProbe_三入口_影响边验证（决议 2）：入口①表象归类边 + 入口②影响边
// 验证收敛——验证过的进 RootCauses，未验证的进 CandidateRootCauses。
func TestTripleProbe_三入口_影响边验证(t *testing.T) {
	var calls []map[string]any
	p := NewTripleProbeWithSearch(func(ctx context.Context, query string, topK int,
		filters map[string]any) ([]common.SearchResult, error) {
		calls = append(calls, filters)
		switch {
		case filters != nil && filters["predicate"] == "影响":
			// 入口②：证书过期/下游限流 均影响推送服务
			return []common.SearchResult{
				probeEdge("证书过期", "影响", "推送服务"),
				probeEdge("下游限流", "影响", "推送服务"),
			}, nil
		default:
			// 入口①③：归类边（表象 → 两根因，同症多因拓扑）
			return []common.SearchResult{
				probeEdge("收不到消息", "归类", "证书过期"),
				probeEdge("收不到消息", "归类", "下游限流"),
			}, nil
		}
	})
	st := &diagstate.DiagnosisState{Features: diagstate.DiagnosisFeatures{
		Symptom: "收不到消息", Component: "推送服务"}}
	out := p.Probe(context.Background(), st, []string{"收不到消息"})
	require.Len(t, out.RootCauses, 2)
	assert.Contains(t, out.RootCauses, "证书过期")
	assert.Contains(t, out.RootCauses, "下游限流")
	// 入口②确有发起（predicate=影响 过滤）
	foundInfluence := false
	for _, f := range calls {
		if f != nil && f["predicate"] == "影响" {
			foundInfluence = true
		}
	}
	assert.True(t, foundInfluence, "影响边确定性入口必须发起")
}

// TestTripleProbe_影响边未验证_候选拓扑（归类边有、影响边空 → Candidate 区）
func TestTripleProbe_影响边未验证_候选拓扑(t *testing.T) {
	p := NewTripleProbeWithSearch(func(ctx context.Context, query string, topK int,
		filters map[string]any) ([]common.SearchResult, error) {
		if filters != nil && filters["predicate"] == "影响" {
			return nil, nil
		}
		return []common.SearchResult{probeEdge("收不到消息", "归类", "证书过期")}, nil
	})
	st := &diagstate.DiagnosisState{Features: diagstate.DiagnosisFeatures{
		Symptom: "收不到消息", Component: "推送服务"}}
	out := p.Probe(context.Background(), st, nil)
	require.Empty(t, out.RootCauses)
	require.Contains(t, out.CandidateRootCauses, "证书过期")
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
