package workflows

// incremental_build.go 对齐 incremental_build.py：增量索引构建工作流
// （存量装载 → 全量升级判定 → 增删补丁 → 维护 → 产物写出）。

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build"
	buildio "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build/io"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build/scanners"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared"
)

// maxLoggedHealthIssues 健康问题日志上限（对齐 MAX_LOGGED_HEALTH_ISSUES）。
const maxLoggedHealthIssues = 5

// ──────────────────────────── 结构体 ────────────────────────────

// IncrementalIndexBuildWorkflow 增量构建工作流（对齐
// _IncrementalIndexBuildWorkflow：Python 继承 _IndexBuildWorkflow → Go 组合
// 嵌入 + build 覆写，偏差 D-L1 伴生）。
type IncrementalIndexBuildWorkflow struct {
	// IndexBuildWorkflow 嵌入基类（Go 组合形态）
	*IndexBuildWorkflow
	// baseIndexDir 基线索引目录
	baseIndexDir string
	// addedPaths 新增路径
	addedPaths []string
	// removedPaths 删除路径
	removedPaths []string
	// addedScannedSkills 新增预扫条目（nil=走扫描）
	addedScannedSkills map[string]map[string]any
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewIncrementalIndexBuildWorkflow 构造（对齐 __init__）。
func NewIncrementalIndexBuildWorkflow(itemPaths []string, outputDir string, resolvedConfig *ResolvedBuildConfig, baseIndexDir string, addedPaths, removedPaths []string, itemType string, addedScannedSkills map[string]map[string]any, manifestItemPaths []string) (*IncrementalIndexBuildWorkflow, error) {
	base, err := NewIndexBuildWorkflow(itemPaths, outputDir, resolvedConfig, itemType, nil, manifestItemPaths)
	if err != nil {
		return nil, err
	}
	absBase, err := filepath.Abs(baseIndexDir)
	if err != nil {
		return nil, err
	}
	copiedScanned := map[string]map[string]any{}
	for k, v := range addedScannedSkills {
		entry := map[string]any{}
		for kk, vv := range v {
			entry[kk] = vv
		}
		copiedScanned[k] = entry
	}
	return &IncrementalIndexBuildWorkflow{
		IndexBuildWorkflow: base,
		baseIndexDir:       absBase,
		addedPaths:         nonEmptyStrings(addedPaths),
		removedPaths:       nonEmptyStrings(removedPaths),
		addedScannedSkills: addedScannedMapOrNil(copiedScanned, addedScannedSkills),
	}, nil
}

// Build 增量构建（对齐 build：无基线/全量升级 → super().build()；否则补丁链）。
func (w *IncrementalIndexBuildWorkflow) Build() (string, error) {
	if err := os.MkdirAll(w.outputDir, 0o755); err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(w.baseIndexDir, build.TreeIndexFilename)); err != nil {
		return w.IndexBuildWorkflow.Build()
	}
	existingCatalog, err := buildio.LoadCatalogRecords(filepath.Join(w.baseIndexDir, build.CatalogFilename))
	if err != nil {
		return "", err
	}
	treePayload, err := buildio.LoadTreePreset(filepath.Join(w.baseIndexDir, build.TreeIndexFilename))
	if err != nil {
		return "", err
	}
	var existingNodes []map[string]any
	switch raw := treePayload["nodes"].(type) {
	case []map[string]any:
		existingNodes = raw
	case []any:

		// YAML 装载形态（map[string]any 逐项），Python list(dict) 等价
		for _, item := range raw {
			if m, ok := item.(map[string]any); ok {
				existingNodes = append(existingNodes, m)
			}
		}
	}
	if w.shouldFullRebuild(existingCatalog) {
		return w.IndexBuildWorkflow.Build()
	}

	nodes, catalogRecords, affectedBranchCids, forceRebuildBranchCids, err := w.applyIncrementalPatch(existingNodes, existingCatalog)
	if err != nil {
		return "", err
	}
	workerToRecord := map[string]build.CatalogRecord{}
	for _, record := range catalogRecords {
		workerToRecord[record.WorkerID] = record
	}
	nodes = w.maintainIncrementalTree(nodes, affectedBranchCids, forceRebuildBranchCids, workerToRecord)
	catalogRecords = BuildCatalogRecordsFromExisting(nodes, workerToRecord)
	if err := w.writeIncrementalOutputs(nodes, catalogRecords); err != nil {
		return "", err
	}
	return w.outputDir, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// shouldFullRebuild 全量升级判定（对齐 _should_full_rebuild：变更比超阈值
// 升级 + 日志）。
func (w *IncrementalIndexBuildWorkflow) shouldFullRebuild(existingCatalog []build.CatalogRecord) bool {
	changeCount := len(w.addedPaths) + len(w.removedPaths)
	changeRatio := float64(changeCount) / float64(maxInt(1, len(existingCatalog)))
	if changeCount <= 0 || changeRatio <= w.config.IncrementalMaxChangeRatio {
		return false
	}
	logger.Info(logger.ComponentCommon).Str("scope", "index_builder").
		Int("change_count", changeCount).Int("base_count", len(existingCatalog)).
		Float64("ratio", changeRatio).Float64("threshold", w.config.IncrementalMaxChangeRatio).
		Msg("incremental build escalated to full rebuild")
	return true
}

// applyIncrementalPatch 增删补丁（对齐 _apply_incremental_patch：manifest
// 匹配过滤 → add/delete 分支）。
func (w *IncrementalIndexBuildWorkflow) applyIncrementalPatch(existingNodes []map[string]any, existingCatalog []build.CatalogRecord) ([]map[string]any, []build.CatalogRecord, map[string]bool, map[string]bool, error) {
	remainingPaths := map[string]bool{}
	for _, p := range w.itemPaths {
		remainingPaths[p] = true
	}
	removedPathSet := map[string]bool{}
	for _, p := range w.removedPaths {
		removedPathSet[p] = true
	}
	keptCatalog := []build.CatalogRecord{}
	for _, record := range existingCatalog {
		if !recordMatchesManifestPaths(record, remainingPaths) {
			continue
		}
		if recordMatchesManifestPaths(record, removedPathSet) {
			continue
		}
		keptCatalog = append(keptCatalog, record)
	}

	if len(w.addedPaths) > 0 {
		nodes, catalogRecords, affected, force, err := w.applyAddPatch(existingNodes, keptCatalog)
		return nodes, catalogRecords, affected, force, err
	}
	nodes, catalogRecords, affected, force := w.applyDeletePatch(existingNodes, existingCatalog, keptCatalog, removedPathSet)
	return nodes, catalogRecords, affected, force, nil
}

// applyAddPatch 新增补丁（对齐 _apply_add_patch：并入树 → catalog 合并 →
// 受影响分支/强制重建登记）。
func (w *IncrementalIndexBuildWorkflow) applyAddPatch(existingNodes []map[string]any, keptCatalog []build.CatalogRecord) ([]map[string]any, []build.CatalogRecord, map[string]bool, map[string]bool, error) {
	scannedAdded := w.addedScannedSkills
	if scannedAdded == nil {
		var err error
		scannedAdded, err = w.scanAddedSkills()
		if err != nil {
			return nil, nil, nil, nil, err
		}
	}
	nodes, placementReport := MergeAddedSkillsIntoTreeWithReport(existingNodes, scannedAdded,
		w.config.IncrementalMinAddConfidence, w.config.IncrementalMinAddConfidenceMargin)
	restrict := map[string]bool{}
	for workerID := range scannedAdded {
		restrict[workerID] = true
	}
	addedCatalog := BuildCatalogRecordsFromNodes(nodes, scannedAdded, restrict)
	merged := map[string]build.CatalogRecord{}
	for _, record := range keptCatalog {
		merged[record.WorkerID] = record
	}
	for _, record := range addedCatalog {
		merged[record.WorkerID] = record
	}
	catalogRecords := make([]build.CatalogRecord, 0, len(merged))
	for _, record := range merged {
		catalogRecords = append(catalogRecords, record)
	}
	sort.SliceStable(catalogRecords, func(i, j int) bool { return catalogRecords[i].CID < catalogRecords[j].CID })
	affectedBranchCids := map[string]bool{}
	for _, decision := range placementReport.PlacementDecisions {
		for cid := range BranchAndAncestors(decision.ParentCid) {
			affectedBranchCids[cid] = true
		}
	}
	lowConfidenceWorkerIDs := map[string]bool{}
	for _, workerID := range placementReport.LowConfidenceWorkerIDs {
		lowConfidenceWorkerIDs[workerID] = true
	}
	forceRebuildBranchCids := map[string]bool{}
	for _, decision := range placementReport.PlacementDecisions {
		if lowConfidenceWorkerIDs[decision.WorkerID] {
			forceRebuildBranchCids[decision.ParentCid] = true
		}
	}
	return nodes, catalogRecords, affectedBranchCids, forceRebuildBranchCids, nil
}

// applyDeletePatch 删除补丁（对齐 _apply_delete_patch：裁删 + 受影响分支登记）。
func (w *IncrementalIndexBuildWorkflow) applyDeletePatch(existingNodes []map[string]any, existingCatalog []build.CatalogRecord, keptCatalog []build.CatalogRecord, removedPathSet map[string]bool) ([]map[string]any, []build.CatalogRecord, map[string]bool, map[string]bool) {
	removedWorkerIDs := map[string]bool{}
	for _, record := range existingCatalog {
		if recordMatchesManifestPaths(record, removedPathSet) {
			removedWorkerIDs[record.WorkerID] = true
		}
	}
	affectedBranchCids := ParentBranchesForWorkers(existingNodes, removedWorkerIDs)
	nodes := PruneDeletedSkillsFromTree(existingNodes, removedWorkerIDs)
	catalogRecords := append([]build.CatalogRecord(nil), keptCatalog...)
	sort.SliceStable(catalogRecords, func(i, j int) bool { return catalogRecords[i].CID < catalogRecords[j].CID })
	return nodes, catalogRecords, affectedBranchCids, map[string]bool{}
}

// maintainIncrementalTree 增量维护（对齐 _maintain_incremental_tree：LLM 可用
// 挂重建器 → 维护 → 对齐（重建时保留 cid））。
func (w *IncrementalIndexBuildWorkflow) maintainIncrementalTree(nodes []map[string]any, affectedBranchCids map[string]bool, forceRebuildBranchCids map[string]bool, recordsByWorker map[string]build.CatalogRecord) []map[string]any {
	var subtreeRebuilder SubtreeRebuilder
	if CanBuildTreeWithLLM(w.config) {
		rebuilder := NewIncrementalSubtreeRebuilder(w.config)
		subtreeRebuilder = rebuilder.Rebuild
	}
	maintainedNodes, maintenanceReport := ApplyIncrementalTreeMaintenance(nodes,
		affectedBranchCids, recordsByWorker, w.config.TreeBranchingFactor,
		w.config.IncrementalBranchImbalanceRatio, forceRebuildBranchCids, subtreeRebuilder)
	preserveTreeCids := len(maintenanceReport.RebuiltBranchCids) > 0
	if len(maintenanceReport.RebuiltBranchCids) > 0 || len(maintenanceReport.HealthIssues) > 0 {
		details := []string{}
		for i, issue := range maintenanceReport.HealthIssues {
			if i >= maxLoggedHealthIssues {
				break
			}
			details = append(details, issue.Detail)
		}
		logger.Info(logger.ComponentCommon).Str("scope", "index_builder").
			Strs("rebuilt", maintenanceReport.RebuiltBranchCids).
			Strs("remaining_health_issues", details).
			Msg("incremental tree maintenance")
	}
	return AlignLeafNodesWithCatalog(maintainedNodes, recordsByWorker, preserveTreeCids)
}

// writeIncrementalOutputs 产物写出（对齐 _write_incremental_outputs）。
func (w *IncrementalIndexBuildWorkflow) writeIncrementalOutputs(nodes []map[string]any, catalogRecords []build.CatalogRecord) error {
	_, err := WriteIndexOutputs(w.outputDir, w.manifestItemPaths, nodes, catalogRecords,
		"incremental", w.itemType, w.config.GenerateTreeHTML)
	return err
}

// scanAddedSkills 新增条目扫描（对齐 _scan_added_skills：物化 → 逐条目扫描
// → 源路径回填）。
func (w *IncrementalIndexBuildWorkflow) scanAddedSkills() (map[string]map[string]any, error) {
	scanned := map[string]map[string]any{}
	tmpDir, err := os.MkdirTemp("", "retriever-index-added-items-")
	if err != nil {
		return nil, err
	}
	// 清理失败无恢复路径，显式忽略以满足 errcheck
	defer func() { _ = os.RemoveAll(tmpDir) }()
	resolvedItemPaths, err := ResolveMaterializedItemPaths(w.addedPaths, tmpDir, w.itemType)
	if err != nil {
		return nil, err
	}
	for _, item := range resolvedItemPaths {
		skillDir := item.MaterializedDir
		scanRoot := filepath.Dir(skillDir)
		scanner, err := scanners.CreateScanner(w.itemType, scanRoot, scanRoot)
		if err != nil {
			return nil, err
		}
		for _, scannedItem := range scanner.ToDictList(nil) {
			if pyStr(scannedItem["id"]) == filepath.Base(skillDir) {
				entry := scannedItem
				if !shared.IsS3URI(item.SourcePath) {
					entry["path"] = NormalizeManifestItemPath(item.SourcePath)
				} else {
					entry["path"] = item.SourcePath
				}
				scanned[filepath.Base(skillDir)] = entry
				break
			}
		}
	}
	return scanned, nil
}

// ──────────────────────────── 包级函数 ────────────────────────────

// BranchAndAncestors 分支与祖先集（对齐 branch_and_ancestors）。
func BranchAndAncestors(cid string) map[string]bool {
	parts := []string{}
	for _, part := range strings.Split(cid, ".") {
		if part != "" {
			parts = append(parts, part)
		}
	}
	ancestors := map[string]bool{}
	for index := 1; index <= len(parts); index++ {
		ancestors[strings.Join(parts[:index], ".")] = true
	}
	return ancestors
}

// ParentBranchesForWorkers 技能父分支集（对齐 parent_branches_for_workers）。
func ParentBranchesForWorkers(nodes []map[string]any, workerIDs map[string]bool) map[string]bool {
	branches := map[string]bool{}
	for _, rawNode := range nodes {
		workerID := pyStr(rawNode["worker_id"])
		if !workerIDs[workerID] {
			continue
		}
		cid := pyStr(rawNode["cid"])
		parent := ""
		if idx := strings.LastIndex(cid, "."); idx >= 0 {
			parent = cid[:idx]
		}
		for ancestor := range BranchAndAncestors(parent) {
			branches[ancestor] = true
		}
	}
	return branches
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// nonEmptyStrings 非空串过滤（对齐 _non_empty_strings）。
func nonEmptyStrings(values []string) []string {
	results := []string{}
	for _, value := range values {
		normalized := strings.TrimSpace(value)
		if normalized != "" {
			results = append(results, normalized)
		}
	}
	return results
}

// recordMatchesManifestPaths 记录路径匹配（对齐 _record_matches_manifest_paths：
// 归一 skill_path 或 jsonl://skill/<id> 双形态）。
func recordMatchesManifestPaths(record build.CatalogRecord, manifestPaths map[string]bool) bool {
	if manifestPaths[NormalizeManifestItemPath(record.SkillPath)] {
		return true
	}
	workerID := strings.TrimSpace(record.WorkerID)
	return workerID != "" && manifestPaths[fmt.Sprintf("jsonl://skill/%s", workerID)]
}

// addedScannedMapOrNil nil 语义保持。
func addedScannedMapOrNil(copied map[string]map[string]any, original map[string]map[string]any) map[string]map[string]any {
	if original == nil {
		return nil
	}
	return copied
}
