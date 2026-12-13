package render

import (
	"strings"
	"testing"

	commonmodels "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/common"
)

// TestTokenizeCamel 前瞻语义等价
func TestTokenizeCamel(t *testing.T) {
	// Python 正则基准：WebSearch → [web, search]；HTTPServer → [http, server]
	if got := strings.Join(tokenizeCamel("WebSearch"), "|"); got != "web|search" {
		t.Fatalf("漂移: %v", tokenizeCamel("WebSearch"))
	}
	if got := strings.Join(tokenizeCamel("HTTPServer"), "|"); got != "http|server" {
		t.Fatalf("连续大写漂移: %v", tokenizeCamel("HTTPServer"))
	}
	if got := strings.Join(tokenizeCamel("web2go"), "|"); got != "web|2|go" {
		t.Fatalf("数字漂移: %v", tokenizeCamel("web2go"))
	}
}

// TestBuildExposedFragment 树展开与码分配
func TestBuildExposedFragment(t *testing.T) {
	root := &commonmodels.RetrieverNode{
		NodeID: "ROOT", Label: "ROOT",
		Children: []commonmodels.RetrieverNode{
			{NodeID: "media", Label: "Media", Description: "media desc",
				Children: []commonmodels.RetrieverNode{
					{NodeID: "audio", Label: "Audio", Items: []commonmodels.RetrieverItem{
						{ItemID: "s1", Payload: "s1", Label: "S1", Description: "audio skill"},
					}},
				}},
			{NodeID: "docs", Label: "Docs", Items: []commonmodels.RetrieverItem{
				{ItemID: "s2", Payload: "s2", Label: "S2", Description: "doc skill"},
			}},
		},
	}
	var count func(n *commonmodels.RetrieverNode) int
	count = func(n *commonmodels.RetrieverNode) int {
		total := len(n.Items)
		for i := range n.Children {
			total += count(&n.Children[i])
		}
		return total
	}
	fragment := BuildExposedFragment(root, []string{"ROOT"}, DisclosureConfig{
		MaxExposureDepthPerCall: 2, ExposureThreshold: 12,
	}, count)
	// 可选：media 分支（audio 叶未暴露）+ s2
	if len(fragment.CodeToResolution) != 2 {
		t.Fatalf("可选数=%d", len(fragment.CodeToResolution))
	}
	if fragment.FlatListMode {
		t.Fatal("非扁平形态")
	}
	if fragment.CodeWidth != 2 {
		t.Fatalf("边界名码宽漂移: %d", fragment.CodeWidth)
	}
	if !strings.Contains(fragment.RenderedTree, "Category Media") {
		t.Fatalf("渲染漂移: %s", fragment.RenderedTree)
	}
	// media 分支节点可选
	if resolution, ok := fragment.CodeToResolution["1"]; ok {
		if resolution.IsTerminal {
			t.Fatal("media 应为分支")
		}
	}
}

// TestBuildExposedFragmentFlat 扁平形态与紧凑码
func TestBuildExposedFragmentFlat(t *testing.T) {
	root := &commonmodels.RetrieverNode{
		NodeID: "ROOT", Label: "ROOT",
		Items: []commonmodels.RetrieverItem{
			{ItemID: "b", Payload: "b", Label: "B", Description: "beta"},
			{ItemID: "a", Payload: "a", Label: "A", Description: "alpha"},
		},
	}
	fragment := BuildExposedFragment(root, []string{"ROOT"}, DisclosureConfig{
		MaxExposureDepthPerCall: 2, ExposureThreshold: 12,
		CompactBoundaryCodesEnabled: true,
		CompactBoundaryCodebook:     []string{"IU", "BK"},
		FlattenFullTreeInPrompt:     true,
	}, func(*commonmodels.RetrieverNode) int { return 2 })
	if !fragment.FlatListMode || fragment.CodeWidth != 2 {
		t.Fatalf("紧凑扁平漂移: %v %d", fragment.FlatListMode, fragment.CodeWidth)
	}
	if fragment.CodeToResolution["IU"] == nil || fragment.CodeToResolution["BK"] == nil {
		t.Fatal("码表分配漂移")
	}
	// 紧凑渲染 JSON 含 id 键
	if !strings.Contains(fragment.RenderedTree, `"id": "IU"`) {
		t.Fatalf("紧凑渲染漂移: %s", fragment.RenderedTree)
	}
	// 排序：a 先于 b
	if fragment.CodeToResolution["IU"].DisplayName != "A" {
		t.Fatalf("排序漂移: %+v", fragment.CodeToResolution["IU"])
	}
	// 解析
	selected := ParseSelectedCodes(fragment, "IU")
	if len(selected) != 1 || selected[0].Code != "IU" {
		t.Fatalf("解析漂移: %+v", selected)
	}
	// 拼接形态
	selected = ParseSelectedCodes(fragment, "IUBK")
	if len(selected) != 2 {
		t.Fatalf("拼接解析漂移: %d", len(selected))
	}
	// 弃权
	if ParseSelectedCodes(fragment, "0") != nil {
		t.Fatal("弃权应空")
	}
}

