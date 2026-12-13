package tree

// builder.go 对齐 builder.py：统一建树器（自动选路 + 节点拆分）。
//
// TreeBuilder 由四个 mixin 组成（Python 多继承 → Go 嵌入结构体组合，偏差 D-L1）：
// TreeBuilderRuntime / TreeBuilderExpansionRepair / TreeBuilderEquivalence /
// TreeBuilderAdapters。本文件骨架随批一各 Task 渐进补齐（Task 12 收口）。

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

// TreeBuilder 统一建树器（对齐 TreeBuilder 类；字段随 Task 5-12 渐进补齐）。
type TreeBuilder struct {
	// outputPath 树产物输出路径（对齐 self.output_path）
	outputPath string
}
