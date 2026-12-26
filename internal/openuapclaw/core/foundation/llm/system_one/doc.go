// Package system_one 提供 JEV（System One 决策模型）的线协议客户端。
//
// 客户端把 state 与类型化问题（noul/choice/score）POST 到决策服务的
// /v1/systemone 端点，返回带校准概率的类型化答案。它不是聊天模型客户端，
// 适合路由、评分、分类这类需要类型安全判定的调用。
//
// 文件目录：
//
//	system_one/
//	├── doc.go     # 包文档
//	├── schema.go # 线协议请求/答案/用量结构
//	└── client.go # JevSystemOneClient 与重试逻辑
//
// 对应 Python 代码：openjiuwen/core/foundation/llm/system_one/
package system_one
