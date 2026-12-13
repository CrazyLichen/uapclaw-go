package workflows

// full_build.go 对齐 full_build.py：_IndexBuildWorkflow——全量索引构建
// （物化条目 → LLM 树/one-shot/回退树 → catalog+产物写出）。

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build/scanners"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build/tree"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared"
)

// IndexBuilderLogger 构建日志组件（对齐 logging.getLogger("index_builder")；
// Go 日志按组件面记录）。
const indexBuilderLogScope = "index_builder"

// ──────────────────────────── 结构体 ────────────────────────────

// IndexBuildWorkflow 全量构建工作流（对齐 _IndexBuildWorkflow）。
type IndexBuildWorkflow struct {
	// itemPaths 条目路径
	itemPaths []string
	// outputDir 输出目录
	outputDir string
	// config 解析配置
	config *ResolvedBuildConfig
	// itemType 条目类型
	itemType string
	// preScannedSkills 预扫描条目（nil=走物化路径）
	preScannedSkills map[string]map[string]any
	// manifestItemPaths manifest 条目路径
	manifestItemPaths []string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewIndexBuildWorkflow 构造（对齐 __init__）。
func NewIndexBuildWorkflow(itemPaths []string, outputDir string, resolvedConfig *ResolvedBuildConfig, itemType string, preScannedSkills map[string]map[string]any, manifestItemPaths []string) (*IndexBuildWorkflow, error) {
	normalizedType, err := scanners.NormalizeItemType(itemType)
	if err != nil {
		return nil, err
	}
	trimmedPaths := []string{}
	for _, path := range itemPaths {
		if p := strings.TrimSpace(path); p != "" {
			trimmedPaths = append(trimmedPaths, p)
		}
	}
	absOutput, err := filepath.Abs(outputDir)
	if err != nil {
		return nil, err
	}
	copiedScanned := map[string]map[string]any{}
	if preScannedSkills != nil {
		for k, v := range preScannedSkills {
			entry := map[string]any{}
			for kk, vv := range v {
				entry[kk] = vv
			}
			copiedScanned[k] = entry
		}
	}
	trimmedManifest := []string{}
	for _, path := range manifestItemPaths {
		if p := strings.TrimSpace(path); p != "" {
			trimmedManifest = append(trimmedManifest, p)
		}
	}
	if len(trimmedManifest) == 0 {
		trimmedManifest = append([]string(nil), trimmedPaths...)
	}
	return &IndexBuildWorkflow{
		itemPaths:         trimmedPaths,
		outputDir:         absOutput,
		config:            resolvedConfig,
		itemType:          normalizedType,
		preScannedSkills:  preScannedSkillsMapOrNil(copiedScanned, preScannedSkills),
		manifestItemPaths: trimmedManifest,
	}, nil
}

// Build 构建入口（对齐 build：工作区 → 物化/预扫 → 树预设 → 产物写出）。
func (w *IndexBuildWorkflow) Build() (string, error) {
	timer := shared.NewStageTimer("_IndexBuildWorkflow.build")
	defer timer.Finish()
	if err := os.MkdirAll(w.outputDir, 0o755); err != nil {
		return "", err
	}
	if w.preScannedSkills != nil {
		return w.buildFromPreScanned(timer)
	}
	tmpDir, err := os.MkdirTemp("", "retriever-index-build-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpDir)
	aggregateDir := filepath.Join(tmpDir, "skills")
	if err := os.MkdirAll(aggregateDir, 0o755); err != nil {
		return "", err
	}
	var resolvedItemPaths []ResolvedItemPath
	var treePreset map[string]any
	err = timerPhase("materialize_items", func() error {
		var err error
		resolvedItemPaths, err = ResolveMaterializedItemPaths(w.itemPaths, tmpDir, w.itemType)
		if err != nil {
			return err
		}
		return w.materializeSkillDirs(aggregateDir, resolvedItemPaths)
	})
	if err != nil {
		return "", err
	}
	err = timerPhase("build_tree", func() error {
		var err error
		treePreset, err = w.buildTreePreset(aggregateDir, filepath.Join(w.outputDir, build.TreeIndexFilename),
			resolvedItemPaths, nil)
		return err
	})
	if err != nil {
		return "", err
	}
	if err := w.writeOutputs(treePreset, aggregateDir, resolvedItemPaths, nil, timer); err != nil {
		return "", err
	}
	return w.outputDir, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// buildFromPreScanned 预扫描构建（对齐 _build_from_pre_scanned）。
func (w *IndexBuildWorkflow) buildFromPreScanned(timer *shared.StageTimer) (string, error) {
	treePreset, err := w.buildTreePreset(w.outputDir, filepath.Join(w.outputDir, build.TreeIndexFilename),
		nil, w.preScannedSkills)
	if err != nil {
		return "", err
	}
	if err := w.writeOutputs(treePreset, w.outputDir, nil, w.preScannedSkills, timer); err != nil {
		return "", err
	}
	return w.outputDir, nil
}

// buildTreePreset 树预设（对齐 _build_tree_preset：LLM 可用 → one-shot/递归；
// 失败回退树按 allow_fallback_tree 分支）。
func (w *IndexBuildWorkflow) buildTreePreset(aggregateDir, treeOutputPath string, resolvedItemPaths []ResolvedItemPath, preScannedSkills map[string]map[string]any) (map[string]any, error) {
	if CanBuildTreeWithLLM(w.config) {
		logger.Info(logger.ComponentCommon).Str("scope", indexBuilderLogScope).
			Str("method", oneShotOrRecursive(w.itemType)).
			Float64("timeout_seconds", w.config.TreeTimeoutSeconds).
			Msg("tree llm runtime")
		var result map[string]any
		var buildErr error
		buildErr = timerPhase("build_tree_llm", func() error {
			if w.itemType == "skill" {
				var err error
				result, err = w.buildOneShotTree(aggregateDir, preScannedSkills)
				return err
			}
			var err error
			result, err = buildTreeViaBuilder(aggregateDir, treeOutputPath, w.config, resolvedItemPaths,
				preScannedSkills, w.itemType)
			return err
		})
		if buildErr == nil {
			return result, nil
		}
		if !w.config.AllowFallbackTree {
			return nil, buildErr
		}
		logger.Warn(logger.ComponentCommon).Str("scope", indexBuilderLogScope).
			Str("reason", "tree llm failed").Err(buildErr).
			Msg("build fallback: tree -> fallback_tree")
	}
	if !w.config.AllowFallbackTree {
		return nil, fmt.Errorf("Tree build requested but no LLM capability is configured and fallback is disabled")
	}
	logger.Warn(logger.ComponentCommon).Str("scope", indexBuilderLogScope).
		Str("reason", "tree llm is unavailable").
		Msg("build fallback: tree -> fallback_tree")
	var fallback map[string]any
	err := timerPhase("build_tree_fallback", func() error {
		if preScannedSkills == nil {
			nodes, err := BuildFallbackTreeNodes(aggregateDir)
			if err != nil {
				return err
			}
			fallback = map[string]any{"nodes": nodes}
			return nil
		}
		fallback = map[string]any{"nodes": fallbackTreeNodesFromScanned(preScannedSkills)}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return fallback, nil
}

// buildOneShotTree one-shot 构建（对齐 _build_one_shot_tree：条目装载 →
// OneShotSkill 列表 → builder.build）。
func (w *IndexBuildWorkflow) buildOneShotTree(aggregateDir string, preScannedSkills map[string]map[string]any) (map[string]any, error) {
	var entries []map[string]any
	if preScannedSkills != nil {
		for _, v := range preScannedSkills {
			entries = append(entries, v)
		}
	} else {
		scanner, err := scanners.CreateScanner("skill", aggregateDir, aggregateDir)
		if err != nil {
			return nil, err
		}
		entries = scanner.ToDictList(nil)
	}
	skills := make([]tree.OneShotSkill, 0, len(entries))
	for _, item := range entries {
		name := pyStr(pyFirstNonNil(item["name"], item["id"]))
		skills = append(skills, tree.OneShotSkill{
			Name:        name,
			Description: pyStr(item["description"]),
			WorkerID:    pyStr(item["id"]),
			SkillPath:   pyStr(item["path"]),
		})
	}
	client := w.clientAsChatClient()
	oneShotBuilder, err := tree.NewOneShotSkillTreeBuilder(client, w.config.TreeLLMBaseURL, w.config.LLMModel,
		&tree.OneShotTreeBuildConfig{
			MaxDepth:        w.config.TreeMaxDepth,
			MaxOutputTokens: oneShotMaxOutputTokens(w.config.TreeMaxOutputTokens),
			TimeoutSeconds:  w.config.TreeTimeoutSeconds,
			Seed:            w.config.LLMSeed,
		})
	if err != nil {
		return nil, err
	}
	result, err := oneShotBuilder.Build(skills)
	if err != nil {
		return nil, err
	}
	logger.Info(logger.ComponentCommon).Str("scope", indexBuilderLogScope).
		Int("skills", len(skills)).Int("llm_calls", result.LLMCalls).
		Int("prompt_tokens", result.PromptTokens).Int("completion_tokens", result.CompletionTokens).
		Int("total_tokens", result.TotalTokens).Float64("elapsed_seconds", result.ElapsedSeconds).
		Msg("one-shot tree built")
	return result.TreePreset, nil
}

// clientAsChatClient 配置客户端转换（nil=按密钥构造，Python OpenAI(max_retries=0)
// 形态等价——Go 客户端无内建重试）。
func (w *IndexBuildWorkflow) clientAsChatClient() tree.ChatClient {
	if c, ok := w.config.LLMClient.(tree.ChatClient); ok && c != nil {
		return c
	}
	return tree.NewOpenAIClient(w.config.TreeLLMAPIKey, w.config.TreeLLMBaseURL)
}

// writeOutputs 产物写出（对齐 _write_outputs）。
func (w *IndexBuildWorkflow) writeOutputs(treePreset map[string]any, aggregateDir string, resolvedItemPaths []ResolvedItemPath, preScannedSkills map[string]map[string]any, timer *shared.StageTimer) error {
	var catalogRecords []build.CatalogRecord
	err := timerPhase("build_catalog_and_tree_outputs", func() error {
		var rawNodes []map[string]any
		if treePreset != nil {
			if nodes, ok := treePreset["nodes"].([]map[string]any); ok {
				rawNodes = nodes
			}
		}
		var err error
		catalogRecords, err = w.buildCatalogRecords(aggregateDir, rawNodes, resolvedItemPaths, preScannedSkills)
		if err != nil {
			return err
		}
		_, err = WriteIndexOutputs(w.outputDir, w.manifestItemPaths, rawNodes, catalogRecords,
			"full", w.itemType, w.config.GenerateTreeHTML)
		return err
	})
	return err
}

// materializeSkillDirs 技能目录聚合（对齐 _materialize_skill_dirs：符号链接
// 优先，失败复制；重名报错）。
func (w *IndexBuildWorkflow) materializeSkillDirs(aggregateDir string, itemPaths []ResolvedItemPath) error {
	for _, item := range itemPaths {
		destination := filepath.Join(aggregateDir, filepath.Base(item.MaterializedDir))
		if _, err := os.Stat(destination); err == nil {
			return fmt.Errorf("Duplicate skill directory name detected: %s", filepath.Base(item.MaterializedDir))
		}
		if err := os.Symlink(item.MaterializedDir, destination); err != nil {
			if err := copyTree(item.MaterializedDir, destination); err != nil {
				return err
			}
		}
	}
	return nil
}

// buildCatalogRecords catalog 构建（对齐 _build_catalog_records：预扫直用；
// 否则扫描聚合目录并回填源路径）。
func (w *IndexBuildWorkflow) buildCatalogRecords(aggregateDir string, treeNodes []map[string]any, resolvedItemPaths []ResolvedItemPath, preScannedSkills map[string]map[string]any) ([]build.CatalogRecord, error) {
	if preScannedSkills != nil {
		return BuildCatalogRecordsFromNodes(treeNodes, preScannedSkills, nil), nil
	}
	sourceBySkill := map[string]string{}
	for _, item := range resolvedItemPaths {
		sourceBySkill[filepath.Base(item.MaterializedDir)] = item.SourcePath
	}
	scanner, err := scanners.CreateScanner(w.itemType, aggregateDir, aggregateDir)
	if err != nil {
		return nil, err
	}
	scanned := map[string]map[string]any{}
	for _, item := range scanner.ToDictList(nil) {
		id := pyStr(item["id"])
		if sourcePath, ok := sourceBySkill[id]; ok {
			item["path"] = sourcePath
		}
		scanned[id] = item
	}
	return BuildCatalogRecordsFromNodes(treeNodes, scanned, nil), nil
}

// ──────────────────────────── 包级助手 ────────────────────────────

// fallbackTreeNodesFromScanned 预扫回退树（对齐 _fallback_tree_nodes_from_scanned）。
func fallbackTreeNodesFromScanned(scannedItems map[string]map[string]any) []map[string]any {
	descriptions := map[string]string{}
	for workerID, item := range scannedItems {
		descriptions[workerID] = pyOr(pyStr(item["description"]), pyOr(pyStr(item["name"]), workerID))
	}
	return BuildFallbackTreeNodesFromRecords(descriptions)
}

// buildTreeViaBuilder 递归树构建转发（对齐 public_module.build_tree 转发：
// index_builder.go 落地前的同包承载，Task9 收口后改直调）。
func buildTreeViaBuilder(skillsDir, outputPath string, config *ResolvedBuildConfig, resolvedItemPaths []ResolvedItemPath, preScannedSkills map[string]map[string]any, itemType string) (map[string]any, error) {
	var configDynamic *tree.DynamicTreeConfig
	if config.TreeRootCategories != nil || config.TreeBranchingFactor != 0 {
		configDynamic = tree.NewDynamicTreeConfig()
		configDynamic.BranchingFactor = config.TreeBranchingFactor
		configDynamic.MaxDepth = config.TreeMaxDepth
		if config.TreeRootCategories != nil {
			normalized, err := tree.NormalizeRootCategories(config.TreeRootCategories)
			if err != nil {
				return nil, err
			}
			configDynamic.RootCategories = normalized
		}
	}
	managerConfig := treeManagerConfig(config)
	opts := &tree.TreeBuilderOptions{
		Config:           configDynamic,
		ManagerConfig:    managerConfig,
		Model:            config.LLMModel,
		APIKey:           config.TreeLLMAPIKey,
		BaseURL:          config.TreeLLMBaseURL,
		LLMSeed:          config.LLMSeed,
		MaxWorkers:       config.TreeMaxWorkers,
		ItemType:         itemType,
		SkillEntries:     scannedToEntries(preScannedSkills),
		DisplaySkillsDir: inferDisplaySkillsDir(resolvedItemPaths),
	}
	builder, err := tree.NewTreeBuilder(skillsDir, outputPath, opts)
	if err != nil {
		return nil, err
	}
	return builder.Build(false, false), nil
}

// scannedToEntries 预扫条目转 entries。
func scannedToEntries(preScannedSkills map[string]map[string]any) []map[string]any {
	if preScannedSkills == nil {
		return nil
	}
	entries := make([]map[string]any, 0, len(preScannedSkills))
	for _, v := range preScannedSkills {
		entries = append(entries, v)
	}
	return entries
}

// inferDisplaySkillsDir 展示目录推断（对齐 _infer_display_skills_dir：本地
// 目录父级唯一才取）。
func inferDisplaySkillsDir(itemPaths []ResolvedItemPath) string {
	parents := map[string]bool{}
	for _, item := range itemPaths {
		if item.SourceType == "local_dir" {
			parents[filepath.Dir(item.MaterializedDir)] = true
		}
	}
	if len(parents) == 1 {
		for parent := range parents {
			return parent
		}
	}
	return ""
}

// treeManagerConfig 管理配置装配（对齐 _tree_manager_config）。
func treeManagerConfig(config *ResolvedBuildConfig) *tree.TreeManagerConfig {
	mcfg := tree.NewTreeManagerConfig()
	mcfg.BranchingFactor = config.TreeBranchingFactor
	mcfg.MaxDepth = config.TreeMaxDepth
	if config.TreeRootCategories != nil {
		if normalized, err := tree.NormalizeRootCategories(config.TreeRootCategories); err == nil {
			mcfg.RootCategories = normalized
		}
	}
	buildCfg := mcfg.Build
	buildCfg.MaxWorkers = config.TreeMaxWorkers
	buildCfg.Caching = config.TreeCaching
	buildCfg.NumRetries = config.TreeNumRetries
	buildCfg.Timeout = config.TreeTimeoutSeconds
	buildCfg.ClassifyBatchCap = config.TreeClassifyBatchCap
	buildCfg.ContextWindow = config.TreeContextWindow
	buildCfg.MaxOutputTokens = config.TreeMaxOutputTokens
	buildCfg.PostprocessEnabled = config.TreePostprocessEnabled
	buildCfg.PostprocessMaxPasses = config.TreePostprocessMaxPasses
	buildCfg.PostprocessMinSkills = config.TreePostprocessMinSkills
	buildCfg.EquivGroupingEnabled = config.TreeEquivGroupingEnabled
	buildCfg.EquivMaxGroupsPerParent = config.TreeEquivMaxGroupsPerParent
	buildCfg.EquivAllowSingletonGroups = config.TreeEquivAllowSingletonGroups
	buildCfg.EquivMinLexicalSimilarity = config.TreeEquivMinLexicalSimilarity
	buildCfg.DeterministicPrompts = config.TreeDeterministicPrompts
	buildCfg.DiscoverySeed = config.TreeDiscoverySeed
	buildCfg.PromptFingerprintVersion = config.TreePromptFingerprintVersion
	buildCfg.CacheObservability = config.TreeCacheObservability
	buildCfg.SkillProfilesEnabled = config.TreeSkillProfilesEnabled
	buildCfg.SkillProfileSelectRulesEnabled = config.TreeSkillProfileSelectRulesEnabled
	buildCfg.SkillProfileBatchSize = config.TreeSkillProfileBatchSize
	buildCfg.SkillProfileDescriptionLimit = config.TreeSkillProfileDescriptionLimit
	buildCfg.SkillProfileRuleLimit = config.TreeSkillProfileRuleLimit
	return mcfg
}

// oneShotOrRecursive 方法日志名（对齐 "one-shot" if skill else "recursive"）。
func oneShotOrRecursive(itemType string) string {
	if itemType == "skill" {
		return "one-shot"
	}
	return "recursive"
}

// oneShotMaxOutputTokens 输出上限（0=默认 32768）。
func oneShotMaxOutputTokens(v int) int {
	if v <= 0 {
		return 32768
	}
	return v
}

// preScannedSkillsMapOrNil 保持 nil 语义（Python is not None 判定）。
func preScannedSkillsMapOrNil(copied map[string]map[string]any, original map[string]map[string]any) map[string]map[string]any {
	if original == nil {
		return nil
	}
	return copied
}

// timerPhase 计时相位包装（StageTimer.RunPhase 无返回值形态的 error 适配）。
func timerPhase(name string, fn func() error) error {
	timer := shared.NewStageTimer(name)
	defer timer.Finish()
	return fn()
}

// copyTree 目录递归复制（Python shutil.copytree 等价）。
func copyTree(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode())
	})
}
