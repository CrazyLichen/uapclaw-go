package symphony

// service_web_payload.go Web 图谱载荷（一比一对齐 service.py:1280 _web_graph_payload）。
// 16.11c 回填 pack 段：扫描已安装 SkillPack 生成 pack_nodes / pack_edges（contains 边），
// 成员不在主图时补成员技能节点（对齐 service.py:1355-1425）。

import (
	"path/filepath"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/skill/skillpack"
)

// WebGraphPayload 将公开能力图谱适配为 Skill Graph 面板消费形态
// （对齐 service.py:1280；disabled 投影按归一名匹配 id/name）。
func WebGraphPayload(
	artifact map[string]any,
	graphDir string,
	minEdgeConfidence float64,
	disabledSkillNames []string,
	skillsRoot string,
) map[string]any {
	skills := []map[string]any{}
	webNodeRefs := map[string]string{}
	webNodeTypes := map[string]string{}
	disabledRefs := map[string]bool{}
	for _, value := range disabledSkillNames {
		ref := NormalizeCapabilityRef(value)
		if ref != "" {
			disabledRefs[ref] = true
		}
	}
	disabledIDs := map[string]bool{}
	for _, rawCapability := range mapSliceAny(artifact["capabilities"]) {
		capability := map[string]any{}
		for key, value := range rawCapability {
			capability[key] = value
		}
		capabilityID := CapabilityIDOf(orDefaultAny(capability["capability_id"], capability["id"]))
		if capabilityID == "" {
			continue
		}
		capability["id"] = capabilityID
		capabilityType := pyStrOf(orDefaultAny(capability["capability_type"], orDefaultAny(capability["type"], "skill")))
		capability["type"] = capabilityType
		if disabledRefs[NormalizeCapabilityRef(capabilityID)] || disabledRefs[NormalizeCapabilityRef(pyStrOf(capability["name"]))] {
			disabledIDs[capabilityID] = true
			continue
		}
		skills = append(skills, capability)
		if capabilityType == "skill" {
			webNodeRefs[capabilityID] = "skill:" + capabilityID
		} else {
			webNodeRefs[capabilityID] = "capability:" + capabilityID
		}
		webNodeTypes[capabilityID] = capabilityType
	}

	nodes := []map[string]any{}
	for _, node := range mapSliceAny(artifact["nodes"]) {
		capabilityID := CapabilityIDOf(node["id"])
		if disabledIDs[capabilityID] {
			continue
		}
		webNode := map[string]any{}
		for key, value := range node {
			webNode[key] = value
		}
		if ref, exists := webNodeRefs[capabilityID]; exists {
			webNode["id"] = ref
			webNode["type"] = webNodeTypes[capabilityID]
		}
		nodes = append(nodes, webNode)
	}

	edges := []map[string]any{}
	for _, edge := range mapSliceAny(artifact["edges"]) {
		sourceID := CapabilityIDOf(edge["source"])
		targetID := CapabilityIDOf(edge["target"])
		if disabledIDs[sourceID] || disabledIDs[targetID] {
			continue
		}
		webEdge := map[string]any{}
		for key, value := range edge {
			webEdge[key] = value
		}
		webEdge["source"] = orDefaultString(webNodeRefs[sourceID], pyStrOf(edge["source"]))
		webEdge["target"] = orDefaultString(webNodeRefs[targetID], pyStrOf(edge["target"]))
		edges = append(edges, webEdge)
	}

	graph := map[string]any{"nodes": nodes, "edges": edges}

	// 扫描已安装 SkillPack：图谱、技能页、执行禁用检查读取同一来源（service.py:1355-1425）
	packNodes := []map[string]any{}
	packEdges := []map[string]any{}
	packMemberNodes := []map[string]any{}
	skillsDir := skillsRoot
	if skillsDir == "" {
		skillsDir = filepath.Join(filepath.Dir(filepath.Dir(graphDir)), "skills")
	}
	for _, definition := range skillpack.ScanSkillpacks(skillsDir) {
		packID := definition.Name
		memberIDs := append([]string(nil), definition.Members...)
		packNodeID := "pack:" + packID
		description := definition.Description
		if description == "" {
			description = packID
		}
		labelSource := packID
		if definition.DisplayName != nil && strings.TrimSpace(*definition.DisplayName) != "" {
			labelSource = strings.TrimSpace(*definition.DisplayName)
		}
		label := labelSource
		if runes := []rune(labelSource); len(runes) > 50 {
			label = string(runes[:50]) + "..."
		}
		packDir := filepath.Join(skillsDir, packID)
		packNodes = append(packNodes, map[string]any{
			"id":    packNodeID,
			"type":  "skill_pack",
			"label": label,
			"properties": map[string]any{
				"pack_id":             packID,
				"member_ids":          memberIDs,
				"description":         description,
				"task_description":    description,
				"execution_narrative": skillpack.ReadSkillpackSection(packDir, "Execution Process"),
			},
		})
		for _, memberID := range memberIDs {
			memberRef := webNodeRefs[memberID]
			if memberRef == "" {
				memberRef = "skill:" + memberID
				packMemberNodes = append(packMemberNodes, map[string]any{
					"id":    memberRef,
					"type":  "skill",
					"label": memberID,
					"properties": map[string]any{
						"id":   memberID,
						"name": memberID,
					},
				})
			}
			packEdges = append(packEdges, map[string]any{
				"source":     packNodeID,
				"target":     memberRef,
				"type":       "contains",
				"confidence": 1.0,
			})
		}
	}

	resultGraph := graph
	existingNodeIDs := map[string]bool{}
	for _, node := range nodes {
		if id := pyStrOf(node["id"]); id != "" {
			existingNodeIDs[id] = true
		}
	}
	for _, memberNode := range packMemberNodes {
		if !existingNodeIDs[pyStrOf(memberNode["id"])] {
			nodes = append(nodes, memberNode)
		}
	}
	resultGraph["nodes"] = nodes
	resultGraph["pack_nodes"] = packNodes
	resultGraph["pack_edges"] = packEdges

	diagnostics := []map[string]any{}
	diagnostics = append(diagnostics, mapSliceAny(artifact["diagnostics"])...)
	manifest := map[string]any{}
	if m, isMap := artifact["config"].(map[string]any); isMap {
		manifest = m
	}
	return map[string]any{
		"success":                           true,
		"graph_dir":                         graphDir,
		"graph_manifest":                    manifest,
		"orchestration_min_edge_confidence": minEdgeConfidence,
		"skills":                            skills,
		"graph":                             resultGraph,
		"diagnostics":                       map[string]any{"diagnostics": diagnostics},
	}
}

// CapabilityIDOf 能力 ID 归一（对齐 service.py:1438 _capability_id；
// 剥 skill:/capability: 前缀——planned_graph 同族助手独立承载）。
func CapabilityIDOf(value any) string {
	text := pyStrOf(value)
	text = strings.TrimPrefix(text, "skill:")
	return strings.TrimPrefix(text, "capability:")
}

// NormalizeCapabilityRef 归一名引用（对齐 service.py:1442 _normalize_capability_ref；
// normalize_name_key 真身在 16.1 shared identity——转发）。
func NormalizeCapabilityRef(value any) string {
	return shared.NormalizeNameKey(CapabilityIDOf(value))
}
