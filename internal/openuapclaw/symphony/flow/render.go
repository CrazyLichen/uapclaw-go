// 目标产物渲染：统一能力包 → 组合 Skill 目录结构。
//
// 对应 Python 代码：openjiuwen/symphony/flow/render.py（一比一）。
package flow

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ──────────────────────────── 异常 ────────────────────────────

// UnsupportedTargetException target_kind 暂不支持（v1 仅 skill；对齐 render.py:14）。
type UnsupportedTargetException struct{ msg string }

func (e *UnsupportedTargetException) Error() string { return e.msg }

// SkillPackNotInstallableError 已评审包无法表示为 SDD-0010 SkillPack（对齐 render.py:18）。
type SkillPackNotInstallableError struct{ msg string }

func (e *SkillPackNotInstallableError) Error() string { return e.msg }

// ──────────────────────────── 接口 ────────────────────────────

// SkillArtifactAdapter 渲染边界（对齐 render.py:25 Protocol；hosts 消费缝，16.8 消费）。
type SkillArtifactAdapter interface {
	// Render 将一个已评审能力包渲染进隔离产物目录
	Render(pkg map[string]any, artifactDir string) ([]string, error)
}

// ──────────────────────────── 结构体 ────────────────────────────

// SkillAdapter 渲染为 Skill：SKILL.md + swarmflow/run.py + dependencies.yaml（对齐 render.py:34）。
type SkillAdapter struct{}

// Render 渲染产物（对齐 render.py:38 SkillAdapter.render，步骤顺序不变）。
func (SkillAdapter) Render(pkg map[string]any, artifactDir string) ([]string, error) {
	materials := dictOrEmpty(pkg["materials"])
	if err := os.MkdirAll(artifactDir, 0o755); err != nil {
		return nil, err
	}
	skillMarkdown := SkillAdapter{}.RenderSkillMarkdown(pkg)
	runPy := stringOrEmpty(materials["swarmflow_script"])
	dependenciesYaml := SkillAdapter{}.renderDependenciesYaml(pkg)

	outputs := []string{
		filepath.Join(artifactDir, "SKILL.md"),
		filepath.Join(artifactDir, "dependencies.yaml"),
	}
	swarmflowDir := filepath.Join(artifactDir, "swarmflow")
	if err := os.MkdirAll(swarmflowDir, 0o755); err != nil {
		return nil, err
	}
	runPath := filepath.Join(swarmflowDir, "run.py")
	if err := os.WriteFile(runPath, []byte(runPy), 0o644); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(artifactDir, "SKILL.md"), []byte(skillMarkdown), 0o644); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(artifactDir, "dependencies.yaml"), []byte(dependenciesYaml), 0o644); err != nil {
		return nil, err
	}
	return append(outputs, runPath), nil
}

// RenderSkillMarkdown SKILL.md 渲染（对齐 render.py:63 render_skill_markdown，行序逐字）。
func (SkillAdapter) RenderSkillMarkdown(pkg map[string]any) string {
	materials := dictOrEmpty(pkg["materials"])
	recipe := dictOrEmpty(materials["recipe"])
	applicability := dictOrEmpty(recipe["applicability"])
	narrative := stringOrEmpty(recipe["execution_narrative"])
	taskDescription := stringOrEmpty(applicability["task_description"])
	trigger := stringOrEmpty(applicability["trigger_conditions"])
	structure := dictOrEmpty(recipe["combination_structure"])
	nodes := dictOrEmpty(structure["nodes"])
	members := make([]string, 0, len(nodes))
	for member := range nodes {
		members = append(members, member)
	}
	sort.Strings(members)
	metaName := stringOrEmpty(pkg["meta_name"])
	if metaName == "" {
		metaName = "capability-combo"
	}
	lines := []string{
		"# " + metaName,
		"",
	}
	if taskDescription != "" {
		lines = append(lines, "## 任务描述", "", taskDescription, "")
	}
	if trigger != "" {
		lines = append(lines, "## 适用场景", "", trigger, "")
	}
	if len(members) > 0 {
		lines = append(lines, "## 能力组合", "")
		for _, member := range members {
			lines = append(lines, "- "+member)
		}
		lines = append(lines, "")
	}
	if narrative != "" {
		lines = append(lines, "## 执行过程", "", narrative, "")
	}
	rawExamples, _ := applicability["example_requests"].([]any)
	var examples []string
	for _, item := range rawExamples {
		examples = append(examples, stringOrEmpty(item))
	}
	if len(examples) > 0 {
		lines = append(lines, "## 示例请求", "")
		for _, example := range examples {
			lines = append(lines, "- "+example)
		}
		lines = append(lines, "")
	}
	lines = append(lines,
		"## 执行入口",
		"",
		"见 `swarmflow/run.py`（由 skill pack 生成的 SwarmFlow 编排脚本）。",
		"",
	)
	return strings.Join(lines, "\n")
}

