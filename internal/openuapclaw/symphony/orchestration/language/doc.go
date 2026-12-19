// Package language 提供用户可见 Symphony 编排输出的语言助手。
//
// 16.6a 批一从 orchestration 根包下沉为子包（语言层偏差 D-16.6a-10：
// planning 子包需消费本模块而 Go 禁止子包反向导入根包，循 16.3 model.py →
// orchestration/model/ 子包先例；Python 真相源仍为 orchestration/language.py）。
//
// 文件目录：
//
//	language/
//	├── doc.go           # 包文档
//	└── language.go     # cn/en 归一 + 输出语言指令 + 标题 fallback（language.py）
//
// 对应 Python 代码：openjiuwen/symphony/orchestration/language.py
package language
