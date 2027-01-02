package utils

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
)

// ──────────────────────────── 辅助函数 ────────────────────────────

// findTurnByIndex 在 turn 列表中查找指定 turnIndex 的条目。
func findTurnByIndex(turns []TurnDiff, turnIndex int) *TurnDiff {
	for i := range turns {
		if turns[i].TurnIndex == turnIndex {
			return &turns[i]
		}
	}
	return nil
}

// findChangeSetEntry 在 change_sets 列表中查找指定 changeSetID 的条目。
func findChangeSetEntry(entries []changeSetEntry, changeSetID string) *changeSetEntry {
	for i := range entries {
		if entries[i].ChangeSetID == changeSetID {
			return &entries[i]
		}
	}
	return nil
}

// ──────────────────────────── 测试用例 ────────────────────────────

func TestDiffServiceTurnDiff_ChangeSet持久化与稳定ID(t *testing.T) {
	cleanup := setupTestWorkspace(t)
	defer cleanup()

	sessionID := "cs-session"
	base := 1736941800.0
	records := []historyRecord{
		{Role: "user", Content: "第一轮 修改文件", Timestamp: base, RequestID: "req-1", ID: "u1"},
		{Role: "assistant", Content: "done", Timestamp: base + 10, RequestID: "req-1", ID: "a1"},
		{Role: "user", Content: "第二轮 修改 a.txt", Timestamp: base + 20, RequestID: "req-2", ID: "u2"},
		{Role: "assistant", Content: "done2", Timestamp: base + 30, RequestID: "req-2", ID: "a2"},
	}
	writeSessionHistory(t, sessionID, records)

	projectDir := filepath.Join(workspace.WorkspaceDir(), "proj")
	aPath := filepath.Join(projectDir, "a.txt")
	agentHistory := map[string]any{
		aPath: []any{
			map[string]any{
				"action": "write", "timestamp": timestampToISO(base + 5),
				"old_content": nil, "new_content": "v1",
			},
			map[string]any{
				"action": "edit", "timestamp": timestampToISO(base + 25),
				"old_content": "v1", "new_content": "v2",
			},
		},
	}
	writeAgentHistoryFile(t, workspace.AgentWorkspaceDir(),
		"file_ops_jiuwenswarm_"+sessionID+".json", agentHistory)

	ds := GetDiffService()
	turns := ds.GetTurnDiffs(sessionID, projectDir, nil, nil)
	if len(turns) != 2 {
		t.Fatalf("期望 2 个 turn，实际 %d", len(turns))
	}
	if turns[0].TurnIndex != 2 || turns[1].TurnIndex != 1 {
		t.Fatalf("期望按 turnIndex 倒序（2,1），实际 %d,%d", turns[0].TurnIndex, turns[1].TurnIndex)
	}

	for _, turn := range turns {
		prefix := "cs_" + sessionID + "_" + itoa(turn.TurnIndex) + "_"
		if !strings.HasPrefix(turn.ChangeSetID, prefix) {
			t.Errorf("change_set_id 前缀不符：期望 %s，实际 %s", prefix, turn.ChangeSetID)
		}
		suffix := strings.TrimPrefix(turn.ChangeSetID, prefix)
		if len(suffix) != 8 {
			t.Errorf("change_set_id 后缀应为 8 位 uuid，实际 %q", suffix)
		}
		if _, err := hex.DecodeString(suffix); err != nil {
			t.Errorf("change_set_id 后缀应为十六进制：%q (%v)", suffix, err)
		}
		if turn.Status != "completed" {
			t.Errorf("新建 change_set 状态应为 completed，实际 %q", turn.Status)
		}
		snapshot := ds.loadTurnSnapshot(sessionID, turn.ChangeSetID)
		if snapshot == nil {
			t.Fatalf("缺少快照：%s", turn.ChangeSetID)
		}
		if snapshot.ChangeSetID != turn.ChangeSetID {
			t.Errorf("快照 change_set_id 不一致：%s != %s", snapshot.ChangeSetID, turn.ChangeSetID)
		}
	}

	// 落盘文件存在
	changeSetsPath := filepath.Join(workspace.AgentSessionsDir(), sessionID, "change_sets.json")
	if _, err := os.Stat(changeSetsPath); err != nil {
		t.Fatalf("change_sets.json 未落盘：%v", err)
	}
	for _, turn := range turns {
		snapPath := filepath.Join(workspace.AgentSessionsDir(), sessionID, "change_sets", turn.ChangeSetID+".json")
		if _, err := os.Stat(snapPath); err != nil {
			t.Fatalf("快照文件未落盘：%v", err)
		}
	}

	entries := ds.loadChangeSets(sessionID)
	if len(entries) != 2 {
		t.Fatalf("期望 change_sets 2 条，实际 %d", len(entries))
	}
	if entries[0].TurnIndex != 1 || entries[1].TurnIndex != 2 {
		t.Errorf("change_sets 应按 turn_index 升序，实际 %d,%d", entries[0].TurnIndex, entries[1].TurnIndex)
	}
	if entries[1].RequestID != "req-2" || entries[1].UserMessageID != "u2" ||
		entries[1].AssistantMessageID != "a2" {
		t.Errorf("change_set 元数据不符：%+v", entries[1])
	}

	// 快照以 ensure_ascii=False + indent=2 落盘（中文不转义）
	snapRaw, err := os.ReadFile(filepath.Join(workspace.AgentSessionsDir(), sessionID, "change_sets", turns[0].ChangeSetID+".json"))
	if err != nil {
		t.Fatalf("读取快照失败：%v", err)
	}
	if !strings.Contains(string(snapRaw), "第二轮 修改 a.txt") {
		t.Error("快照用户预览应保留原中文（ensure_ascii=False）")
	}
	if !strings.Contains(string(snapRaw), "\n  ") {
		t.Error("快照应为 2 空格缩进 JSON")
	}

	// 第二轮 diff 内容
	turn2 := turns[0]
	fd := turn2.Files[normalizePath(aPath)]
	if fd == nil {
		t.Fatalf("第二轮缺少 a.txt diff，keys=%v", turn2.Files)
	}
	if fd.LinesAdded != 1 || fd.LinesRemoved != 1 {
		t.Errorf("期望第二轮 +1/-1，实际 +%d/-%d", fd.LinesAdded, fd.LinesRemoved)
	}
	if len(fd.Hunks) != 1 || len(fd.Hunks[0].Lines) != 2 {
		t.Errorf("期望 1 个 hunk 2 行，实际 hunks=%+v", fd.Hunks)
	}

	// 重复调用复用稳定 change_set_id，不新增条目
	firstIDs := []string{turns[0].ChangeSetID, turns[1].ChangeSetID}
	turnsAgain := ds.GetTurnDiffs(sessionID, projectDir, nil, nil)
	if len(turnsAgain) != 2 {
		t.Fatalf("重复调用期望 2 个 turn，实际 %d", len(turnsAgain))
	}
	if turnsAgain[0].ChangeSetID != firstIDs[0] || turnsAgain[1].ChangeSetID != firstIDs[1] {
		t.Errorf("重复调用应复用 change_set_id：期望 %v，实际 [%s %s]",
			firstIDs, turnsAgain[0].ChangeSetID, turnsAgain[1].ChangeSetID)
	}
	if got := len(ds.loadChangeSets(sessionID)); got != 2 {
		t.Errorf("重复调用不应新增 change_sets 条目，期望 2，实际 %d", got)
	}
}