// renderDependenciesYAML 依赖清单渲染（对齐 render.py:88 render_dependencies_yaml）。
func (SkillAdapter) renderDependenciesYaml(pkg map[string]any) string {
	materials := dictOrEmpty(pkg["materials"])
	recipe := dictOrEmpty(materials["recipe"])
	structure := dictOrEmpty(recipe["combination_structure"])
	nodes := dictOrEmpty(structure["nodes"])
	lines := []string{"# 依赖能力清单（由能力包生成）", "capabilities:"}
	for _, memberID := range sortedKeys(nodes) {
		node := dictOrEmpty(nodes[memberID])
		metadata := dictOrEmpty(node["metadata"])
		version := stringOrEmpty(metadata["version"])
		if version == "" {
			version = "unknown"
		}
		contentHash := stringOrEmpty(metadata["content_hash"])
		lines = append(lines, "  - id: "+memberID)
		lines = append(lines, "    version: "+version)
		if contentHash != "" {
			lines = append(lines, "    content_hash: "+contentHash)
		}
	}
	return strings.Join(lines, "\n") + "\n"
}

// SkillPackAdapter 渲染为 SDD-0010 SkillPack 根文档（对齐 render.py:102）。
type SkillPackAdapter struct{}

// ValidateMembers 成员校验（对齐 render.py:105 validate_members，步骤顺序不变）。
func (SkillPackAdapter) ValidateMembers(structure map[string]any) error {
	if structure == nil {
		return &SkillPackNotInstallableError{"recipe is not a Skill chain"}
	}
	rawNodes, ok := structure["nodes"].(map[string]any)
	if !ok || len(rawNodes) < 2 {
		return &SkillPackNotInstallableError{"recipe is not a Skill chain"}
	}
	for nodeID, rawNode := range rawNodes {
		node, isMap := rawNode.(map[string]any)
		var metadata map[string]any
		if isMap {
			metadata, _ = node["metadata"].(map[string]any)
		}
		if metadata == nil || stringOrEmpty(metadata["capability_type"]) != "skill" {
			return &SkillPackNotInstallableError{fmt.Sprintf("capability %s is not a Skill", nodeID)}
		}
		if stringOrEmpty(metadata["skill_type"]) != "skill" {
			return &SkillPackNotInstallableError{fmt.Sprintf("capability %s is not an ordinary Skill", nodeID)}
		}
	}
	return nil
}

