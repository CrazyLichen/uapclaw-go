// symphony_execution_graph.go 纯最小点边执行图契约。
// 一比一对齐 openjiuwen/harness/rails/evolution/symphony_execution_graph.py（943 行）。
//
// 本模块刻意在判定观测执行边时不读计划图。能力身份必须来自宿主集成提供的
// invoke-start 快照。rail 调度、汇错误隔离、持久化、重试与修订归属别处。

package evolution

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ──────────────────────────── 结构体 ────────────────────────────

// CapabilityIdentity invoke-start 时冻结的一个不可变能力别名。
// Python: symphony_execution_graph.py:46。
// 运行期校验刻意放在纯图构建器里：畸形提供者记录只丢弃受影响的观测，
// 而不在用户任务路径抛错。
type CapabilityIdentity struct {
	// CapabilityID 能力标识
	CapabilityID string
	// CapabilityType 能力类型（skill/tool/subagent）
	CapabilityType string
	// CapabilityName 能力名
	CapabilityName string
	// Version 版本
	Version string
	// Description 描述
	Description string
	// Inputs 输入端口
	Inputs []map[string]any
	// Outputs 输出端口
	Outputs []map[string]any
}

// CapabilitySnapshotProvider 同步冻结一次调用可见的能力别名。
// Python: CapabilitySnapshotProvider Protocol。
type CapabilitySnapshotProvider interface {
	// SnapshotCapabilities 返回 invoke-start 时可见的不可变身份集。
	SnapshotCapabilities() []CapabilityIdentity
}

// identityIndex 身份别名索引（Python: _IdentityIndex）。
type identityIndex struct {
	// byAlias (type, name|id) → 身份
	byAlias map[[2]string]CapabilityIdentity
	// ambiguousIDs 歧义能力 ID 集
	ambiguousIDs map[string]struct{}
}

// ExecutionGraphParams 执行图构建参数（对齐 Python build 关键字形参）。
type ExecutionGraphParams struct {
	// TraceID 主轨迹标识
	TraceID string
	// Query 原始查询
	Query string
	// Outcome 执行结果（success/failed/partial）
	Outcome string
	// Candidates 边候选
	Candidates []SymphonyEdgeCandidate
	// Decisions 边决策
	Decisions []SymphonyEdgeDecision
	// CapabilitySnapshot 能力快照
	CapabilitySnapshot []CapabilityIdentity
	// Reason 失败/部分原因（可为空）
	Reason string
	// QualityFlags 质量旗标
	QualityFlags []string
	// GraphSnapshot 图谱快照（可为 nil）
	GraphSnapshot map[string]any
	// TraceIds 全部轨迹标识
	TraceIds []string
	// InterruptContinuations 中断续跑
	InterruptContinuations []SymphonyInterruptContinuation
}

// ──────────────────────────── 常量 ────────────────────────────

const (
	// maxJSONDepth JSON 嵌套深度上限
	maxJSONDepth = 128
)

// ──────────────────────────── 全局变量 ────────────────────────────

// capabilityTypes 合法能力类型集。
// Python: _CAPABILITY_TYPES。
var capabilityTypes = map[string]struct{}{"skill": {}, "tool": {}, "subagent": {}}

// outcomes 合法执行结果集。
// Python: _OUTCOMES。
var outcomes = map[string]struct{}{"success": {}, "failed": {}, "partial": {}}

// methodStrength 合法（方法, 强度）组合。
// Python: _METHOD_STRENGTH。
var methodStrength = map[[2]string]struct{}{{"model_assisted", "low"}: {}}

// evidenceRefRe 证据引用格式。
// Python: _EVIDENCE_REF_RE。
var evidenceRefRe = regexp.MustCompile(`^(?P<trace>[^#\s]+)#span=(?P<span>[^#\s]+)$`)

// ──────────────────────────── 导出函数 ────────────────────────────