func TestDiffServiceTurnDiff_DiscardRestoreRedo(t *testing.T) {
	cleanup := setupTestWorkspace(t)
	defer cleanup()

	sessionID := "discard-session"
	base := 1736941800.0
	records := []historyRecord{
		{Role: "user", Content: "第一轮", Timestamp: base, RequestID: "req-1", ID: "u1"},
		{Role: "assistant", Content: "done", Timestamp: base + 10, RequestID: "req-1", ID: "a1"},
		{Role: "user", Content: "第二轮", Timestamp: base + 20, RequestID: "req-2", ID: "u2"},
		{Role: "assistant", Content: "done2", Timestamp: base + 30, RequestID: "req-2", ID: "a2"},
	}
	writeSessionHistory(t, sessionID, records)

	projectDir := filepath.Join(workspace.WorkspaceDir(), "proj")
	aPath := filepath.Join(projectDir, "a.txt")
	bPath := filepath.Join(projectDir, "b.txt")
	agentHistory := map[string]any{
		aPath: []any{
			map[string]any{
				"action": "write", "timestamp": timestampToISO(base + 5),
				"old_content": nil, "new_content": "v1",
			},
			map[string]any{
				"action": "edit", "timestamp": timestampToISO(base + 25),
				"old_content": "v1", "new_content": "第二版",
			},
		},
		bPath: []any{
			map[string]any{
				"action": "write", "timestamp": timestampToISO(base + 6),
				"old_content": nil, "new_content": "b1",
			},
			map[string]any{
				"action": "delete", "timestamp": timestampToISO(base + 26),
				"old_content": "b1", "new_content": nil,
			},
		},
	}
	writeAgentHistoryFile(t, workspace.AgentWorkspaceDir(),
		"file_ops_jiuwenswarm_"+sessionID+".json", agentHistory)

	ds := GetDiffService()
	turns := ds.GetTurnDiffs(sessionID, projectDir, nil, nil)
	if len(turns) != 2 {
		t.Fatalf("期望 2 个 turn，实际 %d", len(turns))
	}
	cs2 := turns[0].ChangeSetID

	// 标记 discard（此时 file_ops 尚未软删）
	gotCS := ds.MarkTurnDiscarded(sessionID, 2, projectDir, nil, nil)
	if gotCS != cs2 {
		t.Fatalf("MarkTurnDiscarded 返回 %q，期望 %q", gotCS, cs2)
	}
	entries := ds.loadChangeSets(sessionID)
	entry2 := findChangeSetEntry(entries, cs2)
	if entry2 == nil || entry2.Status != "discarded" {
		t.Fatalf("change_sets 中该轮应为 discarded，实际 %+v", entry2)
	}
	snapshot := ds.loadTurnSnapshot(sessionID, cs2)
	if snapshot == nil || snapshot.Status != "discarded" {
		t.Fatalf("快照应为 discarded，实际 %+v", snapshot)
	}

	// Mark 后（未软删 file_ops）仍显示，status=discarded
	summariesBefore := ds.GetTurnDiffSummaries(sessionID, projectDir, nil, nil)
	turn2Before := findTurnByIndex(summariesBefore, 2)
	if turn2Before == nil || turn2Before.Status != "discarded" {
		t.Fatalf("Mark 后摘要应仍含第 2 轮且 status=discarded，实际 %+v", summariesBefore)
	}

	// 软删除 file_ops 中 timestamp >= 第二轮 user 消息的条目（discarded_out）
	ds.TruncateFileOpsByTimestamp(sessionID, base+20, projectDir, true, nil, true)

	fileOpsPath := filepath.Join(workspace.AgentWorkspaceDir(), ".agent_history",
		"file_ops_jiuwenswarm_"+sessionID+".json")
	raw, err := os.ReadFile(fileOpsPath)
	if err != nil {
		t.Fatalf("读取 file_ops 失败：%v", err)
	}
	rawStr := string(raw)
	if !strings.Contains(rawStr, `"discarded_out": true`) {
		t.Errorf("软删除应写回 discarded_out 标记：%s", rawStr)
	}
	if !strings.Contains(rawStr, "第二版") {
		t.Errorf("写回应保留非 ASCII 内容（ensure_ascii=False）：%s", rawStr)
	}
	if !strings.Contains(rawStr, "\n  ") {
		t.Errorf("写回应为 2 空格缩进 JSON：%s", rawStr)
	}
	var parsed map[string][]map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("file_ops 写回 JSON 非法：%v", err)
	}
	aEntries := parsed[aPath]
	if len(aEntries) != 2 {
		t.Fatalf("期望 a.txt 2 条记录，实际 %d", len(aEntries))
	}
	if _, marked := aEntries[0]["discarded_out"]; marked {
		t.Error("早于 cutoff 的条目不应被标记")
	}
	if v, _ := aEntries[1]["discarded_out"].(bool); !v {
		t.Error("晚于 cutoff 的条目应被标记 discarded_out")
	}

	// 软删后摘要仍从快照展示该轮
	summaries := ds.GetTurnDiffSummaries(sessionID, projectDir, nil, nil)
	turn2 := findTurnByIndex(summaries, 2)
	if turn2 == nil {
		t.Fatalf("软删后摘要仍应包含第 2 轮（来自快照），实际 %+v", summaries)
	}
	if turn2.Status != "discarded" {
		t.Errorf("摘要第 2 轮状态应为 discarded，实际 %q", turn2.Status)
	}
	if len(turn2.Files) != 2 {
		t.Errorf("摘要第 2 轮应保留 2 个文件 diff，实际 %d", len(turn2.Files))
	}
	if fd := turn2.Files[normalizePath(aPath)]; fd == nil || len(fd.Hunks) == 0 {
		t.Errorf("摘要第 2 轮 a.txt 应保留 hunk，实际 %+v", fd)
	}

	// 按 change_set_id 读取快照
	byCS, err := ds.GetTurnDiff(sessionID, nil, cs2, projectDir, nil, nil)
	if err != nil {
		t.Fatalf("GetTurnDiff(change_set_id) 返回错误：%v", err)
	}
	if byCS == nil || byCS.TurnIndex != 2 || byCS.Status != "discarded" {
		t.Fatalf("GetTurnDiff(change_set_id) 结果不符：%+v", byCS)
	}

	// 恢复目标（改前内容）
	restore := ds.GetFilesToRestore(sessionID, 2, projectDir, nil)
	if info := restore[normalizePath(aPath)]; info == nil || info.Action != "write" ||
		info.RestoreContent == nil || *info.RestoreContent != "v1" {
		t.Errorf("a.txt 恢复信息应为 write v1，实际 %+v", info)
	}
	if info := restore[normalizePath(bPath)]; info == nil || info.Action != "write" ||
		info.RestoreContent == nil || *info.RestoreContent != "b1" {
		t.Errorf("b.txt 恢复信息应为 write b1，实际 %+v", info)
	}

	// 重做目标（改后内容）
	redo := ds.GetFilesToRedo(sessionID, 2, projectDir, nil)
	if info := redo[normalizePath(aPath)]; info == nil || info.Action != "write" ||
		info.Content == nil || *info.Content != "第二版" {
		t.Errorf("a.txt 重做信息应为 write 第二版，实际 %+v", info)
	}
	if info := redo[normalizePath(bPath)]; info == nil || info.Action != "delete" ||
		info.Content != nil {
		t.Errorf("b.txt 重做信息应为 delete，实际 %+v", info)
	}

	// unmark 恢复 completed 并去掉 discarded_out 标记
	gotCS = ds.UnmarkTurnDiscarded(sessionID, 2, projectDir, nil, nil)
	if gotCS != cs2 {
		t.Fatalf("UnmarkTurnDiscarded 返回 %q，期望 %q", gotCS, cs2)
	}
	entry2 = findChangeSetEntry(ds.loadChangeSets(sessionID), cs2)
	if entry2 == nil || entry2.Status != "completed" {
		t.Fatalf("unmark 后 change_sets 应为 completed，实际 %+v", entry2)
	}
	snapshot = ds.loadTurnSnapshot(sessionID, cs2)
	if snapshot == nil || snapshot.Status != "completed" {
		t.Fatalf("unmark 后快照应为 completed，实际 %+v", snapshot)
	}
	rawAfter, err := os.ReadFile(fileOpsPath)
	if err != nil {
		t.Fatalf("读取 file_ops 失败：%v", err)
	}
	if strings.Contains(string(rawAfter), "discarded_out") {
		t.Errorf("unmark 后 file_ops 不应保留 discarded_out：%s", string(rawAfter))
	}
	if got := len(ds.GetFilesToRedo(sessionID, 2, projectDir, nil)); got != 0 {
		t.Errorf("unmark 后无 discarded 条目，redo 应为空，实际 %d", got)
	}

	turnsAfter := ds.GetTurnDiffs(sessionID, projectDir, nil, nil)
	turn2After := findTurnByIndex(turnsAfter, 2)
	if turn2After == nil || turn2After.Status != "completed" || turn2After.ChangeSetID != cs2 {
		t.Errorf("unmark 后 GetTurnDiffs 应重新显示第 2 轮 completed，实际 %+v", turn2After)
	}
}

