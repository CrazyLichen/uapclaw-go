package workflows

// artifacts.go 对齐 artifacts.py：构建配置解析、目录记录物化、回退树构建
// 与检索文本合成。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build/tree"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build/workflows/treetext"
)

// ──────────────────────────── 枚举 ────────────────────────────

// BuildMethod 构建方法位标（对齐 BuildMethod IntFlag）。
type BuildMethod int

// BuildMethodTree 树构建（对齐 BuildMethod.TREE=4；当前唯一支持值）。
const BuildMethodTree BuildMethod = 4

// ──────────────────────────── 结构体 ────────────────────────────

// BuildConfig 构建配置（对齐 BuildConfig frozen dataclass；字段全量默认逐项）。
type BuildConfig struct {
	// Method 构建方法
	Method BuildMethod
	// LLMClient LLM 客户端（nil=经 api_key/base_url 构造）
	LLMClient tree.ChatClient
	// LLMModel 模型名
	LLMModel string
	// LLMAPIKey 鉴权密钥
	LLMAPIKey string
	// LLMBaseURL 端点基址
	LLMBaseURL string
	// LLMSeed LLM 种子
	LLMSeed *int
	// TreeBranchingFactor 分支因子
	TreeBranchingFactor int
	// TreeMaxDepth 最大深度
	TreeMaxDepth int
	// TreeRootCategories 根类目输入（str/path/list/dict）
	TreeRootCategories any
	// TreeMaxWorkers 最大并发
	TreeMaxWorkers int
	// TreeCaching 缓存开关
	TreeCaching bool
	// TreeNumRetries 重试次数
	TreeNumRetries int
	// TreeTimeoutSeconds 超时秒
	TreeTimeoutSeconds float64
	// TreeClassifyBatchCap 分类批上限
	TreeClassifyBatchCap int
	// TreeContextWindow 上下文窗口
	TreeContextWindow int
	// TreeMaxOutputTokens 最大输出
	TreeMaxOutputTokens int
	// TreePostprocessEnabled 后处理开关
	TreePostprocessEnabled bool
	// TreePostprocessMaxPasses 后处理遍数
	TreePostprocessMaxPasses int
	// TreePostprocessMinSkills 后处理最小技能
	TreePostprocessMinSkills int
	// TreeEquivGroupingEnabled 等价分组开关
	TreeEquivGroupingEnabled bool
	// TreeEquivMaxGroupsPerParent 组数上限
	TreeEquivMaxGroupsPerParent int
	// TreeEquivAllowSingletonGroups 单例允许
	TreeEquivAllowSingletonGroups bool
	// TreeEquivMinLexicalSimilarity 词法相似度阈值
	TreeEquivMinLexicalSimilarity float64
	// TreeDeterministicPrompts 确定性提示词
	TreeDeterministicPrompts bool
	// TreeDiscoverySeed 发现种子
	TreeDiscoverySeed int
	// TreePromptFingerprintVersion 指纹版本
	TreePromptFingerprintVersion string
	// TreeCacheObservability 缓存观测
	TreeCacheObservability bool
	// TreeSkillProfilesEnabled 画像开关
	TreeSkillProfilesEnabled bool
	// TreeSkillProfileSelectRulesEnabled 画像规则开关
	TreeSkillProfileSelectRulesEnabled bool
	// TreeSkillProfileBatchSize 画像批大小
	TreeSkillProfileBatchSize int
	// TreeSkillProfileDescriptionLimit 描述上限
	TreeSkillProfileDescriptionLimit int
	// TreeSkillProfileRuleLimit 规则上限
	TreeSkillProfileRuleLimit int
	// IncrementalMaxChangeRatio 增量变更比上限
	IncrementalMaxChangeRatio float64
	// IncrementalMinAddConfidence 增量新增置信下限
	IncrementalMinAddConfidence float64
	// IncrementalMinAddConfidenceMargin 置信裕量
	IncrementalMinAddConfidenceMargin float64
	// IncrementalBranchImbalanceRatio 分支失衡比
	IncrementalBranchImbalanceRatio float64
	// GenerateTreeHTML HTML 产物开关
	GenerateTreeHTML bool
	// AllowFallbackTree 回退树允许
	AllowFallbackTree bool
}

