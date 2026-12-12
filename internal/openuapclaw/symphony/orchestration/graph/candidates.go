// 确定性高召回关系候选生成。
//
// 对应 Python 代码：openjiuwen/symphony/orchestration/graph/candidates/generator.py（一比一）。
package graph

import (
	"fmt"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
)

// logComponent 候选生成日志组件
const logComponent = logger.ComponentAgentCore

// ──────────────────────────── 常量 ────────────────────────────

// priorityRank 优先级名次（对齐 generator.py:23 PRIORITY_RANK）
var priorityRank = map[string]int{"high": 3, "medium": 2, "low": 1}

// ioNamesExcludedFromEdgeBuilding 过于宽泛、不参与精确名连边的名字（对齐 generator.py:26；
// 仍可用于文本索引与语义证据，仅精确 IO 匹配视为泛型）
var ioNamesExcludedFromEdgeBuilding = []string{
	"dependencies",
	"path",
}

// genericContentInputNames 文本强制转换限定为名字明确表示"自由内容"的输入（对齐 generator.py:35）
var genericContentInputNames = map[string]struct{}{
	"body":     {},
	"content":  {},
	"prompt":   {},
	"query":    {},
	"question": {},
	"text":     {},
	"sources":  {},
}

// graphTermLexicon 图谱词法档位（对齐 generator.py:43 _GRAPH_TERM_LEXICON）
var graphTermLexicon = CreateArtifactLexicon(stopTermKeys(DefaultGraphStopTerms), 3, nil)

// dataTypeVocab 数据类型词表（对齐 generator.py:_DATA_TYPE_VOCAB）
var dataTypeVocab = shared.DefaultVocabulary()

// ──────────────────────────── 结构体 ────────────────────────────

// CandidateGenerator 高召回 Skill-Skill 关系候选生成器（对齐 generator.py:58）。
type CandidateGenerator struct {
	// MaxCandidatesPerSkillRelation 每技能对最大候选数
	MaxCandidatesPerSkillRelation int
	// MaxPortMappingsPerCandidate 每候选最大端口映射数
	MaxPortMappingsPerCandidate int
	// MaxExactIOPairFanout 精确 IO 对扇出上限
	MaxExactIOPairFanout int
	// evidenceMerger 方向证据合并器
	evidenceMerger *CandidateEvidenceMerger
	// lexicon 词法档位
	lexicon *ArtifactLexicon
}

// NewCandidateGenerator 构造（对齐 generator.py:61 __init__）。
func NewCandidateGenerator(maxCandidatesPerSkillRelation, maxPortMappingsPerCandidate, maxExactIOPairFanout int) *CandidateGenerator {
	if maxPortMappingsPerCandidate < 1 {
		maxPortMappingsPerCandidate = 1
	}
	if maxExactIOPairFanout < 1 {
		maxExactIOPairFanout = 1
	}
	return &CandidateGenerator{
		MaxCandidatesPerSkillRelation: maxCandidatesPerSkillRelation,
		MaxPortMappingsPerCandidate:   maxPortMappingsPerCandidate,
		MaxExactIOPairFanout:          maxExactIOPairFanout,
		evidenceMerger:                NewCandidateEvidenceMerger(maxPortMappingsPerCandidate),
		lexicon: CreateArtifactLexicon(
			stopTermKeys(DefaultGraphStopTerms),
			3,
			ioNamesExcludedFromEdgeBuilding,
		),
	}
}

// DefaultCandidateGenerator 默认参数构造（对齐 Python 默认值 32/12/64）。
func DefaultCandidateGenerator() *CandidateGenerator {
	return NewCandidateGenerator(32, 12, 64)
}

// Generate 生成候选（对齐 generator.py:81 generate，步骤顺序不变）。
func (g *CandidateGenerator) Generate(registry *SkillRegistry) []*RelationCandidate {
	skills := registry.OrderedSkills()
	termsBySkill := map[string]map[string]struct{}{}
	for _, skill := range skills {
		termsBySkill[skill.ID] = skillTerms(skill)
	}
	indexes := NewCandidateIndexes()
	indexes.FromSkills(skills)
	candidates := map[candidateKey]*RelationCandidate{}

	logger.Debug(logComponent).Int("skill_count", len(skills)).Msg("candidate_generation_start")
	g.addExactIOCandidates(indexes, candidates)
	g.addSemanticOverlapCandidates(skills, termsBySkill, candidates)
	g.addTextualCoercionCandidates(skills, termsBySkill, candidates)

	ordered := sortCandidatesMap(candidates)
	limited := g.limitPerSkillRelation(ordered)
	logger.Debug(logComponent).
		Int("generated_count", len(ordered)).
		Int("emitted_count", len(limited)).
		Msg("candidate_generation_done")
	return limited
}

