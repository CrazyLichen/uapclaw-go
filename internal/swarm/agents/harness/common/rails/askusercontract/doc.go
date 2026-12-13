// Package askusercontract 提供结构化 ask_user 交互的共享有界契约。
//
// root_ask_user 的 questions 数量校验、root_context 的意图轮次校验等
// 多个 rail 共用同一上限与数据形状，收口在本叶包避免重复声明。
//
// 文件目录：
//
//	askusercontract/
//	├── doc.go                # 包文档
//	└── ask_user_contract.go  # MaxStructuredQuestions 上限常量
//
// 对应 Python 代码：jiuwenswarm/agents/harness/common/rails/ask_user_contract.py
// （一文件一包，23.8d 叶子包拆分）
package askusercontract
