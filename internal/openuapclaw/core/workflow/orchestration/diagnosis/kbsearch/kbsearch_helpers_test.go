package kbsearch

import (
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// TestFavorComponent_后过滤排序与空集降级（31.5b 决议 5）
func TestFavorComponent_后过滤排序与空集降级(t *testing.T) {
	mk := func(id, comp string) common.RetrievalResult {
		return common.RetrievalResult{DocID: id, Metadata: map[string]any{"component": comp}}
	}
	// 匹配者排前（稳定保序）
	res := []common.RetrievalResult{mk("a", "推送服务"), mk("b", "消息服务"), mk("c", "推送服务")}
	out := FavorComponent(res, "推送服务")
	if len(out) != 3 || out[0].DocID != "a" || out[1].DocID != "c" || out[2].DocID != "b" {
		t.Fatalf("sort mismatch: %+v", out)
	}
	// 组件匹配空集 → 全量原样（降级零成本）
	res2 := []common.RetrievalResult{mk("a", "消息服务")}
	out2 := FavorComponent(res2, "推送服务")
	if len(out2) != 1 || out2[0].DocID != "a" {
		t.Fatalf("empty-match must degrade to full: %+v", out2)
	}
	// 组件为空 → 原样
	res3 := []common.RetrievalResult{mk("a", "推送服务")}
	if len(FavorComponent(res3, "")) != 1 {
		t.Fatal("empty component must no-op")
	}
}
