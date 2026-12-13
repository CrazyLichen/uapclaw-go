package tree

import (
	"fmt"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared"
)

// adapters.go 对齐 adapters.py：TreeBuilderAdapters mixin——builder 级委托
// 转发（分组/LLM 运行时/预设写出器）。Python 防御性 getattr 形态（引擎缺失
// 即构造）在 Go 构造期已保证非 nil，直调即可。

// ──────────────────────────── 导出函数（TreeBuilder 方法） ────────────────────────────

// sortedSkills 排序委托（对齐 _sorted_skills）。
func (b *TreeBuilder) sortedSkills(skills []map[string]any) []map[string]any {
	return b.groupingEngine.SortedSkills(skills)
}

// iterGroupItems 迭代委托（对齐 _iter_group_items）。
func (b *TreeBuilder) iterGroupItems(groups map[string]map[string]any) []GroupItem {
	return b.groupingEngine.IterGroupItems(groups)
}

// normalizePromptForFingerprint 指纹归一委托（对齐
// _normalize_prompt_for_fingerprint）。
func (b *TreeBuilder) normalizePromptForFingerprint(prompt string) string {
	return b.llmRuntime.NormalizePromptForFingerprint(prompt)
}

// promptFingerprint 指纹计算委托（对齐 _prompt_fingerprint）。
func (b *TreeBuilder) promptFingerprint(prompt string) string {
	return b.llmRuntime.PromptFingerprint(prompt)
}

// samplingSeed 抽样种子委托（对齐 _sampling_seed）。
func (b *TreeBuilder) samplingSeed(parentContext map[string]any, skillsCount int) int64 {
	return b.groupingEngine.SamplingSeed(parentContext, skillsCount)
}

// recordCacheObservation 缓存观测委托（对齐 _record_cache_observation）。
func (b *TreeBuilder) recordCacheObservation(cacheHit *bool) {
	b.llmRuntime.RecordCacheObservation(cacheHit)
}

// printCacheStats 缓存统计委托（对齐 _print_cache_stats）。
func (b *TreeBuilder) printCacheStats() {
	b.llmRuntime.PrintCacheStats()
}

// buildGroupsFromAssignments 分组构造委托（对齐 _build_groups_from_assignments）。
func (b *TreeBuilder) buildGroupsFromAssignments(groups map[string]map[string]any, assignments map[string]string) map[string]map[string]any {
	return b.groupingEngine.BuildGroupsFromAssignments(groups, assignments)
}

// classifySkills 分类委托（对齐 _classify_skills）。
func (b *TreeBuilder) classifySkills(skills []map[string]any, groups map[string]map[string]any, verbose bool) map[string]string {
	return b.groupingEngine.ClassifySkills(skills, groups, verbose)
}

// classifySkillsSingle 单批分类委托（对齐 _classify_skills_single）。
func (b *TreeBuilder) classifySkillsSingle(skills []map[string]any, groups map[string]map[string]any, verbose bool, isRetry bool) map[string]string {
	return b.groupingEngine.ClassifySkillsSingle(skills, groups, verbose, isRetry)
}

// batchedClassifySkills 分批分类委托（对齐 _batched_classify_skills）。
func (b *TreeBuilder) batchedClassifySkills(skills []map[string]any, groups map[string]map[string]any, batchSize int, verbose bool) map[string]string {
	return b.groupingEngine.BatchedClassifySkills(skills, groups, batchSize, verbose)
}

// validateAndRecover 校验恢复委托（对齐 _validate_and_recover）。
func (b *TreeBuilder) validateAndRecover(skills []map[string]any, groups map[string]map[string]any, assignments map[string]string, verbose bool) map[string]string {
	return b.groupingEngine.ValidateAndRecover(skills, groups, assignments, verbose)
}

