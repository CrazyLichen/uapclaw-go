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

	if v := got[0].Metadata[MetaHybridLegs]; v != "vector+sparse" {
		t.Fatalf("c1 legs = %v, want vector+sparse", v)
	}
	if got[0].Metadata[MetaVectorScore].(float64) != 0.91 || got[0].Metadata[MetaSparseScore].(float64) != 12.4 {
		t.Fatalf("c1 leg scores = %v/%v", got[0].Metadata[MetaVectorScore], got[0].Metadata[MetaSparseScore])
	}
	if v := got[1].Metadata[MetaHybridLegs]; v != "vector" {
		t.Fatalf("c2 legs = %v, want vector", v)
	}
	if v := got[2].Metadata[MetaHybridLegs]; v != "sparse" {
		t.Fatalf("c3 legs = %v, want sparse", v)
	}
	if _, ok := got[3].Metadata[MetaHybridLegs]; ok {
		t.Fatalf("c4 不应带标注（两路均未命中）")
	}
	// metadata 拷贝语义：腿结果原 map 不被污染
	if _, ok := vecLegs[0].Metadata[MetaHybridLegs]; vecLegs[0].Metadata != nil && ok {
		t.Fatalf("向量腿原 map 被污染")
	}
}

// TestAnnotateHybridLegs_文本键兜底 无 ID 条目按文本哈希匹配（chroma 融合路径）
func TestAnnotateHybridLegs_文本键兜底(t *testing.T) {
	vecLegs := []retrievalcommon.SearchResult{{ID: "c1", Text: "同文本", Score: 0.7}}
	fused := []retrievalcommon.SearchResult{{Text: "同文本", Score: 0.03}}
	got := annotateHybridLegs(fused, vecLegs, nil)
	if v := got[0].Metadata[MetaHybridLegs]; v != "vector" {
		t.Fatalf("legs = %v, want vector（文本哈希兜底）", v)
	}
}