func TestDiffServiceTurnDiff_TruncateFileOps与Restore标记(t *testing.T) {
	cleanup := setupTestWorkspace(t)
	defer cleanup()

	sessionID := "truncate-session"
	base := 1736941800.0
	fileOpsPath := filepath.Join(workspace.AgentWorkspaceDir(), ".agent_history",
		"file_ops_jiuwenswarm_"+sessionID+".json")

	// 1. 硬删除：>= cutoff 条目被移除，无法解析时间戳的条目保留，全被删的 key 整个移除
	writeAgentHistoryFile(t, workspace.AgentWorkspaceDir(),
		"file_ops_jiuwenswarm_"+sessionID+".json", map[string]any{
			"keep.txt": []any{
				map[string]any{"action": "write", "timestamp": timestampToISO(base - 10), "old_content": nil, "new_content": "old"},
				map[string]any{"action": "edit", "timestamp": timestampToISO(base + 10), "old_content": "old", "new_content": "new"},
				map[string]any{"action": "edit", "timestamp": "not-a-date", "old_content": "x", "new_content": "y"},
			},
			"gone.txt": []any{
				map[string]any{"action": "write", "timestamp": timestampToISO(base + 20), "old_content": nil, "new_content": "n"},
			},
		})

	ds := GetDiffService()
	ds.TruncateFileOpsByTimestamp(sessionID, base, "", false, nil, false)

	data, err := os.ReadFile(fileOpsPath)
	if err != nil {
		t.Fatalf("读取写回 file_ops 失败：%v", err)
	}
	var parsed map[string][]map[string]any
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("写回 JSON 非法：%v", err)
	}
	keep := parsed["keep.txt"]
	if len(keep) != 2 {
		t.Fatalf("keep.txt 应保留 2 条（早于 cutoff + 无法解析），实际 %d", len(keep))
	}
	if keep[0]["new_content"] != "old" || keep[1]["timestamp"] != "not-a-date" {
		t.Errorf("keep.txt 保留条目内容不符：%+v", keep)
	}
	if _, ok := parsed["gone.txt"]; ok {
		t.Error("全部被移除的 key 应从写回结果中省略")
	}

	// 2. restore marker：discarded=false 只移除 rewound_out，discarded=true 只移除 discarded_out
	writeAgentHistoryFile(t, workspace.AgentWorkspaceDir(),
		"file_ops_jiuwenswarm_"+sessionID+".json", map[string]any{
			"markers.txt": []any{
				map[string]any{
					"action": "write", "timestamp": timestampToISO(base + 1),
					"old_content": nil, "new_content": "a", "rewound_out": true,
				},
				map[string]any{
					"action": "edit", "timestamp": timestampToISO(base + 2),
					"old_content": "a", "new_content": "b", "discarded_out": true,
				},
				map[string]any{
					"action": "edit", "timestamp": timestampToISO(base + 3),
					"old_content": "b", "new_content": "c",
					"rewound_out": true, "discarded_out": true,
				},
				map[string]any{
					"action": "edit", "timestamp": timestampToISO(base - 10),
					"old_content": "c", "new_content": "d", "rewound_out": true,
				},
			},
		})

	ds.RestoreRewoundEntriesByTimestamp(sessionID, base, "", nil, false)
	data, _ = os.ReadFile(fileOpsPath)
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("restore 后 JSON 非法：%v", err)
	}
	markers := parsed["markers.txt"]
	if _, ok := markers[0]["rewound_out"]; ok {
		t.Error("discarded=false 应移除 >= cutoff 的 rewound_out")
	}
	if v, _ := markers[1]["discarded_out"].(bool); !v {
		t.Error("discarded=false 不应触碰 discarded_out")
	}
	if _, ok := markers[2]["rewound_out"]; ok {
		t.Error("同时带两标记的条目应移除 rewound_out")
	}
	if v, _ := markers[2]["discarded_out"].(bool); !v {
		t.Error("同时带两标记的条目应保留 discarded_out")
	}
	if v, _ := markers[3]["rewound_out"].(bool); !v {
		t.Error("早于 cutoff 的 rewound_out 不应被移除")
	}

	ds.RestoreRewoundEntriesByTimestamp(sessionID, base, "", nil, true)
	data, _ = os.ReadFile(fileOpsPath)
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("restore 后 JSON 非法：%v", err)
	}
	markers = parsed["markers.txt"]
	if _, ok := markers[1]["discarded_out"]; ok {
		t.Error("discarded=true 应移除 >= cutoff 的 discarded_out")
	}
	if _, ok := markers[2]["discarded_out"]; ok {
		t.Error("discarded=true 应移除同时带两标记条目的 discarded_out")
	}
	if v, _ := markers[3]["rewound_out"].(bool); !v {
		t.Error("早于 cutoff 的 rewound_out 仍应保留")
	}
}

