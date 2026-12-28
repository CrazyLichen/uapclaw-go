package utils

import (
	"os"
	"path/filepath"
	"testing"

	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
)

// TestLoadTodoSnapshotForFrontend 覆盖格式映射、cancelled/deleted、activeForm 回落与候选路径。
func TestLoadTodoSnapshotForFrontend(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("UAPCLAW_DATA_DIR", tmpDir)
	pathutil.ResetCache()
	defer pathutil.ResetCache()

	sid := "sess_todo_1"
	dir := filepath.Join(pathutil.DeepAgentTodoDir(), sid)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := `[
		{"id":"1","content":"待办一","activeForm":"正在做一","status":"in_progress"},
		{"id":"2","content":"待办二","status":"completed"},
		{"id":"3","content":"待办三","activeForm":"","status":"cancelled"},
		{"id":"4","content":"删除项","status":"deleted"},
		{"content":"无id","status":"pending"}
	]`
	if err := os.WriteFile(filepath.Join(dir, "todo.json"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	got := LoadTodoSnapshotForFrontend(sid, "", "", "")
	if len(got) != 3 {
		t.Fatalf("len = %d, want 3: %v", len(got), got)
	}
	if got[0]["id"] != "1" || got[0]["status"] != "in_progress" || got[0]["activeForm"] != "正在做一" {
		t.Fatalf("got[0] = %v", got[0])
	}
	if got[1]["activeForm"] != "待办二" || got[1]["status"] != "completed" {
		t.Fatalf("got[1] = %v", got[1])
	}
	if got[2]["status"] != "cancelled" {
		t.Fatalf("got[2] = %v", got[2])
	}

	// 项目目录优先：code profile + project_dir 命中 project/todo/<sid>/todo.json
	projectDir := filepath.Join(tmpDir, "proj")
	projTodoDir := filepath.Join(projectDir, "todo", sid)
	if err := os.MkdirAll(projTodoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projTodoDir, "todo.json"),
		[]byte(`[{"id":"p1","content":"项目待办","status":"pending"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	gotProject := LoadTodoSnapshotForFrontend(sid, projectDir, "code", "agent.code.normal")
	if len(gotProject) != 1 || gotProject[0]["id"] != "p1" {
		t.Fatalf("项目目录优先失败: %v", gotProject)
	}
	// team 模式不使用项目目录
	gotTeam := LoadTodoSnapshotForFrontend(sid, projectDir, "code", "team.code.normal")
	if len(gotTeam) != 3 {
		t.Fatalf("team 模式应回退 DeepAgent 目录，got=%v", gotTeam)
	}
	if gotEmpty := LoadTodoSnapshotForFrontend("", "", "", ""); len(gotEmpty) != 0 {
		t.Fatalf("空 session 应返回空列表: %v", gotEmpty)
	}
}
