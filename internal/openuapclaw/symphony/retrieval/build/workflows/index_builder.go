package workflows

// index_builder.go 对齐 index_builder.py：IndexBuilder 门面（build/add/delete
// 三入口 + S3 输出上传包装）。Python re-export 别名段（向后兼容私有名）Go 同
// 包直调无别名层。

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build"
	buildio "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build/io"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared"
)

// ──────────────────────────── 结构体 ────────────────────────────

// IndexBuilder 索引构建门面（对齐 IndexBuilder 全静态方法 → Go 静态函数族）。
type IndexBuilder struct{}

// workflowFactory 工作流工厂（对齐 workflow_factory 闭包）。
type workflowFactory func(localOutputDir string) (buildRunner, error)

// buildRunner 构建 runner（IndexBuildWorkflow/IncrementalIndexBuildWorkflow
// 的 Build 统一面）。
type buildRunner interface {
	Build() (string, error)
}

// ──────────────────────────── 导出函数 ────────────────────────────

// IndexBuilderBuild 全量构建（对齐 IndexBuilder.build：输入解析 → 预扫 →
// 工厂 → S3 条件上传包装）。
func IndexBuilderBuild(itemPaths []string, outputDir string, itemType string, config, runtimeConfig *BuildConfig, itemJSONLPath string) (string, error) {
	timer := shared.NewStageTimer("IndexBuilder.build")
	defer timer.Finish()
	if strings.TrimSpace(outputDir) == "" {
		return "", fmt.Errorf("IndexBuilder.build: output_dir is required")
	}
	normalizedItemPaths, err := ResolveItemPathsOrError(itemPaths, itemJSONLPath, "build")
	if err != nil {
		return "", err
	}
	resolvedConfig, err := ResolveBuildConfig(config, runtimeConfig)
	if err != nil {
		return "", err
	}
	preScannedSkills, manifestItemPaths, err := LoadPreScannedItems(itemJSONLPath, normalizedItemPaths)
	if err != nil {
		return "", err
	}
	outputValue := strings.TrimSpace(outputDir)
	factory := func(localOutputDir string) (buildRunner, error) {
		return NewIndexBuildWorkflow(manifestItemPaths, localOutputDir, resolvedConfig, itemType,
			preScannedSkills, manifestItemPaths)
	}
	return buildAndMaybeUploadS3(outputValue, outputDir, "retriever-index-s3-output-", factory, timer)
}

// IndexBuilderAdd 增量添加（对齐 IndexBuilder.add：基线物化 → 存量+新增合并）。
func IndexBuilderAdd(itemPaths []string, baseIndexDir, outputDir string, itemType string, config, runtimeConfig *BuildConfig, itemJSONLPath string) (string, error) {
	timer := shared.NewStageTimer("IndexBuilder.add")
	defer timer.Finish()
	if strings.TrimSpace(baseIndexDir) == "" {
		return "", fmt.Errorf("IndexBuilder.add: base_index_dir is required")
	}
	if strings.TrimSpace(outputDir) == "" {
		return "", fmt.Errorf("IndexBuilder.add: output_dir is required")
	}
	baseDir, err := MaterializeExistingIndexDir(baseIndexDir, "retriever-index-add-cache")
	if err != nil {
		return "", err
	}
	manifest, err := buildio.LoadManifest(baseDir)
	if err != nil {
		return "", err
	}
	var existing []string
	if rawExisting, ok := manifest["item_paths"].([]any); ok {
		for _, item := range rawExisting {
			existing = append(existing, pyStr(item))
		}
	}
	normalizedItemPaths, err := ResolveItemPathsOrError(itemPaths, itemJSONLPath, "add")
	if err != nil {
		return "", err
	}
	addedScannedSkills, addedPaths, err := LoadPreScannedItems(itemJSONLPath, normalizedItemPaths)
	if err != nil {
		return "", err
	}
	combined := buildio.NormalizeItemPaths(append(append([]string(nil), existing...), addedPaths...))
	resolvedConfig, err := ResolveBuildConfig(config, runtimeConfig)
	if err != nil {
		return "", err
	}
	outputValue := strings.TrimSpace(outputDir)
	factory := func(localOutputDir string) (buildRunner, error) {
		return NewIncrementalIndexBuildWorkflow(combined, localOutputDir, resolvedConfig, baseDir,
			addedPaths, []string{}, itemType, addedScannedSkills, combined)
	}
	return buildAndMaybeUploadS3(outputValue, outputDir, "retriever-index-add-s3-output-", factory, timer)
}

