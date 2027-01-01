// Package team 提供应用层 TeamManager，管理每个 channel 下的 TeamAgent 运行时。
// 对齐 Python: jiuwenswarm/agents/harness/team/team_manager.py
//
// TeamManager 是应用层封装，负责：
//   - channel_id 索引和全局实例管理
//   - session 活跃状态管理（active/pending）
//   - TeamAgent 创建/销毁/生命周期
//   - Rail/技能注册与热更新
//   - 流任务和监控管理
//   - 分布式 hooks 附加
//
// 核心层 TeamRuntimeManager（agent_teams/runtime）负责 Pool/interact/activate，
// TeamManager 通过间接调用来完成实际操作。
// Go 与 Python 的差异：
//   - 全局索引：Python 用 _team_managers dict，Go 用 sync.RWMutex 保护
//   - 流任务：Python 用 asyncio.Task，Go 用 context.CancelFunc
//   - Runner 桥接：Python 有 TeamManager→Runner→TeamRuntimeManager 三层，
//     Go 省略 Runner 层，TeamManager 直接调 TeamRuntimeManager
//   - session_id 传参：Python 用 contextvars 隐式传播，Go 显式传参
//   - 运行时回调：Python 的 _broadcast_event / configure_code_team_member_agent
//     均为模块级可直接引用的函数；Go 因 team→adapter 循环依赖，改由 adapter 包
//     init 时调 RegisterTeamCallbackDefaults 注册包级默认值，NewTeamManager
//     创建实例时继承，实例字段此后只读。
//
// 文件目录：
//
//	team/
//	├── doc.go                            # 包文档
//	├── bootstrap.go                      # Team 运行期引导（安装专家目录，对齐 Python bootstrap.py）
//	├── config_loader.go                  # Team 配置加载与规格构建
//	├── distributed_runtime.go            # 分布式运行时纯函数（模式判定/传输标准化/PG 编排）
//	├── event_types.go                    # TeamEventCategory / TeamEventType 前端事件类型枚举
//	├── exceptions.go                     # Team 异常类型（TeamError + 7 子类）
//	├── member_skill_toolkit_rail.go      # 成员技能工具 rail
//	├── monitor_handler.go                # TeamMonitorHandler 事件收集、转换和广播
//	├── remote_member_shutdown_cleanup.go # 分布式全员 shutdown 后延迟清理 session runtime
//	├── runtime_inheritance.go            # 成员运行时继承（rails 构造/能力过滤/模型解析）
//	├── team_manager.go                   # TeamManager 结构体 + 全局索引 + 访问器
//	├── team_manager_distributed.go       # 分布式 hooks
//	├── team_manager_lifecycle.go         # 生命周期方法
//	├── team_manager_interact.go          # interact 路由
//	├── team_manager_monitor.go           # 监控/流
//	├── team_manager_skill.go             # 技能管理
//	├── team_manager_spec.go              # Spec 构建
//	├── team_observability.go             # 团队观测 provider demand 同步（16.11b）
//	├── workspace_report_path_rail.go     # 工作区产物路径提示 rail
//	├── evolution_rails_wiring.go         # —— evolution rail 的 TeamManager 注册缝（team 包内实现）
//	├── external_cli_prepare.go           # 本文件移植团队装配前的外部 CLI agent 预处理
//	└── team_manager_round_state.go       # R-7 回填（25.2）：TeamManager 四桩方法真实现
//
// 对应 Python 代码：jiwenswarm/agents/harness/team/team_manager.py
package team
