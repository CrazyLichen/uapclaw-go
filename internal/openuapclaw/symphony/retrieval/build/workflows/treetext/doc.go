// Package treetext 提供树文本/条目 cid 的纯函数族。
//
// one_shot 与 builder 两侧复用；Go 侧拆叶子子包承载以打破 tree/one_shot 与
// workflows/artifacts 的双向依赖（偏差 D-L8）。
//
// 文件目录：
//
//	treetext/
//	├── doc.go        # 包文档
//	└── tree_text.go  # 文本词元集、slug 化与 cid 纯函数
//
// 对应 Python 代码：openuapclaw symphony/retrieval/build/workflows/tree_text.py
package treetext