// addExactIOCandidates 精确 IO 匹配候选（对齐 generator.py:109，步骤顺序不变）。
func (g *CandidateGenerator) addExactIOCandidates(indexes *CandidateIndexes, candidates map[candidateKey]*RelationCandidate) {
	for _, name := range sortedIntersection(keysOf(indexes.byOutputName), keysOf(indexes.byInputName)) {
		if g.lexicon.IsGenericIOName(name) {
			logger.Debug(logComponent).
				Str("reason", "generic_io_name").
				Str("method", "exact_io_match").
				Str("name", name).
				Str("output_skills", strings.Join(sortedSet(indexes.byOutputName[name]), ",")).
				Str("input_skills", strings.Join(sortedSet(indexes.byInputName[name]), ",")).
				Msg("candidate_skipped")
			continue
		}
		pairFanout := len(indexes.byOutputName[name]) * len(indexes.byInputName[name])
		if pairFanout > g.MaxExactIOPairFanout {
			logger.Debug(logComponent).
				Str("reason", "max_exact_io_pair_fanout").
				Str("method", "exact_io_match").
				Str("name", name).
				Int("fanout", pairFanout).
				Int("limit", g.MaxExactIOPairFanout).
				Str("output_skills", strings.Join(sortedSet(indexes.byOutputName[name]), ",")).
				Str("input_skills", strings.Join(sortedSet(indexes.byInputName[name]), ",")).
				Msg("candidate_skipped")
			continue
		}
		for _, sourceID := range sortedSet(indexes.byOutputName[name]) {
			for _, targetID := range sortedSet(indexes.byInputName[name]) {
				if sourceID == targetID {
					continue
				}
				sourceOutputs := indexes.outputsBySkillName[skillNameKey{sourceID, name}]
				targetInputs := indexes.inputsBySkillName[skillNameKey{targetID, name}]
				var portMappings []map[string]any
				for _, output := range sourceOutputs {
					for _, parameter := range targetInputs {
						if !canFeedByExactOrSubtype(output.Type, parameter.Type) {
							continue
						}
						portMappings = append(portMappings, portMapping(
							output, parameter,
							"exact_io_match",
							matchReasonExactIO(output.Type, parameter.Type),
						))
					}
				}
				if len(portMappings) == 0 {
					continue
				}
				g.mergeCandidate(candidates, &RelationCandidate{
					SourceID:         sourceID,
					TargetID:         targetID,
					RelationHints:    []string{"can_feed"},
					CandidateMethods: []string{"exact_io_match"},
					Priority:         "high",
					Evidence: map[string]any{
						"matched_terms":  []string{name},
						"source_outputs": dictsToAny(specsToDictsArtifacts(sourceOutputs)),
						"target_inputs":  dictsToAny(specsToDictsParameters(targetInputs)),
						"port_mappings":  dictsToAny(portMappings),
					},
				})
			}
		}
	}
}

// addSemanticOverlapCandidates 语义重叠候选（对齐 generator.py:181，步骤顺序不变）。
func (g *CandidateGenerator) addSemanticOverlapCandidates(
	skills []fingerprint.FingerprintLike,
	skillTerms map[string]map[string]struct{},
	candidates map[candidateKey]*RelationCandidate,
) {
	for _, source := range skills {
		sourceTerms := skillTerms[source.ID]
		for _, target := range skills {
			if source.ID == target.ID {
				continue
			}
			targetTerms := skillTerms[target.ID]
			sharedTerms := sortedSetIntersection(sourceTerms, targetTerms)
			for _, output := range source.Outputs {
				for _, parameter := range target.Inputs {
					if output.Name == parameter.Name && g.lexicon.IsGenericIOName(output.Name) {
						continue
					}
					usesRemoteReference := canFeedByRemoteReference(output, parameter)
					if !usesRemoteReference {
						if !canFeedByType(output.Type, parameter.Type) {
							continue
						}
						if !hasSemanticOverlap(output, parameter) {
							continue
						}
					}
					reason := matchReasonSemanticOverlap(output, parameter)
					if usesRemoteReference {
						reason = matchReasonRemoteReference(output, parameter)
					}
					mapping := portMapping(output, parameter, "semantic_overlap_match", reason)
					g.mergeCandidate(candidates, &RelationCandidate{
						SourceID:         source.ID,
						TargetID:         target.ID,
						RelationHints:    []string{"can_feed"},
						CandidateMethods: []string{"semantic_overlap_match"},
						Priority:         "medium",
						Evidence: map[string]any{
							"matched_terms":  sharedTerms,
							"source_outputs": []any{output.ToDict()},
							"target_inputs":  []any{parameter.ToDict()},
							"port_mappings":  []any{mapping},
							"matched_types":  []string{output.Type + "->" + parameter.Type},
						},
					})
				}
			}
		}
	}
}

