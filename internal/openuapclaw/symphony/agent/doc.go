// Package agent 提供 Symphony agent 层 SDK（技能检索工具箱）。
//
// 对齐 openjiuwen/symphony/agent/retrieval_toolkit.py（16.4 遗留批二）。
// AgenticSkillRetrievalToolkit 是索引构建状态机（同步/异步、发布锁、取消/
// 超时）与检索面（branch_explore/peek/prompt）的单 SDK 入口。发布锁
// portalocker → Go flock 文件锁（偏差 D-L3）；检索面 fragment 渲染批三已
// 回填（render/disclosure 真实现）。
//
// 文件目录：
//
//	agent/
//	├── doc.go                  # 包文档
//	└── retrieval_toolkit.go   # AgenticSkillRetrievalToolkit 全量
//
// 对应 Python 代码：openjiuwen/symphony/agent/retrieval_toolkit.py
package agent
