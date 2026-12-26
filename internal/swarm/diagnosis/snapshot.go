package diagnosis

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/config"
)

// 分页与链解析常量（Python snapshot.py:27-29）
const (
	// recordPageSize 单主体链单页上限
	recordPageSize = 200
	// maxRecordPagesPerSubject 单主体最大分页数
	maxRecordPagesPerSubject = 500
	// sequencePrefix 长内容占位前缀
	sequencePrefix = "@oj-seq:"
	// lifecycleRunning 生命周期运行中标记
	lifecycleRunning = "running"
)

// teamLaneKinds 团队模式分析头部计入的泳道种类（Python snapshot.py:32 _TEAM_LANE_KINDS）
var teamLaneKinds = map[string]bool{"team_leader": true, "team_member": true}

// ──────────────────────────── 结构体 ────────────────────────────

// SubjectReader 快照装载器依赖的 AsyncTrajectoryReader 子集（Python snapshot.py:35 SubjectReader Protocol）。
// 具体实现为 22.7 store 的 *observabilitystore.AsyncTrajectoryReader，方法面已逐一对齐。
type SubjectReader interface {
	// ListSubjects 列一个会话的执行主体（返回 items、epoch、watermark）
	ListSubjects(sessionID string, afterRevision int64) ([]map[string]any, string, int64, error)
	// GetSubjectRecords 读一个主体链的一页
	GetSubjectRecords(sessionID string, subjectID string, sinceRevision int64, limit int, maxBytes int64) (map[string]any, error)
	// ResolveSequences 解析内容寻址链
	ResolveSequences(sessionID string, seqHashes []string, sinceRevision int64) (map[string]any, error)
}

// TrajectoryRecord 从 store 导出的一条已完结 span（Python snapshot.py:70 TrajectoryRecord）。
// otlp 内恰含这一条 span，长 @oj-seq 内容已还原。
type TrajectoryRecord struct {
	// TraceID 32 位十六进制追踪标识
	TraceID string
	// SpanID 16 位十六进制 span 标识
	SpanID string
	// ParentSpanID 父 span 标识（可空）
	ParentSpanID *string
	// StartNano span 起始 Unix 纳秒
	StartNano int64
	// EndNano span 结束 Unix 纳秒（不早于起始）
	EndNano int64
	// Otlp OTLP 载荷
	OTLP map[string]any
}

// SubjectTrajectory 单个执行主体的已完结记录，按起始时间排序（Python snapshot.py:92 SubjectTrajectory）
type SubjectTrajectory struct {
	// SubjectID 主体标识
	SubjectID string
	// DisplayName 展示名
	DisplayName string
	// Kind 主体种类
	Kind string
	// Records 已完结记录
	Records []TrajectoryRecord
}

// TrajectorySnapshot 一个时点上会话的全部已完结记录（Python snapshot.py:102 TrajectorySnapshot）
type TrajectorySnapshot struct {
	// CapturedAtNS 快照时刻（Unix 纳秒）
	CapturedAtNS int64
	// Subjects 主体轨迹列表
	Subjects []SubjectTrajectory
}

// SubjectRange 单个主体的闭时间区间，与节点起始时间匹配（Python snapshot.py:110 SubjectRange）
type SubjectRange struct {
	// SubjectID 主体标识
	SubjectID string
	// StartNano 区间起点（含）
	StartNano int64
	// EndNano 区间终点（含）
	EndNano int64
}

// ScopeIndex 判定一个步引用是否属于被诊断范围的查找表（Python snapshot.py:426 ScopeIndex）
type ScopeIndex struct {
	// spans (subject_id, trace_id, span_id) → (start, end)
	spans map[[3]string][2]int64
	// ranges subject_id → 区间
	ranges map[string]SubjectRange
}

// ──────────────────────────── 导出函数 ────────────────────────────

