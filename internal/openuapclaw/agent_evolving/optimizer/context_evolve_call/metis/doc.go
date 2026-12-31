// Package metis 实现 Metis 任务记忆算法（Tip/CodeTool 库、Manager 选择、反思编排与持久化）。
//
// 本包对应 Python openjiuwen/agent_evolving/optimizer/context_evolve_call/metis/。
//
// 文件目录：
//
//	metis/
//	├── doc.go              # 包文档
//	├── schema.go           # Tip/TipUpdate/CodeTool + dict 序列化
//	├── store.go            # MetisMemoryStore + MetisMemoryDelta（JSON 快照 v2）
//	├── query.go            # MetisQueryService（Manager 选择 + 依赖闭包 + 渲染）
//	├── orchestrator.go     # EvolveState + evolve_after_task 编排与 Tip 更新
//	├── reflection.go       # text/code 反思解析
//	├── manager_select.go   # Manager 提示词构建/响应解析/选择
//	├── dependencies.go     # 工具静态依赖扫描与闭包
//	├── prompt.go           # 反思提示词模板与格式化
//	├── trajectory_text.go# 规范轨迹渲染文本
//	└── llm_adapter.go      # MetisReflectorLLM（llm_resilience 适配）
//
// 对应 Python 代码：openjiuwen/agent_evolving/optimizer/context_evolve_call/metis/
package metis
