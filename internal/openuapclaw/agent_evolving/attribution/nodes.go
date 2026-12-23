package attribution

import (
	"bytes"
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// cjkThreshold CJK 字符占比阈值（nodes.py:20）
	cjkThreshold = 0.05
	// zhFieldLimit 中文摘要档字段截断（nodes.py:22）
	zhFieldLimit = 50
	// enFieldLimit 英文摘要档字段截断（nodes.py:23）
	enFieldLimit = 100
	// detailFieldLimit 详情档字段上限（nodes.py:24）
	detailFieldLimit = 1000
	// keywordContextChars 关键词命中上下文左右字符数（nodes.py:25）
	keywordContextChars = 40
	// keywordContentPreview 关键词结果内容预览长度（nodes.py:26）
	keywordContentPreview = 100
	// keywordDetailMaxHits 关键词详情展示命中上限（nodes.py:27）
	keywordDetailMaxHits = 30
	// overviewChunkSize overview 档分块大小（nodes.py:29）
	overviewChunkSize = 50
	// markerCapPerClass 每类标记数上限（nodes.py:30）
	markerCapPerClass = 5
	// errorNodeIdCap overview 错误行 id 上限（nodes.py:31）
	errorNodeIdCap = 20
	// landmarkCount 首尾地标行数（nodes.py:32）
	landmarkCount = 3
	// FieldWindowLimit 字段窗口单次可读的最大字符数（nodes.py:34，导出对齐 Python FIELD_WINDOW_LIMIT）
	FieldWindowLimit = 50_000
)

// fieldWindowFields 可开窗口的字段闭集（nodes.py:35）
var fieldWindowFields = map[string]bool{"content": true, "tool_calls": true}

// fileArgKeys 文件名参数键闭集——截断豁免，值原样保留（nodes.py:37）
var fileArgKeys = map[string]bool{
	"file_path": true, "path": true, "filename": true, "filepath": true,
	"target_file": true, "file": true, "abs_file_path": true, "abs_file_path_list": true,
	"file_name": true, "output_file": true, "input_file": true, "destination": true,
	"dest": true, "dst": true, "src": true, "source": true,
}

// errorPatterns 错误节点判定模式（nodes.py:56，匹配时统一小写）
var errorPatterns = []string{
	"traceback", "exception", "assertionerror", "panic", "non-zero exit",
	"syntaxerror", "keyerror", "valueerror", "typeerror", "importerror",
	"错误", "异常", "失败", "报错", "出错", "超时",
}

// userOrigins 用户信封 origin_kind 白名单（nodes.py:520）
var userOrigins = map[string]bool{"external_user_authored": true}

const (
	// teamMemberKind 团队成员行 kind（nodes.py:521）
	teamMemberKind = "team_member"
	// userEnvelopeType 用户信封 type 字段值
	userEnvelopeType = "user input"
)

// ──────────────────────────── 结构体 ────────────────────────────

// TrajectoryNode 一条可见轨迹行（消息行或工具行）（nodes.py:79）。
type TrajectoryNode struct {
	// NodeID 节点唯一标识
	NodeID string `json:"node_id"`
	// SubagentKey 所属 subagent 键
	SubagentKey string `json:"subagent_key"`
	// DisplayName 展示名
	DisplayName string `json:"display_name"`
	// Kind 主体种类
	Kind string `json:"kind"`
	// Role 行角色（user/assistant/tool/system）
	Role string `json:"role"`
	// Content 正文（可空）
	Content *string `json:"content,omitempty"`
	// ToolCalls 工具调用列表（assistant 行）
	ToolCalls []map[string]any `json:"tool_calls,omitempty"`
	// Name 工具名（tool 行）
	Name *string `json:"name,omitempty"`
	// ToolCallID 工具调用 id（tool 行）
	ToolCallID *string `json:"tool_call_id,omitempty"`
	// MessageID 关联消息 id
	MessageID *string `json:"message_id,omitempty"`
	// TraceID 追踪 id
	TraceID *string `json:"trace_id,omitempty"`
	// SpanID span id
	SpanID *string `json:"span_id,omitempty"`
	// CallID 调用 id
	CallID *string `json:"call_id,omitempty"`
	// StartTsNs 起始时间（纳秒）
	StartTsNs int64 `json:"start_ts_ns"`
	// EndTsNs 结束时间（纳秒）
	EndTsNs int64 `json:"end_ts_ns"`
	// SourceKind 行来源种类（默认 "msg"）
	SourceKind string `json:"source_kind"`
	// Error 运行时标记的错误位
	Error bool `json:"error"`
}