// NewBuildConfig 默认值构造（对齐 dataclass 默认逐项）。
func NewBuildConfig() *BuildConfig {
	return &BuildConfig{
		Method:                             BuildMethodTree,
		TreeBranchingFactor:                128,
		TreeMaxDepth:                       6,
		TreeMaxWorkers:                     2,
		TreeNumRetries:                     2,
		TreeTimeoutSeconds:                 420.0,
		TreeClassifyBatchCap:               32,
		TreePostprocessEnabled:             true,
		TreePostprocessMaxPasses:           1,
		TreePostprocessMinSkills:           6,
		TreeEquivMaxGroupsPerParent:        6,
		TreeEquivAllowSingletonGroups:      true,
		TreeDeterministicPrompts:           true,
		TreeDiscoverySeed:                  42,
		TreePromptFingerprintVersion:       "v1",
		TreeCacheObservability:             true,
		TreeSkillProfileSelectRulesEnabled: true,
		TreeSkillProfileBatchSize:          48,
		TreeSkillProfileDescriptionLimit:   140,
		TreeSkillProfileRuleLimit:          120,
		IncrementalMaxChangeRatio:          0.25,
		IncrementalMinAddConfidence:        0.18,
		IncrementalMinAddConfidenceMargin:  0.04,
		IncrementalBranchImbalanceRatio:    3.0,
		AllowFallbackTree:                  true,
	}
}

// ResolvedBuildConfig 解析后配置（对齐 ResolvedBuildConfig frozen dataclass；
// 根类目经 resolve_tree_root_categories 归一）。
type ResolvedBuildConfig struct {
	// Method 构建方法
	Method BuildMethod
	// LLMClient LLM 客户端（nil=经密钥构造）
	LLMClient any
	// LLMModel 模型名
	LLMModel string
	// LLMSeed LLM 种子
	LLMSeed *int
	// TreeLLMAPIKey 树构建密钥
	TreeLLMAPIKey string
	// TreeLLMBaseURL 树构建端点
	TreeLLMBaseURL string
	// TreeBranchingFactor 分支因子
	TreeBranchingFactor int
	// TreeMaxDepth 最大深度
	TreeMaxDepth int
	// TreeRootCategories 根类目归一输入
	TreeRootCategories []any
	// TreeMaxWorkers 最大并发
	TreeMaxWorkers int
	// TreeCaching 缓存开关
	TreeCaching bool
	// TreeNumRetries 重试次数
	TreeNumRetries int
	// TreeTimeoutSeconds 超时秒
	TreeTimeoutSeconds float64
	// TreeClassifyBatchCap 分类批上限
	TreeClassifyBatchCap int
	// TreeContextWindow 上下文窗口
	TreeContextWindow int
	// TreeMaxOutputTokens 最大输出
	TreeMaxOutputTokens int
	// TreePostprocessEnabled 后处理开关
	TreePostprocessEnabled bool
	// TreePostprocessMaxPasses 后处理遍数
	TreePostprocessMaxPasses int
	// TreePostprocessMinSkills 后处理最小技能
	TreePostprocessMinSkills int
	// TreeEquivGroupingEnabled 等价分组开关
	TreeEquivGroupingEnabled bool
	// TreeEquivMaxGroupsPerParent 组数上限
	TreeEquivMaxGroupsPerParent int
	// TreeEquivAllowSingletonGroups 单例允许
	TreeEquivAllowSingletonGroups bool
	// TreeEquivMinLexicalSimilarity 词法相似度阈值
	TreeEquivMinLexicalSimilarity float64
	// TreeDeterministicPrompts 确定性提示词
	TreeDeterministicPrompts bool
	// TreeDiscoverySeed 发现种子
	TreeDiscoverySeed int
	// TreePromptFingerprintVersion 指纹版本
	TreePromptFingerprintVersion string
	// TreeCacheObservability 缓存观测
	TreeCacheObservability bool
	// TreeSkillProfilesEnabled 画像开关
	TreeSkillProfilesEnabled bool
	// TreeSkillProfileSelectRulesEnabled 画像规则开关
	TreeSkillProfileSelectRulesEnabled bool
	// TreeSkillProfileBatchSize 画像批大小
	TreeSkillProfileBatchSize int
	// TreeSkillProfileDescriptionLimit 描述上限
	TreeSkillProfileDescriptionLimit int
	// TreeSkillProfileRuleLimit 规则上限
	TreeSkillProfileRuleLimit int
	// IncrementalMaxChangeRatio 增量变更比上限
	IncrementalMaxChangeRatio float64
	// IncrementalMinAddConfidence 增量新增置信下限
	IncrementalMinAddConfidence float64
	// IncrementalMinAddConfidenceMargin 置信裕量
	IncrementalMinAddConfidenceMargin float64
	// IncrementalBranchImbalanceRatio 分支失衡比
	IncrementalBranchImbalanceRatio float64
	// GenerateTreeHTML HTML 产物开关
	GenerateTreeHTML bool
	// AllowFallbackTree 回退树允许
	AllowFallbackTree bool
}

