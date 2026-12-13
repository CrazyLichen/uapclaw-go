// Package provider provider 适配器。← intelli_router/provider/ 包
//
// 每个 provider（OpenAI / Anthropic 等）实现适配器接口，intelli_router
// 在 HTTP 请求层插入 adapter 完成格式转换。
//
// 文件目录：
//
//	provider/
//	├── doc.go                          # 包文档
//	├── base_provider.go               # BaseProviderAdapter 接口与透传默认实现
//	├── registry.go                    # adapter 注册表（GetProviderAdapter）
//	├── openai_provider.go             # OpenAIAdapter（透传基准实现）
//	├── anthropic_provider.go          # AnthropicAdapter 消息/工具/流式转换
//	├── deepseek_provider.go           # DeepSeekAdapter 处理 reasoning_content
//	├── siliconflow_provider.go        # SiliconFlowAdapter 清洗 tool_calls
//	└── inference_affinity_provider.go # InferenceAffinityAdapter（vLLM/KV 共享）
//
// 对应 Python 代码：openjiuwen/core/foundation/llm/intelli_router/provider/
package provider
