package tree

// expansion_repair.go 对齐 expansion_repair.py：TreeBuilderExpansionRepair
// mixin——展开/修复引擎的 builder 级委托与技能插入、剪枝、小叶合并。

// ──────────────────────────── 导出函数（TreeBuilder 方法） ────────────────────────────

// rootGroupDefinitions 根分组定义委托（对齐 _root_group_definitions）。
func (b *TreeBuilder) rootGroupDefinitions() map[string]map[string]any {
	return b.expansionEngine.RootGroupDefinitions()
}

// createChildNode 创建子节点委托（对齐 _create_child_node）。
func (b *TreeBuilder) createChildNode(parent *TreeNode, groupID string, groupData map[string]any, depth int) *TreeNode {
	return b.expansionEngine.CreateChildNode(parent, groupID, groupData, depth)
}

// buildChildrenFromGroups 子组构建委托（对齐 _build_children_from_groups）。
func (b *TreeBuilder) buildChildrenFromGroups(node *TreeNode, skills []map[string]any, groups map[string]map[string]any, depth int, verbose bool) []ChildGroup {
	return b.expansionEngine.BuildChildrenFromGroups(node, skills, groups, depth, verbose)
}

// reassignSkillsToChildren 改派委托（对齐 _reassign_skills_to_children）。
func (b *TreeBuilder) reassignSkillsToChildren(unassignedSkills []map[string]any, childrenToProcess []ChildGroup) (int, []map[string]any) {
	return b.expansionEngine.ReassignSkillsToChildren(unassignedSkills, childrenToProcess)
}

// assignUnassignedSkills 未指派委托（对齐 _assign_unassigned_skills）。
func (b *TreeBuilder) assignUnassignedSkills(node *TreeNode, allSkills []map[string]any, remainingSkillMap map[string]map[string]any, childrenToProcess []ChildGroup, verbose bool) {
	b.expansionEngine.assignUnassignedSkills(node, allSkills, remainingSkillMap, childrenToProcess, verbose)
}

// rewriteNodeLabelAfterSingleton 标签改写委托（对齐
// _rewrite_node_label_after_singleton）。
func (b *TreeBuilder) rewriteNodeLabelAfterSingleton(node *TreeNode, childrenToProcess []ChildGroup, verbose bool) {
	b.expansionEngine.RewriteNodeLabelAfterSingleton(node, childrenToProcess, verbose)
}

// postprocessTree 后处理委托（对齐 _postprocess_tree）。
func (b *TreeBuilder) postprocessTree(root *TreeNode, verbose bool) {
	b.repairEngine.PostprocessTree(root, verbose)
}

// postprocessNode 后处理单节点委托（对齐 _postprocess_node）。
func (b *TreeBuilder) postprocessNode(node *TreeNode, verbose bool) int {
	return b.repairEngine.PostprocessNode(node, verbose)
}

// rebalanceChildAssignments 重平衡委托（对齐 _rebalance_child_assignments）。
func (b *TreeBuilder) rebalanceChildAssignments(node *TreeNode, verbose bool) int {
	return b.repairEngine.RebalanceChildAssignments(node, verbose)
}

// collectSubtreeSkillLocations 位置收集委托（对齐
// _collect_subtree_skill_locations）。
func (b *TreeBuilder) collectSubtreeSkillLocations(node *TreeNode) []skillLocation {
	return b.repairEngine.CollectSubtreeSkillLocations(node)
}

// collectSubtreeSkillDicts dict 收集委托（对齐 _collect_subtree_skill_dicts）。
func (b *TreeBuilder) collectSubtreeSkillDicts(node *TreeNode) []map[string]any {
	return b.repairEngine.CollectSubtreeSkillDicts(node)
}

// existingChildGroups 现有子组委托（对齐 _existing_child_groups）。
func (b *TreeBuilder) existingChildGroups(children []*TreeNode) []ChildGroup {
	return b.expansionEngine.ExistingChildGroups(children)
}

