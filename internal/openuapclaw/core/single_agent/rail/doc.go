// Package rail 提供 Agent 生命周期 Rail 执行器。
// 本包仅保留 RailExecutor（@rail 装饰器的 Go 等价），
// 将函数包裹在 before/after/on_exception 钩子中执行；
// 另提供 ModelBackupRail 模型备份护栏（LLM 调用异常时按序切换备用模型）。
// Rail 系统的核心类型（AgentCallbackEvent、AgentCallbackContext、
// AgentCallbackManager、AgentRail、BaseRail 等）已迁至
// single_agent/interfaces 包，以打破 rail ↔ interfaces 循环依赖。
// 文件目录：
//
//	rail/
//	├── doc.go               # 包文档
//	├── executor.go          # RailExecutor（Rail执行器） 结构体（@rail 装饰器等价）+ ModelCallRail（模型调用Rail）/ToolCallRail（工具调用Rail）
//	├── model_backup.go      # ModelBackupRail（模型备份护栏）：LLM 调用异常时按序切换备用模型并请求重试
//	└── usage_attribution.go # 用量归属的请求级传递（ctx 绑定 + 委派归属构造）
//
// 核心类型索引：
//
//	RailExecutor    — @rail 装饰器等价（before/gate/exception/retry/after 包裹执行）
//	ModelCallRail   — 模型调用 Rail 执行器
//	ToolCallRail    — 工具调用 Rail 执行器
//	ModelBackupRail — 模型备份护栏（LLM 异常 failover 切换备用模型）
//
// 对应 Python 代码：openjiuwen/core/single_agent/rail/base.py（RailExecutor 部分）
//
//	openjiuwen/core/single_agent/rail/model_backup.py（ModelBackupRail）
//	openjiuwen/core/single_agent/rail/base.py L71-175（用量归属 contextvars）
package rail
