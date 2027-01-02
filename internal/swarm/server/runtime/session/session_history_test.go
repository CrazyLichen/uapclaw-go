package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// resetWorkspaceCache 重置 workspace 路径缓存，确保 t.Setenv 生效。
func resetHistoryWorkspaceCache() {
	path.ResetCache()
}

func TestAppendHistoryRecord_基本写入(t *testing.T) {
	sessionID := "test-session-basic"
	requestID := "req-001"
	channelID := "web"

	tmpDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	resetHistoryWorkspaceCache()

	AppendHistoryRecord(sessionID, requestID, channelID, "user", "你好", float64(time.Now().UnixMilli())/1000, "", nil, nil, "")

	// 等待异步写入完成
	time.Sleep(200 * time.Millisecond)

	records, err := ReadHistoryRecords(sessionID)
	require.NoError(t, err)
	require.Len(t, records, 1)
	assert.Equal(t, "req-001:user", records[0]["id"])
	assert.Equal(t, "user", records[0]["role"])
	assert.Equal(t, "你好", records[0]["content"])
	assert.Equal(t, requestID, records[0]["request_id"])
	assert.Equal(t, channelID, records[0]["channel_id"])
}

func TestAppendHistoryRecord_role归一化(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	resetHistoryWorkspaceCache()

	AppendHistoryRecord("sess-1", "r1", "web", "assistant", "回复", 1.0, "", nil, nil, "")
	time.Sleep(200 * time.Millisecond)

	AppendHistoryRecord("sess-1", "r2", "web", "system", "系统消息", 2.0, "", nil, nil, "")
	time.Sleep(200 * time.Millisecond)

	records, _ := ReadHistoryRecords("sess-1")
	require.Len(t, records, 2)
	assert.Equal(t, "assistant", records[0]["role"]) // assistant 保持
	assert.Equal(t, "user", records[1]["role"])      // system → user 归一化
}

func TestAppendHistoryRecord_eventType仅assistant写入(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	resetHistoryWorkspaceCache()

	AppendHistoryRecord("sess-2", "r1", "web", "user", "问题", 1.0, "", nil, nil, "")
	time.Sleep(200 * time.Millisecond)

	AppendHistoryRecord("sess-2", "r2", "web", "assistant", "回答", 2.0, "chat.final", nil, nil, "")
	time.Sleep(200 * time.Millisecond)

	records, _ := ReadHistoryRecords("sess-2")
	require.Len(t, records, 2)
	_, hasEventType := records[0]["event_type"]
	assert.False(t, hasEventType)
	assert.Equal(t, "chat.final", records[1]["event_type"])
}

func TestAppendHistoryRecord_extra字段展开(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	resetHistoryWorkspaceCache()

	extra := map[string]any{"tool_result": map[string]any{"name": "search"}}
	AppendHistoryRecord("sess-3", "r1", "web", "assistant", "工具结果", 1.0, "chat.tool_result", extra, nil, "")
	time.Sleep(200 * time.Millisecond)

	records, _ := ReadHistoryRecords("sess-3")
	require.Len(t, records, 1)
	assert.Equal(t, "chat.tool_result", records[0]["event_type"])
	_, hasToolResult := records[0]["tool_result"]
	assert.True(t, hasToolResult)
}

func TestAppendHistoryRecord_mode字段(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	resetHistoryWorkspaceCache()

	AppendHistoryRecord("sess-4", "r1", "web", "assistant", "回答", 1.0, "chat.final", nil, nil, "team")
	time.Sleep(200 * time.Millisecond)

	records, _ := ReadHistoryRecords("sess-4")
	require.Len(t, records, 1)
	assert.Equal(t, "team", records[0]["mode"])
}

