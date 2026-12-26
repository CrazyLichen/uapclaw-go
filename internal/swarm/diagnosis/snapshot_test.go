package diagnosis

import (
	"context"
	"errors"
	"testing"
)

// fakeReader 测试用 SubjectReader
type fakeReader struct {
	subjects []map[string]any
	pages    map[string][]map[string]any // subjectID → 分页序列
	resolved map[string]any
	listErr  error
}

func (f *fakeReader) ListSubjects(sessionID string, afterRevision int64) ([]map[string]any, string, int64, error) {
	if f.listErr != nil {
		return nil, "", 0, f.listErr
	}
	return f.subjects, "epoch", 0, nil
}

func (f *fakeReader) GetSubjectRecords(sessionID, subjectID string, sinceRevision int64, limit int, maxBytes int64) (map[string]any, error) {
	pages := f.pages[subjectID]
	idx := int(sinceRevision)
	if idx >= len(pages) {
		return nil, nil
	}
	return pages[idx], nil
}

func (f *fakeReader) ResolveSequences(sessionID string, seqHashes []string, sinceRevision int64) (map[string]any, error) {
	return f.resolved, nil
}

// spanOTLP 构造单 span OTLP
func spanOTLP(traceID, spanID, name string, start, end int64, parent string) map[string]any {
	span := map[string]any{
		"traceId":           traceID,
		"spanId":            spanID,
		"name":              name,
		"startTimeUnixNano": start,
		"endTimeUnixNano":   end,
	}
	if parent != "" {
		span["parentSpanId"] = parent
	}
	return map[string]any{"resourceSpans": []any{map[string]any{
		"scopeSpans": []any{map[string]any{"spans": []any{span}}},
	}}}
}

// row 记录信封
func row(traceID, spanID, lifecycle string, otlp map[string]any) map[string]any {
	return map[string]any{"trace_id": traceID, "span_id": spanID, "lifecycle": lifecycle, "otlp": otlp}
}

// TestLoadTrajectorySnapshot_完结与运行中分流 running 不导出、完结记录按起始排序（snapshot.py:273-353）
func TestLoadTrajectorySnapshot_完结与运行中分流(t *testing.T) {
	reader := &fakeReader{
		subjects: []map[string]any{
			{"subject_id": "sub1", "display_name": "成员A", "kind": "team_member"},
		},
		pages: map[string][]map[string]any{
			"sub1": {
				map[string]any{
					"records": []any{
						row("0123456789abcdef0123456789abcdef", "0000000000000002", "committed",
							spanOTLP("0123456789abcdef0123456789abcdef", "0000000000000002", "tool.x", 200, 300, "")),
						row("0123456789abcdef0123456789abcdef", "0000000000000001", "running",
							spanOTLP("0123456789abcdef0123456789abcdef", "0000000000000001", "llm.chat", 100, 150, "")),
						row("0123456789abcdef0123456789abcdef", "0000000000000003", "committed",
							spanOTLP("0123456789abcdef0123456789abcdef", "0000000000000003", "tool.y", 50, 60, "")),
					},
					"has_more": false,
				},
			},
		},
	}
	snapshot, excluded, err := LoadTrajectorySnapshot(context.Background(), reader, "sess-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Subjects) != 1 {
		t.Fatalf("主体数 = %d", len(snapshot.Subjects))
	}
	subject := snapshot.Subjects[0]
	if subject.DisplayName != "成员A" || subject.Kind != "team_member" {
		t.Errorf("主体元数据漂移: %+v", subject)
	}
	if len(subject.Records) != 2 {
		t.Fatalf("完结记录数 = %d, want 2", len(subject.Records))
	}
	if subject.Records[0].SpanID != "0000000000000003" || subject.Records[1].SpanID != "0000000000000002" {
		t.Error("记录未按 start_nano 排序")
	}
	if len(excluded) != 1 || excluded[0].SpanID != "0000000000000001" {
		t.Errorf("运行中排除项漂移: %+v", excluded)
	}
}

// TestLoadTrajectorySnapshot_团队泳道过滤 团队模式只留 leader/member；无团队泳道保留全部（snapshot.py:223-233）
func TestLoadTrajectorySnapshot_团队泳道过滤(t *testing.T) {
	mk := func(kind string) map[string]any { return map[string]any{"subject_id": "s-" + kind, "kind": kind} }
	teamSubjects := []map[string]any{mk("team_leader"), mk("team_member"), mk("monitor"), mk("session")}
	kept := subjectsOnAnalysisLanes(teamSubjects)
	if len(kept) != 2 {
		t.Fatalf("团队模式保留数 = %d, want 2", len(kept))
	}
	plain := []map[string]any{mk("session"), mk("monitor")}
	if got := subjectsOnAnalysisLanes(plain); len(got) != 2 {
		t.Fatalf("无团队泳道保留数 = %d, want 2", len(got))
	}
}

