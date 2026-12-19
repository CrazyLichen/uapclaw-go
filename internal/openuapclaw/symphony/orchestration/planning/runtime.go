package planning

import (
	"fmt"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/observation"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration"
)

// runtime.go 全部 Symphony 图规划器共享的运行时边解析（一比一对齐 runtime.py）。

// ──────────────────────────── 结构体 ────────────────────────────

// RuntimeEdgeResolver 将合格运行时证据合并为单一 query 范围边视图
// （对齐 runtime.py:14 RuntimeEdgeResolver）。
type RuntimeEdgeResolver struct {
	// artifacts 图谱工件
	artifacts *orchestration.GraphArtifacts
	// minEdgeConfidence 静态边置信度下限
	minEdgeConfidence float64
	// candidateSkillIDs 候选短名单（frozenset 语义）
	candidateSkillIDs map[string]bool
	// dynamicOverlay 动态覆盖层（16.8 经验侧产出）
	dynamicOverlay map[string]any
	// taskClusterID 任务簇 ID
	taskClusterID string
	// summary 合并摘要（available/applied_edges/runtime_only_edges）
	summary map[string]any
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewRuntimeEdgeResolver 构造解析器（对齐 runtime.py:17 __init__）。
func NewRuntimeEdgeResolver(
	artifacts *orchestration.GraphArtifacts,
	minEdgeConfidence float64,
	candidateSkillIDs []string,
	dynamicOverlay map[string]any,
	taskClusterID string,
) *RuntimeEdgeResolver {
	candidates := make(map[string]bool)
	for _, id := range candidateSkillIDs {
		candidates[id] = true
	}
	overlay := dynamicOverlay
	if overlay == nil {
		overlay = map[string]any{}
	}
	clusterID := strings.TrimSpace(taskClusterID)
	r := &RuntimeEdgeResolver{
		artifacts:         artifacts,
		minEdgeConfidence: minEdgeConfidence,
		candidateSkillIDs: candidates,
		dynamicOverlay:    overlay,
		taskClusterID:     clusterID,
	}
	r.summary = map[string]any{
		"available":          len(r.overlayEdges()) > 0,
		"applied_edges":      0,
		"runtime_only_edges": 0,
	}
	return r
}

// Summary 返回合并摘要（对齐 runtime.py:31 summary 属性读取）。
func (r *RuntimeEdgeResolver) Summary() map[string]any {
	return r.summary
}

// Resolve 返回排序后的静态边与合格 runtime-only 边（对齐 runtime.py:37 resolve）。
func (r *RuntimeEdgeResolver) Resolve() []map[string]any {
	staticEdges := EligibleCanFeedEdges(
		anySliceToMaps(r.artifacts.Graph["edges"]),
		knownIDSet(r.artifacts.SkillByID()),
		r.minEdgeConfidence,
	)
	staticStatsByRelation := map[[3]string][]map[string]any{}
	runtimeOnlyByIdentity := map[string][]map[string]any{}
	for _, stats := range r.overlayEdges() {
		if !r.isRelevant(stats) {
			continue
		}
		key := relationKey(stats)
		status := pyString(stats["binding_status"])
		if status == "active_static" || (status == "" && !pyBool(stats["runtime_only"], false)) {
			staticStatsByRelation[key] = append(staticStatsByRelation[key], stats)
		} else if status == "active_runtime_only" || (status == "" && legacyRuntimeOnlyEligible(stats)) {
			identity := pyString(stats["edge_identity"])
			if identity == "" {
				identity = fmt.Sprintf("%v", key) // 对齐 runtime.py:55 repr(key)（D-16.6a-4）
			}
			runtimeOnlyByIdentity[identity] = append(runtimeOnlyByIdentity[identity], stats)
		}
	}

	staticEdgesByRelation := map[[3]string][]map[string]any{}
	for _, edge := range staticEdges {
		staticEdgesByRelation[relationKey(edge)] = append(staticEdgesByRelation[relationKey(edge)], edge)
	}

	resolved := make([]map[string]any, 0, len(staticEdges))
	appliedStatic := 0
	for _, edge := range staticEdges {
		stats := make([]map[string]any, 0)
		for _, item := range staticStatsByRelation[relationKey(edge)] {
			if statsMatchStaticEdge(item, edge) {
				stats = append(stats, item)
			}
		}
		if len(stats) == 0 {
			resolved = append(resolved, edge)
			continue
		}
		runtime := combineStats(stats)
		confidence := pyFloat(edge["confidence"])
		merged := map[string]any{}
		for key, value := range edge {
			merged[key] = value
		}
		merged["runtime_weight"] = runtime["runtime_weight"]
		merged["effective_weight"] = confidence * runtime["runtime_weight"].(float64)
		merged["runtime_evidence"] = runtime
		resolved = append(resolved, merged)
		appliedStatic++
	}

	runtimeOnlyCount := 0
	for _, stats := range runtimeOnlyByIdentity {
		key := relationKey(stats[0])
		matchedStatic := false
		for _, edge := range staticEdgesByRelation[key] {
			if statsMatchStaticEdge(stats[0], edge) {
				matchedStatic = true
				break
			}
		}
		if matchedStatic || key[2] != CANFeed {
			continue
		}
		sourceID, targetID := key[0], key[1]
		skillByID := r.artifacts.SkillByID()
		if _, exists := skillByID[sourceID]; !exists {
			continue
		}
		if _, exists := skillByID[targetID]; !exists {
			continue
		}
		runtime := combineStats(stats)
		attemptCount := runtime["attempt_count"].(int)
		if successCount := runtime["success_count"].(int); successCount > attemptCount {
			attemptCount = successCount
		}
		successCount := runtime["success_count"].(int)
		confidence := (float64(successCount) + 1) / (float64(attemptCount) + 2)
		resolved = append(resolved, map[string]any{
			"type":             CANFeed,
			"source":           sourceID,
			"target":           targetID,
			"confidence":       confidence,
			"method":           "runtime_observed",
			"evidence":         map[string]any{"reasons": []any{"Repeated strongly verified execution evidence"}, "supporting_fields": map[string]any{}},
			"runtime_only":     true,
			"runtime_weight":   runtime["runtime_weight"],
			"effective_weight": confidence * runtime["runtime_weight"].(float64),
			"runtime_evidence": runtime,
		})
		runtimeOnlyCount++
	}

	r.summary = map[string]any{
		"available":          len(r.overlayEdges()) > 0,
		"applied_edges":      appliedStatic + runtimeOnlyCount,
		"runtime_only_edges": runtimeOnlyCount,
	}
	sort.SliceStable(resolved, func(i, j int) bool {
		wi, wj := EdgeWeight(resolved[i]), EdgeWeight(resolved[j])
		if wi != wj {
			return wi > wj
		}
		si, sj := pyString(resolved[i]["source"]), pyString(resolved[j]["source"])
		if si != sj {
			return si < sj
		}
		return pyString(resolved[i]["target"]) < pyString(resolved[j]["target"])
	})
	return resolved
}

// EdgeWeight 返回单边规划排序权重（对齐 runtime.py:149 edge_weight）。
func EdgeWeight(edge map[string]any) float64 {
	if v, ok := edge["effective_weight"]; ok && v != nil {
		return pyFloat(v)
	}
	if v, ok := edge["confidence"]; ok && v != nil {
		return pyFloat(v)
	}
	return 0.0
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// isRelevant 相关性两判据（对齐 runtime.py:132）：
// identity_schema 必须匹配，且（簇命中 ∨ 端点触及候选短名单）。
func (r *RuntimeEdgeResolver) isRelevant(stats map[string]any) bool {
	if pyString(stats["identity_schema"]) != observation.PointEdgeIdentitySchema {
		return false
	}
	clusters := make(map[string]bool)
	if items, ok := stats["task_cluster_ids"].([]any); ok {
		for _, item := range items {
			if s := pyString(item); s != "" {
				clusters[s] = true
			}
		}
	}
	clusterMatches := r.taskClusterID != "" && clusters[r.taskClusterID]
	endpoints := map[string]bool{
		SkillID(firstNonNilStr(stats["source_id"], stats["source"])): true,
		SkillID(firstNonNilStr(stats["target_id"], stats["target"])): true,
	}
	touchesRetrievalSeed := false
	for id := range r.candidateSkillIDs {
		if endpoints[id] {
			touchesRetrievalSeed = true
			break
		}
	}
	return clusterMatches || touchesRetrievalSeed
}

// overlayEdges 取覆盖层边字典（对齐 runtime.py:144）。
func (r *RuntimeEdgeResolver) overlayEdges() map[string]map[string]any {
	edges, _ := r.dynamicOverlay["edges"].(map[string]any)
	out := make(map[string]map[string]any, len(edges))
	for key, value := range edges {
		if m, ok := value.(map[string]any); ok {
			out[key] = m
		}
	}
	return out
}

// relationKey (source,target,relation) 三元键（对齐 runtime.py:155）。
func relationKey(value map[string]any) [3]string {
	return [3]string{
		SkillID(firstNonNilStr(value["source_id"], value["source"])),
		SkillID(firstNonNilStr(value["target_id"], value["target"])),
		pyString(orDefault(firstNonNilStr(value["relation_type"], value["type"]), CANFeed)),
	}
}

// legacyRuntimeOnlyEligible 旧版 runtime-only 资格（对齐 runtime.py:163）：
// success≥2 ∧ failure==0 ∧ runtime_only 默认真。
func legacyRuntimeOnlyEligible(stats map[string]any) bool {
	return pyFloat(stats["success_count"]) >= 2 &&
		pyFloat(stats["failure_count"]) == 0 &&
		pyBool(stats["runtime_only"], true)
}

// statsMatchStaticEdge 键匹配判据（对齐 runtime.py:171）。
func statsMatchStaticEdge(stats, edge map[string]any) bool {
	return relationKey(stats) == relationKey(edge)
}

// combineStats 聚合多条证据（对齐 runtime.py:175 _combine_stats）。
func combineStats(values []map[string]any) map[string]any {
	successCount, failureCount, attemptCount, weightedAttempts := 0, 0, 0, 0
	weightedSum := 0.0
	sessions := make(map[string]bool)
	for _, item := range values {
		successCount += int(pyFloat(item["success_count"]))
		failureCount += int(pyFloat(item["failure_count"]))
		attemptCount += int(pyFloat(item["attempt_count"]))
		weight := int(pyFloat(item["attempt_count"]))
		if weight < 1 {
			weight = 1
		}
		weightedAttempts += weight
		weightedSum += boundedRuntimeWeight(item) * float64(weight)
		if items, ok := item["success_session_hashes"].([]any); ok {
			for _, session := range items {
				if s := pyString(session); s != "" {
					sessions[s] = true
				}
			}
		}
	}
	var runtimeWeight float64
	if weightedAttempts < 1 {
		weightedAttempts = 1
	}
	runtimeWeight = weightedSum / float64(weightedAttempts)
	return map[string]any{
		"success_count":           successCount,
		"failure_count":           failureCount,
		"attempt_count":           attemptCount,
		"distinct_success_sessions": len(sessions),
		"runtime_weight":          runtimeWeight,
	}
}

// boundedRuntimeWeight 钳制 [0,2]（对齐 runtime.py:194；runtime_adjustment
// 优先否则 runtime_weight，坏值回 1.0）。
func boundedRuntimeWeight(stats map[string]any) float64 {
	var value float64
	var ok bool
	if _, has := stats["runtime_adjustment"]; has {
		value, ok = toFloat(stats["runtime_adjustment"])
		if ok {
			value = 1.0 + value
		}
	} else {
		value, ok = toFloat(stats["runtime_weight"])
	}
	if !ok {
		value = 1.0
	}
	if value < 0 {
		return 0
	}
	if value > 2 {
		return 2
	}
	return value
}

// toFloat 严格 float 转换（失败回 false，等价 Python try float except → 1.0）。
func toFloat(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case string:
		// Python float("1.5") 可解析字符串；失败抛 TypeError/ValueError → 1.0
		var f float64
		if _, err := fmt.Sscanf(v, "%g", &f); err != nil {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}

// anySliceToMaps 提取边列表为 map 切片。
func anySliceToMaps(raw any) []map[string]any {
	items, _ := raw.([]any)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// knownIDSet 能力字典 → ID 集合（等价 Python `set(skill_by_id)`）。
func knownIDSet(skillByID map[string]map[string]any) map[string]bool {
	out := make(map[string]bool, len(skillByID))
	for id := range skillByID {
		out[id] = true
	}
	return out
}
