// Package subagentlifecycle 提供子代理任务资源生命周期钩子与 KVC 生命周期接缝。
//
// Python 侧 subagent_lifecycle.py 位于 harness 根目录，被 harness 内部的
// task_loop、tools/subagent 与 subagent_runtime 共同导入；Go 侧 harness 根包
// 反向依赖这些子包（如 deep_agent.go 导入 tools/subagent），根包文件无法被
// 子包导入，因此按 execution_subject 叶包先例拆为独立子包（镜像
// openjiuwen/harness/subagent_lifecycle.py）。
//
// 25.8a 仅实现 Python 导出的两个空安全钩子（prepare/cleanup task resources），
// 以及 control/session_manager 需要的 sticky 判定与 KVC 生命周期 no-op 接缝；
// KVC 真实现挂 25.8c（⤵️25.8c / 10.3.31f）。
//
// 文件目录：
//
//	subagent_lifecycle/
//	├── doc.go               # 包文档
//	├── subagent_lifecycle.go # 任务资源钩子与 KVC 生命周期接缝
//	└── subagent_lifecycle_test.go # 单元测试
//
// 对应 Python 代码：openjiuwen/harness/subagent_lifecycle.py
package subagentlifecycle
