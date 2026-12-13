// 离线能力图谱构建管线（完整六阶段）。
//
// 对应 Python 代码：openjiuwen/symphony/orchestration/graph/build.py（一比一）。
package graph

import (
	"context"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared/fingerprint"
)

// ──────────────────────────── 常量 ────────────────────────────

// RelationResolver 关系裁决器协议（对齐 build.py:31 _RelationResolver Protocol；
// 由 matcher.OntologyMatcher 实现）。
type RelationResolver interface {
	// Match 解析一次构建的关系候选
	Match(ctx context.Context, registry *SkillRegistry, candidates []*RelationCandidate) ([]*LLMMatch, error)
	// ManifestMetadata 返回 manifest 安全元数据
	ManifestMetadata() (map[string]any, error)
	// ResolverThresholds 返回关系阈值（对齐 Python thresholds 属性）
	ResolverThresholds() map[string]float64
	// ResolverDiagnostics 返回诊断（对齐 Python diagnostics 属性）
	ResolverDiagnostics() []GraphDiagnostic
}

// GraphBuildPipeline 完整内部图谱构建管线（对齐 build.py:60 GraphBuildPipeline）。
type GraphBuildPipeline struct {
	// resolver 关系裁决器
	resolver RelationResolver
	// candidateGenerator 候选生成器
	candidateGenerator *CandidateGenerator
}

// ──────────────────────────── 枚举 ────────────────────────────
// GraphProgress 构建进度回调（对齐 build.py:21 GraphProgress）。
type GraphProgress func(stage string, details map[string]any)

// ──────────────────────────── 全局变量 ────────────────────────────
// ioNamesExcludedFromExactLookup 精确查询排除的泛型名（对齐 build.py:22）
var ioNamesExcludedFromExactLookup = []string{"dependencies", "path"}

// graphTermLexiconBuild 管线词法档位（对齐 build.py:24 _GRAPH_TERM_LEXICON）
var graphTermLexiconBuild = CreateArtifactLexicon(stopTermKeys(DefaultGraphStopTerms), 3, nil)

// ──────────────────────────── 导出函数 ────────────────────────────
// NewGraphBuildPipeline 构造（对齐 build.py:63 __init__）。
func NewGraphBuildPipeline(resolver RelationResolver, candidateGenerator *CandidateGenerator) *GraphBuildPipeline {
	if candidateGenerator == nil {
		candidateGenerator = DefaultCandidateGenerator()
	}
	return &GraphBuildPipeline{
		resolver:           resolver,
		candidateGenerator: candidateGenerator,
	}
}

// Build 执行构建（对齐 build.py:72 build，六阶段步骤顺序不变）。
func (p *GraphBuildPipeline) Build(ctx context.Context, fingerprints []*fingerprint.Fingerprint, progress GraphProgress) (*GraphConstructionResult, error) {
	normalized := make([]*fingerprint.Fingerprint, 0, len(fingerprints))
	for _, item := range fingerprints {
		coerced, err := fingerprint.CoerceFingerprint(item)
		if err != nil {
			return nil, err
		}
		normalized = append(normalized, coerced)
	}
	emit(progress, "graph.registry.start", map[string]any{"fingerprint_count": len(normalized)})
	registry := buildRegistry(normalized)
	diagnostics := append([]GraphDiagnostic{}, registry.Diagnostics...)
	emit(progress, "graph.registry.done", map[string]any{
		"capability_count":  len(registry.Skills),
		"diagnostics_count": len(registry.Diagnostics),
	})
	emit(progress, "graph.candidates.start", map[string]any{"capability_count": len(registry.Skills)})
	candidates := p.candidateGenerator.Generate(registry)
	emit(progress, "graph.candidates.done", map[string]any{"candidate_count": len(candidates)})
	emit(progress, "graph.resolve.start", map[string]any{"candidate_count": len(candidates)})
	matches, err := p.resolver.Match(ctx, registry, candidates)
	if err != nil {
		return nil, err
	}
	relationDiagnostics := p.relationDiagnostics(matches)
	diagnostics = append(diagnostics, relationDiagnostics...)
	acceptedMatchCount := 0
	for _, match := range matches {
		if match.Accepted {
			acceptedMatchCount++
		}
	}
	emit(progress, "graph.resolve.done", map[string]any{
		"candidate_count":      len(candidates),
		"match_count":          len(matches),
		"accepted_match_count": acceptedMatchCount,
		"diagnostics_count":    len(relationDiagnostics),
	})
	emit(progress, "graph.materialize.start", map[string]any{"match_count": len(matches)})
	graph := materializeGraph(registry, matches)
	emit(progress, "graph.materialize.done", map[string]any{
		"node_count": len(graph.Nodes),
		"edge_count": len(graph.Edges),
	})
	emit(progress, "graph.lookup.start", map[string]any{
		"node_count": len(graph.Nodes),
		"edge_count": len(graph.Edges),
	})
	lookup := buildLookup(registry, graph)
	emit(progress, "graph.lookup.done", map[string]any{})

	metadata, err := p.resolver.ManifestMetadata()
	if err != nil {
		return nil, err
	}
	thresholds := copyFloatMap(p.resolver.ResolverThresholds())
	if thresholds == nil {
		thresholds = map[string]float64{"can_feed": 0.7}
	}
	return &GraphConstructionResult{
		Manifest: BuildManifest{
			Thresholds:          thresholds,
			CandidateGeneration: candidateGeneratorMetadata(p.candidateGenerator),
			LLM:                 metadata,
		},
		Skills:      registry.OrderedSkills(),
		Candidates:  derefCandidates(candidates),
		LLMMatches:  derefMatches(matches),
		Graph:       graph,
		Lookup:      lookup,
		Diagnostics: diagnostics,
	}, nil
}

