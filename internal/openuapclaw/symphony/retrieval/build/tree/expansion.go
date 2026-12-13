package tree

// expansion.go 对齐 expansion.py：TreeExpansionEngine——节点拆分、子节点
// 创建与未指派技能回收。

import (
	"fmt"
	"sort"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// expansionConsole 展开引擎控制台（对齐模块级 console）。
var expansionConsole = shared.RichConsole{}

// ──────────────────────────── 结构体 ────────────────────────────

// TreeExpansionEngine 展开引擎（对齐 TreeExpansionEngine；D-L1 组合形态）。
type TreeExpansionEngine struct {
	// builder 所属构建器（对齐 self._builder）
	builder *TreeBuilder
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewTreeExpansionEngine 构造（对齐 __init__）。
func NewTreeExpansionEngine(builder *TreeBuilder) *TreeExpansionEngine {
	return &TreeExpansionEngine{builder: builder}
}

// ProcessNode 处理单节点（对齐 process_node：配置组直分/动态拆分/失败收叶）。
func (e *TreeExpansionEngine) ProcessNode(node *TreeNode, skills []map[string]any, depth int, parentContext map[string]any, verbose bool) []ChildGroup {
	builder := e.builder
	e.updateProgress(node.ID, len(skills), depth)

	configuredGroups := e.configuredGroupsForNode(node)
	if configuredGroups == nil && e.shouldForceLeaf(depth, len(skills)) {
		e.emitLeaf(node, skills, verbose)
		return nil
	}

	var grouped map[string]map[string]any
	if configuredGroups != nil {
		grouped = e.classifyConfiguredGroups(skills, configuredGroups, node.Name, verbose)
	} else {
		grouped = builder.groupingEngine.SplitSkills(skills, parentContext, verbose)
	}

	if len(grouped) == 0 {
		emitGroupingFailure(node, len(skills), depth >= builder.config.MaxDepth)
		e.emitLeaf(node, skills, verbose)
		return nil
	}
	return e.BuildChildrenFromGroups(node, skills, grouped, depth, verbose)
}

// RootGroupDefinitions 根分组定义（对齐 root_group_definitions：config
// 覆盖或 FIXED_ROOT_CATEGORIES）。
func (e *TreeExpansionEngine) RootGroupDefinitions() map[string]map[string]any {
	categories := e.builder.config.RootCategories
	if categories == nil {
		categories = FixedRootCategories()
	}
	rootGroups := map[string]map[string]any{}
	for _, categoryID := range pySortedKeys(categories) {
		payload := categories[categoryID]
		entry := map[string]any{
			"name":             mapDefault(payload, "name", categoryID),
			"description":      mapDefault(payload, "description", ""),
			"select_when":      mapDefault(payload, "select_when", ""),
			"dont_select_when": mapDefault(payload, "dont_select_when", ""),
		}
		children := payload["children"]
		if children != nil {
			entry["children"] = children
		}
		rootGroups[categoryID] = entry
	}
	return rootGroups
}

// CreateChildNode 创建子节点（对齐 create_child_node：追加进 parent.Children）。
func (e *TreeExpansionEngine) CreateChildNode(parent *TreeNode, groupID string, groupData map[string]any, depth int) *TreeNode {
	childNode := &TreeNode{
		ID:             groupID,
		Name:           pyStr(mapDefault(groupData, "name", groupID)),
		Description:    pyStr(mapDefault(groupData, "description", "")),
		SelectWhen:     pyStr(mapDefault(groupData, "select_when", "")),
		DontSelectWhen: pyStr(mapDefault(groupData, "dont_select_when", "")),
		Depth:          depth,
	}
	parentID := parent.ID
	childNode.ParentID = &parentID
	parent.Children = append(parent.Children, childNode)
	return childNode
}

// BuildChildrenFromGroups 依分组构建子节点（对齐 build_children_from_groups）。
func (e *TreeExpansionEngine) BuildChildrenFromGroups(node *TreeNode, skills []map[string]any, groups map[string]map[string]any, depth int, verbose bool) []ChildGroup {
	builder := e.builder
	skillMap := map[string]map[string]any{}
	for _, s := range skills {
		skillMap[pyStr(mapGet(s, "id"))] = s
	}
	childrenToProcess := []ChildGroup{}
	singletonTriggered := false

	for _, item := range e.builder.groupingEngine.IterGroupItems(groups) {
		groupID, groupData := item.ID, item.Payload
		rawIDs, _ := groupData["skill_ids"].([]string)
		childSkillIDs := rawIDs
		childSkills := []map[string]any{}
		for _, sid := range childSkillIDs {
			if s, ok := skillMap[sid]; ok {
				childSkills = append(childSkills, s)
			}
		}
		if len(childSkills) == 0 {
			continue
		}
		if len(childSkills) < 2 && !builder.settings.EquivAllowSingletonGroups {
			if len(childSkills) == 1 {
				singletonTriggered = true
			}
			if verbose {
				var skipped []string
				for _, s := range childSkills {
					skipped = append(skipped, pyStr(mapGet(s, "id")))
				}
				expansionConsole.Print(fmt.Sprintf(
					"[dim]  Skipping singleton group '%s' (%v), will reassign into existing groups[/dim]",
					groupID, skipped))
			}
			continue
		}

		childNode := e.CreateChildNode(node, groupID, groupData, depth+1)
		configuredChildren := groupData["children"]
		if configuredChildren != nil {
			childNode.ConfiguredChildren = coerceConfiguredChildren(configuredChildren)
		}
		for _, sid := range childSkillIDs {
			delete(skillMap, sid)
		}
		childrenToProcess = append(childrenToProcess, ChildGroup{
			Node:               childNode,
			Skills:             childSkills,
			ConfiguredChildren: childNode.ConfiguredChildren,
		})
	}

	if len(skillMap) > 0 {
		if len(childrenToProcess) > 0 {
			e.assignUnassignedSkills(node, skills, skillMap, childrenToProcess, verbose)
		} else {
			builder.operations.AssignSkillsToLeaf(node, skills)
			return nil
		}
	}

	if singletonTriggered && len(childrenToProcess) > 0 {
		e.RewriteNodeLabelAfterSingleton(node, childrenToProcess, verbose)
	}
	return childrenToProcess
}

// ReassignSkillsToChildren 未指派技能改派子组（对齐
// reassign_skills_to_children：单批重试式指派）。
func (e *TreeExpansionEngine) ReassignSkillsToChildren(unassignedSkills []map[string]any, childrenToProcess []ChildGroup) (int, []map[string]any) {
	builder := e.builder
	if len(unassignedSkills) == 0 || len(childrenToProcess) == 0 {
		return 0, unassignedSkills
	}
	groups := map[string]map[string]any{}
	for _, childGroup := range childrenToProcess {
		groups[childGroup.Node.ID] = map[string]any{
			"name":             childGroup.Node.Name,
			"description":      childGroup.Node.Description,
			"select_when":      childGroup.Node.SelectWhen,
			"dont_select_when": childGroup.Node.DontSelectWhen,
		}
	}
	assignments := builder.groupingEngine.ClassifySkillsSingle(
		builder.groupingEngine.SortedSkills(unassignedSkills), groups, false, true)
	if len(assignments) == 0 {
		return 0, unassignedSkills
	}
	childIdx := map[string]int{}
	for idx, childGroup := range childrenToProcess {
		childIdx[childGroup.Node.ID] = idx
	}
	reassignedCount := 0
	remainingUnassigned := []map[string]any{}
	for _, skill := range unassignedSkills {
		groupID := assignments[pyStr(mapGet(skill, "id"))]
		idx, ok := childIdx[groupID]
		if !ok {
			remainingUnassigned = append(remainingUnassigned, skill)
			continue
		}
		childrenToProcess[idx].Skills = append(childrenToProcess[idx].Skills, skill)
		reassignedCount++
	}
	return reassignedCount, remainingUnassigned
}

// ExistingChildGroups 现有子组收集（对齐 existing_child_groups）。
func (e *TreeExpansionEngine) ExistingChildGroups(children []*TreeNode) []ChildGroup {
	builder := e.builder
	out := []ChildGroup{}
	for _, child := range children {
		if child.CountAllSkills() > 0 {
			out = append(out, ChildGroup{
				Node:   child,
				Skills: builder.repairEngine.CollectSubtreeSkillDicts(child),
			})
		}
	}
	return out
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// updateProgress 进度更新（对齐 _update_progress：rich 降级桩 no-op 分支）。
func (e *TreeExpansionEngine) updateProgress(nodeID string, skillCount int, depth int) {
	// Python 分支经 rich Progress 降级桩为 no-op，语义等价
}

// shouldForceLeaf 强制收叶判定（对齐 _should_force_leaf）。
func (e *TreeExpansionEngine) shouldForceLeaf(depth int, skillCount int) bool {
	builder := e.builder
	return skillCount <= builder.config.MaxSkillsPerNode() || depth >= builder.config.MaxDepth
}

// emitLeaf 收叶回调（对齐 _emit_leaf）。
func (e *TreeExpansionEngine) emitLeaf(node *TreeNode, skills []map[string]any, verbose bool) {
	e.builder.operations.AssignSkillsToLeaf(node, skills)
	if verbose {
		expansionConsole.Print(fmt.Sprintf("[dim]  Finalized leaf '%s' with %d skills[/dim]", node.ID, len(skills)))
	}
}

// classifyRoot 根分类（对齐 _classify_root）。
func (e *TreeExpansionEngine) classifyRoot(skills []map[string]any, verbose bool) map[string]map[string]any {
	return e.classifyConfiguredGroups(skills, e.RootGroupDefinitions(), "Root", verbose)
}

// classifyConfiguredGroups 配置组分类（对齐 _classify_configured_groups）。
func (e *TreeExpansionEngine) classifyConfiguredGroups(skills []map[string]any, groups map[string]map[string]any, nodeName string, verbose bool) map[string]map[string]any {
	builder := e.builder
	if verbose {
		expansionConsole.Print(fmt.Sprintf(
			"[cyan]Routing %d skills into configured categories for %s[/cyan]", len(skills), nodeName))
	}
	initial := builder.groupingEngine.ClassifySkills(skills, groups, verbose)
	repaired := builder.groupingEngine.ValidateAndRecover(skills, groups, initial, verbose)
	return builder.groupingEngine.BuildGroupsFromAssignments(groups, repaired)
}

// configuredGroupsForNode 节点配置组（对齐 _configured_groups_for_node：
// root 恒取根定义；其余取动态 _configured_children）。
func (e *TreeExpansionEngine) configuredGroupsForNode(node *TreeNode) map[string]map[string]any {
	if node.ID == "root" {
		return e.RootGroupDefinitions()
	}
	return node.ConfiguredChildren
}

// emitGroupingFailure 分组失败告警（对齐 _emit_grouping_failure：Panel 文案
// 按深度分支逐字）。
func emitGroupingFailure(node *TreeNode, skillCount int, depthReached bool) {
	var body string
	if depthReached {
		// title: [bold red]Max Depth Reached[/bold red]
		body = fmt.Sprintf(
			"[bold red]Reached max depth at '%s' with %d skills still attached.[/bold red]\n"+
				"The subtree will stay collapsed into one leaf.", node.ID, skillCount)
	} else {
		// title: [bold red]Grouping Failed[/bold red]
		body = fmt.Sprintf(
			"[bold red]Could not derive stable child groups for '%s' (%d skills).[/bold red]\n"+
				"The subtree will stay collapsed into one fallback leaf.", node.ID, skillCount)
	}
	expansionConsole.Print(shared.NewRichPanel(body))
}

// assignUnassignedSkills 未指派处置（对齐 assign_unassigned_skills：改派/
// 超额比例告警/最大子组倾倒）。
func (e *TreeExpansionEngine) assignUnassignedSkills(node *TreeNode, allSkills []map[string]any, remainingSkillMap map[string]map[string]any, childrenToProcess []ChildGroup, verbose bool) {
	unassigned := make([]map[string]any, 0, len(remainingSkillMap))
	for _, v := range remainingSkillMap {
		unassigned = append(unassigned, v)
	}
	reassignedCount, unassigned := e.ReassignSkillsToChildren(unassigned, childrenToProcess)
	if len(unassigned) > 0 {
		largestIdx := 0
		for i := range childrenToProcess {
			if len(childrenToProcess[i].Skills) > len(childrenToProcess[largestIdx].Skills) {
				largestIdx = i
			}
		}
		largestChild := childrenToProcess[largestIdx]
		unassignedRatio := 0.0
		if len(allSkills) > 0 {
			unassignedRatio = float64(len(unassigned)) / float64(len(allSkills))
		}
		if unassignedRatio > 0.1 {
			expansionConsole.Print(shared.NewRichPanel(fmt.Sprintf(
				"[bold red]%d/%d skills (%.0f%%) unassigned at node '%s'[/bold red]\nDumping into '%s'.",
				len(unassigned), len(allSkills), unassignedRatio*100, node.ID, largestChild.Node.ID)))
		} else if verbose {
			expansionConsole.Print(fmt.Sprintf("[yellow]  %d unassigned skills -> %s[/yellow]",
				len(unassigned), largestChild.Node.ID))
		}
		largestChild.Skills = append(largestChild.Skills, unassigned...)
	} else if verbose && reassignedCount > 0 {
		expansionConsole.Print(fmt.Sprintf("[dim]  Reassigned %d skipped skills under '%s'[/dim]",
			reassignedCount, node.ID))
	}
}

// RewriteNodeLabelAfterSingleton 单例后标签改写（对齐
// rewrite_node_label_after_singleton）。
func (e *TreeExpansionEngine) RewriteNodeLabelAfterSingleton(node *TreeNode, childrenToProcess []ChildGroup, verbose bool) {
	builder := e.builder
	if len(childrenToProcess) == 0 {
		return
	}
	rankedChildren := append([]ChildGroup(nil), childrenToProcess...)
	sort.SliceStable(rankedChildren, func(i, j int) bool {
		if len(rankedChildren[i].Skills) != len(rankedChildren[j].Skills) {
			return len(rankedChildren[i].Skills) > len(rankedChildren[j].Skills)
		}
		return rankedChildren[i].Node.ID < rankedChildren[j].Node.ID
	})
	summaryLines := []string{}
	for _, childGroup := range rankedChildren {
		summaryLines = append(summaryLines, childSummaryLine(childGroup))
	}
	prompt := pyFormat(NodeLabelRewritePrompt, map[string]string{
		"node_id":          node.ID,
		"node_name":        node.Name,
		"node_description": pyOr(node.Description, "(no description)"),
		"children_summary": pyJoin("\n", summaryLines),
	})
	result := builder.llmRuntime.CallLLMJSON(prompt, defaultLLMJSONRetries, false)
	newName := pyStrStrip(mapDefaultNil(result, "name"))
	newDescription := pyStrStrip(mapDefaultNil(result, "description"))
	newSelectWhen := pyStrStrip(mapDefaultNil(result, "select_when"))
	newDontSelectWhen := pyStrStrip(mapDefaultNil(result, "dont_select_when"))
	if newName == "" || newDescription == "" {
		if verbose {
			expansionConsole.Print(fmt.Sprintf("[yellow]  Failed to rewrite label for '%s', keeping original[/yellow]", node.ID))
		}
		return
	}
	node.Name = newName
	node.Description = newDescription
	node.SelectWhen = newSelectWhen
	node.DontSelectWhen = newDontSelectWhen
	if verbose {
		expansionConsole.Print(fmt.Sprintf("[dim]  Rewrote node label for '%s' after singleton reassignment[/dim]", node.ID))
	}
}

// childSummaryLine 子组摘要行（对齐 _child_summary_line）。
func childSummaryLine(childGroup ChildGroup) string {
	child := childGroup.Node
	sampleIDs := []string{}
	limit := len(childGroup.Skills)
	if limit > 5 {
		limit = 5
	}
	for _, skill := range childGroup.Skills[:limit] {
		sampleIDs = append(sampleIDs, pyStr(mapGet(skill, "id")))
	}
	sampleStr := pyJoin(", ", sampleIDs)
	if sampleStr == "" {
		sampleStr = "(none)"
	}
	description := pyOr(child.Description, "(no description)")
	var rules []string
	if child.SelectWhen != "" {
		rules = append(rules, fmt.Sprintf("select_when: %s", child.SelectWhen))
	}
	if child.DontSelectWhen != "" {
		rules = append(rules, fmt.Sprintf("dont_select_when: %s", child.DontSelectWhen))
	}
	rulesStr := ""
	if len(rules) > 0 {
		rulesStr = fmt.Sprintf("  %s\n", pyJoin("; ", rules))
	}
	return fmt.Sprintf("- %s (%d skills)\n  label: %s\n  summary: %s\n%s  sample_ids: %s",
		child.ID, len(childGroup.Skills), child.Name, description, rulesStr, sampleStr)
}

// coerceConfiguredChildren 配置子节点归一（yaml 载荷 map[string]any →
// map[string]map[string]any，逐项断言）。
func coerceConfiguredChildren(v any) map[string]map[string]any {
	raw, ok := v.(map[string]any)
	if !ok || len(raw) == 0 {
		return nil
	}
	out := make(map[string]map[string]any, len(raw))
	for k, entry := range raw {
		m, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		out[k] = m
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// pyOr or 默认语义：s 为空取 def。
func pyOr(s, def string) string {
	if s != "" {
		return s
	}
	return def
}

// pySortedKeys map 键序。
func pySortedKeys(m map[string]map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
