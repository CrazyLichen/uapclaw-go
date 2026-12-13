package kbsearch

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/knowledgebase"
)

// RetrievalDeps 检索装配依赖（节点构造期注入具体类型，拍板 14 域边界）
type RetrievalDeps struct {
	// KB 检索门面（2026-12-10 系统库转 document：读侧=SimpleKB 纯文本
	// hybrid+rerank，无图扩展；settle 三元组写读链经专用 graph 写入实例不受影响）
	KB knowledgebase.KnowledgeBase
	// History scope=history：score 阈值 0.8 + hit_count 业务加权；business：两者皆无
	History bool
	// Hits hit_count 读取（History=true 时必注入；nil 不加权）
	Hits HitCountProvider
}

// ──────────────────────────── 枚举 ────────────────────────────
// HitCountProvider 历史库 hit_count 读取（kbadmin 台账回查；实现于节点装配层，
// 测试注入 map——纯边界替身，加权逻辑本身为纯函数已单测）
type HitCountProvider func(docIDs []string) map[string]int

// ──────────────────────────── 常量 ────────────────────────────
// historyScoreThreshold 历史工单库 score 阈值（31.5 拍板 11：默认 0.8，随实施调参）
const historyScoreThreshold = 0.8

// businessScoreThreshold 业务知识库 score 阈值（2026-12-06 用户拍板 1：向量腿
// 0.5；rerank 精排阈值闸门 0.3 在 kb 编排层 RerankEndpoint.Threshold 承担）
const businessScoreThreshold = 0.5

// ──────────────────────────── 导出函数 ────────────────────────────
// RetrievalAndRank 检索装配助手（双节点共享）：KB 检索（kb 域编排层已含
// rerank 精排与阈值粗筛）→ hit_count 业务加权（诊断域，仅历史库）→ 按加权降序。
// 主 spec §3.6 流程的节点侧编排；候选产出后交 JudgeDirection 三分支。
// 2026-12-10 系统库转 document（用户拍板）：检索面纯文本 hybrid+rerank，
// 原拍板 6 use_graph=true 随库类型 document 失效（SimpleKB 忽略 UseGraph）。
func RetrievalAndRank(ctx context.Context, deps RetrievalDeps, query string, topK int,
) ([]common.RetrievalResult, error) {
	cfg := &common.RetrievalConfig{
		TopK: topK,
	}
	// score 阈值双层（31.5 E3e，2026-12-06 扩展 business）：①hybrid 模式经
	// StoreOption 作用于向量腿融合前过滤（余弦相似度有绝对语义；rerank 失败
	// 降级时它是唯一的相关性过滤）；②rerank 成功后按 metadata.rerank_score
	// 编排层过滤（rerank 未校准概率语义）。history=0.8 / business=0.5。
	th := businessScoreThreshold
	if deps.History {
		th = historyScoreThreshold
	}
	cfg.ScoreThreshold = &th
	res, err := deps.KB.Retrieve(ctx, query, cfg)
	if err != nil {
		return nil, err
	}
	// 诊断日志（2026-12-07 no-final-hit 排查）：送检 query 与过滤前 top 分数
	// ——判分口径=rerank_score 优先，帮助定位"测试界面能查到、工作流滤空"
	// 差异源于 query 形态还是分数本身
	logRetrievalDebug(query, res, th)
	res = filterByScoreThreshold(res, th)
	if deps.History && deps.Hits != nil && len(res) > 0 {
		docIDs := make([]string, 0, len(res))
		for _, r := range res {
			if r.DocID != "" {
				docIDs = append(docIDs, r.DocID)
			}
		}
		res = WeightByHitCount(res, deps.Hits(docIDs))
	}
	return res, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// logRetrievalDebug 阈值过滤前的检索快照日志：送检 query、召回条数、
// top3 条目的向量分与 rerank 分（未设/未跑的键不输出字段）。
// 用于对齐检索测试界面同 query 分数，定位 no-final-hit 差异来源。
func logRetrievalDebug(query string, res []common.RetrievalResult, threshold float64) {
	ev := logger.Info(logComponentNode).
		Str("event_type", "KBSEARCH_RETRIEVAL_DEBUG").
		Str("query", query).
		Int("recall_count", len(res)).
		Float64("threshold", threshold)
	top := 3
	if len(res) < top {
		top = len(res)
	}
	for i := 0; i < top; i++ {
		prefix := "top" + strconv.Itoa(i+1)
		ev = ev.Str(prefix+"_doc_id", res[i].DocID).
			Float64(prefix+"_score", res[i].Score)
		if rs, ok := res[i].Metadata["rerank_score"].(float64); ok {
			ev = ev.Float64(prefix+"_rerank_score", rs)
		}
		// 根因匹配三键实际值（submitTreeConclusion 过滤消费键——对账用）
		ev = ev.Str(prefix+"_root_cause_brief", metaKeysStr(res[i].Metadata, "root_cause", "root_cause_brief")).
			Str(prefix+"_object", metaKeysStr(res[i].Metadata, "object")).
			Str(prefix+"_triple_object", tripleObjectOf(res[i].Metadata))
	}
	ev.Msg("kbsearch retrieval snapshot before threshold filter")
}

// tripleObjectOf 结果 metadata 内嵌 triple JSON 的 object 侧（非 JSON/无键空串）
func tripleObjectOf(m map[string]any) string {
	tjv, ok := m["triple"]
	if !ok {
		return ""
	}
	var tr map[string]any
	if json.Unmarshal([]byte(fmt.Sprint(tjv)), &tr) != nil {
		return ""
	}
	s, _ := tr["object"].(string)
	return s
}

// filterByScoreThreshold 编排层阈值粗筛（rerank 分数优先，未走 rerank 时回落
// 原始 Score；31.5 拍板 11）
func filterByScoreThreshold(res []common.RetrievalResult, threshold float64) []common.RetrievalResult {
	out := make([]common.RetrievalResult, 0, len(res))
	for _, r := range res {
		score := r.Score
		if rs, ok := r.Metadata["rerank_score"].(float64); ok {
			score = rs
		}
		if score >= threshold {
			out = append(out, r)
		}
	}
	return out
}
