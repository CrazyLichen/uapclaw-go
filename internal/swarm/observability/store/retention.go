// 分页保留与其留下的 checkpoint。
// Python: jiuwenswarm/observability/retention.py。本文件先落"OTLP 读取与
// viewer 读取口径"与"执行主体解析"两节（写入路径 record_view_facts 依赖），
// checkpoint 契约随后续任务补齐。
package store

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"

	swarmSchema "github.com/uapclaw/uapclaw-go/internal/swarm/schema"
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

// ──────────────────────────── turn 页解析 ────────────────────────────

// RetentionRow 一条当前态记录，retention 以它做规划。Python: retention.py:379-403。
type RetentionRow struct {
	SessionID             *string
	TraceID               string
	SpanID                string
	ParentSpanID          *string
	AgentMode             *string
	SubjectID             string
	SubjectKind           string
	SubjectSessionID      *string
	Projected             bool
	TurnID                *string
	TurnNumber            *int64
	StartTimeUnixNano     int64
	ObservedTimeUnixNano  int64
	Lifecycle             string
	CreatedAt             int64
	ChangeSeq             int64
}

// TurnResolution 每条记录归属的 turn 页。Python: retention.py:406-414。
type TurnResolution struct {
	KeyByRecord        map[string]string
	StartByKey         map[string]int64
	StatedNumberByKey  map[string]int64
	TurnIDsByTrace     map[string]map[string]bool
}

// rowIdentity (trace_id, span_id) 身份键。
func rowIdentity(row RetentionRow) string { return row.TraceID + "\x00" + row.SpanID }

// ResolveTurnKeys 按 viewer 的方式给每条记录分配 turn 页键。
// span 的 turn 是它自己的 turn id，否则最近的祖先的，否则其 trace 陈述的唯一
// turn id；陈述多个 turn id 的 trace 担保不了陈述零个的 span，后者归 trace。
// 没有 turn id 的 trace 回落到它陈述的 number。checkpoint 为 trace 记录过的
// turn id 视为该 trace 已陈述。Python: retention.py:416-490。
func ResolveTurnKeys(rows []RetentionRow, seededTraceTurnIDs map[string][]string) TurnResolution {
	statedByID := map[string][2]any{} // identity -> (parent_span_id *string, turn_id *string)
	turnIDsByTrace := map[string]map[string]bool{}
	for traceID, ids := range seededTraceTurnIDs {
		set := map[string]bool{}
		for _, id := range ids {
			set[id] = true
		}
		turnIDsByTrace[traceID] = set
	}
	numberByTrace := map[string]int64{}
	for _, row := range rows {
		key := rowIdentity(row)
		statedByID[key] = [2]any{row.ParentSpanID, row.TurnID}
		if row.TurnID != nil {
			set, ok := turnIDsByTrace[row.TraceID]
			if !ok {
				set = map[string]bool{}
				turnIDsByTrace[row.TraceID] = set
			}
			set[*row.TurnID] = true
		}
		if row.TurnNumber != nil {
			numberByTrace[row.TraceID] = *row.TurnNumber
		}
	}

	traceKey := func(traceID string) string {
		turnIDs := turnIDsByTrace[traceID]
		switch len(turnIDs) {
		case 1:
			for id := range turnIDs {
				return "id:" + id
			}
		default:
			if len(turnIDs) > 1 {
				return "trace:" + traceID
			}
		}
		if stated, ok := numberByTrace[traceID]; ok {
			return "number:" + strconvFormatInt(stated)
		}
		return "trace:" + traceID
	}
	ancestorTurnID := func(traceID string, parentSpanID *string) *string {
		visited := map[string]bool{}
		current := parentSpanID
		for current != nil && !visited[*current] {
			visited[*current] = true
			stated, ok := statedByID[traceID+"\x00"+*current]
			if !ok {
				return nil
			}
			if turnID, isTurn := stated[1].(*string); isTurn && turnID != nil {
				return turnID
			}
			next, isParent := stated[0].(*string)
			if !isParent {
				return nil
			}
			current = next
		}
		return nil
	}
	keyByRecord := map[string]string{}
	startByKey := map[string]int64{}
	statedNumberByKey := map[string]int64{}
	for _, row := range rows {
		turnID := row.TurnID
		if turnID == nil {
			turnID = ancestorTurnID(row.TraceID, row.ParentSpanID)
		}
		key := traceKey(row.TraceID)
		if turnID != nil {
			key = "id:" + *turnID
		}
		keyByRecord[rowIdentity(row)] = key
		if prior, ok := startByKey[key]; !ok || row.StartTimeUnixNano < prior {
			startByKey[key] = row.StartTimeUnixNano
		}
		if len(key) >= 7 && key[:7] == "number:" {
			stated, ok := numberByTrace[row.TraceID]
			if !ok {
				stated = 1
			}
			statedNumberByKey[key] = stated
		} else if len(key) >= 3 && key[:3] == "id:" && row.TurnNumber != nil {
			statedNumberByKey[key] = *row.TurnNumber
		}
	}
	return TurnResolution{
		KeyByRecord:       keyByRecord,
		StartByKey:        startByKey,
		StatedNumberByKey: statedNumberByKey,
		TurnIDsByTrace:    turnIDsByTrace,
	}
}

// strconvFormatInt int64 → 十进制串。
func strconvFormatInt(value int64) string {
	if value == 0 {
		return "0"
	}
	neg := value < 0
	var digits []byte
	v := value
	if neg {
		v = -v
	}
	for v > 0 {
		digits = append([]byte{byte('0' + v%10)}, digits...)
		v /= 10
	}
	if neg {
		return "-" + string(digits)
	}
	return string(digits)
}

// page 一个 subject 的一个 turn 页。Python: retention.py:492-505 _Page。
type page struct {
	key      string
	start    int64
	number   *int64
	residue  bool
	rows     []RetentionRow
}

// deletable 每条记录都已终态且最后一次写入早于 cutoff。Python: :502-504。
func (p *page) deletable(cutoff int64) bool {
	for _, row := range p.rows {
		if !settled(row, cutoff) {
			return false
		}
	}
	return true
}

// GroupRetention 一次 retention 从一个 subject 移除的内容。
// Python: retention.py:507-530。
type GroupRetention struct {
	SubjectID         string
	DeletedKeys       []string
	DeletedRows       []RetentionRow
	MaxNumber         int64
	Unnumbered        int
	RemainingTraceIDs map[string]bool
	ListedRows        []RetentionRow
}

// SessionRetentionPlan 一次 retention 从一个会话移除的记录。
// Python: retention.py:532-539。
type SessionRetentionPlan struct {
	SessionID   *string
	Groups      map[string]*GroupRetention
	DeletedRows []RetentionRow
}

// settled 记录已终态且最后一次写入早于 cutoff。Python: :541-543。
func settled(row RetentionRow, cutoff int64) bool {
	return terminalLifecycles[row.Lifecycle] && row.CreatedAt < cutoff
}

// eligibleTraces 读者展示的 trace：有记录陈述已知模式且无记录陈述外来模式。
// Python: :545-558。
func eligibleTraces(rows []RetentionRow, modes map[string]bool) map[string]bool {
	known := map[string]bool{}
	rejected := map[string]bool{}
	for _, row := range rows {
		mode := ""
		if row.AgentMode != nil {
			mode = lowerASCII(trimSpaceASCII(*row.AgentMode))
		}
		if mode == "" {
			continue
		}
		if modes[mode] {
			known[row.TraceID] = true
		} else {
			rejected[row.TraceID] = true
		}
	}
	out := map[string]bool{}
	for traceID := range known {
		if !rejected[traceID] {
			out[traceID] = true
		}
	}
	return out
}

// listedRecord viewer 是否把记录列在主体之下（groupTrajectorySubjects）。
// Python: :560-571。
func listedRecord(row RetentionRow, teamMode bool, sessionID *string) bool {
	if teamMode && !teamSubjectKinds[row.SubjectKind] {
		return false
	}
	foreignSubagent := row.SubjectKind == "subagent" &&
		row.SubjectSessionID != nil &&
		sessionID != nil && *sessionID != "" &&
		!strings.HasPrefix(*row.SubjectSessionID, *sessionID+"_sub_")
	return !foreignSubagent
}

// subjectPages 把一个 subject 的记录切成 turn 页。Python: :573-594。
func subjectPages(rows []RetentionRow, seededTraceTurnIDs map[string][]string) []*page {
	resolution := ResolveTurnKeys(rows, seededTraceTurnIDs)
	pagesByKey := map[string]*page{}
	var order []string
	for _, row := range rows {
		key := resolution.KeyByRecord[rowIdentity(row)]
		existing, ok := pagesByKey[key]
		if !ok {
			traceTurnIDs := resolution.TurnIDsByTrace[strings.TrimPrefix(key, "trace:")]
			var number *int64
			if stated, hasNumber := resolution.StatedNumberByKey[key]; hasNumber {
				number = &stated
			}
			existing = &page{
				key:     key,
				start:   resolution.StartByKey[key],
				number:  number,
				residue: strings.HasPrefix(key, "trace:") && len(traceTurnIDs) > 1,
			}
			pagesByKey[key] = existing
			order = append(order, key)
		}
		existing.rows = append(existing.rows, row)
	}
	pages := make([]*page, 0, len(order))
	for _, key := range order {
		pages = append(pages, pagesByKey[key])
	}
	sort.Slice(pages, func(i, j int) bool {
		if pages[i].start != pages[j].start {
			return pages[i].start < pages[j].start
		}
		return pages[i].key < pages[j].key
	})
	return pages
}

