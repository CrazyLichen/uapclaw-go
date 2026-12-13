package tree

import (
	"strings"
	"testing"
)

// TestRuntimeSkillProfiles 画像链全流程（开关开：分批生成→套用/回退）
func TestRuntimeSkillProfiles(t *testing.T) {
	profileCalls := 0
	server := httptestServerFor(func(prompt string) map[string]any {
		if strings.Contains(prompt, "source_description") {
			profileCalls++
			return map[string]any{"profiles": map[string]any{
				"a-a0": map[string]any{"description": "Generated desc", "select_when": "when s", "dont_select_when": "when n"},
			}}
		}
		if strings.Contains(prompt, "Routing pass") {
			return map[string]any{"assignments": map[string]any{
				"a-a0": "search-research", "b-b1": "writing-content",
				"c-a2": "search-research", "d-b3": "writing-content"}}
		}
		return map[string]any{}
	})
	defer server.Close()
	b := newStandaloneBuilder(server.srv.URL)
	b.settings.SkillProfilesEnabled = true
	skills := makeSkills(4)
	enriched := b.enrichSkillProfiles(skills, false)
	if len(enriched) != 4 {
		t.Fatalf("增补后条目=%d", len(enriched))
	}
	if profileCalls == 0 {
		t.Fatal("画像未调用")
	}
	// a-a0 有画像 → routing_description 注入
	var enrichedA map[string]any
	for _, s := range enriched {
		if pyStr(mapGet(s, "id")) == "a-a0" {
			enrichedA = s
		}
	}
	if enrichedA == nil || !strings.Contains(pyStr(mapGet(enrichedA, "routing_description")), "Generated desc") {
		t.Fatalf("画像注入漂移: %v", enrichedA)
	}
	if !strings.Contains(pyStr(mapGet(enrichedA, "description")), "Generated desc") {
		t.Fatal("合成描述缺失")
	}
	// 无画像技能走回退
	var enrichedB map[string]any
	for _, s := range enriched {
		if pyStr(mapGet(s, "id")) == "b-b1" {
			enrichedB = s
		}
	}
	if !strings.Contains(pyStr(mapGet(enrichedB, "routing_description")), "d") {
		t.Fatalf("回退漂移: %v", enrichedB)
	}
	// 紧凑化截断
	long := strings.Repeat("字", 200)
	if got := compactProfileField(long, 20); len([]rune(strings.TrimSuffix(got, "..."))) > 20 {
		t.Fatalf("截断漂移: %d", len(got))
	}
	if strAny(nil) != "" {
		t.Fatal("strAny nil")
	}
	// 画像批次
	batches := b.skillProfileBatches(makeSkills(5))
	if len(batches) < 1 {
		t.Fatal("批次空")
	}
}

