package planning

import (
	"sort"
)

// plan_builder.go 由 Beam 搜索状态组装具体编排计划（一比一对齐 plan_builder.py）。

// StateToPlan 由搜索状态组装候选计划（对齐 plan_builder.py:21 state_to_plan）：
// 逐步计算缺失输入（可用集随产出扩张）、goal_score=每命中 seed 计 10.0、
// 边置信度均值（无边=1.0）、status=全部缺输入才 needs_input、reasons 截前 8 条。
func StateToPlan(
	state *SearchState,
	seedSkillIDs []string,
	skillByID map[string]map[string]any,
	canFeedEdges []map[string]any,
) *OrchestrationPlan {
	available := make(map[[2]string]bool)
	steps := make([]*PlanStep, 0, len(state.SkillIDs))
	allMissing := make([]map[string]any, 0)
	produced := make(map[[2]string]bool)

	seedSet := make(map[string]bool, len(seedSkillIDs))
	for _, id := range seedSkillIDs {
		seedSet[id] = true
	}

	goalScore := 0.0
	for _, currentSkillID := range state.SkillIDs {
		skill := skillByID[currentSkillID]
		missing := MissingInputs(skill, available)
		for _, item := range missing {
			allMissing = append(allMissing, map[string]any{"skill_id": currentSkillID, "name": item["name"], "type": item["type"]})
		}
		outputs := OutputKeys(skill)
		for key := range outputs {
			produced[key] = true
			available[key] = true
		}
		if seedSet[currentSkillID] {
			goalScore += 10.0
		}
		steps = append(steps, &PlanStep{
			SkillID:        currentSkillID,
			Name:           pyString(orDefault(skill["name"], currentSkillID)),
			CapabilityType: pyString(orDefault(firstNonNilStr(skill["type"], skill["capability_type"]), "skill")),
			Inputs:         nameTypeItems(skill["inputs"]),
			Outputs:        nameTypeItems(skill["outputs"]),
			MissingInputs:  missing,
		})
	}

	edges := make([]map[string]any, 0, len(state.Edges))
	for _, index := range state.Edges {
		edges = append(edges, canFeedEdges[index])
	}
	var edgeConfidence float64
	if len(edges) > 0 {
		total := 0.0
		for _, edge := range edges {
			total += pyFloat(edge["confidence"])
		}
		edgeConfidence = total / float64(len(edges))
	} else {
		edgeConfidence = 1.0
	}

	// 对齐 plan_builder.py:53：全部缺输入才 needs_input
	status := "ready"
	if len(allMissing) > 0 {
		status = "needs_input"
	}

	producedKeys := make([][2]string, 0, len(produced))
	for key := range produced {
		producedKeys = append(producedKeys, key)
	}
	sort.Slice(producedKeys, func(i, j int) bool {
		if producedKeys[i][0] != producedKeys[j][0] {
			return producedKeys[i][0] < producedKeys[j][0]
		}
		return producedKeys[i][1] < producedKeys[j][1]
	})
	artifacts := make([]*ArtifactRef, 0, len(producedKeys))
	for _, key := range producedKeys {
		artifacts = append(artifacts, &ArtifactRef{Name: key[0], Type: key[1], Source: "skill_output"})
	}

	reasons := state.ScoreReasons
	if len(reasons) > 8 {
		reasons = reasons[:8]
	}

	return &OrchestrationPlan{
		Steps:            steps,
		ProducedArtifacts: artifacts,
		MissingInputs:    allMissing,
		CanFeedEdges:     edgePlanItems(edges),
		GoalScore:        goalScore,
		EdgeConfidence:   edgeConfidence,
		Status:           status,
		Reasons:          reasons,
	}
}

// BuildOutgoingEdges 按源端点建边索引（对齐 plan_builder.py:69）。
func BuildOutgoingEdges(edges []map[string]any) map[string][]int {
	outgoing := make(map[string][]int)
	for index, edge := range edges {
		sourceID := SkillID(edge["source"])
		outgoing[sourceID] = append(outgoing[sourceID], index)
	}
	return outgoing
}

// BuildIncomingEdges 按目标端点建边索引（对齐 plan_builder.py:76）。
func BuildIncomingEdges(edges []map[string]any) map[string][]int {
	incoming := make(map[string][]int)
	for index, edge := range edges {
		targetID := SkillID(edge["target"])
		incoming[targetID] = append(incoming[targetID], index)
	}
	return incoming
}