// RebuildAttributes 返回把 @oj-seq 引用替换为内容的 otlp 副本（Python snapshot.py:126 rebuild_attributes）
func RebuildAttributes(otlp map[string]any, sequences map[string]any,
	chains map[string][]string, blobs map[string]string) map[string]any {
	// Python sequences: Mapping[str, Mapping[str, Any]]（引用对象带 hash）
	rebuilt := map[string]string{}
	for key, refAny := range sequences {
		reference, ok := refAny.(map[string]any)
		if !ok {
			continue
		}
		head, _ := reference["hash"].(string)
		if head == "" {
			head = fmt.Sprintf("%v", reference["hash"])
		}
		elements := chains[head]
		if len(elements) == 0 {
			continue
		}
		parts := make([]string, 0, len(elements))
		broken := false
		for _, element := range elements {
			content, ok := blobs[element]
			if !ok {
				parts = nil
				broken = true
				break
			}
			parts = append(parts, content)
		}
		if broken || len(parts) == 0 {
			continue
		}
		joined := "["
		for i, part := range parts {
			if i > 0 {
				joined += ","
			}
			joined += part
		}
		joined += "]"
		rebuilt[key] = joined
	}
	if len(rebuilt) == 0 {
		copied := map[string]any{}
		for k, v := range otlp {
			copied[k] = v
		}
		return copied
	}
	// 深拷贝后原位替换（Python json.loads(json.dumps(otlp))）
	raw, _ := json.Marshal(otlp)
	copied := map[string]any{}
	_ = json.Unmarshal(raw, &copied)
	resourceSpans, _ := copied["resourceSpans"].([]any)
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
				attributes, _ := span["attributes"].([]any)
				for _, attributeAny := range attributes {
					replaceSequenceAttribute(attributeAny, rebuilt)
				}
			}
		}
	}
	return copied
}

// replaceSequenceAttribute 原位把一个 @oj-seq 占位属性换成重建内容（Python snapshot.py:159）
func replaceSequenceAttribute(attributeAny any, rebuilt map[string]string) {
	attribute, ok := attributeAny.(map[string]any)
	if !ok {
		return
	}
	key, _ := attribute["key"].(string)
	value, ok := attribute["value"].(map[string]any)
	if _, isRebuilt := rebuilt[key]; !isRebuilt || !ok {
		return
	}
	content, _ := value["stringValue"].(string)
	if len(content) >= len(sequencePrefix) && content[:len(sequencePrefix)] == sequencePrefix {
		value["stringValue"] = rebuilt[key]
	}
}

// splitRecords 把一份 OTLP 载荷按 span 切成多条记录（Python snapshot.py:172 _split_records）
func splitRecords(otlp map[string]any, envelope map[string]any, subjectID string) []TrajectoryRecord {
	records := []TrajectoryRecord{}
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
				traceID := stringOr(span["traceId"], stringOr(envelope["trace_id"], ""))
				spanID := stringOr(span["spanId"], stringOr(envelope["span_id"], ""))
				ref := StepRef{TraceID: traceID, SpanID: spanID, SubjectID: subjectID}
				if err := ref.Validate(); err != nil {
					continue
				}
				start := toInt(span["startTimeUnixNano"])
				end := toInt(span["endTimeUnixNano"])
				if end < start {
					end = start
				}
				var parent *string
				if raw, ok := span["parentSpanId"]; ok {
					parentStr := fmt.Sprintf("%v", raw)
					if parentStr != "" && parentStr != "<nil>" {
						parent = &parentStr
					}
				}
				// 单 span OTLP 载荷：resource/scope 的其余键保留（Python ** 展开语义）
				resourcePayload := map[string]any{}
				for k, v := range resource {
					if k != "scopeSpans" {
						resourcePayload[k] = v
					}
				}
				scopePayload := map[string]any{}
				for k, v := range scope {
					if k != "spans" {
						scopePayload[k] = v
					}
				}
				scopePayload["spans"] = []any{span}
				resourcePayload["scopeSpans"] = []any{scopePayload}
				records = append(records, TrajectoryRecord{
					TraceID:      traceID,
					SpanID:       spanID,
					ParentSpanID: parent,
					StartNano:    start,
					EndNano:      end,
					OTLP:         map[string]any{"resourceSpans": []any{resourcePayload}},
				})
			}
		}
	}
	return records
}

