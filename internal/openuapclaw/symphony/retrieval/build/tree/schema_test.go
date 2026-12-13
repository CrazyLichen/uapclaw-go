package tree

import (
	"reflect"
	"strings"
	"testing"
)

// TestSkillStatus成员全量 枚举成员与取值对齐 Python SkillStatus
func TestSkillStatus成员全量(t *testing.T) {
	if SkillStatusActive != "active" || SkillStatusDormant != "dormant" || SkillStatusPinned != "pinned" {
		t.Fatal("SkillStatus 取值漂移")
	}
	if DefaultSkillStatus() != SkillStatusActive {
		t.Fatal("default 应为 ACTIVE")
	}
}

// TestSlugTerm_slug化 常规词与中文 fallback 哈希路径
func TestSlugTerm_slug化(t *testing.T) {
	if got := slugTerm("Office Docs!!", ""); got != "office-docs" {
		t.Fatalf("got %q", got)
	}
	if got := slugTerm("办公文档", ""); got == "办公文档" || len(got) < len("category-") {
		t.Fatalf("中文应走 fallback 哈希路径, got %q", got)
	}
	if got := slugTerm("123", ""); got != "n-123" {
		t.Fatalf("数字开头应加 n- 前缀, got %q", got)
	}
	if got := slugTerm("", ""); got != "category" {
		t.Fatalf("空串应取 fallback, got %q", got)
	}
}

// TestNormalizeRootCategories_字符串条目 字符串→自动描述；重复 id 拒绝
func TestNormalizeRootCategories_字符串条目(t *testing.T) {
	out, err := NormalizeRootCategories([]any{"Alpha", "beta"})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if out["alpha"]["name"] != "Alpha" {
		t.Fatalf("missing alpha: %v", out)
	}
	if out["beta"]["description"] != "Skills related to beta." {
		t.Fatalf("auto description 漂移: %v", out["beta"])
	}
	_, err = NormalizeRootCategories([]any{"Alpha", "Alpha"})
	if err == nil || !strings.Contains(err.Error(), "Duplicate") {
		t.Fatalf("重复 id 应拒绝, err=%v", err)
	}
}

// TestNormalizeRootCategories_空与非列表 nil/空列表返回 nil；非列表报错
func TestNormalizeRootCategories_空与非列表(t *testing.T) {
	if out, err := NormalizeRootCategories(nil); out != nil || err != nil {
		t.Fatalf("nil 应返回 nil,nil: %v %v", out, err)
	}
	if out, err := NormalizeRootCategories([]any{}); out != nil || err != nil {
		t.Fatalf("空列表应返回 nil,nil: %v %v", out, err)
	}
	if _, err := NormalizeRootCategories("x"); err == nil {
		t.Fatal("非列表应报错")
	}
}

// TestNormalizeRootCategories_嵌套children dict children 与 select_when 透传
func TestNormalizeRootCategories_嵌套children(t *testing.T) {
	in := []any{map[string]any{
		"name":        "父",
		"select_when": "s1",
		"children": map[string]any{
			"child-1": map[string]any{"name": "子", "dont_select_when": "d1"},
		},
	}}
	out, err := NormalizeRootCategories(in)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("应恰好一条目: %v", out)
	}
	var parent map[string]any
	for _, v := range out {
		parent = v
	}
	if parent["select_when"] != "s1" {
		t.Fatalf("parent payload 漂移: %v", parent)
	}
	children, _ := parent["children"].(map[string]map[string]any)
	if len(children) != 1 {
		t.Fatalf("children 递归漂移: %v", parent["children"])
	}
	for _, child := range children {
		if child["dont_select_when"] != "d1" {
			t.Fatalf("child payload 漂移: %v", child)
		}
	}
}