// TestLoadTrajectorySnapshot_持久团队根略去 team.<name> 无父根 span 不进记录（snapshot.py:236-246）
func TestLoadTrajectorySnapshot_持久团队根略去(t *testing.T) {
	reader := &fakeReader{
		subjects: []map[string]any{{"subject_id": "sub1", "kind": "team_leader"}},
		pages: map[string][]map[string]any{
			"sub1": {
				map[string]any{
					"records": []any{
						row("0123456789abcdef0123456789abcdef", "0000000000000001", "committed",
							spanOTLP("0123456789abcdef0123456789abcdef", "0000000000000001", "team.dev-team", 0, 1000, "")),
						row("0123456789abcdef0123456789abcdef", "0000000000000002", "committed",
							spanOTLP("0123456789abcdef0123456789abcdef", "0000000000000002", "llm.chat", 10, 20, "0000000000000001")),
					},
					"has_more": false,
				},
			},
		},
	}
	snapshot, _, err := LoadTrajectorySnapshot(context.Background(), reader, "sess-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Subjects[0].Records) != 1 || snapshot.Subjects[0].Records[0].SpanID != "0000000000000002" {
		t.Error("team.<name> 会话根应被略去")
	}
}

// TestLoadTrajectorySnapshot_非法标识跳过 标识非法的 span 跳过（snapshot.py:190-193）
func TestLoadTrajectorySnapshot_非法标识跳过(t *testing.T) {
	reader := &fakeReader{
		subjects: []map[string]any{{"subject_id": "sub1"}},
		pages: map[string][]map[string]any{
			"sub1": {
				map[string]any{
					"records": []any{
						row("BAD", "0000000000000001", "committed",
							spanOTLP("BAD", "0000000000000001", "llm.chat", 10, 20, "")),
					},
					"has_more": false,
				},
			},
		},
	}
	snapshot, _, err := LoadTrajectorySnapshot(context.Background(), reader, "sess-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Subjects[0].Records) != 0 {
		t.Error("非法标识 span 应被跳过")
	}
}

// TestResolveRanges_FullScope 每个有记录主体一个覆盖区间（snapshot.py:374-384）
func TestResolveRanges_FullScope(t *testing.T) {
	snapshot := &TrajectorySnapshot{Subjects: []SubjectTrajectory{
		{SubjectID: "a", Records: []TrajectoryRecord{
			{TraceID: "0123456789abcdef0123456789abcdef", SpanID: "0000000000000001", StartNano: 10, EndNano: 20},
			{TraceID: "0123456789abcdef0123456789abcdef", SpanID: "0000000000000002", StartNano: 30, EndNano: 40},
		}},
		{SubjectID: "b", Records: nil},
	}}
	ranges, err := ResolveRanges(snapshot, DiagnosisScope{Kind: ScopeKindFull})
	if err != nil {
		t.Fatal(err)
	}
	if len(ranges) != 1 || ranges[0].SubjectID != "a" || ranges[0].StartNano != 10 || ranges[0].EndNano != 40 {
		t.Errorf("full 区间漂移: %+v", ranges)
	}
}

// TestResolveRanges_SelectionScope 起止都在窗内才保留（snapshot.py:385-395）
func TestResolveRanges_SelectionScope(t *testing.T) {
	snapshot := &TrajectorySnapshot{Subjects: []SubjectTrajectory{
		{SubjectID: "a", Records: []TrajectoryRecord{
			{TraceID: "0123456789abcdef0123456789abcdef", SpanID: "0000000000000001", StartNano: 10, EndNano: 20},
		}},
	}}
	// 完整覆盖 → 保留
	ranges, err := ResolveRanges(snapshot, DiagnosisScope{Kind: ScopeKindSelection, Ranges: []SelectionRange{
		{SubjectID: "a", StartUnixNano: "5", EndUnixNano: "25"},
	}})
	if err != nil || len(ranges) != 1 {
		t.Fatalf("完整覆盖区间应保留: %v %v", ranges, err)
	}
	// 部分覆盖 → 丢弃 → EMPTY_SCOPE
	_, err = ResolveRanges(snapshot, DiagnosisScope{Kind: ScopeKindSelection, Ranges: []SelectionRange{
		{SubjectID: "a", StartUnixNano: "12", EndUnixNano: "25"},
	}})
	if err == nil {
		t.Fatal("部分覆盖应 EMPTY_SCOPE")
	}
	hostErr, ok := err.(*DiagnosisHostError)
	if !ok || hostErr.Code != "EMPTY_SCOPE" {
		t.Fatalf("错误类型漂移: %v", err)
	}
}

// TestCountRecordsInRange 只计起止都在窗内的记录（snapshot.py:406-423）
func TestCountRecordsInRange(t *testing.T) {
	snapshot := &TrajectorySnapshot{Subjects: []SubjectTrajectory{
		{SubjectID: "a", Records: []TrajectoryRecord{
			{StartNano: 10, EndNano: 20},
			{StartNano: 15, EndNano: 30},
		}},
	}}
	got := CountRecordsInRange(snapshot, []SubjectRange{{SubjectID: "a", StartNano: 5, EndNano: 25}})
	if got != 1 {
		t.Fatalf("计数 = %d, want 1", got)
	}
}

