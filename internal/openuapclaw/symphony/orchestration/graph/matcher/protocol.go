// 本体关系匹配的请求/响应协议（构造、compact 展开、校验、归一化）。
//
// 对应 Python 代码：openjiuwen/symphony/orchestration/graph/matcher/protocol.py（一比一）。
package matcher

import (
	"fmt"
	"sort"
	"strings"

	models "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/graph"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
)

// ──────────────────────────── 常量 ────────────────────────────

// DefaultThresholds 默认关系阈值（对齐 protocol.py:14）
var DefaultThresholds = map[string]float64{"can_feed": 0.7}

// maxSkillDescriptionLength 技能描述截断长度（对齐 protocol.py:17）
const maxSkillDescriptionLength = 240

// maxPortDescriptionLength 端口描述截断长度（对齐 protocol.py:18）
const maxPortDescriptionLength = 160

// maxReasonLength 理由截断长度（对齐 protocol.py:19）
const maxReasonLength = 160

// SystemPrompt 本体匹配系统提示词（对齐 protocol.py:540 SYSTEM_PROMPT，逐字）
const SystemPrompt = `Validate whether each candidate Skill output can feed the target input.

Return JSON only:
{"matches":[{"id":"c1","direction":"forward|reverse","confidence":0.0,"reason":"optional short reason"}]}

Return at most one judgment per candidate id. Use only directions and ports
present in the request. Omit invalid relations or assign low confidence.
Confidence must be between 0 and 1. Keep reason to one short sentence when
useful; do not repeat request data or invent Skills, ports or relations.
`

// ──────────────────────────── 导出函数 ────────────────────────────

// BuildMatchRequest 构造匹配请求（对齐 protocol.py:22 build_match_request）。
func BuildMatchRequest(registry *models.SkillRegistry, candidates []*models.RelationCandidate, reverseSkillOrder bool) map[string]any {
	type indexedCandidate struct {
		id        string
		candidate *models.RelationCandidate
	}
	indexed := make([]indexedCandidate, 0, len(candidates))
	for index, candidate := range candidates {
		indexed = append(indexed, indexedCandidate{id: fmt.Sprintf("c%d", index+1), candidate: candidate})
	}
	if reverseSkillOrder {
		// 逆序（对齐 indexed.reverse()）
		for i, j := 0, len(indexed)-1; i < j; i, j = i+1, j-1 {
			indexed[i], indexed[j] = indexed[j], indexed[i]
		}
	}
	contexts := make([]map[string]any, 0, len(indexed))
	for _, item := range indexed {
		contexts = append(contexts, candidateContext(item.id, registry, item.candidate))
	}
	return map[string]any{"candidates": contexts}
}

// ParseMatchResponse 展开、归一化并校验一份 compact 匹配响应（对齐 protocol.py:97）。
func ParseMatchResponse(
	payload map[string]any,
	registry *models.SkillRegistry,
	candidates []*models.RelationCandidate,
	thresholds map[string]float64,
) ([]*models.LLMMatch, []models.GraphDiagnostic) {
	applyExplicitRejections(payload)
	expanded, protocolDiagnostics := expandCompactResponse(payload, candidates)
	matches, validationDiagnostics := validateMatches(expanded, registry, candidates, thresholds)
	return matches, append(protocolDiagnostics, validationDiagnostics...)
}