// TestDynamicTreeConfig派生值 乘子派生与 Python int 截断一致
func TestDynamicTreeConfig派生值(t *testing.T) {
	c := NewDynamicTreeConfig() // branching_factor=8
	anchor := float64(c.BranchingFactor)
	if c.MaxSkillsPerNode() != int(8*1.5) {
		t.Fatalf("max_skills_per_node=%d", c.MaxSkillsPerNode())
	}
	if c.ExpandThreshold() != int(anchor*0.7) {
		t.Fatalf("expand_threshold=%d", c.ExpandThreshold())
	}
	if c.EarlyStopSkillCount() != int(anchor*1.7) {
		t.Fatalf("early_stop=%d", c.EarlyStopSkillCount())
	}
	if c.LazySplitThreshold() != int(float64(int(anchor*1.5))*1.3) {
		t.Fatalf("lazy_split=%d", c.LazySplitThreshold())
	}
	if c.ClassificationBatchSize() != 48 || c.StructureSampleSize() != 96 {
		t.Fatalf("batch/sample 漂移: %d %d", c.ClassificationBatchSize(), c.StructureSampleSize())
	}
}

// TestTreeNode遍历方法 count/collect/leaf/pending_split 语义
func TestTreeNode遍历方法(t *testing.T) {
	leafA := NewTreeNode("a", "A")
	leafA.Skills = []*Skill{NewSkill("s1", "S1"), NewSkill("s2", "S2")}
	leafB := NewTreeNode("b", "B")
	leafB.Skills = []*Skill{NewSkill("s3", "S3")}
	mid := NewTreeNode("m", "M")
	mid.Children = []*TreeNode{leafA, leafB}
	root := NewTreeNode("root", "R")
	root.Children = []*TreeNode{mid}

	if root.CountAllSkills() != 3 {
		t.Fatalf("count=%d", root.CountAllSkills())
	}
	if len(root.GetLeafNodes()) != 2 {
		t.Fatalf("leaf nodes=%d", len(root.GetLeafNodes()))
	}
	if len(root.CollectAllSkills()) != 3 {
		t.Fatalf("collect=%d", len(root.CollectAllSkills()))
	}
	leafB.PendingSplit = true
	if len(root.GetPendingSplitNodes()) != 1 {
		t.Fatal("pending split 未命中")
	}
	root.ClearPendingSplits()
	if len(root.GetPendingSplitNodes()) != 0 {
		t.Fatal("清除失败")
	}
	if !leafA.IsLeaf() || mid.IsLeaf() || root.IsLeaf() {
		t.Fatal("IsLeaf 语义漂移")
	}
	if root.GetPath() != "root" {
		t.Fatal("GetPath 应恒为 id")
	}
}

// TestTreeNodeToDict 空串省略与 children/skills 条件落键
func TestTreeNodeToDict(t *testing.T) {
	n := NewTreeNode("n", "N")
	payload := n.ToDict()
	if _, ok := payload["select_when"]; ok {
		t.Fatal("空 select_when 不应落键")
	}
	n.SelectWhen = "s"
	n.Children = []*TreeNode{NewTreeNode("c", "C")}
	n.Skills = []*Skill{NewSkill("s", "S")}
	payload = n.ToDict()
	if _, ok := payload["select_when"]; !ok {
		t.Fatal("非空 select_when 应落键")
	}
	if _, ok := payload["children"]; !ok {
		t.Fatal("children 应落键")
	}
	if _, ok := payload["skills"]; !ok {
		t.Fatal("skills 应落键")
	}
}

// TestFromRecursiveTree往返 to_dict → from_recursive_tree 结构一致
func TestFromRecursiveTree往返(t *testing.T) {
	leaf := NewTreeNode("leaf", "L")
	leaf.Skills = []*Skill{func() *Skill {
		s := NewSkill("sid", "SN")
		s.Description = "d"
		return s
	}()}
	root := NewTreeNode("root", "R")
	root.Children = []*TreeNode{leaf}
	restored := FromRecursiveTree(root.ToDict(), 0, nil)
	if restored.ID != "root" || len(restored.Children) != 1 {
		t.Fatalf("root 还原漂移: %v", restored.ToDict())
	}
	child := restored.Children[0]
	if child.ID != "leaf" || len(child.Skills) != 1 || child.Skills[0].ID != "sid" || child.Skills[0].Path != "leaf" {
		t.Fatalf("leaf/skill 还原漂移: %v", child.ToDict())
	}
	if child.ParentID == nil || *child.ParentID != "root" {
		t.Fatal("parent_id 未回填")
	}
}

