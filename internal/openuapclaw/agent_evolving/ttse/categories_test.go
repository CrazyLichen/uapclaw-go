package ttse

import (
	"strings"
	"testing"
)

func TestDefaultCategories_闭集形状(t *testing.T) {
	if len(DefaultCategories) != 11 {
		t.Fatalf("DefaultCategories len = %d, want 11", len(DefaultCategories))
	}
	ids := CategoryIDs(nil)
	if len(ids) != 11 || ids[len(ids)-1] != OtherCategory {
		t.Fatalf("CategoryIDs 末位应为 other: %v", ids)
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			t.Errorf("重复类目 id: %s", id)
		}
		seen[id] = true
	}
	if ids[0] != "external-service-automation" || ids[2] != "data-analytics-and-visualization" {
		t.Errorf("类目顺序漂移: %v", ids)
	}
}

func TestCategoryByID_缺Other自动补与去重(t *testing.T) {
	byID := CategoryByID([]Category{
		{ID: "a", Name: "A"},
		{ID: "a", Name: "A2"},
		{ID: "", Name: "bad"},
	})
	if byID["a"].Name != "A2" {
		t.Errorf("同名后项覆盖前项: %+v", byID["a"])
	}
	if _, ok := byID[OtherCategory]; !ok {
		t.Errorf("缺 other 应自动补")
	}
	if _, ok := byID[""]; ok {
		t.Errorf("空 id 不应进入映射")
	}
}

func TestNormalizeCategory(t *testing.T) {
	if got := NormalizeCategory(" software-engineering-devops "); got != "software-engineering-devops" {
		t.Errorf("合法类目应保留: %q", got)
	}
	if got := NormalizeCategory("bogus"); got != OtherCategory {
		t.Errorf("未知类目应归 other: %q", got)
	}
	if got := NormalizeCategory(nil); got != OtherCategory {
		t.Errorf("nil 应归 other: %q", got)
	}
	if got := NormalizeCategory("custom", "custom", "x"); got != "custom" {
		t.Errorf("自定义 valid 白名单未生效: %q", got)
	}
	if got := NormalizeCategory("other", "custom"); got != OtherCategory {
		t.Errorf("other 应始终合法: %q", got)
	}
}

func TestFormatCategoriesForPrompt(t *testing.T) {
	text := FormatCategoriesForPrompt(nil)
	first := strings.Split(text, "\n")[0]
	if first != "- external-service-automation: External service automation and integrations" {
		t.Errorf("首行不符: %q", first)
	}
	if !strings.Contains(text, "  Description: ") || !strings.Contains(text, "  Select when: ") || !strings.Contains(text, "  Don't select when: ") {
		t.Errorf("字段行缺失: %s", text)
	}
	if !strings.Contains(text, "- other: Other") {
		t.Errorf("缺少 other 行")
	}
	// 空字符串字段不渲染。
	text2 := FormatCategoriesForPrompt([]Category{{ID: "only", Name: "Only"}})
	if !strings.Contains(text2, "- only: Only\n- other: Other") {
		t.Errorf("自定义类目渲染不符: %s", text2)
	}
}
