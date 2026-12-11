package vector_store

// hybrid_legs.go hybrid 融合双路标注（31.5d 检索测试双相似度展示）：
// RRFFusion 融合分只有排序语义，条目级"来自向量/关键词哪一路"与各路原始分
// 此前不可得（kbadmin spec 偏差 1）。本文件在融合出口统一补写 Annot 检索期
// 标注载体（2026-12-18 起 metadata 不再承载检索期标注），kbadmin SearchService
// 从 carrier 映射到 wire 顶层字段。

import (
	"fmt"
	"hash/fnv"

	retrievalcommon "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// wkVectorWeight / wkKeywordWeight 加权 RRF 腿权重（31.5 对齐 WeKnora
	// RRFVectorWeight/RRFKeywordWeight 默认 0.7/0.3）——四个 store 的
	// HybridSearch 融合出口共用（utils.RRFFusionWeighted）
	wkVectorWeight  = 0.7
	wkKeywordWeight = 0.3
)

// ──────────────────────────── 非导出函数 ────────────────────────────

// hybridLegKey 条目键：优先 ID，缺 ID（chroma 融合路径不回填 ID）时按文本
// 哈希兜底（与 sqlite 融合 ID 兜底同款 fnv64a）
func hybridLegKey(id, text string) string {
	if id != "" {
		return id
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(text))
	return fmt.Sprintf("%d", h.Sum64())
}

// legScoreMap 腿结果 → 键 → 原始分（ID 键与文本哈希键都登记：融合侧 ID 可能
// 缺失（chroma 路径）或与腿 ID 不同源，文本哈希兜底保证可匹配）
func legScoreMap(legs []retrievalcommon.SearchResult) map[string]float64 {
	m := make(map[string]float64, 2*len(legs))
	for _, r := range legs {
		score := r.Score
		if r.ID != "" {
			m[r.ID] = score
		}
		m[hybridLegKey("", r.Text)] = score
	}
	return m
}

// annotateHybridLegs 融合结果逐条补写双路标注（Annot 载体新建写入，不触碰
// metadata——存储态与检索态分离）。
func annotateHybridLegs(fused []retrievalcommon.SearchResult, vecLegs, sparseLegs []retrievalcommon.SearchResult) []retrievalcommon.SearchResult {
	vecScores := legScoreMap(vecLegs)
	sparseScores := legScoreMap(sparseLegs)
	for i := range fused {
		key := hybridLegKey(fused[i].ID, fused[i].Text)
		_, hitVec := vecScores[key]
		_, hitSparse := sparseScores[key]
		if !hitVec && !hitSparse {
			continue
		}
		annot := &retrievalcommon.RetrievalAnnotations{}
		switch {
		case hitVec && hitSparse:
			annot.Legs = "vector+sparse"
		case hitVec:
			annot.Legs = "vector"
		default:
			annot.Legs = "sparse"
		}
		if hitVec {
			annot.VectorScore = vecScores[key]
		}
		if hitSparse {
			annot.SparseScore = sparseScores[key]
		}
		fused[i].Annot = annot
	}
	return fused
}
