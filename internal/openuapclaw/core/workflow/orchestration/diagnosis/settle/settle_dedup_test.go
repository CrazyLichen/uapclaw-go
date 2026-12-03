package settle

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// neighborStub 近邻查询替身（注入缝边界替身，规则 3.3 允许）
func neighborStub(hits map[string][]ScoredEntity) EntityNeighbor {
	return func(ctx context.Context, text string, topK int) ([]ScoredEntity, error) {
		return hits[text], nil
	}
}

// lookupStub 全等查边替身（filter key 排序拼接为库存键）
func lookupStub(existing map[string][]common.Triple) EdgeLookup {
	return func(ctx context.Context, filter map[string]string) ([]common.Triple, error) {
		key := filter["subject"] + "|" + filter["predicate"] + "|" + filter["object"]
		return existing[key], nil
	}
}

// edge 表达式快捷构造
func edge(s, p, o string) common.Triple {
	return common.Triple{Subject: s, Predicate: p, Object: o, Metadata: map[string]any{}}
}

// TestNormalizeEntity_近邻归一 caption 近邻超阈值 → 复用既有实体名（决议 7）
func TestNormalizeEntity_近邻归一(t *testing.T) {
	neighbor := neighborStub(map[string][]ScoredEntity{
		"证书到期": {{Name: "证书过期", Score: 0.93}},
	})
	assert.Equal(t, "证书过期", NormalizeEntity(context.Background(), "证书到期", neighbor))
	// 低于阈值保留原名
	neighbor2 := neighborStub(map[string][]ScoredEntity{
		"证书到期": {{Name: "下游限流", Score: 0.60}},
	})
	assert.Equal(t, "证书到期", NormalizeEntity(context.Background(), "证书到期", neighbor2))
	// 查询失败降级保留原名（归一是优化不是闸门）
	neighbor3 := func(ctx context.Context, text string, topK int) ([]ScoredEntity, error) {
		return nil, errors.New("boom")
	}
	assert.Equal(t, "证书到期", NormalizeEntity(context.Background(), "证书到期", neighbor3))
	// nil 缝/空名防御
	assert.Equal(t, "x", NormalizeEntity(context.Background(), "x", nil))
	assert.Equal(t, "", NormalizeEntity(context.Background(), "", neighbor))
}

// TestDedupEdges_全等命中加一 key 全等 → ToBump；未命中 → ToInsert（决议 7）
func TestDedupEdges_全等命中加一(t *testing.T) {
	existing := map[string][]common.Triple{
		"推送收不到|归类|证书过期": {edge("推送收不到", "归类", "证书过期")},
	}
	lookup := lookupStub(existing)
	res, err := DedupEdges(context.Background(), []common.Triple{
		edge("推送收不到", "归类", "证书过期"), // 命中
		edge("证书过期", "方案", "更换证书"),   // 新边
	}, lookup)
	require.NoError(t, err)
	require.Len(t, res.ToBump, 1)
	require.Len(t, res.ToInsert, 1)
	assert.Equal(t, "更换证书", res.ToInsert[0].Object)
}

// TestNormalizeAndDedup_同表象异根因并存 归一后同 subject 两条归类边
// （object 不同 → 都落 ToInsert——"同症多因"建模，决议 9）
func TestNormalizeAndDedup_同表象异根因并存(t *testing.T) {
	neighbor := neighborStub(map[string][]ScoredEntity{
		"推送收不到": {{Name: "推送收不到", Score: 0.99}}, // 自身命中不重写
	})
	existing := map[string][]common.Triple{
		"推送收不到|归类|证书过期": {edge("推送收不到", "归类", "证书过期")},
	}
	out := &ExtractOut{
		SymptomBrief:   "推送收不到",
		RootCauseBrief: "下游限流",
		Triples: []common.Triple{
			edge("推送收不到", "归类", "证书过期"), // 全等命中 → bump
			edge("推送收不到", "归类", "下游限流"), // 同表象异根因 → insert（并存）
		},
	}
	res, err := NormalizeAndDedup(context.Background(), out, neighbor, neighbor, lookupStub(existing))
	require.NoError(t, err)
	require.Len(t, res.ToBump, 1)
	require.Len(t, res.ToInsert, 1)
	assert.Equal(t, "下游限流", res.ToInsert[0].Object)
}

// TestNormalizeAndDedup_根因空过滤归类 business 无根因场景：归类边不可建（无根因端点）
func TestNormalizeAndDedup_根因空过滤归类(t *testing.T) {
	out := &ExtractOut{
		SymptomBrief: "推送断连",
		Triples:      []common.Triple{edge("推送断连", "归类", "")},
	}
	res, err := NormalizeAndDedup(context.Background(), out, nil, nil, lookupStub(nil))
	require.NoError(t, err)
	assert.Empty(t, res.ToInsert)
	assert.Equal(t, "推送断连", res.Symptom)
}

// TestNormalizeAndDedup_同义措辞归一 新摘要"证书到期"归一到"证书过期"后，
// 边端点重写 → 与既有边全等命中（归一在落边前——决议 7 关键语义）
func TestNormalizeAndDedup_同义措辞归一(t *testing.T) {
	neighbor := neighborStub(map[string][]ScoredEntity{
		"证书到期": {{Name: "证书过期", Score: 0.93}},
	})
	existing := map[string][]common.Triple{
		"推送收不到|归类|证书过期": {edge("推送收不到", "归类", "证书过期")},
	}
	out := &ExtractOut{
		SymptomBrief:   "推送收不到",
		RootCauseBrief: "证书到期",
		Triples:        []common.Triple{edge("推送收不到", "归类", "证书到期")},
	}
	res, err := NormalizeAndDedup(context.Background(), out, neighbor, neighbor, lookupStub(existing))
	require.NoError(t, err)
	require.Len(t, res.ToBump, 1, "归一后应与既有边全等命中")
	assert.Equal(t, "证书过期", res.RootCause)
}