// ApplyExplicitRejections false 型 accepted 不得被真值化（对齐 protocol.py:112）。
func ApplyExplicitRejections(payload map[string]any) {
	applyExplicitRejections(payload)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// applyExplicitRejections（对齐 protocol.py:112，步骤不变）。
func applyExplicitRejections(payload map[string]any) {
	matches, ok := payload["matches"].([]any)
	if !ok {
		return
	}
	for _, item := range matches {
		itemMap, isMap := item.(map[string]any)
		if !isMap {
			continue
		}
		value, present := itemMap["accepted"]
		if !present {
			continue
		}
		accepted := false
		if boolValue, isBool := value.(bool); isBool {
			accepted = boolValue
		} else {
			text := strings.ToLower(strings.TrimSpace(stringOrEmpty(value)))
			accepted = text == "1" || text == "true" || text == "yes"
		}
		if !accepted {
			itemMap["confidence"] = 0.0
		}
	}
}

// expandCompactResponse compact 响应展开（对齐 protocol.py:39）。
func expandCompactResponse(payload map[string]any, candidates []*models.RelationCandidate) (map[string]any, []models.GraphDiagnostic) {
	candidatesByID := map[string]*models.RelationCandidate{}
	for index, candidate := range candidates {
		candidatesByID[fmt.Sprintf("c%d", index+1)] = candidate
	}
	rawMatches, ok := payload["matches"].([]any)
	if !ok {
		return map[string]any{"matches": payload["matches"]}, nil
	}

	var expanded []map[string]any
	var diagnostics []models.GraphDiagnostic
	seen := map[string]struct{}{}
	for _, item := range rawMatches {
		itemMap, isMap := item.(map[string]any)
		if !isMap {
			diagnostics = append(diagnostics, protocolDiagnostic(
				"invalid_match_item",
				"Compact LLM match item must be an object.",
			))
			continue
		}
		candidateID := strings.TrimSpace(stringOrEmpty(itemMap["id"]))
		candidate, known := candidatesByID[candidateID]
		if !known {
			diagnostics = append(diagnostics, protocolDiagnostic(
				"unknown_candidate_id",
				fmt.Sprintf("Compact LLM match returned unknown candidate id: %q.", candidateID),
			))
			continue
		}
		if _, duplicated := seen[candidateID]; duplicated {
			diagnostics = append(diagnostics, protocolDiagnostic(
				"duplicate_candidate_id",
				fmt.Sprintf("Compact LLM match repeated candidate id: %q.", candidateID),
			))
			continue
		}
		seen[candidateID] = struct{}{}
		direction := strings.ToLower(strings.TrimSpace(stringOrEmpty(itemMap["direction"])))
		if direction == "" {
			direction = "forward"
		}
		if direction != "forward" && direction != "reverse" {
			diagnostics = append(diagnostics, protocolDiagnostic(
				"invalid_candidate_direction",
				fmt.Sprintf("Compact LLM match returned invalid direction: %q.", direction),
			))
			continue
		}
		sourceID, targetID := directedIDs(candidate, direction)
		evidence := requestDirectionalEvidence(candidate, sourceID, targetID)
		if len(evidence) == 0 {
			diagnostics = append(diagnostics, protocolDiagnostic(
				"unsupported_candidate_direction",
				fmt.Sprintf("Candidate %q has no evidence for %s.", candidateID, direction),
			))
			continue
		}
		reason := truncate(strings.TrimSpace(stringOrEmpty(itemMap["reason"])), maxReasonLength)
		var reasons []any
		if reason != "" {
			reasons = []any{reason}
		}
		expanded = append(expanded, map[string]any{
			"candidate_id":      candidate.Key(),
			"source_id":         sourceID,
			"target_id":         targetID,
			"relation_type":     "can_feed",
			"confidence":        itemMap["confidence"],
			"method":            "llm_ontology_match",
			"reasons":           reasons,
			"supporting_fields": supportingFields(evidence),
		})
	}
	if expanded == nil {
		expanded = []map[string]any{}
	}
	return map[string]any{"matches": toAnySliceMaps(expanded)}, diagnostics
}

// candidateContext 候选请求上下文（对齐 protocol.py:150）。
func candidateContext(candidateID string, registry *models.SkillRegistry, candidate *models.RelationCandidate) map[string]any {
	source := registry.Skills[candidate.SourceID]
	target := registry.Skills[candidate.TargetID]
	directions := map[string]any{}
	for _, direction := range []struct {
		name     string
		sourceID string
		targetID string
	}{
		{"forward", candidate.SourceID, candidate.TargetID},
		{"reverse", candidate.TargetID, candidate.SourceID},
	} {
		evidence := requestDirectionalEvidence(candidate, direction.sourceID, direction.targetID)
		if len(evidence) > 0 {
			directions[direction.name] = evidenceContext(evidence)
		}
	}
	return map[string]any{
		"id":         candidateID,
		"source":     skillContext(source),
		"target":     skillContext(target),
		"directions": pruneEmptyMap(directions),
	}
}

// skillContext 技能上下文（对齐 protocol.py:173）。
func skillContext(skill fingerprint.FingerprintLike) map[string]any {
	return pruneEmptyMap(map[string]any{
		"name":        skill.Name,
		"description": truncate(skill.Description, maxSkillDescriptionLength),
	})
}

// evidenceContext 证据上下文（对齐 protocol.py:182）。
func evidenceContext(evidence map[string]any) map[string]any {
	outputs := compactFields(evidence["source_outputs"])
	inputs := compactFields(evidence["target_inputs"])
	var ports []map[string]any
	seen := map[string]struct{}{}
	rawMappings, _ := evidence["port_mappings"].([]any)
	for _, rawMapping := range rawMappings {
		mapping, ok := rawMapping.(map[string]any)
		if !ok {
			continue
		}
		port := pruneEmptyMap(map[string]any{
			"output":      mapping["source_output"],
			"output_type": mapping["source_type"],
			"input":       mapping["target_input"],
			"input_type":  mapping["target_type"],
		})
		if len(port) == 0 {
			continue
		}
		marker := canonicalJSON(port)
		if _, duplicated := seen[marker]; duplicated {
			continue
		}
		seen[marker] = struct{}{}
		ports = append(ports, port)
	}
	if ports == nil {
		ports = []map[string]any{}
	}
	return pruneEmptyMap(map[string]any{
		"outputs": outputs,
		"inputs":  inputs,
		"ports":   toAnySliceMaps(ports),
	})
}

// compactFields 紧凑字段（对齐 protocol.py:212）。
func compactFields(values any) []map[string]any {
	var output []map[string]any
	seen := map[string]struct{}{}
	items, ok := values.([]any)
	if !ok {
		return []map[string]any{}
	}
	for _, item := range items {
		itemMap, isMap := item.(map[string]any)
		if !isMap {
			continue
		}
		description := truncate(stringOrEmpty(itemMap["description"]), maxPortDescriptionLength)
		field := pruneEmptyMap(map[string]any{
			"name":        itemMap["name"],
			"type":        itemMap["type"],
			"required":    itemMap["required"],
			"description": description,
		})
		marker := canonicalJSON([]any{field["name"], field["type"], field["required"]})
		if _, duplicated := seen[marker]; duplicated {
			continue
		}
		seen[marker] = struct{}{}
		output = append(output, field)
	}
	if output == nil {
		return []map[string]any{}
	}
	return output
}

// requestDirectionalEvidence 请求方向证据（对齐 protocol.py:238）。
func requestDirectionalEvidence(candidate *models.RelationCandidate, sourceID, targetID string) map[string]any {
	directions, isMap := candidate.Evidence["directions"].(map[string]any)
	if isMap {
		evidence, ok := directions[sourceID+"->"+targetID].(map[string]any)
		if ok {
			return evidence
		}
		if _, hasDirections := candidate.Evidence["directions"]; hasDirections {
			return map[string]any{}
		}
	}
	if sourceID == candidate.SourceID && targetID == candidate.TargetID {
		return candidate.Evidence
	}
	return map[string]any{}
}

// directedIds 方向 ID（对齐 protocol.py:255）。
func directedIds(candidate *models.RelationCandidate, direction string) (string, string) {
	if direction == "reverse" {
		return candidate.TargetID, candidate.SourceID
	}
	return candidate.SourceID, candidate.TargetID
}

// directedIDs 别名（保持 Python 命名对应）
func directedIDs(candidate *models.RelationCandidate, direction string) (string, string) {
	return directedIds(candidate, direction)
}

// supportingFields 支撑字段（对齐 protocol.py:264）。
func supportingFields(evidence map[string]any) map[string]any {
	type pair struct{ source, target string }
	var pairs []pair
	sourceOutputs := map[string]struct{}{}
	targetInputs := map[string]struct{}{}
	rawMappings, _ := evidence["port_mappings"].([]any)
	for _, rawMapping := range rawMappings {
		mapping, ok := rawMapping.(map[string]any)
		if !ok {
			continue
		}
		sourceOutput := strings.TrimSpace(stringOrEmpty(mapping["source_output"]))
		targetInput := strings.TrimSpace(stringOrEmpty(mapping["target_input"]))
		if sourceOutput == "" || targetInput == "" {
			continue
		}
		found := false
		for _, existing := range pairs {
			if existing.source == sourceOutput && existing.target == targetInput {
				found = true
				break
			}
		}
		if !found {
			pairs = append(pairs, pair{sourceOutput, targetInput})
		}
		sourceOutputs[sourceOutput] = struct{}{}
		targetInputs[targetInput] = struct{}{}
	}
	if len(pairs) == 0 {
		for _, name := range requestFieldNames(evidence["source_outputs"]) {
			sourceOutputs[name] = struct{}{}
		}
		for _, name := range requestFieldNames(evidence["target_inputs"]) {
			targetInputs[name] = struct{}{}
		}
	}
	var portMappingList []map[string]any
	for _, item := range pairs {
		portMappingList = append(portMappingList, map[string]any{
			"source_output": item.source,
			"target_input":  item.target,
		})
	}
	if portMappingList == nil {
		portMappingList = []map[string]any{}
	}
	return pruneEmptyMap(map[string]any{
		"port_mappings":  toAnySliceMaps(portMappingList),
		"source_outputs": toAnySliceSorted(sourceOutputs),
		"target_inputs":  toAnySliceSorted(targetInputs),
	})
}

// requestFieldNames 请求字段名（对齐 protocol.py:295）。
func requestFieldNames(values any) []string {
	items, ok := values.([]any)
	if !ok {
		return []string{}
	}
	var names []string
	for _, item := range items {
		if itemMap, isMap := item.(map[string]any); isMap {
			if name := stringOrEmpty(itemMap["name"]); name != "" {
				names = append(names, name)
			}
		}
	}
	if names == nil {
		return []string{}
	}
	return names
}

// validateMatches 校验响应（对齐 protocol.py:305）。
func validateMatches(
	payload map[string]any,
	registry *models.SkillRegistry,
	candidates []*models.RelationCandidate,
	thresholds map[string]float64,
) ([]*models.LLMMatch, []models.GraphDiagnostic) {
	if thresholds == nil {
		thresholds = DefaultThresholds
	}
	candidateByKey := map[string]*models.RelationCandidate{}
	candidatesByPair := map[[2]string]*models.RelationCandidate{}
	for _, candidate := range candidates {
		candidateByKey[candidate.Key()] = candidate
		candidatesByPair[[2]string{candidate.SourceID, candidate.TargetID}] = candidate
		candidatesByPair[[2]string{candidate.TargetID, candidate.SourceID}] = candidate
	}
	var matches []*models.LLMMatch
	var diagnostics []models.GraphDiagnostic

	rawMatches, ok := payload["matches"].([]any)
	if !ok {
		return nil, []models.GraphDiagnostic{{
			Stage: "llm_match", Severity: "error", Code: "invalid_matches_payload",
			Message: "LLM payload field 'matches' must be a list.",
		}}
	}

	for index, raw := range rawMatches {
		rawMap, isMap := raw.(map[string]any)
		if !isMap {
			diagnostics = append(diagnostics, models.GraphDiagnostic{
				Stage: "llm_match", Severity: "warning", Code: "invalid_match_item",
				Message: "LLM match item is not an object.",
				Details: map[string]any{"index": index, "item": raw},
			})
			continue
		}
		match, itemDiagnostics := normalizeMatch(rawMap, registry, candidateByKey, candidatesByPair, thresholds)
		diagnostics = append(diagnostics, itemDiagnostics...)
		if match != nil {
			matches = append(matches, match)
		}
	}
	return matches, diagnostics
}

// normalizeMatch 判决归一化与校验（对齐 protocol.py:359，步骤顺序不变）。
func normalizeMatch(
	raw map[string]any,
	registry *models.SkillRegistry,
	candidateByKey map[string]*models.RelationCandidate,
	candidatesByPair map[[2]string]*models.RelationCandidate,
	thresholds map[string]float64,
) (*models.LLMMatch, []models.GraphDiagnostic) {
	var diagnostics []models.GraphDiagnostic
	sourceID := stringOrEmpty(raw["source_id"])
	targetID := stringOrEmpty(raw["target_id"])
	relationType := stringOrEmpty(raw["relation_type"])
	candidateID := stringOrEmpty(raw["candidate_id"])

	var errors []string
	if _, ok := registry.Skills[sourceID]; !ok {
		errors = append(errors, "source_id does not exist")
	}
	if _, ok := registry.Skills[targetID]; !ok {
		errors = append(errors, "target_id does not exist")
	}
	if !models.IsAllowedRelationType(relationType) {
		errors = append(errors, "relation_type is not allowed")
	}

	var candidate *models.RelationCandidate
	if candidateID != "" {
		candidate = candidateByKey[candidateID]
	}
	if candidate == nil {
		candidate = candidatesByPair[[2]string{sourceID, targetID}]
	}
	if candidate == nil {
		errors = append(errors, "match does not correspond to an input candidate")
	} else if !containsString(candidate.RelationHints, relationType) {
		errors = append(errors, "relation_type is not allowed for the input candidate")
	}

	confidence := 0.0
	switch value := raw["confidence"].(type) {
	case float64:
		confidence = value
	case int:
		confidence = float64(value)
	default:
		if value == nil {
			confidence = 0
		} else if parsed, ok := parseFloatLoose(stringOrEmpty(value)); ok {
			confidence = parsed
		} else {
			errors = append(errors, "confidence is not numeric")
		}
	}
	if confidence < 0 || confidence > 1 {
		errors = append(errors, "confidence must be between 0 and 1")
		confidence = clamp01(confidence)
	}

	reasons := []string{}
	if rawReasons, ok := raw["reasons"].([]any); ok {
		for _, item := range rawReasons {
			if strings.TrimSpace(fmt.Sprintf("%v", item)) != "" {
				reasons = append(reasons, fmt.Sprintf("%v", item))
			}
		}
	}
	supportingFields, ok := raw["supporting_fields"].(map[string]any)
	if !ok {
		supportingFields = map[string]any{}
	}

	if relationType == "can_feed" && candidate != nil {
		sourceOutputs := toSet(validationFieldNames(supportingFields["source_outputs"]))
		targetInputs := toSet(validationFieldNames(supportingFields["target_inputs"]))
		requestedPortMappings := portMappingPairs(supportingFields["port_mappings"])
		directionalEvidence := validationDirectionalEvidence(candidate, sourceID, targetID)
		evidencePortMappings := portMappingPairs(directionalEvidence["port_mappings"])
		evidenceOutputs := map[string]struct{}{}
		rawEvidenceOutputs, _ := directionalEvidence["source_outputs"].([]any)
		for _, item := range rawEvidenceOutputs {
			if itemMap, ok := item.(map[string]any); ok {
				evidenceOutputs[stringOrEmpty(itemMap["name"])] = struct{}{}
			}
		}
		evidenceInputs := map[string]struct{}{}
		rawEvidenceInputs, _ := directionalEvidence["target_inputs"].([]any)
		for _, item := range rawEvidenceInputs {
			if itemMap, ok := item.(map[string]any); ok {
				evidenceInputs[stringOrEmpty(itemMap["name"])] = struct{}{}
			}
		}
		if len(requestedPortMappings) > 0 {
			if !pairsSubset(requestedPortMappings, evidencePortMappings) {
				errors = append(errors, "port_mappings do not match candidate evidence")
			}
			supportingFields = completeSupportingFieldsFromPortMappings(supportingFields, requestedPortMappings)
		} else if len(sourceOutputs) > 0 && len(targetInputs) > 0 {
			if !(setsIntersect(sourceOutputs, evidenceOutputs) && setsIntersect(targetInputs, evidenceInputs)) {
				errors = append(errors, "supporting_fields do not match candidate evidence")
			}
		} else if !((len(evidenceOutputs) > 0 && len(evidenceInputs) > 0) || len(evidencePortMappings) > 0) {
			errors = append(errors, "can_feed has no supported output/input pair")
		}
	}

	threshold, thresholdOK := thresholds[relationType]
	if !thresholdOK {
		threshold = 1.0
	}
	accepted := len(errors) == 0 && confidence >= threshold
	matchCandidateID := candidateID
	if candidate != nil {
		matchCandidateID = candidate.Key()
	}
	match := &models.LLMMatch{
		SourceID:         sourceID,
		TargetID:         targetID,
		RelationType:     relationType,
		Confidence:       confidence,
		Method:           orDefault(stringOrEmpty(raw["method"]), "llm_ontology_match"),
		Reasons:          reasons,
		SupportingFields: supportingFields,
		CandidateID:      matchCandidateID,
		Accepted:         accepted,
		Diagnostics:      errors,
		Raw:              raw,
	}

	if len(errors) > 0 {
		diagnostics = append(diagnostics, models.GraphDiagnostic{
			Stage: "llm_match", Severity: "warning", Code: "rejected_llm_match",
			Message: "LLM match failed validation.",
			SkillID: sourceID,
			Details: map[string]any{"errors": toAnySliceStrings(errors), "match": raw},
		})
	} else if !accepted {
		diagnostics = append(diagnostics, models.GraphDiagnostic{
			Stage: "llm_match", Severity: "info", Code: "low_confidence_llm_match",
			Message: "LLM match is below the relation threshold.",
			SkillID: sourceID,
			Details: map[string]any{"threshold": thresholdValue(thresholds, relationType), "match": match.ToDict()},
		})
	}

	return match, diagnostics
}

// validationFieldNames 校验字段名（对齐 protocol.py:476）。
func validationFieldNames(values any) []string {
	items, ok := values.([]any)
	if !ok {
		return []string{}
	}
	var names []string
	for _, value := range items {
		switch item := value.(type) {
		case string:
			names = append(names, fieldNameFromString(item))
		case map[string]any:
			if name := stringOrEmpty(item["name"]); name != "" {
				names = append(names, name)
			}
		}
	}
	var filtered []string
	for _, name := range names {
		if name != "" {
			filtered = append(filtered, name)
		}
	}
	return filtered
}

// fieldNameFromString 字符串字段名解析（对齐 protocol.py:488）。
func fieldNameFromString(value string) string {
	text := strings.TrimSpace(value)
	if text == "" {
		return ""
	}
	head := strings.TrimSpace(strings.SplitN(text, ":", 2)[0])
	return strings.TrimSpace(strings.SplitN(head, "(", 2)[0])
}

// portMappingPairs 端口映射对集合（对齐 protocol.py:496）。
func portMappingPairs(values any) map[[2]string]struct{} {
	items, ok := values.([]any)
	if !ok {
		return map[[2]string]struct{}{}
	}
	pairs := map[[2]string]struct{}{}
	for _, value := range items {
		valueMap, isMap := value.(map[string]any)
		if !isMap {
			continue
		}
		sourceOutput := strings.TrimSpace(stringOrEmpty(valueMap["source_output"]))
		targetInput := strings.TrimSpace(stringOrEmpty(valueMap["target_input"]))
		if sourceOutput != "" && targetInput != "" {
			pairs[[2]string{sourceOutput, targetInput}] = struct{}{}
		}
	}
	return pairs
}

// completeSupportingFieldsFromPortMappings 由端口映射补全支撑字段（对齐 protocol.py:510）。
func completeSupportingFieldsFromPortMappings(supportingFields map[string]any, pairs map[[2]string]struct{}) map[string]any {
	completed := copyMap(supportingFields)
	if _, ok := completed["source_outputs"]; !ok {
		var sources []string
		for pair := range pairs {
			sources = append(sources, pair[0])
		}
		sort.Strings(sources)
		completed["source_outputs"] = toAnySliceStrings(sources)
	}
	if _, ok := completed["target_inputs"]; !ok {
		var targets []string
		for pair := range pairs {
			targets = append(targets, pair[1])
		}
		sort.Strings(targets)
		completed["target_inputs"] = toAnySliceStrings(targets)
	}
	return completed
}

// validationDirectionalEvidence 校验方向证据（对齐 protocol.py:520）。
func validationDirectionalEvidence(candidate *models.RelationCandidate, sourceID, targetID string) map[string]any {
	directions, isMap := candidate.Evidence["directions"].(map[string]any)
	if isMap {
		if evidence, ok := directions[sourceID+"->"+targetID].(map[string]any); ok {
			return evidence
		}
	}
	return candidate.Evidence
}

// pruneEmptyMap map 版剔除空值（返回 map[string]any）
func pruneEmptyMap(value map[string]any) map[string]any {
	cleaned, _ := pruneEmpty(value).(map[string]any)
	return cleaned
}

// pruneEmpty 递归剔除空值（对齐 protocol.py:533）。
func pruneEmpty(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		cleaned := map[string]any{}
		for key, item := range typed {
			cleanedItem := pruneEmpty(item)
			if !isEmptyLiteral(cleanedItem) {
				cleaned[key] = cleanedItem
			}
		}
		return cleaned
	case []any:
		var cleanedSequence []any
		for _, item := range typed {
			cleanedItem := pruneEmpty(item)
			if !isEmptyLiteral(cleanedItem) {
				cleanedSequence = append(cleanedSequence, cleanedItem)
			}
		}
		if cleanedSequence == nil {
			cleanedSequence = []any{}
		}
		return cleanedSequence
	default:
		return value
	}
}

