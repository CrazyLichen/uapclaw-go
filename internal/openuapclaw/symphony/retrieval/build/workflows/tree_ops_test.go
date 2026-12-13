package workflows

import (
	"fmt"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build/workflows/treetext"
)

// makeTreeNodes 构造测试树节点集（Skills 根 + 两分支 + 叶）。
func makeTreeNodes() []map[string]any {
	return []map[string]any{
		{"cid": "Skills", "type": "branch", "description": "root"},
		{"cid": "Skills.search", "type": "branch", "description": "search branch for web queries"},
		{"cid": "Skills.writing", "type": "branch", "description": "writing branch"},
		{"cid": "Skills.search.leaf1", "type": "leaf", "description": "d1", "worker_id": "l1"},
		{"cid": "Skills.search.leaf2", "type": "leaf", "description": "d2", "worker_id": "l2"},
		{"cid": "Skills.writing.leaf3", "type": "leaf", "description": "d3", "worker_id": "l3"},
	}
}

// TestScoreParentBranchForSkill 词元交集与深度回退
func TestScoreParentBranchForSkill(t *testing.T) {
	nodes := []map[string]any{
		{"cid": "Skills.search", "description": "web search queries"},
		{"cid": "Skills.writing", "description": "documents writing"},
	}
	cache := map[string]map[string]bool{}
	for _, n := range nodes {
		cache[pyStr(n["cid"])] = treetext.TextTokens(pyStr(n["cid"]), pyStr(n["description"]))
	}
	decision := ScoreParentBranchForSkill("web-search-tool",
		map[string]any{"name": "Web Search", "description": "search the web", "content": ""},
		nodes, cache)
	if decision.ParentCid != "Skills.search" || decision.Reason != "token_overlap" {
		t.Fatalf("打分漂移: %+v", decision)
	}
	if decision.Confidence <= 0 || decision.Margin > decision.Confidence {
		t.Fatalf("置信漂移: %+v", decision)
	}
	// 无分支
	empty := ScoreParentBranchForSkill("x", map[string]any{}, nil, cache)
	if empty.Reason != "no_branch" || empty.ParentCid != "" {
		t.Fatal("no_branch 漂移")
	}
	// 纯深度回退
	fallback := ScoreParentBranchForSkill("zzz-unrelated",
		map[string]any{"name": "Q", "description": "", "content": ""}, nodes, cache)
	if fallback.Reason != "depth_fallback" || fallback.Confidence != 0 {
		t.Fatalf("回退漂移: %+v", fallback)
	}
}

// TestMergeAddedSkillsIntoTreeWithReport 并入与低置信登记
func TestMergeAddedSkillsIntoTreeWithReport(t *testing.T) {
	nodes := makeTreeNodes()
	added := map[string]map[string]any{
		"web-crawler": {"description": "crawl web pages for search indexing"},
		"unrelated-x": {"description": "zzz"},
	}
	merged, report := MergeAddedSkillsIntoTreeWithReport(nodes, added, 0.18, 0.04)
	if len(merged) != len(nodes)+2 {
		t.Fatalf("并入后节点=%d", len(merged))
	}
	if len(report.PlacementDecisions) != 2 {
		t.Fatalf("决策数=%d", len(report.PlacementDecisions))
	}
	// web-crawler 词元重叠应入 search 分支
	var crawlerDecision ParentBranchDecision
	for _, d := range report.PlacementDecisions {
		if d.WorkerID == "web-crawler" {
			crawlerDecision = d
		}
	}
	if crawlerDecision.ParentCid != "Skills.search" {
		t.Fatalf("web-crawler 放置漂移: %+v", crawlerDecision)
	}
	if len(report.LowConfidenceWorkerIDs) == 0 {
		t.Fatal("低置信应登记")
	}
}

