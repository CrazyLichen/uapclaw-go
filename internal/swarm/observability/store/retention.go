// 分页保留与其留下的 checkpoint。
// Python: jiuwenswarm/observability/retention.py。本文件先落"OTLP 读取与
// viewer 读取口径"与"执行主体解析"两节（写入路径 record_view_facts 依赖），
// checkpoint 契约随后续任务补齐。
package store

import (
	"regexp"
	"sort"
	"strings"
)

// ──────────────────────────── 常量 ────────────────────────────

// CheckpointStateVersion checkpoint state_json 契约版本。Python: :81
const CheckpointStateVersion = 1

// MainSubjectID 主 agent 的 subject id。Python: MAIN_SUBJECT_ID :82
const MainSubjectID = "main"

// UnassignedSubjectID 无法归属记录的 subject id。Python: UNASSIGNED_SUBJECT_ID :83
const UnassignedSubjectID = "__unassigned__"

// 轨迹属性键（Python: :85-112）。
const (
	turnIDKey           = "openjiuwen.turn.id"
	turnNumberKey       = "openjiuwen.turn.number"
	inferenceIDKey      = "openjiuwen.inference.id"
	recordKindKey       = "openjiuwen.trajectory.record.kind"
	eventIDKey          = "openjiuwen.trajectory.event_id"
	eventKindKey        = "openjiuwen.trajectory.event_kind"
	trajectorySubjectID = "openjiuwen.trajectory.subject_id"
	subjectIDKey        = "openjiuwen.execution.subject.id"
	subjectDisplayName  = "openjiuwen.execution.subject.display_name"
	subjectKindKey      = "openjiuwen.execution.subject.kind"
	subjectParentID     = "openjiuwen.execution.subject.parent_id"
	subjectSessionID    = "openjiuwen.execution.subject.session_id"
)

// teamSubjectKinds 团队主体种类闭集。Python: _TEAM_SUBJECT_KINDS :136
var teamSubjectKinds = map[string]bool{"team_leader": true, "team_member": true}

// terminalLifecycles 终态生命周期闭集。Python: _TERMINAL_LIFECYCLES :137
var terminalLifecycles = map[string]bool{"final": true, "abandoned": true}

// subagentPrefixRe subagent subject 前缀。Python: _SUBAGENT_PREFIX :140
var subagentPrefixRe = regexp.MustCompile(`^subagent:`)

// ──────────────────────────── 结构体 ────────────────────────────

// ViewSubject viewer 把一条记录分组其下的执行主体。
// Python: retention.py:232-241 ViewSubject
type ViewSubject struct {
	// SubjectID 主体 id
	SubjectID string
	// DisplayName 显示名
	DisplayName string
	// Kind 种类
	Kind string
	// ParentID 父级（可为 nil）
	ParentID *string
	// SessionID 执行会话（可为 nil）
	SessionID *string
}

// RecordViewFacts retention 不重读载荷即所需的一切：写记录时一次性提取，
// 解析会话 turn 页即读列而非每个载荷。Python: retention.py:322-345。
type RecordViewFacts struct {
	// SubjectID viewer 列举该记录其下的主体；解析不了的记录列为 unassigned。
	SubjectID string
	// SubjectKind 该主体种类
	SubjectKind string
	// SubjectSessionID 该主体的执行会话（如陈述）
	SubjectSessionID *string
	// Projected viewer 是否投影该记录：载荷可严格解析、恰陈述一个 span 且与
	// 记录自身身份一致。只有投影的记录才属于某个 turn。
	Projected bool
	// TurnID span 陈述的 turn id
	TurnID *string
	// TurnNumber span 陈述的 turn 号
	TurnNumber *int64
}

// mainSubject 主 agent 默认主体。Python: MAIN_SUBJECT :242
var mainSubject = ViewSubject{SubjectID: MainSubjectID, DisplayName: "Main Agent", Kind: "main_agent"}

// unassignedSubject 未归属默认主体。Python: UNASSIGNED_SUBJECT :243
var unassignedSubject = ViewSubject{SubjectID: UnassignedSubjectID, DisplayName: "Unassigned", Kind: "unassigned"}

// ──────────────────────────── 导出函数 ────────────────────────────

// SoleSpan 返回一条记录陈述的唯一 span；span 数不为 1 返回 nil。
// Python: retention.py:196-212 sole_span。
func SoleSpan(otlp map[string]any) map[string]any {
	if otlp == nil {
		return nil
	}
	resources, ok := otlp["resourceSpans"].([]any)
	if !ok {
		return nil
	}
	var spans []any
	for _, resource := range resources {
		resourceMap, isMap := resource.(map[string]any)
		if !isMap {
			continue
		}
		scopeSpans, _ := resourceMap["scopeSpans"].([]any)
		for _, scope := range scopeSpans {
			scopeMap, isScopeMap := scope.(map[string]any)
			if !isScopeMap {
				continue
			}
			inner, _ := scopeMap["spans"].([]any)
			spans = append(spans, inner...)
		}
	}
	if len(spans) != 1 {
		return nil
	}
	span, isMap := spans[0].(map[string]any)
	if !isMap {
		return nil
	}
	return span
}

