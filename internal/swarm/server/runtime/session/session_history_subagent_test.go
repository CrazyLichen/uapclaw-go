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
)

// ──────────────────────────── 非导出函数 ────────────────────────────

// setupSubagentHistoryEnv 隔离数据目录与全局异步队列。
func setupSubagentHistoryEnv(t *testing.T) string {
	t.Helper()
	// 先排空旧目录下的残留写入，再切换数据根
	ResetDrainedQueues()
	tmpDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	resetHistoryWorkspaceCache()
	ClearAllSessionMetadataCache()
	t.Cleanup(func() {
		FlushHistoryQueue(5.0)
		FlushMetadataQueue(5.0)
		ClearAllSessionMetadataCache()
	})
	return tmpDir
}

// readHistoryJSONLFileForTest 读取 JSONL 文件每条记录。
func readHistoryJSONLFileForTest(t *testing.T, path string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	records := make([]map[string]any, 0)
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var item map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &item))
		records = append(records, item)
	}
	return records
}

// ──────────────────────────── 测试 ────────────────────────────

// TestSubagentHistory_JSONL分桶写入与元数据联动 验证子代理记录写入 subagents/<id>/history.jsonl，
// item 含 subagent_id/字段，父会话元数据 message_count +1 且不被 mode=subagent 覆盖。
func TestSubagentHistory_JSONL分桶写入与元数据联动(t *testing.T) {
	tmpDir := setupSubagentHistoryEnv(t)
	parentID := "sess-sub-append"
	subID := "explore_1"

	extra := map[string]any{"parent_session_id": parentID, "nested": map[string]any{"k": "v"}}
	AppendSubagentHistoryRecord(parentID, subID, "req-sub-1", "subagent", "assistant",
		"子代理输出", 100.5, "chat.final", extra, nil, "subagent")
	require.True(t, FlushHistoryQueue(5.0))
	require.True(t, FlushMetadataQueue(5.0))

	path := filepath.Join(tmpDir, "agent", "sessions", parentID, "subagents",
		SubagentHistoryDirName(subID), "history.jsonl")
	records := readHistoryJSONLFileForTest(t, path)
	require.Len(t, records, 1)
	rec := records[0]
	assert.Equal(t, "req-sub-1:assistant", rec["id"])
	assert.Equal(t, "assistant", rec["role"])
	assert.Equal(t, "req-sub-1", rec["request_id"])
	assert.Equal(t, "subagent", rec["channel_id"])
	assert.Equal(t, subID, rec["subagent_id"])
	assert.Equal(t, "chat.final", rec["event_type"])
	assert.Equal(t, "subagent", rec["mode"])
	assert.Equal(t, "子代理输出", rec["content"])
	assert.Equal(t, 100.5, rec["timestamp"])
	assert.Equal(t, parentID, rec["parent_session_id"])
	nested, ok := rec["nested"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "v", nested["k"])

	meta := GetSessionMetadata(parentID)
	require.NotNil(t, meta)
	assert.Equal(t, 1, meta["message_count"])
	assert.NotEqual(t, "subagent", meta["mode"], "子代理记录不得覆盖父会话 route mode")
	_, hasDelivery := meta["delivery_context"]
	assert.False(t, hasDelivery, "子代理路径不得更新父会话 delivery context")
}

// TestSubagentHistory_legacyJSON存在时兼容写入 验证 legacy history.json 存在时读改写追加。
func TestSubagentHistory_legacyJSON存在时兼容写入(t *testing.T) {
	tmpDir := setupSubagentHistoryEnv(t)
	parentID := "sess-sub-legacy"
	subID := "legacy_sub"
	legacyPath := filepath.Join(tmpDir, "agent", "sessions", parentID, "subagents",
		SubagentHistoryDirName(subID), "history.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(legacyPath), 0o755))
	initial := []map[string]any{{"id": "old:user", "role": "user", "content": "旧记录"}}
	data, err := json.Marshal(initial)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(legacyPath, data, 0o644))

	AppendSubagentHistoryRecord(parentID, subID, "req-legacy-2", "subagent", "assistant",
		"新记录", 200.0, "chat.subtask_update", map[string]any{"description": "desc"}, nil, "subagent")
	require.True(t, FlushHistoryQueue(5.0))

	records, err := readHistoryFileCompat(legacyPath)
	require.NoError(t, err)
	require.Len(t, records, 2)
	assert.Equal(t, "旧记录", records[0]["content"])
	assert.Equal(t, "新记录", records[1]["content"])
	assert.Equal(t, subID, records[1]["subagent_id"])
	jsonlPath := filepath.Join(filepath.Dir(legacyPath), jsonlHistoryFileName)
	_, statErr := os.Stat(jsonlPath)
	assert.True(t, os.IsNotExist(statErr), "legacy 存在时不应生成 history.jsonl")
}

