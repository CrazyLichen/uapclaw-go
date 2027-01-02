package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session/archive"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ──────────────────────────── 枚举 ────────────────────────────

// ──────────────────────────── 常量 ────────────────────────────

// ──────────────────────────── 全局变量 ────────────────────────────

// ──────────────────────────── 导出函数 ────────────────────────────

// ──────────────────────────── 非导出函数 ────────────────────────────

// setupTestSessionsDir 设置测试用的 sessions 目录，返回（sessionsDir, AgentServer, cleanup）。
// Python: 测试隔离模式：设置 UAPCLAW_DATA_DIR 环境变量 + ResetCache，
// 确保全局函数 GetSessionsDir() 指向测试临时目录（Python 用 set_user_workspace_dir()）。
func setupTestSessionsDir(t *testing.T) (sessionsDir string, s *AgentServer, cleanup func()) {
	t.Helper()
	tmpDir := t.TempDir()
	sessionsDir = filepath.Join(tmpDir, "agent", "sessions")
	if err := os.MkdirAll(sessionsDir, 0o755); err != nil {
		t.Fatalf("创建 sessions 目录失败: %v", err)
	}
	// Python: set_user_workspace_dir(tmpDir) — 通过环境变量覆盖全局路径
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	path.ResetCache()
	session.ClearAllSessionMetadataCache()

	server, _ := newTestServer(t)
	cleanup = func() {
		session.FlushMetadataQueue(5.0)
		session.FlushHistoryQueue(5.0)
		session.ResetHistoryWorker()
		session.ClearAllSessionMetadataCache()
		path.ResetCache()
	}
	return sessionsDir, server, cleanup
}

// writeTestMetadata 写入测试用 metadata.json。
func writeTestMetadata(t *testing.T, sessionsDir, sessionID string, meta map[string]any) {
	t.Helper()
	sessionDir := filepath.Join(sessionsDir, sessionID)
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatalf("创建会话目录失败: %v", err)
	}
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		t.Fatalf("序列化 metadata 失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sessionDir, "metadata.json"), data, 0o644); err != nil {
		t.Fatalf("写入 metadata.json 失败: %v", err)
	}
}

// writeTestHistory 写入测试用 history.json。
func writeTestHistory(t *testing.T, sessionsDir, sessionID string, records []map[string]any) {
	t.Helper()
	sessionDir := filepath.Join(sessionsDir, sessionID)
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatalf("创建会话目录失败: %v", err)
	}
	data, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		t.Fatalf("序列化 history 失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sessionDir, "history.json"), data, 0o644); err != nil {
		t.Fatalf("写入 history.json 失败: %v", err)
	}
}

// toSessionSlice 将 payload["sessions"] 转为 []map[string]any，处理 Go 泛型切片类型断言。
func toSessionSlice(t *testing.T, payload map[string]any) []map[string]any {
	t.Helper()
	raw, ok := payload["sessions"]
	if !ok {
		t.Fatal("payload 中缺少 sessions 键")
	}
	// 优先尝试 []map[string]any
	if slices, ok := raw.([]map[string]any); ok {
		return slices
	}
	// 回退到 []any
	if items, ok := raw.([]any); ok {
		result := make([]map[string]any, len(items))
		for i, item := range items {
			m, ok := item.(map[string]any)
			if !ok {
				t.Fatalf("sessions[%d] 类型不匹配: %T", i, item)
			}
			result[i] = m
		}
		return result
	}
	t.Fatalf("sessions 类型不匹配: %T", raw)
	return nil
}

// TestHandleSessionList_空目录 验证 sessions 目录不存在时返回空列表。
func TestHandleSessionList_空目录(t *testing.T) {
	_, s, cleanup := setupTestSessionsDir(t)
	defer cleanup()

	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodSessionList, nil)

	resp, err := s.handleSessionList(context.Background(), req)
	if err != nil {
		t.Fatalf("handleSessionList 返回错误: %v", err)
	}
	if !resp.OK {
		t.Error("resp.OK 应为 true")
	}
	sessions := toSessionSlice(t, resp.Payload)
	if len(sessions) != 0 {
		t.Errorf("sessions 长度 = %d, 期望 0", len(sessions))
	}
}

// TestHandleSessionList_正常返回 验证扫描 sessions 目录并按 mtime 降序排列。
func TestHandleSessionList_正常返回(t *testing.T) {
	sessionsDir, s, cleanup := setupTestSessionsDir(t)
	defer cleanup()

	// 创建两个会话
	writeTestMetadata(t, sessionsDir, "sess_old", map[string]any{
		"session_id":      "sess_old",
		"title":           "旧会话",
		"last_message_at": 1000.0,
	})
	writeTestMetadata(t, sessionsDir, "sess_new", map[string]any{
		"session_id":      "sess_new",
		"title":           "新会话",
		"last_message_at": 2000.0,
	})

	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodSessionList, nil)

	resp, err := s.handleSessionList(context.Background(), req)
	if err != nil {
		t.Fatalf("handleSessionList 返回错误: %v", err)
	}
	sessions := toSessionSlice(t, resp.Payload)
	if len(sessions) != 2 {
		t.Fatalf("sessions 长度 = %d, 期望 2", len(sessions))
	}

	// 按 last_message_at 降序：sess_new 应排在前面
	if sessions[0]["session_id"] != "sess_new" {
		t.Errorf("第一个 session_id = %q, 期望 %q", sessions[0]["session_id"], "sess_new")
	}
}

// TestHandleSessionList_跳过心跳会话 验证 heartbeat_ 前缀的会话被跳过。
func TestHandleSessionList_跳过心跳会话(t *testing.T) {
	sessionsDir, s, cleanup := setupTestSessionsDir(t)
	defer cleanup()

	writeTestMetadata(t, sessionsDir, "heartbeat_task1", map[string]any{
		"session_id": "heartbeat_task1",
		"title":      "心跳任务",
	})
	writeTestMetadata(t, sessionsDir, "sess_normal", map[string]any{
		"session_id": "sess_normal",
		"title":      "普通会话",
	})

	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodSessionList, nil)

	resp, err := s.handleSessionList(context.Background(), req)
	if err != nil {
		t.Fatalf("handleSessionList 返回错误: %v", err)
	}
	sessions := toSessionSlice(t, resp.Payload)
	if len(sessions) != 1 {
		t.Fatalf("sessions 长度 = %d, 期望 1", len(sessions))
	}
	if sessions[0]["session_id"] != "sess_normal" {
		t.Errorf("session_id = %q, 期望 %q", sessions[0]["session_id"], "sess_normal")
	}
}

// TestHandleSessionList_无Metadata 验证无 metadata.json 的会话用默认值。
func TestHandleSessionList_无Metadata(t *testing.T) {
	sessionsDir, s, cleanup := setupTestSessionsDir(t)
	defer cleanup()

	// 创建目录但不写 metadata.json
	if err := os.MkdirAll(filepath.Join(sessionsDir, "sess_no_meta"), 0o755); err != nil {
		t.Fatalf("创建目录失败: %v", err)
	}

	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodSessionList, nil)

	resp, err := s.handleSessionList(context.Background(), req)
	if err != nil {
		t.Fatalf("handleSessionList 返回错误: %v", err)
	}
	sessions := toSessionSlice(t, resp.Payload)
	if len(sessions) != 1 {
		t.Fatalf("sessions 长度 = %d, 期望 1", len(sessions))
	}
	if sessions[0]["session_id"] != "sess_no_meta" {
		t.Errorf("session_id = %q, 期望 %q", sessions[0]["session_id"], "sess_no_meta")
	}
}

