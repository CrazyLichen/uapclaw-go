package adapter

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sessionpkg "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// ──────────────────────────── 非导出函数 ────────────────────────────

// readSubagentRecords 刷盘后读取父会话下指定子代理历史记录。
func readSubagentRecords(t *testing.T, parentID, subID string) []map[string]any {
	t.Helper()
	require.True(t, sessionpkg.FlushHistoryQueue(5.0))
	require.True(t, sessionpkg.FlushMetadataQueue(5.0))
	records, err := sessionpkg.ReadHistoryRecordsFor(parentID, subID)
	require.NoError(t, err)
	return records
}

// ──────────────────────────── 测试 ────────────────────────────

// TestProjectSubagentUpdatedForWeb_legacy_status规则 验证状态映射与 description/message 规则。
func TestProjectSubagentUpdatedForWeb_legacy_status规则(t *testing.T) {
	subagentProgressBatches.clearAll()
	t.Cleanup(subagentProgressBatches.clearAll)

	cases := []struct {
		name         string
		status       string
		closedReason string
		turnOutcome  string
		errorMsg     string
		wantLegacy   string
		wantMessage  string
		displayName  string
		taskDesc     string
		wantDesc     string
	}{
		{
			name: "closed失败带错误消息", status: "closed", closedReason: "failed",
			errorMsg: "子代理崩溃", wantLegacy: "error", wantMessage: "子代理崩溃",
			displayName: " 探索者 ", taskDesc: "任务描述", wantDesc: "探索者",
		},
		{
			name: "closed正常完成", status: "closed", closedReason: "completed",
			wantLegacy: "completed", wantMessage: "",
			displayName: "", taskDesc: " 任务描述 ", wantDesc: "任务描述",
		},
		{
			name: "idle失败", status: "idle", turnOutcome: "failed",
			errorMsg: "轮次失败", wantLegacy: "error", wantMessage: "轮次失败",
			displayName: "   ", taskDesc: "", wantDesc: "sub_case",
		},
		{
			name: "idle其他完成", status: "idle", turnOutcome: "completed",
			wantLegacy: "completed", wantMessage: "",
			displayName: "名字", taskDesc: "任务", wantDesc: "名字",
		},
		{
			name: "runnning为starting", status: "running",
			wantLegacy: "starting", wantMessage: "",
			displayName: "", taskDesc: "", wantDesc: "sub_case",
		},
		{
			name: "status缺失默认running", status: "",
			wantLegacy: "starting", wantMessage: "",
			displayName: "", taskDesc: "", wantDesc: "sub_case",
		},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parentID := "proj-parent-" + tc.name
			subID := "sub_case"
			projection := map[string]any{
				"parent_session_id": parentID,
				"subagent_id":       subID,
				"display_name":      tc.displayName,
				"task_description":  tc.taskDesc,
				"subagent_type":     "explorer",
				"revision":          i + 1,
			}
			if tc.status != "" {
				projection["status"] = tc.status
			}
			if tc.closedReason != "" {
				projection["closed_reason"] = tc.closedReason
			}
			if tc.turnOutcome != "" {
				projection["turn_outcome"] = tc.turnOutcome
			}
			if tc.errorMsg != "" {
				projection["error"] = map[string]any{"message": tc.errorMsg}
			}
			payload := projectSubagentUpdatedForWeb(projection)
			assert.Equal(t, "chat.subtask_update", payload["event_type"])
			assert.Equal(t, subID, payload["task_id"])
			assert.Equal(t, tc.wantDesc, payload["description"])
			assert.Equal(t, tc.wantDesc, payload["content"])
			assert.Equal(t, tc.wantLegacy, payload["legacy_status"])
			assert.Equal(t, 0, payload["index"])
			assert.Equal(t, 1, payload["total"])
			assert.Equal(t, false, payload["is_parallel"])
			assert.Equal(t, "explorer", payload["subagent_type"])
			assert.Equal(t, i+1, payload["revision"])
			if tc.wantMessage != "" {
				assert.Equal(t, tc.wantMessage, payload["message"])
			} else {
				_, hasMessage := payload["message"]
				assert.False(t, hasMessage)
			}
			_, hasUsage := payload["session_usage"]
			assert.False(t, hasUsage)
		})
	}
}

