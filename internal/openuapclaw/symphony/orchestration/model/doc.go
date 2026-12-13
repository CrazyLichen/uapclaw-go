// Package model 提供 orchestration 内部调用原生模型的助手
// （invoke_json/model_identity/使用上下文）。
//
// 对应 Python 代码：openjiuwen/symphony/orchestration/model.py（一比一）。
// 偏差说明（语言层包结构）：Python 为 orchestration/model.py 模块；Go 侧因
// graph/matcher → orchestration 会构成导入环（orchestration service → graph →
// matcher），按语言层约束落为 orchestration/model 子包，方法归属与步骤不变。
// Python 该模块归属 16.6 计划行，但其首个消费方是 16.3 的 OntologyMatcher，
// 随 16.3 原位落全量（148 行全量对齐，无遗留）。
//
// 文件目录：
//
//	model/
//	├── doc.go     # 包文档
//	└── model.go   # InvokeJSON/ModelIdentity/使用上下文助手
package model