// WithNodeID 返回携带给定节点 id 的副本（nodes.py:105）。
func (n *TrajectoryNode) WithNodeID(nodeID string) *TrajectoryNode {
	copied := make([]map[string]any, len(n.ToolCalls))
	for i, call := range n.ToolCalls {
		copied[i] = copyMap(call)
	}
	node := *n
	node.NodeID = nodeID
	node.ToolCalls = copied
	return &node
}

// ──────────────────────────── 导出函数 ────────────────────────────

// DetectLanguage CJK 字符占比 ≥5% 判中文（nodes.py:122）。
func DetectLanguage(text string) string {
	if text == "" {
		return "en"
	}
	total := 0
	cjk := 0
	for _, r := range text {
		total++
		if (r >= 0x4E00 && r <= 0x9FFF) || (r >= 0x3400 && r <= 0x4DBF) {
			cjk++
		}
	}
	if total > 0 && float64(cjk)/float64(total) >= cjkThreshold {
		return "zh"
	}
	return "en"
}

// IsErrorNode 按规则判定是否为出错工具行（nodes.py:201）：
// error 位直接为真；role=tool 且内容含任一错误模式（不区分大小写）。
func IsErrorNode(node *TrajectoryNode) bool {
	if node.Error {
		return true
	}
	if node.Role != "tool" {
		return false
	}
	if node.Content == nil || *node.Content == "" {
		return false
	}
	lowered := strings.ToLower(*node.Content)
	for _, pattern := range errorPatterns {
		if strings.Contains(lowered, strings.ToLower(pattern)) {
			return true
		}
	}
	return false
}

// RenderSummary 摘要档：每节点一行截断摘要（nodes.py:214）。
// system/user/tool/assistant 的 content 与 assistant 的 tool_calls 按字段
// 截断（zh 50 / en 100 字符）；工具调用中的文件名参数值永不截断。
func RenderSummary(nodes []*TrajectoryNode, language string) map[string]any {
	limit := fieldLimit(language)
	rows := make([]map[string]any, 0, len(nodes))
	for _, node := range nodes {
		row := map[string]any{
			"node_id": node.NodeID,
			"role":    node.Role,
			"ts_ns":   node.StartTsNs,
		}
		if node.Content != nil {
			row["content"] = truncate(*node.Content, limit)
		}
		if len(node.ToolCalls) > 0 {
			row["tool_calls"] = truncateToolCalls(node.ToolCalls, limit)
		}
		if node.Name != nil {
			row["name"] = *node.Name
		}
		if node.ToolCallID != nil {
			row["tool_call_id"] = *node.ToolCallID
		}
		if node.MessageID != nil {
			row["message_id"] = *node.MessageID
		}
		rows = append(rows, row)
	}
	return map[string]any{
		"level":      "summary",
		"node_count": len(rows),
		"language":   language,
		"nodes":      rows,
	}
}

