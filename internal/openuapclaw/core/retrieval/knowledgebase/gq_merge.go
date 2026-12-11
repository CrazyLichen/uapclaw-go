package knowledgebase

// gq_merge.go 生成问题命中归并（2026-12-10 用户拍板：gq 命中换回子块正文
// 参与打分/rerank——对齐三元组扩回正文的做法，替代 gq 独立行形态）。
// 归并在 enrichStage 之前执行（gq 行 Text 仍为问题文本，问题串在此捕获；
// 换回正文由既有 enrichStage 按 chunk_id 回查台账完成）。多源合并语义：
// 同一 chunk 同时被 gq 与 hybrid 命中 → 合并为一行，Score 取 max，
// 来源标记并存（Annot 载体：Legs/双路分 与 GQHit/GQQuestions 正交并存）。

import (
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// mergeGeneratedQuestions gq 归并：
//   - useGQ=false：旧行为——gq 行直接过滤（use_generated_questions 请求级
//     三态开关的关闭半边）
//   - useGQ=true：gq 行按 chunk_id 分组 → 与同 chunk 的非 gq 行合并（Score
//     取 max、Annot 标记并存、问题串记入 GQHit/GQQuestions）；
//     无同 chunk 正文命中时由 gq 行自形（Text 保留问题文本，enrichStage
//     按 chunk_id 回查台账换成正文）
func mergeGeneratedQuestions(results []common.RetrievalResult, useGQ bool) []common.RetrievalResult {
	// 快路径：无 gq 行原样返回（绝大多数检索不涉及）
	hasGQ := false
	for i := range results {
		if isGQRow(results[i]) {
			hasGQ = true
			break
		}
	}
	if !hasGQ {
		return results
	}
	type gqGroup struct {
		base      common.RetrievalResult // 首条 gq 行（doc_id/kb_id 等键保留）
		questions []string
		score     float64
	}
	gqByID := map[string]*gqGroup{}
	byID := map[string]int{} // chunkID → out 下标
	out := make([]common.RetrievalResult, 0, len(results))
	appendRow := func(r common.RetrievalResult) {
		id := rowChunkID(r)
		if idx, ok := byID[id]; ok {
			// 同 chunk 重复命中：Score 取 max，metadata 键并集（已有键优先）
			if r.Score > out[idx].Score {
				out[idx].Score = r.Score
			}
			if out[idx].DocID == "" {
				out[idx].DocID = r.DocID
			}
			for k, v := range r.Metadata {
				if _, exists := out[idx].Metadata[k]; !exists {
					out[idx].Metadata[k] = v
				}
			}
			return
		}
		byID[id] = len(out)
		out = append(out, r)
	}
	for i := range results {
		r := results[i]
		if !isGQRow(r) {
			appendRow(r)
			continue
		}
		if !useGQ {
			continue // 旧行为：gq 行过滤
		}
		// gq 行锚定以 metadata chunk_id 优先（行自身 ChunkID=gq 向量行 ID
		// cN-gqN，非原文块主键——与 appendRow 的普通行口径相反）
		id := resultMetaString(r.Metadata, "chunk_id")
		if id == "" {
			id = rowChunkID(r)
		}
		if id == "" {
			continue // 无锚定行丢弃（异常形态）
		}
		g, ok := gqByID[id]
		if !ok {
			g = &gqGroup{base: r, score: r.Score}
			gqByID[id] = g
		}
		if r.Score > g.score {
			g.score = r.Score
		}
		g.questions = append(g.questions, stripDocNamePrefix(r.Text))
	}
	// gq 组并入：有同 chunk 正文命中 → 并入既有行；否则由首条 gq 行自形
	// （Text=问题文本占位，enrichStage 按 chunk_id 回查台账换回正文）
	for id, g := range gqByID {
		if idx, ok := byID[id]; ok {
			if g.score > out[idx].Score {
				out[idx].Score = g.score
			}
			setGQMarkers(&out[idx], g.questions)
			continue
		}
		row := g.base
		if row.Metadata != nil {
			delete(row.Metadata, "kind") // kind 标记由 Annot GQHit 取代
		}
		row.ChunkID = id
		row.Score = g.score
		setGQMarkers(&row, g.questions)
		byID[id] = len(out)
		out = append(out, row)
	}
	return out
}

// isGQRow 生成问题行判定。chroma 入库 NormalizeVectorMetadata 固定键集会丢
// kind——可靠标记=source_id 形如 "<chunkID>-gqN"（questionEntry 写入，≠正文行
// 的 source_id==chunk_id）；kind 键存在时（sqlite 原始 metadata 形态）同样识别。
func isGQRow(r common.RetrievalResult) bool {
	if resultMetaString(r.Metadata, "kind") == "generated_question" {
		return true
	}
	sid := resultMetaString(r.Metadata, "source_id")
	cid := resultMetaString(r.Metadata, "chunk_id")
	return sid != "" && cid != "" && sid != cid && strings.HasPrefix(sid, cid+"-gq")
}

// rowChunkID 行主键（ChunkID 缺失回落 metadata 键——enrichStage 同款口径）
func rowChunkID(r common.RetrievalResult) string {
	if r.ChunkID != "" {
		return r.ChunkID
	}
	if id := resultMetaString(r.Metadata, "chunk_id"); id != "" {
		return id
	}
	return resultMetaString(r.Metadata, "id")
}

// stripDocNamePrefix 去掉 gq 行文本的标题前缀（questionEntry：docName+"\n"+question
// ——展示层只要问题本身）
func stripDocNamePrefix(text string) string {
	if i := strings.IndexByte(text, '\n'); i >= 0 {
		return text[i+1:]
	}
	return text
}

// setGQMarkers 问题增强标记写入（Annot 载体；问题串去重追加）
func setGQMarkers(r *common.RetrievalResult, questions []string) {
	a := r.EnsureAnnot()
	a.GQHit = true
	seen := map[string]bool{}
	for _, q := range a.GQQuestions {
		seen[q] = true
	}
	for _, q := range questions {
		if !seen[q] {
			a.GQQuestions = append(a.GQQuestions, q)
			seen[q] = true
		}
	}
}
