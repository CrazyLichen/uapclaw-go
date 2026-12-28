package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// prepareT24DataDir 隔离数据目录并重置路径缓存（含异步队列排空防 race）。
func prepareT24DataDir(t *testing.T) string {
	t.Helper()
	tmpDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	session.FlushMetadataQueue(5.0)
	session.FlushHistoryQueue(5.0)
	session.ResetHistoryWorker()
	pathutil.ResetCache()
	t.Cleanup(func() {
		pathutil.ResetCache()
	})
	return tmpDir
}

func writeT24JSONL(t *testing.T, path string, records []map[string]any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	var sb strings.Builder
	for _, rec := range records {
		line, err := json.Marshal(rec)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		sb.Write(line)
		sb.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(sb.String()), 0o644); err != nil {
		t.Fatalf("write jsonl: %v", err)
	}
}

func historyPayloadFrames(chunks []*schema.AgentResponseChunk) []map[string]any {
	out := make([]map[string]any, 0)
	for _, c := range chunks {
		if c == nil || c.Payload == nil {
			continue
		}
		if c.Payload["event_type"] == "history.message" {
			out = append(out, c.Payload)
		}
	}
	return out
}

// TestT24_子代理历史读取与非流式裁剪 覆盖 subagent 读取、缺失子代理空页、sanitize 与非流式 ok。
func TestT24_子代理历史读取与非流式裁剪(t *testing.T) {
	tmpDir := prepareT24DataDir(t)
	sid := "t24_sub_sess"
	sessionsDir := filepath.Join(tmpDir, "agent", "sessions")
	writeT24JSONL(t, filepath.Join(sessionsDir, sid, "history.jsonl"), []map[string]any{
		{"role": "user", "content": "主会话问题"},
		{"role": "assistant", "event_type": "chat.final", "content": strings.Repeat("主", 30000)},
	})
	writeT24JSONL(t, filepath.Join(sessionsDir, sid, "subagents", "explore_1", "history.jsonl"), []map[string]any{
		{"role": "user", "content": "子代理问题"},
		{"role": "assistant", "event_type": "chat.final", "content": "子代理答复"},
	})
	// 非法子代理 id 走哈希目录
	hashedDir := session.SubagentHistoryDirName("../escape")
	writeT24JSONL(t, filepath.Join(sessionsDir, sid, "subagents", hashedDir, "history.jsonl"), []map[string]any{
		{"role": "user", "content": "哈希子代理"},
	})

	s, _ := newTestServer(t)

	// 1. 非流式 subagent 查询
	req := schema.NewAgentRequest("r-sub", "web", schema.ReqMethodHistoryGet,
		json.RawMessage(`{"session_id":"`+sid+`","page_idx":1,"subagent_id":"explore_1"}`))
	resp, err := s.handleHistoryGet(context.Background(), req)
	if err != nil {
		t.Fatalf("handleHistoryGet: %v", err)
	}
	if !resp.OK {
		t.Fatalf("子代理历史应 ok=true: %v", resp.Payload)
	}
	if resp.Payload["subagent_id"] != "explore_1" {
		t.Fatalf("payload 应带 subagent_id: %v", resp.Payload)
	}
	msgs, _ := resp.Payload["messages"].([]map[string]any)
	if len(msgs) != 2 || msgs[0]["content"] != "子代理答复" {
		t.Fatalf("应返回子代理历史（倒序）: %v", msgs)
	}

	// 2. 非法 id 经哈希目录读取
	reqBad := schema.NewAgentRequest("r-sub-bad", "web", schema.ReqMethodHistoryGet,
		json.RawMessage(`{"session_id":"`+sid+`","page_idx":1,"subagent_id":"../escape"}`))
	respBad, err := s.handleHistoryGet(context.Background(), reqBad)
	if err != nil || !respBad.OK {
		t.Fatalf("哈希子代理应可读: resp=%v err=%v", respBad, err)
	}
	badMsgs, _ := respBad.Payload["messages"].([]map[string]any)
	if len(badMsgs) != 1 || badMsgs[0]["content"] != "哈希子代理" {
		t.Fatalf("哈希子代理消息异常: %v", badMsgs)
	}

	// 3. 不存在的子代理 → 空消息页 total_pages=1 + subagent_id（不是 nil）
	reqMissing := schema.NewAgentRequest("r-sub-miss", "web", schema.ReqMethodHistoryGet,
		json.RawMessage(`{"session_id":"`+sid+`","page_idx":1,"subagent_id":"missing_sub"}`))
	respMissing, err := s.handleHistoryGet(context.Background(), reqMissing)
	if err != nil || !respMissing.OK {
		t.Fatalf("缺失子代理应 ok=true 空页: resp=%v err=%v", respMissing, err)
	}
	missMsgs, _ := respMissing.Payload["messages"].([]map[string]any)
	if len(missMsgs) != 0 || respMissing.Payload["total_pages"] != 1 ||
		respMissing.Payload["subagent_id"] != "missing_sub" {
		t.Fatalf("缺失子代理载荷异常: %v", respMissing.Payload)
	}

	// 4. 非流式主会话裁剪：超长 content 被砍到 16KB 内
	reqMain := schema.NewAgentRequest("r-main", "web", schema.ReqMethodHistoryGet,
		json.RawMessage(`{"session_id":"`+sid+`","page_idx":1}`))
	respMain, err := s.handleHistoryGet(context.Background(), reqMain)
	if err != nil || !respMain.OK {
		t.Fatalf("主会话历史应成功: resp=%v err=%v", respMain, err)
	}
	mainMsgs, _ := respMain.Payload["messages"].([]map[string]any)
	if len(mainMsgs) != 2 {
		t.Fatalf("主会话消息数 = %d", len(mainMsgs))
	}
	firstContent, _ := mainMsgs[0]["content"].(string)
	if len(firstContent) > historyWireStringLimit || !utf8.ValidString(firstContent) {
		t.Fatalf("非流式记录应被裁剪且 UTF-8 合法: len=%d", len(firstContent))
	}
}