// TestProjectSubagentUpdatedForWeb_无parent会话省略字段 验证空 parent_session_id 不写该字段且并行字段默认。
func TestProjectSubagentUpdatedForWeb_无parent会话省略字段(t *testing.T) {
	subagentProgressBatches.clearAll()
	t.Cleanup(subagentProgressBatches.clearAll)
	payload := projectSubagentUpdatedForWeb(map[string]any{
		"subagent_id":  "solo",
		"display_name": "单独",
		"status":       "running",
	})
	assert.Equal(t, 0, payload["index"])
	assert.Equal(t, 1, payload["total"])
	assert.Equal(t, false, payload["is_parallel"])
	_, hasParent := payload["parent_session_id"]
	assert.False(t, hasParent)
}

// TestProjectSubagentUpdatedForWeb_session_usage 验证父会话用量 revision>0 时附带 session_usage。
func TestProjectSubagentUpdatedForWeb_session_usage(t *testing.T) {
	isolateGoalHistoryDataDir(t)
	subagentProgressBatches.clearAll()
	t.Cleanup(subagentProgressBatches.clearAll)
	parentID := "proj-parent-usage"
	one, two := 11, 7
	ledger := sessionpkg.NewSessionTokenUsageLedger(
		filepath.Join(sessionpkg.GetSessionsDir(), parentID), parentID, "DELETE")
	require.NoError(t, ledger.Record("req-usage-1", "main", &one, &two))

	payload := projectSubagentUpdatedForWeb(map[string]any{
		"parent_session_id": parentID,
		"subagent_id":       "sub_usage",
		"status":            "idle",
	})
	usage, ok := payload["session_usage"].(map[string]any)
	require.True(t, ok, "应附带 session_usage")
	assert.Greater(t, usage["revision"], 0)
}

// TestProjectSubagentUpdatedForWeb_并行批次顺序 验证 A/B 顺序、终态摘除与清空后重置。
func TestProjectSubagentUpdatedForWeb_并行批次顺序(t *testing.T) {
	subagentProgressBatches.clearAll()
	t.Cleanup(subagentProgressBatches.clearAll)
	parentID := "proj-parent-batch"
	project := func(subID, status string) map[string]any {
		return projectSubagentUpdatedForWeb(map[string]any{
			"parent_session_id": parentID,
			"subagent_id":       subID,
			"display_name":      subID,
			"status":            status,
		})
	}

	a := project("A", "running")
	assert.Equal(t, 0, a["index"])
	assert.Equal(t, 1, a["total"])
	assert.Equal(t, false, a["is_parallel"])

	b := project("B", "running")
	assert.Equal(t, 1, b["index"])
	assert.Equal(t, 2, b["total"])
	assert.Equal(t, true, b["is_parallel"])

	// A 完成：仍按原位置输出（index=0,total=2,is_parallel=true），随后摘除
	aDone := project("A", "idle")
	assert.Equal(t, "completed", aDone["legacy_status"])
	assert.Equal(t, 0, aDone["index"])
	assert.Equal(t, 2, aDone["total"])
	assert.Equal(t, true, aDone["is_parallel"])

	// 只剩 B：完成时 index=0,total=1,is_parallel=false
	bDone := project("B", "closed")
	assert.Equal(t, "completed", bDone["legacy_status"])
	assert.Equal(t, 0, bDone["index"])
	assert.Equal(t, 1, bDone["total"])
	assert.Equal(t, false, bDone["is_parallel"])

	// 全部完成后新出现的子代理重置为单人批次
	c := project("C", "running")
	assert.Equal(t, 0, c["index"])
	assert.Equal(t, 1, c["total"])
	assert.Equal(t, false, c["is_parallel"])

	// 未登记过的终态子代理返回默认值
	x := project("X", "closed")
	assert.Equal(t, 0, x["index"])
	assert.Equal(t, 1, x["total"])
	assert.Equal(t, false, x["is_parallel"])
}

