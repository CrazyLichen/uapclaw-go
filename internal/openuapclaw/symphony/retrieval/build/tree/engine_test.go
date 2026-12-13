package tree

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// newFullBuilder 构造全引擎 builder（fake 端点按提示词阶段应答）。
func newFullBuilder(t *testing.T, handler http.HandlerFunc) (*TreeBuilder, func()) {
	if handler == nil {
		handler = func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"{}"}}]}`))
		}
	}
	server := httptest.NewServer(handler)
	cfg := NewTreeManagerConfig()
	b := &TreeBuilder{
		model:      "test-model",
		apiKey:     "sk-test",
		baseURL:    server.URL,
		maxWorkers: 1,
		settings:   NewTreeBuildSettings(cfg, nil),
		config:     NewDynamicTreeConfig(),
	}
	b.state = NewTreeBuildState(NewOpenAIClient("sk-test", server.URL), 1)
	b.llmRuntime = NewTreeLLMRuntime(b)
	b.presetWriter = NewTreePresetWriter(b)
	b.expansionEngine = NewTreeExpansionEngine(b)
	b.repairEngine = NewTreeRepairEngine(b)
	b.groupingEngine = NewTreeGroupingEngine(b)
	b.operations = TreeBuilderOperations{
		AssignSkillsToLeaf:         b.assignSkillsToLeaf,
		InsertSkillIntoSubtree:     b.insertSkillIntoSubtree,
		PruneEmptyChildren:         b.pruneEmptyChildren,
		RepairSmallLeafChildren:    b.repairSmallLeafChildren,
		DiscoverEquivalenceGroups:  b.DiscoverEquivalenceGroups,
		NormalizeEquivalenceGroups: b.NormalizeEquivalenceGroups,
		BuildEquivalenceGroupID:    b.BuildEquivalenceGroupID,
	}
	return b, server.Close
}

// makeJSONResponse OpenAI 兼容信封应答。
func makeJSONResponse(w http.ResponseWriter, payload map[string]any) {
	body, _ := json.Marshal(payload)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"choices": []map[string]any{{"finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": string(body)}}},
	})
}

// TestExpansionProcessNodeForceLeaf 少技能+深层级收叶
func TestExpansionProcessNodeForceLeaf(t *testing.T) {
	b, closeSrv := newFullBuilder(t, func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("强收叶不应触发 LLM")
	})
	defer closeSrv()
	node := NewTreeNode("mid", "Mid") // 非根：无配置组才走强收叶
	skills := makeSkills(2)
	groups := b.expansionEngine.ProcessNode(node, skills, b.config.MaxDepth, nil, false)
	if len(groups) != 0 {
		t.Fatalf("应收叶, got %d", len(groups))
	}
	if node.CountAllSkills() != 2 {
		t.Fatalf("叶技能数=%d", node.CountAllSkills())
	}
}

// TestExpansionProcessNodeConfiguredGroups 配置组直分
func TestExpansionProcessNodeConfiguredGroups(t *testing.T) {
	b, closeSrv := newFullBuilder(t, func(w http.ResponseWriter, r *http.Request) {
		makeJSONResponse(w, map[string]any{"assignments": map[string]any{
			"a-a0": "writing", "b-b1": "search", "a-a2": "writing", "b-b3": "search"}})
	})
	defer closeSrv()
	node := NewTreeNode("mid", "Mid") // 非根：走节点配置组
	node.ConfiguredChildren = map[string]map[string]any{
		"writing": {"name": "Writing"},
		"search":  {"name": "Search"},
	}
	skills := makeSkills(4)
	groups := b.expansionEngine.ProcessNode(node, skills, 0, nil, false)
	if len(groups) != 2 {
		t.Fatalf("子组数=%d", len(groups))
	}
	for _, g := range groups {
		if g.Node.ParentID == nil || *g.Node.ParentID != "mid" {
			t.Fatalf("父指针漂移: %s", g.Node.ID)
		}
	}
}

// TestExpansionBuildChildrenSingleton 单例跳过+标签改写
func TestExpansionBuildChildrenSingleton(t *testing.T) {
	b, closeSrv := newFullBuilder(t, func(w http.ResponseWriter, r *http.Request) {
		makeJSONResponse(w, map[string]any{"name": "Rewritten", "description": "New desc",
			"select_when": "s", "dont_select_when": "d"})
	})
	defer closeSrv()
	b.settings.EquivAllowSingletonGroups = false
	node := NewTreeNode("root", "Root")
	groups := map[string]map[string]any{
		"g1": {"name": "G1", "skill_ids": []string{"a-a0", "c-a2"}},
		"g2": {"name": "G2", "skill_ids": []string{"b-b1"}},
		"g3": {"name": "G3", "skill_ids": []string{"d-b3"}},
	}
	out := b.expansionEngine.BuildChildrenFromGroups(node, makeSkills(4), groups, 0, false)
	if len(out) != 1 {
		t.Fatalf("跳过单例后子组=%d", len(out))
	}
	if node.Name != "Rewritten" {
		t.Fatalf("标签改写未生效: %s", node.Name)
	}
}

// TestRepairPruneEmptyChildren 剪空枝叶
func TestRepairPruneEmptyChildren(t *testing.T) {
	b, closeSrv := newFullBuilder(t, nil)
	defer closeSrv()
	root := NewTreeNode("root", "Root")
	empty := NewTreeNode("empty", "Empty")
	full := NewTreeNode("full", "Full")
	full.Skills = []*Skill{skillFromData(map[string]any{"id": "s1"}, "full")}
	root.Children = []*TreeNode{empty, full}
	if removed := b.pruneEmptyChildren(root); removed != 1 {
		t.Fatalf("removed=%d", removed)
	}
	if len(root.Children) != 1 || root.Children[0].ID != "full" {
		t.Fatal("保留漂移")
	}
}

// TestRepairRebalanceNoop 少子直返/少技能直返
func TestRepairRebalanceNoop(t *testing.T) {
	b, closeSrv := newFullBuilder(t, nil)
	defer closeSrv()
	node := NewTreeNode("n", "N")
	node.Children = []*TreeNode{NewTreeNode("a", "A")}
	if got := b.repairEngine.RebalanceChildAssignments(node, false); got != 0 {
		t.Fatalf("单子应 0, got %d", got)
	}
	a := NewTreeNode("a", "A")
	a.Skills = []*Skill{skillFromData(map[string]any{"id": "s1"}, "a")}
	bb := NewTreeNode("b", "B")
	bb.Skills = []*Skill{skillFromData(map[string]any{"id": "s2"}, "b")}
	node.Children = []*TreeNode{a, bb}
	if got := b.repairEngine.RebalanceChildAssignments(node, false); got != 0 {
		t.Fatalf("低于 min_skills 应 0, got %d", got)
	}
}

// TestEquivalenceComponentsMerge 组件合并与兼容
func TestEquivalenceComponentsMerge(t *testing.T) {
	decisions := map[[2]string]map[string]any{
		{"a", "b"}: {"similar": true, "shared_capability": "Search"},
		{"b", "c"}: {"similar": true, "shared_capability": "Search"},
		{"a", "c"}: {"similar": true, "shared_capability": "Search"},
	}
	components := equivalentComponents([]string{"a", "b", "c"}, decisions)
	if len(components) != 1 || len(components[0]) != 3 {
		t.Fatalf("应全并: %v", components)
	}
	meta := componentMetadata(components[0], map[string]*TreeNode{
		"a": {ID: "a", Name: "A"}, "b": {ID: "b", Name: "B"}, "c": {ID: "c", Name: "C"},
	}, decisions)
	if meta["name"] != "Search" {
		t.Fatalf("共享能力名漂移: %v", meta["name"])
	}
	// 不兼容对
	decisions2 := map[[2]string]map[string]any{
		{"a", "b"}: {"similar": false, "shared_capability": ""},
	}
	components2 := equivalentComponents([]string{"a", "b"}, decisions2)
	if len(components2) != 2 {
		t.Fatalf("不兼容应保持分离: %v", components2)
	}
}

// TestEquivalenceBuildGroupID 占位 id 回退
func TestEquivalenceBuildGroupID(t *testing.T) {
	b, closeSrv := newFullBuilder(t, nil)
	defer closeSrv()
	if got := b.BuildEquivalenceGroupID("g1", "Web Search Tools", "fallback-x"); got == "g1" || got == "fallback-x" {
		t.Fatalf("应取组名 slug: %s", got)
	}
	if got := b.BuildEquivalenceGroupID("g1", "", "fallback-x"); got == "" {
		t.Fatal("无组名应回退 fallback slug")
	}
}

// TestEquivalenceNormalizeGroups 空组剔除/未知叶忽略/缺失回收
func TestEquivalenceNormalizeGroups(t *testing.T) {
	b, closeSrv := newFullBuilder(t, nil)
	defer closeSrv()
	leaves := []*TreeNode{{ID: "l1", Name: "L1"}, {ID: "l2", Name: "L2"}, {ID: "l3", Name: "L3"}}
	groups := map[string]any{
		"g1": map[string]any{"name": "G1", "leaf_ids": []any{"l1", "unknown"}},
		"g2": map[string]any{"name": "G2", "leaf_ids": []any{}},
	}
	normalized := b.NormalizeEquivalenceGroups(leaves, groups)
	// l1 在 g1；l2/l3 缺失 → 单例回收
	if len(normalized) != 3 {
		t.Fatalf("组数=%d", len(normalized))
	}
	covered := map[string]bool{}
	for _, g := range normalized {
		for _, leaf := range g["leaf_nodes"].([]*TreeNode) {
			covered[leaf.ID] = true
		}
	}
	if !covered["l1"] || !covered["l2"] || !covered["l3"] {
		t.Fatalf("覆盖缺失: %v", covered)
	}
}

// TestEquivalenceConnectedComponents 相似度切分
func TestEquivalenceConnectedComponents(t *testing.T) {
	leaves := []*TreeNode{
		{ID: "web-search", Name: "Web Search"},
		{ID: "web-search-pro", Name: "Web Search Pro"},
		{ID: "mail", Name: "Mail Sender"},
	}
	components := connectedLeafComponents(leaves, 0.3)
	if len(components) != 2 {
		t.Fatalf("应切两组: %d", len(components))
	}
}

// TestRuntimeSkillFromData 物化字段对齐
func TestRuntimeSkillFromData(t *testing.T) {
	skill := skillFromData(map[string]any{
		"id": "s1", "name": "S1", "description": "d", "content": "c",
		"skill_path": "/p", "select_when": "s", "github_url": "u", "stars": 3, "is_official": true,
		"author": "me",
	}, "root")
	if skill.Path != "root" || skill.Stars != 3 || !skill.IsOfficial || skill.Author != "me" {
		t.Fatalf("物化漂移: %+v", skill)
	}
	d := skillToData(skill)
	if d["id"] != "s1" || d["stars"] != 3 {
		t.Fatalf("反物化漂移: %v", d)
	}
}

// TestRuntimeAuditTree 缺失技能回收分支
func TestRuntimeAuditTree(t *testing.T) {
	b, closeSrv := newFullBuilder(t, nil)
	defer closeSrv()
	root := NewTreeNode("root", "Root")
	leaf := NewTreeNode("l", "L")
	leaf.Skills = []*Skill{skillFromData(map[string]any{"id": "s1"}, "l")}
	root.Children = []*TreeNode{leaf}
	// 输入含 s2（树上缺失）→ fallback 分支回收
	b.auditTree(root, []map[string]any{{"id": "s1"}, {"id": "s2"}})
	var found bool
	for _, child := range root.Children {
		if child.ID == "uncategorized" {
			found = true
			if child.CountAllSkills() != 1 {
				t.Fatal("回收技能数漂移")
			}
		}
	}
	if !found {
		t.Fatal("fallback 分支缺失")
	}
}

// TestRuntimeBuildTreeFullChain 全链：4 技能 → 2 配置组 → 2 叶
func TestRuntimeBuildTreeFullChain(t *testing.T) {
	routingCalls := 0
	b, closeSrv := newFullBuilder(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		prompt := req.Messages[len(req.Messages)-1].Content
		routingCalls++
		if strings.Contains(prompt, "Routing pass") {
			// 根层配置组=固定根类目；写与检索两侧各挂两技能
			makeJSONResponse(w, map[string]any{"assignments": map[string]any{
				"a-a0": "search-research", "b-b1": "writing-content",
				"c-a2": "search-research", "d-b3": "writing-content"}})
			return
		}
		makeJSONResponse(w, map[string]any{})
	})
	defer closeSrv()
	// max_skills_per_node 设小促使根层拆分
	skills := makeSkills(4)
	root := b.buildTree(skills, false)
	ids := map[string]int{}
	var walk func(n *TreeNode)
	walk = func(n *TreeNode) {
		ids[n.ID] = n.CountAllSkills()
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(root)
	// CountAllSkills 含子树合计：root=4 即全量覆盖（不与子叶重复累加）
	if ids["root"] != 4 {
		t.Fatalf("技能总量漂移: %v", ids)
	}
	if ids["search-research"] != 2 || ids["writing-content"] != 2 {
		t.Fatalf("分组计数漂移: %v", ids)
	}
	_ = routingCalls
}
