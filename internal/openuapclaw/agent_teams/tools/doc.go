// Package tools 提供团队工具集。
// 本包定义团队协作所需的核心工具：TeamBackend（团队后端门面）、TeamTaskManager（任务管理器）、TeamMessageManager（消息管理器）。
// 数据模型已迁移到 database 子包（Team/TeamMember/TeamTask/TeamMessageBase），InMemoryTeamDatabase 也迁移到 database 子包。
// TeamBackend 组合 DB + TaskManager + MessageManager + Messager，提供团队级业务门面（30+ 方法）。
// Functional Options 构造模式，独立 RWMutex 仅保护 HITT 缓存，串行文件清理。
// TeamTaskManager 为具体 struct 实现（含 PLAN_MODE + 事件发布），messager 已类型化为 messager.Messager。
// 事件发布改用 events.TypedEvent + events.EventMessageFromEvent，sessionID 从 context 获取（schema.GetSessionID(ctx)）。
// TeamMessageManager 为具体 struct 实现（7 方法薄门面），委托 db.Message() 执行 DAO 操作。
// 文件目录：
//
//	tools/
//	├── doc.go                  # 包文档
//	├── team_tool.go            # TeamTool 团队工具基类 ✅ 9.66
//	├── async_tool_host.go      # 异步工具宿主窄接口 + BuildContext 句柄键（25.1d）
//	├── team_tool_map_result.go # 14 个 TeamTool 子类的 MapResult 方法 ✅ 9.69
//	├── team_tools.go           # BuildTeamTool 等 14 个 TeamTool 子类定义
//	├── team_backend.go         # TeamBackend 门面（30+ 方法 + Functional Options） ✅ 9.65a-4
//	├── task_manager.go         # TeamTaskManager 具体实现（20+ 方法 + 事件发布） ✅ 9.65a-2 + 9.65-1
//	├── message_manager.go      # TeamMessageManager 具体实现（7 方法薄门面） ✅ 9.65a-3
//	└── database/
//	    ├── doc.go                  # 数据库子包文档
//	    ├── config.go               # DatabaseConfig 配置
//	    ├── models.go               # Team + TeamMember + TeamTask + TeamMessageBase 数据模型 + 辅助类型 + 动态表常量
//	    ├── database.go             # TeamDatabase 门面接口 + TeamDao/MemberDao/TaskDao/MessageDao DAO 接口
//	    ├── fsm.go                  # FSM 状态转换表 + 校验函数
//	    ├── engine.go               # GetCurrentTime / SanitizeSessionIDForTable 工具函数
//	    ├── sql_engine.go           # SqlTeamDatabase 门面 + newGormDB + DDL 建表/删表 + 清理 + WithTx
//	    ├── memory_impl.go          # InMemoryTeamDatabase 单体实现（含 TaskDao + MessageDao）
//	    ├── sql_team_dao.go         # SQLTeamDao（5 方法，静态表 team_info）
//	    ├── sql_member_dao.go       # SQLMemberDao（8 方法，含 CAS，静态表 team_member）
//	    ├── sql_task_dao.go         # SQLTaskDao（18 方法 + 5 辅助函数 + 环检测，动态表 team_task_{suffix}）
//	    ├── sql_message_dao.go      # SQLMessageDao（7 方法，含重试 + watermark，动态表 team_message_{suffix}）
//	    ├── external_seam.go        # 外部 CLI 翻译面注入缝：Python lazy import 的 Go 等价物
//	    ├── spawn_expert.go         # Python 源：openjiuwen/agent_teams/tools/tool_expert.py（续段 1:1）
//	    ├── tool_expert.go          # Python 源：openjiuwen/agent_teams/tools/tool_expert.py（1110 行 1:1）
//	    └── tool_member.go          # Python 源：openjiuwen/agent_teams/tools/tool_member.py（scoped 段 1:1）
//
// 对应 Python 代码：openjiuwen/agent_teams/tools/
package tools
