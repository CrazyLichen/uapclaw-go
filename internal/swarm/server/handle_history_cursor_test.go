package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// history cursor 协议流式响应单测（对齐 _handle_history_get_stream cursor 分支）。

// writeHistoryJSONL 直写会话 history.jsonl。
func writeHistoryJSONL(t *testing.T, tmpDir, sessionID string, records []map[string]any) {
	t.Helper()
	dir := filepath.Join(tmpDir, "agent", "sessions", sessionID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("建目录失败: %v", err)
	}
	var body []byte
	for _, r := range records {
		line, _ := json.Marshal(r)
		body = append(body, append(line, '\n')...)
	}
	if err := os.WriteFile(filepath.Join(dir, "history.jsonl"), body, 0o644); err != nil {
		t.Fatalf("写 history.jsonl 失败: %v", err)
	}
}

// TestHistoryGetStreamCursor_全字段帧 cursor 请求 → 每帧带顶层 session_id/游标元数据。
func TestHistoryGetStreamCursor_全字段帧(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	pathutil.ResetCache()
	t.Cleanup(pathutil.ResetCache)
	writeHistoryJSONL(t, tmpDir, "cur_his", []map[string]any{
		{"role": "user", "content": "m1"},
		{"role": "user", "content": "m2"},
	})
	s, _ := newTestServer(t)

	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodHistoryGet,
		json.RawMessage(`{"session_id":"cur_his","cursor":null,"limit":1}`))
	req.IsStream = true
	chunks, err := s.handleHistoryGetStream(t.Context(), req)
	if err != nil {
		t.Fatalf("不应返回 error: %v", err)
	}
	// 1 条消息帧 + 首屏 todo.updated 快照 + done 帧（limit=1 → has_more）
	if len(chunks) != 3 {
		t.Fatalf("应 3 个 chunk（1 消息 + todo.updated + done），实际 %d", len(chunks))
	}
	if chunks[1].Payload["event_type"] != "todo.updated" {
		t.Fatalf("第二帧应为 todo.updated 快照，实际 %v", chunks[1].Payload)
	}
	msgPayload := chunks[0].Payload
	if msgPayload["session_id"] != "cur_his" {
		t.Errorf("消息帧顶层应有 session_id（前端过滤依赖），实际 %v", msgPayload["session_id"])
	}
	if hasMore, _ := msgPayload["has_more"].(bool); !hasMore {
		t.Errorf("has_more 应为 true，实际 %v", msgPayload["has_more"])
	}
	if msgPayload["next_cursor"] == nil || msgPayload["next_cursor"] == "" {
		t.Errorf("有更多页应返回非空 next_cursor，实际 %v", msgPayload["next_cursor"])
	}
	if msgPayload["cursor"] != nil {
		t.Errorf("首页请求 cursor=null 应透传 null，实际 %v", msgPayload["cursor"])
	}

	// done 帧：status=done + 游标元数据
	donePayload := chunks[2].Payload
	if donePayload["status"] != "done" {
		t.Errorf("终止帧 status 应为 done，实际 %v", donePayload["status"])
	}
	if hasMore, _ := donePayload["has_more"].(bool); !hasMore {
		t.Error("done 帧也应携带 has_more")
	}

	// 翻页：next_cursor 回填请求 → 无更多
	nextCursor, _ := msgPayload["next_cursor"].(string)
	req2 := schema.NewAgentRequest("req-2", "web", schema.ReqMethodHistoryGet,
		json.RawMessage(`{"session_id":"cur_his","cursor":"`+nextCursor+`","limit":1}`))
	req2.IsStream = true
	chunks2, err := s.handleHistoryGetStream(t.Context(), req2)
	if err != nil {
		t.Fatalf("翻页不应失败: %v", err)
	}
	if chunks2[0].Payload["cursor"] != nextCursor {
		t.Errorf("翻页帧 cursor 应回填请求游标，实际 %v", chunks2[0].Payload["cursor"])
	}
	for _, chunk := range chunks2 {
		if chunk.Payload["event_type"] == "todo.updated" {
			t.Error("cursor 翻页不应重复推送 todo.updated 快照")
		}
	}
	done2 := chunks2[len(chunks2)-1].Payload
	if hasMore, _ := done2["has_more"].(bool); hasMore {
		t.Error("末页 has_more 应为 false")
	}
	if nc, exists := done2["next_cursor"]; exists && nc != nil {
		t.Errorf("无更多页 next_cursor 应为 null，实际 %v", nc)
	}
}