// TestHandleSessionRename_设置标题 验证设置标题。
func TestHandleSessionRename_设置标题(t *testing.T) {
	sessionsDir, s, cleanup := setupTestSessionsDir(t)
	defer cleanup()

	writeTestMetadata(t, sessionsDir, "sess_1", map[string]any{
		"session_id":      "sess_1",
		"title":           "旧标题",
		"last_message_at": 1000.0,
	})

	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodSessionRename,
		json.RawMessage(`{"session_id": "sess_1", "title": "新标题"}`))

	resp, err := s.handleSessionRename(context.Background(), req)
	if err != nil {
		t.Fatalf("handleSessionRename 返回错误: %v", err)
	}
	if !resp.OK {
		t.Error("resp.OK 应为 true")
	}
	if resp.Payload["title"] != "新标题" {
		t.Errorf("title = %q, 期望 %q", resp.Payload["title"], "新标题")
	}
	if resp.Payload["previous_title"] != "旧标题" {
		t.Errorf("previous_title = %q, 期望 %q", resp.Payload["previous_title"], "旧标题")
	}
}

// TestHandleSessionRename_查询标题 验证 title 为 nil 时返回当前标题。
func TestHandleSessionRename_查询标题(t *testing.T) {
	sessionsDir, s, cleanup := setupTestSessionsDir(t)
	defer cleanup()

	writeTestMetadata(t, sessionsDir, "sess_1", map[string]any{
		"session_id": "sess_1",
		"title":      "当前标题",
	})

	// 不传 title 字段 → 查询模式
	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodSessionRename,
		json.RawMessage(`{"session_id": "sess_1"}`))

	resp, err := s.handleSessionRename(context.Background(), req)
	if err != nil {
		t.Fatalf("handleSessionRename 返回错误: %v", err)
	}
	if resp.Payload["title"] != "当前标题" {
		t.Errorf("title = %q, 期望 %q", resp.Payload["title"], "当前标题")
	}
}

// TestHandleSessionRename_缺少SessionID 验证缺少 session_id 时返回错误。
func TestHandleSessionRename_缺少SessionID(t *testing.T) {
	_, s, cleanup := setupTestSessionsDir(t)
	defer cleanup()

	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodSessionRename,
		json.RawMessage(`{}`))

	resp, err := s.handleSessionRename(context.Background(), req)
	if err != nil {
		t.Fatalf("handleSessionRename 返回错误: %v", err)
	}
	if resp.OK {
		t.Error("resp.OK 应为 false")
	}
}

// TestHandleSessionDelete_缺少SessionID 验证缺少 session_id 时返回错误。
func TestHandleSessionDelete_缺少SessionID(t *testing.T) {
	_, s, cleanup := setupTestSessionsDir(t)
	defer cleanup()

	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodSessionDelete,
		json.RawMessage(`{}`))

	resp, consumed := s.HandleLifecycleRequest(req)
	if !consumed {
		t.Fatal("session.delete 应被 lifecycle 分发消费")
	}
	if resp.OK {
		t.Error("resp.OK 应为 false")
	}
}

// TestHandleSessionDelete_会话不存在 验证目录不存在时返回 NOT_FOUND。
// Python: lifecycle service.session → NOT_FOUND（agent_ws_server.py:6224
// LifecycleError → results 单条 {code,error}）。
func TestHandleSessionDelete_会话不存在(t *testing.T) {
	_, s, cleanup := setupTestSessionsDir(t)
	defer cleanup()

	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodSessionDelete,
		json.RawMessage(`{"session_id": "no_such_session"}`))

	resp, consumed := s.HandleLifecycleRequest(req)
	if !consumed {
		t.Fatal("session.delete 应被 lifecycle 分发消费")
	}
	if resp.OK {
		t.Error("resp.OK 应为 false")
	}
	if code, _ := resp.Payload["code"].(string); code != "NOT_FOUND" {
		t.Errorf("code 应为 NOT_FOUND，实际 %v", resp.Payload["code"])
	}
}

// TestHandleSessionDelete_路径为文件 验证 session_dir 非目录时返回 BAD_REQUEST。

// TestHandleSessionDelete_团队模式清理失败 验证 team 模式 DeleteSessionRuntime
// 失败时返回 DELETE_FAILED 且不删目录。

// TestHandleSessionDelete_空SessionID空白字符 验证空白 session_id 视为缺失。
// Python: target = str(params.get("session_id") or "").strip()。
func TestHandleSessionDelete_空SessionID空白字符(t *testing.T) {
	_, s, cleanup := setupTestSessionsDir(t)
	defer cleanup()

	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodSessionDelete,
		json.RawMessage(`{"session_id": "   "}`))

	resp, consumed := s.HandleLifecycleRequest(req)
	if !consumed {
		t.Fatal("session.delete 应被 lifecycle 分发消费")
	}
	if resp.OK {
		t.Error("resp.OK 应为 false")
	}
	if code, _ := resp.Payload["code"].(string); code != "BAD_REQUEST" {
		t.Errorf("code 应为 BAD_REQUEST，实际 %v", resp.Payload["code"])
	}
}

// TestHandleSessionRewind_缺少参数 验证 session.rewind 缺少参数时返回 BAD_REQUEST。
// Python: _handle_session_rewind_full "session_id and turn_index required"。
func TestHandleSessionRewind_缺少参数(t *testing.T) {
	s, _ := newTestServer(t)
	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodSessionRewind, nil)

	resp, err := s.handleSessionRewind(context.Background(), req)
	if err != nil {
		t.Fatalf("不应返回 Go 错误: %v", err)
	}
	if resp.OK {
		t.Error("resp.OK 应为 false")
	}
	if resp.Payload["code"] != "BAD_REQUEST" || resp.Payload["error"] != "session_id and turn_index required" {
		t.Errorf("payload = %v，期望 BAD_REQUEST/session_id and turn_index required", resp.Payload)
	}
}

// TestHandleSessionRewind_正常回退 验证 session.rewind 正常回退。
func TestHandleSessionRewind_正常回退(t *testing.T) {
	sessionsDir, s, cleanup := setupTestSessionsDir(t)
	defer cleanup()

	sessionID := "sess_rewind_test"
	writeTestMetadata(t, sessionsDir, sessionID, map[string]any{
		"session_id":      sessionID,
		"title":           "回退测试",
		"last_message_at": 1000.0,
		"message_count":   3,
	})
	writeTestHistory(t, sessionsDir, sessionID, []map[string]any{
		{"role": "user", "content": "q1"},
		{"role": "assistant", "content": "a1"},
		{"role": "user", "content": "q2"},
		{"role": "assistant", "content": "a2"},
	})

	params, _ := json.Marshal(map[string]any{
		"session_id": sessionID,
		"turn_index": 1,
	})
	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodSessionRewind, params)

	resp, err := s.handleSessionRewind(context.Background(), req)
	if err != nil {
		t.Fatalf("handleSessionRewind 返回错误: %v", err)
	}
	if !resp.OK {
		t.Error("resp.OK 应为 true")
	}
	if resp.Payload["session_id"] != sessionID {
		t.Errorf("payload session_id = %q, 期望 %q", resp.Payload["session_id"], sessionID)
	}
}