// TestFromCapabilityTree domains/types/skills 三层结构
func TestFromCapabilityTree(t *testing.T) {
	treeDict := map[string]any{
		"domains": map[string]any{
			"dom1": map[string]any{
				"name": "域",
				"types": map[string]any{
					"typ1": map[string]any{
						"skills": []any{map[string]any{"id": "sk1", "name": "技能"}},
					},
				},
			},
		},
	}
	root := FromCapabilityTree(treeDict)
	if root.ID != "root" || len(root.Children) != 1 {
		t.Fatal("root 漂移")
	}
	dom := root.Children[0]
	if dom.ID != "dom1" || dom.Depth != 1 || len(dom.Children) != 1 {
		t.Fatal("domain 漂移")
	}
	typ := dom.Children[0]
	if typ.ID != "typ1" || typ.Depth != 2 || len(typ.Skills) != 1 || typ.Skills[0].Path != "dom1/typ1" {
		t.Fatal("type/skill 漂移")
	}
}

// TestSkillToDict include_content 开关
func TestSkillToDict(t *testing.T) {
	s := NewSkill("id", "n")
	s.Content = "body"
	if _, ok := s.ToDict(false)["content"]; ok {
		t.Fatal("include_content=false 不应带 content")
	}
	if s.ToDict(true)["content"] != "body" {
		t.Fatal("include_content=true 应带 content")
	}
}

// TestSearchModels拷贝语义 构造期拷贝，外部修改不回流
func TestSearchModels拷贝语义(t *testing.T) {
	opts := []string{"x"}
	step := NewSearchStep(1, "n", opts, nil, false)
	opts[0] = "y"
	if step.Options[0] != "x" {
		t.Fatal("options 应拷贝")
	}
	skills := []map[string]any{{"k": "v"}}
	res := NewMultiLevelSearchResult("q", skills, []*SearchStep{step})
	skills[0]["k"] = "changed"
	// Python list() 浅拷贝：切片结构拷贝但内层 dict 共享，变更穿透（对齐语义）
	if res.SelectedSkills[0]["k"] != "changed" {
		t.Fatal("浅拷贝语义：内层 dict 变更应穿透")
	}
	if len(res.Steps) != 1 || res.Steps[0] != step {
		t.Fatal("steps 应保留")
	}
	// nil steps → Python list(None or []) = []
	if r2 := NewMultiLevelSearchResult("q", nil, nil); r2.Steps != nil && len(r2.Steps) != 0 {
		t.Fatal("nil steps 应为空序列")
	}
}

// TestLoadTreeRootCategories_未找到 空路径与缺文件报错
func TestLoadTreeRootCategories_未找到(t *testing.T) {
	if _, err := LoadTreeRootCategories(""); err == nil {
		t.Fatal("空路径应报错")
	}
	if _, err := LoadTreeRootCategories("/nonexistent/x.yaml"); err == nil {
		t.Fatal("缺文件应报错")
	}
}

// TestResolveTreeRootCategories 分派语义
func TestResolveTreeRootCategories(t *testing.T) {
	if out, err := ResolveTreeRootCategories(nil); out != nil || err != nil {
		t.Fatalf("nil 应返回 nil,nil: %v %v", out, err)
	}
	if out, err := ResolveTreeRootCategories([]any{}); out != nil || err != nil {
		t.Fatalf("空应返回 nil,nil: %v %v", out, err)
	}
	if out, err := ResolveTreeRootCategories([]any{"a"}); err != nil || len(out) != 1 {
		t.Fatalf("list 应直返: %v %v", out, err)
	}
}

// TestFixedRootCategories表 快照断言键序与子节点数
func TestFixedRootCategories表(t *testing.T) {
	wantOrder := []string{
		"office-docs", "writing-content", "search-research", "media-creative",
		"life-services", "product-dev", "finance-business", "system-tools",
	}
	if !reflect.DeepEqual(fixedRootCategoryOrder, wantOrder) {
		t.Fatalf("根类目键序漂移: %v", fixedRootCategoryOrder)
	}
	if len(fixedRootCategories) != 8 {
		t.Fatalf("根类目数=%d", len(fixedRootCategories))
	}
	for _, key := range wantOrder {
		children, _ := fixedRootCategories[key]["children"].(map[string]any)
		if len(children) != 4 {
			t.Fatalf("%s children 数=%d 应为 4", key, len(children))
		}
	}
}

func wantSubstring(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}
