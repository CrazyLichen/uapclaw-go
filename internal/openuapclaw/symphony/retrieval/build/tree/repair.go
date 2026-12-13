package tree

// repair.go 对齐 repair.py：TreeRepairEngine——建树后修复遍与等价重分组。

import (
	"fmt"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// repairConsole 修复引擎控制台（对齐模块级 console）。
var repairConsole = shared.RichConsole{}

// ──────────────────────────── 结构体 ────────────────────────────

// TreeRepairEngine 修复引擎（对齐 TreeRepairEngine；D-L1 组合形态）。
type TreeRepairEngine struct {
	// builder 所属构建器（对齐 self._builder）
	builder *TreeBuilder
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewTreeRepairEngine 构造（对齐 __init__）。
func NewTreeRepairEngine(builder *TreeBuilder) *TreeRepairEngine {
	return &TreeRepairEngine{builder: builder}
}

// PostprocessTree 后处理全树（对齐 postprocess_tree：多遍修复，一遍零移动
// 即停，总计 Panel 告警）。
func (e *TreeRepairEngine) PostprocessTree(root *TreeNode, verbose bool) {
	totalReassignments := 0
	for repairPass := 1; repairPass <= e.builder.settings.PostprocessMaxPasses; repairPass++ {
		moved := e.PostprocessNode(root, verbose)
		totalReassignments += moved
		if verbose {
			repairConsole.Print(fmt.Sprintf("[dim]  Post-process pass %d: reassigned %d skills[/dim]", repairPass, moved))
		}
		if moved <= 0 {
			break
		}
	}
	if totalReassignments > 0 {
		repairConsole.Print(shared.NewRichPanel(fmt.Sprintf(
			"[bold green]Post-process repaired %d misplaced skill assignments.[/bold green]",
			totalReassignments)))
	}
}

// PostprocessNode 后处理单节点（对齐 postprocess_node：先子后本）。
func (e *TreeRepairEngine) PostprocessNode(node *TreeNode, verbose bool) int {
	if node.IsLeaf() {
		return 0
	}
	moved := 0
	for _, child := range append([]*TreeNode(nil), node.Children...) {
		moved += e.PostprocessNode(child, verbose)
	}
	moved += e.RebalanceChildAssignments(node, verbose)
	return moved
}

// RebalanceChildAssignments 子组重平衡（对齐 rebalance_child_assignments：
// 全叶重分类 → 移动 → 剪空 → 修小叶 → 单例标签改写）。
func (e *TreeRepairEngine) RebalanceChildAssignments(node *TreeNode, verbose bool) int {
	builder := e.builder
	if len(node.Children) < 2 {
		return 0
	}
	groups := map[string]map[string]any{}
	for _, child := range node.Children {
		groups[child.ID] = map[string]any{
			"name":             child.Name,
			"description":      child.Description,
			"select_when":      child.SelectWhen,
			"dont_select_when": child.DontSelectWhen,
		}
	}
	if len(groups) < 2 {
		return 0
	}

	skillEntries := []map[string]any{}
	skillDataByID := map[string]map[string]any{}
	sourceLeafBySkillID := map[string]*TreeNode{}
	sourceChildBySkillID := map[string]string{}

	for _, child := range node.Children {
		for _, loc := range e.CollectSubtreeSkillLocations(child) {
			skillID := pyStrStrip(mapGet(loc.dict, "id"))
			if skillID == "" {
				continue
			}
			skillEntries = append(skillEntries, loc.dict)
			skillDataByID[skillID] = loc.dict
			sourceLeafBySkillID[skillID] = loc.leaf
			sourceChildBySkillID[skillID] = child.ID
		}
	}

	if len(skillEntries) < builder.settings.PostprocessMinSkills {
		return 0
	}

	assignments := builder.groupingEngine.ClassifySkills(skillEntries, groups, false)
	assignments = builder.groupingEngine.ValidateAndRecover(skillEntries, groups, assignments, false)

	childByID := map[string]*TreeNode{}
	for _, child := range node.Children {
		childByID[child.ID] = child
	}
	type skillMove struct {
		skillID string
		target  string
	}
	moves := []skillMove{}
	// Python dict 迭代序 → 确定性键序（插入序由收集顺序承载，此处按
	// skillEntries 原序遍历保序）
	for _, entry := range skillEntries {
		skillID := pyStrStrip(mapGet(entry, "id"))
		currentChildID := sourceChildBySkillID[skillID]
		targetChildID := assignments[skillID]
		if targetChildID == "" || targetChildID == currentChildID {
			continue
		}
		if _, ok := childByID[targetChildID]; !ok {
			continue
		}
		moves = append(moves, skillMove{skillID: skillID, target: targetChildID})
	}

	if len(moves) == 0 {
		return 0
	}

	for _, mv := range moves {
		sourceLeaf := sourceLeafBySkillID[mv.skillID]
		skillData := skillDataByID[mv.skillID]
		targetChild := childByID[mv.target]
		if sourceLeaf == nil || skillData == nil || targetChild == nil {
			continue
		}
		kept := sourceLeaf.Skills[:0]
		for _, skill := range sourceLeaf.Skills {
			if skill.ID != mv.skillID {
				kept = append(kept, skill)
			}
		}
		sourceLeaf.Skills = kept
		builder.operations.InsertSkillIntoSubtree(targetChild, skillData)
	}

	removedEmpty := builder.operations.PruneEmptyChildren(node)
	reassignedTiny := builder.operations.RepairSmallLeafChildren(node)
	if removedEmpty > 0 || reassignedTiny > 0 {
		builder.operations.PruneEmptyChildren(node)
		if len(node.Children) >= 2 {
			builder.expansionEngine.RewriteNodeLabelAfterSingleton(
				node, builder.expansionEngine.ExistingChildGroups(node.Children), verbose)
		}
	}

	totalMoved := len(moves) + reassignedTiny
	if verbose && totalMoved > 0 {
		repairConsole.Print(fmt.Sprintf(
			"[dim]  Post-process repaired '%s': moved=%d, tiny_group_reassigned=%d, removed_empty=%d[/dim]",
			node.ID, len(moves), reassignedTiny, removedEmpty))
	}
	return totalMoved
}

// skillLocation 叶节点与技能 dict 位置对（对齐 tuple[TreeNode, dict]）。
type skillLocation struct {
	leaf *TreeNode
	dict map[string]any
}

// CollectSubtreeSkillLocations 子树技能位置收集（对齐
// collect_subtree_skill_locations）。
func (e *TreeRepairEngine) CollectSubtreeSkillLocations(node *TreeNode) []skillLocation {
	if node.IsLeaf() {
		out := make([]skillLocation, 0, len(node.Skills))
		for _, skill := range node.Skills {
			out = append(out, skillLocation{leaf: node, dict: skill.ToDict(true)})
		}
		return out
	}
	var results []skillLocation
	for _, child := range node.Children {
		results = append(results, e.CollectSubtreeSkillLocations(child)...)
	}
	return results
}

// CollectSubtreeSkillDicts 子树技能 dict 收集（对齐 collect_subtree_skill_dicts）。
func (e *TreeRepairEngine) CollectSubtreeSkillDicts(node *TreeNode) []map[string]any {
	locations := e.CollectSubtreeSkillLocations(node)
	out := make([]map[string]any, 0, len(locations))
	for _, loc := range locations {
		out = append(out, loc.dict)
	}
	return out
}

// NormalizeToEquivalenceGroups 等价重分组入口（对齐
// normalize_to_equivalence_groups：配置终径优先，否则二叶节点拆分）。
func (e *TreeRepairEngine) NormalizeToEquivalenceGroups(root *TreeNode, verbose bool) {
	configuredTerminalPaths := e.configuredTerminalPaths(root.ID)
	if len(configuredTerminalPaths) > 0 {
		e.normalizeConfiguredScopes(root, []string{root.ID}, configuredTerminalPaths, verbose)
		return
	}
	if root.IsLeaf() {
		return
	}
	updatedChildren := []*TreeNode{}
	splitCount := 0
	for _, child := range append([]*TreeNode(nil), root.Children...) {
		e.NormalizeToEquivalenceGroups(child, verbose)
		if root.ID != "root" && IsSecondLeafNode(child) {
			replacementNodes := e.SplitSecondLeafNodeIntoEquivGroups(root, child, verbose)
			updatedChildren = append(updatedChildren, replacementNodes...)
			if len(replacementNodes) > 1 || replacementNodes[0].ID != child.ID {
				splitCount++
			}
		} else {
			updatedChildren = append(updatedChildren, child)
		}
	}
	root.Children = updatedChildren
	if verbose && splitCount > 0 {
		repairConsole.Print(fmt.Sprintf(
			"[dim]  Equivalence regrouping updated %d second-leaf nodes under '%s'[/dim]", splitCount, root.ID))
	}
}

// IsSecondLeafNode 二叶节点判定（对齐 is_second_leaf_node：有子且全叶）。
func IsSecondLeafNode(node *TreeNode) bool {
	if len(node.Children) == 0 {
		return false
	}
	for _, child := range node.Children {
		if !child.IsLeaf() {
			return false
		}
	}
	return true
}

// SplitSecondLeafNodeIntoEquivGroups 二叶节点拆等价组（对齐
// split_second_leaf_node_into_equiv_groups）。
func (e *TreeRepairEngine) SplitSecondLeafNodeIntoEquivGroups(parentNode *TreeNode, secondLeafNode *TreeNode, verbose bool) []*TreeNode {
	builder := e.builder
	leafChildren := append([]*TreeNode(nil), secondLeafNode.Children...)
	if len(leafChildren) <= 1 {
		return []*TreeNode{secondLeafNode}
	}
	groups := builder.operations.DiscoverEquivalenceGroups(secondLeafNode, leafChildren, map[string]any{"verbose": verbose})
	if len(groups) == 0 {
		return []*TreeNode{secondLeafNode}
	}
	normalizedGroups := builder.operations.NormalizeEquivalenceGroups(leafChildren, groups)
	if len(normalizedGroups) <= 1 {
		onlyGroup := normalizedGroups[0]
		secondLeafNode.Name = pyStr(mapDefault(onlyGroup, "name", secondLeafNode.Name))
		secondLeafNode.Description = pyStr(mapDefault(onlyGroup, "description", secondLeafNode.Description))
		secondLeafNode.SelectWhen = pyStr(mapDefault(onlyGroup, "select_when", secondLeafNode.SelectWhen))
		secondLeafNode.DontSelectWhen = pyStr(mapDefault(onlyGroup, "dont_select_when", secondLeafNode.DontSelectWhen))
		return []*TreeNode{secondLeafNode}
	}

	usedIDs := map[string]bool{}
	for _, child := range parentNode.Children {
		usedIDs[child.ID] = true
	}
	replacementNodes := []*TreeNode{}
	for idx, group := range normalizedGroups {
		baseID := builder.operations.BuildEquivalenceGroupID(
			pyStrStrip(mapDefaultNil(group, "id")),
			pyStrStrip(mapDefaultNil(group, "name")),
			fmt.Sprintf("%s-equiv-%d", secondLeafNode.ID, idx+1))
		groupID := baseID
		suffix := 2
		for usedIDs[groupID] {
			groupID = fmt.Sprintf("%s-%d", baseID, suffix)
			suffix++
		}
		usedIDs[groupID] = true
		newNode := &TreeNode{
			ID:             groupID,
			Name:           pyStr(mapDefault(group, "name", groupID)),
			Description:    pyStr(mapDefault(group, "description", secondLeafNode.Description)),
			SelectWhen:     pyStr(mapDefault(group, "select_when", "")),
			DontSelectWhen: pyStr(mapDefault(group, "dont_select_when", "")),
			Depth:          secondLeafNode.Depth,
		}
		if secondLeafNode.ParentID != nil {
			pid := *secondLeafNode.ParentID
			newNode.ParentID = &pid
		}
		leafNodes, _ := group["leaf_nodes"].([]*TreeNode)
		for _, leaf := range leafNodes {
			leaf.ParentID = &newNode.ID
			leaf.Depth = newNode.Depth + 1
			newNode.Children = append(newNode.Children, leaf)
		}
		replacementNodes = append(replacementNodes, newNode)
	}
	if verbose {
		repairConsole.Print(fmt.Sprintf(
			"[dim]  Split '%s' into %d equivalence groups[/dim]", secondLeafNode.ID, len(replacementNodes)))
	}
	return replacementNodes
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// configuredTerminalPaths 配置终径集合（对齐 _configured_terminal_paths）。
func (e *TreeRepairEngine) configuredTerminalPaths(rootID string) map[string]bool {
	categories := e.builder.config.RootCategories
	if categories == nil {
		categories = FixedRootCategories()
	}
	terminalPaths := map[string]bool{}
	var visit func(entries map[string]map[string]any, parentPath string)
	visit = func(entries map[string]map[string]any, parentPath string) {
		for _, categoryID := range pySortedKeys(entries) {
			path := parentPath + "|" + categoryID
			payload := entries[categoryID]
			children := payload["children"]
			if childMap := coerceConfiguredChildren(children); childMap != nil {
				visit(childMap, path)
			} else {
				terminalPaths[path] = true
			}
		}
	}
	visit(categories, rootID)
	return terminalPaths
}

// normalizeConfiguredScopes 配置终径作用域归一（对齐 _normalize_configured_scopes）。
func (e *TreeRepairEngine) normalizeConfiguredScopes(node *TreeNode, path []string, terminalPaths map[string]bool, verbose bool) {
	joined := strings.Join(path, "|")
	if terminalPaths[joined] {
		e.normalizeConfiguredScope(node, verbose)
		return
	}
	for _, child := range node.Children {
		e.normalizeConfiguredScopes(child, append(append([]string(nil), path...), child.ID), terminalPaths, verbose)
	}
}

// normalizeConfiguredScope 单作用域归一（对齐 _normalize_configured_scope：
// 技能叶化 → 等价组发现 → 覆盖校验 → 替换节点）。
func (e *TreeRepairEngine) normalizeConfiguredScope(scope *TreeNode, verbose bool) {
	builder := e.builder
	skills := scope.CollectAllSkills()
	sort.SliceStable(skills, func(i, j int) bool { return skills[i].ID < skills[j].ID })
	if len(skills) == 0 {
		return
	}
	skillLeaves := make([]*TreeNode, 0, len(skills))
	for _, skill := range skills {
		leaf := &TreeNode{
			ID:             skill.ID,
			Name:           skill.Name,
			Description:    pyOr(skill.Description, skill.SourceDescription),
			SelectWhen:     skill.SelectWhen,
			DontSelectWhen: skill.DontSelectWhen,
			Depth:          scope.Depth + 1,
		}
		leaf.Skills = []*Skill{skill}
		leaf.ParentID = &scope.ID
		skillLeaves = append(skillLeaves, leaf)
	}
	var normalizedGroups []map[string]any
	if len(skillLeaves) == 1 {
		onlyLeaf := skillLeaves[0]
		normalizedGroups = []map[string]any{{
			"id":               onlyLeaf.ID,
			"name":             onlyLeaf.Name,
			"description":      onlyLeaf.Description,
			"select_when":      onlyLeaf.SelectWhen,
			"dont_select_when": onlyLeaf.DontSelectWhen,
			"leaf_nodes":       []*TreeNode{onlyLeaf},
		}}
	} else {
		groups := builder.operations.DiscoverEquivalenceGroups(scope, skillLeaves, map[string]any{"verbose": verbose})
		if len(groups) == 0 {
			return
		}
		normalizedGroups = builder.operations.NormalizeEquivalenceGroups(skillLeaves, groups)
		if len(normalizedGroups) == 0 {
			return
		}
	}

	expectedIDs := map[string]bool{}
	for _, skill := range skills {
		expectedIDs[skill.ID] = true
	}
	actualIDs := map[string]bool{}
	for _, group := range normalizedGroups {
		leafNodes, _ := group["leaf_nodes"].([]*TreeNode)
		for _, leaf := range leafNodes {
			for _, skill := range leaf.Skills {
				actualIDs[skill.ID] = true
			}
		}
	}
	if !pySetEqual(actualIDs, expectedIDs) {
		return
	}

	replacementNodes := []*TreeNode{}
	usedIDs := map[string]bool{}
	scopeID := scope.ID
	for index, group := range normalizedGroups {
		baseID := builder.operations.BuildEquivalenceGroupID(
			pyStrStrip(mapDefaultNil(group, "id")),
			pyStrStrip(mapDefaultNil(group, "name")),
			fmt.Sprintf("%s-equiv-%d", scope.ID, index+1))
		groupID := baseID
		suffix := 2
		for usedIDs[groupID] {
			groupID = fmt.Sprintf("%s-%d", baseID, suffix)
			suffix++
		}
		usedIDs[groupID] = true
		groupSkills := []*Skill{}
		leafNodes, _ := group["leaf_nodes"].([]*TreeNode)
		for _, leaf := range leafNodes {
			for _, skill := range leaf.Skills {
				skill.Path = groupID
				groupSkills = append(groupSkills, skill)
			}
		}
		replacementNodes = append(replacementNodes, &TreeNode{
			ID:             groupID,
			Name:           pyStr(mapDefault(group, "name", groupID)),
			Description:    pyStr(mapDefault(group, "description", scope.Description)),
			SelectWhen:     pyStr(mapDefault(group, "select_when", "")),
			DontSelectWhen: pyStr(mapDefault(group, "dont_select_when", "")),
			Skills:         groupSkills,
			Depth:          scope.Depth + 1,
			ParentID:       &scopeID,
		})
	}
	scope.Skills = nil
	sort.SliceStable(replacementNodes, func(i, j int) bool { return replacementNodes[i].ID < replacementNodes[j].ID })
	scope.Children = replacementNodes
	if verbose {
		repairConsole.Print(fmt.Sprintf(
			"[dim]  Equivalence regrouping created %d groups under '%s'[/dim]", len(replacementNodes), scope.ID))
	}
}

// pySetEqual 集合相等。
func pySetEqual(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}
