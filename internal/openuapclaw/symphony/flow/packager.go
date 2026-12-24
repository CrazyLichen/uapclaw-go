// Package flow 的 packager 文件：CapabilityPackager——把 active+verified recipe 冻结为统一能力包。
//
// 对齐 Python：openjiuwen/symphony/flow/packager.py（213 行，一比一）。
package flow

import (
	"fmt"
	"strings"
)

// ──────────────────────────── 结构体 ────────────────────────────

// RecipeNotPackableError recipe 不满足打包条件（非 active+verified 或结构缺失）。
type RecipeNotPackableError struct {
	// Message 错误文案
	Message string
}

// Error 实现 error。
func (e *RecipeNotPackableError) Error() string {
	return e.Message
}

// CapabilityPackager 把 recipe 冻结为不可变、target 无关的统一能力包（对齐 packager.py:26）。
type CapabilityPackager struct{}

// ──────────────────────────── 导出函数 ────────────────────────────

// BuildPackage 构建能力包（对齐 packager.py:30 build_package）。
func (p *CapabilityPackager) BuildPackage(recipe *ExperienceRecipe, targetKind string) (map[string]any, error) {
	if targetKind == "" {
		targetKind = TargetKindSkill
	}
	if targetKind != TargetKindSkill {
		return nil, &RecipeNotPackableError{Message: fmt.Sprintf(
			"target_kind %q is not installable (v1: skill only)", targetKind)}
	}
	if recipe.Status != RecipeStatusActive {
		return nil, &RecipeNotPackableError{Message: fmt.Sprintf(
			"recipe %s status is %s, only active recipes can be packaged", recipe.RecipeID, recipe.Status)}
	}
	if recipe.Grade != RecipeGradeVerified {
		return nil, &RecipeNotPackableError{Message: fmt.Sprintf(
			"recipe %s grade is %s, only verified recipes can be packaged", recipe.RecipeID, recipe.Grade)}
	}
	skillPack := recipe.CombinationStructure
	nodesEmpty := true
	if rawNodes, ok := skillPack["nodes"].(map[string]any); ok && len(rawNodes) > 0 {
		nodesEmpty = false
	}
	if skillPack == nil || nodesEmpty {
		return nil, &RecipeNotPackableError{Message: fmt.Sprintf(
			"recipe %s has no combination structure", recipe.RecipeID)}
	}
	if err := validateSimpleChain(skillPack, recipe.RecipeID); err != nil {
		return nil, err
	}

	metaName := recipe.Name
	packageRecipe := packageRecipeView(recipe)
	applicability := packageRecipe["applicability"].(map[string]any)
	materials := map[string]any{
		"recipe":          packageRecipe,
		"swarmflow_script": GenerateSwarmflowScript(
			packageRecipe["combination_structure"].(map[string]any),
			recipe.RecipeID,
			metaName,
			stringOrEmpty(applicability["task_description"]),
			nil,
		),
		"meta_name":   metaName,
		"permissions": []any{},
		"license":     "Proprietary",
	}
	hash := ContentHash(materials)
	packageID := "cap-" + trimSha256Prefix(hash)[:12]
	return map[string]any{
		"schema_version": PackageSchemaVersion,
		"package_id":     packageID,
		"recipe_id":      recipe.RecipeID,
		"recipe_version": recipe.Version,
		"target_kind":    targetKind,
		"meta_name":      metaName,
		"materials":      materials,
		"integrity":      hash,
		"created_at":     UtcNowISO(),
	}, nil
}