// TestHistoryGetStreamCursor_仅limit按cursor协议 仅带 limit、无 cursor/page_idx → cursor 首页。
func TestHistoryGetStreamCursor_仅limit按cursor协议(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	pathutil.ResetCache()
	t.Cleanup(pathutil.ResetCache)
	writeHistoryJSONL(t, tmpDir, "limit_only", []map[string]any{
		{"role": "user", "content": "m1"},
		{"role": "user", "content": "m2"},
	})
	s, _ := newTestServer(t)

	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodHistoryGet,
		json.RawMessage(`{"session_id":"limit_only","limit":1}`))
	req.IsStream = true
	chunks, err := s.handleHistoryGetStream(t.Context(), req)
	if err != nil {
		t.Fatalf("不应返回 error: %v", err)
	}
	if len(chunks) != 3 {
		t.Fatalf("应 3 个 chunk（1 消息 + todo.updated + done），实际 %d", len(chunks))
	}
	msg := chunks[0].Payload
	if msg["cursor"] != nil || msg["page_idx"] != nil || msg["total_pages"] != nil {
		t.Fatalf("limit-only 应走 cursor 协议并返回 null 分页元数据，实际 %v", msg)
	}
	if hasMore, _ := msg["has_more"].(bool); !hasMore {
		t.Error("limit=1 且共 2 条消息时 has_more 应为 true")
	}
	if chunks[1].Payload["event_type"] != "todo.updated" {
		t.Fatalf("cursor 首页第二帧应为 todo.updated，实际 %v", chunks[1].Payload)
	}
}

// TestHistoryGetStreamCursor_PageIdx与Limit共存仍走page协议 page_idx 存在时优先旧分页协议。
func TestHistoryGetStreamCursor_PageIdx与Limit共存仍走page协议(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	pathutil.ResetCache()
	t.Cleanup(pathutil.ResetCache)
	writeHistoryJSONL(t, tmpDir, "page_and_limit", []map[string]any{
		{"role": "user", "content": "m1"},
	})
	s, _ := newTestServer(t)

	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodHistoryGet,
		json.RawMessage(`{"session_id":"page_and_limit","page_idx":1,"limit":1}`))
	req.IsStream = true
	chunks, err := s.handleHistoryGetStream(t.Context(), req)
	if err != nil {
		t.Fatalf("不应返回 error: %v", err)
	}
	if len(chunks) != 3 {
		t.Fatalf("应 3 个 chunk（1 消息 + todo.updated + done），实际 %d", len(chunks))
	}
	msg := chunks[0].Payload
	if msg["page_idx"] != 1 || msg["total_pages"] != 1 {
		t.Fatalf("page_idx 存在时应走 page 协议，实际 %v", msg)
	}
	if msg["has_more"] != false {
		t.Fatalf("page 协议 has_more 应为 false，实际 %v", msg["has_more"])
	}
}

// TestHistoryGetStreamCursor_非法游标 畸形游标 → status:error + INVALID_HISTORY_CURSOR。
func TestHistoryGetStreamCursor_非法游标(t *testing.T) {
	s, _ := newTestServer(t)
	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodHistoryGet,
		json.RawMessage(`{"session_id":"cur_his","cursor":"%%%bad%%%","limit":10}`))
	req.IsStream = true
	chunks, err := s.handleHistoryGetStream(t.Context(), req)
	if err != nil {
		t.Fatalf("不应返回 error: %v", err)
	}
	if len(chunks) != 1 {
		t.Fatalf("错误应为单终止帧，实际 %d", len(chunks))
	}
	payload := chunks[0].Payload
	if payload["status"] != "error" {
		t.Errorf("status 应为 error，实际 %v", payload["status"])
	}
	if payload["code"] != "INVALID_HISTORY_CURSOR" {
		t.Errorf("code 应为 INVALID_HISTORY_CURSOR，实际 %v", payload["code"])
	}
	if payload["session_id"] != "cur_his" {
		t.Errorf("错误帧也应带顶层 session_id，实际 %v", payload["session_id"])
	}
}