// addTextualCoercionCandidates 文本强制转换候选（对齐 generator.py:235，步骤顺序不变）。
func (g *CandidateGenerator) addTextualCoercionCandidates(
	skills []fingerprint.FingerprintLike,
	skillTerms map[string]map[string]struct{},
	candidates map[candidateKey]*RelationCandidate,
) {
	for _, source := range skills {
		sourceTerms := skillTerms[source.ID]
		for _, target := range skills {
			if source.ID == target.ID {
				continue
			}
			targetTerms := skillTerms[target.ID]
			sharedTerms := sortedSetIntersection(sourceTerms, targetTerms)
			for _, output := range source.Outputs {
				for _, parameter := range target.Inputs {
					if !canFeedByType(output.Type, parameter.Type) {
						continue
					}
					inputTerms := tokenize(parameter.Name + " " + parameter.Description)
					if !canFeedViaTextualCoercion(output, parameter, inputTerms) {
						continue
					}
					mapping := portMapping(output, parameter, "textual_coercion_match", matchReasonTextualCoercion(output, parameter))
					g.mergeCandidate(candidates, &RelationCandidate{
						SourceID:         source.ID,
						TargetID:         target.ID,
						RelationHints:    []string{"can_feed"},
						CandidateMethods: []string{"textual_coercion_match"},
						Priority:         "low",
						Evidence: map[string]any{
							"matched_terms":  sharedTerms,
							"source_outputs": []any{output.ToDict()},
							"target_inputs":  []any{parameter.ToDict()},
							"port_mappings":  []any{mapping},
							"matched_types":  []string{output.Type + "->" + parameter.Type},
						},
					})
				}
			}
		}
	}
}

// mergeCandidate 合并候选进映射（对齐 generator.py:286 _merge_candidate）。
func (g *CandidateGenerator) mergeCandidate(candidates map[candidateKey]*RelationCandidate, candidate *RelationCandidate) {
	var relationHints []string
	for _, hint := range candidate.RelationHints {
		if IsAllowedRelationType(hint) {
			relationHints = append(relationHints, hint)
		}
	}
	if len(relationHints) == 0 {
		return
	}
	debugCandidateGenerated(candidate, relationHints)
	key := candidateKey{candidate.SourceID, candidate.TargetID}
	existing := candidates[key]
	if existing == nil {
		candidates[key] = g.evidenceMerger.create(candidate, relationHints)
		return
	}
	candidates[key] = g.evidenceMerger.merge(existing, candidate, relationHints)
}

// limitPerSkillRelation 每源技能限流（对齐 generator.py:303，步骤顺序不变）。
func (g *CandidateGenerator) limitPerSkillRelation(candidates []*RelationCandidate) []*RelationCandidate {
	buckets := map[string][]*RelationCandidate{}
	for _, candidate := range candidates {
		buckets[candidate.SourceID] = append(buckets[candidate.SourceID], candidate)
	}

	var limited []*RelationCandidate
	for _, key := range sortedMapKeys(buckets) {
		bucket := buckets[key]
		sort.SliceStable(bucket, func(i, j int) bool {
			return candidateLimitLess(bucket[i], bucket[j])
		})
		limit := g.MaxCandidatesPerSkillRelation
		kept := bucket
		dropped := []*RelationCandidate(nil)
		if len(bucket) > limit {
			kept = bucket[:limit]
			dropped = bucket[limit:]
		}
		limited = append(limited, kept...)
		for _, candidate := range dropped {
			logger.Debug(logComponent).
				Str("reason", "max_candidates_per_skill_relation").
				Str("source", candidate.SourceID).
				Str("target", candidate.TargetID).
				Str("priority", candidate.Priority).
				Str("methods", strings.Join(candidate.CandidateMethods, ",")).
				Str("relation_hints", strings.Join(candidate.RelationHints, ",")).
				Int("limit", g.MaxCandidatesPerSkillRelation).
				Msg("candidate_skipped")
		}
	}
	sort.SliceStable(limited, func(i, j int) bool {
		return candidateOrderLess(limited[i], limited[j])
	})
	return limited
}