// isEmptyLiteral Python 空字面量等价（None/""/[]/{}）
func isEmptyLiteral(value any) bool {
	switch typed := value.(type) {
	case nil:
		return true
	case string:
		return typed == ""
	case []any:
		return len(typed) == 0
	case map[string]any:
		return len(typed) == 0
	default:
		return false
	}
}

// protocolDiagnostic 协议诊断（对齐 protocol.py:551）。
func protocolDiagnostic(code, message string) models.GraphDiagnostic {
	return models.GraphDiagnostic{
		Stage: "llm_match", Severity: "warning", Code: code, Message: message,
	}
}

// ──────────────────────────── 小助手 ────────────────────────────

// copyMap map 浅拷贝
func copyMap(m map[string]any) map[string]any {
	merged := make(map[string]any, len(m))
	for key, value := range m {
		merged[key] = value
	}
	return merged
}

// truncate 按字节截断（Python 切片按字符；描述均 ASCII/UTF-8 安全场景，用字节近似并按 rune 边界收敛）
func truncate(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}

// orDefault 空串取默认（对齐 str(x or default)）
func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// containsString 列表包含
func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// parseFloatLoose 宽松浮点解析
func parseFloatLoose(text string) (float64, bool) {
	var value float64
	_, err := fmt.Sscanf(strings.TrimSpace(text), "%g", &value)
	return value, err == nil
}