// TestPersistSubagentRosterHistory_参数与落盘 验证 roster 记录 request_id/timestamp/extra/mode。
func TestPersistSubagentRosterHistory_参数与落盘(t *testing.T) {
	isolateGoalHistoryDataDir(t)
	subagentProgressBatches.clearAll()
	t.Cleanup(subagentProgressBatches.clearAll)

	parentID := "subev-parent-roster"
	subID := "explorer_1"
	projection := map[string]any{
		"parent_session_id": parentID,
		"subagent_id":       subID,
		"display_name":      " 探索者 ",
		"task_description":  "探索任务",
		"status":            "idle",
		"turn_outcome":      "completed",
		"revision":          3,
		"updated_at_ms":     1700000000000,
		"created_at_ms":     1699999999000,
	}
	webPayload := projectSubagentUpdatedForWeb(projection)
	persistSubagentRosterHistory(projection, webPayload)

	records := readSubagentRecords(t, parentID, subID)
	require.Len(t, records, 1)
	rec := records[0]
	assert.Equal(t, "subagent-roster-explorer_1:3:assistant", rec["id"])
	assert.Equal(t, "subagent-roster-explorer_1:3", rec["request_id"])
	assert.Equal(t, subID, rec["subagent_id"])
	assert.Equal(t, "subagent", rec["channel_id"])
	assert.Equal(t, "assistant", rec["role"])
	assert.Equal(t, "chat.subtask_update", rec["event_type"])
	assert.Equal(t, "探索者", rec["content"])
	assert.Equal(t, "subagent", rec["mode"])
	assert.Equal(t, float64(1700000000), rec["timestamp"])
	assert.Equal(t, subID, rec["task_id"])
	assert.Equal(t, "探索者", rec["description"])
	assert.Equal(t, "completed", rec["legacy_status"])
	assert.Equal(t, float64(0), rec["index"])
	assert.Equal(t, float64(1), rec["total"])
	assert.Equal(t, false, rec["is_parallel"])
	assert.Equal(t, parentID, rec["parent_session_id"])

	// 无 revision → request_id 无后缀；updated_at_ms 缺失回退 created_at_ms
	parentNoRev := "subev-parent-roster-norev"
	subNoRev := "scout"
	proj2 := map[string]any{
		"parent_session_id": parentNoRev,
		"subagent_id":       subNoRev,
		"status":            "closed",
		"created_at_ms":     1700000012000,
	}
	web2 := projectSubagentUpdatedForWeb(proj2)
	persistSubagentRosterHistory(proj2, web2)
	records2 := readSubagentRecords(t, parentNoRev, subNoRev)
	require.Len(t, records2, 1)
	assert.Equal(t, "subagent-roster-scout", records2[0]["request_id"])
	assert.Equal(t, float64(1700000012), records2[0]["timestamp"])
	assert.Equal(t, subNoRev, records2[0]["content"])

	// 缺少 parent_session_id/subagent_id → 跳过不 panic
	missingParent := "subev-parent-roster-missing"
	persistSubagentRosterHistory(map[string]any{"parent_session_id": missingParent}, map[string]any{"description": "x"})
	persistSubagentRosterHistory(map[string]any{"subagent_id": "x"}, map[string]any{"description": "x"})
	require.True(t, sessionpkg.FlushHistoryQueue(5.0))
	assert.False(t, sessionpkg.HistoryExists(missingParent, "x"))
}