// BuildSymphonyExecutionGraph 从观测边决策构建确定性 JGF 执行图。
// Python: build_symphony_execution_graph。
// 非法或歧义身份与畸形候选/决策契约 fail-closed：只丢弃依赖它们的观测。
// 非法顶层信封字段返回空映射，因为无法表示合法 JGF 信封。
func BuildSymphonyExecutionGraph(params ExecutionGraphParams) map[string]any {
	normalizedTraceID := validatedTraceID(params.TraceID)
	if normalizedTraceID == "" {
		return map[string]any{}
	}
	if _, ok := outcomes[params.Outcome]; !ok {
		return map[string]any{}
	}
	normalizedReason := nonemptyText(params.Reason)
	if (params.Outcome == "failed" || params.Outcome == "partial") && normalizedReason == "" {
		return map[string]any{}
	}
	normalizedTraceIds := normalizedTraceIds(normalizedTraceID, params.TraceIds)
	if normalizedTraceIds == nil {
		return map[string]any{}
	}

	identityIndex := newIdentityIndex(params.CapabilitySnapshot)
	candidateIndex := uniqueCandidates(params.Candidates)
	decisionIndex := uniqueDecisions(params.Decisions)

	edges := []map[string]any{}
	endpointIdentities := map[string]CapabilityIdentity{}
	validTraceIdSet := map[string]struct{}{}
	for _, id := range normalizedTraceIds {
		validTraceIdSet[id] = struct{}{}
	}
	validContinuations := map[string]struct{}{}
	for _, item := range validInterruptContinuationsForGraph(params.InterruptContinuations) {
		if sliceEqual(item.TraceIDs, normalizedTraceIds[:len(item.TraceIDs)]) {
			validContinuations[continuationKey(item)] = struct{}{}
		}
	}
	intersection := []string{}
	for candidateID := range candidateIndex {
		if _, ok := decisionIndex[candidateID]; ok {
			intersection = append(intersection, candidateID)
		}
	}
	sort.Strings(intersection)
	for _, candidateID := range intersection {
		candidate, okCandidate := candidateIndex[candidateID]
		decision, okDecision := decisionIndex[candidateID]
		if !okCandidate || !okDecision {
			continue
		}
		observation := safeValidatedObservation(validTraceIdSet, validContinuations, candidate, decision, identityIndex)
		if observation == nil {
			continue
		}
		edges = append(edges, observation.edge)
		endpointIdentities[observation.source.CapabilityID] = observation.source
		endpointIdentities[observation.target.CapabilityID] = observation.target
	}

	edges = deduplicateEdges(edges)
	nodes := map[string]any{}
	sortedIDs := make([]string, 0, len(endpointIdentities))
	for capabilityID := range endpointIdentities {
		sortedIDs = append(sortedIDs, capabilityID)
	}
	sort.Strings(sortedIDs)
	for _, capabilityID := range sortedIDs {
		identity := endpointIdentities[capabilityID]
		nodes[capabilityID] = map[string]any{
			"label":    identity.CapabilityType,
			"metadata": identityMetadata(identity),
		}
	}
	graphWithoutID := map[string]any{
		"type":     "execution_graph",
		"label":    "capability execution graph",
		"directed": true,
		"nodes":    nodes,
		"edges":    edges,
	}
	envelopeForID := map[string]any{
		"trace_id": normalizedTraceID,
		"query":    params.Query,
		"outcome":  params.Outcome,
		"graph":    graphWithoutID,
	}
	if len(normalizedTraceIds) > 1 {
		envelopeForID["trace_ids"] = append([]string{}, normalizedTraceIds...)
	}
	if params.Outcome == "failed" || params.Outcome == "partial" {
		envelopeForID["reason"] = normalizedReason
	}
	flags := normalizedQualityFlags(params.QualityFlags)
	if len(flags) > 0 {
		envelopeForID["quality_flags"] = append([]string{}, flags...)
	}
	if params.GraphSnapshot != nil {
		normalizedSnapshot := normalizedGraphSnapshot(params.GraphSnapshot)
		if normalizedSnapshot == nil {
			return map[string]any{}
		}
		envelopeForID["graph_snapshot"] = normalizedSnapshot
	}
	graphID, err := executionGraphID(envelopeForID)
	if err != nil {
		return map[string]any{}
	}

	result := map[string]any{}
	for key, value := range envelopeForID {
		result[key] = value
	}
	graphWithID := map[string]any{"id": graphID}
	for key, value := range graphWithoutID {
		graphWithID[key] = value
	}
	result["graph"] = graphWithID
	return result
}

