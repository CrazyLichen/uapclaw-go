package utils

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// TestRRFFusion_单路结果 测试单路结果顺序不变
func TestRRFFusion_单路结果(t *testing.T) {
	list := [][]common.RetrievalResult{
		{
			{Text: "a", Score: 0.9, Metadata: map[string]any{}},
			{Text: "b", Score: 0.8, Metadata: map[string]any{}},
		},
	}
	result := RRFFusion(list, 60)
	assert.Len(t, result, 2)
	// 单路结果顺序不变
	assert.Equal(t, "a", result[0].Text)
	assert.Equal(t, "b", result[1].Text)
}

// TestRRFFusion_两路融合 测试 RRF 融合逻辑
func TestRRFFusion_两路融合(t *testing.T) {
	list := [][]common.RetrievalResult{
		{
			{Text: "a", Score: 0.9, Metadata: map[string]any{"source": "vec"}},
			{Text: "b", Score: 0.8, Metadata: map[string]any{"source": "vec"}},
		},
		{
			{Text: "b", Score: 0.95, Metadata: map[string]any{"source": "text"}},
			{Text: "c", Score: 0.7, Metadata: map[string]any{"source": "text"}},
		},
	}
	result := RRFFusion(list, 60)
	assert.Len(t, result, 3)
	// "b" 在两路都出现，RRF 分数最高
	assert.Equal(t, "b", result[0].Text)
	// "b" 保留首次出现的 metadata（来自 vec）
	assert.Equal(t, "vec", result[0].Metadata["source"])
}

// TestRRFFusion_空列表 测试空输入
func TestRRFFusion_空列表(t *testing.T) {
	result := RRFFusion(nil, 60)
	assert.Empty(t, result)
}

// TestRRFFusion_空子列表 测试空子列表
func TestRRFFusion_空子列表(t *testing.T) {
	list := [][]common.RetrievalResult{
		{},
		{{Text: "a", Score: 0.9, Metadata: map[string]any{}}},
	}
	result := RRFFusion(list, 60)
	assert.Len(t, result, 1)
}

// TestRRFFusion_分数计算 测试 RRF 分数公式
func TestRRFFusion_分数计算(t *testing.T) {
	list := [][]common.RetrievalResult{
		{
			{Text: "x", Score: 0, Metadata: map[string]any{}}, // rank=1, k=2: 1/(2+1) = 0.333
		},
		{
			{Text: "x", Score: 0, Metadata: map[string]any{}}, // rank=1, k=2: 1/(2+1) = 0.333
		},
	}
	result := RRFFusion(list, 2)
	assert.Len(t, result, 1)
	// 两路 rank=1: 1/(2+1) + 1/(2+1) = 2/3 ≈ 0.667
	assert.InDelta(t, 2.0/3.0, result[0].Score, 0.001)
}

// TestRRFFusion_保留Metadata 测试首次出现 metadata 保留
func TestRRFFusion_保留Metadata(t *testing.T) {
	list := [][]common.RetrievalResult{
		{
			{Text: "doc1", Score: 0.9, Metadata: map[string]any{"doc_id": "d1", "chunk_id": "c1"}},
		},
		{
			{Text: "doc1", Score: 0.8, Metadata: map[string]any{"doc_id": "d2", "chunk_id": "c2"}},
		},
	}
	result := RRFFusion(list, 60)
	assert.Len(t, result, 1)
	// 保留首次出现的 metadata
	assert.Equal(t, "d1", result[0].Metadata["doc_id"])
	assert.Equal(t, "c1", result[0].Metadata["chunk_id"])
}

// TestRRFFusionWeighted_对齐WeKnora fuseWithRRF：加权 + maxRRF 归一（双路 rank1=1.0）。
func TestRRFFusionWeighted_加权归一(t *testing.T) {
	vec := []common.RetrievalResult{{Text: "B", Score: 0.9}, {Text: "A", Score: 0.8}}
	sparse := []common.RetrievalResult{{Text: "B", Score: 5.0}, {Text: "C", Score: 2.0}}
	got := RRFFusionWeighted([][]common.RetrievalResult{vec, sparse}, 60, []float64{0.7, 0.3})
	if len(got) != 3 {
		t.Fatalf("融合 3 条: %d", len(got))
	}
	// maxRRF = (0.7+0.3)/61；双路 rank1（B: 0.7/61 + 0.3/61）= 1.0
	maxRRF := 1.0 / 61.0
	if got[0].Text != "B" {
		t.Fatalf("top1 应为双命中 B: %s", got[0].Text)
	}
	if diff := got[0].Score - 1.0; diff > 1e-9 || diff < -1e-9 {
		t.Fatalf("双路 rank1 归一后应为 1.0: %v", got[0].Score)
	}
	// A 仅向量 rank2（B 在向量路 rank1）：0.7/62 / maxRRF
	wantA := (0.7 / 62.0) / maxRRF
	if got[1].Text != "A" || diffAbs(got[1].Score, wantA) > 1e-9 {
		t.Fatalf("A 应为向量 rank2 归一分: got %v want %v", got[1].Score, wantA)
	}
	// C 仅关键词 rank2：0.3/62 / maxRRF < A
	if got[2].Text != "C" || got[2].Score >= got[1].Score {
		t.Fatalf("C 应低于 A: %v vs %v", got[2].Score, got[1].Score)
	}
}

// TestRRFFusionWeighted_单腿权重回落 单腿时用该腿自身权重归一（top 仍 = 1.0）。
func TestRRFFusionWeighted_单腿(t *testing.T) {
	got := RRFFusionWeighted([][]common.RetrievalResult{{{Text: "X"}}}, 60, []float64{0.7})
	if len(got) != 1 || diffAbs(got[0].Score, 1.0) > 1e-9 {
		t.Fatalf("单腿 rank1 归一后应 1.0: %+v", got)
	}
}

// TestRRFFusionWeighted_长度不齐防御 weights 与 lists 长度不一致返回 nil 不 panic。
func TestRRFFusionWeighted_长度不齐(t *testing.T) {
	if got := RRFFusionWeighted([][]common.RetrievalResult{{{Text: "X"}}}, 60, []float64{}); got != nil {
		t.Fatalf("长度不齐应返回 nil: %+v", got)
	}
}

func diffAbs(a, b float64) float64 {
	if a > b {
		return a - b
	}
	return b - a
}