// selectPagePrefixes 选每个 subject 最旧的连续可移除 turn 页前缀。
// 留有后页的 run 绝不结束在"任何 turn 之外"的页上：这样的页显示在它前后
// turn 之间，它做过什么（如手动压缩）会被后随 turn 读到，所以它跟那个 turn
// 一起走。多个 subject 共享的页键是同一个 turn，要么全员一起走要么都不走；
// 一个保留它的 subject 到处阻塞它，进而缩短其他 run，直到没有 run 变化。
// Python: retention.py:596-631。
func selectPagePrefixes(pagesByGroup map[string][]*page, cutoff int64) map[string][]*page {
	blocked := map[string]bool{}
	for {
		prefixes := map[string][]*page{}
		for subjectID, pages := range pagesByGroup {
			var ordered []*page
			for _, p := range pages {
				if !p.residue {
					ordered = append(ordered, p)
				}
			}
			var prefix []*page
			for _, p := range ordered {
				if blocked[p.key] || !p.deletable(cutoff) {
					break
				}
				prefix = append(prefix, p)
			}
			for len(ordered) > len(prefix) && len(prefix) > 0 && strings.HasPrefix(prefix[len(prefix)-1].key, "trace:") {
				prefix = prefix[:len(prefix)-1]
			}
			prefixes[subjectID] = prefix
		}
		chosen := map[string]bool{}
		for _, prefix := range prefixes {
			for _, p := range prefix {
				chosen[p.key] = true
			}
		}
		newlyBlocked := map[string]bool{}
		for subjectID, pages := range pagesByGroup {
			kept := map[string]bool{}
			for _, p := range pages {
				if !p.residue {
					kept[p.key] = true
				}
			}
			for _, p := range prefixes[subjectID] {
				delete(kept, p.key)
			}
			for key := range chosen {
				if kept[key] {
					newlyBlocked[key] = true
				}
			}
		}
		blockedOnly := true
		for key := range newlyBlocked {
			if !blocked[key] {
				blockedOnly = false
				break
			}
		}
		if blockedOnly {
			return prefixes
		}
		for key := range newlyBlocked {
			blocked[key] = true
		}
	}
}

// PlanSessionRetention 选择一次 retention 从一个会话移除什么。
// turn 页在它每条记录都终态且过期时才可移除；选哪些见 selectPagePrefixes。
// trace 的 turn 页之外的记录——持有多 turn 的 trace 的残渣、viewer 完全不投影
// 的记录——跟它的 trace 一起走，条件是它每条记录都终态且过期且它没有残留
// 的 turn 页。Python: retention.py:633-738。
func PlanSessionRetention(
	sessionID *string,
	rows []RetentionRow,
	traceTurnIDs map[string]map[string][]string,
	cutoff int64,
	trajectoryModes map[string]bool,
) SessionRetentionPlan {
	eligible := eligibleTraces(rows, trajectoryModes)
	teamMode := false
	for _, row := range rows {
		if row.AgentMode != nil && swarmSchema.IsTeamMode(*row.AgentMode) {
			teamMode = true
		}
	}
	listedRows := map[string][]RetentionRow{}
	groupedRows := map[string][]RetentionRow{}
	var ungrouped []RetentionRow
	for _, row := range rows {
		listed := eligible[row.TraceID] && listedRecord(row, teamMode, sessionID)
		if listed {
			listedRows[row.SubjectID] = append(listedRows[row.SubjectID], row)
		}
		if listed && row.Projected {
			groupedRows[row.SubjectID] = append(groupedRows[row.SubjectID], row)
		} else {
			ungrouped = append(ungrouped, row)
		}
	}
	pagesByGroup := map[string][]*page{}
	for subjectID, subjectRows := range groupedRows {
		pagesByGroup[subjectID] = subjectPages(subjectRows, traceTurnIDs[subjectID])
	}
	prefixes := selectPagePrefixes(pagesByGroup, cutoff)
	deleted := map[string]bool{}
	for _, prefix := range prefixes {
		for _, p := range prefix {
			for _, row := range p.rows {
				deleted[rowIdentity(row)] = true
			}
		}
	}
	turnPageRows := map[string]bool{}
	traceLevelTraces := map[string]bool{}
	for _, row := range ungrouped {
		traceLevelTraces[row.TraceID] = true
	}
	for _, pages := range pagesByGroup {
		for _, p := range pages {
			if p.residue {
				for _, row := range p.rows {
					traceLevelTraces[row.TraceID] = true
				}
			} else {
				for _, row := range p.rows {
					turnPageRows[rowIdentity(row)] = true
				}
			}
		}
	}
	rowsByTrace := map[string][]RetentionRow{}
	for _, row := range rows {
		rowsByTrace[row.TraceID] = append(rowsByTrace[row.TraceID], row)
	}
	traceIDs := make([]string, 0, len(traceLevelTraces))
	for traceID := range traceLevelTraces {
		traceIDs = append(traceIDs, traceID)
	}
	sort.Strings(traceIDs)
	for _, traceID := range traceIDs {
		traceRows := rowsByTrace[traceID]
		allSettled := len(traceRows) > 0
		for _, row := range traceRows {
			if !settled(row, cutoff) {
				allSettled = false
				break
			}
		}
		turnsLeft := false
		for _, row := range traceRows {
			if turnPageRows[rowIdentity(row)] && !deleted[rowIdentity(row)] {
				turnsLeft = true
				break
			}
		}
		if allSettled && !turnsLeft {
			for _, row := range traceRows {
				deleted[rowIdentity(row)] = true
			}
		}
	}
	groups := map[string]*GroupRetention{}
	subjectIDs := make([]string, 0, len(listedRows))
	for subjectID := range listedRows {
		subjectIDs = append(subjectIDs, subjectID)
	}
	sort.Strings(subjectIDs)
	for _, subjectID := range subjectIDs {
		subjectListed := listedRows[subjectID]
		var removedListed []RetentionRow
		for _, row := range subjectListed {
			if deleted[rowIdentity(row)] {
				removedListed = append(removedListed, row)
			}
		}
		if len(removedListed) == 0 {
			continue
		}
		subjectRows := groupedRows[subjectID]
		var removedRows []RetentionRow
		for _, row := range subjectRows {
			if deleted[rowIdentity(row)] {
				removedRows = append(removedRows, row)
			}
		}
		var removedPages []*page
		for _, p := range pagesByGroup[subjectID] {
			if len(p.rows) > 0 && deleted[rowIdentity(p.rows[0])] {
				removedPages = append(removedPages, p)
			}
		}
		var maxNumber int64
		unnumbered := 0
		for _, p := range removedPages {
			if p.number != nil {
				if *p.number > maxNumber {
					maxNumber = *p.number
				}
			} else {
				unnumbered++
			}
		}
		remaining := map[string]bool{}
		for _, row := range subjectRows {
			if !deleted[rowIdentity(row)] {
				remaining[row.TraceID] = true
			}
		}
		keys := make([]string, 0, len(removedPages))
		for _, p := range removedPages {
			keys = append(keys, p.key)
		}
		groups[subjectID] = &GroupRetention{
			SubjectID:         subjectID,
			DeletedKeys:       keys,
			DeletedRows:       removedRows,
			MaxNumber:         maxNumber,
			Unnumbered:        unnumbered,
			RemainingTraceIDs: remaining,
			ListedRows:        removedListed,
		}
	}
	var deletedAll []RetentionRow
	for _, row := range rows {
		if deleted[rowIdentity(row)] {
			deletedAll = append(deletedAll, row)
		}
	}
	return SessionRetentionPlan{SessionID: sessionID, Groups: groups, DeletedRows: deletedAll}
}

// ──────────────────────────── span 分类（attribute-resolver / projector 口径） ────────────────────────────

// spanFacts 一条被移除的记录，以重建其引用后的形态读取。Python: :742-754。
type spanFacts struct {
	row        RetentionRow
	otlp       map[string]any
	span       map[string]any
	attributes map[string]any
}

// name span 名。Python: :751-754。
func (f *spanFacts) name() string {
	if text, ok := f.span["name"].(string); ok && text != "" {
		return text
	}
	return ""
}

// resolveSpan 复制一个 span，重建其中一切可重建的属性引用。
// 无法重建的引用原位保留，与读者所见一致。Python: :756-775。
func resolveSpan(span map[string]any, resolveValue func(string) *string) map[string]any {
	entries, _ := span["attributes"].([]any)
	attributes := make([]any, 0, len(entries))
	for _, entry := range entries {
		entryMap, isMap := entry.(map[string]any)
		if !isMap {
			attributes = append(attributes, entry)
			continue
		}
		value, _ := entryMap["value"].(map[string]any)
		var stated string
		if value != nil {
			stated, _ = value["stringValue"].(string)
		}
		seqHash, _, parsed := parseSequenceReferenceText(stated)
		var rebuilt *string
		if parsed {
			rebuilt = resolveValue(seqHash)
		}
		if rebuilt == nil {
			attributes = append(attributes, entry)
			continue
		}
		merged := map[string]any{}
		for k, v := range value {
			merged[k] = v
		}
		merged["stringValue"] = *rebuilt
		out := map[string]any{}
		for k, v := range entryMap {
			out[k] = v
		}
		out["value"] = merged
		attributes = append(attributes, out)
	}
	out := map[string]any{}
	for k, v := range span {
		out[k] = v
	}
	out["attributes"] = attributes
	return out
}

// flexibleValue 读结构化属性，JSON 字符串解析（flexibleValue）。
// Python: :777-786。
func flexibleValue(value any) any {
	valueMap, isMap := value.(map[string]any)
	if !isMap {
		return otlpValue(value)
	}
	stated, isStr := valueMap["stringValue"].(string)
	if !isStr {
		return otlpValue(value)
	}
	var parsed any
	if err := jsonUnmarshal([]byte(stated), &parsed); err != nil {
		return stated
	}
	return parsed
}