// TestHandleSessionRewindAndRestore_缺少参数 验证 session.rewind_and_restore 缺少参数时返回 BAD_REQUEST。
func TestHandleSessionRewindAndRestore_缺少参数(t *testing.T) {
	s, _ := newTestServer(t)
	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodSessionRewindAndRestore, nil)

	resp, err := s.handleSessionRewindAndRestore(context.Background(), req)
	if err != nil {
		t.Fatalf("不应返回 Go 错误: %v", err)
	}
	if resp.OK {
		t.Error("resp.OK 应为 false")
	}
	if resp.Payload["code"] != "BAD_REQUEST" || resp.Payload["error"] != "session_id and turn_index required" {
		t.Errorf("payload = %v，期望 BAD_REQUEST/session_id and turn_index required", resp.Payload)
	}
}

// TestHandleSessionRewindContext_缺少参数 验证 session.rewind_context 缺少参数时返回错误。
func TestHandleSessionRewindContext_缺少参数(t *testing.T) {
	s, _ := newTestServer(t)
	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodSessionRewindContext, nil)

	_, err := s.handleSessionRewindContext(context.Background(), req)
	if err == nil {
		t.Error("期望返回错误（缺少 session_id）")
	}
}

// TestHandleSessionFork_缺少参数 验证 session.fork 缺少 source_session_id 返回业务错误响应。
func TestHandleSessionFork_缺少参数(t *testing.T) {
	s, _ := newTestServer(t)
	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodSessionFork, nil)

	resp, err := s.handleSessionFork(context.Background(), req)
	if err != nil {
		t.Fatalf("handleSessionFork 不应返回 Go 错误: %v", err)
	}
	if resp.OK {
		t.Fatal("resp.OK 应为 false")
	}
	if resp.Payload["code"] != "BAD_REQUEST" || resp.Payload["error"] != "source_session_id is required" {
		t.Errorf("payload = %v，期望 BAD_REQUEST/source_session_id is required", resp.Payload)
	}
}

// TestHandleSessionFork_参数校验与响应字段 对齐 Python _handle_session_fork：
// side_conversation 拒绝、session_equipment_override 类型校验、fork_point 透传与 moa_enabled。
func TestHandleSessionFork_参数校验与响应字段(t *testing.T) {
	t.Run("side_conversation 拒绝", func(t *testing.T) {
		s, _ := newTestServer(t)
		for _, subs := range []map[string]any{
			{"source_session_id": "src", "side_conversation": true},
			{"source_session_id": "src", "side_conversation": false},
			{"source_session_id": "src", "side_conversation": nil},
		} {
			raw, _ := json.Marshal(subs)
			resp, err := s.handleSessionFork(context.Background(),
				schema.NewAgentRequest("r1", "web", schema.ReqMethodSessionFork, raw))
			if err != nil {
				t.Fatalf("不应返回 Go 错误: %v", err)
			}
			if resp.OK || resp.Payload["code"] != "BAD_REQUEST" ||
				resp.Payload["error"] != "side_conversation is no longer supported" {
				t.Errorf("resp = ok:%v payload:%v", resp.OK, resp.Payload)
			}
		}
	})

	t.Run("session_equipment_override 非对象拒绝", func(t *testing.T) {
		s, _ := newTestServer(t)
		raw, _ := json.Marshal(map[string]any{
			"source_session_id": "src", "session_equipment_override": "bad",
		})
		resp, err := s.handleSessionFork(context.Background(),
			schema.NewAgentRequest("r1", "web", schema.ReqMethodSessionFork, raw))
		if err != nil {
			t.Fatalf("不应返回 Go 错误: %v", err)
		}
		if resp.OK || resp.Payload["code"] != "BAD_REQUEST" ||
			resp.Payload["error"] != "session_equipment_override must be an object" {
			t.Errorf("resp = ok:%v payload:%v", resp.OK, resp.Payload)
		}
	})

	t.Run("success fork_point equipment moa_enabled", func(t *testing.T) {
		sessionsDir, _, cleanup := setupTestSessionsDir(t)
		defer cleanup()
		sourceID := "sess_fork_source_params"
		writeTestMetadata(t, sessionsDir, sourceID, map[string]any{
			"session_id": sourceID, "title": "源会话", "last_message_at": 1000.0, "message_count": 1,
		})
		writeTestHistory(t, sessionsDir, sourceID, []map[string]any{
			{"id": "m1", "role": "user", "content": "hello"},
			{"id": "m2", "role": "assistant", "content": "hi"},
		})
		raw, _ := json.Marshal(map[string]any{
			"source_session_id":          sourceID,
			"target_session_id":          "sess_fork_target_params",
			"title":                      "分支标题",
			"session_equipment_override": map[string]any{"model": "m"},
			"fork_point": map[string]any{
				"message_id": " m1 ", "role": " user ", "content": "  hello  ", "timestamp": 123.5,
			},
		})
		s, _ := newTestServer(t)
		resp, err := s.handleSessionFork(context.Background(),
			schema.NewAgentRequest("r1", "web", schema.ReqMethodSessionFork, raw))
		if err != nil {
			t.Fatalf("不应返回 Go 错误: %v", err)
		}
		if !resp.OK {
			t.Fatalf("期望成功，payload=%v", resp.Payload)
		}
		if resp.Payload["session_id"] != "sess_fork_target_params" ||
			resp.Payload["source_session_id"] != sourceID {
			t.Errorf("payload=%v", resp.Payload)
		}
		if _, ok := resp.Payload["moa_enabled"]; !ok {
			t.Errorf("响应缺 moa_enabled: %v", resp.Payload)
		}
		if title, _ := resp.Payload["title"].(string); title == "" {
			t.Errorf("响应 title 为空: %v", resp.Payload)
		}
	})

	t.Run("fork_point 非对象视为空", func(t *testing.T) {
		sessionsDir, _, cleanup := setupTestSessionsDir(t)
		defer cleanup()
		sourceID := "sess_fork_source_badfp"
		writeTestMetadata(t, sessionsDir, sourceID, map[string]any{
			"session_id": sourceID, "title": "源", "last_message_at": 1000.0, "message_count": 0,
		})
		raw, _ := json.Marshal(map[string]any{
			"source_session_id": sourceID,
			"target_session_id": "sess_fork_target_badfp",
			"fork_point":        "not-a-dict",
		})
		s, _ := newTestServer(t)
		resp, err := s.handleSessionFork(context.Background(),
			schema.NewAgentRequest("r1", "web", schema.ReqMethodSessionFork, raw))
		if err != nil || !resp.OK {
			t.Fatalf("err=%v ok=%v payload=%v", err, resp.OK, resp.Payload)
		}
	})

	t.Run("源会话不存在返回 NOT_FOUND", func(t *testing.T) {
		sessionsDir, _, cleanup := setupTestSessionsDir(t)
		defer cleanup()
		_ = sessionsDir
		raw, _ := json.Marshal(map[string]any{
			"source_session_id": "missing_source", "target_session_id": "new_target",
		})
		s, _ := newTestServer(t)
		resp, err := s.handleSessionFork(context.Background(),
			schema.NewAgentRequest("r1", "web", schema.ReqMethodSessionFork, raw))
		if err != nil {
			t.Fatalf("不应返回 Go 错误: %v", err)
		}
		if resp.OK || resp.Payload["code"] != "NOT_FOUND" {
			t.Errorf("resp = ok:%v payload:%v", resp.OK, resp.Payload)
		}
	})
}

