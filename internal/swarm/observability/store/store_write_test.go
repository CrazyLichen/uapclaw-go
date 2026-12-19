package store

import (
	"encoding/json"
	"testing"
)

// buildOTLPPayload 构造最小合法 OTLP 载荷。
func buildOTLPPayload(traceID, spanID string, attrs map[string]any, statusCode any) []byte {
	span := map[string]any{
		"traceId":           traceID,
		"spanId":            spanID,
		"startTimeUnixNano": "1000",
		"endTimeUnixNano":   "2000",
	}
	if attrs != nil {
		entries := make([]any, 0, len(attrs))
		for key, value := range attrs {
			entries = append(entries, map[string]any{"key": key, "value": value})
		}
		span["attributes"] = entries
	}
	if statusCode != nil {
		span["status"] = map[string]any{"code": statusCode}
	}
	payload := map[string]any{
		"resourceSpans": []any{
			map[string]any{
				"scopeSpans": []any{
					map[string]any{"spans": []any{span}},
				},
			},
		},
	}
	out, err := json.Marshal(payload)
	if err != nil {
		panic(err)
	}
	return out
}

// strPtr 字符串指针。
func strPtr(v string) *string { return &v }

// newTestRecord 构造一条终态记录（直接组装；FromCore 转换的真实链路由
// Task 14 e2e 经真实 processor 验证——OtlpSpanRecord.payload 非导出）。
func newTestRecord(t *testing.T, traceID, spanID string, attrs map[string]any, statusCode any) TraceRecordData {
	t.Helper()
	raw := buildOTLPPayload(traceID, spanID, attrs, statusCode)
	return TraceRecordData{
		RawJSON:              raw,
		RawSha256:            sha256Hex(raw),
		TraceID:              traceID,
		SpanID:               spanID,
		StartTimeUnixNano:    1000,
		EndTimeUnixNano:      2000,
		SchemaVersion:        "2",
		Source:               "processor",
		CreatedAt:            1,
		ExecutionSubjectID:   "main",
		Lifecycle:            "final",
		RecordRevision:       1,
		ObservedTimeUnixNano: 2000,
		UpdateKind:           "completed",
		LogicalSizeBytes:     int64(len(raw)),
	}
}

