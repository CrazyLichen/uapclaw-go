// Package observability 提供 intelli_router 的路由事件与事件总线
// （一文件一文件对齐）。← intelli_router/observability/
//
// bus.py → bus.go；events.py → events.go；handler.py → handler.go。
// metrics/web_dashboard/logging_hook 不移植，偏差 D-3。
//
// 文件目录：
//
//	observability/
//	├── doc.go      # 包文档
//	├── bus.go     # EventBus 事件总线（注册与分发）
//	├── events.go  # RoutingEvent 路由事件与 RoutingEventType 枚举
//	└── handler.go # EventHandler 事件处理器接口
//
// 对应 Python 代码：openjiuwen/core/foundation/llm/intelli_router/observability/
package observability
