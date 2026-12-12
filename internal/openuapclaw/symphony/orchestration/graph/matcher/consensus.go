// 顺序交换的 LLM 关系匹配共识合并。
//
// 对应 Python 代码：openjiuwen/symphony/orchestration/graph/matcher/consensus.py（一比一）。
package matcher

import (
	"sort"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/graph/models"
)

// consensusMatchKey 四元组键（source,target,relation,candidateID）
type consensusMatchKey struct {
	sourceID    string
	targetID    string
	relation    string
	candidateID string
}

// ConsensusMatches 共识合并（对齐 consensus.py:10 consensus_matches，步骤顺序不变）。
func ConsensusMatches(firstMatches, secondMatches []*models.LLMMatch) ([]*models.LLMMatch, []models.GraphDiagnostic) {
	firstByKey := map[consensusMatchKey]*models.LLMMatch{}
	for _, match := range firstMatches {
		if match.Accepted {
			firstByKey[matchKey(match)] = match
		}
	}
	secondByKey := map[consensusMatchKey]*models.LLMMatch{}
	for _, match := range secondMatches {
		if match.Accepted {
			secondByKey[matchKey(match)] = match
		}
	}
	firstAllByKey := matchesGroupByKey(firstMatches)
	secondAllByKey := matchesGroupByKey(secondMatches)
	firstByCandidate := matchesGroupByCandidate(firstMatches)
	secondByCandidate := matchesGroupByCandidate(secondMatches)
	sharedKeys := sortedKeyIntersection(firstByKey, secondByKey)
	var consensus []*models.LLMMatch
	var diagnostics []models.GraphDiagnostic

	for _, key := range sharedKeys {
		first := firstByKey[key]
		second := secondByKey[key]
		confidence := first.Confidence
		if second.Confidence < confidence {
			confidence = second.Confidence
		}
		consensus = append(consensus, &models.LLMMatch{
			SourceID:     first.SourceID,
			TargetID:     first.TargetID,
			RelationType: first.RelationType,
			Confidence:   confidence,
			Method:       "llm_consensus_match",
			Reasons:      dedupeStrings(append(append([]string{}, first.Reasons...), second.Reasons...)),
			SupportingFields: mergeSupportingFields(
				first.SupportingFields,
				second.SupportingFields,
			),
			CandidateID: first.CandidateID,
			Accepted:    true,
			Raw: map[string]any{
				"first":             first.Raw,
				"second":            second.Raw,
				"first_confidence":  first.Confidence,
				"second_confidence": second.Confidence,
			},
		})
	}

	for _, key := range sortedKeySymmetricDifference(firstByKey, secondByKey) {
		match, ok := firstByKey[key]
		if !ok {
			match = secondByKey[key]
		}
		presentIn := "second_run"
		missingFrom := "first_run"
		if _, inFirst := firstByKey[key]; inFirst {
			presentIn = "first_run"
			missingFrom = "second_run"
		}
		diagnostics = append(diagnostics, models.GraphDiagnostic{
			Stage:    "llm_match",
			Severity: "info",
			Code:     "no_consensus_match",
			Message:  "LLM match did not appear in both order-swapped runs.",
			SkillID:  match.SourceID,
			Details: map[string]any{
				"candidate_id":           match.CandidateID,
				"source_id":              match.SourceID,
				"target_id":              match.TargetID,
				"relation_type":          match.RelationType,
				"present_in":             presentIn,
				"missing_consensus_from": missingFrom,
				"consensus_key":          matchKeyDetails(key),
				"first_run":              consensusRunDetails(firstByKey[key], firstAllByKey[key], firstByCandidate[match.CandidateID]),
				"second_run":             consensusRunDetails(secondByKey[key], secondAllByKey[key], secondByCandidate[match.CandidateID]),
				"match":                  match.ToDict(),
			},
		})
	}
	return consensus, diagnostics
}

// matchesGroupByKey 按四元组键分组（对齐 consensus.py:87 _matches_by_key）。
func matchesGroupByKey(matches []*models.LLMMatch) map[consensusMatchKey][]*models.LLMMatch {
	grouped := map[consensusMatchKey][]*models.LLMMatch{}
	for _, match := range matches {
		key := matchKey(match)
		grouped[key] = append(grouped[key], match)
	}
	return grouped
}