func TestDiffServiceTurnDiff_Rewind快照匹配与过期(t *testing.T) {
	cleanup := setupTestWorkspace(t)
	defer cleanup()

	// turnMatchesHistoryRecord 优先级：request_id → user_message_id → 时间戳
	ts := 100.0
	baseTurn := &TurnDiff{RequestID: "req-1", UserMessageID: "u1", StartTimestamp: &ts}
	if !turnMatchesHistoryRecord(baseTurn, &historyRecord{RequestID: "req-1", ID: "other", Timestamp: 999}) {
		t.Error("request_id 相同应匹配")
	}
	if turnMatchesHistoryRecord(baseTurn, &historyRecord{ID: "u1", Timestamp: 100}) {
		t.Error("turn 有 request_id 而 record 无 → 不应回退到 user_message_id")
	}
	noRID := &TurnDiff{UserMessageID: "u1", StartTimestamp: &ts}
	if !turnMatchesHistoryRecord(noRID, &historyRecord{ID: "u1", Timestamp: 999}) {
		t.Error("双方无 request_id 时 user_message_id 相同应匹配")
	}
	if turnMatchesHistoryRecord(noRID, &historyRecord{ID: "u2", Timestamp: 100}) {
		t.Error("user_message_id 不同不应匹配")
	}
	noID := &TurnDiff{StartTimestamp: &ts}
	if !turnMatchesHistoryRecord(noID, &historyRecord{Timestamp: 100}) {
		t.Error("双方无消息 ID 时 start_timestamp 相同应匹配")
	}
	if turnMatchesHistoryRecord(&TurnDiff{}, &historyRecord{Timestamp: 0}) {
		t.Error("turn 无 start_timestamp 不应匹配")
	}
	if turnMatchesHistoryRecord(baseTurn, nil) {
		t.Error("record 为 nil 不应匹配")
	}

	// 会话场景：两张快照，rewind 到仅剩第一轮 → 旧第二轮快照不暴露
	sessionID := "rewind-session"
	base := 1736941800.0
	projectDir := filepath.Join(workspace.WorkspaceDir(), "proj")
	aPath := filepath.Join(projectDir, "a.txt")
	writeSessionHistory(t, sessionID, []historyRecord{
		{Role: "user", Content: "第一轮", Timestamp: base, RequestID: "req-1", ID: "u1"},
		{Role: "assistant", Content: "done", Timestamp: base + 10, RequestID: "req-1", ID: "a1"},
		{Role: "user", Content: "第二轮", Timestamp: base + 20, RequestID: "req-2", ID: "u2"},
		{Role: "assistant", Content: "done2", Timestamp: base + 30, RequestID: "req-2", ID: "a2"},
	})
	writeAgentHistoryFile(t, workspace.AgentWorkspaceDir(),
		"file_ops_jiuwenswarm_"+sessionID+".json", map[string]any{
			aPath: []any{
				map[string]any{
					"action": "write", "timestamp": timestampToISO(base + 5),
					"old_content": nil, "new_content": "v1",
				},
				map[string]any{
					"action": "edit", "timestamp": timestampToISO(base + 25),
					"old_content": "v1", "new_content": "v2",
				},
			},
		})

	ds := GetDiffService()
	initial := ds.GetTurnDiffs(sessionID, projectDir, nil, nil)
	if len(initial) != 2 {
		t.Fatalf("初始期望 2 个 turn，实际 %d", len(initial))
	}
	cs1 := findTurnByIndex(initial, 1).ChangeSetID
	cs2 := findTurnByIndex(initial, 2).ChangeSetID

	// rewind：history 只剩第一轮 user
	writeSessionHistory(t, sessionID, []historyRecord{
		{Role: "user", Content: "第一轮", Timestamp: base, RequestID: "req-1", ID: "u1"},
	})
	summaries := ds.GetTurnDiffSummaries(sessionID, projectDir, nil, nil)
	if len(summaries) != 1 {
		t.Fatalf("rewind 后摘要应只保留第 1 轮，实际 %d 个：%+v", len(summaries), summaries)
	}
	if summaries[0].TurnIndex != 1 || summaries[0].ChangeSetID != cs1 {
		t.Errorf("rewind 后应保留第 1 轮原快照 cs1，实际 %+v", summaries[0])
	}

	// 第二轮 user 消息变化（request_id/user_message_id 均变）→ 不复用旧 change_set
	writeSessionHistory(t, sessionID, []historyRecord{
		{Role: "user", Content: "第一轮", Timestamp: base, RequestID: "req-1", ID: "u1"},
		{Role: "assistant", Content: "done", Timestamp: base + 10, RequestID: "req-1", ID: "a1"},
		{Role: "user", Content: "第二轮改写", Timestamp: base + 20, RequestID: "req-2-new", ID: "u2-new"},
		{Role: "assistant", Content: "done2", Timestamp: base + 30, RequestID: "req-2-new", ID: "a2-new"},
	})
	recomputed := ds.GetTurnDiffs(sessionID, projectDir, nil, nil)
	if len(recomputed) != 2 {
		t.Fatalf("改写后期望 2 个 turn，实际 %d", len(recomputed))
	}
	turn2 := findTurnByIndex(recomputed, 2)
	if turn2 == nil {
		t.Fatal("缺少第 2 轮")
	}
	if turn2.ChangeSetID == cs2 {
		t.Errorf("历史记录已变化，不应复用旧 change_set_id %s", cs2)
	}
	if turn2.ChangeSetID == "" {
		t.Error("应为第 2 轮生成新 change_set_id")
	}
	entries := ds.loadChangeSets(sessionID)
	if len(entries) != 2 {
		t.Fatalf("change_sets 应保持 2 条（不含被替换的旧条目），实际 %d", len(entries))
	}
	if findChangeSetEntry(entries, cs2) != nil {
		t.Error("旧 change_set 条目应被新条目替换")
	}
	if findChangeSetEntry(entries, turn2.ChangeSetID) == nil {
		t.Error("新 change_set 条目应已持久化")
	}

	// 过期错误：change_sets 有条目但快照丢失且当前 diff 无法重建
	expiredSession := "expired-session"
	writeSessionHistory(t, expiredSession, []historyRecord{
		{Role: "user", Content: "第一轮", Timestamp: base, RequestID: "req-1", ID: "u1"},
		{Role: "assistant", Content: "done", Timestamp: base + 10, RequestID: "req-1", ID: "a1"},
		{Role: "user", Content: "第二轮", Timestamp: base + 20, RequestID: "req-2", ID: "u2"},
	})
	writeAgentHistoryFile(t, workspace.AgentWorkspaceDir(),
		"file_ops_jiuwenswarm_"+expiredSession+".json", map[string]any{
			aPath: []any{
				map[string]any{
					"action": "write", "timestamp": timestampToISO(base + 5),
					"old_content": nil, "new_content": "v1",
				},
				map[string]any{
					"action": "edit", "timestamp": timestampToISO(base + 25),
					"old_content": "v1", "new_content": "v2",
				},
			},
		})
	expiredTurns := ds.GetTurnDiffs(expiredSession, projectDir, nil, nil)
	expiredCS2 := findTurnByIndex(expiredTurns, 2).ChangeSetID

	// 软隐藏第二轮编辑且删除其快照
	ds.TruncateFileOpsByTimestamp(expiredSession, base+20, projectDir, true, nil, false)
	if err := os.Remove(changeSetSnapshotPath(expiredSession, expiredCS2)); err != nil {
		t.Fatalf("删除快照失败：%v", err)
	}

	_, err := ds.GetTurnDiff(expiredSession, nil, expiredCS2, projectDir, nil, nil)
	expiredErr, ok := err.(*DiffHistoryExpiredError)
	if !ok || !strings.Contains(expiredErr.Error(), "change_set_id="+expiredCS2) {
		t.Fatalf("期望 DiffHistoryExpiredError(change_set_id=...)，实际 %v", err)
	}

	two := 2
	_, err = ds.GetTurnDiff(expiredSession, &two, "", projectDir, nil, nil)
	expiredErr, ok = err.(*DiffHistoryExpiredError)
	if !ok || !strings.Contains(expiredErr.Error(), "turn_index=2") {
		t.Fatalf("期望 DiffHistoryExpiredError(turn_index=2)，实际 %v", err)
	}

	// 不存在的 change_set_id / 未提供参数 → nil, nil
	if td, err := ds.GetTurnDiff(expiredSession, nil, "cs-unknown", projectDir, nil, nil); td != nil || err != nil {
		t.Errorf("不存在的 change_set_id 应返回 nil,nil，实际 %+v, %v", td, err)
	}
	if td, err := ds.GetTurnDiff(expiredSession, nil, "", projectDir, nil, nil); td != nil || err != nil {
		t.Errorf("未提供查询条件应返回 nil,nil，实际 %+v, %v", td, err)
	}

	// 快照缺失时摘要降级为 entry 摘要（files 为空）
	expiredSummaries := ds.GetTurnDiffSummaries(expiredSession, projectDir, nil, nil)
	expiredTurn2 := findTurnByIndex(expiredSummaries, 2)
	if expiredTurn2 == nil {
		t.Fatal("过期摘要应仍包含第 2 轮（降级 entry）")
	}
	if len(expiredTurn2.Files) != 0 {
		t.Errorf("降级摘要 files 应为空，实际 %d", len(expiredTurn2.Files))
	}
}