// TestPruneDeletedSkillsFromTree 裁删与空枝回收
func TestPruneDeletedSkillsFromTree(t *testing.T) {
	nodes := makeTreeNodes()
	removed := map[string]bool{"l1": true, "l2": true, "l3": true}
	pruned := PruneDeletedSkillsFromTree(nodes, removed)
	// 叶全删 → 空枝迭代裁剪直至稳定（Python 语义：连根一并裁空 → 全空）
	if len(pruned) != 0 {
		t.Fatalf("裁剪漂移: %d", len(pruned))
	}
	// 仅删一叶：分支保留
	pruned2 := PruneDeletedSkillsFromTree(nodes, map[string]bool{"l1": true})
	if len(pruned2) != len(nodes)-1 {
		t.Fatalf("单叶裁剪漂移: %d", len(pruned2))
	}
}

// TestAnalyzeBranchHealth 三类问题
func TestAnalyzeBranchHealth(t *testing.T) {
	// 空枝
	nodes := []map[string]any{{"cid": "b", "type": "branch", "description": ""}}
	issues := AnalyzeBranchHealth(nodes, 5, 3.0)
	if len(issues) != 1 || issues[0].Kind != "empty_branch" {
		t.Fatalf("空枝漂移: %+v", issues)
	}
	// 直叶超限
	manyLeaves := []map[string]any{{"cid": "b", "type": "branch"}}
	for i := 0; i < 6; i++ {
		manyLeaves = append(manyLeaves, map[string]any{"cid": fmt.Sprintf("b.l%d", i), "type": "leaf"})
	}
	issues = AnalyzeBranchHealth(manyLeaves, 5, 3.0)
	if len(issues) != 1 || issues[0].Kind != "too_many_direct_leaves" {
		t.Fatalf("超限漂移: %+v", issues)
	}
	if !strings.Contains(issues[0].Detail, "direct_leaf_count=6") {
		t.Fatal("详情漂移")
	}
	// 子枝失衡
	imbalanced := []map[string]any{
		{"cid": "b", "type": "branch"},
		{"cid": "b.small", "type": "branch"},
		{"cid": "b.big", "type": "branch"},
		{"cid": "b.small.l", "type": "leaf"},
		{"cid": "b.big.l1", "type": "leaf"},
		{"cid": "b.big.l2", "type": "leaf"},
		{"cid": "b.big.l3", "type": "leaf"},
		{"cid": "b.big.l4", "type": "leaf"},
	}
	issues = AnalyzeBranchHealth(imbalanced, 5, 3.0)
	if len(issues) != 1 || issues[0].Kind != "imbalanced_children" {
		t.Fatalf("失衡漂移: %+v", issues)
	}
	// 严重度降序
	if len(issues) > 1 && issues[0].Severity < issues[1].Severity {
		t.Fatal("排序漂移")
	}
}

// TestApplyIncrementalTreeMaintenance 重建回调链
func TestApplyIncrementalTreeMaintenance(t *testing.T) {
	nodes := makeTreeNodes()
	// 直叶超限：search 分支挂 3 直叶
	nodes = append(nodes,
		map[string]any{"cid": "Skills.search.l3", "type": "leaf", "worker_id": "x3"},
		map[string]any{"cid": "Skills.search.l4", "type": "leaf", "worker_id": "x4"})
	rebuildCalls := 0
	rebuilder := func(ns []map[string]any, branchCid string, records map[string]build.CatalogRecord, maxLeaf int) []map[string]any {
		rebuildCalls++
		if branchCid != "Skills.search" {
			t.Fatalf("重建分支漂移: %s", branchCid)
		}
		// 返回原样 → 不记重建
		return ns
	}
	_, report := ApplyIncrementalTreeMaintenance(nodes, map[string]bool{"Skills.search": true},
		map[string]build.CatalogRecord{}, 2, 3.0, nil, rebuilder)
	if rebuildCalls != 1 {
		t.Fatalf("重建调用=%d", rebuildCalls)
	}
	if len(report.RebuiltBranchCids) != 0 {
		t.Fatal("原样返回不应记重建")
	}
	// 真实变更 → 记重建
	mutating := func(ns []map[string]any, branchCid string, records map[string]build.CatalogRecord, maxLeaf int) []map[string]any {
		out := normalizedCopy(ns)
		out = append(out, map[string]any{"cid": "Skills.search.rebuilt", "type": "leaf", "worker_id": "r"})
		return out
	}
	_, report2 := ApplyIncrementalTreeMaintenance(nodes, map[string]bool{"Skills.search": true},
		map[string]build.CatalogRecord{}, 2, 3.0, nil, mutating)
	if len(report2.RebuiltBranchCids) != 1 || report2.RebuiltBranchCids[0] != "Skills.search" {
		t.Fatalf("重建登记漂移: %v", report2.RebuiltBranchCids)
	}
	// nil rebuilder → 跳过
	rebuildCalls = 0
	_, _ = ApplyIncrementalTreeMaintenance(nodes, map[string]bool{"Skills.search": true},
		map[string]build.CatalogRecord{}, 2, 3.0, nil, nil)
}

