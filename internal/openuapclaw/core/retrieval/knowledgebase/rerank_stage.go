package knowledgebase

import (
	"context"
	"sort"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	freranker "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	rreranker "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/reranker"
)

// applyRerankStage KB 检索编排层 rerank 阶段（31.5a，spec 2026-12-05 拍板 8/10）：
// 混合召回 + RRF 融合之后、top_k 截断之前统一精排（业界基准候选 50-75 条送 cross-encoder）。
// 挂点 = SimpleKB.Retrieve 出口与 GraphKB.Retrieve 图路径出口（retrieveViaSimpleKB 回落
// 路径经内嵌 SimpleKB 出口自然覆盖，单一 hook 点不重复触发）。
// 降级纪律：端点未配齐 → 原样返回；构造/调用失败 → 融合序原样返回 + Warn（不阻塞检索，
// 对齐 QueryRewriter 降级纪律）。出口分数：rerank 分回写 Score（WeKnora
// scored.Score = r.Score 对齐），原融合分落 metadata base_score。
func applyRerankStage(ctx context.Context, ep *common.RerankEndpoint, query string,
	results []common.RetrievalResult) []common.RetrievalResult {
	if !ep.Enabled() || len(results) == 0 {
		return results
	}
	client, err := rreranker.NewStandardReranker(freranker.RerankerConfig{
		APIKey:    ep.APIKey,
		APIBase:   ep.BaseURL,
		ModelName: ep.Model,
		Timeout:   10,
	})
	if err != nil {
		loggerWarn("rerank client init failed, fallback to fusion order", err, ep)
		return results
	}
	// 31.5o：rerank passage 构造（WeKnora reranking/passage.go ModelPassage
	// 复刻——标题+面包屑+清洗正文；enrichments 偏差 spec §19：图片 caption/
	// OCR 与生成问题串在我们的架构下是独立 chunk 独立打分，不在 passage 内拼）
	passages := make([]string, len(results))
	for i, r := range results {
		passages[i] = modelPassage(r)
	}
	scores, err := client.Rerank(ctx, query, passages)
	if err != nil {
		loggerWarn("rerank failed, fallback to fusion order", err, ep)
		return results
	}
	// 31.5o：分数按 **passage 文本** 键一致使用（打分/排序/阈值三处同键；
	// passage ≠ 原文时用 r.Text 查分会全零——集成实证）
	for i := range results {
		// 融合分落 Annot.BaseScore（WeKnora base_score 同名语义；2026-12-18
		// 起检索期标注走 carrier，metadata 只承载 chunk 存储态）
		results[i].EnsureAnnot().BaseScore = results[i].Score
		// rerank 分数落 metadata（rerank_score）：下游阈值粗筛消费（31.5 编排层
		// 粗筛语义——GraphRetriever score_threshold 仅 vector 模式支持，hybrid
		// 模式须由编排层过滤，实测 155201）
		if results[i].Metadata == nil {
			results[i].Metadata = map[string]any{}
		}
		results[i].Metadata["rerank_score"] = scores[passages[i]]
		// rerank 分回写 Score（WeKnora knowledgebase_search_rerank.go:222
		// scored.Score = r.Score 对齐）——此前只排序不改写，FilterTopKStage
		// 按 Score 确定性重排会把 rerank 序打回融合序（2026-12-07 实证）
		results[i].Score = scores[passages[i]]
	}
	sort.SliceStable(results, func(i, j int) bool {
		return scores[passages[i]] > scores[passages[j]]
	})
	// 31.5h：rerank_threshold 精排闸门（WeKnora rerank_threshold 对齐；rerank
	// 分有绝对相关性语义——低于阈值的条目剔除，nil 不过滤）
	if ep.Threshold != nil {
		filtered := make([]common.RetrievalResult, 0, len(results))
		for i, r := range results {
			if scores[passages[i]] >= *ep.Threshold {
				filtered = append(filtered, r)
			}
		}
		return filtered
	}
	return results
}

// loggerWarn rerank 降级 Warn 日志（组件级，字段含模型名便于排查）
func loggerWarn(msg string, err error, ep *common.RerankEndpoint) {
	logger.Warn(logComponent).
		Err(err).
		Str("model", ep.Model).
		Str("base_url", ep.BaseURL).
		Msg(msg)
}

// ──────────────────────────── 导出函数 ────────────────────────────
