// Package gateway 提供 Gateway 服务器，负责接收外部请求并路由到 AgentServer。
// Gateway 是 uapclaw 的统一入口，提供 WebSocket RPC 端点、静态文件服务和文件操作
// HTTP API。通过 Transport 抽象与 AgentServer 通信。静态文件与 /file-api/* 的实现
// 位于 channels/web（对齐 Python channels/web/app_web.py），本包只做挂载。
// 配置热重载机制：
//   - API 触发：WebHandler config.set/config.save_all → NotifyConfigSavedOnce → onConfigSavedImpl
//   - onConfigSavedImpl 构造 agent.reload_config E2A 请求 → AgentServer 热更新
//   - 条件触发 browser.runtime_restart（browserRuntimeKeys 匹配）
//
// Python: jiuwenswarm/gateway/app_gateway.py (_on_config_saved)
//
// 文件目录：
//
//	gateway/
//	├── doc.go                    # 包文档
//	├── app_gateway.go            # AppGatewayServer 启动入口（对应 Python _run() 组装），chi router 组装，
//	├── gateway_server.go         # GatewayServer 多路由 WS 服务器本体（对齐 Python app_gateway.py GatewayServer 类 L240-720）
//	├── acp_bridge.go             # AcpGatewayBridge /acp 路由协议对端（11.25：六方法分派 + 三拦截器 + SendMessage 出站链）
//	├── res_frame.go              # SendResFrame：res 帧写入的导出入口（供通道包本地 handler 注入使用）
//	├── inbound_gateway_server.go # InboundGatewayServer 入站队列服务 + NormalizeAndForwardMessage（对齐 Python _InboundGatewayServer/_normalize_and_forward_message）
//	├── route_config.go           # RouteConfig/GatewayServerConfig + binding 工厂链（BuildACPRouteBinding / BuildRouteConfigMap，对齐 Python L723-752）
//	├── config_push.go            # 配置热重载回调（onConfigSavedImpl）
//	├── config_env_map.go         # 配置键→环境变量映射 + browserRuntimeKeys
//	├── normalize.go              # 转发方法集合（ForwardReqMethods/ForwardNoLocalHandlerMethods）+ NormAndForwardFunc（对齐 Python _normalize_and_forward_message）
//	├── cron/                     # 定时任务调度（11.10：CronSchedulerService 事件堆 + CronController）
//	├── hooks/                    # Gateway Hook（11.13：GatewayHookHandler 4 事件）
//	├── heartbeat/                # 心跳服务（11.11：GatewayHeartbeatService 旁路定时器）
//	├── im_pipeline/              # 数字分身入站/出站管线（11.12：相关性过滤+LLM 改写+路由决策+追问前缀）
//	├── channel_manager/          # 渠道管理（web：Web 渠道 WS 服务端；tui：/tui 路由装配，2026-11-01 自本包迁入）
//	├── message_handler/          # 消息处理器
//	└── routing/                  # 路由与 AgentServer 客户端
//
// 对应 Python 代码：jiuwenswarm/gateway/
package gateway
