// Package health 部署健康检查。← intelli_router/health/checker.py
//
// 对 deployments 发起轻量探测请求，结果供 router 在路由前过滤不可用部署。
//
// 文件目录：
//
//	health/
//	├── doc.go      # 包文档
//	└── checker.go # HealthChecker 健康检查器与 HealthCheckResult
//
// 对应 Python 代码：openjiuwen/core/foundation/llm/intelli_router/health/
package health
