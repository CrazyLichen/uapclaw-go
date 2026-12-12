package interfaces

import "context"

// SymphonyMessage 单条消息（对齐 llm.py:11 SymphonyMessage，JsonValue→any）
type SymphonyMessage = map[string]any

// SymphonyMessages 消息联合形态（对齐 llm.py:12 str | list[SymphonyMessage]）
type SymphonyMessages struct {
	// Text 纯文本形态（str）
	Text string
	// Items 消息列表形态（list）
	Items []SymphonyMessage
	// IsText true 表示 Text 生效
	IsText bool
}

// TextMessages 纯文本构造
func TextMessages(text string) SymphonyMessages {
	return SymphonyMessages{Text: text, IsText: true}
}

// ListMessages 消息列表构造
func ListMessages(items ...SymphonyMessage) SymphonyMessages {
	return SymphonyMessages{Items: items}
}

// ModelResponseObserver 模型响应观察者（对齐 llm.py:15：response/stage/operation 位置参数；
// Python 可返回 Awaitable，Go 同步形态，偏差 D-16-1-d）
type ModelResponseObserver func(response any, stage string, operation string) error

// SymphonyLLM 文本返回型 LLM 最小边界（对齐 llm.py:18 Protocol）。
// 签名刻意为 core foundation/llm.Model.Invoke 的子集；返回 any 对齐 Python object
// 双形态（dict 或 assistant-message 对象；消费侧实证见 fingerprint/extractor）。
type SymphonyLLM interface {
	// Invoke 调用模型并返回文本或 assistant-message 对象
	Invoke(ctx context.Context, messages SymphonyMessages,
		temperature, maxTokens, timeout *float64) (any, error)
}
