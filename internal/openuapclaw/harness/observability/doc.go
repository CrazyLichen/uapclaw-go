// Package harnessobservability 单 agent 侧观测生命周期所有者。
//
// Python: openjiuwen/harness/observability/（setup.py / span_context.py / run_span.py /
// subagent.py 一包四文件；Go 落本包，一文件对一文件）。
// 与 agent_teams/observability 共享同一 provider（demand 引用计数）：谁先来谁建，
// 引用归零才 shutdown——单 agent 关闭不拆 team 依赖的 provider。
// provider 起来后，通用 OtelCallbackHandler 注册进 CallbackFramework，LLM/tool 事件
// 由 foundation 层对每个 agent（无论单/团队）发射——provider 已初始化即自动有
// LLM/tool span 追踪；team-only 的 OtelTeamMonitorHandler 此处刻意不挂。
//
// 文件目录：
//
//	harnessobservability/
//	├── rail.go                    # agent/tool span 装饰与作用域承载
//	├── rail_helpers.go            # span 错误记录与 tool span 栈操作助手
//	├── observability_config.go    # agent/team 共享观测 SDK 配置装配
//	├── run_span.go                # run span 构建/开关（BuildRunSpanName/OpenAgentRunSpan 等）
//	├── span_context.go            # run 根 span 的注册/注销/解析（会话级上下文）
//	├── subagent.go                # 子 agent 观测接线
//	├── setup.go                   # provider 引用计数生命周期（Acquire/Release）
//	└── sync_trajectory_runtime.go # Python: jiuwenswarm/observability/runtime.py 全量。22.7 归档 v2 批接通
//
// 对应 Python 代码：
//
//	openjiuwen/harness/observability/setup.py
//	openjiuwen/harness/observability/span_context.py
//	openjiuwen/harness/observability/run_span.py
//	openjiuwen/harness/observability/subagent.py
package harnessobservability
