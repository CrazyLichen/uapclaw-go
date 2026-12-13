// Package core 团队可靠性数据层（25.1g）：异常模型、配置、统一信号流与
// 滑动窗口计数。
//
// 配置挂 TeamAgentSpec.reliability，enabled 默认 False（既有团队零影响）；
// 每团队一份配置，成员级阈值覆写为后续扩展。
//
// 文件目录：
//
//	core/
//	├── doc.go      # 包文档
//	├── anomaly.go # Anomaly detector 判定出的待处置异常
//	├── config.go  # ReliabilityConfig 各检测器阈值配置
//	├── signals.go # Signal 成员执行生命周期统一信号
//	└── window.go  # 滑动窗口计数与稳定调用哈希
//
// 对应 Python 代码：openjiuwen/agent_teams/reliability/
// （anomaly.py / config.py / signals.py / window.py）
package core
