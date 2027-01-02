package server

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// TestHistoryDoneSubagentIDs 验证父会话首屏流式 done 带 subagent_ids；
// 子代理请求、非初始批次、非流式不携带。
func TestHistoryDoneSubagentIDs(t *testing.T) {
	tmpDir := prepareT24DataDir(t)
	sid := "t18_parent"
	sessionsDir := filepath.Join(tmpDir, "agent", "sessions")

	// 父会话 51 条可恢复消息：支持 page_idx=2 非初始批次
	parentRecords := make([]map[string]any, 0, 51)
	for i := 0; i < 51; i++ {
		parentRecords = append(parentRecords, map[string]any{
			"role": "assistant", "event_type": "chat.final", "content": "答案",
		})
	}
	writeT24JSONL(t, filepath.Join(sessionsDir, sid, "history.jsonl"), parentRecords)
	// 子代理桶来源：记录 subagent_id 与子代理活动
	writeT24JSONL(t, filepath.Join(sessionsDir, sid, "subagents", "bucket_a", "history.jsonl"),
		[]map[string]any{
			{"role": "assistant", "subagent_id": "sub_a", "content": "x"},
		})
	writeT24JSONL(t, filepath.Join(sessionsDir, sid, "subagents", "bucket_b", "history.jsonl"),
		[]map[string]any{
			{"role": "assistant", "subagent_activity": map[string]any{"subagent_id": "sub_b"}, "content": "x"},
		})

	s, _ := newTestServer(t)

	// 1. 初始批次父请求 → 带 subagent_ids
	req := schema.NewAgentRequest("r-init", "web", schema.ReqMethodHistoryGet,
		json.RawMessage(`{"session_id":"`+sid+`","page_idx":1}`))
	req.IsStream = true
	chunks, err := s.handleHistoryGetStream(context.Background(), req)
	if err != nil {
		t.Fatalf("handleHistoryGetStream: %v", err)
	}
	done := chunks[len(chunks)-1].Payload
	ids, _ := done["subagent_ids"].([]string)
	if len(ids) != 2 || ids[0] != "sub_a" || ids[1] != "sub_b" {
		t.Fatalf("done.subagent_ids = %v, want [sub_a sub_b]", done["subagent_ids"])
	}

	// 2. 子代理请求 → 不带 subagent_ids
	reqSub := schema.NewAgentRequest("r-sub", "web", schema.ReqMethodHistoryGet,
		json.RawMessage(`{"session_id":"`+sid+`","page_idx":1,"subagent_id":"sub_a"}`))
	reqSub.IsStream = true
	chunksSub, err := s.handleHistoryGetStream(context.Background(), reqSub)
	if err != nil {
		t.Fatalf("handleHistoryGetStream(sub): %v", err)
	}
	doneSub := chunksSub[len(chunksSub)-1].Payload
	if _, exists := doneSub["subagent_ids"]; exists {
		t.Fatalf("子代理请求 done 不应带 subagent_ids: %v", doneSub)
	}

	// 3. 非初始批次 → 不带 subagent_ids
	reqPage2 := schema.NewAgentRequest("r-p2", "web", schema.ReqMethodHistoryGet,
		json.RawMessage(`{"session_id":"`+sid+`","page_idx":2}`))
	reqPage2.IsStream = true
	chunksPage2, err := s.handleHistoryGetStream(context.Background(), reqPage2)
	if err != nil {
		t.Fatalf("handleHistoryGetStream(p2): %v", err)
	}
	donePage2 := chunksPage2[len(chunksPage2)-1].Payload
	if _, exists := donePage2["subagent_ids"]; exists {
		t.Fatalf("非初始批次 done 不应带 subagent_ids: %v", donePage2)
	}

	// 4. 非流式 → 不带 subagent_ids
	reqPlain := schema.NewAgentRequest("r-plain", "web", schema.ReqMethodHistoryGet,
		json.RawMessage(`{"session_id":"`+sid+`","page_idx":1}`))
	resp, err := s.handleHistoryGet(context.Background(), reqPlain)
	if err != nil {
		t.Fatalf("handleHistoryGet: %v", err)
	}
	if _, exists := resp.Payload["subagent_ids"]; exists {
		t.Fatalf("非流式历史响应不应带 subagent_ids: %v", resp.Payload)
	}
}

// TestHistoryDoneSubagentIDs_无子代理桶不携带 验证父会话无子代理历史时不输出空列表。
func TestHistoryDoneSubagentIDs_无子代理桶不携带(t *testing.T) {
	tmpDir := prepareT24DataDir(t)
	sid := "t18_parent_empty"
	sessionsDir := filepath.Join(tmpDir, "agent", "sessions")
	writeT24JSONL(t, filepath.Join(sessionsDir, sid, "history.jsonl"), []map[string]any{
		{"role": "user", "content": "你好"},
	})
	s, _ := newTestServer(t)
	req := schema.NewAgentRequest("r-init-empty", "web", schema.ReqMethodHistoryGet,
		json.RawMessage(`{"session_id":"`+sid+`","page_idx":1}`))
	req.IsStream = true
	chunks, err := s.handleHistoryGetStream(context.Background(), req)
	if err != nil {
		t.Fatalf("handleHistoryGetStream: %v", err)
	}
	done := chunks[len(chunks)-1].Payload
	if _, exists := done["subagent_ids"]; exists {
		t.Fatalf("无子代理桶时不应带 subagent_ids: %v", done)
	}
}
