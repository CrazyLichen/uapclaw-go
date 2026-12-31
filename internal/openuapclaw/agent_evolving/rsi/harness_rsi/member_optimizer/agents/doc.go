// Package agents 提供 MemberOptimizer DeepAgent 的装配与结构化输出助手。
//
// 对齐 Python openjiuwen/rsi/harness_rsi/member_optimizer/agents/（17.4c1 落
// profiles/output/prompts embed 与 factory；planner/executor/repair 工厂依赖的
// 执行细节随 17.4c2/c3 消费方落地）。
//
// 文件目录：
//
//	agents/
//	├── doc.go      # 包文档
//	├── embed.go    # prompts/*.md go:embed
//	├── factory.go  # 模型载入与 agent 工厂
//	├── output.go   # 结构化输出解析与重试循环
//	├── profiles.go # 五类 agent 档案
//	├── prompts/    # 提示词模板（逐字复制 Python agents/prompts/）
//	└── rails.go    # 提供 MemberOptimizer agent 的护栏装配与作用域文件工具
//
// 对应 Python 代码：openjiuwen/rsi/harness_rsi/member_optimizer/agents/
package agents
