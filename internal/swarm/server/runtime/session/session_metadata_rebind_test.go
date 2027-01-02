package session

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/common/utils/path"
)

// setupRebindMetadataEnv 隔离 sessions 目录并清缓存。
func setupRebindMetadataEnv(t *testing.T) (sessionsDir string) {
	t.Helper()
	tmpDir := t.TempDir()
	sessionsDir = filepath.Join(tmpDir, "agent", "sessions")
	if err := os.MkdirAll(sessionsDir, 0o755); err != nil {
		t.Fatalf("创建 sessions 目录失败: %v", err)
	}
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	path.ResetCache()
	ClearAllSessionMetadataCache()
	t.Cleanup(func() {
		FlushMetadataQueue(5)
		ClearAllSessionMetadataCache()
		path.ResetCache()
	})
	return sessionsDir
}

// TestRebindSessionProject_不存在或空ID 验证空 id 与缺失会话返回 false。
func TestRebindSessionProject_不存在或空ID(t *testing.T) {
	setupRebindMetadataEnv(t)
	if RebindSessionProject("  ", "proj_x", "/tmp", "code") {
		t.Error("空 session_id 应返回 false")
	}
	if RebindSessionProject("sess_missing", "proj_x", "/tmp", "code") {
		t.Error("不存在会话应返回 false")
	}
}

// TestRebindSessionProject_成功重绑 验证 project 字段与 channel_metadata 更新且保留置顶与时间。
func TestRebindSessionProject_成功重绑(t *testing.T) {
	sessionsDir := setupRebindMetadataEnv(t)
	sid := "sess_rebind_ok"
	meta := map[string]any{
		"session_id":      sid,
		"title":           "t",
		"pinned":          true,
		"pin_order":       2,
		"last_message_at": "2026-01-01T00:00:00Z",
		"project_id":      "proj_old",
		"project_dir":     "/old",
		"work_mode":       "work",
		"channel_metadata": map[string]any{
			"keep": "v",
		},
	}
	if err := WriteSessionMetadata(sessionsDir, sid, meta); err != nil {
		t.Fatalf("写入 metadata 失败: %v", err)
	}
	defer RemoveSessionMetadataCache(sid)

	newDir := filepath.Join(t.TempDir(), "newproj")
	if err := os.MkdirAll(newDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if !RebindSessionProject(sid, "proj_new", " "+newDir+" ", "code") {
		t.Fatal("RebindSessionProject 应返回 true")
	}
	disk := ReadSessionMetadata(sessionsDir, sid)
	if disk == nil {
		t.Fatal("重绑后 metadata 不可读")
	}
	if disk["project_id"] != "proj_new" || disk["project_dir"] != newDir || disk["work_mode"] != "code" {
		t.Errorf("project 字段未更新: %v %v %v", disk["project_id"], disk["project_dir"], disk["work_mode"])
	}
	if disk["pinned"] != true {
		t.Errorf("pinned 应保留 true, 实际 %v", disk["pinned"])
	}
	if disk["last_message_at"] != "2026-01-01T00:00:00Z" {
		t.Errorf("last_message_at 不应刷新, 实际 %v", disk["last_message_at"])
	}
	chMeta, ok := disk["channel_metadata"].(map[string]any)
	if !ok {
		t.Fatal("channel_metadata 缺失或类型错误")
	}
	if chMeta["project_dir"] != newDir || chMeta["cwd"] != newDir {
		t.Errorf("channel_metadata dir/cwd 未更新: %v", chMeta)
	}
	if chMeta["git_branch"] != "HEAD" {
		t.Errorf("非 git 目录 git_branch 期望 HEAD, 实际 %v", chMeta["git_branch"])
	}
	if chMeta["keep"] != "v" {
		t.Errorf("channel_metadata 既有键应保留, 实际 %v", chMeta["keep"])
	}
	cached := GetSessionMetadata(sid)
	if cached["project_id"] != "proj_new" {
		t.Errorf("缓存未更新: %v", cached["project_id"])
	}
}

// TestWriteSessionMetadata_陈旧快照保留重绑字段 验证 rebind gen 比较后保留磁盘 project 字段。
func TestWriteSessionMetadata_陈旧快照保留重绑字段(t *testing.T) {
	sessionsDir := setupRebindMetadataEnv(t)
	sid := "sess_rebind_stale"
	meta := map[string]any{
		"session_id":  sid,
		"title":       "v1",
		"project_id":  "proj_old",
		"project_dir": "/old",
		"work_mode":   "work",
	}
	if err := WriteSessionMetadata(sessionsDir, sid, meta); err != nil {
		t.Fatalf("写入 metadata 失败: %v", err)
	}
	defer RemoveSessionMetadataCache(sid)

	newDir := filepath.Join(t.TempDir(), "newproj")
	if err := os.MkdirAll(newDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if !RebindSessionProject(sid, "proj_new", newDir, "code") {
		t.Fatalf("重绑失败")
	}

	// 模拟入队早于 rebind 的陈旧快照（gen=0 < 当前 gen=1）
	genAtEnqueue := 0
	stale := map[string]any{
		"session_id":  sid,
		"title":       "stale-title",
		"project_id":  "proj_old",
		"project_dir": "/old",
		"work_mode":   "work",
	}
	if err := WriteSessionMetadata(sessionsDir, sid, stale, MetadataWriteOptions{
		RebindGenAtEnqueue: &genAtEnqueue,
	}); err != nil {
		t.Fatalf("写入陈旧快照失败: %v", err)
	}
	disk := ReadSessionMetadata(sessionsDir, sid)
	if disk["title"] != "stale-title" {
		t.Errorf("快照其余字段应写入, title=%v", disk["title"])
	}
	if disk["project_id"] != "proj_new" || disk["project_dir"] != newDir || disk["work_mode"] != "code" {
		t.Errorf("陈旧快照不得覆盖重绑字段: %v %v %v",
			disk["project_id"], disk["project_dir"], disk["work_mode"])
	}
}

// TestPatchSessionMetadata_更新字段与不存在错误 验证 patch 仅合并指定字段并刷新缓存。
func TestPatchSessionMetadata_更新字段与不存在错误(t *testing.T) {
	sessionsDir := setupRebindMetadataEnv(t)
	sid := "sess_patch_meta"
	if err := WriteSessionMetadata(sessionsDir, sid, map[string]any{
		"session_id": sid,
		"title":      "keep-title",
		"pinned":     true,
	}); err != nil {
		t.Fatalf("写入 metadata 失败: %v", err)
	}
	defer RemoveSessionMetadataCache(sid)

	written, err := PatchSessionMetadata(sid, map[string]any{"accent_color": "purple"})
	if err != nil {
		t.Fatalf("PatchSessionMetadata 失败: %v", err)
	}
	if written["accent_color"] != "purple" || written["title"] != "keep-title" || written["pinned"] != true {
		t.Errorf("patch 结果不符: %v", written)
	}
	disk := ReadSessionMetadata(sessionsDir, sid)
	if disk["accent_color"] != "purple" || disk["title"] != "keep-title" {
		t.Errorf("落盘结果不符: %v", disk)
	}
	if cached := GetSessionMetadata(sid); cached["accent_color"] != "purple" {
		t.Errorf("缓存未刷新: %v", cached["accent_color"])
	}

	if _, err := PatchSessionMetadata("sess_patch_missing", map[string]any{"accent_color": "blue"}); err == nil {
		t.Error("不存在会话应返回错误")
	}
}
