package kbsearch

// ──────────────────────────── 导入 ────────────────────────────

import (
	"context"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// ──────────────────────────── 常量 ────────────────────────────

// probeTopK 三入口各自查询条数（triples collection 体量小，20 足够覆盖）
const probeTopK = 20

// ──────────────────────────── 结构体 ────────────────────────────

// TripleProbeResult 三入口探测产出（31.5b 决议 2）：经影响边验证的根因分布。
type TripleProbeResult struct {
	// RootCauses 经"影响"边验证的根因类别集合（与组件吻合）
	RootCauses []string
	// CandidateRootCauses 影响边不可用时的未验证根因集合（归类边直达）
	CandidateRootCauses []string
}

// TripleProbeSearcher 边查询缝（真实实现=GraphKnowledgeBase.SearchTriples 包一层；
// 替身只允许落在注入缝上——真实链纪律，ExtractRuntime 同款惯例）。
type TripleProbeSearcher func(ctx context.Context, query string, topK int,
	filters map[string]any) ([]common.SearchResult, error)

// TripleProbe 探测运行时。
type TripleProbe struct {
	// search 边查询缝（nil = 未装配 → Probe 恒空，判定树回落候选聚合）
	search TripleProbeSearcher
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewTripleProbe 装配构造（deps.KB.SearchTriples 包一层）。
func NewTripleProbe(deps RetrievalDeps) *TripleProbe {
	kb := deps.KB
	if kb == nil {
		return &TripleProbe{}
	}
	return &TripleProbe{search: func(ctx context.Context, query string, topK int,
		filters map[string]any) ([]common.SearchResult, error) {
		return kb.SearchTriples(ctx, query, topK, filters)
	}}
}

// NewTripleProbeWithSearch 注入缝构造（测试/装配）。
func NewTripleProbeWithSearch(fn TripleProbeSearcher) *TripleProbe {
	return &TripleProbe{search: fn}
}

// Probe 三入口探测（31.5b 决议 2；判定树消费——probe 不可用回落候选聚合）：
// ①表象叙述句向量查归类边（主入口，SearchTriples 内部 embedQuery）；
// ②组件 metadata 过滤查影响边（确定性，predicate=影响 && object=组件名）；
// ③召回案例 title 兜底（逐案例向量查归类边）。三入口根因集合并集后经影响边
// 验证收敛；历史库专用（business 无三元组语义——调用方 scope 守卫）。
func (p *TripleProbe) Probe(ctx context.Context, st *diagstate.DiagnosisState,
	candidateTitles []string) TripleProbeResult {
	out := TripleProbeResult{}
	if p == nil || p.search == nil {
		return out
	}
	seen := map[string]bool{}
	// 入口②：影响边确定性验证（组件精确匹配；零 embedding 成本）
	verified := map[string]bool{}
	if st.Features.Component != "" {
		edges, err := p.search(ctx, st.Features.Component, probeTopK,
			map[string]any{"predicate": "影响", "object": st.Features.Component})
		if err == nil {
			for _, e := range edges {
				if rc, _ := e.Metadata["subject"].(string); rc != "" {
					verified[rc] = true
				}
			}
		}
	}
	// 入口①③：表象叙述句与召回案例 title 查归类边（subject=表象 → object=根因）
	addClassified := func(query string) {
		edges, err := p.search(ctx, query, probeTopK, map[string]any{"predicate": "归类"})
		if err != nil {
			return
		}
		for _, e := range edges {
			if rc, _ := e.Metadata["object"].(string); rc != "" {
				seen[rc] = true
			}
		}
	}
	if sym := strings.TrimSpace(st.Features.Symptom); sym != "" {
		addClassified(sym)
	}
	for _, t := range candidateTitles {
		if t = strings.TrimSpace(t); t != "" {
			addClassified(t)
		}
	}
	for rc := range seen {
		if verified[rc] {
			out.RootCauses = append(out.RootCauses, rc)
		} else {
			out.CandidateRootCauses = append(out.CandidateRootCauses, rc)
		}
	}
	return out
}
