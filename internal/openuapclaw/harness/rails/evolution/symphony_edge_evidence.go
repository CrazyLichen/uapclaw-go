// symphony_edge_evidence.go 边候选构建（从 trace 证据构建有界 Symphony Skill 边候选）。
// 一比一对齐 openjiuwen/harness/rails/evolution/symphony_edge_evidence.py（583 行）。

package evolution

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
)

// ──────────────────────────── 结构体 ────────────────────────────

// SymphonyInterruptContinuation 一条精确相邻的中断恢复边界。
// Python: symphony_edge_evidence.py:38。
type SymphonyInterruptContinuation struct {
	// SourceTraceID 恢复前轨迹
	SourceTraceID string
	// TargetTraceID 恢复后轨迹
	TargetTraceID string
	// ContinuityIndex 轨迹段序号
	ContinuityIndex int
	// SourceSegmentIndex 前段序号
	SourceSegmentIndex int
	// TargetSegmentIndex 后段序号（= 前段 + 1）
	TargetSegmentIndex int
	// TraceIDs 全部轨迹段标识
	TraceIDs []string
}

// SymphonyEdgeCandidate 一条面向有界模型评估的出现级有向对。
// Python: symphony_edge_evidence.py:50。
type SymphonyEdgeCandidate struct {
	// CandidateID 候选标识
	CandidateID string
	// SourceFragment 源片段
	SourceFragment SymphonyExecutionFragment
	// TargetFragment 目标片段
	TargetFragment SymphonyExecutionFragment
	// EvidenceRefs 证据引用（trace#span=span）
	EvidenceRefs []string
	// CandidateReasons 候选理由（按优先级排序）
	CandidateReasons []string
	// InterruptContinuation 中断续跑标记（可为 nil）
	InterruptContinuation *SymphonyInterruptContinuation
}

// SymphonyEdgeDecision 一条候选的 fail-closed 或模型产生决策。
// Python: symphony_edge_evidence.py:62。
type SymphonyEdgeDecision struct {
	// CandidateID 候选标识
	CandidateID string
	// SourceFragmentID 源片段标识
	SourceFragmentID string
	// TargetFragmentID 目标片段标识
	TargetFragmentID string
	// Status 边状态
	Status string
	// Reason 理由
	Reason string
	// EvidenceRefs 证据引用
	EvidenceRefs []string
	// EvidenceMethod 证据方法
	EvidenceMethod string
	// EvidenceStrength 证据强度
	EvidenceStrength string
}

// candidateParts 候选组装中间态（Python: _CandidateParts）。
type candidateParts struct {
	// source 源片段
	source SymphonyExecutionFragment
	// target 目标片段
	target SymphonyExecutionFragment
	// reasons 理由集
	reasons map[string]struct{}
	// evidenceRefs 证据引用集
	evidenceRefs map[string]struct{}
	// interruptContinuation 中断续跑标记
	interruptContinuation *SymphonyInterruptContinuation
}

// spanIndex 跨段 span 索引（Python: _SpanIndex）。
type spanIndex struct {
	// spans (continuity, trace, span) → span
	spans map[spanIndexKey]trajectory.Span
}

// spanIndexKey span 索引键。
type spanIndexKey struct {
	// continuityIndex 段序号
	continuityIndex int
	// traceID 轨迹标识
	traceID string
	// spanID span 标识
	spanID string
}

// fragmentOrderKey 片段排序键（对齐 Python _fragment_sort_key 元组）。
type fragmentOrderKey struct {
	// continuityIndex 段序号
	continuityIndex int
	// traceID 轨迹标识
	traceID string
	// sortKey 锚 span 稳定序键
	sortKey trajectory.SpanSortKey
	// fragmentID 片段标识
	fragmentID string
}

// branchKey 分支键（对齐 Python (continuity, trace, branch_span) 元组）。
type branchKey struct {
	// continuityIndex 段序号
	continuityIndex int
	// traceID 轨迹标识
	traceID string
	// branchSpanID 分支 span 标识
	branchSpanID string
}

// plannedPairKey 计划边去重键（source_id, target_id）。
type plannedPairKey struct {
	// sourceID 源节点 ID
	sourceID string
	// targetID 目标节点 ID
	targetID string
}

// usedTargetKey 已用目标去重键（branch, source_id, target_id）。
type usedTargetKey struct {
	// branch 分支键
	branch branchKey
	// sourceID 源节点 ID
	sourceID string
	// targetID 目标节点 ID
	targetID string
}

