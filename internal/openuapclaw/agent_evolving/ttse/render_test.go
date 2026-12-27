package ttse

import (
	"strings"
	"testing"
)

func TestRenderFactsMD(t *testing.T) {
	if got := RenderFactsMD(nil, false); got != "" {
		t.Errorf("空 facts 应返回空串: %q", got)
	}
	got := RenderFactsMD([]RuleRecord{{Text: "low", Count: 1}, {Text: "high", Count: 3}}, false)
	if !strings.HasPrefix(got, "# Environment Facts\n\nConfirmed observations") {
		t.Errorf("非 retrieved 头部不符: %q", got)
	}
	if !strings.Contains(got, "1. high\n2. low\n") {
		t.Errorf("应按 count 降序编号: %q", got)
	}
	got2 := RenderFactsMD([]RuleRecord{{Text: "f"}}, true)
	if got2 != "# FACT\n\n1. f\n" {
		t.Errorf("retrieved 渲染不符: %q", got2)
	}
}

func TestRenderTipsMD(t *testing.T) {
	if got := RenderTipsMD([]RuleRecord{{Text: "x"}}, true, ""); got != "# TIP\n\n1. x\n" {
		t.Errorf("retrieved tips 渲染不符: %q", got)
	}
	if got := RenderTipsMD(nil, true, ""); got != "" {
		t.Errorf("retrieved 空 tips 应返回空串: %q", got)
	}
	got := RenderTipsMD(nil, false, "")
	if !strings.HasPrefix(got, "# Task Tactics") || !strings.Contains(got, "(No tactics learned yet.)") {
		t.Errorf("非 retrieved 空 tips 不符: %q", got)
	}
	got = RenderTipsMD([]RuleRecord{{Text: "t"}}, false, "CAPS")
	if !strings.Contains(got, "## Available capabilities\n\nCAPS\n") || !strings.Contains(got, "1. t") {
		t.Errorf("capabilities 注入不符: %q", got)
	}
}

func TestBuildSectionText_RulesNumbered(t *testing.T) {
	if got := BuildSectionText(nil, nil, true, ""); got != "" {
		t.Errorf("retrieved 全空应返回空串: %q", got)
	}
	if got := BuildSectionText(nil, nil, false, ""); !strings.Contains(got, "(No tactics learned yet.)") {
		t.Errorf("非 retrieved 空库应含空 tactics 提示: %q", got)
	}
	got := BuildSectionText([]RuleRecord{{Text: "f"}}, []RuleRecord{{Text: "t"}}, true, "")
	if got != "# FACT\n\n1. f\n\n\n# TIP\n\n1. t\n" {
		t.Errorf("组合渲染不符: %q", got)
	}
	numbered := RulesNumbered([]RuleEntry{{Text: "f", RType: "fact"}, {Text: "t", RType: "tip"}})
	if numbered != "1. [FACT] f\n2. [TIP] t" {
		t.Errorf("RulesNumbered 不符: %q", numbered)
	}
	if !strings.Contains(DiskCatalogGuidanceCN, "ttse_consult") || !strings.Contains(DiskCatalogGuidanceEN, "ttse_consult") {
		t.Errorf("guidance 常量缺 ttse_consult")
	}
	if !strings.Contains(QueryGuidanceCN, "检索 query") || !strings.Contains(QueryGuidanceEN, "keywords") {
		t.Errorf("query guidance 常量缺损")
	}
}