// messageRoles 一个结构化属性陈述的消息的角色列表；无消息即 nil。
// Python: :788-800。
func messageRoles(value any, defaultRole string) []string {
	list, isList := value.([]any)
	if !isList {
		return nil
	}
	if len(list) == 0 {
		return []string{}
	}
	var roles []string
	for _, candidate := range list {
		candidateMap, isMap := candidate.(map[string]any)
		if !isMap {
			continue
		}
		if _, isListParts := candidateMap["parts"].([]any); !isListParts {
			continue
		}
		role, isStr := candidateMap["role"].(string)
		if !isStr {
			role = defaultRole
		}
		roles = append(roles, role)
	}
	if len(roles) == 0 {
		return nil
	}
	return roles
}

// statedMessages 属性键陈述的消息角色。Python: :802-807。
func statedMessages(attributes map[string]any, key string, defaultRole string) []string {
	value, present := attributes[key]
	if !present || value == nil {
		return nil
	}
	return messageRoles(flexibleValue(value), defaultRole)
}

// closedString 闭集内的字符串属性；集合外为 nil。Python: :809-812。
func closedString(attributes map[string]any, key string, accepted map[string]bool) *string {
	value := stringValue(attributes, key)
	if value != nil && accepted[*value] {
		return value
	}
	return nil
}

// conversationID 会话 id，按键序探测。Python: _CONVERSATION_KEYS :105。
func conversationID(attributes map[string]any) *string {
	for _, key := range []string{"gen_ai.conversation.id", "session.id", "openjiuwen.session_id"} {
		if value := stringValue(attributes, key); value != nil {
			return value
		}
	}
	return nil
}

// isV2Record span 是否自行或经 span event 陈述 schema-v2 事件。
// Python: :822-831。
func isV2Record(span map[string]any) bool {
	if textValue(attributeEntries(span["attributes"]), eventKindKey) != nil {
		return true
	}
	events, _ := span["events"].([]any)
	for _, event := range events {
		eventMap, isMap := event.(map[string]any)
		if !isMap {
			continue
		}
		if textValue(attributeEntries(eventMap["attributes"]), eventKindKey) != nil {
			return true
		}
	}
	return false
}

// trajectoryRecordKinds 记录种类闭集。Python: :114
var trajectoryRecordKinds = map[string]bool{
	"turn": true, "step": true, "inference": true, "reasoning": true,
	"tool": true, "agent": true, "event": true,
}

// inferenceOperations 推断操作闭集。Python: :115
var inferenceOperations = map[string]bool{"chat": true, "generate_content": true, "text_completion": true}

// knownOperations 已知操作闭集。Python: :116-135
var knownOperations = map[string]bool{
	"chat": true, "generate_content": true, "text_completion": true,
	"embeddings": true, "retrieval": true, "fetch_response": true,
	"create_agent": true, "invoke_agent": true, "execute_tool": true,
	"invoke_workflow": true, "plan": true, "search_memory": true,
	"create_memory": true, "update_memory": true, "upsert_memory": true,
	"delete_memory": true, "create_memory_store": true, "delete_memory_store": true,
}

// isInference span 是否陈述一次模型请求。Python: :833-850。
func isInference(facts *spanFacts) bool {
	attributes := facts.attributes
	if kind := closedString(attributes, recordKindKey, trajectoryRecordKinds); kind != nil {
		return *kind == "inference"
	}
	if operation := stringValue(attributes, operationNameKey); operation != nil {
		return inferenceOperations[*operation]
	}
	if observation := stringValue(attributes, langfuseObservationTypeKey); observation != nil {
		return *observation == "generation"
	}
	statedContent := stringValue(attributes, inferenceIDKey) != nil ||
		statedMessages(attributes, inputMessagesKey, "user") != nil ||
		statedMessages(attributes, outputMessagesKey, "assistant") != nil
	return facts.name() == "llm.call" && statedContent
}

// isTool span 是否陈述一次工具执行。Python: :852-864。
func isTool(facts *spanFacts) bool {
	attributes := facts.attributes
	if kind := closedString(attributes, recordKindKey, trajectoryRecordKinds); kind != nil {
		return *kind == "tool"
	}
	if operation := closedString(attributes, operationNameKey, knownOperations); operation != nil {
		return *operation == "execute_tool"
	}
	if observation := stringValue(attributes, langfuseObservationTypeKey); observation != nil && *observation == "tool" {
		return true
	}
	return strings.HasPrefix(facts.name(), "tool.") || strings.HasPrefix(facts.name(), "execute_tool")
}

// setsPrompt 请求是否陈述了后续请求可比对的提示（promptSnapshot）。
// Python: :865-886。
func setsPrompt(attributes map[string]any) bool {
	roles := statedMessages(attributes, inputMessagesKey, "user")
	var explicit []any
	if raw, present := attributes[systemInstructionsKey]; present && raw != nil {
		if parsed := flexibleValue(raw); parsed != nil {
			if list, isList := parsed.([]any); isList {
				explicit = list
			}
		}
	}
	var system bool
	if roles != nil {
		system = explicit != nil
		for _, role := range roles {
			if role == "system" {
				system = true
			}
		}
	} else {
		system = explicit != nil
	}
	namedTools := 0
	if raw, present := attributes[toolDefinitionsKey]; present && raw != nil {
		if tools, isList := flexibleValue(raw).([]any); isList {
			for _, tool := range tools {
				toolMap, isMap := tool.(map[string]any)
				if !isMap {
					continue
				}
				definition := toolMap
				if fn, ok := toolMap["function"].(map[string]any); ok {
					definition = fn
				}
				if _, isStr := definition["name"].(string); isStr {
					namedTools++
				}
			}
		}
	}
	return system || namedTools > 0
}

// behaviorSessionKey 请求比对的根 lineage 键（behaviorSessionKey）。
// Python: :888-895。
func behaviorSessionKey(facts *spanFacts) string {
	conversation := conversationID(facts.attributes)
	subject := stringValue(facts.attributes, subjectIDKey)
	conversationKey := "trace:" + facts.row.TraceID
	if conversation != nil {
		conversationKey = *conversation
	}
	subjectKey := "legacy-main"
	if subject != nil {
		subjectKey = *subject
	}
	return conversationKey + "\x00" + subjectKey + "\x00"
}

// requestSubjectKey 请求编号所处的键（executionSubjectKey）。Python: :897-904。
func requestSubjectKey(facts *spanFacts) string {
	conversation := conversationID(facts.attributes)
	subject := stringValue(facts.attributes, subjectIDKey)
	conversationKey := "legacy-session"
	if conversation != nil {
		conversationKey = *conversation
	}
	subjectKey := "legacy-main"
	if subject != nil {
		subjectKey = *subject
	}
	return conversationKey + "\x00" + subjectKey
}

// hasToolAncestor 祖先链上是否有工具 span。Python: :906-923。
func hasToolAncestor(facts *spanFacts, byIdentity map[string]*spanFacts) bool {
	visited := map[string]bool{}
	var parentSpanID *string
	parentSpanID = facts.row.ParentSpanID
	for parentSpanID != nil && !visited[*parentSpanID] {
		visited[*parentSpanID] = true
		parent := byIdentity[facts.row.TraceID+"\x00"+*parentSpanID]
		if parent == nil {
			return false
		}
		if isTool(parent) {
			return true
		}
		parentSpanID = parent.row.ParentSpanID
	}
	return false
}

// ──────────────────────────── schema-v2 上下文窗口（trajectory-v2-reducer 口径） ────────────────────────────

// v2Event 一条可读的 schema-v2 事件。Python: :925-938 _V2Event。
type v2Event struct {
	subjectID     string
	eventID       string
	eventKind     string
	sequence      int64
	sequenceEpoch string
	recordedAt    int64
	payload       map[string]any
	traceID       string
	spanID        string
	inferenceIDs  []string
	fingerprint   string
}

// contextWindowCommit v2 上下文窗口提交事件种类。Python: _CONTEXT_WINDOW_COMMIT :113
const contextWindowCommit = "context.window.commit"

// bigintValue 以 reducer 的 bigintAttribute 口径读任意分支部整数。Python: :940-946。
func bigintValue(attributes map[string]any, key string) (int64, bool) {
	value := otlpValue(attributes[key])
	switch v := value.(type) {
	case bool:
		return 0, false
	case string:
		if n, ok := JsBigint(v); ok {
			return n, true
		}
		return 0, false
	case json.Number:
		if n, ok := JsBigint(v); ok {
			return n, true
		}
		return 0, false
	case float64:
		if n, ok := JsBigint(v); ok {
			return n, true
		}
		return 0, false
	case int64:
		return v, true
	default:
		return 0, false
	}
}

// physicalInferenceIds 事件所属的模型请求。Python: :948-979。
func physicalInferenceIds(eventKind string, payload map[string]any, parentSpanID any) []string {
	modelRequests, _ := payload["model_requests"].([]any)
	isCompactionCommit := eventKind == contextWindowCommit &&
		payload["transition_kind"] == "compaction" || payload["correlation_kind"] == "compaction" &&
		modelRequests != nil
	// Python 原式：event_kind == COMMIT and (transition==compaction or correlation==compaction) and isinstance(model_requests, list)
	isCompactionCommit = eventKind == contextWindowCommit &&
		(payload["transition_kind"] == "compaction" || payload["correlation_kind"] == "compaction") &&
		modelRequests != nil
	if eventKind == contextWindowCommit && !isCompactionCommit {
		if text, isStr := parentSpanID.(string); isStr && trimSpaceASCII(text) != "" {
			return []string{trimSpaceASCII(text)}
		}
		return nil
	}
	if modelRequests == nil || len(modelRequests) == 0 {
		return nil
	}
	if !isCompactionCommit && eventKind != "compaction.completed" {
		return nil
	}
	var inferenceIDs []string
	for _, request := range modelRequests {
		inferenceIDs = append(inferenceIDs, requestInferenceID(request))
	}
	seen := map[string]bool{}
	complete := true
	for _, id := range inferenceIDs {
		if id == "" || seen[id] {
			complete = false
		}
		seen[id] = true
	}
	if !complete || len(inferenceIDs) != len(modelRequests) {
		return nil
	}
	return inferenceIDs
}