func TestTruncateHistoryRecords(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	resetHistoryWorkspaceCache()

	AppendHistoryRecord("sess-5", "r1", "web", "user", "第一条", 1.0, "", nil, nil, "")
	time.Sleep(100 * time.Millisecond)
	AppendHistoryRecord("sess-5", "r2", "web", "user", "第二条", 2.0, "", nil, nil, "")
	time.Sleep(100 * time.Millisecond)
	AppendHistoryRecord("sess-5", "r3", "web", "user", "第三条", 3.0, "", nil, nil, "")
	time.Sleep(200 * time.Millisecond)

	// 截断到索引 2（保留前两条）
	result, err := TruncateHistoryRecords("sess-5", 2)
	require.NoError(t, err)
	assert.Equal(t, 2, result.RemainingRecords)
	assert.Equal(t, 1, result.RemovedRecords)

	records, _ := ReadHistoryRecords("sess-5")
	assert.Len(t, records, 2)
	assert.Equal(t, "第一条", records[0]["content"])
	assert.Equal(t, "第二条", records[1]["content"])
}

func TestTruncateHistoryRecords_边界值(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	resetHistoryWorkspaceCache()

	AppendHistoryRecord("sess-bound", "r1", "web", "user", "内容", 1.0, "", nil, nil, "")
	time.Sleep(200 * time.Millisecond)

	// cutIndex=0 → 清空所有记录
	result, err := TruncateHistoryRecords("sess-bound", 0)
	require.NoError(t, err)
	assert.Equal(t, 0, result.RemainingRecords)
	assert.Equal(t, 1, result.RemovedRecords)
}

func TestHistoryFilePath(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	resetHistoryWorkspaceCache()

	AppendHistoryRecord("my-session", "r1", "web", "user", "test", 1.0, "", nil, nil, "")
	time.Sleep(200 * time.Millisecond)

	expectedPath := filepath.Join(tmpDir, "agent", "sessions", "my-session", "history.json")
	_, err := os.Stat(expectedPath)
	require.NoError(t, err, "history.json 应该存在于正确的路径")

	data, _ := os.ReadFile(expectedPath)
	var records []map[string]any
	err = json.Unmarshal(data, &records)
	require.NoError(t, err)
}

func TestIsTeamRelevant_teamMessage始终保留(t *testing.T) {
	item := map[string]any{"event_type": "team.message"}
	assert.True(t, IsTeamRelevant(item))
}

func TestIsTeamRelevant_toolCall仅TeamMode(t *testing.T) {
	teamItem := map[string]any{"event_type": "chat.tool_call", "mode": "team"}
	assert.True(t, IsTeamRelevant(teamItem))

	nonTeamItem := map[string]any{"event_type": "chat.tool_call", "mode": "agent"}
	assert.False(t, IsTeamRelevant(nonTeamItem))
}

func TestIsTeamRelevant_final仅TeammateRole(t *testing.T) {
	teammateItem := map[string]any{"event_type": "chat.final", "role": "teammate"}
	assert.True(t, IsTeamRelevant(teammateItem))

	assistantItem := map[string]any{"event_type": "chat.final", "role": "assistant"}
	assert.False(t, IsTeamRelevant(assistantItem))
}

func TestIsTeamRelevant_不相关事件(t *testing.T) {
	item := map[string]any{"event_type": "chat.error"}
	assert.False(t, IsTeamRelevant(item))
}

func TestReadTeamHistoryRecords_过滤team记录(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	resetHistoryWorkspaceCache()

	AppendHistoryRecord("sess-team", "r1", "web", "user", "用户消息", 1.0, "", nil, nil, "")
	time.Sleep(100 * time.Millisecond)
	AppendHistoryRecord("sess-team", "r2", "web", "assistant", "团队消息", 2.0, "team.message", nil, nil, "team")
	time.Sleep(100 * time.Millisecond)
	AppendHistoryRecord("sess-team", "r3", "web", "assistant", "普通回复", 3.0, "chat.final", nil, nil, "agent")
	time.Sleep(200 * time.Millisecond)

	records, err := ReadTeamHistoryRecords("sess-team")
	require.NoError(t, err)
	// 仅 team.message 应保留
	require.Len(t, records, 1)
	assert.Equal(t, "team.message", records[0]["event_type"])
}

