package workflows

// tree_ops.go 对齐 tree_ops.py：树操作纯函数族——增量补丁（父分支打分/低置信
// 回收/健康分析/裁删/对齐/catalog 重建/树 dict 化）与 Python 侧 re-export 别名
// （Go 侧同包直调，无别名层）。

import (
	"fmt"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build/scanners"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build/workflows/treetext"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ParentBranchDecision 父分支决策（对齐 ParentBranchDecision frozen dataclass）。
type ParentBranchDecision struct {
	// WorkerID 技能标识
	WorkerID string
	// ParentCid 选定父分支
	ParentCid string
	// Confidence 置信度
	Confidence float64
	// Margin 置信裕量
	Margin float64
	// Overlap 词元交集
	Overlap int
	// Reason 决策理由（token_overlap/depth_fallback/no_branch）
	Reason string
}

// BranchHealthIssue 分支健康问题（对齐 BranchHealthIssue frozen dataclass）。
type BranchHealthIssue struct {
	// BranchCid 分支 cid
	BranchCid string
	// Kind 问题类型（empty_branch/too_many_direct_leaves/imbalanced_children）
	Kind string
	// Severity 严重度
	Severity float64
	// Detail 详情
	Detail string
}

// IncrementalTreePatchReport 增量补丁报告（对齐 IncrementalTreePatchReport）。
type IncrementalTreePatchReport struct {
	// PlacementDecisions 放置决策
	PlacementDecisions []ParentBranchDecision
	// LowConfidenceWorkerIDs 低置信技能
	LowConfidenceWorkerIDs []string
	// HealthIssues 健康问题
	HealthIssues []BranchHealthIssue
	// RebuiltBranchCids 重建分支
	RebuiltBranchCids []string
}

// SubtreeRebuilder 子树重建回调（对齐 subtree_rebuilder Callable 形态；
// nil=跳过重建；返回 nil=放弃）。
type SubtreeRebuilder func(nodes []map[string]any, branchCid string, recordsByWorker map[string]build.CatalogRecord, maxDirectLeafChildren int) []map[string]any

// ──────────────────────────── 导出函数 ────────────────────────────

// ScanSkillPaths 扫描技能条目（对齐 scan_skill_paths：路径名匹配 id 收集）。
func ScanSkillPaths(itemPaths []string) map[string]map[string]any {
	skillMap := map[string]map[string]any{}
	for _, path := range itemPaths {
		parent := parentCIDOf(path)
		scanner := scanners.NewSkillScanner(parent, parent)
		for _, item := range scanner.ToDictList(nil) {
			id := pyStr(item["id"])
			if id == path {
				skillMap[path] = item
			}
		}
	}
	return skillMap
}

// MergeAddedSkillsIntoTreeWithReport 新技能并入树（对齐
// merge_added_skills_into_tree_with_report：逐技能打分放置 + 低置信登记）。
func MergeAddedSkillsIntoTreeWithReport(nodes []map[string]any, addedSkills map[string]map[string]any, minConfidence, minMargin float64) ([]map[string]any, IncrementalTreePatchReport) {
	normalized := normalizedCopy(nodes)
	usedCIDs := map[string]bool{}
	branchNodes := []map[string]any{}
	for _, node := range normalized {
		usedCIDs[pyStr(node["cid"])] = true
		if pyStr(node["type"]) == "branch" {
			branchNodes = append(branchNodes, node)
		}
	}
	branchTokenCache := map[string]map[string]bool{}
	for _, node := range branchNodes {
		cid := pyStr(node["cid"])
		branchTokenCache[cid] = treetext.TextTokens(cid, pyStr(node["description"]))
	}
	decisions := []ParentBranchDecision{}
	lowConfidenceWorkerIDs := []string{}
	addedIDs := make([]string, 0, len(addedSkills))
	for id := range addedSkills {
		addedIDs = append(addedIDs, id)
	}
	sort.Strings(addedIDs)
	for _, workerID := range addedIDs {
		skill := addedSkills[workerID]
		decision := ScoreParentBranchForSkill(workerID, skill, branchNodes, branchTokenCache)
		decisions = append(decisions, decision)
		if decision.Confidence < minConfidence || decision.Margin < minMargin {
			lowConfidenceWorkerIDs = append(lowConfidenceWorkerIDs, workerID)
		}
		selectedParentCid := decision.ParentCid
		cid := treetext.UniqueChildCID(selectedParentCid, treetext.SlugTerm(workerID, "skill"), usedCIDs)
		usedCIDs[cid] = true
		normalized = append(normalized, map[string]any{
			"cid":         cid,
			"type":        "leaf",
			"description": strings.TrimSpace(pyStr(skill["description"])),
			"worker_id":   workerID,
		})
	}
	return normalized, IncrementalTreePatchReport{
		PlacementDecisions:     decisions,
		LowConfidenceWorkerIDs: lowConfidenceWorkerIDs,
	}
}

// ScoreParentBranchForSkill 父分支打分（对齐 score_parent_branch_for_skill：
// 词元交集*100+深度加成，双高置信度取 margin）。
func ScoreParentBranchForSkill(workerID string, skill map[string]any, branchNodes []map[string]any, branchTokenCache map[string]map[string]bool) ParentBranchDecision {
	if len(branchNodes) == 0 {
		return ParentBranchDecision{WorkerID: workerID, ParentCid: "", Confidence: 0, Margin: 0, Overlap: 0, Reason: "no_branch"}
	}
	skillTokens := treetext.TextTokens(workerID,
		pyStr(skill["name"]), pyStr(skill["description"]), pyStr(skill["content"]))
	bestCid := ""
	bestScore := -1
	bestConfidence := 0.0
	bestOverlap := 0
	secondConfidence := 0.0
	for _, node := range branchNodes {
		cid := pyStr(node["cid"])
		branchTokens := branchTokenCache[cid]
		if branchTokens == nil {
			branchTokens = map[string]bool{}
		}
		overlap := 0
		for t := range skillTokens {
			if branchTokens[t] {
				overlap++
			}
		}
		confidence := placementConfidence(len(skillTokens), len(branchTokens), overlap)
		depthBonus := 0
		if cid != "" {
			depthBonus = len(strings.Split(cid, "."))
		}
		score := overlap*100 + depthBonus
		if score > bestScore {
			secondConfidence = bestConfidence
			bestScore = score
			bestCid = cid
			bestConfidence = confidence
			bestOverlap = overlap
		} else if confidence > secondConfidence {
			secondConfidence = confidence
		}
	}
	margin := bestConfidence - secondConfidence
	if margin < 0 {
		margin = 0
	}
	reason := "depth_fallback"
	if bestOverlap > 0 {
		reason = "token_overlap"
	}
	return ParentBranchDecision{
		WorkerID: workerID, ParentCid: bestCid,
		Confidence: bestConfidence, Margin: margin, Overlap: bestOverlap, Reason: reason,
	}
}

// PruneDeletedSkillsFromTree 裁删技能（对齐 prune_deleted_skills_from_tree：
// 剔除叶后迭代裁空枝）。
func PruneDeletedSkillsFromTree(nodes []map[string]any, removedWorkerIDs map[string]bool) []map[string]any {
	normalized := normalizedCopy(nodes)
	kept := []map[string]any{}
	for _, node := range normalized {
		if removedWorkerIDs[pyStr(node["worker_id"])] {
			continue
		}
		kept = append(kept, node)
	}
	normalized = kept
	for {
		childCounts := map[string]int{}
		for _, node := range normalized {
			cid := pyStr(node["cid"])
			if cid == "" {
				continue
			}
			parent := parentCIDOf(cid)
			if parent != "" {
				childCounts[parent]++
			}
		}
		pruned := []map[string]any{}
		for _, node := range normalized {
			if pyStr(node["type"]) == "branch" && childCounts[pyStr(node["cid"])] == 0 {
				continue
			}
			pruned = append(pruned, node)
		}
		if len(pruned) == len(normalized) {
			return pruned
		}
		normalized = pruned
	}
}

// ApplyIncrementalTreeMaintenance 增量维护（对齐 apply_incremental_tree_maintenance：
// 健康分析 → 最外层重建候选 → 回调重建 → 终态分析）。
func ApplyIncrementalTreeMaintenance(nodes []map[string]any, affectedBranchCids map[string]bool, recordsByWorker map[string]build.CatalogRecord, maxDirectLeafChildren int, branchImbalanceRatio float64, forceRebuildBranchCids map[string]bool, subtreeRebuilder SubtreeRebuilder) ([]map[string]any, IncrementalTreePatchReport) {
	normalized := normalizedCopy(nodes)
	affected := map[string]bool{}
	for cid := range affectedBranchCids {
		if cid != "" {
			affected[cid] = true
		}
	}
	force := map[string]bool{}
	for cid := range forceRebuildBranchCids {
		if cid != "" {
			force[cid] = true
		}
	}
	if maxDirectLeafChildren < 2 {
		maxDirectLeafChildren = 2
	}
	issues := analyzeAffectedBranchHealth(normalized, affected, maxDirectLeafChildren, branchImbalanceRatio)
	rebuildCandidates := map[string]bool{}
	for _, issue := range issues {
		if issue.Kind == "too_many_direct_leaves" || issue.Kind == "imbalanced_children" {
			rebuildCandidates[issue.BranchCid] = true
		}
	}
	for cid := range force {
		rebuildCandidates[cid] = true
	}
	rebuilt := []string{}
	for _, branchCid := range selectOutermostBranches(rebuildCandidates) {
		if branchCid == "" {
			continue
		}
		subtreeLeafCount := countDescendantLeaves(normalized, branchCid)
		if subtreeLeafCount < 2 {
			continue
		}
		if subtreeRebuilder == nil {
			continue
		}
		rebuiltNodes := subtreeRebuilder(normalized, branchCid, recordsByWorker, maxDirectLeafChildren)
		if rebuiltNodes == nil {
			continue
		}
		if !nodesEqual(rebuiltNodes, normalized) {
			normalized = rebuiltNodes
			rebuilt = append(rebuilt, branchCid)
		}
	}
	finalCids := map[string]bool{}
	for cid := range affected {
		finalCids[cid] = true
	}
	for cid := range force {
		finalCids[cid] = true
	}
	for _, cid := range rebuilt {
		finalCids[cid] = true
	}
	finalIssues := analyzeAffectedBranchHealth(normalized, finalCids, maxDirectLeafChildren, branchImbalanceRatio)
	return normalized, IncrementalTreePatchReport{
		HealthIssues:      finalIssues,
		RebuiltBranchCids: rebuilt,
	}
}

// AnalyzeBranchHealth 全树健康分析（对齐 analyze_branch_health）。
func AnalyzeBranchHealth(nodes []map[string]any, maxDirectLeafChildren int, branchImbalanceRatio float64) []BranchHealthIssue {
	normalized := normalizedCopy(nodes)
	branchCids := map[string]bool{}
	for _, node := range normalized {
		if pyStr(node["type"]) == "branch" {
			branchCids[pyStr(node["cid"])] = true
		}
	}
	return analyzeAffectedBranchHealth(normalized, branchCids, maxDirectLeafChildren, branchImbalanceRatio)
}

// AlignLeafNodesWithCatalog 叶节点对齐（对齐 align_leaf_nodes_with_catalog：
// cid/描述按 catalog 记录覆写）。
func AlignLeafNodesWithCatalog(nodes []map[string]any, recordsByWorker map[string]build.CatalogRecord, preserveCids bool) []map[string]any {
	aligned := []map[string]any{}
	for _, rawNode := range nodes {
		node := map[string]any{}
		for k, v := range rawNode {
			node[k] = v
		}
		workerID := strings.TrimSpace(pyStr(node["worker_id"]))
		if workerID != "" {
			if record, ok := recordsByWorker[workerID]; ok {
				if !preserveCids {
					node["cid"] = record.CID
				}
				node["description"] = record.Description
			}
		}
		aligned = append(aligned, node)
	}
	return aligned
}

// BuildCatalogRecordsFromExisting 存量树重建 catalog（对齐
// build_catalog_records_from_existing：节点 cid/描述覆写记录）。
func BuildCatalogRecordsFromExisting(nodes []map[string]any, recordsByWorker map[string]build.CatalogRecord) []build.CatalogRecord {
	records := []build.CatalogRecord{}
	for _, rawNode := range nodes {
		workerID := strings.TrimSpace(pyStr(rawNode["worker_id"]))
		if workerID == "" {
			continue
		}
		record, ok := recordsByWorker[workerID]
		if !ok {
			continue
		}
		cid := pyOr(pyStr(rawNode["cid"]), record.CID)
		cidParts := strings.Split(cid, ".")
		metadata := map[string]any{}
		for k, v := range record.Metadata {
			metadata[k] = v
		}
		records = append(records, build.CatalogRecord{
			WorkerID:      record.WorkerID,
			CID:           cid,
			Name:          record.Name,
			Description:   pyOr(pyStr(rawNode["description"]), record.Description),
			SkillPath:     record.SkillPath,
			BranchPath:    cidParts[:len(cidParts)-1],
			Category:      record.Category,
			RetrievalText: record.RetrievalText,
			Metadata:      metadata,
		})
	}
	sort.SliceStable(records, func(i, j int) bool { return records[i].CID < records[j].CID })
	return records
}

// TreeNodesToTreeDict 树 dict 化（对齐 tree_nodes_to_tree_dict：父子映射 +
// 根 ROOT 聚合）。
func TreeNodesToTreeDict(nodes []map[string]any, records []build.CatalogRecord) map[string]any {
	nodesByCid := map[string]map[string]any{}
	for _, node := range nodes {
		nodesByCid[pyStr(node["cid"])] = node
	}
	children := map[string][]string{}
	for cid := range nodesByCid {
		parent := parentCIDOf(cid)
		children[parent] = append(children[parent], cid)
	}
	recordsByCid := map[string]build.CatalogRecord{}
	for _, record := range records {
		recordsByCid[record.CID] = record
	}

	var buildNode func(cid string) map[string]any
	buildNode = func(cid string) map[string]any {
		node := nodesByCid[cid]
		label := ""
		if cid == "" {
			label = "ROOT"
		} else {
			parts := strings.Split(cid, ".")
			label = parts[len(parts)-1]
		}
		payload := map[string]any{
			"name":        pyOr(pyStr(node["worker_id"]), label),
			"cid":         cid,
			"type":        pyOr(pyStr(node["type"]), "branch"),
			"description": pyStr(node["description"]),
		}
		childCids := append([]string(nil), children[cid]...)
		sort.Strings(childCids)
		createdChildren := []map[string]any{}
		for _, child := range childCids {
			createdChildren = append(createdChildren, buildNode(child))
		}
		payload["children"] = createdChildren
		if record, ok := recordsByCid[cid]; ok {
			payload["skill_path"] = record.SkillPath
			payload["worker_id"] = record.WorkerID
		}
		return payload
	}
	rootCids := append([]string(nil), children[""]...)
	sort.Strings(rootCids)
	rootChildren := []map[string]any{}
	for _, cid := range rootCids {
		rootChildren = append(rootChildren, buildNode(cid))
	}
	return map[string]any{"name": "ROOT", "cid": "ROOT", "type": "root", "children": rootChildren}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// normalizedCopy 节点深拷贝（Python dict(node) 形态）。
func normalizedCopy(nodes []map[string]any) []map[string]any {
	out := []map[string]any{}
	for _, node := range nodes {
		copied := map[string]any{}
		for k, v := range node {
			copied[k] = v
		}
		out = append(out, copied)
	}
	return out
}

// placementConfidence 放置置信（对齐 _placement_confidence：调和均值钳 1）。
func placementConfidence(skillTokenCount, branchTokenCount, overlap int) float64 {
	if skillTokenCount == 0 || branchTokenCount == 0 || overlap <= 0 {
		return 0
	}
	skillRatio := float64(overlap) / float64(maxInt(1, skillTokenCount))
	branchRatio := float64(overlap) / float64(maxInt(1, branchTokenCount))
	if skillRatio+branchRatio <= 0 {
		return 0
	}
	result := 2 * skillRatio * branchRatio / (skillRatio + branchRatio)
	if result > 1 {
		result = 1
	}
	return result
}

// analyzeAffectedBranchHealth 受影响分支健康分析（对齐
// _analyze_affected_branch_health：空枝/直叶超限/子枝失衡，严重度降序）。
func analyzeAffectedBranchHealth(nodes []map[string]any, branchCids map[string]bool, maxDirectLeafChildren int, branchImbalanceRatio float64) []BranchHealthIssue {
	normalized := normalizedCopy(nodes)
	byCid := map[string]map[string]any{}
	for _, node := range normalized {
		byCid[pyStr(node["cid"])] = node
	}
	children := childrenByParent(normalized)
	issues := []BranchHealthIssue{}
	cids := make([]string, 0, len(branchCids))
	for cid := range branchCids {
		if cid != "" {
			cids = append(cids, cid)
		}
	}
	sort.Strings(cids)
	for _, cid := range cids {
		node, exists := byCid[cid]
		if !exists {
			continue
		}
		if pyStr(node["type"]) != "branch" {
			continue
		}
		directChildren := children[cid]
		if len(directChildren) == 0 {
			issues = append(issues, BranchHealthIssue{
				BranchCid: cid, Kind: "empty_branch", Severity: 1.0, Detail: "branch has no children"})
			continue
		}
		directLeafCount := 0
		for _, child := range directChildren {
			if pyStr(child["type"]) != "branch" {
				directLeafCount++
			}
		}
		if directLeafCount > maxDirectLeafChildren {
			severity := float64(directLeafCount) / float64(maxInt(1, maxDirectLeafChildren))
			issues = append(issues, BranchHealthIssue{
				BranchCid: cid, Kind: "too_many_direct_leaves", Severity: severity,
				Detail: fmt.Sprintf("direct_leaf_count=%d, max=%d", directLeafCount, maxDirectLeafChildren)})
		}
		var childBranchLeafCounts []int
		for _, child := range directChildren {
			if pyStr(child["type"]) == "branch" {
				childBranchLeafCounts = append(childBranchLeafCounts, countDescendantLeaves(normalized, pyStr(child["cid"])))
			}
		}
		var positive []int
		for _, c := range childBranchLeafCounts {
			if c > 0 {
				positive = append(positive, c)
			}
		}
		if len(positive) >= 2 {
			maxPositive, minPositive := positive[0], positive[0]
			for _, c := range positive {
				if c > maxPositive {
					maxPositive = c
				}
				if c < minPositive {
					minPositive = c
				}
			}
			ratio := float64(maxPositive) / float64(maxInt(1, minPositive))
			if ratio > branchImbalanceRatio {
				severity := ratio / maxF64(1.0, branchImbalanceRatio)
				issues = append(issues, BranchHealthIssue{
					BranchCid: cid, Kind: "imbalanced_children", Severity: severity,
					Detail: fmt.Sprintf("child_leaf_count_ratio=%.2f, max=%.2f", ratio, branchImbalanceRatio)})
			}
		}
	}
	sort.SliceStable(issues, func(i, j int) bool {
		if issues[i].Severity != issues[j].Severity {
			return issues[i].Severity > issues[j].Severity
		}
		if issues[i].BranchCid != issues[j].BranchCid {
			return issues[i].BranchCid < issues[j].BranchCid
		}
		return issues[i].Kind < issues[j].Kind
	})
	return issues
}

// childrenByParent 父 cid 分组（对齐 _children_by_parent）。
func childrenByParent(nodes []map[string]any) map[string][]map[string]any {
	children := map[string][]map[string]any{}
	for _, node := range nodes {
		cid := pyStr(node["cid"])
		if cid == "" {
			continue
		}
		parent := parentCIDOf(cid)
		children[parent] = append(children[parent], node)
	}
	return children
}

// countDescendantLeaves 后代叶计数（对齐 _count_descendant_leaves）。
func countDescendantLeaves(nodes []map[string]any, rootCid string) int {
	count := 0
	for _, node := range nodes {
		cid := pyStr(node["cid"])
		if pyStr(node["type"]) != "branch" && isDescendant(cid, rootCid) {
			count++
		}
	}
	return count
}

// isDescendant 后代判定（对齐 _is_descendant）。
func isDescendant(cid, rootCid string) bool {
	return cid != "" && rootCid != "" && strings.HasPrefix(cid, rootCid+".")
}

// selectOutermostBranches 最外层分支选取（对齐 _select_outermost_branches：
// 层级浅优先，剔除已被祖先覆盖者）。
func selectOutermostBranches(branchCids map[string]bool) []string {
	selected := []string{}
	cids := make([]string, 0, len(branchCids))
	for cid := range branchCids {
		cids = append(cids, cid)
	}
	sort.Slice(cids, func(i, j int) bool {
		ci, cj := strings.Count(cids[i], "."), strings.Count(cids[j], ".")
		if ci != cj {
			return ci < cj
		}
		return cids[i] < cids[j]
	})
	for _, cid := range cids {
		if cid == "" {
			continue
		}
		covered := false
		for _, existing := range selected {
			if cid == existing || strings.HasPrefix(cid, existing+".") {
				covered = true
				break
			}
		}
		if covered {
			continue
		}
		selected = append(selected, cid)
	}
	return selected
}

// nodesEqual 节点列表等价（简单逐 cid 指针/内容比对，重建检测用）。
func nodesEqual(a, b []map[string]any) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if fmt.Sprint(a[i]["cid"]) != fmt.Sprint(b[i]["cid"]) ||
			fmt.Sprint(a[i]["description"]) != fmt.Sprint(b[i]["description"]) {
			return false
		}
	}
	return true
}

// parentCIDOf 父 cid（treetext.ParentCid 包内转发）。
func parentCIDOf(cid string) string { return treetext.ParentCid(cid) }

// maxInt 双值取大。
func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
