// Package harness 提供深度 Agent（DeepAgent）的核心编排能力，
// 包括双层 Agent 架构、热重配置、选择性 Rail 路由、任务循环控制等。
// DeepAgent 是外层编排 Agent，内层包装 ReActAgent 执行 Think-Act-Observe 循环。
// 外层负责：配置热重载、Rail 注册与选择性路由、任务循环驱动、
// 子 Agent 创建与调度、上下文引擎代理、会话状态管理。
// 文件目录：
//
//	harness/
//	├── doc.go                      # 包文档
//	├── deep_agent.go               # DeepAgent 结构体及全部方法实现（含会话级交互监督器：相位机/单输出租约/双队列调度）
//	├── modalityprobe/              # 图像模态探测子包（Python: image_modality_probe.py，23.7 方案 B）
//	├── subagent_lifecycle/         # 子代理任务资源生命周期钩子与 KVC 接缝（Python: subagent_lifecycle.py）
//	├── factory.go                  # CreateDeepAgent 工厂函数及辅助函数
//	├── factory_parts.go            # DeepAgentParts 解析与应用（Resolve/Apply）
//	├── resolve_spec_parts.go       # DeepAgentSpec → parts（转调 ResolveDeepAgentParts）
//	├── resolve_spec_helpers.go     # spec 解析助手（buildCtx 衍生 / rails 展平 / 模型构造）
//	├── resolve_spec_sysop.go       # sys_operation 与 subagents 解析
//	├── extension_binder.go         # 插件/模板扩展热绑定（15.15：六类绑定+回滚+逆序卸载）
//	├── research_agent_factory.go   # CreateResearchAgent 工厂函数（9.25）
//	├── browser_agent_factory.go    # CreateBrowserAgent 工厂函数（9.26）
//	├── code_agent_factory.go       # CreateCodeAgent 工厂函数（9.27）
//	├── plan_agent_factory.go       # CreatePlanAgent 工厂函数（9.28）
//	├── explore_agent_factory.go    # CreateExploreAgent 工厂函数（9.30）
//	├── registry.go                 # HarnessConfig 注册表、发现机制与 Load 创建
//	├── deep_agent_team_identity.go # 团队成员观测身份（22.3 W3）
//	└── invocation_log.go           # 调用日志作用域接线（17.4b2 增强件）
//
// 对应 Python 代码：openjiuwen/harness/deep_agent.py、openjiuwen/harness/factory.py、
// openjiuwen/harness/subagents/research_agent.py、openjiuwen/harness/harness_config/registry.py
package harness