// CandidateIndexes 候选生成双索引（对齐 generator.py:346 CandidateIndexes）。
type CandidateIndexes struct {
	// byOutputName 产物名 → 源技能集合
	byOutputName map[string]map[string]struct{}
	// byInputName 输入名 → 目标技能集合
	byInputName map[string]map[string]struct{}
	// outputsBySkillName (技能ID, 名) → 产物规格列表
	outputsBySkillName map[skillNameKey][]fingerprint.ArtifactSpec
	// inputsBySkillName (技能ID, 名) → 参数规格列表
	inputsBySkillName map[skillNameKey][]fingerprint.ParameterSpec
}

// skillNameKey (技能ID, IO名) 复合键
type skillNameKey struct {
	skillID string
	name    string
}

// candidateKey (源ID, 目标ID) 复合键
type candidateKey struct {
	sourceID string
	targetID string
}

// NewCandidateIndexes 构造空索引（对齐 generator.py:347 __init__）。
func NewCandidateIndexes() *CandidateIndexes {
	return &CandidateIndexes{
		byOutputName:       map[string]map[string]struct{}{},
		byInputName:        map[string]map[string]struct{}{},
		outputsBySkillName: map[skillNameKey][]fingerprint.ArtifactSpec{},
		inputsBySkillName:  map[skillNameKey][]fingerprint.ParameterSpec{},
	}
}

// FromSkills 由技能集构建索引（对齐 generator.py:354 from_skills）。
func (idx *CandidateIndexes) FromSkills(skills []fingerprint.FingerprintLike) {
	for _, skill := range skills {
		for _, output := range skill.Outputs {
			addToSet(idx.byOutputName, output.Name, skill.ID)
			idx.outputsBySkillName[skillNameKey{skill.ID, output.Name}] = append(
				idx.outputsBySkillName[skillNameKey{skill.ID, output.Name}], output)
		}
		for _, parameter := range skill.Inputs {
			addToSet(idx.byInputName, parameter.Name, skill.ID)
			idx.inputsBySkillName[skillNameKey{skill.ID, parameter.Name}] = append(
				idx.inputsBySkillName[skillNameKey{skill.ID, parameter.Name}], parameter)
		}
	}
}

// CandidateEvidenceMerger 重复 source-target 候选的方向证据合并器（对齐 generator.py:366）。
type CandidateEvidenceMerger struct {
	// maxPortMappings 端口映射上限
	maxPortMappings int
}

// NewCandidateEvidenceMerger 构造（对齐 generator.py:369 __init__）。
func NewCandidateEvidenceMerger(maxPortMappings int) *CandidateEvidenceMerger {
	if maxPortMappings < 1 {
		maxPortMappings = 1
	}
	return &CandidateEvidenceMerger{maxPortMappings: maxPortMappings}
}

// create 新建候选并限流端口映射（对齐 generator.py:372 create）。
func (m *CandidateEvidenceMerger) create(candidate *RelationCandidate, relationHints []string) *RelationCandidate {
	return m.limitPortMappings(&RelationCandidate{
		SourceID:         candidate.SourceID,
		TargetID:         candidate.TargetID,
		RelationHints:    sortedUnique(relationHints),
		CandidateMethods: sortedUnique(candidate.CandidateMethods),
		Priority:         candidate.Priority,
		Evidence:         directionalEvidence(candidate),
	})
}

// merge 合并既有与新增候选（对齐 generator.py:388 merge）。
func (m *CandidateEvidenceMerger) merge(existing, candidate *RelationCandidate, relationHints []string) *RelationCandidate {
	priority := existing.Priority
	if rankOf(candidate.Priority) > rankOf(existing.Priority) {
		priority = candidate.Priority
	}
	evidence := mergeDirectionalEvidence(existing.Evidence, directionalEvidence(candidate))
	hints := sortedSetUnion(existing.RelationHints, relationHints)
	methods := sortedSetUnion(existing.CandidateMethods, candidate.CandidateMethods)
	return m.limitPortMappings(&RelationCandidate{
		SourceID:         existing.SourceID,
		TargetID:         existing.TargetID,
		RelationHints:    hints,
		CandidateMethods: methods,
		Priority:         priority,
		Evidence:         evidence,
	})
}

// directionalEvidence 方向证据封装（对齐 generator.py:415 _directional_evidence）。
func directionalEvidence(candidate *RelationCandidate) map[string]any {
	directionKey := candidate.SourceID + "->" + candidate.TargetID
	return map[string]any{
		"directions": map[string]any{directionKey: candidate.Evidence},
	}
}

