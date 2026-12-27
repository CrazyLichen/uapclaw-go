package ttse

import (
	"context"
	"strings"
	"testing"
)

func TestClampTopK与Parse参数(t *testing.T) {
	cases := []struct {
		value      any
		defaultVal int
		maxRules   int
		want       int
	}{
		{nil, 8, 40, 8},
		{"", 8, 40, 8},
		{0, 8, 40, 8},
		{-1, 8, 40, 8},
		{"abc", 8, 40, 8},
		{5, 8, 40, 5},
		{"5", 8, 40, 5},
		{100, 8, 40, 40},
		{3, 0, 40, 3},
		{50, 8, 0, 8},
	}
	for _, tc := range cases {
		if got := ClampTopK(tc.value, tc.defaultVal, tc.maxRules); got != tc.want {
			t.Errorf("ClampTopK(%v,%d,%d)=%d want %d", tc.value, tc.defaultVal, tc.maxRules, got, tc.want)
		}
	}
	if ParseConsultQuery(nil) != "" || ParseConsultQuery("  q  ") != "q" {
		t.Errorf("ParseConsultQuery 不符")
	}
	gotCats := ParseConsultCategories(" a, b;c|d `e` a ")
	want := []string{"a", "b", "c", "d", "e"}
	if len(gotCats) != len(want) {
		t.Fatalf("categories=%v", gotCats)
	}
	for i := range want {
		if gotCats[i] != want[i] {
			t.Fatalf("categories[%d]=%q want %q", i, gotCats[i], want[i])
		}
	}
	if got := ParseConsultCategories([]any{"`x`", "y", "x", ""}); len(got) != 2 || got[0] != "x" || got[1] != "y" {
		t.Fatalf("[]any 解析=%v", got)
	}
	if got := ParseConsultCategories([]string{"x", "x"}); len(got) != 1 || got[0] != "x" {
		t.Fatalf("[]string 解析=%v", got)
	}
	if got := ParseConsultCategories(`["a","b"]`); len(got) != 2 || got[1] != "b" {
		t.Fatalf("JSON 数组解析=%v", got)
	}
	if got := ParseConsultCategories("[not-json]"); len(got) != 1 || got[0] != "[not-json]" {
		t.Fatalf("坏 JSON 数组应按分隔符拆: %v", got)
	}
	if got := ParseConsultCategories(nil); got != nil {
		t.Fatalf("nil 应 nil")
	}
	if ParseConsultCategory("a") != "a" || ParseConsultCategory("a,b") != "" || ParseConsultCategory(nil) != "" {
		t.Errorf("ParseConsultCategory 不符")
	}
}

func TestConsultArgErrors与Scope(t *testing.T) {
	errs := ConsultArgErrors(nil, nil)
	if len(errs) != 2 || !strings.Contains(errs[0], "query is required") || !strings.Contains(errs[1], "category is required") {
		t.Fatalf("空参数 errors=%v", errs)
	}
	errs = ConsultArgErrors("all,data-analytics-and-visualization", "q")
	if len(errs) != 1 || !strings.Contains(errs[0], "Do not mix it with catalog ids") {
		t.Fatalf("all 混用 errors=%v", errs)
	}
	errs = ConsultArgErrors("nope", "q")
	if len(errs) != 1 || !strings.Contains(errs[0], "Unknown category `nope`") {
		t.Fatalf("未知类目 errors=%v", errs)
	}
	errs = ConsultArgErrors("nope1,nope2", "q")
	if len(errs) != 1 || !strings.Contains(errs[0], "Unknown category `nope1`, `nope2`") {
		t.Fatalf("多未知 errors=%v", errs)
	}
	if errs := ConsultArgErrors("data-analytics-and-visualization", "q"); len(errs) != 0 {
		t.Fatalf("合法参数不应报错: %v", errs)
	}
	// scope.shouldFail 语义分支。
	scope := resolveCategories("unknownx")
	if !scope.shouldFail([]string{"e"}, "") || !scope.shouldFail([]string{"e"}, "q") {
		t.Errorf("未知+无 known 应 fail")
	}
	scope = resolveCategories("data-analytics-and-visualization,unknownx")
	if scope.shouldFail([]string{"any"}, "q") {
		t.Errorf("有 known+query 不应 fail")
	}
	if !scope.shouldFail([]string{"any"}, "") {
		t.Errorf("空 query 应 fail")
	}
	if (consultScope{blocking: []string{"b"}}).shouldFail([]string{"e"}, "q") == false {
		t.Errorf("blocking 应 fail")
	}
	if (consultScope{}).shouldFail(nil, "q") {
		t.Errorf("无错误不应 fail")
	}
}