// segmentKey (continuity, trace) 段键。
type segmentKey struct {
	// continuityIndex 段序号
	continuityIndex int
	// traceID 轨迹标识
	traceID string
}

// interruptBoundaryKey 中断边界去重键。
type interruptBoundaryKey struct {
	// continuityIndex 段序号
	continuityIndex int
	// sourceTraceID 前轨迹
	sourceTraceID string
	// targetTraceID 后轨迹
	targetTraceID string
}

// ──────────────────────────── 枚举 ────────────────────────────

// 边状态枚举（Python: EdgeStatus Literal）。
const (
	// EdgeStatusSuccess 成功
	EdgeStatusSuccess = "success"
	// EdgeStatusFailure 失败
	EdgeStatusFailure = "failure"
	// EdgeStatusNoRelation 无依赖关系
	EdgeStatusNoRelation = "no_relation"
	// EdgeStatusInsufficientEvidence 证据不足
	EdgeStatusInsufficientEvidence = "insufficient_evidence"
)

// 证据方法/强度枚举（Python: EvidenceMethod/EvidenceStrength Literal）。
const (
	// EvidenceMethodDeterministic 确定性
	EvidenceMethodDeterministic = "deterministic"
	// EvidenceMethodModelAssisted 模型辅助
	EvidenceMethodModelAssisted = "model_assisted"
	// EvidenceStrengthStrong 强
	EvidenceStrengthStrong = "strong"
	// EvidenceStrengthLow 弱
	EvidenceStrengthLow = "low"
	// EvidenceStrengthNone 无
	EvidenceStrengthNone = "none"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// plannedReason 计划边理由
	plannedReason = "planned"
	// observedOrderReason 观测顺序理由
	observedOrderReason = "observed_order"
	// interruptContinuationReason 中断续跑理由
	interruptContinuationReason = "interrupt_continuation"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// reasonOrder 理由优先级表（Python: _REASON_ORDER）。
var reasonOrder = map[string]int{
	interruptContinuationReason: 0,
	plannedReason:               1,
	observedOrderReason:         2,
}

// ──────────────────────────── 导出函数 ────────────────────────────

// BuildSymphonyEdgeCandidates 构建计划式或观测顺序的 Skill 边候选。
// Python: build_symphony_edge_candidates。
// ready 计划图是排他性候选先验；无计划图时观测的 Skill 顺序以
// edgeSearchMaxDepth 约束模型搜索空间。两条路径都不产生已决边。
// maxCandidates < 0 表示不限（Python None）。
func BuildSymphonyEdgeCandidates(
	fragments []SymphonyExecutionFragment,
	continuities []SymphonyContinuity,
	plannedGraph map[string]any,
	edgeSearchMaxDepth int,
	maxCandidates int,
	interruptContinuations []SymphonyInterruptContinuation,
) []SymphonyEdgeCandidate {
	if maxCandidates == 0 {
		return nil
	}
	unlimited := maxCandidates < 0
	index := indexSpans(continuities)
	orderedFragments := []SymphonyExecutionFragment{}
	for _, fragment := range orderedValidFragments(fragments, index) {
		if fragment.CapabilityType == "skill" {
			orderedFragments = append(orderedFragments, fragment)
		}
	}
	parts := map[[2]string]*candidateParts{}
	byBranch := map[branchKey][]SymphonyExecutionFragment{}
	for _, fragment := range orderedFragments {
		key := branchKey{fragment.ContinuityIndex, fragment.TraceID, fragment.BranchSpanID}
		byBranch[key] = append(byBranch[key], fragment)
	}

	if isReadyDirectedPlan(plannedGraph) {
		addInterruptContinuationCandidates(parts, orderedFragments, plannedGraph, index, interruptContinuations, maxCandidates, unlimited)
		if unlimited || len(parts) < maxCandidates {
			addPlannedCandidates(parts, byBranch, plannedGraph, index, maxCandidates, unlimited)
		}
	} else {
		depth := edgeSearchMaxDepth
		if depth < 0 {
			depth = 0
		}
		addObservedOrderCandidates(parts, byBranch, index, depth, maxCandidates, unlimited)
	}
	return finalizeCandidates(parts, index)
}

// BuildModelEdgeDecisions 返回 fail-closed 初始决策；仅评估器可解析它们。
// Python: build_model_edge_decisions。
func BuildModelEdgeDecisions(candidates []SymphonyEdgeCandidate) []SymphonyEdgeDecision {
	decisions := make([]SymphonyEdgeDecision, 0, len(candidates))
	for _, candidate := range candidates {
		decisions = append(decisions, SymphonyEdgeDecision{
			CandidateID:      candidate.CandidateID,
			SourceFragmentID: candidate.SourceFragment.FragmentID,
			TargetFragmentID: candidate.TargetFragment.FragmentID,
			Status:           EdgeStatusInsufficientEvidence,
			Reason:           "awaiting_model_evidence",
			EvidenceRefs:     nil,
			EvidenceMethod:   EvidenceMethodDeterministic,
			EvidenceStrength: EvidenceStrengthNone,
		})
	}
	return decisions
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// finalizeCandidates 组装最终候选（Python: _finalize_candidates）。
func finalizeCandidates(parts map[[2]string]*candidateParts, index *spanIndex) []SymphonyEdgeCandidate {
	candidates := []SymphonyEdgeCandidate{}
	for _, item := range parts {
		addAnchorRefs(item, index)
		evidenceRefs := make([]string, 0, len(item.evidenceRefs))
		for ref := range item.evidenceRefs {
			evidenceRefs = append(evidenceRefs, ref)
		}
		sort.Strings(evidenceRefs)
		reasons := make([]string, 0, len(item.reasons))
		for reason := range item.reasons {
			reasons = append(reasons, reason)
		}
		sort.SliceStable(reasons, func(i, j int) bool {
			left, right := reasons[i], reasons[j]
			if reasonOrder[left] != reasonOrder[right] {
				return reasonOrder[left] < reasonOrder[right]
			}
			return left < right
		})
		candidateID := candidateIDOf(item.source, item.target)
		reasonsCopy := append([]string{}, reasons...)
		candidates = append(candidates, SymphonyEdgeCandidate{
			CandidateID:           candidateID,
			SourceFragment:        item.source,
			TargetFragment:        item.target,
			EvidenceRefs:          evidenceRefs,
			CandidateReasons:      reasonsCopy,
			InterruptContinuation: item.interruptContinuation,
		})
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		leftOrder, _ := reasonOrder[candidates[i].CandidateReasons[0]]
		rightOrder, _ := reasonOrder[candidates[j].CandidateReasons[0]]
		if leftOrder != rightOrder {
			return leftOrder < rightOrder
		}
		return compareCandidateKeys(candidates[i], candidates[j], index) < 0
	})
	return candidates
}

// addCandidate 登记一条候选（Python: _add_candidate）。
// 返回 true 表示迭代方应停止。
func addCandidate(
	parts map[[2]string]*candidateParts,
	source, target SymphonyExecutionFragment,
	reason string,
	evidenceRefs []string,
	interruptContinuation *SymphonyInterruptContinuation,
	maxCandidates int,
	unlimited bool,
) bool {
	key := [2]string{source.FragmentID, target.FragmentID}
	if source.FragmentID == target.FragmentID {
		return false
	}
	if _, exists := parts[key]; !exists && !unlimited && len(parts) >= maxCandidates {
		return true
	}
	item := candidatePartsOf(parts, source, target)
	item.reasons[reason] = struct{}{}
	for _, ref := range evidenceRefs {
		item.evidenceRefs[ref] = struct{}{}
	}
	if interruptContinuation != nil {
		item.interruptContinuation = interruptContinuation
	}
	return !unlimited && len(parts) >= maxCandidates
}

// addInterruptContinuationCandidates 只添加跨交互恢复的精确计划 Skill 边。
// Python: _add_interrupt_continuation_candidates。
func addInterruptContinuationCandidates(
	parts map[[2]string]*candidateParts,
	fragments []SymphonyExecutionFragment,
	plannedGraph map[string]any,
	index *spanIndex,
	continuations []SymphonyInterruptContinuation,
	maxCandidates int,
	unlimited bool,
) {
	if !isReadyDirectedPlan(plannedGraph) {
		return
	}
	nodes, graph := plannedParts(plannedGraph)
	rawEdges, isList := graph["edges"].([]any)
	if !isList {
		return
	}
	validContinuations := validInterruptContinuations(continuations)
	if len(validContinuations) == 0 {
		return
	}
	bySegment := map[segmentKey][]SymphonyExecutionFragment{}
	for _, fragment := range fragments {
		if fragment.CapabilityType == "skill" {
			key := segmentKey{fragment.ContinuityIndex, fragment.TraceID}
			bySegment[key] = append(bySegment[key], fragment)
		}
	}
	for _, segment := range bySegment {
		sort.SliceStable(segment, func(i, j int) bool {
			return compareFragmentOrderKeys(
				fragmentOrderKeyOf(segment[i], index),
				fragmentOrderKeyOf(segment[j], index)) < 0
		})
	}

	for _, continuation := range validContinuations {
		if !unlimited && len(parts) >= maxCandidates {
			return
		}
		sourceItems := bySegment[segmentKey{continuation.ContinuityIndex, continuation.SourceTraceID}]
		targetItems := bySegment[segmentKey{continuation.ContinuityIndex, continuation.TargetTraceID}]
		if len(sourceItems) == 0 || len(targetItems) == 0 {
			continue
		}
		for _, rawEdge := range rawEdges {
			edge, isMap := rawEdge.(map[string]any)
			if !isMap {
				continue
			}
			sourceID, targetID := edge["source"], edge["target"]
			sourceKey, sourceOK := nodeKey(nodes, sourceID)
			targetKey, targetOK := nodeKey(nodes, targetID)
			if !sourceOK || !targetOK {
				continue
			}
			sourceMatches := []SymphonyExecutionFragment{}
			for _, fragment := range sourceItems {
				if matchesPlannedNode(fragment, sourceKey, nodes[sourceKey]) {
					sourceMatches = append(sourceMatches, fragment)
				}
			}
			targetMatches := []SymphonyExecutionFragment{}
			for _, fragment := range targetItems {
				if matchesPlannedNode(fragment, targetKey, nodes[targetKey]) {
					targetMatches = append(targetMatches, fragment)
				}
			}
			if len(sourceMatches) == 0 || len(targetMatches) == 0 {
				continue
			}
			sourceBranches := map[string]struct{}{}
			for _, item := range sourceMatches {
				sourceBranches[item.BranchSpanID] = struct{}{}
			}
			targetBranches := map[string]struct{}{}
			for _, item := range targetMatches {
				targetBranches[item.BranchSpanID] = struct{}{}
			}
			if len(sourceBranches) != 1 || len(targetBranches) != 1 {
				continue
			}
			source := sourceMatches[len(sourceMatches)-1]
			target := targetMatches[0]
			continuationCopy := continuation
			if addCandidate(parts, source, target, interruptContinuationReason,
				[]string{evidenceRef(source.TraceID, source.AnchorSpanID), evidenceRef(target.TraceID, target.AnchorSpanID)},
				&continuationCopy, maxCandidates, unlimited) {
				return
			}
		}
	}
}

// validInterruptContinuations 校验并按边界唯一化中断续跑。
// Python: _valid_interrupt_continuations。
func validInterruptContinuations(
	continuations []SymphonyInterruptContinuation,
) []SymphonyInterruptContinuation {
	valid := []SymphonyInterruptContinuation{}
	for _, item := range continuations {
		if isValidInterruptContinuation(item) {
			valid = append(valid, item)
		}
	}
	byBoundary := map[interruptBoundaryKey][]SymphonyInterruptContinuation{}
	for _, item := range valid {
		key := interruptBoundaryKey{item.ContinuityIndex, item.SourceTraceID, item.TargetTraceID}
		byBoundary[key] = append(byBoundary[key], item)
	}
	keys := make([]interruptBoundaryKey, 0, len(byBoundary))
	for key := range byBoundary {
		keys = append(keys, key)
	}
	sort.SliceStable(keys, func(i, j int) bool {
		if keys[i].continuityIndex != keys[j].continuityIndex {
			return keys[i].continuityIndex < keys[j].continuityIndex
		}
		if keys[i].sourceTraceID != keys[j].sourceTraceID {
			return keys[i].sourceTraceID < keys[j].sourceTraceID
		}
		return keys[i].targetTraceID < keys[j].targetTraceID
	})
	result := []SymphonyInterruptContinuation{}
	for _, key := range keys {
		items := byBoundary[key]
		if len(items) == 1 {
			result = append(result, items[0])
		}
	}
	return result
}

// isValidInterruptContinuation 校验单条中断续跑契约。
// Python: _is_valid_interrupt_continuation。
func isValidInterruptContinuation(item SymphonyInterruptContinuation) bool {
	if trimSpaceASCII(item.SourceTraceID) == "" || trimSpaceASCII(item.TargetTraceID) == "" {
		return false
	}
	if item.SourceTraceID == item.TargetTraceID {
		return false
	}
	if item.ContinuityIndex < 0 {
		return false
	}
	if item.SourceSegmentIndex < 0 {
		return false
	}
	if item.TargetSegmentIndex < 0 || item.TargetSegmentIndex != item.SourceSegmentIndex+1 {
		return false
	}
	if len(item.TraceIDs) <= item.TargetSegmentIndex {
		return false
	}
	for _, traceID := range item.TraceIDs {
		if trimSpaceASCII(traceID) == "" {
			return false
		}
	}
	if item.TraceIDs[item.SourceSegmentIndex] != item.SourceTraceID {
		return false
	}
	return item.TraceIDs[item.TargetSegmentIndex] == item.TargetTraceID
}

// isReadyDirectedPlan 判断是否 ready 有向计划图。
// Python: _is_ready_directed_plan。
func isReadyDirectedPlan(plannedGraph map[string]any) bool {
	nodes, graph := plannedParts(plannedGraph)
	metadata, _ := graph["metadata"].(map[string]any)
	status := ""
	if metadata != nil {
		status = stringText(pyOrEmpty(metadata["status"]))
	}
	directed, _ := graph["directed"].(bool)
	graphType, _ := graph["type"].(string)
	return len(nodes) > 0 && graphType == "planned_graph" && directed && metadata != nil && status == "ready"
}

// addAnchorRefs 补充锚证据引用（Python: _add_anchor_refs）。
func addAnchorRefs(item *candidateParts, index *spanIndex) {
	for _, fragment := range []SymphonyExecutionFragment{item.source, item.target} {
		if index.anchorFor(fragment) != nil {
			item.evidenceRefs[evidenceRef(fragment.TraceID, fragment.AnchorSpanID)] = struct{}{}
		}
	}
}

// plannedParts 拆计划图 (nodes, graph)（Python: _planned_parts）。
func plannedParts(plannedGraph map[string]any) (map[string]any, map[string]any) {
	if plannedGraph == nil {
		return map[string]any{}, map[string]any{}
	}
	graph, ok := plannedGraph["graph"].(map[string]any)
	if !ok {
		return map[string]any{}, map[string]any{}
	}
	nodes, ok := graph["nodes"].(map[string]any)
	if !ok {
		return map[string]any{}, graph
	}
	return nodes, graph
}

// nodeKey 节点键解析（存在性 + 字符串化）。
func nodeKey(nodes map[string]any, nodeID any) (string, bool) {
	if nodeID == nil {
		return "", false
	}
	switch nodeID.(type) {
	case string:
		if _, ok := nodes[nodeID.(string)]; ok {
			return nodeID.(string), true
		}
		return "", false
	default:
		key := stringText(nodeID)
		if _, ok := nodes[key]; ok {
			return key, true
		}
		return "", false
	}
}

// nodeAliases 节点别名集（Python: _node_aliases）。
func nodeAliases(nodeID string, node any) map[string]struct{} {
	aliases := map[string]struct{}{}
	if alias := trimSpaceASCII(nodeID); alias != "" {
		aliases[alias] = struct{}{}
	}
	if nodeMap, ok := node.(map[string]any); ok {
		if alias := trimSpaceASCII(stringText(pyOrEmpty(nodeMap["label"]))); alias != "" {
			aliases[alias] = struct{}{}
		}
		if metadata, ok := nodeMap["metadata"].(map[string]any); ok {
			for _, key := range []string{"name", "capability_name"} {
				if alias := trimSpaceASCII(stringText(pyOrEmpty(metadata[key]))); alias != "" {
					aliases[alias] = struct{}{}
				}
			}
		}
	}
	return aliases
}

// matchesPlannedNode 片段是否匹配计划节点（名字匹配非图 diff）。
// Python: _matches_planned_node。
func matchesPlannedNode(
	fragment SymphonyExecutionFragment,
	nodeID string,
	node any,
) bool {
	if fragment.CapabilityType != "skill" {
		return false
	}
	if fragment.CapabilityName == "" {
		return false
	}
	if _, hit := nodeAliases(nodeID, node)[fragment.CapabilityName]; !hit {
		return false
	}
	plannedType := ""
	if nodeMap, ok := node.(map[string]any); ok {
		if metadata, ok := nodeMap["metadata"].(map[string]any); ok {
			plannedType = trimSpaceASCII(stringText(pyOrEmpty(metadata["type"])))
		}
	}
	return plannedType == "" || plannedType == "skill"
}

// addPlannedCandidates 添加计划边候选（Python: _add_planned_candidates）。
func addPlannedCandidates(
	parts map[[2]string]*candidateParts,
	byBranch map[branchKey][]SymphonyExecutionFragment,
	plannedGraph map[string]any,
	index *spanIndex,
	maxCandidates int,
	unlimited bool,
) bool {
	for _, pair := range iterPlannedPairs(byBranch, plannedGraph, index) {
		if addCandidate(parts, pair.source, pair.target, plannedReason, nil, nil, maxCandidates, unlimited) {
			return true
		}
	}
	return false
}

// iterPlannedPairs 迭代计划边 × 执行片段匹配对。
// Python: _iter_planned_pairs。
func iterPlannedPairs(
	byBranch map[branchKey][]SymphonyExecutionFragment,
	plannedGraph map[string]any,
	index *spanIndex,
) []struct{ source, target SymphonyExecutionFragment } {
	nodes, graph := plannedParts(plannedGraph)
	rawEdges, isList := graph["edges"].([]any)
	if !isList {
		return nil
	}
	specs := map[plannedPairKey][2]string{}
	for _, rawEdge := range rawEdges {
		edge, isMap := rawEdge.(map[string]any)
		if !isMap {
			continue
		}
		sourceID, targetID := edge["source"], edge["target"]
		sourceKey, sourceOK := nodeKey(nodes, sourceID)
		targetKey, targetOK := nodeKey(nodes, targetID)
		if sourceOK && targetOK {
			key := plannedPairKey{sourceKey, targetKey}
			if _, exists := specs[key]; !exists {
				specs[key] = [2]string{sourceKey, targetKey}
			}
		}
	}
	orderedSpecs := []plannedPairKey{}
	for key := range specs {
		orderedSpecs = append(orderedSpecs, key)
	}
	sort.SliceStable(orderedSpecs, func(i, j int) bool {
		if orderedSpecs[i].sourceID != orderedSpecs[j].sourceID {
			return orderedSpecs[i].sourceID < orderedSpecs[j].sourceID
		}
		return orderedSpecs[i].targetID < orderedSpecs[j].targetID
	})
	branchFor := map[string]branchKey{}
	positions := map[string]int{}
	for key, branchFragments := range byBranch {
		for idx, fragment := range branchFragments {
			branchFor[fragment.FragmentID] = key
			positions[fragment.FragmentID] = idx
		}
	}
	usedTargets := map[usedTargetKey]map[string]struct{}{}
	allFragments := []SymphonyExecutionFragment{}
	for _, branchFragments := range byBranch {
		allFragments = append(allFragments, branchFragments...)
	}
	sort.SliceStable(allFragments, func(i, j int) bool {
		return compareFragmentOrderKeys(
			fragmentOrderKeyOf(allFragments[i], index),
			fragmentOrderKeyOf(allFragments[j], index)) < 0
	})
	result := []struct{ source, target SymphonyExecutionFragment }{}
	for _, source := range allFragments {
		branchKeyOfSource := branchFor[source.FragmentID]
		branch := byBranch[branchKeyOfSource]
		selected := map[string]struct{}{}
		for _, spec := range orderedSpecs {
			if !matchesPlannedNode(source, spec.sourceID, nodes[spec.sourceID]) {
				continue
			}
			usedKey := usedTargetKey{branchKeyOfSource, spec.sourceID, spec.targetID}
			sourcePosition, hasSource := positions[source.FragmentID]
			var target *SymphonyExecutionFragment
			for idx := range branch {
				item := branch[idx]
				if _, used := usedTargets[usedKey][item.FragmentID]; used {
					continue
				}
				itemPosition, hasItem := positions[item.FragmentID]
				if !hasSource || !hasItem || itemPosition <= sourcePosition {
					continue
				}
				if item.CapabilityName == source.CapabilityName {
					continue
				}
				if matchesPlannedNode(item, spec.targetID, nodes[spec.targetID]) {
					itemCopy := item
					target = &itemCopy
					break
				}
			}
			if target != nil {
				if usedTargets[usedKey] == nil {
					usedTargets[usedKey] = map[string]struct{}{}
				}
				usedTargets[usedKey][target.FragmentID] = struct{}{}
				selected[target.FragmentID] = struct{}{}
			}
		}
		branchSelected := []SymphonyExecutionFragment{}
		for _, item := range branch {
			if _, ok := selected[item.FragmentID]; ok {
				branchSelected = append(branchSelected, item)
			}
		}
		sort.SliceStable(branchSelected, func(i, j int) bool {
			return compareFragmentOrderKeys(
				fragmentOrderKeyOf(branchSelected[i], index),
				fragmentOrderKeyOf(branchSelected[j], index)) < 0
		})
		for _, target := range branchSelected {
			result = append(result, struct{ source, target SymphonyExecutionFragment }{source, target})
		}
	}
	return result
}

// addObservedOrderCandidates 观测顺序候选（Python: _add_observed_order_candidates）。
func addObservedOrderCandidates(
	parts map[[2]string]*candidateParts,
	byBranch map[branchKey][]SymphonyExecutionFragment,
	index *spanIndex,
	edgeSearchMaxDepth int,
	maxCandidates int,
	unlimited bool,
) bool {
	if edgeSearchMaxDepth <= 0 {
		return false
	}
	allFragments := []SymphonyExecutionFragment{}
	for _, branchFragments := range byBranch {
		allFragments = append(allFragments, branchFragments...)
	}
	sort.SliceStable(allFragments, func(i, j int) bool {
		return compareFragmentOrderKeys(
			fragmentOrderKeyOf(allFragments[i], index),
			fragmentOrderKeyOf(allFragments[j], index)) < 0
	})
	branchFor := map[string]branchKey{}
	positions := map[string]int{}
	for key, branchFragments := range byBranch {
		for idx, fragment := range branchFragments {
			branchFor[fragment.FragmentID] = key
			positions[fragment.FragmentID] = idx
		}
	}
	for _, source := range allFragments {
		branch := byBranch[branchFor[source.FragmentID]]
		sourcePosition := positions[source.FragmentID]
		firstTarget := sourcePosition + 1
		targetLimit := firstTarget + edgeSearchMaxDepth
		for idx := firstTarget; idx < targetLimit && idx < len(branch); idx++ {
			target := branch[idx]
			if source.CapabilityName == target.CapabilityName {
				continue
			}
			if addCandidate(parts, source, target, observedOrderReason, nil, nil, maxCandidates, unlimited) {
				return true
			}
		}
	}
	return false
}

// candidatePartsOf 取或建候选中间态（Python: _candidate_parts）。
func candidatePartsOf(
	parts map[[2]string]*candidateParts,
	source, target SymphonyExecutionFragment,
) *candidateParts {
	key := [2]string{source.FragmentID, target.FragmentID}
	if item, ok := parts[key]; ok {
		return item
	}
	item := &candidateParts{
		source:       source,
		target:       target,
		reasons:      map[string]struct{}{},
		evidenceRefs: map[string]struct{}{},
	}
	parts[key] = item
	return item
}

// candidateIDOf 候选标识（sha256 前 24 hex）。
// Python: _candidate_id。
func candidateIDOf(source, target SymphonyExecutionFragment) string {
	occurrence := fmt.Sprintf("%s\x00%s", source.FragmentID, target.FragmentID)
	digest := sha256.Sum256([]byte(occurrence))
	return fmt.Sprintf("edge-%s", hex.EncodeToString(digest[:])[:24])
}

// candidateOrderKey 候选组合排序键。
func candidateOrderKey(candidate SymphonyEdgeCandidate, index *spanIndex) []fragmentOrderKey {
	return []fragmentOrderKey{
		fragmentOrderKeyOf(candidate.SourceFragment, index),
		fragmentOrderKeyOf(candidate.TargetFragment, index),
	}
}

// compareCandidateOrderKeys 组合键逐项比较。
func compareCandidateOrderKeys(a, b []fragmentOrderKey) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		if cmp := compareFragmentOrderKeys(a[i], b[i]); cmp != 0 {
			return cmp
		}
	}
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	return 0
}

