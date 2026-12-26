package personal_context

import (
	"testing"
	"time"
)

// candidateStub 构造满足 candidateCopy 校验的最小候选。
func candidateStub(lane, stableID, revision, candidateTime string) map[string]any {
	return map[string]any{
		"resource_lane":  lane,
		"stable_id":      stableID,
		"revision_id":    revision,
		"locator":        "/x/" + stableID,
		"candidate_time": candidateTime,
	}
}

// TestCandidateInTimeRange_三模式 测试 all/recent/fixed 三种时间档。
func TestCandidateInTimeRange_三模式(t *testing.T) {
	runStart := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	candidateTime := "2026-12-20T00:00:00Z"

	if ok, err := CandidateInTimeRange(candidateTime, map[string]any{"mode": "all"}, runStart); err != nil || !ok {
		t.Fatalf("all 模式应通过: err=%v", err)
	}

	// recent 7 天：12-20 在窗口内
	recent := map[string]any{"mode": "recent", "recent_days": 7}
	if ok, err := CandidateInTimeRange(candidateTime, recent, runStart); err != nil || !ok {
		t.Fatalf("recent 7 天内应通过: err=%v", err)
	}
	// recent 1 天：12-20 在窗口外
	old, err := normalizedTime("2026-12-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	recentOld := map[string]any{"mode": "recent", "recent_days": 1}
	if ok, err := CandidateInTimeRange(old, recentOld, runStart); err != nil || ok {
		t.Fatalf("recent 1 天外应拒绝: ok=%v err=%v", ok, err)
	}

	// fixed 半开区间 [start, end)
	fixed := map[string]any{"mode": "fixed", "start_at": "2026-12-19T00:00:00Z", "end_at": "2026-12-21T00:00:00Z"}
	if ok, err := CandidateInTimeRange(candidateTime, fixed, runStart); err != nil || !ok {
		t.Fatalf("fixed 窗口内应通过: err=%v", err)
	}
	if ok, err := CandidateInTimeRange("2026-12-21T00:00:00Z", fixed, runStart); err != nil || ok {
		t.Fatalf("fixed 区间终点（半开）应拒绝: ok=%v err=%v", ok, err)
	}

	// 非法模式 / 非法 recent_days / start >= end
	if err := checkTimeRangeErr(candidateTime, map[string]any{"mode": "bogus"}, runStart); err == nil {
		t.Fatal("非法模式应报错")
	}
	if err := checkTimeRangeErr(candidateTime, map[string]any{"mode": "recent", "recent_days": 0}, runStart); err == nil {
		t.Fatal("recent_days<=0 应报错")
	}
	if err := checkTimeRangeErr(candidateTime,
		map[string]any{"mode": "fixed", "start_at": "2026-12-21T00:00:00Z", "end_at": "2026-12-20T00:00:00Z"},
		runStart); err == nil {
		t.Fatal("start>=end 应报错")
	}
}

// checkTimeRangeErr 便捷断言 CandidateInTimeRange 是否返回错误。
func checkTimeRangeErr(candidateTime string, timeRange map[string]any, runStart time.Time) error {
	_, err := CandidateInTimeRange(candidateTime, timeRange, runStart)
	return err
}

// TestSelectLatestCandidates_排序与过滤 测试最新优先/去重/隔离/changed 优先级。
func TestSelectLatestCandidates_排序与过滤(t *testing.T) {
	oldTime := "2026-12-20T00:00:00Z"
	newTime := "2026-12-25T00:00:00Z"

	// 构造已完成游标：completed 收据含 stable-1 的 revision r1
	cursor, err := RecordCompletedCandidates(map[string]any{}, []map[string]any{
		candidateStub("file", "stable-1", "r1", oldTime),
	})
	if err != nil {
		t.Fatal(err)
	}

	candidates := []map[string]any{
		candidateStub("file", "stable-1", "r1", oldTime),                // 已完成同 revision → 跳过
		candidateStub("file", "stable-1", "r2", newTime),                // changed_revision → 优先级 0
		candidateStub("file", "stable-2", "r9", newTime),                // newly_visible → 优先级 0
		candidateStub("file", "stable-3", "r3", oldTime),                // 历史洞 → 优先级 1
		candidateStub("file", "stable-2", "r9", "2026-12-24T00:00:00Z"), // 与 r9 同键去重取最新
	}
	selected, err := SelectLatestCandidates(candidates, cursor, 10, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(selected) != 3 {
		t.Fatalf("期望 3 个候选，got %d", len(selected))
	}
	// 排序：changed/newest 在前，且 stable-2 只保留 newTime 一次
	first := selected[0]
	if first["stable_id"] != "stable-1" || first["revision_id"] != "r2" {
		t.Fatalf("changed_revision 应最前: %v %v", first["stable_id"], first["revision_id"])
	}
	if selected[1]["stable_id"] != "stable-2" || selected[1]["candidate_time"] != "2026-12-25T00:00:00.000000Z" {
		t.Fatalf("去重应取最新: %v", selected[1])
	}
}

// TestSelectLatestCandidates_隔离不重试 测试 quarantine 过滤与 retry_quarantined 放行。
func TestSelectLatestCandidates_隔离不重试(t *testing.T) {
	oldTime := "2026-12-20T00:00:00Z"
	cand := candidateStub("file", "stable-9", "r1", oldTime)
	cand["item_ref"] = "item-9"
	cand["code"] = 154002
	cand["message"] = "文件读取或解析失败"
	cursor, err := RecordFailedCandidates(map[string]any{}, []map[string]any{cand}, oldTime)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := SelectLatestCandidates([]map[string]any{cand}, cursor, 10, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(selected) != 0 {
		t.Fatalf("隔离候选默认不放行: %d", len(selected))
	}
	selectedRetry, err := SelectLatestCandidates([]map[string]any{cand}, cursor, 10, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(selectedRetry) != 1 {
		t.Fatalf("retry_quarantined 应放行: %d", len(selectedRetry))
	}
}

// TestSelectLatestCandidates_参数校验 测试 limit 与候选类型校验。
func TestSelectLatestCandidates_参数校验(t *testing.T) {
	if _, err := SelectLatestCandidates(nil, nil, 0, false); err == nil {
		t.Fatal("limit<=0 应报错")
	}
}