// TestAppendCompactHistoryRecords_基本写入 验证 boundary + summary 记录
func TestAppendCompactHistoryRecords_基本写入(t *testing.T) {
	resetHistoryWorkspaceCache()
	ClearAllSessionMetadataCache()
	FlushMetadataQueue(5.0)

	sessionsDir := GetSessionsDir()
	sid := MakeSessionID()
	os.MkdirAll(filepath.Join(sessionsDir, sid), 0o755)

	AppendCompactHistoryRecords(sid, "r1", "web", "压缩摘要", float64(time.Now().UnixMilli())/1000, "manual", map[string]any{"original_count": 5, "compressed_count": 2}, "agent")
	time.Sleep(300 * time.Millisecond)

	records, err := ReadHistoryRecords(sid)
	require.NoError(t, err)
	// 应写入 2 条: boundary + summary
	require.Len(t, records, 2)
	assert.Equal(t, "context.compact_boundary", records[0]["event_type"])
	assert.Equal(t, "context.compact_summary", records[1]["event_type"])
}

// TestAppendCompactHistoryFromPayload_从payload写入 验证从 payload 提取写入
func TestAppendCompactHistoryFromPayload_从payload写入(t *testing.T) {
	resetHistoryWorkspaceCache()
	ClearAllSessionMetadataCache()
	FlushMetadataQueue(5.0)

	sessionsDir := GetSessionsDir()
	os.MkdirAll(filepath.Join(sessionsDir, "sess-compact-test2"), 0o755)

	// Python: payload 结构：需要 compact_summary 和 status=success
	payload := map[string]any{
		"event_type":      "context_compression_state",
		"compact_summary": "自动压缩结果",
		"status":          "success",
		"stats": map[string]any{
			"original_count":   10,
			"compressed_count": 3,
		},
	}
	AppendCompactHistoryFromPayload(payload, "sess-compact-test2", "r2", "web", "agent")
	time.Sleep(300 * time.Millisecond)

	records, err := ReadHistoryRecords("sess-compact-test2")
	require.NoError(t, err)
	// 应写入 compact 记录
	assert.GreaterOrEqual(t, len(records), 1)
}

// TestReadHistoryRecords_损坏JSON返回空列表 验证损坏的 history.json 不返回 error，
// Python: _read_history: 读取失败时 log.Warn + 返回空列表
func TestReadHistoryRecords_损坏JSON返回空列表(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	resetHistoryWorkspaceCache()

	sessionID := "sess-corrupt"
	sessionsDir := GetSessionsDir()
	sessionDir := filepath.Join(sessionsDir, sessionID)
	os.MkdirAll(sessionDir, 0o755)

	// 写入损坏的 JSON
	historyPath := filepath.Join(sessionDir, "history.json")
	os.WriteFile(historyPath, []byte("{invalid json}"), 0o644)

	records, err := ReadHistoryRecords(sessionID)
	assert.NoError(t, err, "损坏 JSON 不应返回 error，应对齐 Python 吞掉错误")
	assert.Empty(t, records, "损坏 JSON 应返回空列表")
}

// TestTruncateHistoryRecords_异步写入后截断不被覆盖 验证截断前先刷盘，
// Python: truncate_history_records: _WRITE_QUEUE.join() 后再截断
func TestTruncateHistoryRecords_异步写入后截断不被覆盖(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	resetHistoryWorkspaceCache()
	ResetHistoryWorker()
	ClearAllSessionMetadataCache()

	sessionID := "sess-trunc-flush"

	// 先写入 2 条记录（异步队列）
	AppendHistoryRecord(sessionID, "r1", "web", "user", "第一条", 1.0, "", nil, nil, "")
	AppendHistoryRecord(sessionID, "r2", "web", "user", "第二条", 2.0, "", nil, nil, "")

	// 截断到索引 1，保留第一条
	// Python: truncate_history_records 先 _WRITE_QUEUE.join() 刷盘再截断
	result, err := TruncateHistoryRecords(sessionID, 1)
	require.NoError(t, err)
	assert.Equal(t, 1, result.RemainingRecords)
	assert.Equal(t, 1, result.RemovedRecords)

	// 验证截断后只剩 1 条
	records, err := ReadHistoryRecords(sessionID)
	require.NoError(t, err)
	assert.Len(t, records, 1)
	assert.Equal(t, "第一条", records[0]["content"])

	// 清理：刷盘 + 关闭 worker，释放目录锁，允许 t.TempDir() 清理
	FlushHistoryQueue(5.0)
	ResetHistoryWorker()
	FlushMetadataQueue(5.0)
}

