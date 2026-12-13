// Package offloader 提供 forked 消息卸载器（确定性规则压缩优先 + head/tail 预览兜底）。
//
// 对应 Python 代码：openjiuwen/core/context_engine/processor/forked/offloader/message_offloader.py（714 行）
//
// 文件目录：
//
//	offloader/
//	├── doc.go                  # 包文档
//	└── message_offloader.go   # MessageSummaryOffloader（forked 版）
package offloader