// VerifyPackageIntegrity 重算 materials 哈希与 integrity 比对（防篡改）（对齐 packager.py:78）。
func (p *CapabilityPackager) VerifyPackageIntegrity(pkg map[string]any) bool {
	materials, isDict := pkg["materials"].(map[string]any)
	if !isDict {
		return false
	}
	return ContentHash(materials) == stringOrEmpty(pkg["integrity"])
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// packageRecipeView 构建 review 与渲染所需的最小脱敏配方视图（对齐 packager.py:87）。
func packageRecipeView(recipe *ExperienceRecipe) map[string]any {
	sourceQueries := []string{}
	for _, item := range asAnySlice(recipe.Provenance["sample_queries"]) {
		sourceQueries = append(sourceQueries, stringOrEmpty(item))
	}
	structure := recipe.CombinationStructure
	if structure == nil {
		structure = map[string]any{}
	}
	rawNodes, _ := structure["nodes"].(map[string]any)
	rawEdges, _ := structure["edges"].([]any)
	safeNodes := map[string]any{}
	for nodeID, rawNode := range rawNodes {
		node, nodeIsDict := rawNode.(map[string]any)
		if !nodeIsDict {
			node = map[string]any{}
		}
		metadata, metaIsDict := node["metadata"].(map[string]any)
		if !metaIsDict {
			metadata = map[string]any{}
		}
		safeMetadata := map[string]any{}
		for _, key := range []string{"version", "capability_type", "skill_type", "description"} {
			if metadata[key] != nil {
				safeMetadata[key] = SanitizeDistilledText(metadata[key], sourceQueries...)
			}
		}
		safeMetadata["inputs"] = packageCapabilityPorts(metadata["inputs"], sourceQueries)
		safeMetadata["outputs"] = packageCapabilityPorts(metadata["outputs"], sourceQueries)
		safeNodes[nodeID] = map[string]any{
			"label":    "capability",
			"metadata": safeMetadata,
		}
	}
	safeEdges := []any{}
	for _, rawEdge := range rawEdges {
		edge, ok := rawEdge.(map[string]any)
		if !ok {
			continue
		}
		relation := stringOrEmpty(edge["relation"])
		if relation == "" {
			relation = string(CanFeed)
		}
		safeEdges = append(safeEdges, map[string]any{
			"source":   stringOrEmpty(edge["source"]),
			"target":   stringOrEmpty(edge["target"]),
			"relation": relation,
		})
	}
	structureType := stringOrEmpty(structure["type"])
	if structureType == "" {
		structureType = "skill_pack"
	}
	structureDirection := stringOrEmpty(structure["direction"])
	if structureDirection == "" {
		structureDirection = EdgeDirection
	}
	safeStructure := map[string]any{
		"type":        structureType,
		"direction":   structureDirection,
		"nodes":       safeNodes,
		"edges":       safeEdges,
		"loop_guards": []any{},
	}
	qualityKeys := []string{"execution_count", "success_count", "failure_count", "pack_success_rate", "qualified_edge_count"}
	provenanceKeys := []string{"source", "structure_signature", "evidence_count", "narrative_source"}
	quality := map[string]any{}
	for _, key := range qualityKeys {
		if value, exists := recipe.Quality[key]; exists {
			quality[key] = value
		}
	}
	provenance := map[string]any{}
	for _, key := range provenanceKeys {
		if value, exists := recipe.Provenance[key]; exists {
			provenance[key] = value
		}
	}
	return map[string]any{
		"schema_version":        recipe.SchemaVersion,
		"recipe_id":             recipe.RecipeID,
		"name":                  recipe.Name,
		"version":               recipe.Version,
		"status":                recipe.Status,
		"grade":                 recipe.Grade,
		"applicability": map[string]any{
			"task_description":   SanitizeDistilledText(recipe.Applicability["task_description"], sourceQueries...),
			"trigger_conditions": SanitizeDistilledText(recipe.Applicability["trigger_conditions"], sourceQueries...),
		},
		"combination_structure": safeStructure,
		"execution_narrative":   SanitizeDistilledText(recipe.ExecutionNarrative, sourceQueries...),
		"quality":               quality,
		"provenance":            provenance,
	}
}

// packageCapabilityPorts 端口脱敏（对齐 packager.py:159）。
func packageCapabilityPorts(value any, sourceQueries []string) []any {
	rawList, ok := value.([]any)
	if !ok {
		return []any{}
	}
	ports := []any{}
	for _, raw := range rawList {
		rawDict, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		name := SanitizeDistilledText(rawDict["name"], sourceQueries...)
		portType := SanitizeDistilledText(rawDict["type"], sourceQueries...)
		if name == "" || portType == "" {
			continue
		}
		item := map[string]any{"name": name, "type": portType}
		if required, ok := rawDict["required"].(bool); ok {
			item["required"] = required
		}
		description := SanitizeDistilledText(rawDict["description"], sourceQueries...)
		if description != "" {
			item["description"] = description
		}
		ports = append(ports, item)
	}
	return ports
}

// validateSimpleChain V1 仅支持线性全连接技能链（对齐 packager.py:180）。
func validateSimpleChain(skillPack map[string]any, recipeID string) error {
	notChain := func() error {
		return &RecipeNotPackableError{Message: fmt.Sprintf("recipe %s is not a simple skill chain", recipeID)}
	}
	rawNodes, _ := skillPack["nodes"].(map[string]any)
	rawEdges, edgesIsList := skillPack["edges"].([]any)
	if rawNodes == nil || len(rawNodes) < 2 || !edgesIsList {
		return notChain()
	}
	indegree := map[string]int{}
	outdegree := map[string]int{}
	for nodeID := range rawNodes {
		indegree[nodeID] = 0
		outdegree[nodeID] = 0
	}
	adjacency := map[string]string{}
	for _, rawEdge := range rawEdges {
		edge, ok := rawEdge.(map[string]any)
		if !ok {
			return notChain()
		}
		source := stringOrEmpty(edge["source"])
		target := stringOrEmpty(edge["target"])
		_, sourceIn := rawNodes[source]
		_, targetIn := rawNodes[target]
		if !sourceIn || !targetIn || source == target {
			return notChain()
		}
		indegree[target]++
		outdegree[source]++
		adjacency[source] = target
	}
	starts := []string{}
	for nodeID, degree := range indegree {
		if degree == 0 {
			starts = append(starts, nodeID)
		}
	}
	maxIn := 0
	for _, degree := range indegree {
		if degree > maxIn {
			maxIn = degree
		}
	}
	maxOut := 0
	for _, degree := range outdegree {
		if degree > maxOut {
			maxOut = degree
		}
	}
	hasValidSize := len(rawEdges) == len(rawNodes)-1 && len(starts) == 1
	hasValidDegrees := maxIn <= 1 && maxOut <= 1
	if !hasValidSize || !hasValidDegrees {
		return notChain()
	}
	visited := map[string]struct{}{}
	current := starts[0]
	for {
		if _, seen := visited[current]; seen {
			break
		}
		visited[current] = struct{}{}
		next, hasEdge := adjacency[current]
		if !hasEdge {
			break
		}
		current = next
	}
	if len(visited) != len(rawNodes) {
		return notChain()
	}
	return nil
}

// trimSha256Prefix 剥离指纹前缀（对齐 [len('sha256:'):]）。
func trimSha256Prefix(hash string) string {
	return strings.TrimPrefix(hash, "sha256:")
}

// dictKeys map any 的键列表。
func dictKeys(value any) []string {
	dict, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	keys := make([]string, 0, len(dict))
	for key := range dict {
		keys = append(keys, key)
	}
	return keys
}
