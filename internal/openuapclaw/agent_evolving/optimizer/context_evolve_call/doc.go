// Package context_evolve_call 提供语境演进（context-evolve）维度的通用优化器契约与算法实现。
//
// 本包分为两部分：算法无关的基类/契约（base.go / contracts.go），
// 以及 Metis 任务记忆算法（metis_optimizer.go + metis 子包）。
// 优化器消费任务完成信号与 scope_states 快照，产出 MetisMemoryDelta 梯度，
// 由 Rail 经 execute_updates 校验后交由 Store 持久化。
//
// 文件目录：
//
//	context_evolve_call/
//	├── doc.go                  # 包文档
//	├── base.go                 # ContextEvolveOptimizerBase（signal 过滤 + scope_states）
//	├── contracts.go            # 算法无关信封/接口（Retriever/Store/Record/Result）
//	├── metis_optimizer.go      # MetisContextEvolveOptimizer（任务记忆演进）
//	└── metis/                  # Metis 算法包（schema/store/query/orchestrator/reflection/...）
//
// 对应 Python 代码：openjiuwen/agent_evolving/optimizer/context_evolve_call/
package context_evolve_call
