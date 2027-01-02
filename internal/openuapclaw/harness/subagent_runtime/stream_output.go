package subagent_runtime

import (
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
)

// ──────────────────────────── 结构体 ────────────────────────────

// TurnOutputAggregator 从子代理流 chunk 聚合单轮最终输出。
// Python: TurnOutputAggregator (stream_output.py:14)
type TurnOutputAggregator struct {
	// parts llm_output/answer 文本片段
	parts []string
	// reasoningParts llm_reasoning 文本片段
	reasoningParts []string
	// answer answer chunk 的 output
	answer *string
	// resultType answer chunk 的 result_type
	resultType *string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewTurnOutputAggregator 创建轮次输出聚合器。
// Python: TurnOutputAggregator.__init__ (stream_output.py:18)
func NewTurnOutputAggregator() *TurnOutputAggregator {
	return &TurnOutputAggregator{}
}

// Consume 消费一个流 chunk（支持 stream.OutputSchema 值/指针或 map 形态）。
// Python: TurnOutputAggregator.consume (stream_output.py:24)
func (a *TurnOutputAggregator) Consume(chunk any) {
	chunkType, payload := parseStreamChunkLike(chunk)
	if payload == nil {
		return
	}
	switch chunkType {
	case "llm_output":
		if content, ok := payload["content"].(string); ok {
			a.parts = append(a.parts, content)
		}
	case "llm_reasoning":
		if content, ok := payload["content"].(string); ok {
			a.reasoningParts = append(a.reasoningParts, content)
		}
	case "answer":
		if rt, isStr := payload["result_type"].(string); isStr && rt != "" {
			a.resultType = &rt
		}
		if output, isStr := payload["output"].(string); isStr {
			a.answer = &output
			return
		}
		if content, isStr := payload["content"].(string); isStr {
			a.parts = append(a.parts, content)
		}
	}
}

// Output 返回聚合后的最终输出文本。
// Python: TurnOutputAggregator.output (stream_output.py:50)
func (a *TurnOutputAggregator) Output() string {
	if a.answer != nil {
		return *a.answer
	}
	return strings.Join(a.parts, "")
}

// ReasoningText 返回聚合后的推理文本。
// Python: TurnOutputAggregator.reasoning_text (stream_output.py:54)
func (a *TurnOutputAggregator) ReasoningText() string {
	return strings.Join(a.reasoningParts, "")
}

// IsError 是否以 error 结果类型结束。
// Python: TurnOutputAggregator.is_error (stream_output.py:57)
func (a *TurnOutputAggregator) IsError() bool {
	return a.resultType != nil && *a.resultType == "error"
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// parseStreamChunkLike 解析 chunk 的类型与载荷，支持 OutputSchema 值/指针、map
// 及任意具备 type/payload 字段的形态（对齐 Python _parse_chunk 的鸭子读取）。
// Python: activity.py _parse_chunk (activity.py:43) / stream_output.py consume
func parseStreamChunkLike(chunk any) (string, map[string]any) {
	switch v := chunk.(type) {
	case stream.OutputSchema:
		return v.Type, payloadToMap(v.Payload)
	case *stream.OutputSchema:
		if v == nil {
			return "", nil
		}
		return v.Type, payloadToMap(v.Payload)
	case map[string]any:
		chunkType, _ := v["type"].(string)
		return chunkType, payloadToMap(v["payload"])
	}
	// 反射兜底：读取 Type/Payload 字段（对应 Python getattr）
	chunkType := attrString(chunk, "type")
	payload := payloadToMap(attrValue(chunk, "payload"))
	return chunkType, payload
}

// payloadToMap 将 payload 转为 map，非 map 返回 nil。
func payloadToMap(payload any) map[string]any {
	switch v := payload.(type) {
	case map[string]any:
		return v
	case nil:
		return nil
	default:
		return nil
	}
}