// TestSubagentHistory_eventType与role规则 验证 design.* 事件类型保留，普通 user 不带 event_type。
func TestSubagentHistory_eventType与role规则(t *testing.T) {
	tmpDir := setupSubagentHistoryEnv(t)
	parentID := "sess-sub-role"
	subID := "role_sub"

	AppendSubagentHistoryRecord(parentID, subID, "r1", "subagent", "user",
		"用户问题", 1.0, "chat.final", nil, nil, "subagent")
	AppendSubagentHistoryRecord(parentID, subID, "r2", "subagent", "assistant",
		"设计事件", 2.0, "design.preview", nil, nil, "subagent")
	require.True(t, FlushHistoryQueue(5.0))

	path := filepath.Join(tmpDir, "agent", "sessions", parentID, "subagents",
		SubagentHistoryDirName(subID), "history.jsonl")
	records := readHistoryJSONLFileForTest(t, path)
	require.Len(t, records, 2)
	assert.Equal(t, "r1:user", records[0]["id"])
	_, hasEventType := records[0]["event_type"]
	assert.False(t, hasEventType, "user 记录不写 event_type")
	assert.Equal(t, "design.preview", records[1]["event_type"])
}

// TestSubagentHistory_空壳与ephemeral跳过 验证空 assistant 壳不落盘，探活会话跳过。
func TestSubagentHistory_空壳与ephemeral跳过(t *testing.T) {
	tmpDir := setupSubagentHistoryEnv(t)
	parentID := "sess-sub-skip"
	AppendSubagentHistoryRecord(parentID, "sub_skip", "r1", "subagent", "assistant",
		"", 1.0, "chat.final", nil, nil, "subagent")
	AppendSubagentHistoryRecord("health_check_1", "sub_hc", "r2", "subagent", "assistant",
		"探活", 1.0, "chat.final", nil, nil, "subagent")
	AppendSubagentHistoryRecord("heartbeat_2", "sub_hb", "r3", "subagent", "assistant",
		"心跳", 1.0, "chat.final", nil, nil, "subagent")
	require.True(t, FlushHistoryQueue(5.0))

	_, err := os.Stat(filepath.Join(tmpDir, "agent", "sessions", parentID))
	assert.True(t, os.IsNotExist(err), "空壳 assistant 不应创建分桶文件")
	_, err = os.Stat(filepath.Join(tmpDir, "agent", "sessions", "health_check_1"))
	assert.True(t, os.IsNotExist(err), "health_check_ 会话应跳过")
	_, err = os.Stat(filepath.Join(tmpDir, "agent", "sessions", "heartbeat_2"))
	assert.True(t, os.IsNotExist(err), "heartbeat_ 会话应跳过")
}

// TestHasPersistableAssistantPayload 表驱动验证持久化过滤规则。
func TestHasPersistableAssistantPayload(t *testing.T) {
	cases := []struct {
		name      string
		content   string
		eventType string
		extra     map[string]any
		want      bool
	}{
		{"普通正文", "回答", "chat.final", nil, true},
		{"探测token", "HEALTH_CHECK_OK", "chat.final", nil, false},
		{"心跳token", "HEARTBEAT_OK", "", nil, false},
		{"空chat壳", "", "chat.final", nil, false},
		{"reasoning保留", "", "chat.reasoning", map[string]any{"reasoning_content": "想"}, true},
		{"context.usage有效", "", "context.usage", map[string]any{"context_window": map[string]any{}, "parts": map[string]any{}}, true},
		{"context.usage无效", "", "context.usage", map[string]any{"context_window": map[string]any{}}, false},
		{"usage_summary非空", "", "chat.usage_summary", map[string]any{"usage": map[string]any{"a": 1}}, true},
		{"usage_summary空", "", "chat.usage_summary", map[string]any{"usage": map[string]any{}}, false},
		{"chat.file有文件", "", "chat.file", map[string]any{"files": []any{"a"}}, true},
		{"chat.tool_call有载荷", "", "chat.tool_call", map[string]any{"tool_call": map[string]any{"name": "x"}}, true},
		{"chat.tool_call空", "", "chat.tool_call", map[string]any{"tool_call": map[string]any{}}, false},
		{"error保留", "", "chat.error", map[string]any{"error": "boom"}, true},
		{"subagent_activity dict", "", "chat.subagent_activity", map[string]any{"subagent_activity": map[string]any{"subagent_id": "s"}}, true},
		{"subagent_activity 非dict", "", "chat.subagent_activity", map[string]any{"subagent_activity": "x"}, false},
		{"subtask_update subagent_id", "", "chat.subtask_update", map[string]any{"subagent_id": "s"}, true},
		{"subtask_update subagentId", "", "chat.subtask_update", map[string]any{"subagentId": "s"}, true},
		{"subtask_update description", "", "chat.subtask_update", map[string]any{"description": "d"}, true},
		{"subtask_update 空", "", "chat.subtask_update", map[string]any{"description": " "}, false},
		{"ask_user_question 非空", "", "chat.ask_user_question", map[string]any{"questions": []any{"q"}}, true},
		{"ask_user_question 空", "", "chat.ask_user_question", map[string]any{"questions": []any{}}, false},
		{"ask_user_answer 非空", "", "chat.ask_user_answer", map[string]any{"answers": []any{"a"}}, true},
		{"llm_call_start prompt", "", "chat.llm_call_start", map[string]any{"prompt": "p"}, true},
		{"usage_metadata", "", "chat.usage_metadata", map[string]any{"metadata": map[string]any{"a": 1}}, true},
		{"llm_call_end", "", "chat.llm_call_end", nil, true},
		{"team事件有载荷", "", "team.message", map[string]any{"a": 1}, true},
		{"team事件空", "", "team.message", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := HasPersistableAssistantPayload(tc.content, tc.eventType, tc.extra)
			assert.Equal(t, tc.want, got)
		})
	}
}

