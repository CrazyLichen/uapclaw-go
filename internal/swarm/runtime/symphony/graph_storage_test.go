package symphony

import (
	artifactstore "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration/artifacts"
	"os"
	"path/filepath"
	"testing"
)

func TestResolveGraphArtifactDir_未发布回落根(t *testing.T) {
	root := t.TempDir()
	if got := ResolveGraphArtifactDir(root); got != root {
		t.Fatalf("未发布应回落根: %s", got)
	}
}

func TestResolveGraphArtifactDir_已发布取工件目录(t *testing.T) {
	root := t.TempDir()
	payload := map[string]any{"schema_version": "1.0", "generated_at": "2026-12-20T00:00:00Z", "capabilities": []any{}, "nodes": []any{}, "edges": []any{}, "lookup": map[string]any{}}
	if _, err := artifactstore.NewGraphArtifactStore(root).Publish(payload, "v1"); err != nil {
		t.Fatal(err)
	}
	got := ResolveGraphArtifactDir(root)
	if got == root || filepath.Base(got) != "v1" {
		t.Fatalf("应返回版本工件目录: %s", got)
	}
}

func TestGraphExists_两态(t *testing.T) {
	empty := t.TempDir()
	if GraphExists(empty) {
		t.Fatal("未发布应 false")
	}
	root := t.TempDir()
	payload := map[string]any{"schema_version": "1.0", "generated_at": "2026-12-20T00:00:00Z", "capabilities": []any{}, "nodes": []any{}, "edges": []any{}, "lookup": map[string]any{}}
	if _, err := artifactstore.NewGraphArtifactStore(root).Publish(payload, "v1"); err != nil {
		t.Fatal(err)
	}
	if !GraphExists(root) {
		t.Fatal("已发布应 true")
	}
}

func TestBuildRunDir与LatestIncompleteBuild(t *testing.T) {
	root := t.TempDir()
	if got := BuildRunDir(root, "run1"); got != filepath.Join(BuildRunsDir(root), "run1") {
		t.Fatalf("BuildRunDir = %s", got)
	}
	if LatestIncompleteBuild(root) != "" {
		t.Fatal("无 runs 应空")
	}
	// running 状态 → 命中
	runDir := BuildRunDir(root, "run-1")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteJSONFile(filepath.Join(runDir, "checkpoint.json"), map[string]any{"updated_at": "t2", "status": "running"}); err != nil {
		t.Fatal(err)
	}
	if got := LatestIncompleteBuild(root); got != runDir {
		t.Fatalf("running 应命中: %s", got)
	}
	// completed 状态 → 不命中
	if err := WriteJSONFile(filepath.Join(runDir, "checkpoint.json"), map[string]any{"updated_at": "t2", "status": "completed"}); err != nil {
		t.Fatal(err)
	}
	if LatestIncompleteBuild(root) != "" {
		t.Fatal("completed 不应命中")
	}
}