// TestT24_流式通道裁剪与首屏快照 web 切片重组、非 web 裁剪、首屏 todo.updated、done session_usage。
func TestT24_流式通道裁剪与首屏快照(t *testing.T) {
	tmpDir := prepareT24DataDir(t)
	sid := "t24_stream_sess"
	sessionsDir := filepath.Join(tmpDir, "agent", "sessions")
	bigContent := strings.Repeat("长回答内容🚀", 12000)
	writeT24JSONL(t, filepath.Join(sessionsDir, sid, "history.jsonl"), []map[string]any{
		{"role": "user", "content": "你好"},
		{"id": "big-final-1", "role": "assistant", "event_type": "chat.final", "content": bigContent},
		{
			"id": "big-tool-1", "role": "assistant", "event_type": "chat.tool_result",
			"content":    strings.Repeat("t", 30000),
			"raw_output": map[string]any{"mcp_app": map[string]any{"structuredContent": map[string]any{"k": "v"}}},
		},
		{"role": "assistant", "event_type": "chat.error", "content": "历史错误事件"},
	})

	todoDir := filepath.Join(tmpDir, "agent", "workspace", "todo", sid)
	if err := os.MkdirAll(todoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(todoDir, "todo.json"),
		[]byte(`[{"id":"todo-1","content":"待办","status":"in_progress"}]`), 0o644); err != nil {
		t.Fatal(err)
	}

	// 写入 token usage 台账（revision>0 → done 帧应带 session_usage）
	one := 10
	two := 5
	ledger := session.NewSessionTokenUsageLedger(filepath.Join(sessionsDir, sid), sid, "DELETE")
	if err := ledger.Record("req-usage-1", "main", &one, &two); err != nil {
		t.Fatalf("ledger.Record: %v", err)
	}

	s, _ := newTestServer(t)

	// 1. web 流式 page_idx=1
	req := schema.NewAgentRequest("r-stream-web", "web", schema.ReqMethodHistoryGet,
		json.RawMessage(`{"session_id":"`+sid+`","page_idx":1}`))
	req.IsStream = true
	chunks, err := s.handleHistoryGetStream(context.Background(), req)
	if err != nil {
		t.Fatalf("handleHistoryGetStream: %v", err)
	}
	frames := historyPayloadFrames(chunks)
	var rebuilt strings.Builder
	bigParts := 0
	hasToolSanitized := false
	hasChatError := false
	for _, p := range frames {
		msg, _ := p["message"].(map[string]any)
		if msg == nil {
			continue
		}
		if msg["id"] == "big-final-1" {
			part, ok := msg["_part"].(map[string]any)
			if !ok {
				t.Fatalf("web 超大 chat.final 应带 _part: %v", msg)
			}
			if part["record_id"] != "big-final-1" || part["total_parts"].(int) < 2 {
				t.Fatalf("_part 异常: %v", part)
			}
			bigParts++
			rebuilt.WriteString(msg["content"].(string))
		}
		if msg["id"] == "big-tool-1" {
			content, _ := msg["content"].(string)
			if len(content) > historyWireStringLimit {
				t.Fatalf("web 工具结果应被裁剪: %d", len(content))
			}
			raw, _ := msg["raw_output"].(map[string]any)
			if raw == nil || raw["mcp_app"] == nil {
				t.Fatalf("mcp_app 应保留: %v", msg)
			}
			hasToolSanitized = true
		}
		if msg["event_type"] == "chat.error" && msg["content"] == "历史错误事件" {
			hasChatError = true
		}
	}
	if bigParts < 2 || rebuilt.String() != bigContent {
		t.Fatalf("web chat.final 分片重组失败: parts=%d rebuiltLen=%d", bigParts, rebuilt.Len())
	}
	if !hasToolSanitized || !hasChatError {
		t.Fatalf("缺少裁剪工具结果或 chat.error 记录: tool=%v err=%v", hasToolSanitized, hasChatError)
	}

	// 首屏 todo.updated 快照
	todoFound := false
	for _, c := range chunks {
		if c.Payload["event_type"] == "todo.updated" {
			todos, _ := c.Payload["todos"].([]map[string]any)
			if len(todos) == 1 && todos[0]["id"] == "todo-1" {
				todoFound = true
			}
		}
	}
	if !todoFound {
		t.Fatalf("首屏应带 todo.updated 快照")
	}

	// done 帧带 session_usage
	done := chunks[len(chunks)-1].Payload
	if done["status"] != "done" {
		t.Fatalf("末端应 done: %v", done)
	}
	if _, ok := done["session_usage"].(map[string]any); !ok {
		t.Fatalf("主会话 done 应带 session_usage: %v", done)
	}

	// 2. 非 web 通道（tui）单帧裁剪：大 chat.final 不切分
	reqTui := schema.NewAgentRequest("r-stream-tui", "tui", schema.ReqMethodHistoryGet,
		json.RawMessage(`{"session_id":"`+sid+`","page_idx":1}`))
	reqTui.IsStream = true
	chunksTui, err := s.handleHistoryGetStream(context.Background(), reqTui)
	if err != nil {
		t.Fatalf("handleHistoryGetStream(tui): %v", err)
	}
	tuiBigCount := 0
	for _, p := range historyPayloadFrames(chunksTui) {
		msg, _ := p["message"].(map[string]any)
		if msg != nil && msg["id"] == "big-final-1" {
			tuiBigCount++
			if _, hasPart := msg["_part"]; hasPart {
				t.Fatalf("tui 不应出现 _part: %v", msg)
			}
			content, _ := msg["content"].(string)
			if len(content) > historyWireStringLimit {
				t.Fatalf("tui content 应裁剪: %d", len(content))
			}
		}
	}
	if tuiBigCount != 1 {
		t.Fatalf("tui 大 chat.final 应单帧，实际 %d", tuiBigCount)
	}

	// 3. cursor 协议同样按通道裁剪 + 首屏 todo + done
	reqCursor := schema.NewAgentRequest("r-cursor-web", "web", schema.ReqMethodHistoryGet,
		json.RawMessage(`{"session_id":"`+sid+`","cursor":null,"limit":50}`))
	reqCursor.IsStream = true
	chunksCursor, err := s.handleHistoryGetStream(context.Background(), reqCursor)
	if err != nil {
		t.Fatalf("handleHistoryGetStream(cursor): %v", err)
	}
	cursorParts := 0
	for _, p := range historyPayloadFrames(chunksCursor) {
		msg, _ := p["message"].(map[string]any)
		if msg != nil && msg["id"] == "big-final-1" {
			if _, ok := msg["_part"].(map[string]any); !ok {
				t.Fatalf("cursor web 也应切片: %v", msg)
			}
			cursorParts++
		}
	}
	if cursorParts < 2 {
		t.Fatalf("cursor 切片帧数异常: %d", cursorParts)
	}
}

