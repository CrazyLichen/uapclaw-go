package tree

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared"
	"gopkg.in/yaml.v3"
)

// preset_writer.go 对齐 preset_writer.py：递归序列化、预设扁平化与 YAML 输出。
// rich 渲染段走 D-16-1-c 降级桩（print_tree 等 no-op 分支）。

// ──────────────────────────── 常量 ────────────────────────────

// presetWriterGenericTerms 通用停用词表（对齐 preset_writer.py 模块级 GENERIC_TERMS
// ——Python 侧与 shared.py 的 _GENERIC_TERMS 内容重复，Go 侧逐字保留独立副本）。
var presetWriterGenericTerms = map[string]bool{
	"a": true, "an": true, "and": true, "are": true, "as": true,
	"at": true, "be": true, "by": true, "for": true, "from": true,
	"how": true, "if": true, "in": true, "into": true, "is": true,
	"it": true, "of": true, "on": true, "or": true, "that": true,
	"the": true, "this": true, "to": true, "tool": true, "tools": true,
	"use": true, "used": true, "using": true, "when": true, "with": true,
}

// tokenSplitRE 非字母数字切分（对齐 re r"[^A-Za-z0-9]+"）
var tokenSplitRE = regexp.MustCompile(`[^A-Za-z0-9]+`)

// keywordTokenRE 关键词提取（对齐 re r"[A-Za-z0-9]+"）
var keywordTokenRE = regexp.MustCompile(`[A-Za-z0-9]+`)

// presetSlugNonWordRE slug 清洗（对齐 r"[^A-Za-z0-9_-]+"）
var presetSlugNonWordRE = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

// noisePrefix / noiseAnywhere 噪声词表（对齐 compact_leaf_cid_seed 内两组集合）
var noisePrefix = map[string]bool{
	"claude": true, "code": true, "template": true, "templates": true,
	"skill": true, "skills": true, "plugin": true, "plugins": true,
	"repo": true, "github": true, "starter": true, "boilerplate": true,
	"awesome": true, "example": true, "examples": true,
}
var noiseAnywhere = map[string]bool{
	"template": true, "templates": true, "skill": true, "skills": true,
	"plugin": true, "plugins": true, "boilerplate": true,
}

// ──────────────────────────── 结构体 ────────────────────────────

// TreePresetWriter 树序列化/预设扁平化/YAML 输出（对齐 TreePresetWriter）。
type TreePresetWriter struct {
	// builder 所属构建器（对齐 _builder）
	builder *TreeBuilder
}

// NewTreePresetWriter 构造（对齐 __init__）。
func NewTreePresetWriter(builder *TreeBuilder) *TreePresetWriter {
	return &TreePresetWriter{builder: builder}
}

// ──────────────────────────── 导出函数 ────────────────────────────

// TreeToDict 递归序列化（对齐 tree_to_dict → node_to_dict）。
func (w *TreePresetWriter) TreeToDict(tree *TreeNode) map[string]any {
	return w.nodeToDict(tree)
}

// TreeToOrchestratorPreset 产出编排器预设（对齐 tree_to_orchestrator_preset）。
func (w *TreePresetWriter) TreeToOrchestratorPreset(treeDict map[string]any) map[string]any {
	nodes := w.FlattenCapabilityTree(treeDict)
	nodes = w.RenameLeafNodes(nodes)
	return map[string]any{
		"tree_sketch": w.BuildTreeSketch(nodes),
		"nodes":       nodes,
	}
}