// ──────────────────────────── 导出函数 ────────────────────────────

// ResolveBuildConfig 配置解析（对齐 resolve_build_config：双源互斥 + 逐项
// 钳制；BuildConfig/IndexBuildRuntimeConfig 已合并别名）。
func ResolveBuildConfig(config, runtimeConfig *BuildConfig) (*ResolvedBuildConfig, error) {
	if config != nil && runtimeConfig != nil {
		return nil, fmt.Errorf("Specify either config or runtime_config, not both")
	}
	cfg := config
	if cfg == nil {
		cfg = runtimeConfig
	}
	if cfg == nil {
		cfg = NewBuildConfig()
	}
	method, err := resolveBuildMethod(cfg.Method)
	if err != nil {
		return nil, err
	}
	rootCategories, err := tree.ResolveTreeRootCategories(cfg.TreeRootCategories)
	if err != nil {
		return nil, err
	}
	clampInt := func(v, def, floor int) int {
		if v == 0 {
			v = def
		}
		if v < floor {
			v = floor
		}
		return v
	}
	clampMax := func(v, floor int) int {
		if v < floor {
			v = floor
		}
		return v
	}
	profileBatch := clampInt(cfg.TreeSkillProfileBatchSize, 1, 1)
	profileDesc := clampMax(cfg.TreeSkillProfileDescriptionLimit, 40)
	profileRule := clampMax(cfg.TreeSkillProfileRuleLimit, 40)
	equivGroups := clampInt(cfg.TreeEquivMaxGroupsPerParent, 2, 2)
	postMinSkills := clampMax(cfg.TreePostprocessMinSkills, 2)
	branching := clampInt(cfg.TreeBranchingFactor, 8, 1)
	maxWorkers := clampInt(cfg.TreeMaxWorkers, 1, 1)
	batchCap := clampInt(cfg.TreeClassifyBatchCap, 1, 1)
	postPasses := clampMax(cfg.TreePostprocessMaxPasses, 0)
	fingerprintVersion := cfg.TreePromptFingerprintVersion
	if fingerprintVersion == "" {
		fingerprintVersion = "v1"
	}
	similarity := cfg.TreeEquivMinLexicalSimilarity
	if similarity < 0 {
		similarity = 0
	}
	if similarity > 1 {
		similarity = 1
	}
	imbalance := cfg.IncrementalBranchImbalanceRatio
	if imbalance < 1 {
		imbalance = 1
	}
	addConfidence := cfg.IncrementalMinAddConfidence
	if addConfidence < 0 {
		addConfidence = 0
	}
	if addConfidence > 1 {
		addConfidence = 1
	}
	margin := cfg.IncrementalMinAddConfidenceMargin
	if margin < 0 {
		margin = 0
	}
	if margin > 1 {
		margin = 1
	}
	return &ResolvedBuildConfig{
		Method:                             method,
		LLMClient:                          cfg.LLMClient,
		LLMModel:                           strings.TrimSpace(cfg.LLMModel),
		LLMSeed:                            cfg.LLMSeed,
		TreeLLMAPIKey:                      strings.TrimSpace(cfg.LLMAPIKey),
		TreeLLMBaseURL:                     strings.TrimSpace(cfg.LLMBaseURL),
		TreeBranchingFactor:                branching,
		TreeMaxDepth:                       clampInt(cfg.TreeMaxDepth, 6, 1),
		TreeRootCategories:                 rootCategories,
		TreeMaxWorkers:                     maxWorkers,
		TreeCaching:                        cfg.TreeCaching,
		TreeNumRetries:                     clampMax(cfg.TreeNumRetries, 0),
		TreeTimeoutSeconds:                 cfg.TreeTimeoutSeconds,
		TreeClassifyBatchCap:               batchCap,
		TreeContextWindow:                  clampMax(cfg.TreeContextWindow, 0),
		TreeMaxOutputTokens:                clampMax(cfg.TreeMaxOutputTokens, 0),
		TreePostprocessEnabled:             cfg.TreePostprocessEnabled,
		TreePostprocessMaxPasses:           postPasses,
		TreePostprocessMinSkills:           postMinSkills,
		TreeEquivGroupingEnabled:           cfg.TreeEquivGroupingEnabled,
		TreeEquivMaxGroupsPerParent:        equivGroups,
		TreeEquivAllowSingletonGroups:      cfg.TreeEquivAllowSingletonGroups,
		TreeEquivMinLexicalSimilarity:      similarity,
		TreeDeterministicPrompts:           cfg.TreeDeterministicPrompts,
		TreeDiscoverySeed:                  cfg.TreeDiscoverySeed,
		TreePromptFingerprintVersion:       fingerprintVersion,
		TreeCacheObservability:             cfg.TreeCacheObservability,
		TreeSkillProfilesEnabled:           cfg.TreeSkillProfilesEnabled,
		TreeSkillProfileSelectRulesEnabled: cfg.TreeSkillProfileSelectRulesEnabled,
		TreeSkillProfileBatchSize:          profileBatch,
		TreeSkillProfileDescriptionLimit:   profileDesc,
		TreeSkillProfileRuleLimit:          profileRule,
		IncrementalMaxChangeRatio:          maxF64(cfg.IncrementalMaxChangeRatio, 0),
		IncrementalMinAddConfidence:        addConfidence,
		IncrementalMinAddConfidenceMargin:  margin,
		IncrementalBranchImbalanceRatio:    imbalance,
		GenerateTreeHTML:                   cfg.GenerateTreeHTML,
		AllowFallbackTree:                  cfg.AllowFallbackTree,
	}, nil
}

