// Package rewardstage 实现 Reward 阶段：payload 校验、Reward 结果转换与
// Reward agent 装配面。
//
// Reward 引擎本体（openjiuwen/agent_evolving/reward/，从用户请求写可核验
// 判定项、实际运行交付物取证、逐条判定并在代码中算分）不在 22.10 范围
// （缺口挂账 plan 22.10a）：本包交付自包含面 + RewardEngine 窄接口，
// 引擎缺位时 RunReward 以桩失败回落（Python Reward 失败降级路径等价）。
//
// 文件目录：
//
//	reward_stage/
//	├── doc.go             # 包文档
//	├── reward_schema.go   # attribution.reward.v1 值对象与校验
//	├── reward_adapter.go  # Reward 包结果转换与 run_reward 编排
//	└── reward_agent.go   # Reward agent 提交门/工具/rail 装配
//
// 对应 Python 代码：openjiuwen/agent_evolving/attribution/reward_stage/
package rewardstage