func TestDiffServiceTurnDiff_ProjectDirFromMetadata三级(t *testing.T) {
	cleanup := setupTestWorkspace(t)
	defer cleanup()

	ds := GetDiffService()

	writeSessionMetadata(t, "meta-top-session", map[string]any{
		"project_dir": "  /tmp/top-proj  ",
	})
	if got := ds.GetProjectDirFromMetadata("meta-top-session"); got != "/tmp/top-proj" {
		t.Errorf("期望顶层 project_dir 去空白后返回 /tmp/top-proj，实际 %q", got)
	}

	writeSessionMetadata(t, "meta-priority-session", map[string]any{
		"channel_metadata": map[string]any{"cwd": "/cwd-first"},
		"delivery_context": map[string]any{
			"route_metadata": map[string]any{"cwd": "/route-second"},
		},
		"project_dir": "/top-third",
	})
	if got := ds.GetProjectDirFromMetadata("meta-priority-session"); got != "/cwd-first" {
		t.Errorf("channel_metadata.cwd 应优先级最高，实际 %q", got)
	}

	writeSessionMetadata(t, "meta-route-session", map[string]any{
		"delivery_context": map[string]any{
			"route_metadata": map[string]any{"cwd": "/route-second"},
		},
		"project_dir": "/top-third",
	})
	if got := ds.GetProjectDirFromMetadata("meta-route-session"); got != "/route-second" {
		t.Errorf("delivery_context.route_metadata.cwd 应优先于 project_dir，实际 %q", got)
	}

	writeSessionMetadata(t, "meta-blank-session", map[string]any{
		"project_dir": "   ",
	})
	if got := ds.GetProjectDirFromMetadata("meta-blank-session"); got != "" {
		t.Errorf("空白 project_dir 应返回空串，实际 %q", got)
	}
}

