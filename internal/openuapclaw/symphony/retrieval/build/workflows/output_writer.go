package workflows

// output_writer.go 对齐 output_writer.py：索引产物写出（描述增补后的树索引
// /可选 HTML/catalog/manifest）。

import (
	"os"
	"path/filepath"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build"
	buildio "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build/io"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build/tree"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// WriteIndexOutputs 索引产物写出（对齐 write_index_outputs：树索引（描述
// 增补）→ HTML 条件写/删 → catalog → manifest；返回增补后节点）。
func WriteIndexOutputs(outputDir string, manifestItemPaths []string, treeNodes []map[string]any, catalogRecords []build.CatalogRecord, mode, itemType string, generateTreeHTML bool) ([]map[string]any, error) {
	enrichedNodes := EnrichBranchDescriptions(treeNodes, catalogRecords)
	if err := buildio.WriteTreePreset(map[string]any{"nodes": enrichedNodes},
		filepath.Join(outputDir, build.TreeIndexFilename)); err != nil {
		return nil, err
	}
	if generateTreeHTML {
		if err := tree.GenerateHTML(
			TreeNodesToTreeDict(enrichedNodes, catalogRecords),
			filepath.Join(outputDir, build.TreeHTMLFilename)); err != nil {
			return nil, err
		}
	} else {
		UnlinkIfExists(filepath.Join(outputDir, build.TreeHTMLFilename))
	}
	if err := WriteCatalog(catalogRecords, filepath.Join(outputDir, build.CatalogFilename)); err != nil {
		return nil, err
	}
	workerIDs := make([]string, 0, len(catalogRecords))
	for _, record := range catalogRecords {
		workerIDs = append(workerIDs, record.WorkerID)
	}
	if err := buildio.WriteManifest(outputDir, manifestItemPaths, workerIDs, mode, itemType); err != nil {
		return nil, err
	}
	return enrichedNodes, nil
}

// UnlinkIfExists 条件删除（对齐 unlink_if_exists）。
func UnlinkIfExists(path string) {
	if _, err := os.Stat(path); err == nil {
		_ = os.Remove(path)
	}
}