// TestEnqueueHistoryRequestCompletion_落盘回执 写入后回执关闭、行在盘上。
func TestEnqueueHistoryRequestCompletion_落盘回执(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	resetHistoryWorkspaceCache()
	sid := "it-completion-s1"

	receipt, err := EnqueueHistoryRequestCompletion(sid, "rid-1", "success")
	require.NoError(t, err)
	require.NotNil(t, receipt)
	select {
	case <-receipt:
	case <-time.After(5 * time.Second):
		t.Fatal("回执 5s 未关闭")
	}

	records, err := ReadHistoryRecords(sid)
	require.NoError(t, err)
	require.Len(t, records, 1)
	row := records[0]
	assert.Equal(t, "rid-1:request_completed", row["id"])
	assert.Equal(t, "assistant", row["role"])
	assert.Equal(t, "rid-1", row["request_id"])
	assert.Equal(t, string(schema.EventTypeSessionRequestCompleted), row["event_type"])
	assert.Equal(t, true, row["feedback_only"])
	assert.Equal(t, "success", row["status"])
}

// TestEnqueueHistoryRequestCompletion_非法终态 非白名单终态报错。
func TestEnqueueHistoryRequestCompletion_非法终态(t *testing.T) {
	_, err := EnqueueHistoryRequestCompletion("s", "rid-2", "boom")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported request terminal status")
}

// TestEnqueueHistoryRequestCompletion_空requestID 返回 nil 回执不写行。
func TestEnqueueHistoryRequestCompletion_空requestID(t *testing.T) {
	receipt, err := EnqueueHistoryRequestCompletion("s", "  ", "success")
	assert.NoError(t, err)
	assert.Nil(t, receipt)
}

// TestEnqueueHistoryRequestCompletion_心跳会话 前缀会话不入队。
func TestEnqueueHistoryRequestCompletion_心跳会话(t *testing.T) {
	receipt, err := EnqueueHistoryRequestCompletion("heartbeat_abc", "rid-3", "success")
	assert.NoError(t, err)
	assert.Nil(t, receipt)
}

// TestCollapseFileContentBlocks 对齐 Python collapse_file_content_blocks。
func TestCollapseFileContentBlocks(t *testing.T) {
	in := "前面\n<file-content path=\"a/b c.txt\">SECRET BODY\nline2</file-content>\n后面"
	got := CollapseFileContentBlocks(in)
	want := "前面\n@\"a/b c.txt\"\n后面"
	if got != want {
		t.Fatalf("got=%q want=%q", got, want)
	}
	if CollapseFileContentBlocks("普通文本") != "普通文本" {
		t.Fatal("无 file-content 文本不应改变")
	}
}

// TestSubagentHistoryDirName 合法 id 直用，非法 id 哈希为 sub_<16>。
func TestSubagentHistoryDirName(t *testing.T) {
	if got := SubagentHistoryDirName(" explore_1 "); got != "explore_1" {
		t.Fatalf("合法 id 应 trim 后直用，got=%q", got)
	}
	bad := SubagentHistoryDirName("../escape")
	if !strings.HasPrefix(bad, "sub_") || len(bad) != len("sub_")+16 {
		t.Fatalf("非法 id 应哈希为 sub_<16>, got=%q", bad)
	}
	if strings.Contains(bad, "/") || strings.Contains(bad, ".") {
		t.Fatalf("哈希结果不应含路径字符: %q", bad)
	}
	if bad != SubagentHistoryDirName("../escape") {
		t.Fatal("哈希应确定性")
	}
}

