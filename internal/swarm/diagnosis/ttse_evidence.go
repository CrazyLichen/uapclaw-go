package diagnosis

// BuildTtseConversation 把窗口内一个主体的 span 投影成 TTSE 可学习的对话形态
// （Python ttse_evidence.py:19 build_ttse_conversation）。
// TTSE 学习 OpenAI 式聊天消息与任务查询，而诊断保存 OTLP 记录；本函数把窗口内
// 该主体的已完结 span 投影为：用户任务、带工具调用的助手回复、工具结果。
// 窗口内无可用 span 时两者均为空。
func BuildTtseConversation(snapshot *TrajectorySnapshot, subjectID string, startNano int64, endNano int64) (string, []map[string]any) {
	facts := []SpanFact{}
	for i := range snapshot.Subjects {
		subject := &snapshot.Subjects[i]
		if subject.SubjectID != subjectID {
			continue
		}
		for _, record := range subject.Records {
			if !(startNano <= record.StartNano && record.StartNano <= endNano) {
				continue
			}
			envelope := map[string]any{
				"trace_id":  record.TraceID,
				"span_id":   record.SpanID,
				"lifecycle": "final",
			}
			facts = append(facts, SpansFromRecord(envelope, record.OTLP, subjectID)...)
		}
	}
	sortFacts(facts)
	// 任务查询 = 窗口内第一个带用户文本的推理 span 的输入文本
	taskQuery := ""
	for _, fact := range facts {
		if fact.Kind == "inference" && fact.InputUserText != nil && *fact.InputUserText != "" {
			taskQuery = *fact.InputUserText
			break
		}
	}
	messages := []map[string]any{}
	if taskQuery != "" {
		messages = append(messages, map[string]any{"role": "user", "content": taskQuery})
	}
	for _, fact := range facts {
		if fact.Kind == "inference" {
			if fact.OutputText == nil && len(fact.OutputToolCalls) == 0 {
				continue
			}
			content := ""
			if fact.OutputText != nil {
				content = *fact.OutputText
			}
			message := map[string]any{"role": "assistant", "content": content}
			if len(fact.OutputToolCalls) > 0 {
				calls := make([]map[string]any, 0, len(fact.OutputToolCalls))
				for _, call := range fact.OutputToolCalls {
					calls = append(calls, map[string]any{
						"id":       call.CallID,
						"type":     "function",
						"function": map[string]any{"name": call.Name, "arguments": call.Arguments},
					})
				}
				message["tool_calls"] = calls
			}
			messages = append(messages, message)
		} else if fact.Kind == "tool" {
			name := fact.Name
			if fact.ToolName != nil && *fact.ToolName != "" {
				name = *fact.ToolName
			}
			callID := ""
			if fact.ToolCallID != nil {
				callID = *fact.ToolCallID
			}
			content := ""
			if fact.ToolResult != nil {
				content = *fact.ToolResult
			} else if fact.StatusMessage != nil {
				content = *fact.StatusMessage
			}
			messages = append(messages, map[string]any{
				"role":         "tool",
				"name":         name,
				"tool_call_id": callID,
				"content":      content,
			})
		}
	}
	return taskQuery, messages
}