// BuildCatalogRecordsFromNodes 目录记录物化（对齐 build_catalog_records_from_nodes：
// worker_id 过滤/描述双源优先级/检索文本/元数据四键）。
func BuildCatalogRecordsFromNodes(nodes []map[string]any, scannedSkills map[string]map[string]any, restrictWorkerIDs map[string]bool) []build.CatalogRecord {
	records := []build.CatalogRecord{}
	for _, rawNode := range nodes {
		workerID := strings.TrimSpace(pyStr(rawNode["worker_id"]))
		if workerID == "" {
			continue
		}
		if restrictWorkerIDs != nil && !restrictWorkerIDs[workerID] {
			continue
		}
		scanned := scannedSkills[workerID]
		if scanned == nil {
			scanned = map[string]any{}
		}
		cid := pyStr(rawNode["cid"])
		name := pyStr(pyFirstNonNil(scanned["name"], workerID))
		hasTreeProfile := strings.TrimSpace(pyStr(rawNode["source_description"])) != "" ||
			strings.TrimSpace(pyStr(rawNode["select_when"])) != "" ||
			strings.TrimSpace(pyStr(rawNode["dont_select_when"])) != ""
		var description string
		if hasTreeProfile {
			description = strings.TrimSpace(pyStr(pyFirstNonNil(rawNode["description"], scanned["description"])))
		} else {
			description = strings.TrimSpace(pyStr(pyFirstNonNil(scanned["description"], rawNode["description"])))
		}
		content := strings.TrimSpace(pyStr(scanned["content"]))
		sourceDescription := strings.TrimSpace(pyStr(pyFirstNonNil(rawNode["source_description"], scanned["description"])))
		selectWhen := strings.TrimSpace(pyStr(rawNode["select_when"]))
		dontSelectWhen := strings.TrimSpace(pyStr(rawNode["dont_select_when"]))
		skillPath := pyStr(scanned["path"])
		cidParts := strings.Split(cid, ".")
		branchPath := cidParts[:len(cidParts)-1]
		category := strings.Join(branchPath, ".")
		records = append(records, build.CatalogRecord{
			WorkerID:      workerID,
			CID:           cid,
			Name:          name,
			Description:   description,
			SkillPath:     skillPath,
			BranchPath:    branchPath,
			Category:      category,
			RetrievalText: BuildRetrievalText(workerID, name, description, content, cid),
			Metadata: map[string]any{
				"content":            content,
				"source_description": sourceDescription,
				"select_when":        selectWhen,
				"dont_select_when":   dontSelectWhen,
			},
		})
	}
	sort.SliceStable(records, func(i, j int) bool { return records[i].CID < records[j].CID })
	return records
}

