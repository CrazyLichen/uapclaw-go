package planning

// fast.go FastOneShotPlanner：LLM 单发出计划（一比一对齐 fast.py）。

import (
	"container/heap"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	corellm "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
	orchestrationlanguage "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/language"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/model"
)

// ──────────────────────────── 常量 ────────────────────────────

// FastPlannerSystemPrompt fast 规划器系统提示词（fast.py:30-62 逐字节拷贝）。
const FastPlannerSystemPrompt = `You receive:
- The user's query.
- Candidate Skills with id, name, and description only.
- Candidate can_feed relationships between those Skills.

Task:
- Select the best Skill execution plan for the query.
- Return the single best plan using the schema below.
- Use only provided skill IDs.
- Prefer provided can_feed edges. Infer a missing relationship only when needed to form
  the plan.
- Give a short reason when explicitly including an inferred edge in can_feed_edges.
- When can_feed_edges is omitted, Symphony infers adjacent step edges during validation.
- Do not judge compatibility from Skill I/O because it is not provided; Symphony handles
  Skill I/O after validating the plan.
- missing_inputs does not describe a Skill I/O schema. Use it only for information the
  user must provide when that need can be determined from the query and Skill
  descriptions.
- Do not invent Skills, inputs, or outputs.
- Prefer the shortest path that satisfies the user's intent.
- When runtime_weight and planner_weight are present, use them only as tie-breakers
  between otherwise relevant relationships. planner_weight already combines static and
  scoped runtime evidence.
- If required information is missing, set status to "needs_input" and list it.
- If no useful plan exists from the candidates, set status to "no_plan".

Schema:
{
  "title": "short plan title",
  "status": "ready | needs_input | no_plan",
  "reason": "why this plan is best",
  "steps": [
    {"skill_id": "skill-a", "reason": "why this step is used"}
  ],
  "can_feed_edges": [
    {"source_id": "skill-a", "target_id": "skill-b", "reason": "why the relationship is needed"}
  ],
  "missing_inputs": [
    {"skill_id": "skill-a", "name": "input name", "type": "unknown", "reason": "why it is needed"}
  ]
}
`

// ──────────────────────────── 结构体 ────────────────────────────