// TestT24_子代理done不含session_usage 子代理请求的 done 帧不带主会话累计用量。
func TestT24_子代理done不含session_usage(t *testing.T) {
	tmpDir := prepareT24DataDir(t)
	sid := "t24_sub_usage"
	sessionsDir := filepath.Join(tmpDir, "agent", "sessions")
	writeT24JSONL(t, filepath.Join(sessionsDir, sid, "subagents", "sub1", "history.jsonl"), []map[string]any{
		{"role": "user", "content": "子代理历史"},
	})
	one := 3
	two := 4
	ledger := session.NewSessionTokenUsageLedger(filepath.Join(sessionsDir, sid), sid, "DELETE")
	if err := ledger.Record("r-usage-2", "main", &one, &two); err != nil {
		t.Fatalf("ledger.Record: %v", err)
	}
	s, _ := newTestServer(t)
	req := schema.NewAgentRequest("r-sub-stream", "web", schema.ReqMethodHistoryGet,
		json.RawMessage(`{"session_id":"`+sid+`","page_idx":1,"subagent_id":"sub1"}`))
	req.IsStream = true
	chunks, err := s.handleHistoryGetStream(context.Background(), req)
	if err != nil {
		t.Fatalf("handleHistoryGetStream: %v", err)
	}
	done := chunks[len(chunks)-1].Payload
	if _, exists := done["session_usage"]; exists {
		t.Fatalf("子代理 done 不应带 session_usage: %v", done)
	}
}