// TestHandleHistoryListTurns_缺少参数 验证 history.list_turns 缺少参数时返回错误。
func TestHandleHistoryListTurns_缺少参数(t *testing.T) {
	s, _ := newTestServer(t)
	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodHistoryListTurns, nil)

	_, err := s.handleHistoryListTurns(context.Background(), req)
	if err == nil {
		t.Error("期望返回错误（缺少 session_id）")
	}
}

// TestHandleHistoryListTurns_正常 验证 history.list_turns 正常返回 turn 列表。
func TestHandleHistoryListTurns_正常(t *testing.T) {
	sessionsDir, s, cleanup := setupTestSessionsDir(t)
	defer cleanup()

	sessionID := "sess_list_turns"
	writeTestHistory(t, sessionsDir, sessionID, []map[string]any{
		{"role": "user", "content": "q1", "id": "m1"},
		{"role": "assistant", "content": "a1"},
	})

	params, _ := json.Marshal(map[string]any{"session_id": sessionID})
	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodHistoryListTurns, params)

	resp, err := s.handleHistoryListTurns(context.Background(), req)
	if err != nil {
		t.Fatalf("handleHistoryListTurns 返回错误: %v", err)
	}
	if !resp.OK {
		t.Error("resp.OK 应为 true")
	}
	total, ok := resp.Payload["total"].(int)
	if !ok || total != 1 {
		t.Errorf("payload total = %v, 期望 1", resp.Payload["total"])
	}
}

// TestHandleSessionRestoreFiles_缺少参数 验证 session.restore_files 缺少参数时返回错误。
func TestHandleSessionRestoreFiles_缺少参数(t *testing.T) {
	s, _ := newTestServer(t)
	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodSessionRestoreFiles, nil)

	_, err := s.handleSessionRestoreFiles(context.Background(), req)
	if err == nil {
		t.Error("期望返回错误（缺少 session_id）")
	}
}

// TestMakeSessionID 验证会话 ID 生成格式。
func TestMakeSessionID(t *testing.T) {
	id := session.MakeSessionID()
	if len(id) < 10 {
		t.Errorf("session ID 太短: %q", id)
	}
	// 验证前缀格式 sess_
	prefix := "sess_"
	if len(id) < len(prefix) || id[:len(prefix)] != prefix {
		t.Errorf("session ID 前缀不匹配: %q, 期望以 %q 开头", id, prefix)
	}
}

// TestReadSessionMetadata 验证读取 metadata.json。
func TestReadSessionMetadata(t *testing.T) {
	tmpDir := t.TempDir()
	sessionDir := filepath.Join(tmpDir, "sess_1")
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatalf("创建目录失败: %v", err)
	}
	meta := map[string]any{
		"session_id": "sess_1",
		"title":      "测试标题",
	}
	data, _ := json.MarshalIndent(meta, "", "  ")
	if err := os.WriteFile(filepath.Join(sessionDir, "metadata.json"), data, 0o644); err != nil {
		t.Fatalf("写入失败: %v", err)
	}

	result := session.ReadSessionMetadata(tmpDir, "sess_1")
	if result == nil {
		t.Fatal("ReadSessionMetadata 返回 nil")
	}
	if result["title"] != "测试标题" {
		t.Errorf("title = %q, 期望 %q", result["title"], "测试标题")
	}
}

// TestReadSessionMetadata_不存在 验证文件不存在时返回 nil。
func TestReadSessionMetadata_不存在(t *testing.T) {
	tmpDir := t.TempDir()
	result := session.ReadSessionMetadata(tmpDir, "nonexistent")
	if result != nil {
		t.Errorf("期望 nil, 实际 %v", result)
	}
}

// TestWriteSessionMetadata 验证写入 metadata.json。
func TestWriteSessionMetadata(t *testing.T) {
	tmpDir := t.TempDir()
	sessionDir := filepath.Join(tmpDir, "sess_1")
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatalf("创建目录失败: %v", err)
	}

	meta := map[string]any{
		"session_id": "sess_1",
		"title":      "写入测试",
	}
	if err := session.WriteSessionMetadata(tmpDir, "sess_1", meta); err != nil {
		t.Fatalf("WriteSessionMetadata 返回错误: %v", err)
	}

	// 读回验证
	result := session.ReadSessionMetadata(tmpDir, "sess_1")
	if result["title"] != "写入测试" {
		t.Errorf("title = %q, 期望 %q", result["title"], "写入测试")
	}
}

// ──────────────────────────── 10.3.28 provisioner 链路用例 ────────────────────────────

// TestHandleSessionCreate_返回会话标识 校验 create 走 provisioner 全链路。
// 10.3.28b：原「自动生成ID/指定ID」用例改写——session.create 不再接受
// 非 TUI 的 session_id，改由 create_token 认领（Go 无预热池，直接新建）。
func TestHandleSessionCreate_返回会话标识(t *testing.T) {
	sessionsDir, s, cleanup := setupTestSessionsDir(t)
	defer cleanup()

	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodSessionCreate,
		json.RawMessage(`{"create_token": "tok", "mode": "agent", "work_mode": "work"}`))
	resp, err := s.handleSessionCreate(context.Background(), req)
	if err != nil {
		t.Fatalf("不应返回 error: %v", err)
	}
	if !resp.OK {
		t.Fatalf("resp.OK 应为 true，实际 payload=%v", resp.Payload)
	}
	payload := resp.Payload
	sessionID, _ := payload["session_id"].(string)
	if sessionID == "" {
		t.Fatal("session_id 不应为空")
	}
	if _, ok := payload["created"]; !ok {
		t.Fatal("应返回 created 字段")
	}
	// metadata.json 已落盘
	metaPath := filepath.Join(sessionsDir, sessionID, "metadata.json")
	if _, statErr := os.Stat(metaPath); statErr != nil {
		t.Fatalf("metadata.json 应已创建: %v", statErr)
	}
}

// TestHandleSessionCreate_非TUI显式ID被拒绝 校验上游语义。
// Python: session.create no longer accepts session_id
func TestHandleSessionCreate_非TUI显式ID被拒绝(t *testing.T) {
	_, s, cleanup := setupTestSessionsDir(t)
	defer cleanup()

	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodSessionCreate,
		json.RawMessage(`{"session_id": "custom", "create_token": "tok"}`))
	resp, err := s.handleSessionCreate(context.Background(), req)
	if err != nil {
		t.Fatalf("不应返回 error: %v", err)
	}
	if resp.OK {
		t.Fatal("非 TUI 显式 session_id 应被拒绝")
	}
	payload := resp.Payload
	want := "session.create no longer accepts session_id; use session.switch to restore"
	if payload["error"] != want {
		t.Fatalf("错误文案 = %v, want %q", payload["error"], want)
	}
}