// FastOneShotPlanner 从紧凑图子图请求 LLM 给出单个经验证计划（对齐 fast.py:74）。
type FastOneShotPlanner struct {
	// artifacts 图谱工件
	artifacts *Artifacts
	// model 模型客户端
	model *corellm.Model
	// modelResponseObserver 模型响应观察者
	modelResponseObserver interfaces.ModelResponseObserver
	// minEdgeConfidence 静态边置信度下限
	minEdgeConfidence float64
	// maxDepth 最大搜索深度（≥1）
	maxDepth int
	// language 输出语言
	language string
	// dynamicOverlay 动态覆盖层
	dynamicOverlay map[string]any
	// taskClusterID 任务簇 ID
	taskClusterID string
	// runtimeSummary 运行时评分摘要
	runtimeSummary map[string]any
	// candidateSkillIDs 候选短名单（归一后）
	candidateSkillIDs []string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewFastOneShotPlanner 构造（对齐 fast.py:85 __init__；maxDepth 钳制 ≥1）。
func NewFastOneShotPlanner(
	artifacts *Artifacts,
	modelClient *corellm.Model,
	modelResponseObserver interfaces.ModelResponseObserver,
	minEdgeConfidence float64,
	maxDepth int,
	candidateSkillIDs []string,
	language string,
	dynamicOverlay map[string]any,
	taskClusterID string,
) *FastOneShotPlanner {
	if maxDepth < 1 {
		maxDepth = 1
	}
	overlay := dynamicOverlay
	if overlay == nil {
		overlay = map[string]any{}
	}
	return &FastOneShotPlanner{
		artifacts:             artifacts,
		model:                 modelClient,
		modelResponseObserver: modelResponseObserver,
		minEdgeConfidence:     minEdgeConfidence,
		maxDepth:              maxDepth,
		language:              language,
		dynamicOverlay:        overlay,
		taskClusterID:         taskClusterID,
		runtimeSummary: map[string]any{
			"available":          len(overlayEdgesOf(overlay)) > 0,
			"applied_edges":      0,
			"runtime_only_edges": 0,
		},
		candidateSkillIDs: NormalizeKnownSkillIDs(candidateSkillIDs, knownIDSet(artifacts.SkillByID())),
	}
}

// Plan 出单个经验证计划（对齐 fast.py:103 plan）。
// 模型调用失败返回 error；校验失败按 Python 语义返回 success=false 载荷。
func (p *FastOneShotPlanner) Plan(ctx context.Context, query string) (map[string]any, error) {
	subgraph := p.candidateSubgraph(query)
	promptPayload := map[string]any{
		"query":          query,
		"skills":         subgraph["skills"],
		"can_feed_edges": subgraph["edges"],
	}
	payloadJSON, err := jsonMarshalNoEscape(promptPayload)
	if err != nil {
		return nil, err
	}
	raw, err := model.InvokeJSON(
		ctx,
		p.model,
		FastPlannerSystemPrompt+"\n"+orchestrationlanguage.PlannerLanguageInstruction(p.language),
		payloadJSON,
		nil,
		"Symphony one-shot fast planning",
		p.modelResponseObserver,
	)
	if err != nil {
		return nil, err
	}

	base := map[string]any{
		"query":                   query,
		"language":                p.language,
		"graph_dir":               p.artifacts.GraphDir(),
		"planning_mode":           "one_shot_fast",
		"llm_call_count":          1,
		"candidate_skill_count":   len(subgraph["skills"].([]map[string]any)),
		"candidate_edge_count":    len(subgraph["edges"].([]map[string]any)),
		"dynamic_overlay_used":    subgraph["runtime_summary"].(map[string]any)["applied_edges"] != 0,
		"runtime_scoring_summary": subgraph["runtime_summary"],
	}

	var selection map[string]any
	if unmarshalErr := json.Unmarshal([]byte(raw), &selection); unmarshalErr != nil || selection == nil {
		return fastFailure(base, fmt.Sprintf("Invalid fast planner JSON: %.500s", raw)), nil
	}

	materialized := p.materializeSelection(
		selection,
		toIDSet(subgraph["skill_ids"].([]string)),
		subgraph["edge_by_key"].(map[[2]string]map[string]any),
	)
	if !materialized["valid"].(bool) {
		base["validation"] = materialized
		return fastFailure(base, materialized["detail"].(string)), nil
	}

	plan := materialized["plan"].(map[string]any)
	hasSteps := len(plan["steps"].([]map[string]any)) > 0
	var plans []map[string]any
	if hasSteps {
		plans = []map[string]any{plan}
	} else {
		plans = []map[string]any{}
	}
	validatedCount := 0
	if hasSteps {
		validatedCount = 1
	}
	base["plans"] = plans
	base["recommended_plans"] = plans
	base["ranking_mode"] = "one_shot_fast"
	base["decision"] = map[string]any{
		"mode":            "one_shot_fast",
		"strategy":        "single_llm_selection",
		"validated_count": validatedCount,
		"candidate_count": len(subgraph["skills"].([]map[string]any)),
	}
	base["validation"] = materialized
	if hasSteps {
		base["status"] = orDefault(plan["status"], "no_plan")
		base["reason"] = orDefault(plan["reason"], "")
	} else {
		base["status"] = "no_plan"
		base["reason"] = ""
	}
	return base, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// candidateSubgraph 候选子图分派（对齐 fast.py:170）。
func (p *FastOneShotPlanner) candidateSubgraph(query string) map[string]any {
	_ = query
	if len(p.candidateSkillIDs) > 0 {
		return p.retrievalCandidateSubgraph()
	}
	return p.defaultCandidateSubgraph()
}

// defaultCandidateSubgraph 默认子图（对齐 fast.py:175）。
func (p *FastOneShotPlanner) defaultCandidateSubgraph() map[string]any {
	candidateEdges := p.knownEdges(p.sortedEligibleEdges())
	selected := []string{}
	selectedSet := map[string]bool{}
	for _, edge := range candidateEdges {
		appendSkill(&selected, selectedSet, SkillID(edge["source"]))
		appendSkill(&selected, selectedSet, SkillID(edge["target"]))
	}
	if len(selected) == 0 {
		for _, skill := range p.artifacts.Skills {
			appendSkill(&selected, selectedSet, pyString(skill["id"]))
		}
	}
	return p.subgraphPayload(selected, candidateEdges)
}

// retrievalCandidateSubgraph 检索短名单子图（对齐 fast.py:188）。
func (p *FastOneShotPlanner) retrievalCandidateSubgraph() map[string]any {
	dynamicEdges := p.knownEdges(p.sortedEligibleEdges())
	runtimeSummary := p.runtimeSummary
	dynamicSelected, dynamicCandidates := p.retrievalCandidateSelection(dynamicEdges)
	if len(overlayEdgesOf(p.dynamicOverlay)) == 0 {
		return p.subgraphPayload(dynamicSelected, dynamicCandidates)
	}

	staticEdges := p.knownEdges(
		NewRuntimeEdgeResolver(
			p.artifacts,
			p.minEdgeConfidence,
			p.candidateSkillIDs,
			nil,
			p.taskClusterID,
		).Resolve(),
	)
	staticSelected, staticCandidates := p.retrievalCandidateSelection(staticEdges)

	dynamicByKey := map[[2]string]map[string]any{}
	for _, edge := range dynamicCandidates {
		dynamicByKey[[2]string{SkillID(edge["source"]), SkillID(edge["target"])}] = edge
	}
	candidateEdges := []map[string]any{}
	candidateEdgeKeys := map[[2]string]bool{}
	for _, staticEdge := range staticCandidates {
		key := [2]string{SkillID(staticEdge["source"]), SkillID(staticEdge["target"])}
		preferred, exists := dynamicByKey[key]
		if !exists {
			preferred = staticEdge
		}
		appendCandidateEdge(&candidateEdges, candidateEdgeKeys, preferred)
	}
	for _, dynamicEdge := range dynamicCandidates {
		appendCandidateEdge(&candidateEdges, candidateEdgeKeys, dynamicEdge)
	}

	selected := append([]string{}, staticSelected...)
	selectedSet := map[string]bool{}
	for _, id := range staticSelected {
		selectedSet[id] = true
	}
	for _, id := range dynamicSelected {
		appendSkill(&selected, selectedSet, id)
	}
	p.runtimeSummary = runtimeSummary
	return p.subgraphPayload(selected, candidateEdges)
}

// retrievalCandidateSelection 短名单连通性选择（对齐 fast.py:228；
// 种子间最优有向路径并查集连接 + 孤立种子近邻挂接）。
func (p *FastOneShotPlanner) retrievalCandidateSelection(sortedEdges []map[string]any) ([]string, []map[string]any) {
	edgeByKey := map[[2]string]map[string]any{}
	for _, edge := range sortedEdges {
		edgeByKey[[2]string{SkillID(edge["source"]), SkillID(edge["target"])}] = edge
	}
	seeds := append([]string{}, p.candidateSkillIDs...)
	adjacency := map[string][]string{}
	for key := range edgeByKey {
		adjacency[key[0]] = append(adjacency[key[0]], key[1])
	}
	for sourceID := range adjacency {
		sort.Strings(adjacency[sourceID])
	}

	selected := append([]string{}, seeds...)
	selectedSet := map[string]bool{}
	for _, id := range seeds {
		selectedSet[id] = true
	}
	candidateEdges := []map[string]any{}
	candidateEdgeKeys := map[[2]string]bool{}
	parent := map[string]string{}
	for _, seedID := range seeds {
		parent[seedID] = seedID
	}
	find := func(currentSkillID string) string {
		for parent[currentSkillID] != currentSkillID {
			parent[currentSkillID] = parent[parent[currentSkillID]]
			currentSkillID = parent[currentSkillID]
		}
		return currentSkillID
	}
	union := func(left, right string) {
		leftRoot := find(left)
		rightRoot := find(right)
		if leftRoot != rightRoot {
			parent[rightRoot] = leftRoot
		}
	}

	type connection struct {
		rank       pathRankKey
		leftIndex  int
		rightIndex int
		path       []map[string]any
	}
	connections := []connection{}
	for leftIndex, leftSeed := range seeds {
		for rightIndex := leftIndex + 1; rightIndex < len(seeds); rightIndex++ {
			rightSeed := seeds[rightIndex]
			paths := [][]map[string]any{
				p.bestDirectedPath(leftSeed, rightSeed, adjacency, edgeByKey),
				p.bestDirectedPath(rightSeed, leftSeed, adjacency, edgeByKey),
			}
			var ranked []struct {
				rank pathRankKey
				path []map[string]any
			}
			for _, path := range paths {
				if len(path) > 0 {
					ranked = append(ranked, struct {
						rank pathRankKey
						path []map[string]any
					}{p.pathRank(path), path})
				}
			}
			if len(ranked) > 0 {
				best := ranked[0]
				for _, item := range ranked[1:] {
					if pathRankLess(item.rank, best.rank) {
						best = item
					}
				}
				connections = append(connections, connection{best.rank, leftIndex, rightIndex, best.path})
			}
		}
	}

	seedSet := map[string]bool{}
	for _, id := range seeds {
		seedSet[id] = true
	}
	sort.Slice(connections, func(i, j int) bool {
		return pathRankLess(connections[i].rank, connections[j].rank)
	})
	for _, conn := range connections {
		leftSeed := seeds[conn.leftIndex]
		rightSeed := seeds[conn.rightIndex]
		if find(leftSeed) == find(rightSeed) {
			continue
		}
		for _, edge := range conn.path {
			appendCandidateEdge(&candidateEdges, candidateEdgeKeys, edge)
			appendSkill(&selected, selectedSet, SkillID(edge["source"]))
			appendSkill(&selected, selectedSet, SkillID(edge["target"]))
		}
		pathSeeds := []string{}
		for _, skill := range pathSkillIDs(conn.path) {
			if seedSet[skill] {
				pathSeeds = append(pathSeeds, skill)
			}
		}
		for _, pathSeed := range pathSeeds[1:] {
			union(pathSeeds[0], pathSeed)
		}
	}

	components := map[string][]string{}
	for _, seedID := range seeds {
		root := find(seedID)
		components[root] = append(components[root], seedID)
	}
	neighborOwners := map[string]string{}
	for _, componentSeeds := range components {
		if len(componentSeeds) != 1 {
			continue
		}
		seedID := componentSeeds[0]
		var incoming, outgoing map[string]any
		for _, edge := range sortedEdges {
			if SkillID(edge["target"]) == seedID {
				incoming = edge
				break
			}
		}
		for _, edge := range sortedEdges {
			if SkillID(edge["source"]) == seedID {
				outgoing = edge
				break
			}
		}
		for _, edge := range []map[string]any{incoming, outgoing} {
			if edge == nil {
				continue
			}
			sourceID := SkillID(edge["source"])
			targetID := SkillID(edge["target"])
			neighborID := targetID
			if targetID == seedID {
				neighborID = sourceID
			}
			owner, owned := neighborOwners[neighborID]
			if seedSet[neighborID] || (owned && owner != seedID) {
				continue
			}
			neighborOwners[neighborID] = seedID
			appendCandidateEdge(&candidateEdges, candidateEdgeKeys, edge)
			appendSkill(&selected, selectedSet, sourceID)
			appendSkill(&selected, selectedSet, targetID)
		}
	}
	return selected, candidateEdges
}

// pathRankKey 路径排序键（等价 Python 元组 (len, -min, -sum, edge_ids)）。
type pathRankKey struct {
	length  int
	negMin  float64
	negSum  float64
	edgeIDs [][2]string
}

// pathRankLess 元组序比较。
func pathRankLess(a, b pathRankKey) bool {
	if a.length != b.length {
		return a.length < b.length
	}
	if a.negMin != b.negMin {
		return a.negMin < b.negMin
	}
	if a.negSum != b.negSum {
		return a.negSum < b.negSum
	}
	for i := 0; i < len(a.edgeIDs) && i < len(b.edgeIDs); i++ {
		if a.edgeIDs[i] != b.edgeIDs[i] {
			if a.edgeIDs[i][0] != b.edgeIDs[i][0] {
				return a.edgeIDs[i][0] < b.edgeIDs[i][0]
			}
			return a.edgeIDs[i][1] < b.edgeIDs[i][1]
		}
	}
	return len(a.edgeIDs) < len(b.edgeIDs)
}

// bestDirectedPath 最优有向路径（对齐 fast.py:338；堆序 = (hops, -min, -total, nodes)）。
func (p *FastOneShotPlanner) bestDirectedPath(
	sourceID, targetID string,
	adjacency map[string][]string,
	edgeByKey map[[2]string]map[string]any,
) []map[string]any {
	pq := &pathPriorityQueue{}
	heap.Init(pq)
	heap.Push(pq, &pathQueueItem{hops: 0, negMin: -1.0, negTotal: 0.0, nodes: []string{sourceID}})
	for pq.Len() > 0 {
		item := heap.Pop(pq).(*pathQueueItem)
		currentID := item.nodes[len(item.nodes)-1]
		if currentID == targetID && item.hops > 0 {
			edges := make([]map[string]any, 0, len(item.nodes)-1)
			for index := 0; index < len(item.nodes)-1; index++ {
				edges = append(edges, edgeByKey[[2]string{item.nodes[index], item.nodes[index+1]}])
			}
			return edges
		}
		if item.hops >= p.maxDepth {
			continue
		}
		minimumConfidence := -item.negMin
		totalConfidence := -item.negTotal
		for _, nextID := range adjacency[currentID] {
			if containsString(item.nodes, nextID) {
				continue
			}
			edge, exists := edgeByKey[[2]string{currentID, nextID}]
			if !exists {
				continue
			}
			confidence := EdgeWeight(edge)
			nodes := append(append([]string{}, item.nodes...), nextID)
			heap.Push(pq, &pathQueueItem{
				hops:     item.hops + 1,
				negMin:   -min2(minimumConfidence, confidence),
				negTotal: -(totalConfidence + confidence),
				nodes:    nodes,
			})
		}
	}
	return []map[string]any{}
}

// pathQueueItem 堆项。
type pathQueueItem struct {
	hops     int
	negMin   float64
	negTotal float64
	nodes    []string
}

// pathPriorityQueue 最小堆（等价 Python heapq 元组序）。
type pathPriorityQueue []*pathQueueItem

// Len 返回堆中元素个数（实现 heap.Interface）。
func (q pathPriorityQueue) Len() int { return len(q) }

// Less 按 Python heapq 元组序比较两个堆元素（跳数→最小代价→总代价→节点字典序）。
func (q pathPriorityQueue) Less(i, j int) bool {
	a, b := q[i], q[j]
	if a.hops != b.hops {
		return a.hops < b.hops
	}
	if a.negMin != b.negMin {
		return a.negMin < b.negMin
	}
	if a.negTotal != b.negTotal {
		return a.negTotal < b.negTotal
	}
	for k := 0; k < len(a.nodes) && k < len(b.nodes); k++ {
		if a.nodes[k] != b.nodes[k] {
			return a.nodes[k] < b.nodes[k]
		}
	}
	return len(a.nodes) < len(b.nodes)
}

// Swap 交换堆中两个元素（实现 heap.Interface）。
func (q pathPriorityQueue) Swap(i, j int) { q[i], q[j] = q[j], q[i] }

// Push 向堆中压入一个元素（实现 heap.Interface）。
func (q *pathPriorityQueue) Push(x any) { *q = append(*q, x.(*pathQueueItem)) }

// Pop 弹出堆顶元素（实现 heap.Interface）。
func (q *pathPriorityQueue) Pop() any {
	old := *q
	n := len(old)
	item := old[n-1]
	*q = old[:n-1]
	return item
}

// sortedEligibleEdges 解析排序边并记录摘要（对齐 fast.py:372）。
func (p *FastOneShotPlanner) sortedEligibleEdges() []map[string]any {
	resolver := NewRuntimeEdgeResolver(
		p.artifacts,
		p.minEdgeConfidence,
		p.candidateSkillIDs,
		p.dynamicOverlay,
		p.taskClusterID,
	)
	output := resolver.Resolve()
	p.runtimeSummary = resolver.Summary()
	return output
}

// edgeRankScore 边排序分（对齐 fast.py:389）。
func edgeRankScore(edge map[string]any) float64 {
	return EdgeWeight(edge)
}

// subgraphPayload 子图载荷（对齐 fast.py:393）。
func (p *FastOneShotPlanner) subgraphPayload(selected []string, candidateEdges []map[string]any) map[string]any {
	skillByID := p.artifacts.SkillByID()
	skillPayloads := make([]map[string]any, 0, len(selected))
	for _, currentSkillID := range selected {
		if skill, exists := skillByID[currentSkillID]; exists {
			skillPayloads = append(skillPayloads, SkillPayload(skill))
		}
	}
	edgePayloads := make([]map[string]any, 0, len(candidateEdges))
	runtimeEdgeCount, runtimeOnlyCount := 0, 0
	for _, edge := range candidateEdges {
		edgePayloads = append(edgePayloads, fastEdgePayload(edge))
		if _, has := edge["runtime_evidence"]; has {
			runtimeEdgeCount++
			if v, exists := edge["runtime_only"]; exists && v == true {
				runtimeOnlyCount++
			}
		}
	}
	edgeByKey := map[[2]string]map[string]any{}
	for _, edge := range candidateEdges {
		edgeByKey[[2]string{SkillID(edge["source"]), SkillID(edge["target"])}] = edge
	}
	runtimeSummary := map[string]any{}
	for key, value := range p.runtimeSummary {
		runtimeSummary[key] = value
	}
	runtimeSummary["available"] = len(overlayEdgesOf(p.dynamicOverlay)) > 0
	runtimeSummary["applied_edges"] = runtimeEdgeCount
	runtimeSummary["runtime_only_edges"] = runtimeOnlyCount
	skillIDs := make([]string, 0, len(skillPayloads))
	for _, payload := range skillPayloads {
		skillIDs = append(skillIDs, pyString(payload["id"]))
	}
	return map[string]any{
		"skills":          skillPayloads,
		"edges":           edgePayloads,
		"skill_ids":       skillIDs,
		"edge_by_key":     edgeByKey,
		"runtime_summary": runtimeSummary,
	}
}

// knownEdges 已知端点去重边（对齐 fast.py:421）。
func (p *FastOneShotPlanner) knownEdges(edges []map[string]any) []map[string]any {
	knownSkillIDs := p.artifacts.SkillByID()
	output := []map[string]any{}
	seen := map[[2]string]bool{}
	for _, edge := range edges {
		key := [2]string{SkillID(edge["source"]), SkillID(edge["target"])}
		if seen[key] {
			continue
		}
		if _, sourceExists := knownSkillIDs[key[0]]; !sourceExists {
			continue
		}
		if _, targetExists := knownSkillIDs[key[1]]; !targetExists {
			continue
		}
		seen[key] = true
		output = append(output, edge)
	}
	return output
}

// appendSkill 去重追加技能（对齐 fast.py:433）。
func appendSkill(output *[]string, seen map[string]bool, currentSkillID string) {
	currentSkillID = strings.TrimSpace(currentSkillID)
	if currentSkillID != "" && !seen[currentSkillID] {
		seen[currentSkillID] = true
		*output = append(*output, currentSkillID)
	}
}

// appendCandidateEdge 去重追加边（对齐 fast.py:439 附近静态方法）。
func appendCandidateEdge(output *[]map[string]any, seen map[[2]string]bool, edge map[string]any) {
	key := [2]string{SkillID(edge["source"]), SkillID(edge["target"])}
	if !seen[key] {
		seen[key] = true
		*output = append(*output, edge)
	}
}

// pathSkillIDs 路径端点序列（对齐 fast.py:449 _path_skill_ids）。
func pathSkillIDs(path []map[string]any) []string {
	if len(path) == 0 {
		return []string{}
	}
	out := []string{SkillID(path[0]["source"])}
	for _, edge := range path {
		out = append(out, SkillID(edge["target"]))
	}
	return out
}

// pathRank 路径排序键（对齐 fast.py:459 _path_rank）。
func (p *FastOneShotPlanner) pathRank(path []map[string]any) pathRankKey {
	edgeIDs := make([][2]string, 0, len(path))
	minScore := 0.0
	totalScore := 0.0
	for index, edge := range path {
		score := edgeRankScore(edge)
		if index == 0 || score < minScore {
			minScore = score
		}
		totalScore += score
		edgeIDs = append(edgeIDs, [2]string{SkillID(edge["source"]), SkillID(edge["target"])})
	}
	if len(path) == 0 {
		minScore = 0
	}
	return pathRankKey{
		length:  len(path),
		negMin:  -minScore,
		negSum:  -totalScore,
		edgeIDs: edgeIDs,
	}
}

// materializeSelection 校验并材料化选择（对齐 fast.py:472 _materialize_selection）。
func (p *FastOneShotPlanner) materializeSelection(
	selection map[string]any,
	candidateSkillIDs map[string]bool,
	candidateEdges map[[2]string]map[string]any,
) map[string]any {
	status := strings.ToLower(strings.TrimSpace(pyString(orDefault(selection["status"], "ready"))))
	if status != "ready" && status != "needs_input" && status != "no_plan" {
		status = "ready"
	}
	stepIDs := normalizeStepIDs(selection["steps"])
	if status == "no_plan" || len(stepIDs) == 0 {
		return map[string]any{
			"valid":  true,
			"detail": "",
			"plan": map[string]any{
				"title":               strings.TrimSpace(pyString(orDefault(selection["title"], orchestrationlanguage.DefaultFastNoPlanTitle(p.language)))),
				"status":              "no_plan",
				"steps":               []map[string]any{},
				"stages":              []map[string]any{},
				"produced_artifacts":  []map[string]any{},
				"missing_inputs":      []map[string]any{},
				"can_feed_edges":      []map[string]any{},
				"reason":              strings.TrimSpace(pyString(selection["reason"])),
				"plan_classification": "invalid",
				"connectivity_trace":  []string{},
			},
		}
	}

	unknownIDs := []string{}
	for _, currentSkillID := range stepIDs {
		if !candidateSkillIDs[currentSkillID] {
			unknownIDs = append(unknownIDs, currentSkillID)
		}
	}
	if len(unknownIDs) > 0 {
		return map[string]any{
			"valid":  false,
			"detail": fmt.Sprintf("Fast planner selected unknown skill IDs: %s", pyListRepr(unknownIDs)),
		}
	}
	skillByID := p.artifacts.SkillByID()

	// 对齐 fast.py:489：selection.get("can_feed_edges") or [] —— nil 回空列表
	rawEdges := selection["can_feed_edges"]
	if rawEdges == nil {
		rawEdges = []any{}
	}
	selectedEdgesResult := normalizeSelectedEdges(rawEdges)
	selectedEdges := selectedEdgesResult.edges
	if len(selectedEdgesResult.invalid) > 0 {
		return map[string]any{
			"valid":  false,
			"detail": fmt.Sprintf("Fast planner returned malformed can_feed edges: %s", pyAnyListRepr(selectedEdgesResult.invalid)),
		}
	}
	if len(selectedEdgesResult.duplicates) > 0 {
		return map[string]any{
			"valid":  false,
			"detail": fmt.Sprintf("Fast planner returned duplicate can_feed edges: %s", pyTupleListRepr(selectedEdgesResult.duplicates)),
		}
	}
	if len(stepIDs) > 1 && len(selectedEdges) == 0 {
		selectedEdges = make([][2]string, 0, len(stepIDs)-1)
		for index := 0; index < len(stepIDs)-1; index++ {
			selectedEdges = append(selectedEdges, [2]string{stepIDs[index], stepIDs[index+1]})
		}
	}

	stepIDSet := map[string]bool{}
	for _, id := range stepIDs {
		stepIDSet[id] = true
	}
	unknownEdgeEndpoints := [][2]string{}
	for _, edge := range selectedEdges {
		if !stepIDSet[edge[0]] || !stepIDSet[edge[1]] {
			unknownEdgeEndpoints = append(unknownEdgeEndpoints, edge)
		}
	}
	if len(unknownEdgeEndpoints) > 0 {
		return map[string]any{
			"valid":  false,
			"detail": fmt.Sprintf("Fast planner selected edges outside plan steps: %s", pyTupleListRepr(unknownEdgeEndpoints)),
		}
	}
	order := map[string]int{}
	for index, id := range stepIDs {
		order[id] = index
	}
	backwardEdges := [][2]string{}
	for _, edge := range selectedEdges {
		sourceOrder, sourceExists := order[edge[0]]
		targetOrder, targetExists := order[edge[1]]
		if !sourceExists {
			sourceOrder = -1
		}
		if !targetExists {
			targetOrder = -1
		}
		if sourceOrder >= targetOrder {
			backwardEdges = append(backwardEdges, edge)
		}
	}
	if len(backwardEdges) > 0 {
		return map[string]any{
			"valid":  false,
			"detail": fmt.Sprintf("Fast planner selected edges that violate step order: %s", pyTupleListRepr(backwardEdges)),
		}
	}

	missingInputs := normalizeMissingInputs(selection["missing_inputs"], stepIDSet)
	missingBySkill := map[string][]map[string]any{}
	for _, item := range missingInputs {
		skillIDKey := pyString(item["skill_id"])
		missingBySkill[skillIDKey] = append(missingBySkill[skillIDKey], item)
	}

	steps := make([]map[string]any, 0, len(stepIDs))
	producedArtifacts := []map[string]any{}
	for index, currentSkillID := range stepIDs {
		skill := skillByID[currentSkillID]
		outputs, _ := skill["outputs"].([]any)
		for _, item := range outputs {
			m, isMap := item.(map[string]any)
			if !isMap || pyString(m["name"]) == "" {
				continue
			}
			producedArtifacts = append(producedArtifacts, map[string]any{
				"name":   m["name"],
				"type":   orDefault(m["type"], "unknown"),
				"source": "skill_output",
			})
		}
		steps = append(steps, map[string]any{
			"step":            index + 1,
			"skill_id":        currentSkillID,
			"capability_type": pyString(orDefault(firstNonNilValue(skill["type"], skill["capability_type"]), "skill")),
			"name":            pyString(orDefault(skill["name"], currentSkillID)),
			"inputs":          anySliceOfAny(skill["inputs"]),
			"outputs":         anySliceOfAny(skill["outputs"]),
			"missing_inputs":  orDefault(missingBySkill[currentSkillID], []map[string]any{}),
			"filled_inputs":   []map[string]any{},
			"reason":          stepReason(selection["steps"], currentSkillID),
		})
	}

	edgeItems := []map[string]any{}
	hasInferredEdges := false
	for _, edge := range selectedEdges {
		if candidateEdge, exists := candidateEdges[edge]; exists {
			edgeItems = append(edgeItems, EdgePlanItem(candidateEdge))
			continue
		}
		hasInferredEdges = true
		edgeItems = append(edgeItems, inferredEdgePlanItem(edge, selectedEdgesResult.reasons[edge]))
	}
	planStatus := "ready"
	if len(missingInputs) > 0 {
		planStatus = "needs_input"
	}
	connectivityTrace := []string{}
	if hasInferredEdges {
		connectivityTrace = []string{"can_feed", "fast_llm_inferred"}
	} else if len(edgeItems) > 0 {
		connectivityTrace = []string{"can_feed"}
	}
	classification := "executable"
	if planStatus != "ready" {
		classification = "structurally_valid_but_incomplete"
	}
	return map[string]any{
		"valid":  true,
		"detail": "",
		"plan": map[string]any{
			"title":               strings.TrimSpace(pyString(orDefault(selection["title"], "Symphony fast plan"))),
			"status":              planStatus,
			"steps":               steps,
			"stages":              fastStages(steps),
			"produced_artifacts":  producedArtifacts,
			"missing_inputs":      missingInputs,
			"can_feed_edges":      edgeItems,
			"reason":              strings.TrimSpace(pyString(selection["reason"])),
			"plan_classification": classification,
			"connectivity_trace":  connectivityTrace,
			"source":              "one_shot_fast",
		},
	}
}

// fastFailure 失败载荷（对齐 fast.py:617 _failure）。
func fastFailure(base map[string]any, detail string) map[string]any {
	payload := map[string]any{}
	for key, value := range base {
		payload[key] = value
	}
	payload["success"] = false
	payload["detail"] = detail
	payload["plans"] = []map[string]any{}
	payload["recommended_plans"] = []map[string]any{}
	payload["ranking_mode"] = "one_shot_fast_failed"
	payload["validation"] = map[string]any{"valid": false, "detail": detail}
	return payload
}

// fastEdgePayload 边载荷（对齐 fast.py:638）。
func fastEdgePayload(edge map[string]any) map[string]any {
	payload := map[string]any{
		"source_id": SkillID(edge["source"]),
		"target_id": SkillID(edge["target"]),
	}
	if _, has := edge["runtime_evidence"]; has {
		if m, isMap := edge["runtime_evidence"].(map[string]any); isMap {
			payload["runtime_weight"] = edge["runtime_weight"]
			payload["planner_weight"] = edge["effective_weight"]
			payload["runtime_only"] = pyBool(edge["runtime_only"], false)
			_ = m
		}
	}
	return payload
}

// inferredEdgePlanItem 推断边投影（对齐 fast.py:654）。
func inferredEdgePlanItem(edge [2]string, reason string) map[string]any {
	reasons := []any{}
	if reason != "" {
		reasons = append(reasons, reason)
	}
	return map[string]any{
		"source_id":      edge[0],
		"target_id":      edge[1],
		"confidence":     nil,
		"method":         "fast_llm_inferred",
		"port_mappings":  []any{},
		"source_outputs": []any{},
		"target_inputs":  []any{},
		"reasons":        reasons,
		"reason":         reason,
	}
}

// normalizeStepIDs 归一步骤 ID（对齐 fast.py:671）。
func normalizeStepIDs(rawSteps any) []string {
	items, isList := rawSteps.([]any)
	if !isList {
		return []string{}
	}
	output := []string{}
	for _, item := range items {
		var skillValue any
		if m, isMap := item.(map[string]any); isMap {
			skillValue = m["skill_id"]
		} else {
			skillValue = item
		}
		currentSkillID := strings.TrimSpace(SkillID(skillValue))
		if currentSkillID != "" && !containsString(output, currentSkillID) {
			output = append(output, currentSkillID)
		}
	}
	return output
}

// selectedEdgesResult 归一选择边结果。
type selectedEdgesResult struct {
	edges      [][2]string
	invalid    []any
	duplicates [][2]string
	reasons    map[[2]string]string
}

// normalizeSelectedEdges 归一选择边（对齐 fast.py:682）。
func normalizeSelectedEdges(rawEdges any) selectedEdgesResult {
	items, isList := rawEdges.([]any)
	if !isList {
		return selectedEdgesResult{invalid: []any{rawEdges}, reasons: map[[2]string]string{}}
	}
	result := selectedEdgesResult{reasons: map[[2]string]string{}}
	for _, item := range items {
		m, isMap := item.(map[string]any)
		if !isMap {
			result.invalid = append(result.invalid, item)
			continue
		}
		source := strings.TrimSpace(SkillID(firstNonNilValue(m["source_id"], m["source"])))
		target := strings.TrimSpace(SkillID(firstNonNilValue(m["target_id"], m["target"])))
		if source == "" || target == "" {
			result.invalid = append(result.invalid, item)
			continue
		}
		if source == target {
			continue
		}
		edge := [2]string{source, target}
		if containsEdge(result.edges, edge) {
			result.duplicates = append(result.duplicates, edge)
			continue
		}
		result.edges = append(result.edges, edge)
		result.reasons[edge] = strings.TrimSpace(pyString(m["reason"]))
	}
	return result
}

// normalizeMissingInputs 归一缺失输入（对齐 fast.py:719）。
func normalizeMissingInputs(rawItems any, stepIDs map[string]bool) []map[string]any {
	items, isList := rawItems.([]any)
	if !isList {
		return []map[string]any{}
	}
	output := []map[string]any{}
	for _, item := range items {
		m, isMap := item.(map[string]any)
		if !isMap {
			continue
		}
		currentSkillID := strings.TrimSpace(SkillID(m["skill_id"]))
		if currentSkillID != "" && !stepIDs[currentSkillID] {
			continue
		}
		normalized := map[string]any{
			"skill_id": currentSkillID,
			"name":     pyString(orDefault(m["name"], "unknown")),
			"type":     pyString(orDefault(m["type"], "unknown")),
		}
		reason := strings.TrimSpace(pyString(m["reason"]))
		if reason != "" {
			normalized["reason"] = reason
		}
		output = append(output, normalized)
	}
	return output
}

// stepReason 步骤理由（对齐 fast.py:744）。
func stepReason(rawSteps any, targetSkillID string) string {
	items, isList := rawSteps.([]any)
	if !isList {
		return ""
	}
	for _, item := range items {
		m, isMap := item.(map[string]any)
		if isMap && SkillID(m["skill_id"]) == targetSkillID {
			return strings.TrimSpace(pyString(m["reason"]))
		}
	}
	return ""
}

// fastStages 单步一层 stages（对齐 fast.py:604）。
func fastStages(steps []map[string]any) []map[string]any {
	stages := make([]map[string]any, 0, len(steps))
	for index, step := range steps {
		stages = append(stages, map[string]any{"stage": index + 1, "skills": []map[string]any{step}})
	}
	return stages
}
