package tree

import (
	"fmt"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/build/scanners"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared"
)

// builder.go 对齐 builder.py：统一建树器（自动选路 + 节点拆分 + 树可视化）。
//
// TreeBuilder 由四个 mixin 组成（Python 多继承 → Go 方法收口在
// runtime.go/expansion_repair.go/equivalence.go/adapters.go，偏差 D-L1）：
// TreeBuilderRuntime / TreeBuilderExpansionRepair / TreeBuilderEquivalence /
// TreeBuilderAdapters。

// ──────────────────────────── 常量 ────────────────────────────

// Token 预算常量（对齐类属性，auto batch size 计算用）
const (
	// PromptOverheadTokens 提示词模板 + 指令开销
	PromptOverheadTokens = 3000
	// OutputReserveTokens JSON 响应预留
	OutputReserveTokens = 4000
	// AvgTokensPerSkill 单技能条目平均 token
	AvgTokensPerSkill = 75
	// DefaultContextWindow 回退上下文窗口
	DefaultContextWindow = 128000
	// DefaultMaxOutputTokens 回退最大输出 token
	DefaultMaxOutputTokens = 32768
)

// ──────────────────────────── 结构体 ────────────────────────────

// TreeBuilderOptions 构造选项（对齐 __init__ 关键字参数 / TreeBuildOptions）。
type TreeBuilderOptions struct {
	// Config 动态树配置（nil=经 ManagerConfig 派生）
	Config *DynamicTreeConfig
	// ManagerConfig 管理配置（nil=默认）
	ManagerConfig *TreeManagerConfig
	// Client LLM 客户端（nil=按 api_key/base_url 构造 OpenAI 兼容客户端）
	Client chatClient
	// Model 模型名
	Model string
	// APIKey 鉴权密钥
	APIKey string
	// BaseURL 端点基址
	BaseURL string
	// LLMSeed LLM 种子
	LLMSeed *int
	// MaxWorkers 最大并发（0=build_config.max_workers）
	MaxWorkers int
	// DisplaySkillsDir 展示目录（缺省同 skillsDir）
	DisplaySkillsDir string
	// ItemType 条目类型（默认 skill）
	ItemType string
	// SkillEntries 技能条目覆盖
	SkillEntries []map[string]any
	// Verbose 冗长输出
	Verbose bool
	// HideTree 隐藏树打印（show_tree=False）
	HideTree bool
}

