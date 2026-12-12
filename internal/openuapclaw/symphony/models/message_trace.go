package models

import (
	"encoding/json"
	"strings"
)

// ──────────────────────────── 结构体 ────────────────────────────

// FingerprintIdentity 指纹身份最小面（对齐 _message_trace.py:15 _FingerprintIdentity Protocol）。
// Go 侧以结构体面替代 Protocol：capability_id + name。
type FingerprintIdentity struct {
	// CapabilityID 能力唯一标识
	CapabilityID string
	// Name 展示名
	Name string
}

// MessageTraceCall 一条 assistant 工具调用与其可选工具应答的配对。
// 对齐 _message_trace.py:21 MessageTraceCall（frozen dataclass, slots=True → Go 值语义构造）。
type MessageTraceCall struct {
	// ToolCallID 工具调用标识
	ToolCallID string
	// FunctionName 工具函数名
	FunctionName string
	// Arguments 调用参数 JSON 字符串
	Arguments string
	// AssistantMessageIndex assistant 消息序号
	AssistantMessageIndex int
	// ToolMessageIndex tool 应答消息序号（None→-1 表示缺失）
	ToolMessageIndex int
	// Output 工具输出（JsonValue→any）
	Output any
}

// Inputs 尽可能解码 JSON 参数，保留不透明字符串。
// 对齐 _message_trace.py:31 inputs property。
func (c MessageTraceCall) Inputs() any {
	var decoded any
	if err := json.Unmarshal([]byte(c.Arguments), &decoded); err != nil {
		return c.Arguments
	}
	return decoded
}

// ──────────────────────────── 导出函数 ────────────────────────────

// ProjectMessageCalls 以 trace 顺序投影 assistant 工具调用与其后续工具应答。
// 对齐 _message_trace.py:44 project_message_calls。
func ProjectMessageCalls(messages []map[string]any) []MessageTraceCall {
	calls := []MessageTraceCall{}
	callPositions := map[string]int{}
	for messageIndex, item := range messages {
		role, _ := item["role"].(string)
		if role == "assistant" {
			rawToolCalls, ok := item["tool_calls"].([]any)
			if !ok {
				continue
			}
			for _, rawCall := range rawToolCalls {
				call, ok := rawCall.(map[string]any)
				if !ok {
					continue
				}
				function, ok := call["function"].(map[string]any)
				if !ok {
					continue
				}
				toolCallID, idOK := call["id"].(string)
				functionName, nameOK := function["name"].(string)
				arguments, argsOK := function["arguments"].(string)
				// 对齐 all(isinstance(value, str))：三值须全为字符串
				if !idOK || !nameOK || !argsOK {
					continue
				}
				callPositions[toolCallID] = len(calls)
				calls = append(calls, MessageTraceCall{
					ToolCallID:            toolCallID,
					FunctionName:          functionName,
					Arguments:             arguments,
					AssistantMessageIndex: messageIndex,
					// ToolMessageIndex 缺席哨兵 -1（Python None）
					ToolMessageIndex: -1,
				})
			}
			continue
		}
		if role == "tool" {
			toolCallID, ok := item["tool_call_id"].(string)
			if !ok {
				continue
			}
			callPosition, ok := callPositions[toolCallID]
			if !ok {
				continue
			}
			// 对齐 dataclasses.replace：回填 tool_message_index 与 output
			calls[callPosition].ToolMessageIndex = messageIndex
			calls[callPosition].Output = item["content"]
		}
	}
	return calls
}

// MessageHasUserInput 判断 trace 是否含有效用户内容。
// 对齐 _message_trace.py:96 message_has_user_input。
func MessageHasUserInput(messages []map[string]any) bool {
	for _, item := range messages {
		if role, _ := item["role"].(string); role == "user" && hasContent(item["content"]) {
			return true
		}
	}
	return false
}

// MessageHasAssistantOrToolEvidence 判断 trace 是否含有效 assistant 或 tool 证据。
// 对齐 _message_trace.py:103 message_has_assistant_or_tool_evidence。
func MessageHasAssistantOrToolEvidence(messages []map[string]any) bool {
	for _, item := range messages {
		role, _ := item["role"].(string)
		switch role {
		case "assistant":
			if hasContent(item["content"]) {
				return true
			}
			if rawToolCalls, ok := item["tool_calls"].([]any); ok && len(rawToolCalls) > 0 {
				return true
			}
		case "tool":
			if hasContent(item["content"]) {
				return true
			}
		}
	}
	return false
}

// CallMatchesFingerprint 按工具函数名匹配间接能力引用。
// 对齐 _message_trace.py:121 call_matches_fingerprint：function_name 与
// capability_id/name 双身份 strip+casefold 后比对。
func CallMatchesFingerprint(call MessageTraceCall, fingerprint FingerprintIdentity) bool {
	functionName := strings.ToLower(strings.TrimSpace(call.FunctionName))
	identities := map[string]bool{
		strings.ToLower(strings.TrimSpace(fingerprint.CapabilityID)): true,
		strings.ToLower(strings.TrimSpace(fingerprint.Name)):         true,
	}
	return identities[functionName]
}

// MatchingMessageCalls 返回按 ID 或名引用指纹的投影工具调用。
// 对齐 _message_trace.py:131 matching_message_calls。
func MatchingMessageCalls(messages []map[string]any, fingerprint FingerprintIdentity) []MessageTraceCall {
	projected := ProjectMessageCalls(messages)
	out := []MessageTraceCall{}
	for _, call := range projected {
		if CallMatchesFingerprint(call, fingerprint) {
			out = append(out, call)
		}
	}
	return out
}

// MessageReferencesFingerprint 是否存在引用指纹的投影工具调用。
// 对齐 _message_trace.py:138 message_references_fingerprint。
func MessageReferencesFingerprint(messages []map[string]any, fingerprint FingerprintIdentity) bool {
	for _, call := range ProjectMessageCalls(messages) {
		if CallMatchesFingerprint(call, fingerprint) {
			return true
		}
	}
	return false
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// hasContent 判断 JsonValue 是否承载有效内容。
// 对齐 _message_trace.py:145 _has_content：None→false；字符串看 strip 后非空；
// list/map 看非空；其余恒真。
func hasContent(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(v) != ""
	case map[string]any:
		return len(v) > 0
	case []any:
		return len(v) > 0
	default:
		return true
	}
}
