// Package common 提供 Symphony 检索域的应用中立数据模型。
//
// 对应 Python 代码：openjiuwen/symphony/retrieval/common/models.py（68 行，一比一对齐）。
// 六个 frozen dataclass → Go 只读结构体；RetrieverTrace 带锁事件流。
//
// 文件目录：
//
//	common/
//	├── doc.go      # 包文档
//	└── models.go   # RetrieverCandidate/Item/Choice/Node/TraceEvent/Trace
package common