// RecordSequenceHeads 返回一条记录属性所引用的链，按属性键。
// Python: retention.py:214-228 record_sequence_heads。
func RecordSequenceHeads(otlp map[string]any) map[string][2]any {
	span := SoleSpan(otlp)
	references := map[string][2]any{}
	if span == nil {
		return references
	}
	for key, value := range attributeEntries(span["attributes"]) {
		valueMap, isMap := value.(map[string]any)
		if !isMap {
			continue
		}
		stated, _ := valueMap["stringValue"].(string)
		seqHash, depth, parsed := ParseSequenceReferenceAny(stated)
		if parsed {
			references[key] = [2]any{seqHash, depth}
		}
	}
	return references
}

// RecordViewFactsOf 提取一条已存载荷的分组与 turn 事实。
// Python: retention.py:348-371 record_view_facts。
func RecordViewFactsOf(rawJSON []byte, traceID, spanID string) RecordViewFacts {
	span := SoleSpan(ParseOtlpPayload(rawJSON))
	subject := ViewSubjectOf(span)
	if span == nil {
		return RecordViewFacts{
			SubjectID:        subject.SubjectID,
			SubjectKind:      subject.Kind,
			SubjectSessionID: subject.SessionID,
			Projected:        false,
		}
	}
	attributes := attributeEntries(span["attributes"])
	// traceId/spanId 是 span 顶层键，不在属性里。
	traceIDStated := span["traceId"]
	spanIDStated := span["spanId"]
	traceText, traceIsStr := traceIDStated.(string)
	spanText, spanIsStr := spanIDStated.(string)
	projected := traceIsStr && spanIsStr && traceText == traceID && spanText == spanID
	turnID := stringValue(attributes, turnIDKey)
	var turnNumber *int64
	if number, ok := Int64AttributeValue(attributes[turnNumberKey]); ok {
		turnNumber = positiveSafeInteger(number)
	}
	return RecordViewFacts{
		SubjectID:        subject.SubjectID,
		SubjectKind:      subject.Kind,
		SubjectSessionID: subject.SessionID,
		Projected:        projected,
		TurnID:           turnID,
		TurnNumber:       turnNumber,
	}
}

// ViewSubjectOf 解析一个 span 的主体（trajectorySubjectOf）。
// Python: retention.py:255-320 view_subject_of。
func ViewSubjectOf(span map[string]any) ViewSubject {
	if span == nil {
		return unassignedSubject
	}
	attributes := attributeEntries(span["attributes"])
	if stripped(plainString(attributes, eventKindKey)) != "" {
		subjectID := stripped(plainString(attributes, trajectorySubjectID))
		if subjectID == "" {
			return unassignedSubject
		}
		displayName := stripped(plainString(attributes, subjectDisplayName))
		parentID := stripped(plainString(attributes, subjectParentID))
		sessionID := stripped(plainString(attributes, subjectSessionID))
		kind := stripped(plainString(attributes, subjectKindKey))
		parent := optionalString(parentID)
		session := optionalString(sessionID)
		if subjectID == MainSubjectID {
			name := displayName
			if name == "" {
				name = mainSubject.DisplayName
			}
			return ViewSubject{SubjectID: subjectID, DisplayName: name, Kind: "main_agent", ParentID: parent, SessionID: session}
		}
		if teamSubjectKinds[kind] && displayName != "" {
			return ViewSubject{SubjectID: subjectID, DisplayName: displayName, Kind: kind, ParentID: parent, SessionID: session}
		}
		fallbackName := displayName
		if fallbackName == "" {
			fallbackName = subagentPrefixRe.ReplaceAllString(subjectID, "")
		}
		if fallbackName == "" {
			fallbackName = subjectID
		}
		if parent == nil {
			parent = optionalString(MainSubjectID)
		}
		return ViewSubject{SubjectID: subjectID, DisplayName: fallbackName, Kind: "subagent", ParentID: parent, SessionID: session}
	}
	subjectID := plainString(attributes, subjectIDKey)
	displayName := plainString(attributes, subjectDisplayName)
	kind := plainString(attributes, subjectKindKey)
	parentID := plainString(attributes, subjectParentID)
	sessionID := plainString(attributes, subjectSessionID)
	if subjectID == nil && displayName == nil && kind == nil && parentID == nil && sessionID == nil {
		return mainSubject
	}
	if derefOr(kind, "") == "main_agent" && derefOr(subjectID, "") == MainSubjectID {
		name := stripped(displayName)
		if name == "" {
			name = mainSubject.DisplayName
		}
		return ViewSubject{
			SubjectID:   MainSubjectID,
			DisplayName: name,
			Kind:        derefOr(kind, ""),
			ParentID:    optionalString(stripped(parentID)),
			SessionID:   optionalString(stripped(sessionID)),
		}
	}
	if teamSubjectKinds[derefOr(kind, "")] && stripped(subjectID) != "" && stripped(displayName) != "" {
		return ViewSubject{
			SubjectID:   stripped(subjectID),
			DisplayName: stripped(displayName),
			Kind:        derefOr(kind, ""),
			ParentID:    optionalString(stripped(parentID)),
			SessionID:   optionalString(stripped(sessionID)),
		}
	}
	if derefOr(kind, "") == "subagent" && subjectID != nil && stripped(subjectID) != "" {
		if stripped(displayName) != "" && stripped(parentID) != "" {
			return ViewSubject{
				SubjectID:   *subjectID,
				DisplayName: stripped(displayName),
				Kind:        derefOr(kind, ""),
				ParentID:    optionalString(stripped(parentID)),
				SessionID:   optionalString(stripped(sessionID)),
			}
		}
	}
	return unassignedSubject
}