// RenderOverview overview 档：>500 行轨迹的坐标与规则锚点（nodes.py:243）。
// 仅返回 user 行、出错工具行（封顶）、分块标记与首尾地标。
func RenderOverview(nodes []*TrajectoryNode) map[string]any {
	userIDs := make([]string, 0)
	errorIDs := make([]string, 0)
	for _, node := range nodes {
		if node.Role == "user" {
			userIDs = append(userIDs, node.NodeID)
		}
		if IsErrorNode(node) {
			errorIDs = append(errorIDs, node.NodeID)
		}
	}
	errorTruncated := len(errorIDs) > errorNodeIdCap
	if len(errorIDs) > errorNodeIdCap {
		errorIDs = errorIDs[:errorNodeIdCap]
	}

	chunks := make([]map[string]any, 0)
	for start := 0; start < len(nodes); start += overviewChunkSize {
		chunkEnd := start + overviewChunkSize
		if chunkEnd > len(nodes) {
			chunkEnd = len(nodes)
		}
		chunkNodes := nodes[start:chunkEnd]
		markers := make([]map[string]any, 0)
		markersTruncated := false
		for _, markerKind := range markerKinds() {
			hits := make([]*TrajectoryNode, 0)
			for _, node := range chunkNodes {
				if markerKind.predicate(node) {
					hits = append(hits, node)
				}
			}
			if len(hits) > markerCapPerClass {
				hits = hits[:markerCapPerClass]
				markersTruncated = true
			}
			for _, node := range hits {
				markers = append(markers, map[string]any{
					"node_id": node.NodeID,
					"kind":    markerKind.kind,
					"brief":   markerKind.brief(node),
				})
			}
		}
		chunks = append(chunks, map[string]any{
			"node_range":        []string{chunkNodes[0].NodeID, chunkNodes[len(chunkNodes)-1].NodeID},
			"time_range":        map[string]any{"start_ns": chunkNodes[0].StartTsNs, "end_ns": chunkNodes[len(chunkNodes)-1].EndTsNs},
			"markers":           markers,
			"markers_truncated": markersTruncated,
		})
	}

	timeRange := map[string]any{}
	if len(nodes) > 0 {
		timeRange = map[string]any{"start_ns": nodes[0].StartTsNs, "end_ns": nodes[len(nodes)-1].EndTsNs}
	}
	landmarks := map[string]any{
		"first_nodes": landmarkList(nodes[:minInt(landmarkCount, len(nodes))]),
		"last_nodes":  landmarkList(nodes[maxInt(0, len(nodes)-landmarkCount):]),
	}
	var noteParts []string
	if errorTruncated {
		totalErrors := 0
		for _, node := range nodes {
			if IsErrorNode(node) {
				totalErrors++
			}
		}
		noteParts = append(noteParts, "出错行共 "+strconv.Itoa(totalErrors)+" 个，此处列前 "+strconv.Itoa(errorNodeIdCap)+"。")
	}
	result := map[string]any{
		"level":          "overview",
		"node_count":     len(nodes),
		"time_range":     timeRange,
		"user_node_ids":  userIDs,
		"error_node_ids": errorIDs,
		"chunks":         chunks,
		"landmarks":      landmarks,
		"drill_down": ("渐进式披露指引：从 user_node_ids / error_node_ids / markers 选定目标块 → " +
			"view_partial_trajectory(块首, 块尾) 看该段摘要级 → view_node_detail 看单行；" +
			"已知文本线索用 keyword_reg（正则）直接定位"),
	}
	if len(noteParts) > 0 {
		result["note"] = strings.Join(noteParts, " ")
	}
	return result
}

// RenderNodeField 返回节点字段的一个字符窗口（游标语义，nodes.py:375）。
// start 与 limit 是原始字段文本上的字符偏移；返回的 end 是实际停止偏移、
// has_more 指示是否还有后续，调用方把 end 作为下一次的 start 续读。
// start ≥ 总长不是错误：返回空窗口 has_more=false。
func RenderNodeField(node *TrajectoryNode, fieldName string, start, limit int) map[string]any {
	text := nodeFieldText(node, fieldName)
	total := len([]rune(text))
	if start >= total {
		return map[string]any{"text": "", "start": start, "end": start, "total_chars": total, "has_more": false}
	}
	runes := []rune(text)
	end := start + limit
	if end > total {
		end = total
	}
	return map[string]any{
		"text":        string(runes[start:end]),
		"start":       start,
		"end":         end,
		"total_chars": total,
		"has_more":    end < total,
	}
}

// RenderNodeDetail 详情档：各字段上限 1000 字符（nodes.py:393）。
// field_lengths 携带可开窗口字段的原始字符数，调用方据此判断被截断字段
// 还有多少内容、是否值得再调 view_node_field。
func RenderNodeDetail(node *TrajectoryNode) map[string]any {
	result := map[string]any{
		"node_id":     node.NodeID,
		"role":        node.Role,
		"origin":      node.SourceKind,
		"subagent":    map[string]any{"id": node.SubagentKey, "display_name": node.DisplayName, "kind": node.Kind},
		"start_ts_ns": node.StartTsNs,
		"end_ts_ns":   node.EndTsNs,
	}
	optionalFields := []struct {
		key   string
		value *string
	}{
		{"content", node.Content},
		{"name", node.Name},
		{"tool_call_id", node.ToolCallID},
		{"message_id", node.MessageID},
		{"trace_id", node.TraceID},
		{"span_id", node.SpanID},
		{"call_id", node.CallID},
	}
	for _, field := range optionalFields {
		if field.value == nil {
			continue
		}
		text := *field.value
		if len([]rune(text)) > detailFieldLimit {
			result[field.key] = truncate(text, detailFieldLimit) + "[truncated]"
		} else {
			result[field.key] = text
		}
	}
	if len(node.ToolCalls) > 0 {
		rendered := dumpsNoEscape(node.ToolCalls)
		if len([]rune(rendered)) > detailFieldLimit {
			result["tool_calls"] = truncate(rendered, detailFieldLimit) + "[truncated]"
		} else {
			result["tool_calls"] = node.ToolCalls
		}
	}
	fieldLengths := map[string]int{}
	if node.Content != nil {
		fieldLengths["content"] = len([]rune(*node.Content))
	}
	if len(node.ToolCalls) > 0 {
		fieldLengths["tool_calls"] = len([]rune(nodeFieldText(node, "tool_calls")))
	}
	result["field_lengths"] = fieldLengths
	return result
}

