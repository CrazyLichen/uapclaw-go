package tree

import (
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared"
	"net/http"
	"strings"
	"testing"
)

// TestAdaptersDelegates 委托层冒烟（对齐 adapters.py 委托面逐个触达）
func TestAdaptersDelegates(t *testing.T) {
	b, closeSrv := newFullBuilder(t, nil)
	defer closeSrv()
	skills := makeSkills(2)
	groups := map[string]map[string]any{"g1": {"name": "G1"}}
	assignments := map[string]string{"a-a0": "g1", "b-b1": "g1"}

	if len(b.sortedSkills(skills)) != 2 {
		t.Fatal("sortedSkills")
	}
	if len(b.iterGroupItems(groups)) != 1 {
		t.Fatal("iterGroupItems")
	}
	if b.normalizePromptForFingerprint("a b") == "" {
		t.Fatal("normalizePromptForFingerprint")
	}
	if len(b.promptFingerprint("x")) != 16 {
		t.Fatal("promptFingerprint")
	}
	if b.samplingSeed(nil, 3) <= 0 {
		t.Fatal("samplingSeed")
	}
	hit := true
	b.recordCacheObservation(&hit)
	if b.state.CacheHits != 1 {
		t.Fatal("recordCacheObservation")
	}
	b.printCacheStats() // 观测开关关闭直返
	if len(b.buildGroupsFromAssignments(groups, assignments)) != 1 {
		t.Fatal("buildGroupsFromAssignments")
	}
	_ = b.classifySkills(skills, groups, false) // 默认应答 {} → 空指派
	_ = b.classifySkillsSingle(skills, groups, false, false)
	_ = b.batchedClassifySkills(skills, groups, 1, false)
	if len(b.validateAndRecover(skills, groups, map[string]string{}, false)) != 0 {
		t.Fatal("validateAndRecover 空指派直返")
	}
	if len(b.formatSkillsList(skills)) == 0 {
		t.Fatal("formatSkillsList")
	}
	node := NewTreeNode("n", "N")
	if len(b.buildChildrenFromGroups(node, skills,
		map[string]map[string]any{"g1": {"name": "G1", "skill_ids": []string{"a-a0", "b-b1"}}}, 0, false)) != 1 {
		t.Fatal("buildChildrenFromGroups")
	}
	if b.rootGroupDefinitions() == nil || len(b.rootGroupDefinitions()) == 0 {
		t.Fatal("rootGroupDefinitions")
	}
	if b.createChildNode(node, "c1", map[string]any{"name": "C1"}, 1).ID != "c1" {
		t.Fatal("createChildNode")
	}
	if n, rest := b.reassignSkillsToChildren(nil, nil); n != 0 || len(rest) != 0 {
		t.Fatal("reassignSkillsToChildren 空参直返形态")
	}
	b.assignUnassignedSkills(node, nil, map[string]map[string]any{}, nil, false)
	b.rewriteNodeLabelAfterSingleton(node, nil, false)
	b.postprocessTree(node, false)
	if b.postprocessNode(node, false) != 0 {
		t.Fatal("postprocessNode 叶=0")
	}
	if b.rebalanceChildAssignments(node, false) != 0 {
		t.Fatal("rebalanceChildAssignments")
	}
	if len(b.collectSubtreeSkillLocations(node)) != 0 {
		t.Fatal("collectSubtreeSkillLocations")
	}
	if len(b.collectSubtreeSkillDicts(node)) != 0 {
		t.Fatal("collectSubtreeSkillDicts")
	}
	if len(b.existingChildGroups(nil)) != 0 {
		t.Fatal("existingChildGroups")
	}
	_ = b.callLLMJSON("{}", 1, false)
	_ = b.callLLM("{}", false, nil)
	if b.treeToDict(node) == nil {
		t.Fatal("treeToDict")
	}
	if b.treeToOrchestratorPreset(map[string]any{}) == nil {
		t.Fatal("treeToOrchestratorPreset")
	}
	_ = b.flattenCapabilityTree(map[string]any{})
	_ = b.renameLeafNodes(nil)
	_ = b.compactLeafCidSeed("w", "D", "old")
	if b.cidTerm("web search", "Node") == "" {
		t.Fatal("cidTerm")
	}
	if !strings.Contains(b.buildRoutingPolicy([]map[string]any{{"cid": "a"}}), "If the request matches 'a'") {
		t.Fatal("buildRoutingPolicy")
	}
	_ = b.buildTreeSketch(nil)
	if b.slugTerm("Web X", "node") == "" {
		t.Fatal("slugTerm")
	}
	if b.joinCid("a", "b") != "a.b" || b.parentCid("a.b") != "a" {
		t.Fatal("joinCid/parentCid")
	}
	if b.uniqueChildCid("a", "b", map[string]bool{"a.b": true}) != "a.b-2" {
		t.Fatal("uniqueChildCid")
	}
	if len(b.extractKeywords("alpha beta")) == 0 {
		t.Fatal("extractKeywords")
	}
	if b.nodeToDict(node) == nil {
		t.Fatal("nodeToDict")
	}
	b.printTree(map[string]any{})
	b.addNodeToRichTree(shared.NewRichTree("root"), map[string]any{})
	if b.countSkillsInDict(map[string]any{}) != 0 {
		t.Fatal("countSkillsInDict")
	}
}

