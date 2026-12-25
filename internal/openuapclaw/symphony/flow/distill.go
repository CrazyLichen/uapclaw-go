// Package flow 的 distill 文件：确定性结构蒸馏——从执行证据提取 skill pack 与质量统计。
//
// 对齐 Python：openjiuwen/symphony/flow/distill.py（516 行，一比一）。
package flow

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/pythonsem"
)

// ──────────────────────────── 常量 ────────────────────────────

// EdgeDirection skill pack 边方向（对齐 distill.py:24）。
const EdgeDirection = "directed"

// loopGuardsEmpty 空 loop guards 共享切片（对齐 distill.py:25）。
var loopGuardsEmpty = []any{}

// ──────────────────────────── 结构体 ────────────────────────────

// EdgeStats 单条边支持/成功计数（对齐 distill.py:146）。
type EdgeStats struct {
	// Support 观测次数
	Support int
	// Success 成功次数
	Success int
}

// SuccessRate 成功率（对齐 distill.py:151 property）。
func (s *EdgeStats) SuccessRate() float64 {
	if s.Support == 0 {
		return 0.0
	}
	return float64(s.Success) / float64(s.Support)
}

// DistillResult 单组蒸馏结果（对齐 distill.py:156）。
type DistillResult struct {
	// RecipeID 配方标识
	RecipeID string
	// SkillPack 组合结构
	SkillPack map[string]any
	// Quality 质量结论
	Quality map[string]any
	// Status 状态
	Status string
	// Grade 判级
	Grade string
	// MemberIDs 成员标识
	MemberIDs []string
	// GroupTraces 组内轨迹
	GroupTraces []string
}

// StructureGroup 按"合格成功边结构"聚类的一组证据（对齐 distill.py:167）。
type StructureGroup struct {
	// Signature 结构签名
	Signature string
	// Edges 键边三元组
	Edges []edgeKey
	// Records 组内证据
	Records []*RecipeEvidence
}