// TestSelectOutermostBranches 最外层去重
func TestSelectOutermostBranches(t *testing.T) {
	got := selectOutermostBranches(map[string]bool{"a.b.c": true, "a.b": true, "a": true, "": true})
	if len(got) != 1 || got[0] != "a" {
		t.Fatalf("漂移: %v", got)
	}
}

// TestAlignLeafNodesWithCatalog 对齐
func TestAlignLeafNodesWithCatalog(t *testing.T) {
	nodes := []map[string]any{
		{"cid": "old.cid", "worker_id": "w1", "description": "old"},
		{"cid": "other", "type": "branch"},
	}
	records := map[string]build.CatalogRecord{
		"w1": {WorkerID: "w1", CID: "new.cid", Description: "new desc"},
	}
	aligned := AlignLeafNodesWithCatalog(nodes, records, false)
	if aligned[0]["cid"] != "new.cid" || aligned[0]["description"] != "new desc" {
		t.Fatalf("对齐漂移: %v", aligned[0])
	}
	aligned2 := AlignLeafNodesWithCatalog(nodes, records, true)
	if aligned2[0]["cid"] != "old.cid" {
		t.Fatal("preserve_cids 漂移")
	}
}

// TestBuildCatalogRecordsFromExisting 存量重建
func TestBuildCatalogRecordsFromExisting(t *testing.T) {
	nodes := []map[string]any{
		{"cid": "a.newcid", "worker_id": "w1", "description": "node desc"},
		{"worker_id": "ghost"}, // 无记录跳过
	}
	records := map[string]build.CatalogRecord{
		"w1": {WorkerID: "w1", CID: "a.old", Name: "N", Description: "rec desc", SkillPath: "/p",
			Category: "a", RetrievalText: "t", Metadata: map[string]any{"k": "v"}},
	}
	out := BuildCatalogRecordsFromExisting(nodes, records)
	if len(out) != 1 {
		t.Fatalf("记录数=%d", len(out))
	}
	if out[0].CID != "a.newcid" || out[0].Description != "node desc" {
		t.Fatalf("覆写漂移: %+v", out[0])
	}
	if out[0].Metadata["k"] != "v" {
		t.Fatal("元数据拷贝漂移")
	}
}

// TestTreeNodesToTreeDict 树 dict 化
func TestTreeNodesToTreeDict(t *testing.T) {
	nodes := makeTreeNodes()
	records := []build.CatalogRecord{
		{WorkerID: "l1", CID: "Skills.search.leaf1", SkillPath: "/p1"},
	}
	treeDict := TreeNodesToTreeDict(nodes, records)
	if treeDict["name"] != "ROOT" || treeDict["type"] != "root" {
		t.Fatal("根形态漂移")
	}
	children := treeDict["children"].([]map[string]any)
	if len(children) != 1 || children[0]["cid"] != "Skills" {
		t.Fatalf("根子漂移: %v", children)
	}
	skills := children[0]["children"].([]map[string]any)
	if len(skills) != 2 {
		t.Fatalf("二级数=%d", len(skills))
	}
	// 记录侧 skill_path/worker_id 注入
	searchNode := skills[0]
	if searchNode["cid"] != "Skills.search" {
		t.Fatalf("排序漂移: %v", searchNode["cid"])
	}
	leaves := searchNode["children"].([]map[string]any)
	if leaves[0]["skill_path"] != "/p1" || leaves[0]["worker_id"] != "l1" {
		t.Fatalf("记录注入漂移: %v", leaves[0])
	}
}
