// Package router 路由器本体。← intelli_router/router/ 包
// （base_router.py / reliable_router.py）
//
// 路由器持有运行期状态，在每次调用前做可用性过滤，再委托 Strategy 选择
// 部署；请求失败时按故障分类决定是否换部署重试。
//
// 文件目录：
//
//	router/
//	├── doc.go               # 包文档
//	├── base_router.go      # Router 路由器主链路（请求/重试/状态更新）
//	└── reliable_router.go # ReliableRouter 带故障转移的重试编排
//
// 对应 Python 代码：openjiuwen/core/foundation/llm/intelli_router/router/
package router
