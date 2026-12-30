package attribution

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	obs "github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_teams/observability"
)

// SnapshotSchemaVersion 节点池构建协议版本（snapshot.py:29）。
const SnapshotSchemaVersion = 1

// nodeFields 投影保留的消息字段闭集（snapshot.py:31 _NODE_FIELDS）。
var nodeFields = map[string]struct{}{"content": {}, "name": {}, "tool_calls": {}, "tool_call_id": {}}

// toolSourceEntry 工具来源索引条目（snapshot.py:127 索引值六元组）。
type toolSourceEntry struct {
	traceID *string
	spanID  *string
	callID  string
	startNs int64
	endNs   int64
	errored bool
}

// llmSourceEntry LLM 来源索引条目（snapshot.py:147 索引值四元组）。
type llmSourceEntry struct {
	traceID *string
	spanID  *string
	startNs int64
	endNs   int64
}

// messageSourceEntry 窗口提交消息来源条目（snapshot.py:297 五元组）。
type messageSourceEntry struct {
	messageID string
	traceID   *string
	spanID    *string
	startNs   int64
	endNs     int64
}

// NodeRange 单主体闭时间区间（Python slice_nodes_by_range 的 (subagent,
// start_ts, end_ts) 三元组参数的 Go 载体；diagnosis.SubjectRange 的底层等价
// 形态——attribution 为底层纯包不反向依赖 diagnosis，见 spec 对照表）。
type NodeRange struct {
	// SubjectID 主体标识
	SubjectID string
	// StartTs 区间起点（含）
	StartTs int64
	// EndTs 区间终点（含）
	EndTs int64
}