// FlattenCapabilityTree 扁平化能力树为节点列表（对齐 flatten_capability_tree：
// root 判定→根子节点按 id 排序→逐类目 walk→leaf 追加）。
func (w *TreePresetWriter) FlattenCapabilityTree(tree map[string]any) []map[string]any {
	var nodes []map[string]any
	usedCids := map[string]bool{}

	var walkCategory func(node map[string]any, parentCid, topCategoryID string)
	walkCategory = func(node map[string]any, parentCid, topCategoryID string) {
		branchID := pyStrOr(node["id"], pyStrOr(node["name"], "category"))
		branchName := pyStrOr(node["name"], branchID)
		branchDescription := pyStrOr(node["description"], branchName)
		branchSelectWhen := trimSpacePy(pyStrOr(node["select_when"], ""))
		branchDontSelectWhen := trimSpacePy(pyStrOr(node["dont_select_when"], ""))
		branchCid := w.uniqueChildCid(parentCid, cidTerm(branchID, "Category"), usedCids)

		nodes = append(nodes, map[string]any{
			"cid":               branchCid,
			"type":              "branch",
			"description":       branchDescription,
			"select_when":       branchSelectWhen,
			"dont_select_when":  branchDontSelectWhen,
			"keywords":          w.extractKeywords(branchID, branchName, branchDescription, branchSelectWhen, branchDontSelectWhen),
			"examples":          []any{},
			"category":          topCategoryID,
			"source_type":       "capability_group",
		})

		if children, ok := node["children"].([]any); ok {
			for _, rawChild := range children {
				if child, ok := rawChild.(map[string]any); ok {
					walkCategory(child, branchCid, topCategoryID)
				}
			}
		}

		if skills, ok := node["skills"].([]any); ok {
			for _, rawSkill := range skills {
				skill, ok := rawSkill.(map[string]any)
				if !ok {
					continue
				}
				skillID := trimSpacePy(pyStrOr(skill["id"], pyStrOr(skill["name"], "skill")))
				skillName := trimSpacePy(pyStrOr(skill["name"], skillID))
				skillDescription := trimSpacePy(pyStrOr(skill["description"], skillName))
				leafCid := w.uniqueChildCid(branchCid, cidTerm(pyStrOr(skillID, skillName), "Skill"), usedCids)
				nodes = append(nodes, map[string]any{
					"cid":                leafCid,
					"type":               "leaf",
					"worker_id":          skillID,
					"description":        skillDescription,
					"select_when":        trimSpacePy(pyStrOr(skill["select_when"], "")),
					"dont_select_when":   trimSpacePy(pyStrOr(skill["dont_select_when"], "")),
					"source_description": trimSpacePy(pyStrOr(skill["source_description"], "")),
					"keywords":           w.extractKeywords(skillID, skillName, skillDescription),
					"examples":           []any{},
				})
			}
		}
	}

	var rootChildren []any
	if strings.ToLower(trimSpacePy(pyStrOr(tree["id"], ""))) == "root" {
		if children, ok := tree["children"].([]any); ok {
			rootChildren = children
		}
	} else {
		rootChildren = []any{tree}
	}
	var dictChildren []map[string]any
	for _, item := range rootChildren {
		if m, ok := item.(map[string]any); ok {
			dictChildren = append(dictChildren, m)
		}
	}
	sort.SliceStable(dictChildren, func(i, j int) bool {
		return pyStrOr(dictChildren[i]["id"], pyStrOr(dictChildren[i]["name"], "")) <
			pyStrOr(dictChildren[j]["id"], pyStrOr(dictChildren[j]["name"], ""))
	})
	for _, rootChild := range dictChildren {
		topCategoryID := presetSlugTerm(pyStrOr(rootChild["id"], pyStrOr(rootChild["name"], "category")), "category")
		walkCategory(rootChild, "", topCategoryID)
	}
	return nodes
}

