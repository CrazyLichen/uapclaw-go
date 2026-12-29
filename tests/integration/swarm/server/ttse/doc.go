//go:build integration

// Package ttse_itest 提供 TTSE rail 跨子系统端到端集成用例。
//
// 覆盖：DeepAdapter 装配（UpdateAgentRails/ResolveTTSERail）→ TTSERail →
// ttse 引擎 → AgentManager 会话查找 → diagnosis.TriggerTtseInduction 真 rail 链。
//
// 文件目录：
//
//	ttse/
//	├── doc.go                     # 包文档
//	└── ttse_rail_itest_test.go    # 装配/读路径/诊断触发跨子系统集成
package ttse_itest
