// Package render 提供 Symphony 检索树的渐进式披露渲染。
//
// 职责（对齐 disclosure.py）：暴露片段构建（递归展开/阈值停扩/单子链自动
// 展开）、码表分配（紧凑码/边界名去重）、树与扁平双渲染、选择解析（非紧凑/
// 紧凑/JSON id 句柄/数值/标签五路）、提示词装配（bank 四象限 + top2 分叉 +
// prefix 缓存哈希）。
//
// 文件目录：
//
//	render/
//	├── doc.go         # 包文档
//	└── disclosure.go  # 渐进式披露构建、码表、渲染、选择解析与提示词装配
//
// 对应 Python 代码：openuapclaw symphony/retrieval/search/runtime/render/disclosure.py
package render