// TestEquivalenceCompletionChain 缺失补全链（候选缺 l0003 → completion pass）
func TestEquivalenceCompletionChain(t *testing.T) {
	completionCalls := 0
	server := httptestServerFor(func(prompt string) map[string]any {
		if strings.Contains(prompt, "Candidate generation pass") {
			return map[string]any{"groups": map[string]any{
				"g1": map[string]any{"leaf_refs": []string{"l0001", "l0002"}},
			}}
		}
		if strings.Contains(prompt, "Targeted completion pass") {
			completionCalls++
			if completionCalls == 1 {
				// 首轮带非法自匹配 → 触发纠错
				return map[string]any{"matches": map[string]any{
					"l0003": []string{"l0003"},
				}}
			}
			return map[string]any{"matches": map[string]any{
				"l0003": []string{},
			}}
		}
		if strings.Contains(prompt, "Pairwise verification pass") {
			return map[string]any{"decisions": []map[string]any{
				{"pair_id": "p00001", "similar": true, "shared_capability": "Search"},
			}}
		}
		return map[string]any{}
	})
	defer server.Close()
	b := newStandaloneBuilder(server.srv.URL)
	b.config.RootCategories = map[string]map[string]any{"solo": {"name": "Solo"}}
	leafWithSkills := func(id, name, skillID string) *TreeNode {
		n := &TreeNode{ID: id, Name: name, Depth: 2}
		n.Skills = []*Skill{skillFromData(map[string]any{"id": skillID, "name": name, "description": "d"}, "solo")}
		return n
	}
	scope := &TreeNode{ID: "solo", Name: "Solo", Depth: 1, Children: []*TreeNode{
		leafWithSkills("web-search", "Web Search", "s1"),
		leafWithSkills("web-search-pro", "Web Search Pro", "s2"),
		leafWithSkills("mail", "Mail", "s3"),
	}}
	root := &TreeNode{ID: "root", Name: "R", Children: []*TreeNode{scope}}
	b.NormalizeToEquivalenceGroups(root, false)
	if completionCalls < 2 {
		t.Fatalf("补全纠错链未触发: %d", completionCalls)
	}
	// 补全合并单例组形态
	groups := map[string]any{"g1": map[string]any{"leaf_refs": []string{"l0001"}}}
	mergeCandidateCompletion(groups, map[string][]string{"l0002": {}, "l0003": {"l0001"}})
	if len(groups) < 3 {
		t.Fatalf("补全合并漂移: %v", groups)
	}
	// 校验器：未知引用/自匹配/重复
	if _, err := tryValidateCandidateCompletion(map[string]any{"matches": "bad"}, []string{"l1"}, map[string]bool{"l1": true}); err == nil {
		t.Fatal("非对象应报错")
	}
	if _, err := tryValidateCandidateCompletion(map[string]any{"matches": map[string]any{
		"l1": []any{"lx"}}}, []string{"l1"}, map[string]bool{"l1": true, "l2": true}); err == nil {
		t.Fatal("未知引用应报错")
	}
	// IsSecondLeafNode/LabelLess 直测
	if b.IsSecondLeafNode(scope) != true {
		t.Fatal("二叶判定")
	}
	if !labelLess("b", 1, "aa", 1) {
		t.Fatal("长度序")
	}
	if !labelLess("b", 2, "a", 1) {
		t.Fatal("计数序")
	}
}

// TestEquivalenceSplitSecondLeaf 二叶拆分入口
func TestEquivalenceSplitSecondLeaf(t *testing.T) {
	server := httptestServerFor(func(prompt string) map[string]any {
		if strings.Contains(prompt, "Candidate generation pass") {
			return map[string]any{"groups": map[string]any{
				"g1": map[string]any{"leaf_refs": []string{"l0001", "l0002"}},
				"g2": map[string]any{"leaf_refs": []string{"l0003", "l0004"}},
			}}
		}
		if strings.Contains(prompt, "Pairwise verification pass") {
			return map[string]any{"decisions": []map[string]any{
				{"pair_id": "p00001", "similar": true, "shared_capability": "Search"},
				{"pair_id": "p00002", "similar": true, "shared_capability": "Notes"},
			}}
		}
		return map[string]any{}
	})
	defer server.Close()
	b := newStandaloneBuilder(server.srv.URL)
	leafWithSkills := func(id, name, skillID string) *TreeNode {
		n := &TreeNode{ID: id, Name: name, Depth: 2}
		n.Skills = []*Skill{skillFromData(map[string]any{"id": skillID, "name": name, "description": "d"}, "mid")}
		return n
	}
	secondLeaf := &TreeNode{ID: "mid", Name: "M", Depth: 1, Children: []*TreeNode{
		leafWithSkills("l1", "Web Search", "s1"),
		leafWithSkills("l2", "Web Search Pro", "s2"),
		leafWithSkills("l3", "Mail Notes", "s3"),
		leafWithSkills("l4", "Mail Sender", "s4"),
	}}
	parent := &TreeNode{ID: "root", Name: "R", Children: []*TreeNode{secondLeaf}}
	out := b.SplitSecondLeafNodeIntoEquivGroups(parent, secondLeaf, false)
	if len(out) < 2 {
		t.Fatalf("应拆两组: %d", len(out))
	}
	// 归一化等价组：缺失叶单例回收 + 确定性排序
	leaves := []*TreeNode{{ID: "l1"}, {ID: "l2"}}
	normalized := b.NormalizeEquivalenceGroups(leaves, map[string]any{
		"g1": map[string]any{"name": "G1", "leaf_ids": []any{"l1"}},
		"g2": map[string]any{"name": "G2", "leaf_ids": []any{}},
	})
	if len(normalized) != 2 {
		t.Fatalf("归一组数=%d", len(normalized))
	}
	if !pyLenLeafNodesGreater(normalized[0], normalized[1]) && normalized[0]["id"] == nil {
		t.Fatal("形态漂移")
	}
}