// requestInferenceID 模型请求的去除空白的 inference id；无即空串。Python: :981-988。
func requestInferenceID(request any) string {
	requestMap, isMap := request.(map[string]any)
	if !isMap {
		return ""
	}
	inferenceID, isStr := requestMap["inference_id"].(string)
	if !isStr {
		return ""
	}
	return strings.TrimSpace(inferenceID)
}

// parseV2Event 解析一条 v2 事件；字段不全即 nil。Python: :990-1031。
func parseV2Event(span map[string]any, attributes map[string]any) *v2Event {
	subjectID := textValue(attributes, trajectorySubjectID)
	eventID := textValue(attributes, eventIDKey)
	eventKind := textValue(attributes, eventKindKey)
	var sequence *int64
	if raw, ok := bigintValue(attributes, subjectSequenceKey); ok {
		sequence = positiveSafeInteger(raw)
	}
	sequenceEpoch := textValue(attributes, sequenceEpochKey)
	var recordedAt int64
	hasRecordedAt := false
	if raw, ok := bigintValue(attributes, recordedAtKey); ok {
		recordedAt = raw
		hasRecordedAt = true
	}
	sessionID := textValue(attributes, conversationKeys[0])
	rawPayload := otlpValue(attributes[eventPayloadKey])
	var payload map[string]any
	if text, isStr := rawPayload.(string); isStr {
		var parsed any
		if err := jsonUnmarshal([]byte(text), &parsed); err == nil {
			payload, _ = parsed.(map[string]any)
		}
	} else if m, isMap := rawPayload.(map[string]any); isMap {
		payload = m
	}
	if subjectID == nil || eventID == nil || eventKind == nil || sequence == nil ||
		sequenceEpoch == nil || sessionID == nil || !hasRecordedAt || payload == nil {
		return nil
	}
	if recordedAt < 0 {
		return nil
	}
	traceID, _ := span["traceId"].(string)
	spanID, _ := span["spanId"].(string)
	// 指纹：Python json.dumps([...], sort_keys=True, ensure_ascii=False)。
	fingerprint := canonicalJSON([]any{derefOr(eventKind, ""), payload, recordedAt, *sequence, derefOr(sequenceEpoch, ""), derefOr(subjectID, "")})
	return &v2Event{
		subjectID:     *subjectID,
		eventID:       *eventID,
		eventKind:     *eventKind,
		sequence:      *sequence,
		sequenceEpoch: *sequenceEpoch,
		recordedAt:    recordedAt,
		payload:       payload,
		traceID:       traceID,
		spanID:        spanID,
		inferenceIDs:  physicalInferenceIds(*eventKind, payload, span["parentSpanId"]),
		fingerprint:   fingerprint,
	}
}

// v2EventsOf 一条记录陈述的每条可读事件（trajectoryV2EventRecords）。
// Python: :1033-1051。
func v2EventsOf(span map[string]any) []*v2Event {
	spanEntries, _ := span["attributes"].([]any)
	var events []*v2Event
	attributes := attributeEntries(spanEntries)
	if textValue(attributes, eventKindKey) != nil {
		if parsed := parseV2Event(span, attributes); parsed != nil {
			events = append(events, parsed)
		}
	}
	spanEventList, _ := span["events"].([]any)
	for _, spanEvent := range spanEventList {
		spanEventMap, isMap := spanEvent.(map[string]any)
		if !isMap {
			continue
		}
		eventEntries, _ := spanEventMap["attributes"].([]any)
		merged := make([]any, 0, len(spanEntries)+len(eventEntries))
		merged = append(merged, spanEntries...)
		merged = append(merged, eventEntries...)
		if textValue(attributeEntries(eventEntries), eventKindKey) == nil {
			continue
		}
		if parsed := parseV2Event(span, attributeEntries(merged)); parsed != nil {
			events = append(events, parsed)
		}
	}
	return events
}

// orderedEpochEvents 排列一个 subject 的事件：epoch 按首见记录时间，其后按序列。
// Python: :1053-1065。
func orderedEpochEvents(events []*v2Event) []*v2Event {
	byEpoch := map[string][]*v2Event{}
	var epochOrder []string
	firstSeen := map[string]int64{}
	for _, event := range events {
		if _, ok := byEpoch[event.sequenceEpoch]; !ok {
			epochOrder = append(epochOrder, event.sequenceEpoch)
		}
		byEpoch[event.sequenceEpoch] = append(byEpoch[event.sequenceEpoch], event)
		if first, ok := firstSeen[event.sequenceEpoch]; !ok || event.recordedAt < first {
			firstSeen[event.sequenceEpoch] = event.recordedAt
		}
	}
	var orderedAll []*v2Event
	for _, epoch := range epochOrder {
		epochEvents := byEpoch[epoch]
		sorted := make([]*v2Event, len(epochEvents))
		copy(sorted, epochEvents)
		sort.SliceStable(sorted, func(i, j int) bool {
			if sorted[i].sequence != sorted[j].sequence {
				return sorted[i].sequence < sorted[j].sequence
			}
			if sorted[i].recordedAt != sorted[j].recordedAt {
				return sorted[i].recordedAt < sorted[j].recordedAt
			}
			return sorted[i].eventID < sorted[j].eventID
		})
		orderedAll = append(orderedAll, sorted...)
	}
	// epoch 排序按 (first_recorded_at, epoch 名)。
	type epochMeta struct {
		first int64
		name  string
	}
	metas := make([]epochMeta, 0, len(epochOrder))
	for _, epoch := range epochOrder {
		metas = append(metas, epochMeta{firstSeen[epoch], epoch})
	}
	sort.SliceStable(metas, func(i, j int) bool {
		if metas[i].first != metas[j].first {
			return metas[i].first < metas[j].first
		}
		return metas[i].name < metas[j].name
	})
	// 重新按 epoch 顺序串联。
	rebuilt := map[string][]*v2Event{}
	for _, event := range orderedAll {
		rebuilt[event.sequenceEpoch] = append(rebuilt[event.sequenceEpoch], event)
	}
	out := make([]*v2Event, 0, len(orderedAll))
	for _, meta := range metas {
		out = append(out, rebuilt[meta.name]...)
	}
	return out
}

// safeIndex 0..2^53-1 的整型索引；越界或非整即 nil。Python: :1067-1074。
func safeIndex(value any) *int64 {
	switch v := value.(type) {
	case bool:
		return nil
	case json.Number:
		f, err := v.Float64()
		if err != nil || f != float64(int64(f)) {
			return nil
		}
		index := int64(f)
		if index < 0 || index > MaxSafeInteger {
			return nil
		}
		return &index
	case float64:
		if v != float64(int64(v)) {
			return nil
		}
		index := int64(v)
		if index < 0 || index > MaxSafeInteger {
			return nil
		}
		return &index
	case int64:
		if v < 0 || v > MaxSafeInteger {
			return nil
		}
		return &v
	default:
		return nil
	}
}

// contextMessage 归一化一条上下文消息；不是上下文消息即 nil（contextMessage）。
// Python: :1076-1102。
func contextMessage(value any) map[string]any {
	valueMap, isMap := value.(map[string]any)
	if !isMap {
		return nil
	}
	messageID, isStr := valueMap["message_id"].(string)
	if !isStr || strings.TrimSpace(messageID) == "" {
		return nil
	}
	role, isStr := valueMap["role"].(string)
	if !isStr || strings.TrimSpace(role) == "" {
		return nil
	}
	origin, originPresent := valueMap["origin"]
	if !originPresent {
		return nil
	}
	if origin != "external_user" && origin != "harness_internal" {
		return nil
	}
	message := map[string]any{"message_id": messageID, "role": role, "origin": origin}
	if sourceKind, present := valueMap["source_kind"]; present {
		sourceText, isStr := sourceKind.(string)
		if !isStr || strings.TrimSpace(sourceText) == "" {
			return nil
		}
		message["source_kind"] = strings.TrimSpace(sourceText)
	}
	for _, key := range []string{"content", "tool_calls", "metadata"} {
		if inner, present := valueMap[key]; present {
			message[key] = inner
		}
	}
	if toolCallID, isStr := valueMap["tool_call_id"].(string); isStr {
		message["tool_call_id"] = toolCallID
	}
	return message
}

// contextDelta 归一化一条上下文增量；不合法即 nil。Python: :1104-1122。
func contextDelta(value any) map[string]any {
	valueMap, isMap := value.(map[string]any)
	if !isMap || !deltaOperations[derefOf(valueMap["op"])] {
		return nil
	}
	messageID, isStr := valueMap["message_id"].(string)
	if !isStr || strings.TrimSpace(messageID) == "" {
		return nil
	}
	var message map[string]any
	if inner, present := valueMap["message"]; present {
		message = contextMessage(inner)
	}
	op := valueMap["op"].(string)
	if (op == "insert" || op == "replace") && message == nil {
		return nil
	}
	delta := map[string]any{"op": op, "message_id": messageID}
	if index := safeIndex(valueMap["index"]); index != nil {
		delta["index"] = *index
	}
	if fromIndex := safeIndex(valueMap["from_index"]); fromIndex != nil {
		delta["from_index"] = *fromIndex
	}
	if message != nil {
		delta["message"] = message
	}
	return delta
}

