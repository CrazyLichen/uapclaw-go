// Package rootcontext 提供单次权限决策的紧凑 root-only 权威上下文。
//
// 本包定义"用户到底想干什么"这一背景的结构化载体：意图轮次
// （RootIntentTurn）、决策上下文（RootDecisionContext）、以及从宿主消息里
// 提取用户原文的辅助函数。该上下文有两个用途：
//  1. 冻结在权限卡里，用户回答后随卡解冻，保证 rail 看到的是"用户看到那张卡时"的背景；
//  2. 投影成意图视图交给审查模型，作为判断"这个操作是否违反用户意图"的依据。
//
// 文件目录：
//
//	rootcontext/
//	├── doc.go           # 包文档
//	└── root_context.go  # RootIntentTurn/RootDecisionContext 结构与提取助手
//
// 对应 Python 代码：jiuwenswarm/agents/harness/common/rails/permissions/root_context.py（528 行）
package rootcontext