// RenameLeafNodes 叶节点 cid 重命名（对齐 rename_leaf_nodes：branch cid 先占坑、
// leaf 按 cid 排序后逐个改写、全节点浅拷贝替换）。
func (w *TreePresetWriter) RenameLeafNodes(nodes []map[string]any) []map[string]any {
	if len(nodes) == 0 {
		return nodes
	}
	branchCids := map[string]bool{}
	for _, item := range nodes {
		cid := trimSpacePy(pyStrOr(item["cid"], ""))
		if trimSpacePy(pyStrOr(item["type"], "")) == "branch" && cid != "" {
			branchCids[cid] = true
		}
	}
	used := map[string]bool{}
	for cid := range branchCids {
		used[cid] = true
	}
	var leafItems []map[string]any
	for _, item := range nodes {
		cid := trimSpacePy(pyStrOr(item["cid"], ""))
		if trimSpacePy(pyStrOr(item["type"], "")) == "leaf" && cid != "" {
			leafItems = append(leafItems, item)
		}
	}
	sort.SliceStable(leafItems, func(i, j int) bool {
		return pyStrOr(leafItems[i]["cid"], "") < pyStrOr(leafItems[j]["cid"], "")
	})

	renamed := map[string]string{}
	for _, item := range leafItems {
		oldCid := trimSpacePy(pyStrOr(item["cid"], ""))
		parentCid := parentCidOf(oldCid)
		oldTerm := "Skill"
		if oldCid != "" {
			oldTerm = lastSegment(oldCid)
		}
		seed := compactLeafCidSeed(
			trimSpacePy(pyStrOr(item["worker_id"], "")),
			trimSpacePy(pyStrOr(item["name"], "")),
			oldTerm,
		)
		segment := cidTerm(seed, "Skill")
		newCid := w.uniqueChildCid(parentCid, segment, used)
		renamed[oldCid] = newCid
	}

	var updated []map[string]any
	for _, item := range nodes {
		copied := map[string]any{}
		for k, v := range item {
			copied[k] = v
		}
		cid := trimSpacePy(pyStrOr(copied["cid"], ""))
		if newCid, ok := renamed[cid]; ok {
			copied["cid"] = newCid
		}
		updated = append(updated, copied)
	}
	return updated
}

// BuildTreeSketch 生成全局树速览文本（对齐 build_tree_sketch：缓存叶数、
// branch/leaf 子节点分类排序、根 branches 渲染）。
func (w *TreePresetWriter) BuildTreeSketch(nodes []map[string]any) string {
	if len(nodes) == 0 {
		return ""
	}
	byCid := map[string]map[string]any{}
	childrenByParent := map[string][]map[string]any{}
	for _, node := range nodes {
		if cid := pyStrOr(node["cid"], ""); cid != "" {
			byCid[cid] = node
		}
		cid := trimSpacePy(pyStrOr(node["cid"], ""))
		if cid == "" {
			continue
		}
		parent := parentCidOf(cid)
		childrenByParent[parent] = append(childrenByParent[parent], node)
	}
	leafCountCache := map[string]int{}
	var descendantLeafCount func(cid string) int
	descendantLeafCount = func(cid string) int {
		if cached, ok := leafCountCache[cid]; ok {
			return cached
		}
		node := byCid[cid]
		if pyStrOr(node["type"], "") != "branch" {
			leafCountCache[cid] = 1
			return 1
		}
		total := 0
		for _, child := range childrenByParent[cid] {
			childCid := pyStrOr(child["cid"], "")
			if childCid != "" {
				total += descendantLeafCount(childCid)
			}
		}
		leafCountCache[cid] = total
		return total
	}
	branchChildren := func(cid string) []map[string]any {
		var out []map[string]any
		for _, item := range childrenByParent[cid] {
			if pyStrOr(item["type"], "") == "branch" {
				out = append(out, item)
			}
		}
		sort.SliceStable(out, func(i, j int) bool {
			return pyStrOr(out[i]["cid"], "") < pyStrOr(out[j]["cid"], "")
		})
		return out
	}
	leafChildren := func(cid string) []map[string]any {
		var out []map[string]any
		for _, item := range childrenByParent[cid] {
			if pyStrOr(item["type"], "") != "branch" {
				out = append(out, item)
			}
		}
		sort.SliceStable(out, func(i, j int) bool {
			return pyStrOr(out[i]["cid"], "") < pyStrOr(out[j]["cid"], "")
		})
		return out
	}
	lines := []string{
		"Global Tree Sketch",
		"- Use this sketch only for global orientation across the whole tree.",
		"- When selecting a concrete node path, prefer the current local state over globally similar nodes.",
	}
	var renderBranch func(cid string, indent int)
	renderBranch = func(cid string, indent int) {
		node := byCid[cid]
		if node == nil {
			return
		}
		prefix := strings.Repeat("  ", indent)
		description := routingTextForNode(node)
		if description == "" {
			description = "No summary"
		}
		childBranches := branchChildren(cid)
		childLeaves := leafChildren(cid)
		details := []string{description, fmt.Sprintf("descendant_leaves=%d", descendantLeafCount(cid))}
		if len(childBranches) > 0 {
			var segs []string
			for _, item := range childBranches {
				if itemCid := pyStrOr(item["cid"], ""); itemCid != "" {
					segs = append(segs, lastSegment(itemCid))
				}
				if len(segs) >= 5 {
					break
				}
			}
			if len(segs) > 0 {
				details = append(details, "child_branches="+strings.Join(segs, ", "))
			}
		}
		if len(childLeaves) > 0 {
			var segs []string
			for _, item := range childLeaves {
				if itemCid := pyStrOr(item["cid"], ""); itemCid != "" {
					segs = append(segs, lastSegment(itemCid))
				}
				if len(segs) >= 3 {
					break
				}
			}
			if len(segs) > 0 {
				details = append(details, "representative_leaves="+strings.Join(segs, ", "))
			}
		}
		lines = append(lines, fmt.Sprintf("%s- %s: %s", prefix, cid, strings.Join(details, " | ")))
		for _, child := range childBranches {
			renderBranch(pyStrOr(child["cid"], ""), indent+1)
		}
	}
	var rootBranches []map[string]any
	for _, item := range childrenByParent[""] {
		if pyStrOr(item["type"], "") == "branch" {
			rootBranches = append(rootBranches, item)
		}
	}
	sort.SliceStable(rootBranches, func(i, j int) bool {
		return pyStrOr(rootBranches[i]["cid"], "") < pyStrOr(rootBranches[j]["cid"], "")
	})
	for _, branch := range rootBranches {
		renderBranch(pyStrOr(branch["cid"], ""), 0)
	}
	return trimSpacePy(strings.Join(lines, "\n"))
}