// TestPersistSubagentTranscriptMessage_参数与落盘 验证消息记录的 request_id/extra/event_type 规则。
func TestPersistSubagentTranscriptMessage_参数与落盘(t *testing.T) {
	isolateGoalHistoryDataDir(t)
	parentID := "subev-parent-msg"
	subID := "worker_1"
	projection := map[string]any{
		"parent_session_id": parentID,
		"subagent_id":       subID,
		"seq":               7,
		"role":              "assistant",
		"event_type":        "chat.final",
		"content":           "子代理回复",
		"at_ms":             1700000000123,
		"reasoning_content": "  思考  ",
		"phase_id":          2,
		"extra":             map[string]any{"foo": "bar", "parent_session_id": "override"},
	}
	persistSubagentTranscriptMessage(projection)

	records := readSubagentRecords(t, parentID, subID)
	require.Len(t, records, 1)
	rec := records[0]
	assert.Equal(t, "worker_1:7:assistant", rec["id"])
	assert.Equal(t, "worker_1:7", rec["request_id"])
	assert.Equal(t, subID, rec["subagent_id"])
	assert.Equal(t, "subagent", rec["channel_id"])
	assert.Equal(t, "assistant", rec["role"])
	assert.Equal(t, "chat.final", rec["event_type"])
	assert.Equal(t, "子代理回复", rec["content"])
	assert.Equal(t, "subagent", rec["mode"])
	assert.Equal(t, "思考", rec["reasoning_content"])
	assert.Equal(t, float64(2), rec["phase_id"])
	assert.Equal(t, "bar", rec["foo"])
	assert.Equal(t, parentID, rec["parent_session_id"])
	assert.Equal(t, float64(1700000000.123), rec["timestamp"])

	// 非 assistant 不写 event_type；无 seq → request_id=subagent_id
	parentUser := "subev-parent-msg-user"
	projUser := map[string]any{
		"parent_session_id": parentUser,
		"subagent_id":       "worker_2",
		"role":              "user",
		"event_type":        "chat.final",
		"content":           "用户输入",
	}
	persistSubagentTranscriptMessage(projUser)
	recordsUser := readSubagentRecords(t, parentUser, "worker_2")
	require.Len(t, recordsUser, 1)
	assert.Equal(t, "worker_2:user", recordsUser[0]["id"])
	_, hasEventType := recordsUser[0]["event_type"]
	assert.False(t, hasEventType)

	// 缺 id 跳过不 panic
	missingParent := "subev-parent-msg-missing"
	persistSubagentTranscriptMessage(map[string]any{"parent_session_id": missingParent, "content": "x"})
	persistSubagentTranscriptMessage(map[string]any{"subagent_id": "x", "content": "x"})
	require.True(t, sessionpkg.FlushHistoryQueue(5.0))
	assert.False(t, sessionpkg.HistoryExists(missingParent, "x"))
}

// TestPersistSubagentActivity_参数与落盘 验证活动记录 request_id 后缀与 extra.subagent_activity。
func TestPersistSubagentActivity_参数与落盘(t *testing.T) {
	isolateGoalHistoryDataDir(t)
	parentID := "subev-parent-act"
	subID := "worker_act"
	projection := map[string]any{
		"parent_session_id": parentID,
		"subagent_id":       subID,
		"task_id":           "task-9",
		"seq":               5,
		"at_ms":             1700000000500,
		"summary":           "运行中",
		"status":            "running",
		"marker":            "keep",
	}
	persistSubagentActivity(projection)

	records := readSubagentRecords(t, parentID, subID)
	require.Len(t, records, 1)
	rec := records[0]
	assert.Equal(t, "worker_act:activity:task-9:5:assistant", rec["id"])
	assert.Equal(t, "worker_act:activity:task-9:5", rec["request_id"])
	assert.Equal(t, subID, rec["subagent_id"])
	assert.Equal(t, "subagent", rec["channel_id"])
	assert.Equal(t, "chat.subagent_activity", rec["event_type"])
	assert.Equal(t, "运行中", rec["content"])
	assert.Equal(t, "subagent", rec["mode"])
	assert.Equal(t, float64(1700000000.5), rec["timestamp"])
	activity, ok := rec["subagent_activity"].(map[string]any)
	require.True(t, ok, "extra 应含 subagent_activity")
	assert.Equal(t, subID, activity["subagent_id"])
	assert.Equal(t, parentID, activity["parent_session_id"])
	assert.Equal(t, "task-9", activity["task_id"])
	assert.Equal(t, "running", activity["status"])
	assert.Equal(t, "keep", activity["marker"])

	// task_id 缺失默认 turn；seq 缺失用 at_ms 字符串；at_ms 缺失用 "0"
	parentFallback := "subev-parent-act-fallback"
	persistSubagentActivity(map[string]any{
		"parent_session_id": parentFallback,
		"subagent_id":       "worker_fb",
		"at_ms":             1700000000700,
		"summary":           "",
	})
	recordsFb := readSubagentRecords(t, parentFallback, "worker_fb")
	require.Len(t, recordsFb, 1)
	assert.Equal(t, "worker_fb:activity:turn:1700000000700", recordsFb[0]["request_id"])
	assert.Equal(t, float64(1700000000.7), recordsFb[0]["timestamp"])

	parentNoAt := "subev-parent-act-noat"
	persistSubagentActivity(map[string]any{
		"parent_session_id": parentNoAt,
		"subagent_id":       "worker_noat",
	})
	recordsNoAt := readSubagentRecords(t, parentNoAt, "worker_noat")
	require.Len(t, recordsNoAt, 1)
	assert.Equal(t, "worker_noat:activity:turn:0", recordsNoAt[0]["request_id"])
	assert.Greater(t, recordsNoAt[0]["timestamp"].(float64), float64(0))

	// 缺 id 跳过不 panic
	missingParent := "subev-parent-act-missing"
	persistSubagentActivity(map[string]any{"parent_session_id": missingParent})
	require.True(t, sessionpkg.FlushHistoryQueue(5.0))
	assert.False(t, sessionpkg.HistoryExists(missingParent, "x"))
}

