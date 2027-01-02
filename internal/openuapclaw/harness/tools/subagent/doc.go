// Package subagent 提供子代理会话工具集，包含异步子任务派生（SessionsSpawnTool）、
// 任务状态跟踪（SessionToolkit）和任务列表/取消操作。
// 工具通过 interfaces.DeepAgentInterface 访问 LoopController 获取 TaskManager/TaskScheduler，
// Python: loop_controller.task_manager / loop_controller.task_scheduler。
// Python: openjiuwen/harness/tools/subagent/
//
// 文件目录：
//
//	subagent/
//	├── control_registry.go # Get/Release/ReleaseAllSubagentControl 控制表注册表（父会话级）
//	├── doc.go           # 包文档
//	├── session_tools.go # SessionTaskRow + SessionToolkit + SessionsList/Spawn/Cancel 工具
//	├── subagent_events.go # status_events 重导出 + TaskToolEventHook 事件钩子接口
//	├── subagent_tools.go # 6 个持久化子代理 runtime 工具 + RenderFields
//	└── task_tool.go     # TaskTool 子代理委托工具 + CreateTaskTool 工厂
//
// 对应 Python 代码：openjiuwen/harness/tools/subagent/
package subagent
