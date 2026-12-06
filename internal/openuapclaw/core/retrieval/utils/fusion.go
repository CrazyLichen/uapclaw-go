package utils

import (
	"sort"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// RRFFusion 倒数秩融合（Reciprocal Rank Fusion）。
// 将多路检索结果融合为单一排序结果。
// 对齐 Python retrieval/utils/fusion.py (rrf_fusion)。
//   - 用 text 作为唯一键做去重
//   - RRF 分数 = Σ 1/(k + rank)
//   - 保留首次出现的 metadata
//   - 按分数降序排列
//
// Python:
//
//	for rank, result in enumerate(results, start=1):
//	    score_dict[key] += 1.0 / (k + rank)
//	    if key not in result_dict: result_dict[key] = result
func RRFFusion(resultsList [][]common.RetrievalResult, k int) []common.RetrievalResult {
	if len(resultsList) == 0 {
		return nil
	}

	scoreDict := make(map[string]float64)
	resultDict := make(map[string]*common.RetrievalResult)

	// 对齐 Python: for results in results_list:
	//   for rank, result in enumerate(results, start=1):
	for _, results := range resultsList {
		for rank, result := range results {
			// 对齐 Python: key = result.text
			key := result.Text
			// 对齐 Python: score_dict[key] += 1.0 / (k + rank)
			// Python enumerate(start=1)，Go rank 从 0 开始，所以用 rank+1
			scoreDict[key] += 1.0 / float64(k+rank+1)
			// 对齐 Python: if key not in result_dict: result_dict[key] = result
			if _, exists := resultDict[key]; !exists {
				resultDict[key] = &result
			}
		}
	}

	// 对齐 Python: sorted_items = sorted(score_dict.items(), key=lambda x: x[1], reverse=True)
	type kv struct {
		key   string
		score float64
	}
	var sorted []kv
	for key, score := range scoreDict {
		sorted = append(sorted, kv{key: key, score: score})
	}
	// T-23: Python sorted() 是稳定排序——并列分数时保持各列表首次出现顺序。
	// Go sort.Slice 非稳定，改用 SliceStable 对齐。
	sort.SliceStable(sorted, func(i, j int) bool {
		return sorted[i].score > sorted[j].score
	})

	// 对齐 Python: fused_results = []
	//   for key, score in sorted_items:
	//     result = result_dict[key]; result.score = score; fused_results.append(result)
	fusedResults := make([]common.RetrievalResult, 0, len(sorted))
	for _, item := range sorted {
		result := *resultDict[item.key]
		result.Score = item.score
		fusedResults = append(fusedResults, result)
	}
	return fusedResults
}

// RRFFusionWeighted 加权 RRF 融合（WeKnora fuseWithRRF 对齐——Go 侧私有扩展，
// Python openjiuwen 无对应物，偏差登记 spec「已知偏差」）。
// 与 RRFFusion（Python rrf_fusion 一比一）的差异：
//   - 每路带权重（WeKnora RRFVectorWeight/RRFKeywordWeight，默认 0.7/0.3）
//   - 分数按 maxRRF 归一到 [0,1]（maxRRF = Σweights/(k+1)，双路 rank1 = 1.0）
//     ——BM25/RRF 原始分无量纲语义，归一后与 WeKnora 检索测试面板分数同形态
//   - 去重键沿用 text、保留首次出现 metadata（调用方按向量路在前的顺序传参，
//     与 WeKnora「prefer vector result's metadata」语义一致）、稳定排序
//
// resultsList 与 weights 一一对应（长度必须相等，空列表可带 0 权重占位）；
// k 与 WeKnora RRFK 同源（默认 60）。
func RRFFusionWeighted(resultsList [][]common.RetrievalResult, k int, weights []float64) []common.RetrievalResult {
	if len(resultsList) == 0 {
		return nil
	}
	if len(weights) != len(resultsList) {
		// 防御：权重数不齐时视为无权重融合（不 panic，回退等权语义由调用方保证）
		return nil
	}

	weightSum := 0.0
	for _, w := range weights {
		weightSum += w
	}
	// WeKnora fuseWithRRF: maxRRF = (vectorWeight + keywordWeight) / (rrfK + 1)
	maxRRF := weightSum / float64(k+1)

	scoreDict := make(map[string]float64)
	resultDict := make(map[string]*common.RetrievalResult)
	for listIdx, results := range resultsList {
		for rank, result := range results {
			key := result.Text
			scoreDict[key] += weights[listIdx] / float64(k+rank+1)
			if _, exists := resultDict[key]; !exists {
				resultDict[key] = &result
			}
		}
	}

	type kv struct {
		key   string
		score float64
	}
	var sorted []kv
	for key, score := range scoreDict {
		sorted = append(sorted, kv{key: key, score: score})
	}
	// 稳定排序（同 RRFFusion T-23 口径：并列分数保持首次出现顺序）
	sort.SliceStable(sorted, func(i, j int) bool {
		return sorted[i].score > sorted[j].score
	})

	fusedResults := make([]common.RetrievalResult, 0, len(sorted))
	for _, item := range sorted {
		result := *resultDict[item.key]
		// WeKnora fuseWithRRF: info.Score = rrfScore / maxRRF
		result.Score = item.score / maxRRF
		fusedResults = append(fusedResults, result)
	}
	return fusedResults
}
