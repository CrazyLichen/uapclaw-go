// Package runtime 提供检索运行时基础件。
//
// 对应 Python 代码：openjiuwen/symphony/retrieval/search/runtime/。
// 本文件对齐 lexical.py（704 行）：live 目录记录的确定性词法排序。
// RE2 与 Python re 差异：\w 在 Python 为 Unicode 语义，Go 侧用 [\p{L}\p{N}_] 等价类。
//
// 文件目录：
//
//	runtime/
//	├── doc.go      # 包文档
//	├── lexical.go  # LexicalDocument/LexicalIndex/compile_matcher/BM25 排序
//	├── codebook.go # 对齐 codebooks.py 的 DEFAULT_COMPACT_BOUNDARY_CODEBOOK 常量
//	├── subtree.go  # 对齐 subtree.py：DefaultCurrentSubtreeProvider 与渐进检索树
//	└── types.go    # 对齐 types.py：渐进式检索契约类型（ProgressiveRetrieverConfig/
package runtime