// limitPortMappings 端口映射限流（对齐 generator.py:419 _limit_port_mappings）。
func (m *CandidateEvidenceMerger) limitPortMappings(candidate *RelationCandidate) *RelationCandidate {
	return limitPortMappingsForCandidate(candidate, m.maxPortMappings)
}

// ──────────────────────────── 导出函数 ────────────────────────────

// mergeEvidence 证据合并（对齐 generator.py:423 _merge_evidence）。
func mergeEvidence(left, right map[string]any) map[string]any {
	merged := copyMap(left)
	for key, value := range right {
		if _, ok := merged[key]; !ok {
			merged[key] = value
			continue
		}
		existing := merged[key]
		existingList, okL := existing.([]any)
		valueList, okR := value.([]any)
		if okL && okR {
			mergedValue := dedupeList(append(append([]any{}, existingList...), valueList...))
			if key == "matched_types" {
				merged[key] = sortedAnyStrings(mergedValue)
			} else {
				merged[key] = mergedValue
			}
		}
	}
	return merged
}

// mergeDirectionalEvidence 方向证据合并（对齐 generator.py:442）。
func mergeDirectionalEvidence(left, right map[string]any) map[string]any {
	merged := copyMap(left)
	leftDirections, _ := merged["directions"].(map[string]any)
	rightDirections, _ := right["directions"].(map[string]any)
	directions := copyMap(leftDirections)
	for direction, evidence := range rightDirections {
		existing, ok := directions[direction]
		_, existingMap := existing.(map[string]any)
		_, evidenceMap := evidence.(map[string]any)
		if ok && existingMap && evidenceMap {
			directions[direction] = mergeEvidence(existing.(map[string]any), evidence.(map[string]any))
		} else {
			directions[direction] = evidence
		}
	}
	merged["directions"] = directions
	return merged
}

// limitPortMappingsForCandidate 候选级端口映射限流（对齐 generator.py:459）。
func limitPortMappingsForCandidate(candidate *RelationCandidate, maxPortMappings int) *RelationCandidate {
	directions := map[string]any{}
	rawDirections, _ := candidate.Evidence["directions"].(map[string]any)
	for direction, evidence := range rawDirections {
		evidenceMap, ok := evidence.(map[string]any)
		if !ok {
			directions[direction] = evidence
			continue
		}
		limitedEvidence := copyMap(evidenceMap)
		var mappings []map[string]any
		rawMappings, _ := limitedEvidence["port_mappings"].([]any)
		for _, rawMapping := range rawMappings {
			if mapping, ok := rawMapping.(map[string]any); ok {
				mappings = append(mappings, mapping)
			}
		}
		sort.SliceStable(mappings, func(i, j int) bool {
			return portMappingSortLess(mappings[i], mappings[j])
		})
		deduped := dedupePortMappings(mappings)
		if len(deduped) > maxPortMappings {
			deduped = deduped[:maxPortMappings]
		}
		limitedEvidence["port_mappings"] = dictsToAny(deduped)
		directions[direction] = limitedEvidence
	}
	merged := copyMap(candidate.Evidence)
	merged["directions"] = directions
	return &RelationCandidate{
		SourceID:         candidate.SourceID,
		TargetID:         candidate.TargetID,
		RelationHints:    candidate.RelationHints,
		CandidateMethods: candidate.CandidateMethods,
		Priority:         candidate.Priority,
		Evidence:         merged,
	}
}

// candidateQualityRank 候选质量名次（对齐 generator.py:484，四元组升序=质量降序）。
func candidateQualityRank(candidate *RelationCandidate) [4]int {
	portMappingCount := 0
	contentInputCount := 0
	rawDirections, _ := candidate.Evidence["directions"].(map[string]any)
	for _, evidence := range rawDirections {
		evidenceMap, ok := evidence.(map[string]any)
		if !ok {
			continue
		}
		rawMappings, _ := evidenceMap["port_mappings"].([]any)
		for _, rawMapping := range rawMappings {
			mapping, ok := rawMapping.(map[string]any)
			if !ok {
				continue
			}
			portMappingCount++
			targetInput, _ := mapping["target_input"].(string)
			if _, isGeneric := genericContentInputNames[targetInput]; isGeneric {
				contentInputCount++
			}
		}
		rawTargetInputs, _ := evidenceMap["target_inputs"].([]any)
		for _, item := range rawTargetInputs {
			itemMap, ok := item.(map[string]any)
			if !ok {
				continue
			}
			name, _ := itemMap["name"].(string)
			if _, isGeneric := genericContentInputNames[name]; isGeneric {
				contentInputCount++
			}
		}
	}
	methodCount := len(uniqueStrings(candidate.CandidateMethods))
	hasMappings := 0
	if portMappingCount > 0 {
		hasMappings = 1
	}
	return [4]int{-methodCount, -hasMappings, -portMappingCount, -contentInputCount}
}

