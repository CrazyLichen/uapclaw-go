package orchestration

// planned_graph.go 公开编排计划的最小 JGF v2 投影（一比一对齐 planned_graph.py）。

import (
	"fmt"
	artifactstore "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/artifacts"
	"strings"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// BuildPlannedGraph 将内部选中计划投影为最小 JGF v2 图（对齐 planned_graph.py:10）。
func BuildPlannedGraph(planningResult map[string]any, artifacts *artifactstore.GraphArtifacts) (map[string]any, error) {
	primaryPlan := SelectPrimaryPlan(planningResult)
	status := planStatus(primaryPlan, planningResult)
	metadata := map[string]any{"status": status}
	reason := planText(primaryPlan, planningResult, "reason")
	if reason != "" {
		metadata["reason"] = reason
	}
	if missingInputs := missingInputNames(primaryPlan["missing_inputs"]); len(missingInputs) > 0 {
		metadata["missing_inputs"] = missingInputs
	}

	nodes, err := plannedNodes(primaryPlan, artifacts)
	if err != nil {
		return nil, err
	}
	edges, err := plannedEdges(primaryPlan, nodes)
	if err != nil {
		return nil, err
	}
	graphID, _ := planningResult["plan_id"].(string)
	return map[string]any{
		"graph": map[string]any{
			"id":       graphID,
			"type":     "planned_graph",
			"directed": true,
			"metadata": metadata,
			"nodes":    nodes,
			"edges":    edges,
		},
	}, nil
}

// SelectPrimaryPlan 返回规划器选中计划，不合兜底（对齐 planned_graph.py:40）。
func SelectPrimaryPlan(planningResult map[string]any) map[string]any {
	for _, key := range []string{"recommended_plans", "plans"} {
		switch plans := planningResult[key].(type) {
		case []any:
			for _, plan := range plans {
				if m, isMap := plan.(map[string]any); isMap {
					return m
				}
			}
		case []map[string]any:
			for _, plan := range plans {
				return plan
			}
		}
	}
	return map[string]any{}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// planStatus 状态归一（对齐 planned_graph.py:52；非三态回 no_plan）。
func planStatus(primaryPlan, planningResult map[string]any) string {
	status := strings.ToLower(planText(primaryPlan, planningResult, "status"))
	if status == "ready" || status == "needs_input" || status == "no_plan" {
		return status
	}
	return "no_plan"
}

// planText 先取计划内字段再回落结果级（对齐 planned_graph.py:57）。
func planText(primaryPlan, planningResult map[string]any, key string) string {
	value := primaryPlan[key]
	if value == nil || pyStr(value) == "" {
		value = planningResult[key]
	}
	return strings.TrimSpace(pyStr(value))
}

// plannedNodes 计划节点投影（对齐 planned_graph.py:64；未知能力抛错文案逐字）。
func plannedNodes(primaryPlan map[string]any, artifacts *artifactstore.GraphArtifacts) (map[string]any, error) {
	// 通用 dict 形态构造（Python planned_graph.py 全程普通 dict——Go 侧保持
	// map[string]any/[]any，与所有消费方（rail 形状门/canonical 校验）天然
	// 匹配；D-16.7-6 勘误：不再依赖接收侧 JSON 归一。
	nodes := map[string]any{}
	skillByID := artifacts.SkillByID()
	for _, step := range pyMapSlice(primaryPlan["steps"]) {
		{
			capabilityID := capabilityIDOf(firstNonNilValue(step["capability_id"], step["skill_id"], step["id"]))
			if capabilityID == "" {
				continue
			}
			if _, exists := nodes[capabilityID]; exists {
				continue
			}
			capability, found := skillByID[capabilityID]
			if !found {
				return nil, fmt.Errorf("Planned graph references unknown capability: %q.", capabilityID)
			}
			nodeType := pyStr(orDefaultAny(firstNonNilValue(capability["type"], capability["capability_type"]), "skill"))
			nodes[capabilityID] = map[string]any{
				"label":    pyStr(orDefaultAny(capability["name"], capabilityID)),
				"metadata": map[string]any{"type": nodeType},
			}
		}
	}
	return nodes, nil
}

// plannedEdges 计划边投影（对齐 planned_graph.py:86；端点必须在节点集，文案逐字）。
func plannedEdges(primaryPlan map[string]any, nodes map[string]any) ([]any, error) {
	edges := []any{}
	for _, edge := range pyMapSlice(primaryPlan["can_feed_edges"]) {
		{
			source := capabilityIDOf(firstNonNilValue(edge["source"], edge["source_id"]))
			target := capabilityIDOf(firstNonNilValue(edge["target"], edge["target_id"]))
			if _, sourceExists := nodes[source]; !sourceExists {
				return nil, fmt.Errorf(
					"Planned graph edge endpoints must be selected capability nodes: source=%q, target=%q.",
					source, target)
			}
			if _, targetExists := nodes[target]; !targetExists {
				return nil, fmt.Errorf(
					"Planned graph edge endpoints must be selected capability nodes: source=%q, target=%q.",
					source, target)
			}
			edges = append(edges, map[string]any{"source": source, "target": target, "relation": "can_feed"})
		}
	}
	return edges, nil
}

// capabilityIDOf 归一能力 ID：剥 skill:/capability: 前缀（对齐 planned_graph.py:102）。
func capabilityIDOf(value any) string {
	text := pyStr(value)
	text = strings.TrimPrefix(text, "skill:")
	return strings.TrimPrefix(text, "capability:")
}

// missingInputNames 提升缺失输入名（对齐 planned_graph.py:106；name/description/
// reason 首个非空，去重保序）。
func missingInputNames(rawItems any) []string {
	names := []string{}
	for _, item := range pyMapSlice(rawItems) {
		{
			value := firstNonNilValue(item["name"], item["description"], item["reason"])
			text := strings.TrimSpace(pyStr(value))
			if text == "" {
				continue
			}
			duplicated := false
			for _, existing := range names {
				if existing == text {
					duplicated = true
					break
				}
			}
			if !duplicated {
				names = append(names, text)
			}
		}
	}
	return names
}

// pyMapSlice 计划字段 map 列表双形态提取（[]any 或 []map[string]any；
// fast 计划内存态为 []map[string]any——D-16.6a-10 同族语言层兼容）。
func pyMapSlice(raw any) []map[string]any {
	switch items := raw.(type) {
	case []map[string]any:
		return items
	case []any:
		out := make([]map[string]any, 0, len(items))
		for _, item := range items {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	default:
		return []map[string]any{}
	}
}

// ──────────────────────────── 非导出函数（本文件局部语言层助手） ────────────────────────────

// pyStr 等价 Python str(value or "")。
func pyStr(value any) string {
	if value == nil {
		return ""
	}
	if s, ok := value.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", value)
}

// orDefaultAny 等价 Python `x or default`（nil/空串回默认）。
func orDefaultAny(value, def any) any {
	if value == nil {
		return def
	}
	if s, ok := value.(string); ok && s == "" {
		return def
	}
	return value
}

// firstNonNilValue 返回首个非 nil 参数。
func firstNonNilValue(values ...any) any {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}
