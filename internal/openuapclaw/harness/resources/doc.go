// Package resources 存储 harness 层的静态资源文件。
// 本包通过 go:embed 嵌入 YAML 等资源，供 security 等子包在运行时加载，
// 对应 Python 源码 openjiuwen/harness/resources/ 目录。
// 文件目录：
//
//	resources/
//	├── doc.go                # 包文档
//	├── resources.go          # 规则结构体定义与解析函数
//	├── extension_loader.go   # 扩展包加载（manifest/legacy yaml 三形态定位与装载，15.15 全量）
//	├── extension_resolver.go # 扩展解析（ResourceKind/LoadRecord 类型层 + resolve 装配 + persona 渲染，15.15 全量）
//	├── template_card.go      # AgentTemplate 展示卡片（只读 manifest.json，15.14）
//	└── builtin_rules.yaml    # 内置参数级安全规则定义
//
// 对应 Python 代码：openjiuwen/harness/resources/
package resources
