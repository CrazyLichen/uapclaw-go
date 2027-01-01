//go:build integration

// Package ttse_itest 提供 TTSE rail 跨子系统端到端集成用例。
//
// 覆盖：DeepAdapter 装配（UpdateAgentRails/ResolveTTSERail）→ TTSERail →
// ttse 引擎 → AgentManager 会话查找 → diagnosis.TriggerTtseInduction 真 rail 链 →
// DiagnosisHost 生产装配（detected host → service → trigger → rail）。
//
// 文件目录：
//
//	ttse/
//	├── doc.go                               # 包文档
//	├── ttse_rail_itest_test.go              # 装配/读路径/诊断触发/host 全链跨子系统集成
//	└── real_service_realllm_e2e_test.go     # 真实 uapclaw 服务 + 真实 LLM 端到端（integration && llm）
package ttse_itest
