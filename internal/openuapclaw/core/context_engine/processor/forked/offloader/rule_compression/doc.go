// Package rulecompression 提供消息级确定性规则压缩（offloader 的规则压缩半区）。
//
// 按内容类型（diff/HTML/JSON·CSV/日志/搜索结果/源文件/纯文本）路由到
// 对应压缩器，超预算时降级 head/tail 截断；相关性词项（query_terms）用于
// 搜索与源文件压缩时保留命中行。管线入口为 RuleCompressionPipeline。
//
// 文件目录：
//
//	rule_compression/
//	├── doc.go                       # 包文档
//	├── types.go                     # ContentType/RuleContext/RuleCompressionResult
//	├── common.go                    # 计数/阈值/文件路径判定/显示前缀剥离
//	├── query_terms.go               # 相关性词项抽取
//	├── pipeline.go                  # RuleCompressionPipeline 固定预算压缩管线
//	├── router.go                    # RuleContentRouter 按内容类型路由
//	├── diff_compressor.go           # diff hunk 压缩器
//	├── html_compressor.go           # HTML 结构化抽取压缩器
//	├── json_array_compressor.go     # 纯文本/源文件压缩器（JSON·CSV 数组）
//	├── log_compressor.go            # 日志行压缩器
//	└── search_results_compressor.go # 搜索结果匹配行压缩器
//
// 对应 Python 代码：openjiuwen/core/context_engine/processor/forked/offloader/rule_compression/
package rulecompression
