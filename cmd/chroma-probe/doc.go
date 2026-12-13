// Package main 提供 chroma-probe 命令：分模式探针，把 Upsert 的数据维度
// 拆开逐项验证——定位"读 NULL"崩在哪个序列化分支（文本/向量/元数据/文档ID
// 组合）。
//
// 用法：chroma-probe <持久化目录> <mode>
//
//	mode = emb     仅向量（无文本）
//	mode = text    仅文本（无向量，consistent_hash EF 纯 SHA256）
//	mode = meta    向量 + 元数据
//	mode = docid   向量 + UUID 文档 ID
//
// 文件目录：
//
//	chroma-probe/
//	├── doc.go   # 包文档
//	└── main.go # 探针命令入口（模式分派与 chroma 写读对拍）
package main