// chooseChildForSkill 最适子节点选择（对齐 _choose_child_for_skill：单技能
// 重试式分类 → 未命中回退最大子树）。
func (b *TreeBuilder) chooseChildForSkill(skillData map[string]any, children []*TreeNode) *TreeNode {
	childByID := map[string]*TreeNode{}
	groups := map[string]map[string]any{}
	for _, child := range children {
		childByID[child.ID] = child
		groups[child.ID] = map[string]any{
			"name":             child.Name,
			"description":      child.Description,
			"select_when":      child.SelectWhen,
			"dont_select_when": child.DontSelectWhen,
		}
	}
	assignment := b.groupingEngine.ClassifySkillsSingle([]map[string]any{skillData}, groups, false, true)
	childID := assignment[pyStrStrip(mapGet(skillData, "id"))]
	if child, ok := childByID[childID]; ok {
		return child
	}
	largest := children[0]
	for _, child := range children[1:] {
		if child.CountAllSkills() > largest.CountAllSkills() {
			largest = child
		}
	}
	return largest
}

// insertSkillIntoSubtree 子树插入（对齐 _insert_skill_into_subtree：叶判重
// 追加；非叶递归选子）。
func (b *TreeBuilder) insertSkillIntoSubtree(node *TreeNode, skillData map[string]any) {
	skillID := pyStrStrip(mapGet(skillData, "id"))
	if skillID == "" {
		return
	}
	if node.IsLeaf() || len(node.Children) == 0 {
		for _, skill := range node.Skills {
			if skill.ID == skillID {
				return
			}
		}
		node.Skills = append(node.Skills, skillFromData(skillData, node.ID))
		return
	}
	targetChild := b.chooseChildForSkill(skillData, node.Children)
	b.insertSkillIntoSubtree(targetChild, skillData)
}

// pruneEmptyChildren 剪空子树（对齐 _prune_empty_children：递归后按
// 叶/枝分别判定剔除）。
func (b *TreeBuilder) pruneEmptyChildren(node *TreeNode) int {
	removed := 0
	keptChildren := []*TreeNode{}
	for _, child := range node.Children {
		removed += b.pruneEmptyChildren(child)
		if len(child.Children) > 0 {
			if child.CountAllSkills() <= 0 {
				removed++
				continue
			}
		} else if len(child.Skills) == 0 {
			removed++
			continue
		}
		keptChildren = append(keptChildren, child)
	}
	node.Children = keptChildren
	return removed
}

// repairSmallLeafChildren 修小叶组（对齐 _repair_small_leaf_children：单例
// 允许或子数<2 或无小叶 → 0；否则散回兄弟）。
func (b *TreeBuilder) repairSmallLeafChildren(node *TreeNode) int {
	if b.settings.EquivAllowSingletonGroups {
		return 0
	}
	if len(node.Children) < 2 {
		return 0
	}
	tinyLeafChildren := []*TreeNode{}
	for _, child := range node.Children {
		if child.IsLeaf() && len(child.Skills) > 0 && len(child.Skills) < 2 {
			tinyLeafChildren = append(tinyLeafChildren, child)
		}
	}
	if len(tinyLeafChildren) == 0 {
		return 0
	}
	remainingChildren := []*TreeNode{}
	for _, child := range node.Children {
		isTiny := false
		for _, tiny := range tinyLeafChildren {
			if tiny == child {
				isTiny = true
				break
			}
		}
		if !isTiny {
			remainingChildren = append(remainingChildren, child)
		}
	}
	if len(remainingChildren) < 2 {
		return 0
	}
	reassignedSkills := []map[string]any{}
	for _, child := range tinyLeafChildren {
		for _, skill := range child.Skills {
			reassignedSkills = append(reassignedSkills, skillToData(skill))
		}
	}
	node.Children = remainingChildren
	for _, skillData := range reassignedSkills {
		targetChild := b.chooseChildForSkill(skillData, node.Children)
		b.insertSkillIntoSubtree(targetChild, skillData)
	}
	return len(reassignedSkills)
}
