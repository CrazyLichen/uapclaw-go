// Package swarm 提供 swarm 平台侧团队成员 spec 的装配与注册。
//
// 成员的 rails、tools 与 sub-agents 全部以 RailSpec / BuiltinToolSpec /
// SubAgentSpec 声明（引用 swarm.* provider，常量经 registry.go），从 config
// 源与成员角色派生；刻意不依赖任何 DeepAgent 实例——只依赖 config map 与
// provider 注册名。build_member_deep_agent_spec 把这些声明折到基础
// DeepAgentSpec 上，由 openjiuwen 从合并后的 spec 构建成员；两个 profile：
//   - team：聊天团队 profile（common rails + base tools）
//   - code.team / team.plan.code：code profile（swarm.code_* rails、code
//     子代理、code system prompt），同样纯声明式
//
// build_reviewer_deep_agent_spec 把装配好的 teammate spec 收窄成一次性
// reviewer 的基座（TeamAgentSpec.reviewer_agent）。
//
// 文件目录：
//
//	swarm/
//	├── doc.go           # 包文档
//	├── assembly.go      # enrich seed 生产段接线（15.16c）
//	├── config_specs.go  # 成员 config 来源能力装配（config_specs.py 1:1）
//	└── registry.go      # swarm.* 注册名常量层 + 种子工厂覆盖注册缝（15.16c）
//
// 对应 Python 代码：jiuwenswarm/agents/swarm/（config_specs.py + assembly.py）
package swarm
