// Package subagent_runtime 提供常驻子代理运行时（subagent runtime）的库层集成测试。
//
// 测试装配真实 `*harness.DeepAgent`（`EnableSubagentRuntime=true` + 两个子代理 spec）
// 与真实 `SubagentRail`，经父 agent `Invoke` 驱动 fake LLM 脚本化工具调用
// （`subagent_spawn` → `subagent_wait` → `subagent_list`/`close`/`resume`），
// 验证子代理真实运行、活动/状态/转写事件写入父会话流、wait 返回结果与二轮生命周期。
//
// 对齐 Python: tests/unit_tests/server/runtime/test_subagent_runtime_integration.py
// + tests/unit_tests/harness/test_task_tool_event_forwarding.py（库层部分）
//
// 文件目录：
//
//	subagent_runtime/
//	├── doc.go                 # 包文档
//	└── runtime_itest_test.go  # 常驻子代理运行时库层端到端集成测试
package subagent_runtime