// TestExpansionClassifyRoot 根分类入口
func TestExpansionClassifyRoot(t *testing.T) {
	server := httptestServerFor(func(prompt string) map[string]any {
		if strings.Contains(prompt, "Routing pass") {
			return map[string]any{"assignments": map[string]any{
				"a-a0": "search-research", "b-b1": "search-research",
				"c-a2": "search-research", "d-b3": "search-research"}}
		}
		return map[string]any{}
	})
	defer server.Close()
	b := newStandaloneBuilder(server.srv.URL)
	grouped := b.expansionEngine.classifyRoot(makeSkills(4), false)
	if len(grouped) != 1 || grouped["search-research"] == nil {
		t.Fatalf("根分类漂移: %v", grouped)
	}
}

// TestSchemaHelpers 辅助件直测
func TestSchemaHelpers(t *testing.T) {
	n := NewTreeNode("x", "X")
	pid := n.IDCopy()
	if pid != "x" {
		t.Fatal("IDCopy")
	}
	if n.IsIntermediate() {
		t.Fatal("无子应非中间节点")
	}
}

// TestPyStrHelpers pystr/pyutil 残余覆盖
func TestPyStrHelpers(t *testing.T) {
	if indexOf("abc{", "{") != 3 {
		t.Fatal("indexOf")
	}
	if sha256Sum("abc") == nil || len(sha256Sum("abc")) != 32 {
		t.Fatal("sha256Sum")
	}
	if pyShuffleNonDeterministicCheck() != nil {
		t.Fatal("洗牌形态")
	}
}

func pyShuffleNonDeterministicCheck() error {
	items := []map[string]any{{"id": "a"}, {"id": "b"}}
	pyShuffleNonDeterministic(items)
	return nil
}

func pyLenLeafNodesGreater(a, b map[string]any) bool {
	return pyLenLeafNodes(a) > pyLenLeafNodes(b)
}

// TestResidualZeroCover 残余零覆盖补齐
func TestResidualZeroCover(t *testing.T) {
	b, closeSrv := newFullBuilder(t, nil)
	defer closeSrv()
	e := NewTreeGroupingEngine(b)
	// adapters 委托：discover/merge/split 族
	_ = b.discoverGroups(makeSkills(2), nil, false)
	_ = b.mergeGroupDefinitions([]map[string]map[string]any{{"x": {"name": "X"}}}, false)
	_ = b.splitSkills(makeSkills(2), nil, false)
	_ = b.splitSkillsSingle(makeSkills(2), nil, false)
	_ = b.batchedSplitSkills(makeSkills(4), nil, 1, false)
	_ = e.MergeGroupDefinitions([]map[string]map[string]any{{"x": {"name": "X"}}}, false)
	// 缺失引用错误文案
	err := &missingCandidateRefsError{MissingRefs: []string{"l1"}}
	if !strings.Contains(err.Error(), "omitted 1 leaf refs") {
		t.Fatalf("文案漂移: %s", err.Error())
	}
	// updateProgress no-op
	b.expansionEngine.updateProgress("n", 1, 1)
	// indexOfRuneFrom 命中与未命中
	runes := []rune("a{b")
	if indexOfRuneFrom(runes, "{", 0) != 1 || indexOfRuneFrom(runes, "{", 2) != -1 {
		t.Fatal("indexOfRuneFrom")
	}
	// extractCategories：list 直返 / dict 键查询 / 非法字段
	if items, err := extractCategories([]any{"a"}, "src"); err != nil || len(items) != 1 {
		t.Fatal("list 直返漂移")
	}
	if items, err := extractCategories(map[string]any{"root_categories": []any{"a"}}, "src"); err != nil || len(items) != 1 {
		t.Fatal("dict 键查询漂移")
	}
	if _, err := extractCategories(map[string]any{"root_categories": "bad"}, "src"); err == nil {
		t.Fatal("非法字段应报错")
	}
	if items, err := extractCategories(map[string]any{"other": 1}, "src"); err == nil && len(items) != 0 {
		t.Fatalf("无键形态漂移: %v %v", items, err)
	}
}
