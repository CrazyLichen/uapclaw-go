// Package agent_teams 提供生产级团队 Agent 系统。
// agent_teams 是多 Agent 协作的完整应用层，包含：
//   - TeamAgent：可充当 Leader 或 Teammate 的核心编排节点
//   - CoordinationKernel：协调内核（事件总线 + 调度器 + 生命周期）
//   - SpawnManager/RecoveryManager/SessionManager/StreamController：专职 Manager
//   - TeamBackend/Messager/Memory/Workspace：团队基础设施
//
// Python: openjiuwen/agent_teams/
//
// 文件目录：
//
//	agent_teams/
//	├── doc.go               # 包文档
//	├── constants.go         # 保留名常量
//	├── inbound_render.go    # 转发出 inboundtags 子包的六类标签渲染
//	├── inboundtags/         # 六类标签渲染 + 时间渲染（零依赖叶子包）
//	├── tracker/             # TeamContextTracker 团队状态增量宣告 + 任务通知三兄弟
//	├── context.go           # SessionState 委托（定义已迁移至 sessionctx 包）
//	├── i18n.go              # 多语言 i18n 支持
//	├── id_generator.go      # 团队任务前缀 id 生成（async_tool/swarmflow/session_spawn）
//	├── paths.go             # 团队路径工具
//	├── fork.go              # ForkContext fork 上下文抓取与截断（25.5，Python fork.py）
//	├── harness.go           # TeamHarness 团队适配层（9.57）
//	├── agent/               # TeamAgent 核心实现（9.55）
//	├── schema/              # 团队级 Schema 定义（9.55）
//	├── sessionctx/          # 会话上下文状态管理（对齐 Python context.py，独立子包避免循环依赖）
//	│   ├── doc.go               # 包文档
//	│   └── session_state.go     # SessionState/GetSessionID 会话上下文管理
//	├── interaction/         # 外部交互层（9.59b）
//	│   ├── doc.go               # 包文档
//	│   ├── payload.go           # 载荷类型（GodViewMessage/OperatorMessage/HumanAgentMessage/InteractPayload/DeliverResult）
//	│   ├── router.go            # 输入解析器（ParseInteractStr/ParseMention/ResolveTargets/DeliverDirect）
//	│   ├── user_inbox.go        # 用户侧收件箱（UserInbox）
//	│   └── human_agent_inbox.go # Human-Agent 收件箱（HumanAgentInbox + 错误类型）
//	├── fsm/                 # FSM 状态转换表和校验函数（9.65a-1 提取）
//	│   ├── doc.go               # 包文档
//	│   └── transitions.go       # 状态常量 + 转换表 + 校验函数
//	├── memory/              # ⤵️ 回填: 9.64 团队记忆
//	├── messager/            # ⤵️ 回填: 9.65 团队消息总线
//	├── models/              # ⤵️ 回填: 9.64 模型池/分配器
//	├── monitor/             # ⤵️ 回填: 9.67 团队监控
//	├── observability/       # ⤵️ 回填: 9.67 OpenTelemetry
//	├── rails/               # 团队级 Rails（9.68）
//	├── prompts/             # 团队提示词（9.69）
//	├── runtime/             # 团队运行时管理（9.59b）
//	│   ├── doc.go               # 包文档
//	│   ├── gate.go              # InteractGate 并发门控
//	│   ├── pool.go              # ActiveTeam/ActiveTeamInfo/TeamRuntimePool
//	│   └── manager.go           # TeamRuntimeManager（interact 完整 + 生命周期 stub）
//	├── spawn/               # 进程内生成 + 共享资源（9.58）
//	│   ├── doc.go               # 包文档
//	│   ├── handle.go            # SpawnHandle 统一接口
//	│   ├── inprocess_handle.go  # InProcessSpawnHandle
//	│   ├── inprocess_spawn.go   # InProcessSpawn + SpawnableAgent
//	│   └── shared_resources.go  # 进程级全局单例
//	├── team_workspace/      # ⤵️ 回填: 9.66 团队工作空间
//	├── tools/               # ⤵️ 回填: 9.58 团队工具（TeamBackend 等）
//	├── cli/                 # ⤵️ 回填: 9.54 CLI
//	└── fork_compact.go      # — fork 感知的上下文压缩（注入前对旧消息做模型摘要）
//
// 对应 Python 代码：openjiuwen/agent_teams/
package agent_teams
