package diagnosis

import (
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/attribution"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
)

// reanchoredSources 其 span 是上下文提交或轮根（而非模型调用）的节点来源
// （node_anchor.py:20）。
var reanchoredSources = map[string]bool{"msg": true, "turn": true}

// spanKey 模型调用 span 身份（node_anchor.py SpanKey）。
type spanKey struct{ TraceID, SpanID string }

// replyRecord 一次模型调用写下的文本与其 span（node_anchor.py:25 _Reply）。
type replyRecord struct {
	text string
	key  spanKey
}

// modelCallIndex 单主体模型调用的产出索引（node_anchor.py:32 _ModelCalls）。
type modelCallIndex struct {
	byCallID map[string]spanKey
	replies  []replyRecord
}

// indexModelCalls 按产出模型调用索引 tool-call id 与答复文本
// （node_anchor.py:41）。
func indexModelCalls(records []map[string]any) *modelCallIndex {
	index := &modelCallIndex{byCallID: map[string]spanKey{}}
	for _, span := range records {
		if trajectory.SpanCategory(span) != "llm" || trajectory.IsCompactionSpan(span) {
			continue
		}
		identity := trajectory.SpanIdentityOf(span)
		if identity == nil || identity.TraceID == "" || identity.SpanID == "" {
			continue
		}
		key := spanKey{TraceID: identity.TraceID, SpanID: identity.SpanID}
		_, completions := trajectory.ReadLLMExchange(span)
		for _, message := range completions {
			if message["role"] != "assistant" {
				continue
			}
			for _, call := range messageListOfAny(message["tool_calls"]) {
				callID := trajectory.ToolCallID(call)
				if callID != nil {
					keyText := stringOfAny(callID)
					if _, exists := index.byCallID[keyText]; !exists {
						index.byCallID[keyText] = key
					}
				}
			}
			if message["content"] != nil && strings.TrimSpace(stringOfAny(message["content"])) != "" {
				index.replies = append(index.replies, replyRecord{text: strings.TrimSpace(stringOfAny(message["content"])), key: key})
			}
		}
	}
	return index
}

// producingCall 写下 assistant 节点的模型调用（node_anchor.py:73），
// 未知返回 nil。
func producingCall(node *attribution.TrajectoryNode, calls *modelCallIndex) *spanKey {
	for _, call := range node.ToolCalls {
		callID := trajectory.ToolCallID(call)
		if callID != nil {
			if key, ok := calls.byCallID[stringOfAny(callID)]; ok {
				return &key
			}
		}
	}
	text := strings.TrimSpace(derefString(node.Content))
	if text == "" {
		return nil
	}
	for _, reply := range calls.replies {
		if reply.text == text {
			key := reply.key
			return &key
		}
	}
	if node.SourceKind == "turn" {
		// 轮的输出并入轮内每条答复；最后一条闭合它。
		var contained []replyRecord
		for _, reply := range calls.replies {
			if strings.Contains(text, reply.text) {
				contained = append(contained, reply)
			}
		}
		if len(contained) > 0 {
			key := contained[len(contained)-1].key
			return &key
		}
	}
	return nil
}

// AnchorAssistantNodes 把 assistant 节点重新锚到产出它的模型调用上
// （node_anchor.py:95）。核心节点构建器把进入上下文窗口的 assistant 消息
// 锚在下一个模型调用的提交 span 上、轮的最终答复锚在轮根 span 上——都不是
// 读者期望的行。诊断在此重锚；id/文本/时间戳不动。找不到产出调用的节点
// 保留原 span。
func AnchorAssistantNodes(nodesBySubagent map[string][]*attribution.TrajectoryNode, coreSnapshot map[string]any) map[string][]*attribution.TrajectoryNode {
	recordsBySubject := map[string][]map[string]any{}
	for _, subjectAny := range listOfAny(coreSnapshot["subjects"]) {
		subject, ok := subjectAny.(map[string]any)
		if !ok {
			continue
		}
		subjectID := stringOfAny(subject["subject_id"])
		var records []map[string]any
		for _, recordAny := range listOfAny(subject["records"]) {
			if record, ok := recordAny.(map[string]any); ok {
				records = append(records, record)
			}
		}
		recordsBySubject[subjectID] = records
	}
	anchored := map[string][]*attribution.TrajectoryNode{}
	for subjectID, nodes := range nodesBySubagent {
		var calls *modelCallIndex
		result := make([]*attribution.TrajectoryNode, 0, len(nodes))
		for _, node := range nodes {
			if node.Role != "assistant" || !reanchoredSources[node.SourceKind] {
				result = append(result, node)
				continue
			}
			if calls == nil {
				calls = indexModelCalls(recordsBySubject[subjectID])
			}
			key := producingCall(node, calls)
			if key == nil || (key.TraceID == derefString(node.TraceID) && key.SpanID == derefString(node.SpanID)) {
				result = append(result, node)
				continue
			}
			reanchored := *node
			traceID, spanID := key.TraceID, key.SpanID
			reanchored.TraceID = &traceID
			reanchored.SpanID = &spanID
			result = append(result, &reanchored)
		}
		anchored[subjectID] = result
	}
	return anchored
}

// listOfAny any 宽松转列表（兼容 []any 与 []map[string]any 双形态）。
func listOfAny(value any) []any {
	switch typed := value.(type) {
	case []any:
		return typed
	case []map[string]any:
		result := make([]any, len(typed))
		for i, item := range typed {
			result[i] = item
		}
		return result
	default:
		return nil
	}
}

// stringOfAny any 转字符串（nil 返回空串）。
func stringOfAny(value any) string {
	if value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

// messageListOfAny 消息列表宽松转换。
func messageListOfAny(value any) []map[string]any {
	result := make([]map[string]any, 0)
	for _, item := range listOfAny(value) {
		if message, ok := item.(map[string]any); ok {
			result = append(result, message)
		}
	}
	return result
}