// TestBuildDisclosurePromptParts 提示词分段与缓存
func TestBuildDisclosurePromptParts(t *testing.T) {
	root := &commonmodels.RetrieverNode{NodeID: "ROOT", Label: "ROOT",
		Items: []commonmodels.RetrieverItem{{ItemID: "a", Payload: "a", Label: "A"}}}
	fragment := BuildExposedFragment(root, []string{"ROOT"}, DisclosureConfig{
		MaxExposureDepthPerCall: 2, ExposureThreshold: 12}, func(*commonmodels.RetrieverNode) int { return 1 })
	parts := BuildDisclosurePromptParts(fragment, []map[string]string{{"role": "user", "content": "query text"}}, 3)
	if len(parts.FullMessages) != 2 {
		t.Fatalf("消息数=%d", len(parts.FullMessages))
	}
	if !strings.Contains(parts.SuffixText, "[req:") || !strings.Contains(parts.SuffixText, "query text") {
		t.Fatalf("suffix 漂移: %s", parts.SuffixText)
	}
	if len(parts.CacheID) != 32 {
		t.Fatalf("缓存键长度=%d", len(parts.CacheID))
	}
	// 非扁平 → USER_REQUEST 尾标
	if !strings.HasSuffix(parts.SuffixText, "</USER_REQUEST>") {
		t.Fatalf("尾标漂移: %s", parts.SuffixText)
	}
	// 两次同参 → 同 cache_id（静态缓存）
	parts2 := BuildDisclosurePromptParts(fragment, []map[string]string{{"role": "user", "content": "other"}}, 3)
	if parts2.CacheID != parts.CacheID {
		t.Fatal("静态缓存漂移")
	}
}

// TestNonCompactParse 标签/数值/模糊解析
func TestNonCompactParse(t *testing.T) {
	root := &commonmodels.RetrieverNode{NodeID: "ROOT", Label: "ROOT",
		Items: []commonmodels.RetrieverItem{
			{ItemID: "web-search", Payload: "web-search", Label: "web-search"},
			{ItemID: "mail", Payload: "mail", Label: "mail"},
		}}
	fragment := BuildExposedFragment(root, []string{"ROOT"}, DisclosureConfig{
		MaxExposureDepthPerCall: 2, ExposureThreshold: 12}, func(*commonmodels.RetrieverNode) int { return 2 })
	// 数值码 → 序位
	if got := ParseSelectedCodes(fragment, "1"); len(got) != 1 || got[0].Code != "WebSearch" {
		t.Fatalf("数值解析漂移: %+v", got)
	}
	// 候选行形态
	if got := ParseSelectedCodes(fragment, "Candidate Mail"); len(got) != 1 || got[0].Code != "Mail" {
		t.Fatalf("标签解析漂移: %+v", got)
	}
	// id: 前缀
	if got := ParseSelectedCodes(fragment, "id: web-search"); len(got) != 1 || got[0].Code != "WebSearch" {
		t.Fatalf("前缀解析漂移: %+v", got)
	}
}

// TestBuildBoundaryNames 重名路径限定
func TestBuildBoundaryNames(t *testing.T) {
	entries := []selectableEntry{
		{canonicalID: "item::x", selectableCanonical: "x", label: "search"},
		{canonicalID: "node::y", selectableCanonical: "y", label: "search"},
	}
	names := buildBoundaryNames(entries)
	if names[0] == names[1] {
		t.Fatalf("重名应区分: %v", names)
	}
}

// TestSanitizeAndShorten 净化与截断
func TestSanitizeAndShorten(t *testing.T) {
	if got := sanitizeCandidateDescription("head\n\nRepresentative descendants: x", false); got != "head" {
		t.Fatalf("净化漂移: %q", got)
	}
	long := strings.Repeat("字", 200)
	got := maybeShortenFlatCompactDescription(long)
	if len([]rune(got)) > 153 {
		t.Fatalf("截断漂移: %d", len([]rune(got)))
	}
}

// TestNormalizeCodebook 码表四报错
func TestNormalizeCodebookPanics(t *testing.T) {
	assertPanic(t, func() { normalizeCodebook([]string{""}) }, "空串")
	assertPanic(t, func() { normalizeCodebook([]string{"0"}) }, "保留 0")
	assertPanic(t, func() { normalizeCodebook([]string{"A B"}) }, "空白")
	assertPanic(t, func() { normalizeCodebook([]string{"AB", "AB"}) }, "重复")
}

func assertPanic(t *testing.T, fn func(), tag string) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatalf("%s 应 panic", tag)
		}
	}()
	fn()
}

// TestFormatBranchCategory 类目路径
func TestFormatBranchCategory(t *testing.T) {
	got := formatBranchCategory([]string{"ROOT", "search-research", "web-search"})
	if !strings.Contains(got, " > ") {
		t.Fatalf("路径漂移: %q", got)
	}
	if strings.Contains(got, "ROOT") {
		t.Fatal("ROOT 应剥除")
	}
}
