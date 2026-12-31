// Package agents 提供 Agent 的具体实现。
// 本包包含各种 Agent 模式的实现，如 ReActAgent（Reasoning + Acting）等。
// 每个 Agent 实现 single_agent/interfaces 包中定义的 Agent 接口，
// 由 BaseAgent 提供配置/管理能力，子类自行实现 Invoke/Stream。
// PromptSection 和 SystemPromptBuilder 类型已迁移至 single_agent/prompts 包。
// 文件目录：
//
//	agents/
//	├── doc.go                      # 包文档
//	├── react_agent.go              # ReActAgent（ReAct循环Agent） 结构体定义 + 构造函数
//	├── react_invoke.go             # Invoke/Stream 入口（含回调骨架）+ invokeImpl/streamImpl + ReAct 循环
//	├── react_model_call.go         # LLM 模型调用（callModel/railedModelCall/callLLMInvoke/callLLMStream）
//	├── react_prompt.go             # 系统提示词构建（AddPromptBuilderSection/Configure/updateSkillPromptBuilderSection）
//	├── react_attachment.go         # 提示词附件同步 + 按 provider 注册窗口投影（对齐 ReActAgent._sync_prompt_attachments）
//	├── react_usage_attribution.go  # 用量归属解析（owner/血缘字段，对齐 ReActAgent._context_usage_attribution）
//	├── react_kv_cache_adapter.go   # kvCacheSessionAdapter：SessionFacade → kv_cache 窄接口适配器
//	├── react_helpers.go            # 内部辅助函数（initContext/getLLM/getTools/saveContexts 等）
//	├── react_agent_usage_emit.go   # ──────────────────────────── 常量 ────────────────────────────
//	└── react_workflow_interrupt.go # 8.26 层 2 ReAct 工具级中断桥——判定/提取/收集/存取方法族
//
// 对应 Python 代码：openjiuwen/core/single_agent/agents/
package agents