// TestHandleSubagentStreamEvent_三类事件 验证投影发射、消息不发射、活动发射与落史。
func TestHandleSubagentStreamEvent_三类事件(t *testing.T) {
	isolateGoalHistoryDataDir(t)
	subagentProgressBatches.clearAll()
	t.Cleanup(subagentProgressBatches.clearAll)

	d := &DeepAdapter{}
	parentID := "subev-parent-handle"

	// subagent_updated → 发射 chat.subtask_update + 落 roster 历史
	var frames []map[string]any
	collect := func(payload map[string]any) { frames = append(frames, payload) }
	d.handleSubagentStreamEvent(t.Context(), map[string]any{
		"subagent_updated": map[string]any{
			"parent_session_id": parentID,
			"subagent_id":       "handle_sub",
			"display_name":      "处理器子代理",
			"status":            "running",
			"revision":          1,
			"updated_at_ms":     1700000001000,
		},
	}, "subagent_updated", parentID, nil, collect)
	require.Len(t, frames, 1)
	assert.Equal(t, "chat.subtask_update", frames[0]["event_type"])
	assert.Equal(t, "handle_sub", frames[0]["task_id"])
	assert.Equal(t, "处理器子代理", frames[0]["description"])
	assert.Equal(t, "starting", frames[0]["legacy_status"])
	records := readSubagentRecords(t, parentID, "handle_sub")
	require.Len(t, records, 1)
	assert.Equal(t, "subagent-roster-handle_sub:1", records[0]["request_id"])

	// subagent_message → 不发射（emit 返回 nil 语义），仅落历史
	frames = nil
	d.handleSubagentStreamEvent(t.Context(), map[string]any{
		"subagent_message": map[string]any{
			"parent_session_id": parentID,
			"subagent_id":       "handle_sub",
			"seq":               2,
			"role":              "assistant",
			"event_type":        "chat.final",
			"content":           "子代理应答",
			"at_ms":             1700000002000,
		},
	}, "subagent_message", parentID, nil, collect)
	assert.Empty(t, frames, "subagent_message 不应发射前端帧")
	records = readSubagentRecords(t, parentID, "handle_sub")
	require.Len(t, records, 2)
	assert.Equal(t, "handle_sub:2", records[1]["request_id"])

	// subagent_activity → 发射 chat.subagent_activity；parent 缺失时取 sessionID 落史
	frames = nil
	d.handleSubagentStreamEvent(t.Context(), map[string]any{
		"subagent_activity": map[string]any{
			"subagent_id": "handle_act",
			"task_id":     "t1",
			"seq":         9,
			"at_ms":       1700000003000,
			"summary":     "活动摘要",
			"status":      "running",
		},
	}, "subagent_activity", parentID, nil, collect)
	require.Len(t, frames, 1)
	assert.Equal(t, "chat.subagent_activity", frames[0]["event_type"])
	assert.Equal(t, "活动摘要", frames[0]["summary"])
	assert.Equal(t, "running", frames[0]["status"])
	records = readSubagentRecords(t, parentID, "handle_act")
	require.Len(t, records, 1)
	assert.Equal(t, "handle_act:activity:t1:9", records[0]["request_id"])
	activity, ok := records[0]["subagent_activity"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, parentID, activity["parent_session_id"])

	// 非法/缺失 projection → 不发射不 panic
	frames = nil
	for _, tc := range []struct {
		chunkType string
		payload   map[string]any
	}{
		{"subagent_updated", nil},
		{"subagent_updated", map[string]any{"subagent_updated": "bad"}},
		{"subagent_message", map[string]any{"subagent_message": 123}},
		{"subagent_activity", map[string]any{}},
	} {
		d.handleSubagentStreamEvent(t.Context(), tc.payload, tc.chunkType, parentID, nil, collect)
	}
	assert.Empty(t, frames)
}
