package artifacts

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestGraphArtifactStore_Status与CurrentArtifact已发布分支(t *testing.T) {
	root := t.TempDir()
	store := NewGraphArtifactStore(root)
	payload := minimalGraphPayload("v1")
	payload["generated_at"] = "2026-12-12T00:00:00Z"
	if _, err := store.Publish(payload, "v1"); err != nil {
		t.Fatal(err)
	}
	status, err := store.Status(nil, false)
	if err != nil || !status.Exists || !status.Fresh || status.Version != "v1" || status.GeneratedAt != "2026-12-12T00:00:00Z" || status.SchemaVersion != "1.0" {
		t.Fatalf("status = %+v err=%v", status, err)
	}
	other, err := store.Status(map[string]any{"snapshot_id": "other"}, true)
	if err != nil || other.Exists != true || other.Fresh != false || other.Building != true {
		t.Fatalf("other = %+v err=%v", other, err)
	}
	artifact, err := store.CurrentArtifact()
	if err != nil || artifact == nil || artifact.Version != "v1" || artifact.GraphPath == "" {
		t.Fatalf("artifact = %+v err=%v", artifact, err)
	}
	if got := store.CurrentVersionOrEmpty(); got != "v1" {
		t.Fatalf("CurrentVersionOrEmpty = %q", got)
	}
	if got := NewGraphArtifactStore(t.TempDir()).CurrentVersionOrEmpty(); got != "" {
		t.Fatalf("empty CurrentVersionOrEmpty = %q", got)
	}
	// remove artifact file -> Status treats as missing, CurrentArtifact errors
	if err := os.Remove(artifact.GraphPath); err != nil {
		t.Fatal(err)
	}
	missing, err := store.Status(nil, false)
	if err != nil || missing.Exists {
		t.Fatalf("missing status = %+v err=%v", missing, err)
	}
	if _, err := store.CurrentArtifact(); err == nil {
		t.Fatal("CurrentArtifact missing graph should fail")
	}
	// corrupt artifact JSON -> Status errors on read failure
	if err := os.WriteFile(artifact.GraphPath, []byte("not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Status(nil, false); err == nil {
		t.Fatal("status corrupt artifact should fail")
	}
	// corrupt current.json -> readCurrent error
	currentPath := filepath.Join(root, "current.json")
	if err := os.WriteFile(currentPath, []byte("not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := store.readCurrentFileErrorForTest(); err == nil {
		t.Fatal("corrupt current should error")
	}
	if _, err := store.CurrentArtifact(); err == nil {
		t.Fatal("CurrentArtifact corrupt current should error")
	}
}

func (s *GraphArtifactStore) readCurrentFileErrorForTest() error {
	_, err := s.readCurrent()
	return err
}

func TestGraphArtifactStore_ActivateErrorBranches(t *testing.T) {
	root := t.TempDir()
	store := NewGraphArtifactStore(root)
	if _, err := store.Activate(&GraphBuildResult{Version: "missing", GraphPath: filepath.Join(root, "missing.json")}); err == nil {
		t.Fatal("Activate missing artifact should fail")
	}
	if _, err := store.ActivateIfCurrent(&GraphBuildResult{Version: "missing"}, ""); err == nil {
		t.Fatal("ActivateIfCurrent missing current should fail")
	}
	// 非法 current 版本读取 → currentVersionOrEmpty 回空
	if err := os.WriteFile(filepath.Join(root, "current.json"), []byte(`{"version":"../bad"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := store.CurrentVersionOrEmpty(); got != "" {
		t.Fatalf("invalid current version = %q", got)
	}
}

func TestArtifactsHelpers_MapEqualWithCauseAndJSON(t *testing.T) {
	if !mapEqual(map[string]any{"a": 1}, map[string]any{"a": 1}) ||
		mapEqual(map[string]any{"a": 1}, map[string]any{"a": 2}) ||
		mapEqual(map[string]any{"a": 1}, map[string]any{}) ||
		mapEqual(map[string]any{"a": 1}, map[string]any{"b": 1}) {
		t.Fatal("mapEqual branches")
	}
	if withCause(errors.New("x")) == nil {
		t.Fatal("withCause nil")
	}
	dir := t.TempDir()
	if _, err := readJSON(filepath.Join(dir, "missing.json")); err == nil {
		t.Fatal("readJSON missing should fail")
	}
	badPath := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badPath, []byte("{bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readJSON(badPath); err == nil {
		t.Fatal("readJSON bad should fail")
	}
	if err := writeJSONAtomic(filepath.Join(dir, "bad-write.json"), map[string]any{"bad": make(chan int)}); err == nil {
		t.Fatal("writeJSONAtomic unencodable should fail")
	}
}