// clamp01 钳制到 [0,1]（对齐 max(0, min(1, confidence))）
func clamp01(value float64) float64 {
	if value < 0 {
		return 0
	}
	if value > 1 {
		return 1
	}
	return value
}

// toSet 字符串切片转集合
func toSet(values []string) map[string]struct{} {
	set := map[string]struct{}{}
	for _, value := range values {
		set[value] = struct{}{}
	}
	return set
}

// setsIntersect 集合相交
func setsIntersect(a, b map[string]struct{}) bool {
	for key := range a {
		if _, ok := b[key]; ok {
			return true
		}
	}
	return false
}

// pairsSubset 集合包含
func pairsSubset(sub, super map[[2]string]struct{}) bool {
	for key := range sub {
		if _, ok := super[key]; !ok {
			return false
		}
	}
	return true
}

// thresholdValue 阈值取值（缺失返回 nil，对齐 thresholds.get(relation_type)）
func thresholdValue(thresholds map[string]float64, relationType string) any {
	if value, ok := thresholds[relationType]; ok {
		return value
	}
	return nil
}

// toAnySliceStrings 字符串切片转 any 切片
func toAnySliceStrings(values []string) []any {
	result := make([]any, len(values))
	for i, value := range values {
		result[i] = value
	}
	return result
}

// toAnySliceSorted 集合转排序 any 切片
func toAnySliceSorted(set map[string]struct{}) []any {
	values := make([]string, 0, len(set))
	for key := range set {
		values = append(values, key)
	}
	sort.Strings(values)
	return toAnySliceStrings(values)
}