func TestDiffServiceTurnDiff_Worktree路径映射(t *testing.T) {
	cleanup := setupTestWorkspace(t)
	defer cleanup()

	repo := newGitDiffTestRepo(t)
	gitDiffWriteFile(t, filepath.Join(repo, "file.txt"), "base\n")
	gitDiffTestRun(t, repo, "add", "-A")
	gitDiffTestRun(t, repo, "commit", "-m", "init")
	wtPath := filepath.Join(repo, ".worktrees", "wt")
	gitDiffTestRun(t, repo, "worktree", "add", "-b", "wt-branch", wtPath)

	sessionID := "wt-session"
	wtFile := filepath.Join(wtPath, "file.txt")
	writeAgentHistoryFile(t, wtPath, "file_ops_jiuwenswarm_"+sessionID+".json", map[string]any{
		wtFile: []any{
			map[string]any{
				"action": "write", "timestamp": timestampToISO(100.0),
				"old_content": nil, "new_content": "v1",
			},
		},
	})

	ds := GetDiffService()
	result := ds.readAgentHistory(sessionID, repo, nil, false)
	expectedKey := normalizePath(filepath.Join(repo, "file.txt"))
	if _, ok := result[expectedKey]; !ok {
		t.Fatalf("worktree 内路径应映射回主仓库根：期望 key=%s，实际 keys=%v", expectedKey, result)
	}
	for key := range result {
		if strings.Contains(key, wtPath) {
			t.Errorf("不应保留 worktree 路径 key：%s", key)
		}
	}
}

