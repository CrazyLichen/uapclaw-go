// Package chunker——strategy.go 是自适应切分的公共入口。调用方应使用
// Split / SplitParentChild，而不是旧版 SplitText / SplitTextParentChild；
// 策略解析器依据文档画像与 SplitterConfig.Strategy 提示选择档位。
//
// 旧入口仍保留在 splitter.go 中以兼容存量调用——strategy.go 只是在其上
// 叠加了一层档位选择。
package chunking

import (
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// TierRejection 记录某个档位被校验器拒绝、链条推进到下一档位的原因。
// 由 SplitWithDiagnostics 输出，供调试/预览端点展示。
type TierRejection struct {
	Tier   StrategyTier `json:"tier"`
	Reason string       `json:"reason"`
}

// Diagnostics 记录最终产出块的档位、尝试过的完整链条、途中被拒绝的档位，
// 以及驱动档位选择的文档画像。
//
// 适合在调试界面展示；常规 Split 路径不会生成。JSON 形状属于预览端点的
// 公开 API——字段名保持稳定。
type Diagnostics struct {
	SelectedTier StrategyTier    `json:"selected_tier"`
	TierChain    []StrategyTier  `json:"tier_chain"`
	Rejected     []TierRejection `json:"rejected"`
	// Profile 在 auto 策略经文档画像解析链条时设置；
	// 显式 Strategy 绕过画像时为 nil。
	Profile *DocProfile `json:"profile,omitempty"`
}

// ──────────────────────────── 常量 ────────────────────────────
// SplitterConfig.Strategy 的合法取值。
const (
	StrategyAuto      = "auto"
	StrategyHeading   = "heading"
	StrategyHeuristic = "heuristic"
	StrategyRecursive = "recursive"
	StrategyLegacy    = "legacy"
)

// ──────────────────────────── 全局变量 ────────────────────────────
// splitByHeadings 由 heading_splitter.go 覆写。默认的空实现忽略画像
// （profile 可能为 nil；覆写实现会在需要时按需计算）。
var splitByHeadings = func(text string, cfg SplitterConfig, _ *DocProfile) []Chunk {
	return SplitText(text, cfg)
}

// splitByHeuristics 由 heuristic_splitter.go 覆写。profile 可能为 nil。
var splitByHeuristics = func(text string, cfg SplitterConfig, _ *DocProfile) []Chunk {
	return SplitText(text, cfg)
}

// ──────────────────────────── 导出函数 ────────────────────────────
// Split 按 cfg 配置的策略切分文本。cfg.Strategy 为空或 "auto" 时由文档
// 画像选择档位。本函数始终返回非 nil 结果：某档位失败时链条会落到
// legacy 切分器（即最初的 Tier 3 实现）。
//
// 热路径：避免 SplitWithDiagnostics 那样的 Diagnostics 结构体分配
// （SplitParentChild 中每个父块都要调一次 Split，分配开销会被放大）。
func Split(text string, cfg SplitterConfig) []Chunk {
	if text == "" {
		return nil
	}
	cfg = ensureDefaults(cfg)
	chain, profile := resolveChainWithProfile(text, cfg)
	totalChars := len([]rune(text))
	budget := tokenRuneBudget(cfg)

	var lastOut []Chunk
	for i, tier := range chain {
		out := runTier(tier, text, cfg, profile)
		if budget > 0 {
			out = enforceChunkBudget(out, budget)
		}
		if v := ValidateChunks(out, totalChars, cfg.ChunkSize); v.OK {
			return out
		} else {
			logger.Debug(logger.ComponentAgentCore).Str("tier", string(tier)).Str("reason", v.Reason).Msg("chunker: tier rejected")
		}
		if tier == TierLegacy && i == len(chain)-1 {
			lastOut = out
		}
	}
	if lastOut != nil {
		return lastOut
	}
	return SplitText(text, cfg)
}

// SplitWithDiagnostics 与 Split 相同，但额外返回诊断轨迹
// （选中档位、完整链条、拒绝原因、可用时的文档画像）。
// 用于 chunker 预览端点——调用方需要知道哪个档位胜出、其他档位为何落选。
func SplitWithDiagnostics(text string, cfg SplitterConfig) ([]Chunk, *Diagnostics) {
	// 默认 SelectedTier 设为 legacy，避免空诊断携带零值字符串——
	// 那会在调试界面渲染成空白标签。
	diag := &Diagnostics{SelectedTier: TierLegacy}
	if text == "" {
		return nil, diag
	}
	cfg = ensureDefaults(cfg)
	chain, profile := resolveChainWithProfile(text, cfg)
	budget := tokenRuneBudget(cfg)
	diag.TierChain = chain
	diag.Profile = profile
	totalChars := len([]rune(text))

	var lastOut []Chunk
	var lastTier StrategyTier
	for i, tier := range chain {
		out := runTier(tier, text, cfg, profile)
		if budget > 0 {
			out = enforceChunkBudget(out, budget)
		}
		v := ValidateChunks(out, totalChars, cfg.ChunkSize)
		if v.OK {
			diag.SelectedTier = tier
			return out, diag
		}
		diag.Rejected = append(diag.Rejected, TierRejection{Tier: tier, Reason: v.Reason})
		logger.Debug(logger.ComponentAgentCore).Str("tier", string(tier)).Str("reason", v.Reason).Msg("chunker: tier rejected")
		if tier == TierLegacy && i == len(chain)-1 {
			lastOut = out
			lastTier = tier
		}
	}
	if lastOut != nil {
		diag.SelectedTier = lastTier
		return lastOut, diag
	}
	// 兜底的最后一道防线。
	return SplitText(text, cfg), diag
}

// SplitParentChild 是 SplitTextParentChild 的策略感知版本。
// 先用档位选择器切父块，再用小块配置把每个父块重新切成子块。
//
// 子块切分遵循 childCfg.Strategy。其为空/auto 且父块自身有内部结构
// （子标题、编号小节）时，合适的档位会识别出该结构，使子块携带比父块
// 更细粒度的面包屑。对每个父块重新画像的开销为 O(sum(parent_size)) ≈
// O(N)，与最初的父块画像同一量级。
func SplitParentChild(text string, parentCfg, childCfg SplitterConfig) ParentChildResult {
	result, _ := splitParentChild(text, parentCfg, childCfg, false)
	return result
}

// SplitParentChildWithDiagnostics 是 SplitParentChild 的诊断版。
// 返回结果与 SplitParentChild 完全一致；诊断描述针对整篇文档的父块切分
// 所选的策略。面向调试界面而非摄取热路径。
func SplitParentChildWithDiagnostics(text string, parentCfg, childCfg SplitterConfig) (ParentChildResult, *Diagnostics) {
	return splitParentChild(text, parentCfg, childCfg, true)
}

// NormalizeSplitterConfig 应用知识摄取所用的同一套基础切分默认值，
// 在父子派生或单次切分之前调用。
func NormalizeSplitterConfig(cfg SplitterConfig) SplitterConfig {
	cfg = defaultChunkSizeAndOverlap(cfg)
	if len(cfg.Separators) == 0 {
		cfg.Separators = []string{"\n\n", "\n", "。"}
	}
	return cfg
}

// NormalizeLineEndings 在切分前把换行规范化。浏览器文本域会把粘贴的
// CRLF 文本规范成 LF，而上传文件保留原始换行符；不做这一步，
// 同一篇文档会得到不同的字符数和切分边界。
func NormalizeLineEndings(text string) string {
	if !strings.Contains(text, "\r") {
		return text
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	return strings.ReplaceAll(text, "\r", "\n")
}

// DeriveParentChildConfigs 产出知识摄取所用的父子切分器配置。
// 收拢在此处，使预览与摄取在父子默认值演进时保持同步。
// Languages 同时复制到两级，保证父子切分器使用相同的边界规则；
// TokenLimit 只复制给子块，因为父块保留配置的上下文窗口。
func DeriveParentChildConfigs(base SplitterConfig, parentSize, childSize int) (parent, child SplitterConfig) {
	if parentSize <= 0 {
		parentSize = 4096
	}
	if childSize <= 0 {
		childSize = 384
	}
	parent = SplitterConfig{
		ChunkSize:    parentSize,
		ChunkOverlap: base.ChunkOverlap,
		Separators:   base.Separators,
		Strategy:     base.Strategy,
		Languages:    base.Languages,
	}
	child = SplitterConfig{
		ChunkSize:    childSize,
		ChunkOverlap: childSize / 5,
		Separators:   base.Separators,
		Strategy:     base.Strategy,
		TokenLimit:   base.TokenLimit,
		Languages:    base.Languages,
	}
	return
}

// ──────────────────────────── 非导出函数 ────────────────────────────
func splitParentChild(text string, parentCfg, childCfg SplitterConfig, withDiagnostics bool) (ParentChildResult, *Diagnostics) {
	parentCfg = ensureDefaults(parentCfg)
	childCfg = ensureDefaults(childCfg)

	var (
		parents []Chunk
		diag    *Diagnostics
	)
	if withDiagnostics {
		parents, diag = SplitWithDiagnostics(text, parentCfg)
	} else {
		parents = Split(text, parentCfg)
	}
	if len(parents) == 0 {
		return ParentChildResult{}, diag
	}

	var newParents []Chunk
	var children []ChildChunk
	childSeq := 0
	budget := tokenRuneBudget(childCfg)
	for _, parent := range parents {
		subs := mapChildrenToSource(parent, Split(parent.Content, childCfg))
		for i := range subs {
			subs[i].ContextHeader = mergeBreadcrumbs(parent.ContextHeader, subs[i].ContextHeader)
		}
		if budget > 0 {
			subs = enforceChunkBudget(subs, budget)
		}

		parentIndex := -1
		if len(subs) > 1 || (len(subs) == 1 && subs[0].Content != parent.Content) {
			parentIndex = len(newParents)
			newParents = append(newParents, parent)
		}
		for _, sub := range subs {
			sub.Seq = childSeq
			children = append(children, ChildChunk{Chunk: sub, ParentIndex: parentIndex})
			childSeq++
		}
	}
	return ParentChildResult{Parents: newParents, Children: children}, diag
}

// defaultChunkSizeAndOverlap 补齐未设置的 size/overlap 字段。
//
// 空配置（两个字段仍是 Go 零值）同样会得到包默认值。
// ChunkSize 已设置时，ChunkOverlap == 0 会被保留为显式的"不要重叠"请求——
// 与纯 wiki 库预设及 DefaultChunkOverlap 文档
// （"严格原子数据用 0"）一致。
func defaultChunkSizeAndOverlap(cfg SplitterConfig) SplitterConfig {
	sizeUnset := cfg.ChunkSize <= 0
	if sizeUnset {
		cfg.ChunkSize = DefaultChunkSize
	}
	if cfg.ChunkOverlap < 0 || (cfg.ChunkOverlap == 0 && sizeUnset) {
		cfg.ChunkOverlap = DefaultChunkOverlap
	}
	return cfg
}

// mergeBreadcrumbs 把父块与子块的标题面包屑合并成单一 ContextHeader。
// 子块在父块内容上重新运行标题检测时，其首行面包屑通常与父块末行重复
// （父块的起始标题位于子块输入的顶部）；去掉该重复，
// 避免向量化上下文冗余。
func mergeBreadcrumbs(parent, child string) string {
	if parent == "" {
		return child
	}
	if child == "" {
		return parent
	}
	parentLines := strings.Split(parent, "\n")
	childLines := strings.Split(child, "\n")
	if len(parentLines) > 0 && len(childLines) > 0 &&
		strings.TrimSpace(parentLines[len(parentLines)-1]) == strings.TrimSpace(childLines[0]) {
		childLines = childLines[1:]
	}
	if len(childLines) == 0 {
		return parent
	}
	return parent + "\n" + strings.Join(childLines, "\n")
}

// resolveChainWithProfile 返回待尝试的策略链条；链条由画像解析时
// （auto 策略）同时返回驱动选择的 DocProfile。显式非 auto 策略时
// Profile 为 nil，调用方不必为一次用不上的画像买单。
func resolveChainWithProfile(text string, cfg SplitterConfig) ([]StrategyTier, *DocProfile) {
	switch cfg.Strategy {
	case StrategyHeading:
		return []StrategyTier{TierHeading, TierLegacy}, nil
	case StrategyHeuristic:
		return []StrategyTier{TierHeuristic, TierLegacy}, nil
	case StrategyRecursive:
		// "recursive" 是 "legacy" 的公开 API 别名：两者都调用 SplitText。
		// 保留它是为了兼容存量配置。
		return []StrategyTier{TierLegacy}, nil
	case StrategyLegacy, "":
		// 空 == legacy，兼容 Strategy 字段出现之前的存量 ChunkingConfig 行。
		return []StrategyTier{TierLegacy}, nil
	case StrategyAuto:
		fallthrough
	default:
		profile := ProfileDocument(text)
		return SelectStrategy(profile), profile
	}
}

// runTier 把档位分派到对应的切分器实现。
// splitByHeadings / splitByHeuristics 是包级变量，由 heading_splitter.go /
// heuristic_splitter.go 在 init() 中覆写；legacy 走 SplitText。
// default 分支是为将来新增 StrategyTier 预留的防御性回退。
//
// 调用方未运行文档画像时 profile 可能为 nil（显式非 auto 策略跳过画像）；
// 需要画像的切分器会按需自行计算。
func runTier(tier StrategyTier, text string, cfg SplitterConfig, profile *DocProfile) []Chunk {
	switch tier {
	case TierHeading:
		return splitByHeadings(text, cfg, profile)
	case TierHeuristic:
		return splitByHeuristics(text, cfg, profile)
	case TierLegacy:
		return SplitText(text, cfg)
	}
	return SplitText(text, cfg)
}

// ensureDefaults 用合理默认值补齐零值配置字段。
// size/overlap 的默认化经由 defaultChunkSizeAndOverlap 与
// NormalizeSplitterConfig 共享，保证服务调用方与直接调用方行为一致。
//
// cfg.TokenLimit 已设置时，ChunkSize 会被钳制到该 token 上限所容纳的
// 字符预算（含 10% 安全系数），使块对有硬 token 上限的向量化 API 安全。
func ensureDefaults(cfg SplitterConfig) SplitterConfig {
	cfg = defaultChunkSizeAndOverlap(cfg)
	if len(cfg.Separators) == 0 {
		cfg.Separators = []string{"\n\n", "\n", "。"}
	}
	if cfg.TokenLimit > 0 {
		if charBudget := tokenRuneBudget(cfg); charBudget > 0 && charBudget < cfg.ChunkSize {
			cfg.ChunkSize = charBudget
		}
	}
	// 防御病态的 overlap 配置：Overlap 超过 ChunkSize 一半时，
	// 几乎每块都是重复内容。钳制到 ChunkSize/2，
	// 让 Overlap 保持为有效的平滑带而不是上一块的近似克隆。
	if cfg.ChunkOverlap > cfg.ChunkSize/2 && cfg.ChunkSize > 0 {
		cfg.ChunkOverlap = cfg.ChunkSize / 2
	}
	return cfg
}
