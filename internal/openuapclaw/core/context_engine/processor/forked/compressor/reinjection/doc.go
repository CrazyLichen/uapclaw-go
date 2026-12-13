// Package reinjection 状态回注：压缩后把归档上下文按相关性重新注入窗口。
//
// StateReinjector 按注册的 builder 规格逐状态构建回注内容并合并为单条
// 状态消息；builders.go 提供 plan/skill 等标准回注内容构建器。
//
// 文件目录：
//
//	reinjection/
//	├── doc.go          # 包文档
//	├── reinjector.go  # StateReinjector 注册/构建/剥离回注消息
//	└── builders.go    # BuildPlanReinjectedContent/BuildSkillReinjectedContent 构建器
//
// 对应 Python 代码：openjiuwen/core/context_engine/processor/forked/compressor/reinjection/
package reinjection
