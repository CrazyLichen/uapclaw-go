package workflows

// item_sources.go 对齐 item_sources.py：条目路径解析/物化（本地目录/zip、
// S3/http 归档下载解压、安全解包、去重校验）。

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	buildio "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build/io"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build/scanners"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ResolvedItemPath 物化条目路径（对齐 ResolvedItemPath frozen dataclass）。
type ResolvedItemPath struct {
	// SourcePath 源路径
	SourcePath string
	// SourceType 源类型（local_dir/local_zip/s3_zip/http_zip）
	SourceType string
	// MaterializedDir 物化目录
	MaterializedDir string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// LoadPreScannedItems 预扫描条目装载（对齐 load_pre_scanned_items：jsonl
// 文本非空 → 解析条目+manifest 路径归一；否则默认路径直返）。
func LoadPreScannedItems(itemJSONLPath string, defaultPaths []string) (map[string]map[string]any, []string, error) {
	jsonlText, err := buildio.LoadItemsJSONLText(itemJSONLPath)
	if err != nil {
		return nil, nil, err
	}
	if strings.TrimSpace(jsonlText) == "" {
		return nil, append([]string(nil), defaultPaths...), nil
	}
	scannedItems, manifestPaths := buildio.ParseJSONLScannedItems(jsonlText)
	return scannedItems, buildio.NormalizeItemPaths(manifestPaths), nil
}

// ResolveItemPathsOrError 条目路径校验（对齐 resolve_item_paths_or_error：
// 归一非空直返；jsonl 提供时空表直返；否则报错）。
func ResolveItemPathsOrError(itemPaths []string, itemJSONLPath, operation string) ([]string, error) {
	normalizedItemPaths := buildio.NormalizeItemPaths(itemPaths)
	if len(normalizedItemPaths) > 0 {
		return normalizedItemPaths, nil
	}
	if strings.TrimSpace(itemJSONLPath) != "" {
		return []string{}, nil
	}
	return nil, fmt.Errorf("IndexBuilder.%s: item_paths is empty and item_jsonl_path is not provided", operation)
}

// MaterializeExistingIndexDir 索引目录物化（对齐 materialize_existing_index_dir：
// S3 URI 走 shared 物化，否则本地绝对化）。
func MaterializeExistingIndexDir(baseIndexDir, cacheNamespace string) (string, error) {
	raw := strings.TrimSpace(baseIndexDir)
	if shared.IsS3URI(raw) {
		// 对齐 materialize_s3_dir(raw, cache_namespace=...)：相对路径清单
		// 由 S3 端列出（空表交由 shared 层枚举）
		return shared.MaterializeS3Dir(context.TODO(), raw, nil, cacheNamespace)
	}
	abs, err := filepath.Abs(baseIndexDir)
	if err != nil {
		return "", err
	}
	return abs, nil
}

// ResolveMaterializedItemPaths 条目物化（对齐 resolve_materialized_item_paths：
// 本地目录/zip、S3/http zip 下载解压；目录名去重校验）。
func ResolveMaterializedItemPaths(itemPaths []string, workDir, itemType string) ([]ResolvedItemPath, error) {
	resolved := []ResolvedItemPath{}
	extractedRoot := filepath.Join(workDir, "materialized")
	if err := os.MkdirAll(extractedRoot, 0o755); err != nil {
		return nil, err
	}
	scannerClass, err := scanners.GetScannerClass(itemType)
	if err != nil {
		return nil, err
	}

	for index, rawPath := range itemPaths {
		rawText := strings.TrimSpace(rawPath)
		if rawText == "" {
			continue
		}
		if shared.IsS3URI(rawText) || buildio.IsHTTPURI(rawText) {
			archivePath, err := DownloadRemoteZip(rawText, filepath.Join(extractedRoot, fmt.Sprintf("item-%d.zip", index)))
			if err != nil {
				return nil, err
			}
			itemDir, err := ExtractItemZip(archivePath, filepath.Join(extractedRoot, fmt.Sprintf("item-%d", index)), scannerClass)
			if err != nil {
				return nil, err
			}
			sourceType := "http_zip"
			if shared.IsS3URI(rawText) {
				sourceType = "s3_zip"
			}
			resolved = append(resolved, ResolvedItemPath{
				SourcePath: rawText, SourceType: sourceType, MaterializedDir: itemDir})
			continue
		}

		expanded := strings.ReplaceAll(rawText, "~", os.Getenv("HOME"))
		localPath, err := filepath.Abs(expanded)
		if err != nil {
			return nil, err
		}
		info, err := os.Stat(localPath)
		if err != nil {
			return nil, fmt.Errorf("Item path not found: %s", localPath)
		}
		if info.IsDir() {
			candidate := scannerClass.Scanner.DetectItemRoot(localPath)
			if candidate == "" {
				continue
			}
			resolved = append(resolved, ResolvedItemPath{
				SourcePath: localPath, SourceType: "local_dir", MaterializedDir: candidate})
			continue
		}
		if !info.IsDir() && strings.ToLower(filepath.Ext(localPath)) == ".zip" {
			itemDir, err := ExtractItemZip(localPath, filepath.Join(extractedRoot, fmt.Sprintf("item-%d", index)), scannerClass)
			if err != nil {
				return nil, err
			}
			resolved = append(resolved, ResolvedItemPath{
				SourcePath: localPath, SourceType: "local_zip", MaterializedDir: itemDir})
			continue
		}
		return nil, fmt.Errorf(
			"Unsupported item path: %s. Only local dir/zip, s3://...zip, and http(s)://...zip are supported", rawText)
	}

	names := map[string]bool{}
	for _, item := range resolved {
		base := filepath.Base(item.MaterializedDir)
		if names[base] {
			return nil, fmt.Errorf("Duplicate skill directory name detected: %s", base)
		}
		names[base] = true
	}
	return resolved, nil
}

// DownloadRemoteZip 远端 zip 下载（对齐 download_remote_zip：非 .zip 报错；
// http 直下，S3 经 index_builder 公开面转发）。
func DownloadRemoteZip(uri, destinationPath string) (string, error) {
	if !strings.HasSuffix(strings.ToLower(uri), ".zip") {
		return "", fmt.Errorf("Remote item path must point to a zip file: %s", uri)
	}
	if buildio.IsHTTPURI(uri) {
		return buildio.DownloadHTTPObjectToPath(uri, destinationPath)
	}
	// S3 分支经 index_builder.download_s3_object_to_path 公开面转发
	// （Python from workflows import index_builder 同向转发，偏差：Go 包内直调）
	return downloadS3ObjectToPath(uri, destinationPath)
}

// ExtractItemZip 条目 zip 解压（对齐 extract_item_zip：安全解包 → 直探 →
// 单子目录探 → 全量候选去重裁决）。
func ExtractItemZip(zipPath, targetDir string, scannerClass *scanners.ScannerClass) (string, error) {
	if strings.ToLower(filepath.Ext(zipPath)) != ".zip" {
		return "", fmt.Errorf("Zip path expected, got: %s", zipPath)
	}
	if _, err := os.Stat(targetDir); err == nil {
		if err := os.RemoveAll(targetDir); err != nil {
			return "", err
		}
	}
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return "", err
	}
	if err := SafeExtractZip(zipPath, targetDir); err != nil {
		return "", err
	}

	if direct := scannerClass.Scanner.DetectItemRoot(targetDir); direct != "" {
		return direct, nil
	}

	entries, err := os.ReadDir(targetDir)
	if err != nil {
		return "", err
	}
	var childDirs []string
	for _, entry := range entries {
		if entry.IsDir() && !strings.HasPrefix(entry.Name(), ".") {
			childDirs = append(childDirs, filepath.Join(targetDir, entry.Name()))
		}
	}
	sort.Strings(childDirs)
	if len(childDirs) == 1 {
		if nested := scannerClass.Scanner.DetectItemRoot(childDirs[0]); nested != "" {
			return nested, nil
		}
	}

	candidateRoots := map[string]bool{}
	err = filepath.Walk(targetDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return nil
		}
		if strings.Contains(path, "__MACOSX") {
			return nil
		}
		if scannerClass.Scanner.DetectItemRoot(path) != "" {
			abs, _ := filepath.Abs(path)
			candidateRoots[abs] = true
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	var uniqueParents []string
	for root := range candidateRoots {
		uniqueParents = append(uniqueParents, root)
	}
	sort.Strings(uniqueParents)
	if len(uniqueParents) == 1 {
		return uniqueParents[0], nil
	}
	if len(uniqueParents) > 1 {
		var pretty []string
		for i, p := range uniqueParents {
			if i >= 5 {
				break
			}
			rel, _ := filepath.Rel(targetDir, p)
			pretty = append(pretty, rel)
		}
		return "", fmt.Errorf("Zip archive contains multiple item roots; unable to choose one: %s",
			strings.Join(pretty, ", "))
	}
	return "", fmt.Errorf("Zip archive does not contain a valid %s root: %s", scannerClass.ItemTypeName, zipPath)
}

// SafeExtractZip 安全解包（对齐 safe_extract_zip：成员路径越界预检）。
func SafeExtractZip(zipPath, targetDir string) error {
	reader, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	// Close 失败无恢复路径，显式忽略以满足 errcheck
	defer func() { _ = reader.Close() }()
	targetRoot, err := filepath.Abs(targetDir)
	if err != nil {
		return err
	}
	for _, member := range reader.File {
		memberName := strings.ReplaceAll(strings.TrimSpace(member.Name), "\\", "/")
		memberPath := filepath.Join(targetRoot, memberName)
		abs, err := filepath.Abs(memberPath)
		if err != nil || !strings.HasPrefix(abs, targetRoot+string(os.PathSeparator)) && abs != targetRoot {
			return fmt.Errorf("Unsafe zip member path: %s", member.Name)
		}
	}
	for _, member := range reader.File {
		target := filepath.Join(targetRoot, strings.ReplaceAll(member.Name, "\\", "/"))
		if member.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		src, err := member.Open()
		if err != nil {
			return err
		}
		dst, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, member.Mode())
		if err != nil {
			// 出错路径的清理失败可容忍
			_ = src.Close()
			return err
		}
		_, err = io.Copy(dst, src)
		// 收尾关闭失败由 Copy 的错误与短写兜底，显式忽略
		_ = src.Close()
		_ = dst.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// ValidateItemDir 条目目录校验（对齐 validate_item_dir）。
func ValidateItemDir(path string, scannerClass *scanners.ScannerClass) (string, error) {
	candidate := scannerClass.Scanner.DetectItemRoot(path)
	if candidate == "" {
		return "", fmt.Errorf("Item directory does not contain a valid %s root: %s", scannerClass.ItemTypeName, path)
	}
	return candidate, nil
}

// NormalizeManifestItemPath manifest 条目路径归一（对齐
// normalize_manifest_item_path：passthrough 原样，本地绝对化）。
func NormalizeManifestItemPath(value string) string {
	raw := strings.TrimSpace(value)
	if buildio.IsPassthroughItemURI(raw) {
		return raw
	}
	expanded := strings.ReplaceAll(raw, "~", os.Getenv("HOME"))
	abs, err := filepath.Abs(expanded)
	if err != nil {
		return expanded
	}
	return abs
}

// MaterializeItemDirsForScan 扫描期物化（对齐 materialize_item_dirs_for_scan：
// 临时目录承载 + 失败清理；Go 侧返回工作目录路径由调用方 defer RemoveAll）。
func MaterializeItemDirsForScan(itemPaths []string, itemType string) (string, []ResolvedItemPath, error) {
	tmpDir, err := os.MkdirTemp("", "retriever-index-added-items-")
	if err != nil {
		return "", nil, err
	}
	resolved, err := ResolveMaterializedItemPaths(itemPaths, tmpDir, itemType)
	if err != nil {
		// 清理失败可容忍
		_ = os.RemoveAll(tmpDir)
		return "", nil, err
	}
	return tmpDir, resolved, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// downloadS3ObjectToPath S3 对象下载（shared 面转发占位；S3 下载实现在
// shared 包，这里仅签名承接 Python index_builder 转发形态）。
func downloadS3ObjectToPath(uri, destinationPath string) (string, error) {
	return shared.DownloadS3ObjectToPath(context.Background(), uri, destinationPath)
}