// IndexBuilderDelete 增量删除（对齐 IndexBuilder.delete：存量剔除 removed）。
func IndexBuilderDelete(itemPaths []string, baseIndexDir, outputDir string, itemType string, config, runtimeConfig *BuildConfig, itemJSONLPath string) (string, error) {
	timer := shared.NewStageTimer("IndexBuilder.delete")
	defer timer.Finish()
	if strings.TrimSpace(baseIndexDir) == "" {
		return "", fmt.Errorf("IndexBuilder.delete: base_index_dir is required")
	}
	if strings.TrimSpace(outputDir) == "" {
		return "", fmt.Errorf("IndexBuilder.delete: output_dir is required")
	}
	baseDir, err := MaterializeExistingIndexDir(baseIndexDir, "retriever-index-delete-cache")
	if err != nil {
		return "", err
	}
	manifest, err := buildio.LoadManifest(baseDir)
	if err != nil {
		return "", err
	}
	var existing []string
	if rawExisting, ok := manifest["item_paths"].([]any); ok {
		for _, item := range rawExisting {
			existing = append(existing, pyStr(item))
		}
	}
	normalizedItemPaths, err := ResolveItemPathsOrError(itemPaths, itemJSONLPath, "delete")
	if err != nil {
		return "", err
	}
	_, removedPaths, err := LoadPreScannedItems(itemJSONLPath, normalizedItemPaths)
	if err != nil {
		return "", err
	}
	removed := map[string]bool{}
	for _, p := range removedPaths {
		removed[p] = true
	}
	var keptExisting []string
	for _, path := range existing {
		if !removed[path] {
			keptExisting = append(keptExisting, path)
		}
	}
	normalizedRemaining := buildio.NormalizeItemPaths(keptExisting)
	resolvedConfig, err := ResolveBuildConfig(config, runtimeConfig)
	if err != nil {
		return "", err
	}
	outputValue := strings.TrimSpace(outputDir)
	removedSorted := make([]string, 0, len(removed))
	for p := range removed {
		removedSorted = append(removedSorted, p)
	}
	sort.Strings(removedSorted)
	factory := func(localOutputDir string) (buildRunner, error) {
		return NewIncrementalIndexBuildWorkflow(normalizedRemaining, localOutputDir, resolvedConfig, baseDir,
			[]string{}, removedSorted, itemType, nil, normalizedRemaining)
	}
	return buildAndMaybeUploadS3(outputValue, outputDir, "retriever-index-delete-s3-output-", factory, timer)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// buildAndMaybeUploadS3 构建与条件上传（对齐 _build_and_maybe_upload_s3：
// S3 输出 → 临时本地构建 → upload_local_dir_to_s3；本地输出直建）。
func buildAndMaybeUploadS3(outputValue, localOutputDir, tempPrefix string, factory workflowFactory, timer *shared.StageTimer) (string, error) {
	if shared.IsS3URI(outputValue) {
		tmpDir, err := os.MkdirTemp("", tempPrefix)
		if err != nil {
			return "", err
		}
		// 清理失败无恢复路径，显式忽略以满足 errcheck
		defer func() { _ = os.RemoveAll(tmpDir) }()
		materializedOutputDir := filepath.Join(tmpDir, "index")
		runner, err := factory(materializedOutputDir)
		if err != nil {
			return "", err
		}
		if _, err := runner.Build(); err != nil {
			return "", err
		}
		var uploadErr error
		timer.RunPhase("upload_s3_output", func() {
			uploadErr = shared.UploadLocalDirToS3(context.TODO(), materializedOutputDir, outputValue)
		})
		if uploadErr != nil {
			return "", uploadErr
		}
		return strings.TrimRight(outputValue, "/"), nil
	}
	runner, err := factory(localOutputDir)
	if err != nil {
		return "", err
	}
	return runner.Build()
}

// 保留 build 包引用（文件名常量经 full_build 间接使用；此处显式占位防误删）。
var _ = build.CatalogFilename
