package tree

import (
	"sync"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared"
)

// context.go 对齐 context.py：引擎共享的解析配置、可变运行态与显式回调集合。

// ──────────────────────────── 结构体 ────────────────────────────

// TreeBuildSettings 建树引擎共享的解析后配置（对齐 TreeBuildSettings dataclass）。
type TreeBuildSettings struct {
	// ManagerConfig 管理器配置
	ManagerConfig *TreeManagerConfig
	// LLMSeed LLM 种子（nil=未设置）
	LLMSeed *int
	// PostprocessEnabled 后处理开关
	PostprocessEnabled bool
	// PostprocessMaxPasses 后处理最大轮数
	PostprocessMaxPasses int
	// PostprocessMinSkills 后处理最小技能数
	PostprocessMinSkills int
	// EquivGroupingEnabled 等价分组开关
	EquivGroupingEnabled bool
	// EquivMaxGroupsPerParent 每父节点最大等价组数
	EquivMaxGroupsPerParent int
	// EquivAllowSingletonGroups 允许单元素组
	EquivAllowSingletonGroups bool
	// EquivMinLexicalSimilarity 最小词法相似度
	EquivMinLexicalSimilarity float64
	// DeterministicPrompts 确定性提示词
	DeterministicPrompts bool
	// DiscoverySeed 发现种子
	DiscoverySeed int
	// PromptFingerprintVersion 提示词指纹版本
	PromptFingerprintVersion string
	// CacheObservability 缓存观测开关
	CacheObservability bool
	// SkillProfilesEnabled 技能画像开关
	SkillProfilesEnabled bool
	// SkillProfileSelectRulesEnabled 画像选择规则开关
	SkillProfileSelectRulesEnabled bool
	// SkillProfileBatchSize 画像批次大小
	SkillProfileBatchSize int
	// SkillProfileDescriptionLimit 画像描述截断
	SkillProfileDescriptionLimit int
	// SkillProfileRuleLimit 画像规则截断
	SkillProfileRuleLimit int
	// MaxConsecutiveFailures 最大连续失败数
	MaxConsecutiveFailures int
}

// NewTreeBuildSettings 从管理器配置解析（对齐 from_manager_config：逐字段
// max/min 钳制与默认值）。
func NewTreeBuildSettings(managerConfig *TreeManagerConfig, llmSeed *int) *TreeBuildSettings {
	buildConfig := managerConfig.Build
	return &TreeBuildSettings{
		ManagerConfig:                  managerConfig,
		LLMSeed:                        llmSeed,
		PostprocessEnabled:             buildConfig.PostprocessEnabled,
		PostprocessMaxPasses:           maxInt(0, buildConfig.PostprocessMaxPasses),
		PostprocessMinSkills:           maxInt(2, buildConfig.PostprocessMinSkills),
		EquivGroupingEnabled:           buildConfig.EquivGroupingEnabled,
		EquivMaxGroupsPerParent:        maxInt(2, buildConfig.EquivMaxGroupsPerParent),
		EquivAllowSingletonGroups:      buildConfig.EquivAllowSingletonGroups,
		EquivMinLexicalSimilarity:      clampFloat(buildConfig.EquivMinLexicalSimilarity, 0.0, 1.0),
		DeterministicPrompts:           buildConfig.DeterministicPrompts,
		DiscoverySeed:                  buildConfig.DiscoverySeed,
		PromptFingerprintVersion:       buildConfig.PromptFingerprintVersion,
		CacheObservability:             buildConfig.CacheObservability,
		SkillProfilesEnabled:           buildConfig.SkillProfilesEnabled,
		SkillProfileSelectRulesEnabled: buildConfig.SkillProfileSelectRulesEnabled,
		SkillProfileBatchSize:          maxInt(1, buildConfig.SkillProfileBatchSize),
		SkillProfileDescriptionLimit:   maxInt(40, buildConfig.SkillProfileDescriptionLimit),
		SkillProfileRuleLimit:          maxInt(40, buildConfig.SkillProfileRuleLimit),
		MaxConsecutiveFailures:         5,
	}
}

