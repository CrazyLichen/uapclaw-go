package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// session.get_metadata 单测（Python session_repository.py handle_get_metadata
// :113-133 + agent_ws_server.py:2589-2604 web 渠道邮箱状态补充）。

// setupMetadataTest 隔离数据目录并返回 server。
func setupMetadataTest(t *testing.T) (*AgentServer, string) {
	t.Helper()
	tmpDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	pathutil.ResetCache()
	session.ClearAllSessionMetadataCache()
	s, _ := newTestServer(t)
	t.Cleanup(func() {
		session.FlushMetadataQueue(5.0)
		session.ClearAllSessionMetadataCache()
		pathutil.ResetCache()
	})
	return s, tmpDir
}

// writeMetaFile 直写 metadata.json（绕过队列）。
func writeMetaFile(t *testing.T, tmpDir, sessionID string, meta map[string]any) {
	t.Helper()
	dir := filepath.Join(tmpDir, "agent", "sessions", sessionID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("建目录失败: %v", err)
	}
	data, _ := json.Marshal(meta)
	if err := os.WriteFile(filepath.Join(dir, "metadata.json"), data, 0o644); err != nil {
		t.Fatalf("写元数据失败: %v", err)
	}
}

// TestSessionGetMetadata_返回元数据 存在的会话返回 metadata 全量。
func TestSessionGetMetadata_返回元数据(t *testing.T) {
	s, tmpDir := setupMetadataTest(t)
	writeMetaFile(t, tmpDir, "meta_a", map[string]any{
		"session_id": "meta_a", "mode": "agent", "title": "历史任务",
	})

	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodSessionGetMetadata,
		json.RawMessage(`{"session_id": "meta_a"}`))
	resp, err := s.handleSessionGetMetadata(context.Background(), req)
	if err != nil {
		t.Fatalf("不应返回 error: %v", err)
	}
	if !resp.OK {
		t.Fatalf("resp.OK 应为 true，实际 %+v", resp.Payload)
	}
	if resp.Payload["session_id"] != "meta_a" || resp.Payload["title"] != "历史任务" {
		t.Errorf("payload 应含元数据字段，实际 %v", resp.Payload)
	}
}

// TestSessionGetMetadata_缺失SessionID 无 session_id 报错。
func TestSessionGetMetadata_缺失SessionID(t *testing.T) {
	s, _ := setupMetadataTest(t)
	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodSessionGetMetadata,
		json.RawMessage(`{}`))
	if _, err := s.handleSessionGetMetadata(context.Background(), req); err == nil {
		t.Fatal("缺 session_id 应返回错误")
	}
}

// TestSessionGetMetadata_会话不存在 不存在回 NOT_FOUND envelope（ok=false 非 error）。
func TestSessionGetMetadata_会话不存在(t *testing.T) {
	s, _ := setupMetadataTest(t)
	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodSessionGetMetadata,
		json.RawMessage(`{"session_id": "no_such"}`))
	resp, err := s.handleSessionGetMetadata(context.Background(), req)
	if err != nil {
		t.Fatalf("不应返回 error: %v", err)
	}
	if resp.OK {
		t.Fatal("不存在应 ok=false")
	}
	if resp.Payload["code"] != "NOT_FOUND" {
		t.Errorf("code 应为 NOT_FOUND，实际 %v", resp.Payload["code"])
	}
}