// discoverGroups 发现委托（对齐 _discover_groups）。
func (b *TreeBuilder) discoverGroups(skills []map[string]any, parentContext map[string]any, verbose bool) map[string]map[string]any {
	return b.groupingEngine.DiscoverGroups(skills, parentContext, verbose)
}

// mergeGroupDefinitions 合并委托（对齐 _merge_group_definitions）。
func (b *TreeBuilder) mergeGroupDefinitions(allGroupDefs []map[string]map[string]any, verbose bool) map[string]map[string]any {
	return b.groupingEngine.MergeGroupDefinitions(allGroupDefs, verbose)
}

// splitSkills 拆分委托（对齐 _split_skills）。
func (b *TreeBuilder) splitSkills(skills []map[string]any, parentContext map[string]any, verbose bool) map[string]map[string]any {
	return b.groupingEngine.SplitSkills(skills, parentContext, verbose)
}

// splitSkillsSingle 单轮拆分委托（对齐 _split_skills_single）。
func (b *TreeBuilder) splitSkillsSingle(skills []map[string]any, parentContext map[string]any, verbose bool) map[string]map[string]any {
	return b.groupingEngine.SplitSkillsSingle(skills, parentContext, verbose)
}

// batchedSplitSkills 分批拆分委托（对齐 _batched_split_skills）。
func (b *TreeBuilder) batchedSplitSkills(skills []map[string]any, parentContext map[string]any, batchSize int, verbose bool) map[string]map[string]any {
	return b.groupingEngine.BatchedSplitSkills(skills, parentContext, batchSize, verbose)
}

// callLLM LLM 调用委托（对齐 _call_llm）。
func (b *TreeBuilder) callLLM(prompt string, isRetry bool, retryLeft *int) string {
	return b.llmRuntime.CallLLM(prompt, isRetry, retryLeft)
}

// callLLMJSON JSON 调用委托（对齐 _call_llm_json）。
func (b *TreeBuilder) callLLMJSON(prompt string, maxRetries int, isRetry bool) map[string]any {
	return b.llmRuntime.CallLLMJSON(prompt, maxRetries, isRetry)
}

// formatSkillsList 清单渲染委托（对齐 _format_skills_list）。
func (b *TreeBuilder) formatSkillsList(skills []map[string]any) string {
	return b.groupingEngine.FormatSkillsList(skills)
}

// treeToDict 树转 dict 委托（对齐 _tree_to_dict）。
func (b *TreeBuilder) treeToDict(tree *TreeNode) map[string]any {
	converted := b.presetWriter.TreeToDict(tree)
	out := map[string]any{}
	for k, v := range converted {
		out[k] = v
	}
	return out
}

// treeToOrchestratorPreset 预设转换委托（对齐 _tree_to_orchestrator_preset）。
func (b *TreeBuilder) treeToOrchestratorPreset(treeDict map[string]any) map[string]any {
	return b.presetWriter.TreeToOrchestratorPreset(treeDict)
}

// flattenCapabilityTree 扁平化委托（对齐 _flatten_capability_tree）。
func (b *TreeBuilder) flattenCapabilityTree(tree map[string]any) []map[string]any {
	return b.presetWriter.FlattenCapabilityTree(tree)
}

// renameLeafNodes 叶重命名委托（对齐 _rename_leaf_nodes）。
func (b *TreeBuilder) renameLeafNodes(nodes []map[string]any) []map[string]any {
	return b.presetWriter.RenameLeafNodes(nodes)
}

// compactLeafCidSeed cid 种子委托（对齐 _compact_leaf_cid_seed）。
func (b *TreeBuilder) compactLeafCidSeed(workerID, displayName, oldTerm string) string {
	return compactLeafCidSeed(workerID, displayName, oldTerm)
}

// cidTerm 驼峰化委托（对齐 _cid_term）。
func (b *TreeBuilder) cidTerm(value, fallback string) string {
	return cidTerm(value, fallback)
}