// deltaOperations 增量操作闭集。Python: _DELTA_OPERATIONS :138
var deltaOperations = map[string]bool{"insert": true, "remove": true, "move": true, "replace": true}

// messageOrigins 消息来源闭集。Python: _MESSAGE_ORIGINS :139
var messageOrigins = []string{"external_user", "harness_internal"}

// conversationKeys 会话探测键序。Python: _CONVERSATION_KEYS :105
var conversationKeys = []string{"gen_ai.conversation.id", "session.id", "openjiuwen.session_id"}

// subjectSequenceKey / sequenceEpochKey / recordedAtKey / eventPayloadKey / operationNameKey /
// langfuseObservationTypeKey / inputMessagesKey / outputMessagesKey / systemInstructionsKey /
// toolDefinitionsKey / inferenceIDKey —— 轨迹属性键（Python: :89-111）。
const (
	subjectSequenceKey          = "openjiuwen.trajectory.subject_sequence"
	sequenceEpochKey            = "openjiuwen.trajectory.sequence_epoch"
	recordedAtKey               = "openjiuwen.trajectory.recorded_at_unix_nano"
	eventPayloadKey             = "openjiuwen.trajectory.payload"
	operationNameKey            = "gen_ai.operation.name"
	langfuseObservationTypeKey  = "langfuse.observation.type"
	inputMessagesKey            = "gen_ai.input.messages"
	outputMessagesKey           = "gen_ai.output.messages"
	systemInstructionsKey       = "gen_ai.system_instructions"
	toolDefinitionsKey          = "gen_ai.tool.definitions"
)

// derefOf any → 字符串（非字符串为空）。
func derefOf(value any) string {
	text, _ := value.(string)
	return text
}

// jsonUnmarshal encoding/json.Unmarshal 别名。
func jsonUnmarshal(data []byte, target any) error {
	return json.Unmarshal(data, target)
}

// jsonEncodeText JSON 字符串编码（ensure_ascii=False 口径：Go 默认不转义非 ASCII）。
func jsonEncodeText(text string) string {
	out, err := json.Marshal(text)
	if err != nil {
		return "\"\""
	}
	return string(out)
}

// contextCommitPayload 校验一条提交载荷（contextCommitPayload）。Python: :1124-1181。
func contextCommitPayload(value map[string]any) map[string]any {
	windowID, isStr := value["window_id"].(string)
	if !isStr || strings.TrimSpace(windowID) == "" || value["complete"] != true {
		return nil
	}
	delta, isList := value["delta"].([]any)
	if !isList {
		return nil
	}
	baseWindowID, hasBase := value["base_window_id"]
	if hasBase && baseWindowID != nil {
		if _, isStr := baseWindowID.(string); !isStr {
			return nil
		}
	}
	if !hasBase {
		return nil
	}
	messagesValue, hasMessages := value["messages"]
	if value["transition_kind"] == "epoch_baseline" {
		if _, isList := messagesValue.([]any); !isList {
			return nil
		}
	}
	if hasMessages && messagesValue != nil {
		if _, isList := messagesValue.([]any); !isList {
			return nil
		}
	}
	for _, key := range []string{"request_purpose", "baseline_reason", "correlation_kind", "transition_kind", "caused_by_operation_id", "output_window_id"} {
		if stated, present := value[key]; present {
			if _, isStr := stated.(string); !isStr {
				return nil
			}
		}
	}
	inputWindowID, hasInput := value["input_window_id"]
	if hasInput && inputWindowID != nil {
		if _, isStr := inputWindowID.(string); !isStr {
			return nil
		}
	}
	var messages []map[string]any
	if hasMessages && messagesValue != nil {
		rawMessages, _ := messagesValue.([]any)
		messages = make([]map[string]any, 0, len(rawMessages))
		for _, item := range rawMessages {
			message := contextMessage(item)
			if message == nil {
				return nil
			}
			messages = append(messages, message)
		}
	}
	deltas := make([]map[string]any, 0, len(delta))
	for _, item := range delta {
		parsed := contextDelta(item)
		if parsed == nil {
			return nil
		}
		deltas = append(deltas, parsed)
	}
	if messages != nil {
		seen := map[string]bool{}
		for _, message := range messages {
			id := message["message_id"].(string)
			if seen[id] {
				return nil
			}
			seen[id] = true
		}
	}
	epochBaseline := value["transition_kind"] == "epoch_baseline"
	baselineInvalid := (hasBase && baseWindowID != nil) ||
		value["baseline_reason"] != "runtime_epoch_start" || len(deltas) > 0
	if epochBaseline && baselineInvalid {
		return nil
	}
	if !epochBaseline {
		if _, present := value["baseline_reason"]; present {
			return nil
		}
	}
	payload := map[string]any{}
	for k, v := range value {
		payload[k] = v
	}
	payload["delta"] = deltas
	if messages != nil {
		payload["messages"] = messages
	}
	return payload
}

// ApplyContextDelta 把一条提交的增量叠加到其基窗（applyContextDelta）。
// 操作不适配即 nil。Python: :1183-1220。
func ApplyContextDelta(base []map[string]any, operations []map[string]any) []map[string]any {
	messages := make([]map[string]any, 0, len(base))
	for _, message := range base {
		messages = append(messages, map[string]any(message))
	}
	for _, operation := range operations {
		messageID := operation["message_id"].(string)
		current := -1
		for index, message := range messages {
			if message["message_id"] == messageID {
				current = index
				break
			}
		}
		op := operation["op"].(string)
		indexValue, hasIndex := operation["index"]
		var index int
		if hasIndex {
			if v, ok := indexValue.(int64); ok {
				index = int(v)
			} else {
				return nil
			}
		}
		message, hasMessage := operation["message"]
		switch op {
		case "insert":
			if !hasMessage || message == nil || !hasIndex {
				return nil
			}
			if index > len(messages) || current != -1 {
				return nil
			}
			messages = append(messages, nil)
			copy(messages[index+1:], messages[index:])
			messages[index] = message.(map[string]any)
			continue
		case "remove":
			if current == -1 {
				return nil
			}
			messages = append(messages[:current], messages[current+1:]...)
			continue
		case "replace":
			if !hasMessage || message == nil {
				return nil
			}
			if current == -1 {
				return nil
			}
			messages[current] = message.(map[string]any)
			continue
		default: // move
			if !hasIndex || index >= len(messages) || current == -1 {
				return nil
			}
			moved := messages[current]
			messages = append(messages[:current], messages[current+1:]...)
			messages = append(messages, nil)
			copy(messages[index+1:], messages[index:])
			messages[index] = moved
		}
	}
	return messages
}

// canonicalJSON 一个 JSON 值的同一性（reducer 的 sameCheckpoint 口径）：
// 键排序、每个数按 viewer 解析出的 double 比较，1 与 1.0 同值，超 2^53 的整数
// 与 viewer 一样丢精度。Python: :1222-1248。
func canonicalJSON(value any) string {
	switch v := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		members := make([]string, 0, len(keys))
		for _, key := range keys {
			members = append(members, jsonEncodeText(key)+":"+canonicalJSON(v[key]))
		}
		return "{" + strings.Join(members, ",") + "}"
	case []any:
		items := make([]string, 0, len(v))
		for _, item := range v {
			items = append(items, canonicalJSON(item))
		}
		return "[" + strings.Join(items, ",") + "]"
	case bool:
		if v {
			return "true"
		}
		return "false"
	case nil:
		return "null"
	case string:
		return jsonEncodeText(v)
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return "null"
		}
		return canonicalNumber(f)
	case float64:
		return canonicalNumber(v)
	case int64:
		return canonicalNumber(float64(v))
	default:
		return jsonEncodeText(fmt.Sprintf("%v", v))
	}
}

// canonicalNumber 数字规范化（负零归零、非有限归 null）。
func canonicalNumber(number float64) string {
	if math.IsInf(number, 0) || math.IsNaN(number) {
		return "null"
	}
	return reprFloat(number + 0)
}

// reprFloat 对齐 Python repr(float) 的最短表示。
func reprFloat(f float64) string {
	s := strconv.FormatFloat(f, 'g', -1, 64)
	if !strings.ContainsAny(s, ".eE") && !strings.Contains(s, "Inf") && !strings.Contains(s, "NaN") {
		s += ".0"
	}
	return s
}

// holdCompactionContext 扣住一条压缩提交放进窗口的内容（holdCompactionContext）。
// Python: :1250-1273。
func holdCompactionContext(heldBase []map[string]any, heldOperations []map[string]any, payload map[string]any, window []map[string]any, base []map[string]any) ([]map[string]any, []map[string]any) {
	delta, _ := payload["delta"].([]any)
	var stated []map[string]any
	rawDelta, hasRawDelta := payload["delta"]
	if hasRawDelta && rawDelta != nil && len(delta) > 0 || payload["base_window_id"] != nil {
		stated = make([]map[string]any, 0, len(delta))
		for _, item := range delta {
			if m, ok := item.(map[string]any); ok {
				stated = append(stated, m)
			}
		}
	} else {
		stated = make([]map[string]any, 0, len(window))
		for index, message := range window {
			stated = append(stated, map[string]any{
				"op": "insert", "message_id": message["message_id"], "index": int64(index), "message": message,
			})
		}
	}
	var operations []map[string]any
	restated := map[string]bool{}
	for _, operation := range stated {
		if operation["op"] == "insert" || operation["op"] == "replace" {
			operations = append(operations, operation)
			restated[operation["message_id"].(string)] = true
		}
	}
	var earlier []map[string]any
	for _, operation := range heldOperations {
		if !restated[operation["message_id"].(string)] {
			earlier = append(earlier, operation)
		}
	}
	var heldFrom []map[string]any
	if heldOperations != nil && heldBase != nil {
		heldFrom = heldBase
	} else {
		heldFrom = make([]map[string]any, 0, len(base))
		for _, message := range base {
			heldFrom = append(heldFrom, message)
		}
	}
	return heldFrom, append(earlier, operations...)
}