// subjectsOnAnalysisLanes 保留分析头部计入的主体（Python snapshot.py:223 _subjects_on_analysis_lanes）。
// 团队模式只显示 leader 与 member 泳道；session-root 与 monitor span 留在另一主体、
// 不计入总数。没有团队泳道的会话保留全部主体。
func subjectsOnAnalysisLanes(items []map[string]any) []map[string]any {
	kinds := map[string]bool{}
	for _, item := range items {
		kind, _ := item["kind"].(string)
		if kind == "" {
			kind = fmt.Sprintf("%v", item["kind"])
		}
		kinds[kind] = true
	}
	hasTeamLane := false
	for kind := range kinds {
		if teamLaneKinds[kind] {
			hasTeamLane = true
			break
		}
	}
	if !hasTeamLane {
		return items
	}
	kept := make([]map[string]any, 0, len(items))
	for _, item := range items {
		kind, _ := item["kind"].(string)
		if kind == "" {
			kind = fmt.Sprintf("%v", item["kind"])
		}
		if teamLaneKinds[kind] {
			kept = append(kept, item)
		}
	}
	return kept
}

// isPersistentTeamRoot 判断 record 是否持久团队会话的根 span（Python snapshot.py:236）。
// 集群模式在团队存续期保持一个 team.<name> span；空闲时它保持 running，
// 后续关闭也把它留在 session 主体上而非团队泳道。无论如何它是会话信封，
// 不是要诊断的步。
func isPersistentTeamRoot(record TrajectoryRecord) bool {
	if record.ParentSpanID != nil && *record.ParentSpanID != "" {
		return false
	}
	return len(spanName(record)) >= len("team.") && spanName(record)[:len("team.")] == "team."
}

// spanName 返回 record 所存单 span 的名称（Python snapshot.py:249 _span_name）
func spanName(record TrajectoryRecord) string {
	resourceSpans, _ := record.OTLP["resourceSpans"].([]any)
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
				if span, ok := spanAny.(map[string]any); ok {
					return stringOr(span["name"], "")
				}
			}
		}
	}
	return ""
}

// sequenceHearts 返回 records 的 sequences 引用的去重排序链头（Python snapshot.py:263 _sequence_heads）
func sequenceHeads(records []map[string]any) []string {
	heads := map[string]bool{}
	for _, row := range records {
		sequences, _ := row["sequences"].(map[string]any)
		for _, referenceAny := range sequences {
			reference, ok := referenceAny.(map[string]any)
			if !ok {
				continue
			}
			if hash, ok := reference["hash"]; ok && hash != nil && fmt.Sprintf("%v", hash) != "" {
				heads[fmt.Sprintf("%v", hash)] = true
			}
		}
	}
	result := make([]string, 0, len(heads))
	for head := range heads {
		result = append(result, head)
	}
	sort.Strings(result)
	return result
}