// newTestStore 初始化好的存储器。
func newTestStore(t *testing.T) *TrajectoryStore {
	t.Helper()
	store := NewTrajectoryStore(t.TempDir()+"/trajectory.db", 7, true)
	if err := store.Initialize(); err != nil {
		t.Fatalf("Initialize 失败: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// TestWriteRecords_终态记录落库 归档行 + 当前态行（空 BLOB 标记）。
func TestWriteRecords_终态记录落库(t *testing.T) {
	store := newTestStore(t)
	record := newTestRecord(t, "trace-a", "span-a", map[string]any{
		"openjiuwen.turn.id": map[string]any{"stringValue": "t1"},
	}, nil)
	record.SessionID = strPtr("sess-1")
	result, err := store.WriteRecords([]TraceRecordData{record}, nil)
	if err != nil {
		t.Fatalf("WriteRecords 失败: %v", err)
	}
	if result.Inserted != 1 || result.Conflicts != 0 {
		t.Fatalf("inserted=1 conflicts=0，得 %+v", result)
	}
	conn, _ := store.RequireConnection()
	var archivedRaw, currentRaw []byte
	var lifecycle string
	if err := conn.QueryRow("SELECT raw_json FROM otlp_span_records WHERE trace_id='trace-a'").Scan(&archivedRaw); err != nil {
		t.Fatalf("归档行缺失: %v", err)
	}
	if err := conn.QueryRow("SELECT raw_json, lifecycle FROM trajectory_current_records WHERE trace_id='trace-a'").Scan(&currentRaw, &lifecycle); err != nil {
		t.Fatalf("当前态行缺失: %v", err)
	}
	if len(currentRaw) != 0 {
		t.Fatal("终态当前态行 payload 应为空 BLOB 标记")
	}
	if lifecycle != "final" {
		t.Fatalf("lifecycle 应为 final，得 %s", lifecycle)
	}
	decoded := decodePayload(archivedRaw)
	if string(decoded) != string(record.RawJSON) {
		t.Fatal("归档载荷解压后应与原始字节一致")
	}
	if len(result.Updates) != 1 || result.Updates[0].TraceID != "trace-a" {
		t.Fatalf("应有一个提交更新: %+v", result.Updates)
	}
}

// TestWriteRecords_同载荷幂等 相同 sha 重写只刷当前态，不重复归档、不记冲突。
func TestWriteRecords_同载荷幂等(t *testing.T) {
	store := newTestStore(t)
	record := newTestRecord(t, "trace-a", "span-a", nil, nil)
	if _, err := store.WriteRecords([]TraceRecordData{record}, nil); err != nil {
		t.Fatalf("第一次写入失败: %v", err)
	}
	result, err := store.WriteRecords([]TraceRecordData{record}, nil)
	if err != nil {
		t.Fatalf("第二次写入失败: %v", err)
	}
	if result.Inserted != 0 || result.Conflicts != 0 {
		t.Fatalf("重写应 inserted=0 conflicts=0，得 %+v", result)
	}
	conn, _ := store.RequireConnection()
	var count int
	if err := conn.QueryRow("SELECT COUNT(*) FROM otlp_span_records").Scan(&count); err != nil || count != 1 {
		t.Fatalf("归档行应恰 1 条，得 %d (err=%v)", count, err)
	}
}

// TestWriteRecords_冲突记账 同身份不同 sha 落冲突账并保留首份原始记录。
func TestWriteRecords_冲突记账(t *testing.T) {
	store := newTestStore(t)
	first := newTestRecord(t, "trace-a", "span-a", nil, nil)
	if _, err := store.WriteRecords([]TraceRecordData{first}, nil); err != nil {
		t.Fatalf("首次写入失败: %v", err)
	}
	// 同身份但载荷不同（属性多一个键）。
	second := newTestRecord(t, "trace-a", "span-a", map[string]any{
		"extra": map[string]any{"stringValue": "x"},
	}, nil)
	if second.RawSha256 == first.RawSha256 {
		t.Fatal("两份载荷应不同摘要")
	}
	result, err := store.WriteRecords([]TraceRecordData{second}, nil)
	if err != nil {
		t.Fatalf("冲突写入失败: %v", err)
	}
	if result.Conflicts != 1 {
		t.Fatalf("应记 1 冲突，得 %d", result.Conflicts)
	}
	conn, _ := store.RequireConnection()
	var incoming string
	if err := conn.QueryRow(
		"SELECT incoming_sha256 FROM otlp_record_conflicts WHERE trace_id='trace-a'",
	).Scan(&incoming); err != nil || incoming != second.RawSha256 {
		t.Fatalf("冲突账应记录 incoming sha: %v", err)
	}
	var raw []byte
	if err := conn.QueryRow(
		"SELECT raw_json FROM otlp_span_records WHERE trace_id='trace-a'").Scan(&raw); err != nil {
		t.Fatalf("首份记录应保留: %v", err)
	}
	if string(decodePayload(raw)) != string(first.RawJSON) {
		t.Fatal("归档应保留首份原始记录")
	}
}

// TestWriteRecords_hasError标记 错误 status 的归档行 has_error=1。
func TestWriteRecords_hasError标记(t *testing.T) {
	store := newTestStore(t)
	record := newTestRecord(t, "trace-a", "span-a", nil, 2)
	if !recordHasError(record.RawJSON) {
		t.Fatal("status code=2 应判错误")
	}
	if _, err := store.WriteRecords([]TraceRecordData{record}, nil); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	conn, _ := store.RequireConnection()
	var hasError int
	if err := conn.QueryRow(
		"SELECT has_error FROM otlp_span_records WHERE trace_id='trace-a'").Scan(&hasError); err != nil || hasError != 1 {
		t.Fatalf("has_error 应为 1，得 %d (err=%v)", hasError, err)
	}
}

// TestWriteRecords_运行快照修订门槛 旧修订不覆盖新修订。
func TestWriteRecords_运行快照修订门槛(t *testing.T) {
	store := newTestStore(t)
	snapshotRaw := buildOTLPPayload("trace-a", "span-a", nil, nil)
	running := newTestSnapshotRecord(t, snapshotRaw, "trace-a", "span-a", 3)
	result, err := store.WriteRecords([]TraceRecordData{running}, nil)
	if err != nil {
		t.Fatalf("写入快照失败: %v", err)
	}
	if result.Inserted != 1 {
		t.Fatalf("快照应落库，得 %+v", result)
	}
	if running.Lifecycle != "running" {
		t.Fatalf("快照 lifecycle 应为 running，得 %s", running.Lifecycle)
	}
	// 旧 revision（1 < 3）不得覆盖。
	staleRecord := newTestSnapshotRecord(t, snapshotRaw, "trace-a", "span-a", 1)
	result, err = store.WriteRecords([]TraceRecordData{staleRecord}, nil)
	if err != nil {
		t.Fatalf("写入旧快照失败: %v", err)
	}
	if result.Inserted != 0 {
		t.Fatalf("旧 revision 不应覆盖，得 %+v", result)
	}
	conn, _ := store.RequireConnection()
	var revision int
	if err := conn.QueryRow(
		"SELECT record_revision FROM trajectory_current_records WHERE trace_id='trace-a'").Scan(&revision); err != nil || revision != 3 {
		t.Fatalf("修订应保持 3，得 %d (err=%v)", revision, err)
	}
	var raw []byte
	if err := conn.QueryRow(
		"SELECT raw_json FROM trajectory_current_records WHERE trace_id='trace-a'").Scan(&raw); err != nil || len(raw) == 0 {
		t.Fatalf("running 行应保留自身载荷 (err=%v)", err)
	}
}

// TestWriteRecords_视图事实投影 view 列按载荷投影取值。
func TestWriteRecords_视图事实投影(t *testing.T) {
	store := newTestStore(t)
	attrs := map[string]any{
		"openjiuwen.execution.subject.id":           map[string]any{"stringValue": "subagent:x"},
		"openjiuwen.execution.subject.display_name": map[string]any{"stringValue": "助手"},
		"openjiuwen.execution.subject.kind":         map[string]any{"stringValue": "subagent"},
		"openjiuwen.execution.subject.parent_id":    map[string]any{"stringValue": "main"},
		"openjiuwen.turn.id":                        map[string]any{"stringValue": "turn-9"},
		"openjiuwen.turn.number":                    map[string]any{"intValue": "7"},
	}
	record := newTestRecord(t, "trace-a", "span-a", attrs, nil)
	if _, err := store.WriteRecords([]TraceRecordData{record}, nil); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	conn, _ := store.RequireConnection()
	var viewSubject, viewKind string
	var projected int
	var turnID *string
	var turnNumber *int64
	if err := conn.QueryRow(
		`SELECT view_subject_id, view_subject_kind, view_projected, turn_id, turn_number
		 FROM trajectory_current_records WHERE trace_id='trace-a'`,
	).Scan(&viewSubject, &viewKind, &projected, &turnID, &turnNumber); err != nil {
		t.Fatalf("读视图列失败: %v", err)
	}
	if viewSubject != "subagent:x" || viewKind != "subagent" {
		t.Fatalf("主体解析不符: %s/%s", viewSubject, viewKind)
	}
	if projected != 1 {
		t.Fatalf("载荷身份一致应投影，得 %d", projected)
	}
	if turnID == nil || *turnID != "turn-9" || turnNumber == nil || *turnNumber != 7 {
		t.Fatalf("turn 事实不符: %+v/%+v", turnID, turnNumber)
	}
}

// TestAppendStreamFrames_帧水位与终态丢弃 帧落库、终态后清空。
func TestAppendStreamFrames_帧水位与终态丢弃(t *testing.T) {
	store := newTestStore(t)
	frame := StreamFrameData{
		SessionID: "s1", ExecutionSubjectID: "main",
		TraceID: "trace-a", SpanID: "span-a",
		Sequence: 1, Kind: "text-delta", TimestampUnixNano: 5,
		Text: strPtr("你"),
	}
	final := newTestRecord(t, "trace-a", "span-a", nil, nil)
	final.SessionID = strPtr("s1")
	// 帧-only 批无当前态行时 Python 同样不产出提交更新；用 running 快照
	// 携带会话同批验证水位。
	running := newTestSnapshotRecord(t, buildOTLPPayload("trace-a", "span-a", nil, nil), "trace-a", "span-a", 1)
	running.SessionID = strPtr("s1")
	result, err := store.WriteRecords([]TraceRecordData{running}, []StreamFrameData{frame, frame})
	if err != nil {
		t.Fatalf("写帧失败: %v", err)
	}
	if len(result.Updates) == 0 || result.Updates[0].FrameSeq == 0 {
		t.Fatalf("帧水位应推进: %+v", result.Updates)
	}
	conn, _ := store.RequireConnection()
	var frameCount int
	if err := conn.QueryRow("SELECT COUNT(*) FROM trajectory_stream_frames").Scan(&frameCount); err != nil || frameCount != 2 {
		t.Fatalf("应落 2 帧，得 %d (err=%v)", frameCount, err)
	}
	var spanRefCount int
	if err := conn.QueryRow("SELECT COUNT(*) FROM trajectory_frame_spans").Scan(&spanRefCount); err != nil || spanRefCount != 1 {
		t.Fatalf("span 应只命名一次，得 %d (err=%v)", spanRefCount, err)
	}
	// 终态记录落库后帧被丢弃（discard_final_span_frames=true 默认）。
	if _, err := store.WriteRecords([]TraceRecordData{final}, nil); err != nil {
		t.Fatalf("写终态记录失败: %v", err)
	}
	if err := conn.QueryRow("SELECT COUNT(*) FROM trajectory_stream_frames").Scan(&frameCount); err != nil || frameCount != 0 {
		t.Fatalf("终态后帧应清空，得 %d (err=%v)", frameCount, err)
	}
	if err := conn.QueryRow("SELECT COUNT(*) FROM trajectory_frame_spans").Scan(&spanRefCount); err != nil || spanRefCount != 0 {
		t.Fatalf("终态后 span 命名应清空，得 %d (err=%v)", spanRefCount, err)
	}
}

// TestWriteRecords_未知帧种类报错 闭集外的 kind 响亮失败。
func TestWriteRecords_未知帧种类报错(t *testing.T) {
	store := newTestStore(t)
	frame := StreamFrameData{
		SessionID: "s1", ExecutionSubjectID: "main",
		TraceID: "trace-a", SpanID: "span-a",
		Sequence: 1, Kind: "bogus-kind", TimestampUnixNano: 5,
	}
	if _, err := store.WriteRecords(nil, []StreamFrameData{frame}); err == nil {
		t.Fatal("未知帧种类应报错")
	}
}

// TestReconcileOrphans_提示回填 缺归属的归档行被唯一提示回填。
func TestReconcileOrphans_提示回填(t *testing.T) {
	store := newTestStore(t)
	// 带会话的记录先落，构造提示源。
	withSession := newTestRecord(t, "trace-a", "span-a", nil, nil)
	withSession.SessionID = strPtr("sess-1")
	withSession.RequestID = strPtr("req-1")
	if _, err := store.WriteRecords([]TraceRecordData{withSession}, nil); err != nil {
		t.Fatalf("写入提示源失败: %v", err)
	}
	// 直接在库中插入一条缺会话同 trace 的归档行（模拟乱序到达）。
	conn, _ := store.RequireConnection()
	if _, err := conn.Exec(
		`INSERT INTO otlp_span_records (
			trace_id, span_id, start_time_unix_nano, end_time_unix_nano,
			schema_version, source, created_at, has_error, raw_json, raw_sha256
		) VALUES ('trace-a', 'span-b', 1, 1, '2', 'processor', 1, 0, X'00', 'orphan')`); err != nil {
		t.Fatalf("预置孤儿失败: %v", err)
	}
	records := []TraceRecordData{withSession}
	tx, err := conn.Begin()
	if err != nil {
		t.Fatalf("开事务失败: %v", err)
	}
	changed, err := reconcileOrphans(tx, records)
	if err != nil {
		t.Fatalf("对账失败: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("提交失败: %v", err)
	}
	if !changed["trace-a"] {
		t.Fatalf("trace-a 应被报为已变: %+v", changed)
	}
	var sessionID string
	if err := conn.QueryRow(
		"SELECT session_id FROM otlp_span_records WHERE trace_id='trace-a' AND span_id='span-b'",
	).Scan(&sessionID); err != nil || sessionID != "sess-1" {
		t.Fatalf("孤儿应回填会话: %s (err=%v)", sessionID, err)
	}
}

// TestTraceEligibility_模式闭集判定 已知模式记录可投影，未知模式整体拒绝。
func TestTraceEligibility_模式闭集判定(t *testing.T) {
	store := newTestStore(t)
	known := newTestRecord(t, "trace-a", "span-a", nil, nil)
	known.AgentMode = strPtr("agent.work.normal")
	if _, err := store.WriteRecords([]TraceRecordData{known}, nil); err != nil {
		t.Fatalf("写入已知模式失败: %v", err)
	}
	unknown := newTestRecord(t, "trace-b", "span-b", nil, nil)
	unknown.AgentMode = strPtr("mystery.mode")
	if _, err := store.WriteRecords([]TraceRecordData{unknown}, nil); err != nil {
		t.Fatalf("写入未知模式失败: %v", err)
	}
	conn, _ := store.RequireConnection()
	tx, err := conn.Begin()
	if err != nil {
		t.Fatalf("开事务失败: %v", err)
	}
	states, err := store.traceEligibility(tx, []string{"trace-a", "trace-b", "trace-c"})
	if err != nil {
		t.Fatalf("判定失败: %v", err)
	}
	_ = tx.Commit()
	if !states["trace-a"][0] || !states["trace-a"][1] {
		t.Fatalf("已知模式应 (true,true): %+v", states["trace-a"])
	}
	if !states["trace-b"][0] || states["trace-b"][1] {
		t.Fatalf("未知模式应 (true,false): %+v", states["trace-b"])
	}
	if states["trace-c"][0] {
		t.Fatalf("不存在的 trace 应 (false,_): %+v", states["trace-c"])
	}
}

// TestCommittedUpdates_按会话分组 同 trace 双会话各自报修订。
func TestCommittedUpdates_按会话分组(t *testing.T) {
	store := newTestStore(t)
	first := newTestRecord(t, "trace-a", "span-a", nil, nil)
	first.SessionID = strPtr("s1")
	second := newTestRecord(t, "trace-a", "span-b", nil, nil)
	second.SessionID = strPtr("s2")
	result, err := store.WriteRecords([]TraceRecordData{first, second}, nil)
	if err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	sessions := map[string]int{}
	for _, update := range result.Updates {
		sessions[update.SessionID] = update.Revision
		if update.StoreEpoch == nil {
			t.Fatal("更新应携带 epoch")
		}
	}
	if _, ok := sessions["s1"]; !ok {
		t.Fatalf("s1 应有更新: %+v", result.Updates)
	}
	if _, ok := sessions["s2"]; !ok {
		t.Fatalf("s2 应有更新: %+v", result.Updates)
	}
}

// TestDecodePayload_空标记 空 BLOB 解码为空。
func TestDecodePayload_空标记(t *testing.T) {
	if got := decodePayload(nil); len(got) != 0 {
		t.Fatalf("nil 应解码为空，得 %v", got)
	}
	if got := decodePayload([]byte{}); len(got) != 0 {
		t.Fatalf("空 BLOB 应解码为空，得 %v", got)
	}
}

// TestUniqueTextHint_矛盾即nil。
func TestUniqueTextHint_矛盾即nil(t *testing.T) {
	rows := []hintRow{
		{requestID: strPtr("r1")},
		{requestID: strPtr("r1")},
		{requestID: strPtr("r2")},
	}
	if got := uniqueTextHint(rows, hintFieldRequest); got != nil {
		t.Fatalf("矛盾提示应得 nil，得 %v", *got)
	}
	agreed := []hintRow{{requestID: strPtr("r1")}, {requestID: strPtr("r1")}}
	if got := uniqueTextHint(agreed, hintFieldRequest); got == nil || *got != "r1" {
		t.Fatalf("一致提示应得 r1")
	}
}

// newTestSnapshotRecord 构造一条 running 快照记录。
func newTestSnapshotRecord(t *testing.T, raw []byte, traceID, spanID string, revision int) TraceRecordData {
	t.Helper()
	return TraceRecordData{
		RawJSON:              raw,
		RawSha256:            sha256Hex(raw),
		TraceID:              traceID,
		SpanID:               spanID,
		StartTimeUnixNano:    1000,
		EndTimeUnixNano:      0,
		SchemaVersion:        "2",
		Source:               "processor_snapshot",
		CreatedAt:            1,
		ExecutionSubjectID:   "main",
		Lifecycle:            "running",
		RecordRevision:       revision,
		ObservedTimeUnixNano: 1500,
		UpdateKind:           "progress",
		LogicalSizeBytes:     int64(len(raw)),
	}
}
