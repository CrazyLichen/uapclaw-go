package runtime

// types.go 对齐 types.py：渐进式检索契约类型（ProgressiveRetrieverConfig/
// SearchCursor/CurrentSubtree 等）。
//
// 范围拍板（批二方案 B）：ExposedFragment/SelectableResolution/DisclosureConfig
// 等 render/disclosure 件挂 ⤴️16.5 回填——此处以占位类型承载契约面，
// DefaultCurrentSubtreeProvider.GetCurrentSubtree 走降级占位；16.5 落地后
// 替换为实现。其余类型全量对齐。

import (
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
	commonmodels "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/common"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/retrieval/search/runtime/render"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ExposedFragment 暴露片段（批三回填：原占位类型 → render 包真实现别名，
// 规则 8 占位删除）。
type ExposedFragment = render.ExposedFragment

// SelectableResolution 可选解析（批三回填：render 包真实现别名）。
type SelectableResolution = render.SelectableResolution

// ProgressiveRetrieverConfig 渐进检索配置（对齐 ProgressiveRetrieverConfig
// frozen dataclass；字段全量）。
type ProgressiveRetrieverConfig struct {
	// TopK 每层候选数
	TopK int
	// MaxTokens 单层生成 token 上限
	MaxTokens int
	// TrieConstrainedDecodingEnabled 约束解码开关
	TrieConstrainedDecodingEnabled bool
	// MaxBranchChoices 分支选择上限
	MaxBranchChoices int
	// MaxParallelBranches 并行分支上限
	MaxParallelBranches int
	// EnableParallelBranches 并行分支开关
	EnableParallelBranches bool
	// BranchChoiceSlack 分支选择余量
	BranchChoiceSlack int
	// BranchCandidateSlack 候选余量
	BranchCandidateSlack int
	// RoundRobinBranchReduce 轮转归并开关
	RoundRobinBranchReduce bool
	// RequestTimeoutSeconds 请求超时秒（nil=无）
	RequestTimeoutSeconds *float64
	// CompactBoundaryCodesEnabled 紧凑边界码开关
	CompactBoundaryCodesEnabled bool
	// CompactBoundaryCodebook 紧凑边界码表
	CompactBoundaryCodebook []string
	// FlattenFullTreeInPrompt 全树扁平入提示词
	FlattenFullTreeInPrompt bool
	// MaxExposureDepthPerCall 单次暴露深度
	MaxExposureDepthPerCall int
	// ExposureThreshold 暴露阈值
	ExposureThreshold int
	// SelectionMode 选择模式（默认 generate）
	SelectionMode string
	// ScoringRequireSingleTokenCodes 打分单 token 码要求
	ScoringRequireSingleTokenCodes bool
	// ScoringReturnProbabilities 打分返回概率
	ScoringReturnProbabilities bool
	// ScoringFallbackMode 打分回退模式
	ScoringFallbackMode string
	// ScoringMaxCandidates 打分候选上限
	ScoringMaxCandidates int
	// ScoringMinProbability 打分最低概率（nil=未设）
	ScoringMinProbability *float64
	// ScoringTraceTopN 打分追踪条数
	ScoringTraceTopN int
	// LLMClientConfig LLM 客户端配置（对齐 field(default_factory=OpenAIClientConfig)）
	LLMClientConfig *llmschema.ModelClientConfig
}

// NewProgressiveRetrieverConfig 默认值构造（对齐 dataclass 默认逐项）。
func NewProgressiveRetrieverConfig() *ProgressiveRetrieverConfig {
	return &ProgressiveRetrieverConfig{
		TopK:                           5,
		MaxTokens:                      96,
		MaxBranchChoices:               6,
		MaxParallelBranches:            3,
		EnableParallelBranches:         true,
		BranchChoiceSlack:              2,
		BranchCandidateSlack:           1,
		RoundRobinBranchReduce:         true,
		CompactBoundaryCodesEnabled:    true,
		CompactBoundaryCodebook:        append([]string(nil), DefaultCompactBoundaryCodebook...),
		FlattenFullTreeInPrompt:        true,
		MaxExposureDepthPerCall:        99,
		ExposureThreshold:              1_000_000_000,
		SelectionMode:                  "generate",
		ScoringRequireSingleTokenCodes: true,
		ScoringReturnProbabilities:     true,
		ScoringFallbackMode:            "error",
		ScoringMaxCandidates:           512,
		ScoringTraceTopN:               10,
		LLMClientConfig:                &llmschema.ModelClientConfig{},
	}
}

// ProgressiveRetrieverResult 渐进检索结果（对齐 ProgressiveRetrieverResult）。
type ProgressiveRetrieverResult struct {
	// Candidates 候选
	Candidates []commonmodels.RetrieverCandidate
	// Trace 追踪
	Trace commonmodels.RetrieverTrace
	// CandidateRecords 候选记录
	CandidateRecords []map[string]any
	// SummaryLines 摘要行
	SummaryLines []string
	// SelectedPayload 选中载荷
	SelectedPayload string
	// SelectedHasPayload 选中载荷非空标记
	SelectedHasPayload bool
	// SelectedRank 选中名次（-1=未选）
	SelectedRank int
	// RawOutputs 原始输出
	RawOutputs []string
	// RequestMessages 请求消息
	RequestMessages []map[string]string
	// ElapsedMS 耗时毫秒
	ElapsedMS float64
}

// SearchCursor 搜索游标（对齐 SearchCursor frozen dataclass）。
type SearchCursor struct {
	// Node 当前节点
	Node *commonmodels.RetrieverNode
	// Depth 层级
	Depth int
	// BranchPath 分支路径
	BranchPath []string
	// TopK 候选数
	TopK int
}

// SelectableTarget 可选目标（对齐 SelectableTarget frozen dataclass）。
type SelectableTarget struct {
	// Resolution 解析
	Resolution *SelectableResolution
}

// IsTerminal 是否终态（对齐 is_terminal 属性）。
func (t *SelectableTarget) IsTerminal() bool {
	return t.Resolution != nil && t.Resolution.IsTerminal
}

// BranchPath 分支路径（对齐 branch_path 属性）。
func (t *SelectableTarget) BranchPath() []string {
	if t.Resolution == nil {
		return nil
	}
	return append([]string(nil), t.Resolution.BranchPath...)
}

// CurrentSubtree 当前子树（对齐 CurrentSubtree frozen dataclass）。
type CurrentSubtree struct {
	// Cursor 游标
	Cursor *SearchCursor
	// Fragment 片段（⤴️16.5 充实）
	Fragment *ExposedFragment
	// SelectableTargets 可选目标集
	SelectableTargets []*SelectableTarget
}

// SelectionProtocol 选择协议（对齐 SelectionProtocol frozen dataclass）。
type SelectionProtocol struct {
	// CompactCodesEnabled 紧凑码开关
	CompactCodesEnabled bool
	// CandidateCodes 候选码
	CandidateCodes []string
	// CodeWidth 码宽
	CodeWidth int
	// AbstainToken 弃权 token
	AbstainToken string
}

// NewSelectionProtocol 默认构造（abstain_token="0"）。
func NewSelectionProtocol(compactCodesEnabled bool, candidateCodes []string, codeWidth int) *SelectionProtocol {
	return &SelectionProtocol{
		CompactCodesEnabled: compactCodesEnabled,
		CandidateCodes:      candidateCodes,
		CodeWidth:           codeWidth,
		AbstainToken:        "0",
	}
}

// PromptBundle 提示词包（对齐 PromptBundle frozen dataclass）。
type PromptBundle struct {
	// Fragment 片段
	Fragment *ExposedFragment
	// Protocol 协议
	Protocol *SelectionProtocol
	// Messages 消息
	Messages []map[string]string
}

// SelectionResult 选择结果（对齐 SelectionResult frozen dataclass）。
type SelectionResult struct {
	// RawOutput 原始输出
	RawOutput string
	// SelectedTargets 选中目标
	SelectedTargets []*SelectableTarget
	// IsAbstain 是否弃权
	IsAbstain bool
}

// ChildSearchCursor 子游标（对齐 ChildSearchCursor frozen dataclass）。
type ChildSearchCursor struct {
	// Cursor 游标
	Cursor *SearchCursor
	// Target 目标
	Target *SelectableTarget
}

// ExpansionPlan 扩展计划（对齐 ExpansionPlan frozen dataclass）。
type ExpansionPlan struct {
	// LeafResults 叶结果
	LeafResults []commonmodels.RetrieverCandidate
	// ChildCursors 子游标
	ChildCursors []*ChildSearchCursor
}

// NodeSearchResult 节点搜索结果（对齐 NodeSearchResult frozen dataclass）。
type NodeSearchResult struct {
	// Candidates 候选
	Candidates []commonmodels.RetrieverCandidate
}