// dedupePortMappings 端口映射去重（对齐 generator.py:509，按 marker 首见保留）。
func dedupePortMappings(values []map[string]any) []map[string]any {
	type marker struct {
		sourceOutput, sourceType, targetInput, targetType string
	}
	seen := map[marker]struct{}{}
	var result []map[string]any
	for _, value := range values {
		m := marker{
			sourceOutput: stringFromAny(value["source_output"]),
			sourceType:   stringFromAny(value["source_type"]),
			targetInput:  stringFromAny(value["target_input"]),
			targetType:   stringFromAny(value["target_type"]),
		}
		if _, ok := seen[m]; ok {
			continue
		}
		seen[m] = struct{}{}
		result = append(result, value)
	}
	return result
}

// portMappingSortLess 端口映射排序（对齐 generator.py:526：exact 优先，再按名）。
func portMappingSortLess(a, b map[string]any) bool {
	rankA, rankB := 1, 1
	if stringFromAny(a["match_method"]) == "exact_io_match" {
		rankA = 0
	}
	if stringFromAny(b["match_method"]) == "exact_io_match" {
		rankB = 0
	}
	if rankA != rankB {
		return rankA < rankB
	}
	sA, sB := stringFromAny(a["source_output"]), stringFromAny(b["source_output"])
	if sA != sB {
		return sA < sB
	}
	return stringFromAny(a["target_input"]) < stringFromAny(b["target_input"])
}

// dedupeList 列表去重（对齐 generator.py:535，按 repr 首见保留；Go 侧用 fmt.Sprintf %v 近似 repr）。
func dedupeList(values []any) []any {
	seen := map[string]struct{}{}
	var result []any
	for _, value := range values {
		marker := fmt.Sprintf("%v", value)
		if _, ok := seen[marker]; ok {
			continue
		}
		seen[marker] = struct{}{}
		result = append(result, value)
	}
	return result
}