// UserRequestText 若节点是用户本人的消息则返回其原文，否则 nil（nodes.py:463）。
// 宿主把用户聊天消息包装为「一段前言 + JSON 信封」（"type":"user input" 或
// "origin_kind":"external_user_authored"），用户原话是信封的 content；
// 主 agent 的普通 user 行也算用户原话。团队成员派发、系统提醒、团队事件、
// 以 user 消息重放的工具结果都不算。
func UserRequestText(node *TrajectoryNode) *string {
	if node.Role != "user" || node.Kind == teamMemberKind || node.Content == nil {
		return nil
	}
	text := strings.TrimSpace(*node.Content)
	if start := strings.Index(text, "{"); start >= 0 {
		envelope, ok := rawDecodeObject(text[start:])
		if ok {
			if content, isStr := envelope["content"].(string); isStr {
				if envelope["type"] == userEnvelopeType || userOrigins[stringOf(envelope["origin_kind"])] {
					trimmed := strings.TrimSpace(content)
					if trimmed == "" {
						return nil
					}
					return &trimmed
				}
				return nil
			}
		}
	}
	if (node.Kind == "main_agent" || node.Kind == "main") && text != "" &&
		!strings.HasPrefix(text, "<") && !strings.HasPrefix(text, "[") && !strings.HasPrefix(text, "{") {
		return &text
	}
	return nil
}

// UserRequestNodes 用户本人的消息按时间序去重列表（nodes.py:492）：
// 同文本只保留一行；untilNs 丢弃其后发出的消息（那是后续任务的请求）。
func UserRequestNodes(nodesBySubagent map[string][]*TrajectoryNode, untilNs *int64) []*TrajectoryNode {
	var rows []*TrajectoryNode
	for _, nodes := range nodesBySubagent {
		rows = append(rows, nodes...)
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].StartTsNs < rows[j].StartTsNs })
	found := make([]*TrajectoryNode, 0)
	seen := make(map[string]bool)
	for _, node := range rows {
		text := UserRequestText(node)
		if text == nil || seen[*text] {
			continue
		}
		if untilNs != nil && node.StartTsNs > 0 && node.StartTsNs > *untilNs {
			continue
		}
		seen[*text] = true
		found = append(found, node)
	}
	return found
}