// ParseSequenceReferenceAny 对字符串值解析内容寻址引用（any 包装）。
func ParseSequenceReferenceAny(value string) (string, int, bool) {
	return parseSequenceReferenceText(value)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// parseSequenceReferenceText 解析 "@oj-seq:版本:哈希:深度" 引用文本。
func parseSequenceReferenceText(text string) (string, int, bool) {
	const prefix = "@oj-seq"
	if !strings.HasPrefix(text, prefix) {
		return "", 0, false
	}
	parts := strings.Split(text, ":")
	if len(parts) != 4 || parts[1] != "1" {
		return "", 0, false
	}
	depth, ok := parseIntExact(parts[3])
	if !ok || parts[2] == "" || depth < 0 {
		return "", 0, false
	}
	return parts[2], int(depth), true
}

// attributeEntries 属性键 → OTLP AnyValue，后写者胜。
// Python: retention.py:165-171 _attribute_entries。
func attributeEntries(entries any) map[string]any {
	attributes := map[string]any{}
	list, ok := entries.([]any)
	if !ok {
		return attributes
	}
	for _, entry := range list {
		entryMap, isMap := entry.(map[string]any)
		if !isMap {
			continue
		}
		key, isStr := entryMap["key"].(string)
		if !isStr {
			continue
		}
		attributes[key] = entryMap["value"]
	}
	return attributes
}

// stringValue 精确读取字符串属性，不做转换。Python: :174-179。
func stringValue(attributes map[string]any, key string) *string {
	value, present := attributes[key]
	if !present {
		return nil
	}
	valueMap, isMap := value.(map[string]any)
	if !isMap {
		return nil
	}
	inner, isStr := valueMap["stringValue"].(string)
	if !isStr {
		return nil
	}
	return &inner
}

// textValue 读取去空白、非空的字符串属性（reducer 的 textAttribute）。
// Python: :182-187 _text_value。
func textValue(attributes map[string]any, key string) *string {
	value := otlpValue(attributes[key])
	text, isStr := value.(string)
	if !isStr || strings.TrimSpace(text) == "" {
		return nil
	}
	trimmed := strings.TrimSpace(text)
	return &trimmed
}

// otlpValue 把 OTLP AnyValue 还原为普通值（shared/otlp.ts otlpValue）。
// Python: retention.py:148-161 _otlp_value。
func otlpValue(value any) any {
	valueMap, isMap := value.(map[string]any)
	if !isMap {
		return nil
	}
	for _, key := range []string{"stringValue", "boolValue", "intValue", "doubleValue", "bytesValue"} {
		if inner, present := valueMap[key]; present {
			return inner
		}
	}
	if raw, present := valueMap["arrayValue"]; present {
		array := map[string]any{}
		if m, isMap := raw.(map[string]any); isMap {
			array = m
		}
		values, _ := array["values"].([]any)
		out := make([]any, 0, len(values))
		for _, item := range values {
			out = append(out, otlpValue(item))
		}
		return out
	}
	if raw, present := valueMap["kvlistValue"]; present {
		kvlist := map[string]any{}
		if m, isMap := raw.(map[string]any); isMap {
			kvlist = m
		}
		items, _ := kvlist["values"].([]any)
		out := map[string]any{}
		for _, item := range items {
			itemMap, isMap := item.(map[string]any)
			if !isMap {
				continue
			}
			if key, isStr := itemMap["key"].(string); isStr {
				out[key] = otlpValue(itemMap["value"])
			}
		}
		return out
	}
	return nil
}

// plainString 属性值的普通字符串读取。Python: :246-248 _plain_string。
func plainString(attributes map[string]any, key string) *string {
	value := otlpValue(attributes[key])
	text, isStr := value.(string)
	if !isStr {
		return nil
	}
	return &text
}

// stripped 去首尾空白；nil 即空串。Python: :251-252 _stripped。
func stripped(value *string) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(*value)
}

// optionalString 空串归 nil。
func optionalString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

// positiveSafeInteger 正且不超过 2^53-1 的整数才有意义；否则 nil。
// Python: :190-193 _positive_safe_integer。
func positiveSafeInteger(value int64) *int64 {
	if value <= 0 || value > MaxSafeInteger {
		return nil
	}
	return &value
}

// sortedKeys 稳定键序（Go map 无序，用于对齐 Python 的确定性遍历）。
func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
