package token

import (
	"encoding/json"
	"fmt"

	common_schema "github.com/uapclaw/uapclaw-go/internal/common/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/support"
	llm_schema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

// ──────────────────────────── 结构体 ────────────────────────────

// StringLengthCounter 兜底确定性计数器：按 Unicode 码点长度 //3。
// Python: openjiuwen/core/context_engine/token/string_length_counter.py
type StringLengthCounter struct {
	// model 计量模型名
	model string
	// fallbackReason 降级原因
	fallbackReason string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewStringLengthCounter 构造兜底计数器。
// Python: StringLengthCounter(*, model="", fallback_reason=None)
func NewStringLengthCounter(model string, fallbackReason string) *StringLengthCounter {
	return &StringLengthCounter{model: model, fallbackReason: fallbackReason}
}

// Count 计文本 token：Unicode 码点数 //3。
// Python: count → len(str(text)) // 3
func (c *StringLengthCounter) Count(text string, model string) (int, error) {
	return len([]rune(text)) / 3, nil
}

// CountMessages 逐消息计 token：每条按 <|start|>{role}\n{content}<|end|> 计数，
// AssistantMessage 的 ToolCalls JSON 额外计入，末尾 +3。
// Python: count_messages
func (c *StringLengthCounter) CountMessages(messages []llm_schema.BaseMessage, model string) (int, error) {
	if len(messages) == 0 {
		return 0, nil
	}
	total := 0
	for _, message := range messages {
		content := c.contentText(message.GetContent())
		piece := fmt.Sprintf("<|start|>%s\n%s<|end|>", message.GetRole(), content)
		n, _ := c.Count(piece, model)
		total += n
		if assistant, ok := message.(*llm_schema.AssistantMessage); ok && len(assistant.ToolCalls) > 0 {
			raw, err := json.Marshal(assistant.ToolCalls)
			if err == nil {
				n, _ := c.Count(string(raw), model)
				total += n
			}
		}
	}
	return total + 3, nil
}

// CountTools 工具定义计 token：<|start|>functions.{name}:{idx}\n{json}<|end|>，末尾 +3。
// Python: count_tools
func (c *StringLengthCounter) CountTools(tools []common_schema.ToolInfoInterface, model string) (int, error) {
	if len(tools) == 0 {
		return 0, nil
	}
	total := 0
	for index, tool := range tools {
		functionObj := map[string]any{
			"name":        tool.GetName(),
			"description": tool.GetDescription(),
			"parameters":  tool.GetParameters(),
		}
		raw, _ := json.Marshal(functionObj)
		piece := fmt.Sprintf("<|start|>functions.%s:%d\n%s<|end|>", tool.GetName(), index, string(raw))
		n, _ := c.Count(piece, model)
		total += n
	}
	return total + 3, nil
}

// ──────────────────────────── MeasurementReporter 实现 ────────────────────────────

// MeasurementSource 计量来源
func (c *StringLengthCounter) MeasurementSource() string { return "string_length_fallback" }

// MeasurementTokenizer 计分器标识
func (c *StringLengthCounter) MeasurementTokenizer() string { return "unicode_codepoints" }

// MeasurementEstimated 恒为估算
func (c *StringLengthCounter) MeasurementEstimated() bool { return true }

// MeasurementFallbackReason 构造期注入的降级原因
func (c *StringLengthCounter) MeasurementFallbackReason() string { return c.fallbackReason }

// ──────────────────────────── 非导出函数 ────────────────────────────

// contentText 提取消息内容文本。
// Python: _content_text——字符串走 sanitize_content_for_text；列表拼接
// 字符串分片与 dict 的 text/type 字段（不清洗）。
func (c *StringLengthCounter) contentText(content llm_schema.MessageContent) string {
	if content.IsText() {
		return support.SanitizeContentForText(content.Text())
	}
	parts := content.Parts()
	texts := make([]string, 0, len(parts))
	for _, part := range parts {
		if part.Type == "text" || part.Type == "" {
			texts = append(texts, part.Text)
		} else {
			texts = append(texts, part.Type)
		}
	}
	result := ""
	for i, t := range texts {
		if i > 0 {
			result += "\n"
		}
		result += t
	}
	return result
}
