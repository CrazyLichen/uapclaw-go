package metis

import "regexp"

// ──────────────────────────── 全局变量 ────────────────────────────

// callRe 函数调用名扫描正则。
// Python: dependencies.py:19 _CALL_RE = re.compile(r"\b([A-Za-z_][A-Za-z0-9_]*)\s*\(")
var callRe = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)\s*\(`)

// ──────────────────────────── 导出函数 ────────────────────────────

// ScanToolDependencies 返回实现体内调用的已知工具名（排序去重）。
// Python: dependencies.py:22 scan_tool_dependencies
func ScanToolDependencies(implementation string, knownToolNames []string, selfName string) []string {
	known := make(map[string]struct{}, len(knownToolNames))
	for _, name := range knownToolNames {
		if name != selfName {
			known[name] = struct{}{}
		}
	}
	if len(known) == 0 {
		return []string{}
	}
	found := map[string]struct{}{}
	for _, match := range callRe.FindAllStringSubmatch(implementation, -1) {
		if len(match) < 2 {
			continue
		}
		if _, ok := known[match[1]]; ok {
			found[match[1]] = struct{}{}
		}
	}
	result := make([]string, 0, len(found))
	for name := range found {
		result = append(result, name)
	}
	sortStrings(result)
	return result
}

// PopulateDependencies 就地刷新所有工具的依赖边，返回依赖总数。
// Python: dependencies.py:38 populate_dependencies
func PopulateDependencies(tools []*CodeTool) int {
	allNames := make([]string, 0, len(tools))
	for _, tool := range tools {
		allNames = append(allNames, tool.FunctionName)
	}
	total := 0
	for _, tool := range tools {
		tool.Dependencies = ScanToolDependencies(tool.Implementation, allNames, tool.FunctionName)
		total += len(tool.Dependencies)
	}
	return total
}

// ExpandPlanToTools 返回选中 plan 的 dependent_tool_names 拉取的函数名。
// Python: dependencies.py:48 expand_plan_to_tools
func ExpandPlanToTools(
	selectedTipIDs []string,
	allTips []Tip,
	alreadySelectedToolIDs []string,
	allTools []*CodeTool,
) []string {
	selectedTipSet := make(map[string]struct{}, len(selectedTipIDs))
	for _, id := range selectedTipIDs {
		selectedTipSet[id] = struct{}{}
	}
	already := make(map[string]struct{}, len(alreadySelectedToolIDs))
	for _, id := range alreadySelectedToolIDs {
		already[id] = struct{}{}
	}
	available := make(map[string]struct{}, len(allTools))
	for _, t := range allTools {
		available[t.FunctionName] = struct{}{}
	}
	pulled := []string{}
	pulledSet := map[string]struct{}{}
	for _, tip := range allTips {
		plan, ok := tip.(*ExecutionPlan)
		if !ok || plan.Base().IsInvalidated {
			continue
		}
		if _, selected := selectedTipSet[plan.Base().ID]; !selected {
			continue
		}
		for _, toolName := range plan.DependentToolNames {
			if _, ok := already[toolName]; ok {
				continue
			}
			if _, ok := pulledSet[toolName]; ok {
				continue
			}
			if _, ok := available[toolName]; !ok {
				continue
			}
			pulled = append(pulled, toolName)
			pulledSet[toolName] = struct{}{}
		}
	}
	return pulled
}

// ExpandCodeDependencies 按 CodeTool.dependencies 做 BFS 传递闭包。
// 返回 (expandedTools, addedIDs)；缺失于 allTools 的 id 静默跳过。
// Python: dependencies.py:77 expand_code_dependencies
func ExpandCodeDependencies(selected []*CodeTool, allTools []*CodeTool) ([]*CodeTool, []string) {
	byID := make(map[string]*CodeTool, len(allTools))
	for _, tool := range allTools {
		byID[tool.ID] = tool
	}
	selectedIDs := make(map[string]struct{}, len(selected))
	for _, tool := range selected {
		selectedIDs[tool.ID] = struct{}{}
	}
	queue := []string{}
	addedIDs := []string{}
	for _, tool := range selected {
		queue = append(queue, tool.Dependencies...)
	}
	for len(queue) > 0 {
		dep := queue[0]
		queue = queue[1:]
		if _, ok := selectedIDs[dep]; ok {
			continue
		}
		tool, ok := byID[dep]
		if !ok {
			continue
		}
		selectedIDs[dep] = struct{}{}
		addedIDs = append(addedIDs, dep)
		queue = append(queue, tool.Dependencies...)
	}
	expanded := make([]*CodeTool, 0, len(selected)+len(addedIDs))
	expanded = append(expanded, selected...)
	for _, id := range addedIDs {
		expanded = append(expanded, byID[id])
	}
	return expanded, addedIDs
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// sortStrings 简单插入排序（避免引入 sort 依赖过重；小集合足够）。
func sortStrings(items []string) {
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && items[j] < items[j-1]; j-- {
			items[j], items[j-1] = items[j-1], items[j]
		}
	}
}
