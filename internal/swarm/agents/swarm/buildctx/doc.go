// Package buildctx 提供平台侧（jiuwenswarm 对应层）的 provider 组装运行时。
//
// SwarmBuildContext 是 provider 化团队组装的运行时构建载体：承载能力
// provider 构建期所需的平台活句柄。它扩展 openjiuwen 的 BuildContext，
// 使 setup_agent 能经 derive() 填充 per-member 视图（member_name / role /
// workspace / member_card_id），平台则挂载 per-team / per-process 句柄。
//
// 它刻意不持有父 DeepAgent：团队成员完全从共享配置源（config.yaml）加
// provider 名引用组装，不继承任何预构建的单 agent。
//
// 文件目录：
//
//	buildctx/
//	├── doc.go      # 包文档
//	└── context.go  # SwarmBuildContext 平台子类 + seed 往返 + heartbeat 单槽
//
// 对应 Python 代码：jiuwenswarm/agents/swarm/
package buildctx
