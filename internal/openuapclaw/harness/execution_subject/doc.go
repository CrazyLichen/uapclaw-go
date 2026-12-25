// Package executionsubject 提供执行主体身份与 ctx 绑定。
//
// Python: harness/execution_subject.py（ExecutionSubject frozen dataclass +
// current_execution_subject ContextVar + execution_subject_scope）。
// Go 侧拆独立叶包：harness 与 agent_teams/observability 双向需要该类型，
// 而 harness → agent_teams/observability 单向依赖已成，反向引用成环——
// 按 rootcontext 叶包拆分先例（D-23.8-4 同款处置）落地，偏差登记 22.9 spec。
//
// 文件目录：
//
//	execution_subject/
//	├── doc.go                  # 包文档
//	└── execution_subject.go   # ExecutionSubject 类型与 ctx 读写
//
// 对应 Python 代码：openjiuwen/harness/execution_subject.py
package executionsubject
