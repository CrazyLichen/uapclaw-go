// Package subagent_runtime 提供常驻子代理运行时（subagent runtime）的产品层集成测试。
//
// 测试经真实 DeepAdapter 流式处理路径驱动子代理运行：runtime 模式下验证
// `chat.subtask_update`/`chat.subagent_activity` 帧顺序与子代理历史分桶落盘、
// `history.get` 流式 done 携带 `subagent_ids`；同步 `task_tool` 模式下验证
// TaskTool 事件钩子的 pending_init→running→completed 与活动转发；以及
// `ReleaseSubagentRuntimeForSession` 回填取消活子代理并发出关闭事件。
//
// 对齐 Python: tests/unit_tests/server/runtime/test_subagent_runtime_integration.py
// + tests/unit_tests/harness/test_task_tool_event_forwarding.py（adapter/产品层部分）
//
// 文件目录：
//
//	subagent_runtime/
//	├── doc.go                          # 包文档
//	├── events_history_itest_test.go    # 事件帧/历史分桶/history.get/回填集成测试
//	└── real_service_realllm_e2e_test.go # 真服务 + 真实 LLM 端到端用例（25.8a Task 24）
package subagent_runtime