// debugCandidateGenerated 候选生成调试日志（对齐 generator.py:547）。
func debugCandidateGenerated(candidate *RelationCandidate, relationHints []string) {
	logger.Debug(logComponent).
		Str("source", candidate.SourceID).
		Str("target", candidate.TargetID).
		Str("priority", candidate.Priority).
		Str("methods", strings.Join(candidate.CandidateMethods, ",")).
		Str("relation_hints", strings.Join(relationHints, ",")).
		Str("matched_terms", anySliceJoin(candidate.Evidence["matched_terms"])).
		Str("matched_types", anySliceJoin(candidate.Evidence["matched_types"])).
		Msg("candidate_generated")
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// skillTerms 技能词法 token（对齐 generator.py:570 _skill_terms）。
func skillTerms(skill fingerprint.FingerprintLike) map[string]struct{} {
	terms := map[string]struct{}{}
	chunks := []string{skill.ID, skill.Name, skill.Description}
	for _, item := range skill.Inputs {
		chunks = append(chunks, item.Name, item.Description)
	}
	for _, item := range skill.Outputs {
		chunks = append(chunks, item.Name, item.Description)
	}
	for _, chunk := range chunks {
		for term := range tokenize(chunk) {
			terms[term] = struct{}{}
		}
	}
	return terms
}

// hasSemanticOverlap 语义重叠判定（对齐 generator.py:582）。
func hasSemanticOverlap(output fingerprint.ArtifactSpec, parameter fingerprint.ParameterSpec) bool {
	if output.Name == parameter.Name {
		return true
	}
	outputTerms := tokenize(output.Name + " " + output.Description)
	inputTerms := tokenize(parameter.Name + " " + parameter.Description)
	return setsIntersect(outputTerms, inputTerms)
}

// canFeedByType 类型可供判定（对齐 generator.py:593）。
func canFeedByType(outputType, inputType string) bool {
	return dataTypeVocab.CanFeedByType(outputType, inputType)
}

// canFeedByRemoteReference 远程引用判定（对齐 generator.py:597）。
func canFeedByRemoteReference(output fingerprint.ArtifactSpec, parameter fingerprint.ParameterSpec) bool {
	if output.Type != "url" {
		return false
	}
	if parameter.Type != "file" && parameter.Type != "image" && parameter.Type != "text" {
		return false
	}
	return acceptsRemoteReference(parameter)
}

// acceptsRemoteReference 接受远程引用判定（对齐 generator.py:605）。
func acceptsRemoteReference(parameter fingerprint.ParameterSpec) bool {
	inference := shared.InferFromIOSemantics(parameter.Name, parameter.Description)
	return inference != nil && inference.DataType == "url"
}

// canFeedByExactOrSubtype 精确或子类型判定（对齐 generator.py:613）。
func canFeedByExactOrSubtype(outputType, inputType string) bool {
	if outputType == inputType {
		return true
	}
	return dataTypeVocab.IsSubtype(outputType, inputType)
}

// canFeedViaTextualCoercion 文本强制转换判定（对齐 generator.py:619）。
func canFeedViaTextualCoercion(output fingerprint.ArtifactSpec, parameter fingerprint.ParameterSpec, inputTerms map[string]struct{}) bool {
	if !shared.ContentCarrierTypes[output.Type] {
		return false
	}
	if !shared.ContentCarrierTypes[parameter.Type] {
		return false
	}
	return isGenericContentInput(parameter, inputTerms)
}

// isGenericContentInput 泛型内容输入判定（对齐 generator.py:633）。
func isGenericContentInput(parameter fingerprint.ParameterSpec, inputTerms map[string]struct{}) bool {
	if _, ok := genericContentInputNames[parameter.Name]; ok {
		return true
	}
	return setsIntersect(inputTerms, genericContentInputNames)
}

// portMapping 端口映射证据（对齐 generator.py:637 _port_mapping）。
func portMapping(output fingerprint.ArtifactSpec, parameter fingerprint.ParameterSpec, matchMethod, matchReason string) map[string]any {
	return map[string]any{
		"source_output": output.Name,
		"source_type":   output.Type,
		"target_input":  parameter.Name,
		"target_type":   parameter.Type,
		"match_reason":  matchReason,
		"match_method":  matchMethod,
	}
}

// matchReasonExactIO 精确匹配理由（对齐 generator.py:654）。
func matchReasonExactIO(outputType, inputType string) string {
	if outputType == inputType {
		return "source output and target input share the same normalized name and type"
	}
	return "source output type '" + outputType + "' is a subtype of target input type '" + inputType + "'"
}

// matchReasonSemanticOverlap 语义重叠理由（对齐 generator.py:660）。
func matchReasonSemanticOverlap(output fingerprint.ArtifactSpec, parameter fingerprint.ParameterSpec) string {
	if output.Name == parameter.Name {
		return "source output and target input share the same normalized name"
	}
	return "source output and target input share semantic terms"
}

// matchReasonRemoteReference 远程引用理由（对齐 generator.py:669）。
func matchReasonRemoteReference(_ fingerprint.ArtifactSpec, _ fingerprint.ParameterSpec) string {
	return "source output URL can satisfy target file-like input that accepts remote references"
}

// matchReasonTextualCoercion 文本转换理由（对齐 generator.py:677）。
func matchReasonTextualCoercion(_ fingerprint.ArtifactSpec, _ fingerprint.ParameterSpec) string {
	return "textual output can be coerced to generic content input"
}

// tokenize 词法分词委托（对齐 generator.py:685 _tokenize）。
func tokenize(text string) map[string]struct{} {
	return graphTermLexicon.Tokenize(text)
}

// ──────────────────────────── 排序/集合小助手 ────────────────────────────

// rankOf 优先级名次（未知优先级为 0，对齐 PRIORITY_RANK.get(item.priority, 0)）。
func rankOf(priority string) int {
	if rank, ok := priorityRank[priority]; ok {
		return rank
	}
	return 0
}

// stopTermKeys 停用词 map 转切片
func stopTermKeys(terms map[string]struct{}) []string {
	keys := make([]string, 0, len(terms))
	for key := range terms {
		keys = append(keys, key)
	}
	return keys
}

// addToSet 集合添加（自动建桶）
func addToSet(m map[string]map[string]struct{}, key, value string) {
	if m[key] == nil {
		m[key] = map[string]struct{}{}
	}
	m[key][value] = struct{}{}
}

// keysOf map 键列表
func keysOf(m map[string]map[string]struct{}) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	return keys
}

// sortedIntersection 两键集排序交集
func sortedIntersection(a, b []string) []string {
	setA := map[string]struct{}{}
	for _, item := range a {
		setA[item] = struct{}{}
	}
	var result []string
	for _, item := range b {
		if _, ok := setA[item]; ok {
			result = append(result, item)
		}
	}
	sort.Strings(result)
	return result
}

// sortedSet 集合排序键
func sortedSet(set map[string]struct{}) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// sortedSetIntersection 两 token 集排序交集
func sortedSetIntersection(a, b map[string]struct{}) []string {
	var result []string
	for key := range a {
		if _, ok := b[key]; ok {
			result = append(result, key)
		}
	}
	sort.Strings(result)
	return result
}