// v2SubjectState 一个轨迹 subject 的事件链在 retention 边界的所在。
// Python: :1275-1288 V2SubjectState。
type v2SubjectState struct {
	eventCount        int
	sequenceEpoch     *string
	nextSequence      *int64
	blocked           bool
	windowID          *string
	window            []map[string]any
	epochBaselineBase []map[string]any
	heldBase          []map[string]any
	heldOperations    []map[string]any
}

// replayV2Subject 让一个 subject 的链跨过被移除的事件（rebuildSubject）。
// 只保留跨过被移除事件后仍存活的：窗口链、序列位置、事件数。渲染状态是
// viewer 的。返回事件后的状态与提交已处理的模型请求。Python: :1290-1378。
func replayV2Subject(state *v2SubjectState, events []*v2Event) (*v2SubjectState, map[string]bool) {
	current := &v2SubjectState{}
	if state != nil {
		current = state
	}
	windows := map[string][]map[string]any{}
	if current.windowID != nil && current.window != nil {
		windows[*current.windowID] = current.window
	}
	expectedByEpoch := map[string]int64{}
	if current.sequenceEpoch != nil && current.nextSequence != nil {
		expectedByEpoch[*current.sequenceEpoch] = *current.nextSequence
	}
	blocked := map[string]bool{}
	if current.blocked && current.sequenceEpoch != nil {
		blocked[*current.sequenceEpoch] = true
	}
	sequencesByEpoch := map[string]map[int64]bool{}
	activeEpoch := current.sequenceEpoch
	lastWindow := current.window
	lastWindowID := current.windowID
	epochBaselineBase := current.epochBaselineBase
	heldBase := current.heldBase
	heldOperations := current.heldOperations
	eventCount := current.eventCount
	handled := map[string]bool{}
	for _, event := range orderedEpochEvents(events) {
		eventCount++
		if activeEpoch == nil || *activeEpoch != event.sequenceEpoch {
			epoch := event.sequenceEpoch
			activeEpoch = &epoch
			epochBaselineBase = lastWindow
		}
		seen, ok := sequencesByEpoch[event.sequenceEpoch]
		if !ok {
			seen = map[int64]bool{}
			sequencesByEpoch[event.sequenceEpoch] = seen
		}
		if seen[event.sequence] {
			continue
		}
		seen[event.sequence] = true
		expected, hasExpected := expectedByEpoch[event.sequenceEpoch]
		isCommit := event.eventKind == contextWindowCommit
		var payload map[string]any
		if isCommit {
			payload = contextCommitPayload(event.payload)
		}
		if blocked[event.sequenceEpoch] {
			if payload == nil {
				continue
			}
			delete(blocked, event.sequenceEpoch)
			expected = event.sequence
			hasExpected = true
		}
		if hasExpected && event.sequence > expected && payload == nil {
			blocked[event.sequenceEpoch] = true
			continue
		}
		expectedByEpoch[event.sequenceEpoch] = event.sequence + 1
		if !isCommit {
			continue
		}
		compactionCommit := (event.payload["transition_kind"] == "compaction" ||
			event.payload["correlation_kind"] == "compaction") &&
			event.payload["model_requests"] != nil
		if (!compactionCommit && len(event.inferenceIDs) != 1) || payload == nil {
			continue
		}
		baseWindowID, hasBaseWindow := payload["base_window_id"]
		var base []map[string]any
		if hasBaseWindow && baseWindowID != nil {
			base = windows[baseWindowID.(string)]
		}
		epochBaseline := payload["transition_kind"] == "epoch_baseline"
		statedMessagesValue, hasStated := payload["messages"]
		var reconstructed []map[string]any
		if base != nil && !epochBaseline {
			reconstructed = ApplyContextDelta(base, payload["delta"].([]map[string]any))
			mismatch := reconstructed == nil
			if !mismatch && hasStated && statedMessagesValue != nil {
				mismatch = canonicalJSON(messagesToAny(reconstructed)) != canonicalJSON(statedMessagesValue)
			}
			if mismatch {
				continue
			}
		}
		var window []map[string]any
		if hasStated && statedMessagesValue != nil {
			rawList, _ := statedMessagesValue.([]any)
			for _, item := range rawList {
				if m, ok := item.(map[string]any); ok {
					window = append(window, m)
				}
			}
		} else {
			window = reconstructed
		}
		if window == nil {
			continue
		}
		windows[payload["window_id"].(string)] = window
		lastWindow = window
		windowID := payload["window_id"].(string)
		lastWindowID = &windowID
		for _, id := range event.inferenceIDs {
			handled[id] = true
		}
		if compactionCommit {
			heldBase, heldOperations = holdCompactionContext(heldBase, heldOperations, payload, window, base)
		} else {
			heldBase = nil
			heldOperations = nil
		}
	}
	var nextSequence *int64
	if activeEpoch != nil {
		if expected, ok := expectedByEpoch[*activeEpoch]; ok {
			nextSequence = &expected
		}
	}
	blockedNow := activeEpoch != nil && blocked[*activeEpoch]
	return &v2SubjectState{
		eventCount:        eventCount,
		sequenceEpoch:     activeEpoch,
		nextSequence:      nextSequence,
		blocked:           blockedNow,
		windowID:          lastWindowID,
		window:            lastWindow,
		epochBaselineBase: epochBaselineBase,
		heldBase:          heldBase,
		heldOperations:    heldOperations,
	}, handled
}

// messagesToAny 消息列表转 any 列表（对拍用）。
func messagesToAny(messages []map[string]any) []any {
	out := make([]any, 0, len(messages))
	for _, message := range messages {
		out = append(out, message)
	}
	return out
}

// subjectV2Events 每 subject 的被移除事件，按 reducer 的去重方式。
// Python: :1387-1400。
func subjectV2Events(facts []*spanFacts) map[string][]*v2Event {
	bySubject := map[string]map[string]*v2Event{}
	for _, item := range facts {
		for _, event := range v2EventsOf(item.span) {
			events, ok := bySubject[event.subjectID]
			if !ok {
				events = map[string]*v2Event{}
				bySubject[event.subjectID] = events
			}
			existing := events[event.eventID]
			sameSpan := existing != nil &&
				existing.traceID == event.traceID && existing.spanID == event.spanID
			if existing == nil || (sameSpan && existing.fingerprint != event.fingerprint) {
				events[event.eventID] = event
			}
		}
	}
	out := map[string][]*v2Event{}
	for subjectID, events := range bySubject {
		var list []*v2Event
		for _, event := range events {
			list = append(list, event)
		}
		out[subjectID] = list
	}
	return out
}

// ──────────────────────────── checkpoint ────────────────────────────

// MessageEncoder 消息列表编码器（按引用存链）。Python: :1407。
type MessageEncoder func([]map[string]any) any

// MessageDecoder 消息引用解码器。Python: :1408。
type MessageDecoder func(any) []map[string]any

// RetiredSubject viewer 如何分组一个 subject 的被移除记录、以及它何时初见。
// projected 说明该 subject 来自投影记录——viewer 对它的偏好高于仅列出的记录。
// Python: :1411-1425。
type RetiredSubject struct {
	DisplayName             string
	Kind                    string
	ParentID                *string
	SessionID               *string
	Projected               bool
	FirstObservedTimeUnixNano int64
}

// TurnCounters 被移除页留下的 turn 编号状态。Python: :1428-1435。
type TurnCounters struct {
	MaxNumber     int64
	Unnumbered    int
	TraceTurnIDs  map[string][]string
}

// LineageSeed 一条被移除的请求，后续 schema-v1 请求仍要与之比对。
// Python: :1437-1444。
type LineageSeed struct {
	SessionKey   string
	HandledByV2  bool
	SetsPrompt   bool
	Record       map[string]any
	Sequences    map[string][2]any
}

// RetentionCheckpoint 一个 subject 的被移除 turn 页留下的 derived 状态。
// Python: :1448-1464。
type RetentionCheckpoint struct {
	SubjectID         string
	BoundaryTurnKey   *string
	BoundaryChangeSeq int64
	Subject           *RetiredSubject
	Turns             TurnCounters
	Requests          map[string]int64
	Lineage           []LineageSeed
	V2                map[string]*v2SubjectState
	Usage             map[string]int64
}

// NewRetentionCheckpoint 构造（Python dataclass 默认值）。
func NewRetentionCheckpoint(subjectID string) *RetentionCheckpoint {
	return &RetentionCheckpoint{
		SubjectID: subjectID,
		Requests:  map[string]int64{},
		Turns:     TurnCounters{TraceTurnIDs: map[string][]string{}},
		V2:        map[string]*v2SubjectState{},
		Usage:     map[string]int64{},
	}
}

// AddUsage 把被移除请求的 token 用量累入退役总量。Python: :1460-1463。
func (c *RetentionCheckpoint) AddUsage(usage map[string]int64) {
	for key, value := range usage {
		c.Usage[key] += value
	}
}