func TestDiffServiceTurnDiff_去重规则与优先级(t *testing.T) {
	cleanup := setupTestWorkspace(t)
	defer cleanup()

	sessionID := "dedup-rule-session"
	projectDir := filepath.Join(workspace.WorkspaceDir(), "dedup-proj")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatalf("创建项目目录失败：%v", err)
	}
	targetPath := filepath.Join(projectDir, "f.txt")

	// workspace 文件（优先级 10）：200 同内容、201.5 不同内容、205 同内容（距 200 > 2s）
	writeAgentHistoryFile(t, workspace.AgentWorkspaceDir(),
		"file_ops_jiuwenswarm_"+sessionID+".json", map[string]any{
			targetPath: []any{
				map[string]any{
					"action": "write", "timestamp": timestampToISO(200.0),
					"old_content": nil, "new_content": "same",
				},
				map[string]any{
					"action": "write", "timestamp": timestampToISO(201.5),
					"old_content": nil, "new_content": "other",
				},
				map[string]any{
					"action": "write", "timestamp": timestampToISO(205.0),
					"old_content": nil, "new_content": "same",
				},
			},
		})
	// 项目目录文件（优先级 0）：201 同内容 → 与 workspace 200 去重并替换为高优先级条目
	writeAgentHistoryFile(t, projectDir,
		"file_ops_jiuwenswarm_"+sessionID+".json", map[string]any{
			targetPath: []any{
				map[string]any{
					"action": "write", "timestamp": timestampToISO(201.0),
					"old_content": nil, "new_content": "same",
				},
			},
		})

	ds := GetDiffService()
	result := ds.readAgentHistory(sessionID, projectDir, nil, false)
	entries := result[normalizePath(targetPath)]
	if len(entries) != 3 {
		t.Fatalf("期望去重后保留 3 条（201 高优先级替换 + 201.5 不同内容 + 205 超 2 秒），实际 %d：%+v",
			len(entries), entries)
	}
	if entries[0].Timestamp != timestampToISO(201.0) {
		t.Errorf("2 秒内同内容应被项目目录高优先级条目替换，实际 %s", entries[0].Timestamp)
	}
	if entries[1].Timestamp != timestampToISO(201.5) || entries[1].NewContent == nil ||
		*entries[1].NewContent != "other" {
		t.Errorf("2 秒内不同内容不应去重，实际 %+v", entries[1])
	}
	if entries[2].Timestamp != timestampToISO(205.0) {
		t.Errorf("相差超过 2 秒的同内容条目不应去重，实际 %s", entries[2].Timestamp)
	}
}

