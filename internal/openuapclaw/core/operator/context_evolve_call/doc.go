// Package context_evolve_call 提供语境演进（context-evolve）维度的预览 Operator。
//
// 子类通过 update_policies 声明每个 target 允许的 (mode, effect) 组合，
// 基类负责校验并把 payload 作为预览记录透传；真实状态保存在算法的 Store 中，
// Rail 在 execute_updates 之后负责提交。
//
// 文件目录：
//
//	context_evolve_call/
//	├── doc.go    # 包文档
//	├── base.go   # UpdatePolicy + ContextEvolveOperator（预览校验）
//	└── metis.go  # MetisContextEvolveOperator（Metis 任务记忆策略）
//
// 对应 Python 代码：openjiuwen/core/operator/context_evolve_call/
package context_evolve_call
