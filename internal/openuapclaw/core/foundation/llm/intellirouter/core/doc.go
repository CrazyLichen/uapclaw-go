// Package core 提供 intelli_router 的路由核心数据模型：请求级路由上下文、
// 部署对象与运行期状态（延迟记录、部署可用性/冷却）。
//
// state 是运行期状态的唯一事实源：router 依据 state 判断可用性并过滤部署，
// 策略只消费过滤后的列表，不得依赖 Deployment 对象自身的静态状态。
//
// 文件目录：
//
//	core/
//	├── doc.go         # 包文档
//	├── context.go    # RoutingContext 请求级路由上下文
//	├── deployment.go # Deployment 部署对象与构造参数
//	└── state.go     # RouterState 运行期状态（延迟记录/冷却/可用性）
//
// 对应 Python 代码：openjiuwen/core/foundation/llm/intelli_router/core/
// （context.py / deployment.py / state.py）
package core
