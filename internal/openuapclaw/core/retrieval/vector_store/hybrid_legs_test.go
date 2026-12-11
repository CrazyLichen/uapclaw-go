package vector_store

import (
	"testing"

	retrievalcommon "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// TestAnnotateHybridLegs 融合标注：双路命中/仅向量/仅关键词/未命中四分支
func TestAnnotateHybridLegs(t *testing.T) {
	vecLegs := []retrievalcommon.SearchResult{
		{ID: "c1", Text: "alpha", Score: 0.91},
		{ID: "c2", Text: "beta", Score: 0.83},
	}
	sparseLegs := []retrievalcommon.SearchResult{
		{ID: "c1", Text: "alpha", Score: 12.4},
		{ID: "c3", Text: "gamma", Score: 9.1},
	}
	fused := []retrievalcommon.SearchResult{
		{ID: "c1", Text: "alpha", Score: 0.032},
		{ID: "c2", Text: "beta", Score: 0.028},
		{ID: "c3", Text: "gamma", Score: 0.026},
		{ID: "c4", Text: "delta", Score: 0.02},
	}
	got := annotateHybridLegs(fused, vecLegs, sparseLegs)

	if got[0].Annot == nil || got[0].Annot.Legs != "vector+sparse" {
		t.Fatalf("c1 legs = %v, want vector+sparse", got[0].Annot)
	}
	if got[0].Annot.VectorScore != 0.91 || got[0].Annot.SparseScore != 12.4 {
		t.Fatalf("c1 leg scores = %v/%v", got[0].Annot.VectorScore, got[0].Annot.SparseScore)
	}
	if got[1].Annot == nil || got[1].Annot.Legs != "vector" {
		t.Fatalf("c2 legs = %v, want vector", got[1].Annot)
	}
	if got[2].Annot == nil || got[2].Annot.Legs != "sparse" {
		t.Fatalf("c3 legs = %v, want sparse", got[2].Annot)
	}
	if got[3].Annot != nil {
		t.Fatalf("c4 不应带标注（两路均未命中）")
	}
	// 载体新建语义：腿结果原行不被污染
	if vecLegs[0].Annot != nil {
		t.Fatalf("向量腿原行被污染")
	}
	// metadata 存储态不被触碰
	if _, ok := got[0].Metadata["kb_hybrid_legs"]; ok {
		t.Fatalf("检索期标注不得写入 metadata（存储/检索态分离）")
	}
}

// TestAnnotateHybridLegs_文本键兜底 无 ID 条目按文本哈希匹配（chroma 融合路径）
func TestAnnotateHybridLegs_文本键兜底(t *testing.T) {
	vecLegs := []retrievalcommon.SearchResult{{ID: "c1", Text: "同文本", Score: 0.7}}
	fused := []retrievalcommon.SearchResult{{Text: "同文本", Score: 0.03}}
	got := annotateHybridLegs(fused, vecLegs, nil)
	if got[0].Annot == nil || got[0].Annot.Legs != "vector" {
		t.Fatalf("legs = %v, want vector（文本哈希兜底）", got[0].Annot)
	}
}