// TestHandleSessionSwitch_切换已有会话 校验 switch 走 provisioner 两阶段事务。
func TestHandleSessionSwitch_切换已有会话(t *testing.T) {
	sessionsDir, s, cleanup := setupTestSessionsDir(t)
	defer cleanup()

	writeTestMetadata(t, sessionsDir, "sess_sw", map[string]any{
		"session_id": "sess_sw",
		"mode":       "agent.plan",
		"channel_id": "web",
	})

	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodSessionSwitch,
		json.RawMessage(`{"session_id": "sess_sw", "mode": "agent.plan"}`))
	resp, err := s.handleSessionSwitch(context.Background(), req)
	if err != nil {
		t.Fatalf("不应返回 error: %v", err)
	}
	if !resp.OK {
		t.Fatalf("resp.OK 应为 true，实际 payload=%v", resp.Payload)
	}
	payload := resp.Payload
	if payload["session_id"] != "sess_sw" {
		t.Fatalf("session_id = %v, want sess_sw", payload["session_id"])
	}
	if payload["switched"] != true {
		t.Fatalf("switched = %v, want true", payload["switched"])
	}
}

// TestHandleSessionSwitch_无会话标识报错 校验参数校验。
func TestHandleSessionSwitch_无会话标识报错(t *testing.T) {
	_, s, cleanup := setupTestSessionsDir(t)
	defer cleanup()

	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodSessionSwitch,
		json.RawMessage(`{}`))
	resp, err := s.handleSessionSwitch(context.Background(), req)
	if err != nil {
		t.Fatalf("不应返回 error: %v", err)
	}
	if resp.OK {
		t.Fatal("无 session_id 应失败")
	}
	payload := resp.Payload
	if payload["code"] != "BAD_REQUEST" {
		t.Fatalf("code = %v, want BAD_REQUEST", payload["code"])
	}
	if payload["error"] != "session_id is required" {
		t.Fatalf("error = %v, want session_id is required", payload["error"])
	}
}

// TestHandleSessionDelete_lifecycle异步受理 校验删除走 archive.Service 异步受理。
// Python: _handle_lifecycle_request session.* 分支（agent_ws_server.py:6197-6231）——
// 单条 delete 成功 payload = {session_id, project_id, accepted?, finalizing?, stop_pending?}；
// 物理删除由后台 finalizer 经 runtime.DeleteSession 完成。
func TestHandleSessionDelete_lifecycle异步受理(t *testing.T) {
	sessionsDir, s, cleanup := setupTestSessionsDir(t)
	defer cleanup()

	writeTestMetadata(t, sessionsDir, "sess_del", map[string]any{
		"session_id": "sess_del",
		"mode":       "agent.plan",
		"channel_id": "web",
	})
	// 注入桩 runtime：finalizer 调 DeleteSession 时删目录。
	s.archiveService = archive.NewService(&stubArchiveRuntime{
		deleteFn: func(ctx context.Context, channelID, sessionID string) error {
			return os.RemoveAll(filepath.Join(sessionsDir, sessionID))
		},
	}, "test-owner")

	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodSessionDelete,
		json.RawMessage(`{"session_id": "sess_del"}`))
	resp, consumed := s.HandleLifecycleRequest(req)
	if !consumed {
		t.Fatal("session.delete 应被 lifecycle 分发消费")
	}
	if !resp.OK {
		t.Fatalf("resp.OK 应为 true，实际 payload=%v", resp.Payload)
	}
	if resp.Payload["session_id"] != "sess_del" {
		t.Errorf("payload.session_id = %v, want sess_del", resp.Payload["session_id"])
	}
	// 物理删除由后台 finalizer 完成：轮询等待目录消失。
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, statErr := os.Stat(filepath.Join(sessionsDir, "sess_del")); os.IsNotExist(statErr) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("finalizer 未在 3s 内删除会话目录")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestHandleSessionDelete_目录不存在报NOT_FOUND 校验删除前置。
func TestHandleSessionDelete_目录不存在报NOT_FOUND(t *testing.T) {
	_, s, cleanup := setupTestSessionsDir(t)
	defer cleanup()

	req := schema.NewAgentRequest("req-1", "web", schema.ReqMethodSessionDelete,
		json.RawMessage(`{"session_id": "not_exist"}`))
	resp, consumed := s.HandleLifecycleRequest(req)
	if !consumed {
		t.Fatal("session.delete 应被 lifecycle 分发消费")
	}
	if resp.OK {
		t.Fatal("目录不存在应失败")
	}
	payload := resp.Payload
	if payload["code"] != "NOT_FOUND" {
		t.Fatalf("code = %v, want NOT_FOUND", payload["code"])
	}
}

// stubArchiveRuntime archive.Service 测试桩：DeleteSession 行为可注入。
type stubArchiveRuntime struct {
	deleteFn func(ctx context.Context, channelID, sessionID string) error
}

// DeleteSession 实现 archive.SessionRuntime。
func (s *stubArchiveRuntime) DeleteSession(ctx context.Context, channelID, sessionID string) error {
	return s.deleteFn(ctx, channelID, sessionID)
}

// ──────────────────────────── session.rewind_compact 测试 ────────────────────────────

// rewindTestInt 把测试中的数值统一转 int（兼容 JSON 解码后的 float64 与内存 int）。
func rewindTestInt(t *testing.T, v any) int {
	t.Helper()
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case float32:
		return int(n)
	default:
		t.Fatalf("无法把 %T=%v 转为 int", v, v)
		return 0
	}
}

// rewindTestMap 断言值是 map[string]any 并返回。
func rewindTestMap(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("期望 map[string]any，实际 %T", v)
	}
	return m
}

// rewindCompactHistory 构造 3 轮对话（6 条记录）的会话 metadata + history。
func rewindCompactHistory(t *testing.T, sessionsDir, sessionID string) []map[string]any {
	t.Helper()
	writeTestMetadata(t, sessionsDir, sessionID, map[string]any{
		"session_id":      sessionID,
		"title":           "压缩回退",
		"last_message_at": 1000.0,
		"message_count":   6,
		"mode":            "code.normal",
	})
	records := []map[string]any{
		{"id": "u1", "role": "user", "content": "q1", "timestamp": 1.0},
		{"id": "a1", "role": "assistant", "content": "a1", "timestamp": 1.1},
		{"id": "u2", "role": "user", "content": "q2 <file-content path=\"a.go\">code</file-content>", "timestamp": 2.0},
		{"id": "a2", "role": "assistant", "content": "a2", "timestamp": 2.1},
		{"id": "u3", "role": "user", "content": "q3", "timestamp": 3.0},
		{"id": "a3", "role": "assistant", "content": "a3", "timestamp": 3.1},
	}
	writeTestHistory(t, sessionsDir, sessionID, records)
	return records
}