// CanonicalGraphPair 校验并归一化 (planned, execution) 图对，返回 canonical JSON。
// Python: _canonical_graph_pair（导出供 rail 提交缝复用）。
func CanonicalGraphPair(plannedGraph map[string]any, executionGraph map[string]any) (string, error) {
	if plannedGraph != nil {
		if _, ok := plannedGraph["graph"]; !ok {
			// Python: 非 dict 判定 → 这里 plannedGraph 已是 map 形态；空 map 合法
			if plannedGraph != nil && len(plannedGraph) == 0 && !isJSONObject(plannedGraph) {
				return "", fmt.Errorf("planned_graph must be a JSON object or None")
			}
		}
	}
	if executionGraph == nil {
		return "", fmt.Errorf("execution_graph must be a JSON object")
	}
	normalizedPlanned, err := normalizeJSONValue(plannedGraph)
	if err != nil {
		return "", fmt.Errorf("invalid Symphony graph submission: %w", err)
	}
	normalizedExecution, err := normalizeJSONValue(executionGraph)
	if err != nil {
		return "", fmt.Errorf("invalid Symphony graph submission: %w", err)
	}
	var plannedPtr map[string]any
	if normalizedPlanned != nil {
		plannedPtr, _ = normalizedPlanned.(map[string]any)
		if plannedPtr == nil {
			return "", fmt.Errorf("invalid Symphony graph submission: planned_graph must be an object")
		}
	}
	executionPtr, ok := normalizedExecution.(map[string]any)
	if !ok {
		return "", fmt.Errorf("invalid Symphony graph submission: execution_graph must be an object")
	}
	if err := validateExecutionEnvelope(executionPtr); err != nil {
		return "", fmt.Errorf("invalid Symphony graph submission: %w", err)
	}
	if plannedPtr != nil {
		if err := validatePlannedEnvelope(plannedPtr); err != nil {
			return "", fmt.Errorf("invalid Symphony graph submission: %w", err)
		}
	}
	return canonicalJSON(map[string]any{
		"planned_graph":   normalizedPlanned,
		"execution_graph": normalizedExecution,
	})
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// isJSONObject 判定值是否 JSON 对象形态。
func isJSONObject(value any) bool {
	_, ok := value.(map[string]any)
	return ok
}

// continuationKey 续跑比较键（含 TraceIDs 串联；Slice 字段不可直接作 map 键）。
func continuationKey(item SymphonyInterruptContinuation) string {
	return fmt.Sprintf("%s\x00%s\x00%d\x00%d\x00%d\x00%s",
		item.SourceTraceID, item.TargetTraceID, item.ContinuityIndex,
		item.SourceSegmentIndex, item.TargetSegmentIndex,
		strings.Join(item.TraceIDs, "\x00"))
}

// observationResult 单条校验通过观测。
type observationResult struct {
	edge   map[string]any
	source CapabilityIdentity
	target CapabilityIdentity
}

// newIdentityIndex 构造身份索引（Python: _IdentityIndex.__init__）。
func newIdentityIndex(identities []CapabilityIdentity) *identityIndex {
	recordsByID := map[string][]int{}
	recordsByAlias := map[[2]string][]int{}
	recordValidity := map[int]bool{}
	capabilityIDsByIndex := map[int]string{}
	for index, identity := range identities {
		capabilityID := rawIdentityText(identity.CapabilityID)
		capabilityType := rawIdentityText(identity.CapabilityType)
		capabilityName := rawIdentityText(identity.CapabilityName)
		isValid := validIdentity(identity, capabilityID, capabilityType, capabilityName)
		recordValidity[index] = isValid
		if capabilityID != "" {
			capabilityIDsByIndex[index] = capabilityID
			recordsByID[capabilityID] = append(recordsByID[capabilityID], index)
		}
		if capabilityType != "" {
			aliases := map[[2]string]bool{}
			if capabilityName != "" {
				aliases[[2]string{capabilityType, capabilityName}] = true
			}
			if capabilityID != "" {
				aliases[[2]string{capabilityType, capabilityID}] = true
			}
			for alias := range aliases {
				recordsByAlias[alias] = append(recordsByAlias[alias], index)
			}
		}
	}
	ambiguousIDs := map[string]struct{}{}
	for capabilityID, recordIndexes := range recordsByID {
		allValid := true
		for _, index := range recordIndexes {
			if !recordValidity[index] {
				allValid = false
				break
			}
		}
		if len(recordIndexes) != 1 || !allValid {
			ambiguousIDs[capabilityID] = struct{}{}
		}
	}
	byAlias := map[[2]string]CapabilityIdentity{}
	for alias, recordIndexes := range recordsByAlias {
		if len(recordIndexes) != 1 {
			continue
		}
		index := recordIndexes[0]
		identity := identities[index]
		if !recordValidity[index] {
			continue
		}
		capabilityID := capabilityIDsByIndex[index]
		if capabilityID == "" {
			continue
		}
		if _, ambiguous := ambiguousIDs[capabilityID]; ambiguous {
			continue
		}
		byAlias[alias] = identity
	}
	return &identityIndex{byAlias: byAlias, ambiguousIDs: ambiguousIDs}
}

// resolve 解析片段对应身份（Python: _IdentityIndex.resolve）。
func (s *identityIndex) resolve(fragment SymphonyExecutionFragment) *CapabilityIdentity {
	capabilityType := fragment.CapabilityType
	if _, ok := capabilityTypes[capabilityType]; !ok || nonemptyText(fragment.CapabilityName) == "" {
		return nil
	}
	identity, ok := s.byAlias[[2]string{capabilityType, fragment.CapabilityName}]
	if !ok {
		return nil
	}
	if _, ambiguous := s.ambiguousIDs[identity.CapabilityID]; ambiguous {
		return nil
	}
	return &identity
}

// uniqueCandidates 唯一候选索引（Python: _unique_candidates）。
func uniqueCandidates(candidates []SymphonyEdgeCandidate) map[string]SymphonyEdgeCandidate {
	counts := map[string]int{}
	validItems := []struct {
		id        string
		candidate SymphonyEdgeCandidate
	}{}
	for _, item := range candidates {
		candidateID := nonemptyText(item.CandidateID)
		if candidateID == "" {
			continue
		}
		counts[candidateID]++
		validItems = append(validItems, struct {
			id        string
			candidate SymphonyEdgeCandidate
		}{candidateID, item})
	}
	result := map[string]SymphonyEdgeCandidate{}
	for _, item := range validItems {
		if counts[item.id] == 1 {
			result[item.id] = item.candidate
		}
	}
	return result
}

// uniqueDecisions 唯一决策索引（Python: _unique_decisions）。
func uniqueDecisions(decisions []SymphonyEdgeDecision) map[string]SymphonyEdgeDecision {
	counts := map[string]int{}
	validItems := []struct {
		id       string
		decision SymphonyEdgeDecision
	}{}
	for _, item := range decisions {
		candidateID := nonemptyText(item.CandidateID)
		if candidateID == "" {
			continue
		}
		counts[candidateID]++
		validItems = append(validItems, struct {
			id       string
			decision SymphonyEdgeDecision
		}{candidateID, item})
	}
	result := map[string]SymphonyEdgeDecision{}
	for _, item := range validItems {
		if counts[item.id] == 1 {
			result[item.id] = item.decision
		}
	}
	return result
}

// safeValidatedObservation 异常隔离的单条观测校验（Python: _safe_validated_observation）。
func safeValidatedObservation(
	traceIDs map[string]struct{},
	continuations map[string]struct{},
	candidate SymphonyEdgeCandidate,
	decision SymphonyEdgeDecision,
	index *identityIndex,
) *observationResult {
	result, err := validatedObservation(traceIDs, continuations, candidate, decision, index)
	if err != nil {
		return nil
	}
	return result
}

// validatedObservation 单条观测校验（Python: _validated_observation）。
func validatedObservation(
	traceIDs map[string]struct{},
	continuations map[string]struct{},
	candidate SymphonyEdgeCandidate,
	decision SymphonyEdgeDecision,
	index *identityIndex,
) (*observationResult, error) {
	source := candidate.SourceFragment
	target := candidate.TargetFragment
	if !validFragment(source, traceIDs) || !validFragment(target, traceIDs) {
		return nil, fmt.Errorf("invalid fragment")
	}
	if source.ContinuityIndex != target.ContinuityIndex ||
		fragmentOccurrenceID(source) == fragmentOccurrenceID(target) {
		return nil, fmt.Errorf("same occurrence")
	}
	if source.TraceID != target.TraceID {
		continuation := candidate.InterruptContinuation
		if continuation == nil {
			return nil, fmt.Errorf("cross-trace requires continuation")
		}
		if _, valid := continuations[continuationKey(*continuation)]; !valid {
			return nil, fmt.Errorf("continuation not valid")
		}
		if continuation.SourceTraceID != source.TraceID || continuation.TargetTraceID != target.TraceID {
			return nil, fmt.Errorf("continuation endpoints mismatch")
		}
		if continuation.ContinuityIndex != source.ContinuityIndex {
			return nil, fmt.Errorf("continuation continuity mismatch")
		}
	}
	if nonemptyText(decision.CandidateID) == "" || decision.CandidateID != candidate.CandidateID {
		return nil, fmt.Errorf("candidate id mismatch")
	}
	if decision.SourceFragmentID != source.FragmentID || decision.TargetFragmentID != target.FragmentID {
		return nil, fmt.Errorf("fragment id mismatch")
	}
	if decision.Status != EdgeStatusSuccess && decision.Status != EdgeStatusFailure {
		return nil, fmt.Errorf("invalid status")
	}
	if _, ok := methodStrength[[2]string{decision.EvidenceMethod, decision.EvidenceStrength}]; !ok {
		return nil, fmt.Errorf("invalid method/strength")
	}

	sourceSpans := map[string]struct{}{}
	for _, spanID := range source.SpanIDs {
		sourceSpans[spanID] = struct{}{}
	}
	targetSpans := map[string]struct{}{}
	for _, spanID := range target.SpanIDs {
		targetSpans[spanID] = struct{}{}
	}
	allowedSpansByTrace := map[string]map[string]struct{}{}
	sourceAllowed := map[string]struct{}{}
	for spanID := range sourceSpans {
		sourceAllowed[spanID] = struct{}{}
	}
	if source.TraceID == target.TraceID {
		for spanID := range targetSpans {
			sourceAllowed[spanID] = struct{}{}
		}
	}
	allowedSpansByTrace[source.TraceID] = sourceAllowed
	targetAllowed := map[string]struct{}{}
	for spanID := range targetSpans {
		targetAllowed[spanID] = struct{}{}
	}
	if source.TraceID == target.TraceID {
		for spanID := range sourceSpans {
			targetAllowed[spanID] = struct{}{}
		}
	}
	allowedSpansByTrace[target.TraceID] = targetAllowed
	candidateRefs, err := validatedEvidenceRefs(candidate.EvidenceRefs, allowedSpansByTrace)
	if err != nil {
		return nil, err
	}
	decisionRefs, err := validatedEvidenceRefs(decision.EvidenceRefs, allowedSpansByTrace)
	if err != nil {
		return nil, err
	}
	if len(decisionRefs) < 2 || !refSubset(decisionRefs, candidateRefs) {
		return nil, fmt.Errorf("decision refs must cover candidate refs")
	}
	anchorRefs := map[string]struct{}{}
	for _, fragment := range []SymphonyExecutionFragment{source, target} {
		anchorRefs[fmt.Sprintf("%s#span=%s", fragment.TraceID, fragment.AnchorSpanID)] = struct{}{}
	}
	for ref := range anchorRefs {
		if _, ok := decisionRefSet(decisionRefs)[ref]; !ok {
			return nil, fmt.Errorf("decision refs must cover anchors")
		}
	}
	if decision.Status == EdgeStatusFailure && nonemptyText(decision.Reason) == "" {
		return nil, fmt.Errorf("failure requires reason")
	}

	sourceIdentity := index.resolve(source)
	targetIdentity := index.resolve(target)
	if sourceIdentity == nil || targetIdentity == nil {
		return nil, fmt.Errorf("identity resolution failed")
	}
	edge := map[string]any{
		"source":   sourceIdentity.CapabilityID,
		"target":   targetIdentity.CapabilityID,
		"relation": "can_feed",
		"metadata": map[string]any{"success": decision.Status == EdgeStatusSuccess},
	}
	return &observationResult{edge: edge, source: *sourceIdentity, target: *targetIdentity}, nil
}

// decisionRefSet 决策引用集合化。
func decisionRefSet(refs []string) map[string]struct{} {
	set := map[string]struct{}{}
	for _, ref := range refs {
		set[ref] = struct{}{}
	}
	return set
}

// refSubset 子集判定。
func refSubset(sub, super []string) bool {
	superSet := decisionRefSet(super)
	for _, ref := range sub {
		if _, ok := superSet[ref]; !ok {
			return false
		}
	}
	return true
}

// sliceEqual 字符串切片相等。
func sliceEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// deduplicateEdges 边去重（Python: _deduplicate_edges）。
func deduplicateEdges(edges []map[string]any) []map[string]any {
	type edgeKey struct {
		source   string
		target   string
		relation string
		success  bool
	}
	unique := map[edgeKey]map[string]any{}
	keys := []edgeKey{}
	for _, edge := range edges {
		success, _ := edge["metadata"].(map[string]any)["success"].(bool)
		key := edgeKey{
			source:   stringText(edge["source"]),
			target:   stringText(edge["target"]),
			relation: stringText(edge["relation"]),
			success:  success,
		}
		if _, exists := unique[key]; !exists {
			keys = append(keys, key)
		}
		unique[key] = edge
	}
	sort.SliceStable(keys, func(i, j int) bool {
		if keys[i].source != keys[j].source {
			return keys[i].source < keys[j].source
		}
		if keys[i].target != keys[j].target {
			return keys[i].target < keys[j].target
		}
		if keys[i].relation != keys[j].relation {
			return keys[i].relation < keys[j].relation
		}
		return !keys[i].success && keys[j].success
	})
	result := make([]map[string]any, 0, len(keys))
	for _, key := range keys {
		result = append(result, unique[key])
	}
	return result
}

// validFragment 片段合法性（Python: _valid_fragment）。
func validFragment(fragment SymphonyExecutionFragment, traceIDs map[string]struct{}) bool {
	spanIDs := fragmentSpanIDs(fragment)
	if spanIDs == nil {
		return false
	}
	if _, ok := capabilityTypes[fragment.CapabilityType]; !ok {
		return false
	}
	if nonemptyText(fragment.CapabilityName) == "" ||
		nonemptyText(fragment.FragmentID) == "" ||
		nonemptyText(fragment.AnchorSpanID) == "" ||
		nonemptyText(fragment.BranchSpanID) == "" {
		return false
	}
	if validatedTraceID(fragment.TraceID) == "" {
		return false
	}
	if _, ok := traceIDs[fragment.TraceID]; !ok {
		return false
	}
	if _, ok := spanIDs[fragment.AnchorSpanID]; !ok {
		return false
	}
	return true
}

// validIdentity 身份合法性（Python: _valid_identity）。
func validIdentity(identity CapabilityIdentity, capabilityID, capabilityType, capabilityName string) bool {
	if _, ok := capabilityTypes[capabilityType]; !ok {
		return false
	}
	if !validIdentityText(capabilityID) || !validIdentityText(capabilityName) {
		return false
	}
	if !validIdentityText(identity.Version) || !optionalIdentityText(identity.Description) {
		return false
	}
	if normalizedPorts(identity.Inputs) == nil || normalizedPorts(identity.Outputs) == nil {
		return false
	}
	return true
}

// identityMetadata 身份契约投影进 JGF（Python: _identity_metadata）。
func identityMetadata(identity CapabilityIdentity) map[string]any {
	metadata := map[string]any{
		"capability_type": identity.CapabilityType,
		"version":         identity.Version,
	}
	if identity.Description != "" {
		metadata["description"] = strings.Join(strings.Fields(identity.Description), " ")
	}
	inputs := normalizedPorts(identity.Inputs)
	outputs := normalizedPorts(identity.Outputs)
	if len(inputs) > 0 {
		metadata["inputs"] = inputs
	}
	if len(outputs) > 0 {
		metadata["outputs"] = outputs
	}
	return metadata
}

// normalizedPorts 端口归一化（Python: _normalized_ports）。
// 非法返回 nil（Python None）。
func normalizedPorts(ports []map[string]any) []map[string]any {
	normalized := []map[string]any{}
	for _, raw := range ports {
		if raw == nil {
			return nil
		}
		name := validIdentityText(stringText(raw["name"]))
		portType := validIdentityText(stringText(raw["type"]))
		if !name || !portType {
			return nil
		}
		item := map[string]any{"name": raw["name"], "type": raw["type"]}
		if required, present := raw["required"]; present {
			requiredBool, ok := required.(bool)
			if !ok {
				return nil
			}
			item["required"] = requiredBool
		}
		description, present := raw["description"]
		if !present {
			description = ""
		}
		if description != "" {
			if !validIdentityText(stringText(description)) {
				return nil
			}
			item["description"] = strings.Join(strings.Fields(stringText(description)), " ")
		}
		normalized = append(normalized, item)
	}
	return normalized
}

// optionalIdentityText 可选文本合法性（Python: _optional_identity_text）。
func optionalIdentityText(value string) bool {
	return value == "" || validIdentityText(value)
}

// validIdentityText 身份文本合法性（Python: _valid_identity_text）。
func validIdentityText(value string) bool {
	if value == "" || value != strings.TrimSpace(value) {
		return false
	}
	for _, character := range value {
		if unicode.Is(unicode.Cc, character) || unicode.Is(unicode.Cf, character) {
			return false
		}
	}
	return utf8.ValidString(value)
}

// rawIdentityText 非空白原始文本（Python: _raw_identity_text）。
func rawIdentityText(value string) string {
	if strings.TrimSpace(value) == "" {
		return ""
	}
	return value
}

// fragmentSpanIDs 片段 span 集合（Python: _fragment_span_ids）。
func fragmentSpanIDs(fragment SymphonyExecutionFragment) map[string]struct{} {
	if len(fragment.SpanIDs) == 0 {
		return nil
	}
	set := map[string]struct{}{}
	for _, spanID := range fragment.SpanIDs {
		if nonemptyText(spanID) == "" {
			return nil
		}
		set[spanID] = struct{}{}
	}
	return set
}

// fragmentOccurrenceID 片段出现标识（Python: _fragment_occurrence_id）。
func fragmentOccurrenceID(fragment SymphonyExecutionFragment) [3]any {
	return [3]any{fragment.TraceID, fragment.ContinuityIndex, fragment.AnchorSpanID}
}

// validatedEvidenceRefs 证据引用校验（Python: _validated_evidence_refs）。
// 非法返回 nil。
func validatedEvidenceRefs(
	refs []string,
	allowedSpansByTrace map[string]map[string]struct{},
) ([]string, error) {
	normalized := map[string]struct{}{}
	for _, ref := range refs {
		match := evidenceRefRe.FindStringSubmatch(ref)
		if match == nil {
			return nil, fmt.Errorf("bad evidence ref")
		}
		matchedTraceID := match[1]
		spanID := match[2]
		if validatedTraceID(matchedTraceID) == "" {
			return nil, fmt.Errorf("bad evidence trace")
		}
		allowedSpanIDs, ok := allowedSpansByTrace[matchedTraceID]
		if !ok {
			return nil, fmt.Errorf("evidence trace not allowed")
		}
		if _, allowed := allowedSpanIDs[spanID]; !allowed {
			return nil, fmt.Errorf("evidence span not allowed")
		}
		normalized[ref] = struct{}{}
	}
	result := make([]string, 0, len(normalized))
	for ref := range normalized {
		result = append(result, ref)
	}
	sort.Strings(result)
	return result, nil
}

// nonemptyText 非空文本归一（Python: _nonempty_text）。
// 空返回 ""（Python None 等价）。
func nonemptyText(value string) string {
	normalized := strings.TrimSpace(value)
	return normalized
}

// normalizedQualityFlags 质量旗标归一（Python: _normalized_quality_flags）。
func normalizedQualityFlags(flags []string) []string {
	normalized := map[string]struct{}{}
	for _, value := range flags {
		trimmed := strings.TrimSpace(value)
		if trimmed != "" {
			normalized[trimmed] = struct{}{}
		}
	}
	result := make([]string, 0, len(normalized))
	for value := range normalized {
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

// validatedTraceID 轨迹标识校验（Python: _validated_trace_id）。
// 非法返回 ""。
func validatedTraceID(value string) string {
	if value == "" || strings.Contains(value, "#") {
		return ""
	}
	for _, character := range value {
		if unicode.IsSpace(character) || unicode.IsControl(character) {
			return ""
		}
	}
	if !utf8.ValidString(value) {
		return ""
	}
	return value
}

// normalizedTraceIds 轨迹序列归一（Python: _normalized_trace_ids）。
// 非法返回 nil。
func normalizedTraceIds(traceID string, traceIds []string) []string {
	normalized := []string{traceID}
	for _, value := range traceIds {
		valid := validatedTraceID(value)
		if valid == "" {
			return nil
		}
		found := false
		for _, existing := range normalized {
			if existing == valid {
				found = true
				break
			}
		}
		if !found {
			normalized = append(normalized, valid)
		}
	}
	return normalized
}

// validInterruptContinuationsForGraph 图构建侧续跑校验（Python: 本文件 _valid_interrupt_continuations）。
func validInterruptContinuationsForGraph(
	continuations []SymphonyInterruptContinuation,
) []SymphonyInterruptContinuation {
	items := validInterruptContinuations(continuations)
	valid := []SymphonyInterruptContinuation{}
	for _, item := range items {
		if isValidInterruptContinuationForGraph(item) {
			valid = append(valid, item)
		}
	}
	return valid
}

// isValidInterruptContinuationForGraph 图侧续跑校验（Python: 本文件 _is_valid_interrupt_continuation）。
func isValidInterruptContinuationForGraph(item SymphonyInterruptContinuation) bool {
	if validatedTraceID(item.SourceTraceID) == "" || validatedTraceID(item.TargetTraceID) == "" {
		return false
	}
	if item.SourceTraceID == item.TargetTraceID {
		return false
	}
	if item.ContinuityIndex < 0 || item.SourceSegmentIndex < 0 {
		return false
	}
	if item.TargetSegmentIndex < 0 || item.TargetSegmentIndex != item.SourceSegmentIndex+1 {
		return false
	}
	if len(item.TraceIDs) <= item.TargetSegmentIndex {
		return false
	}
	for _, traceID := range item.TraceIDs {
		if validatedTraceID(traceID) == "" {
			return false
		}
	}
	if item.TraceIDs[item.SourceSegmentIndex] != item.SourceTraceID {
		return false
	}
	return item.TraceIDs[item.TargetSegmentIndex] == item.TargetTraceID
}

// normalizedGraphSnapshot 图谱快照归一（Python: _normalized_graph_snapshot）。
// 非法返回 nil。
func normalizedGraphSnapshot(value map[string]any) map[string]string {
	if value == nil {
		return nil
	}
	output := map[string]string{}
	for _, fieldName := range []string{"static_revision", "observation_revision"} {
		normalized := nonemptyText(stringText(value[fieldName]))
		if normalized == "" {
			return nil
		}
		output[fieldName] = normalized
	}
	if mergedRevision, present := value["merged_revision"]; present && mergedRevision != nil {
		normalized := nonemptyText(stringText(mergedRevision))
		if normalized == "" {
			return nil
		}
		output["merged_revision"] = normalized
	}
	return output
}

// normalizeJSONValue 严格 JSON 归一（Python: _normalize_json_value）。
// Go 侧入参可能是类型化切片/映射（如 []map[string]any），先经 json 往转
// （Marshal 天然拒绝 NaN/环/不支持类型），再对解码值做深度校验。
func normalizeJSONValue(value any) (any, error) {
	canonical, err := canonicalJSON(value)
	if err != nil {
		return nil, fmt.Errorf("graph pair must contain strict JSON values: %w", err)
	}
	var decoded any
	if err := json.Unmarshal([]byte(canonical), &decoded); err != nil {
		return nil, fmt.Errorf("graph pair must contain strict JSON values: %w", err)
	}
	if err := validateJSONValue(decoded, 0, map[uintptr]struct{}{}); err != nil {
		return nil, fmt.Errorf("graph pair must contain strict JSON values: %w", err)
	}
	recanonical, err := canonicalJSON(decoded)
	if err != nil {
		return nil, fmt.Errorf("graph pair must contain strict JSON values: %w", err)
	}
	var normalized any
	if err := json.Unmarshal([]byte(recanonical), &normalized); err != nil {
		return nil, fmt.Errorf("graph pair must contain strict JSON values: %w", err)
	}
	return normalized, nil
}

// validateJSONValue 严格 JSON 值校验（Python: _validate_json_value）。
func validateJSONValue(value any, depth int, ancestors map[uintptr]struct{}) error {
	if depth > maxJSONDepth {
		return fmt.Errorf("JSON nesting exceeds the supported depth")
	}
	switch v := value.(type) {
	case nil, string, bool:
		return nil
	case int, int32, int64:
		return nil
	case float64:
		if isFinite(v) {
			return nil
		}
		return fmt.Errorf("non-finite numbers are not valid JSON")
	case float32:
		if isFinite(float64(v)) {
			return nil
		}
		return fmt.Errorf("non-finite numbers are not valid JSON")
	case []any:
		return validateJSONContainer(v, depth, ancestors)
	case map[string]any:
		return validateJSONContainer(v, depth, ancestors)
	default:
		return fmt.Errorf("unsupported JSON value type: %T", value)
	}
}

// validateJSONContainer JSON 容器校验（Python: _validate_json_container）。
func validateJSONContainer(value any, depth int, ancestors map[uintptr]struct{}) error {
	marker := reflect.ValueOf(value).Pointer()
	if _, cycle := ancestors[marker]; cycle {
		return fmt.Errorf("circular JSON containers are not supported")
	}
	ancestors[marker] = struct{}{}
	defer delete(ancestors, marker)
	switch v := value.(type) {
	case map[string]any:
		for _, item := range v {
			// Go map 键恒为字符串；对齐 Python 的字符串键约束（恒真，保留语义注释）
			if err := validateJSONValue(item, depth+1, ancestors); err != nil {
				return err
			}
		}
	case []any:
		for _, item := range v {
			if err := validateJSONValue(item, depth+1, ancestors); err != nil {
				return err
			}
		}
	}
	return nil
}

// isFinite 有限浮点判定。
func isFinite(value float64) bool {
	return !math.IsInf(value, 0) && !math.IsNaN(value)
}

// validateExecutionEnvelope 执行信封校验（Python: _validate_execution_envelope）。
func validateExecutionEnvelope(envelope map[string]any) error {
	traceID, _ := envelope["trace_id"].(string)
	if validatedTraceID(traceID) == "" {
		return fmt.Errorf("execution_graph.trace_id is invalid")
	}
	query, ok := envelope["query"].(string)
	if !ok {
		return fmt.Errorf("execution_graph.query must be a string")
	}
	_ = query
	outcome, _ := envelope["outcome"].(string)
	if _, valid := outcomes[outcome]; !valid {
		return fmt.Errorf("execution_graph.outcome is invalid")
	}
	if outcome == "success" {
		if _, present := envelope["reason"]; present {
			return fmt.Errorf("successful execution_graph must omit reason")
		}
	} else if nonemptyText(stringText(envelope["reason"])) == "" {
		return fmt.Errorf("failed or partial execution_graph requires reason")
	}
	if rawFlags, present := envelope["quality_flags"]; present {
		flags, isList := rawFlags.([]any)
		if !isList {
			return fmt.Errorf("execution_graph.quality_flags must be sorted unique strings")
		}
		seen := map[string]struct{}{}
		previous := ""
		for _, rawFlag := range flags {
			flag, isString := rawFlag.(string)
			if !isString || nonemptyText(flag) == "" {
				return fmt.Errorf("execution_graph.quality_flags must be sorted unique strings")
			}
			if _, duplicated := seen[flag]; duplicated || flag < previous {
				return fmt.Errorf("execution_graph.quality_flags must be sorted unique strings")
			}
			seen[flag] = struct{}{}
			previous = flag
		}
	}
	if rawSnapshot, present := envelope["graph_snapshot"]; present {
		snapshot, isMap := rawSnapshot.(map[string]any)
		if !isMap || normalizedGraphSnapshot(snapshot) == nil {
			return fmt.Errorf("execution_graph.graph_snapshot is invalid")
		}
	}
	if rawTraceIds, present := envelope["trace_ids"]; present && rawTraceIds != nil {
		traceIds, isList := rawTraceIds.([]any)
		if !isList || len(traceIds) < 2 {
			return fmt.Errorf("execution_graph.trace_ids is invalid")
		}
		seen := map[string]struct{}{}
		first, _ := traceIds[0].(string)
		if first != traceID {
			return fmt.Errorf("execution_graph.trace_ids is invalid")
		}
		for _, rawItem := range traceIds {
			item, isString := rawItem.(string)
			if !isString || validatedTraceID(item) == "" {
				return fmt.Errorf("execution_graph.trace_ids is invalid")
			}
			if _, duplicated := seen[item]; duplicated {
				return fmt.Errorf("execution_graph.trace_ids is invalid")
			}
			seen[item] = struct{}{}
		}
	}

	graph := envelope["graph"]
	nodes, edges, err := validateGraphShell(graph, "execution_graph")
	if err != nil {
		return err
	}
	if err := validateGraphNodes(nodes, true); err != nil {
		return err
	}
	edgeIdentities := map[[4]any]struct{}{}
	for _, rawEdge := range edges {
		edge, isMap := rawEdge.(map[string]any)
		if !isMap {
			return fmt.Errorf("graph edge must be an object")
		}
		metadata, err := validateGraphEdge(edge, nodes)
		if err != nil {
			return err
		}
		if err := validateExecutionEdgeMetadata(metadata); err != nil {
			return err
		}
		success, _ := metadata["success"].(bool)
		relation, _ := edge["relation"].(string)
		source, _ := edge["source"].(string)
		target, _ := edge["target"].(string)
		identity := [4]any{source, target, relation, success}
		if _, duplicated := edgeIdentities[identity]; duplicated {
			return fmt.Errorf("duplicate execution edge identity")
		}
		edgeIdentities[identity] = struct{}{}
	}

	graphMap := graph.(map[string]any)
	graphWithoutID := map[string]any{}
	for key, value := range graphMap {
		if key != "id" {
			graphWithoutID[key] = value
		}
	}
	envelopeWithoutGraphID := map[string]any{}
	for key, value := range envelope {
		if key != "graph" {
			envelopeWithoutGraphID[key] = value
		}
	}
	envelopeWithoutGraphID["graph"] = graphWithoutID
	graphID, _ := graphMap["id"].(string)
	expectedID, err := executionGraphID(envelopeWithoutGraphID)
	if err != nil || graphID != expectedID {
		return fmt.Errorf("execution graph.id does not match its content")
	}
	return nil
}

// validatePlannedEnvelope 计划信封校验（Python: _validate_planned_envelope）。
func validatePlannedEnvelope(envelope map[string]any) error {
	graph, present := envelope["graph"]
	if !present {
		return fmt.Errorf("planned_graph.graph must be an object")
	}
	nodes, edges, err := validateGraphShell(graph, "planned_graph")
	if err != nil {
		return err
	}
	graphMap := graph.(map[string]any)
	metadata, ok := graphMap["metadata"].(map[string]any)
	if !ok || stringText(pyOrEmpty(metadata["status"])) != "ready" {
		return fmt.Errorf("planned_graph must have ready metadata")
	}
	if err := validateGraphNodes(nodes, false); err != nil {
		return err
	}
	for _, rawEdge := range edges {
		edge, isMap := rawEdge.(map[string]any)
		if !isMap {
			return fmt.Errorf("graph edge must be an object")
		}
		if _, err := validateGraphEdge(edge, nodes); err != nil {
			return err
		}
	}
	return nil
}

// validateGraphShell 图壳校验（Python: _validate_graph_shell）。
func validateGraphShell(graph any, expectedType string) (map[string]any, []any, error) {
	graphMap, ok := graph.(map[string]any)
	if !ok {
		return nil, nil, fmt.Errorf("%s.graph must be an object", expectedType)
	}
	if nonemptyText(stringText(graphMap["id"])) == "" {
		return nil, nil, fmt.Errorf("%s.graph.id is required", expectedType)
	}
	graphType, _ := graphMap["type"].(string)
	if graphType != expectedType {
		return nil, nil, fmt.Errorf("graph.type must be %s", expectedType)
	}
	directed, _ := graphMap["directed"].(bool)
	if !directed {
		return nil, nil, fmt.Errorf("graph.directed must be true")
	}
	nodes, okNodes := graphMap["nodes"].(map[string]any)
	edges, okEdges := graphMap["edges"].([]any)
	if !okNodes {
		return nil, nil, fmt.Errorf("graph.nodes must be an object")
	}
	if !okEdges {
		return nil, nil, fmt.Errorf("graph.edges must be a list")
	}
	return nodes, edges, nil
}

// validateGraphNodes 节点校验（Python: _validate_graph_nodes）。
func validateGraphNodes(nodes map[string]any, execution bool) error {
	for nodeID, rawNode := range nodes {
		if nonemptyText(nodeID) == "" {
			return fmt.Errorf("graph node IDs and payloads must be valid")
		}
		node, ok := rawNode.(map[string]any)
		if !ok {
			return fmt.Errorf("graph node IDs and payloads must be valid")
		}
		if !execution {
			continue
		}
		label, _ := node["label"].(string)
		if _, valid := capabilityTypes[label]; !valid {
			return fmt.Errorf("execution node label must be a capability type")
		}
		if len(node) != 2 {
			if _, hasLabel := node["label"]; !hasLabel {
				return fmt.Errorf("execution nodes must contain label and metadata")
			}
			if _, hasMetadata := node["metadata"]; !hasMetadata {
				return fmt.Errorf("execution nodes must contain label and metadata")
			}
			if len(node) != 2 {
				return fmt.Errorf("execution nodes must contain label and metadata")
			}
		}
		metadata, ok := node["metadata"].(map[string]any)
		if !ok {
			return fmt.Errorf("execution node metadata must be an object")
		}
		if err := validateExecutionNodeMetadata(metadata, label); err != nil {
			return err
		}
	}
	return nil
}

// validateExecutionNodeMetadata 执行节点元数据校验（Python: _validate_execution_node_metadata）。
func validateExecutionNodeMetadata(value map[string]any, label string) error {
	allowed := map[string]struct{}{
		"capability_type": {}, "version": {}, "description": {}, "inputs": {}, "outputs": {},
	}
	for key := range value {
		if _, ok := allowed[key]; !ok {
			return fmt.Errorf("execution node metadata contains unsupported fields")
		}
	}
	capabilityType, _ := value["capability_type"].(string)
	version := stringText(pyOrEmpty(value["version"]))
	if capabilityType != label || !validIdentityText(version) {
		return fmt.Errorf("execution node identity metadata is invalid")
	}
	description, _ := value["description"].(string)
	if !optionalIdentityText(description) {
		return fmt.Errorf("execution node text metadata is invalid")
	}
	for _, key := range []string{"inputs", "outputs"} {
		rawPorts, present := value[key]
		if !present {
			rawPorts = []any{}
		}
		ports, isList := rawPorts.([]any)
		if !isList {
			return fmt.Errorf("execution node ports must be arrays")
		}
		converted := []map[string]any{}
		for _, rawPort := range ports {
			port, ok := rawPort.(map[string]any)
			if !ok {
				return fmt.Errorf("execution node ports are invalid")
			}
			converted = append(converted, port)
		}
		normalized := normalizedPorts(converted)
		if normalized == nil || !canonicalEqual(normalized, ports) {
			return fmt.Errorf("execution node ports are invalid")
		}
	}
	return nil
}

// canonicalEqual 值级相等（canonical JSON 比较）。
func canonicalEqual(normalized []map[string]any, raw []any) bool {
	left, err := canonicalJSON(normalized)
	if err != nil {
		return false
	}
	right, err := canonicalJSON(raw)
	if err != nil {
		return false
	}
	return left == right
}

// validateGraphEdge 边校验（Python: _validate_graph_edge）。
func validateGraphEdge(edge map[string]any, nodes map[string]any) (map[string]any, error) {
	source := stringText(pyOrEmpty(edge["source"]))
	target := stringText(pyOrEmpty(edge["target"]))
	if nonemptyText(source) == "" || nonemptyText(target) == "" {
		return nil, fmt.Errorf("graph edge endpoints are required")
	}
	if _, sourceOK := nodes[source]; !sourceOK {
		return nil, fmt.Errorf("graph edge endpoints must exist in nodes")
	}
	if _, targetOK := nodes[target]; !targetOK {
		return nil, fmt.Errorf("graph edge endpoints must exist in nodes")
	}
	relation, _ := edge["relation"].(string)
	if relation != "can_feed" {
		return nil, fmt.Errorf("graph edge relation must be can_feed")
	}
	metadata, present := edge["metadata"].(map[string]any)
	if !present {
		metadata = map[string]any{}
	}
	return metadata, nil
}

// validateExecutionEdgeMetadata 执行边元数据校验（Python: _validate_execution_edge_metadata）。
func validateExecutionEdgeMetadata(metadata map[string]any) error {
	for key := range metadata {
		if key != "success" && key != "failure_domain" {
			return fmt.Errorf("execution edge metadata contains unsupported fields")
		}
	}
	success, ok := metadata["success"].(bool)
	if !ok {
		return fmt.Errorf("execution edge success must be boolean")
	}
	failureDomain, present := metadata["failure_domain"]
	if present && failureDomain != nil {
		domain, isString := failureDomain.(string)
		if success || !isString || nonemptyText(domain) == "" {
			return fmt.Errorf("execution edge failure_domain is invalid")
		}
	}
	return nil
}

// canonicalJSON 规范 JSON 序列化（sort_keys + 紧凑 + 非 ASCII 直出）。
// Python: _canonical_json。
func canonicalJSON(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

// executionGraphID 执行图内容 ID。
// Python: _execution_graph_id。
func executionGraphID(envelopeWithoutGraphID map[string]any) (string, error) {
	canonical, err := canonicalJSON(envelopeWithoutGraphID)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256([]byte(canonical))
	return fmt.Sprintf("execution_graph:sha256:%s", hex.EncodeToString(digest[:])), nil
}
