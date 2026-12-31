// Package artifacts 提供 Symphony 图谱工件的版本化原子存储与兼容视图。
//
// 对应 Python 代码：openjiuwen/symphony/orchestration/artifacts.py
// （GraphArtifactStatus / GraphBuildResult 随迁自 contracts.py 以避免
// observation → artifacts → orchestration 包环）。
//
// 文件目录：
//
//	artifacts/
//	├── doc.go           # 包文档
//	├── artifacts.go     # GraphArtifactStore 版本化存储与 GraphArtifacts 兼容视图
//	├── contracts.go     # GraphArtifactStatus / GraphBuildResult 结果契约
//	├── flock_unix.go    # unix 发布锁实现
//	└── flock_windows.go # windows 发布锁实现
package artifacts