// ToState 序列化为 checkpoint 契约，消息列表按引用存储。
// Python: :1466-1530 to_state。
func (c *RetentionCheckpoint) ToState(encodeMessages MessageEncoder) map[string]any {
	var subject any
	if c.Subject != nil {
		subject = map[string]any{
			"display_name":                   c.Subject.DisplayName,
			"kind":                           c.Subject.Kind,
			"parent_id":                      c.Subject.ParentID,
			"session_id":                     c.Subject.SessionID,
			"projected":                      c.Subject.Projected,
			"first_observed_time_unix_nano":  strconvFormatInt(c.Subject.FirstObservedTimeUnixNano),
		}
	}
	v2 := map[string]any{}
	for subjectID, state := range c.V2 {
		var window any
		if state.windowID != nil && state.window != nil {
			window = map[string]any{"id": *state.windowID, "messages": encodeMessages(state.window)}
		}
		var held any
		if state.heldBase != nil && state.heldOperations != nil {
			held = map[string]any{
				"base":       encodeMessages(state.heldBase),
				"operations": encodeMessages(state.heldOperations),
			}
		}
		var epochBaselineBase any
		if state.epochBaselineBase != nil {
			epochBaselineBase = encodeMessages(state.epochBaselineBase)
		}
		var nextSequence any
		if state.nextSequence != nil {
			nextSequence = *state.nextSequence
		}
		var sequenceEpoch any
		if state.sequenceEpoch != nil {
			sequenceEpoch = *state.sequenceEpoch
		}
		v2[subjectID] = map[string]any{
			"event_count":        state.eventCount,
			"sequence_epoch":     sequenceEpoch,
			"next_sequence":      nextSequence,
			"blocked":            state.blocked,
			"window":             window,
			"epoch_baseline_base": epochBaselineBase,
			"held":               held,
		}
	}
	traceTurnIDs := map[string]any{}
	for traceID, ids := range c.Turns.TraceTurnIDs {
		list := make([]any, 0, len(ids))
		for _, id := range ids {
			list = append(list, id)
		}
		traceTurnIDs[traceID] = list
	}
	var boundaryTurnKey any
	if c.BoundaryTurnKey != nil {
		boundaryTurnKey = *c.BoundaryTurnKey
	}
	_ = boundaryTurnKey
	lineage := make([]any, 0, len(c.Lineage))
	for _, seed := range c.Lineage {
		sequences := map[string]any{}
		for key, head := range seed.Sequences {
			sequences[key] = map[string]any{"hash": head[0], "depth": head[1]}
		}
		lineage = append(lineage, map[string]any{
			"session_key":    seed.SessionKey,
			"handled_by_v2":  seed.HandledByV2,
			"sets_prompt":    seed.SetsPrompt,
			"record":         seed.Record,
			"sequences":      sequences,
		})
	}
	requests := map[string]any{}
	for key, value := range c.Requests {
		requests[key] = value
	}
	usage := map[string]any{}
	for key, value := range c.Usage {
		usage[key] = value
	}
	return map[string]any{
		"version":  CheckpointStateVersion,
		"subject":  subject,
		"turns": map[string]any{
			"max_number":      c.Turns.MaxNumber,
			"unnumbered":      c.Turns.Unnumbered,
			"trace_turn_ids":  traceTurnIDs,
		},
		"requests": requests,
		"lineage":  lineage,
		"v2":       v2,
		"usage":    usage,
	}
}

// RetentionCheckpointFromState 读回已存的 checkpoint，解析其消息引用。
// Python: :1532-1585 from_state（类方法）。
func RetentionCheckpointFromState(subjectID string, state map[string]any, decodeMessages MessageDecoder, boundaryTurnKey *string, boundaryChangeSeq int64) *RetentionCheckpoint {
	checkpoint := NewRetentionCheckpoint(subjectID)
	checkpoint.BoundaryTurnKey = boundaryTurnKey
	checkpoint.BoundaryChangeSeq = boundaryChangeSeq
	if subjectMap, ok := state["subject"].(map[string]any); ok {
		parentID, _ := subjectMap["parent_id"].(string)
		sessionID, _ := subjectMap["session_id"].(string)
		firstObserved := parseIntAny(subjectMap["first_observed_time_unix_nano"])
		checkpoint.Subject = &RetiredSubject{
			DisplayName:               asString(subjectMap["display_name"]),
			Kind:                      asString(subjectMap["kind"]),
			ParentID:                  optionalString(parentID),
			SessionID:                 optionalString(sessionID),
			Projected:                 asBool(subjectMap["projected"]),
			FirstObservedTimeUnixNano: firstObserved,
		}
	}
	if turns, ok := state["turns"].(map[string]any); ok {
		checkpoint.Turns.MaxNumber = parseIntAny(turns["max_number"])
		checkpoint.Turns.Unnumbered = int(parseIntAny(turns["unnumbered"]))
		if raw, ok := turns["trace_turn_ids"].(map[string]any); ok {
			checkpoint.Turns.TraceTurnIDs = map[string][]string{}
			for traceID, idsAny := range raw {
				var ids []string
				if list, isList := idsAny.([]any); isList {
					for _, id := range list {
						ids = append(ids, asString(id))
					}
				}
				checkpoint.Turns.TraceTurnIDs[traceID] = ids
			}
		}
	}
	if raw, ok := state["requests"].(map[string]any); ok {
		for key, value := range raw {
			checkpoint.Requests[key] = parseIntAny(value)
		}
	}
	if lineageList, ok := state["lineage"].([]any); ok {
		for _, seedAny := range lineageList {
			seedMap, isMap := seedAny.(map[string]any)
			if !isMap {
				continue
			}
			record, _ := seedMap["record"].(map[string]any)
			sequences := map[string][2]any{}
			if raw, ok := seedMap["sequences"].(map[string]any); ok {
				for key, headAny := range raw {
					head, isHead := headAny.(map[string]any)
					if !isHead {
						continue
					}
					sequences[key] = [2]any{head["hash"], parseIntAny(head["depth"])}
				}
			}
			checkpoint.Lineage = append(checkpoint.Lineage, LineageSeed{
				SessionKey:  asString(seedMap["session_key"]),
				HandledByV2: asBool(seedMap["handled_by_v2"]),
				SetsPrompt:  asBool(seedMap["sets_prompt"]),
				Record:      record,
				Sequences:   sequences,
			})
		}
	}
	if v2Raw, ok := state["v2"].(map[string]any); ok {
		for v2SubjectID, storedAny := range v2Raw {
			stored, isMap := storedAny.(map[string]any)
			if !isMap {
				continue
			}
			newState := &v2SubjectState{
				eventCount: int(parseIntAny(stored["event_count"])),
				blocked:    asBool(stored["blocked"]),
			}
			if epoch, ok := stored["sequence_epoch"].(string); ok {
				newState.sequenceEpoch = &epoch
			}
			if next, ok := stored["next_sequence"].(int64); ok {
				newState.nextSequence = &next
			}
			if window, ok := stored["window"].(map[string]any); ok {
				windowID := asString(window["id"])
				newState.windowID = &windowID
				newState.window = decodeMessages(window["messages"])
			}
			newState.epochBaselineBase = decodeMessages(stored["epoch_baseline_base"])
			if held, ok := stored["held"].(map[string]any); ok {
				newState.heldBase = decodeMessages(held["base"])
				newState.heldOperations = decodeMessages(held["operations"])
			}
			checkpoint.V2[v2SubjectID] = newState
		}
	}
	if raw, ok := state["usage"].(map[string]any); ok {
		for key, value := range raw {
			checkpoint.Usage[key] = parseIntAny(value)
		}
	}
	return checkpoint
}

// CheckpointSequenceHeads 已存 checkpoint 状态引用的每条序列，稳定序。
// Python: :1587-1620 checkpoint_sequence_heads。
func CheckpointSequenceHeads(state map[string]any) []string {
	var heads []string
	add := func(reference any) {
		if m, ok := reference.(map[string]any); ok {
			if hash, isStr := m["hash"].(string); isStr {
				heads = append(heads, hash)
			}
		}
	}
	if lineageList, ok := state["lineage"].([]any); ok {
		for _, seedAny := range lineageList {
			seedMap, isMap := seedAny.(map[string]any)
			if !isMap {
				continue
			}
			if sequences, ok := seedMap["sequences"].(map[string]any); ok {
				for _, reference := range sequences {
					add(reference)
				}
			}
		}
	}
	if v2Raw, ok := state["v2"].(map[string]any); ok {
		for _, storedAny := range v2Raw {
			stored, isMap := storedAny.(map[string]any)
			if !isMap {
				continue
			}
			if window, ok := stored["window"].(map[string]any); ok {
				add(window["messages"])
			}
			add(stored["epoch_baseline_base"])
			if held, ok := stored["held"].(map[string]any); ok {
				add(held["base"])
				add(held["operations"])
			}
		}
	}
	// dict.fromkeys 保序去重。
	seen := map[string]bool{}
	var unique []string
	for _, head := range heads {
		if !seen[head] {
			seen[head] = true
			unique = append(unique, head)
		}
	}
	return unique
}

// mergeLineage 每条根 lineage 只保留后续请求仍在读的请求。
// 最后一条请求（其输出）、最后一条未被 schema-v2 提交接住的请求（其输入）与
// 最后一条陈述提示的此类请求。只按序回放这几条，与回放全部等价。
// Python: :1622-1642 _merge_lineage。
func mergeLineage(seeds []LineageSeed) []LineageSeed {
	lastOutput := map[string]int{}
	lastInput := map[string]int{}
	lastPrompt := map[string]int{}
	for index, seed := range seeds {
		lastOutput[seed.SessionKey] = index
		if seed.HandledByV2 {
			continue
		}
		lastInput[seed.SessionKey] = index
		if seed.SetsPrompt {
			lastPrompt[seed.SessionKey] = index
		}
	}
	kept := map[int]bool{}
	for _, index := range lastOutput {
		kept[index] = true
	}
	for _, index := range lastInput {
		kept[index] = true
	}
	for _, index := range lastPrompt {
		kept[index] = true
	}
	var out []LineageSeed
	for index, seed := range seeds {
		if kept[index] {
			out = append(out, seed)
		}
	}
	return out
}