// TestHandleSessionRewindCompact_参数校验 验证缺参/非整数 turn_index 返回 BAD_REQUEST 且透传 metadata。
func TestHandleSessionRewindCompact_参数校验(t *testing.T) {
	s, _ := newTestServer(t)
	metadata := map[string]any{"trace_id": "trace-compact"}

	cases := []struct {
		name     string
		params   string
		wantCode string
		wantErr  string
	}{
		{"空参数", "", "BAD_REQUEST", "session_id and turn_index required"},
		{"缺 turn_index", `{"session_id":"s1"}`, "BAD_REQUEST", "session_id and turn_index required"},
		{"turn_index 为 null", `{"session_id":"s1","turn_index":null}`, "BAD_REQUEST", "session_id and turn_index required"},
		{"缺 session_id", `{"turn_index":1}`, "BAD_REQUEST", "session_id and turn_index required"},
		{"turn_index 非整数", `{"session_id":"s1","turn_index":"abc"}`, "BAD_REQUEST", "turn_index must be integer"},
		{"turn_index 小数串", `{"session_id":"s1","turn_index":"1.0"}`, "BAD_REQUEST", "turn_index must be integer"},
		{"turn_index 数组", `{"session_id":"s1","turn_index":[1]}`, "BAD_REQUEST", "turn_index must be integer"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var raw json.RawMessage
			if tc.params != "" {
				raw = json.RawMessage(tc.params)
			}
			req := schema.NewAgentRequest("req-c-validate", "web",
				schema.ReqMethodSessionRewindCompact, raw,
				schema.WithAgentMetadata(metadata))
			resp, err := s.handleSessionRewindCompact(context.Background(), req)
			if err != nil {
				t.Fatalf("不应返回 Go 错误: %v", err)
			}
			if resp.OK {
				t.Errorf("resp.OK 应为 false")
			}
			if resp.Payload["code"] != tc.wantCode {
				t.Errorf("code = %v，期望 %q", resp.Payload["code"], tc.wantCode)
			}
			if resp.Payload["error"] != tc.wantErr {
				t.Errorf("error = %v，期望 %q", resp.Payload["error"], tc.wantErr)
			}
			if resp.Metadata["trace_id"] != "trace-compact" {
				t.Errorf("metadata 未透传: %v", resp.Metadata)
			}
		})
	}
}

// TestHandleSessionRewindCompact_upTo 验证 direction=up_to：保留 turn_index 起的尾部、
// 前缀摘要、追加 3 条压缩记录（含 compact_summary 原文）、payload 字段与顺序。
func TestHandleSessionRewindCompact_upTo(t *testing.T) {
	sessionsDir, s, cleanup := setupTestSessionsDir(t)
	defer cleanup()

	sid := "sess_compact_up_to"
	rewindCompactHistory(t, sessionsDir, sid)

	params, _ := json.Marshal(map[string]any{
		"session_id":       sid,
		"turn_index":       2,
		"direction":        "up_to",
		"compact_summary":  "  raw summary  ",
		"summarized_count": 99, // up_to 由 history 计算，忽略入参
	})
	req := schema.NewAgentRequest("req-c-upto", "web",
		schema.ReqMethodSessionRewindCompact, params,
		schema.WithAgentMetadata(map[string]any{"trace_id": "t-upto"}))
	resp, err := s.handleSessionRewindCompact(context.Background(), req)
	if err != nil {
		t.Fatalf("handleSessionRewindCompact 返回错误: %v", err)
	}
	if !resp.OK {
		t.Fatalf("resp.OK 应为 true，payload=%v", resp.Payload)
	}
	if resp.Metadata["trace_id"] != "t-upto" {
		t.Errorf("metadata 未透传: %v", resp.Metadata)
	}
	if resp.Payload["session_id"] != sid {
		t.Errorf("session_id = %v，期望 %q", resp.Payload["session_id"], sid)
	}
	if rewindTestInt(t, resp.Payload["turn_index"]) != 2 {
		t.Errorf("turn_index = %v，期望 2", resp.Payload["turn_index"])
	}
	if resp.Payload["content"] != "q2" {
		t.Errorf("content = %v，期望 %q（剥离 file-content）", resp.Payload["content"], "q2")
	}
	if resp.Payload["content_preview"] != "q2" {
		t.Errorf("content_preview = %v，期望 %q", resp.Payload["content_preview"], "q2")
	}
	if rewindTestInt(t, resp.Payload["remaining_records"]) != 6 {
		t.Errorf("remaining_records = %v，期望 6（kept 4 + 2）", resp.Payload["remaining_records"])
	}
	if rewindTestInt(t, resp.Payload["removed_records"]) != 2 {
		t.Errorf("removed_records = %v，期望 2", resp.Payload["removed_records"])
	}
	if rewindTestInt(t, resp.Payload["summarized_messages"]) != 2 {
		t.Errorf("summarized_messages = %v，期望 2", resp.Payload["summarized_messages"])
	}
	if resp.Payload["direction"] != "up_to" {
		t.Errorf("direction = %v，期望 up_to", resp.Payload["direction"])
	}
	if resp.Payload["rewind_context"] != false {
		t.Errorf("rewind_context = %v，期望 false", resp.Payload["rewind_context"])
	}

	session.FlushMetadataQueue(5.0)
	meta := session.ReadSessionMetadata(session.GetSessionsDir(), sid)
	if rewindTestInt(t, meta["message_count"]) != 4 {
		t.Errorf("message_count = %v，期望 4（保留尾部条数）", meta["message_count"])
	}

	history, err := session.ReadHistoryRecords(sid)
	if err != nil {
		t.Fatalf("读取 history 失败: %v", err)
	}
	if len(history) != 7 {
		t.Fatalf("history 条数 = %d，期望 7（保留 4 + 追加 3）", len(history))
	}
	// 保留尾部：u2,a2,u3,a3
	wantIDs := []string{"u2", "a2", "u3", "a3"}
	for i, wantID := range wantIDs {
		if history[i]["id"] != wantID {
			t.Errorf("history[%d].id = %v，期望 %q", i, history[i]["id"], wantID)
		}
	}
	boundary := history[4]
	summary := history[5]
	compactSummary := history[6]
	requestID, _ := boundary["request_id"].(string)
	if requestID == "" {
		t.Fatal("boundary.request_id 为空")
	}
	if boundary["id"] != requestID+":assistant" {
		t.Errorf("boundary.id = %v，期望 %s:assistant", boundary["id"], requestID)
	}
	if boundary["event_type"] != "context.compact_boundary" || boundary["content"] != "Conversation compacted" {
		t.Errorf("boundary 字段异常: %v", boundary)
	}
	if boundary["channel_id"] != "tui" || boundary["role"] != "assistant" {
		t.Errorf("boundary channel/role 异常: %v", boundary)
	}
	if summary["id"] != requestID+":assistant_summary" {
		t.Errorf("summary.id = %v，期望 %s:assistant_summary", summary["id"], requestID)
	}
	if summary["event_type"] != "context.rewind_summary" ||
		summary["content"] != "Summarized 2 messages up to this point." {
		t.Errorf("summary 字段异常: %v", summary)
	}
	if summary["is_compact_summary"] != true {
		t.Errorf("summary.is_compact_summary = %v，期望 true", summary["is_compact_summary"])
	}
	if compactSummary["id"] != requestID+":assistant_csummary" {
		t.Errorf("compactSummary.id = %v，期望 %s:assistant_csummary", compactSummary["id"], requestID)
	}
	if compactSummary["event_type"] != "context.compact_summary" ||
		compactSummary["content"] != "  raw summary  " {
		t.Errorf("compactSummary 字段异常: %v", compactSummary)
	}
	if compactSummary["is_compact_summary"] != true || compactSummary["transcript_only"] != true {
		t.Errorf("compactSummary 标记异常: %v", compactSummary)
	}
	for idx, rec := range []map[string]any{boundary, summary, compactSummary} {
		cm := rewindTestMap(t, rec["compact_metadata"])
		if cm["trigger"] != "manual_rewind" || cm["direction"] != "up_to" {
			t.Errorf("记录[%d] compact_metadata 异常: %v", idx, cm)
		}
		if rewindTestInt(t, cm["turn_index"]) != 2 || rewindTestInt(t, cm["summarized_messages"]) != 2 {
			t.Errorf("记录[%d] compact_metadata 数值异常: %v", idx, cm)
		}
	}
	// 追加记录时间戳递增（+0.001 / +0.002）
	ts0 := boundary["timestamp"].(float64)
	ts1 := summary["timestamp"].(float64)
	ts2 := compactSummary["timestamp"].(float64)
	if ts1 <= ts0 || ts2 <= ts1 {
		t.Errorf("时间戳未递增: %v %v %v", ts0, ts1, ts2)
	}
}

