package personal_context

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// sampleCandidate 测试候选。
func sampleCandidate(lane string, stableID string, revision string, timeText string) map[string]any {
	return map[string]any{
		"resource_lane":  lane,
		"stable_id":      stableID,
		"revision_id":    revision,
		"candidate_time": timeText,
		"locator":        "https://e.com/" + stableID,
	}
}

// TestNormalizedTime_校验 测试 RFC3339 归一。
func TestNormalizedTime_校验(t *testing.T) {
	normalized, err := normalizedTime("2026-11-28T12:00:00Z")
	require.NoError(t, err)
	require.Equal(t, "2026-11-28T12:00:00.000000Z", normalized)
	_, err = normalizedTime("not-a-time")
	require.Error(t, err)
	_, err = normalizedTime("2026-11-28T12:00:00")
	require.Error(t, err, "缺时区应拒绝")
}

// TestFailureToken_形态 测试失败令牌 32 字符与资源前缀。
func TestFailureToken_形态(t *testing.T) {
	candidate := sampleCandidate("docs", "a", "r1", "2026-11-28T00:00:00Z")
	token := failureToken(candidate)
	require.Regexp(t, `^[A-Za-z0-9_-]{32}$`, token)
	prefix := failureResourcePrefix(candidate)
	require.Regexp(t, `^[A-Za-z0-9_-]+$`, prefix)
	require.True(t, len(prefix) < len(token))
}

// TestRecordCompletedCandidates_收据 测试成功收据登记与失败清理。
func TestRecordCompletedCandidates_收据(t *testing.T) {
	// 先登记失败
	cursor, err := RecordFailedCandidates(nil, []map[string]any{{
		"resource_lane": "docs", "stable_id": "a", "revision_id": "r1",
		"candidate_time": "2026-11-28T00:00:00Z", "locator": "https://e.com/a",
		"item_ref": "item-1", "code": 7, "message": "boom",
	}}, "2026-11-28T01:00:00Z")
	require.NoError(t, err)
	quarantined, examples := QuarantinedCandidateDiagnostics(cursor)
	require.Equal(t, 1, quarantined)
	require.Len(t, examples, 1)
	// 成功后同一资源失败清零
	updated, err := RecordCompletedCandidates(cursor, []map[string]any{
		sampleCandidate("docs", "a", "r1", "2026-11-28T02:00:00Z"),
	})
	require.NoError(t, err)
	quarantined, examples = QuarantinedCandidateDiagnostics(updated)
	require.Equal(t, 0, quarantined)
	require.Empty(t, examples)
	selection := updated[selectionKey].(map[string]any)
	receipts := selection["completed"].([]map[string]string)
	require.Len(t, receipts, 1)
	require.Equal(t, "r1", receipts[0]["revision_id"])
}

// TestRecordFailedCandidates_校验 测试失败登记字段校验与示例排序上限。
func TestRecordFailedCandidates_校验(t *testing.T) {
	_, err := RecordFailedCandidates(nil, []map[string]any{{
		"resource_lane": "docs", "stable_id": "a", "revision_id": "r1",
		"candidate_time": "2026-11-28T00:00:00Z", "locator": "x",
		"item_ref": "", "code": 7, "message": "boom",
	}}, "2026-11-28T01:00:00Z")
	require.Error(t, err, "空 item_ref 应拒绝")
	_, err = RecordFailedCandidates(nil, []map[string]any{{
		"resource_lane": "docs", "stable_id": "a", "revision_id": "r1",
		"candidate_time": "2026-11-28T00:00:00Z", "locator": "x",
		"item_ref": "i", "code": "7", "message": "boom",
	}}, "2026-11-28T01:00:00Z")
	require.Error(t, err, "非整数 code 应拒绝")
}

// TestCompactCursor_截断 测试最旧时间组丢弃与截断推进。
func TestCompactCursor_截断(t *testing.T) {
	var cursor map[string]any
	var err error
	for i := 0; i < 6; i++ {
		cursor, err = RecordCompletedCandidates(cursor, []map[string]any{
			sampleCandidate("docs", "a", string(rune('a'+i)),
				"2026-11-2"+string(rune('8'-i%2))+"T0"+string(rune('1'+i))+":00:00Z"),
		})
		require.NoError(t, err)
	}
	compacted, err := CompactCursor(cursor, 512*1024, 384*1024)
	require.NoError(t, err)
	// 原始体量小于 target：原样返回
	selection := compacted[selectionKey].(map[string]any)
	require.NotNil(t, selection)
	// 目标字节压到极小 → 截断推进 earliest_considered（仅当压不进 hard limit 才报错）
	compactedSmall, err := CompactCursor(cursor, 512*1024, 10)
	require.NoError(t, err)
	selectionSmall := compactedSmall[selectionKey].(map[string]any)
	require.NotNil(t, selectionSmall["earliest_considered"], "应推进永久截断")
}

// TestSelectionCopy_缺省与校验 测试空游标缺省与未知字段拒绝。
func TestSelectionCopy_缺省与校验(t *testing.T) {
	selection, err := selectionCopy(nil)
	require.NoError(t, err)
	require.Empty(t, selection["completed"])
	_, err = selectionCopy(map[string]any{selectionKey: map[string]any{
		"completed": []any{}, "unknown": 1,
	}})
	require.Error(t, err)
}
