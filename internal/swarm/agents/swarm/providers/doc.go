// Package providers 提供 swarm 平台能力 provider（config 声明的 rails/tools/subagents
// 的构造函数），经 harness provider 注册表把 DeepAgentSpec 声明物化为活实例。
//
// 每个 provider 是 `factory(params, context) -> rail|list|nil`，由构建期以
// 每成员 SwarmBuildContext 调用；返回 nil/空列表表示「该成员跳过此 rail」
// （config 门控）。provider 优先于同名类注册。
//
// 对应 Python 代码：jiuwenswarm/agents/swarm/providers/
// 注册入口：registry.go RegisterSwarmProviders（对齐 registry.py register_swarm_providers）
//
// 文件目录：
//
//	providers/
//	├── doc.go               # 包文档
//	├── member_rails.go      # 15 个成员 rail 工厂（member_rails.py）
//	├── code_rails.go        # code profile 12 个 rail 工厂（code_rails.py）
//	├── evolution_rails.go   # 技能演进三 rail 子类（evolution_rails.py）
//	├── code_subagents.go    # 四个子代理工厂（code_subagents.py）
//	├── runtime_tools.go     # 组织/cron/send_file/session_messaging 工具（runtime_tools.py）
//	├── tools.go             # ~20 个工具工厂 + 可见性过滤（tools.py）
//	├── skills.go            # 成员技能可见性（skills.py）
//	├── helpers.go           # provider 共享助手（spec 解析/工具构建公共段）
//	├── helpers_evolution.go # evolution rail 的 map 形参取值助手
//	├── design_rails.go      # designer 三 rail 壳 + designer 图工具壳
//	│                         （design_rails.py + designer_tools.py，基座缝 F4）
//	└── builtin_rails.go # response_prompt/stream_event 等包装（builtin_rails.py）
//
// 上下文承载（2026-12-04 叶包迁移，替代原偏差 D-15.16f-view）：Python
// providers 直接 import 父包的 SwarmBuildContext；Go 侧 SwarmBuildContext
// 已挪入 buildctx 叶包，本包直接使用具体类型（访问器接口已删）。
package providers
