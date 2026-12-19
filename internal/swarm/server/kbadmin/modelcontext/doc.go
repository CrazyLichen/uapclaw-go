// Package modelcontext 提供检索引用协议的模型上下文注册表：request-local
// 句柄（chunk://N）注册与双向解码、ProtocolPrompt 注入、检索结果
// ModelToolResult JSON 渲染、流式 <ref/>→<kb> 展开与半截 tag 扣字防护、
// 裸 ID 泄漏审计。逐字移植 Tencent/WeKnora internal/modelcontext 子集
// （MIT License；来源版本 2026-12-30 抓取），适配点见 spec
// 2026-12-30-kb-title-weknora-alignment-design.md 偏差表 D-KB-T-6/7。
//
// 文件目录：
//
//	modelcontext/
//	├── doc.go            # 包文档
//	├── wkshim.go         # WK 外部类型最小 shim（chat.Message/types.SearchResult/ToolResult）
//	├── handles.go        # 简单句柄表（WK 逐字）
//	├── handle_table.go   # 泛型句柄表（WK 逐字）
//	├── source_text.go    # 句柄文本编解码 + 流式句柄展开（WK 逐字）
//	├── source_keys.go    # ID 键空间分类表（WK tool_policy.go:21-52 忠实抽取）
//	├── sources.go        # 检索命中注册 + 文本编解码（WK 逐字，去 agent 工具循环函数）
//	├── citations.go      # ProtocolPrompt + <ref/> 展开（WK 逐字）
//	├── stream.go         # 流式扣字（WK 逐字，去资源分支）
//	├── model_output.go   # ModelToolResult 渲染（WK 逐字）
//	├── leaks.go          # 裸 ID 泄漏审计（WK 逐字）
//	└── registry.go      # Registry 门面（精简版）
//
// 对应 Python/Go 上游代码：Tencent/WeKnora internal/modelcontext/
package modelcontext