// LoadTrajectorySnapshot 导出一个会话的全部已完结 span（Python snapshot.py:273 load_trajectory_snapshot）。
// 最新记录仍 running 的 span 不导出——它们单独返回，host 由此告知用户被搁置。
// 有团队泳道的会话只导出这些泳道（与分析头部一致）；team.<name> 会话根一律略去。
func LoadTrajectorySnapshot(ctx context.Context, reader SubjectReader, sessionID string) (*TrajectorySnapshot, []StepRef, error) {
	items, _, _, err := reader.ListSubjects(sessionID, 0)
	if err != nil {
		return nil, nil, err
	}
	items = subjectsOnAnalysisLanes(items)
	snapshot := &TrajectorySnapshot{CapturedAtNS: time.Now().UnixNano()}
	excludedRunning := []StepRef{}
	chains := map[string][]string{}
	blobs := map[string]string{}
	for _, item := range items {
		subjectID, _ := item["subject_id"].(string)
		if subjectID == "" {
			if raw := item["subject_id"]; raw != nil {
				subjectID = fmt.Sprintf("%v", raw)
			}
		}
		if subjectID == "" {
			continue
		}
		// 最新记录按 trace:span 身份去重（Python latest dict）
		type latestEntry struct {
			record    TrajectoryRecord
			lifecycle string
		}
		latest := map[string]latestEntry{}
		cursor := int64(0)
		for pageRound := 0; pageRound < maxRecordPagesPerSubject; pageRound++ {
			// Python: reader.get_subject_records(limit=_RECORD_PAGE_SIZE)——max_bytes
			// 走 reader 默认 DEFAULT_DETAIL_MAX_BYTES（config.py:45）。Go 无默认参数，
			// 显式传同值；22.9 真链实证：传 0 → 预算 1 字节 → 记录全 omitted →
			// snapshot 恒空 → EMPTY_SCOPE（D-22.9-9 一并登记）。
			page, err := reader.GetSubjectRecords(sessionID, subjectID, cursor, recordPageSize,
				config.DefaultTrajectoryDetailMaxBytes)
			if err != nil {
				return nil, nil, err
			}
			if page == nil {
				break
			}
			records := recordsListOf(page["records"])
			heads := sequenceHeads(records)
			missing := []string{}
			for _, head := range heads {
				if _, ok := chains[head]; !ok {
					missing = append(missing, head)
				}
			}
			if len(missing) > 0 {
				resolved, err := reader.ResolveSequences(sessionID, missing, 0)
				if err != nil {
					return nil, nil, err
				}
				if resolved != nil {
					// ⚠️ 22.9 真链实证修复：reader 进程内直调返回具体形态
					// （map[string][]string / map[string]string），JSON 往返
					// （wire）才是 map[string]any/[]any——双形态都要接住
					//（D-22.9-9 同族：进程内/线型摩擦）。
					for key, list := range sequenceChainsOf(resolved["sequences"]) {
						chains[key] = list
					}
					for key, value := range blobTextsOf(resolved["blobs"]) {
						blobs[key] = value
					}
				}
			}
			for _, row := range records {
				otlp, ok := row["otlp"].(map[string]any)
				if !ok {
					continue
				}
				sequences, _ := row["sequences"].(map[string]any)
				rebuilt := RebuildAttributes(otlp, sequences, chains, blobs)
				lifecycle := stringOr(row["lifecycle"], "")
				for _, record := range splitRecords(rebuilt, row, subjectID) {
					latest[record.TraceID+":"+record.SpanID] = latestEntry{record: record, lifecycle: lifecycle}
				}
			}
			hasMore := false
			if v, ok := page["has_more"].(bool); ok {
				hasMore = v
			}
			if !hasMore {
				break
			}
			cursor = toIntDefault(page["next_since_revision"], cursor)
		}
		trajectory := SubjectTrajectory{
			SubjectID:   subjectID,
			DisplayName: stringOr(item["display_name"], subjectID),
			Kind:        stringOr(item["kind"], ""),
		}
		for _, entry := range latest {
			if isPersistentTeamRoot(entry.record) {
				continue
			}
			if entry.lifecycle == lifecycleRunning {
				excludedRunning = append(excludedRunning, StepRef{
					TraceID:   entry.record.TraceID,
					SpanID:    entry.record.SpanID,
					SubjectID: subjectID,
				})
			} else {
				trajectory.Records = append(trajectory.Records, entry.record)
			}
		}
		sort.SliceStable(trajectory.Records, func(i, j int) bool {
			if trajectory.Records[i].StartNano != trajectory.Records[j].StartNano {
				return trajectory.Records[i].StartNano < trajectory.Records[j].StartNano
			}
			return trajectory.Records[i].SpanID < trajectory.Records[j].SpanID
		})
		snapshot.Subjects = append(snapshot.Subjects, trajectory)
	}
	return snapshot, excludedRunning, nil
}