// edgeKey 边三元组键（对齐 _edge_key 返回元组）。
type edgeKey struct {
	// Source 源
	Source string
	// Target 目标
	Target string
	// Relation 关系
	Relation string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NormalizeOutcome 结局归一（对齐 distill.py:28）。
func NormalizeOutcome(value any) string {
	text := strings.ToLower(strings.TrimSpace(stringOrEmpty(value)))
	switch text {
	case "success", "succeeded", "ok", "done":
		return OutcomeSuccess
	case "failed", "failure", "error":
		return OutcomeFailed
	case "partial", "partially":
		return OutcomePartial
	default:
		return OutcomeFailed
	}
}

// NormalizeExecutionGraph 将 4.3.1 约定的执行图外层对象规范化为 RecipeEvidence
// （对齐 distill.py:43；缺 source/target/success 的边被丢弃；失败原因与证据引用
// 保留在边 metadata 中以便追溯，但不进入 skill pack）。
func NormalizeExecutionGraph(payload map[string]any) *RecipeEvidence {
	traceID := pyStrip(stringOrEmpty(payload["trace_id"]))
	outcome := NormalizeOutcome(payload["outcome"])
	graph, graphIsDict := payload["graph"].(map[string]any)
	if traceID == "" || !graphIsDict {
		return nil
	}

	nodes := map[string]any{}
	rawNodes, _ := graph["nodes"].(map[string]any)
	for rawID, rawNode := range rawNodes {
		nodeID := capabilityID(rawID)
		rawNodeDict, nodeIsDict := rawNode.(map[string]any)
		if nodeID == "" || !nodeIsDict {
			continue
		}
		metadata, _ := rawNodeDict["metadata"].(map[string]any)
		if metadata == nil {
			metadata = map[string]any{}
		}
		capabilityType := pyStrip(stringOrEmpty(orFirst(metadata["capability_type"], rawNodeDict["label"], "skill")))
		if capabilityType == "" {
			capabilityType = "skill"
		}
		nodeMetadata := map[string]any{
			"capability_type": capabilityType,
			"version":         pyStrip(stringOrEmpty(metadata["version"])),
			"description":     pyStrip(stringOrEmpty(metadata["description"])),
			"inputs":          normalizeCapabilityPorts(metadata["inputs"]),
			"outputs":         normalizeCapabilityPorts(metadata["outputs"]),
		}
		if _, hasSkillType := metadata["skill_type"]; hasSkillType {
			nodeMetadata["skill_type"] = strings.ToLower(pyStrip(stringOrEmpty(metadata["skill_type"])))
		}
		nodes[nodeID] = map[string]any{
			"label":    stringOrEmpty(rawNodeDict["label"]),
			"metadata": nodeMetadata,
		}
	}

	edges := []any{}
	rawEdges, _ := graph["edges"].([]any)
	for _, rawEdge := range rawEdges {
		edgeDict, edgeIsDict := rawEdge.(map[string]any)
		if !edgeIsDict {
			continue
		}
		source := capabilityID(edgeDict["source"])
		target := capabilityID(edgeDict["target"])
		relation := pyStrip(stringOrEmpty(orDefaultString(stringOrEmpty(edgeDict["relation"]), string(CanFeed))))
		if relation == "" {
			relation = string(CanFeed)
		}
		metadata, metaIsDict := edgeDict["metadata"].(map[string]any)
		if !metaIsDict {
			continue
		}
		if _, hasSuccess := metadata["success"]; !hasSuccess {
			continue
		}
		success := pyTruthy(metadata["success"])
		edgeMetadata := map[string]any{"success": success}
		reason := pyStrip(stringOrEmpty(metadata["reason"]))
		if reason != "" {
			edgeMetadata["reason"] = reason
		}
		edge := map[string]any{
			"source":   source,
			"target":   target,
			"relation": relation,
			"metadata": edgeMetadata,
		}
		if source == "" || target == "" {
			continue
		}
		if _, sourceExists := nodes[source]; !sourceExists {
			continue
		}
		if _, targetExists := nodes[target]; !targetExists {
			continue
		}
		edges = append(edges, edge)
	}

	normalizedGraph := map[string]any{
		"id":       stringOrEmpty(graph["id"]),
		"type":     orDefaultString(stringOrEmpty(graph["type"]), "execution_graph"),
		"label":    stringOrEmpty(graph["label"]),
		"directed": pyBoolOr(graph["directed"], true),
		"nodes":    nodes,
		"edges":    edges,
	}
	return &RecipeEvidence{
		TraceID: traceID,
		Query:   pyStrip(stringOrEmpty(payload["query"])),
		Outcome: outcome,
		Graph:   normalizedGraph,
	}
}

// StructureSignature 结构签名：边结构（排序后哈希）（对齐 distill.py:190）。
func StructureSignature(edges []edgeKey) string {
	sortedEdges := sortedEdgeKeys(edges)
	parts := make([]string, 0, len(sortedEdges))
	for _, edge := range sortedEdges {
		parts = append(parts, fmt.Sprintf("%s>%s:%s", edge.Source, edge.Target, edge.Relation))
	}
	return SHA256Short(strings.Join(parts, "|"), 12)
}

// QualifiedEdges 全局边聚合（含失败观测）→ 合格过滤 → 环拆除（对齐 distill.py:197）。
func QualifiedEdges(
	records []*RecipeEvidence,
	minEdgeSupport int,
	minEdgeSuccessRate float64,
) ([]edgeKey, map[edgeKey]*EdgeStats) {
	stats := AggregateEdges(records)
	qualified := []edgeKey{}
	for edge, stat := range stats {
		if stat.Support >= minEdgeSupport && stat.SuccessRate() >= minEdgeSuccessRate {
			qualified = append(qualified, edge)
		}
	}
	return BreakCycles(qualified, stats), stats
}

// GroupByStructure 按轨迹全部成功边结构分组；没有成功边的轨迹不进任何组（对齐 distill.py:218）。
func GroupByStructure(records []*RecipeEvidence) map[string]*StructureGroup {
	groups := map[string]*StructureGroup{}
	for _, record := range records {
		successEdgeKeys := map[edgeKey]struct{}{}
		rawEdges, _ := record.Graph["edges"].([]any)
		for _, rawEdge := range rawEdges {
			edge, ok := rawEdge.(map[string]any)
			if !ok {
				continue
			}
			metadata, _ := edge["metadata"].(map[string]any)
			if !pyTruthy(metadata["success"]) {
				continue
			}
			if stringOrEmpty(edge["source"]) == "" || stringOrEmpty(edge["target"]) == "" {
				continue
			}
			successEdgeKeys[edgeKeyOf(edge)] = struct{}{}
		}
		successEdges := sortedEdgeKeysFromSet(successEdgeKeys)
		if len(successEdges) == 0 {
			continue
		}
		recordStats := map[edgeKey]*EdgeStats{}
		for _, edge := range successEdges {
			recordStats[edge] = &EdgeStats{Support: 1, Success: 1}
		}
		keyEdges := sortedEdgeKeys(BreakCycles(successEdges, recordStats))
		if len(keyEdges) == 0 {
			continue
		}
		signature := StructureSignature(keyEdges)
		group, exists := groups[signature]
		if !exists {
			group = &StructureGroup{Signature: signature, Edges: keyEdges}
			groups[signature] = group
		}
		group.Records = append(group.Records, record)
	}
	return groups
}

// AggregateEdges 全局边聚合（对齐 distill.py:255）。
func AggregateEdges(records []*RecipeEvidence) map[edgeKey]*EdgeStats {
	stats := map[edgeKey]*EdgeStats{}
	for _, record := range records {
		rawEdges, _ := record.Graph["edges"].([]any)
		for _, rawEdge := range rawEdges {
			edge, ok := rawEdge.(map[string]any)
			if !ok {
				continue
			}
			key := edgeKeyOf(edge)
			stat, exists := stats[key]
			if !exists {
				stat = &EdgeStats{}
				stats[key] = stat
			}
			stat.Support++
			metadata, _ := edge["metadata"].(map[string]any)
			if pyTruthy(metadata["success"]) {
				stat.Success++
			}
		}
	}
	return stats
}

// BreakCycles 按 support 升序移除环上的弱边直到无环（确定性环拆除）（对齐 distill.py:268）。
func BreakCycles(edges []edgeKey, stats map[edgeKey]*EdgeStats) []edgeKey {
	kept := append([]edgeKey{}, edges...)
	for hasCycle(kept) {
		// 候选顺序：support 升序、同 support 按边元组排序（确定性）
		candidates := []edgeKey{}
		for _, edge := range kept {
			if onCycle(edge, kept) {
				candidates = append(candidates, edge)
			}
		}
		sort.Slice(candidates, func(i, j int) bool {
			supportI := edgeSupport(candidates[i], stats)
			supportJ := edgeSupport(candidates[j], stats)
			if supportI != supportJ {
				return supportI < supportJ
			}
			return edgeKeyLess(candidates[i], candidates[j])
		})
		if len(candidates) == 0 {
			break
		}
		kept = removeEdge(kept, candidates[0])
	}
	return kept
}

// DistillGroup 蒸馏一个结构分组：pack = 组结构本身，质量用全局边统计（对齐 distill.py:460）。
func DistillGroup(
	group *StructureGroup,
	stats map[edgeKey]*EdgeStats,
	minSuccesses int,
	minPackSuccessRate float64,
) *DistillResult {
	records := group.Records
	packEdges := append([]edgeKey{}, group.Edges...)

	nodeMetadata := map[string]map[string]any{}
	for _, record := range records {
		rawNodes, _ := record.Graph["nodes"].(map[string]any)
		for nodeID, rawNode := range rawNodes {
			current, exists := nodeMetadata[nodeID]
			if !exists {
				current = map[string]any{}
				nodeMetadata[nodeID] = current
			}
			node, ok := rawNode.(map[string]any)
			if !ok {
				continue
			}
			metadata, _ := node["metadata"].(map[string]any)
			for _, key := range []string{"capability_type", "skill_type", "version", "description"} {
				value := stringOrEmpty(metadata[key])
				if value != "" && stringOrEmpty(current[key]) == "" {
					current[key] = value
				}
			}
			for _, key := range []string{"inputs", "outputs"} {
				value, _ := metadata[key].([]any)
				if len(value) > 0 && len(asAnySlice(current[key])) == 0 {
					current[key] = value
				}
			}
		}
	}

	memberIDSet := map[string]struct{}{}
	for _, edge := range packEdges {
		memberIDSet[edge.Source] = struct{}{}
		memberIDSet[edge.Target] = struct{}{}
	}
	memberIDs := sortedStringsFromSet(memberIDSet)
	skillPack := buildSkillPack(memberIDs, nodeMetadata, packEdges, stats)
	quality := ComputeQuality(records, packEdges)
	status, grade := ResolveStatusGrade(quality, minSuccesses, minPackSuccessRate)
	traceIDs := make([]string, 0, len(records))
	for _, record := range records {
		traceIDs = append(traceIDs, record.TraceID)
	}
	return &DistillResult{
		RecipeID:    "recipe_" + group.Signature,
		SkillPack:   skillPack,
		Quality:     quality,
		Status:      status,
		Grade:       grade,
		MemberIDs:   memberIDs,
		GroupTraces: traceIDs,
	}
}

// RecipeProvenance 配方来源信息（对齐 distill.py:505）。
func RecipeProvenance(result *DistillResult, records []*RecipeEvidence) map[string]any {
	sampleQueries := []any{}
	for _, record := range records {
		if record.Query != "" {
			sampleQueries = append(sampleQueries, record.Query)
		}
		if len(sampleQueries) >= 5 {
			break
		}
	}
	structureSignature := strings.TrimPrefix(result.RecipeID, "recipe_")
	return map[string]any{
		"source":              "trajectory_distillation",
		"structure_signature": structureSignature,
		"evidence_trace_ids":  toAnySlice(result.GroupTraces),
		"evidence_count":      len(records),
		"sample_queries":      sampleQueries,
		"distilled_at":        UtcNowISO(),
	}
}

// TopologicalOrder Kahn 拓扑序：同级按 id 排序，保证确定性（对齐 distill.py:368）。
func TopologicalOrder(skillPack map[string]any) []string {
	rawNodes, _ := skillPack["nodes"].(map[string]any)
	if rawNodes == nil {
		rawNodes = map[string]any{}
	}
	indegree := map[string]int{}
	for node := range rawNodes {
		indegree[node] = 0
	}
	adjacency := map[string][]string{}
	rawEdges, _ := skillPack["edges"].([]any)
	for _, rawEdge := range rawEdges {
		edge, ok := rawEdge.(map[string]any)
		if !ok {
			continue
		}
		source := stringOrEmpty(edge["source"])
		target := stringOrEmpty(edge["target"])
		if _, sourceIn := indegree[source]; !sourceIn {
			continue
		}
		if _, targetIn := indegree[target]; !targetIn {
			continue
		}
		adjacency[source] = append(adjacency[source], target)
		indegree[target]++
	}

	var ready []string
	for node, degree := range indegree {
		if degree == 0 {
			ready = append(ready, node)
		}
	}
	sort.Strings(ready)
	order := []string{}
	for len(ready) > 0 {
		node := ready[0]
		ready = ready[1:]
		order = append(order, node)
		nexts := append([]string{}, adjacency[node]...)
		sort.Strings(nexts)
		for _, next := range nexts {
			indegree[next]--
			if indegree[next] == 0 {
				ready = append(ready, next)
			}
		}
		sort.Strings(ready)
	}
	return order
}

// ComputeQuality 组合级统计；组内每条轨迹都完整走过 pack 全部边，归因严格（对齐 distill.py:390）。
func ComputeQuality(records []*RecipeEvidence, qualified []edgeKey) map[string]any {
	executionCount := len(records)
	successCount := 0
	var lastSuccessAt string
	for _, record := range records {
		if record.Outcome == OutcomeSuccess {
			successCount++
		}
		if record.IngestedAt != "" && record.IngestedAt > lastSuccessAt {
			lastSuccessAt = record.IngestedAt
		}
	}
	rate := 0.0
	if executionCount > 0 {
		rate = float64(successCount) / float64(executionCount)
	}
	return map[string]any{
		"execution_count":      executionCount,
		"success_count":        successCount,
		"failure_count":        executionCount - successCount,
		"pack_success_rate":    pyRound4(rate),
		"qualified_edge_count": len(qualified),
		"last_success_at":      lastSuccessAt,
	}
}

// ResolveStatusGrade 单阈值判级（对齐 distill.py:415）。
func ResolveStatusGrade(quality map[string]any, minSuccesses int, minPackSuccessRate float64) (string, string) {
	successCount := intFromAnyOr(quality["success_count"], 0)
	packSuccessRate := floatFromAnyOr(quality["pack_success_rate"], 0.0)
	if successCount >= minSuccesses && packSuccessRate >= minPackSuccessRate {
		return RecipeStatusActive, RecipeGradeVerified
	}
	return RecipeStatusDraft, RecipeGradeCandidate
}

// StructureUnchanged 判断既有 recipe 的组合结构与蒸馏结果是否一致（对齐 distill.py:432）。
func StructureUnchanged(existingCombinationStructure any, memberIDs []string, edges []edgeKey) bool {
	structure, ok := existingCombinationStructure.(map[string]any)
	if !ok {
		structure = map[string]any{}
	}
	rawNodes, nodesIsDict := structure["nodes"].(map[string]any)
	if !nodesIsDict {
		return false
	}
	nodeIDs := make([]string, 0, len(rawNodes))
	for node := range rawNodes {
		nodeIDs = append(nodeIDs, node)
	}
	sort.Strings(nodeIDs)
	if strings.Join(nodeIDs, "\x00") != strings.Join(memberIDs, "\x00") {
		return false
	}
	storedEdges := map[edgeKey]struct{}{}
	rawEdges, _ := structure["edges"].([]any)
	for _, rawEdge := range rawEdges {
		edge, ok := rawEdge.(map[string]any)
		if !ok {
			continue
		}
		storedEdges[edgeKeyOf(edge)] = struct{}{}
	}
	if len(storedEdges) != len(edges) {
		return false
	}
	for _, edge := range edges {
		if _, exists := storedEdges[edge]; !exists {
			return false
		}
	}
	return true
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// capabilityID 节点 id 剥前缀（对齐 distill.py:39）。
func capabilityID(nodeID any) string {
	text := stringOrEmpty(nodeID)
	text = strings.TrimPrefix(text, "skill:")
	return strings.TrimPrefix(text, "capability:")
}

// normalizeCapabilityPorts 端口列表归一（对齐 distill.py:125）。
func normalizeCapabilityPorts(value any) []any {
	rawList, ok := value.([]any)
	if !ok {
		return []any{}
	}
	normalized := []any{}
	for _, raw := range rawList {
		rawDict, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		name := pyStrip(stringOrEmpty(rawDict["name"]))
		portType := pyStrip(stringOrEmpty(rawDict["type"]))
		if name == "" || portType == "" {
			continue
		}
		item := map[string]any{"name": name, "type": portType}
		if required, ok := rawDict["required"].(bool); ok {
			item["required"] = required
		}
		description := pyStrip(stringOrEmpty(rawDict["description"]))
		if description != "" {
			item["description"] = description
		}
		normalized = append(normalized, item)
	}
	return normalized
}

// edgeKeyOf 边 dict → 三元组键（对齐 distill.py:182）。
func edgeKeyOf(edge map[string]any) edgeKey {
	relation := stringOrEmpty(edge["relation"])
	if relation == "" {
		relation = string(CanFeed)
	}
	return edgeKey{
		Source:   stringOrEmpty(edge["source"]),
		Target:   stringOrEmpty(edge["target"]),
		Relation: relation,
	}
}

// hasCycle 有向图判环（对齐 distill.py:279 内嵌 has_cycle）。
func hasCycle(edgeList []edgeKey) bool {
	graph := map[string][]string{}
	for _, edge := range edgeList {
		graph[edge.Source] = append(graph[edge.Source], edge.Target)
	}
	visited := map[string]struct{}{}
	stack := map[string]struct{}{}
	var visit func(node string) bool
	visit = func(node string) bool {
		if _, inStack := stack[node]; inStack {
			return true
		}
		if _, isVisited := visited[node]; isVisited {
			return false
		}
		visited[node] = struct{}{}
		stack[node] = struct{}{}
		for _, next := range graph[node] {
			if visit(next) {
				return true
			}
		}
		delete(stack, node)
		return false
	}
	nodes := make([]string, 0, len(graph))
	for node := range graph {
		nodes = append(nodes, node)
	}
	for _, node := range nodes {
		if visit(node) {
			return true
		}
	}
	return false
}

// onCycle 边是否位于有向环上：删除后 target 仍可达 source（对齐 distill.py:301）。
func onCycle(edge edgeKey, edgeList []edgeKey) bool {
	graph := map[string][]string{}
	for _, item := range edgeList {
		if item == edge {
			continue
		}
		graph[item.Source] = append(graph[item.Source], item.Target)
	}
	reachable := map[string]struct{}{}
	pending := []string{edge.Target}
	for len(pending) > 0 {
		node := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if _, seen := reachable[node]; seen {
			continue
		}
		reachable[node] = struct{}{}
		pending = append(pending, graph[node]...)
	}
	_, sourceReachable := reachable[edge.Source]
	return sourceReachable
}

// buildSkillPack 组合结构组装（对齐 distill.py:333）。
func buildSkillPack(
	memberIDs []string,
	nodeMetadata map[string]map[string]any,
	edges []edgeKey,
	stats map[edgeKey]*EdgeStats,
) map[string]any {
	packEdges := []any{}
	for _, edge := range sortedEdgeKeys(edges) {
		stat := stats[edge]
		if stat == nil {
			stat = &EdgeStats{}
		}
		packEdges = append(packEdges, map[string]any{
			"source":   edge.Source,
			"target":   edge.Target,
			"relation": edge.Relation,
			"metadata": map[string]any{
				"support":      stat.Support,
				"success_rate": pyRound4(stat.SuccessRate()),
			},
		})
	}
	nodes := map[string]any{}
	for _, memberID := range memberIDs {
		metadata := nodeMetadata[memberID]
		if metadata == nil {
			metadata = map[string]any{}
		}
		nodes[memberID] = map[string]any{
			"label":    "capability",
			"metadata": metadata,
		}
	}
	return map[string]any{
		"type":        SkillPackType,
		"direction":   EdgeDirection,
		"nodes":       nodes,
		"edges":       packEdges,
		"loop_guards": loopGuardsEmpty,
	}
}

// ──────────────────────────── 排序/集合助手 ────────────────────────────

// sortedEdgeKeys 边键排序副本。
func sortedEdgeKeys(edges []edgeKey) []edgeKey {
	sortedEdges := append([]edgeKey{}, edges...)
	sort.Slice(sortedEdges, func(i, j int) bool { return edgeKeyLess(sortedEdges[i], sortedEdges[j]) })
	return sortedEdges
}

// sortedEdgeKeysFromSet 集合→排序切片（对齐 sorted(success_edge_keys)）。
func sortedEdgeKeysFromSet(set map[edgeKey]struct{}) []edgeKey {
	edges := make([]edgeKey, 0, len(set))
	for edge := range set {
		edges = append(edges, edge)
	}
	return sortedEdgeKeys(edges)
}

// sortedStringsFromSet 字符串集合→排序切片。
func sortedStringsFromSet(set map[string]struct{}) []string {
	items := make([]string, 0, len(set))
	for item := range set {
		items = append(items, item)
	}
	sort.Strings(items)
	return items
}

// edgeKeyLess 三元组字典序（对齐 Python 元组排序）。
func edgeKeyLess(a, b edgeKey) bool {
	if a.Source != b.Source {
		return a.Source < b.Source
	}
	if a.Target != b.Target {
		return a.Target < b.Target
	}
	return a.Relation < b.Relation
}

// edgeSupport 边支持数（缺省 0）。
func edgeSupport(edge edgeKey, stats map[edgeKey]*EdgeStats) int {
	if stat, exists := stats[edge]; exists {
		return stat.Support
	}
	return 0
}

// removeEdge 移除首个相等边。
func removeEdge(edges []edgeKey, target edgeKey) []edgeKey {
	for i, edge := range edges {
		if edge == target {
			return append(append([]edgeKey{}, edges[:i]...), edges[i+1:]...)
		}
	}
	return edges
}

// asAnySlice any→[]any（nil 安全）。
func asAnySlice(value any) []any {
	slice, _ := value.([]any)
	return slice
}

// toAnySlice []string→[]any。
func toAnySlice(items []string) []any {
	result := make([]any, len(items))
	for i, item := range items {
		result[i] = item
	}
	return result
}

// pyTruthy Python 真值判定（None/0/""/False 为假）。
func pyTruthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case float64:
		return typed != 0
	case int:
		return typed != 0
	default:
		return true
	}
}

// pyBoolOr bool 字段缺省（Python graph.get("directed", True)）。
func pyBoolOr(value any, defaultValue bool) bool {
	if typed, ok := value.(bool); ok {
		return typed
	}
	return defaultValue
}

// orFirst 依次取第一个非空等价值（Python metadata.get(k) or raw.get(label) or "skill"）。
func orFirst(values ...any) any {
	for _, value := range values {
		if !pyFalsyStr(value) {
			return value
		}
	}
	return values[len(values)-1]
}

// pyFalsyStr 字符串语义 falsy。
func pyFalsyStr(value any) bool {
	return stringOrEmpty(value) == ""
}

// floatFromAnyOr any→float64（Python float(x or default)；None/""→default）。
func floatFromAnyOr(value any, defaultValue float64) float64 {
	if value == nil || pyFalsyStr(value) {
		return defaultValue
	}
	return pythonsem.PyFloat(value)
}

// pyRound4 round(x, 4) 等价：Go FormatFloat 与 Python round 同为银行家舍入。
func pyRound4(value float64) float64 {
	text := strconv.FormatFloat(value, 'f', 4, 64)
	parsed, _ := strconv.ParseFloat(text, 64)
	return parsed
}