// PlanStages 按 can_feed 依赖做拓扑分层（对齐 plan_builder.py:83 plan_stages）：
// 每层取入度（层内）已满足的剩余步骤；无可推进层时整批兜底（环语义）。
func PlanStages(steps []*PlanStep, edges []map[string]any) []map[string]any {
	stepByID := make(map[string]*PlanStep, len(steps))
	for _, step := range steps {
		stepByID[step.SkillID] = step
	}
	remaining := make(map[string]bool, len(stepByID))
	for id := range stepByID {
		remaining[id] = true
	}
	incoming := make(map[string]map[string]bool, len(remaining))
	for id := range remaining {
		incoming[id] = make(map[string]bool)
	}
	for _, edge := range edges {
		sourceID := pyString(edge["source_id"])
		targetID := pyString(edge["target_id"])
		if remaining[sourceID] && remaining[targetID] {
			incoming[targetID][sourceID] = true
		}
	}

	stages := make([]map[string]any, 0)
	completed := make(map[string]bool)
	for len(remaining) > 0 {
		ready := make([]string, 0)
		for id := range remaining {
			satisfied := true
			for dep := range incoming[id] {
				if !completed[dep] {
					satisfied = false
					break
				}
			}
			if satisfied {
				ready = append(ready, id)
			}
		}
		sort.Strings(ready)
		if len(ready) == 0 {
			// 对齐 plan_builder.py:100：无可用层时整批兜底
			for id := range remaining {
				ready = append(ready, id)
			}
			sort.Strings(ready)
		}
		stageSteps := make([]*PlanStep, 0, len(ready))
		for _, id := range ready {
			stageSteps = append(stageSteps, stepByID[id])
		}
		stages = append(stages, map[string]any{"stage": len(stages) + 1, "skills": stageSteps})
		for _, id := range ready {
			completed[id] = true
			delete(remaining, id)
		}
	}
	return stages
}

// EdgePlanItem 边投影（对齐 plan_builder.py:113 edge_plan_item；
// 截断 5/3/3/3，runtime_evidence 存在时补 planner_weight/runtime_weight/runtime_evidence）。
func EdgePlanItem(edge map[string]any) map[string]any {
	evidence, _ := edge["evidence"].(map[string]any)
	supporting, _ := evidence["supporting_fields"].(map[string]any)
	portMappings := truncateAny(supporting["port_mappings"], 5)
	sourceOutputs := truncateAny(supporting["source_outputs"], 3)
	targetInputs := truncateAny(supporting["target_inputs"], 3)
	reasons := truncateAny(evidence["reasons"], 3)
	item := map[string]any{
		"source_id":       SkillID(edge["source"]),
		"target_id":       SkillID(edge["target"]),
		"confidence":      edge["confidence"],
		"method":          edge["method"],
		"port_mappings":   portMappings,
		"source_outputs":  sourceOutputs,
		"target_inputs":   targetInputs,
		"reasons":         reasons,
	}
	runtimeEvidence, ok := edge["runtime_evidence"].(map[string]any)
	if ok {
		item["planner_weight"] = edge["effective_weight"]
		item["runtime_weight"] = edge["runtime_weight"]
		item["runtime_evidence"] = runtimeEvidence
	}
	return item
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// edgePlanItems 批量边投影。
func edgePlanItems(edges []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(edges))
	for _, edge := range edges {
		out = append(out, EdgePlanItem(edge))
	}
	return out
}

// nameTypeItems 投影输入/产出为 {name,type} 列表（对齐 plan_builder.py:45 内联形态）。
func nameTypeItems(raw any) []map[string]any {
	items, _ := raw.([]any)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		out = append(out, map[string]any{"name": m["name"], "type": m["type"]})
	}
	return out
}

// firstNonNilStr 返回首个非 nil 的字符串值（无则空串）。
func firstNonNilStr(values ...any) any {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}

// truncateAny 列表截断（Python 切片 [:n]；非列表回空列表）。
func truncateAny(raw any, n int) []any {
	items, ok := raw.([]any)
	if !ok {
		return []any{}
	}
	if len(items) > n {
		return items[:n]
	}
	return items
}