// ResolveRanges 从 scope 推导逐主体时间区间（Python snapshot.py:356 resolve_ranges）。
// full scope 对每个有已完结记录的主体给出覆盖全部记录的一个区间；selection 保留
// 完整覆盖至少一条已完结记录（起止都在窗内）的区间，没有此类记录的区间丢弃。
// 空结果以 EMPTY_SCOPE（422）报错。
func ResolveRanges(snapshot *TrajectorySnapshot, scope DiagnosisScope) ([]SubjectRange, error) {
	populated := map[string]*SubjectTrajectory{}
	for i := range snapshot.Subjects {
		subject := &snapshot.Subjects[i]
		if len(subject.Records) > 0 {
			populated[subject.SubjectID] = subject
		}
	}
	ranges := []SubjectRange{}
	if scope.Kind == ScopeKindFull {
		for _, subject := range populated {
			minStart := subject.Records[0].StartNano
			maxEnd := subject.Records[0].EndNano
			for _, record := range subject.Records[1:] {
				if record.StartNano < minStart {
					minStart = record.StartNano
				}
				if record.EndNano > maxEnd {
					maxEnd = record.EndNano
				}
			}
			ranges = append(ranges, SubjectRange{SubjectID: subject.SubjectID, StartNano: minStart, EndNano: maxEnd})
		}
	} else {
		for _, item := range scope.Ranges {
			subject, ok := populated[item.SubjectID]
			if !ok {
				continue
			}
			start := nanoToI64(item.StartUnixNano)
			end := nanoToI64(item.EndUnixNano)
			// 与分析泳道同一规则：span 的起与止都落在选中窗内才计入。
			counted := false
			for _, record := range subject.Records {
				if spanFullyInRange(record, start, end) {
					counted = true
					break
				}
			}
			if counted {
				ranges = append(ranges, SubjectRange{SubjectID: item.SubjectID, StartNano: start, EndNano: end})
			}
		}
	}
	if len(ranges) == 0 {
		return nil, NewDiagnosisHostError("EMPTY_SCOPE", "no finished steps in the selected scope", 422)
	}
	return ranges, nil
}

// spanFullyInRange 判断 span 起止是否都落在 [start, end] 内（Python snapshot.py:401）
func spanFullyInRange(record TrajectoryRecord, startNano int64, endNano int64) bool {
	return startNano <= record.StartNano && record.EndNano <= endNano
}

// CountRecordsInRange 统计被主体区间完整覆盖的已完结记录数（Python snapshot.py:406 count_records_in_ranges）。
// 与轨迹分析取数一致：OTel span 起止都在窗内才计数（部分覆盖不计）。
func CountRecordsInRange(snapshot *TrajectorySnapshot, ranges []SubjectRange) int {
	window := map[string]SubjectRange{}
	for _, item := range ranges {
		window[item.SubjectID] = item
	}
	total := 0
	for i := range snapshot.Subjects {
		item, ok := window[snapshot.Subjects[i].SubjectID]
		if !ok {
			continue
		}
		for _, record := range snapshot.Subjects[i].Records {
			if spanFullyInRange(record, item.StartNano, item.EndNano) {
				total++
			}
		}
	}
	return total
}

// BuildScopeIndex 索引快照记录与逐主体区间（Python snapshot.py:433 ScopeIndex.build）
func BuildScopeIndex(snapshot *TrajectorySnapshot, ranges []SubjectRange) *ScopeIndex {
	spans := map[[3]string][2]int64{}
	for i := range snapshot.Subjects {
		for _, record := range snapshot.Subjects[i].Records {
			spans[[3]string{snapshot.Subjects[i].SubjectID, record.TraceID, record.SpanID}] =
				[2]int64{record.StartNano, record.EndNano}
		}
	}
	rangesMap := map[string]SubjectRange{}
	for _, item := range ranges {
		rangesMap[item.SubjectID] = item
	}
	return &ScopeIndex{spans: spans, ranges: rangesMap}
}