// TestHistoryExistsAndReadFor_JSONL与Legacy 覆盖主/子代理历史定位与 JSONL 解析。
func TestHistoryExistsAndReadFor_JSONL与Legacy(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	resetHistoryWorkspaceCache()
	t.Cleanup(resetHistoryWorkspaceCache)

	sid := "hist_read_sess"
	dir := filepath.Join(GetSessionsDir(), sid)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "subagents", "explore_1"), 0o755))
	jsonl := strings.Join([]string{
		`{"role":"user","content":"前\n<file-content path=\"x.md\">BODY</file-content>"}`,
		`not-json`,
		`{"role":"assistant","event_type":"chat.final","content":"回答"}`,
	}, "\n") + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "history.jsonl"), []byte(jsonl), 0o644))
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "subagents", "explore_1", "history.jsonl"),
		[]byte(`{"role":"user","content":"子代理问题"}`+"\n"), 0o644))

	if !HistoryExists(sid, "") {
		t.Fatal("主会话 JSONL 应存在")
	}
	if !HistoryExists(sid, "explore_1") {
		t.Fatal("子代理历史应存在")
	}
	if HistoryExists(sid, "missing_sub") {
		t.Fatal("不存在的子代理不应判定存在")
	}
	records, err := ReadHistoryRecordsFor(sid, "")
	require.NoError(t, err)
	require.Len(t, records, 2)
	content, _ := records[0]["content"].(string)
	if !strings.Contains(content, "@x.md") || strings.Contains(content, "BODY") {
		t.Fatalf("user file-content 应折叠为 @path: %q", content)
	}
	subRecords, err := ReadHistoryRecordsFor(sid, "explore_1")
	require.NoError(t, err)
	require.Len(t, subRecords, 1)
	if subRecords[0]["content"] != "子代理问题" {
		t.Fatalf("subRecords = %v", subRecords)
	}
	// legacy JSON 兼容
	legacySid := "hist_legacy_sess"
	legacyDir := filepath.Join(GetSessionsDir(), legacySid)
	require.NoError(t, os.MkdirAll(legacyDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(legacyDir, "history.json"),
		[]byte(`[{"role":"user","content":"legacy"}]`), 0o644))
	legacyRecords, err := ReadHistoryRecordsFor(legacySid, "")
	require.NoError(t, err)
	require.Len(t, legacyRecords, 1)
}

// TestRewriteHistoryRecords 验证覆盖写回全量记录（compact_partial_session up_to 使用）。
func TestRewriteHistoryRecords(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	resetHistoryWorkspaceCache()

	require.NoError(t, RewriteHistoryRecords("sess-rw", []map[string]any{
		{"id": "1", "role": "user", "content": "hi"},
	}))
	records, err := ReadHistoryRecords("sess-rw")
	require.NoError(t, err)
	require.Len(t, records, 1)
	assert.Equal(t, "1", records[0]["id"])

	// 覆盖写（旧记录被替换）
	require.NoError(t, RewriteHistoryRecords("sess-rw", []map[string]any{
		{"id": "2", "role": "assistant", "content": "ok"},
		{"id": "3", "role": "assistant", "content": "tail"},
	}))
	records, err = ReadHistoryRecords("sess-rw")
	require.NoError(t, err)
	require.Len(t, records, 2)
	assert.Equal(t, "2", records[0]["id"])
	assert.Equal(t, "tail", records[1]["content"])

	// 空记录覆写
	require.NoError(t, RewriteHistoryRecords("sess-rw", []map[string]any{}))
	records, err = ReadHistoryRecords("sess-rw")
	require.NoError(t, err)
	assert.Len(t, records, 0)
}
