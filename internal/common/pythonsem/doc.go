// Package pythonsem 提供复刻 Python 动态类型语义的公共助手函数。
//
// 背景：Go 对齐 Python 上游时，大量校验/比较/错误消息依赖 Python 的动态行为——
// bool 先于 int 的类型判定、跨类型数值相等（1 == 1.0）、repr 的展示格式
// （True/None/单引号字符串/整值 float 带 .0）等。这些助手此前散落为各对齐包的
// 私有实现（member_optimizer/py_helpers.go、foundation/llm/routing/failures.go、
// intellirouter/router/reliable_router.go、improver_evolution/python_semantics.go），
// 且个别实现语义有偏差（如 %f 截断的 float repr 丢失精度）。本包以 Python 语义
// 正确的规范实现收口，供各对齐包统一引用。
//
// 文件目录：
//
//	pythonsem/
//	├── doc.go            # 包文档
//	├── helpers.go        # 全部 Python 语义助手
//	├── literal_format.go # 复刻 str.format 的字面花括号模板填充（{{}}→{}，
//	└── mtrand.go         # 复刻 CPython random 模块的 Mersenne Twister 伪随机数生成器
//
// 对应 Python 代码：无独立对应物（语言级语义适配层）。
package pythonsem
