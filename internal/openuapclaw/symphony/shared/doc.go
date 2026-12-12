// Package shared 提供 Symphony 的公共助手层（对齐 openjiuwen/symphony/shared/）。
//
// 包含数据类型词汇表、身份元数据脱敏、命名转换、计时、rich 渲染降级桩与 S3 存储。
//
// 文件目录：
//
//	shared/
//	├── doc.go          # 包文档
//	├── data_types.go   # 数据类型兼容词汇表（data_types.py 85 行）
//	├── identity.go     # 身份元数据递归脱敏（identity.py 180 行）
//	├── naming.go       # 命名转换与模糊距离（naming.py 96 行）
//	├── profiling.go    # 阶段计时器（profiling.py 39 行）
//	├── rich_compat.go  # rich 渲染降级桩——Go 恒 no-op（D-16-1-c）
//	└── storage.go     # S3/OBS 存储助手（storage.py 299 行）
//
// 对应 Python 代码：openjiuwen/symphony/shared/
package shared