// messageSignature 窗口消息签名（snapshot.py:42 三元组）。
type messageSignature struct {
	role        string
	contentJSON string
	callIDs     string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// BuildSubjectNodes 把一个主体的记录投影为有序轨迹节点（snapshot.py:284）。
// 消息来自窗口投影规范链；各节点来源 id（消息行=提交 span、工具行=工具
// span、未确认补全=llm span）随行附带供宿主查询与前端高亮。从未进入窗口
// 提交的消息（一轮的最终答复）以 turn span 的 span.input/output 属性兜底恢复。
func BuildSubjectNodes(records []map[string]any, subjectID, displayName, kind, sessionID string) []*TrajectoryNode {
	traj := subjectTrajectory(records, sessionID)
	projected, _, _ := trajectory.ProjectTrajectoryMessages(traj, nodeFields, false)

	windowEntries := commitWindowMessages(records)
	messageSources := make(map[messageSignature]messageSourceEntry)
	for _, entry := range windowEntries {
		identity := trajectory.SpanIdentityOf(entry.span)
		var commitTraceID, commitSpanID *string
		if identity != nil {
			commitTraceID = strPtrOrNil2(identity.TraceID)
			commitSpanID = strPtrOrNil2(identity.SpanID)
		}
		if _, exists := messageSources[entry.signature]; !exists {
			messageSources[entry.signature] = messageSourceEntry{
				messageID: stringOf(entry.message["message_id"]),
				traceID:   commitTraceID,
				spanID:    commitSpanID,
				startNs:   snapshotTime(entry.span, "startTimeUnixNano"),
				endNs:     snapshotTime(entry.span, "endTimeUnixNano"),
			}
		}
	}
	toolIndex := toolSourceIndex(records)
	llmByCall, llmBySignature := llmSourceIndex(records)

	usedSignatures := make(map[messageSignature]bool)
	nodes := make([]*TrajectoryNode, 0)
	for _, message := range projected {
		role := stringOf(message["role"])
		if role == "" {
			role = "unknown"
		}
		signature := messageSignatureOf(message)
		var messageID, traceID, spanID, callID *string
		var startNs, endNs int64
		sourceKind := "msg"
		errored := false
		if role == "tool" && signature.callIDs != "" {
			if entry, ok := toolIndex[signature.callIDs]; ok {
				traceID, spanID, callID = entry.traceID, entry.spanID, &entry.callID
				startNs, endNs, errored = entry.startNs, entry.endNs, entry.errored
				sourceKind = "tool"
			}
		} else if source, ok := messageSources[signature]; ok && !usedSignatures[signature] {
			messageID = strPtrOrNil2(source.messageID)
			traceID, spanID = source.traceID, source.spanID
			startNs, endNs = source.startNs, source.endNs
			usedSignatures[signature] = true
			sourceKind = "msg"
			if role == "assistant" {
				// 回复的提交可以远晚于回复本身：窗口在下一个用户轮到来时才提交，
				// 提交派生时间戳会把回答推到用户选定时刻之后。llm span 记录了
				// 回复的真实产出时间；优先采用该时间窗，同时保留提交的身份 id。
				if produced, ok := llmBySignature[signature]; ok {
					startNs, endNs = produced.startNs, produced.endNs
				}
			}
		} else if role == "assistant" {
			sourceKind = "llm"
			var llmSource *llmSourceEntry
			for _, call := range messageListOf(message["tool_calls"]) {
				callIDValue := trajectory.ToolCallID(call)
				if callIDValue == nil {
					continue
				}
				callIDStr := stringOf(callIDValue)
				if entry, ok := llmByCall[callIDStr]; ok {
					llmSource = &entry
					callID = &callIDStr
					break
				}
			}
			if llmSource == nil {
				if entry, ok := llmBySignature[signature]; ok {
					llmSource = &entry
				}
			}
			if llmSource != nil {
				traceID, spanID = llmSource.traceID, llmSource.spanID
				startNs, endNs = llmSource.startNs, llmSource.endNs
			}
		}
		var toolCallIDValue *string
		if role == "tool" {
			toolCallIDValue = &signature.callIDs
		}
		var content *string
		if message["content"] != nil {
			content = strPtrOrNil2(stringOf(message["content"]))
		}
		var name *string
		if stringOf(message["name"]) != "" {
			name = strPtrOrNil2(stringOf(message["name"]))
		}
		nodes = append(nodes, &TrajectoryNode{
			NodeID:      "",
			SubagentKey: subjectID,
			DisplayName: displayName,
			Kind:        kind,
			Role:        role,
			Content:     content,
			ToolCalls:   copyToolCalls(messageListOf(message["tool_calls"])),
			Name:        name,
			ToolCallID:  toolCallIDValue,
			MessageID:   messageID,
			TraceID:     traceID,
			SpanID:      spanID,
			CallID:      callID,
			StartTsNs:   startNs,
			EndTsNs:     endNs,
			SourceKind:  sourceKind,
			Error:       errored,
		})
	}
	return appendTurnFallbackNodes(nodes, records, subjectID, displayName, kind)
}

// BuildNodesFromSnapshot 从 trajectory_snapshot.json 载荷按主体构建节点池
// （snapshot.py:387）。非映射载荷报错；主体的 records 必须是列表。
func BuildNodesFromSnapshot(snapshot map[string]any) (map[string][]*TrajectoryNode, error) {
	if snapshot == nil {
		return nil, fmt.Errorf("snapshot must be a mapping")
	}
	sessionID := stringOf(snapshot["session_id"])
	if sessionID == "" {
		sessionID = "snapshot"
	}
	result := make(map[string][]*TrajectoryNode)
	for _, subjectAny := range listOf(snapshot["subjects"]) {
		subject, ok := subjectAny.(map[string]any)
		if !ok {
			continue
		}
		subjectID := stringOf(subject["subject_id"])
		if subjectID == "" {
			continue
		}
		// records 缺失按空列表处理；存在但非列表则跳过该主体（Python isinstance 校验）
		rawRecords, hasRecords := subject["records"]
		if hasRecords && rawRecords != nil {
			if _, isList := rawRecords.([]any); !isList {
				if _, isTyped := rawRecords.([]map[string]any); !isTyped {
					continue
				}
			}
		}
		records := make([]map[string]any, 0)
		for _, recordAny := range listOf(rawRecords) {
			if record, ok := recordAny.(map[string]any); ok {
				records = append(records, record)
			}
		}
		displayName := stringOf(subject["display_name"])
		if displayName == "" {
			displayName = subjectID
		}
		kind := stringOf(subject["kind"])
		if kind == "" {
			kind = "subagent"
		}
		result[subjectID] = BuildSubjectNodes(records, subjectID, displayName, kind, sessionID)
	}
	return result, nil
}

// SlicedNodes 切片后的每主体节点池，附带 user_requests 与 whole
// （snapshot.py:412）。user_requests 是整会话用户的原话消息（切片前取得）：
// 任务来自它们，即便选定窗口晚于请求或只覆盖团队成员；whole 是切片前全部
// 主体的节点：交付物按其最终版本评审。
type SlicedNodes struct {
	// Nodes 切片后的节点池（每主体至多一个闭区间）
	Nodes map[string][]*TrajectoryNode
	// UserRequests 整会话用户原话消息（切片前）
	UserRequests []*TrajectoryNode
	// Whole 切片前全部主体节点
	Whole map[string][]*TrajectoryNode
}

// SliceNodesByRange 把节点切到闭窗口 [start_ts, end_ts]（snapshot.py:431）。
// 节点入选要求窗口完整覆盖其 [start, end] 区间——结束晚于选定端点的回复
// 即便起点落在窗口内也排除；end_ts_ns==0 的节点只按起点判定。
// 每主体至多一个区间；未选中主体整体出局（提案 §2.3）。
func SliceNodesByRange(nodesBySubagent map[string][]*TrajectoryNode, ranges []NodeRange) *SlicedNodes {
	rangeMap := make(map[string][2]int64, len(ranges))
	for _, item := range ranges {
		rangeMap[item.SubjectID] = [2]int64{item.StartTs, item.EndTs}
	}
	result := &SlicedNodes{
		Nodes:        make(map[string][]*TrajectoryNode),
		UserRequests: UserRequestNodes(nodesBySubagent, nil),
		Whole:        nodesBySubagent,
	}
	for subagent, nodes := range nodesBySubagent {
		window, ok := rangeMap[subagent]
		if !ok {
			continue
		}
		startTs, endTs := window[0], window[1]
		sliced := make([]*TrajectoryNode, 0, len(nodes))
		for _, node := range nodes {
			if startTs <= node.StartTsNs && (node.EndTsNs == 0 || node.EndTsNs <= endTs) {
				sliced = append(sliced, node)
			}
		}
		result.Nodes[subagent] = sliced
	}
	return result
}

// NodeNativeKey 返回节点的复合 <kind>:<native_id> 映射键（snapshot.py:466）。
func NodeNativeKey(node *TrajectoryNode) string {
	if node.SourceKind == "msg" && node.MessageID != nil {
		return "msg:" + *node.MessageID
	}
	if node.SourceKind == "tool" && node.TraceID != nil && node.SpanID != nil {
		suffix := ""
		if node.CallID != nil {
			suffix = ":" + *node.CallID
		}
		return "tool:" + *node.TraceID + ":" + *node.SpanID + suffix
	}
	if node.SourceKind == "llm" && node.TraceID != nil && node.SpanID != nil {
		return "llm:" + *node.TraceID + ":" + *node.SpanID
	}
	if node.SourceKind == "turn" && node.TraceID != nil && node.SpanID != nil {
		return "turn:" + *node.TraceID + ":" + *node.SpanID + ":" + node.Role
	}
	return "hash:" + node.SubagentKey + ":" + node.Role + ":" + strconv.FormatInt(node.StartTsNs, 10)
}

// AssignNodeIDs 分配稳定的 <subagent_key>:<seq> id，复用既有映射
// （snapshot.py:484）。已映射节点保留原 seq；新节点从 max_seq+1 续编，
// 快照刷新间 id 保持稳定。返回重编后的节点与更新后的映射。
func AssignNodeIDs(nodesBySubagent map[string][]*TrajectoryNode, previousMapping map[string]map[string]int) (map[string][]*TrajectoryNode, map[string]map[string]int) {
	updated := make(map[string]map[string]int, len(previousMapping))
	for subject, entries := range previousMapping {
		copied := make(map[string]int, len(entries))
		for k, v := range entries {
			copied[k] = v
		}
		updated[subject] = copied
	}
	assigned := make(map[string][]*TrajectoryNode, len(nodesBySubagent))
	for subagent, nodes := range nodesBySubagent {
		subjectMap, ok := updated[subagent]
		if !ok {
			subjectMap = make(map[string]int)
			updated[subagent] = subjectMap
		}
		maxSeq := -1
		for _, seq := range subjectMap {
			if seq > maxSeq {
				maxSeq = seq
			}
		}
		usedKeys := make(map[string]bool)
		subjectNodes := make([]*TrajectoryNode, 0, len(nodes))
		for _, node := range nodes {
			key := NodeNativeKey(node)
			var seq int
			if existing, mapped := subjectMap[key]; mapped && !usedKeys[key] {
				seq = existing
				usedKeys[key] = true
			} else {
				maxSeq++
				seq = maxSeq
				subjectMap[key] = seq
			}
			subjectNodes = append(subjectNodes, node.WithNodeID(subagent+":"+strconv.Itoa(seq)))
		}
		assigned[subagent] = subjectNodes
	}
	return assigned, updated
}

// DetectTrajectoryLanguage 从节点文本的有界采样判轨迹语言（snapshot.py:518）。
func DetectTrajectoryLanguage(nodesBySubagent map[string][]*TrajectoryNode) string {
	var sample []string
	for _, nodes := range nodesBySubagent {
		for _, node := range nodes {
			if node.Content != nil {
				sample = append(sample, truncate(*node.Content, 200))
			}
			if len(sample) >= 40 {
				break
			}
		}
		if len(sample) >= 40 {
			break
		}
	}
	return DetectLanguage(strings.Join(sample, "\n"))
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// subjectTrajectory 把单主体记录包装为 Trajectory（snapshot.py:33）。
func subjectTrajectory(records []map[string]any, sessionID string) *trajectory.Trajectory {
	payload := map[string]any{
		"resourceSpans": []any{
			map[string]any{
				"resource": map[string]any{
					"attributes": []any{
						map[string]any{
							"key":   trajectory.TrajectoryID,
							"value": map[string]any{"stringValue": sessionID + "-snapshot"},
						},
					},
				},
				"scopeSpans": []any{map[string]any{"spans": records}},
			},
		},
	}
	normalized, err := trajectory.NormalizeOTLP(payload)
	if err != nil {
		return &trajectory.Trajectory{}
	}
	result, err := trajectory.FromOTLP(normalized)
	if err != nil {
		return &trajectory.Trajectory{}
	}
	return result
}

// snapshotTime 读取 span 时间字段，非法归 0（snapshot.py:49）。
func snapshotTime(span map[string]any, field string) int64 {
	switch v := span[field].(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case float64:
		return int64(v)
	case string:
		parsed, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return 0
		}
		return parsed
	default:
		return 0
	}
}

// messageSignatureOf 一条窗口消息的签名（snapshot.py:42）：
// (role, content-json-排序键, tool-call-ids)。
func messageSignatureOf(message map[string]any) messageSignature {
	role := stringOf(message["role"])
	if role == "" {
		role = "unknown"
	}
	if role == "tool" {
		return messageSignature{role: role, contentJSON: "", callIDs: stringOf(message["tool_call_id"])}
	}
	contentJSON := ""
	if message["content"] != nil {
		contentJSON = sortedJSON(message["content"])
	}
	var callIDs []string
	for _, call := range messageListOf(message["tool_calls"]) {
		id := trajectory.ToolCallID(call)
		if id != nil {
			callIDs = append(callIDs, stringOf(id))
		}
	}
	sort.Strings(callIDs)
	return messageSignature{role: role, contentJSON: contentJSON, callIDs: strings.Join(callIDs, ",")}
}

// commitWindowMessages 收集全部已提交窗口消息 (签名, 消息, span)
// （snapshot.py:58）。
type windowEntry struct {
	signature messageSignature
	message   map[string]any
	span      map[string]any
}

// commitWindowMessages 从轨迹记录中筛出上下文窗口提交事件并整理成窗口条目列表。
func commitWindowMessages(records []map[string]any) []windowEntry {
	result := make([]windowEntry, 0)
	for _, event := range trajectory.IterTrajectoryEvents(records) {
		if event.EventKind != trajectory.ContextWindowCommit {
			continue
		}
		messages := make([]map[string]any, 0)
		if stated, ok := event.Payload["messages"].([]any); ok {
			for _, item := range stated {
				if message, isMap := item.(map[string]any); isMap {
					messages = append(messages, message)
				}
			}
		} else {
			for _, deltaAny := range listOf(event.Payload["delta"]) {
				operation, ok := deltaAny.(map[string]any)
				if !ok || stringOf(operation["op"]) != "insert" {
					continue
				}
				if message, isMap := operation["message"].(map[string]any); isMap {
					messages = append(messages, message)
				}
			}
		}
		for _, message := range messages {
			if stringOf(message["message_id"]) != "" {
				result = append(result, windowEntry{signature: messageSignatureOf(message), message: message, span: event.Span})
			}
		}
	}
	return result
}

// toolSourceIndex call_id → 工具 span 来源（snapshot.py:105）。
func toolSourceIndex(records []map[string]any) map[string]toolSourceEntry {
	index := make(map[string]toolSourceEntry)
	for _, span := range records {
		if trajectory.SpanCategory(span) != "tool" {
			continue
		}
		call := trajectory.ReadToolCall(span)
		callID := call["id"]
		if callID == nil {
			continue
		}
		callIDStr := stringOf(callID)
		identity := trajectory.SpanIdentityOf(span)
		var traceID, spanID *string
		if identity != nil {
			traceID = strPtrOrNil2(identity.TraceID)
			spanID = strPtrOrNil2(identity.SpanID)
		}
		statusCode := strings.ToUpper(stringOf(trajectory.SpanStatus(span)["code"]))
		errored := statusCode == "ERROR" || statusCode == "STATUS_CODE_ERROR" || call["error"] != nil
		index[callIDStr] = toolSourceEntry{
			traceID: traceID, spanID: spanID, callID: callIDStr,
			startNs: snapshotTime(span, "startTimeUnixNano"),
			endNs:   snapshotTime(span, "endTimeUnixNano"),
			errored: errored,
		}
	}
	return index
}

// llmSourceIndex llm span 产出按 call id 与签名映射到 span 身份（snapshot.py:146）。
func llmSourceIndex(records []map[string]any) (map[string]llmSourceEntry, map[messageSignature]llmSourceEntry) {
	byCall := make(map[string]llmSourceEntry)
	bySignature := make(map[messageSignature]llmSourceEntry)
	for _, span := range records {
		if trajectory.SpanCategory(span) != "llm" || trajectory.IsCompactionSpan(span) {
			continue
		}
		identity := trajectory.SpanIdentityOf(span)
		var traceID, spanID *string
		if identity != nil {
			traceID = strPtrOrNil2(identity.TraceID)
			spanID = strPtrOrNil2(identity.SpanID)
		}
		startNs := snapshotTime(span, "startTimeUnixNano")
		endNs := snapshotTime(span, "endTimeUnixNano")
		_, completions := trajectory.ReadLLMExchange(span)
		for _, message := range completions {
			for _, call := range messageListOf(message["tool_calls"]) {
				callID := trajectory.ToolCallID(call)
				if callID != nil {
					key := stringOf(callID)
					if _, exists := byCall[key]; !exists {
						byCall[key] = llmSourceEntry{traceID: traceID, spanID: spanID, startNs: startNs, endNs: endNs}
					}
				}
			}
			signature := messageSignatureOf(message)
			if stringOf(message["role"]) == "assistant" && signature.contentJSON != "" {
				if _, exists := bySignature[signature]; !exists {
					bySignature[signature] = llmSourceEntry{traceID: traceID, spanID: spanID, startNs: startNs, endNs: endNs}
				}
			}
		}
	}
	return byCall, bySignature
}

// unwrapSpanIO 归一 turn span 的输入/输出属性为纯文本（snapshot.py:185）。
// 单键包装 {'output':...}/{'input':...}（Python 字面量串或已解码映射）解开，
// 其余原样通过。
func unwrapSpanIO(value any) *string {
	if obj, ok := value.(map[string]any); ok && len(obj) == 1 {
		for onlyKey, onlyValue := range obj {
			if (onlyKey == "input" || onlyKey == "output") && stringOf(onlyValue) != "" {
				if text, isStr := onlyValue.(string); isStr && text != "" {
					return &text
				}
			}
		}
	}
	text, isStr := value.(string)
	if !isStr {
		return nil
	}
	stripped := strings.TrimSpace(text)
	if strings.HasPrefix(stripped, "{") && strings.HasSuffix(stripped, "}") {
		var parsed map[string]any
		if json.Unmarshal([]byte(stripped), &parsed) == nil && len(parsed) == 1 {
			for onlyKey, onlyValue := range parsed {
				if (onlyKey == "input" || onlyKey == "output") && onlyValue != nil {
					if inner, isStr := onlyValue.(string); isStr && inner != "" {
						return &inner
					}
				}
			}
		}
	}
	if text == "" {
		return nil
	}
	return &text
}

// turnIO 取一个 record.kind=turn span 的 (input, output) 文本（snapshot.py:215）。
func turnIO(span map[string]any) (*string, *string) {
	attributes := trajectory.SpanAttributes(span)
	if stringOf(attributes[obs.UCTrajectoryRecordKind]) != "turn" {
		return nil, nil
	}
	return unwrapSpanIO(attributes[obs.UCSpanInput]), unwrapSpanIO(attributes[obs.UCSpanOutput])
}

// appendTurnFallbackNodes 追加窗口提交链未见的 turn span IO 消息（snapshot.py:230）。
// 最终答复（或用户消息）从未进入 context.window.commit 的轮次只存活在其
// turn span 的 span.input/output 属性中；这里投影为 user/assistant 节点。
// 已存在于投影节点中的内容（提交正常落地的常态）去重不重复出现。
func appendTurnFallbackNodes(nodes []*TrajectoryNode, records []map[string]any, subjectID, displayName, kind string) []*TrajectoryNode {
	existing := make(map[string]bool)
	for _, node := range nodes {
		if node.Content != nil {
			existing[node.Role+"\x00"+*node.Content] = true
		}
	}
	type fallbackEntry struct {
		node *TrajectoryNode
	}
	var fallback []fallbackEntry
	for _, span := range records {
		inputText, outputText := turnIO(span)
		identity := trajectory.SpanIdentityOf(span)
		var traceID, spanID *string
		if identity != nil {
			traceID = strPtrOrNil2(identity.TraceID)
			spanID = strPtrOrNil2(identity.SpanID)
		}
		startNs := snapshotTime(span, "startTimeUnixNano")
		endNs := snapshotTime(span, "endTimeUnixNano")
		// 输入消息在轮开始时到达；输出答复在轮结束时产出——各用 turn span
		// 自己的边保持节点时序位置。
		edges := []struct {
			role string
			text *string
			tsNs int64
		}{{"user", inputText, startNs}, {"assistant", outputText, endNs}}
		for _, edge := range edges {
			if edge.text == nil || *edge.text == "" {
				continue
			}
			if existing[edge.role+"\x00"+*edge.text] {
				continue
			}
			existing[edge.role+"\x00"+*edge.text] = true
			fallback = append(fallback, fallbackEntry{node: &TrajectoryNode{
				NodeID:      "",
				SubagentKey: subjectID,
				DisplayName: displayName,
				Kind:        kind,
				Role:        edge.role,
				Content:     edge.text,
				ToolCalls:   []map[string]any{},
				TraceID:     traceID,
				SpanID:      spanID,
				StartTsNs:   edge.tsNs,
				EndTsNs:     edge.tsNs,
				SourceKind:  "turn",
			}})
		}
	}
	if len(fallback) == 0 {
		return nodes
	}
	// 稳定排序：投影节点在并列时保持相对次序，兜底节点排在同时间戳
	// 提交派生节点之后。
	type combinedEntry struct {
		node     *TrajectoryNode
		originID int
	}
	combined := make([]combinedEntry, 0, len(nodes)+len(fallback))
	for _, node := range nodes {
		combined = append(combined, combinedEntry{node: node, originID: 0})
	}
	for _, entry := range fallback {
		combined = append(combined, combinedEntry{node: entry.node, originID: 1})
	}
	sort.SliceStable(combined, func(i, j int) bool {
		a, b := combined[i].node, combined[j].node
		if a.StartTsNs != b.StartTsNs {
			return a.StartTsNs < b.StartTsNs
		}
		if a.EndTsNs != b.EndTsNs {
			return a.EndTsNs < b.EndTsNs
		}
		return combined[i].originID < combined[j].originID
	})
	result := make([]*TrajectoryNode, 0, len(combined))
	for _, entry := range combined {
		result = append(result, entry.node)
	}
	return result
}

// sortedJSON content 排序键 JSON 序列化（json.dumps sort_keys=True 等价）。
func sortedJSON(value any) string {
	data, err := json.Marshal(sortJSONKeys(value))
	if err != nil {
		return ""
	}
	return string(data)
}

// sortJSONKeysValue 递归排序 map 键后返回可序列化值。
func sortJSONKeys(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		result := make(map[string]any, len(typed))
		for _, key := range keys {
			result[key] = sortJSONKeys(typed[key])
		}
		return result
	case []any:
		result := make([]any, len(typed))
		for i, item := range typed {
			result[i] = sortJSONKeys(item)
		}
		return result
	default:
		return value
	}
}

// copyToolCalls 拷贝工具调用列表。
func copyToolCalls(calls []map[string]any) []map[string]any {
	result := make([]map[string]any, len(calls))
	for i, call := range calls {
		result[i] = copyMap(call)
	}
	return result
}

// messageListOf 把 any 宽松转为消息列表，nil 返回空表。
// 兼容 []any（JSON 反序列化形态）与 []map[string]any（手动构造形态）。
func messageListOf(value any) []map[string]any {
	result := make([]map[string]any, 0)
	switch typed := value.(type) {
	case []any:
		for _, item := range typed {
			if message, isMap := item.(map[string]any); isMap {
				result = append(result, message)
			}
		}
	case []map[string]any:
		result = append(result, typed...)
	}
	return result
}

// listOf 把 any 宽松转为列表（兼容 []any 与 []map[string]any）。
func listOf(value any) []any {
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

// strPtrOrNil2 非空串转指针，空串转 nil（Python None 语义）。
func strPtrOrNil2(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
