package diagnosis

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
)

// 摘要与分类常量（Python spans.py:22-24）
const (
	// excerptChars 摘要截断长度
	excerptChars = 500
	// statusCodeError OTel 状态码错误值
	statusCodeError = 2
)

// inferenceOperations 推理类 operation 闭集（Python spans.py:23 _INFERENCE_OPERATIONS）
var inferenceOperations = map[string]bool{"chat": true, "generate_content": true, "text_completion": true}

// ──────────────────────────── 结构体 ────────────────────────────

// SpanFact 单个 span 的规范化视图，以 span 引用锚定（Python spans.py:27 SpanFact）
type SpanFact struct {
	// Ref span 引用
	Ref StepRef
	// Name span 名称
	Name string
	// Kind 分类："inference"|"tool"|"other"
	Kind string
	// StartNano 起始纳秒
	StartNano int64
	// EndNano 结束纳秒
	EndNano int64
	// Lifecycle 记录生命周期
	Lifecycle string
	// HasError 是否出错
	HasError bool
	// StatusMessage 状态消息（可空）
	StatusMessage *string
	// ToolName 工具名（可空）
	ToolName *string
	// ToolArguments 工具参数（可空）
	ToolArguments *string
	// ToolResult 工具结果（可空）
	ToolResult *string
	// OutputText 推理输出文本（可空）
	OutputText *string
	// HasToolCalls 推理是否带工具调用
	HasToolCalls bool
	// TurnNumber 轮次号（可空）
	TurnNumber *int64
	// InputUserText 最后一条用户消息文本（可空）
	InputUserText *string
	// OutputToolCalls 模型回复请求的工具调用
	OutputToolCalls []ModelToolCall
	// ToolCallID 工具调用 ID（可空）
	ToolCallID *string
}

// ModelToolCall 模型回复请求的一个工具调用（Python spans.py:50 ModelToolCall）
type ModelToolCall struct {
	// CallID 调用 ID
	CallID string
	// Name 工具名
	Name string
	// Arguments 参数串
	Arguments string
}