// TestExpansionRepairInsertSkill 子树插入与选择
func TestExpansionRepairInsertSkill(t *testing.T) {
	b, closeSrv := newFullBuilder(t, func(w http.ResponseWriter, r *http.Request) {
		makeJSONResponse(w, map[string]any{"assignments": map[string]any{"sx": "leaf-a"}})
	})
	defer closeSrv()
	leafA := NewTreeNode("leaf-a", "A")
	leafB := NewTreeNode("leaf-b", "B")
	mid := NewTreeNode("mid", "M")
	mid.Children = []*TreeNode{leafA, leafB}
	// 命中分类 → leaf-a
	b.insertSkillIntoSubtree(mid, map[string]any{"id": "sx", "name": "SX"})
	if len(leafA.Skills) != 1 {
		t.Fatalf("插入漂移: %d/%d", len(leafA.Skills), len(leafB.Skills))
	}
	// 重复 id 不重复插入
	b.insertSkillIntoSubtree(mid, map[string]any{"id": "sx", "name": "SX"})
	if len(leafA.Skills) != 1 {
		t.Fatal("判重失效")
	}
	// 回退最大子树
	b.insertSkillIntoSubtree(mid, map[string]any{"id": "unknown"})
	total := leafA.CountAllSkills() + leafB.CountAllSkills()
	if total != 2 {
		t.Fatalf("回退插入漂移: %d", total)
	}
	// 修小叶（单例允许 → 0）
	if b.repairSmallLeafChildren(mid) != 0 {
		t.Fatal("单例允许应 0")
	}
}

// TestRuntimeEnrichProfilesOff 画像关闭直通
func TestRuntimeEnrichProfilesOff(t *testing.T) {
	b, closeSrv := newFullBuilder(t, nil)
	defer closeSrv()
	skills := makeSkills(2)
	out := b.enrichSkillProfiles(skills, false)
	if len(out) != 2 {
		t.Fatalf("直通漂移: %d", len(out))
	}
}

// TestRepairPostprocessTreePasses 多遍循环与 Panel
func TestRepairPostprocessTreePasses(t *testing.T) {
	b, closeSrv := newFullBuilder(t, nil)
	defer closeSrv()
	b.settings.PostprocessMaxPasses = 3
	root := NewTreeNode("root", "R")
	leaf := NewTreeNode("l", "L")
	leaf.Skills = []*Skill{skillFromData(map[string]any{"id": "s1"}, "l")}
	root.Children = []*TreeNode{leaf}
	b.repairEngine.PostprocessTree(root, true) // 叶级子直接 0 → 一遍即停
}