// retireSubject 记录 viewer 如何分组一个 subject 的被移除记录、何时初见。
// viewer 从 subject 的第一条投影记录取主体，仅当无投影记录时才取自第一条
// 列出记录。subject 按"其下列出的任何记录的最早观察"排序：投影记录按 span
// 开始或观察时刻，其余按后者。Python: :1644-1673 _retire_subject。
func retireSubject(checkpoint *RetentionCheckpoint, retention *GroupRetention, facts []*spanFacts, payloads map[string]map[string]any) {
	if len(retention.ListedRows) == 0 {
		return
	}
	firstObserved := int64(-1)
	for _, row := range retention.ListedRows {
		candidate := row.ObservedTimeUnixNano
		if row.Projected {
			candidate = row.StartTimeUnixNano
			if row.ObservedTimeUnixNano < candidate {
				candidate = row.ObservedTimeUnixNano
			}
		}
		if firstObserved < 0 || candidate < firstObserved {
			firstObserved = candidate
		}
	}
	var subject ViewSubject
	projected := false
	if len(facts) > 0 && (checkpoint.Subject == nil || !checkpoint.Subject.Projected) {
		subject = ViewSubjectOf(facts[0].span)
		projected = true
	} else if checkpoint.Subject == nil {
		subject = ViewSubjectOf(SoleSpan(payloads[rowIdentity(retention.ListedRows[0])]))
		projected = false
	} else {
		if firstObserved < checkpoint.Subject.FirstObservedTimeUnixNano {
			checkpoint.Subject.FirstObservedTimeUnixNano = firstObserved
		}
		return
	}
	if checkpoint.Subject != nil && checkpoint.Subject.FirstObservedTimeUnixNano < firstObserved {
		firstObserved = checkpoint.Subject.FirstObservedTimeUnixNano
	}
	checkpoint.Subject = &RetiredSubject{
		DisplayName:               subject.DisplayName,
		Kind:                      subject.Kind,
		ParentID:                  subject.ParentID,
		SessionID:                 subject.SessionID,
		Projected:                 projected,
		FirstObservedTimeUnixNano: firstObserved,
	}
}

// AdvanceCheckpoint 把一个 subject 的被移除记录折叠进其 checkpoint。
// usage 留给调用方——它在会话的每条被移除记录上求和。
// Python: :1676-1760 advance_checkpoint。
func AdvanceCheckpoint(previous *RetentionCheckpoint, retention *GroupRetention, payloads map[string]map[string]any, resolveValue func(string) *string) *RetentionCheckpoint {
	checkpoint := previous
	if checkpoint == nil {
		checkpoint = NewRetentionCheckpoint(retention.SubjectID)
	}
	rows := retention.DeletedRows
	var facts []*spanFacts
	for _, row := range rows {
		otlp := payloads[rowIdentity(row)]
		span := SoleSpan(otlp)
		if otlp == nil || span == nil {
			continue
		}
		resolved := resolveSpan(span, resolveValue)
		facts = append(facts, &spanFacts{row: row, otlp: otlp, span: resolved, attributes: attributeEntries(resolved["attributes"])})
	}
	retireSubject(checkpoint, retention, facts, payloads)
	if retention.MaxNumber > checkpoint.Turns.MaxNumber {
		checkpoint.Turns.MaxNumber = retention.MaxNumber
	}
	checkpoint.Turns.Unnumbered += retention.Unnumbered
	traceTurnIDs := map[string][]string{}
	remainingIDs := make([]string, 0, len(retention.RemainingTraceIDs))
	for traceID := range retention.RemainingTraceIDs {
		remainingIDs = append(remainingIDs, traceID)
	}
	sort.Strings(remainingIDs)
	for _, traceID := range remainingIDs {
		turnIDSet := map[string]bool{}
		for _, id := range checkpoint.Turns.TraceTurnIDs[traceID] {
			turnIDSet[id] = true
		}
		for _, row := range rows {
			if row.TraceID == traceID && row.TurnID != nil {
				turnIDSet[*row.TurnID] = true
			}
		}
		if len(turnIDSet) > 0 {
			ids := make([]string, 0, len(turnIDSet))
			for id := range turnIDSet {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			traceTurnIDs[traceID] = ids
		}
	}
	checkpoint.Turns.TraceTurnIDs = traceTurnIDs
	if len(retention.DeletedKeys) > 0 {
		key := retention.DeletedKeys[len(retention.DeletedKeys)-1]
		checkpoint.BoundaryTurnKey = &key
	}
	for _, row := range rows {
		if row.ChangeSeq > checkpoint.BoundaryChangeSeq {
			checkpoint.BoundaryChangeSeq = row.ChangeSeq
		}
	}
	var v2Facts, legacyFacts []*spanFacts
	for _, item := range facts {
		if isV2Record(item.span) {
			v2Facts = append(v2Facts, item)
		} else {
			legacyFacts = append(legacyFacts, item)
		}
	}
	handled := map[string]bool{}
	for v2SubjectID, events := range subjectV2Events(v2Facts) {
		state, handledIDs := replayV2Subject(checkpoint.V2[v2SubjectID], events)
		checkpoint.V2[v2SubjectID] = state
		for id := range handledIDs {
			handled[id] = true
		}
	}
	var inferences []*spanFacts
	for _, item := range legacyFacts {
		if isInference(item) {
			inferences = append(inferences, item)
		}
	}
	byRequestKey := map[string][]*spanFacts{}
	for _, item := range inferences {
		key := requestSubjectKey(item)
		byRequestKey[key] = append(byRequestKey[key], item)
	}
	numberByIdentity := map[string]int64{}
	requestKeys := make([]string, 0, len(byRequestKey))
	for key := range byRequestKey {
		requestKeys = append(requestKeys, key)
	}
	sort.Strings(requestKeys)
	for _, key := range requestKeys {
		items := byRequestKey[key]
		offset := checkpoint.Requests[key]
		ordered := make([]*spanFacts, len(items))
		copy(ordered, items)
		sort.SliceStable(ordered, func(i, j int) bool {
			if ordered[i].row.StartTimeUnixNano != ordered[j].row.StartTimeUnixNano {
				return ordered[i].row.StartTimeUnixNano < ordered[j].row.StartTimeUnixNano
			}
			if ordered[i].row.TraceID != ordered[j].row.TraceID {
				return ordered[i].row.TraceID < ordered[j].row.TraceID
			}
			return ordered[i].row.SpanID < ordered[j].row.SpanID
		})
		for index, item := range ordered {
			numberByIdentity[rowIdentity(item.row)] = offset + int64(index) + 1
		}
		checkpoint.Requests[key] = offset + int64(len(items))
	}
	byIdentity := map[string]*spanFacts{}
	for _, item := range legacyFacts {
		byIdentity[rowIdentity(item.row)] = item
	}
	behaviorOrder := make([]*spanFacts, len(inferences))
	copy(behaviorOrder, inferences)
	sort.SliceStable(behaviorOrder, func(i, j int) bool {
		if behaviorOrder[i].row.StartTimeUnixNano != behaviorOrder[j].row.StartTimeUnixNano {
			return behaviorOrder[i].row.StartTimeUnixNano < behaviorOrder[j].row.StartTimeUnixNano
		}
		a := numberByIdentity[rowIdentity(behaviorOrder[i].row)]
		b := numberByIdentity[rowIdentity(behaviorOrder[j].row)]
		if a != b {
			return a < b
		}
		if behaviorOrder[i].row.TraceID != behaviorOrder[j].row.TraceID {
			return behaviorOrder[i].row.TraceID < behaviorOrder[j].row.TraceID
		}
		return behaviorOrder[i].row.SpanID < behaviorOrder[j].row.SpanID
	})
	seeds := append([]LineageSeed{}, checkpoint.Lineage...)
	for _, item := range behaviorOrder {
		if hasToolAncestor(item, byIdentity) {
			continue
		}
		inferenceID := stringValue(item.attributes, inferenceIDKey)
		seedHandledByV2 := handled[item.row.SpanID] ||
			(inferenceID != nil && handled[*inferenceID])
		sequences := map[string][2]any{}
		for key, head := range RecordSequenceHeads(item.otlp) {
			sequences[key] = head
		}
		seeds = append(seeds, LineageSeed{
			SessionKey:  behaviorSessionKey(item),
			HandledByV2: seedHandledByV2,
			SetsPrompt:  setsPrompt(item.attributes),
			Record:      item.otlp,
			Sequences:   sequences,
		})
	}
	checkpoint.Lineage = mergeLineage(seeds)
	return checkpoint
}

// asString any → string。
func asString(value any) string {
	text, _ := value.(string)
	return text
}

// asBool any → bool。
func asBool(value any) bool {
	result, _ := value.(bool)
	return result
}

// parseIntAny any → int64（数字/数字串）。
func parseIntAny(value any) int64 {
	if number, ok := value.(json.Number); ok {
		parsed, err := number.Int64()
		if err == nil {
			return parsed
		}
	}
	if number, ok := value.(int64); ok {
		return number
	}
	if text, ok := value.(string); ok {
		if parsed, ok := parseIntExact(text); ok {
			return parsed
		}
	}
	return 0
}
