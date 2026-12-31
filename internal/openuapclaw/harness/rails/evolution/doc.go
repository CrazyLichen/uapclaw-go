// Package evolution 提供技能演化轨道（Evolution Rail）的共享契约类型、
// 审批事件构建函数、审批运行时以及 EvolutionRail 基类和 TrajectoryRail。
// 本包实现了 9.24 的 P1 契约层、P2（EvolutionRail 基类 + TrajectoryRail）
// P3（SkillEvolutionRail 单 Agent 技能演进护栏）和 P4（TeamSkillEvolutionRail 团队技能演进护栏），
// P5（DeepAdapter 集成）和 P6（ContextEvolutionRail 上下文演化轨道：记忆检索注入 + 自动轨迹总结）已完成。
// 核心功能：
//   - 契约类型：EvolutionHostEventMeta / EvolutionSnapshot / EvolutionRequestResult / SimplifyRequestResult
//   - 审批接口：ApprovalManager 窄接口（ExperienceManager 隐式满足）
//   - 审批事件：BuildSkillApprovalEvent / BuildSimplifyApprovalEvent / BuildTeamSkillApprovalEventFromRecords
//   - 审批运行时：EvolutionApprovalRuntime（查找/批准/拒绝/路由）
//   - EvolutionRail 基类：嵌入 DeepAgentRail，4 个 final 回调自动完成轨迹收集，10 个扩展点通过 EvolutionExtension 接口实现多态分派
//   - TrajectoryRail：纯轨迹收集轨道，使用 noOpExtension，不触发任何演化逻辑
//   - SkillEvolutionRail：单 Agent 技能演进护栏（Priority=80），信号检测→技能归属→经验生成→评分→暂存审批→应用更新
//   - TeamSkillEvolutionRail：团队技能演进护栏（Priority=80），团队任务完成→聚合团队轨迹→TeamSignalDetector→暂存审批→应用更新
//   - ContextEvolutionRail：上下文演化轨道（Priority=50），BeforeTaskIteration 检索记忆注入系统提示词，AfterTaskIteration 恢复提示词+标注memoriesUsed+自动总结轨迹
//   - TeamContextEvolutionRail：团队双层记忆轨道（Priority=50），并发检索个人/共享库合并注入、个人库写轨迹+交接洞察缓冲、leader 独占共享库合成
//   - 辅助函数：消息/工具/角色规范化、token 字段分离等
//
// 文件目录：
//
//	evolution/
//	├── doc.go                           # 包文档
//	├── contracts.go                     # 契约类型 + ApprovalManager 接口
//	├── approval_events.go               # 审批事件构建函数（7 导出 + 1 非导出）
//	├── approval_runtime.go              # EvolutionApprovalRuntime 结构体 + 4 方法
//	├── extension.go                     # EvolutionExtension 接口（10 方法）+ executionIncrementRecorder 可选接口 + noOpExtension 默认实现 + EvolutionTriggerPoint 枚举
//	├── evolution_rail.go                # EvolutionRail 基类 + 构造选项 + 回调注册 + drainForHook（quality gate/missing_required_span/recordExecutionIncrement）+ 异步演化
//	├── rail_scope.go                    # scope 窗口/订阅机械（订阅创建/退订 + mergeIncrement 窗口合并 + drainForHook 增量源=processor.Drain，22.8 采集面回收）
//	├── context_evolution_rail.go        # ContextEvolutionRail 上下文演化轨道（Priority=50+记忆注入+自动总结）
//	├── team_context_evolution_rail.go   # TeamContextEvolutionRail 双层团队记忆轨道 + TeamInsightBuffer（Python 1:1）
//	├── context_evolve_rail.go           # ContextEvolveRail 算法无关语境演进 rail（读注入/写演进/单写者/并发状态）
//	├── metis_context_evolve_rail.go     # MetisContextEvolveRail Metis 任务记忆装配（Manager 选择+Metis 演进）
//	├── trajectory_rail.go               # TrajectoryRail 同步执行轨迹归档轨道（Priority=10，accumulator+身份去重+AfterInvoke 至多一次落盘）
//	├── skill_evolution_rail.go          # SkillEvolutionRail 单 Agent 技能演进护栏（Priority=80）+ Sharing 集成
//	├── team_skill_evolution_rail.go     # TeamSkillEvolutionRail 团队技能演进护栏（Priority=80）+ Slash 命令集成
//	├── ttse_rail.go                     # TTSERail FACT/TIP 双轨自演进 rail（ttse_rail.py 1:1，非 dream 面；24.5b）
//	├── evolution_interrupt_rail.go      # EvolutionInterruptRail 演进工具审批中断（priority 89，evolve/simplify 映射）
//	├── external_evolution.go            # 外部生产者驱动演进入口（F_62 评审半区）+ ExternalProposalOwner 外部提案归属面
//	├── member_skill_workspace.go        # 成员 Skill copy-on-write 助手（member_skill_workspace.py 1:1）
//	├── member_skill_evolution_rail.go   # MemberSkillEvolutionRail 成员域演进 rail（member_skill_evolution_rail.py 1:1，组合转发偏差 D-15.24c-2）
//	├── review/                          # 审查子包：runtime（scope 生命周期）+ result_schema + subagent_prompt（审查子 agent 常量段）
//	├── reviewsubagent/                  # 审查子 agent 装配半区（subagent.py 1:1；D-15.24c-1 下沉叶包消环）
//	├── symphony_execution_fragments.go  # 16.7 执行片段投影（symphony_execution_fragments.py 1:1）
//	├── symphony_edge_evidence.go        # 16.7 边候选构建（symphony_edge_evidence.py 1:1：计划边 exclusive prior/观测顺序/中断续跑）
//	├── symphony_execution_graph.go      # 16.7 JGF 执行图组装 + fail-closed 信封校验（symphony_execution_graph.py 1:1）
//	├── symphony_edge_evaluator.go       # 16.7 LLM 边判决（symphony_edge_evaluator.py 1:1：有界请求/严格解析/fail-closed）
//	├── symphony_graph_evolution_rail.go # 16.7 执行图捕获 rail 主体（symphony_graph_evolution_rail.py 1:1；D-16.7-2 承载形态）
//	├── symphony_edge_summaries.go       # 16.7 端点摘要/脱敏/部分 JSON 恢复（rail.py 1461-2221 段）
//	├── symphony_rail_context.go         # 16.7 回调上下文访问器（D-16.7-2 适配层）
//	├── helpers.go                       # 辅助函数：splitResponseTokenFields / normalizeSkillNames / normalizeMemberRole 等
//	├── commands.go                      # Host 侧演进命令 prompt builders（/evolve 系 slash 命令的一次性提示词）
//	├── configuration.go                 # 技能演进 rail 的 configure / unconfigure 装配 API
//	├── member_skill_lock_unix.go        # acquireFileLockDefault 成员拷贝互斥文件锁（syscall.Flock 独占）
//	├── member_skill_lock_windows.go     # acquireFileLockDefault Windows 侧进程内互斥降级实现（无 flock；
//	├── span_helpers.go                  # rails 的 span 模型读面助手（25.2b，12-04 迁移）
//	├── submission_adapter.go            # ──────────────────────────── 结构体 ────────────────────────────
//	└── symphony_evaluation_cases.go     # 从 16.7 rail 的 prepared 输入投影评估轨迹（Go-only，D-16.10-8）
//
// 对应 Python 代码：openjiuwen/harness/rails/evolution/
package evolution