// TreeBuildState 并发建树 worker 共享的可变运行态（对齐 TreeBuildState dataclass）。
// Python threading.local → Go goroutine 局部态用 truncatedLocal sync.Map
// （键=goroutine id，偏差 D-L2 伴生件）；threading.Semaphore → 带容量 channel。
type TreeBuildState struct {
	// Client LLM 客户端（chatClient 接口）
	Client chatClient
	// MaxWorkers 最大并发
	MaxWorkers int
	// LLMCalls LLM 调用计数
	LLMCalls int
	// RetryCalls 重试计数
	RetryCalls int
	// CacheHits 缓存命中数
	CacheHits int
	// CacheMisses 缓存未命中数
	CacheMisses int
	// CacheUnknown 缓存未知数
	CacheUnknown int
	// PromptFingerprints 提示词指纹集合
	PromptFingerprints map[string]bool
	// LeafSkills 叶技能计数
	LeafSkills int
	// Progress 进度条（rich 降级桩）
	Progress *shared.RichProgress
	// ProgressTask 进度任务 ID
	ProgressTask any
	// BatchSizeCache 批量估算缓存（nil=未计算）
	BatchSizeCache *int
	// MaxOutputTokensCache 输出上限缓存（nil=未计算）
	MaxOutputTokensCache *int
	// ConsecutiveFailures 连续失败数
	ConsecutiveFailures int

	// CounterLock 计数锁（对齐 counter_lock）
	CounterLock sync.Mutex
	// truncatedLocal 各 worker 截断标记（对齐 thread_local.truncated）
	truncatedLocal sync.Map
	// llmSemaphore 并发信号量（对齐 llm_semaphore）
	llmSemaphore chan struct{}
}

// NewTreeBuildState 构造（对齐 __post_init__：信号量容量=max_workers）。
func NewTreeBuildState(client chatClient, maxWorkers int) *TreeBuildState {
	return &TreeBuildState{
		Client:             client,
		MaxWorkers:         maxWorkers,
		PromptFingerprints: map[string]bool{},
		llmSemaphore:       make(chan struct{}, maxWorkers),
	}
}

// SetTruncated 设置当前 worker 截断标记（对齐 state.thread_local.truncated = x）。
func (s *TreeBuildState) SetTruncated(v bool) { s.truncatedLocal.Store(goroutineID(), v) }

// GetTruncated 读取当前 worker 截断标记（缺失视为 False）。
func (s *TreeBuildState) GetTruncated() bool {
	v, ok := s.truncatedLocal.Load(goroutineID())
	if !ok {
		return false
	}
	b, _ := v.(bool)
	return b
}

// acquireSemaphore 占用 LLM 并发额度（对齐 with state.llm_semaphore）。
func (s *TreeBuildState) acquireSemaphore() { s.llmSemaphore <- struct{}{} }

// releaseSemaphore 释放 LLM 并发额度。
func (s *TreeBuildState) releaseSemaphore() { <-s.llmSemaphore }

// TreeBuilderOperations 引擎需要的 builder 自有行为回调（对齐 frozen dataclass
// 七回调）。
type TreeBuilderOperations struct {
	// AssignSkillsToLeaf 技能挂叶
	AssignSkillsToLeaf func(node *TreeNode, skills []map[string]any)
	// InsertSkillIntoSubtree 技能插入子树
	InsertSkillIntoSubtree func(node *TreeNode, skill map[string]any)
	// PruneEmptyChildren 剪空子节点（返回剔除数）
	PruneEmptyChildren func(node *TreeNode) int
	// RepairSmallLeafChildren 修小叶组（返回修复数）
	RepairSmallLeafChildren func(node *TreeNode) int
	// DiscoverEquivalenceGroups 发现等价组（parent 为作用域节点，Python
	// Callable[..., dict] 变参形态的显式化，偏差 D-L1 伴生）
	DiscoverEquivalenceGroups func(parent *TreeNode, nodes []*TreeNode, kwargs map[string]any) map[string]any
	// NormalizeEquivalenceGroups 归一化等价组
	NormalizeEquivalenceGroups func(nodes []*TreeNode, ctx map[string]any) []map[string]any
	// BuildEquivalenceGroupID 组 ID 构造（Python Callable[..., str] 关键字
	// 调用形态的显式化，偏差 D-L1 伴生）
	BuildEquivalenceGroupID func(groupID, groupName, fallback string) string
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// maxInt 钳制助手。
func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// clampFloat 区间钳制（对齐 max(0.0, min(1.0, x))）。
func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