// RuleFinding 对一个 span 触发的一条确定性规则告警（Python spans.py:59 RuleFinding）
type RuleFinding struct {
	// Code 规则码
	Code string
	// Message 消息
	Message string
	// Ref span 引用
	Ref StepRef
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// attributeValue 展开 OTLP 属性值（Python spans.py:68 _attribute_value）
func attributeValue(value map[string]any) any {
	for _, key := range []string{"stringValue", "boolValue", "doubleValue"} {
		if v, ok := value[key]; ok {
			return v
		}
	}
	if v, ok := value["intValue"]; ok {
		if n, err := toNumber(v); err == nil {
			return n
		}
		return nil
	}
	return nil
}

// attributeMap 展开 span 属性键值表（Python spans.py:80 _attribute_map）
func attributeMap(span map[string]any) map[string]any {
	result := map[string]any{}
	attributes, ok := span["attributes"].([]any)
	if !ok {
		return result
	}
	for _, attributeAny := range attributes {
		attribute, ok := attributeAny.(map[string]any)
		if !ok {
			continue
		}
		key, keyOk := attribute["key"].(string)
		value, valueOk := attribute["value"].(map[string]any)
		if keyOk && valueOk {
			result[key] = attributeValue(value)
		}
	}
	return result
}

// excerptText 截断摘要（Python spans.py:102 _excerpt）
func excerptText(text *string, limit int) string {
	if text == nil || *text == "" {
		return ""
	}
	normalized := strings.TrimSpace(*text)
	if len(normalized) <= limit {
		return normalized
	}
	return normalized[:limit] + "..."
}

// messageText 从 gen_ai.output.messages 抽取助手文本与工具调用存在性（Python spans.py:111 _message_text）
func messageText(raw any) (string, bool) {
	rawStr, ok := raw.(string)
	if !ok || strings.TrimSpace(rawStr) == "" {
		return "", false
	}
	var messages []any
	if err := json.Unmarshal([]byte(rawStr), &messages); err != nil {
		return rawStr, false
	}
	texts := []string{}
	hasToolCalls := false
	for _, messageAny := range messages {
		message, ok := messageAny.(map[string]any)
		if !ok {
			continue
		}
		parts, ok := message["parts"].([]any)
		if !ok {
			continue
		}
		for _, partAny := range parts {
			part, ok := partAny.(map[string]any)
			if !ok {
				continue
			}
			partType := stringOr(part["type"], "")
			if partType == "tool_call" || partType == "tool-call" {
				hasToolCalls = true
			} else if partType == "text" {
				if content, ok := part["content"].(string); ok {
					texts = append(texts, content)
				}
			}
		}
	}
	return strings.Join(texts, "\n"), hasToolCalls
}

// modelToolCalls 抽取 gen_ai.output.messages 请求的工具调用（Python spans.py:140 _model_tool_calls）
func modelToolCalls(raw any, spanID string) []ModelToolCall {
	rawStr, ok := raw.(string)
	if !ok || strings.TrimSpace(rawStr) == "" {
		return nil
	}
	var messages []any
	if err := json.Unmarshal([]byte(rawStr), &messages); err != nil {
		return nil
	}
	calls := []ModelToolCall{}
	for _, messageAny := range messages {
		message, ok := messageAny.(map[string]any)
		if !ok {
			continue
		}
		parts, ok := message["parts"].([]any)
		if !ok {
			continue
		}
		for _, partAny := range parts {
			part, ok := partAny.(map[string]any)
			if !ok {
				continue
			}
			partType := stringOr(part["type"], "")
			if partType != "tool_call" && partType != "tool-call" {
				continue
			}
			arguments := part["arguments"]
			argStr, argIsStr := arguments.(string)
			if !argIsStr {
				if flexible := flexibleText(arguments); flexible != nil {
					argStr = *flexible
				} else {
					argStr = "{}"
				}
			}
			callID := stringOr(part["id"], "")
			if callID == "" {
				callID = fmt.Sprintf("call_%s_%d", spanID, len(calls))
			}
			name := stringOr(part["name"], "tool")
			calls = append(calls, ModelToolCall{CallID: callID, Name: name, Arguments: argStr})
		}
	}
	return calls
}

// lastUserText 返回 gen_ai.input.messages 最后一条用户消息文本（Python spans.py:165 _last_user_text）
func lastUserText(raw any) *string {
	rawStr, ok := raw.(string)
	if !ok || strings.TrimSpace(rawStr) == "" {
		return nil
	}
	var messages []any
	if err := json.Unmarshal([]byte(rawStr), &messages); err != nil {
		return nil
	}
	for i := len(messages) - 1; i >= 0; i-- {
		message, ok := messages[i].(map[string]any)
		if !ok || stringOr(message["role"], "") != "user" {
			continue
		}
		parts, _ := message["parts"].([]any)
		texts := []string{}
		for _, partAny := range parts {
			part, ok := partAny.(map[string]any)
			if ok && stringOr(part["type"], "") == "text" {
				if content, ok := part["content"].(string); ok {
					texts = append(texts, content)
				}
			}
		}
		if len(texts) > 0 {
			joined := strings.Join(texts, "\n")
			return &joined
		}
	}
	return nil
}

// flexibleText 任意值转文本（Python spans.py:187 _flexible_text）
func flexibleText(raw any) *string {
	if raw == nil {
		return nil
	}
	if s, ok := raw.(string); ok {
		return &s
	}
	data, err := json.Marshal(raw)
	if err == nil {
		s := string(data)
		return &s
	}
	s := fmt.Sprintf("%v", raw)
	return &s
}

// classify 分类单个 span（Python spans.py:198 _classify）
func classify(span map[string]any, attributes map[string]any) string {
	operation := attributes["gen_ai.operation.name"]
	if opStr, ok := operation.(string); ok && inferenceOperations[opStr] {
		return "inference"
	}
	if opStr, ok := operation.(string); ok && opStr == "execute_tool" {
		return "tool"
	}
	if _, ok := attributes["gen_ai.tool.name"]; ok {
		return "tool"
	}
	if kind, ok := attributes[obs.UCTrajectoryRecordKind].(string); ok && kind == "inference" {
		return "inference"
	}
	name := stringOr(span["name"], "")
	if len(name) >= 3 && name[:3] == "llm" {
		return "inference"
	}
	if len(name) >= 4 && name[:4] == "tool" {
		return "tool"
	}
	return "other"
}

// toolResultHasError 判断工具结果是否报错（Python spans.py:215 _tool_result_has_error）。
// Python 侧优先 ToolResultErrorDetector（circuit_breaker_rail），不可用时回退
// [ERROR]: 前缀判定；Go 侧尚未移植 execution_guard 管线（偏差 D-22.9-6），
// 等价走 ImportError 回退分支。
func toolResultHasError(value *string) bool {
	if value == nil || *value == "" {
		return false
	}
	return strings.HasPrefix(strings.TrimLeft(strings.ToUpper(*value), " \t\n"), "[ERROR]:")
}

// toolResultErrorDetector 检测器挂点：execution_guard 管线移植后接入
// ToolResultErrorDetector.has_error（Python import 成功分支）；当前恒 nil。
var toolResultErrorDetector = func() func(string) bool { return nil }

// toNumber 宽松数值转换（intValue 分支用）
func toNumber(raw any) (int64, error) {
	switch v := raw.(type) {
	case int64:
		return v, nil
	case int:
		return int64(v), nil
	case float64:
		return int64(v), nil
	case string:
		var n int64
		if _, err := fmt.Sscanf(strings.TrimSpace(v), "%d", &n); err == nil {
			return n, nil
		}
	}
	return 0, fmt.Errorf("not a number")
}

// ──────────────────────────── 导出函数 ────────────────────────────

// SpansFromRecord 规范化一份 OTLP 载荷里的每个 span（Python spans.py:229 spans_from_record）。
// 标识非法的 span 跳过。
func SpansFromRecord(record map[string]any, otlp map[string]any, subjectID string) []SpanFact {
	lifecycle := stringOr(record["lifecycle"], "")
	facts := []SpanFact{}
	resourceSpans, _ := otlp["resourceSpans"].([]any)
	for _, resourceAny := range resourceSpans {
		resource, ok := resourceAny.(map[string]any)
		if !ok {
			continue
		}
		scopeSpans, _ := resource["scopeSpans"].([]any)
		for _, scopeAny := range scopeSpans {
			scope, ok := scopeAny.(map[string]any)
			if !ok {
				continue
			}
			spans, _ := scope["spans"].([]any)
			for _, spanAny := range spans {
				span, ok := spanAny.(map[string]any)
				if !ok {
					continue
				}
				if fact := spanFact(span, record, lifecycle, subjectID); fact != nil {
					facts = append(facts, *fact)
				}
			}
		}
	}
	return facts
}

// spanFact 单 span 规范化（Python spans.py:261 _span_fact）
func spanFact(span map[string]any, record map[string]any, lifecycle string, subjectID string) *SpanFact {
	traceID := stringOr(span["traceId"], stringOr(record["trace_id"], ""))
	spanID := stringOr(span["spanId"], stringOr(record["span_id"], ""))
	ref := StepRef{TraceID: traceID, SpanID: spanID, SubjectID: subjectID}
	if err := ref.Validate(); err != nil {
		return nil
	}
	attributes := attributeMap(span)
	kind := classify(span, attributes)
	status, _ := span["status"].(map[string]any)
	statusCode := int64(0)
	if status != nil {
		statusCode = toInt(status["code"])
	}
	var statusMessage *string
	if status != nil {
		if msg, ok := status["message"]; ok && msg != nil && fmt.Sprintf("%v", msg) != "" {
			msgStr := fmt.Sprintf("%v", msg)
			statusMessage = &msgStr
		}
	}
	toolNameAny := attributes["gen_ai.tool.name"]
	var toolName *string
	if toolNameAny != nil {
		toolNameStr := fmt.Sprintf("%v", toolNameAny)
		toolName = &toolNameStr
	}
	toolArguments := flexibleText(attributes["gen_ai.tool.call.arguments"])
	toolResult := flexibleText(attributes["gen_ai.tool.call.result"])
	var outputText *string
	hasToolCalls := false
	var inputUserText *string
	var outputToolCalls []ModelToolCall
	if kind == "inference" {
		text, tc := messageText(attributes["gen_ai.output.messages"])
		hasToolCalls = tc
		if text != "" {
			outputText = &text
		}
		inputUserText = lastUserText(attributes["gen_ai.input.messages"])
		outputToolCalls = modelToolCalls(attributes["gen_ai.output.messages"], spanID)
	}
	callIDAny := attributes["gen_ai.tool.call.id"]
	var callID *string
	if callIDAny != nil {
		callIDStr := fmt.Sprintf("%v", callIDAny)
		callID = &callIDStr
	}
	hasError := statusCode == statusCodeError
	if kind == "tool" && toolResultHasError(toolResult) {
		hasError = true
	}
	var turnNumber *int64
	if turnValue, ok := attributes[obs.UCTurnNumber]; ok && turnValue != nil {
		n := toInt(turnValue)
		turnNumber = &n
	}
	return &SpanFact{
		Ref:             ref,
		Name:            stringOr(span["name"], ""),
		Kind:            kind,
		StartNano:       toInt(span["startTimeUnixNano"]),
		EndNano:         toInt(span["endTimeUnixNano"]),
		Lifecycle:       lifecycle,
		HasError:        hasError,
		StatusMessage:   statusMessage,
		ToolName:        toolName,
		ToolArguments:   toolArguments,
		ToolResult:      toolResult,
		OutputText:      outputText,
		HasToolCalls:    hasToolCalls,
		TurnNumber:      turnNumber,
		InputUserText:   inputUserText,
		OutputToolCalls: outputToolCalls,
		ToolCallID:      callID,
	}
}

// ScanRules 对 scope 内 span 跑确定性规则（Python spans.py:318 scan_rules）
func ScanRules(spans []SpanFact) []RuleFinding {
	findings := []RuleFinding{}
	for _, span := range spans {
		if !span.HasError {
			continue
		}
		var code string
		var message string
		if span.Kind == "tool" {
			code = "tool_error"
			label := span.Name
			if span.ToolName != nil && *span.ToolName != "" {
				label = *span.ToolName
			}
			if label == "" {
				label = "tool"
			}
			source := span.ToolResult
			if source == nil {
				source = span.StatusMessage
			}
			message = fmt.Sprintf("Tool %s reported an error: %s", label, excerptText(source, 200))
		} else {
			code = "span_error"
			name := span.Name
			if name == "" {
				name = span.Ref.SpanID
			}
			message = fmt.Sprintf("Span %s ended with an error: %s", name, excerptText(span.StatusMessage, 200))
		}
		findings = append(findings, RuleFinding{Code: code, Message: strings.TrimSpace(message), Ref: span.Ref})
	}
	return findings
}

// SpanInterval 返回 spans 的最小起始与最大结束（Python spans.py:335 span_interval）
func SpanInterval(spans []SpanFact) (int64, int64) {
	start := spans[0].StartNano
	end := spans[0].EndNano
	if end < start {
		end = start
	}
	for _, span := range spans[1:] {
		if span.StartNano < start {
			start = span.StartNano
		}
		spanEnd := span.EndNano
		if spanEnd < span.StartNano {
			spanEnd = span.StartNano
		}
		if spanEnd > end {
			end = spanEnd
		}
	}
	return start, end
}

// sortFacts 按起始与 span_id 排序（Python ttse_evidence.py:47 排序键）
func sortFacts(facts []SpanFact) {
	sort.SliceStable(facts, func(i, j int) bool {
		if facts[i].StartNano != facts[j].StartNano {
			return facts[i].StartNano < facts[j].StartNano
		}
		return facts[i].Ref.SpanID < facts[j].Ref.SpanID
	})
}
