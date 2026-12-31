// Package session_usage 提供会话 token 用量记账面（record 函数 + 子代理 rail）。
//
// 对应 Python 代码：jiuwenswarm/agents/harness/common/rails/session_token_usage_rail.py（200 行）。
// 记账落库面（SessionTokenUsageLedger）在 internal/swarm/server/runtime/session/session_token_usage.go（2026-12-30 server/session → server/runtime/session 目录对齐 Python）。
// 偏差 D-14（24.14b spec §6）：Python 单文件位于 harness/common/rails；Go 落独立
// 叶包以破 commrails↔harness 包环（commrails/tools 反向依赖 harness），record 函数
// 与 rail 同包保持归属一致。
//
// 文件目录：
//
//	session_usage/
//	├── doc.go                # 包文档
//	├── session_usage.go      # 记账函数（RecordModelTokenUsage）+ 子代理 rail（SessionTokenUsageRail）
//	└── session_usage_test.go # 单测
package session_usage
