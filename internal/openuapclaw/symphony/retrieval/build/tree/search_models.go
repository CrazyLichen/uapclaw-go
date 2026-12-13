package tree

// search_models.go 对齐 search_models.py：多级检索过程模型。

// ──────────────────────────── 结构体 ────────────────────────────

// SearchStep 单级检索步骤（对齐 SearchStep：构造期拷贝 options/selected）。
type SearchStep struct {
	// Level 层级
	Level int
	// NodeID 节点标识
	NodeID string
	// Options 候选项列表
	Options []string
	// Selected 选中项列表
	Selected []string
	// IsParallel 是否并行轮
	IsParallel bool
}

// NewSearchStep 构造（对齐 __init__ 的 list(options)/list(selected) 拷贝语义）。
func NewSearchStep(level int, nodeID string, options, selected []string, isParallel bool) *SearchStep {
	return &SearchStep{
		Level:      level,
		NodeID:     nodeID,
		Options:    append([]string(nil), options...),
		Selected:   append([]string(nil), selected...),
		IsParallel: isParallel,
	}
}

// MultiLevelSearchResult 多级检索结果（对齐 MultiLevelSearchResult）。
type MultiLevelSearchResult struct {
	// Query 查询文本
	Query string
	// SelectedSkills 选中的技能 dict 列表
	SelectedSkills []map[string]any
	// Steps 检索步骤序列
	Steps []*SearchStep
	// LLMCalls LLM 调用次数
	LLMCalls int
	// ParallelRounds 并行轮数
	ParallelRounds int
	// EarlyStops 提前停止次数
	EarlyStops int
}

// NewMultiLevelSearchResult 构造（对齐 __init__ 默认值与 list() 拷贝语义）。
func NewMultiLevelSearchResult(query string, selectedSkills []map[string]any, steps []*SearchStep) *MultiLevelSearchResult {
	copiedSkills := append([]map[string]any(nil), selectedSkills...)
	var copiedSteps []*SearchStep
	if steps != nil {
		copiedSteps = append([]*SearchStep(nil), steps...)
	}
	return &MultiLevelSearchResult{
		Query:          query,
		SelectedSkills: copiedSkills,
		Steps:          copiedSteps,
	}
}