// TreeBuilder 统一建树器（对齐 TreeBuilder 类）。
type TreeBuilder struct {
	// scanner 条目扫描器（对齐 self.scanner）
	scanner scanners.Scanner
	// skillEntriesOverride 技能条目覆盖（对齐 _skill_entries_override）
	skillEntriesOverride []map[string]any
	// outputPath 树产物输出路径（对齐 self.output_path）
	outputPath string
	// config 动态树配置（对齐 self.config）
	config *DynamicTreeConfig
	// model 模型名
	model string
	// apiKey 鉴权密钥
	apiKey string
	// baseURL 端点基址
	baseURL string
	// maxWorkers 最大并发
	maxWorkers int
	// settings 解析后配置（对齐 self.settings）
	settings *TreeBuildSettings
	// state 可变运行态（对齐 self.state）
	state *TreeBuildState
	// llmRuntime LLM 运行时（对齐 self.llm_runtime）
	llmRuntime *TreeLLMRuntime
	// presetWriter 预设写出器（对齐 self.preset_writer）
	presetWriter *TreePresetWriter
	// expansionEngine 展开引擎（对齐 self.expansion_engine）
	expansionEngine *TreeExpansionEngine
	// repairEngine 修复引擎（对齐 self.repair_engine）
	repairEngine *TreeRepairEngine
	// groupingEngine 分组引擎（对齐 self.grouping_engine）
	groupingEngine *TreeGroupingEngine
	// operations 引擎回调集（对齐 self.operations）
	operations TreeBuilderOperations
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewTreeBuilder 构造（对齐 __init__：skills_dir 必填、model/api_key 校验、
// OpenAI 客户端构造、引擎与回调装配）。
func NewTreeBuilder(skillsDir string, outputDir string, opts *TreeBuilderOptions) (*TreeBuilder, error) {
	if opts == nil {
		opts = &TreeBuilderOptions{}
	}
	mcfg := opts.ManagerConfig
	if mcfg == nil {
		mcfg = NewTreeManagerConfig()
	}
	if skillsDir == "" {
		return nil, fmt.Errorf("TreeBuilder requires a non-empty skills_dir")
	}
	itemType := opts.ItemType
	if itemType == "" {
		itemType = "skill"
	}
	scanner, err := scanners.CreateScanner(itemType, skillsDir, opts.DisplaySkillsDir)
	if err != nil {
		return nil, err
	}
	var skillEntriesOverride []map[string]any
	if opts.SkillEntries != nil {
		skillEntriesOverride = make([]map[string]any, 0, len(opts.SkillEntries))
		for _, item := range opts.SkillEntries {
			entry := map[string]any{}
			for k, v := range item {
				entry[k] = v
			}
			skillEntriesOverride = append(skillEntriesOverride, entry)
		}
	}
	outputPath := outputDir
	if outputPath == "" {
		outputPath = DefaultTreeOutputPath
	}
	config := opts.Config
	if config == nil {
		config = NewDynamicTreeConfig()
		config.BranchingFactor = mcfg.BranchingFactor
		config.MaxDepth = mcfg.MaxDepth
		if mcfg.RootCategories != nil {
			config.RootCategories = mcfg.RootCategories
		}
	}
	b := &TreeBuilder{
		scanner:              scanner,
		skillEntriesOverride: skillEntriesOverride,
		outputPath:           outputPath,
		config:               config,
		model:                pyStrStrip(opts.Model),
		apiKey:               pyStrStrip(opts.APIKey),
		baseURL:              pyStrStrip(opts.BaseURL),
	}
	if b.model == "" {
		return nil, fmt.Errorf("TreeBuilder requires a non-empty llm model")
	}
	if opts.Client == nil && b.apiKey == "" {
		return nil, fmt.Errorf("TreeBuilder requires a non-empty llm api key")
	}
	b.maxWorkers = opts.MaxWorkers
	if b.maxWorkers <= 0 {
		b.maxWorkers = mcfg.Build.MaxWorkers
	}
	if b.maxWorkers <= 0 {
		b.maxWorkers = 1
	}
	b.settings = NewTreeBuildSettings(mcfg, opts.LLMSeed)
	resolvedClient := opts.Client
	if resolvedClient == nil {
		resolvedClient = NewOpenAIClient(b.apiKey, b.baseURL)
	}
	b.state = NewTreeBuildState(resolvedClient, b.maxWorkers)
	b.llmRuntime = NewTreeLLMRuntime(b)
	b.presetWriter = NewTreePresetWriter(b)
	b.expansionEngine = NewTreeExpansionEngine(b)
	b.repairEngine = NewTreeRepairEngine(b)
	b.groupingEngine = NewTreeGroupingEngine(b)
	b.operations = TreeBuilderOperations{
		AssignSkillsToLeaf:         b.assignSkillsToLeaf,
		InsertSkillIntoSubtree:     b.insertSkillIntoSubtree,
		PruneEmptyChildren:         b.pruneEmptyChildren,
		RepairSmallLeafChildren:    b.repairSmallLeafChildren,
		DiscoverEquivalenceGroups:  b.DiscoverEquivalenceGroups,
		NormalizeEquivalenceGroups: b.NormalizeEquivalenceGroups,
		BuildEquivalenceGroupID:    b.BuildEquivalenceGroupID,
	}
	return b, nil
}

// Build 构建入口（对齐 build：三步 + 画像增补 + 空库存红字早退 + 摘要）。
func (b *TreeBuilder) Build(verbose bool, showTree bool) map[string]any {
	console.Print(shared.Fit("[bold cyan]Building Capability Tree[/bold cyan]"))
	skillEntries := b.loadSkillEntries()
	if len(skillEntries) == 0 {
		console.Print("[red]No skills found.[/red]")
		return map[string]any{}
	}

	skillEntries = b.enrichSkillProfiles(skillEntries, verbose)
	treeRoot := b.buildTree(skillEntries, verbose)
	treeDict := b.treeToDict(treeRoot)
	presetDict := b.buildTreePreset(treeDict, showTree)
	b.printCacheStats()
	b.printBuildSummary()
	return presetDict
}

// BuildTree 包级入口（对齐 build_tree 包级函数：组装 builder 后 build）。
func BuildTree(skillsDir, outputPath string, opts *TreeBuilderOptions) map[string]any {
	builder, err := NewTreeBuilder(skillsDir, outputPath, opts)
	if err != nil {
		panic(err)
	}
	verbose := false
	showTree := true
	if opts != nil {
		verbose = opts.Verbose
		showTree = !opts.HideTree
	}
	return builder.Build(verbose, showTree)
}