// Clamp 返回 [start, end] 裁剪到主体区间后的结果；无剩余返回 nil（Python snapshot.py:443 clamp）
func (s *ScopeIndex) Clamp(subjectID string, startNano int64, endNano int64) *[2]int64 {
	window, ok := s.ranges[subjectID]
	if !ok {
		return nil
	}
	start := startNano
	if window.StartNano > start {
		start = window.StartNano
	}
	end := endNano
	if window.EndNano < end {
		end = window.EndNano
	}
	if start > end {
		return nil
	}
	return &[2]int64{start, end}
}

// Admits 判断 ref 是否指向 scope 内某记录的节点（Python snapshot.py:452 admits）
func (s *ScopeIndex) Admits(ref StepRef) bool {
	window, hasWindow := s.ranges[ref.SubjectID]
	times, hasSpan := s.spans[[3]string{ref.SubjectID, ref.TraceID, ref.SpanID}]
	if !hasWindow || !hasSpan {
		return false
	}
	if ref.NodeID == nil || !IsValidNodeID(*ref.NodeID, ref.SubjectID) {
		return false
	}
	start, end := times[0], times[1]
	return start <= window.EndNano && end >= window.StartNano
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// stringOr 取 map 字符串值（Python str(x or "") 语义：nil→fallback）
func stringOr(raw any, fallback string) string {
	if raw == nil {
		return fallback
	}
	if s, ok := raw.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", raw)
}

// toInt 宽松转 int64，失败为 0（Python snapshot.py:119 _to_int）
func toInt(raw any) int64 {
	return toIntDefault(raw, 0)
}

// toIntDefault 宽松转 int64，失败用默认值
func toIntDefault(raw any, def int64) int64 {
	switch v := raw.(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case float64:
		return int64(v)
	case json.Number:
		n, err := v.Int64()
		if err == nil {
			return n
		}
	case string:
		var n int64
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil {
			return n
		}
	}
	return def
}

// nanoToI64 十进制纳秒串转 int64（校验已在 ValidateScope 完成）
func nanoToI64(value string) int64 {
	var n int64
	_, err := fmt.Sscanf(value, "%d", &n)
	if err != nil {
		return 0
	}
	return n
}

// recordsListOf 兼容 reader 进程内（[]map[string]any）与 JSON 往返（[]any）
// 两种 records 形态（D-22.9-9 同族）。
func recordsListOf(value any) []map[string]any {
	switch v := value.(type) {
	case []map[string]any:
		return v
	case []any:
		out := make([]map[string]any, 0, len(v))
		for _, item := range v {
			if row, ok := item.(map[string]any); ok {
				out = append(out, row)
			}
		}
		return out
	default:
		return nil
	}
}

// sequenceChainsOf 兼容 map[string]any（wire）与 map[string][]string（进程内）。
func sequenceChainsOf(value any) map[string][]string {
	out := map[string][]string{}
	switch v := value.(type) {
	case map[string]any:
		for key, elementsAny := range v {
			list := []string{}
			switch elements := elementsAny.(type) {
			case []any:
				for _, element := range elements {
					list = append(list, fmt.Sprintf("%v", element))
				}
			case []string:
				list = append(list, elements...)
			}
			out[key] = list
		}
	case map[string][]string:
		for key, elements := range v {
			out[key] = elements
		}
	}
	return out
}

// blobTextsOf 兼容 map[string]any（wire）与 map[string]string（进程内）。
func blobTextsOf(value any) map[string]string {
	out := map[string]string{}
	switch v := value.(type) {
	case map[string]any:
		for key, val := range v {
			out[key] = fmt.Sprintf("%v", val)
		}
	case map[string]string:
		for key, val := range v {
			out[key] = val
		}
	}
	return out
}