// TestHandleSessionRewindCompact_upTo无摘要 验证 compact_summary 为空时不追加 compact_summary 记录。
func TestHandleSessionRewindCompact_upTo无摘要(t *testing.T) {
	sessionsDir, s, cleanup := setupTestSessionsDir(t)
	defer cleanup()

	sid := "sess_compact_upto_nosummary"
	rewindCompactHistory(t, sessionsDir, sid)

	params, _ := json.Marshal(map[string]any{
		"session_id": sid,
		"turn_index": 2,
		"direction":  "up_to",
	})
	req := schema.NewAgentRequest("req-c-upto2", "web",
		schema.ReqMethodSessionRewindCompact, params)
	resp, err := s.handleSessionRewindCompact(context.Background(), req)
	if err != nil {
		t.Fatalf("返回错误: %v", err)
	}
	if !resp.OK {
		t.Fatalf("resp.OK 应为 true，payload=%v", resp.Payload)
	}
	history, err := session.ReadHistoryRecords(sid)
	if err != nil {
		t.Fatalf("读取 history 失败: %v", err)
	}
	if len(history) != 6 {
		t.Fatalf("history 条数 = %d，期望 6（保留 4 + boundary/summary 2）", len(history))
	}
	for _, rec := range history[4:] {
		if rec["event_type"] == "context.compact_summary" {
			t.Errorf("无 llm_summary 时不应写 compact_summary 记录: %v", rec)
		}
	}
}

// TestHandleSessionRewindCompact_from 验证 direction=from：截断尾部 + 追加 3 条记录（channel 取 request）+
// payload summarized_messages 取入参。
func TestHandleSessionRewindCompact_from(t *testing.T) {
	sessionsDir, s, cleanup := setupTestSessionsDir(t)
	defer cleanup()

	sid := "sess_compact_from"
	rewindCompactHistory(t, sessionsDir, sid)

	params, _ := json.Marshal(map[string]any{
		"session_id":       sid,
		"turn_index":       2,
		"direction":        "from",
		"compact_summary":  "  llm summary  ",
		"summarized_count": 3,
	})
	req := schema.NewAgentRequest("req-c-from", "web",
		schema.ReqMethodSessionRewindCompact, params)
	resp, err := s.handleSessionRewindCompact(context.Background(), req)
	if err != nil {
		t.Fatalf("handleSessionRewindCompact 返回错误: %v", err)
	}
	if !resp.OK {
		t.Fatalf("resp.OK 应为 true，payload=%v", resp.Payload)
	}
	if resp.Payload["content"] != "q2" {
		t.Errorf("content = %v，期望 q2", resp.Payload["content"])
	}
	if rewindTestInt(t, resp.Payload["remaining_records"]) != 2 {
		t.Errorf("remaining_records = %v，期望 2", resp.Payload["remaining_records"])
	}
	if rewindTestInt(t, resp.Payload["removed_records"]) != 4 {
		t.Errorf("removed_records = %v，期望 4", resp.Payload["removed_records"])
	}
	if rewindTestInt(t, resp.Payload["summarized_messages"]) != 3 {
		t.Errorf("summarized_messages = %v，期望 3", resp.Payload["summarized_messages"])
	}
	if _, exists := resp.Payload["direction"]; exists {
		t.Errorf("from 分支不应带 direction 字段: %v", resp.Payload)
	}

	session.FlushHistoryQueue(5.0)
	history, err := session.ReadHistoryRecords(sid)
	if err != nil {
		t.Fatalf("读取 history 失败: %v", err)
	}
	if len(history) != 5 {
		t.Fatalf("history 条数 = %d，期望 5（保留 2 + 追加 3）", len(history))
	}
	if history[0]["id"] != "u1" || history[1]["id"] != "a1" {
		t.Errorf("保留前缀异常: %v %v", history[0]["id"], history[1]["id"])
	}
	boundary := history[2]
	summary := history[3]
	compactSummary := history[4]
	if boundary["event_type"] != "context.compact_boundary" || boundary["content"] != "Conversation compacted" {
		t.Errorf("boundary 字段异常: %v", boundary)
	}
	if summary["event_type"] != "context.rewind_summary" ||
		summary["content"] != "Summarized 3 messages from this point." {
		t.Errorf("summary 字段异常: %v", summary)
	}
	if compactSummary["event_type"] != "context.compact_summary" ||
		compactSummary["content"] != "llm summary" {
		t.Errorf("compactSummary 字段异常: %v", compactSummary)
	}
	if summary["is_compact_summary"] != true {
		t.Errorf("summary.is_compact_summary 应为 true")
	}
	if compactSummary["is_compact_summary"] != true || compactSummary["transcript_only"] != true {
		t.Errorf("compactSummary 标记异常: %v", compactSummary)
	}
	rid, _ := boundary["request_id"].(string)
	if rid == "" {
		t.Fatal("boundary.request_id 为空")
	}
	for idx, rec := range []map[string]any{boundary, summary, compactSummary} {
		if rec["channel_id"] != "web" {
			t.Errorf("记录[%d].channel_id = %v，期望 web", idx, rec["channel_id"])
		}
		if rec["request_id"] != rid {
			t.Errorf("记录[%d].request_id = %v，期望 %s", idx, rec["request_id"], rid)
		}
		cm := rewindTestMap(t, rec["compact_metadata"])
		if cm["trigger"] != "manual_rewind" || cm["direction"] != "from" {
			t.Errorf("记录[%d] compact_metadata 异常: %v", idx, cm)
		}
		if rewindTestInt(t, cm["turn_index"]) != 2 || rewindTestInt(t, cm["summarized_messages"]) != 3 {
			t.Errorf("记录[%d] compact_metadata 数值异常: %v", idx, cm)
		}
	}
}

// TestHandleSessionRewindCompact_默认from无摘要 验证缺省 direction=from 且无 compact_summary 时只追加 2 条记录。
func TestHandleSessionRewindCompact_默认from无摘要(t *testing.T) {
	sessionsDir, s, cleanup := setupTestSessionsDir(t)
	defer cleanup()

	sid := "sess_compact_default"
	rewindCompactHistory(t, sessionsDir, sid)

	params, _ := json.Marshal(map[string]any{
		"session_id": sid,
		"turn_index": 2,
	})
	req := schema.NewAgentRequest("req-c-default", "web",
		schema.ReqMethodSessionRewindCompact, params)
	resp, err := s.handleSessionRewindCompact(context.Background(), req)
	if err != nil {
		t.Fatalf("返回错误: %v", err)
	}
	if !resp.OK {
		t.Fatalf("resp.OK 应为 true，payload=%v", resp.Payload)
	}
	if rewindTestInt(t, resp.Payload["summarized_messages"]) != 0 {
		t.Errorf("summarized_messages = %v，期望 0", resp.Payload["summarized_messages"])
	}
	session.FlushHistoryQueue(5.0)
	history, err := session.ReadHistoryRecords(sid)
	if err != nil {
		t.Fatalf("读取 history 失败: %v", err)
	}
	if len(history) != 4 {
		t.Fatalf("history 条数 = %d，期望 4（保留 2 + 追加 2）", len(history))
	}
	if history[2]["event_type"] != "context.compact_boundary" ||
		history[3]["event_type"] != "context.rewind_summary" {
		t.Errorf("追加记录类型异常: %v %v", history[2]["event_type"], history[3]["event_type"])
	}
}