// Render SkillPack 根文档渲染（对齐 render.py:119 render，步骤顺序不变）。
func (a SkillPackAdapter) Render(pkg map[string]any, artifactDir string) ([]string, error) {
	materials := dictOrEmpty(pkg["materials"])
	recipe := dictOrEmpty(materials["recipe"])
	applicability := dictOrEmpty(recipe["applicability"])
	structure := dictOrEmpty(recipe["combination_structure"])
	members, edges, err := skillpackChain(structure)
	if err != nil {
		return nil, err
	}

	name := strings.TrimSpace(stringOrEmpty(pkg["meta_name"]))
	if name == "" {
		name = "symphony-combination"
	}
	if containsStringValue(members, name) {
		runes := []rune(name)
		if len(runes) > 123 {
			runes = runes[:123]
		}
		name = string(runes) + "-pack"
	}
	taskDescription := compactText(applicability["task_description"], "由 Symphony 成功执行生成的组合 Skill", 0)
	description := taskDescription
	if !startsWithString(taskDescription, "[技能包]") {
		description = "[技能包] " + taskDescription
	}
	trigger := compactText(applicability["trigger_conditions"], "", 0)
	nodes := dictOrEmpty(structure["nodes"])

	frontmatter, err := yamlSafeDump(map[string]any{
		"name":        name,
		"kind":        "skillpack",
		"description": description,
		"skills":      toAnyStrings(members),
	})
	if err != nil {
		return nil, err
	}
	frontmatter = strings.TrimSpace(frontmatter)
	nodeMap := map[string]any{}
	for _, member := range members {
		nodeMap[member] = map[string]any{"label": member, "metadata": map[string]any{"skill": member}}
	}
	workflowGraph := map[string]any{
		"graph": map[string]any{
			"id":       name + "-workflow",
			"type":     "skillpack_workflow",
			"label":    taskDescription,
			"directed": true,
			"nodes":    nodeMap,
			"edges":    edgesToAny(edges),
		},
	}
	workflowJSON, err := json.MarshalIndent(workflowGraph, "", "  ")
	if err != nil {
		return nil, err
	}
	body := strings.Join([]string{
		"# " + name,
		"",
		"## When to use",
		"",
		taskDescription,
		// 触发条件行（对齐条件表达式）
		triggerLine(trigger, taskDescription),
		"",
		"## Do not use",
		"",
		"仅需要其中一个成员 Skill 的单项能力时，不使用本技能包。",
		"",
		"## Required inputs",
		"",
	}, "\n")
	remaining := strings.Join([]string{
		requiredInputLines(members, nodes),
		"",
		"## Side effects and confirmation",
		"",
		"遵循各成员 Skill 的权限与确认要求，不扩大其工具权限或副作用范围。",
		"",
		"## Included Skills",
		"",
		includedSkillLines(members, nodes),
		"",
		"## Execution Process",
		"",
		executionProcessLines(members, nodes),
		"",
		"## Failure handling",
		"",
		"成员执行失败时停止依赖该结果的后续步骤，并返回已有结果、失败原因和未完成步骤。",
		"",
		"## Final output",
		"",
		finalOutputLines(members[len(members)-1], nodes),
		"",
		"## Workflow Graph",
		"",
		"```json",
		string(workflowJSON),
		"",
	}, "\n")
	root := artifactDir
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	skillPath := filepath.Join(root, "SKILL.md")
	content := "---\n" + frontmatter + "\n---\n\n" + body + "\n" + remaining
	if err := os.WriteFile(skillPath, []byte(content), 0o644); err != nil {
		return nil, err
	}
	return []string{skillPath}, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// skillpackChain 链解析（对齐 render.py:186 _skillpack_chain，步骤顺序不变）。
func skillpackChain(structure map[string]any) ([]string, []map[string]string, error) {
	if err := (SkillPackAdapter{}).ValidateMembers(structure); err != nil {
		return nil, nil, err
	}
	nodes, _ := structure["nodes"].(map[string]any)
	rawEdges, isList := structure["edges"].([]any)
	if nodes == nil || len(nodes) < 2 || !isList {
		return nil, nil, &SkillPackNotInstallableError{"recipe is not a Skill chain"}
	}
	memberIDs := map[string]struct{}{}
	for nodeID := range nodes {
		memberIDs[nodeID] = struct{}{}
	}
	indegree := map[string]int{}
	adjacency := map[string]string{}
	var edges []map[string]string
	for nodeID, rawNode := range nodes {
		node, _ := rawNode.(map[string]any)
		var metadata map[string]any
		if node != nil {
			metadata, _ = node["metadata"].(map[string]any)
		}
		capabilityType := ""
		if metadata != nil {
			capabilityType = strings.ToLower(strings.TrimSpace(stringOrEmpty(metadata["capability_type"])))
		}
		if capabilityType != "skill" {
			return nil, nil, &SkillPackNotInstallableError{fmt.Sprintf("capability %s is not a Skill", nodeID)}
		}
		indegree[nodeID] = 0
	}
	for _, rawEdge := range rawEdges {
		edge, isMap := rawEdge.(map[string]any)
		if !isMap {
			return nil, nil, &SkillPackNotInstallableError{"recipe edge is invalid"}
		}
		source := stringOrEmpty(edge["source"])
		target := stringOrEmpty(edge["target"])
		relation := stringOrEmpty(edge["relation"])
		if relation == "" {
			relation = "can_feed"
		}
		_, sourceKnown := memberIDs[source]
		_, targetKnown := memberIDs[target]
		if !sourceKnown || !targetKnown || source == target {
			return nil, nil, &SkillPackNotInstallableError{"recipe is not a simple Skill chain"}
		}
		if relation != "can_feed" {
			return nil, nil, &SkillPackNotInstallableError{"recipe is not a simple Skill chain"}
		}
		if _, exists := adjacency[source]; exists {
			return nil, nil, &SkillPackNotInstallableError{"recipe is not a simple Skill chain"}
		}
		adjacency[source] = target
		indegree[target]++
		edges = append(edges, map[string]string{"source": source, "target": target, "relation": "can_feed"})
	}
	var starts []string
	for member, degree := range indegree {
		if degree == 0 {
			starts = append(starts, member)
		}
	}
	sort.Strings(starts)
	if len(edges) != len(memberIDs)-1 || len(starts) != 1 {
		return nil, nil, &SkillPackNotInstallableError{"recipe is not a simple Skill chain"}
	}
	var ordered []string
	current := starts[0]
	for !containsStringValue(ordered, current) {
		ordered = append(ordered, current)
		next, exists := adjacency[current]
		if !exists {
			break
		}
		current = next
	}
	if len(ordered) != len(memberIDs) {
		return nil, nil, &SkillPackNotInstallableError{"recipe is not a simple Skill chain"}
	}
	return ordered, edges, nil
}

// nodeMetadata 节点元数据（对齐 render.py:240 _node_metadata）。
func nodeMetadata(nodes map[string]any, member string) map[string]any {
	node, ok := nodes[member].(map[string]any)
	if !ok {
		return map[string]any{}
	}
	metadata, ok := node["metadata"].(map[string]any)
	if !ok {
		return map[string]any{}
	}
	return metadata
}

// compactText 紧凑文本（对齐 render.py:248 _compact_text；limit=0 表示不限）。
func compactText(value any, fallback string, limit int) string {
	text := strings.Join(strings.Fields(stringOrEmpty(value)), " ")
	if text == "" {
		text = fallback
	}
	if limit > 0 {
		runes := []rune(text)
		if len(runes) > limit {
			return strings.TrimRight(string(runes[:limit-1]), " \t") + "…"
		}
	}
	return text
}

// includedSkillLines 成员清单行（对齐 render.py:257）。
func includedSkillLines(members []string, nodes map[string]any) string {
	var lines []string
	for _, member := range members {
		description := compactText(nodeMetadata(nodes, member)["description"], "具体用途见该成员的 SKILL.md。", 240)
		lines = append(lines, fmt.Sprintf("- `%s`：%s", member, description))
	}
	return strings.Join(lines, "\n")
}

// ports 元数据端口列表（对齐 render.py:264 _ports）。
func ports(metadata map[string]any, key string) []map[string]any {
	value, ok := metadata[key].([]any)
	if !ok {
		return []map[string]any{}
	}
	var result []map[string]any
	for _, item := range value {
		if itemMap, isMap := item.(map[string]any); isMap {
			result = append(result, itemMap)
		}
	}
	return result
}

// requiredInputLines 必填输入行（对齐 render.py:271）。
func requiredInputLines(members []string, nodes map[string]any) string {
	var lines []string
	for _, member := range members {
		for _, item := range ports(nodeMetadata(nodes, member), "inputs") {
			required, _ := item["required"].(bool)
			if !required {
				continue
			}
			name := compactText(item["name"], "", 0)
			portType := compactText(item["type"], "", 0)
			description := compactText(item["description"], "", 0)
			detail := ""
			if portType != "" {
				detail = fmt.Sprintf("（%s）", portType)
			}
			suffix := ""
			if description != "" {
				suffix = "：" + description
			}
			lines = append(lines, fmt.Sprintf("- `%s.%s`%s%s", member, name, detail, suffix))
		}
	}
	if len(lines) == 0 {
		return "提供完整的用户目标；各成员未声明额外的必填输入。"
	}
	return strings.Join(lines, "\n")
}

// executionProcessLines 执行过程行（对齐 render.py:285）。
func executionProcessLines(members []string, nodes map[string]any) string {
	lines := []string{"当前为线性流程，无可并行步骤。", ""}
	for index, member := range members {
		var inputText string
		if index == 0 {
			inputText = "接收用户原始目标和该成员声明的必要输入"
		} else {
			inputText = fmt.Sprintf("接收用户原始目标，并将 `%s` 的完整输出作为上下文输入", members[index-1])
		}
		var outputs []string
		for _, item := range ports(nodeMetadata(nodes, member), "outputs") {
			name := compactText(item["name"], "", 0)
			if name != "" {
				outputs = append(outputs, "`"+name+"`")
			}
		}
		outputText := "本步骤结果"
		if len(outputs) > 0 {
			outputText = strings.Join(outputs, "、")
		}
		lines = append(lines, fmt.Sprintf("%d. 调用 `%s`：%s；产出 %s。", index+1, member, inputText, outputText))
	}
	lines = append(lines, "", fmt.Sprintf("结果汇合：以 `%s` 的输出作为最终结果，前序结果作为上下文和依据。", members[len(members)-1]))
	return strings.Join(lines, "\n")
}

// finalOutputLines 最终产物行（对齐 render.py:305）。
func finalOutputLines(member string, nodes map[string]any) string {
	outputs := ports(nodeMetadata(nodes, member), "outputs")
	if len(outputs) == 0 {
		return fmt.Sprintf("返回 `%s` 生成的最终结果，并说明任何失败、跳过或不完整部分。", member)
	}
	lines := []string{fmt.Sprintf("返回 `%s` 生成的以下最终产物：", member)}
	for _, item := range outputs {
		name := compactText(item["name"], "", 0)
		description := compactText(item["description"], "", 0)
		suffix := ""
		if description != "" {
			suffix = "：" + description
		}
		lines = append(lines, fmt.Sprintf("- `%s`%s", name, suffix))
	}
	lines = append(lines, "并说明任何失败、跳过或不完整部分。")
	return strings.Join(lines, "\n")
}

// renderPackage 按 target_kind 分发渲染（对齐 render.py:317 render_package）。
func renderPackage(pkg map[string]any, artifactDir string) ([]string, error) {
	targetKind := stringOrEmpty(pkg["target_kind"])
	if targetKind == "" {
		targetKind = TargetKindSkill
	}
	if targetKind == TargetKindSkill {
		return (SkillAdapter{}).Render(pkg, artifactDir)
	}
	return nil, &UnsupportedTargetException{fmt.Sprintf("target_kind %q is not supported yet (v1: skill only)", targetKind)}
}

// ──────────────────────────── 小助手 ────────────────────────────

// sortedKeys map 键排序
func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// containsStringValue 列表包含
func containsStringValue(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// startsWithString 前缀判定
func startsWithString(value, prefix string) bool {
	return len(value) >= len(prefix) && value[:len(prefix)] == prefix
}

// edgesToAny 边列表转 any
func edgesToAny(edges []map[string]string) []any {
	result := make([]any, 0, len(edges))
	for _, edge := range edges {
		result = append(result, map[string]any{
			"source":   edge["source"],
			"target":   edge["target"],
			"relation": edge["relation"],
		})
	}
	return result
}

// packageToAny 包字段序列化（None 保持 nil）
func packageToAny(pkg map[string]any) any {
	if pkg == nil {
		return nil
	}
	return pkg
}

// triggerLine 触发条件行（对齐条件表达式：trigger 且 trigger != task_description 时插入）
func triggerLine(trigger, taskDescription string) string {
	if trigger != "" && trigger != taskDescription {
		return "\n触发条件：" + trigger
	}
	return ""
}

// yamlSafeDump YAML 序列化（Python yaml.safe_dump allow_unicode sort_keys=False 等价；
// Go map 键序天然有序，值含 Unicode 原样输出）。
func yamlSafeDump(value map[string]any) (string, error) {
	var builder strings.Builder
	if err := yamlDumpValue(&builder, value, 0); err != nil {
		return "", err
	}
	return builder.String(), nil
}

// yamlDumpValue 简单两键级 YAML 输出（本文件的 frontmatter 结构固定）
func yamlDumpValue(builder *strings.Builder, value any, indent int) error {
	switch typed := value.(type) {
	case map[string]any:
		keys := sortedKeys(typed)
		for index, key := range keys {
			if index > 0 || indent == 0 {
				builder.WriteString(strings.Repeat(" ", indent))
			}
			switch inner := typed[key].(type) {
			case []any:
				fmt.Fprintf(builder, "%s:\n", key)
				for _, item := range inner {
					fmt.Fprintf(builder, "%s- %v\n", strings.Repeat(" ", indent+2), item)
				}
			default:
				fmt.Fprintf(builder, "%s: %v\n", key, inner)
			}
		}
		return nil
	default:
		return fmt.Errorf("unsupported yaml value type %T", value)
	}
}
