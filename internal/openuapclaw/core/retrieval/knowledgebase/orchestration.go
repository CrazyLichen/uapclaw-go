package knowledgebase

// orchestration.go 统一检索编排（31.5w 对齐 WeKnora chat pipeline 编排层——
// search → expansion merge → dedupe → rerank → parent expansion → filter top_k
// 同构）：SimpleKB/GraphKB 召回半区各自执行，召回后共用本编排。统一范围止于
// "返回富化 chunk 列表"；LLM 装配（上下文渲染/润色/citations）分域自留。

import (
	"context"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// ──────────────────────────── 结构体 ────────────────────────────

// KeywordOnlySearcher 查询扩展变体检索能力（仅关键词路，DisableVectorMatch
// 同语义——变体嵌入与原 query 几乎相同无增益）
type KeywordOnlySearcher interface {
	// RetrieveKeywordOnly 关键词路检索（阈值 = 变体放宽后阈值）
	RetrieveKeywordOnly(ctx context.Context, query string, topK int, threshold *float64) ([]common.RetrievalResult, error)
}

// RetrievePipeline 统一检索编排（31.5w）：rerank/父块/扩展检索器由 KB 实现注入
type RetrievePipeline struct {
	// Rerank rerank 端点（nil 跳过 rerank 阶段）
	Rerank *common.RerankEndpoint
	// Parent 父块回捞提供者（nil 跳过父块阶段）
	Parent ParentContentProvider
	// KeywordOnly 查询扩展变体检索器（nil 或 cfg 未开扩展则跳过）
	KeywordOnly KeywordOnlySearcher
}

// ──────────────────────────── 导出函数 ────────────────────────────

// RunRetrievePipeline 统一编排（阶段顺序固定，对齐 WeKnora chat pipeline）：
// ①查询扩展兜底 → ②基础去重 → ③近重复合并 → ④统一 rerank（打分对象=chunk
// 本体 passage，31.5o）→ ⑤父块回捞 → ⑥FilterTopK（父块槽折叠+确定性排序+
// RerankTopK 截断）。cfg 为 nil 时回落默认（RerankTopK 0 = 不截断）。
func RunRetrievePipeline(ctx context.Context, p *RetrievePipeline, query string,
	cfg *common.RetrievalConfig, res []common.RetrievalResult) []common.RetrievalResult {
	if cfg == nil {
		cfg = defaultRetrievalConfig()
	}
	// 阶段计数（31.5w-诊断：管线各阶段过滤量结构化日志——现场排查"召回几个、
	// 哪一步过滤了几个"的单一锚点，event_type=RETRIEVAL_PIPELINE）
	n0 := len(res)
	// ① 查询扩展兜底（WeKnora runQueryExpansion 语义：首轮召回不足且开关
	// 开启时，变体仅走关键词路检索，阈值放宽 ×0.8；结果并入统一去重。
	// 此刻全链为 chunk 本体文本，父块未回捞，partial overlap 对撞不可能）
	nExpansion := 0
	if p != nil && p.KeywordOnly != nil && cfg.EnableQueryExpansion &&
		len(res) < max(1, cfg.TopK) {
		expTopK := cfg.TopK * 2
		var expKwTh *float64
		if cfg.SparseScoreThreshold != nil {
			th := *cfg.SparseScoreThreshold * 0.8
			expKwTh = &th
		}
		for _, variant := range ExpandQueries(query) {
			xres, err := p.KeywordOnly.RetrieveKeywordOnly(ctx, variant, expTopK, expKwTh)
			if err != nil {
				// 软失败：变体检索失败不阻塞主链（对齐原 kbadmin 编排语义）
				logger.Info(logComponent).Str("query", variant).Err(err).
					Msg("query expansion variant search failed")
				continue
			}
			for i := range xres {
				r := xres[i]
				if r.Metadata == nil {
					r.Metadata = map[string]any{}
				}
				r.Metadata["expansion"] = true
				res = append(res, r)
				nExpansion++
			}
		}
	}
	// ②③ 合并去重（WeKnora merge 插件 Step2/Step8 + removePartialOverlaps）
	nBeforeDedupe := len(res)
	res = DedupeResults(res)
	nDedupeRemoved := nBeforeDedupe - len(res)
	nBeforeMerge := len(res)
	res = MergePartialOverlaps(res)
	nPartialMerged := nBeforeMerge - len(res)
	// ④⑤ rerank → 父块回捞（31.5o：打分对象=chunk 本体，父块扩展其后）
	nBeforeRerank, nBeforeParent := 0, 0
	if p != nil {
		nBeforeRerank = len(res)
		res = applyRerankStage(ctx, p.Rerank, query, res)
		nBeforeParent = len(res)
		// 2026-12-10：ParentExpansion=false 跳过父块展开——检索测试面呈现
		// 子块正文（父块仅参与 chat 渲染链，默认 nil/true 不变）
		if cfg == nil || cfg.ParentExpansion == nil || *cfg.ParentExpansion {
			res = applyParentStage(ctx, p.Parent, res)
		}
	}
	nAfterParent := len(res)
	final := FilterTopKStage(cfg, res)
	// 阶段计数汇总（一条结构化日志带全链漏斗：raw → 扩展 → 去重 → 近重复合并
	// → rerank → 父块回捞 → 截断；现场按 event_type=RETRIEVAL_PIPELINE 过滤）
	logger.Info(logComponent).
		Str("event_type", "RETRIEVAL_PIPELINE").
		Str("query", query).
		Int("raw_recall", n0).
		Int("expansion_added", nExpansion).
		Int("dedupe_removed", nDedupeRemoved).
		Int("partial_merged", nPartialMerged).
		Int("rerank_in", nBeforeRerank).
		Int("rerank_out", nBeforeParent).
		Int("parent_out", nAfterParent).
		Int("final", len(final)).
		Msg("retrieval pipeline stage counts")
	return final
}