// TestHandleSessionRewindCompact_错误与未知方向 验证业务错误映射与未知 direction 按 rewind 路径处理。
func TestHandleSessionRewindCompact_错误与未知方向(t *testing.T) {
	t.Run("会话历史不存在", func(t *testing.T) {
		sessionsDir, s, cleanup := setupTestSessionsDir(t)
		defer cleanup()
		sid := "sess_compact_nohistory"
		writeTestMetadata(t, sessionsDir, sid, map[string]any{"session_id": sid})
		params, _ := json.Marshal(map[string]any{"session_id": sid, "turn_index": 1})
		resp, err := s.handleSessionRewindCompact(context.Background(),
			schema.NewAgentRequest("req-e1", "web", schema.ReqMethodSessionRewindCompact, params))
		if err != nil {
			t.Fatalf("不应返回 Go 错误: %v", err)
		}
		if resp.OK || resp.Payload["code"] != "BAD_REQUEST" ||
			resp.Payload["error"] != "session history not found" {
			t.Errorf("payload = %v，期望 BAD_REQUEST/session history not found", resp.Payload)
		}
	})

	t.Run("turn_index 小于 1", func(t *testing.T) {
		sessionsDir, s, cleanup := setupTestSessionsDir(t)
		defer cleanup()
		sid := "sess_compact_zero"
		rewindCompactHistory(t, sessionsDir, sid)
		params, _ := json.Marshal(map[string]any{"session_id": sid, "turn_index": 0})
		resp, err := s.handleSessionRewindCompact(context.Background(),
			schema.NewAgentRequest("req-e2", "web", schema.ReqMethodSessionRewindCompact, params))
		if err != nil {
			t.Fatalf("不应返回 Go 错误: %v", err)
		}
		if resp.OK || resp.Payload["code"] != "BAD_REQUEST" ||
			resp.Payload["error"] != "turn_index must be >= 1" {
			t.Errorf("payload = %v，期望 BAD_REQUEST/turn_index must be >= 1", resp.Payload)
		}
	})

	t.Run("turn_index 超出总轮数", func(t *testing.T) {
		sessionsDir, s, cleanup := setupTestSessionsDir(t)
		defer cleanup()
		sid := "sess_compact_over"
		rewindCompactHistory(t, sessionsDir, sid)
		params, _ := json.Marshal(map[string]any{"session_id": sid, "turn_index": 99})
		resp, err := s.handleSessionRewindCompact(context.Background(),
			schema.NewAgentRequest("req-e3", "web", schema.ReqMethodSessionRewindCompact, params))
		if err != nil {
			t.Fatalf("不应返回 Go 错误: %v", err)
		}
		if resp.OK || resp.Payload["code"] != "BAD_REQUEST" ||
			resp.Payload["error"] != "turn_index 99 exceeds total turns (3)" {
			t.Errorf("payload = %v，期望 BAD_REQUEST/越界错误", resp.Payload)
		}
	})

	t.Run("未知 direction 走 rewind 且不追加压缩记录", func(t *testing.T) {
		sessionsDir, s, cleanup := setupTestSessionsDir(t)
		defer cleanup()
		sid := "sess_compact_weird"
		rewindCompactHistory(t, sessionsDir, sid)
		params, _ := json.Marshal(map[string]any{
			"session_id": sid,
			"turn_index": 2,
			"direction":  "sideways",
		})
		resp, err := s.handleSessionRewindCompact(context.Background(),
			schema.NewAgentRequest("req-e4", "web", schema.ReqMethodSessionRewindCompact, params))
		if err != nil {
			t.Fatalf("不应返回 Go 错误: %v", err)
		}
		if !resp.OK {
			t.Fatalf("resp.OK 应为 true，payload=%v", resp.Payload)
		}
		if _, exists := resp.Payload["summarized_messages"]; exists {
			t.Errorf("未知 direction 不应写 summarized_messages: %v", resp.Payload)
		}
		if _, exists := resp.Payload["direction"]; exists {
			t.Errorf("未知 direction 走 rewind_session 不应带 direction: %v", resp.Payload)
		}
		history, err := session.ReadHistoryRecords(sid)
		if err != nil {
			t.Fatalf("读取 history 失败: %v", err)
		}
		if len(history) != 2 {
			t.Errorf("history 条数 = %d，期望 2（仅截断，不追加）", len(history))
		}
	})

	t.Run("数字字符串 turn_index 宽松解析", func(t *testing.T) {
		sessionsDir, s, cleanup := setupTestSessionsDir(t)
		defer cleanup()
		sid := "sess_compact_strint"
		rewindCompactHistory(t, sessionsDir, sid)
		params, _ := json.Marshal(map[string]any{
			"session_id": sid,
			"turn_index": "2",
		})
		resp, err := s.handleSessionRewindCompact(context.Background(),
			schema.NewAgentRequest("req-e5", "web", schema.ReqMethodSessionRewindCompact, params))
		if err != nil {
			t.Fatalf("不应返回 Go 错误: %v", err)
		}
		if !resp.OK {
			t.Fatalf("resp.OK 应为 true，payload=%v", resp.Payload)
		}
		if rewindTestInt(t, resp.Payload["turn_index"]) != 2 {
			t.Errorf("turn_index = %v，期望 2", resp.Payload["turn_index"])
		}
	})
}

// TestHandleMessage_rewind_compact分派 验证 handleMessage 将 session.rewind_compact 分派到 handler
// （而非落入未知方法路径），返回业务 BAD_REQUEST 载荷。
func TestHandleMessage_rewind_compact分派(t *testing.T) {
	tmpDir := t.TempDir()
	sessionsDir := filepath.Join(tmpDir, "agent", "sessions")
	if err := os.MkdirAll(sessionsDir, 0o755); err != nil {
		t.Fatalf("创建 sessions 目录失败: %v", err)
	}
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	path.ResetCache()
	session.ClearAllSessionMetadataCache()
	s, transport := newTestServer(t)
	defer func() {
		session.FlushMetadataQueue(5.0)
		session.FlushHistoryQueue(5.0)
		session.ResetHistoryWorker()
		session.ClearAllSessionMetadataCache()
		path.ResetCache()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	env := makeTestEnvelope(string(schema.ReqMethodSessionRewindCompact), false)
	recvCh, err := transport.Recv()
	if err != nil {
		t.Fatalf("获取接收通道失败: %v", err)
	}
	go s.handleMessage(ctx, env)
	select {
	case data := <-recvCh:
		if !strings.Contains(string(data), "session_id and turn_index required") {
			t.Errorf("响应未包含业务错误文案: %s", string(data))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("超时：未收到响应")
	}
}