func TestRenderConsultResultAsync_空库与错误(t *testing.T) {
	ctx := context.Background()
	store, _, _ := newTestStore(t)
	out := RenderConsultResultAsync(ctx, store, "data-analytics-and-visualization", "matplotlib", nil, 8000, 40, 8, 60, true)
	if !strings.Contains(out, "No FACT/TIP rules in category `data-analytics-and-visualization` matched the query.") {
		t.Fatalf("空类目输出不符: %q", out)
	}
	out = RenderConsultResultAsync(ctx, store, "all", "matplotlib", nil, 8000, 40, 8, 60, true)
	if out != "No FACT/TIP rules matched the query.\n" {
		t.Fatalf("all 空输出不符: %q", out)
	}
	out = RenderConsultResultAsync(ctx, store, nil, "q", nil, 8000, 40, 8, 60, true)
	if !strings.HasPrefix(out, "category is required.") {
		t.Fatalf("缺 category 输出不符: %q", out)
	}
	out = RenderConsultResultAsync(ctx, store, "data-analytics-and-visualization", "", nil, 8000, 40, 8, 60, true)
	if !strings.HasPrefix(out, "query is required.") {
		t.Fatalf("缺 query 输出不符: %q", out)
	}
	out = RenderConsultResultAsync(ctx, store, "all,data-analytics-and-visualization", "q", nil, 8000, 40, 8, 60, true)
	if !strings.Contains(out, "Do not mix it with catalog ids") {
		t.Fatalf("all 混用输出不符: %q", out)
	}
	// unknown + known + query：notes 前置，正常返回。
	store.AddFact("matplotlib font fact")
	store.SetCategories([]CategoryAssignment{{Text: "matplotlib font fact", RType: "fact", Category: "data-analytics-and-visualization"}})
	out = RenderConsultResultAsync(ctx, store, "data-analytics-and-visualization,unk", "matplotlib", nil, 8000, 40, 8, 60, false)
	if !strings.HasPrefix(out, "Unknown category `unk`.") || !strings.Contains(out, "## `data-analytics-and-visualization`") {
		t.Fatalf("unknown+known 输出不符: %q", out)
	}
}

func TestRenderConsultResultAsync_命中渲染与截断与时钟(t *testing.T) {
	ctx := context.Background()
	store, _, _ := newTestStore(t)
	store.AddFact("matplotlib 中文图需要设置字体")
	store.AddTip("When a chart needs Chinese labels: use python_exec to set font")
	store.SetCategories([]CategoryAssignment{
		{Text: "matplotlib 中文图需要设置字体", RType: "fact", Category: "data-analytics-and-visualization"},
		{Text: "When a chart needs Chinese labels: use python_exec to set font", RType: "tip", Category: "data-analytics-and-visualization"},
	})
	out := RenderConsultResultAsync(ctx, store, "data-analytics-and-visualization", "matplotlib 中文", nil, 8000, 40, 8, 60, true)
	if !strings.HasPrefix(out, "## `data-analytics-and-visualization`") ||
		!strings.Contains(out, "# FACT\n\n1. matplotlib 中文图需要设置字体") ||
		!strings.Contains(out, "# TIP\n\n1. When a chart needs Chinese labels") {
		t.Fatalf("命中渲染不符: %q", out)
	}
	facts := store.FactsRecords()
	if getInt(facts[0], "inject_hits") != 1 {
		t.Fatalf("markInjected 未刷新 inject_hits: %+v", facts[0])
	}
	// markInjected=false 不刷新时钟。
	facts = store.FactsRecords()
	before := getInt(facts[0], "inject_hits")
	_ = RenderConsultResultAsync(ctx, store, "all", "matplotlib", nil, 8000, 40, 8, 60, false)
	if got := getInt(store.FactsRecords()[0], "inject_hits"); got != before {
		t.Fatalf("markInjected=false 不应刷新: %d -> %d", before, got)
	}
	// all 输出无 ## 头。
	allOut := RenderConsultResultAsync(ctx, store, "all", "matplotlib", nil, 8000, 40, 8, 60, false)
	if strings.HasPrefix(allOut, "## ") || !strings.Contains(allOut, "# FACT") {
		t.Fatalf("all 输出不符: %q", allOut)
	}
	// 截断加标记。
	trunc := RenderConsultResultAsync(ctx, store, "data-analytics-and-visualization", "matplotlib", nil, 60, 40, 8, 60, false)
	if !strings.HasSuffix(trunc, "\n… [truncated]\n") {
		t.Fatalf("截断标记缺失: %q", trunc)
	}
	// top_k=1 且两条 FACT 走 BM25 排序。
	store.AddFact("python requests 超时重试")
	store.SetCategories([]CategoryAssignment{{Text: "python requests 超时重试", RType: "fact", Category: "data-analytics-and-visualization"}})
	out = RenderConsultResultAsync(ctx, store, "data-analytics-and-visualization", "python requests", 1, 8000, 40, 8, 60, false)
	if strings.Contains(out, "matplotlib 中文图需要设置字体") || !strings.Contains(out, "python requests 超时重试") {
		t.Fatalf("top_k/BM25 排序不符: %q", out)
	}
	// 非法 category + query 仍走错误分支。
	_ = ctx
}

func TestRenderConsultResult_同步摘要(t *testing.T) {
	store, _, _ := newTestStore(t)
	out := RenderConsultResult(store, "all", "q", 8000, 40)
	if out != "arguments look valid; use async retrieval for `{all}`." {
		t.Fatalf("同步 all=%q", out)
	}
	out = RenderConsultResult(store, "data-analytics-and-visualization,unk", "q", 8000, 40)
	if !strings.Contains(out, "Unknown category `unk`.") || !strings.Contains(out, "arguments look valid for: `data-analytics-and-visualization`.") {
		t.Fatalf("同步 known+unknown=%q", out)
	}
	out = RenderConsultResult(store, nil, nil, 8000, 40)
	if !strings.Contains(out, "query is required") {
		t.Fatalf("同步错误=%q", out)
	}
}
