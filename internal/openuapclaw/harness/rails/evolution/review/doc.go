// Package review 提供受限技能演进审查的运行时状态与门禁。
//
// 本包对齐 openjiuwen/harness/rails/evolution/review/（runtime/subagent/
// result_schema 三文件一比一）：EvolutionReviewRuntime 维护审查 scope 生命
// 周期（review_required → review_completed → submitted / no_evolution /
// cancelled / failed），result_schema 承载审查 agent 的结构化结果归一化，
// subagent 承载审查子 agent 配置构建与清理。由 EvolutionInterruptRail 与
// SkillEvolutionRail 共享，跨 rail 保持审查态。
//
// 文件目录：
//
//	review/
//	├── doc.go             # 包文档
//	├── runtime.go         # EvolutionReviewRuntime scope 生命周期
//	├── result_schema.go   # 审查结果 schema 归一化
//	├── subagent.go        # 审查子 agent 配置构建/清理
//	└── subagent_prompt.go # ──────────────────────────── 常量 ────────────────────────────
//
// 对应 Python 代码：openjiuwen/harness/rails/evolution/review/
package review
