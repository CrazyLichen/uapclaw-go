// Package contracts 提供语境演进维度的算法无关契约信封。
//
// 独立叶子包用于消除 Go 包循环依赖（Python contracts.py 位于父包，
// 父包 metis_optimizer 导入 metis 子包，而 metis 子包又需要 Record/Store 类型）。
// 父包 contracts.go 保留同名类型别名与常量转发以维持对外 API 对齐。
//
// 文件目录：
//
//	contracts/
//	├── doc.go        # 包文档
//	└── contracts.go  # ContextRetrievalResult/ContextEvolveRecord/Retriever/Store/ScopeStatesConfigKey
//
// 对应 Python 代码：openjiuwen/agent_evolving/optimizer/context_evolve_call/contracts.py
package contracts
