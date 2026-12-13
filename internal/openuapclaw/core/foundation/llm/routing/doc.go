// Package routing 将上层解析后的模型选择编译为 LLM 运行时配置，并把
// intelli_router 失败翻译为框架错误（失败四分类）。
//
// 对应 Python 代码：openjiuwen/core/foundation/llm/routing/
// （schema.py 87 行 / compiler.py 491 行 / intelli_router_errors.py 562 行）。
//
// 文件目录：
//
//	routing/
//	├── doc.go          # 包文档
//	├── schema.go       # 8 个 DTO 与 RoutingStrategyName 枚举
//	├── compiler.go     # CompileModelSelection / GetModelGroupModels 编译器
//	├── providers.go    # provider 归一映射与 _router_provider
//	├── errors.go       # ToModelError 失败四分类与候选描述
//	└── failures.go    # RouteFailure 记录/分类/解析
package routing
