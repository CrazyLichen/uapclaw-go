// Package server 提供 Agent 核心服务，对齐 Python AgentWebSocketServer，适配单进程 ChannelTransport 模式。
// 从 transport.AgentTransport.Recv() 消费 E2AEnvelope，每个请求独立 goroutine 处理。
// 流式任务通过 sessionStreamTasks 追踪，支持按会话取消。
// 主分发逻辑在 handleMessage 中，按 ReqMethod switch 分发到具体 handler；
// chat 轮次编排（unary/stream/cancel）经由 runtime.AgentRuntime 执行。
// 文件目录：
//
//	server/
//	├── doc.go                          # 包文档
//	├── agent_server.go                 # AgentServer 结构体、生命周期、消费循环、流式任务管理
//	├── handle_message.go               # 主分发逻辑：handleMessage + 响应/片段写出（writeResponse/writeChunk/writeErrorResponse）
//	├── handle_trajectory.go            # 22.7：trajectory.* 读请求的 AgentServer 分发（TrajectoryHost 薄层）
//	├── handle_diagnosis.go             # 22.9：diagnosis.* 请求的 AgentServer 分发（DiagnosisHost 薄层）
//	├── handle_chat.go                  # chat 入口：handleUnary(+Impl)/handleStream(+Impl)/handleCancel/sendRuntimeEvent
//	├── keepalive.go                    # StreamKeepalive 流式心跳（Start/NotifyActivity/SignalStop/Stop）
//	├── handle_session_plan.go          # session.plan_status 只读查询（live 优先、metadata 兜底）
//	├── handle_session.go               # Session 管理 handler（list/create/delete/rename/switch/rewind/fork）
//	├── handle_lifecycle.go             # lifecycle method 独占分发（session.archive 族/project.lifecycle/cron.sessions.delete）
//	├── handle_session_metadata.go      # session.get_metadata（元数据直读 + 邮箱队列状态补充）
//	├── handle_session_message.go       # session.message.continue_queued（目标用户显式继续排队消息）
//	├── handle_session_rebind.go        # session.rebind_project（TUI 切换目录时重绑会话所属项目）
//	├── handle_project.go               # project.create/rename/pin/remove/restore 执行平面 handler（27.6）
//	├── handle_project_git.go           # project.git.* 执行平面 handler（status/probe/init/分支/commit/push/diff/turn diff/discard/redo，27.6）
//	├── archive_wiring.go               # archive.Service 装配（11 注入缝 adapter + StartRecovery/Close）
//	├── handle_command.go               # Command 系列 handler（add_dir/chrome/compact/context/recap/diff/model/mcp/sandbox/resume/session/status）
//	├── handle_team.go                  # Team handler（delete/snapshot/history_get）
//	├── handle_history.go               # History handler（history_get 非流式/流式、过滤、分页）
//	├── handle_permissions.go           # Permissions handler（tools/rules/approval_overrides 二次分发）
//	├── handle_agents.go                # Agents handler（list/get/create/update/delete/enable/disable/tools_list）
//	├── handle_extensions.go            # Extensions（扩展）+ Hooks（钩子） handler（list/import/delete/toggle/hooks_list）
//	├── handle_harness.go               # Harness（Harness包）+ Schedule（调度） handler（packages/schedule 系列）
//	├── handle_browser.go               # Browser（浏览器） handler（start/runtime_restart）
//	├── handle_config.go                # Config（配置） handler（cache_clear/reload_config）
//	├── handle_initialize.go            # Initialize（初始化）+ ACP handler（initialize/acp_tool_response）
//	├── session_stubs.go                # 会话管理适配器与空实现桩
//	├── session_message_store.go        # SessionMessageStore：跨会话消息信箱 DAO 与状态机（25.6）
//	├── session_message_store_test.go   # 信箱 store 单元测试
//	├── session_message_service.go      # SessionMessageService：编排服务与事件驱动投递 worker（25.6）
//	├── session_message_service_test.go # 编排服务单元测试
//	├── session_message_execute.go      # ExecuteInternalSessionMessage：mailbox 记录的目标会话执行回调（25.6）
//	├── session_message_execute_test.go # 执行回调守卫测试
//	├── handle_proactive.go             # 主动推荐 RPC handler（注入引擎 + 未初始化守卫）
//	├── symphony_graph_ws.go            # 16.11a：symphony.graph_status/graph WS handler 与 SetSymphonyService 注入
//	├── symphony_lifecycle.go           # 16.11a：推送传输适配、Flow 恢复启动与 Symphony 关闭
//	├── handle_recommendation.go        # 推荐面板 RPC（prompt_suggestion_get/event）+ 建议就绪推送
//	├── proactive_host.go               # proactiveHost：MainAgentHost 适配器（依赖倒置给 recommendation）
//	├── adapter/                        # Agent 适配器（Code/Deep/Factory）
//	├── runtime/                        # Agent 运行时（AgentManager/UapClawSwarm）
//	├── session/                        # 会话管理子包（history/metadata/manager/rename/startup）
//	├── agent_turn.go                   # 轨迹轮次身份与 root span 的宿主接线辅助
//	├── handle_equipment_catalog.go     # catalogValueError 分派层 ValueError 语义（BAD_REQUEST）
//	├── handle_kb.go                    # AgentServer kb 分发接线：kb.* 前缀统一走 kbadmin 域（领域三十 30.1；
//	├── handle_mcp.go                   # 本文件对齐 Python handlers/mcp_hub.py 的自定义 MCP 子集（8 个 mcp.* RPC）
//	├── handle_models.go                # 模型目录 web RPC 的十个入口（23.4d，27.4 回填闭环）
//	├── handle_rsi.go                   # AgentServer RSI 分发接线：rsi.* 前缀统一走 RsiAgentServerHandlers
//	├── handle_session_assets.go        # 会话素材注册表（session assets）：每会话命名素材，支持 @name 引用
//	├── handle_videotask.go             # videotaskLogComponent 语音任务 RPC 日志组件
//	├── handle_workflow.go              # diagnosisEventSink runtime.EventSink 的 server 侧适配（writeChunk + 历史
//	├── handle_workspace_files.go       # handleWorkspaceFiles 文件域请求短路分发：先于 agentRuntime.Invoke 承接
//	├── session_messaging_port.go       # 把 *SessionMessageService 适配为 tools.SessionMessagingServicePort
//	└── wire_truncate.go                # historyCollapseEventKeepKeys event 子对象折叠时保留的键
//
// 对应 Python 代码：jiuwenswarm/server/agent_server.py
package server
