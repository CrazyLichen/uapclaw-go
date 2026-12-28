package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ──────────────────────────── 枚举 ────────────────────────────

// ──────────────────────────── 常量 ────────────────────────────

// ──────────────────────────── 全局变量 ────────────────────────────

// ──────────────────────────── 导出函数 ────────────────────────────

// ──────────────────────────── 非导出函数 ────────────────────────────

// TestIsRestorableHistoryRecord 验证可恢复历史记录判断逻辑，对齐 Python _is_restorable_history_record。
func TestIsRestorableHistoryRecord(t *testing.T) {
	tests := []struct {
		name   string
		record map[string]any
		want   bool
	}{
		{
			name:   "user 有内容",
			record: map[string]any{"role": "user", "content": "hello"},
			want:   true,
		},
		{
			name:   "user 无内容",
			record: map[string]any{"role": "user", "content": ""},
			want:   false,
		},
		{
			name:   "user 内容仅空白",
			record: map[string]any{"role": "user", "content": "  "},
			want:   false,
		},
		{
			name:   "assistant 有可恢复 event_type",
			record: map[string]any{"role": "assistant", "event_type": "chat.final", "content": "done"},
			want:   true,
		},
		{
			name:   "assistant 有不可恢复 event_type",
			record: map[string]any{"role": "assistant", "event_type": "chat.thinking", "content": "..."},
			want:   false,
		},
		{
			name:   "assistant 无 event_type 有内容",
			record: map[string]any{"role": "assistant", "content": "response"},
			want:   true,
		},
		{
			name:   "assistant 无 event_type 无内容",
			record: map[string]any{"role": "assistant", "content": ""},
			want:   false,
		},
		{
			name:   "tool_call 可恢复",
			record: map[string]any{"event_type": "chat.tool_call"},
			want:   true,
		},
		{
			name:   "compact_boundary 可恢复",
			record: map[string]any{"event_type": "context.compact_boundary"},
			want:   true,
		},
		{
			name:   "空记录",
			record: map[string]any{},
			want:   false,
		},
		{
			name:   "user 仅媒体也算可恢复",
			record: map[string]any{"role": "user", "content": "", "media_items": []any{map[string]any{"url": "x"}}},
			want:   true,
		},
		{
			name:   "user 上传图片文件也算可恢复",
			record: map[string]any{"role": "user", "content": "", "files": map[string]any{"uploaded_images": []any{"a.png"}}},
			want:   true,
		},
		{
			name:   "user team 模式非 web/tui 渠道过滤",
			record: map[string]any{"role": "user", "content": "hi", "mode": "team.work.normal", "channel_id": "acp"},
			want:   false,
		},
		{
			name:   "user team 模式 web 渠道保留",
			record: map[string]any{"role": "user", "content": "hi", "mode": "team.work.normal", "channel_id": "web"},
			want:   true,
		},
		{
			name:   "assistant chat.error 可恢复",
			record: map[string]any{"role": "assistant", "event_type": "chat.error", "content": "boom"},
			want:   true,
		},
		{
			name:   "assistant context.usage 可恢复",
			record: map[string]any{"role": "assistant", "event_type": "context.usage"},
			want:   true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := isRestorableHistoryRecord(tt.record)
			if got != tt.want {
				t.Errorf("isRestorableHistoryRecord() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestHandleHistoryGet_无SessionID 验证 history.get 无 session_id 时返回 ok=false + 协议错误串。
func TestHandleHistoryGet_无SessionID(t *testing.T) {
	s, _ := newTestServer(t)
	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodHistoryGet, json.RawMessage(`{}`))

	resp, err := s.handleHistoryGet(context.Background(), req)
	if err != nil {
		t.Fatalf("handleHistoryGet 返回错误: %v", err)
	}
	if resp.OK {
		t.Error("resp.OK 应为 false（对齐 Python data=None 分支）")
	}
	if resp.Payload["error"] != historyNotFoundError {
		t.Errorf("payload.error = %v, want %q", resp.Payload["error"], historyNotFoundError)
	}
}

// TestHandleHistoryGet_不存在的Session 验证不存在的 session 返回 ok=false + 协议错误串。
func TestHandleHistoryGet_不存在的Session(t *testing.T) {
	s, _ := newTestServer(t)
	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodHistoryGet,
		json.RawMessage(`{"session_id": "nonexistent-session"}`))

	resp, err := s.handleHistoryGet(context.Background(), req)
	if err != nil {
		t.Fatalf("handleHistoryGet 返回错误: %v", err)
	}
	if resp.OK {
		t.Error("resp.OK 应为 false")
	}
	if resp.Payload["error"] != "invalid page_idx or session history not found" {
		t.Errorf("payload.error = %v", resp.Payload["error"])
	}
}

// setupHistoryTest 设置历史测试环境：创建临时目录、会话目录、写入 history.json，重置路径缓存。
// race 防护：前序测试（如 TestAgentServer_ConsumeEnvelope）可能已启动包级
// historyWorker 协程在后台消费队列，其 writeHistoryItem → historyFilePath →
// AgentSessionsDir 会读 path 包全局缓存。ResetCache 写同一缓存前必须先
// FlushHistoryQueue 排空 + ResetHistoryWorker 终止 worker（对齐
// path.ResetCache 文档契约与 handle_session_test.go cleanup 先例），
// 否则 -race 下报 data race。
func setupHistoryTest(t *testing.T, sessionID string, history []any) string {
	t.Helper()
	tmpDir := t.TempDir()
	sessionsDir := filepath.Join(tmpDir, "agent", "sessions")
	sessionDir := filepath.Join(sessionsDir, sessionID)
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatalf("创建会话目录失败: %v", err)
	}

	historyJSON, _ := json.Marshal(history)
	if err := os.WriteFile(filepath.Join(sessionDir, "history.json"), historyJSON, 0o644); err != nil {
		t.Fatalf("写入 history.json 失败: %v", err)
	}

	// 设置 UAPCLAW_DATA_DIR 并重置路径缓存（对齐 Python: set_user_workspace_dir）
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	// 先排空两个异步队列再重置路径缓存（防 race）：history worker 与 metadata worker
	// 都会在后台读 path 包的全局缓存，而 ResetCache 非并发安全。
	// 本包其它用例跑真实消息流程会拉起 metadata worker，队列里可能留残留项，
	// 不排空就会与 ResetCache 撞车（CI run 41509845639 报 DATA RACE：
	// path.ResetCache 写 vs metadataWriteWorker→AgentSessionsDir 读）。
	session.FlushMetadataQueue(5.0)
	session.FlushHistoryQueue(5.0)
	session.ResetHistoryWorker()
	path.ResetCache()

	return tmpDir
}

// TestHandleHistoryGet_有历史数据 验证 history.get 正确过滤、倒序、分页。
func TestHandleHistoryGet_有历史数据(t *testing.T) {
	// 构造 history.json：包含可恢复和不可恢复记录
	history := []any{
		map[string]any{"role": "user", "content": "hello"},
		map[string]any{"role": "assistant", "event_type": "chat.thinking", "content": "..."}, // 不可恢复
		map[string]any{"role": "assistant", "event_type": "chat.final", "content": "hi there"},
		map[string]any{"role": "user", "content": "how are you"},
		map[string]any{"role": "assistant", "event_type": "chat.final", "content": "fine"},
	}
	setupHistoryTest(t, "test-session", history)

	data := getConversationHistory("test-session", 1, "")
	if data == nil {
		t.Fatal("getConversationHistory 应返回数据，不应为 nil")
	}

	messages, _ := data["messages"].([]map[string]any)
	totalPages, _ := data["total_pages"].(int)
	pageIdx, _ := data["page_idx"].(int)

	// 可恢复记录：user(hello), chat.final(hi there), user(how are you), chat.final(fine) = 4 条
	// 倒序后：chat.final(fine), user(how are you), chat.final(hi there), user(hello)
	if len(messages) != 4 {
		t.Errorf("messages 长度应为 4, 实际: %d", len(messages))
	}
	if totalPages != 1 {
		t.Errorf("total_pages 应为 1, 实际: %d", totalPages)
	}
	if pageIdx != 1 {
		t.Errorf("page_idx 应为 1, 实际: %d", pageIdx)
	}

	// 验证倒序：第一条应为最后一条可恢复记录
	if len(messages) > 0 {
		firstMsg := messages[0]
		if content, _ := firstMsg["content"].(string); content != "fine" {
			t.Errorf("第一条消息 content 应为 'fine', 实际: %s", content)
		}
	}
}

// TestHandleHistoryGet_分页 验证分页逻辑，对齐 Python _HISTORY_PAGE_SIZE=50。
func TestHandleHistoryGet_分页(t *testing.T) {
	// 构造 120 条可恢复记录
	history := make([]any, 120)
	for i := 0; i < 120; i++ {
		history[i] = map[string]any{"role": "user", "content": "msg"}
	}
	setupHistoryTest(t, "page-session", history)

	// page_idx=1，应返回 50 条
	data := getConversationHistory("page-session", 1, "")
	if data == nil {
		t.Fatal("page 1 应返回数据")
	}
	messages, _ := data["messages"].([]map[string]any)
	totalPages, _ := data["total_pages"].(int)
	if len(messages) != 50 {
		t.Errorf("page 1 messages 长度应为 50, 实际: %d", len(messages))
	}
	// 页数推导：total_pages = ceil(120/50) = 3
	if totalPages != 3 {
		t.Errorf("total_pages 应为 3, 实际: %d", totalPages)
	}

	// page_idx=2，应返回 50 条
	data2 := getConversationHistory("page-session", 2, "")
	if data2 == nil {
		t.Fatal("page 2 应返回数据")
	}
	messages2, _ := data2["messages"].([]map[string]any)
	if len(messages2) != 50 {
		t.Errorf("page 2 messages 长度应为 50, 实际: %d", len(messages2))
	}

	// page_idx=3，应返回 20 条
	data3 := getConversationHistory("page-session", 3, "")
	if data3 == nil {
		t.Fatal("page 3 应返回数据")
	}
	messages3, _ := data3["messages"].([]map[string]any)
	if len(messages3) != 20 {
		t.Errorf("page 3 messages 长度应为 20, 实际: %d", len(messages3))
	}

	// page_idx=4，超过 total_pages，应返回 nil
	if data4 := getConversationHistory("page-session", 4, ""); data4 != nil {
		t.Error("page 4 超过 total_pages，应返回 nil")
	}
}

// TestHandleHistoryGetStream_基本 验证流式版本返回正确 chunk 序列。
func TestHandleHistoryGetStream_基本(t *testing.T) {
	s, _ := newTestServer(t)

	// 无 session_id，应返回错误 chunk
	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodHistoryGet, json.RawMessage(`{}`))

	chunks, err := s.handleHistoryGetStream(context.Background(), req)
	if err != nil {
		t.Fatalf("handleHistoryGetStream 返回错误: %v", err)
	}
	if len(chunks) != 1 {
		t.Fatalf("应返回 1 个错误 chunk, 实际: %d", len(chunks))
	}
	if !chunks[0].IsComplete {
		t.Error("错误 chunk 的 IsComplete 应为 true")
	}
	eventType, _ := chunks[0].Payload["event_type"].(string)
	if eventType != "chat.error" {
		t.Errorf("错误 chunk event_type 应为 chat.error, 实际: %s", eventType)
	}
}

// TestHandleHistoryGetStream_错误文案是英文协议串 锁定 chat.error 的 error 文案。
// 前端 useWebSocket.ts:1566 用 includes('invalid page_idx or session history not found')
// 把「新会话尚无历史」当正常态静默吞掉；文案一旦被本地化（历史事故：曾译成
// "获取历史记录失败：参数无效或会话不存在"），白名单失配，界面就会把正常态
// 渲染成红色错误。这里刻意断言字面英文而非 historyNotFoundError 常量，
// 确保「常量被改名/改值」同样会被测出来。
func TestHandleHistoryGetStream_错误文案是英文协议串(t *testing.T) {
	s, _ := newTestServer(t)

	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodHistoryGet,
		json.RawMessage(`{"session_id":"sess_not_exist","page_idx":1}`))

	chunks, err := s.handleHistoryGetStream(context.Background(), req)
	if err != nil {
		t.Fatalf("handleHistoryGetStream 返回错误: %v", err)
	}
	if len(chunks) != 1 {
		t.Fatalf("应返回 1 个错误 chunk, 实际: %d", len(chunks))
	}
	got, _ := chunks[0].Payload["error"].(string)
	const want = "invalid page_idx or session history not found"
	if got != want {
		t.Errorf("chat.error 文案必须与 Python 逐字一致（前端按此串白名单过滤）:\n got=%q\nwant=%q", got, want)
	}
}

// TestGetConversationHistory_参数校验 验证参数校验逻辑，对齐 Python get_conversation_history。
func TestGetConversationHistory_参数校验(t *testing.T) {
	// 空 session_id
	if data := getConversationHistory("", 1, ""); data != nil {
		t.Error("空 session_id 应返回 nil")
	}
	// 仅空白 session_id
	if data := getConversationHistory("   ", 1, ""); data != nil {
		t.Error("仅空白 session_id 应返回 nil")
	}
	// page_idx <= 0 边界（无效页码）
	if data := getConversationHistory("some-session", 0, ""); data != nil {
		t.Error("page_idx=0 应返回 nil")
	}
	if data := getConversationHistory("some-session", -1, ""); data != nil {
		t.Error("page_idx=-1 应返回 nil")
	}
}
