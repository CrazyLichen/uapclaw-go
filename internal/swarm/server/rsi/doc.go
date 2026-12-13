// Package rsi 提供 AgentServer 侧 RSI 分发层：18 个 rsi.* web method 的
// 统一接线面（B2）。
//
// RsiAgentServerHandlers 聚合服务域（RsiServiceContext）+ 推送发送器，Handle
// 按 req_method 分发；保持 AgentServer 分发改动最小：dispatch 链新增一个
// 前缀分支。推送经注入的 SendPush 包装承载（P1 状态钩子 / P2 进度 / P3 树增量）。
//
// 文件目录：
//
//	rsi/
//	├── doc.go            # 包文档
//	└── rsi_handlers.go  # AgentServerHandlers 分发 + 推送发送
//
// 对应 Python 代码：jiuwenswarm/server/rsi/rsi_handlers.py（322 行）+ __init__.py
package rsi
