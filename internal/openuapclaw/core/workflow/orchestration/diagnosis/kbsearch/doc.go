// Package kbsearch 诊断工作流检索节点（领域 31 · 31.5）：HistoryKBSearchNode
// 与 BusinessKBSearchNode 双节点共享的检索装配助手、scope 判方向纯函数、
// 引用溯源渲染与节点实现。
//
// 域边界（spec 2026-12-05 拍板 14）：kb 域管召回/融合/rerank/两跳（GraphKB
// 编排层），本包只做 hit_count 业务加权（rerank 之后）、方向判定（纯函数 +
// Pregel 条件边消费）、改写裁决（31.4 纯方法）与工单入库 document 构造。
//
// 文件目录：
//
//	kbsearch/
//	├── doc.go              # 包文档
//	├── kbsearch_node.go    # 检索节点实现（HistoryKBSearchNode / BusinessKBSearchNode）
//	├── kbsearch_helpers.go # 检索装配与排序助手（RetrievalAndRank）
//	├── citation.go         # 引用溯源渲染（RenderCitations）
//	├── direction.go        # scope 方向判定纯函数（JudgeDirection）
//	├── direction_tree.go   # 树形判定（JudgeTree）
//	├── loop_state.go       # 节点私有循环态
//	└── polish.go           # 知识库结论整体渲染（PolishRuntime）
//
// 对应设计文档：docs/superpowers/specs/2026-12-05-domain31-31.5-kbsearch-design.md
package kbsearch