// SearchKeyword 按正则检索节点文本（nodes.py:517，re.search 语义、忽略大小写）。
// 全局命中 <30 条时每条返回 node_id/content 预览/±40 字符上下文；
// ≥30 条时只返回各主体计数并附收紧正则的提示。
func SearchKeyword(nodesBySubagent map[string][]*TrajectoryNode, pattern string) map[string]any {
	compiled, err := regexp.Compile("(?i)" + pattern)
	if err != nil {
		return map[string]any{"error": "invalid regular expression: " + err.Error()}
	}
	hits := map[string][]map[string]any{}
	total := 0
	// Python 遍历 dict 保持插入序，Go map 无序——按主体键排序保证确定性
	subagents := make([]string, 0, len(nodesBySubagent))
	for subagent := range nodesBySubagent {
		subagents = append(subagents, subagent)
	}
	sort.Strings(subagents)
	for _, subagent := range subagents {
		subjectHits := make([]map[string]any, 0)
		for _, node := range nodesBySubagent[subagent] {
			text := nodeText(node)
			loc := compiled.FindStringIndex(text)
			if loc == nil {
				continue
			}
			total++
			context := excerpt(text, loc[0], loc[1])
			subjectHits = append(subjectHits, map[string]any{
				"node_id":   node.NodeID,
				"content":   truncate(derefString(node.Content), keywordContentPreview),
				"tool_name": node.Name,
				"context":   context,
			})
		}
		if len(subjectHits) > 0 {
			hits[subagent] = subjectHits
		}
	}
	if total >= keywordDetailMaxHits {
		counts := make([]map[string]any, 0, len(hits))
		for _, subagent := range subagents {
			if hits, ok := hits[subagent]; ok {
				counts = append(counts, map[string]any{"subagent_id": subagent, "count": len(hits)})
			}
		}
		return map[string]any{
			"counts": counts,
			"total":  total,
			"note":   "匹配上过多节点无法展示详情，建议收紧正则匹配约束",
		}
	}
	return map[string]any{"results": hits, "total": total}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// markerKind 一种 overview 标记的判定与简述（nodes.py:309 _marker_kinds 成员）。
type markerKind struct {
	kind      string
	predicate func(*TrajectoryNode) bool
	brief     func(*TrajectoryNode) string
}

// markerKinds overview 标记三类：user 行 / assistant 工具调用 / 出错行。
func markerKinds() []markerKind {
	return []markerKind{
		{
			kind:      "user",
			predicate: func(n *TrajectoryNode) bool { return n.Role == "user" },
			brief:     func(n *TrajectoryNode) string { return truncate(derefString(n.Content), 100) },
		},
		{
			kind:      "tool_call",
			predicate: func(n *TrajectoryNode) bool { return len(n.ToolCalls) > 0 && n.Role == "assistant" },
			brief:     briefToolCall,
		},
		{
			kind:      "error",
			predicate: IsErrorNode,
			brief:     func(n *TrajectoryNode) string { return truncate(derefString(n.Content), 100) },
		},
	}
}

// briefToolCall 工具调用标记简述：工具名 + 首个文件参数。
func briefToolCall(node *TrajectoryNode) string {
	call := node.ToolCalls[0]
	name := stringOf(call["name"])
	if name == "" {
		if function, ok := call["function"].(map[string]any); ok {
			name = stringOf(function["name"])
		}
	}
	if name == "" {
		name = "?"
	}
	arg := firstFileArg(call)
	suffix := ""
	if arg != "" {
		suffix = "(" + truncate(arg, 50) + ")"
	}
	return "tool_call: " + name + suffix
}

// landmarkBrief 地标行简述。
func landmarkBrief(node *TrajectoryNode) string {
	if node.Role == "assistant" && len(node.ToolCalls) > 0 {
		call := node.ToolCalls[0]
		name := stringOf(call["name"])
		if name == "" {
			if function, ok := call["function"].(map[string]any); ok {
				name = stringOf(function["name"])
			}
		}
		if name == "" {
			name = "?"
		}
		return "tool_call: " + name
	}
	return truncate(derefString(node.Content), 100)
}

// landmarkList 组装地标行列表。
func landmarkList(nodes []*TrajectoryNode) []map[string]any {
	list := make([]map[string]any, 0, len(nodes))
	for _, node := range nodes {
		list = append(list, map[string]any{
			"node_id": node.NodeID,
			"role":    node.Role,
			"brief":   landmarkBrief(node),
		})
	}
	return list
}

// firstFileArg 提取工具调用的首个文件名参数值（nodes.py:342）。
func firstFileArg(toolCall map[string]any) string {
	var arguments any
	if function, ok := toolCall["function"].(map[string]any); ok {
		arguments = function["arguments"]
	} else {
		arguments = toolCall["arguments"]
	}
	if text, isStr := arguments.(string); isStr {
		var parsed any
		if json.Unmarshal([]byte(text), &parsed) != nil {
			return ""
		}
		arguments = parsed
	}
	obj, ok := arguments.(map[string]any)
	if !ok {
		return ""
	}
	for key, value := range obj {
		if fileArgKeys[key] {
			if text, isStr := value.(string); isStr {
				return truncate(text, 200)
			}
			return truncate(stringOf(value), 200)
		}

	}
	return ""
}

// nodeFieldText 可开窗口字段的原始文本（nodes.py:360）。
// tool_calls 的渲染与详情档完全一致（一段 JSON 文本），两层共享同一来源。
func nodeFieldText(node *TrajectoryNode, fieldName string) string {
	if fieldName == "tool_calls" {
		if len(node.ToolCalls) == 0 {
			return ""
		}
		return dumpsNoEscape(node.ToolCalls)
	}
	if node.Content != nil {
		return *node.Content
	}
	return ""
}

// truncate 按字符数截断（Python len(str) 代码点语义，nodes.py:134）。
func truncate(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}

// fieldLimit 摘要档字段上限按语言分支（nodes.py:130）。
func fieldLimit(language string) int {
	normalized := strings.ToLower(strings.TrimSpace(language))
	if normalized == "zh" || normalized == "cn" {
		return zhFieldLimit
	}
	return enFieldLimit
}

// truncateToolCalls 截断工具调用字段；文件名参数值原样保留（nodes.py:148）。
func truncateToolCalls(toolCalls []map[string]any, limit int) []map[string]any {
	result := make([]map[string]any, 0, len(toolCalls))
	for _, call := range toolCalls {
		item := make(map[string]any, len(call))
		for key, value := range call {
			if key == "arguments" {
				item[key] = truncateArguments(value, limit)
			} else if key == "function" {
				function, ok := value.(map[string]any)
				if !ok {
					item[key] = truncate(stringOf(value), limit)
					continue
				}
				fn := make(map[string]any, len(function))
				for fkey, fvalue := range function {
					if fkey == "arguments" {
						fn[fkey] = truncateArguments(fvalue, limit)
					} else {
						fn[fkey] = truncate(stringOf(fvalue), limit)
					}
				}
				item[key] = fn
			} else {
				item[key] = truncate(stringOf(value), limit)
			}
		}
		result = append(result, item)
	}
	return result
}

// truncateArguments 截断工具调用参数，豁免文件名参数值（nodes.py:174）。
func truncateArguments(arguments any, limit int) any {
	switch typed := arguments.(type) {
	case string:
		var parsed any
		if json.Unmarshal([]byte(typed), &parsed) != nil {
			return truncate(typed, limit)
		}
		return truncateArguments(parsed, limit)
	case map[string]any:
		result := make(map[string]any, len(typed))
		for key, value := range typed {
			if fileArgKeys[key] {
				result[key] = value
			} else {
				result[key] = truncateArguments(value, limit)
			}
		}
		return result
	case []any:
		result := make([]any, len(typed))
		for i, value := range typed {
			result[i] = truncateArguments(value, limit)
		}
		return result
	default:
		return truncate(stringOf(arguments), limit)
	}
}

// nodeText 节点全文：content 与 tool_calls JSON 以换行拼接（nodes.py:445）。
func nodeText(node *TrajectoryNode) string {
	var parts []string
	if node.Content != nil && *node.Content != "" {
		parts = append(parts, *node.Content)
	}
	if len(node.ToolCalls) > 0 {
		parts = append(parts, dumpsNoEscape(node.ToolCalls))
	}
	return strings.Join(parts, "\n")
}

// rawDecodeObject 从文本起始处解析一个 JSON 对象（raw_decode 等价）；
// 前导空白容忍，解析失败返回 false。
func rawDecodeObject(text string) (map[string]any, bool) {
	decoder := json.NewDecoder(strings.NewReader(text))
	var obj map[string]any
	if err := decoder.Decode(&obj); err != nil {
		return nil, false
	}
	return obj, true
}

// excerpt 命中摘录：左右各 40 字符上下文（nodes.py:564）。
// start/end 为正则字节偏移，内部换算为字符偏移（Python re 语义）。
func excerpt(text string, byteStart, byteEnd int) string {
	runes := []rune(text)
	start := runeIndexAtByte(text, byteStart)
	end := runeIndexAtByte(text, byteEnd)
	leftStart := start - keywordContextChars
	if leftStart < 0 {
		leftStart = 0
	}
	rightEnd := end + keywordContextChars
	if rightEnd > len(runes) {
		rightEnd = len(runes)
	}
	left := string(runes[leftStart:start])
	right := string(runes[end:rightEnd])
	return "..." + left + string(runes[start:end]) + right + "..."
}

// runeIndexAtByte 把字节偏移换算为字符（rune）偏移。
func runeIndexAtByte(text string, byteOffset int) int {
	if byteOffset >= len(text) {
		return len([]rune(text))
	}
	return utf8.RuneCountInString(text[:byteOffset])
}

// dumpsNoEscape json.dumps(ensure_ascii=False) 等价序列化。
func dumpsNoEscape(value any) string {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return ""
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

// derefString 解引用可空字符串，nil 返回空串。
func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// stringOf 把 any 转字符串（nil 返回空串）。
func stringOf(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return toString(v)
}

// toString 兜底字符串化（Python str() 等价的常用分支）。
func toString(v any) string {
	switch typed := v.(type) {
	case string:
		return typed
	case nil:
		return ""
	case bool:
		if typed {
			return "True"
		}
		return "False"
	case float64:
		return strconv.FormatFloat(typed, 'g', -1, 64)
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	default:
		data, err := json.Marshal(typed)
		if err != nil {
			return ""
		}
		return string(data)
	}
}

// minInt 返回较小值。
func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// maxInt 返回较大值。
func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