// relationDiagnostics 关系诊断（对齐 build.py:148 _relation_diagnostics）。
func (p *GraphBuildPipeline) relationDiagnostics(matches []*LLMMatch) []GraphDiagnostic {
	resolverDiagnostics := p.resolver.ResolverDiagnostics()
	if len(resolverDiagnostics) > 0 {
		return append([]GraphDiagnostic{}, resolverDiagnostics...)
	}
	var diagnostics []GraphDiagnostic
	for _, match := range matches {
		for _, message := range match.Diagnostics {
			diagnostics = append(diagnostics, GraphDiagnostic{
				Stage:    "llm_match",
				Severity: "warning",
				Code:     "match_diagnostic",
				Message:  message,
				SkillID:  match.SourceID,
				Details:  map[string]any{"match": match.ToDict()},
			})
		}
	}
	return diagnostics
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// emit 进度派发（对齐 build.py:322 _emit）。
func emit(progress GraphProgress, stage string, details map[string]any) {
	if progress != nil {
		progress(stage, details)
	}
}

// buildRegistry 登记造册（对齐 build.py:171 _build_registry，校验顺序逐字）。
func buildRegistry(fingerprints []*fingerprint.Fingerprint) *SkillRegistry {
	skills := map[string]fingerprint.FingerprintLike{}
	var diagnostics []GraphDiagnostic
	// 按 id 排序后逐个检查（对齐 sorted(fingerprints, key=id)）
	sorted := append([]*fingerprint.Fingerprint{}, fingerprints...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	for _, fp := range sorted {
		if fp.Type != "skill" && fp.Type != "subagent" && fp.Type != "agent" {
			diagnostics = append(diagnostics, GraphDiagnostic{
				Stage:    "registry",
				Severity: "error",
				Code:     "unsupported_fingerprint_type",
				Message:  "Capability Graph accepts skill, subagent, or agent fingerprints.",
				Details:  map[string]any{"type": fp.Type, "id": fp.ID},
			})
			continue
		}
		if fp.ID == "" {
			diagnostics = append(diagnostics, GraphDiagnostic{
				Stage:    "registry",
				Severity: "error",
				Code:     "missing_skill_id",
				Message:  "Skill fingerprint is missing an id.",
				Details:  map[string]any{"skill": fp.ToInternalDict()},
			})
			continue
		}
		if _, duplicate := skills[fp.ID]; duplicate {
			diagnostics = append(diagnostics, GraphDiagnostic{
				Stage:    "registry",
				Severity: "error",
				Code:     "duplicate_skill_id",
				Message:  "Duplicate Skill id: " + fp.ID,
				SkillID:  fp.ID,
			})
			continue
		}
		if len(fp.Outputs) == 0 {
			diagnostics = append(diagnostics, GraphDiagnostic{
				Stage:    "registry",
				Severity: "warning",
				Code:     "missing_outputs",
				Message:  "Skill has no declared outputs.",
				SkillID:  fp.ID,
			})
		}
		skills[fp.ID] = *fp
	}
	return &SkillRegistry{Skills: skills, Diagnostics: diagnostics}
}

// materializeGraph 图物化（对齐 build.py:228 _materialize_graph）。
func materializeGraph(registry *SkillRegistry, llmMatches []*LLMMatch) SkillGraph {
	nodes := map[string]GraphNode{}
	edges := map[string]GraphEdge{}
	for _, skill := range registry.OrderedSkills() {
		id := "capability:" + skill.ID
		if _, exists := nodes[id]; !exists {
			label := skill.Name
			if label == "" {
				label = skill.ID
			}
			inputs := make([]any, 0, len(skill.Inputs))
			for _, item := range skill.Inputs {
				inputs = append(inputs, item.ToDict())
			}
			outputs := make([]any, 0, len(skill.Outputs))
			for _, item := range skill.Outputs {
				outputs = append(outputs, item.ToDict())
			}
			nodes[id] = GraphNode{
				ID:    id,
				Type:  "capability",
				Label: label,
				Properties: map[string]any{
					"capability_id":   skill.ID,
					"capability_type": skill.Type,
					"name":            skill.Name,
					"description":     skill.Description,
					"version":         skill.Version,
					"inputs":          inputs,
					"outputs":         outputs,
				},
			}
		}
	}
	for _, match := range llmMatches {
		if !match.Accepted || match.RelationType != "can_feed" {
			continue
		}
		edge := GraphEdge{
			Source:     "capability:" + match.SourceID,
			Target:     "capability:" + match.TargetID,
			Type:       match.RelationType,
			Confidence: match.Confidence,
			Method:     match.Method,
			Evidence: map[string]any{
				"candidate_id":      match.CandidateID,
				"reasons":           toAnySliceStrings(match.Reasons),
				"supporting_fields": match.SupportingFields,
			},
		}
		if _, exists := edges[edge.Key()]; !exists {
			edges[edge.Key()] = edge
		}
	}
	nodeList := make([]GraphNode, 0, len(nodes))
	for _, node := range nodes {
		nodeList = append(nodeList, node)
	}
	sort.Slice(nodeList, func(i, j int) bool { return nodeList[i].ID < nodeList[j].ID })
	edgeList := make([]GraphEdge, 0, len(edges))
	for _, edge := range edges {
		edgeList = append(edgeList, edge)
	}
	sort.Slice(edgeList, func(i, j int) bool { return edgeList[i].Key() < edgeList[j].Key() })
	return SkillGraph{Nodes: nodeList, Edges: edgeList}
}

// buildLookup 七索引构建（对齐 build.py:273 _build_lookup，桶限逐字）。
func buildLookup(registry *SkillRegistry, graph SkillGraph) GraphLookup {
	lexicon := CreateArtifactLexicon(stopTermKeys(DefaultGraphStopTerms), 3, ioNamesExcludedFromExactLookup)
	byOutput := map[string]map[string]struct{}{}
	byInput := map[string]map[string]struct{}{}
	byDataType := map[string]map[string]struct{}{}
	byTextTerm := map[string]map[string]struct{}{}
	ordered := registry.OrderedSkills()
	for _, skill := range ordered {
		for _, output := range skill.Outputs {
			if !lexicon.IsGenericIOName(output.Name) {
				addToSet(byOutput, output.Name, skill.ID)
			}
			addToSet(byDataType, output.Type, skill.ID)
		}
		for _, parameter := range skill.Inputs {
			if !lexicon.IsGenericIOName(parameter.Name) {
				addToSet(byInput, parameter.Name, skill.ID)
			}
			addToSet(byDataType, parameter.Type, skill.ID)
		}
		for term := range skillTermsBuild(skill) {
			addToSet(byTextTerm, term, skill.ID)
		}
	}

	neighbors := map[string]map[string]struct{}{}
	upstreamByInput := map[string]map[string]struct{}{}
	downstreamByOutput := map[string]map[string]struct{}{}
	skillInputs := map[string]map[string]struct{}{}
	skillOutputs := map[string]map[string]struct{}{}
	for _, skill := range ordered {
		inputSet := map[string]struct{}{}
		for _, parameter := range skill.Inputs {
			inputSet[parameter.Name] = struct{}{}
		}
		skillInputs[skill.ID] = inputSet
		outputSet := map[string]struct{}{}
		for _, output := range skill.Outputs {
			outputSet[output.Name] = struct{}{}
		}
		skillOutputs[skill.ID] = outputSet
	}
	for _, edge := range graph.Edges {
		sourceID := nodeCapabilityID(edge.Source)
		targetID := nodeCapabilityID(edge.Target)
		if _, sourceOK := registry.Skills[sourceID]; !sourceOK {
			continue
		}
		if _, targetOK := registry.Skills[targetID]; !targetOK {
			continue
		}
		addToSet(neighbors, sourceID, targetID)
		if edge.Type != "can_feed" {
			continue
		}
		var shared []string
		for name := range skillOutputs[sourceID] {
			if _, ok := skillInputs[targetID][name]; ok {
				shared = append(shared, name)
			}
		}
		sort.Strings(shared)
		for _, name := range shared {
			if lexicon.IsGenericIOName(name) {
				continue
			}
			addToSet(upstreamByInput, name, sourceID)
			addToSet(downstreamByOutput, name, targetID)
		}
	}

	return GraphLookup{
		ByOutput:           freezeLookup(byOutput, 16),
		ByInput:            freezeLookup(byInput, 16),
		ByDataType:         freezeLookup(byDataType, 0),
		Neighbors:          freezeLookup(neighbors, 0),
		UpstreamByInput:    freezeLookup(upstreamByInput, 16),
		DownstreamByOutput: freezeLookup(downstreamByOutput, 16),
		ByTextTerm:         freezeLookup(byTextTerm, 24),
	}
}

// freezeLookup 冻结查询表（对齐 build.py:339 _freeze_lookup：键排序 + 桶超限丢弃）。
func freezeLookup(lookup map[string]map[string]struct{}, maxBucketSize int) map[string][]string {
	frozen := map[string][]string{}
	for _, key := range sortedSetKeys(lookup) {
		values := sortedSet(lookup[key])
		if maxBucketSize > 0 && len(values) > maxBucketSize {
			continue
		}
		frozen[key] = values
	}
	return frozen
}

// nodeCapabilityID 节点 ID → 能力 ID（对齐 build.py:350 _node_capability_id）。
func nodeCapabilityID(value string) string {
	result := strings.TrimPrefix(value, "skill:")
	return strings.TrimPrefix(result, "capability:")
}

// skillTermsBuild 技能词项（对齐 build.py:356 _skill_terms；与 candidates 侧同构，独立复刻）。
func skillTermsBuild(skill fingerprint.FingerprintLike) map[string]struct{} {
	terms := map[string]struct{}{}
	chunks := []string{skill.ID, skill.Name, skill.Description}
	for _, item := range skill.Inputs {
		chunks = append(chunks, item.Name, item.Description)
	}
	for _, item := range skill.Outputs {
		chunks = append(chunks, item.Name, item.Description)
	}
	for _, chunk := range chunks {
		for term := range graphTermLexiconBuild.Tokenize(chunk) {
			terms[term] = struct{}{}
		}
	}
	return terms
}

// candidateGeneratorMetadata 生成器元数据（对齐 build.py:329 _candidate_generator_metadata）。
func candidateGeneratorMetadata(generator *CandidateGenerator) map[string]any {
	return map[string]any{
		"max_candidates_per_skill_relation": generator.MaxCandidatesPerSkillRelation,
		"max_port_mappings_per_candidate":   generator.MaxPortMappingsPerCandidate,
		"max_exact_io_pair_fanout":          generator.MaxExactIOPairFanout,
	}
}

// derefCandidates 指针切片转值切片（对齐返回形态）
func derefCandidates(candidates []*RelationCandidate) []RelationCandidate {
	result := make([]RelationCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		result = append(result, *candidate)
	}
	return result
}

// derefMatches 指针切片转值切片
func derefMatches(matches []*LLMMatch) []LLMMatch {
	result := make([]LLMMatch, 0, len(matches))
	for _, match := range matches {
		result = append(result, *match)
	}
	return result
}

// sortedSetKeys map 键排序
func sortedSetKeys(lookup map[string]map[string]struct{}) []string {
	keys := make([]string, 0, len(lookup))
	for key := range lookup {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// copyFloatMap map 拷贝
func copyFloatMap(m map[string]float64) map[string]float64 {
	merged := make(map[string]float64, len(m))
	for key, value := range m {
		merged[key] = value
	}
	return merged
}

// toAnySliceStrings 字符串切片转 any 切片
func toAnySliceStrings(values []string) []any {
	result := make([]any, len(values))
	for i, value := range values {
		result[i] = value
	}
	return result
}
