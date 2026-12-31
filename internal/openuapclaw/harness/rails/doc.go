// Package rails 提供 DeepAgent 扩展 Rail 实现。
// 在 single_agent/rail 基础上增加：
//   - DeepAgentRail 基类：扩展 AgentRail，增加 workspace/sys_operation 和 task-iteration hooks
//   - ProgressiveToolRail：渐进式工具权限 Rail
//   - ModelAnomalyDetectionRail：模型异常检测 Rail（退化重复输出/流帧超时/瞬时失败重试 + 连续相同工具调用压缩与 bailout）
//   - ToolCallResilienceRail：工具调用可重试失败重试 Rail（非幂等跳过/传输超时三次预算，priority 70）
//   - TaskCompletionRail：任务完成检测 Rail（注入完成信号提示、检测 promise 标签、通知 LoopCoordinator 停止循环）
//   - TaskPlanningRail：任务规划 Rail（注册 todo 工具、按 inject_prompt 决定是否注入规划节、模型切换、进度提醒、token 统计、Todo↔TaskPlan 同步）
//   - AgentModeRail：三层防御式 plan 模式约束 Rail（模式切换工具注册、plan 指引走历史附件、白名单+路径校验拦截、task_tool 动态注册）
//   - HeartbeatRail：心跳护栏 Rail（心跳运行时注入 HEARTBEAT.md 内容到系统提示词，非心跳运行时静默跳过）
//   - McpRail：MCP 资源浏览工具注册 Rail（注册 ListMcpResources/ReadMcpResource 到 ResourceMgr + AbilityManager）
//   - SysOperationRail：系统操作护栏 Rail（注册文件系统、Shell 和代码工具到 ResourceMgr + AbilityManager）
//   - interrupt 子包：中断-恢复（HITL）Rail 实现（BaseInterruptRail/AskUserRail/ConfirmInterruptRail）
//   - context_engineer 子包：上下文引擎护栏（ContextProcessorRail/ContextAssembleRail）
//   - subagent 子包：子代理委派和验证约束（SubagentRail/VerificationRail/VerificationContractRail）
//   - memory 子包：编程记忆和通用记忆护栏（CodingMemoryRail/MemoryRail）
//
// 文件目录：
//
//	rails/              # Rail 实现
//	├── doc.go                         # 包文档
//	├── base.go                        # DeepAgentRail 基类 + DeepAgentRailProvider 接口
//	├── sys_operation.go               # SysOperationRail 系统操作工具注册（Init/Uninit + 幂等注册）
//	├── progressive.go                 # ProgressiveToolRail 延迟工具目录（exposure 策略 + BM25 检索 + tool_search/tool_call + 目录附件）
//	├── task_completion.go             # TaskCompletionRail 任务完成检测
//	├── model_anomaly.go               # ModelAnomalyDetectionRail 模型异常检测（重复输出/瞬时失败/工具循环压缩，priority 70）
//	├── tool_call_resilience_rail.go   # ToolCallResilienceRail 工具调用可重试失败重试（priority 70）
//	├── task_planning.go               # TaskPlanningRail 任务规划（7个钩子）
//	├── agent_mode.go                  # AgentModeRail plan 模式约束（3个钩子）
//	├── heartbeat.go                   # HeartbeatRail 心跳护栏（3个钩子）
//	├── mcp_rail.go                    # McpRail MCP 资源浏览工具注册（2个钩子：Init/Uninit）
//	├── process_cli_iteration_limit.go # ProcessCliIterationLimitRail 迭代上限护栏（按事件分档优先级，20.2 R-11）
//	├── interrupt/                     # 中断-恢复（HITL）Rail 子包
//	│   ├── doc.go                         # 包文档
//	│   ├── interrupt_base.go              # BaseInterruptRail + 决策类型
//	│   ├── ask_user_rail.go               # AskUserRail + AskUserPayload/AskUserRequest
//	│   ├── confirm_rail.go                # ConfirmInterruptRail + ConfirmPayload/ConfirmRequest
//	│   └── helpers.go                     # 中断辅助工具函数
//	├── context_engineer/              # 上下文引擎护栏子包
//	    ├── doc.go                         # 包文档
//	    ├── merge_config.go                # 反射配置合并工具
//	    ├── refresh_task_state.go          # 任务状态刷新
//	    ├── fix_incomplete_tool_context.go # 不完整工具上下文修复
//	    ├── context_processor_rail.go      # ContextProcessorRail 实现
//	    └── context_assemble_rail.go       # ContextAssembleRail 实现
//	├── subagent/                      # 子代理委派和验证约束 Rail 子包
//	    ├── doc.go                         # 包文档
//	    ├── subagent_rail.go               # SubagentRail 子代理委派 Rail
//	    ├── verification_rail.go           # VerificationRail 验证代理约束 Rail
//	    └── verification_contract_rail.go  # VerificationContractRail 验证门控契约 Rail
//	└── memory/                        # 记忆护栏子包
//	    ├── doc.go                         # 包文档
//	    ├── coding_memory_rail.go          # CodingMemoryRail 编程记忆护栏（自动召回 + 互斥注入 + 数据隔离）
//	    └── memory_rail.go                 # MemoryRail 通用记忆护栏（工具注册 + 提示词注入 + 管理器初始化）
//	├── skills/                        # 技能使用护栏子包
//	    ├── doc.go                         # 包文档
//	    ├── skill_use_rail.go              # SkillUseRail 技能使用护栏（提示词注入 + 工具注册）
//	    └── multimodal.go                  # 本文件为 harness rails 共享的原生图片输入策略助手
//
// 对应 Python 代码：openjiuwen/harness/rails/
package rails
