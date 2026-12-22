package symphony

// service_web_payload.go Web 图谱载荷（一比一对齐 service.py:1280 _web_graph_payload；
// pack 段（pack_nodes/pack_edges/contains 边）依赖 server/runtime/skill/skillpack.py
// 864 行——2026-12-20 拍板 ⤴️16.6b/skill 域，本批空数组承载，载荷形状不变）。

import (
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared"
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

	// ⤴️16.6b/skill 域：pack 扫描段（service.py:1350-1405）依赖 skillpack.py
	// 864 行（2026-12-20 拍板缓落）——pack_nodes/pack_edges 空数组承载
	packNodes := []map[string]any{}
	packEdges := []map[string]any{}
	packMemberNodes := []map[string]any{}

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
	resultGraph["pack_nodes"] = packNodes
	resultGraph["pack_edges"] = packEdges

	diagnostics := []map[string]any{}
	for _, item := range mapSliceAny(artifact["diagnostics"]) {
		diagnostics = append(diagnostics, item)
	}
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

// sortedKeys 保留（诊断投影排序锚）。
var _ = sort.Strings