// sortedSetUnion 并集排序
func sortedSetUnion(a, b []string) []string {
	set := map[string]struct{}{}
	for _, item := range a {
		set[item] = struct{}{}
	}
	for _, item := range b {
		set[item] = struct{}{}
	}
	return sortedSet(set)
}

// sortedUnique 去重排序
func sortedUnique(values []string) []string {
	return sortedSet(toSet(values))
}

// uniqueStrings 去重（保序）
func uniqueStrings(values []string) []string {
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

// toSet 切片转集合
func toSet(values []string) map[string]struct{} {
	set := make(map[string]struct{}, len(values))
	for _, value := range values {
		set[value] = struct{}{}
	}
	return set
}

// setsIntersect 集合是否相交
func setsIntersect(a, b map[string]struct{}) bool {
	for key := range a {
		if _, ok := b[key]; ok {
			return true
		}
	}
	return false
}

// copyMap map 浅拷贝
func copyMap(m map[string]any) map[string]any {
	merged := make(map[string]any, len(m))
	for key, value := range m {
		merged[key] = value
	}
	return merged
}

// sortedMapKeys map 键排序
func sortedMapKeys[T any](m map[string]T) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// stringFromAny any 转 string（nil → 空串，对齐 str(value or "")）
func stringFromAny(value any) string {
	if value == nil {
		return ""
	}
	if s, ok := value.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", value)
}

// dictsToAny map 切片转 any 切片
func dictsToAny(values []map[string]any) []any {
	result := make([]any, len(values))
	for i, value := range values {
		result[i] = value
	}
	return result
}

// specsToDictsArtifacts 产物规格转字典列表
func specsToDictsArtifacts(specs []fingerprint.ArtifactSpec) []map[string]any {
	result := make([]map[string]any, len(specs))
	for i, spec := range specs {
		result[i] = spec.ToDict()
	}
	return result
}

// specsToDictsParameters 参数规格转字典列表
func specsToDictsParameters(specs []fingerprint.ParameterSpec) []map[string]any {
	result := make([]map[string]any, len(specs))
	for i, spec := range specs {
		result[i] = spec.ToDict()
	}
	return result
}

// anySliceJoin any 列表逗号连接（对齐 ",".join(str(item) ...)）
func anySliceJoin(value any) string {
	items, _ := value.([]any)
	parts := make([]string, 0, len(items))
	for _, item := range items {
		parts = append(parts, stringFromAny(item))
	}
	return strings.Join(parts, ",")
}

// sortedAnyStrings any 列表转排序字符串列表（对齐 sorted(str(item) ...)）
func sortedAnyStrings(values []any) []string {
	parts := make([]string, 0, len(values))
	for _, item := range values {
		parts = append(parts, stringFromAny(item))
	}
	sort.Strings(parts)
	return parts
}

// candidateOrderLess 生成序比较（对齐 generate 的 sort key）
func candidateOrderLess(a, b *RelationCandidate) bool {
	if a.SourceID != b.SourceID {
		return a.SourceID < b.SourceID
	}
	rankA, rankB := rankOf(a.Priority), rankOf(b.Priority)
	if rankA != rankB {
		return rankA > rankB
	}
	if a.TargetID != b.TargetID {
		return a.TargetID < b.TargetID
	}
	return strings.Join(a.RelationHints, ",") < strings.Join(b.RelationHints, ",")
}

// candidateLimitLess 限流序比较（对齐 _limit_per_skill_relation 的 sort key）
func candidateLimitLess(a, b *RelationCandidate) bool {
	rankA, rankB := rankOf(a.Priority), rankOf(b.Priority)
	if rankA != rankB {
		return rankA > rankB
	}
	qualityA, qualityB := candidateQualityRank(a), candidateQualityRank(b)
	if qualityA != qualityB {
		return qualityA[0] < qualityB[0] || qualityA[1] < qualityB[1] || qualityA[2] < qualityB[2] || qualityA[3] < qualityB[3]
	}
	if a.TargetID != b.TargetID {
		return a.TargetID < b.TargetID
	}
	return strings.Join(a.RelationHints, ",") < strings.Join(b.RelationHints, ",")
}

// sortCandidatesMap 候选映射转生成序切片
func sortCandidatesMap(candidates map[candidateKey]*RelationCandidate) []*RelationCandidate {
	ordered := make([]*RelationCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		ordered = append(ordered, candidate)
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		return candidateOrderLess(ordered[i], ordered[j])
	})
	return ordered
}