// TestHasPersistableAssistantPayload_tool_result结构校验 覆盖 tool_result 结构性校验分支。
func TestHasPersistableAssistantPayload_tool_result结构校验(t *testing.T) {
	cases := []struct {
		name string
		in   map[string]any
		want bool
	}{
		{"flat_ok", map[string]any{"tool_call_id": "c1", "result": "ok"}, true},
		{"flat_missing_id", map[string]any{"result": "ok"}, false},
		{"flat_blank_id", map[string]any{"tool_call_id": " ", "result": "ok"}, false},
		{"flat_no_terminal", map[string]any{"tool_call_id": "c1"}, false},
		{"nested_ok", map[string]any{
			"tool_call_id": "c1",
			"tool_result":  map[string]any{"tool_call_id": "c1", "status": "done"},
		}, true},
		{"nested_id_mismatch", map[string]any{
			"tool_call_id": "c1",
			"tool_result":  map[string]any{"tool_call_id": "c2", "result": "ok"},
		}, false},
		{"nested_wrong_type", map[string]any{
			"tool_call_id": "c1",
			"tool_result":  "oops",
		}, false},
		{"nested_incomplete", map[string]any{
			"tool_call_id": "c1",
			"tool_result":  map[string]any{"tool_call_id": "c1"},
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := HasPersistableAssistantPayload("", "chat.tool_result", tc.in)
			assert.Equal(t, tc.want, got)
		})
	}
}

// TestListSessionSubagentIDs 验证从记录 subagent_id / subagent_activity.subagent_id / 目录名三来源发现并去重保序。
func TestListSessionSubagentIDs(t *testing.T) {
	tmpDir := setupSubagentHistoryEnv(t)
	parentID := "sess-list-sub"
	root := filepath.Join(tmpDir, "agent", "sessions", parentID)

	// 来源1：记录 subagent_id
	dirA := filepath.Join(root, "subagents", "a_bucket")
	require.NoError(t, os.MkdirAll(dirA, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dirA, "history.jsonl"),
		[]byte(`{"role":"assistant","subagent_id":"real_a","content":"x"}`+"\n"), 0o644))
	// 来源2：子代理活动嵌套 subagent_id
	dirB := filepath.Join(root, "subagents", "b_bucket")
	require.NoError(t, os.MkdirAll(dirB, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dirB, "history.jsonl"),
		[]byte(`{"role":"assistant","subagent_activity":{"subagent_id":"real_b"},"content":"x"}`+"\n"), 0o644))
	// 来源3：目录名本身合法（空桶）
	dirC := filepath.Join(root, "subagents", "valid_dir_c")
	require.NoError(t, os.MkdirAll(dirC, 0o755))
	// legacy history.json 也参与扫描
	dirD := filepath.Join(root, "subagents", "d_bucket")
	require.NoError(t, os.MkdirAll(dirD, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dirD, "history.json"),
		[]byte(`[{"role":"assistant","subagent_id":"real_d","content":"x"}]`), 0o644))
	// 重复 id 去重
	dirE := filepath.Join(root, "subagents", "e_bucket")
	require.NoError(t, os.MkdirAll(dirE, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dirE, "history.jsonl"),
		[]byte(`{"role":"assistant","subagent_id":"real_a","content":"x"}`+"\n"), 0o644))
	// 隐藏目录与非目录跳过
	require.NoError(t, os.MkdirAll(filepath.Join(root, "subagents", ".hidden"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "subagents", "not_dir.txt"), []byte("x"), 0o644))

	got := ListSessionSubagentIDs(parentID)
	assert.Equal(t, []string{"real_a", "real_b", "real_d", "valid_dir_c"}, got)

	// 目录缺失返回 nil
	assert.Nil(t, ListSessionSubagentIDs("missing-session"))
	// 非法 session id 返回 nil
	assert.Nil(t, ListSessionSubagentIDs("../escape"))
}

// TestSubagentHistory_非流式元数据时间戳 验证 user 记录刷新 last_user_message_at。
func TestSubagentHistory_user记录刷新last_user_message_at(t *testing.T) {
	setupSubagentHistoryEnv(t)
	parentID := "sess-sub-lastuser"
	AppendHistoryRecord(parentID, "r-u", "web", "user", "你好", 1234.5, "", nil, nil, "agent")
	require.True(t, FlushHistoryQueue(5.0))
	require.True(t, FlushMetadataQueue(5.0))
	meta := GetSessionMetadata(parentID)
	require.NotNil(t, meta)
	assert.Equal(t, 1234.5, meta["last_user_message_at"])
	_ = time.Now()
}
