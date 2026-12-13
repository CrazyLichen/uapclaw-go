package settle

import (
	"context"
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// ──────────────────────────── 常量 ────────────────────────────

// ScoredEntity 近邻实体（caption 向量查询产物）
type ScoredEntity struct {
	// Name 既有实体名（subject/object 字段值）
	Name string
	// Score 相似度（cos）
	Score float64
}

// DedupResult 归一+去重产物（archive 层据此分流：更新既有边 or 落新边）
type DedupResult struct {
	// Symptom 归一后表象实体名
	Symptom string
	// RootCause 归一后根因实体名（business 无根因时为空）
	RootCause string
	// ToBump 全等命中既有边（hit_count+1 + doc_id 追加副本）
	ToBump []common.Triple
	// ToInsert 新边（metadata 由 archive 层补 doc_id/hit_count/类型枚举）
	ToInsert []common.Triple
}

// ──────────────────────────── 枚举 ────────────────────────────
// EntityNeighbor 实体近邻查询（triples collection caption 向量 top-k；实现=装配层
// embed+过滤查询闭包——对齐 HitCountProvider 函数注入惯例）
type EntityNeighbor func(ctx context.Context, text string, topK int) ([]ScoredEntity, error)

// EdgeLookup 边级字段全等查询（triples collection metadata 过滤；确定性零 embedding）
type EdgeLookup func(ctx context.Context, filter map[string]string) ([]common.Triple, error)

// ──────────────────────────── 常量 ────────────────────────────
// entityMergeThreshold 实体归一阈值（决议 7：caption 近邻 cos>阈值 → 复用既有
// 实体名——表象/根因双侧同款；宁漏并不错并，31.8 讨论拍板口径）
const entityMergeThreshold = 0.88

// ──────────────────────────── 导出函数 ────────────────────────────
// NormalizeEntity 实体归一（决议 7）：近邻查询 top1 超阈值 → 复用既有实体名；
// 否则保留原名。查询失败降级保留原名（归一是优化不是闸门）。
func NormalizeEntity(ctx context.Context, name string, neighbor EntityNeighbor) string {
	if name == "" || neighbor == nil {
		return name
	}
	hits, err := neighbor(ctx, name, 1)
	if err != nil || len(hits) == 0 {
		// 归一命中率观测（阈值调优数据面）：query_name + miss 原因
		logger.Warn(logComponentSettle).
			Str("event_type", "ENTITY_NORMALIZE_MISS").
			Str("query_name", name).
			Bool("neighbor_error", err != nil).
			Msg("entity normalize miss: no neighbor")
		return name // 降级：归一失败不影响归档主链
	}
	if hits[0].Score >= entityMergeThreshold && hits[0].Name != "" {
		logger.Info(logComponentSettle).
			Str("event_type", "ENTITY_NORMALIZE_MERGE").
			Str("query_name", name).
			Str("hit_name", hits[0].Name).
			Float64("score", hits[0].Score).
			Float64("threshold", entityMergeThreshold).
			Msg("entity normalize merged to existing entity")
		return hits[0].Name
	}
	// 近邻有值但低于阈值：漏并观测（平行实体堆积主通道——线上数据调阈值）
	logger.Info(logComponentSettle).
		Str("event_type", "ENTITY_NORMALIZE_BELOW_THRESHOLD").
		Str("query_name", name).
		Str("hit_name", hits[0].Name).
		Float64("score", hits[0].Score).
		Float64("threshold", entityMergeThreshold).
		Msg("entity normalize below threshold, new entity")
	return name
}

// DedupEdges 边级去重（决议 7：先归一后落边由调用方负责——本函数只做全等分流）。
// key=(subject,predicate,object) 字段全等：命中 → ToBump（hit_count+1 语义）；
// 未命中 → ToInsert（新边）。
func DedupEdges(ctx context.Context, triples []common.Triple, lookup EdgeLookup) (*DedupResult, error) {
	res := &DedupResult{}
	for _, tr := range triples {
		filter := map[string]string{
			"subject":   tr.Subject,
			"predicate": tr.Predicate,
			"object":    tr.Object,
		}
		existing, err := lookup(ctx, filter)
		if err != nil {
			return nil, fmt.Errorf("dedup edge lookup: %w", err)
		}
		if len(existing) > 0 {
			res.ToBump = append(res.ToBump, existing[0])
			continue
		}
		res.ToInsert = append(res.ToInsert, tr)
	}
	return res, nil
}

// NormalizeAndDedup 编排入口：先归一表象/根因实体（双侧近邻缝——表象比对归类边
// subject 侧、根因比对 object 侧，装配层闭包各自实现），重写边端点后全等分流
// （决议 7/9：归一在落边前——同义措辞汇到同一实体，多根因分叉才能被判定树看到）。
func NormalizeAndDedup(ctx context.Context, out *ExtractOut, symptomN, rootCauseN EntityNeighbor,
	lookup EdgeLookup) (*DedupResult, error) {
	if out == nil {
		return &DedupResult{}, nil
	}
	res := &DedupResult{
		Symptom:   NormalizeEntity(ctx, out.SymptomBrief, symptomN),
		RootCause: NormalizeEntity(ctx, out.RootCauseBrief, rootCauseN),
	}
	// 边端点重写：subject/object 若等于原摘要名 → 换归一后实体名
	rewritten := make([]common.Triple, 0, len(out.Triples))
	for _, tr := range out.Triples {
		tr.Subject = remap(tr.Subject, out.SymptomBrief, out.RootCauseBrief, res)
		tr.Object = remap(tr.Object, out.SymptomBrief, out.RootCauseBrief, res)
		rewritten = append(rewritten, tr)
	}
	// 根因摘要为空（business 场景）时"归类"边不可建（无根因端点）——过滤
	filtered := rewritten[:0]
	for _, tr := range rewritten {
		if tr.Predicate == "归类" && (tr.Subject == "" || tr.Object == "") {
			continue
		}
		filtered = append(filtered, tr)
	}
	dr, err := DedupEdges(ctx, filtered, lookup)
	if err != nil {
		return nil, err
	}
	dr.Symptom, dr.RootCause = res.Symptom, res.RootCause
	return dr, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// remap 边端点归一重写（等于原摘要名 → 归一后名；其余端点原样）
func remap(v, symptomOrig, rootCauseOrig string, res *DedupResult) string {
	if v == symptomOrig && res.Symptom != "" {
		return res.Symptom
	}
	if v == rootCauseOrig && res.RootCause != "" {
		return res.RootCause
	}
	return v
}