// WriteCatalog 目录落盘（对齐 write_catalog：JSONL 逐行 + 尾换行条件）。
func WriteCatalog(records []build.CatalogRecord, path string) error {
	lines := []string{}
	for _, record := range records {
		entry := map[string]any{
			"worker_id":      record.WorkerID,
			"cid":            record.CID,
			"name":           record.Name,
			"description":    record.Description,
			"skill_path":     record.SkillPath,
			"branch_path":    record.BranchPath,
			"category":       record.Category,
			"retrieval_text": record.RetrievalText,
			"metadata":       record.Metadata,
		}
		line, err := json.Marshal(entry)
		if err != nil {
			return err
		}
		lines = append(lines, string(line))
	}
	content := strings.Join(lines, "\n")
	if len(lines) > 0 {
		content += "\n"
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

// BuildFallbackTreeNodesFromRecords 回退树叶构建（对齐
// build_fallback_tree_nodes_from_records：稳定 cid，id 内点号不作层级）。
func BuildFallbackTreeNodesFromRecords(descriptionsByWorkerID map[string]string) []map[string]any {
	nodes := []map[string]any{{
		"cid":         "Skills",
		"type":        "branch",
		"description": "Fallback skill index built without LLM tree generation.",
	}}
	usedCIDs := map[string]bool{"Skills": true}
	ids := make([]string, 0, len(descriptionsByWorkerID))
	for id := range descriptionsByWorkerID {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, workerID := range ids {
		segment := treetext.SlugTerm(workerID, "skill")
		cid := treetext.UniqueChildCID("Skills", segment, usedCIDs)
		usedCIDs[cid] = true
		description := pyOr(descriptionsByWorkerID[workerID], workerID)
		nodes = append(nodes, map[string]any{
			"cid":         cid,
			"type":        "leaf",
			"description": description,
			"worker_id":   workerID,
		})
	}
	return nodes
}

// BuildFallbackTreeNodes 聚合目录回退树（对齐 build_fallback_tree_nodes：
// 子目录名即描述）。
func BuildFallbackTreeNodes(aggregateDir string) ([]map[string]any, error) {
	entries, err := os.ReadDir(aggregateDir)
	if err != nil {
		return nil, err
	}
	descriptions := map[string]string{}
	for _, entry := range entries {
		// Python path.is_dir() 跟随符号链接（聚合目录物化为符号链接）
		info, statErr := os.Stat(filepath.Join(aggregateDir, entry.Name()))
		if statErr == nil && info.IsDir() {
			descriptions[entry.Name()] = entry.Name()
		}
	}
	return BuildFallbackTreeNodesFromRecords(descriptions), nil
}

// BuildRetrievalText 检索文本（对齐 build_retrieval_text：五段紧凑化拼接）。
func BuildRetrievalText(workerID, name, description, content, cid string) string {
	parts := []string{
		CompactText(name, 200),
		CompactText(description, 400),
		CompactText(content, 1200),
		CompactText(workerID, 120),
		CompactText(cid, 200),
	}
	var kept []string
	for _, p := range parts {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, "\n")
}

// CompactText 紧凑化（对齐 compact_text：空白归一 + limit-1 截断 rstrip+"..."）。
func CompactText(text string, limit int) string {
	normalized := strings.Join(strings.Fields(text), " ")
	if len([]rune(normalized)) <= limit {
		return normalized
	}
	cut := limit - 1
	if cut < 0 {
		cut = 0
	}
	return pyRStrip(string([]rune(normalized)[:cut])) + "..."
}

// CanBuildTreeWithLLM LLM 构建可用判定（对齐 can_build_tree_with_llm：
// Resolved 双键或 BuildConfig 双键）。
func CanBuildTreeWithLLM(runtimeConfig any) bool {
	switch cfg := runtimeConfig.(type) {
	case *ResolvedBuildConfig:
		return strings.TrimSpace(cfg.LLMModel) != "" &&
			(cfg.LLMClient != nil || strings.TrimSpace(cfg.TreeLLMAPIKey) != "")
	case *BuildConfig:
		if cfg == nil {
			cfg = NewBuildConfig()
		}
		return strings.TrimSpace(cfg.LLMModel) != "" &&
			(cfg.LLMClient != nil || strings.TrimSpace(cfg.LLMAPIKey) != "")
	default:
		return CanBuildTreeWithLLM(NewBuildConfig())
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// resolveBuildMethod 方法校验（对齐 _resolve_build_method：仅 TREE 支持）。
func resolveBuildMethod(method BuildMethod) (BuildMethod, error) {
	message := fmt.Sprintf("Unsupported build method: %v. Only BuildMethod.TREE is currently supported.", method)
	if method != BuildMethodTree {
		return 0, fmt.Errorf("%s", message)
	}
	return method, nil
}

// maxF64 双值取大。
func maxF64(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

// pyFirstNonNil 首个非 nil（artifacts 包内）。
func pyFirstNonNil(values ...any) any {
	for _, v := range values {
		if v != nil {
			return v
		}
	}
	return nil
}
