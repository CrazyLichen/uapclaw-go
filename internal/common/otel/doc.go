// Package otel 提供进程级 OTel HTTP 埋点开关与 trace 上下文传播的收敛工厂。
//
// 对应 Python openjiuwen/extensions/observability/instrumentation.py（单权威）：
// global_instrument_enable 开关 + W3C traceparent 出站/入站传播。
// Go 无 monkey-patch（spec 偏差 D-1/D-2），出站以"构造点收敛工厂"（WrapTransport/
// NewHTTPClient）替代 patch httpx/requests/aiohttp；入站以显式 Handler 包装
// （HTTPHandler）替代 patch FastAPI.__init__。
//
// 文件目录：
//
//	otel/
//	├── doc.go               # 包文档
//	├── instrumentation.go   # 开关权威：env 解析 + provider 前置 + 锁存
//	└── transport.go        # 出站 transport 包装工厂与入站 Handler 包装
//
// 对应 Python 代码：openjiuwen/extensions/observability/instrumentation.py
package otel