func TestDiffServiceTurnDiff_ComputeHunks上下文与大文件(t *testing.T) {
	old := "l1\nl2\nl3\nl4\nl5\nl6\nl7\nl8\nl9\nl10"
	newContent := "l1\nl2\nl3\nl4\nL5\nl6\nl7\nl8\nl9\nl10"
	hunks, added, removed, _, isLarge := computeHunks(&old, &newContent, nil)
	if isLarge {
		t.Fatal("小改动不应标记大文件")
	}
	if added != 1 || removed != 1 {
		t.Errorf("期望 +1/-1，实际 +%d/-%d", added, removed)
	}
	if len(hunks) != 1 {
		t.Fatalf("期望 1 个合并 hunk，实际 %d", len(hunks))
	}
	h := hunks[0]
	if h.OldStart != 2 || h.OldLines != 7 || h.NewStart != 2 || h.NewLines != 7 {
		t.Errorf("期望上下文 hunk 2..8（7 行），实际 old(%d,%d) new(%d,%d)",
			h.OldStart, h.OldLines, h.NewStart, h.NewLines)
	}
	joined := strings.Join(h.Lines, "\n")
	for _, want := range []string{" l2", " l4", "-l5", "+L5", " l8"} {
		if !strings.Contains(joined, want) {
			t.Errorf("hunk 行缺少 %q：\n%s", want, joined)
		}
	}

	// 删除路径：超额度立即判定大文件同时给出完整行数
	longOld := "1\n2\n3\n4\n5\n6\n"
	limit := 5
	hunks, added, removed, diffBytes, isLarge := computeHunks(&longOld, nil, &limit)
	if !isLarge || len(hunks) != 0 {
		t.Errorf("删除超额度应判大文件且无 hunk，实际 large=%v hunks=%d", isLarge, len(hunks))
	}
	if added != 0 || removed != 6 || diffBytes != limit+1 {
		t.Errorf("大文件行数统计应完整（0,+6）、bytes=limit+1，实际 +%d/-%d bytes=%d", added, removed, diffBytes)
	}

	// 修改路径：渲染行字节数超限早退
	oldSmall := "aaa\n"
	newSmall := "bbb\n"
	tinyLimit := 3
	hunks, added, removed, diffBytes, isLarge = computeHunks(&oldSmall, &newSmall, &tinyLimit)
	if !isLarge || len(hunks) != 0 || added != 1 || removed != 1 || diffBytes != tinyLimit+1 {
		t.Errorf("渲染超限应判大文件（+%d/-%d bytes=%d large=%v）", added, removed, diffBytes, isLarge)
	}

	// 内容相同返回空
	hunks, added, removed, diffBytes, isLarge = computeHunks(&oldSmall, &oldSmall, nil)
	if isLarge || len(hunks) != 0 || added != 0 || removed != 0 || diffBytes != 0 {
		t.Errorf("相同内容应返回空 diff，实际 hunks=%d +%d/-%d bytes=%d large=%v",
			len(hunks), added, removed, diffBytes, isLarge)
	}
}

// itoa 整数转十进制字符串（测试辅助）。
func itoa(n int) string {
	digits := []byte{}
	neg := false
	if n < 0 {
		neg = true
		n = -n
	}
	if n == 0 {
		return "0"
	}
	for n > 0 {
		digits = append(digits, byte('0'+n%10))
		n /= 10
	}
	if neg {
		digits = append(digits, '-')
	}
	for i, j := 0, len(digits)-1; i < j; i, j = i+1, j-1 {
		digits[i], digits[j] = digits[j], digits[i]
	}
	return string(digits)
}
