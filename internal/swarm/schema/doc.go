// Package schema 提供 E2A 协议和 Gateway/AgentServer 通信所需的全部类型定义。
// 本包定义了 E2A 协议的核心数据模型，包括 RPC 方法名枚举（ReqMethod）、
// 事件类型枚举（EventType）、运行模式枚举（Mode）、消息方向类型枚举（MessageType）、
// 消息模型（Message）、Agent 请求/响应模型（AgentRequest/AgentResponse/AgentResponseChunk）、
// 钩子事件基类（HookEventBase）、权限上下文（PermissionContext）等，作为 swarm 层的类型基础。
// 文件目录：
//
//	schema/
//	├── doc.go                      # 包文档
//	├── req_method.go               # ReqMethod 枚举（142 个 RPC 方法名）
//	├── event_type.go               # EventType 枚举（26 个事件类型）
//	├── mode.go                     # Mode 枚举（6 个运行模式）
//	├── mode_matrix.go              # 运行模式别名表与归一化函数（CanonicalizeMode/DeprecateMode/ResolvedMode）
//	├── message.go                  # MessageType 枚举 + Message 模型 + 工厂函数 + Validate
//	├── agent.go                    # AgentRequest/AgentResponse/AgentResponseChunk 模型 + 工厂函数 + Validate + IsTerminal/NewTerminalChunk
//	├── external_harness_binding.go # ExternalHarnessBinding 会话运行时绑定 DTO（15.18，类型化章载体）
//	├── event_base.go               # HookEventBase 钩子事件基类 + BuildEventName/ParseEventName
//	├── agent_port.go               # ChatAgentPort/PlanStateAccessor 执行能力契约 + PlanState
//	├── interrupt_payload.go        # 工具策略提示与中断续答载荷判定（无状态纯函数）
//	├── permission.go               # PermissionContext 权限上下文 + 派生方法 + 序列化 + 工厂函数 + Validate
//	├── payload.go                  # ExtractMapSliceFromPayload payload 对象列表统一归一化
//	└── interaction_chunk.go        # 对应 Python 代码：jiuwenswarm/runtime/interaction.py（interaction_ids 桥）
//
// 对应 Python 代码：jiuwenswarm/common/schema/
package schema