// fragmentOrderKeyOf 片段排序键（Python: _fragment_sort_key）。
func fragmentOrderKeyOf(fragment SymphonyExecutionFragment, index *spanIndex) fragmentOrderKey {
	anchor := index.anchorFor(fragment)
	sortKey := trajectory.SpanSortKey{}
	if anchor != nil {
		sortKey = trajectory.SpanSortKeyOf(anchor)
	}
	return fragmentOrderKey{
		continuityIndex: fragment.ContinuityIndex,
		traceID:         fragment.TraceID,
		sortKey:         sortKey,
		fragmentID:      fragment.FragmentID,
	}
}

// compareFragmentOrderKeys 片段键字典序比较。
func compareFragmentOrderKeys(a, b fragmentOrderKey) int {
	if a.continuityIndex != b.continuityIndex {
		if a.continuityIndex < b.continuityIndex {
			return -1
		}
		return 1
	}
	if a.traceID != b.traceID {
		return stringCompare(a.traceID, b.traceID)
	}
	if cmp := compareSortKeys(a.sortKey, b.sortKey); cmp != 0 {
		return cmp
	}
	return stringCompare(a.fragmentID, b.fragmentID)
}

// orderedValidFragments 去重并按序过滤有锚片段（Python: _ordered_valid_fragments）。
func orderedValidFragments(
	fragments []SymphonyExecutionFragment,
	index *spanIndex,
) []SymphonyExecutionFragment {
	unique := map[string]SymphonyExecutionFragment{}
	order := []string{}
	for _, fragment := range fragments {
		if index.anchorFor(fragment) == nil {
			continue
		}
		if _, exists := unique[fragment.FragmentID]; !exists {
			unique[fragment.FragmentID] = fragment
			order = append(order, fragment.FragmentID)
		}
	}
	result := make([]SymphonyExecutionFragment, 0, len(order))
	for _, id := range order {
		result = append(result, unique[id])
	}
	sort.SliceStable(result, func(i, j int) bool {
		return compareFragmentOrderKeys(
			fragmentOrderKeyOf(result[i], index),
			fragmentOrderKeyOf(result[j], index)) < 0
	})
	return result
}