// buildRoutingPolicy 路由策略文案（对齐 _build_routing_policy：根级条目按
// cid 排序追加分支行，文案逐字）。
func (b *TreeBuilder) buildRoutingPolicy(nodes []map[string]any) string {
	type cidItem struct {
		cid  string
		item map[string]any
	}
	var rootEntries []cidItem
	for _, item := range nodes {
		cid := pyStr(mapDefault(item, "cid", ""))
		if !strings.Contains(cid, ".") {
			rootEntries = append(rootEntries, cidItem{cid: cid, item: item})
		}
	}
	sort.SliceStable(rootEntries, func(i, j int) bool { return rootEntries[i].cid < rootEntries[j].cid })
	lines := []string{
		"Route by descending the node tree one level at a time.",
		"Treat a user request as potentially multi-step unless the latest observation already " +
			"fully satisfies every explicit requirement.",
		"Prefer leaves whose descriptions best match the next unmet sub-problem in the user request.",
		"After a worker returns, check whether unmet requirements still remain; " +
			"if they do, continue routing instead of finishing early.",
		"Do not jump to User.Final after a single worker call when the user asked " +
			"for multiple actions, dependencies, or deliverables.",
		"Use worker observations as intermediate state: " +
			"one skill may gather facts or create prerequisites for a later skill.",
		"When multiple branches overlap, use the child descriptions as the local decision surface.",
		"Choose User.Final only when the latest observation set is sufficient to answer " +
			"the whole user request, not just one subtask.",
	}
	for _, entry := range rootEntries {
		lines = append(lines, fmt.Sprintf("If the request matches '%s', continue under that branch.", entry.cid))
	}
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		out = append(out, fmt.Sprintf("- %s", line))
	}
	return pyJoin("\n", out)
}

// buildTreeSketch 树速览委托（对齐 _build_tree_sketch）。
func (b *TreeBuilder) buildTreeSketch(nodes []map[string]any) string {
	return b.presetWriter.BuildTreeSketch(nodes)
}

// slugTerm slug 委托（对齐 _slug_term）。
func (b *TreeBuilder) slugTerm(value, fallback string) string {
	return presetSlugTerm(value, fallback)
}

// joinCid cid 拼接（对齐 _join_cid）。
func (b *TreeBuilder) joinCid(parent, child string) string {
	return joinCid(parent, child)
}

// parentCid 父 cid（对齐 _parent_cid）。
func (b *TreeBuilder) parentCid(cid string) string {
	return parentCidOf(cid)
}

// uniqueChildCid 唯一 cid 委托（对齐 _unique_child_cid）。
func (b *TreeBuilder) uniqueChildCid(parentCid, segment string, used map[string]bool) string {
	return b.presetWriter.uniqueChildCid(parentCid, segment, used)
}

// extractKeywords 关键词委托（对齐 _extract_keywords）。
func (b *TreeBuilder) extractKeywords(values ...string) []string {
	return b.presetWriter.extractKeywords(values...)
}

// nodeToDict 节点 dict 委托（对齐 _node_to_dict）。
func (b *TreeBuilder) nodeToDict(node *TreeNode) map[string]any {
	payload := b.presetWriter.nodeToDict(node)
	out := map[string]any{}
	for k, v := range payload {
		out[k] = v
	}
	return out
}

// printTree 树打印委托（对齐 _print_tree）。
func (b *TreeBuilder) printTree(treeDict map[string]any) {
	b.presetWriter.PrintTree(treeDict)
}

// addNodeToRichTree rich 树追加委托（对齐 _add_node_to_rich_tree）。
func (b *TreeBuilder) addNodeToRichTree(parent *shared.RichTree, nodeDict map[string]any) {
	b.presetWriter.addNodeToRichTree(parent, nodeDict)
}

// countSkillsInDict 技能计数委托（对齐 _count_skills_in_dict）。
func (b *TreeBuilder) countSkillsInDict(nodeDict map[string]any) int {
	return CountSkillsInDict(nodeDict)
}
