package interfaces

import "context"

// SymphonyMessages 消息联合形态（对齐 llm.py:12 str | list[SymphonyMessage]）
type SymphonyMessages struct {
	// Text 纯文本形态（str）
	Text string
	// Items 消息列表形态（list）
	Items []SymphonyMessage
	// IsText true 表示 Text 生效
	IsText bool
}

// InvokeOptions 调用选项（对齐 llm.py:18 invoke 的 **kwargs 实际使用全集；偏差 D-16-1-j：
// Python **kwargs → Go struct 显式化，后续增参不动接口签名，用户拍板）。
type InvokeOptions struct {
	// Temperature 采样温度（None→nil；Python 0.0 默认由调用方传入）
	Temperature *float64
	// MaxTokens 最大生成 token（None→nil）
	MaxTokens *float64
	// Timeout 超时秒（None→nil）
	Timeout *float64
	// Reasoning 推理控制（Python reasoning={"mode": "disabled"} 形态；
	// D-16.7-3 随 16.7 edge_evaluator 增参——沿 D-16-1-j 显式化约定）
	Reasoning map[string]any
}

// SymphonyLLM 文本返回型 LLM 最小边界（对齐 llm.py:18 Protocol）。
// 签名刻意为 core foundation/llm.Model.Invoke 的子集；返回 any 对齐 Python object
// 双形态（dict 或 assistant-message 对象；消费侧实证见 fingerprint/extractor）。
type SymphonyLLM interface {
	// Invoke 调用模型并返回文本或 assistant-message 对象
	Invoke(ctx context.Context, messages SymphonyMessages, options *InvokeOptions) (any, error)
}

// ──────────────────────────── 枚举 ────────────────────────────
// SymphonyMessage 单条消息（对齐 llm.py:11 SymphonyMessage，JsonValue→any）
type SymphonyMessage = map[string]any

// ModelResponseObserver 模型响应观察者（对齐 llm.py:15：response/stage/operation 位置参数；
// Python 可返回 Awaitable，Go 同步形态，偏差 D-16-1-d）
type ModelResponseObserver func(response any, stage string, operation string) error

// ──────────────────────────── 导出函数 ────────────────────────────
// TextMessages 纯文本构造
func TextMessages(text string) SymphonyMessages {
	return SymphonyMessages{Text: text, IsText: true}
}

// ListMessages 消息列表构造
func ListMessages(items ...SymphonyMessage) SymphonyMessages {
	return SymphonyMessages{Items: items}
}