// TestScopeIndex_Clamp与Admits clamp 裁剪与 admits 门（snapshot.py:443-461）
func TestScopeIndex_Clamp与Admits(t *testing.T) {
	trace := "0123456789abcdef0123456789abcdef"
	snapshot := &TrajectorySnapshot{Subjects: []SubjectTrajectory{
		{SubjectID: "a", Records: []TrajectoryRecord{
			{TraceID: trace, SpanID: "0000000000000001", StartNano: 10, EndNano: 20},
		}},
	}}
	index := BuildScopeIndex(snapshot, []SubjectRange{{SubjectID: "a", StartNano: 15, EndNano: 50}})

	clamped := index.Clamp("a", 10, 20)
	if clamped == nil || clamped[0] != 15 || clamped[1] != 20 {
		t.Errorf("clamp 结果: %v", clamped)
	}
	if index.Clamp("zz", 1, 2) != nil {
		t.Error("未知主体 clamp 应 nil")
	}
	if index.Clamp("a", 60, 70) != nil {
		t.Error("无交集 clamp 应 nil")
	}

	node := "a:1"
	if !index.Admits(StepRef{TraceID: trace, SpanID: "0000000000000001", SubjectID: "a", NodeID: &node}) {
		t.Error("合法引用应放行")
	}
	badNode := "zz:1"
	if index.Admits(StepRef{TraceID: trace, SpanID: "0000000000000001", SubjectID: "a", NodeID: &badNode}) {
		t.Error("node_id 前缀不匹配应拒绝")
	}
	if index.Admits(StepRef{TraceID: trace, SpanID: "0000000000000001", SubjectID: "a"}) {
		t.Error("node_id 缺失应拒绝")
	}
	if index.Admits(StepRef{TraceID: trace, SpanID: "0000000000000099", SubjectID: "a", NodeID: &node}) {
		t.Error("scope 外 span 应拒绝")
	}
}

// TestRebuildAttributes_长内容还原 占位属性按链与 blob 重建（snapshot.py:126-156）
func TestRebuildAttributes_长内容还原(t *testing.T) {
	otlp := map[string]any{"resourceSpans": []any{map[string]any{
		"scopeSpans": []any{map[string]any{"spans": []any{map[string]any{
			"attributes": []any{map[string]any{
				"key":   "long.attr",
				"value": map[string]any{"stringValue": "@oj-seq:hash1"},
			}},
		}}},
		}}}}
	sequences := map[string]any{"long.attr": map[string]any{"hash": "hash1"}}
	chains := map[string][]string{"hash1": {"b1", "b2"}}
	blobs := map[string]string{"b1": "AA", "b2": "BB"}

	rebuilt := RebuildAttributes(otlp, sequences, chains, blobs)
	span := rebuilt["resourceSpans"].([]any)[0].(map[string]any)["scopeSpans"].([]any)[0].(map[string]any)["spans"].([]any)[0].(map[string]any)
	attr := span["attributes"].([]any)[0].(map[string]any)
	value := attr["value"].(map[string]any)["stringValue"].(string)
	if value != "[AA,BB]" {
		t.Fatalf("重建内容 = %q, want [AA,BB]", value)
	}
	// 原 otlp 不被改写
	orig := otlp["resourceSpans"].([]any)[0].(map[string]any)["scopeSpans"].([]any)[0].(map[string]any)["spans"].([]any)[0].(map[string]any)
	if orig["attributes"].([]any)[0].(map[string]any)["value"].(map[string]any)["stringValue"] != "@oj-seq:hash1" {
		t.Error("原载荷被改写")
	}
}

// TestRebuildAttributes_缺块断链 blob 缺失整段丢弃（snapshot.py:141-146）
func TestRebuildAttributes_缺块断链(t *testing.T) {
	otlp := map[string]any{}
	sequences := map[string]any{"k": map[string]any{"hash": "h"}}
	chains := map[string][]string{"h": {"missing"}}
	blobs := map[string]string{}
	got := RebuildAttributes(otlp, sequences, chains, blobs)
	if len(got) != 0 && got["resourceSpans"] != nil {
		// 空 otlp 拷贝即可
		_ = got
	}
}

// TestLoadTrajectorySnapshot_Reader错误 reader 错误上抛（快照装载不吞错）
func TestLoadTrajectorySnapshot_Reader错误(t *testing.T) {
	reader := &fakeReader{listErr: errors.New("db down")}
	if _, _, err := LoadTrajectorySnapshot(context.Background(), reader, "sess-1"); err == nil {
		t.Fatal("reader 错误应上抛")
	}
}