// indexSpans 跨段 span 索引（首见优先；Python: _index_spans）。
func indexSpans(continuities []SymphonyContinuity) *spanIndex {
	spans := map[spanIndexKey]trajectory.Span{}
	ordered := make([]SymphonyContinuity, len(continuities))
	copy(ordered, continuities)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Index < ordered[j].Index })
	for _, continuity := range ordered {
		if continuity.Trajectory == nil {
			continue
		}
		for _, span := range trajectory.IterSpans(continuity.Trajectory.ToOTLP()) {
			identity := trajectory.SpanIdentityOf(span)
			if identity == nil {
				continue
			}
			key := spanIndexKey{continuity.Index, identity.TraceID, identity.SpanID}
			if _, exists := spans[key]; !exists {
				spans[key] = span
			}
		}
	}
	return &spanIndex{spans: spans}
}

// spanFor 按 (片段, spanID) 取 span。
func (s *spanIndex) spanFor(fragment SymphonyExecutionFragment, spanID string) trajectory.Span {
	if s == nil {
		return nil
	}
	return s.spans[spanIndexKey{fragment.ContinuityIndex, fragment.TraceID, spanID}]
}

// anchorFor 取片段锚 span。
func (s *spanIndex) anchorFor(fragment SymphonyExecutionFragment) trajectory.Span {
	return s.spanFor(fragment, fragment.AnchorSpanID)
}

// evidenceRef 证据引用文本。
// Python: _evidence_ref。
func evidenceRef(traceID, spanID string) string {
	return fmt.Sprintf("%s#span=%s", traceID, spanID)
}

// compareCandidateSortKeys（多值形态）——供 finalize 使用。
func compareCandidateKeys(a, b SymphonyEdgeCandidate, index *spanIndex) int {
	return compareCandidateOrderKeys(candidateOrderKey(a, index), candidateOrderKey(b, index))
}

// trimSpaceASCII 去首尾空白（Python str.strip 等价）。
func trimSpaceASCII(s string) string {
	start, end := 0, len(s)
	for start < end && isASCIISpace(s[start]) {
		start++
	}
	for end > start && isASCIISpace(s[end-1]) {
		end--
	}
	return s[start:end]
}

// isASCIISpace ASCII 空白判定。
func isASCIISpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\v' || b == '\f'
}

// stringCompare 字符串比较。
func stringCompare(a, b string) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}