// WriteYaml 写树 dict 到 builder.outputPath（对齐 write_yaml：yaml 可用时
// 直接 dump；Go 恒有 yaml 库，无 ruamel 回退分支）。
func (w *TreePresetWriter) WriteYaml(treeDict map[string]any) error {
	outputPath := w.builder.outputPath
	if dir := filepath.Dir(outputPath); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	data, err := yaml.Marshal(treeDict)
	if err != nil {
		return err
	}
	return os.WriteFile(outputPath, data, 0o644)
}

// PrintTree rich 树渲染（对齐 print_tree；rich 降级桩下为 no-op）。
func (w *TreePresetWriter) PrintTree(treeDict map[string]any) {
	totalSkills := CountSkillsInDict(treeDict)
	rootLabel := pyStrOr(treeDict["name"], "Skill Tree")
	richTree := shared.NewRichTree(fmt.Sprintf("[bold]%s[/bold] (%d skills)", rootLabel, totalSkills))
	var children []map[string]any
	if list, ok := treeDict["children"].([]any); ok {
		for _, item := range list {
			if m, ok := item.(map[string]any); ok {
				children = append(children, m)
			}
		}
	}
	w.populateRichBranch(richTree, children)
	console.Print(richTree)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// compactLeafCidSeed 紧凑叶 cid 种子（对齐 compact_leaf_cid_seed：displayName
// 两 token 以上直用；否则 worker_id 分词、头部噪声剥离、中段噪声过滤、尾部 4 词截断）。
func compactLeafCidSeed(workerID, displayName, oldTerm string) string {
	nameTokens := nonEmptyTokens(displayName)
	if len(nameTokens) >= 2 {
		return strings.Join(nameTokens, " ")
	}
	raw := workerID
	if raw == "" {
		raw = oldTerm
	}
	if raw == "" {
		raw = "Skill"
	}
	tokens := nonEmptyTokens(raw)
	if len(tokens) == 0 {
		return "Skill"
	}
	compact := append([]string(nil), tokens...)
	for len(compact) > 2 {
		head := strings.ToLower(compact[0])
		hasDigit := strings.ContainsAny(head, "0123456789")
		if noisePrefix[head] || hasDigit {
			compact = compact[1:]
			continue
		}
		break
	}
	var filtered []string
	for _, token := range compact {
		if len(filtered) >= 2 && noiseAnywhere[strings.ToLower(token)] {
			continue
		}
		filtered = append(filtered, token)
	}
	if len(filtered) >= 2 {
		compact = filtered
	}
	if len(compact) > 4 {
		compact = compact[len(compact)-4:]
	}
	if len(compact) == 0 {
		return strings.Join(tokens, " ")
	}
	return strings.Join(compact, " ")
}

// cidTerm 术语转驼峰 token（对齐 cid_term：分词后首字母大写拼接；非字母开头加 N 前缀）。
func cidTerm(value, fallback string) string {
	raw := value
	parts := nonEmptyTokens(raw)
	if len(parts) == 0 {
		parts = []string{fallback}
	}
	var token strings.Builder
	for _, part := range parts {
		token.WriteString(strings.ToUpper(part[:1]) + part[1:])
	}
	result := token.String()
	if result == "" {
		result = fallback
	}
	if len(result) > 0 && !isAlphaByte(result[0]) {
		result = "N" + result
	}
	return result
}

// presetSlugTerm preset_writer 自有 slug（对齐 slug_term：无哈希回退分支，
// 与 schema._slug_term 为两个不同实现，逐字保留差异）。
func presetSlugTerm(value, fallback string) string {
	cleaned := presetSlugNonWordRE.ReplaceAllString(value, "-")
	cleaned = strings.ReplaceAll(cleaned, "_", "-")
	cleaned = strings.ToLower(cleaned)
	cleaned = slugDashRunRE.ReplaceAllString(cleaned, "-")
	cleaned = strings.Trim(cleaned, "-")
	if cleaned == "" {
		cleaned = fallback
	}
	if !isAlphaByte(cleaned[0]) {
		cleaned = "n-" + cleaned
	}
	return cleaned
}

// joinCid 拼接 cid（对齐 join_cid：parent 空则取 child）。
func joinCid(parent, child string) string {
	if parent == "" {
		return child
	}
	return parent + "." + child
}

// parentCidOf 取父 cid（对齐 parent_cid：无 "." 返回空串）。
func parentCidOf(cid string) string {
	if !strings.Contains(cid, ".") {
		return ""
	}
	idx := strings.LastIndex(cid, ".")
	return cid[:idx]
}

// lastSegment 取最后一段（对齐 str.rsplit(".", 1)[-1]）。
func lastSegment(cid string) string {
	idx := strings.LastIndex(cid, ".")
	return cid[idx+1:]
}

// uniqueChildCid 唯一子 cid（对齐 unique_child_cid：冲突时 -2 起递增并占坑）。
func (w *TreePresetWriter) uniqueChildCid(parentCid, segment string, used map[string]bool) string {
	base := joinCid(parentCid, segment)
	candidate := base
	suffix := 2
	for used[candidate] {
		candidate = fmt.Sprintf("%s-%d", base, suffix)
		suffix++
	}
	used[candidate] = true
	return candidate
}

// extractKeywords 关键词提取（对齐 extract_keywords：小写分词、长度 <3 或停用词
// 剔除、去重、limit 上限默认 8）。
func (w *TreePresetWriter) extractKeywords(values ...string) []string {
	seen := map[string]bool{}
	var result []string
	limit := 8
	for _, value := range values {
		for _, token := range keywordTokenRE.FindAllString(strings.ToLower(value), -1) {
			if len(token) < 3 || presetWriterGenericTerms[token] {
				continue
			}
			if seen[token] {
				continue
			}
			seen[token] = true
			result = append(result, token)
			if len(result) >= limit {
				return result
			}
		}
	}
	return result
}

// nodeToDict 递归序列化（对齐 node_to_dict：条件落键与 to_dict 形态一致）。
func (w *TreePresetWriter) nodeToDict(node *TreeNode) map[string]any {
	payload := map[string]any{"id": node.ID, "name": node.Name, "description": node.Description}
	if node.SelectWhen != "" {
		payload["select_when"] = node.SelectWhen
	}
	if node.DontSelectWhen != "" {
		payload["dont_select_when"] = node.DontSelectWhen
	}
	if len(node.Children) > 0 {
		children := make([]any, 0, len(node.Children))
		for _, child := range node.Children {
			children = append(children, w.nodeToDict(child))
		}
		payload["children"] = children
	}
	if len(node.Skills) > 0 {
		skills := make([]any, 0, len(node.Skills))
		for _, skill := range node.Skills {
			skills = append(skills, skill.ToDict(true))
		}
		payload["skills"] = skills
	}
	return payload
}

// routingTextForNode 路由文本（对齐 routing_text_for_node：description +
// Select when + Don't select when 三段拼接）。
func routingTextForNode(node map[string]any) string {
	description := trimSpacePy(pyStrOr(node["description"], ""))
	selectWhen := trimSpacePy(pyStrOr(node["select_when"], ""))
	dontSelectWhen := trimSpacePy(pyStrOr(node["dont_select_when"], ""))
	var parts []string
	if description != "" {
		parts = append(parts, description)
	}
	if selectWhen != "" {
		parts = append(parts, fmt.Sprintf("Select when: %s", selectWhen))
	}
	if dontSelectWhen != "" {
		parts = append(parts, fmt.Sprintf("Don't select when: %s", dontSelectWhen))
	}
	return trimSpacePy(strings.Join(parts, "\n"))
}

// populateRichBranch 填充 rich 分支（对齐 _populate_rich_branch；降级桩下为空操作）。
func (w *TreePresetWriter) populateRichBranch(branch *shared.RichTree, childNodes []map[string]any) {
	for _, child := range childNodes {
		w.addNodeToRichTree(branch, child)
	}
}

// addNodeToRichTree 追加节点（对齐 add_node_to_rich_tree）。
func (w *TreePresetWriter) addNodeToRichTree(parent *shared.RichTree, nodeDict map[string]any) {
	descendants := CountSkillsInDict(nodeDict)
	branch := parent.Add(branchLabel(nodeDict, descendants))
	var children []map[string]any
	if list, ok := nodeDict["children"].([]any); ok {
		for _, item := range list {
			if m, ok := item.(map[string]any); ok {
				children = append(children, m)
			}
		}
	}
	w.populateRichBranch(branch, children)
	// _render_skill_preview 段：rich 降级桩下 no-op（skill 预览不落输出）
}

// branchLabel 分支标签（对齐 _branch_label）。
func branchLabel(nodeDict map[string]any, skillCount int) string {
	nodeID := pyStrOr(nodeDict["id"], "unknown")
	tone := "green"
	if _, hasChildren := nodeDict["children"]; hasChildren {
		tone = "yellow"
	}
	return fmt.Sprintf("[%s]%s[/%s] (%d skills)", tone, nodeID, tone, skillCount)
}

// nonEmptyTokens 非字母数字切分取非空段（对齐 re.split + filter）。
func nonEmptyTokens(s string) []string {
	var out []string
	for _, part := range tokenSplitRE.Split(s, -1) {
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

// ──────────────────────────── 导出函数 ────────────────────────────

// CountSkillsInDict 统计 dict 树技能总数（对齐 count_skills_in_dict）。
func CountSkillsInDict(nodeDict map[string]any) int {
	total := 0
	stack := []map[string]any{nodeDict}
	for len(stack) > 0 {
		current := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if skills, ok := current["skills"].([]any); ok {
			total += len(skills)
		}
		if children, ok := current["children"].([]any); ok {
			for _, item := range children {
				if m, ok := item.(map[string]any); ok {
					stack = append(stack, m)
				}
			}
		}
	}
	return total
}