// matchesGroupByCandidate 按候选分组（对齐 consensus.py:96）。
func matchesGroupByCandidate(matches []*models.LLMMatch) map[string][]*models.LLMMatch {
	grouped := map[string][]*models.LLMMatch{}
	for _, match := range matches {
		grouped[match.CandidateID] = append(grouped[match.CandidateID], match)
	}
	return grouped
}

// consensusRunDetails 单轮详情（对齐 consensus.py:105）。
func consensusRunDetails(acceptedMatch *models.LLMMatch, sameKeyMatches, sameCandidateMatches []*models.LLMMatch) map[string]any {
	status := "not_returned"
	if acceptedMatch != nil {
		status = "accepted"
	} else if len(sameKeyMatches) > 0 {
		status = "same_key_not_accepted"
	} else if len(sameCandidateMatches) > 0 {
		status = "same_candidate_different_match"
	}
	var acceptedDict any
	if acceptedMatch != nil {
		acceptedDict = acceptedMatch.ToDict()
	}
	return map[string]any{
		"status":                 status,
		"accepted_match":         acceptedDict,
		"same_key_matches":       matchesToDicts(sameKeyMatches),
		"same_candidate_matches": matchesToDicts(sameCandidateMatches),
	}
}

// matchKey 四元组键（对齐 consensus.py:128 _match_key）。
func matchKey(match *models.LLMMatch) consensusMatchKey {
	return consensusMatchKey{
		sourceID:    match.SourceID,
		targetID:    match.TargetID,
		relation:    match.RelationType,
		candidateID: match.CandidateID,
	}
}

// matchKeyDetails 键详情（对齐 consensus.py:137）。
func matchKeyDetails(key consensusMatchKey) map[string]any {
	return map[string]any{
		"source_id":     key.sourceID,
		"target_id":     key.targetID,
		"relation_type": key.relation,
		"candidate_id":  key.candidateID,
	}
}

// dedupeStrings 字符串去重保序（对齐 consensus.py:147）。
func dedupeStrings(values []string) []string {
	seen := map[string]struct{}{}
	var result []string
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}

// mergeSupportingFields 支撑字段合并（对齐 consensus.py:158：列表去重字符串合并）。
func mergeSupportingFields(left, right map[string]any) map[string]any {
	merged := copyMap(left)
	for key, value := range right {
		if _, ok := merged[key]; !ok {
			merged[key] = value
			continue
		}
		leftList, leftOK := merged[key].([]any)
		rightList, rightOK := value.([]any)
		if leftOK && rightOK {
			combined := append(append([]any{}, leftList...), rightList...)
			parts := make([]string, 0, len(combined))
			for _, item := range combined {
				parts = append(parts, stringOrEmpty(item))
			}
			deduped := dedupeStrings(parts)
			result := make([]any, len(deduped))
			for i, item := range deduped {
				result[i] = item
			}
			merged[key] = result
		}
	}
	return merged
}

// ──────────────────────────── 小助手 ────────────────────────────

// sortedKeyIntersection 键交集排序
func sortedKeyIntersection(a, b map[consensusMatchKey]*models.LLMMatch) []consensusMatchKey {
	var keys []consensusMatchKey
	for key := range a {
		if _, ok := b[key]; ok {
			keys = append(keys, key)
		}
	}
	sortKeys(keys)
	return keys
}

// sortedKeySymmetricDifference 键对称差排序
func sortedKeySymmetricDifference(a, b map[consensusMatchKey]*models.LLMMatch) []consensusMatchKey {
	var keys []consensusMatchKey
	for key := range a {
		if _, ok := b[key]; !ok {
			keys = append(keys, key)
		}
	}
	for key := range b {
		if _, ok := a[key]; !ok {
			keys = append(keys, key)
		}
	}
	sortKeys(keys)
	return keys
}

// sortKeys 四元组键排序
func sortKeys(keys []consensusMatchKey) {
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].sourceID != keys[j].sourceID {
			return keys[i].sourceID < keys[j].sourceID
		}
		if keys[i].targetID != keys[j].targetID {
			return keys[i].targetID < keys[j].targetID
		}
		if keys[i].relation != keys[j].relation {
			return keys[i].relation < keys[j].relation
		}
		return keys[i].candidateID < keys[j].candidateID
	})
}

// matchesToDicts 判决列表转字典列表
func matchesToDicts(matches []*models.LLMMatch) []any {
	result := make([]any, 0, len(matches))
	for _, match := range matches {
		result = append(result, match.ToDict())
	}
	return result
}
